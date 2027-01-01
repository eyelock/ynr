package query

import (
	"fmt"
	"strings"
	"time"

	"github.com/eyelock/ynr/internal/names"
	"github.com/eyelock/ynr/internal/shellprog"
	"github.com/eyelock/ynr/internal/store"
)

// The queries over sessions, one ynh run launch each, named by ynh.session.id. sessions is a row
// for each session that ran in the window; session is what one of them recorded, in order.
//
// Neither shows what a person or a model wrote: a prompt or a response stays in its record. Neither
// has a row limit, so neither answer is ever cut.

// OutcomeNoTelemetry is the outcome of a session that has not ended and that the vendor's telemetry
// says nothing about. Silence says nothing about such a session, so it is never stale.
const OutcomeNoTelemetry = "(open, no telemetry)"

// sessionLookback is how far before its window sessions reads, and under --label the queries that
// join session_labels, to find the start of a session still running in it. With the default window of a day it is a week, which ynr serve's hot tier holds.
const sessionLookback = 6 * 24 * time.Hour

// sessionsSQL joins what ynh says of a session (its start, its end) with what the vendor's records
// say (its requests, tokens, cost and time). Each of requests, tokens and cost comes from one place,
// so nothing is counted twice: the vendor's model-call spans (Claude Code's
// llm_request, OpenCode's SessionStep.attempt), else its api_request events (where
// Claude Code puts its cost), else what a ynh.run span reported. Each table is read once, into sp
// and lg: a view named twice is planned and read twice. A session that recorded something in the
// window is listed even when its start was too long ago to have been read, with no start or seat.
var sessionsSQL = fmt.Sprintf(`
WITH sp AS MATERIALIZED (
  SELECT session_id, service, name, time, end_time, duration_ms, harness, focus, item_key, lane, trace_id, labels, cost_usd, attributes,
         parent_session(resource, attributes) AS parent
  FROM spans WHERE session_id IS NOT NULL AND time < $until
), lg AS MATERIALIZED (
  SELECT session_id, service, event, time, harness, focus, item_key, lane, trace_id, labels, attributes,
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
  SELECT sid, max(time) AS last_record, bool_or(from_vendor) AS vendor_telemetry,
         any_value(lane) AS lane, any_value(labels) FILTER (WHERE cardinality(labels) > 0) AS labels
  FROM (
    SELECT session_id AS sid, time, vendor_record(service, name) AS from_vendor, lane, labels FROM sp
    UNION ALL
    SELECT session_id, time, vendor_record(service, event), lane, labels FROM lg
    UNION ALL
    SELECT session_id, time, vendor_record(service, name), lane, labels
    FROM metric_points WHERE session_id IS NOT NULL AND time < $until
  ) GROUP BY sid
), requests AS (
  SELECT session_id AS sid, 1 AS source, cost_usd, attributes FROM sp WHERE name = 'claude_code.llm_request'
  UNION ALL
  SELECT session_id, 2, NULL, attributes
  FROM (SELECT DISTINCT session_id, time, attributes FROM lg WHERE event IN ('api_request', 'claude_code.api_request'))
  UNION ALL
  SELECT session_id, 3, cost_usd, attributes FROM sp WHERE name = 'ynh.run'
  UNION ALL
  SELECT session_id, 1, TRY_CAST(attr(attributes, 'opencode.usage.cost_usd') AS DOUBLE), attributes
  FROM sp WHERE name = 'SessionStep.attempt' AND service = 'opencode'
), by_source AS (
  SELECT sid, source, count(*) AS requests,
         sum(TRY_CAST(coalesce(attr(attributes, 'gen_ai.usage.input_tokens'), attr(attributes, 'input_tokens')) AS BIGINT)) AS input_tokens,
         sum(TRY_CAST(coalesce(attr(attributes, 'gen_ai.usage.output_tokens'), attr(attributes, 'output_tokens')) AS BIGINT)) AS output_tokens,
         sum(coalesce(cost_usd, TRY_CAST(attr(attributes, 'cost_usd') AS DOUBLE))) AS cost_usd
  FROM requests GROUP BY sid, source
), used AS (
  SELECT sid, arg_min(requests, source) FILTER (WHERE source < 3) AS requests,
         arg_min(input_tokens, source) AS input_tokens, arg_min(output_tokens, source) AS output_tokens,
         arg_min(cost_usd, source) AS cost_usd
  FROM by_source GROUP BY sid
), spent AS (
  SELECT session_id AS sid,
         sum(duration_ms) FILTER (WHERE name = 'claude_code.llm_request') AS model_ms,
         sum(duration_ms) FILTER (WHERE name = 'claude_code.tool.execution') AS tool_ms,
         sum(duration_ms) FILTER (WHERE name = 'claude_code.tool.blocked_on_user') AS waiting_ms
  FROM sp WHERE name IN ('claude_code.llm_request', 'claude_code.tool.execution', 'claude_code.tool.blocked_on_user')
  GROUP BY session_id
), state AS (
  SELECT sid, k.* EXCLUDE (sid, lane, labels), coalesce(k.lane, n.lane) AS lane, coalesce(k.labels, n.labels) AS labels,
         greatest(k.started, k.ended, n.last_record) AS last_seen, coalesce(n.vendor_telemetry, false) AS vendor_telemetry
  FROM known k FULL JOIN seen n USING (sid)
), answered AS (
  SELECT * FROM state
  WHERE last_seen >= $since AND ($lane = '' OR lane = $lane) AND labels_match(labels, $labels)
), pairs AS (
  SELECT sid, e.key AS k, e.value AS v
  FROM (SELECT sid, unnest(map_entries(labels)) AS e FROM answered)
), ranked AS (
  SELECT k, v, row_number() OVER (PARTITION BY k ORDER BY count(*) DESC, v) AS n
  FROM pairs GROUP BY k, v
), shown AS (
  SELECT p.sid, string_agg(p.k || ':' || CASE WHEN r.n > %d THEN '%s' ELSE p.v END, ',' ORDER BY p.k || ':' || p.v) AS labels
  FROM pairs p JOIN ranked r USING (k, v)
  GROUP BY p.sid
)
SELECT st.sid AS session, coalesce(st.seat, '(unknown)') AS seat, st.parent, p.seat AS parent_seat, st.vendor, st.focus, st.item, st.lane,
       st.started, st.ended, st.last_seen,
       coalesce(st.outcome, CASE WHEN NOT st.vendor_telemetry THEN '%s'
                                 WHEN $until - st.last_seen > INTERVAL '%d seconds' THEN '%s'
                                 ELSE '%s' END) AS outcome,
       st.exit_code,
       round(CAST(date_diff('millisecond', st.started, st.ended) AS DOUBLE) / 1000, 1) AS duration_s,
       u.requests, u.input_tokens, u.output_tokens, round(u.cost_usd, 4) AS cost_usd,
       round(t.model_ms / 1000, 1) AS model_s, round(t.tool_ms / 1000, 1) AS tool_s, round(t.waiting_ms / 1000, 1) AS waiting_s,
       st.vendor_telemetry, st.trace_id,
       CASE WHEN st.labels IS NOT NULL THEN coalesce(l.labels, '') END AS labels
FROM answered st
LEFT JOIN known p ON p.sid = st.parent
LEFT JOIN used u ON u.sid = st.sid
LEFT JOIN spent t ON t.sid = st.sid
LEFT JOIN shown l ON l.sid = st.sid
ORDER BY coalesce(st.started, st.last_seen) DESC, st.sid`,
	labelValueCap, LabelOther, OutcomeNoTelemetry, int(QuietAfter.Seconds()), OutcomeStale, OutcomeOpen)

