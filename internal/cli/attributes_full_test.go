//go:build full

package cli

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/plog/plogotlp"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/pmetric/pmetricotlp"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/collector/pdata/ptrace/ptraceotlp"

	"github.com/eyelock/ynr/internal/relay"
	"github.com/eyelock/ynr/internal/store"
)

// TestAttributeQueriesShowNothingTheRelayStrips: vendor records carrying every stripped name, an
// email address, a home folder path and account ids go through ynr relay into a spool. Neither
// attribute query shows any of them, reading that spool or a store holding its lines.
func TestAttributeQueriesShowNothingTheRelayStrips(t *testing.T) {
	const home, secret = "/Users/someone", "LEAKED"
	leaky := func(m pcommon.Map) {
		for _, n := range relay.Stripped {
			m.PutStr(n, secret+" "+n)
		}
		for _, n := range relay.AccountIDs {
			m.PutStr(n, secret+" "+n)
		}
		m.PutStr("some.contact", secret+"@example.com")
		m.PutStr("some.file", home+"/"+secret)
		nested := m.PutEmptyMap("some.ctx")
		nested.PutStr("cwd", secret)
		m.PutStr("keep.me", "kept")
		m.PutStr("ynh.session.id", "abc")
	}
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "local"), 0o700); err != nil {
		t.Fatal(err)
	}
	r, err := relay.New(relay.Config{Dir: filepath.Join(root, "local"), Listen: "127.0.0.1:0", Service: "relay", Instance: "1", Home: home})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- r.Serve(ctx) }()
	at := pcommon.NewTimestampFromTime(time.Now().Add(-time.Minute))
	post := func(path string, body []byte, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.Post(r.Endpoint()+path, "application/x-protobuf", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s: %d", path, resp.StatusCode)
		}
	}

	td := ptrace.NewTraces()
	rs := td.ResourceSpans().AppendEmpty()
	leaky(rs.Resource().Attributes())
	ss := rs.ScopeSpans().AppendEmpty()
	leaky(ss.Scope().Attributes())
	sp := ss.Spans().AppendEmpty()
	sp.SetName("claude_code.tool")
	sp.SetTraceID([16]byte{1})
	sp.SetSpanID([8]byte{2})
	sp.SetStartTimestamp(at)
	sp.SetEndTimestamp(at)
	leaky(sp.Attributes())
	leaky(sp.Events().AppendEmpty().Attributes())
	b, err := ptraceotlp.NewExportRequestFromTraces(td).MarshalProto()
	post("/v1/traces", b, err)

	ld := plog.NewLogs()
	rl := ld.ResourceLogs().AppendEmpty()
	leaky(rl.Resource().Attributes())
	lr := rl.ScopeLogs().AppendEmpty().LogRecords().AppendEmpty()
	lr.SetEventName("claude_code.tool_result")
	lr.SetTimestamp(at)
	leaky(lr.Attributes())
	b, err = plogotlp.NewExportRequestFromLogs(ld).MarshalProto()
	post("/v1/logs", b, err)

	md := pmetric.NewMetrics()
	rm := md.ResourceMetrics().AppendEmpty()
	leaky(rm.Resource().Attributes())
	m := rm.ScopeMetrics().AppendEmpty().Metrics().AppendEmpty()
	m.SetName("claude_code.token.usage")
	dp := m.SetEmptySum().DataPoints().AppendEmpty()
	dp.SetTimestamp(at)
	leaky(dp.Attributes())
	b, err = pmetricotlp.NewExportRequestFromMetrics(md).MarshalProto()
	post("/v1/metrics", b, err)

	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	t.Setenv("YNR_STORE", "")
	t.Setenv("YNR_CENTRAL_STATE", t.TempDir())
	check := func(rows int, args ...string) {
		t.Helper()
		for _, format := range []string{"json", "text"} {
			code, out, errs := run(append(append([]string{"query"}, args...), "--format", format)...)
			if code != ExitOK || strings.Count(out, "claude_code.") < rows || !strings.Contains(out, `"keep.me":"kept"`) {
				t.Fatalf("%v = %d %q %q", args, code, out, errs)
			}
			if strings.Contains(out, secret) {
				t.Errorf("%v shows a stripped value: %s", args, out)
			}
		}
	}
	empty := store.FolderURL(t.TempDir())
	const span = "01000000000000000000000000000000/0200000000000000"
	t.Setenv("YNR_STORE", empty)
	check(3, "session-attributes", "abc", "--spool", root)
	check(1, "span-attributes", span, "--spool", root)
	t.Setenv("YNR_STORE", "")

	// The same lines, shipped to a store and read from it alone.
	dir := t.TempDir()
	s, err := store.Open(store.FolderURL(dir))
	if err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob(filepath.Join(root, "local", "*.jsonl"))
	if err != nil || len(files) == 0 {
		t.Fatalf("spool files = %v, %v", files, err)
	}
	lines := map[string][]string{}
	for _, f := range files {
		in, err := os.Open(f)
		if err != nil {
			t.Fatal(err)
		}
		sc := bufio.NewScanner(in)
		for sc.Scan() {
			for signal, key := range map[string]string{store.Traces: "resourceSpans", store.Logs: "resourceLogs", store.Metrics: "resourceMetrics"} {
				if strings.HasPrefix(sc.Text(), `{"`+key) {
					lines[signal] = append(lines[signal], sc.Text())
				}
			}
		}
		_ = in.Close()
	}
	now := time.Now().UTC()
	for signal, l := range lines {
		var buf bytes.Buffer
		zw := gzip.NewWriter(&buf)
		_, _ = zw.Write([]byte(strings.Join(l, "\n") + "\n"))
		_ = zw.Close()
		if err := s.Put(context.Background(), store.BatchKey(signal, now, "laptop", store.NewULID(now), "local.a", 0, 1), buf.Bytes()); err != nil {
			t.Fatal(err)
		}
	}
	check(3, "session-attributes", "abc", "--store", store.FolderURL(dir))
	check(1, "span-attributes", span, "--store", store.FolderURL(dir))
}
