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
	if got[OutcomeOpen] != 1 || got[OutcomeStale] != 1 || len(res.Rows) != 2 {
		t.Fatalf("recent = %v (want one open, one stale, the ended session in neither)", rows(res))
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
