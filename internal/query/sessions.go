package query

import (
	"fmt"
	"strings"
	"time"

	"github.com/eyelock/ynr/internal/store"
)

// The queries over sessions, one ynh run launch each, named by ynh.session.id. sessions is a row
// for each session that ran in the window; session is what one of them recorded, in order.
//
// Neither shows what a person or a model wrote: a prompt or a response stays in its record.

// sessionsSQL joins what ynh says of a session (its start, its end) with what the vendor's spans
// say (its requests, tokens, cost and time). A session with vendor spans counts those; one without
// counts what its ynh.run span reported, as the cost query does. Each signal is read once, into sp
// and lg: a view named twice is planned and read twice. A session that recorded something in the
// window is listed even when its start was too long ago to have been read, with no start or seat.
var sessionsSQL = fmt.Sprintf(`
WITH sp AS MATERIALIZED (
  SELECT session_id, name, time, end_time, duration_ms, harness, focus, item_key, lane, trace_id, labels, cost_usd, attributes,
         parent_session(resource, attributes) AS parent
  FROM spans WHERE session_id IS NOT NULL AND time < $until
), lg AS MATERIALIZED (
  SELECT session_id, event, time, harness, focus, item_key, lane, trace_id, labels, attributes,
         parent_session(resource, attributes) AS parent
  FROM logs WHERE session_id IS NOT NULL AND time < $until
), starts AS (
  SELECT session_id AS sid, min(time) AS started, any_value(harness) AS seat, any_value(focus) AS focus,
         any_value(attr(attributes, 'ynh.session.vendor')) AS vendor, any_value(parent) AS parent,
         any_value(item_key) AS item, any_value(lane) AS lane, any_value(trace_id) AS trace_id, any_value(labels) AS labels
  FROM lg WHERE event = 'ynh.session.started'
  GROUP BY session_id
), ends AS (
  SELECT session_id AS sid, min(time) AS started, max(end_time) AS ended, any_value(harness) AS seat, any_value(focus) AS focus,
         any_value(attr(attributes, 'ynh.session.vendor')) AS vendor, any_value(parent) AS parent,
         any_value(item_key) AS item, any_value(lane) AS lane, any_value(trace_id) AS trace_id, any_value(labels) AS labels,
         arg_max(coalesce(attr(attributes, 'ynh.session.outcome'), '(none)'), end_time) AS outcome,
         arg_max(TRY_CAST(attr(attributes, 'process.exit.code') AS INTEGER), end_time) AS exit_code
  FROM sp WHERE name = 'ynh.session'
  GROUP BY session_id
), known AS (
  SELECT sid, coalesce(e.started, s.started) AS started, e.ended, coalesce(e.seat, s.seat) AS seat,
         coalesce(e.focus, s.focus) AS focus, coalesce(e.vendor, s.vendor) AS vendor, coalesce(e.parent, s.parent) AS parent,
         coalesce(e.item, s.item) AS item, coalesce(e.lane, s.lane) AS lane, coalesce(e.trace_id, s.trace_id) AS trace_id,
         coalesce(e.labels, s.labels) AS labels, e.outcome, e.exit_code
  FROM starts s FULL JOIN ends e USING (sid)
), seen AS (
  SELECT sid, max(time) AS last_record FROM (
    SELECT session_id AS sid, time FROM sp WHERE name <> 'ynh.session'
    UNION ALL
    SELECT session_id, time FROM lg
  ) GROUP BY sid
), usage AS (
  SELECT session_id AS sid, name = 'claude_code.llm_request' AS vendor_span,
         TRY_CAST(coalesce(attr(attributes, 'gen_ai.usage.input_tokens'), attr(attributes, 'input_tokens')) AS BIGINT) AS input_tokens,
         TRY_CAST(coalesce(attr(attributes, 'gen_ai.usage.output_tokens'), attr(attributes, 'output_tokens')) AS BIGINT) AS output_tokens,
         coalesce(cost_usd, TRY_CAST(attr(attributes, 'cost_usd') AS DOUBLE)) AS cost_usd
  FROM sp WHERE name IN ('ynh.run', 'claude_code.llm_request')
), used AS (
  SELECT sid, sum(input_tokens) AS input_tokens, sum(output_tokens) AS output_tokens, sum(cost_usd) AS cost_usd,
         nullif(count(*) FILTER (WHERE vendor_span), 0) AS requests
  FROM (SELECT *, bool_or(vendor_span) OVER (PARTITION BY sid) AS has_vendor FROM usage)
  WHERE vendor_span OR NOT has_vendor
  GROUP BY sid
), spent AS (
  SELECT session_id AS sid,
         sum(duration_ms) FILTER (WHERE name = 'claude_code.llm_request') AS model_ms,
         sum(duration_ms) FILTER (WHERE name = 'claude_code.tool.execution') AS tool_ms,
         sum(duration_ms) FILTER (WHERE name = 'claude_code.tool.blocked_on_user') AS waiting_ms
  FROM sp WHERE name IN ('claude_code.llm_request', 'claude_code.tool.execution', 'claude_code.tool.blocked_on_user')
  GROUP BY session_id
), state AS (
  SELECT *, greatest(started, coalesce(ended, last_record, started)) AS last_seen FROM known FULL JOIN seen USING (sid)
)
SELECT st.sid AS session, coalesce(st.seat, '(unknown)') AS seat, st.parent, p.seat AS parent_seat, st.vendor, st.focus, st.item, st.lane,
       st.started, st.ended, st.last_seen,
       coalesce(st.outcome, CASE WHEN $until - st.last_seen > INTERVAL '%d seconds' THEN '%s' ELSE '%s' END) AS outcome, st.exit_code,
       round(CAST(date_diff('millisecond', st.started, st.ended) AS DOUBLE) / 1000, 1) AS duration_s,
       u.requests, u.input_tokens, u.output_tokens, round(u.cost_usd, 4) AS cost_usd,
       round(t.model_ms / 1000, 1) AS model_s, round(t.tool_ms / 1000, 1) AS tool_s, round(t.waiting_ms / 1000, 1) AS waiting_s,
       st.trace_id,
       array_to_string(list_sort(list_transform(map_entries(st.labels), lambda e: e.key || ':' || e.value)), ',') AS labels
FROM state st
LEFT JOIN known p ON p.sid = st.parent
LEFT JOIN used u ON u.sid = st.sid
LEFT JOIN spent t ON t.sid = st.sid
WHERE st.last_seen >= $since AND ($lane = '' OR st.lane = $lane) AND labels_match(st.labels, $labels)
ORDER BY coalesce(st.started, st.last_seen) DESC, st.sid
LIMIT 5000`, int(QuietAfter.Seconds()), OutcomeStale, OutcomeOpen)

