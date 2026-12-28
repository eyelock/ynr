# Store

The store is where `ynr serve` ships and where `ynr central` and `ynr query` read
([ADR-005](../adr/005-storage-and-dashboards.md)). It is a set of objects under keys.

## URLs

| Form | Store |
|---|---|
| `file:///path/to/folder` | A folder. On a laptop, the default is `$XDG_DATA_HOME/ynr/store`, or `~/.local/share/ynr/store`. |
| `s3://<bucket>[/<prefix>]?region=<region>` | An S3 bucket, with an optional key prefix. |

An S3 URL takes these parameters:

| Parameter | Meaning |
|---|---|
| `region` | The bucket's region. |
| `endpoint` | An S3-compatible server's address, such as `http://127.0.0.1:9000` for MinIO. |
| `path_style` | `true` for path-style requests, which MinIO needs. |
| `cache` | A folder to fetch objects into for DuckDB to read, instead of the default. |

Credentials come from the AWS SDK's usual chain: the environment, a profile, or the role of the
machine or job. Objects DuckDB reads are fetched into a local cache first, so the full build needs no
DuckDB extension to reach S3. Writing is conditional and never overwrites an object, except where a
key's meaning is to be replaced (leases, and the compaction that supersedes).

## Keys

Under the store's root (or prefix):

```text
<signal>/<yyyy>/<mm>/<dd>/<hh>/<collector id>/<ship ulid>_<source>-<from>-<to>.jsonl.gz     batches
compacted/<signal>/<yyyy>/<mm>/<dd>/<hh>/part-<n>.parquet                                   compacted parts
compacted/<signal>/<yyyy>/<mm>/<dd>/<hh>/_manifest-<n>.json                                 manifests
index/items/<yyyy>/<mm>/<dd>.parquet                                                        item index, daily
rollups/<runs|metrics|cost>/daily/<yyyy>-<mm>-<dd>.parquet                                  rollups
rollups/<runs|metrics|cost>/monthly/<yyyy>-<mm>.parquet
leases/compaction/<signal>/<yyyy>/<mm>/<dd>/<hh>.json                                       compaction leases
registries/<collector id>/<tool>/<version>/<sha256>.json                                    learned registries
```

| Part | Meaning |
|---|---|
| `<signal>` | `traces`, `logs` or `metrics`. Events are log records with an event name. |
| `<yyyy>/<mm>/<dd>/<hh>` | The UTC hour the batch was **received**, not the hour the events happened in. |
| `<collector id>` | The collector that shipped it; matches `^[a-z0-9][a-z0-9._-]{0,62}$`. |
| `<ship ulid>` | A ULID made when the batch was shipped, so a collector's keys sort in shipping order. |
| `<source>-<from>-<to>` | The spool file and the byte range of it the lines came from. Two batches with the same suffix are the same data. |
| `<n>` | The hour's n'th compaction, from 1. |

### Batches

A batch is OTLP JSON lines, gzip-compressed, in the spool's own format, with the `ynr.*` attributes
added by the collector. `ynr serve` ships one for each signal every 15 seconds or 16 MB, whichever
comes first, and nothing for a signal with no new records. Collectors write no Parquet.

### Compacted parts and manifests

Once an hour has closed, plus a grace of 10 minutes, the reader of the store compacts it: one Parquet
file for each signal, then a manifest, written last, that lists exactly which batches the part covers.
Readers use the parts for the batches a manifest lists, and still read any batch in that hour the
manifest does not list. The next compaction of the hour absorbs it into a new part and manifest.
Batches are deleted an hour after compaction.

A manifest names its `signal`, `hour`, its number `n`, the `parts` and `batches` it covers, the number
of `records`, and when it was `compacted`.

A part has one row for each record. For spans the columns are `record_id`, `time`, `end_time`,
`duration_ms`, `trace_id`, `span_id`, `parent_span_id`, `name`, `kind`, `status`, `status_message`,
then the promoted columns listed in [Named queries](named-queries.md#promoted-columns) (`service`,
`item_key`, `step_id`, `run_id`, `session_id`, `lane`, `harness`, `focus`, `repo`, `outcome`, `actor`, `model`,
`provenance`, `collector_id`, `collector_instance`, `received_at`), `labels` (a map of the
`ynh.label.<key>` resource attributes; a part written before it existed reads as NULL), `cost_usd`, `scope`, the `resource` and `attributes` as lists of
key and value, and the batch `file` the record came from. Logs and metric points have the columns
that suit them.

### Schema version

Every Parquet file ynr writes (a part, the item index, a rollup) has the key `ynr.schema_version` in
its file metadata, now `2`.

- Version 1 is the layout v0.2.2 and earlier wrote, which has no `collector_instance` or `received_at`
  column. Those files have no such key, and a reader treats a file with no key, or with the key `1`,
  as version 1.
