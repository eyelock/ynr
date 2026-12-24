//go:build full

package query

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/eyelock/ynr/internal/store"
)

// The rollups' columns, for an empty view when a window has none.
const (
	runRollupCols = `NULL::DATE AS day, NULL::VARCHAR AS lane, NULL::VARCHAR AS model, NULL::VARCHAR AS outcome,
  NULL::VARCHAR AS harness, NULL::VARCHAR AS repo, NULL::BIGINT AS runs, NULL::DOUBLE AS cost_usd,
  NULL::HUGEINT AS input_tokens, NULL::HUGEINT AS output_tokens, NULL::DOUBLE AS duration_ms`
	metricRollupCols = `NULL::DATE AS day, NULL::VARCHAR AS name, NULL::VARCHAR AS unit, NULL::VARCHAR AS type,
  NULL::VARCHAR AS temporality, NULL::VARCHAR AS service, NULL::STRUCT(k VARCHAR, v VARCHAR)[] AS attributes,
  NULL::DOUBLE AS total, NULL::DOUBLE AS count, NULL::DOUBLE AS min, NULL::DOUBLE AS max, NULL::BIGINT AS points,
  NULL::DATE AS series_start`
)

// rollDay writes a day's rollups from the hours it was received in, so every record is counted
// on exactly one day: run totals from each run's span, and every metric by its attributes. A
// cumulative metric's total is its last value in the day; a delta metric's is the day's sum.
func rollDay(ctx context.Context, r store.Reader, day time.Time) error {
	var hours []time.Time
	for i := 0; i < 24; i++ {
		hours = append(hours, day.Add(time.Duration(i)*time.Hour))
	}
	files, err := ReadHours(ctx, r, []string{store.Traces, store.Metrics}, hours)
	if err != nil {
		return err
	}
	// Asked before the runs rollup is written, which would change the answer.
	partial, err := costPartial(ctx, r, day)
	if err != nil {
		return err
	}
	d := "DATE " + literal(day.Format("2006-01-02"))
	if err := writeRollups(ctx, r, day, store.Daily,
		macroSQL()+batchSQL(files.Batches)+combinedSQL(files.Parts), dayRunsSQL(d), dayMetricsSQL(d)); err != nil {
		return err
	}
	if partial {
		return nil
	}
	return rollDayCost(ctx, r, day)
}

// dayRunsSQL and dayMetricsSQL are a day's rollup rows, from spans and metric_points holding the
// records received that day. Rolling a day up and answering a day with no rollup yet from its
// records both use them, so the two cannot differ.
func dayRunsSQL(day string) string {
	return fmt.Sprintf(`SELECT %s AS day, lane, model, outcome, harness, repo, count(*) AS runs,
  sum(cost_usd) AS cost_usd,
  sum(TRY_CAST(attr(attributes, 'gen_ai.usage.input_tokens') AS BIGINT)) AS input_tokens,
  sum(TRY_CAST(attr(attributes, 'gen_ai.usage.output_tokens') AS BIGINT)) AS output_tokens,
  sum(duration_ms) AS duration_ms
FROM spans WHERE name = 'ynh.run' GROUP BY ALL`, day)
}

// dayMetricsSQL keeps each series apart by its full attributes, so two sessions' cumulative totals
// both count, then keeps only the allowed attributes (rollupAllowed) as it writes the day's
// rows, so nothing else becomes a rollup dimension kept for 13 months, outside erasure. Each row
// also carries series_start, the day the series started: the month's roll uses it to tell a
// session that continues from one day to the next from a different session, which the dropped ids
// no longer can.
func dayMetricsSQL(day string) string {
	return fmt.Sprintf(`WITH series AS (
  SELECT name, unit, type, temporality, service, attributes, resource, start_time,
         CAST(start_time AS DATE) AS series_start,
         arg_max(value, time) AS last, sum(value) AS sum, min(value) AS min, max(value) AS max,
         sum(count) AS count, count(*) AS points
  FROM metric_points GROUP BY name, unit, type, temporality, service, attributes, resource, start_time
)
SELECT %s AS day, name, unit, type, temporality, service, %s AS attributes,
  sum(CASE WHEN type = 'gauge' THEN NULL WHEN temporality = 'cumulative' THEN last ELSE sum END) AS total,
  sum(count) AS count, min(min) AS min, max(max) AS max, sum(points) AS points, series_start
FROM series GROUP BY ALL`, day, rollupDimensions("attributes"))
}

