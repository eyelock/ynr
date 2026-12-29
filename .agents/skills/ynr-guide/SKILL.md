---
name: ynr-guide
description: Helps people use ynr, "your named reporting", the OpenTelemetry spool, collector, store and dashboard for ynh, ynm, ynf and vendor CLIs. Answers how ynr works and walks through installing it, running ynr serve, ynr doctor, sending Claude Code telemetry through ynr relay, asking about runs, cost and sessions with ynr query, retention and erasure, ynr central on S3, and ynr conformance. Use when someone mentions ynr, the spool, a relay, telemetry or traces that are missing, or what agent runs cost. For people using ynr on their own projects. Not for changing ynr itself, so do not use it to edit, debug, test or find things in the ynr repository's source code, commands or checks.
---

# Use ynr

Tools write telemetry as files into a folder, the **spool**. `ynr serve` reads it, stamps
where each record came from and ships it to a **store**, by default a local folder, and
optionally to an OTLP/HTTP endpoint. `ynr query` asks what happened.

## Start here

```bash
ynr --help       # every command, flag and environment fallback
ynr version      # ends (slim) or (full)
ynr info         # spool root, and whether a serve holds it
ynr doctor       # why records are not arriving. Only reads.
ynr init         # make the spool, so tools record with no ynr serve
```

`ynr <command> --help` (or `-h`) lists one command's flags and their defaults, for `info`,
`init`, `doctor`, `serve`, `central`, `relay`, `tail`, `conformance`, `telemetry registry`
and `query <name>`. It prints to stderr and exits 2, which is not a failure. `ynr query
--help` lists the named queries and exits 0. `ynr version` and `ynr telemetry` take no help
flag. For what the commands do and the environment fallbacks, read the whole of `ynr --help`.
`ynr doctor` exits 1 on any `warn` or `fail`, including harmless ones such as a
`ynr serve` that stopped in the last 7 days. Read each line, not just the exit code.

If `ynr` is missing: `brew install eyelock/tap/ynr` (the full build).

## Common jobs

| They want to | Do this | Read |
|---|---|---|
| collect on a laptop | `ynr serve --ui 127.0.0.1:4319` (runs in the foreground) | tutorial/laptop/README.md |
| get Claude Code's telemetry | with ynh, `ynh agent run --telemetry-relay`; by hand, `ynr relay --spool <writer folder> --format json` | how-to/run-with-claude-code.md |
| watch records arrive | `ynr tail` | reference/cli.md |
| ask about runs, cost, sessions, traces | `ynr query` lists the named queries, then `ynr query <name> [argument] --since 7d` | reference/named-queries.md |
| also send to Jaeger or a vendor | `ynr serve --upstream <endpoint>` | reference/cli.md |
| find why nothing arrives | `ynr doctor`, with the same `--spool` and `--store` as the serve | how-to/diagnose-with-doctor.md |
| change retention, or erase a person | `--retain`, `--retain-bytes`, `--erase <file>` | how-to/set-retention-and-erase-a-person.md |
| share one store across machines | `ynr serve --store s3://...`, then `ynr central` | how-to/run-central-on-s3.md |
| check a tool's telemetry in CI | `ynr conformance` | how-to/add-conformance-to-ci.md |
| know where files and settings go | `ynr info` | reference/spool.md, reference/store.md, reference/environment.md |

`ynr serve`, `central` and `relay` run until stopped. ynr never starts itself, so
start one only when the user wants it running, and say how to stop it (Ctrl-C).

## Known traps

- With any `OTEL_EXPORTER_OTLP_*ENDPOINT` set, tools export there and write nothing
  to the spool.
- Tools and ynr find each other by bare name on `PATH`.
- `YNR_SPOOL_ROOT` is the spool root. `YNR_SPOOL` is one writer's folder inside it.
- `query`, `central` and `serve --ui` need the full build. The slim build can only
  ask a full `ynr serve` that is already running.
- A folder store keeps records 7 days and at most 1 GiB, and removes the oldest.
  In the full build, a day's traces and metrics outlast both until the day is rolled
  up (the size cap still applies to the day still open).
  Older questions about runs and cost come from rollups, which keep no labels, so
  `--label` is refused for `runs` and `cost` over more than 7 days.
- An S3 store's retention is the bucket's lifecycle rules, not ynr.

## Exit codes

`0` success, `1` `doctor` warned or failed or `conformance` failed a check, `2` usage,
`20` the spool, collector, store or upstream failed, `30` an invalid setting or the
command needs the full build.

## Answer from what you can check

The ynr repository is usually not in the user's project. Check in this order:

1. The installed CLI: `ynr --help`, `ynr doctor`, `ynr info --format json`.
2. The published docs. Fetch the raw page, `https://eyelock.github.io/ynr/<path>`,
   with a path from the table above. Start at
   `https://eyelock.github.io/ynr/README.md` or `.../reference/README.md`. A `#/...`
   URL returns an empty shell page.

The docs describe the latest release, so a newer or older build can differ. If a
command here is not in `ynr --help`, this build does not have it: say so.
