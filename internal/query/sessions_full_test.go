//go:build full

package query

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/collector/pdata/pmetric"

	"github.com/eyelock/ynr/internal/store"
)

const (
	deskID  = "0000000000000000000000000000de5c"
	childID = "000000000000000000000000000c417d"
	quietID = "00000000000000000000000000009e17"
	bareID  = "0000000000000000000000000000ba5e"
)

// started is a session's ynh.session.started event: its own id is an attribute of the record, and
// res is its resource.
func started(t *testing.T, id, seat string, at time.Time, res map[string]any) []byte {
	return eventLine(t, "ynh.session.started", at, res, map[string]any{"ynh.session.id": id, "ynh.harness.name": seat, "ynh.session.vendor": "claude"})
}

// sessionsFixture is four launches: a desk still running, with vendor spans; a child it started,
// which failed and has only a ynh.run span's cost; one whose vendor telemetry went quiet two hours
// ago; and one as old with no vendor telemetry at all.
func sessionsFixture(t *testing.T) store.Reader {
	r := openStore(t)
	begin := now.Add(-20 * time.Minute)
	ship(t, r, store.Logs, begin, "local.a", started(t, deskID, "desk", begin, map[string]any{"ynh.label.wheelhouse": "docs"}),
		started(t, quietID, "quiet", now.Add(-2*time.Hour), map[string]any{}),
		started(t, bareID, "bare", now.Add(-2*time.Hour), map[string]any{}),
		// Launched from inside the desk, so its resource names the desk.
		started(t, childID, "child", begin.Add(time.Minute), map[string]any{"ynh.session.id": deskID}))
	desk := map[string]any{"ynh.session.id": deskID}
	vendor := func(id, name string, at time.Time, dur time.Duration, attrs map[string]any) span {
		return span{trace: traceA, id: id, name: name, start: at, dur: dur, res: desk, attrs: attrs}
	}
	at := begin.Add(2 * time.Minute)
	ship(t, r, store.Traces, at, "local.a", traceLine(t,
		vendor("a000000000000001", "claude_code.llm_request", at, 10*time.Second, map[string]any{"input_tokens": 100, "output_tokens": 20, "cost_usd": 0.5}),
		vendor("a000000000000002", "claude_code.llm_request", at.Add(time.Minute), 5*time.Second, map[string]any{"input_tokens": 50, "output_tokens": 5, "cost_usd": 0.25}),
		vendor("a000000000000003", "claude_code.tool.execution", at.Add(time.Minute), 3*time.Second, map[string]any{"tool_name": "Bash"}),
		vendor("a000000000000004", "claude_code.tool.blocked_on_user", at.Add(time.Minute), 30*time.Second, map[string]any{"tool_name": "Bash"}),
		// The run's own total repeats what its vendor spans say: counted once.
		vendor("a000000000000005", "ynh.run", at, time.Minute, map[string]any{"ynh.run.cost_usd": 0.75}),
		span{trace: traceA, id: "a000000000000006", name: "claude_code.interaction", start: now.Add(-90 * time.Minute), dur: time.Second,
			res: map[string]any{"ynh.session.id": quietID}},
	), traceLine(t,
		span{trace: traceA, id: "b000000000000001", name: "ynh.session", start: begin.Add(time.Minute), dur: 90 * time.Second, res: desk,
			attrs: map[string]any{"ynh.session.id": childID, "ynh.harness.name": "child", "ynh.session.outcome": "failed", "process.exit.code": 3}},
		span{trace: traceA, id: "b000000000000002", name: "ynh.run", start: begin.Add(time.Minute), dur: time.Minute, res: map[string]any{},
			attrs: map[string]any{"ynh.session.id": childID, "ynh.run.cost_usd": 0.1}},
	))
	return r
}

// sameValue compares a cell with what the test names, whatever integer width the engine gave.
func sameValue(got, want any) bool {
	if n, ok := got.(int32); ok {
		got = int64(n)
	}
	return got == want
}

// bySession is each row of an answer by its session, by column name.
func bySession(res *Result) map[string]map[string]any {
	out := map[string]map[string]any{}
	for _, row := range res.Rows {
		m := map[string]any{}
		for i, c := range res.Columns {
			m[c] = row[i]
		}
		out[m["session"].(string)] = m
	}
	return out
}