// rollupAllowed are the only data-point attributes a rollup keeps as dimensions; every other
// attribute is dropped from the rollup's row. A rollup lives 396 days, outside erasure (ADR-006
// rules 8 and 10), so a name is kept only once someone has read it and found it a kind of work
// with few values (a model, a token type, a decision), never one value per session, account or
// request. An id, an account, a new attribute nobody has read yet: none is kept until it is added
// here. The names are drawn from the pinned Claude Code list (internal/relay); all were seen
// exported by Claude Code 2.1.346 (ADR-006, ynw-p8t4i, ynr #162).
var rollupAllowed = []string{
	"model", "gen_ai.response.model", "gen_ai.request.model", "gen_ai.system",
	"gen_ai.provider.name", "gen_ai.operation.name", "type", "query_source", "speed", "effort",
	"decision", "source", "tool_name", "success", "terminal.type", "permission_mode",
}

// rollupDimensions is expr (a list of key/value attributes) with only the allowed ones.
func rollupDimensions(expr string) string {
	names := make([]string, len(rollupAllowed))
	for i, n := range rollupAllowed {
		names[i] = literal(n)
	}
	return fmt.Sprintf(`list_filter(%s, lambda a: list_contains([%s], a.k))`, expr, strings.Join(names, ", "))
}

// rollMonth writes a month's rollups from its days': run totals summed, and each metric's total
// summed for delta metrics and, for cumulative ones, taken from the last day of each series (told
// apart by series_start, since the ids are gone) and then summed across series.
func rollMonth(ctx context.Context, r store.Reader, month time.Time) error {
	var runs, metrics []string
	for d := month; d.Month() == month.Month(); d = d.AddDate(0, 0, 1) {
		for kind, list := range map[string]*[]string{store.RollupRuns: &runs, store.RollupMetrics: &metrics} {
			key := store.RollupKey(kind, store.Daily, d)
			if ok, err := exists(ctx, r, key); err != nil {
				return err
			} else if ok {
				p, err := localFile(ctx, r, key)
				if err != nil {
					return err
				}
				*list = append(*list, p)
			}
		}
	}
	m := "DATE " + literal(month.Format("2006-01-02"))
	setup := fmt.Sprintf("CREATE VIEW run_days AS %s;\nCREATE VIEW metric_days AS %s;",
		rollupSource(runs, runRollupCols), rollupSource(metrics, metricRollupCols))
	if err := rollMonthCost(ctx, r, month); err != nil {
		return err
	}
	return writeRollups(ctx, r, month, store.Monthly, setup,
		fmt.Sprintf(`SELECT %s AS day, lane, model, outcome, harness, repo, sum(runs) AS runs, sum(cost_usd) AS cost_usd,
  sum(input_tokens) AS input_tokens, sum(output_tokens) AS output_tokens, sum(duration_ms) AS duration_ms
FROM run_days GROUP BY ALL`, m),
		fmt.Sprintf(`WITH sessions AS (
  SELECT name, unit, type, temporality, service, %s AS attributes, series_start,
    CASE WHEN any_value(temporality) = 'cumulative' THEN arg_max(total, day) ELSE sum(total) END AS total,
    sum(count) AS count, min(min) AS min, max(max) AS max, sum(points) AS points
  FROM metric_days GROUP BY ALL
)
SELECT %s AS day, name, unit, type, temporality, service, attributes,
  sum(total) AS total, sum(count) AS count, min(min) AS min, max(max) AS max, sum(points) AS points
FROM sessions GROUP BY name, unit, type, temporality, service, attributes`, rollupDimensions("attributes"), m))
}

