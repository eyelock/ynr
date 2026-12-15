package query

import (
	"fmt"
	"time"
)

// QuietAfter is how long a session with no vendor spans is left open before it is shown stale.
// ynh flushes ynh.session.started at launch and exports the ynh.session span only when the
// session ends, so a crashed session never closes: it can only go quiet. A live seat's vendor
// spans (a model request, a tool call) arrive within minutes, even through a long task, so half
// an hour of silence is a session that is gone, not one that is thinking (ynr #197).
const QuietAfter = 30 * time.Minute

// Open and stale are the outcomes a run with no ynh.session span yet shows as.
const (
	OutcomeOpen  = "(open)"
	OutcomeStale = "(stale)"
)

// openRunsCTE is the CTE named open_runs: one row for each session that was launched in the window
// (its ynh.session.started event, keyed by ynh.session.id, the run identity of ynr #198) and has
// no ynh.session span by $until. Its state is open, or stale when its newest vendor span, or its
// start when it has none, is older than QuietAfter before $until. $until is the clock, so a
// query over a past window reads the state as it was then, and a test needs no clock of its own.
var openRunsCTE = fmt.Sprintf(`open_runs AS (
  SELECT sid, min(time) AS started, min(trace_id) AS trace_id, any_value(lane) AS lane,
         any_value(item_key) AS item_key, any_value(actor) AS actor,
         any_value(coalesce(harness, pick(resource, attributes, 'ynh.harness.name'))) AS seat
  FROM (SELECT *, pick(resource, attributes, 'ynh.session.id') AS sid FROM logs WHERE event = 'ynh.session.started')
  WHERE sid IS NOT NULL AND time >= $since AND time < $until AND ($lane = '' OR lane = $lane) AND labels_match(labels, $labels)
    AND sid NOT IN (SELECT pick(resource, attributes, 'ynh.session.id') FROM spans
                    WHERE name = 'ynh.session' AND time < $until AND pick(resource, attributes, 'ynh.session.id') IS NOT NULL)
  GROUP BY sid
), seen AS (
  SELECT pick(resource, attributes, 'ynh.session.id') AS sid, max(time) AS last_span
  FROM spans WHERE name <> 'ynh.session' AND time < $until GROUP BY ALL
), open_state AS (
  SELECT o.*, greatest(o.started, coalesce(s.last_span, o.started)) AS last_seen,
         CASE WHEN $until - greatest(o.started, coalesce(s.last_span, o.started)) > INTERVAL '%d seconds'
              THEN '%s' ELSE '%s' END AS outcome
  FROM open_runs o LEFT JOIN seen s USING (sid)
)`, int(QuietAfter.Seconds()), OutcomeStale, OutcomeOpen)

// endedRunsCTE is the CTE named ended_runs: a seat launched with ynh run writes a ynh.session span
// when it ends and never a ynh.run span (ynh.run is ynh agent run's alone), so without it the seat
// would leave runs and recent the moment it closed. One row for each ynh.session span in the window,
// whatever else shares its trace: ynh agent run never writes ynh.session, so a ynh.session span is
// always a distinct ynh run launch, and a ynh.run span in the same trace (a parent or a child, since
// both join an inherited TRACEPARENT) is a different run, counted from its own span. Its outcome is
// the span's ynh.session.outcome, and its duration the span's.
const endedRunsCTE = `ended_runs AS (
  SELECT time, lane, item_key, actor, trace_id, duration_ms,
         coalesce(pick(resource, attributes, 'ynh.session.outcome'), '(none)') AS outcome
  FROM spans
  WHERE name = 'ynh.session' AND time >= $since AND time < $until AND ($lane = '' OR lane = $lane) AND labels_match(labels, $labels)
)`
