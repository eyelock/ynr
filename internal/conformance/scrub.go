package conformance

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/plog/plogotlp"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/pmetric/pmetricotlp"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/collector/pdata/ptrace/ptraceotlp"

	"github.com/eyelock/ynr/internal/relay"
)

// The scrub check (ADR-006 rule 10, "no content"): vendor records carrying the attributes the
// relay must strip are sent through the relay under test, and none of them may reach the spool in
// raw form. It exists because a relay with no scrubber shipped in a sibling's agent image while
// every unit test stayed green (ynr #155).

// scrubDropped are the keys the relay drops outright: they must not appear in the spool at all.
var scrubDropped = []string{
	"cwd", "host.name", "user.email", "tool_input", "tool_parameters", "full_command",
}

// scrubProgram is a shell program name the relay must keep, so a relay that drops every
// bash_argv0 does not pass.
var scrubProgram = regexp.MustCompile(`"key"\s*:\s*"bash_argv0"\s*,\s*"value"\s*:\s*\{\s*"stringValue"\s*:\s*"git"`)

// scrubDerived is the program the relay must derive from the fixture's "cd <secret> && make", so a
// relay that derives nothing does not pass. No other span of the fixture names make.
var scrubDerived = regexp.MustCompile(`"key"\s*:\s*"ynr\.shell\.program"\s*,\s*"value"\s*:\s*\{\s*"stringValue"\s*:\s*"make"`)

// scrubForged is a listed name the fixture sends as ynr.shell.program, which only the relay may
// set and which no span of the fixture derives. It must be sent outside Claude Code's records:
// their allow-list drops the attribute whether or not the relay drops a sender's.
var scrubForged = regexp.MustCompile(`"key"\s*:\s*"ynr\.shell\.program"\s*,\s*"value"\s*:\s*\{\s*"stringValue"\s*:\s*"rm"`)

// scrubContent are the keys that carry content (ynh telemetry spec 5.1.1: prompts and task text,
// tool inputs and outputs, error message text, file paths, process identity), dropped outright too.
var scrubContent = []string{
	"user.full_name", "host.id", "host.ip", "host.mac",
	"process.owner", "process.command", "process.command_line", "process.command_args", "process.executable.path",
	"user_prompt", "prompt_text", "prompt", "response", "llm_request.context",
	"gen_ai.tool.definitions", "gen_ai.prompt", "gen_ai.completion", "gen_ai.input.messages",
	"gen_ai.output.messages", "gen_ai.system_instructions", "request_text", "response_text",
	"task", "task_text", "task_description", "task.description",
	"arguments", "output", "input", "function_args", "gen_ai.tool.call.arguments", "gen_ai.tool.call.result",
	"error", "error.message", "error_message", "exception.message", "exception.stacktrace",
	"file_path", "file.path", "path", "directory", "code.filepath", "code.file.path",
	"code.stacktrace", "process.working_directory",
}

// scrubAccountIDs are the keys the relay replaces by a keyed hash (or drops): the key may stay,
// the raw value must not.
var scrubAccountIDs = []string{"user.id", "user.account_uuid", "user.account_id", "organization.id"}

// emailMark and homeMark start the fixture's email address and home folder entry.
const (
	emailMark = "value-mail-"
	homeMark  = "value-home-"
)

// claudeScopeName is the instrumentation scope of the fixture's Claude Code records.
const claudeScopeName = "com.anthropic.claude_code.conformance"

// RelayStarter starts the relay under test writing into dir, and returns its OTLP/HTTP endpoint
// and a function that stops it after a final flush. The default is ynr's own relay.
type RelayStarter func(dir string) (endpoint string, stop func() error, err error)

// defaultRelay starts the relay compiled into this binary, with an account-id key, as a
// per-launch relay does.
func defaultRelay(dir string) (string, func() error, error) {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return "", nil, err
	}
	keyDir, err := os.MkdirTemp("", "ynr-conformance-key-")
	if err != nil {
		return "", nil, err
	}
	keyFile := filepath.Join(keyDir, "key")
	if err := os.WriteFile(keyFile, key, 0o600); err != nil {
		return "", nil, err
	}
	r, err := relay.New(relay.Config{Dir: dir, Service: "conformance-scrub", Drain: 2 * time.Second, KeyFile: keyFile})
	if err != nil {
		_ = os.RemoveAll(keyDir)
		return "", nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- r.Serve(ctx) }()
	return r.Endpoint(), func() error {
		cancel()
		err := <-done
		_ = os.RemoveAll(keyDir)
		return err
	}, nil
}

