package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/eyelock/ynr/internal/query"
	"github.com/eyelock/ynr/internal/spool"
	"github.com/eyelock/ynr/internal/store"
	"github.com/eyelock/ynr/internal/unshipped"
)

// now is the clock ynr query measures windows from, replaced in tests.
var now = time.Now

// queryCmd runs a named query (FR-13): it asks the running ynr serve, and when none answers reads
// the store's batches and what is still in the spool itself (ADR-005).
func queryCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
		listQueries(stdout)
		return ExitOK
	}
	name, rest := args[0], args[1:]
	q, ok := query.Lookup(name)
	if !ok {
		_, _ = fmt.Fprintf(stderr, "ynr: no query %q\n\n", name)
		listQueries(stderr)
		return ExitUsage
	}
	// The argument may come before or after the flags.
	var arg string
	if len(rest) > 0 && !strings.HasPrefix(rest[0], "-") {
		arg, rest = rest[0], rest[1:]
	}
	fs := flags("query "+name, stderr)
	root := fs.String("spool", defaultRoot(), "the spool root of the ynr serve to ask, and to read when none answers (YNR_SPOOL_ROOT)")
	socketFlag := fs.String("socket", env("YNR_CENTRAL_SOCKET", ""), "the Unix socket of the ynr central to ask (YNR_CENTRAL_SOCKET)")
	storeURL := fs.String("store", envOr("YNR_STORE", defaultStore()), "read only this store, such as file:///path, instead of asking ynr serve or reading the spool (YNR_STORE)")
	since := fs.String("since", "", "start of the window: a duration back from now (24h, 7d) or a time (RFC 3339); default "+days(q.Since))
	until := fs.String("until", "", "end of the window, the same way; default now")
	lane := fs.String("lane", "", "only this lane's records, where the query takes one")
	var labels labelFlag
	fs.Var(&labels, "label", "only runs carrying this run label, written key:value; repeat it to require several")
	format := fs.String("format", "text", "text or json")
	erase := fs.String("erase", env("YNR_ERASE", ""), "a file of handles to mask, for a direct read (YNR_ERASE)")
	if err := fs.Parse(rest); err != nil {
		return ExitUsage
	}
	if code := loadErasure(*erase, stderr); code != ExitOK {
		return code
	}
	extra := fs.Args()
	if arg == "" && len(extra) > 0 {
		arg, extra = extra[0], extra[1:]
	}
	if len(extra) > 0 {
		_, _ = fmt.Fprintf(stderr, "ynr: query %s takes at most one argument\n", name)
		return ExitUsage
	}
	if *format != "text" && *format != "json" {
		_, _ = fmt.Fprintln(stderr, "ynr: --format must be text or json")
		return ExitUsage
	}
	raw := query.Raw{Arg: arg, Since: *since, Until: *until, Lane: *lane, Labels: labels}
	p, err := q.Resolve(raw, now())
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "ynr: %v\n", err)
		return ExitUsage
	}
	direct := false
	fs.Visit(func(f *flag.Flag) { direct = direct || f.Name == "store" })

	// Ask the running ynr serve, whose hot tier answers in milliseconds; read the store
	// directly when none answers, or when --store names one.
	if !direct {
		for i, socket := range querySockets(*root, *socketFlag) {
			doc, res, err := query.Ask(ctx, socket, name, raw)
			var se *query.ServerError
			switch {
			case err == nil:
				// The first socket is the ynr serve of this spool; a central answers for other machines too.
				if i == 0 && *socketFlag == "" && *root != "" {
					res.Removed = removedSince(*root, doc.Since)
				}
				return write(stdout, stderr, *format, q, query.Params{Arg: doc.Arg, Lane: doc.Lane, Labels: doc.Labels, Since: doc.Since, Until: doc.Until}, res)
			case errors.As(err, &se) && se.Status == http.StatusBadRequest:
				_, _ = fmt.Fprintf(stderr, "ynr: %v\n", err)
				return ExitUsage
			case errors.As(err, &se):
				_, _ = fmt.Fprintf(stderr, "ynr: ynr serve: %v\n", err)
				return ExitAdapter
			case errors.Is(err, query.ErrNoServer) && *socketFlag != "":
				_, _ = fmt.Fprintf(stderr, "ynr: nothing is answering on %s; is ynr central running?\n", *socketFlag)
				return ExitAdapter
			case !errors.Is(err, query.ErrNoServer):
				_, _ = fmt.Fprintf(stderr, "ynr: asking ynr serve: %v\n", err)
				return ExitAdapter
			}
		}
	}
	if *storeURL == "" {
		_, _ = fmt.Fprintln(stderr, "ynr: no store: set --store or YNR_STORE")
		return ExitConfig
	}
	r, err := store.OpenReader(*storeURL)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "ynr: %v\n", err)
		return ExitConfig
	}
	// Nothing is shipping, so what tools wrote since is only in the spool. --store names a store
	// to read by itself.
	var spooled query.SpoolReader
	if !direct && *root != "" {
		spooled = spoolReader(*root, stderr)
		// A hang-up must not leave the copy of the spool behind.
		var stop context.CancelFunc
		ctx, stop = withHangUp(ctx)
		defer stop()
	}
	res, err := query.RunWith(ctx, r, spooled, q, p)
	if errors.Is(err, query.ErrSlim) {
		_, _ = fmt.Fprintf(stderr, "ynr: %v; this is the slim build, and no full ynr serve is answering\n", err)
		return ExitConfig
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "ynr: %v\n", err)
		return ExitAdapter
	}
	if spooled != nil {
		// Read after the spool, so a pass made during the query is seen.
		res.Removed = removedSince(*root, p.Since)
	}
	return write(stdout, stderr, *format, q, p, res)
}

