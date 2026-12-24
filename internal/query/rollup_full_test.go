//go:build full

package query

import (
	"context"
	"database/sql"
	"slices"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/pmetric"

	"github.com/eyelock/ynr/internal/store"
)

func metricLine(t *testing.T, name string, temporality pmetric.AggregationTemporality, value float64, at time.Time) []byte {
	t.Helper()
	return metricLineWith(t, name, temporality, value, at, nil)
}

// metricLineWith is metricLine with more data-point attributes.
func metricLineWith(t *testing.T, name string, temporality pmetric.AggregationTemporality, value float64, at time.Time, extra map[string]string) []byte {
	t.Helper()
	return metricLineStarting(t, name, temporality, value, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), at, extra)
}

// metricLineStarting is metricLineWith for a series that started at start.
func metricLineStarting(t *testing.T, name string, temporality pmetric.AggregationTemporality, value float64, start, at time.Time, extra map[string]string) []byte {
	t.Helper()
	md := pmetric.NewMetrics()
	rm := md.ResourceMetrics().AppendEmpty()
	rm.Resource().Attributes().PutStr("service.name", "ynf")
	m := rm.ScopeMetrics().AppendEmpty().Metrics().AppendEmpty()
	m.SetName(name)
	sum := m.SetEmptySum()
	sum.SetAggregationTemporality(temporality)
	dp := sum.DataPoints().AppendEmpty()
	dp.SetDoubleValue(value)
	dp.SetStartTimestamp(pcommon.NewTimestampFromTime(start))
	dp.SetTimestamp(pcommon.NewTimestampFromTime(at))
	dp.Attributes().PutStr("gen_ai.response.model", "claude-opus-5-5")
	for k, v := range extra {
		dp.Attributes().PutStr(k, v)
	}
	b, err := (&pmetric.JSONMarshaler{}).MarshalMetrics(md)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestAYearOfCostReadsOnlyTheRollups: closed days and months are rolled up as their hours are
// compacted, and a year of cost by model is answered from the rollups alone, even once every
// part and batch is gone.
func TestAYearOfCostReadsOnlyTheRollups(t *testing.T) {
	r := openStore(t)
	ctx := context.Background()
	days := []time.Time{
		time.Date(2026, 8, 10, 9, 0, 0, 0, time.UTC),
		time.Date(2026, 9, 3, 9, 0, 0, 0, time.UTC),
		time.Date(2026, 9, 20, 23, 50, 0, 0, time.UTC),
		time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC),
	}
	for i, d := range days {
		id := strings.Repeat(string(rune('1'+i)), 16)
		ship(t, r, store.Traces, d.Add(5*time.Minute), "local.a",
			traceLine(t, runSpan(traceA, id, "github.com/eyelock/ynr#lint", "converged", "claude-opus-5-5", 1.5, d)))
		ship(t, r, store.Metrics, d.Add(5*time.Minute), "local.a",
			metricLine(t, "ynf.run.cost", pmetric.AggregationTemporalityDelta, 1.5, d),
			metricLine(t, "ynf.run.count", pmetric.AggregationTemporalityCumulative, float64(i+1), d))
	}
	c := Compaction{Grace: 10 * time.Minute, Keep: time.Hour, Lookback: 100 * 24 * time.Hour}
	if _, err := Compact(ctx, r, c, now); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{
		store.RollupKey(store.RollupRuns, store.Monthly, days[0]), store.RollupKey(store.RollupRuns, store.Monthly, days[1]),
		store.RollupKey(store.RollupRuns, store.Daily, days[3]), store.RollupKey(store.RollupMetrics, store.Monthly, days[1]),
	} {
		if ok, _ := exists(ctx, r, k); !ok {
			t.Errorf("no %s", k)
		}
	}
	if ok, _ := exists(ctx, r, store.RollupKey(store.RollupRuns, store.Monthly, days[3])); ok {
		t.Error("rolled up October before it closed")
	}

	// Remove every part, manifest and batch: the rollups alone must answer.
	for _, prefix := range []string{"compacted/", "traces/", "metrics/", "logs/"} {
		for _, k := range keys(t, r, prefix) {
			if err := r.Delete(ctx, k); err != nil {
				t.Fatal(err)
			}
		}
	}
	res := run(t, r, "cost", Params{Since: now.Add(-365 * 24 * time.Hour), Until: now})
	if !res.FromRollups || res.Files != 3 { // the cost rollups: August and September by month, October 1 by day
		t.Fatalf("from rollups %v, %d files", res.FromRollups, res.Files)
	}
	if got := rows(res); len(got) != 1 || got[0] != "(all seats) claude-opus-5-5 4 6 4000 800 <nil> <nil>" {
		t.Fatalf("cost = %v", got)
	}

	// A metric's monthly total sums a delta metric's days and takes a cumulative metric's last.
	q := &Query{Name: "metrics", Since: 365 * 24 * time.Hour, Signals: []string{store.Metrics},
		RollupSQL: `SELECT name, sum(total) FROM metric_rollups WHERE day = DATE '2026-09-01' GROUP BY name ORDER BY name`}
	mres, err := runRollups(ctx, r, Unshipped{}, q, Params{Since: now.Add(-365 * 24 * time.Hour), Until: now})
	if err != nil {
		t.Fatal(err)
	}
	if got := rows(mres); len(got) != 2 || got[0] != "ynf.run.cost 3" || got[1] != "ynf.run.count 3" {
		t.Fatalf("September's metrics = %v", got)
	}
}

