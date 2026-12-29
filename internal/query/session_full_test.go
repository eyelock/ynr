//go:build full

package query

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/eyelock/ynr/internal/store"
)

// capturedID is the session of testdata/claude-code-session.jsonl: what Claude Code 2.1.357 sent
// through ynr relay, with OTEL_LOG_TOOL_DETAILS=1, for one run that used a skill, a custom
// subagent, a shell command and one that failed. Trimmed to the spans and events about tools and
// requests, with request and tool-call ids renumbered. The relay of that day stripped bash_argv0, so
// it was added by hand to three spans: git on the first Bash call's tool and execution spans, and an
// unlisted value, as an older relay could have stored, on the failed call's tool span.
const capturedID = "0000000000000000000000000000ca93"

// claudeCapture is the captured run in a store, and a window that holds it.
func claudeCapture(t *testing.T) (store.Reader, Params) {
	t.Helper()
	r := openStore(t)
	f, err := os.Open("testdata/claude-code-session.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	var traces, logs [][]byte
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		line := []byte(sc.Text())
		if strings.HasPrefix(sc.Text(), `{"resourceSpans"`) {
			traces = append(traces, line)
		} else {
			logs = append(logs, line)
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	at := time.Unix(0, 1798044041246000000).UTC()
	ship(t, r, store.Traces, at, "local.a", traces...)
	ship(t, r, store.Logs, at, "local.a", logs...)
	return r, Params{Arg: capturedID, Since: at.Add(-time.Hour), Until: at.Add(time.Hour)}
}

// records is each row of an answer by column name.
func records(res *Result) []map[string]any {
	out := make([]map[string]any, 0, len(res.Rows))
	for _, row := range res.Rows {
		m := map[string]any{}
		for i, c := range res.Columns {
			m[c] = row[i]
		}
		out = append(out, m)
	}
	return out
}

// Each request is a span and an event: its figures are on one of them only, so the rows add up to
// the sessions total, and that row names the skill and subagent that only the event records.
func TestSessionCountsEachRequestOnce(t *testing.T) {
	r, p := claudeCapture(t)
	total := bySession(run(t, r, "sessions", Params{Since: p.Since, Until: p.Until}))[capturedID]
	sum := map[string]float64{}
	counted := map[any]int{}
	var priced []map[string]any
	for _, m := range records(run(t, r, "session", p)) {
		for _, c := range []string{"input_tokens", "output_tokens", "cost_usd"} {
			switch v := m[c].(type) {
			case int64:
				sum[c] += float64(v)
			case float64:
				sum[c] += v
			}
		}
		if m["cost_usd"] != nil {
			counted[m["request_id"]]++
			priced = append(priced, m)
		}
	}
	if total["requests"] != int64(len(priced)) || len(counted) != len(priced) {
		t.Fatalf("priced rows = %d, request ids %d, requests = %v", len(priced), len(counted), total["requests"])
	}
	for c, got := range sum {
		want, ok := total[c].(float64)
		if n, isInt := total[c].(int64); isInt {
			want, ok = float64(n), true
		}
		if !ok || math.Abs(got-want) > 0.0001 {
			t.Errorf("%s: rows add up to %v, sessions says %v", c, got, total[c])
		}
	}
	var subagent bool
	for _, m := range priced {
		if m["name"] != "claude_code.llm_request" {
			t.Errorf("priced row is %v, want the span", m["name"])
		}
		if m["agent_name"] == "probe-agent" {
			subagent = true
			if m["skill_name"] != "probe-skill" {
				t.Errorf("subagent's request skill = %v", m["skill_name"])
			}
		}
	}
	if !subagent {
		t.Error("no request is named for the subagent")
	}
}

func TestSessionColumnsFromClaudeCode(t *testing.T) {
	r, p := claudeCapture(t)
	res := run(t, r, "session", p)
	const columns = "time,record,name,service,session,seat,detail,outcome,status,duration_ms,item,trace_id,span_id," +
		"input_tokens,output_tokens,cache_read_tokens,cache_creation_tokens,cost_usd,model,tool_name,skill_name,agent_name,success,tool_use_id,request_id,program"
	if got := strings.Join(res.Columns, ","); got != columns {
		t.Fatalf("columns = %s", got)
	}
	// name|record|tool_name|skill_name|agent_name|success|tool_use_id|request_id|detail
	got := map[string]bool{}
	for _, m := range records(res) {
		got[fmt.Sprintf("%v|%v|%v|%v|%v|%v|%v|%v|%v", m["name"], m["record"], m["tool_name"], m["skill_name"], m["agent_name"],
			m["success"], m["tool_use_id"], m["request_id"], m["detail"])] = true
	}
	for _, want := range []string{
		// The Skill call reads as its skill, and links to the request that asked for it.
		"claude_code.tool|span|Skill|probe-skill|<nil>|<nil>|toolu_01|<nil>|probe-skill",
		"tool_result|event|Skill|probe-skill|<nil>|true|toolu_01|req_01|probe-skill",
		"claude_code.tool|span|Agent|<nil>|probe-agent|<nil>|toolu_02|<nil>|Agent",
		"claude_code.tool.execution|span|Bash|<nil>|<nil>|false|toolu_04|<nil>|Bash",
		"tool_result|event|Bash|<nil>|<nil>|false|toolu_04|req_03|Bash",
	} {
		if !got[want] {
			t.Errorf("no row %s in:\n%s", want, strings.Join(rows(res), "\n"))
		}
	}
	for _, m := range records(res) {
		if m["name"] == "claude_code.llm_request" && m["agent_name"] == "probe-agent" {
			for c, want := range map[string]any{"input_tokens": int64(16667), "output_tokens": int64(409), "cache_read_tokens": int64(0),
				"cache_creation_tokens": int64(16665), "cost_usd": 0.002287825, "model": "claude-haiku-5-5", "success": "true"} {
				if m[c] != want {
					t.Errorf("%s = %v (%T), want %v", c, m[c], m[c], want)
				}
			}
		}
	}
}

// With no llm_request span, the events carry the figures.
func TestSessionPricesTheEventsWhereThereIsNoSpan(t *testing.T) {
	r := openStore(t)
	at := now.Add(-time.Hour)
	ship(t, r, store.Logs, at, "local.a", eventLine(t, "api_request", at, map[string]any{"ynh.session.id": deskID},
		map[string]any{"input_tokens": 7, "output_tokens": 2, "cost_usd": 0.5, "request_id": "req_1"}))
	got := records(run(t, r, "session", Params{Arg: deskID}))
	if len(got) != 1 || got[0]["input_tokens"] != int64(7) || got[0]["cost_usd"] != 0.5 {
		t.Fatalf("session = %v", got)
	}
}

// program is a listed name, on the claude_code.tool span only: empty on the call's other rows, and
// for a stored value that is not on the list.
func TestSessionProgramFromClaudeCode(t *testing.T) {
	r, p := claudeCapture(t)
	var named []string
	for _, m := range records(run(t, r, "session", p)) {
		if m["program"] != nil {
			named = append(named, fmt.Sprintf("%v|%v|%v", m["name"], m["tool_use_id"], m["program"]))
		}
	}
	if got, want := strings.Join(named, ","), "claude_code.tool|toolu_03|git"; got != want {
		t.Errorf("rows with a program = %q, want %q", got, want)
	}
}

// The program ynr derived wins over the vendor's bash_argv0, which shows without it, and a stored
// value that is not on the list shows as nothing, whether the records are still in the spool or
// already in the store.
func TestSessionPrefersTheDerivedProgram(t *testing.T) {
	at := now.Add(-time.Hour)
	const trace = "0000000000000000000000000000beef"
	var spans []span
	for i, c := range []struct{ id, derived, argv0 string }{
		{"call_1", "make", "cd"}, {"call_2", "", "git"}, {"call_3", "zzunlisted", "cd"},
		{"call_4", "zzunlisted", "zzunlisted"}, {"call_5", "ynm", ""},
	} {
		attrs := map[string]any{"tool_name": "Bash", "tool_use_id": c.id}
		if c.derived != "" {
			attrs["ynr.shell.program"] = c.derived
		}
		if c.argv0 != "" {
			attrs["bash_argv0"] = c.argv0
		}
		spans = append(spans, span{trace: trace, id: fmt.Sprintf("%016d", i+1), name: "claude_code.tool",
			start: at.Add(time.Duration(i) * time.Second), res: map[string]any{"ynh.session.id": deskID}, attrs: attrs})
	}
	line := traceLine(t, spans...)
	want := "call_1=make,call_2=git,call_3=cd,call_4=<nil>,call_5=ynm"
	got := func(res *Result) string {
		var out []string
		for _, m := range records(res) {
			out = append(out, fmt.Sprintf("%v=%v", m["tool_use_id"], m["program"]))
		}
		return strings.Join(out, ",")
	}

	t.Run("store", func(t *testing.T) {
		r := openStore(t)
		ship(t, r, store.Traces, at, "local.a", line)
		if g := got(run(t, r, "session", Params{Arg: deskID})); g != want {
			t.Errorf("programs = %s, want %s", g, want)
		}
	})
	t.Run("spool", func(t *testing.T) {
		var buf bytes.Buffer
		zw := gzip.NewWriter(&buf)
		_, _ = zw.Write(append(line, '\n'))
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		batch := filepath.Join(t.TempDir(), "spool.jsonl.gz")
		if err := os.WriteFile(batch, buf.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
		spooled := func(context.Context, []string, time.Time, string) (Unshipped, func(), error) {
			return Unshipped{Batches: map[string][]string{store.Traces: {batch}}, Received: at}, func() {}, nil
		}
		q, ok := Lookup("session")
		if !ok {
			t.Fatal("no query session")
		}
		res, err := RunWith(context.Background(), openStore(t), spooled, q, Params{Arg: deskID, Since: at.Add(-time.Hour), Until: now})
		if err != nil {
			t.Fatal(err)
		}
		if g := got(res); g != want {
			t.Errorf("programs = %s, want %s", g, want)
		}
	})
}