// scrubFixture is the vendor records: a span, a metric and a log record, each carrying every
// scrubbed key at the resource, scope and record level, with a value unique to the run so a
// leak is found by value as well as by key. raw maps each account id key to its raw value.
type scrubFixture struct {
	traces  []byte
	metrics []byte
	logs    []byte
	raw     map[string]string
	// unverified and failure are what only a Claude Code record carries: an attribute name that is
	// not verified, and a raw error string. verified is one that must arrive.
	unverified, failure, verified string
	// secret stands for what a command line holds: it must reach no spool line.
	secret string
	// content marks the values of the content keys, the log bodies and the span status messages.
	content string
	// email is a whole email address and homePath a path under the home folder, each sent as the
	// value of keys the relay has no reason to drop by name (ynh telemetry spec 5.1.2).
	email, homePath string
}

func newScrubFixture() (*scrubFixture, error) {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return nil, err
	}
	tag, secret := fmt.Sprintf("%x", b[:6]), fmt.Sprintf("%x", b[6:])
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("no home folder to send a path under: %w", err)
	}
	if home = filepath.Clean(home); !filepath.IsAbs(home) || home == string(filepath.Separator) {
		return nil, fmt.Errorf("no home folder to send a path under: HOME is not an absolute folder below the root")
	}
	f := &scrubFixture{
		raw:        map[string]string{},
		unverified: "unverified-" + tag,
		failure:    "command failed: cat /etc/" + tag,
		verified:   "verified-" + tag,
		secret:     secret,
		content:    "content-" + tag,
		email:      emailMark + tag + "@example.com",
		homePath:   filepath.Join(home, homeMark+tag, "notes.txt"),
	}
	for _, k := range scrubAccountIDs {
		f.raw[k] = "scrub-" + tag + "-" + strings.NewReplacer(".", "-", "_", "-").Replace(k)
	}
	leaky := func(m pcommon.Map) {
		for _, k := range scrubContent {
			m.PutStr(k, f.content)
		}
		m.PutStr("cwd", "/work/"+tag+"/project")
		m.PutStr("host.name", "host-"+tag)
		m.PutStr("user.email", "person-"+tag+"@example.com")
		m.PutStr("tool_input", `{"command":"cat /etc/`+tag+`"}`)
		m.PutStr("tool_parameters", `{"bash_command":"`+secret+`","full_command":"`+secret+` x"}`)
		for _, k := range scrubAccountIDs {
			m.PutStr(k, f.raw[k])
		}
		m.PutStr("ynr.shell.program", "rm") // only the relay sets it, so a listed word goes too
		m.PutStr("tool_name", "Bash")       // not scrubbed: proves the fixture reached the spool
		// Values the relay must drop whatever the key, on their own, in a map and in a list.
		m.PutStr("scrub.contact", f.email)
		m.PutStr("scrub.location", f.homePath)
		nested := m.PutEmptyMap("scrub.nested")
		nested.PutStr("contact", f.email)
		nested.PutStr("location", f.homePath)
		m.PutEmptySlice("scrub.contacts").AppendEmpty().SetStr(f.email)
		m.PutEmptySlice("scrub.locations").AppendEmpty().SetStr(f.homePath)
	}
	claude := func(m pcommon.Map) {
		leaky(m)
		m.PutStr("ynr_unverified_attribute", f.unverified)
		m.PutStr("error", f.failure)
		m.PutStr("tool_use_id", f.verified)
		m.PutStr("full_command", secret+" --token x")
		// Names on Claude Code's verified list, so only the value rule can drop these.
		m.PutStr("decision_source", f.email)
		m.PutStr("source", f.homePath)
	}
	// forgedSecret is a vendor map whose forged ynr.shell.program is not a listed word.
	forgedSecret := func(m pcommon.Map) {
		leaky(m)
		m.PutStr("ynr.shell.program", secret)
	}
	td := ptrace.NewTraces()
	rs := td.ResourceSpans().AppendEmpty()
	leaky(rs.Resource().Attributes())
	rs.Resource().Attributes().PutStr("service.name", "vendor-fixture")
	ss := rs.ScopeSpans().AppendEmpty()
	sp := ss.Spans().AppendEmpty()
	sp.SetName("vendor.tool")
	sp.SetTraceID([16]byte{1})
	sp.SetSpanID([8]byte{2})
	sp.Status().SetCode(ptrace.StatusCodeError)
	sp.Status().SetMessage(f.content)
	leaky(ss.Scope().Attributes())
	leaky(sp.Attributes())
	forgedSecret(sp.Events().AppendEmpty().Attributes())
	forgedSecret(sp.Links().AppendEmpty().Attributes())
	cs := rs.ScopeSpans().AppendEmpty()
	cs.Scope().SetName(claudeScopeName)
	csp := cs.Spans().AppendEmpty()
	csp.SetName("claude_code.tool.execution")
	csp.SetTraceID([16]byte{1})
	csp.SetSpanID([8]byte{3})
	csp.Status().SetCode(ptrace.StatusCodeError)
	csp.Status().SetMessage(f.failure)
	claude(csp.Attributes())
	csp.Attributes().PutStr("bash_argv0", secret)
	ev := csp.Events().AppendEmpty().Attributes()
	claude(ev)
	ev.PutStr("bash_argv0", "/work/"+secret+"/git")
	// The command line wherever the relay reads it for a program name: the secret as the program,
	// after a cd, as a path, as an assignment's value and as an argument.
	for i, command := range []string{
		secret + " --token x",
		"cd /work && " + secret,
		"cd " + secret + " && make",
		"./" + secret,
		"/work/" + secret + "/git status",
		"TOKEN=" + secret + " curl example.com",
		"TOKEN=" + secret + " && curl example.com",
		"curl -H " + secret,
	} {
		tool := cs.Spans().AppendEmpty()
		tool.SetName("claude_code.tool")
		tool.SetTraceID([16]byte{1})
		tool.SetSpanID([8]byte{4, byte(i)})
		tool.Attributes().PutStr("tool_name", "Bash")
		tool.Attributes().PutStr("bash_argv0", "cd")
		tool.Attributes().PutStr("full_command", command)
	}
	if f.traces, err = ptraceotlp.NewExportRequestFromTraces(td).MarshalProto(); err != nil {
		return nil, err
	}
	md := pmetric.NewMetrics()
	rm := md.ResourceMetrics().AppendEmpty()
	leaky(rm.Resource().Attributes())
	rm.Resource().Attributes().PutStr("service.name", "vendor-fixture")
	m := rm.ScopeMetrics().AppendEmpty().Metrics().AppendEmpty()
	m.SetName("vendor.tokens")
	dp := m.SetEmptySum().DataPoints().AppendEmpty()
	leaky(dp.Attributes())
	forgedSecret(dp.Exemplars().AppendEmpty().FilteredAttributes())
	cm := rm.ScopeMetrics().AppendEmpty()
	cm.Scope().SetName(claudeScopeName)
	c := cm.Metrics().AppendEmpty()
	c.SetName("claude_code.token.usage")
	cdp := c.SetEmptySum().DataPoints().AppendEmpty().Attributes()
	claude(cdp)
	cdp.PutStr("bash_argv0", "TOKEN="+secret)
	if f.metrics, err = pmetricotlp.NewExportRequestFromMetrics(md).MarshalProto(); err != nil {
		return nil, err
	}
	ld := plog.NewLogs()
	rl := ld.ResourceLogs().AppendEmpty()
	leaky(rl.Resource().Attributes())
	rl.Resource().Attributes().PutStr("service.name", "vendor-fixture")
	lr := rl.ScopeLogs().AppendEmpty().LogRecords().AppendEmpty()
	lr.SetEventName("vendor.tool_result")
	leaky(lr.Attributes())
	lr.Body().SetStr(f.content)
	cl := rl.ScopeLogs().AppendEmpty()
	cl.Scope().SetName(claudeScopeName)
	clr := cl.LogRecords().AppendEmpty()
	clr.SetEventName("claude_code.tool_result")
	claude(clr.Attributes())
	clr.Attributes().PutStr("bash_argv0", "git")
	if f.logs, err = plogotlp.NewExportRequestFromLogs(ld).MarshalProto(); err != nil {
		return nil, err
	}
	return f, nil
}

