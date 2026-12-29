// Package relay receives OTLP/HTTP from a vendor CLI and writes it into a spool folder (ADR-004).
// Vendor CLIs export only over the network; the relay turns that into spool files, so their
// telemetry gets the same reading, stamping and shipping as everything else. Before writing, it
// strips the attributes that name the machine, the user or a path under their home (ADR-006),
// since a vendor cannot always be told not to send them. OpenCode's records are held to an
// allow-list instead (opencode.go). The agent can
// reach the relay, so it listens on loopback only and bounds request size, memory and rate.
package relay

import (
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog/plogotlp"
	"go.opentelemetry.io/collector/pdata/pmetric/pmetricotlp"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/collector/pdata/ptrace/ptraceotlp"
	"golang.org/x/time/rate"

	"github.com/eyelock/ynr"
	"github.com/eyelock/ynr/internal/names"
	"github.com/eyelock/ynr/internal/shellprog"
	"github.com/eyelock/ynr/internal/spool"
	"github.com/eyelock/ynr/spoolexporter"
)

// Defaults for Config.
const (
	DefaultListen     = "127.0.0.1:0"
	DefaultMaxRequest = 4 << 20  // bytes after decompression; the JSON line it becomes is limited too
	DefaultMaxMemory  = 64 << 20 // bytes of requests held at once
	DefaultRate       = 100      // requests a second, sustained
	DefaultBurst      = 200
	DefaultDrain      = 5 * time.Second
)

// Config configures a Relay. Zero values take the defaults.
type Config struct {
	// Dir is the writer folder the relay writes into: a run's folder in a factory job.
	Dir string
	// Listen is a loopback address; port 0 picks a free one, so parallel runs never collide. A
	// fixed port makes this a standing relay, such as a Wheelhouse's: it records itself in the
	// folder's spool.RelayLockName, for ynr info and ynr doctor, and refuses to share the folder
	// with another standing relay.
	Listen string
	// Service and Instance name the relay's spool files.
	Service, Instance string
	MaxRequest        int64
	MaxMemory         int64
	Rate              float64
	Burst             int
	// Drain bounds how long a stopping relay waits for requests in flight and the final flush.
	Drain time.Duration
	// Home is the user's home folder: any attribute whose value is it, or an absolute path under
	// it, is stripped. Empty takes os.UserHomeDir.
	Home string
	// ResourceAttrs are set on the resource of every span, metric and log record the relay
	// writes, overriding a value the vendor sent for the same key. They are applied after the
	// strip list, so they are the last word on their keys, and they add only what the caller
	// passed, never content (ADR-006 rule 10). The caller checks the keys against a sibling's
	// registry (registry.Declared); the relay stamps what it is given.
	ResourceAttrs map[string]string
	// KeyFile names the file holding the HMAC key for account ids (ADR-006 rule 10): 32 raw bytes
	// or 64 hex characters, mode 0600, outside the spool. With it the relay replaces user.id,
	// user.account_uuid, user.account_id and organization.id by "<key id>:<hex HMAC-SHA-256>";
	// without it, it drops them. The key is never written, logged or printed.
	KeyFile string
	// SpoolRoot, when set, is also refused as a home for KeyFile, beside Dir.
	SpoolRoot string
}

// Standing reports whether a relay listening on listen is a standing relay: any fixed port. Port 0
// picks a free one, which makes a per-launch relay.
func Standing(listen string) bool {
	_, port, _ := net.SplitHostPort(listen)
	return port != "0"
}

// ErrStandingResourceAttr is the refusal of resource attributes on a standing relay: it serves
// many launches and cannot know which one a record belongs to, so only a per-launch relay may
// stamp (ADR-004).
func ErrStandingResourceAttr(listen string) error {
	return fmt.Errorf("relay: resource attributes are for a per-launch relay (--listen port 0): a standing relay on %s serves many launches and cannot know which one a record belongs to (ADR-004)", listen)
}

// Stats counts what the relay did with the requests it received.
type Stats struct {
	Accepted  int64 // requests accepted
	TooLarge  int64 // refused: over MaxRequest
	Busy      int64 // refused: over MaxMemory
	Limited   int64 // refused: over the rate limit
	Malformed int64 // refused: not decodable OTLP, or an unknown path or content type
	Stripped  int64 // attributes dropped before the spool: Stripped names, and paths under home
	// Unknown counts, by name, the attributes on Claude Code's records whose names are not on
	// ClaudeCodeAttributes (the list for ClaudeCodePin). Names only, never values.
	Unknown map[string]int64
	// OpenCodeDropped counts the spans, log records and metric data points from OpenCode that the
	// allow-list kept out of the spool.
	OpenCodeDropped int64
	Spool           spoolexporter.Stats
}

