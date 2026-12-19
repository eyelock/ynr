//go:build full

package query

import (
	"testing"
	"time"

	"github.com/eyelock/ynr/internal/store"
)

// openFixture is three launches: one still running (started now-5m, a vendor span 1m ago), one
// that went quiet (started 2h ago, no vendor span since) and one that ended (its ynh.session
// span arrived).
func openFixture(t *testing.T) store.Reader {
	r := openStore(t)
	started := func(id string, at time.Time) []byte {
		return eventLine(t, "ynh.session.started", at, map[string]any{"service.name": "ynh"},
			map[string]any{"ynh.session.id": id, "ynh.harness.name": "seat-" + id})
	}
	ship(t, r, store.Logs, now.Add(-2*time.Hour), "local.a", started("quiet", now.Add(-2*time.Hour)), started("done", now.Add(-2*time.Hour)))
	ship(t, r, store.Logs, now.Add(-5*time.Minute), "local.a", started("live", now.Add(-5*time.Minute)))
	vendor := span{trace: traceA, id: "aaaaaaaaaaaaaaaa", name: "claude_code.llm_request", start: now.Add(-time.Minute), dur: time.Second,
		res: map[string]any{"ynh.session.id": "live"}}
	ship(t, r, store.Traces, now.Add(-time.Minute), "local.a", traceLine(t, vendor), sessionSpan(t, now.Add(-2*time.Hour), "done", "seat-done"))
	return r
}

func TestOpenRunsOpenClosedStale(t *testing.T) {
	r := openFixture(t)
	res := run(t, r, "recent", Params{})
	got := map[string]int{}
	for _, row := range res.Rows {
		got[row[col(t, res, "outcome")].(string)]++
	}
	if got[OutcomeOpen] != 1 || got[OutcomeStale] != 1 || len(res.Rows) != 3 {
		t.Fatalf("recent = %v (want one open, one stale, and the ended session as a closed run)", rows(res))
	}
	res = run(t, r, "runs", Params{})
	o, runs := col(t, res, "outcome"), col(t, res, "runs")
	counts := map[string]int64{}
	for _, row := range res.Rows {
		counts[row[o].(string)] += row[runs].(int64)
	}
	if counts[OutcomeOpen] != 1 || counts[OutcomeStale] != 1 {
		t.Fatalf("runs = %v", rows(res))
	}
}

// An ended ynh run seat shows in runs and recent as a closed run, from its ynh.session span: that
// span's outcome and duration, even when its trace also holds a ynh.run span (the agent run is the
// seat's child, and another agent run is the seat's parent). Each run is counted once.
func TestEndedSessionShowsClosedWithoutDoubleCounting(t *testing.T) {
	r := openFixture(t)
	parent := span{trace: traceA, id: "bbbbbbbbbbbbbbbb", name: "ynh.run", start: now.Add(-100 * time.Minute), dur: 3 * time.Minute,
		attrs: map[string]any{"ynh.run.outcome": "agent-done"}}
	seat := span{trace: traceA, id: "dddddddddddddddd", parent: "bbbbbbbbbbbbbbbb", name: "ynh.session", start: now.Add(-90 * time.Minute), dur: 90 * time.Second,
		res: map[string]any{"service.name": "ynh"}, attrs: map[string]any{"ynh.session.id": "seat", "ynh.session.outcome": "failed"}}
	child := span{trace: traceA, id: "eeeeeeeeeeeeeeee", parent: "dddddddddddddddd", name: "ynh.run", start: now.Add(-89 * time.Minute), dur: time.Minute,
		attrs: map[string]any{"ynh.run.outcome": "agent-done"}}
	ship(t, r, store.Traces, now.Add(-time.Hour), "local.a", traceLine(t, parent), traceLine(t, seat), traceLine(t, child))
	res := run(t, r, "recent", Params{})
	o, d := col(t, res, "outcome"), col(t, res, "duration_s")
	got := map[string][]any{}
	for _, row := range res.Rows {
		got[row[o].(string)] = append(got[row[o].(string)], row[d])
	}
	if len(got["failed"]) != 1 || got["failed"][0] != 90.0 {
		t.Fatalf("recent = %v (want the ended seat as one closed run, failed, 90s)", rows(res))
	}
	if len(got["agent-done"]) != 2 {
		t.Fatalf("recent = %v (want both agent runs once each, from their ynh.run spans)", rows(res))
	}
	res = run(t, r, "runs", Params{})
	o, n := col(t, res, "outcome"), col(t, res, "runs")
	counts := map[string]int64{}
	for _, row := range res.Rows {
		counts[row[o].(string)] += row[n].(int64)
	}
	if counts["failed"] != 1 || counts["agent-done"] != 2 {
		t.Fatalf("runs = %v", rows(res))
	}
}