// send posts the fixture to a relay's endpoint.
func (f *scrubFixture) send(ctx context.Context, endpoint string) error {
	for path, body := range map[string][]byte{"/v1/traces": f.traces, "/v1/metrics": f.metrics, "/v1/logs": f.logs} {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(endpoint, "/")+path, bytes.NewReader(body))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/x-protobuf")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return err
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("the relay refused the fixture's %s: HTTP %d", path, resp.StatusCode)
		}
	}
	return nil
}

// leaks lists what the spool lines hold that the relay should have removed: a dropped key, an
// account id's raw value, an email address or a home path under any key, or a Claude Code record's unverified attribute or raw error string. It also reports a fixture that never arrived, so an empty spool is not a pass.
func (f *scrubFixture) leaks(lines [][]byte) []string {
	var out []string
	arrived, claude, program, derived := 0, 0, false, false
	for i, l := range lines {
		program = program || scrubProgram.Match(l)
		derived = derived || scrubDerived.Match(l)
		if scrubForged.Match(l) {
			out = append(out, fmt.Sprintf("line %d keeps a sender's ynr.shell.program", i+1))
		}
		if bytes.Contains(l, []byte(f.secret)) {
			out = append(out, fmt.Sprintf("line %d keeps part of a command line", i+1))
		}
		if bytes.Contains(l, []byte(f.verified)) {
			claude++
		}
		if bytes.Contains(l, []byte(f.unverified)) {
			out = append(out, fmt.Sprintf("line %d keeps an unverified Claude Code attribute", i+1))
		}
		if bytes.Contains(l, []byte(f.failure)) {
			out = append(out, fmt.Sprintf("line %d keeps a raw Claude Code error string", i+1))
		}
		if bytes.Contains(l, []byte(`"Bash"`)) {
			arrived++
		}
		if bytes.Contains(l, []byte(f.content)) {
			out = append(out, fmt.Sprintf("line %d keeps content (an attribute, a log body or a status message)", i+1))
		}
		// Found by the run's own mark, which reads the same however JSON escapes the path.
		if bytes.Contains(l, []byte(strings.TrimSuffix(f.email, "@example.com"))) {
			out = append(out, fmt.Sprintf("line %d keeps an email address sent as a value", i+1))
		}
		if bytes.Contains(l, []byte(filepath.Base(filepath.Dir(f.homePath)))) {
			out = append(out, fmt.Sprintf("line %d keeps a path under the home folder sent as a value", i+1))
		}
		for _, k := range append(scrubContent, scrubDropped...) {
			if regexp.MustCompile(`"key"\s*:\s*"` + regexp.QuoteMeta(k) + `"`).Match(l) {
				out = append(out, fmt.Sprintf("line %d keeps the key %s", i+1, k))
			}
		}
		for _, k := range scrubAccountIDs {
			if bytes.Contains(l, []byte(f.raw[k])) {
				out = append(out, fmt.Sprintf("line %d keeps the raw value of %s", i+1, k))
			}
		}
	}
	if arrived < 3 {
		out = append(out, fmt.Sprintf("only %d of the fixture's 3 signals reached the spool: the relay wrote nothing to check", arrived))
	}
	if claude < 3 {
		out = append(out, fmt.Sprintf("only %d of the fixture's 3 Claude Code signals reached the spool with a verified attribute", claude))
	}
	if !program {
		out = append(out, "the listed program name (bash_argv0 git) did not reach the spool")
	}
	if !derived {
		out = append(out, "the program of a command line (ynr.shell.program make) did not reach the spool")
	}
	sort.Strings(out)
	return out
}