var sessionsQuery = Query{
	Name:     "sessions",
	Help:     "the ynh run sessions that ran in the window, newest first: seat, parent, start, end, outcome, cost and where the time went (--lane or --label to pick)",
	Since:    24 * time.Hour,
	Lookback: sessionLookback,
	Signals:  []string{store.Traces, store.Logs, store.Metrics},
	Mentions: func(string) string { return "ynh.session.id" },
	SQL:      sessionsSQL,
}

// sessionKey is a session id as ynh records it: 32 lowercase hex digits. A person may paste it as a
// UUID; the query's SQL folds it the same way.
func sessionKey(arg string) string { return strings.ReplaceAll(strings.ToLower(arg), "-", "") }

// sessionQuery drops a row that is the same as another in every column and attribute: an event that
// was shipped twice. A vendor's record names no seat, so it takes the one its session's records name.
var sessionQuery = Query{
	Name:     "session",
	Help:     "what one session recorded, by its ynh.session.id: its spans, its events and the start of each session it launched, in order",
	Arg:      "<session id>",
	Since:    7 * 24 * time.Hour,
	Signals:  []string{store.Traces, store.Logs},
	Mentions: sessionKey,
	SQL:      sessionSQL,

	LabelLookback: sessionLookback,
}

// shellProgramsSQL is shellprog.Names as a list of SQL string literals.
var shellProgramsSQL = "'" + strings.Join(shellprog.Names, "', '") + "'"