func writeRollups(ctx context.Context, r store.Reader, t time.Time, period, setup, runs, metrics string) error {
	db, err := sql.Open("duckdb", "")
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(ctx, setup); err != nil {
		return err
	}
	for kind, q := range map[string]string{store.RollupRuns: runs, store.RollupMetrics: metrics} {
		if err := writeRollup(ctx, db, r, kind, period, t, q); err != nil {
			return err
		}
	}
	return nil
}

// writeRollup writes q's rows from db as one kind's rollup.
func writeRollup(ctx context.Context, db *sql.DB, r store.Reader, kind, period string, t time.Time, q string) error {
	tmp, err := os.MkdirTemp("", "ynr-rollup-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	out := filepath.Join(tmp, kind+".parquet")
	if _, err := db.ExecContext(ctx, fmt.Sprintf("COPY (%s) TO %s (FORMAT parquet, COMPRESSION zstd, %s)", q, literal(out), schemaKV)); err != nil {
		return fmt.Errorf("%s %s rollup for %s: %w", period, kind, t.Format("2006-01-02"), err)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		return err
	}
	return r.Replace(ctx, store.RollupKey(kind, period, t), b)
}

// rollupSource reads rollup files, or is empty with the rollup's columns.
func rollupSource(files []string, cols string) string {
	if len(files) == 0 {
		return "SELECT " + cols + " WHERE false"
	}
	return "SELECT * FROM " + parquet(files)
}

func exists(ctx context.Context, r store.Reader, key string) (bool, error) {
	keys, err := r.List(ctx, key[:strings.LastIndexByte(key, '/')+1])
	return slices.Contains(keys, key), err
}

// rollupFiles are the rollups covering a window, in whole days: a month's rollup where the
// window holds the whole month, and the days' rollups otherwise. covered are the days they
// cover.
func rollupFiles(ctx context.Context, r store.Reader, kind string, since, until time.Time) (out []string, covered map[time.Time]bool, err error) {
	covered = map[time.Time]bool{}
	from, to := since.UTC().Truncate(24*time.Hour), until.UTC()
	for d := from; d.Before(to); {
		month := time.Date(d.Year(), d.Month(), 1, 0, 0, 0, 0, time.UTC)
		next := month.AddDate(0, 1, 0)
		if d.Equal(month) && !next.After(to) {
			key := store.RollupKey(kind, store.Monthly, month)
			ok, err := exists(ctx, r, key)
			if err != nil {
				return nil, nil, err
			}
			if ok {
				p, err := localFile(ctx, r, key)
				if err != nil {
					return nil, nil, err
				}
				out = append(out, p)
				for m := month; m.Before(next); m = m.AddDate(0, 0, 1) {
					covered[m] = true
				}
				d = next
				continue
			}
		}
		key := store.RollupKey(kind, store.Daily, d)
		ok, err := exists(ctx, r, key)
		if err != nil {
			return nil, nil, err
		}
		if ok {
			p, err := localFile(ctx, r, key)
			if err != nil {
				return nil, nil, err
			}
			out = append(out, p)
			covered[d] = true
		}
		d = d.AddDate(0, 0, 1)
	}
	return out, covered, nil
}

// hasRecords reports whether anything was received on a day for a signal, batches or compacted
// parts, with two listings rather than one for each of its hours.
func hasRecords(ctx context.Context, r store.Reader, signal string, day time.Time) (bool, error) {
	for _, p := range []string{HourPrefix(signal, day), store.CompactedPrefix(signal, day)} {
		keys, err := r.List(ctx, p[:strings.LastIndex(strings.TrimSuffix(p, "/"), "/")+1])
		if err != nil || len(keys) > 0 {
			return len(keys) > 0, err
		}
	}
	return false, nil
}

// runRollups answers a long-range query from the rollups for the days that have them, and from
// the records received on the days that do not yet: rollups are written after a day closes, so
// the open day, and a closed day whose rollup is not written yet, have none. Each day is counted
// once, by the day its records were received, as a rollup counts it, whole days either way.
// Unshipped records count as received now, as they would be if ynr serve shipped them now.
func runRollups(ctx context.Context, r store.Reader, unshipped Unshipped, q *Query, p Params) (*Result, error) {
	if q.CostRollup {
		return costRollups(ctx, r, unshipped, q, p)
	}
	runs, runDays, err := rollupFiles(ctx, r, store.RollupRuns, p.Since, p.Until)
	if err != nil {
		return nil, err
	}
	metrics, metricDays, err := rollupFiles(ctx, r, store.RollupMetrics, p.Since, p.Until)
	if err != nil {
		return nil, err
	}
	db, err := sql.Open("duckdb", "")
	if err != nil {
		return nil, err
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	setup := macroSQL() + fmt.Sprintf(`
CREATE TABLE open_runs AS SELECT %s WHERE false;
CREATE TABLE open_metrics AS SELECT %s WHERE false;`, runRollupCols, metricRollupCols)
	if _, err := db.ExecContext(ctx, setup); err != nil {
		return nil, err
	}
	res := &Result{}
	for d := p.Since.UTC().Truncate(24 * time.Hour); d.Before(p.Until.UTC()); d = d.AddDate(0, 0, 1) {
		var sigs []string
		insert := map[string]string{}
		if slices.Contains(q.Signals, store.Traces) && !runDays[d] {
			sigs, insert[store.Traces] = append(sigs, store.Traces), "INSERT INTO open_runs BY NAME "+dayRunsSQL("DATE "+literal(d.Format("2006-01-02")))
		}
		if slices.Contains(q.Signals, store.Metrics) && !metricDays[d] {
			sigs, insert[store.Metrics] = append(sigs, store.Metrics), "INSERT INTO open_metrics BY NAME "+dayMetricsSQL("DATE "+literal(d.Format("2006-01-02")))
		}
		spooled := map[string][]string{}
		if d.Equal(unshipped.Received.UTC().Truncate(24 * time.Hour)) {
			spooled = unshipped.Batches
		}
		var have []string
		for _, sig := range sigs {
			ok, err := hasRecords(ctx, r, sig, d)
			if err != nil {
				return nil, err
			}
			if ok || len(spooled[sig]) > 0 {
				have = append(have, sig)
			}
		}
		if len(have) == 0 {
			continue
		}
		var hours []time.Time
		for i := 0; i < 24; i++ {
			hours = append(hours, d.Add(time.Duration(i)*time.Hour))
		}
		files, err := ReadHours(ctx, r, have, hours)
		if err != nil {
			return nil, err
		}
		for _, sig := range have {
			files.Batches[sig] = append(files.Batches[sig], spooled[sig]...)
		}
		// The views are redefined for each day, so each is counted on its own.
		if _, err := db.ExecContext(ctx, batchSQL(files.Batches)+combinedSQL(files.Parts)); err != nil {
			return nil, fmt.Errorf("query: preparing the views: %w", err)
		}
		for _, sig := range have {
			if _, err := db.ExecContext(ctx, insert[sig]); err != nil {
				return nil, fmt.Errorf("query: reading %s on %s: %w", sig, d.Format("2006-01-02"), err)
			}
			res.FromRecords = true
			res.Files += len(files.Parts[sig]) + len(files.Batches[sig])
		}
	}
	views := fmt.Sprintf("CREATE VIEW run_rollups AS %s UNION ALL BY NAME SELECT * FROM open_runs;\n"+
		"CREATE VIEW metric_rollups AS %s UNION ALL BY NAME SELECT * FROM open_metrics;",
		rollupSource(runs, runRollupCols), rollupSource(metrics, metricRollupCols))
	if _, err := db.ExecContext(ctx, views); err != nil {
		return nil, err
	}
	rq := *q
	rq.SQL = q.RollupSQL
	out, err := runOn(ctx, db, &rq, p)
	if out != nil {
		out.Files, out.FromRollups, out.FromRecords = res.Files+len(runs)+len(metrics), true, res.FromRecords
	}
	return out, err
}