func TestSessionsAreOneRowEach(t *testing.T) {
	r := sessionsFixture(t)
	res := run(t, r, "sessions", Params{})
	const columns = "session,seat,parent,parent_seat,vendor,focus,item,lane,started,ended,last_seen,outcome,exit_code,duration_s," +
		"requests,input_tokens,output_tokens,cost_usd,model_s,tool_s,waiting_s,vendor_telemetry,trace_id,labels"
	if got := strings.Join(res.Columns, ","); got != columns {
		t.Fatalf("columns = %s", got)
	}
	got := bySession(res)
	want := map[string]map[string]any{
		childID: {"seat": "child", "parent": deskID, "parent_seat": "desk", "outcome": "failed", "exit_code": int64(3), "duration_s": 90.0,
			"cost_usd": 0.1, "requests": nil, "vendor_telemetry": false},
		deskID: {"seat": "desk", "parent": nil, "vendor": "claude", "outcome": "(open)", "ended": nil, "duration_s": nil,
			"requests": int64(2), "input_tokens": int64(150), "output_tokens": int64(25), "cost_usd": 0.75,
			"model_s": 15.0, "tool_s": 3.0, "waiting_s": 30.0, "labels": "wheelhouse:docs", "vendor_telemetry": true},
		quietID: {"seat": "quiet", "outcome": "(stale)", "cost_usd": nil, "model_s": nil, "vendor_telemetry": true},
		bareID:  {"seat": "bare", "outcome": "(open, no telemetry)", "cost_usd": nil, "vendor_telemetry": false},
	}
	if len(got) != len(want) || len(res.Rows) != len(want) {
		t.Fatalf("sessions = %v", rows(res))
	}
	for id, w := range want {
		for name, v := range w {
			if !sameValue(got[id][name], v) {
				t.Errorf("%s %s = %v (%T), want %v", id, name, got[id][name], got[id][name], v)
			}
		}
	}
	// Newest first.
	if res.Rows[0][col(t, res, "session")] != childID {
		t.Errorf("first row = %v", res.Rows[0])
	}
	if res := run(t, r, "sessions", Params{Labels: []string{"wheelhouse:docs"}}); len(res.Rows) != 1 {
		t.Fatalf("by label = %v", rows(res))
	}
}

// Claude Code puts its cost on its api_request events, not its spans; a metric point alone is
// enough to say a session has vendor telemetry, and to keep it open; a reported 0 is 0.
func TestSessionsReadCostFromEventsAndSeeMetrics(t *testing.T) {
	r := openStore(t)
	at := now.Add(-time.Hour)
	ship(t, r, store.Logs, at, "local.a", started(t, deskID, "desk", at, nil), started(t, quietID, "quiet", at, nil),
		eventLine(t, "api_request", at, map[string]any{"service.name": "claude-code", "ynh.session.id": deskID},
			map[string]any{"input_tokens": 7, "output_tokens": 2, "cost_usd": 0.0}),
		// A sibling tool's record carries the session's id and is not the vendor's.
		eventLine(t, "ynm.note", at, map[string]any{"service.name": "ynm", "ynh.session.id": quietID}, nil))
	ship(t, r, store.Metrics, now.Add(-time.Minute), "local.a", usageLine(t, "claude_code.active_time.total", pmetric.AggregationTemporalityDelta, 1,
		at, now.Add(-time.Minute), map[string]any{"service.name": "claude-code", "ynh.session.id": deskID}, nil))
	got := bySession(run(t, r, "sessions", Params{}))
	for name, v := range map[string]any{"outcome": "(open)", "requests": int64(1), "input_tokens": int64(7), "cost_usd": 0.0} {
		if !sameValue(got[deskID][name], v) {
			t.Errorf("desk %s = %v (%T), want %v", name, got[deskID][name], got[deskID][name], v)
		}
	}
	if got[quietID]["outcome"] != OutcomeNoTelemetry || got[quietID]["cost_usd"] != nil {
		t.Errorf("a session with only a sibling tool's record = %v", got[quietID])
	}
}