// sessionSQL names the tool, skill and subagent of each record, and puts a request's tokens and cost
// on one row of it. A Claude Code request is both an llm_request span and an api_request event, so,
// as sessions does, each figure is taken from one source for the whole session (source below: spans,
// else events, else ynh.run) and left empty on the others: the rows add up to the sessions total.
// Only the event names the skill and subagent, so the span takes them from the event of its
// request_id; a Skill call takes its skill from any record of its tool_use_id.
var sessionSQL = `
WITH want AS (SELECT replace(lower($arg), '-', '') AS sid), ` + sessionLabels + `, recs AS (
  SELECT time, 'span' AS record, name, service, harness, outcome, status, duration_ms, item_key, model, cost_usd, session_id,
         parent_session(resource, attributes) AS parent, attributes, trace_id, span_id
  FROM spans ` + joinLabels + `
  WHERE time >= $since AND time < $until AND ` + labelsJoined + `
  UNION ALL
  SELECT time, 'event', event, service, harness, outcome, NULL, NULL, item_key, model, NULL, session_id,
         parent_session(resource, attributes), attributes, trace_id, span_id
  FROM logs ` + joinLabels + `
  WHERE event IS NOT NULL AND time >= $since AND time < $until AND ` + labelsJoined + `
), mine AS (
  SELECT DISTINCT recs.*, want.sid AS wanted FROM recs, want
  WHERE session_id = want.sid OR (parent = want.sid AND name = 'ynh.session.started')
), named AS (
  SELECT *,
         CASE WHEN session_id <> wanted THEN NULL
              WHEN record = 'span' AND name = 'claude_code.llm_request' THEN 1
              WHEN record = 'event' AND name IN ('api_request', 'claude_code.api_request') THEN 2
              WHEN record = 'span' AND name = 'ynh.run' THEN 3 END AS source,
         attr(attributes, 'tool_name') AS claude_tool,
         coalesce(attr(attributes, 'tool_name'), attr(attributes, 'gen_ai.tool.name')) AS tool_name,
         coalesce(attr(attributes, 'skill.name'), attr(attributes, 'skill_name')) AS skill,
         coalesce(attr(attributes, 'agent.name'), attr(attributes, 'agent_name'), attr(attributes, 'agent_type'),
                  attr(attributes, 'subagent_type')) AS agent,
         lower(attr(attributes, 'success')) AS success,
         coalesce(attr(attributes, 'tool_use_id'), attr(attributes, 'call_id'), attr(attributes, 'gen_ai.tool.call.id')) AS tool_use_id,
         attr(attributes, 'request_id') AS request_id,
         -- Held to the list again here: stored records and older relays can hold other values.
         CASE WHEN record = 'span' AND name = 'claude_code.tool' THEN coalesce(
                CASE WHEN attr(attributes, '` + names.AttrShellProgram + `') IN (` + shellProgramsSQL + `) THEN attr(attributes, '` + names.AttrShellProgram + `') END,
                CASE WHEN attr(attributes, '` + shellprog.Attribute + `') IN (` + shellProgramsSQL + `) THEN attr(attributes, '` + shellprog.Attribute + `') END)
         END AS program
  FROM mine
), used AS (
  SELECT *,
         CASE WHEN source IS NOT NULL THEN TRY_CAST(coalesce(attr(attributes, 'gen_ai.usage.input_tokens'), attr(attributes, 'input_tokens')) AS BIGINT) END AS input_tokens,
         CASE WHEN source IS NOT NULL THEN TRY_CAST(coalesce(attr(attributes, 'gen_ai.usage.output_tokens'), attr(attributes, 'output_tokens')) AS BIGINT) END AS output_tokens,
         CASE WHEN source IS NOT NULL THEN TRY_CAST(coalesce(attr(attributes, 'gen_ai.usage.cache_read.input_tokens'), attr(attributes, 'cache_read_tokens')) AS BIGINT) END AS cache_read_tokens,
         CASE WHEN source IS NOT NULL THEN TRY_CAST(coalesce(attr(attributes, 'gen_ai.usage.cache_write.input_tokens'), attr(attributes, 'gen_ai.usage.cache_creation.input_tokens'), attr(attributes, 'cache_creation_tokens')) AS BIGINT) END AS cache_creation_tokens,
         CASE WHEN source IS NOT NULL THEN coalesce(cost_usd, TRY_CAST(attr(attributes, 'cost_usd') AS DOUBLE)) END AS cost
  FROM named
), chosen AS (
  SELECT min(source) FILTER (WHERE input_tokens IS NOT NULL) AS input_source,
         min(source) FILTER (WHERE output_tokens IS NOT NULL) AS output_source,
         min(source) FILTER (WHERE cache_read_tokens IS NOT NULL) AS cache_read_source,
         min(source) FILTER (WHERE cache_creation_tokens IS NOT NULL) AS cache_creation_source,
         min(source) FILTER (WHERE cost IS NOT NULL) AS cost_source
  FROM used
), by_request AS (
  SELECT request_id, max(skill) AS skill, max(agent) AS agent FROM used
  WHERE source = 2 AND request_id IS NOT NULL GROUP BY request_id
), by_call AS (
  SELECT tool_use_id, max(skill) AS skill FROM used
  WHERE claude_tool = 'Skill' AND tool_use_id IS NOT NULL GROUP BY tool_use_id
), filled AS (
  SELECT u.* REPLACE (
           coalesce(u.skill, CASE WHEN u.source = 1 THEN r.skill END, CASE WHEN u.claude_tool = 'Skill' THEN c.skill END) AS skill,
           coalesce(u.agent, CASE WHEN u.source = 1 THEN r.agent END) AS agent)
  FROM used u
  LEFT JOIN by_request r ON r.request_id = u.request_id
  LEFT JOIN by_call c ON c.tool_use_id = u.tool_use_id
)
SELECT time, record, name, service, session_id AS session,
       coalesce(harness, max(harness) OVER (PARTITION BY session_id)) AS seat,
       coalesce(CASE WHEN claude_tool = 'Skill' THEN skill END, claude_tool, attr(attributes, 'skill.name'), model, attr(attributes, 'model')) AS detail,
       outcome, status, round(duration_ms, 1) AS duration_ms, item_key AS item, trace_id, span_id,
       CASE WHEN source = input_source THEN input_tokens END AS input_tokens,
       CASE WHEN source = output_source THEN output_tokens END AS output_tokens,
       CASE WHEN source = cache_read_source THEN cache_read_tokens END AS cache_read_tokens,
       CASE WHEN source = cache_creation_source THEN cache_creation_tokens END AS cache_creation_tokens,
       CASE WHEN source = cost_source THEN cost END AS cost_usd,
       coalesce(model, attr(attributes, 'model')) AS model,
       tool_name, skill AS skill_name, agent AS agent_name, success, tool_use_id, request_id, program
FROM filled, chosen
ORDER BY time, record DESC, name`