// Relay is a running relay.
type Relay struct {
	cfg      Config
	w        *spoolexporter.Writer
	ln       net.Listener
	srv      *http.Server
	limiter  *rate.Limiter
	scrub    *scrubber
	lock     *spool.Lock // held by a standing relay; nil on port 0
	started  time.Time
	inflight atomic.Int64
	active   atomic.Int64 // requests being handled now

	accepted, tooLarge, busy, limited, malformed, stripped atomic.Int64
	openCodeDropped                                        atomic.Int64
}

// New validates cfg and starts listening. Serve then handles requests.
func New(cfg Config) (*Relay, error) {
	if cfg.Listen == "" {
		cfg.Listen = DefaultListen
	}
	if cfg.Service == "" {
		cfg.Service = "ynr-relay"
	}
	if cfg.Instance == "" {
		cfg.Instance = strconv.Itoa(os.Getpid())
	}
	if cfg.MaxRequest <= 0 {
		cfg.MaxRequest = DefaultMaxRequest
	}
	if cfg.MaxMemory <= 0 {
		cfg.MaxMemory = DefaultMaxMemory
	}
	if cfg.MaxMemory < cfg.MaxRequest {
		return nil, fmt.Errorf("relay: memory limit %d is below the request limit %d", cfg.MaxMemory, cfg.MaxRequest)
	}
	if cfg.Rate <= 0 {
		cfg.Rate = DefaultRate
	}
	if cfg.Burst <= 0 {
		cfg.Burst = DefaultBurst
	}
	if cfg.Drain <= 0 {
		cfg.Drain = DefaultDrain
	}
	if cfg.Home == "" {
		cfg.Home, _ = os.UserHomeDir()
	}
	if err := loopback(cfg.Listen); err != nil {
		return nil, err
	}
	if len(cfg.ResourceAttrs) > 0 && Standing(cfg.Listen) {
		return nil, ErrStandingResourceAttr(cfg.Listen)
	}
	valueCheck := newScrubber(cfg.Home)
	for k, v := range cfg.ResourceAttrs {
		if k == "" || v == "" {
			return nil, fmt.Errorf("relay: resource attribute %q=%q: key and value must not be empty", k, v)
		}
		if slices.Contains(Stripped, k) {
			return nil, fmt.Errorf("relay: resource attribute %q is on the strip list (it names a person or the machine) and cannot be stamped", k)
		}
		if k == shellprog.Attribute || k == names.AttrShellProgram {
			return nil, fmt.Errorf("relay: resource attribute %q names the program of one shell call and cannot be stamped", k)
		}
		// The stamp is applied after the strip, so a value the strip rules would drop must not be
		// stamped: an email address or a path under the home folder.
		if valueCheck.underHome(v) || email.MatchString(v) {
			return nil, fmt.Errorf("relay: resource attribute %q: the value is an email address or a path under the home folder, which the relay strips from every record and so cannot stamp", k)
		}
	}
	var hash *hasher
	if cfg.KeyFile != "" {
		key, err := readKeyFile(cfg.KeyFile, cfg.Dir, cfg.SpoolRoot)
		if err != nil {
			return nil, err
		}
		hash = newHasher(key)
	}
	fi, err := os.Lstat(cfg.Dir)
	if err != nil {
		return nil, fmt.Errorf("relay: spool folder: %w", err)
	}
	if !fi.IsDir() {
		return nil, fmt.Errorf("relay: spool folder %s is not a directory", cfg.Dir)
	}
	ln, err := net.Listen("tcp", cfg.Listen)
	if errors.Is(err, syscall.EADDRINUSE) {
		h, _ := spool.RelayHolder(cfg.Dir)
		if h != nil && h.PID != 0 {
			if endpointPort(h.Endpoint) == listenPort(cfg.Listen) {
				return nil, fmt.Errorf("relay: %s is already in use: ynr relay pid %d serves %s into this folder", cfg.Listen, h.PID, h.Endpoint)
			}
			return nil, fmt.Errorf("relay: %s is already in use by another process: stop it, or choose another --listen port (ynr relay pid %d already writes into this folder, on %s)", cfg.Listen, h.PID, h.Endpoint)
		}
		return nil, fmt.Errorf("relay: %s is already in use by another process: stop it, or choose another --listen port", cfg.Listen)
	}
	if err != nil {
		return nil, fmt.Errorf("relay: listening: %w", err)
	}
	var lock *spool.Lock
	if Standing(cfg.Listen) {
		lock, err = spool.AcquireRelay(cfg.Dir, spool.RelayInfo{
			PID: os.Getpid(), Since: time.Now().UTC().Truncate(time.Second), Endpoint: "http://" + ln.Addr().String(),
			Capabilities: ynr.Capabilities,
		})
		if err != nil {
			_ = ln.Close()
			if errors.Is(err, spool.ErrRelaying) {
				if h, _ := spool.RelayHolder(cfg.Dir); h != nil && h.PID != 0 {
					return nil, fmt.Errorf("relay: ynr relay pid %d already serves %s into %s", h.PID, h.Endpoint, cfg.Dir)
				}
				return nil, fmt.Errorf("relay: another ynr relay already writes into %s", cfg.Dir)
			}
			return nil, fmt.Errorf("relay: lock: %w", err)
		}
	}
	r := &Relay{
		cfg: cfg,
		w: spoolexporter.NewWriter(spoolexporter.Options{
			Dir: cfg.Dir, Service: cfg.Service, InstanceID: cfg.Instance,
		}),
		ln:      ln,
		lock:    lock,
		limiter: rate.NewLimiter(rate.Limit(cfg.Rate), cfg.Burst),
		scrub:   newScrubber(cfg.Home),
		started: time.Now().UTC().Truncate(time.Second),
	}
	r.scrub.hash = hash
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/traces", r.handle(r.decodeTraces))
	mux.HandleFunc("/v1/metrics", r.handle(r.decodeMetrics))
	mux.HandleFunc("/v1/logs", r.handle(r.decodeLogs))
	mux.HandleFunc("/opencode/v1/traces", r.handle(r.decodeOpenCodeTraces))
	mux.HandleFunc("/opencode/v1/metrics", r.handle(r.decodeOpenCodeMetrics))
	mux.HandleFunc("/opencode/v1/logs", r.handle(r.decodeOpenCodeLogs))
	r.srv = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		MaxHeaderBytes:    64 << 10,
	}
	return r, nil
}

