//go:build full

package query

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"go.opentelemetry.io/collector/pdata/pmetric"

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

// A session launched from inside another carries the launching session's id on its resource (an
// inherited OTEL_RESOURCE_ATTRIBUTES, or that session's relay) and its own on the record. It is its
// own session: it is counted, its own span closes it, and its own vendor spans keep it open.
func TestNestedSessionIsNotItsParent(t *testing.T) {
	r := openStore(t)
	inherited := map[string]any{"service.name": "ynh", "ynh.session.id": "desk"}
	started := func(id string, at time.Time) []byte {
		return eventLine(t, "ynh.session.started", at, inherited, map[string]any{"ynh.session.id": id, "ynh.harness.name": "seat-" + id})
	}
	at, early := now.Add(-20*time.Minute), now.Add(-2*time.Hour)
	ship(t, r, store.Logs, early, "local.a", started("busy", early))
	ship(t, r, store.Logs, at, "local.a", started("desk", at), started("done", at))
	ended := span{trace: traceA, id: "cccccccccccccccc", name: "ynh.session", start: at, dur: time.Minute, res: inherited,
		attrs: map[string]any{"ynh.session.id": "done", "ynh.session.outcome": "exited", "ynh.harness.name": "seat-done"}}
	request := span{trace: traceA, id: "dddddddddddddddd", name: "claude_code.llm_request", start: now.Add(-time.Minute), dur: time.Second,
		res: inherited, attrs: map[string]any{"ynh.session.id": "busy"}}
	ship(t, r, store.Traces, now.Add(-time.Minute), "local.a", traceLine(t, ended, request))

	res := run(t, r, "recent", Params{})
	got := map[string]string{}
	for _, row := range res.Rows {
		started := row[col(t, res, "time")].(time.Time)
		got[started.Format("15:04")+" "+row[col(t, res, "outcome")].(string)] = ""
	}
	want := []string{early.Format("15:04") + " " + OutcomeOpen, at.Format("15:04") + " " + OutcomeOpen, at.Format("15:04") + " exited"}
	if len(res.Rows) != len(want) {
		t.Fatalf("recent = %v, want %v", rows(res), want)
	}
	for _, w := range want {
		if _, ok := got[w]; !ok {
			t.Errorf("recent = %v, want one %q", rows(res), w)
		}
	}
	// Which session is still open, not only how many: the desk is, though a session it launched ended.
	q := &Query{Name: "open", Signals: []string{store.Logs, store.Traces}, Since: 24 * time.Hour,
		SQL: "WITH " + openRunsCTE + " SELECT sid, seat, outcome FROM open_state ORDER BY sid"}
	if got := rows(run2(t, r, q)); len(got) != 2 || got[0] != "busy seat-busy (open)" || got[1] != "desk seat-desk (open)" {
		t.Fatalf("open sessions = %v", got)
	}
}

