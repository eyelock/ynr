-- The batch views (ADR-005): batch_spans, batch_logs and batch_metric_points, flattened from the
-- OTLP JSON export requests in a set of the store's batches. @traces@, @logs@ and @metrics@ are
-- replaced with a read of that signal's batch files, or an empty relation of the same shape.
-- The named queries read spans, logs and metric_points: views over these when reading the store
-- directly, and the hot tier's tables in a running ynr serve.
--
-- Shipping is at least once, so the same lines can be in two batches. Each view keeps one copy
-- of a record, by its record_id: a span's trace id and span id, and a hash of a log record's or
-- metric point's content with its resource's attributes (identity_attrs).

CREATE OR REPLACE VIEW batch_spans AS
WITH r AS (
  SELECT filename AS file, unnest(resourceSpans) AS rs FROM @traces@
), s AS (
  SELECT file, mask_attrs(otel_attrs(rs.resource.attributes)) AS resource, unnest(rs.scopeSpans) AS ss FROM r
), x AS (
  SELECT file, resource, ss.scope.name AS scope, unnest(ss.spans) AS sp FROM s
), y AS (
  SELECT file, resource, scope, sp, mask_attrs(otel_attrs(sp.attributes)) AS attributes,
         lower(sp.traceId) AS trace_id, lower(sp.spanId) AS span_id
  FROM x
)
SELECT trace_id || '/' || span_id AS record_id,
       otel_time(sp.startTimeUnixNano) AS time, otel_time(sp.endTimeUnixNano) AS end_time,
       CAST(otel_ns(sp.endTimeUnixNano) - otel_ns(sp.startTimeUnixNano) AS DOUBLE) / 1e6 AS duration_ms,
       trace_id, span_id, nullif(lower(sp.parentSpanId), '') AS parent_span_id,
       sp.name AS name, otel_kind(sp.kind) AS kind, otel_status(sp.status.code) AS status,
       sp.status.message AS status_message,
       @promoted@,
       TRY_CAST(attr(attributes, 'ynh.run.cost_usd') AS DOUBLE) AS cost_usd,
       scope, resource, attributes, file
FROM y
QUALIFY row_number() OVER (PARTITION BY record_id ORDER BY file) = 1;

CREATE OR REPLACE VIEW batch_logs AS
WITH r AS (
  SELECT filename AS file, unnest(resourceLogs) AS rl FROM @logs@
), s AS (
  SELECT file, rl.resource AS raw_resource, mask_attrs(otel_attrs(rl.resource.attributes)) AS resource,
         unnest(rl.scopeLogs) AS sl
  FROM r
), x AS (
  SELECT file, raw_resource, resource, sl.scope.name AS scope, unnest(sl.logRecords) AS lr FROM s
), y AS (
  SELECT file, resource, scope, lr, mask_attrs(otel_attrs(lr.attributes)) AS attributes,
         md5(identity_attrs(raw_resource.attributes)::VARCHAR || lr::VARCHAR) AS record_hash
  FROM x
)
SELECT record_hash AS record_id,
       coalesce(otel_time(lr.timeUnixNano), otel_time(lr.observedTimeUnixNano)) AS time,
       coalesce(nullif(lr.eventName, ''), attr(attributes, 'event.name')) AS event,
       lr.severityText AS severity, TRY_CAST(otel_text(lr.severityNumber) AS INTEGER) AS severity_number,
       coalesce(lr.body->>'stringValue', lr.body::VARCHAR) AS body,
       nullif(lower(lr.traceId), '') AS trace_id, nullif(lower(lr.spanId), '') AS span_id,
       @promoted@,
       scope, resource, attributes, file
FROM y
QUALIFY row_number() OVER (PARTITION BY record_id ORDER BY file) = 1;

-- The metric view names each of its CTEs once. DuckDB holds a CTE named twice in memory, and over a
-- store of many small batches that filled its temporary space (ynr #264). So the four kinds of
-- point are gathered into one list for each metric and unnested together: pt holds a gauge's or a
-- sum's point and hp a histogram's, each as it was read, so its record_hash does not change.
CREATE OR REPLACE VIEW batch_metric_points AS
WITH r AS (
  SELECT filename AS file, unnest(resourceMetrics) AS rm FROM @metrics@
), s AS (
  SELECT file, rm.resource AS raw_resource, mask_attrs(otel_attrs(rm.resource.attributes)) AS resource,
         unnest(rm.scopeMetrics) AS sm
  FROM r
), x AS (
  SELECT file, raw_resource, resource, sm.scope.name AS scope, unnest(sm.metrics) AS m FROM s
), p AS (
  SELECT file, raw_resource, resource, scope, m.name, m.unit, unnest(list_concat(
    coalesce(list_transform(m.gauge.dataPoints, lambda d: struct_pack(
      type := 'gauge', temporality := NULL::VARCHAR, monotonic := NULL::BOOLEAN,
      pt := d, hp := NULL::@hpoint@)), []),
    coalesce(list_transform(m.sum.dataPoints, lambda d: struct_pack(
      type := 'sum', temporality := otel_temporality(m.sum.aggregationTemporality), monotonic := m.sum.isMonotonic,
      pt := d, hp := NULL::@hpoint@)), []),
    coalesce(list_transform(m.histogram.dataPoints, lambda d: struct_pack(
      type := 'histogram', temporality := otel_temporality(m.histogram.aggregationTemporality), monotonic := NULL::BOOLEAN,
      pt := NULL::@point@, hp := d)), []),
    coalesce(list_transform(m.exponentialHistogram.dataPoints, lambda d: struct_pack(
      type := 'exponential_histogram', temporality := otel_temporality(m.exponentialHistogram.aggregationTemporality),
      monotonic := NULL::BOOLEAN, pt := NULL::@point@, hp := d)), [])
  )) AS u
  FROM x
), y AS (
  SELECT file, resource, scope, name, unit, u.type AS type, u.temporality AS temporality, u.monotonic AS monotonic,
         coalesce(u.pt.startTimeUnixNano, u.hp.startTimeUnixNano) AS start_ns,
         coalesce(u.pt.timeUnixNano, u.hp.timeUnixNano) AS time_ns,
         coalesce(otel_num(u.pt.asDouble), otel_num(u.pt.asInt), otel_num(u.hp.sum)) AS value,
         otel_num(u.hp.count) AS count,
         mask_attrs(otel_attrs(coalesce(u.pt.attributes, u.hp.attributes))) AS attributes,
         md5(identity_attrs(raw_resource.attributes)::VARCHAR || name || coalesce(u.pt::VARCHAR, u.hp::VARCHAR)) AS record_hash
  FROM p
)
SELECT record_hash AS record_id,
       otel_time(time_ns) AS time, otel_time(start_ns) AS start_time, name, unit, type,
       temporality, monotonic, value, count,
       @promoted@,
       scope, resource, attributes, file
FROM y
QUALIFY row_number() OVER (PARTITION BY record_id ORDER BY file) = 1;