// removedSince names each service that removed spool files written after since to keep within its
// limit, so a window starting before then may miss records.
func removedSince(root string, since time.Time) []query.Removed {
	// What cannot be read is ynr doctor's to report.
	removals, _ := spool.Removals(root)
	latest := map[string]time.Time{}
	for _, r := range removals {
		if r.Through.After(since) && r.Through.After(latest[r.Service]) {
			latest[r.Service] = r.Through
		}
	}
	var out []query.Removed
	for _, s := range slices.Sorted(maps.Keys(latest)) {
		out = append(out, query.Removed{Service: s, Through: latest[s].UTC()})
	}
	return out
}

// withHangUp also cancels ctx on SIGHUP, unless the process was started ignoring it, as under
// nohup: asking for a signal would end that. Only a command with something to remove uses it.
func withHangUp(ctx context.Context) (context.Context, context.CancelFunc) {
	if signal.Ignored(syscall.SIGHUP) {
		return ctx, func() {}
	}
	return signal.NotifyContext(ctx, syscall.SIGHUP)
}

// spoolReader reads the spool's unshipped records into a temporary folder. A spool it cannot read
// is a warning, and the store answers alone.
func spoolReader(root string, stderr io.Writer) query.SpoolReader {
	return func(ctx context.Context, signals []string, since time.Time, mentions string) (query.Unshipped, func(), error) {
		none := query.Unshipped{}
		dir, err := os.MkdirTemp("", "ynr-query-")
		if err == nil {
			var u query.Unshipped
			// An hour before the window covers clock skew, as it does for the store (query.Hours).
			if u, err = unshipped.Read(ctx, root, dir, signals, since.Add(-time.Hour), mentions); err == nil {
				u.Received = now()
				return u, func() { _ = os.RemoveAll(dir) }, nil
			}
			_ = os.RemoveAll(dir)
		}
		if ctx.Err() != nil {
			return none, nil, ctx.Err()
		}
		_, _ = fmt.Fprintf(stderr, "ynr: warning: answering without what is still in the spool: %v\n", err)
		return none, func() {}, nil
	}
}

// querySockets are the sockets ynr query asks, in order. An explicit --socket is the only one.
// Otherwise it is the ynr serve on the spool root, then the ynr central on its default state
// folder (YNR_CENTRAL_STATE, as central reads it), each derived exactly as the server derives
// its own, so a state folder too deep for a socket needs no --socket.
func querySockets(root, socket string) []string {
	if socket != "" {
		return []string{socket}
	}
	var out []string
	if root != "" {
		_, s := hotPaths(root)
		out = append(out, s)
	}
	if state := env("YNR_CENTRAL_STATE", centralState()); state != "" {
		out = append(out, centralSocket(state))
	}
	return out
}

