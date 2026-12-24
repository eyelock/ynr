//go:build full

package query

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/eyelock/ynr/internal/store"
)

// What runs cost, rolled up (ynr #241). A run's model-call spans and its ynh.run span report the
// same spend, and can be received on different days. So a day is counted beside the costLookback
// days before it: a run is counted from what the first of those days to hold it has, its
// vendor spans if that day has any and its ynh.run span if not, and everything else it reports is
// dropped. That reads only the past, so rolling a day up gives the same rows whenever it is done,
// and a rollup keeps no run id.
const costLookback = 7

const costRollupCols = `NULL::DATE AS day, NULL::VARCHAR AS lane, NULL::VARCHAR AS model, NULL::BIGINT AS runs,
  NULL::DOUBLE AS cost_usd, NULL::HUGEINT AS input_tokens, NULL::HUGEINT AS output_tokens,
  NULL::HUGEINT AS cache_read_tokens, NULL::HUGEINT AS cache_creation_tokens`

func dateSQL(d time.Time) string { return "DATE " + literal(d.Format("2006-01-02")) }

// dayCostSQL is a day's cost rows, from the table usage holding that day and the days before it.
// A run is counted in runs on the first day it was received with a model.
func dayCostSQL(day time.Time) string {
	d := dateSQL(day)
	return fmt.Sprintf(`WITH seen AS (
  SELECT *, min(day) OVER (PARTITION BY run) AS start FROM usage WHERE day BETWEEN %[1]s - %[2]d AND %[1]s
), sourced AS (
  SELECT *, bool_or(vendor AND day = start) OVER (PARTITION BY run) AS from_vendor FROM seen
), kept AS (
  SELECT *, min(day) OVER (PARTITION BY run, model) AS first_day FROM sourced WHERE vendor = from_vendor
)
SELECT %[1]s AS day, lane, model, count(DISTINCT run) FILTER (WHERE first_day = day) AS runs,
  sum(cost_usd) AS cost_usd, sum(input_tokens) AS input_tokens, sum(output_tokens) AS output_tokens,
  sum(cache_read_tokens) AS cache_read_tokens, sum(cache_creation_tokens) AS cache_creation_tokens
FROM kept WHERE day = %[1]s GROUP BY lane, model`, d, costLookback)
}

// usageTable holds, in db, what runs reported on each day it has read.
type usageTable struct {
	db        *sql.DB
	r         store.Reader
	unshipped Unshipped
	read      map[time.Time]int // files read for each day, 0 for a day with no records
}

func newUsageTable(ctx context.Context, db *sql.DB, r store.Reader, u Unshipped) (*usageTable, error) {
	_, err := db.ExecContext(ctx, macroSQL()+`
CREATE TABLE usage (day DATE, run VARCHAR, vendor BOOLEAN, lane VARCHAR, model VARCHAR, input_tokens BIGINT,
  output_tokens BIGINT, cache_read_tokens BIGINT, cache_creation_tokens BIGINT, cost_usd DOUBLE);`)
	return &usageTable{db: db, r: r, unshipped: u, read: map[time.Time]int{}}, err
}

// day reads the records received on d, once, and reports how many files held them.
func (t *usageTable) day(ctx context.Context, d time.Time) (int, error) {
	if n, ok := t.read[d]; ok {
		return n, nil
	}
	var spooled []string
	if d.Equal(t.unshipped.Received.UTC().Truncate(24 * time.Hour)) {
		spooled = t.unshipped.Batches[store.Traces]
	}
	ok, err := hasRecords(ctx, t.r, store.Traces, d)
	if err != nil || (!ok && len(spooled) == 0) {
		return 0, err
	}
	var hours []time.Time
	for i := 0; i < 24; i++ {
		hours = append(hours, d.Add(time.Duration(i)*time.Hour))
	}
	files, err := ReadHours(ctx, t.r, []string{store.Traces}, hours)
	if err != nil {
		return 0, err
	}
	files.Batches[store.Traces] = append(files.Batches[store.Traces], spooled...)
	if _, err := t.db.ExecContext(ctx, batchSQL(files.Batches)+combinedSQL(files.Parts)); err != nil {
		return 0, fmt.Errorf("query: preparing the views: %w", err)
	}
	if _, err := t.db.ExecContext(ctx, fmt.Sprintf(`INSERT INTO usage BY NAME
SELECT %s AS day, coalesce(session_of(resource, attributes), trace_id) AS run, name <> 'ynh.run' AS vendor, lane,
%s
FROM spans WHERE %s`, dateSQL(d), usageColumns, usageSpans)); err != nil {
		return 0, fmt.Errorf("query: reading %s on %s: %w", store.Traces, d.Format("2006-01-02"), err)
	}
	t.read[d] = len(files.Parts[store.Traces]) + len(files.Batches[store.Traces])
	return t.read[d], nil
}

// rows reads d and, where d holds anything, the days before it, and returns d's cost rows' SQL and
// the files d was read from.
func (t *usageTable) rows(ctx context.Context, d time.Time) (string, int, error) {
	n, err := t.day(ctx, d)
	if err != nil || n == 0 {
		return "", 0, err
	}
	for i := 1; i <= costLookback; i++ {
		if _, err := t.day(ctx, d.AddDate(0, 0, -i)); err != nil {
			return "", 0, err
		}
	}
	return dayCostSQL(d), n, nil
}