// A ynh run launch with no ynh agent run inside it is a run on its own, and runs and recent list it
// with its outcome (ynr #207). They read the outcome through ended_runs, so this does not cover the
// promoted column: TestSessionOutcomeIsPromoted does.
func TestLaunchWithNoAgentRunIsARunWithItsOutcome(t *testing.T) {
	r := openStore(t)
	seat := span{trace: traceB, id: "ffffffffffffffff", name: "ynh.session", start: now.Add(-30 * time.Minute), dur: 2 * time.Minute,
		res: map[string]any{"service.name": "ynh"}, attrs: map[string]any{"ynh.session.id": "solo", "ynh.session.outcome": "completed"}}
	ship(t, r, store.Traces, now.Add(-time.Hour), "local.a", traceLine(t, seat))
	for _, name := range []string{"recent", "runs"} {
		res := run(t, r, name, Params{})
		if len(res.Rows) != 1 || res.Rows[0][col(t, res, "outcome")] != "completed" {
			t.Fatalf("%s = %v (want the launch as one run, completed)", name, rows(res))
		}
	}
}

// The promoted spans.outcome falls back to ynh.session.outcome (ynr #207); trace reads that column,
// so it shows the outcome only with the promotion in engine_full.go.
func TestSessionOutcomeIsPromoted(t *testing.T) {
	r := openStore(t)
	seat := span{trace: traceB, id: "ffffffffffffffff", name: "ynh.session", start: now.Add(-30 * time.Minute), dur: 2 * time.Minute,
		res: map[string]any{"service.name": "ynh"}, attrs: map[string]any{"ynh.session.id": "solo", "ynh.session.outcome": "completed"}}
	ship(t, r, store.Traces, now.Add(-time.Hour), "local.a", traceLine(t, seat))
	res := run(t, r, "trace", Params{Arg: traceB})
	if len(res.Rows) != 1 || res.Rows[0][col(t, res, "outcome")] != "completed" {
		t.Fatalf("trace = %v (want the session span's outcome, completed)", rows(res))
	}
}

func TestOpenRunClosesWhenItsSpanArrives(t *testing.T) {
	r := openFixture(t)
	ship(t, r, store.Traces, now, "local.a", sessionSpan(t, now.Add(-5*time.Minute), "live", "seat-live"))
	res := run(t, r, "recent", Params{})
	for _, row := range res.Rows {
		if row[col(t, res, "outcome")] == OutcomeOpen {
			t.Fatalf("live session still open after its span: %v", rows(res))
		}
	}
}

func TestOpenRunStaleWithoutAnyVendorSpan(t *testing.T) {
	r := openStore(t)
	ship(t, r, store.Logs, now.Add(-40*time.Minute), "local.a", eventLine(t, "ynh.session.started", now.Add(-40*time.Minute),
		map[string]any{"service.name": "ynh"}, map[string]any{"ynh.session.id": "crash"}))
	res := run(t, r, "recent", Params{})
	if len(res.Rows) != 1 || res.Rows[0][col(t, res, "outcome")] != OutcomeStale {
		t.Fatalf("recent = %v", rows(res))
	}
}