// The seat a nested session's records are counted under is its own, whether its start or its end
// names it, and two sessions one desk launched are two runs.
func TestNestedSessionsCountUnderTheirOwnSeat(t *testing.T) {
	r := openStore(t)
	d := now.Add(-time.Hour)
	inherited := map[string]any{"ynh.session.id": "desk"}
	own := func(id string, more map[string]any) map[string]any {
		out := map[string]any{"ynh.session.id": id}
		for k, v := range more {
			out[k] = v
		}
		return out
	}
	usage := map[string]any{"model": "m", "input_tokens": 10, "output_tokens": 1, "cost_usd": 0.5, "duration_ms": 1000}
	request := func(id, sid string) span {
		return span{trace: traceA, id: id, name: "claude_code.llm_request", start: d, dur: time.Second, res: inherited, attrs: own(sid, usage)}
	}
	named := map[string]any{"ynh.harness.name": "worker"}
	// One is named by its start only, still running; the other by its end only.
	ship(t, r, store.Logs, d, "local.a",
		eventLine(t, "ynh.session.started", d, inherited, own("desk", map[string]any{"ynh.harness.name": "desk"})),
		eventLine(t, "ynh.session.started", d, inherited, own("child-a", named)),
		eventLine(t, "api_request", d, inherited, own("child-a", usage)),
		eventLine(t, "api_request", d.Add(time.Second), inherited, own("child-b", usage)))
	ship(t, r, store.Traces, d, "local.a", traceLine(t,
		span{trace: traceB, id: "cccccccccccccccc", name: "ynh.session", start: d, dur: time.Minute, res: inherited, attrs: own("child-b", named)},
		request("1111111111111111", "desk"), request("2222222222222222", "child-a"), request("3333333333333333", "child-b")))
	delta := pmetric.AggregationTemporalityDelta
	ship(t, r, store.Metrics, d, "local.a",
		usageLine(t, "claude_code.cost.usage", delta, 1, d, d, inherited, own("child-a", nil)),
		usageLine(t, "claude_code.cost.usage", delta, 2, d, d, inherited, own("child-b", nil)))

	if got := rows(run(t, r, "cost", Params{})); fmt.Sprint(got) != "[worker m 2 1 20 2 <nil> <nil> desk m 1 0.5 10 1 <nil> <nil>]" {
		t.Errorf("cost = %v", got)
	}
	cell := func(query, seat, column string) any {
		res := run(t, r, query, Params{})
		for _, row := range res.Rows {
			if row[col(t, res, "seat")] == seat {
				return row[col(t, res, column)]
			}
		}
		t.Errorf("%s has no %s: %v", query, seat, rows(res))
		return nil
	}
	if got := cell("seats", "worker", "cost_usd"); got != 3.0 {
		t.Errorf("seats cost = %v, want 3", got)
	}
	if got := cell("subagents", "worker", "cost_usd"); got != 1.0 {
		t.Errorf("subagents cost = %v, want 1", got)
	}
}

// A part compacted by v0.6.0 or earlier holds a nested session's parent as its session_id, and the
// earliest parts have no such column. Either reads as the session's own, as a batch of the same
// records does.
func TestAnOldPartsNestedSessionIsItsOwn(t *testing.T) {
	ctx := context.Background()
	r := openStore(t)
	hour := now.Truncate(time.Hour).Add(-3 * time.Hour)
	claimed := func(sid string) []byte {
		return eventLine(t, "ynh.item.claimed", hour.Add(5*time.Minute), map[string]any{"ynh.session.id": "desk"},
			map[string]any{"ynh.session.id": sid, "ynh.item.key": "bead-1"})
	}
	ship(t, r, store.Logs, hour.Add(10*time.Minute), "local.a", claimed("desk"), claimed("child"))
	bothClaims := func(from string) {
		t.Helper()
		res := run(t, r, "item", Params{Arg: "bead-1"})
		got := map[any]bool{}
		for _, row := range res.Rows {
			got[row[col(t, res, "session")]] = true
		}
		if len(res.Rows) != 2 || !got["desk"] || !got["child"] {
			t.Fatalf("item from %s = %v, want the desk's claim and the child's", from, rows(res))
		}
	}
	bothClaims("a batch")
	if n := compact(t, r, hour.Add(time.Hour+11*time.Minute)); n != 1 {
		t.Fatalf("compacted %d hours, want 1", n)
	}
	part := store.PartKey(store.Logs, hour, 1)
	path, err := r.Local(ctx, part)
	if err != nil {
		t.Fatal(err)
	}
	whole := filepath.Join(t.TempDir(), "whole.parquet") // the part itself is replaced below
	if data, err := os.ReadFile(path); err != nil {
		t.Fatal(err)
	} else if err := os.WriteFile(whole, data, 0o600); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("duckdb", "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	for from, columns := range map[string]string{
		"a part with the parent's id": "* REPLACE ('desk' AS session_id)",
		"a part with no session_id":   "* EXCLUDE (session_id)",
	} {
		old := filepath.Join(t.TempDir(), "old.parquet")
		if _, err := db.ExecContext(ctx, "COPY (SELECT "+columns+" FROM read_parquet("+literal(whole)+")) TO "+literal(old)+" (FORMAT parquet)"); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(old)
		if err != nil {
			t.Fatal(err)
		}
		if err := r.Replace(ctx, part, data); err != nil {
			t.Fatal(err)
		}
		bothClaims(from)
	}
}