func rollDayCost(ctx context.Context, r store.Reader, day time.Time) error {
	db, err := sql.Open("duckdb", "")
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	t, err := newUsageTable(ctx, db, r, Unshipped{})
	if err != nil {
		return err
	}
	q, _, err := t.rows(ctx, day)
	if err != nil {
		return err
	}
	if q == "" {
		q = "SELECT " + costRollupCols + " WHERE false"
	}
	return writeRollup(ctx, db, r, store.RollupCost, store.Daily, day, q)
}

// costPartial reports whether a day was rolled up with no cost rollup and may since have lost
// records, so what remains cannot say what it cost. Retention deletes the oldest hours first, so a
// day is whole while any records received before it are still there.
func costPartial(ctx context.Context, r store.Reader, day time.Time) (bool, error) {
	runs, err := exists(ctx, r, store.RollupKey(store.RollupRuns, store.Daily, day))
	if err != nil || !runs {
		return false, err
	}
	cost, err := exists(ctx, r, store.RollupKey(store.RollupCost, store.Daily, day))
	if err != nil || cost {
		return false, err
	}
	for _, sig := range signals {
		for _, prefix := range []string{sig.name + "/", "compacted/" + sig.name + "/"} {
			keys, err := r.List(ctx, prefix)
			if err != nil {
				return false, err
			}
			for _, k := range keys {
				if from, _, _, ok := store.Span(k); ok && from.Before(day) {
					return false, nil
				}
			}
		}
	}
	return true, nil
}

// backfillCost adds the cost rollup a day rolled up by an earlier ynr lacks, unless the day may
// have lost records.
func backfillCost(ctx context.Context, r store.Reader, day time.Time) error {
	partial, err := costPartial(ctx, r, day)
	if err != nil || partial {
		return err
	}
	return rollDayCost(ctx, r, day)
}

// rollMonthCost sums a month's days. A month holding a day rolled up before there was a cost
// rollup gets none, so that day is still answered on its own.
func rollMonthCost(ctx context.Context, r store.Reader, month time.Time) error {
	var days []string
	for d := month; d.Month() == month.Month(); d = d.AddDate(0, 0, 1) {
		runs, err := exists(ctx, r, store.RollupKey(store.RollupRuns, store.Daily, d))
		if err != nil {
			return err
		}
		key := store.RollupKey(store.RollupCost, store.Daily, d)
		ok, err := exists(ctx, r, key)
		if err != nil {
			return err
		}
		if !ok {
			if runs {
				return nil
			}
			continue
		}
		p, err := localFile(ctx, r, key)
		if err != nil {
			return err
		}
		days = append(days, p)
	}
	db, err := sql.Open("duckdb", "")
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	return writeRollup(ctx, db, r, store.RollupCost, store.Monthly, month, fmt.Sprintf(`SELECT %s AS day, lane, model,
  sum(runs) AS runs, sum(cost_usd) AS cost_usd, sum(input_tokens) AS input_tokens, sum(output_tokens) AS output_tokens,
  sum(cache_read_tokens) AS cache_read_tokens, sum(cache_creation_tokens) AS cache_creation_tokens
FROM (%s) GROUP BY lane, model`, dateSQL(month), rollupSource(days, costRollupCols)))
}

// costRollups is runRollups for cost: the cost rollups for the days that have them, else the
// day's records, else (a day rolled up before there was a cost rollup, its records gone or partly
// gone) its run
// rollup, which counts ynh.run spans only and earns the answer a note.
func costRollups(ctx context.Context, r store.Reader, unshipped Unshipped, q *Query, p Params) (*Result, error) {
	files, covered, err := rollupFiles(ctx, r, store.RollupCost, p.Since, p.Until)
	if err != nil {
		return nil, err
	}
	db, err := sql.Open("duckdb", "")
	if err != nil {
		return nil, err
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	t, err := newUsageTable(ctx, db, r, unshipped)
	if err != nil {
		return nil, err
	}
	if _, err := db.ExecContext(ctx, "CREATE TABLE open_cost AS SELECT "+costRollupCols+" WHERE false"); err != nil {
		return nil, err
	}
	res := &Result{}
	var note string
	for d := p.Since.UTC().Truncate(24 * time.Hour); d.Before(p.Until.UTC()); d = d.AddDate(0, 0, 1) {
		if covered[d] {
			continue
		}
		partial, err := costPartial(ctx, r, d)
		if err != nil {
			return nil, err
		}
		var rows string
		var n int
		if !partial {
			if rows, n, err = t.rows(ctx, d); err != nil {
				return nil, err
			}
		}
		if rows != "" {
			res.FromRecords, res.Files = true, res.Files+n
		} else {
			key := store.RollupKey(store.RollupRuns, store.Daily, d)
			ok, err := exists(ctx, r, key)
			if err != nil {
				return nil, err
			}
			if !ok {
				continue
			}
			f, err := localFile(ctx, r, key)
			if err != nil {
				return nil, err
			}
			note = q.RollupNote
			rows = "SELECT day, lane, model, runs, cost_usd, input_tokens, output_tokens FROM " + parquet([]string{f})
			res.Files++
		}
		if _, err := db.ExecContext(ctx, "INSERT INTO open_cost BY NAME "+rows); err != nil {
			return nil, err
		}
	}
	if _, err := db.ExecContext(ctx, fmt.Sprintf("CREATE VIEW cost_rollups AS %s UNION ALL BY NAME SELECT * FROM open_cost",
		rollupSource(files, costRollupCols))); err != nil {
		return nil, err
	}
	rq := *q
	rq.SQL = q.RollupSQL
	out, err := runOn(ctx, db, &rq, p)
	if out != nil {
		out.Files, out.FromRollups, out.FromRecords = res.Files+len(files), true, res.FromRecords
		out.Note = note
	}
	return out, err
}
