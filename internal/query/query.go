// Package query holds the named queries (ADR-005): written once in DuckDB SQL over the store's
// records, and used by both ynr query and, later, the dashboard. The engine that runs them needs
// DuckDB, so only the full build has it (ADR-001); this file is shared by both builds.
package query

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/eyelock/ynr/internal/store"
)

// ErrSlim is returned by Run in the slim build, which has no DuckDB.
var ErrSlim = errors.New("queries need the full build of ynr, which includes DuckDB")

// Query is one named query.
type Query struct {
	Name string
	// Help is one line for ynr query's list.
	Help string
	// Arg names the query's one positional argument, such as an item key; empty for none.
	Arg string
	// Since is how far back the query looks when --since is not given.
	Since time.Duration
	// Signals are the signals the query reads; the others are not opened.
	Signals []string
	// Indexed queries read only the hours the item index names for the item in Arg.
	Indexed bool
	// Mentions, where set, is text that every record the query uses carries, given its argument. A
	// spool line without it cannot change the answer, so a direct read of the spool skips it unparsed.
	Mentions func(arg string) string
	// Lookback is how much further back than its window the query reads: a session still running in
	// the window recorded its start before it.
	Lookback time.Duration
	// LabelLookback is the Lookback under --label, for a query that reads nothing before its window
	// otherwise: the started event that names a running session's labels may be older than it.
	LabelLookback time.Duration
	// RollupSQL, where set, answers windows longer than LongRange from the rollups, over the
	// views run_rollups and metric_rollups, in whole days. Days with no rollup yet are in the
	// views too, computed from their records.
	RollupSQL string
	// CostRollup says RollupSQL reads cost_rollups, which count vendor model-call spans too, and
	// RollupNote is the Note of an answer that had to leave some of them out.
	CostRollup bool
	RollupNote string
	// SQL is DuckDB SQL over spans, logs and metric_points (batches.sql), with the
	// named parameters $since and $until (timestamps), $arg, $lane and $labels (text; match $labels with labels_match).
	SQL string
}

// Params are a query's inputs.
type Params struct {
	Arg          string
	Since, Until time.Time
	Lane         string
	// Labels are the run labels every row must carry, each as key:value (ADR-006 rule 10).
	Labels []string
}

// Result is a query's rows, in its columns' order. Values are strings, numbers, booleans, times
// or nil.
type Result struct {
	Columns []string
	Rows    [][]any
	// Files is how many parts, batches or rollups a direct read opened, for tests and debugging.
	Files int
	// FromRollups says the answer came from the rollups, in whole days. FromRecords says it also
	// holds days with no rollup yet (the open day, a closed day not rolled up), read from their
	// records and counted whole, as a rollup counts them.
	FromRollups, FromRecords bool
	// Note says what the answer leaves out, or is empty.
	Note string
	// Removed names each service whose spool files were removed, to keep within the limit, from
	// inside the window.
	Removed []Removed
}

// Removed is one service's removals: files written up to Through are gone.
type Removed struct {
	Service string    `json:"service"`
	Through time.Time `json:"through"`
}

// LongRange is the longest window a query with rollups answers from records; longer windows
// read the rollups (ADR-005).
const LongRange = 7 * 24 * time.Hour

// Hours are the hours whose batches can hold records from since to until: a record is never
// received before it happens, and an hour either side covers clock skew between machines.
func Hours(since, until time.Time) []time.Time {
	var out []time.Time
	for h := since.UTC().Truncate(time.Hour).Add(-time.Hour); !h.After(until.UTC().Add(time.Hour)); h = h.Add(time.Hour) {
		out = append(out, h)
	}
	return out
}

// HourPrefix is where a signal's batches received in an hour are, as store.BatchKey lays them out.
func HourPrefix(signal string, h time.Time) string {
	h = h.UTC()
	return fmt.Sprintf("%s/%04d/%02d/%02d/%02d/", signal, h.Year(), int(h.Month()), h.Day(), h.Hour())
}

// Lookup finds a named query.
func Lookup(name string) (*Query, bool) {
	for i := range Catalogue {
		if Catalogue[i].Name == name {
			return &Catalogue[i], true
		}
	}
	return nil, false
}

// Names lists the named queries, sorted.
func Names() []string {
	var out []string
	for _, q := range Catalogue {
		out = append(out, q.Name)
	}
	sort.Strings(out)
	return out
}