func shipRun(t *testing.T, r store.Reader, id string, cost float64, at time.Time) {
	t.Helper()
	ship(t, r, store.Traces, at.Add(5*time.Minute), "local.a",
		traceLine(t, runSpan(id+id, id, "github.com/eyelock/ynr#lint", "converged", "claude-opus-5-5", cost, at)))
}

// TestLongWindowSeesTheOpenDay: rollups are written after a day closes, so a window longer than
// a week must read today, and any closed day not rolled up yet, from records.
func TestLongWindowSeesTheOpenDay(t *testing.T) {
	r := openStore(t)
	long := Params{Since: now.Add(-30 * 24 * time.Hour), Until: now}

	// Only today's data: nothing is rolled up, and the run is still there.
	shipRun(t, r, "1111111111111111", 1.5, now.Add(-time.Hour))
	res := run(t, r, "cost", long)
	if !res.FromRollups || !res.FromRecords || res.Files != 1 {
		t.Fatalf("from rollups %v, records %v, %d files", res.FromRollups, res.FromRecords, res.Files)
	}
	if got := rows(res); len(got) != 1 || got[0] != "(all seats) claude-opus-5-5 1 1.5 1000 200 <nil> <nil>" {
		t.Fatalf("only today = %v", got)
	}

	// Two closed days, rolled up when compacted, and a closed day compacted too late to roll up:
	// not compacted at all, serve having been down.
	shipRun(t, r, "2222222222222222", 2, time.Date(2026, 9, 20, 9, 0, 0, 0, time.UTC))
	shipRun(t, r, "3333333333333333", 4, time.Date(2026, 10, 3, 9, 0, 0, 0, time.UTC))
	c := Compaction{Grace: 10 * time.Minute, Keep: time.Hour, Lookback: 100 * 24 * time.Hour}
	if _, err := Compact(context.Background(), r, c, now); err != nil {
		t.Fatal(err)
	}
	if ok, _ := exists(context.Background(), r, store.RollupKey(store.RollupRuns, store.Daily, now)); ok {
		t.Fatal("rolled up the open day")
	}
	shipRun(t, r, "4444444444444444", 8, time.Date(2026, 10, 2, 9, 0, 0, 0, time.UTC)) // after the compaction: no rollup for Oct 2 hours it holds
	// Remove Oct 2's rollup if compaction made one, to stand for a day serve missed.
	for _, kind := range []string{store.RollupRuns, store.RollupMetrics, store.RollupCost} {
		_ = r.Delete(context.Background(), store.RollupKey(kind, store.Daily, time.Date(2026, 10, 2, 0, 0, 0, 0, time.UTC)))
	}
	res = run(t, r, "cost", long)
	if got := rows(res); len(got) != 1 || got[0] != "(all seats) claude-opus-5-5 4 15.5 4000 800 <nil> <nil>" {
		t.Fatalf("rolled up days, today and an unrolled day = %v", got)
	}
	// Compacting today's closed hours must not count them twice with the rollup-less day.
	if _, err := Compact(context.Background(), r, c, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if got := rows(run(t, r, "cost", long)); len(got) != 1 || got[0] != "(all seats) claude-opus-5-5 4 15.5 4000 800 <nil> <nil>" {
		t.Fatalf("after compacting again = %v", got)
	}
	// runs counts the same, with no median.
	res = run(t, r, "runs", long)
	if got := rows(res); len(got) != 1 || !strings.Contains(got[0], " 4 <nil> 15.5") {
		t.Fatalf("runs = %v", got)
	}
}

// TestIdsOnDataPointsAreNotRollupDimensions: an attribute not on the allowlist (a session, account
// or request id, or an unnamed new attribute) on a data point does not become a rollup dimension, daily or monthly, while each session's cumulative total
// still counts.
func TestIdsOnDataPointsAreNotRollupDimensions(t *testing.T) {
	r := openStore(t)
	ctx := context.Background()
	d := time.Date(2026, 8, 10, 9, 0, 0, 0, time.UTC)
	cum := pmetric.AggregationTemporalityCumulative
	ship(t, r, store.Metrics, d.Add(5*time.Minute), "local.a",
		metricLineWith(t, "claude_code.cost.usage", cum, 5, d, map[string]string{"session.id": "s-1", "user.account_uuid": "u-1", "request_id": "r-1", "brand_new_attr": "x-1", "model": "opus"}),
		metricLineWith(t, "claude_code.cost.usage", cum, 7, d, map[string]string{"session.id": "s-2", "user.account_uuid": "u-2", "request_id": "r-2", "brand_new_attr": "x-2", "model": "opus"}))
	c := Compaction{Grace: 10 * time.Minute, Keep: time.Hour, Lookback: 100 * 24 * time.Hour}
	if _, err := Compact(ctx, r, c, now); err != nil {
		t.Fatal(err)
	}
	for _, period := range []string{store.Daily, store.Monthly} {
		p, err := localFile(ctx, r, store.RollupKey(store.RollupMetrics, period, d))
		if err != nil {
			t.Fatalf("%s rollup: %v", period, err)
		}
		db, err := sql.Open("duckdb", "")
		if err != nil {
			t.Fatal(err)
		}
		var keys string
		var total float64
		err = db.QueryRowContext(ctx, `SELECT (SELECT sum(total) FROM `+parquet([]string{p})+`),
  (SELECT string_agg(DISTINCT a.k, ',' ORDER BY a.k) FROM (SELECT unnest(attributes) AS a FROM `+parquet([]string{p})+`))`).Scan(&total, &keys)
		_ = db.Close()
		if err != nil {
			t.Fatal(err)
		}
		if keys != "gen_ai.response.model,model" || total != 12 {
			t.Errorf("%s rollup: attribute keys %q, total %v, want only the dimensions and 12", period, keys, total)
		}
	}
}

// TestMonthlyCumulativeTotalSumsSessionsOnDifferentDays: two sessions on two days of one month
// give a monthly cumulative total that is their sum, with no id kept as a dimension, and a
// session that reports on both days counts once, at its last value: s-1 (5, then 9) and s-2
// (3) on the first day, s-3 (7) on the second; the month is 9 + 3 + 7, not the last day's 16.
func TestMonthlyCumulativeTotalSumsSessionsOnDifferentDays(t *testing.T) {
	r := openStore(t)
	ctx := context.Background()
	d1 := time.Date(2026, 8, 10, 9, 0, 0, 0, time.UTC)
	d2 := d1.AddDate(0, 0, 1)
	cum := pmetric.AggregationTemporalityCumulative
	ship(t, r, store.Metrics, d1.Add(5*time.Minute), "local.a",
		metricLineStarting(t, "claude_code.cost.usage", cum, 5, d1, d1, map[string]string{"session.id": "s-1", "model": "opus"}),
		metricLineStarting(t, "claude_code.cost.usage", cum, 3, d1.AddDate(0, 0, -1), d1, map[string]string{"session.id": "s-2", "model": "opus"}))
	ship(t, r, store.Metrics, d2.Add(5*time.Minute), "local.b",
		metricLineStarting(t, "claude_code.cost.usage", cum, 7, d2, d2, map[string]string{"session.id": "s-3", "model": "opus"}),
		metricLineStarting(t, "claude_code.cost.usage", cum, 9, d1, d2, map[string]string{"session.id": "s-1", "model": "opus"}))
	c := Compaction{Grace: 10 * time.Minute, Keep: time.Hour, Lookback: 100 * 24 * time.Hour}
	if _, err := Compact(ctx, r, c, now); err != nil {
		t.Fatal(err)
	}
	p, err := localFile(ctx, r, store.RollupKey(store.RollupMetrics, store.Monthly, d1))
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("duckdb", "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var total float64
	var keys string
	err = db.QueryRowContext(ctx, `SELECT (SELECT sum(total) FROM `+parquet([]string{p})+`),
  (SELECT coalesce(string_agg(DISTINCT a.k, ',' ORDER BY a.k), '') FROM (SELECT unnest(attributes) AS a FROM `+parquet([]string{p})+`))`).Scan(&total, &keys)
	if err != nil {
		t.Fatal(err)
	}
	if total != 19 || keys != "gen_ai.response.model,model" {
		t.Errorf("monthly total %v, keys %q: want 19 (9 + 3 + 7) and no ids", total, keys)
	}
}

// TestCostBackfillNeverRewritesRollups: a day rolled up by an earlier ynr, with no cost rollup,
// gets only that rollup, and only while all its records are there. A day that may have lost some
// keeps its runs rollup, which long cost answers from, with a note.
func TestCostBackfillNeverRewritesRollups(t *testing.T) {
	ctx := context.Background()
	day := now.Add(-6 * 24 * time.Hour).Truncate(24 * time.Hour)
	c := Compaction{Grace: 10 * time.Minute, Keep: time.Hour, Lookback: 7 * 24 * time.Hour}
	long := Params{Since: now.Add(-30 * 24 * time.Hour), Until: now}
	for _, expired := range []bool{true, false} {
		r := openStore(t)
		if !expired { // something older is still there, so nothing of the day has been deleted
			shipRun(t, r, "1111111111111111", 8, day.Add(-2*time.Hour))
		}
		shipRun(t, r, "2222222222222222", 1.5, day.Add(2*time.Hour))
		shipRun(t, r, "3333333333333333", 2.5, day.Add(20*time.Hour))
		if _, err := Compact(ctx, r, c, now); err != nil {
			t.Fatal(err)
		}
		runs, cost := rows(run(t, r, "runs", long)), rows(run(t, r, "cost", long))
		for _, k := range keys(t, r, "rollups/cost/") {
			if err := r.Delete(ctx, k); err != nil {
				t.Fatal(err)
			}
		}
		if expired {
			for _, prefix := range []string{"compacted/", "traces/"} {
				for _, k := range keys(t, r, prefix) {
					if from, _, _, ok := store.Span(k); ok && from.Equal(day.Add(2*time.Hour)) {
						if err := r.Delete(ctx, k); err != nil {
							t.Fatal(err)
						}
					}
				}
			}
		}
		check := func(when string) {
			res := run(t, r, "cost", long)
			if got := rows(res); !slices.Equal(got, cost) && !expired {
				t.Errorf("%s: cost = %v, want %v", when, got, cost)
			} else if expired && (res.Note == "" || len(got) != 1 || !strings.Contains(got[0], " 2 4 ")) {
				t.Errorf("%s: partly expired cost = %v, note %q", when, got, res.Note)
			}
			if got := rows(run(t, r, "runs", long)); !slices.Equal(got, runs) {
				t.Errorf("%s: runs = %v, want %v", when, got, runs)
			}
		}
		check("before compaction")
		if _, err := Compact(ctx, r, c, now); err != nil {
			t.Fatal(err)
		}
		check("after compaction")
		if ok, _ := exists(ctx, r, store.RollupKey(store.RollupCost, store.Daily, day)); ok == expired {
			t.Errorf("expired %v: cost rollup written %v", expired, ok)
		}
	}
}