// loopback refuses any address a run's neighbours could reach.
func loopback(addr string) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("relay: listen address %q: %w", addr, err)
	}
	if host == "localhost" {
		return nil
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		return nil
	}
	return fmt.Errorf("relay: listen address %q is not loopback", addr)
}

// Endpoint is the base URL a vendor CLI exports to, as OTEL_EXPORTER_OTLP_ENDPOINT.
func (r *Relay) Endpoint() string { return "http://" + r.ln.Addr().String() }

// Stats reports what the relay has done so far.
func (r *Relay) Stats() Stats {
	unknown, _ := r.scrub.unknown.snapshot(false)
	return Stats{
		Accepted: r.accepted.Load(), TooLarge: r.tooLarge.Load(), Busy: r.busy.Load(),
		Limited: r.limited.Load(), Malformed: r.malformed.Load(), Stripped: r.stripped.Load(),
		Unknown:         unknown,
		OpenCodeDropped: r.openCodeDropped.Load(),
		Spool:           r.w.Stats(),
	}
}

// Serve handles requests until ctx is done, then stops accepting, waits up to Drain for
// requests in flight, and flushes and closes the spool file.
func (r *Relay) Serve(ctx context.Context) error {
	if r.lock != nil {
		defer r.lock.Release()
	}
	errc := make(chan error, 1)
	go func() { errc <- r.srv.Serve(r.ln) }()
	if r.lock != nil {
		// Only a standing relay is read by ynr doctor, so only it records the unknown names.
		r.flushAttrs(true)
		fctx, stopFlush := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() {
			defer close(done)
			t := time.NewTicker(2 * time.Second)
			defer t.Stop()
			for {
				select {
				case <-fctx.Done():
					return
				case <-t.C:
					r.flushAttrs(false)
				}
			}
		}()
		defer func() { stopFlush(); <-done; r.flushAttrs(false) }()
	}
	select {
	case err := <-errc:
		r.w.Close()
		return err
	case <-ctx.Done():
	}
	sctx, cancel := context.WithTimeout(context.Background(), r.cfg.Drain)
	defer cancel()
	err := r.srv.Shutdown(sctx)
	if errors.Is(err, context.DeadlineExceeded) {
		// Shutdown also waits for connections that were opened but never sent a request. Close
		// them; it is only a loss if a request was actually being handled.
		busy := r.active.Load()
		_ = r.srv.Close()
		r.w.Close()
		if busy > 0 {
			return fmt.Errorf("relay: %d requests still in flight after %s", busy, r.cfg.Drain)
		}
		return nil
	}
	r.w.Close()
	return err
}