func write(stdout, stderr io.Writer, format string, q *query.Query, p query.Params, res *query.Result) int {
	if format == "json" {
		if err := query.EncodeJSON(stdout, q, p, res); err != nil {
			_, _ = fmt.Fprintf(stderr, "ynr: %v\n", err)
			return ExitAdapter
		}
		return ExitOK
	}
	writeTable(stdout, res)
	if len(res.Removed) > 0 {
		var who []string
		for _, r := range res.Removed {
			who = append(who, r.Service+" up to "+r.Through.Format(time.RFC3339))
		}
		_, _ = fmt.Fprintf(stderr, "ynr: warning: records may be missing: spool files were removed to keep within the limit (%s)\n", strings.Join(who, ", "))
	}
	if res.Note != "" {
		_, _ = fmt.Fprintf(stderr, "ynr: note: %s\n", res.Note)
	}
	return ExitOK
}

func listQueries(w io.Writer) {
	_, _ = fmt.Fprintln(w, "Named queries (ynr query <name> [argument] [--store <url>] [--since 7d] [--until <time>] [--lane <id>] [--label key:value]...")
	_, _ = fmt.Fprintln(w, "  [--format text|json] [--socket <path>] [--spool <root>] [--erase <file>]):")
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	for _, n := range query.Names() {
		q, _ := query.Lookup(n)
		_, _ = fmt.Fprintf(tw, "  %s %s\t%s (default --since %s)\n", n, q.Arg, q.Help, days(q.Since))
	}
	_ = tw.Flush()
}

// days writes a whole number of days as 7d, and anything else as Go does.
func days(d time.Duration) string {
	if d >= 24*time.Hour && d%(24*time.Hour) == 0 {
		return strconv.Itoa(int(d/(24*time.Hour))) + "d"
	}
	return d.String()
}

// writeTable writes rows as aligned columns. A depth column indents the name column instead of
// showing, so a trace reads as a tree.
func writeTable(w io.Writer, res *query.Result) {
	if len(res.Rows) == 0 {
		_, _ = fmt.Fprintln(w, "no records in this window")
		return
	}
	depth, name := -1, -1
	for i, c := range res.Columns {
		switch c {
		case "depth":
			depth = i
		case "name":
			name = i
		}
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	var head []string
	for i, c := range res.Columns {
		if i != depth || name < 0 {
			head = append(head, c)
		}
	}
	_, _ = fmt.Fprintln(tw, strings.Join(head, "\t"))
	for _, row := range res.Rows {
		var cells []string
		for i, v := range row {
			if i == depth && name >= 0 {
				continue
			}
			cell := text(v)
			if i == name && depth >= 0 {
				cell = strings.Repeat("  ", indent(row[depth])) + cell
			}
			cells = append(cells, cell)
		}
		_, _ = fmt.Fprintln(tw, strings.Join(cells, "\t"))
	}
	_ = tw.Flush()
}

// indent reads a depth, whether DuckDB or ynr serve's JSON gave it.
func indent(v any) int {
	switch d := v.(type) {
	case int32:
		return int(d)
	case int64:
		return int(d)
	case json.Number:
		n, _ := d.Int64()
		return int(n)
	}
	return 0
}

func text(v any) string {
	switch x := v.(type) {
	case nil:
		return "-"
	case time.Time:
		return x.UTC().Format("2006-01-02 15:04:05")
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case float32:
		return strconv.FormatFloat(float64(x), 'f', -1, 32)
	case map[string]any:
		if b, err := json.Marshal(x); err == nil {
			return string(b)
		}
	case string:
		// Times come back from ynr serve as RFC 3339 text.
		if t, err := time.Parse(time.RFC3339Nano, x); err == nil && strings.Contains(x, "T") {
			return text(t)
		}
	}
	return fmt.Sprint(v)
}

// labelFlag is a repeatable --label.
type labelFlag []string

func (l *labelFlag) String() string     { return strings.Join(*l, ",") }
func (l *labelFlag) Set(v string) error { *l = append(*l, v); return nil }
