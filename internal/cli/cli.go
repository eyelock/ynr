// Package cli is the ynr command line (ADR-001). Every role runs in the foreground until it is
// stopped, and ynr serve --once until its one pass is done (ADR-004); every command that reports
// takes --format json.
package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/eyelock/ynr"
	"github.com/eyelock/ynr/internal/collector"
	"github.com/eyelock/ynr/internal/registry"
	"github.com/eyelock/ynr/internal/relay"
	"github.com/eyelock/ynr/internal/spool"
	"github.com/eyelock/ynr/internal/stamp"
	"github.com/eyelock/ynr/internal/store"
)

// Exit codes, following ynf's.
const (
	ExitOK      = 0
	ExitUsage   = 2
	ExitAdapter = 20 // the spool, the collector or the upstream failed
	ExitConfig  = 30 // settings invalid
)

const usage = `ynr: your named reporting

Usage:
  ynr version
  ynr info [--spool <root>] [--format text|json]
  ynr init [--spool <root>]
  ynr doctor [--spool <root>] [--store <url>] [--format text|json]
  ynr serve [--spool <root>] [--store <url>] [--upstream <otlp-http-endpoint>] [--upstream-header name=value]
            [--collector-id <id>] [--collector-instance <id>] [--poll 1s]
            [--max-line <bytes>] [--spool-cap <bytes>] [--hot-window 168h] [--retain 168h] [--retain-bytes <bytes>]
            [--erase <file>] [--ui 127.0.0.1:4319] [--registry-tools ynh,ynf,ynm] [--debug]
  ynr serve --once [ynr serve's flags, but not --ui]
  ynr central --store <url> [--hot-window 6h] [--socket <path>] [--state <folder>] [--poll 5s]
            [--compact-lookback 24h] [--compact-every 5m] [--erase <file>] [--erase-reach 720h]
            [--retain 168h] [--retain-bytes <bytes>]
            [--ui <addr> --oidc-issuer <url> --oidc-client-id <id> --oidc-redirect-url <url>
             --allow-emails <list> | --allow-domain <domain> | --allow-group <group>
             [--group-claim groups] [--session-ttl 8h]]
  ynr relay --spool <writer folder> [--listen 127.0.0.1:0] [--format text|json]
            [--max-request <bytes>] [--max-memory <bytes>] [--rate <per second>]
            [--resource-attr key=value]... [--registry-tools ynh] [--key-file <path>] [--exit-on-stdin-eof]
  ynr telemetry registry [--format text|json]
  ynr conformance [--file .ynr/conformance.yaml] [--format text|json] [--timeout 60s]
            [--flush-limit 2s] [--keep]
  ynr tail [--spool <root>] [--service <name>] [--item <key>] [--from-start] [--format text|json]
  ynr query [<name> [<argument>] [--store <url>] [--since 7d] [--until <time>] [--lane <id>] [--label key:value]...
            [--format text|json] [--socket <path>] [--spool <root>] [--erase <file>]]

ynr central reads a shared store, such as a bucket the collectors ship to: it keeps the last 6
hours in a hot tier fed by polling each collector's new files, compacts closed hours under a
lease in the store so two centrals never compact one hour together, and answers ynr query on a
Unix socket: central.sock in --state, or under the temporary directory when that path is too
long, where ynr query finds it from YNR_CENTRAL_STATE (or --socket on both). It needs the full
build, holds nothing that cannot be rebuilt from the store, and leaves a bucket's retention to
its lifecycle rules. --ui serves the dashboard behind OpenID Connect sign-in and is refused
unless --oidc-* and an --allow-* rule are set; YNR_OIDC_CLIENT_SECRET and YNR_SESSION_SECRET are
read from the environment only.

ynr relay prints its OTLP/HTTP endpoint as its first line of output, then runs until it is
stopped (Ctrl-C, SIGTERM, or with --exit-on-stdin-eof its standard input closing), flushing what
it received into the folder. With a fixed --listen port it is a standing relay, such as a
Wheelhouse's: it records itself in the folder for ynr info and ynr doctor, and refuses to share
the folder with another standing relay. --resource-attr (repeatable) sets an attribute on the
resource of every record the relay writes, over a vendor's value; its key must be one a
--registry-tools registry declares (default ynh), such as ynh.session.id, or the relay refuses to start.
--resource-attr is for a per-launch relay only: a standing relay (a fixed --listen port) refuses it,
so use --listen port 0, the default. --key-file (or YNR_RELAY_KEY_FILE) names the
file holding the key that HMAC-hashes account ids (user.id, user.account_uuid, user.account_id,
organization.id); with none, the relay drops them.
A value the relay would strip from every record (an email address, or the home folder or a path
under it) is refused too, since the stamp comes after the strip.

ynr conformance runs the scenarios in a tool's conformance file against a temporary spool and a
local test endpoint, and checks the instrumentation contract (ADR-006, ADR-008). It exits 1 if any
check fails, and with --format json prints the full report. The stub vendor and the tool under
test are found by bare name on the PATH.

ynr tail follows what tools write to the spool as it is written, until Ctrl-C. It only watches:
ynr serve still ships everything.

ynr init creates the spool's folders, as ynr serve does, so that tools record without a
ynr serve. It is safe to run again.

ynr telemetry registry prints the names ynr itself writes, as every YN tool prints its own.

ynr query with no name lists the named queries. With no server to ask, it reads the store and the
spool itself, which needs the full build: it includes DuckDB.

ynr serve ships to a store, by default a folder on this machine, and optionally also forwards to
an OTLP/HTTP endpoint. --store "" ships only to the upstream. In the full build it also keeps the
store's recent records in a hot tier and answers ynr query from it. A folder store keeps records
7 days and at most 1 GiB, and rollups 13 months; in the full build a day not yet rolled up is
kept past those limits, though the size cap still applies to the day still open. ynr deletes
nothing from an S3 store for retention, which is the bucket's lifecycle rules. Handles listed
in --erase read as (erased) everywhere, and are removed from the store at the next compaction,
as far back as --retain (or --hot-window, if longer) reaches, on any store: on S3, set one of
them at least as long as the bucket's lifecycle expiry.

--registry-tools names the tools whose telemetry registries ynr learns at startup, each by its
bare name on the PATH, by running: <tool> telemetry registry --format json. A tool that is
missing or fails is logged and skipped. Records whose service and version have no learned
registry are kept and marked ynr.registry=unknown; names a learned registry does not declare are
counted, never rejected. With none named (the default) ynr learns nothing and checks nothing.

Environment fallbacks: YNR_SPOOL_ROOT, YNR_STORE, YNR_UPSTREAM, YNR_COLLECTOR_ID,
YNR_COLLECTOR_INSTANCE, YNR_REGISTRY_TOOLS, YNR_ERASE and YNR_UI; for central also
YNR_CENTRAL_STATE, YNR_CENTRAL_SOCKET (which ynr query reads too), YNR_OIDC_ISSUER,
YNR_OIDC_CLIENT_ID, YNR_OIDC_REDIRECT_URL, YNR_ALLOW_EMAILS, YNR_ALLOW_DOMAIN, YNR_ALLOW_GROUP
and YNR_GROUP_CLAIM; and YNR_SPOOL for the relay's folder. The relay also reads YNR_REGISTRY_TOOLS
(default ynh) when given --resource-attr, and runs the tools named by bare name on the PATH. It is the
same variable serve reads, but the relay refuses to start if a named tool is missing, so a value set
for serve that names a tool absent from the PATH stops the relay.
`

