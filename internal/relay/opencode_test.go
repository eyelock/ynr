package relay

import (
	"bufio"
	"encoding/json"
	"math"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/plog/plogotlp"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/pmetric/pmetricotlp"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/collector/pdata/ptrace/ptraceotlp"
)

// testdata/opencode-run.jsonl is an OpenCode 2.5.1 run (one JSON export request a line), cut down
// and cleaned: a rate-limited model call, its retry, a tool call and a second model call. Its
// prompt is openCodeMarker and its home folder openCodeHome, both made up.
const (
	openCodeMarker = "MARKERPROMPT771"
	openCodeHome   = "/home/marker771"
)

type export struct {
	Path string          `json:"path"`
	Body json.RawMessage `json:"body"`
}

func openCodeRun(t *testing.T) []export {
	t.Helper()
	f, err := os.Open("testdata/opencode-run.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	var out []export
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		var e export
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			t.Fatal(err)
		}
		out = append(out, e)
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func send(t *testing.T, url, ctype string, body []byte) {
	t.Helper()
	if resp := post(t, url, ctype, body, false); resp.StatusCode != http.StatusOK {
		t.Fatalf("POST %s: %s", url, resp.Status)
	}
}

// spooledSpans returns every span in the spool with its resource's attributes.
func spooledSpans(t *testing.T, lines []string) (spans []ptrace.Span, resources []map[string]any) {
	t.Helper()
	for _, l := range lines {
		if !strings.Contains(l, `"resourceSpans"`) {
			continue
		}
		req := ptraceotlp.NewExportRequest()
		if err := req.UnmarshalJSON([]byte(l)); err != nil {
			t.Fatal(err)
		}
		for _, rs := range req.Traces().ResourceSpans().All() {
			for _, ss := range rs.ScopeSpans().All() {
				for _, sp := range ss.Spans().All() {
					spans = append(spans, sp)
					resources = append(resources, rs.Resource().Attributes().AsRaw())
				}
			}
		}
	}
	return spans, resources
}

func keys(m map[string]any) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func TestRelay_OpenCodeKeepsOnlyTheModelCall(t *testing.T) {
	run := openCodeRun(t)
	var raw strings.Builder
	for _, e := range run {
		raw.Write(e.Body)
	}
	for _, leak := range []string{openCodeMarker, openCodeHome, "LLM.stream", "exception"} {
		if !strings.Contains(raw.String(), leak) {
			t.Fatalf("the fixture no longer holds %q, so the test proves nothing about it", leak)
		}
	}
	for _, prefix := range []string{"/opencode", ""} {
		t.Run("path "+prefix+"/v1", func(t *testing.T) {
			dir := t.TempDir()
			// Home is not the fixture's, so only the allow-list can keep its path out.
			r, stop := start(t, Config{Dir: dir, Home: "/nowhere"})
			for _, e := range run {
				send(t, r.Endpoint()+prefix+e.Path, "application/json", e.Body)
			}
			stop()

			lines := spoolLines(t, dir)
			all := strings.Join(lines, "\n")
			for _, leak := range []string{openCodeMarker, openCodeHome, "marker771", "exception", "Rate limit", "LLM.stream", "resourceLogs"} {
				if strings.Contains(all, leak) {
					t.Errorf("the spool holds %q", leak)
				}
			}
			spans, resources := spooledSpans(t, lines)
			if len(spans) != 3 {
				t.Fatalf("spooled %d spans, want the 3 model calls", len(spans))
			}
			var in, out int64
			var cost float64
			for i, sp := range spans {
				if sp.Name() != openCodeModelCall {
					t.Errorf("span %q", sp.Name())
				}
				if !sp.ParentSpanID().IsEmpty() {
					t.Errorf("span %s keeps a parent that is not in the spool", sp.SpanID())
				}
				if sp.TraceID().IsEmpty() || sp.SpanID().IsEmpty() || sp.EndTimestamp() <= sp.StartTimestamp() {
					t.Errorf("span %d lost its ids or times", i)
				}
				a := sp.Attributes()
				for k := range a.All() {
					if !openCodeSpanAttrs[k] {
						t.Errorf("span attribute %q is not on the list", k)
					}
				}
				for _, k := range []string{"session.id", "gen_ai.provider.name", "gen_ai.request.model", "gen_ai.agent.name"} {
					if _, ok := a.Get(k); !ok {
						t.Errorf("span %d has no %s", i, k)
					}
				}
				if v, ok := a.Get("gen_ai.usage.input_tokens"); ok {
					in += v.Int()
				}
				if v, ok := a.Get("gen_ai.usage.output_tokens"); ok {
					out += v.Int()
				}
				if v, ok := a.Get("opencode.usage.cost_usd"); ok {
					cost += v.Double()
				}
				want := []string{"service.name", "service.version", "ynh.label.wheelhouse", "ynh.session.id"}
				if got := keys(resources[i]); !slices.Equal(got, want) {
					t.Errorf("resource attributes %v, want %v", got, want)
				}
			}
			// The rate-limited attempt has no usage; the two answered calls have.
			if in != 2000 || out != 100 || math.Abs(cost-0.0075) > 1e-9 {
				t.Errorf("tokens %d in, %d out, cost %v", in, out, cost)
			}
			if st := r.Stats(); st.OpenCodeDropped == 0 || st.Accepted != int64(len(run)) {
				t.Errorf("stats: %d dropped, %d accepted of %d", st.OpenCodeDropped, st.Accepted, len(run))
			}
		})
	}
}

// Logs and metrics are answered and counted, never written; on the ordinary paths, another
// service's records in the same request are kept.
func TestRelay_OpenCodeLogsAndMetricsAreDropped(t *testing.T) {
	logs := func(service string) []byte {
		ld := plog.NewLogs()
		for _, s := range []string{service, "other"} {
			rl := ld.ResourceLogs().AppendEmpty()
			rl.Resource().Attributes().PutStr("service.name", s)
			rl.ScopeLogs().AppendEmpty().LogRecords().AppendEmpty().Body().SetStr("from-" + s)
		}
		b, err := plogotlp.NewExportRequestFromLogs(ld).MarshalProto()
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	metrics := func(service string) []byte {
		md := pmetric.NewMetrics()
		for _, s := range []string{service, "other"} {
			rm := md.ResourceMetrics().AppendEmpty()
			rm.Resource().Attributes().PutStr("service.name", s)
			m := rm.ScopeMetrics().AppendEmpty().Metrics().AppendEmpty()
			m.SetName("from-" + s)
			m.SetEmptyGauge().DataPoints().AppendEmpty().SetIntValue(1)
		}
		b, err := pmetricotlp.NewExportRequestFromMetrics(md).MarshalProto()
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	for _, tc := range []struct {
		prefix, service string
		keepsOther      bool
		dropped         int64
	}{
		// Everything on OpenCode's own path goes, whatever it calls itself.
		{"/opencode", "renamed", false, 4},
		{"", "opencode", true, 2},
	} {
		t.Run(tc.service, func(t *testing.T) {
			dir := t.TempDir()
			r, stop := start(t, Config{Dir: dir})
			send(t, r.Endpoint()+tc.prefix+"/v1/logs", "application/x-protobuf", logs(tc.service))
			send(t, r.Endpoint()+tc.prefix+"/v1/metrics", "application/x-protobuf", metrics(tc.service))
			stop()
			var all string
			if tc.keepsOther {
				all = strings.Join(spoolLines(t, dir), "\n")
				if !strings.Contains(all, "from-other") {
					t.Error("another service's records were dropped")
				}
			} else if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
				t.Errorf("spool folder holds %d files (%v), want none", len(entries), err)
			}
			if strings.Contains(all, "from-"+tc.service) {
				t.Error("OpenCode's records reached the spool")
			}
			if got := r.Stats().OpenCodeDropped; got != tc.dropped {
				t.Errorf("dropped %d, want %d", got, tc.dropped)
			}
		})
	}
}

// An allowed name cannot carry a structure, and nothing but the listed fields is copied.
func TestRelay_OpenCodeModelCallIsBuiltAfresh(t *testing.T) {
	td := ptrace.NewTraces()
	rs := td.ResourceSpans().AppendEmpty()
	rs.Resource().Attributes().PutStr("service.name", "opencode")
	rs.Resource().Attributes().PutStr("directory", "resource-secret")
	ss := rs.ScopeSpans().AppendEmpty()
	ss.Scope().Attributes().PutStr("x", "scope-secret")
	sp := ss.Spans().AppendEmpty()
	sp.SetName(openCodeModelCall)
	sp.TraceState().FromRaw("k=state-secret")
	sp.Status().SetCode(ptrace.StatusCodeError)
	sp.Status().SetMessage("status-secret")
	sp.Events().AppendEmpty().SetName("event-secret")
	sp.Links().AppendEmpty().Attributes().PutStr("x", "link-secret")
	sp.Attributes().PutEmptyMap("gen_ai.agent.name").PutStr("x", "map-secret")
	sp.Attributes().PutEmptySlice("gen_ai.response.finish_reasons").AppendEmpty().SetEmptyMap().PutStr("x", "slice-secret")
	sp.Attributes().PutStr("error.type", "other-secret")
	sp.Attributes().PutStr("session.id", "ses_1")
	body, err := ptraceotlp.NewExportRequestFromTraces(td).MarshalProto()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	r, stop := start(t, Config{Dir: dir})
	send(t, r.Endpoint()+"/v1/traces", "application/x-protobuf", body)
	stop()
	lines := spoolLines(t, dir)
	if all := strings.Join(lines, "\n"); strings.Contains(all, "secret") {
		t.Errorf("the spool holds content: %s", all)
	}
	spans, _ := spooledSpans(t, lines)
	if len(spans) != 1 || spans[0].Status().Code() != ptrace.StatusCodeError {
		t.Fatalf("spans = %d, want one with its status code", len(spans))
	}
	if v, ok := spans[0].Attributes().Get("session.id"); !ok || v.Type() != pcommon.ValueTypeStr {
		t.Error("session.id was not kept")
	}
}
