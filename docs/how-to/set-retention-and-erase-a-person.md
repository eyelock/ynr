# Set retention and erase a person

Change how long a store keeps records, and remove a person's handle from every query and from the
store. Retention is done by ynr for a folder store and by the bucket for an S3 store; erasure works
the same on both.

## What you need

- The full build for erasure, which works through DuckDB's queries and compaction ([Install ynr](install.md)).
  Retention of a folder store works in both builds.
- The handle exactly as it appears in `user.name` on the records: the person's handle in the system
  where they acted, qualified by its host, such as `github.com/octocat`.

## Set retention on a folder store

A folder store keeps records for 7 days, at most 1 GiB, and rollups for 13 months. ynr applies this
when `ynr serve` or `ynr central` starts and every ten minutes after, and once on each
[`ynr serve --once`](../reference/cli.md#ynr-serve---once). Change the first two with
flags:

```bash
ynr serve --retain 72h --retain-bytes 536870912
```

`--retain` is how long batches, compacted parts and the item index are kept. `--retain-bytes` caps
their total size; when the store is over it, the oldest hour goes first, whole, so an hour never
keeps a manifest without its part. In the full build, a day's traces and metrics outlast both limits
until the day is rolled up ([Retention](../reference/store.md#retention)). `0` removes the size cap. Rollups are always kept for 13 months,
and `--retain` does not change that. The same flags exist on `ynr central`, which applies them only
when its store is a folder.

`--hot-window` is separate: it sets how far back the hot tier holds records for queries (7 days on
`ynr serve`, 6 hours on `ynr central`), not how long the store keeps them.

## Set retention on an S3 bucket

ynr does not delete from a bucket. The bucket's lifecycle rules are its retention, and the Terraform
in `infra/aws` makes one rule for each prefix. Set the days in `retention_days`:

```hcl
retention_days = { logs = 90, compacted_logs = 90 }
```

Unset prefixes keep their defaults: 30 days for batches, compacted parts and the item index,
396 days (13 months) for rollups, 7 days for leases, and never for registries. Events are log
records, so they live under `logs/` and take its retention. See
[Deploy the AWS infrastructure](deploy-the-aws-infrastructure.md).

## Erase a person's handle

Write the handles to erase in a file, one on each line. Blank lines and lines starting with `#` are
ignored; a handle has no spaces:

```text
# left the team 2026-10
github.com/octocat
```

Start every process that reads the store with the file:

```bash
ynr serve --erase ~/erase.txt
ynr central --store "s3://my-ynr-bucket?region=eu-west-2" --erase /etc/ynr/erase.txt
ynr query runs --erase ~/erase.txt        # a direct read of the store with no server running
```

`YNR_ERASE` sets it for each. A bad line stops the command with exit code 30 and names the line.

From then on the named handle reads as `(erased)` wherever it is the value of a `user.name` attribute. At the next compaction, ynr
re-compacts the hours that hold the handle without it, sweeping every hour inside the retention
when the list is new or changed, not only the compaction lookback, then deletes the superseded parts
and the batch files for those hours, rather than leaving them superseded. The sweep reaches the
longest of what the process keeps: on `ynr serve`, `--retain` (7 days by default) or `--hot-window` if longer; on
`ynr central`, `--erase-reach` (30 days) or `--compact-lookback` if longer, and, for a folder store, `--retain` if
longer still. On an S3 store the bucket's lifecycle expiry is the retention (30 days with the Terraform defaults),
so make the sweep reach at least that far: on `ynr central`, keep `--erase-reach` at least as long; on `ynr serve`,
which has no `--erase-reach`, set `--retain` or `--hot-window` at least as long:

```bash
ynr serve --store "s3://my-ynr-bucket?region=eu-west-2" --erase ~/erase.txt --retain 720h
```

Here `--retain` deletes nothing from the bucket; it only sets the sweep's reach. If the bucket keeps object
versions, the Terraform expires noncurrent versions after a day (`noncurrent_version_days`), so a
deleted object does not linger.

Erasure keys on the handle in a `user.name` attribute or a record's `actor`, nothing else: not hashed
or raw account ids, names or emails. Erasure reaches the object store and the hot tiers. It does not reach collector spools, which hold
data only until it is committed; ynf's run captures, under ynf's retention; a laptop's own folders
outside the store; or any upstream OTLP backend you forward to with `--upstream`, which is yours to
clear.

## Check it worked

`recent`, `item` and `trace` show each record's `actor`. Ask for the window that held the person's
runs, with the same `--erase` file or against the running server:

```bash
ynr query recent --since 7d
```

Their runs show `(erased)` in the `actor` column, and so do their spans and events in `item` and
`trace`. This holds at once, and again after compaction has rewritten the hours without the handle,
which you can see in the store: the hour's superseded parts and batches are gone. A handle that
appears only in a field other than `user.name` is not masked, so a name you can still see there
needs another look.

Keep the file in place for as long as the records may still exist: the list is what masks the handle
for a reader, including a hot tier that is rebuilt from the store.