- Version 2 is the layout with `collector_instance` and `received_at`.

A reader reads files of both versions together, matching columns by name, so a store that has been
upgraded holds both: a record in a version 1 part reads those two columns as NULL. Compacting an hour
that has a version 1 part writes a version 2 part, and the item index and rollups are rewritten as
version 2 when their day is compacted again. A reader refuses a file whose version is higher than it
knows, or is not a positive whole number, with an error naming the file, so an older ynr does not
misread what a newer one wrote. Adding a column does not change the version, because readers match
columns by name; changing the meaning or type of one does.

### Item index

A Parquet file for each day with a row for each item and step in each hour: `item_key`, `hour`,
`signal`, `step_id`, `trace_id`, `first_seen`, `last_seen` and the `manifest` it came from.
`ynr query item` reads only the hours it names.

### Rollups

Daily and monthly aggregates of every metric by its allowed attributes, and
of every run (`ynh.run`) by lane, model, outcome, harness and repository, with run counts, cost and
token totals. A day is rolled up by the hours it was received in, so a record is counted on one day.

Rollups are kept 13 months, outside erasure, so a data-point attribute is a rollup dimension only if
it is on the allowlist (`rollupAllowed` in `internal/query/rollup_full.go`): `model`,
`gen_ai.response.model`, `gen_ai.request.model`, `gen_ai.system`, `gen_ai.provider.name`,
`gen_ai.operation.name`, `type`, `query_source`, `speed`, `effort`, `decision`, `source`,
`tool_name`, `success`, `terminal.type` and `permission_mode`. Every other attribute is dropped from
the rollup rows: a session, account or request id, and an attribute nobody has read yet. A name is
added to the list only once it has been read and found to be a kind of work with few values. The
names come from the pinned Claude Code attribute list, and all 16 were seen exported by Claude Code
2.1.346 (the pin is 2.1.347; the check is recorded in ADR-006, ynw-p8t4i,
[ynr #162](https://github.com/eyelock/ynr/issues/162)).
([ADR-006](../adr/006-sibling-instrumentation-contract.md) has the history.) Rollups written before
this change keep the ids they were written with, under the old rule, until their day is rolled up
again; they are not rewritten.

A daily metric row carries a `series_start` column: the day its series started. The monthly rollup
keeps each series' last day and sums them, telling series apart by their kept attributes and
`series_start`. Two series that share every kept attribute and start on the same day are counted as
one, so the month can undercount then. Day granularity is accepted, and the undercount is rare.

### Leases

A JSON object written by conditional put before an hour is compacted: the holder and an expiry. An
expired lease may be taken over; a live one means another central is compacting that hour.

### Registries

A tool's `telemetry registry --format json`, written by `ynr serve` for each tool named in
`--registry-tools`, at the key its tool, version and content hash give. Two different registries for
the same tool and version sit side by side. A version's SemVer build metadata (the `+...` suffix, such as `0.3.0+1d16688` from a locally built tool) is
left out of the key, since SemVer ignores it when comparing versions; the registry object keeps the full version.

## What a reader accepts

A reader accepts only keys of the exact shape above under every prefix it reads: fixed depth, a real
date and hour, a well-formed collector id, and `part-` ending `.parquet` or `_manifest-` ending
`.json`. Anything else is ignored and counted. Retention never touches keys of no shape it knows, nor
`leases/` and `registries/`.

## Retention

| | Folder store | S3 |
|---|---|---|
| Batches, compacted parts, item index | `--retain`, 7 days by default | The bucket's lifecycle rule for each prefix; 30 days with the Terraform defaults |
| Size | `--retain-bytes`, 1 GiB by default; the oldest hour goes first | None |
| Rollups | 396 days (13 months) | 396 days with the Terraform defaults |
| Who applies it | `ynr serve` or `ynr central`, at start and every 10 minutes | S3 |

In the full build, a day's traces and metrics are not deleted until the day has its rollups, whatever
`--retain` says: the day still open, and any day compaction has not rolled up, are kept. The size cap
stops at a closed day still to be rolled up rather than delete newer records in its place; it does
apply to the open day. If compaction keeps failing on a day, the folder therefore grows past both
limits: the failure is printed as `compaction: ...`. The slim build writes no rollups and holds
nothing back.

`ynr serve`, with `--once` or without, compacts further back than its usual lookback, to the oldest
batch or the oldest day still to be rolled up in any store it can read and list, so one that was
stopped for longer than `--retain` rolls those days up before retention deletes them. `ynr central`
does this for a folder store only.

Retention is measured from when the records were received, by the span of their key: an hour for
batches and parts, a day for the index and daily rollups, a month for monthly rollups.
