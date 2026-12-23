//go:build full

package query

import (
	"strings"
	"testing"
	"time"

	"github.com/eyelock/ynr/internal/store"
)

const (
	deskID  = "0000000000000000000000000000de5c"
	childID = "000000000000000000000000000c417d"
	quietID = "00000000000000000000000000009e17"
)

// sessionsFixture is three launches: a desk still running, with vendor spans; a child it started,
// which failed and has only a ynh.run span's cost; and one that went quiet two hours ago.
func sessionsFixture(t *testing.T) store.Reader {
	r := openStore(t)
	labels := map[string]any{"ynh.label.wheelhouse": "docs"}
	started := func(id, seat string, at time.Time, res map[string]any) []byte {
		return eventLine(t, "ynh.session.started", at, res, map[string]any{"ynh.session.id": id, "ynh.harness.name": seat, "ynh.session.vendor": "claude"})
	}
	begin := now.Add(-20 * time.Minute)
	ship(t, r, store.Logs, begin, "local.a", started(deskID, "desk", begin, labels),
		started(quietID, "quiet", now.Add(-2*time.Hour), map[string]any{}),
		// Launched from inside the desk, so its resource names the desk.
		started(childID, "child", begin.Add(time.Minute), map[string]any{"ynh.session.id": deskID}))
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
	), traceLine(t,
		span{trace: traceA, id: "b000000000000001", name: "ynh.session", start: begin.Add(time.Minute), dur: 90 * time.Second, res: desk,
			attrs: map[string]any{"ynh.session.id": childID, "ynh.harness.name": "child", "ynh.session.outcome": "failed", "process.exit.code": 3}},
		span{trace: traceA, id: "b000000000000002", name: "ynh.run", start: begin.Add(time.Minute), dur: time.Minute, res: map[string]any{},
			attrs: map[string]any{"ynh.session.id": childID, "ynh.run.cost_usd": 0.1}},
	))
	return r
}

func TestSessionsAreOneRowEach(t *testing.T) {
	r := sessionsFixture(t)
	res := run(t, r, "sessions", Params{})
	if len(res.Rows) != 3 {
		t.Fatalf("sessions = %v", rows(res))
	}
	get := func(row int, name string) any { return res.Rows[row][col(t, res, name)] }
	want := []map[string]any{
		{"session": childID, "seat": "child", "parent": deskID, "parent_seat": "desk", "outcome": "failed", "exit_code": int64(3), "duration_s": 90.0, "cost_usd": 0.1, "requests": nil},
		{"session": deskID, "seat": "desk", "parent": nil, "vendor": "claude", "outcome": OutcomeOpen, "ended": nil, "duration_s": nil,
			"requests": int64(2), "input_tokens": int64(150), "output_tokens": int64(25), "cost_usd": 0.75,
			"model_s": 15.0, "tool_s": 3.0, "waiting_s": 30.0, "labels": "wheelhouse:docs"},
		{"session": quietID, "seat": "quiet", "outcome": OutcomeStale, "cost_usd": nil, "model_s": nil},
	}
	for i, w := range want {
		for name, v := range w {
			if got := get(i, name); !sameValue(got, v) {
				t.Errorf("row %d %s = %v (%T), want %v", i, name, got, got, v)
			}
		}
	}
	if res := run(t, r, "sessions", Params{Labels: []string{"wheelhouse:docs"}}); len(res.Rows) != 1 {
		t.Fatalf("by label = %v", rows(res))
	}
	// A session is in the window by its last record, so one that began before it is still listed.
	if res := run(t, r, "sessions", Params{Since: now.Add(-17*time.Minute - 15*time.Second)}); len(res.Rows) != 1 {
		t.Fatalf("short window = %v", rows(res))
	}
}

// A session still running in the window is listed with its start, which is before the window, and one
// that started before even that is listed without.
func TestASessionThatStartedBeforeTheWindowIsListed(t *testing.T) {
	r := openStore(t)
	at := now.Add(-5 * time.Minute)
	var lines [][]byte
	for i, s := range []struct {
		id  string
		ago time.Duration
	}{{deskID, 5 * 24 * time.Hour}, {quietID, 9 * 24 * time.Hour}} {
		start := now.Add(-s.ago)
		ship(t, r, store.Logs, start, "local.a", eventLine(t, "ynh.session.started", start, map[string]any{"ynh.session.id": s.id, "ynh.harness.name": "desk"}, nil))
		lines = append(lines, traceLine(t, span{trace: traceA, id: []string{"a000000000000001", "a000000000000002"}[i], name: "claude_code.llm_request",
			start: at.Add(time.Duration(-i) * time.Second), dur: time.Second, res: map[string]any{"ynh.session.id": s.id}}))
	}
	ship(t, r, store.Traces, at, "local.a", lines...)
	res := run(t, r, "sessions", Params{Since: now.Add(-time.Hour)})
	if len(res.Rows) != 2 {
		t.Fatalf("sessions = %v, want both", rows(res))
	}
	for _, row := range res.Rows {
		started, seat := row[col(t, res, "started")], row[col(t, res, "seat")]
		if row[col(t, res, "session")] == deskID && (started == nil || seat != "desk") {
			t.Errorf("a session started 5 days ago = %v %v", started, seat)
		}
		if row[col(t, res, "session")] == quietID && (started != nil || seat != "(unknown)") {
			t.Errorf("a session started 9 days ago = %v %v", started, seat)
		}
		if row[col(t, res, "outcome")] != OutcomeOpen {
			t.Errorf("outcome = %v", row[col(t, res, "outcome")])
		}
	}
}

// sameValue compares a cell with what the test names, whatever integer width the engine gave.
func sameValue(got, want any) bool {
	if n, ok := got.(int32); ok {
		got = int64(n)
	}
	return got == want
}

func TestSessionIsWhatOneSessionRecorded(t *testing.T) {
	r := sessionsFixture(t)
	asUUID := strings.ToUpper(deskID[:8] + "-" + deskID[8:12] + "-" + deskID[12:16] + "-" + deskID[16:20] + "-" + deskID[20:])
	for _, arg := range []string{deskID, asUUID} {
		res := run(t, r, "session", Params{Arg: arg})
		var names []string
		for _, row := range res.Rows {
			names = append(names, row[col(t, res, "name")].(string))
		}
		// Its own start, the child's start (but nothing else of the child's), then its spans.
		if len(names) != 7 || names[0] != "ynh.session.started" || names[1] != "ynh.session.started" || strings.Contains(strings.Join(names, " "), "ynh.session ") {
			t.Fatalf("session %s = %v", arg, names)
		}
		if seat := res.Rows[1][col(t, res, "seat")]; seat != "child" {
			t.Fatalf("the session it started = %v", seat)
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