var sessionsQuery = Query{
	Name:     "sessions",
	Help:     "the ynh run sessions that ran in the window, newest first: seat, parent, start, end, outcome, cost and where the time went (--lane or --label to pick)",
	Since:    24 * time.Hour,
	Lookback: 7 * 24 * time.Hour,
	Signals:  []string{store.Traces, store.Logs},
	Mentions: func(string) string { return "ynh.session.id" },
	SQL:      sessionsSQL,
}

// sessionKey is a session id as ynh records it: 32 lowercase hex digits. A person may paste it as a
// UUID; the query's SQL folds it the same way.
func sessionKey(arg string) string { return strings.ReplaceAll(strings.ToLower(arg), "-", "") }

// sessionQuery drops a row that is the same as another in every column and attribute: an event that
// was shipped twice.
var sessionQuery = Query{
	Name:     "session",
	Help:     "what one session recorded, by its ynh.session.id: its spans, its events and the sessions it started, in order",
	Arg:      "<session id>",
	Since:    7 * 24 * time.Hour,
	Signals:  []string{store.Traces, store.Logs},
	Mentions: sessionKey,
	SQL: `
WITH want AS (SELECT replace(lower($arg), '-', '') AS sid), recs AS (
  SELECT time, 'span' AS record, name, service, harness, outcome, status, duration_ms, item_key, model, session_id,
         parent_session(resource, attributes) AS parent, attributes, trace_id, span_id
  FROM spans WHERE time >= $since AND time < $until AND labels_match(labels, $labels)
  UNION ALL
  SELECT time, 'event', event, service, harness, outcome, NULL, NULL, item_key, model, session_id,
         parent_session(resource, attributes), attributes, trace_id, span_id
  FROM logs WHERE event IS NOT NULL AND time >= $since AND time < $until AND labels_match(labels, $labels)
)
SELECT time, record, name, service, session_id AS session, harness AS seat,
       coalesce(attr(attributes, 'tool_name'), attr(attributes, 'skill.name'), model, attr(attributes, 'model')) AS detail,
       outcome, status, round(duration_ms, 1) AS duration_ms, item_key AS item, trace_id, span_id
FROM (SELECT DISTINCT recs.* FROM recs, want
      WHERE session_id = want.sid OR (parent = want.sid AND name = 'ynh.session.started'))
ORDER BY time, record DESC, name
LIMIT 10000`,
}
