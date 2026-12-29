# Spool

The spool is a folder of OpenTelemetry JSON lines, with one subfolder for each writer. It is the only
contract between a tool and ynr ([ADR-004](../adr/004-spool-detection-and-wiring.md)).

## Location

The spool root is, in order: `--spool`, `YNR_SPOOL_ROOT`, `$XDG_STATE_HOME/ynr/spool`, then
`~/.local/state/ynr/spool`. A relative `XDG_STATE_HOME` is ignored, as ynh ignores it ([ynh's telemetry spec](https://github.com/eyelock/ynh/blob/develop/docs/spec/telemetry.md#7-the-spool-and-relay-contract), 7.2). A tool writes into one writer folder under it, named by `YNR_SPOOL`, or by
default `<root>/local`.

`ynr serve` creates the spool's folders, and so does `ynr init [--spool <root>]`, which then exits.
Without ynr, `mkdir -p -m 700 "${XDG_STATE_HOME:-$HOME/.local/state}/ynr/spool/local"` is enough.

## Layout

```text
<root>/
  factory/                    written by ynf, outside any run
  services/<service>/         written by a long-lived hosted server
  runs/<run id>/              written inside one run
  local/                      written on a laptop outside a factory
  manifests/<run id>.json     ynf's manifest for a run; the run cannot reach this folder
  .ynr/                       ynr serve's own state
```

| Folder | Provenance (`ynr.provenance`) |
|---|---|
| `factory/` | `factory` |
| `services/<service>/` | `service` |
| `runs/<run id>/` | `run` |
| `local/` | `local` |

A service or run name matches `^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`. Anything else at the root, a
folder with another name, a name that does not match, and any folder that is a link rather than a
directory, is ignored and counted.

### The state folder `.ynr`

| File | Holds |
|---|---|
| `serve.lock` | The pid and start time of the `ynr serve` that holds the spool. `ynr info` and `ynr doctor` read it. |
| `positions.json` | How far each spool file has been committed, by its writer folder, its name without `.open.jsonl` or `.jsonl`, and its inode. A position survives the rename on close and a change of the volume's device number, which macOS can make at a reboot. A replaced file is read from the start. A damaged `positions.json` means re-reading from the start. |
| `hot.duckdb`, `hot.duckdb.wal` | The hot tier's database (full build). A cache. |
| `serve.sock` | The Unix socket that answers `ynr query` (full build). Under the temporary directory instead when the path is too long. |

## Files

Each process writes its own files in its writer folder, so there is no locking:

```text
<service>-<instance id>-<seq>.open.jsonl    the file being written
<service>-<instance id>-<seq>.jsonl         a closed file
```

The writers keep their own record of what they removed in the same folder, `.<service>.trim` and
`.<service>.trim-at` ([The folder limit](#the-folder-limit)); the reader skips both.

`ynr relay` names its files `ynr-relay-<pid>-<seq>`. A standing relay (on a fixed port) also keeps
`.ynr-relay.lock` in its folder, holding its pid, start time, endpoint and capabilities, and `.ynr-relay-attrs.json`, naming the vendor attributes it received that are not on the pinned list, with counts and no values; the reader skips both.

Each line is one OTLP export request in the OTLP/JSON encoding: an `ExportTraceServiceRequest`
(`resourceSpans`), an `ExportMetricsServiceRequest` (`resourceMetrics`) or an
`ExportLogsServiceRequest` (`resourceLogs`). Trace and span ids are lowercase hex, 64-bit integers and
timestamps are decimal strings, and enums are numbers, as the OTLP specification requires of JSON. All
three signals share a file.

## What the writers guarantee

These are the defaults of the `spoolexporter` Go module and the `@eyelock/otel-spool-exporter` npm
package.

| | Default |
|---|---|
| A file is rotated, renamed from `.open.jsonl` to `.jsonl`, when the next line would pass | 8 MiB |
| A line is larger than this and is dropped and counted | 4 MiB |
| A writer's files on disk are capped at; over it, new records are dropped and counted, or, in a folder under [the folder limit](#the-folder-limit), its oldest closed file is removed | 64 MiB |
| One service's files in `local/` or `factory/` are kept within ([The folder limit](#the-folder-limit)) | 256 MiB and 50,000 files |
| A flush to disk is abandoned after | 2 seconds |

A line is written with one write call, so a batch already written survives the process being killed.
A kill in the middle of a write can leave a partial last line in a file, and nothing else. The
conformance kill run (rule 5) accepts that: a file whose last line is partial passes, with a note.
It still fails a complete line that does not parse, and reports only that: the line is not JSON, or is
JSON that is not an OTLP export request. One possible cause is a batch that went out in several
writes; another is a writer that carried on past a torn one. A batch split into several writes and killed between
them leaves a partial last line too, so the run cannot tell it from a torn single write.
Files are created exclusively and never through a link planted at their name. A line written into a
file that has since been removed is written again into the next one. Every error is swallowed and
counted, and an exporter never returns one.

## The folder limit

With no `ynr serve` or other reader running, nothing else cleans the spool up, so each writer keeps its
own service's files within a limit: **256 MiB and 50,000 files for each service in each folder**, plus
up to an hour's writing. With ynh, ynf, ynm and a standing relay writing into `local/`, that is 1 GiB,
and ynf's `factory/` adds 256 MiB when it is used.

| Rule | Value |
|---|---|
| Where | only a writer folder named `local` or `factory` whose parent is not `runs` or `services`; no other folder, a run's `/run/ynr/spool` in a container included |
| Which files | regular files with one link, owned by this user, named `<service>-<id>-<seq>` with the writer's own service, where `<id>` is a UUID, a ULID, all digits, or 16 or more hex digits. A file with another id, which `OTEL_RESOURCE_ATTRIBUTES` can set, is left alone |
| When | after a write or on close, at most once an hour for a service, and once an hour in any one process; the modification time of the empty file `.<service>.trim-at` says when the last pass started. There is no timer and no lock |
| What | over either limit, the oldest by modification time are removed, down to 90% of both: closed files, and open ones not written to for 7 days. Younger open files count towards the total but are not removed |
| Time | after 300 ms a pass that has not yet looked at over 50,000 files reads on by name alone, whatever their bytes, and looks at more files only when the names show over 50,000, until it has looked at that many. Removing stops after 200 ms, but over the file limit not before 1,000 files are removed. A pass that removed something, and is still over or did not look at every file, sets the time back an hour, so the next process goes on |
| A writer's own cap | a writer at its 64 MiB cap removes its own oldest closed file, instead of dropping new records |
| Platform | Unix only: without a file's owner and link count, nothing is removed |

So the limit can be passed for a while: by many killed processes, whose open files count but cannot be
removed until they are 7 days old, and while passes are catching up. A folder over 50,000 files is found
to be so however busy the machine is, and each pass then removes at least 1,000 files, where that many can be removed. The byte limit has no
such floor: on a slow or busy machine, a pass may not look at enough files to know the folder is over it, if it
holds no more than 50,000 files. Only one command an hour pays for a pass, or a few in a row while
catching up. It usually takes well under a second at the command's end, and longer over a limit on a
busy machine.

### What was removed

Before removing anything, a pass appends a line to `.<service>.trim`; if it cannot, it removes nothing.

```json
{"pass":"9f1c0a7b2d4e6f80","at":"2026-12-24T09:00:00.5Z","files":120,"bytes":1572864,"through":"2026-12-20T17:04:11.25Z"}
```

`through` is the modification time of the newest file removed. A pass that removed fewer than it
recorded appends a second line with the same `pass` and the true values (with no `through` when it
removed none). **A reader takes the last line of each `pass`, adds up `files` and `bytes`, and takes
the latest `through`.** A killed pass therefore over-reports and never hides a loss, and two passes at
once add up. The count can include records `ynr serve` had already shipped from a file still open.
`ynr serve`'s own removals are not written here.

`ynr doctor` shows, for each service, its files and bytes and what was removed and up to when, and
warns about a service over the limit. `ynr query` says when its window starts before a `through`
([Named queries](named-queries.md#json-answers)). Both read ynf's `manifests/.ynf.trim` too.

A pass renames a file to `.<service>.trim-rm-<id>` for the instant it takes to remove it, so two passes
never count one removal twice; the next listing removes one a killed pass left behind.

## What `ynr serve` does to it

| Rule | Value |
|---|---|
| Reads | regular files only, opened without following links, with one link, owned by the folder's owner (or, in a run's folder, the user its manifest names) and on the folder's device |
| Reads open files up to | their last complete line |
| Longest line | `--max-line`, 4 MiB; a longer or malformed line is skipped and counted |
| A run folder's budget | the manifest's `run_quota_bytes`, else 64 MiB; once that many bytes have been read from a run's folder (since `ynr serve` started), it reads no more of it, leaves its files where they are, counts it in `over_budget` in its log, and stamps `ynr.provenance.warning=over-budget` on the records of the file it was reading when it stopped; other folders are unaffected |
| Whole spool cap | `--spool-cap`, 1 GiB; over it, the oldest closed and abandoned files are evicted first and logged as a warning (`ynr.spool.evicted`), not emitted as a metric |
| Abandoned file | an open file in `local/` or `factory/` not written to for 7 days, its writer taken to have been killed. It counts as closed. The open file of a standing relay that holds `.ynr-relay.lock` is not abandoned. Open files in `runs/` and `services/` never are |
| Deletes a closed or abandoned file | only when everything in it is committed to the store (or to the upstream, if there is no store). A partial last line is counted as malformed |
| Poll | `--poll`, 1 second |

A file the rules refuse is ignored and counted, never read, shipped or deleted.

With no `ynr serve` running, [`ynr serve --once`](cli.md#ynr-serve---once) ships the spool, applies the
cap and exits. Nothing runs it for you.

## Choosing where to write

A tool picks once, at start, the first that applies ([ADR-004](../adr/004-spool-detection-and-wiring.md)):

1. `OTEL_EXPORTER_OTLP_*` set explicitly: export to that endpoint, not to ynr.
2. `YNR_SPOOL` names a writer folder, or `<state>/ynr/spool/local` exists: write there.
3. Otherwise: the SDK's no-op providers. Nothing is written and nothing fails.

A long-lived process that found no spool checks again once a minute.

## A run's manifest

`manifests/<run id>.json` is written by ynf, outside the run's reach, and read by `ynr serve` with the
same safety rules as any spool file, up to 64 KiB:

| Field | Meaning |
|---|---|
| `run` | The run id. It must equal the file's name. |
| `lane` | The lane id. Required. |
| `harness`, `focus` | What the run used. |
| `item` | The work item key. |
| `step` | The step id. |
| `uid` | Optional: the user the run writes as, when that is not the folder's owner. |
| `run_quota_bytes` | Optional: the run folder's budget in bytes, which ynf writes from `telemetry.run_quota`. Without it, 64 MiB. |

From it `ynr serve` stamps `ynf.run.id`, `ynf.lane`, `ynf.lane.harness`, `ynf.lane.focus`,
`ynf.item.key` and `ynf.step.id` on everything from that run's folder, replacing what the sender set.