// scrubResult is what the scrub check found, once per run.
type scrubResult struct {
	leaks []string
	err   error
	lines int
}

// runScrub sends the fixture through the relay under test and reads what it wrote.
func runScrub(ctx context.Context, root string, start RelayStarter) scrubResult {
	if start == nil {
		start = defaultRelay
	}
	f, err := newScrubFixture()
	if err != nil {
		return scrubResult{err: err}
	}
	spool := filepath.Join(root, "scrub")
	dir := filepath.Join(spool, "services", "scrub")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return scrubResult{err: err}
	}
	endpoint, stop, err := start(dir)
	if err != nil {
		return scrubResult{err: err}
	}
	sendErr := f.send(ctx, endpoint)
	if err := stop(); err != nil && sendErr == nil {
		sendErr = err
	}
	if sendErr != nil {
		return scrubResult{err: sendErr}
	}
	c, err := readCapture(spool)
	if err != nil {
		return scrubResult{err: err}
	}
	return scrubResult{leaks: f.leaks(c.Lines), lines: len(c.Lines)}
}

// ScrubAgainst runs the scrub check against a relay already running on endpoint, writing to
// spoolDir, and returns what leaked. It lets a pinned relay of any version be checked.
func ScrubAgainst(ctx context.Context, endpoint, spoolDir string) ([]string, error) {
	f, err := newScrubFixture()
	if err != nil {
		return nil, err
	}
	if err := f.send(ctx, endpoint); err != nil {
		return nil, err
	}
	time.Sleep(3 * time.Second) // the relay flushes its spool on an interval
	c, err := readCapture(spoolDir)
	if err != nil {
		return nil, err
	}
	return f.leaks(c.Lines), nil
}

// scrub is the check, reported under rule 10.
func (k *checker) scrub() {
	const name = "scrubbed keys stay out of the spool"
	switch {
	case k.scrubbed.err != nil:
		k.fail(10, name, "the scrub fixture could not be run: "+k.scrubbed.err.Error())
	case len(k.scrubbed.leaks) > 0:
		k.fail(10, name, fmt.Sprintf("%d scrubbed value(s) reached the spool through the relay", len(k.scrubbed.leaks)), k.scrubbed.leaks...)
	default:
		k.pass(10, name, fmt.Sprintf("a fixture carrying cwd, host.name, user.email, tool_input, tool_parameters, content (prompts, tool input and output, error text, file paths, log bodies, status messages), the four account ids, a whole email address and a path under the home folder as the values of other keys, and a forged ynr.shell.program, and Claude Code records carrying an unverified attribute, a raw error string, command lines and unlisted program names, went through the relay: %d spool lines, none holding them raw, a listed program name kept and one derived from a command line", k.scrubbed.lines))
	}
}
