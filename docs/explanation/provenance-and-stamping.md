# Provenance and stamping

A dashboard is only worth reading if it can tell what the factory recorded from what a run claimed.
This page explains how ynr decides where a record came from, and why it does not take the record's
word for it.

## Two planes

ynf acts on CloudEvents: webhooks, topic messages, its own events. ynr receives telemetry from
anything that can write to the spool, and in a factory job that includes the agent. If both were one
channel, a prompt-injected agent could emit a forged `ynf.pr.merged` and steer the factory, which
would bypass the rule that the agent never holds forge or tracker write rights.

So they are two planes. The control plane is CloudEvents, written only by ynf's intake adapters. The
observation plane is OpenTelemetry, written by anyone and acted on by nobody. ynf mirrors each
CloudEvent it receives into telemetry as a short `ynf.intake` span, one way, and ynr never subscribes
to a control topic itself. Nothing, ynr included, converts telemetry into a control event.

## The folder decides

A record's attributes are claims the sender makes. A folder is set by whoever starts the writer, not
by the writer. So ynr stamps `ynr.provenance` from the folder a file was in, overwriting anything the
record said:

| Folder | Provenance | Written by |
|---|---|---|
| `factory/` | `factory` | ynf |
| `services/<service>/` | `service` | a long-lived hosted server |
| `runs/<run id>/` | `run` | one run: ynh, its relay, the vendor CLI, the agent |
| `local/` | `local` | anything on a laptop outside a factory |

Every `ynr.*` attribute a sender set is removed first. In docker mode a run's container has only its
own run folder mounted, so it cannot write anywhere else.

## The manifest says which factory

A run's records also need to say which lane, harness, focus, item and step they belong to. A run must
not be able to claim to belong to another factory, so these come from a manifest ynf writes for each
run into a folder the run cannot reach, `manifests/<run id>.json`. ynr stamps them on everything from
that run's folder, replacing what the sender set. A run folder with no manifest, or a bad one, gets a
`ynr.provenance.warning` instead of factory attributes.

## A run folder is hostile input

The agent can write straight into its folder, so the reader reads nothing on trust:

- it reads regular files only, opened without following links, refusing any file with more than one
  link, so a planted link to `manifests/`, `factory/` or a host file is ignored and counted, never read,
  shipped or deleted;
- it checks each file's owner and device;
- it bounds lines in length and skips and counts a malformed one.

The environment, not ynr, enforces disk quotas on a run folder, because a reader cannot stop a disk
filling. Where the runner cannot give per-run quotas, the spool lives on a filesystem of its own, so a
run can fill it and cost the job its remaining telemetry, but cannot stall ynf. Those guarantees
belong to ynf. `ynr serve` is the backstop: each run folder has a budget, the manifest's
`run_quota_bytes` (ynf's `telemetry.run_quota`) or 64 MiB, counted in bytes read. Once a folder has
been read up to its budget, ynr stops reading it, leaves the rest of its files for ynf's run capture,
counts it, and stamps `ynr.provenance.warning=over-budget` on the records it did ship from the file
it was cutting off. It replaces a `no-manifest` or `bad-manifest` warning on those records. Other
folders keep flowing. The count restarts if `ynr serve` does.

## Central trusts collectors, not stamps

In the cloud, many machines ship to one bucket. A **collector** is a runner pool or a host, never a
single job, and its id is part of its configuration. Each collector may write only its own segment of
the bucket, so the segment is its verified identity, and central stamps `ynr.collector.id` from it.
The job a record came from is data, `ynr.collector.instance`, not identity. ynr also stamps
`ynr.received_at`, the time it received the record, replacing anything the sender set.

Central does not yet check which collectors may carry `factory` or `service` provenance, and it
marks no record unverified: it reads `ynr.collector.id` as the collector wrote it, so a record
claiming either from any other collector, a laptop for instance, shows as genuine. The trust list
was decided against, so central trusts what its bucket holds (see the addendum to
[ADR-003](../adr/003-control-and-observation-planes.md)). The reader also accepts only keys of the
exact shape, because an IAM policy cannot fix a key's depth.

## People appear by their handle

Records name people by their handle in the system where they acted, qualified by its host, such as
`github.com/octocat`, in the standard `user.name` attribute, never by name or email. Handles are still
personal data. Retention bounds them, the central dashboard requires sign-in, and an erasure list
masks a handle in every query and removes it from the store: at the next compaction for hours inside
the compaction lookback, and, when the list is new or has changed, in one sweep of every older hour
inside the sweep's reach: on `ynr serve`, its `--retain` (7 days by default) or `--hot-window` if longer; on `ynr central`,
`--erase-reach` (30 days by default), or `--retain` for a folder store when that is longer. On an S3 store, set
these to reach at least as far as the bucket's lifecycle expiry. Erasure matches the handle only where it is a `user.name` attribute (on the
resource or the record) or a record's `actor`; it does not match hashed or raw account ids, display
names or email addresses, or a handle in any other attribute.

See [ADR-002](../adr/002-telemetry-model.md) and [ADR-003](../adr/003-control-and-observation-planes.md).
