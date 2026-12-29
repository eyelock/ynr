package relay

import (
	"strings"
	"testing"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/plog/plogotlp"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/pmetric/pmetricotlp"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/collector/pdata/ptrace/ptraceotlp"

	"github.com/eyelock/ynr/internal/names"
)

const claudeTracing = "com.anthropic.claude_code.tracing"

// TestRelay_DerivesShellProgram: only a claude_code.tool span in a Claude Code scope gets the
// program its full_command names, and the command itself never reaches the spool.
func TestRelay_DerivesShellProgram(t *testing.T) {
	spans := []struct {
		scope, name string
		command     any
		want        string
	}{
		{claudeTracing, "claude_code.tool", "cd x && make", "make"},
		{claudeTracing, "claude_code.tool", "ynm recall --tags zzsecret", "ynm"},
		{claudeTracing, "claude_code.tool", "termq open zzsecret", "termq"},
		{claudeTracing, "claude_code.tool", "cd zzsecret", "cd"},
		{claudeTracing, "claude_code.tool", "zzsecret make", ""},
		{claudeTracing, "claude_code.tool", "cd x && $(zzsecret)", ""},
		{claudeTracing, "claude_code.tool.execution", "make zzsecret", ""},
		{claudeTracing, "claude_code.llm_request", "make zzsecret", ""},
		{"codex", "claude_code.tool", "make zzsecret", ""},
		{claudeTracing, "claude_code.tool", []any{"make zzsecret"}, ""},
		{claudeTracing, "claude_code.tool", map[string]any{"full_command": "make zzsecret"}, ""},
		{claudeTracing, "claude_code.tool", int64(7), ""},
		{claudeTracing, "claude_code.tool", nil, ""},
	}
	td := ptrace.NewTraces()
	for i, c := range spans {
		ss := td.ResourceSpans().AppendEmpty().ScopeSpans().AppendEmpty()
		ss.Scope().SetName(c.scope)
		sp := ss.Spans().AppendEmpty()
		sp.SetName(c.name)
		sp.SetSpanID([8]byte{byte(i + 1)})
		if c.command != nil {
			if err := sp.Attributes().PutEmpty("full_command").FromRaw(c.command); err != nil {
				t.Fatal(err)
			}
		}
		// The details that carry the command elsewhere are not read.
		sp.Attributes().PutStr("tool_input", `{"command":"make zzsecret"}`)
		sp.Attributes().PutStr("tool_parameters", `{"full_command":"make zzsecret"}`)
		sp.Events().AppendEmpty().Attributes().PutStr("full_command", "make zzsecret")
	}
	body, err := ptraceotlp.NewExportRequestFromTraces(td).MarshalProto()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	r, stop := start(t, Config{Dir: dir})
	if resp := post(t, r.Endpoint()+"/v1/traces", "application/x-protobuf", body, false); resp.StatusCode != 200 {
		t.Fatalf("traces: %d", resp.StatusCode)
	}
	stop()
	lines := spoolLines(t, dir)
	if len(lines) != 1 || strings.Contains(lines[0], "zzsecret") {
		t.Fatalf("spool = %v", lines)
	}
	out := ptraceotlp.NewExportRequest()
	if err := out.UnmarshalJSON([]byte(lines[0])); err != nil {
		t.Fatal(err)
	}
	for i, c := range spans {
		sp := out.Traces().ResourceSpans().At(i).ScopeSpans().At(0).Spans().At(0)
		got := ""
		if v, ok := sp.Attributes().Get(names.AttrShellProgram); ok {
			got = v.Str()
		}
		if got != c.want {
			t.Errorf("%s %s %v: program = %q, want %q", c.scope, c.name, c.command, got, c.want)
		}
		if _, ok := sp.Events().At(0).Attributes().Get(names.AttrShellProgram); ok {
			t.Errorf("span %d: the program is on an event", i)
		}
	}
}

// TestRelay_DropsIncomingShellProgram: only the relay sets ynr.shell.program, so a sender's goes,
// whatever its value, from every attribute map of every vendor.
func TestRelay_DropsIncomingShellProgram(t *testing.T) {
	values := []any{"make", "rm", "zzsecret", int64(1), []any{"make"}}
	for _, v := range values {
		forge := func(m pcommon.Map) {
			if err := m.PutEmpty(names.AttrShellProgram).FromRaw(v); err != nil {
				t.Fatal(err)
			}
			if err := m.PutEmptyMap("nested").PutEmpty(names.AttrShellProgram).FromRaw(v); err != nil {
				t.Fatal(err)
			}
		}
		td, ld, md := ptrace.NewTraces(), plog.NewLogs(), pmetric.NewMetrics()
		for _, scope := range []string{"codex", claudeTracing} {
			rs := td.ResourceSpans().AppendEmpty()
			forge(rs.Resource().Attributes())
			ss := rs.ScopeSpans().AppendEmpty()
			ss.Scope().SetName(scope)
			forge(ss.Scope().Attributes())
			sp := ss.Spans().AppendEmpty()
			sp.SetName("claude_code.tool")
			forge(sp.Attributes())
			forge(sp.Events().AppendEmpty().Attributes())
			forge(sp.Links().AppendEmpty().Attributes())

			rl := ld.ResourceLogs().AppendEmpty()
			forge(rl.Resource().Attributes())
			sl := rl.ScopeLogs().AppendEmpty()
			sl.Scope().SetName(scope)
			forge(sl.Scope().Attributes())
			forge(sl.LogRecords().AppendEmpty().Attributes())

			rm := md.ResourceMetrics().AppendEmpty()
			forge(rm.Resource().Attributes())
			sm := rm.ScopeMetrics().AppendEmpty()
			sm.Scope().SetName(scope)
			forge(sm.Scope().Attributes())
			m := sm.Metrics().AppendEmpty()
			m.SetName("tokens")
			forge(m.Metadata())
			dp := m.SetEmptySum().DataPoints().AppendEmpty()
			forge(dp.Attributes())
			forge(dp.Exemplars().AppendEmpty().FilteredAttributes())
		}
		tb, _ := ptraceotlp.NewExportRequestFromTraces(td).MarshalProto()
		lb, _ := plogotlp.NewExportRequestFromLogs(ld).MarshalProto()
		mb, _ := pmetricotlp.NewExportRequestFromMetrics(md).MarshalProto()
		dir := t.TempDir()
		r, stop := start(t, Config{Dir: dir})
		for path, b := range map[string][]byte{"/v1/traces": tb, "/v1/logs": lb, "/v1/metrics": mb} {
			if resp := post(t, r.Endpoint()+path, "application/x-protobuf", b, false); resp.StatusCode != 200 {
				t.Fatalf("%s: %d", path, resp.StatusCode)
			}
		}
		stop()
		lines := spoolLines(t, dir)
		if len(lines) != 3 {
			t.Fatalf("lines = %d, want 3", len(lines))
		}
		for _, l := range lines {
			if strings.Contains(l, names.AttrShellProgram) {
				t.Errorf("%v: a sender's %s reached the spool: %s", v, names.AttrShellProgram, l)
			}
		}
	}
}