// A session still running in the window is listed with its start, which is before the window, and
// one that started before even the lookback is listed without.
func TestASessionThatStartedBeforeTheWindowIsListed(t *testing.T) {
	r := openStore(t)
	at := now.Add(-5 * time.Minute)
	var lines [][]byte
	for i, s := range []struct {
		id  string
		ago time.Duration
	}{{deskID, 5 * 24 * time.Hour}, {quietID, 9 * 24 * time.Hour}} {
		start := now.Add(-s.ago)
		ship(t, r, store.Logs, start, "local.a", started(t, s.id, "desk", start, nil))
		lines = append(lines, traceLine(t, span{trace: traceA, id: []string{"a000000000000001", "a000000000000002"}[i], name: "claude_code.llm_request",
			start: at, dur: time.Second, res: map[string]any{"ynh.session.id": s.id}}))
	}
	ship(t, r, store.Traces, at, "local.a", lines...)
	got := bySession(run(t, r, "sessions", Params{Since: now.Add(-time.Hour)}))
	if len(got) != 2 || got[deskID]["started"] == nil || got[deskID]["seat"] != "desk" ||
		got[quietID]["started"] != nil || got[quietID]["seat"] != "(unknown)" || got[quietID]["outcome"] != OutcomeOpen {
		t.Fatalf("sessions = %v", got)
	}
}

// Neither query cuts its answer: more sessions, or records of one, than any limit would hold.
func TestSessionsAreNeverCut(t *testing.T) {
	r := openStore(t)
	at := now.Add(-time.Hour)
	const n = 10001
	lines := make([][]byte, 0, 2*n)
	for i := range n {
		lines = append(lines, started(t, fmt.Sprintf("%032x", i), "s", at, nil),
			eventLine(t, "tool_result", at, map[string]any{"ynh.session.id": deskID}, map[string]any{"n": i}))
	}
	ship(t, r, store.Logs, at, "local.a", lines...)
	if res := run(t, r, "sessions", Params{}); len(res.Rows) != n+1 {
		t.Fatalf("sessions = %d rows, want %d", len(res.Rows), n+1)
	}
	if res := run(t, r, "session", Params{Arg: deskID}); len(res.Rows) != n {
		t.Fatalf("session = %d rows, want %d", len(res.Rows), n)
	}
}

func TestSessionIsWhatOneSessionRecorded(t *testing.T) {
	r := sessionsFixture(t)
	asUUID := strings.ToUpper(deskID[:8] + "-" + deskID[8:12] + "-" + deskID[12:16] + "-" + deskID[16:20] + "-" + deskID[20:])
	for _, arg := range []string{deskID, asUUID} {
		res := run(t, r, "session", Params{Arg: arg})
		var names []string
		for _, row := range res.Rows {
			names = append(names, row[col(t, res, "name")].(string))
			want := "desk"
			if row[col(t, res, "session")] == childID {
				want = "child"
			}
			if seat := row[col(t, res, "seat")]; seat != want {
				t.Errorf("seat of %v = %v, want %s", row, seat, want)
			}
		}
		// Its own start, the child's start (but nothing else of the child's), then its spans.
		if len(names) != 7 || names[0] != "ynh.session.started" || names[1] != "ynh.session.started" || strings.Contains(strings.Join(names, " "), "ynh.session ") {
			t.Fatalf("session %s = %v", arg, names)
		}
	}
	if q, _ := Lookup("session"); q.Mentions(asUUID) != deskID {
		t.Fatal("a UUID is not folded to the id its records carry")
	}
}

// An event shipped twice, as one can be when ynr serve is killed, is shown once; two events that
// differ only in an attribute the table does not show are both shown.
func TestSessionShowsAnEventShippedTwiceOnce(t *testing.T) {
	r := openStore(t)
	at := now.Add(-time.Hour)
	// Each shipping stamps the record with when it was received, so the two are not the same bytes.
	res := map[string]any{"ynh.session.id": deskID, "ynh.harness.name": "desk", "ynr.received_at": "1"}
	again := map[string]any{"ynh.session.id": deskID, "ynh.harness.name": "desk", "ynr.received_at": "2"}
	ship(t, r, store.Logs, at, "local.a", eventLine(t, "ynh.session.started", at, res, nil))
	ship(t, r, store.Logs, at.Add(time.Minute), "local.b", eventLine(t, "ynh.session.started", at, again, nil),
		eventLine(t, "tool_result", at.Add(time.Second), res, map[string]any{"n": "1"}),
		eventLine(t, "tool_result", at.Add(time.Second), res, map[string]any{"n": "2"}))
	if got := run(t, r, "session", Params{Arg: deskID}); len(got.Rows) != 3 {
		t.Fatalf("session = %v, want one start and two results", rows(got))
	}
}

