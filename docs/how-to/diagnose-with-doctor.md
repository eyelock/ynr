# Diagnose with ynr doctor

Find out why records are not arriving, or not being answered. `ynr doctor` only reads: it never
starts, stops or changes anything.

## Run it

```bash
ynr doctor
```

Example, in a shell where `OTEL_EXPORTER_OTLP_ENDPOINT` is set and a `ynr serve` that ran in the last 7
days has stopped:

```text
ynr v0.6.2-10-g2abb034 (full)
warn  otlp      OTEL_EXPORTER_OTLP_ENDPOINT set: tools export there instead of to ynr's spool
ok    path      ynr on PATH is this one: /Users/you/ynr-tutorial/bin/ynr
ok    spool     /Users/you/ynr-tutorial/state/ynr/spool
warn  serve     no ynr serve holds the spool, though one ran in the last 7 days, so nothing is shipped
ok    relay     no standing ynr relay writes into /Users/you/ynr-tutorial/state/ynr/spool/local
ok    vendor    no standing relay has reported names outside the Claude Code 2.1.347 list
ok    backlog   0 files, 0.0 MiB
ok    store     file:///Users/you/ynr-tutorial/data/ynr/store (0 rollup files)
warn  queries   no hot tier answering: ynr query reads the store and the spool itself, and needs the full build
```

The command exits 0 when every line is `ok` and 1 when any line is `warn` or `fail`. With `--format
json` it prints the version, the build and the checks as one object, for a script. It reads the spool
at `--spool` (or `YNR_SPOOL_ROOT`) and the store at `--store` (or `YNR_STORE`); pass the same ones
your `ynr serve` uses.

## Read each line

| Check | `ok` means | If it is not `ok` |
|---|---|---|
| `otlp` | No `OTEL_EXPORTER_OTLP_*ENDPOINT` is set in this environment. | Tools started from this environment export to that endpoint and the spool receives nothing from them. Unset it, or start the tool without it. Set globally for other tooling, this is a silent gap. |
| `path` | The `ynr` your shell finds is the one running. | `warn`: no `ynr` is on `PATH`, so other tools will not find one, or a different `ynr` is. Fix the `PATH`; tools find each other by bare name only. |
| `spool` | The `local/` folder exists, and only its owner can open it and `.ynr`. | `warn`: it does not exist yet (run `ynr init`, or the `mkdir` it prints) or its permissions are wider than the owner's. `fail`: no spool root is set, or it cannot be read. |
| `serve` | A `ynr serve` holds the spool (the pid and start time are shown), or none has in the last 7 days, since tools record without one. | `warn`: none does, though one ran in the last 7 days, so nothing is shipped. Start `ynr serve`. |
| `relay` | Shows the standing relay writing into the spool's `local/` folder, such as a Wheelhouse's, with its pid, endpoint and start time, or that none does. Most machines run none, so its absence is still `ok`. | `fail`: its lock file cannot be read. |
| `vendor` | No Claude Code attribute name outside the pinned list has reached the standing relay since it started, or no such relay has reported. | `warn`: the names are shown, names only. The relay dropped them from the records that carried them. A name a record only copied from its resource, with the same value, is not counted. See [Re-verify the Claude Code attribute list](re-verify-the-claude-code-attribute-list.md). |
| `backlog` | No closed spool file has waited long to be shipped, or no `ynr serve` has run in the last 7 days. | `warn`: a closed file has waited over 5 minutes. `ynr serve` ships a closed file at once, so it is not running or cannot reach its store. |
| `store` | The store opens and lists. | `warn`: no store is set, so `ynr serve` ships only to an upstream. `fail`: the URL is invalid or the store cannot be listed, such as an S3 error or missing credentials. |
| `queries` | A running `ynr serve` answers `ynr query` from its hot tier, or none has run in the last 7 days. | `warn`: nothing answers, though a `ynr serve` ran recently. `ynr query` then reads the store and the spool itself, which needs the full build. The slim build can never answer. |
| `limit` | One line for each service: its files and bytes, and what was removed to keep within [the folder limit](../reference/spool.md#the-folder-limit) and up to when. | `warn`: the service is over 256 MiB or 50,000 files. Its tool may hold an exporter older than the limit, or many of its processes were killed. |

## After a fix

Run `ynr doctor` again. A `serve` or `queries` warning turns `ok` as soon as a `ynr serve` is running on the
spool you are checking, which `ynr info` also reports as `serving`. If `backlog` warns, read the
terminal of the `ynr serve` that should be shipping for the error from the store, then run
`ynr doctor --store <url>` with the store URL it uses.

For what each file in the spool or the store should look like, see [Spool](../reference/spool.md)
and [Store](../reference/store.md).