// stdin is the relay's standard input, replaced in tests.
var stdin io.Reader = os.Stdin

// Run runs one command and returns its exit code.
func Run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		_, _ = fmt.Fprint(stderr, usage)
		return ExitUsage
	}
	switch args[0] {
	case "version", "--version":
		if len(args) > 1 {
			_, _ = fmt.Fprintf(stderr, "ynr: version takes no arguments, got %q\n", args[1])
			return ExitUsage
		}
		_, _ = fmt.Fprintf(stdout, "%s (%s)\n", ynr.Version, ynr.Build)
		return ExitOK
	case "info":
		return info(args[1:], stdout, stderr)
	case "init":
		return initCmd(args[1:], stdout, stderr)
	case "serve":
		return serve(ctx, args[1:], stderr)
	case "central":
		return centralCmd(ctx, args[1:], stderr)
	case "relay":
		return relayCmd(ctx, args[1:], stdin, stdout, stderr)
	case "query":
		return queryCmd(ctx, args[1:], stdout, stderr)
	case "telemetry":
		return telemetryCmd(args[1:], stdout, stderr)
	case "conformance":
		return conformanceCmd(ctx, args[1:], stdout, stderr)
	case "tail":
		return tailCmd(ctx, args[1:], stdout, stderr)
	case "doctor":
		return doctor(ctx, args[1:], stdout, stderr)
	case "help", "-h", "--help":
		_, _ = fmt.Fprint(stdout, usage)
		return ExitOK
	default:
		_, _ = fmt.Fprintf(stderr, "ynr: unknown command %q\n\n%s", args[0], usage)
		return ExitUsage
	}
}

