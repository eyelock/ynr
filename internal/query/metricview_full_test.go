//go:build full

package query

import (
	"database/sql"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/eyelock/ynr/internal/store"
)

// A record_id is stored in compacted parts, so a change to the metric view must not change one:
// a batch shipped again would then be counted twice.
func TestMetricViewReadsEveryKindOfPoint(t *testing.T) {
	const line = `{"resourceMetrics":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"claude-code"}}]},` +
		`"scopeMetrics":[{"scope":{"name":"s"},"metrics":[` +
		`{"name":"g","gauge":{"dataPoints":[{"timeUnixNano":"1798044041000000000","asDouble":1.5}]}},` +
		`{"name":"c","sum":{"aggregationTemporality":1,"isMonotonic":true,"dataPoints":[{"timeUnixNano":"1798044042000000000","asInt":"7"}]}},` +
		`{"name":"h","histogram":{"aggregationTemporality":2,"dataPoints":[{"timeUnixNano":"1798044043000000000","count":"3","sum":4.5}]}},` +
		`{"name":"e","exponentialHistogram":{"aggregationTemporality":1,"dataPoints":[{"timeUnixNano":"1798044044000000000","count":"2","sum":9}]}}]}]}]}`
	r := openStore(t)
	at := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	ship(t, r.(store.Store), store.Metrics, at, "local.a", []byte(line))
	files, err := ReadHours(t.Context(), r, []string{store.Metrics}, []time.Time{at})
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("duckdb", "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(t.Context(), macroSQL()+batchSQL(files.Batches)); err != nil {
		t.Fatal(err)
	}
	rows, err := db.QueryContext(t.Context(), `SELECT concat_ws(' ', name, type, coalesce(temporality, '-'),
		coalesce(monotonic::VARCHAR, '-'), value, coalesce(count::VARCHAR, '-'), record_id)
		FROM batch_metric_points ORDER BY time`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var got []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		got = append(got, s)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"g gauge - - 1.5 - 63e1572218b892f3e541e0103f6b2bbb",
		"c sum delta true 7.0 - c04b41f33335fe0a9f90d109df41ad5b",
		"h histogram cumulative - 4.5 3.0 e1e5613c05133c4771895a524b5ddc02",
		"e exponential_histogram delta - 9.0 2.0 00cc1752fa546db0eab6c77a5d98c2a4",
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("got\n%s", strings.Join(got, "\n"))
	}
}

// DuckDB holds a CTE named twice in memory, which over many small batches filled its temporary
// space (ynr #264).
func TestMetricViewNamesEachCTEOnce(t *testing.T) {
	_, view, ok := strings.Cut(batchViews, "CREATE OR REPLACE VIEW batch_metric_points AS")
	if !ok {
		t.Fatal("no batch_metric_points view")
	}
	for _, m := range regexp.MustCompile(`(?m)^(?:WITH|\),) (\w+) AS \(`).FindAllStringSubmatch(view, -1) {
		if n := len(regexp.MustCompile(`\b(?:FROM|JOIN) `+m[1]+`\b`).FindAllString(view, -1)); n != 1 {
			t.Errorf("CTE %s is read %d times", m[1], n)
		}
	}
}