// flushAttrs writes the unknown-name record into the relay's folder when it changed, or always
// with force (which starts a fresh record for this run). A write failure is not the relay's to
// fail on: ynr doctor then simply has nothing to show.
func (r *Relay) flushAttrs(force bool) {
	counts, changed := r.scrub.unknown.snapshot(true)
	if !changed && !force {
		return
	}
	_ = spool.WriteRelayAttrs(r.cfg.Dir, spool.RelayAttrs{
		Vendor: "claude-code", Version: ClaudeCodePin, Since: r.started, Unknown: counts,
	})
}

// decoder turns an OTLP request body into scrubbed OTLP JSON and its record count.
type decoder func(body []byte, json bool) (out []byte, records int, err error)

func (r *Relay) decodeTraces(b []byte, js bool) ([]byte, int, error) {
	req := ptraceotlp.NewExportRequest()
	if err := unmarshal(req.UnmarshalJSON, req.UnmarshalProto, b, js); err != nil {
		return nil, 0, err
	}
	return r.writeTraces(r.filterTraces(req.Traces(), false))
}

// writeTraces scrubs and stamps td and returns it as OTLP JSON with its span count.
func (r *Relay) writeTraces(td ptrace.Traces) ([]byte, int, error) {
	// Read before the scrub takes the command line away, written after it has dropped any such
	// attribute the sender set.
	programs := shellPrograms(td)
	r.stripped.Add(int64(r.scrub.traces(td)))
	for sp, p := range programs {
		sp.Attributes().PutStr(names.AttrShellProgram, p)
	}
	for _, rs := range td.ResourceSpans().All() {
		r.stamp(rs.Resource().Attributes())
	}
	out, err := ptraceotlp.NewExportRequestFromTraces(td).MarshalJSON()
	return out, td.SpanCount(), err
}

func (r *Relay) decodeMetrics(b []byte, js bool) ([]byte, int, error) {
	req := pmetricotlp.NewExportRequest()
	if err := unmarshal(req.UnmarshalJSON, req.UnmarshalProto, b, js); err != nil {
		return nil, 0, err
	}
	r.dropMetrics(req.Metrics(), false)
	r.stripped.Add(int64(r.scrub.metrics(req.Metrics())))
	for _, rm := range req.Metrics().ResourceMetrics().All() {
		r.stamp(rm.Resource().Attributes())
	}
	out, err := req.MarshalJSON()
	return out, req.Metrics().DataPointCount(), err
}

func (r *Relay) decodeLogs(b []byte, js bool) ([]byte, int, error) {
	req := plogotlp.NewExportRequest()
	if err := unmarshal(req.UnmarshalJSON, req.UnmarshalProto, b, js); err != nil {
		return nil, 0, err
	}
	r.dropLogs(req.Logs(), false)
	r.stripped.Add(int64(r.scrub.logs(req.Logs())))
	for _, rl := range req.Logs().ResourceLogs().All() {
		r.stamp(rl.Resource().Attributes())
	}
	out, err := req.MarshalJSON()
	return out, req.Logs().LogRecordCount(), err
}

// shellPrograms is the program named by each Claude Code shell call in td: a claude_code.tool span
// in a Claude Code scope, from its top-level full_command string and nothing else. Every value is on
// ynr's list, which is checked here since no scrub rule covers what is added after the scrub. The
// command is never logged or put in an error.
func shellPrograms(td ptrace.Traces) map[ptrace.Span]string {
	out := map[ptrace.Span]string{}
	for _, rs := range td.ResourceSpans().All() {
		for _, ss := range rs.ScopeSpans().All() {
			if !claudeScope(ss.Scope().Name()) {
				continue
			}
			for _, sp := range ss.Spans().All() {
				if sp.Name() != "claude_code.tool" {
					continue
				}
				if v, ok := sp.Attributes().Get("full_command"); ok && v.Type() == pcommon.ValueTypeStr {
					if p := shellprog.Program(v.Str()); shellprog.Known(p) {
						out[sp] = p
					}
				}
			}
		}
	}
	return out
}