// Check validates params against the query before it runs.
func (q *Query) Check(p Params) error {
	switch {
	case q.Arg != "" && strings.TrimSpace(p.Arg) == "":
		return fmt.Errorf("%s needs %s", q.Name, q.Arg)
	case q.Arg == "" && p.Arg != "":
		return fmt.Errorf("%s takes no argument", q.Name)
	case !p.Since.Before(p.Until):
		return errors.New("--since must be before --until")
	case len(p.Labels) > 0 && q.RollupSQL != "" && p.Until.Sub(p.Since) > LongRange:
		return fmt.Errorf("--label cannot filter %s over more than %s: the rollups it reads keep no labels; narrow the window", q.Name, LongRange)
	}
	for _, l := range p.Labels {
		if err := CheckLabel(l); err != nil {
			return err
		}
	}
	return nil
}

// The item events a seat's claim script emits (ynr #199), read like ynf.item.key: an item is the
// span of time between a claim and its release or close, inside the run named by ynh.session.id.
const (
	EventItemClaimed  = "ynh.item.claimed"
	EventItemReleased = "ynh.item.released"
	EventItemClosed   = "ynh.item.closed"
)

// Catalogue is every named query. A run is a ynh.run span (one per ynh agent run, whether a
// factory or a person started it; ynf stamps the lane on a factory's) or a ynh.session launch.
var Catalogue = []Query{
	{
		Name:    "runs",
		Help:    "runs by outcome for each lane, running sessions as (open) and quiet ones as (stale) (--lane or --label to pick)",
		Since:   24 * time.Hour,
		Signals: []string{store.Traces, store.Logs},
		SQL: `
WITH ` + openRunsCTE + `, ` + endedRunsCTE + `, all_runs AS (
  SELECT coalesce(lane, '(by hand)') AS lane, coalesce(outcome, '(none)') AS outcome,
         count(*) AS runs, round(median(duration_ms) / 1000, 1) AS median_s,
         round(sum(cost_usd), 4) AS cost_usd, max(time) AS last
  FROM spans
  WHERE name = 'ynh.run' AND time >= $since AND time < $until AND ($lane = '' OR lane = $lane) AND labels_match(labels, $labels)
  GROUP BY ALL
  UNION ALL
  SELECT coalesce(lane, '(by hand)'), outcome, count(*), NULL::DOUBLE, NULL::DOUBLE, max(last_seen)
  FROM open_state GROUP BY ALL
  UNION ALL
  SELECT coalesce(lane, '(by hand)'), outcome, count(*), round(median(duration_ms) / 1000, 1), NULL::DOUBLE, max(time)
  FROM ended_runs GROUP BY ALL
)
SELECT * FROM all_runs
ORDER BY lane, runs DESC, outcome`,
		RollupSQL: `
SELECT coalesce(lane, '(by hand)') AS lane, coalesce(outcome, '(none)') AS outcome,
       sum(runs) AS runs, NULL::DOUBLE AS median_s, round(sum(cost_usd), 4) AS cost_usd, max(day) AS last
FROM run_rollups
WHERE $lane = '' OR lane = $lane
GROUP BY ALL
ORDER BY lane, runs DESC, outcome`,
	},
	{
		Name:    "recent",
		Help:    "the latest runs, newest first, with their trace ids; a running session is (open), a quiet one (stale) (--lane or --label to pick)",
		Since:   24 * time.Hour,
		Signals: []string{store.Traces, store.Logs},
		SQL: `
WITH ` + openRunsCTE + `, ` + endedRunsCTE + `, all_runs AS (
  SELECT time, coalesce(lane, '(by hand)') AS lane, item_key AS item, actor, coalesce(outcome, '(none)') AS outcome,
         model, round(duration_ms / 1000, 1) AS duration_s, round(cost_usd, 4) AS cost_usd, trace_id
  FROM spans
  WHERE name = 'ynh.run' AND time >= $since AND time < $until AND ($lane = '' OR lane = $lane) AND labels_match(labels, $labels)
  UNION ALL
  SELECT started, coalesce(lane, '(by hand)'), item_key, actor, outcome, NULL, NULL::DOUBLE, NULL::DOUBLE, trace_id
  FROM open_state
  UNION ALL
  SELECT time, coalesce(lane, '(by hand)'), item_key, actor, outcome, NULL, round(duration_ms / 1000, 1), NULL::DOUBLE, trace_id
  FROM ended_runs
)
SELECT * FROM all_runs
ORDER BY time DESC
LIMIT 200`,
	},
	{
		Name:    "items",
		Help:    "the work items seen lately, most recent first, with their last outcome and how many times a seat claimed them",
		Since:   7 * 24 * time.Hour,
		Signals: []string{store.Traces, store.Logs},
		SQL: `
WITH seen AS (
  SELECT item_key, lane, time, step_id, trace_id, outcome, NULL AS claim, NULL AS session_id
  FROM spans WHERE item_key IS NOT NULL AND time >= $since AND time < $until AND ($lane = '' OR lane = $lane) AND labels_match(labels, $labels)
  UNION ALL
  SELECT item_key, lane, time, step_id, trace_id, outcome, event, session_id
  FROM logs WHERE item_key IS NOT NULL AND event IN ('` + EventItemClaimed + `', '` + EventItemReleased + `', '` + EventItemClosed + `')
    AND time >= $since AND time < $until AND ($lane = '' OR lane = $lane) AND labels_match(labels, $labels)
)
SELECT item_key AS item, any_value(lane) AS lane, min(time) AS first_seen, max(time) AS last_seen,
       count(DISTINCT step_id) AS steps, count(DISTINCT trace_id) AS traces,
       count(*) FILTER (WHERE claim = '` + EventItemClaimed + `') AS claims, count(DISTINCT session_id) AS sessions,
       arg_max(coalesce(outcome, CASE claim WHEN '` + EventItemClosed + `' THEN 'closed' WHEN '` + EventItemReleased + `' THEN 'released' WHEN '` + EventItemClaimed + `' THEN 'claimed' END), time)
         FILTER (WHERE outcome IS NOT NULL OR claim IS NOT NULL) AS last_outcome
FROM seen
GROUP BY item_key
ORDER BY last_seen DESC
LIMIT 200`,
	},
	{
		Name:    "item",
		Help:    "what happened to one work item, by its key: its steps, runs, claims and events in order",
		Arg:     "<item key>",
		Indexed: true,
		Since:   7 * 24 * time.Hour,
		Signals: []string{store.Traces, store.Logs},
		SQL: `
SELECT time, 'span' AS record, name, service, actor, outcome, round(duration_ms, 1) AS duration_ms,
       step_id, trace_id, span_id, session_id AS session, harness AS seat
FROM spans
WHERE item_key = $arg AND time >= $since AND time < $until AND labels_match(labels, $labels)
UNION ALL
SELECT time, 'event', event, service, actor, outcome, NULL, step_id, trace_id, span_id, session_id, harness
FROM logs
WHERE item_key = $arg AND event IS NOT NULL AND time >= $since AND time < $until AND labels_match(labels, $labels)
ORDER BY time, record DESC, name`,
	},
	{
		Name:    "trace",
		Help:    "one trace's spans as a tree, by trace id",
		Arg:     "<trace id>",
		Since:   7 * 24 * time.Hour,
		Signals: []string{store.Traces},
		SQL: `
WITH RECURSIVE t AS (
  SELECT * FROM spans WHERE trace_id = lower($arg) AND time >= $since AND time < $until
), tree AS (
  SELECT span_id, 0 AS depth, [time] AS path FROM t
  WHERE parent_span_id IS NULL OR parent_span_id NOT IN (SELECT span_id FROM t)
  UNION ALL
  SELECT t.span_id, tree.depth + 1, list_append(tree.path, t.time)
  FROM t JOIN tree ON t.parent_span_id = tree.span_id
  WHERE tree.depth < 64
)
SELECT t.time, tree.depth, t.name, t.service, t.actor, t.kind, t.status, t.outcome,
       round(t.duration_ms, 1) AS duration_ms, t.span_id, t.parent_span_id
FROM t JOIN tree USING (span_id)
ORDER BY tree.path, t.span_id`,
	},
	{
		Name:    "cost",
		Help:    "what runs cost and the tokens they used, by seat and model: vendor spans summed into their run by ynh.session.id (--label wheelhouse:<name> or seat:<command> to pick)",
		Since:   7 * 24 * time.Hour,
		Signals: []string{store.Traces, store.Logs},
		SQL:     costSQL,

		LabelLookback: sessionLookback,
		CostRollup:    true,
		RollupNote: "some days in this window were rolled up before ynr counted vendor spend and their records " +
			"are gone or partly gone: for those days, spend that only vendor model-call spans report is left out",
		RollupSQL: `
SELECT '(all seats)' AS seat, coalesce(model, '(unknown)') AS model, sum(runs) AS runs, round(sum(cost_usd), 4) AS cost_usd,
       sum(input_tokens) AS input_tokens, sum(output_tokens) AS output_tokens,
       sum(cache_read_tokens) AS cache_read_tokens, sum(cache_creation_tokens) AS cache_creation_tokens
FROM cost_rollups
WHERE $lane = '' OR lane = $lane
GROUP BY ALL
ORDER BY cost_usd DESC NULLS LAST, model`,
	},
	sessionsQuery,
	sessionQuery,
	sessionAttributesQuery,
	spanAttributesQuery,
	claudeSeats,
	claudeSubagents,
	claudeAccounts,
}
