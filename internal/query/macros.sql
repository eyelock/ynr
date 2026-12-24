-- The macros the batch views and the named queries use (ADR-005). Defined once per database.

-- An attribute value as text: strings as they are, numbers and booleans as written, arrays and
-- maps as JSON.
CREATE MACRO otel_str(v) AS coalesce(
  v->>'stringValue', v->>'intValue', v->>'boolValue', v->>'doubleValue', v->>'bytesValue',
  (v->'arrayValue')::VARCHAR, (v->'kvlistValue')::VARCHAR);

-- Attributes as a list of (k, v), not a map: a map refuses duplicate or null keys, and one bad
-- record must not fail every query.
CREATE MACRO otel_attrs(l) AS
  coalesce(list_transform(l, lambda a: struct_pack(k := a.key, v := otel_str(a.value))), []);

-- One attribute's value, or NULL.
CREATE MACRO attr(l, key) AS list_filter(l, lambda a: a.k = key)[1].v;

-- Attributes as a JSON object. A key set twice keeps its first value, as attr reads it.
CREATE MACRO attr_object(l) AS to_json(map_from_entries(list_filter(
  list_filter(l, lambda a: a.k IS NOT NULL),
  lambda a, i: i = list_position(list_transform(list_filter(l, lambda b: b.k IS NOT NULL), lambda b: b.k), a.k))));

-- An attribute from the resource, where ynr stamps what a run's manifest says, else the record.
CREATE MACRO pick(res, att, key) AS coalesce(attr(res, key), attr(att, key));

-- A resource's attributes as a record's identity counts them: without what can differ between two
-- reads of one line, so the line is one record wherever it is read. The received time differs each
-- time ynr serve ships it, the provenance warning can, because a run folder's budget restarts with
-- ynr serve, and a query reading the spool has no received time or collector to stamp. Sorted,
-- because stamping and removing attributes can leave them in another order. A resource with no
-- attributes counts as none: a null here would make the whole hash null, and every such record one.
CREATE MACRO identity_attrs(l) AS
  coalesce(list_sort(list_filter(l, lambda a: a.key NOT IN
    ('ynr.received_at', 'ynr.provenance.warning', 'ynr.collector.id', 'ynr.collector.instance'))), []);

-- The session a record belongs to: its own ynh.session.id before its resource's. A session launched
-- from inside another inherits that one's OTEL_RESOURCE_ATTRIBUTES, and the launching session's
-- relay stamps them too, so the resource of its ynh.session records names the session that launched it.
CREATE MACRO session_of(res, att) AS coalesce(attr(att, 'ynh.session.id'), attr(res, 'ynh.session.id'));

-- The session that launched a record's session: what ynh says, else the other id on the resource,
-- which a nested launch inherits (see session_of).
CREATE MACRO parent_session(res, att) AS
  coalesce(attr(att, 'ynh.session.parent_id'), nullif(attr(res, 'ynh.session.id'), attr(att, 'ynh.session.id')));

-- True for a record the vendor's own telemetry wrote, not one of ynh's or a sibling tool's: by its
-- service.name, or its name where a record carries no service.
CREATE MACRO vendor_record(service, name) AS coalesce(service IN ('claude-code', 'github-copilot', 'opencode'), false)
  OR coalesce(starts_with(service, 'codex'), false)
  OR coalesce(starts_with(name, 'claude_code.'), false) OR coalesce(starts_with(name, 'codex.'), false);

-- OTLP JSON writes 64-bit integers as strings and enums as numbers, and readers accept either.
CREATE MACRO otel_text(j) AS trim(j::VARCHAR, '"');
CREATE MACRO otel_num(j) AS TRY_CAST(otel_text(j) AS DOUBLE);
CREATE MACRO otel_ns(j) AS TRY_CAST(otel_text(j) AS HUGEINT);
CREATE MACRO otel_time(j) AS
  CASE WHEN otel_ns(j) > 0 THEN make_timestamp(CAST(otel_ns(j) // 1000 AS BIGINT)) END;
CREATE MACRO otel_kind(j) AS CASE otel_text(j)
  WHEN '1' THEN 'internal' WHEN 'SPAN_KIND_INTERNAL' THEN 'internal'
  WHEN '2' THEN 'server' WHEN 'SPAN_KIND_SERVER' THEN 'server'
  WHEN '3' THEN 'client' WHEN 'SPAN_KIND_CLIENT' THEN 'client'
  WHEN '4' THEN 'producer' WHEN 'SPAN_KIND_PRODUCER' THEN 'producer'
  WHEN '5' THEN 'consumer' WHEN 'SPAN_KIND_CONSUMER' THEN 'consumer'
  ELSE 'unspecified' END;
CREATE MACRO otel_status(j) AS CASE otel_text(j)
  WHEN '1' THEN 'ok' WHEN 'STATUS_CODE_OK' THEN 'ok'
  WHEN '2' THEN 'error' WHEN 'STATUS_CODE_ERROR' THEN 'error'
  ELSE 'unset' END;
CREATE MACRO otel_temporality(j) AS CASE otel_text(j)
  WHEN '1' THEN 'delta' WHEN 'AGGREGATION_TEMPORALITY_DELTA' THEN 'delta'
  WHEN '2' THEN 'cumulative' WHEN 'AGGREGATION_TEMPORALITY_CUMULATIVE' THEN 'cumulative'
  END;

-- A run's labels (ADR-006 rule 10): a map of key to value from the resource's ynh.label.<key>
-- attributes, the key without the prefix. A key set twice keeps its first value, because a map
-- refuses a duplicate key and one bad record must not fail every query.
CREATE MACRO labels_of(res) AS map_from_entries(
  list_filter(
    list_transform(
      list_filter(res, lambda a: starts_with(a.k, 'ynh.label.') AND length(a.k) > 10 AND a.v IS NOT NULL),
      lambda a: struct_pack(k := substr(a.k, 11), v := a.v)),
    lambda e, i: i = list_position(
      list_transform(
        list_filter(res, lambda a: starts_with(a.k, 'ynh.label.') AND length(a.k) > 10 AND a.v IS NOT NULL),
        lambda a: substr(a.k, 11)), e.k)));

-- True when every wanted label matches. want is the labels joined by chr(31), each as key:value,
-- or empty for no filter. A key never holds a colon, so the first colon splits a pair.
CREATE MACRO labels_match(m, want) AS want = '' OR list_bool_and(list_transform(
  string_split(want, chr(31)),
  lambda w: coalesce(element_at(m, split_part(w, ':', 1))[1] = substr(w, strpos(w, ':') + 1), false)));