func flags(name string, stderr io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet("ynr "+name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	return fs
}

// noArgs refuses a positional argument the command does not take, naming it, so a mistyped flag
// (`resource-attr` for `--resource-attr`) never starts the command without its effect. It reports
// whether the command may go on.
func noArgs(fs *flag.FlagSet, stderr io.Writer) bool {
	if fs.NArg() == 0 {
		return true
	}
	_, _ = fmt.Fprintf(stderr, "ynr: %s takes no arguments, got %q\n", strings.TrimPrefix(fs.Name(), "ynr "), fs.Arg(0))
	return false
}

// env returns the environment fallback for a flag.
func env(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

func defaultRoot() string {
	if v := os.Getenv("YNR_SPOOL_ROOT"); v != "" {
		return v
	}
	r, err := spool.DefaultRoot()
	if err != nil {
		return ""
	}
	return r
}

// envOr is env for a flag whose default is computed, where an empty variable still counts:
// YNR_STORE="" turns the store off.
func envOr(name, def string) string {
	if v, ok := os.LookupEnv(name); ok {
		return v
	}
	return def
}

// defaultStore is the laptop's folder store: $XDG_DATA_HOME/ynr/store, or
// ~/.local/share/ynr/store.
func defaultStore() string {
	base := os.Getenv("XDG_DATA_HOME")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		base = filepath.Join(home, ".local", "share")
	}
	return store.FolderURL(filepath.Join(base, "ynr", "store"))
}

// initCmd creates the spool, so that tools record with no ynr serve (ADR-004).
func initCmd(args []string, stdout, stderr io.Writer) int {
	fs := flags("init", stderr)
	root := fs.String("spool", defaultRoot(), "spool root (YNR_SPOOL_ROOT)")
	if err := fs.Parse(args); err != nil {
		return ExitUsage
	}
	if !noArgs(fs, stderr) {
		return ExitUsage
	}
	if *root == "" {
		_, _ = fmt.Fprintln(stderr, "ynr: no spool root: set --spool or YNR_SPOOL_ROOT")
		return ExitConfig
	}
	if err := spool.Init(*root); err != nil {
		_, _ = fmt.Fprintf(stderr, "ynr: creating the spool: %v\n", err)
		return ExitAdapter
	}
	_, _ = fmt.Fprintf(stdout, "spool ready at %s\n", *root)
	return ExitOK
}

// infoReport is ynr info's JSON (ADR-004).
type infoReport struct {
	Version      string          `json:"version"`
	Build        string          `json:"build"`
	Capabilities string          `json:"capabilities"`
	Spool        string          `json:"spool"`
	Serving      *spool.LockInfo `json:"serving"`
	// Relay is the standing relay writing into the local folder, such as a Wheelhouse's.
	Relay *spool.RelayInfo `json:"relay"`
}

func info(args []string, stdout, stderr io.Writer) int {
	fs := flags("info", stderr)
	root := fs.String("spool", defaultRoot(), "spool root")
	format := fs.String("format", "text", "text or json")
	if err := fs.Parse(args); err != nil {
		return ExitUsage
	}
	if !noArgs(fs, stderr) {
		return ExitUsage
	}
	rep := infoReport{Version: ynr.Version, Build: ynr.Build, Capabilities: ynr.Capabilities, Spool: *root}
	holder, err := spool.Holder(*root)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "ynr: reading the spool lock: %v\n", err)
		return ExitAdapter
	}
	rep.Serving = holder
	if rep.Relay, err = spool.RelayHolder(filepath.Join(*root, spool.LocalDir)); err != nil {
		_, _ = fmt.Fprintf(stderr, "ynr: reading the relay lock: %v\n", err)
		return ExitAdapter
	}
	switch *format {
	case "json":
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(rep)
	case "text":
		_, _ = fmt.Fprintf(stdout, "version       %s (%s)\ncapabilities  %s\nspool         %s\n", rep.Version, rep.Build, rep.Capabilities, rep.Spool)
		if holder != nil {
			_, _ = fmt.Fprintf(stdout, "serving       pid %d since %s\n", holder.PID, holder.Since.Format(time.RFC3339))
		} else {
			_, _ = fmt.Fprintln(stdout, "serving       no")
		}
		if r := rep.Relay; r != nil {
			capabilities := r.Capabilities
			if capabilities == "" {
				capabilities = "older than 0.2.0"
			}
			_, _ = fmt.Fprintf(stdout, "relay         pid %d at %s since %s, capabilities %s\n", r.PID, r.Endpoint, r.Since.Format(time.RFC3339), capabilities)
		} else {
			_, _ = fmt.Fprintln(stdout, "relay         no")
		}
	default:
		_, _ = fmt.Fprintf(stderr, "ynr: --format must be text or json\n")
		return ExitUsage
	}
	return ExitOK
}

var idPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,62}$`)

// defaultCollectorID names a laptop's collector after its host.
func defaultCollectorID() string {
	h, err := os.Hostname()
	if err != nil {
		return "local"
	}
	return collectorIDFor(h)
}

// collectorIDFor turns a hostname into a collector id. One too long for idPattern keeps its start
// and ends in a hash of the whole name, so two long hostnames that share a start stay apart.
func collectorIDFor(host string) string {
	h := strings.ToLower(strings.SplitN(host, ".", 2)[0])
	h = regexp.MustCompile(`[^a-z0-9-]+`).ReplaceAllString(h, "-")
	id := strings.Trim("local-"+h, "-")
	if len(id) <= 63 {
		return id
	}
	sum := sha256.Sum256([]byte(host))
	return strings.TrimRight(id[:54], "-") + "-" + hex.EncodeToString(sum[:4])
}

func serve(ctx context.Context, args []string, stderr io.Writer) int {
	fs := flags("serve", stderr)
	root := fs.String("spool", defaultRoot(), "spool root (YNR_SPOOL_ROOT)")
	id := fs.String("collector-id", env("YNR_COLLECTOR_ID", defaultCollectorID()), "this collector's identity: a runner pool or host (YNR_COLLECTOR_ID)")
	instance := fs.String("collector-instance", env("YNR_COLLECTOR_INSTANCE", ""), "the job within the pool, recorded as data (YNR_COLLECTOR_INSTANCE)")
	storeURL := fs.String("store", envOr("YNR_STORE", defaultStore()), "object store to ship batches to, such as file:///path; empty for none (YNR_STORE)")
	upstream := fs.String("upstream", env("YNR_UPSTREAM", ""), "OTLP/HTTP endpoint to also forward to, such as http://localhost:4318 (YNR_UPSTREAM)")
	var upHeaders headerFlag
	fs.Var(&upHeaders, "upstream-header", "a header to send on every upstream export, name=value; repeatable; adds to OTEL_EXPORTER_OTLP_HEADERS")
	poll := fs.Duration("poll", time.Second, "how often to read the spool")
	maxLine := fs.Int("max-line", spool.DefaultMaxLine, "longest line accepted, in bytes")
	debug := fs.Bool("debug", false, "also print a summary of what is shipped")
	hotWindow := fs.Duration("hot-window", 7*24*time.Hour, "how far back the hot tier holds records, for queries (full build only)")
	spoolCap := fs.Int64("spool-cap", 1<<30, "the most the spool may hold, in bytes; over it the oldest closed and abandoned files are evicted and counted")
	retain := fs.Duration("retain", store.LaptopRetention.Records, "how long a folder store keeps records; rollups are kept 13 months; a bucket's lifecycle rules do this on S3")
	retainBytes := fs.Int64("retain-bytes", store.LaptopRetention.MaxBytes, "the most a folder store's records may take, in bytes; the oldest go first (0: no cap); not applied to S3")
	erase := fs.String("erase", env("YNR_ERASE", ""), "a file of handles to erase, one per line (YNR_ERASE)")
	ui := fs.String("ui", env("YNR_UI", ""), "serve the local dashboard on this loopback address, such as 127.0.0.1:4319 (full build only) (YNR_UI)")
	registryTools := fs.String("registry-tools", env("YNR_REGISTRY_TOOLS", ""), "tools whose telemetry registries to learn at startup, by bare name on the PATH, comma separated, such as ynh,ynf,ynm (YNR_REGISTRY_TOOLS)")
	once := fs.Bool("once", false, "ship everything in the spool, apply the spool cap and the store's compaction and retention once, then exit")
	if err := fs.Parse(args); err != nil {
		return ExitUsage
	}
	if !noArgs(fs, stderr) {
		return ExitUsage
	}
	if *once && *ui != "" {
		_, _ = fmt.Fprintln(stderr, "ynr: --once exits, so it serves no dashboard: leave out --ui and YNR_UI")
		return ExitConfig
	}
	if *ui != "" && ynr.Build != "full" {
		_, _ = fmt.Fprintf(stderr, "ynr: this %s build has no dashboard; --ui needs the full build\n", ynr.Build)
		return ExitConfig
	}
	switch {
	case *root == "":
		_, _ = fmt.Fprintln(stderr, "ynr: no spool root: set --spool or YNR_SPOOL_ROOT")
		return ExitConfig
	case !idPattern.MatchString(*id):
		_, _ = fmt.Fprintf(stderr, "ynr: --collector-id %q must be 1 to 63 lower-case letters, digits, '.', '_' or '-', starting with a letter or digit\n", *id)
		return ExitConfig
	case *upstream == "" && *storeURL == "":
		_, _ = fmt.Fprintln(stderr, "ynr: nowhere to ship: set --store, --upstream, or both")
		return ExitConfig
	case *maxLine <= 0:
		_, _ = fmt.Fprintln(stderr, "ynr: --max-line must be positive")
		return ExitConfig
	case *hotWindow <= 0:
		_, _ = fmt.Fprintln(stderr, "ynr: --hot-window must be positive")
		return ExitConfig
	case *spoolCap <= 0:
		_, _ = fmt.Fprintln(stderr, "ynr: --spool-cap must be positive")
		return ExitConfig
	case *retain <= 0 || *retainBytes < 0:
		_, _ = fmt.Fprintln(stderr, "ynr: --retain must be positive and --retain-bytes not negative")
		return ExitConfig
	}
	if code := loadErasure(*erase, stderr); code != ExitOK {
		return code
	}
	if *storeURL != "" {
		if _, err := store.Open(*storeURL); err != nil {
			_, _ = fmt.Fprintf(stderr, "ynr: --store: %v\n", err)
			return ExitConfig
		}
	}
	if err := spool.Init(*root); err != nil {
		_, _ = fmt.Fprintf(stderr, "ynr: creating the spool: %v\n", err)
		return ExitAdapter
	}
	lock, err := spool.Acquire(*root)
	if errors.Is(err, spool.ErrServing) {
		holder, _ := spool.Holder(*root)
		pid := "unknown"
		if holder != nil {
			pid = strconv.Itoa(holder.PID)
		}
		_, _ = fmt.Fprintf(stderr, "ynr: %s is already served by pid %s\n", *root, pid)
		return ExitAdapter
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "ynr: locking the spool: %v\n", err)
		return ExitAdapter
	}
	defer lock.Release()
	var uiLn net.Listener
	if *ui != "" {
		if uiLn, err = listenLoopback(*ui); err != nil {
			_, _ = fmt.Fprintf(stderr, "ynr: --ui: %v\n", err)
			return ExitConfig
		}
		if *storeURL == "" {
			_ = uiLn.Close()
			_, _ = fmt.Fprintln(stderr, "ynr: --ui needs a store to read: set --store")
			return ExitConfig
		}
		_, _ = fmt.Fprintf(stderr, "ynr: dashboard at http://%s/\n", uiLn.Addr())
	}
	retention := store.Retention{Records: *retain, Rollups: store.LaptopRetention.Rollups, MaxBytes: *retainBytes, HoldUnrolled: ynr.Build == "full"}
	if !*once {
		stopHot := startHot(ctx, *root, *storeURL, *hotWindow, *retain, *poll, uiLn, stderr)
		defer stopHot()
		stopRetain := startRetention(ctx, *storeURL, retention, stderr)
		defer stopRetain()
	}
	settings := collector.Settings{
		SpoolRoot:     *root,
		PollInterval:  *poll,
		MaxLine:       *maxLine,
		Identity:      stamp.Identity{ID: *id, Instance: *instance},
		Store:         *storeURL,
		SpoolCap:      *spoolCap,
		RegistryTools: splitList(*registryTools),
		Upstream:      *upstream,
		Debug:         *debug,
	}
	if *upstream != "" {
		settings.UpstreamHeaders = upHeaders.m
		if err := collector.UpstreamFromEnv(&settings, os.Getenv); err != nil {
			_, _ = fmt.Fprintf(stderr, "ynr: %v\n", err)
			return ExitConfig
		}
	}
	if *once {
		return serveOnce(ctx, settings, serveCompaction(*hotWindow, *retain), retention, stderr)
	}
	err = collector.Run(ctx, settings)
	if err != nil && ctx.Err() == nil {
		_, _ = fmt.Fprintf(stderr, "ynr: %v\n", err)
		return ExitAdapter
	}
	return ExitOK
}

// relayReady is ynr relay's first line of output with --format json.
type relayReady struct {
	Endpoint string `json:"endpoint"`
	PID      int    `json:"pid"`
}

func relayCmd(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flags("relay", stderr)
	dir := fs.String("spool", os.Getenv("YNR_SPOOL"), "writer folder to write into, such as a run's folder (YNR_SPOOL)")
	listen := fs.String("listen", relay.DefaultListen, "loopback address; port 0 picks a free port")
	format := fs.String("format", "text", "first line of output: the endpoint as text, or json")
	maxRequest := fs.Int64("max-request", relay.DefaultMaxRequest, "largest request accepted, in bytes after decompression")
	maxMemory := fs.Int64("max-memory", relay.DefaultMaxMemory, "most bytes of requests held at once")
	perSecond := fs.Float64("rate", relay.DefaultRate, "requests accepted a second, sustained")
	var attrs resourceAttrs
	fs.Var(&attrs, "resource-attr", "key=value set on the resource of every record the relay writes, overriding the vendor's; the key must be declared by a --registry-tools registry; the value must not be an email address, or the home folder or a path under it (the relay strips those); refused on a standing relay (a fixed --listen port), so only with --listen port 0; repeatable")
	relayTools := fs.String("registry-tools", env("YNR_REGISTRY_TOOLS", "ynh"), "tools whose telemetry registries declare the --resource-attr keys, by bare name on the PATH, comma separated (YNR_REGISTRY_TOOLS)")
	keyFile := fs.String("key-file", os.Getenv("YNR_RELAY_KEY_FILE"), "file holding the key that hashes account ids: 32 bytes, raw or hex, mode 0600, outside the spool; without one the ids are dropped (YNR_RELAY_KEY_FILE)")
	stdinEOF := fs.Bool("exit-on-stdin-eof", false, "also stop when standard input closes, so the relay ends with the process that started it")
	if err := fs.Parse(args); err != nil {
		return ExitUsage
	}
	if !noArgs(fs, stderr) {
		return ExitUsage
	}
	switch {
	case *dir == "":
		_, _ = fmt.Fprintln(stderr, "ynr: no folder: set --spool or YNR_SPOOL")
		return ExitConfig
	case *format != "text" && *format != "json":
		_, _ = fmt.Fprintln(stderr, "ynr: --format must be text or json")
		return ExitUsage
	case *maxRequest <= 0 || *maxMemory <= 0 || *perSecond <= 0:
		_, _ = fmt.Fprintln(stderr, "ynr: --max-request, --max-memory and --rate must be positive")
		return ExitConfig
	}
	if len(attrs) > 0 && relay.Standing(*listen) {
		_, _ = fmt.Fprintf(stderr, "ynr: --resource-attr: %v\n", relay.ErrStandingResourceAttr(*listen))
		return ExitConfig
	}
	if len(attrs) > 0 {
		declared, err := registry.Declared(ctx, splitList(*relayTools))
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "ynr: --resource-attr: %v\n", err)
			return ExitConfig
		}
		for k := range attrs {
			if _, ok := declared[k]; !ok {
				_, _ = fmt.Fprintf(stderr, "ynr: --resource-attr %s: no registry in %s declares it\n", k, *relayTools)
				return ExitConfig
			}
		}
	}
	r, err := relay.New(relay.Config{
		Dir: *dir, Listen: *listen, MaxRequest: *maxRequest, MaxMemory: *maxMemory, Rate: *perSecond,
		ResourceAttrs: attrs, KeyFile: *keyFile, SpoolRoot: defaultRoot(),
	})
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "ynr: %v\n", err)
		return ExitConfig
	}
	// The first line is the contract with whoever started the relay: it reads the endpoint
	// from it, then configures the vendor CLI.
	if *format == "json" {
		_ = json.NewEncoder(stdout).Encode(relayReady{Endpoint: r.Endpoint(), PID: os.Getpid()})
	} else {
		_, _ = fmt.Fprintln(stdout, r.Endpoint())
	}
	if *stdinEOF {
		// Whoever started the relay holds the other end of stdin; when it exits, even by
		// SIGKILL, the pipe closes and the relay drains and stops as on SIGTERM.
		var cancel context.CancelFunc
		ctx, cancel = context.WithCancel(ctx)
		defer cancel()
		go func() {
			_, _ = io.Copy(io.Discard, stdin)
			cancel()
		}()
	}
	err = r.Serve(ctx)
	s := r.Stats()
	_, _ = fmt.Fprintf(stderr, "ynr relay: %d accepted; refused %d too large, %d busy, %d rate limited, %d malformed; %d attributes stripped; %d records dropped by the spool\n",
		s.Accepted, s.TooLarge, s.Busy, s.Limited, s.Malformed, s.Stripped, s.Spool.Dropped)
	if s.OpenCodeDropped > 0 {
		_, _ = fmt.Fprintf(stderr, "ynr relay: %d OpenCode spans, log records and data points kept out by its allow-list\n", s.OpenCodeDropped)
	}
	if len(s.Unknown) > 0 {
		_, _ = fmt.Fprintf(stderr, "ynr relay: %d Claude Code attribute names not on the %s list: %s\n",
			len(s.Unknown), relay.ClaudeCodePin, strings.Join(relay.UnknownNames(s.Unknown), ", "))
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "ynr: %v\n", err)
		return ExitAdapter
	}
	return ExitOK
}

// resourceAttrs collects the repeatable --resource-attr key=value flag.
type resourceAttrs map[string]string

func (a *resourceAttrs) String() string { return fmt.Sprint(map[string]string(*a)) }

func (a *resourceAttrs) Set(v string) error {
	k, val, ok := strings.Cut(v, "=")
	if !ok || k == "" || val == "" {
		return fmt.Errorf("%q is not key=value", v)
	}
	if *a == nil {
		*a = map[string]string{}
	}
	if old, dup := (*a)[k]; dup && old != val {
		return fmt.Errorf("%s is given two values", k)
	}
	(*a)[k] = val
	return nil
}

// splitList splits a comma separated list, dropping blanks and repeats.
func splitList(s string) []string {
	var out []string
	for _, f := range strings.Split(s, ",") {
		if f = strings.TrimSpace(f); f != "" && !slices.Contains(out, f) {
			out = append(out, f)
		}
	}
	return out
}

// headerFlag collects each --upstream-header name=value.
type headerFlag struct{ m map[string]string }

func (h *headerFlag) String() string { return "" }

func (h *headerFlag) Set(v string) error {
	m, err := collector.ParseHeaders(v)
	if err != nil || len(m) != 1 {
		return fmt.Errorf("want one name=value, got %q", v)
	}
	if h.m == nil {
		h.m = map[string]string{}
	}
	for k, val := range m {
		h.m[k] = val
	}
	return nil
}
