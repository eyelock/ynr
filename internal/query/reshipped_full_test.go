//go:build full

package query

import (
	"testing"
	"time"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"

	"github.com/eyelock/ynr/internal/spool"
	"github.com/eyelock/ynr/internal/stamp"
	"github.com/eyelock/ynr/internal/store"
)

// TestReshippedRecordsCountOnce: a log record and a metric point shipped twice differ in what ynr
// stamps each time it reads them (ADR-005), and still count once, before and after compaction.
func TestReshippedRecordsCountOnce(t *testing.T) {
	hour := now.Truncate(time.Hour).Add(-3 * time.Hour)
	clock := stamp.Now
	t.Cleanup(func() { stamp.Now = clock })
	// lines is one log line and one metric line as ynr serve reads them at a time: stamped by ynr's
	// own stamping, everything else the same.
	lines := func(received time.Time, warning string) (logLine, metricLine []byte) {
		stamp.Now = func() time.Time { return received }
		writer, id := spool.Writer{Class: spool.Run}, stamp.Identity{ID: "gha"}

		ld := plog.NewLogs()
		rl := ld.ResourceLogs().AppendEmpty()
		rl.Resource().Attributes().PutStr("service.name", "ynh")
		stamp.Resource(rl.Resource().Attributes(), writer, id, nil, warning)
		lr := rl.ScopeLogs().AppendEmpty().LogRecords().AppendEmpty()
		lr.SetEventName(EventItemClaimed)
		lr.SetTimestamp(pcommon.NewTimestampFromTime(hour.Add(5 * time.Minute)))
		lr.Attributes().PutStr("ynh.item.key", "ynw-1")

		md := pmetric.NewMetrics()
		rm := md.ResourceMetrics().AppendEmpty()
		rm.Resource().Attributes().PutStr("service.name", "ynh")
		stamp.Resource(rm.Resource().Attributes(), writer, id, nil, warning)
		m := rm.ScopeMetrics().AppendEmpty().Metrics().AppendEmpty()
		m.SetName("ynf.run.cost")
		sum := m.SetEmptySum()
		sum.SetAggregationTemporality(pmetric.AggregationTemporalityDelta)
		dp := sum.DataPoints().AppendEmpty()
		dp.SetDoubleValue(1.5)
		dp.SetTimestamp(pcommon.NewTimestampFromTime(hour.Add(5 * time.Minute)))

		logLine, err := (&plog.JSONMarshaler{}).MarshalLogs(ld)
		if err != nil {
			t.Fatal(err)
		}
		metricLine, err = (&pmetric.JSONMarshaler{}).MarshalMetrics(md)
		if err != nil {
			t.Fatal(err)
		}
		return logLine, metricLine
	}
	points := &Query{Name: "points", Since: 24 * time.Hour, Signals: []string{store.Metrics},
		SQL: "SELECT count(*), sum(value) FROM metric_points"}

	for _, warning := range []string{"", "over-budget"} {
		for _, compactBetween := range []bool{false, true} {
			r := openStore(t)
			ship2 := func(received time.Time, warning string) {
				logLine, metricLine := lines(received, warning)
				ship(t, r, store.Logs, received, "local.a", logLine)
				ship(t, r, store.Metrics, received, "local.a", metricLine)
			}
			check := func(stage string) {
				t.Helper()
				res := run(t, r, "items", Params{Since: now.Add(-24 * time.Hour)})
				if len(res.Rows) != 1 || res.Rows[0][col(t, res, "claims")] != int64(1) {
					t.Errorf("warning %q, compact between %v, %s: items = %q", warning, compactBetween, stage, rows(res))
				}
				if got := rows(run2(t, r, points)); len(got) != 1 || got[0] != "1 1.5" {
					t.Errorf("warning %q, compact between %v, %s: points = %q", warning, compactBetween, stage, got)
				}
			}
			ship2(hour.Add(10*time.Minute), "")
			if compactBetween {
				compact(t, r, hour.Add(time.Hour+11*time.Minute))
			}
			ship2(hour.Add(20*time.Minute), warning) // re-shipped
			check("before compaction")
			compact(t, r, hour.Add(time.Hour+30*time.Minute))
			check("after compaction")
		}
	}
}
