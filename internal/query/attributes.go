package query

import (
	"time"

	"github.com/eyelock/ynr/internal/store"
)

// The queries that return records whole: every attribute, of the resource and of the record, as
// the store holds it. They return what is stored and no more: what ynr relay stripped from a
// vendor's record before it was written is not there to return, and an erased handle is masked by
// the views they read (mask_attrs), as it is for every query. Neither has a row limit.

var sessionAttributesQuery = Query{
	Name:     "session-attributes",
	Help:     "every stored attribute of one session's spans, log records and metric points, by its ynh.session.id",
	Arg:      "<session id>",
	Since:    7 * 24 * time.Hour,
	Signals:  []string{store.Traces, store.Logs, store.Metrics},
	Mentions: sessionKey,

	LabelLookback: sessionLookback,
	SQL: `
WITH want AS (SELECT replace(lower($arg), '-', '') AS sid), ` + sessionLabels + `, recs AS (
  SELECT time, 'span' AS record, name, service, session_id, trace_id, span_id, resource, attributes
  FROM spans ` + joinLabels + `
  WHERE time >= $since AND time < $until AND ` + labelsJoined + `
  UNION ALL
  SELECT time, 'log', event, service, session_id, trace_id, span_id, resource, attributes
  FROM logs ` + joinLabels + `
  WHERE time >= $since AND time < $until AND ` + labelsJoined + `
  UNION ALL
  SELECT time, 'metric', name, service, session_id, NULL, NULL, resource, attributes
  FROM metric_points ` + joinLabels + `
  WHERE time >= $since AND time < $until AND ` + labelsJoined + `
)
SELECT time, record, name, service, session_id AS session, trace_id, span_id,
       attr_object(resource) AS resource, attr_object(attributes) AS attributes
FROM recs, want
WHERE session_id = want.sid
ORDER BY time, record DESC, name, span_id`,
}

var spanAttributesQuery = Query{
	Name:  "span-attributes",
	Help:  "every stored attribute of one span, by its trace and span id",
	Arg:   "<trace id>/<span id>",
	Since: 7 * 24 * time.Hour,
	// Logs hold the started event of a session still running, which names its labels.
	Signals: []string{store.Traces, store.Logs},

	LabelLookback: sessionLookback,
	SQL: `
WITH ` + sessionLabels + `
SELECT time, 'span' AS record, name, service, session_id AS session, trace_id, span_id,
       attr_object(resource) AS resource, attr_object(attributes) AS attributes
FROM spans ` + joinLabels + `
WHERE trace_id || '/' || span_id = lower($arg) AND time >= $since AND time < $until AND ` + labelsJoined,
}