// A hot tier that does not hold as far back as a session query reads leaves it to the store, so a
// session that started before the hot tier's window keeps its start and seat.
func TestSessionsReadPastAShortHotTier(t *testing.T) {
	r := openStore(t)
	start, at := now.Add(-2*24*time.Hour), now.Add(-time.Minute)
	ship(t, r, store.Logs, start, "local.a", started(t, deskID, "desk", start, nil))
	ship(t, r, store.Logs, at, "local.a", eventLine(t, "tool_result", at, map[string]any{"ynh.session.id": deskID}, nil))
	h, err := OpenHot(context.Background(), filepath.Join(t.TempDir(), "hot.duckdb"), r, 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = h.Close() }()
	h.now = func() time.Time { return now }
	if err := h.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	q, _ := Lookup("sessions")
	res, err := h.Run(context.Background(), q, Params{Since: now.Add(-time.Hour), Until: now})
	if err != nil {
		t.Fatal(err)
	}
	if got := bySession(res)[deskID]; got["seat"] != "desk" || got["started"] == nil {
		t.Fatalf("sessions = %v", rows(res))
	}
}

// A session that ran for longer than the hot tier's window and ended inside the query's window is
// answered from the hot tier as from the store, both as it is filled and after it has evicted: with
// nothing else recorded, and with vendor telemetry in the window.
func TestAHotTierHoldsASessionLongerThanItsWindow(t *testing.T) {
	for name, vendor := range map[string]bool{"nothing else": false, "vendor telemetry": true} {
		t.Run(name, func(t *testing.T) {
			r := openStore(t)
			const window = 7 * 24 * time.Hour
			start, end := now.Add(-8*24*time.Hour), now.Add(-10*time.Minute)
			ship(t, r, store.Logs, start, "local.a", started(t, deskID, "desk", start, nil))
			lines := [][]byte{traceLine(t, span{trace: traceA, id: "b000000000000001", name: "ynh.session", start: start, dur: end.Sub(start), res: map[string]any{},
				attrs: map[string]any{"ynh.session.id": deskID, "ynh.harness.name": "desk", "ynh.session.outcome": "completed"}})}
			if vendor {
				lines = append(lines, traceLine(t, span{trace: traceA, id: "a000000000000001", name: "claude_code.llm_request",
					start: now.Add(-2 * time.Hour), dur: time.Second, res: map[string]any{"ynh.session.id": deskID}}))
			}
			ship(t, r, store.Traces, end, "local.a", lines...)
			h, err := OpenHot(context.Background(), filepath.Join(t.TempDir(), "hot.duckdb"), r, window)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = h.Close() }()
			h.now = func() time.Time { return now }
			if err := h.Sync(context.Background()); err != nil {
				t.Fatal(err)
			}
			q, _ := Lookup("sessions")
			p := Params{Since: now.Add(-q.Since), Until: now}
			direct := run(t, r, "sessions", p)
			got := bySession(direct)[deskID]
			if got["outcome"] != "completed" || got["seat"] != "desk" || got["started"] == nil || got["ended"] == nil {
				t.Fatalf("direct = %v", rows(direct))
			}
			check := func() {
				t.Helper()
				res, err := h.Run(context.Background(), q, p)
				if err != nil {
					t.Fatal(err)
				}
				if fmt.Sprint(rows(res)) != fmt.Sprint(rows(direct)) {
					t.Fatalf("hot = %v, direct = %v", rows(res), rows(direct))
				}
			}
			check()
			if err := h.evict(context.Background(), now); err != nil {
				t.Fatal(err)
			}
			check()
		})
	}
}
