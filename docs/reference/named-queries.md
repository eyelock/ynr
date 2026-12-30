# Named queries

The questions `ynr query` and the dashboard ask. Each is written once, in DuckDB SQL, over the
records. They need the full build. The list below is the catalogue in
`internal/query/query.go`.
What ynh records, and which of it may hold content, is set by ynh's
[telemetry spec](https://github.com/eyelock/ynh/blob/develop/docs/spec/telemetry.md).

```
ynr query <name> [argument] [--since <window>] [--until <time>] [--lane <id>] [--label key:value]... [--format text|json]
```

A **run** is a span named `ynh.run` (one `ynh agent run`, whether a factory or a person started it) or a `ynh.session` launch (`ynh run`).
A **step** is identified by `ynf.step.id`, an **item** by `ynf.item.key`, and a **lane** by `ynf.lane`.

| Query | Argument | Default window | Reads | Limit |
|---|---|---|---|---|
| [`runs`](#runs) | none | 1 day | traces, logs | none |
| [`recent`](#recent) | none | 1 day | traces, logs | 200 rows |
| [`items`](#items) | none | 7 days | traces | 200 rows |
| [`item`](#item) | `<item key>` | 7 days | traces and logs | none |
| [`trace`](#trace) | `<trace id>` | 7 days | traces | tree depth 64 |
| [`cost`](#cost) | none | 7 days | traces, logs | none |
| [`sessions`](#sessions) | none | 1 day | traces, logs, metrics | none |
| [`session`](#session) | `<session id>` | 7 days | traces, logs | none |
| [`session-attributes`](#session-attributes-and-span-attributes) | `<session id>` | 7 days | traces, logs, metrics | none |
| [`span-attributes`](#session-attributes-and-span-attributes) | `<trace id>/<span id>` | 7 days | traces, logs | none |
| [`seats`](#seats) | none | 7 days | metrics, with logs and traces to name the seat | none |
| [`subagents`](#subagents) | none | 7 days | logs, with traces to name the seat | none |
| [`accounts`](#accounts) | none | 7 days | metrics, with logs and traces | none |

`--since` is a duration back from now (`24h`, `7d`) or an RFC 3339 time; `--until` is a time and
defaults to now. `--since` must be before `--until`. A query that takes an argument needs it, and a
query that does not take one refuses it. `--lane` narrows `runs`, `recent`, `items`, `cost`, `sessions`, `seats`, `subagents` and `accounts` to one
lane id; `item`, `trace`, `session`, `session-attributes` and `span-attributes` ignore it. `--label key:value`, repeatable, keeps only runs whose
[labels](#promoted-columns) include every one given (so two labels combine with AND): it narrows `runs`,
`recent`, `items`, `item`, `cost`, `sessions`, `session`, `session-attributes`, `span-attributes`, `seats`, `subagents` and `accounts`, and `trace` ignores it. It travels to `ynr serve` and `ynr central`
like `--lane`.

In `cost`, `seats`, `subagents`, `accounts`, `session`, `session-attributes` and `span-attributes`, a
record's labels are those of its session, joined by `ynh.session.id` from ynh's own record of the
launch (its `ynh.session` or `ynh.run` span, or its `ynh.session.started` event while it runs). A
vendor's record needs no label of its own
([spec 7.6](https://github.com/eyelock/ynh/blob/develop/docs/spec/telemetry.md)). When the hours a
query reads hold no such record with labels, the record's own labels are used.

With `--label`, these queries also read up to 6 days before their window, as [sessions](#sessions)
does, for the record of a session still running that started before it. They still count only the
window's records. The bound: a running session that started more than 6 days before the window has
no start read, so its records have only their own labels. A record the store no longer holds cannot
be read either. Where the extra days reach back past what a `ynr serve` or `ynr central` hot tier
holds, the query reads the store instead, which takes longer.

`runs` and `cost` over more than 7 days read rollups, which keep no labels, so a label
with such a window is refused; narrow the window.

## What is read

`ynr query` asks a running `ynr serve` or `ynr central`. When none answers, it reads the store
itself and, beside it, what is still in the spool (`--spool`) and not yet shipped, so the answer
does not stop at the last time `ynr serve` ran. A running `ynr serve` holds what it has shipped,
so there a new line appears within 15 seconds.

- The spool is only read. Nothing is locked, shipped, moved or deleted, and the next `ynr serve`
  ships the records as usual.
- A record is counted once, whether it is in the spool, the store or both.
- Records from the spool are marked with their provenance as `ynr serve` would mark them. Their
  collector id, instance and `received_at` are empty, meaning not shipped yet. A window answered
  from [rollups](#long-windows) counts them as received now.
- Run budgets, the checks on spool files and `--erase` apply.
- `--store` reads that store only. If the spool cannot be read, `ynr query` warns and answers from
  the store.

## How long a query takes

`sessions` reads six days before its window, so a day's window reads a week of records (as do the
queries that read back under `--label`). Measured on
2026-12-24 with the full build, on an 8-core macOS laptop with other work running (load 4 to 10).

From a spool nothing had shipped for some days, of 25,700 files and 660 MB, beside a store of 0.5 MB:

| Query | Reading the spool | Listing the store | SQL | Total |
|---|---|---|---|---|
| `sessions`, 1 day | 2.8 to 4.3 s | under 0.01 s | 1.6 s | 4.3 to 6 s |
| `sessions`, 7 days | 3.2 to 4.2 s | 0.02 s | 1.8 to 2 s | 5 to 6 s |
| `session <id>` | 1.1 s | under 0.01 s | 0.24 s | 1.4 s |

The first read of a spool that is not in the file cache has taken 9 s.

From a store alone (`--store`), holding what `ynr serve` shipped from a copy of that spool:

| Query | Store | Listing the store | SQL | Total |
|---|---|---|---|---|
| `sessions`, 1 day | 6,900 batches, 28 MB | 0.03 to 0.07 s | 1.6 to 1.8 s | 1.7 to 1.8 s |
| `sessions`, 7 days | 6,900 batches, 28 MB | 0.03 s | 1.6 to 1.7 s | 1.7 s |
| `session <id>` | 68,700 batches, 283 MB | 0.5 s | 8.4 to 9.7 s | 9 to 10 s |

That 28 MB store is one batch in ten of the 283 MB one. On the whole of the larger store `sessions`
did not finish when these were measured: DuckDB filled its temporary space and stopped with an out of
memory error. The cause was the metric view, which DuckDB held in memory whole
([ynr #264](https://github.com/eyelock/ynr/issues/264)). On 2026-12-28, on a 16 GB laptop, over a
generated store of 68,700 batches in 268 MB on disk, the build before the fix ran out of disk after
6 minutes and 22 GB of temporary files, and the build with it answered in 4 minutes, using at most
3.3 GB of memory and no temporary files. Memory still grows with the number of batches, so compact a
store this large: `ynr serve --once --store <url>` compacts it
([`serve --once`](cli.md#ynr-serve---once)).

The aim for a day's window is under 2 seconds. `sessions` from this spool misses it: the SQL alone
takes 1.6 s, and before it `ynr query` opens every file (0.6 s) and, one line at a time, decodes,
stamps and writes out each record it needs (2 s). `session <id>` misses it on the larger store, where
almost all the time goes on reading tens of thousands of small batches. A running `ynr serve` keeps the spool
from growing this large.

## JSON answers

`--format json`, and the server's endpoint, answer with `version`, `query`, `since`, `until`,
`columns` and `rows` (and `arg`, `lane`, `labels`, `note` and `removed` where given). This is a contract, and
`version` is 1. A new field or column does not change it. Removing or renaming a field or column
raises it. Read rows by column name, not position.

`removed` is there when spool files written inside the window were removed to keep within
[the folder limit](spool.md#the-folder-limit), so records may be missing:
`[{"service":"ynm","through":"2026-12-20T17:04:11Z"}]`. The text output says the same in one line on
stderr. Only `ynr query` adds it, from the spool on this machine; an answer from `--store`, from
`ynr central` or from the server's endpoint has none.

## runs

Runs by outcome for each lane.

| Column | Meaning |
|---|---|
| `lane` | The lane id, or `(by hand)` for a run no lane started. |
| `outcome` | The run's outcome, or `(none)`. |
| `runs` | How many runs. |
| `median_s` | The median duration in seconds. |
| `cost_usd` | The summed cost, as the runner reported it. |
| `last` | The time of the latest run. |

Ordered by lane, then runs descending, then outcome.

A seat launched with `ynh run` writes a `ynh.session` span and never a `ynh.run` span (`ynh.run` is
`ynh agent run`'s alone). So a seat that is running shows from its `ynh.session.started` event as the
outcome `(open)`, one row for each lane, with no median or cost. When its `ynh.session` span arrives it
stays listed as a closed run: its outcome is the span's `ynh.session.outcome` (`exited`, `failed`,
`signalled`), and its median is the span's duration, with no cost. An agent run is counted from its own `ynh.run`
span, so a seat and an agent run that share a trace are each counted once. A session with no vendor span for 30 minutes
(`QuietAfter`), or none since it started, shows as `(stale)` instead: a crashed session never sends its
span. The quiet time is measured to the end of the window, so a window that ends in the past shows what
was open then. Windows longer than 7 days read the rollups, which hold no open runs and no `ynh run` seats.

A query reads only the batches received in its window, an hour either side. A seat that started before
that, and is still running, is not read, so it does not show as open: widen `--since` to reach back past
the start of the longest-running seat, such as `--since 7d`.

## recent

The latest runs, newest first.

| Column | Meaning |
|---|---|
| `time` | When the run started. |
| `lane` | The lane id, or `(by hand)`. |
| `item` | The work item key. |
| `actor` | The `user.name` handle of the person on the run, or `(erased)` if it is on the erasure list. |
| `outcome` | The outcome, or `(none)`; `(open)` or `(stale)` for a session that has not ended (see [runs](#runs)), with no model, duration or cost. A finished `ynh run` seat shows its `ynh.session` outcome and duration, with no model or cost. |
| `model` | The model. |
| `duration_s` | The duration in seconds. |
| `cost_usd` | The cost. |
| `trace_id` | The trace to pass to `trace`. |

## items

The work items seen lately, most recent first.

| Column | Meaning |
|---|---|
| `item` | The item key. |
| `lane` | A lane id seen for it. |
| `first_seen`, `last_seen` | The earliest and latest span time or claim event time. |
| `steps` | How many distinct `ynf.step.id` values. |
| `traces` | How many distinct traces. |
| `claims` | How many `ynh.item.claimed` events (see [item claims](#item-claims)). |
| `sessions` | How many distinct sessions claimed it. |
| `last_outcome` | The outcome of the latest span or claim event that has one: a span's outcome, else `closed`, `released` or `claimed` from the claim event. A bead claimed again after a release reads `claimed`. |

## item

What happened to one work item: its spans and its events, in time order. The argument is the item
key, such as `github.com/eyelock/ynr#12`. It uses the item index, so it reads only the hours in which
the item appears.

| Column | Meaning |
|---|---|
| `time` | The span's start or the event's time. |
| `record` | `span` or `event`. |
| `name` | The span name, or the event name. |
| `service` | The service that wrote it. |
| `actor` | The `user.name` handle, or `(erased)`. |
| `outcome` | The outcome, if any. |
| `duration_ms` | The span's duration in milliseconds; empty for an event. |
| `step_id` | The `ynf.step.id`. |
| `trace_id`, `span_id` | The ids. |
| `session` | The `ynh.session.id` of the run, which is the run's identity. |
| `seat` | The seat (`ynh.harness.name`). |

Events are log records with an event name (`event.name`, or the log record's own event name).

### Item claims

A seat's claim of a bead is an event, not an attribute of its run: one session can claim several
beads, so an item is a span of time inside a run. ynr reads these log events, as it reads
`ynf.item.key`, and the wheelhouse plugin's `claim.sh` emits them ([assistants #450](https://github.com/eyelock/assistants/issues/450)):

| Event | When |
|---|---|
| `ynh.item.claimed` | A seat claims the bead. |
| `ynh.item.released` | The seat lets go of it without closing it. |
| `ynh.item.closed` | The seat closes it. |

Each carries `ynh.item.key` (the bead id), `ynh.session.id` (the run), and `ynh.harness.name` (the
seat); `user.name` is optional. After a claim and a close, `ynr query item <bead>` shows both events
with the session and seat; a claim with no close shows the claim alone, and a bead claimed by two
seats in two sessions shows each claim. `items` lists the bead with its claim and session counts.

## trace

One trace's spans as a tree. The argument is the trace id, in any case.

| Column | Meaning |
|---|---|
| `depth` | The span's depth in the tree. The text output shows it as indentation of `name`, and the JSON output has the column. |
| `time` | The span's start. |
| `name`, `service`, `kind` | What the span is. |
| `actor` | The `user.name` handle, or `(erased)`. |
| `status` | `ok`, `error` or `unset`. |
| `outcome` | The outcome, if any. |
| `duration_ms` | The duration in milliseconds. |
| `span_id`, `parent_span_id` | The ids. A span whose parent is not in the trace is a root. |

## cost

What runs cost and the tokens they used, by seat and model, as the runners reported them: ynr never
prices tokens.

A run is one `ynh.session.id`, one launch. The vendor's own model-call spans (Claude Code's
`claude_code.llm_request`, OpenCode's `SessionStep.attempt` with `service.name` `opencode`) carry
that id and are summed into their run by it (a span with no session id is joined by its trace id
instead). A run with vendor spans counts what they report, and its `ynh.run` span is left out so the
run is not counted twice; a run with no vendor span counts what its `ynh.run` span reported. A
`--label wheelhouse:<name>` or `seat:<command>` picks runs by label.

| Column | Meaning |
|---|---|
| `seat` | The seat the run's `ynh.session` record names, else `(unknown)`. A window long enough to read the rollups keeps no seat and shows `(all seats)`. |
| `model` | `gen_ai.response.model`, else `model`, else the span's model, else `(unknown)`. |
| `runs` | How many runs (distinct session ids). |
| `cost_usd` | The summed `cost_usd` (OpenCode's `opencode.usage.cost_usd`) of the vendor spans, or of the `ynh.run` span for a run with none. |
| `input_tokens` | The summed `gen_ai.usage.input_tokens` (or `input_tokens`). |
| `output_tokens` | The summed `gen_ai.usage.output_tokens` (or `output_tokens`). |
| `cache_read_tokens` | The summed `gen_ai.usage.cache_read.input_tokens` (or `cache_read_tokens`). Empty on the rollups. |
| `cache_creation_tokens` | The summed `gen_ai.usage.cache_write.input_tokens` (or `gen_ai.usage.cache_creation.input_tokens`, or `cache_creation_tokens`). Empty on the rollups. |

Ordered by cost, highest first.

Over more than 7 days, `cost` reads the [rollups](#long-windows), in whole days by the day records
were received, and counts vendor spans there too. A run received on more than one day is counted in
`runs` once, on the first day, and its spend once: what the first day holds decides it. If that day
has vendor spans, they count and the `ynh.run` span does not; if not, the `ynh.run` span counts and
vendor spans received later do not. Each day looks back 7 days, so a run spread over more than that
may be counted again. A window that starts after a run's first day counts its later spend but not the run.

A day rolled up by an earlier ynr gets its missing cost rollup from its records only while they are
all there, which ynr takes to be so while records received before that day are still in the store
(retention deletes the oldest hours first). Its runs and metrics rollups are not rewritten for this.
A day whose records are gone or partly gone, and likewise the oldest day in the store, has only what
`ynh.run` spans reported. The answer then says so: a `note` on standard error with the text format,
`note` in the JSON, and a line on the dashboard.

A day added this way, or rolled up again, looks back only at the days before it whose records remain,
so a run spread over an expired day may be counted again.

OpenCode 2.5.1's session-title model call makes no `SessionStep.attempt` span, so its tokens and cost
are missing. An attempt that failed has a span with no usage, which adds nothing.
Its `input_tokens` include its cache reads and its cache writes, so for OpenCode both
`cache_read_tokens` and `cache_creation_tokens` overlap `input_tokens`.

## sessions

The `ynh run` sessions that ran in the window, one row for each launch, newest first. A session is in
the window if it recorded anything there, so one that started earlier and is still recording is
listed. Its start is looked for up to 6 days before the window (with the default window, a week
back); a session still running that started before that has no `started`, and may have no `seat` or
`labels`. One that has ended has them from the record of its end.
The JSON's `since` and `until` say what window was read. The answer is never cut: there is no row
limit.

| Column | Meaning |
|---|---|
| `session` | The `ynh.session.id`. |
| `seat` | The id of the installed harness that was launched (`ynh.harness.name`), or `(unknown)`: see [When the seat is unknown](#when-the-seat-is-unknown). |
| `parent`, `parent_seat` | The session that launched it and that one's seat. Both can be empty for a session that was launched from inside another. |
| `vendor`, `focus`, `item`, `lane` | What it was launched with, where recorded. |
| `started`, `ended` | When it started, and when it ended if it has. |
| `last_seen` | The time of its latest record. |
| `outcome` | For an ended session, its `ynh.session.outcome`. For one that has not ended, exactly one of the three texts below. |
| `exit_code` | The tool's exit code, if it ended with one. |
| `duration_s` | From start to end, in seconds. Empty until it ends. |
| `requests` | Model requests Claude Code or OpenCode reported. |
| `input_tokens`, `output_tokens` | Tokens reported. |
| `cost_usd` | The cost reported. Empty when none was recorded, and 0 only when 0 was reported. |
| `model_s`, `tool_s`, `waiting_s` | Seconds in model requests, in tools and waiting for a person to allow a tool, summed over Claude Code's spans. They can overlap, so they can add up to more than the session. |
| `vendor_telemetry` | `true` if anything from the vendor's own telemetry is recorded for the session, else `false`. |
| `trace_id` | The trace, for [`trace`](#trace). |
| `labels` | Its run labels, as `key:value` joined by commas. An answer names at most 100 values of one key, the ones most of its sessions carry (ties by value); any other reads as `(other)`. `--label` still matches the recorded value. |

A session that has not ended has one of these outcomes:

| Outcome | When |
|---|---|
| `(open, no telemetry)` | Nothing from the vendor's telemetry is recorded for it. It is never shown as stale, however old. |
| `(open)` | It has vendor telemetry and has recorded something in the last 30 minutes. |
| `(stale)` | It has vendor telemetry and has recorded nothing at all for 30 minutes. |

The 30 minutes are measured to the end of the window, and any record of the session counts,
including metric points. A session with no telemetry is still listed only in a window that holds one
of its records, such as its start: widen `--since` to see an old one. [runs](#runs) and
[recent](#recent) show only `(open)` and `(stale)`, from the session's spans alone.

A record is the vendor's when its `service.name` is `claude-code`, `github-copilot` or `opencode` or
starts with `codex`, or its name starts with `claude_code.` or `codex.`. `requests`, `input_tokens`,
`output_tokens` and `cost_usd` each come from one place, so nothing is counted twice: Claude Code's
`llm_request` spans and OpenCode's `SessionStep.attempt` spans, else Claude Code's `api_request` events
(where it puts its cost), else, for the tokens and cost, the session's `ynh.run` span. So `cost_usd` can be filled here where [cost](#cost), which reads
spans, has none. An OpenCode attempt that failed is counted in `requests` and adds no tokens or cost, and what
[`cost`](#cost) says is not counted for OpenCode is missing here too. [`session`](#session) does not read OpenCode's tokens or cost yet, so for an OpenCode
session its rows do not add up to these. Codex's and Copilot CLI's
requests and tokens are not read yet, so those columns are empty for their sessions.

### When the seat is unknown

The seat is the harness name on ynh's records of the launch. A session reads `(unknown)` when:

- it was launched from a folder, with `--harness-file` or from the current directory. Such a
  launch has no installed id, and ynh does not send the manifest's `name` in its place; or
- the query read no record of its start or end that names it, such as a session still running that
  started before the lookback described above.

The `seat` label is not used instead, although `labels` may show one. ynh passes a session's
labels on, as `YNH_LABELS`, to the processes it starts. The launched harness's own manifest beats an
inherited label ([spec 4.2](https://github.com/eyelock/ynh/blob/develop/docs/spec/telemetry.md#4-labels-on-a-delegate)), but a launch made inside a seat's
session still carries that seat's label when its manifest sets none, and an older ynh let the
inherited one win. So falling back to it could count the launch as that seat.

## session

What one session recorded, in order: its spans, its events, and the start of each session it
launched. The argument is its `ynh.session.id`, with or without dashes, in any case. Its totals are
its row in [`sessions`](#sessions). The answer is never cut.

| Column | Meaning |
|---|---|
| `time` | The span's start or the event's time. |
| `record` | `span` or `event`. |
| `name`, `service` | What it is and what wrote it. |
| `session`, `seat` | The session and seat it belongs to: another's for the start of a session this one launched. |
| `detail` | The tool or model it names, if any; for a Claude Code `Skill` call, the skill. |
| `outcome`, `status`, `duration_ms` | How it went. |
| `item` | The item it names, if any. |
| `trace_id`, `span_id` | The ids. |
| `input_tokens`, `output_tokens`, `cache_read_tokens`, `cache_creation_tokens`, `cost_usd` | What one request used and cost, on one row of each request: see [what a request cost](#what-a-request-cost). |
| `model` | The model the record names. |
| `tool_name` | The tool (`tool_name`, else `gen_ai.tool.name`). |
| `skill_name` | The skill (`skill.name`, else `skill_name`). |
| `agent_name` | The agent or subagent (`agent.name`, else `agent_name`, `agent_type` or `subagent_type`). On a Claude Code `Agent` call it is the subagent being started. |
| `success` | `true` or `false`, where the record says. |
| `tool_use_id` | The tool call (`tool_use_id`, else `call_id` or `gen_ai.tool.call.id`): the records of one call share it. |
| `request_id` | The model request (`request_id`): a tool call's events carry the id of the request that asked for it. |
| `program` | The program of a shell call (`ynr.shell.program`, else `bash_argv0`), on the `claude_code.tool` span only: see [the program of a shell call](#the-program-of-a-shell-call). |

A column is empty where the record does not carry it. A skill or subagent name is only as good as what
the vendor records ([ynh #1375](https://github.com/eyelock/ynh/issues/1375)).

### What a request cost

A Claude Code request is recorded twice, as a `claude_code.llm_request` span and as an `api_request`
event. As [`sessions`](#sessions) does, each of the five figures is taken from one place for the whole
session (the spans, else the events, else the `ynh.run` span) and is empty on the other rows, so each
column adds up to the session's total. `sessions` totals input and output tokens and cost; the cache
columns follow the same rule. Claude Code names the skill and subagent of a request on the event
only, so the span takes them from the event with its `request_id`. Claude Code can name a skill on
every request after the one that used it.

On a Claude Code span `input_tokens` includes the cache reads and cache writes
(`gen_ai.usage.input_tokens`), so `cache_read_tokens` and `cache_creation_tokens` overlap it. Where
the figures come from its `api_request` events, `input_tokens` does not include them.

### The program of a shell call

`program` is filled on a Claude Code `claude_code.tool` span, the one record that carries it, and
empty on the call's other rows; join them by `tool_use_id`. It is `ynr.shell.program`, else
`bash_argv0`, and shows only a word on the list compiled into ynr
([shellprog.go](../../internal/shellprog/shellprog.go)), whatever the stored record holds.

`bash_argv0` is the first program as Claude Code names it. `ynr.shell.program` is what `ynr relay`
reads from the command line before it drops it, when Claude Code's tool details are on
(`OTEL_LOG_TOOL_DETAILS=1`). The relay passes over comment lines, `NAME=value` steps and prefixes,
and `cd` steps ended by `&&`, `;` or a newline, so `cd x && make` reads `make`. It reads `python3`
as `python` and `pip3` as `pip`, and at most the first 4,096 bytes. It gives no value for what it
cannot read with certainty, among them a substitution, a redirect before the program, a quoted
program, a path, `env`, `sudo` and other wrappers, a compound command and `cd x || y`; the column
then shows `bash_argv0`.

- One name per call: `cd x && make && git push` reads `make`.
- The name is the program the line names, not proof that it ran: if the `cd` fails, `make` does not.
- An alias or a function with a listed name reads as that name.
- `cd` can mean a lone `cd`, a line the relay could not read, or a session with tool details off.
- Records from before the relay derived the name do not change: their `full_command` was never
  stored.
- A program outside the list is empty. No subcommand: `git push` reads `git`.
- `sh -c` and `bash -c` read as the shell.
- Codex, Copilot CLI and OpenCode leave it empty.

### What other vendors leave empty

| Vendor | Filled | Empty |
|---|---|---|
| Codex | `model`, `tool_name`, `agent_name` (`/root` for its main agent), `success`, `tool_use_id` | the tokens and cost columns, `skill_name`, `request_id`, `program` |
| Copilot CLI | `model`, `tool_name`, `tool_use_id` | the tokens and cost columns, `skill_name`, `agent_name`, `success`, `request_id`, `program` |
| OpenCode | `model` | every other new column: the relay keeps its model calls only, and their tokens and cost are not read by this query |

Seen with Codex 0.177.1 and Copilot CLI 1.0.129 running one shell command. Their tokens are not read
by `sessions` either.

Neither query shows a prompt, a response or a tool's input or output. Memory calls appear in a
session only where ynm's records carry its `ynh.session.id`.

## session-attributes and span-attributes

Records whole: every attribute, of the resource and of the record, as stored. `session-attributes`
takes a `ynh.session.id` and answers with that session's spans, log records and metric points,
oldest first. `span-attributes` takes a trace id and a span id joined by `/` and answers with that
span. Neither has a row limit. They are read from the spool and from the store alike.

```
ynr query session-attributes <session id> --format json
ynr query span-attributes <trace id>/<span id> --format json
```

| Column | Meaning |
|---|---|
| `time` | When the record happened. A span's is its start. |
| `record` | `span`, `log` or `metric`. |
| `name`, `service` | The span's name, the log record's event name or the metric's name, and what wrote it. |
| `session` | The record's `ynh.session.id`. |
| `trace_id`, `span_id` | The ids, where the record has them. A metric point has none. |
| `resource` | The resource's attributes, as a JSON object. |
| `attributes` | The record's own attributes, as a JSON object. |

Every attribute value is a string: a number or a boolean as written (`"12"`, `"true"`), an array or
a map as JSON text. A key recorded twice keeps its first value. Attributes `ynr serve` stamps, such
as `ynr.provenance`, are in `resource`.

They return what is stored and no more. A vendor's record that came through
[`ynr relay`](cli.md#ynr-relay) was scrubbed before it was written, so what the relay strips is not
there; a record written to the spool by other means is returned as it was written. An erased handle
in `user.name` reads as `(erased)`. Unlike the other queries, these can show what a person or a
model wrote, where a record stores it in an attribute. A log record's body, and the attributes of a
scope, a span event or a span link, are not returned. A session launched by this one has its own
id: ask for it by that id.

## Claude Code's own records

`seats`, `subagents` and `accounts` read what Claude Code itself exports through `ynr relay` ([Run ynr
with Claude Code](../how-to/run-with-claude-code.md)), not the `ynh.run` spans, so they cover an
interactive seat that `ynh run` launched as well as `ynh agent run`. They always read records, never
rollups, so `--label` is accepted over any window. A **seat** is named by
ynh's own records of the launch, since Claude Code's records carry `ynh.session.id` but not the
harness name: each record is joined, by `ynh.session.id`, to the `ynh.session` span or the
`ynh.session.started` log event, and takes its `ynh.harness.name`. A harness name on the record
itself wins. The span is exported when the session ends and the event at launch, so a running seat
is named by its start event. Both are read from the same hours as the records, and a batch is filed
by the hour it was received: a session is named when its start or its end falls in those hours (the
window, an hour either side; with `--label`, up to 6 days earlier too). A session that began before
that and is still running is `(unknown)`, as is a record with no session id, and a harness run by path rather than installed id
has no name to give. As with
`cost`, ynr never prices tokens: cost is what Claude Code reported. The day is the UTC day of the record.

### seats

Claude Code's tokens, cost and active time by day for each seat, from its `claude_code.token.usage`,
`claude_code.cost.usage` and `claude_code.active_time.total` metrics.

| Column | Meaning |
|---|---|
| `day` | The UTC day, `YYYY-MM-DD`. |
| `seat` | The harness name from the session's `ynh.session.started` event or `ynh.session` span, or `(unknown)`. |
| `input_tokens`, `output_tokens` | Tokens of `type` `input` and `output`. |
| `cache_read_tokens`, `cache_creation_tokens` | Tokens of `type` `cacheRead` and `cacheCreation`. |
| `cost_usd` | The summed `claude_code.cost.usage`. |
| `active_s` | The summed `claude_code.active_time.total`, in seconds (user and CLI time together). |

Ordered by day, newest first, then cost, highest first. A delta metric counts as it is. A cumulative
one counts its growth since the previous day it reported, so a session that spans days is not counted
whole each day; a cumulative series that started before the window counts its whole total on the
first day it reports inside it. A column is empty when Claude Code reported nothing of that kind.

### subagents

Requests, tokens, cost and request time by day, for each seat's main thread and each named subagent,
from Claude Code's `api_request` events. Claude Code names its subagents only with
`OTEL_LOG_TOOL_DETAILS=1`, which ynh sets only when the telemetry goes to a `ynr relay` that keeps
content out (`ynr info` capabilities 0.2.0 or later), and `0` otherwise
([spec 5.2.2](https://github.com/eyelock/ynh/blob/develop/docs/spec/telemetry.md#52-vendor-content-switches)). For a session recorded with `0`, every request
reads as `(main)`, a subagent's among them.

| Column | Meaning |
|---|---|
| `day`, `seat` | As for `seats`. |
| `agent` | The event's `agent.name`, else `agent_type`, else `subagent_type`, else `(main)` for the seat's own requests. |
| `requests` | How many API requests. |
| `input_tokens`, `output_tokens`, `cache_read_tokens`, `cache_creation_tokens` | The summed event attributes of the same names. |
| `cost_usd` | The summed `cost_usd`. |
| `request_s` | The summed `duration_ms` of the requests, in seconds: time spent waiting on the model, not active time. |

Ordered by day, newest first, then cost, highest first.

### accounts

The columns of `seats`, with `account` in place of `seat`: the HMAC-hashed `user.account_uuid` the
relay wrote ([ADR-006](../adr/006-sibling-instrumentation-contract.md) rule 10), or `(none)` when a
record has none. The hash is the same for one account across records and cannot be reversed. A relay
with no key, such as a per-launch one, drops the id, so its records read `(none)`.

## Long windows

`runs` and `cost` answer a window longer than 7 days from the daily and monthly rollups instead of
from records, in whole days. The `median_s` column is then empty, because a median cannot be rolled
up. `cost` counts vendor model-call spans there too ([cost](#cost)). The other
queries always read records, `seats`, `subagents` and `accounts` among them.

Records still in the spool, when no server answers, are added to today's.

Rollups are written for a day after it has closed, so the open day, and a closed day whose rollup is
not written yet (ynr serve was down), have none. For those days the query reads the records received
that day instead, with the same grouping a rollup uses, and adds them to the rollups. Each day is
counted once, by the day its records were received, and whole: a day is never half rollup and half
records. A window longer than 7 days therefore includes today, in either build of the store (folder
or S3), and in the hot tier when the window reaches back past what the hot tier holds. Only records still
in the store can be read: a day that has neither a rollup nor records is empty.

In the result, `FromRollups` is true for these answers, and `FromRecords` is also true when some
days came from records.

Handles: `recent`, `item` and `trace` show `actor`, the `user.name` handle, so a person can check an
erasure ([Set retention and erase a person](../how-to/set-retention-and-erase-a-person.md)).
The dashboard, which shows these tables, requires sign-in on `ynr central`.

## Promoted columns

The queries read `spans`, `logs` and `metric_points`, which promote these attributes to columns. Where
a tool has its own name for the same thing, the first one present wins.

| Column | Attribute |
|---|---|
| `service` | `service.name` |
| `item_key` | `ynf.item.key`, else `ynh.item.key` |
| `session_id` | `ynh.session.id`, the record's own before its resource's: a session launched from inside another carries that one's id on its resource |
| `step_id` | `ynf.step.id` |
| `run_id` | `ynf.run.id` |
| `lane` | `ynf.lane` |
| `harness` | `ynf.lane.harness`, else `ynh.harness.name` |
| `focus` | `ynf.lane.focus`, else `ynh.run.focus` |
| `repo` | `ynf.repo`, else `vcs.repository.url.full` |
| `outcome` | `ynf.outcome`, else `ynh.run.outcome`, else `ynh.session.outcome`, else `ynm.outcome` |
| `actor` | `user.name` |
| `model` | `gen_ai.response.model`, else `gen_ai.request.model` |
| `provenance` | `ynr.provenance` |
| `collector_id` | `ynr.collector.id` |
| `collector_instance` | `ynr.collector.instance` |
| `received_at` | `ynr.received_at`, as a time in UTC |

`labels` is a `MAP(VARCHAR, VARCHAR)` of every `ynh.label.<key>` resource attribute, keyed by the key
without the prefix (`labels['wheelhouse']`), empty when the record has none. It is a column of its own,
not one column per key, and it is built from the resource only: a `ynh.label.*` attribute on a span or
log record is not a label. A key set twice keeps its first value. The grammar of keys and values is
[ADR-006](../adr/006-sibling-instrumentation-contract.md) rule 10.

A span's `cost_usd` is `ynh.run.cost_usd`. A record is kept once: a span by its trace id and span id,
and a log record or metric point by a hash of its content and its resource's attributes, apart from
`ynr.received_at`, `ynr.provenance.warning`, `ynr.collector.id` and `ynr.collector.instance`, so a
batch shipped twice, or a record both in the store and in the spool, is not counted twice. A handle on the erasure list reads as `(erased)` wherever it is the value of a `user.name`
attribute, `actor` included.