// stamp sets the configured resource attributes on a resource, replacing a vendor's value.
func (r *Relay) stamp(m pcommon.Map) {
	for k, v := range r.cfg.ResourceAttrs {
		m.PutStr(k, v)
	}
}

func unmarshal(fromJSON, fromProto func([]byte) error, b []byte, js bool) error {
	if js {
		return fromJSON(b)
	}
	return fromProto(b)
}

func (r *Relay) handle(decode decoder) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		r.active.Add(1)
		defer r.active.Add(-1)
		if req.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			http.Error(w, "POST only", http.StatusMethodNotAllowed)
			return
		}
		js, ok := contentType(req.Header.Get("Content-Type"))
		if !ok {
			r.malformed.Add(1)
			http.Error(w, "content type must be application/x-protobuf or application/json", http.StatusUnsupportedMediaType)
			return
		}
		if !r.limiter.Allow() {
			r.limited.Add(1)
			w.Header().Set("Retry-After", "1")
			http.Error(w, "rate limited", http.StatusTooManyRequests)
			return
		}
		if req.ContentLength > r.cfg.MaxRequest {
			r.tooLarge.Add(1)
			http.Error(w, "request too large", http.StatusRequestEntityTooLarge)
			return
		}
		// Reserve the most a request may hold once read, so the relay never holds more than
		// MaxMemory however many requests arrive at once. An uncompressed request of known
		// length can hold no more than its length, so many seats' small requests fit together;
		// any other may hold up to MaxRequest.
		reserve := r.cfg.MaxRequest
		if enc := req.Header.Get("Content-Encoding"); req.ContentLength >= 0 && (enc == "" || enc == "identity") {
			reserve = max(req.ContentLength, 1)
		}
		if r.inflight.Add(reserve) > r.cfg.MaxMemory {
			r.inflight.Add(-reserve)
			r.busy.Add(1)
			w.Header().Set("Retry-After", "1")
			http.Error(w, "busy", http.StatusServiceUnavailable)
			return
		}
		defer r.inflight.Add(-reserve)

		body, status := r.read(req)
		if status != 0 {
			http.Error(w, http.StatusText(status), status)
			return
		}
		line, records, err := decode(body, js)
		if err != nil {
			r.malformed.Add(1)
			http.Error(w, "not an OTLP export request", http.StatusBadRequest)
			return
		}
		if records > 0 {
			r.w.WriteRequest(line, records)
		}
		r.accepted.Add(1)
		// An empty Export*ServiceResponse: full success, in the request's encoding.
		if js {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte("{}"))
			return
		}
		w.Header().Set("Content-Type", "application/x-protobuf")
		w.WriteHeader(http.StatusOK)
	}
}

// read reads the body, decompressing gzip, and refuses anything over MaxRequest once
// decompressed. It returns a non-zero status on refusal.
func (r *Relay) read(req *http.Request) ([]byte, int) {
	var body io.Reader = http.MaxBytesReader(nil, req.Body, r.cfg.MaxRequest)
	switch req.Header.Get("Content-Encoding") {
	case "", "identity":
	case "gzip":
		zr, err := gzip.NewReader(body)
		if err != nil {
			r.malformed.Add(1)
			return nil, http.StatusBadRequest
		}
		defer func() { _ = zr.Close() }()
		body = zr
	default:
		r.malformed.Add(1)
		return nil, http.StatusUnsupportedMediaType
	}
	b, err := io.ReadAll(io.LimitReader(body, r.cfg.MaxRequest+1))
	var tooBig *http.MaxBytesError
	switch {
	case errors.As(err, &tooBig), int64(len(b)) > r.cfg.MaxRequest:
		r.tooLarge.Add(1)
		return nil, http.StatusRequestEntityTooLarge
	case err != nil:
		r.malformed.Add(1)
		return nil, http.StatusBadRequest
	}
	return b, 0
}

// contentType reports whether a request is JSON, and whether its type is one OTLP/HTTP uses.
func contentType(v string) (json, ok bool) {
	t, _, err := mime.ParseMediaType(v)
	if err != nil {
		return false, false
	}
	switch t {
	case "application/x-protobuf":
		return false, true
	case "application/json":
		return true, true
	}
	return false, false
}

// listenPort is the port of a listen address such as localhost:4318.
func listenPort(addr string) string {
	_, port, _ := net.SplitHostPort(addr)
	return port
}

// endpointPort is the port of a relay's endpoint URL such as http://127.0.0.1:4318.
func endpointPort(endpoint string) string {
	return listenPort(strings.TrimPrefix(endpoint, "http://"))
}
