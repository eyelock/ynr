# ADR-006: The sibling instrumentation contract

Status: draft (2026-10-05)
Satisfies: FR-1, FR-6, NFR-1, NFR-2, NFR-3, NFR-6, NFR-8, NFR-11, NFR-12

**The normative text is ynh's [telemetry spec](https://github.com/eyelock/ynh/blob/develop/docs/spec/telemetry.md)** (Spec 8) for what ynh emits and for the
contract ynh, ynf and ynr share: the destination order, the spool, the relay and the privacy rules.
This ADR stays as the record of how the decisions were reached, and states the contract for the other
tools; where it differs from the spec, the spec wins. (Amended 2026-12-29.)

## Context

ynh, ynm and ynf each need an OpenTelemetry design. Designed separately, they would drift: three
setups, three ways to join a trace, three ideas of what is safe to export. Designed here in full,
ynr would be dictating each tool's internals.

So this ADR is the contract: what any YN* tool, present or future, does to take part. Each tool
records how it meets the contract in its own documents, and the asks are tracked as one issue per
tool.

## Decision

**Every participating tool:**

1. **Sets up once, at process start,** with its language's official OpenTelemetry SDK and the
   spool exporter package for its language (ADR-004), choosing where to write in ADR-004's
   order: another collector only when the operator has set `OTEL_EXPORTER_OTLP_*` explicitly,
   otherwise ynr's spool, otherwise the no-op providers.
2. **Describes itself** with `service.name`, `service.version` and `service.instance.id`, honours
   the standard `OTEL_RESOURCE_ATTRIBUTES`, and merges the
   [session resource variable](#the-session-resource-variable), `YNR_RESOURCE_ATTRIBUTES`.
3. **Joins the trace it was given.** A process reads `TRACEPARENT` and `TRACESTATE` from its
   environment; a server reads W3C trace context from request headers, MCP included. With none,
   it starts a trace. A vendor CLI that ignores an inbound `TRACEPARENT` is joined by other means
   (ADR-004: `ynh.session.id` in its resource attributes, and the relay stamping it).
4. **Passes the trace on, within the factory.** Every process it spawns gets `TRACEPARENT`, and
   every call to another of our tools (ynh, ynm, ynf, ynr) carries the W3C headers. Calls to
   third parties, such as a model API, an identity provider, a forge or a tracker, carry none:
   they never report to ynr, so the headers would only let an outside service correlate our
   requests. A process it spawns inherits its spool folder, unless the tool is the one giving
   that process a folder of its own (ynf for runs, ADR-004). It also inherits
   `YNR_RESOURCE_ATTRIBUTES` unchanged, unless the tool is starting a session.
5. **Announces each unit of work** with a `started` event when it begins (ADR-002).
6. **Spans its boundaries, not its functions:** one span per unit of the tool's own work, and a
   child span per call out to another system (git, a forge, a tracker, ynm, a store, a model).
7. **Owns and declares its names** (ADR-007): a registry in its own repository, under its own
   prefix, pinned to an OpenTelemetry semantic-conventions version, with constants generated from
   it and `<tool> telemetry registry --format json` printing it.
8. **Keeps metric attributes low-cardinality.** Lane, outcome, model and service are fine; item
   keys, run ids and trace ids never go on a metric. Limits are declared in its registry
   (ADR-008). One named exception: `ynh.session.id` (rule 10) may reach a vendor's metrics as a
   resource attribute, since `ynh run` appends it to the vendor's resource attributes and a
   per-launch relay stamps it on every record, metrics included. It has one value per launch, and
   ynr drops it or rolls it up before rollups, so it never becomes a rollup dimension.
9. **Bridges its existing logger** into OpenTelemetry and keeps its human output unchanged.
10. **Exports no content** (NFR-6): no prompts, completions, ticket or comment text, code or
    memory bodies. Ids, enums, counts, durations and hashes only. People appear only by their
    host-qualified handle, never by name or email (ADR-002). It redacts secrets from string values
    at the source, before anything reaches the spool, and runs vendor CLIs with their content
    options off (the one exception is the tool-details option, below). No paths and no host names either: a tool never exports its working directory,
    the machine's name, or a path under the user's home, which names their account. Vendor CLIs
    cannot always be told this (Codex sends `cwd` and `host.name` and has no setting to stop it,
    and its logs carry `user.email`), so `ynr relay` enforces it for every vendor: before anything
    reaches the spool, it drops `user.email`, `user.full_name`, `cwd`, `host.name`, `host.id`, `host.ip`, `host.mac`, `process.owner`, `process.command`,
    `process.command_line`, `process.command_args` and `process.executable.path`, any attribute
    whose whole value is an email address, and any whose value is the user's home folder or an
    absolute path under it, from traces,
    metrics and logs (resource, scope, span, span event and link, data point and exemplar, and log
    record attributes). They are dropped, not hashed, with one exception: account ids (below).
    The relay also drops the attribute names that carry prompts, task text, tool inputs and outputs,
    error message text and file paths, empties span status messages, and empties log bodies that
    are not the event name ([CLI reference](../reference/cli.md#ynr-relay)).
    `ynr conformance` checks this: rule 10's scrub check sends a fixture of vendor records carrying
    these keys, content, a whole email address and a path under the home folder as other keys'
    values, and a forged `ynr.shell.program`, and Claude Code records with an unverified
    attribute, a raw error string, command lines and unlisted program names, through the relay and
    fails if any reaches the spool raw, or if a listed program name, or the one derived from a
    command line, does not.

    - **OpenCode is held to an allow-list** (amended 2026-12-22). Nearly all it sends holds paths
      under the home folder, and one log record holds the command line, prompt included, so a strip
      list cannot cover it. `ynr relay` keeps only the model call's span, with the listed
      attributes, and drops its logs and metrics ([CLI reference](../reference/cli.md#ynr-relay)).
    - **Tool details only behind the strip list.** A vendor's tool-detail option (Claude Code's
      `OTEL_LOG_TOOL_DETAILS`) may be on only when its telemetry reaches the spool through
      `ynr relay`, never straight to a spool or a backend. It logs what a tool was asked to do, so
      the relay strips `tool_input` and `tool_parameters` whole, wherever they appear, and keeps
      the names the option adds that identify a seat and no content: `agent.name`, `agent_type`
      and `subagent_type`. With the relay not in the path, the option stays off. Claude Code's
      records are held to the attribute names verified for the pinned version: any other name is
      dropped, and so are `error` and a span's status message, which carry raw error strings.
      `ynr info` says a relay does this with capabilities 0.2.0 or later.
    - **A shell call's program name is kept, from a fixed list.** Claude Code names the first
      program of a shell call in `bash_argv0`, with tool details on or off. The relay keeps the
      attribute only when its whole value is a word on a list compiled into ynr (`git`, `make`,
      `npm`, ...), and drops it otherwise, so nothing but one of those words can reach the spool
      through it. The rule holds for the attribute on any record from any vendor. The list is
      ynr's own and does not rely on the vendor's. `tool_input`, `tool_parameters` and
      `full_command` are still stripped whole. One value is derived from `full_command` first: on a
      `claude_code.tool` span in a Claude Code scope the relay reads which program the command names,
      after any leading `cd`, assignment or comment, and writes it to `ynr.shell.program` only when
      it is a word on the same list. It reads that value from the top-level `full_command` string
      and nothing else, and when it cannot read the command with certainty it writes nothing. It
      drops an incoming `ynr.shell.program`, whatever its value, on any record from any vendor.
    - **Account ids are kept only as a keyed one-way hash.** `user.id`, `user.account_uuid`,
      `user.account_id` and `organization.id` are replaced by their HMAC-SHA-256 under
      one fixed secret key per Wheelhouse, held by the Wheelhouse's standing relay, so the same
      account groups together across records and cannot be read back. The value is the hex HMAC
      together with a short public key id derived from the key, so a reader can see which key
      produced it without learning the key. The key is a key file only, never the key's value in
      an environment variable: the relay is given the file by flag, or by an environment variable
      that names the file. The file must have mode 0600 and must not lie under the spool root,
      and the relay refuses one that does or that group or others can read. The key is never
      written to the spool, a log, a span or a metric, and never exported. With no key
      configured (a per-run or per-launch relay, such as that of `ynh agent run` or `ynh run` in
      ADR-004, has none) the relay drops these four attributes rather than keep them raw or hash
      them unkeyed (a plain hash of a guessable id can be reversed by trying ids). Losing the key
      means the relay can no longer reproduce the hashes: ids already hashed stay as they were
      and cannot be matched to new ones. Changing the key starts a new set of hashes the same
      way: records of one account before and after do not join, nothing in the spool can be
      re-hashed, and a report across the change counts that account twice. Neither exposes an
      id, so a key change is a deliberate, recorded act, not a repair.
    - **Run labels are ids the user chose, never content.** A tool that lets a user attach labels
      to a run exports each as the resource attribute `<tool prefix>.label.<key>` (ynh's are
      `ynh.label.<key>`), and only when it meets these limits:
      - a key matches `^[a-z][a-z0-9_.-]{0,31}$`;
      - a value matches `^[A-Za-z0-9._/#-]{1,64}$`, so it has no spaces and no `@`, and it neither
        starts with `/` or `~` nor contains the user's home folder;
      - a run has at most 16 labels;
      - a label never holds a person's name or email, a host name, a secret, or a run or item id.
        It is a short id for a Wheelhouse, a project or a batch: the key `wheelhouse` with the
        value `ynw`, for instance.

      The tool refuses an invalid label at the source, before anything reaches the spool; it does
      not export a sanitised version. This holds for every vendor the tool runs, since the label
      belongs to the run and not to a vendor's own telemetry. Resource attributes reach metrics,
      so rule 8's cardinality limit applies: a tool declares the cap on distinct label values in
      its registry (ADR-008). A tool is not required to count values; ynr's `sessions` answer
      names at most 100 values of one key and reads the rest as `(other)` (amended 2026-12-29).
    - **`ynh.session.id` is an id, not content.** The id `ynh run` gives a launch, set on its
      `ynh.session` span and appended to the vendor's resource attributes, and stamped by a
      per-launch relay on what it receives, is generated by ynh and holds no name, path or host.
      It joins records, and it is the one named exception to rule 8: it may sit on a vendor's
      metrics (one value per launch), and ynr drops or rolls it up before rollups.
11. **Records outcomes, not just errors.** A unit of work's span ends with the tool's own outcome
    vocabulary as an attribute (ynf's `converged`, `budget`, `stuck`, …) and its status set from
    it.
12. **Never blocks and never fails because of telemetry** (NFR-1). Writes are batched, its spool
    files are capped, the flush on exit is bounded (2 seconds, default), errors are swallowed and
    counted, and telemetry never changes an exit code.
13. **Never writes telemetry into memory, and never acts on it** (NFR-4, NFR-5).
14. **Starts nothing because it found ynr** (NFR-11). It starts `ynr serve` or `ynr relay` only
    when its configuration says so.
15. **Proves it in CI** with `ynr conformance` (ADR-008).

### The session resource variable

A vendor CLI may not pass `OTEL_RESOURCE_ATTRIBUTES` to the processes it starts
([below](#what-each-vendor-passes-on)), so a tool it starts cannot tell which session it is in, and
a session launched from there cannot name its parent. **`YNR_RESOURCE_ATTRIBUTES`** carries the
same thing under a name those vendors leave alone. A tool merges whatever it holds, so it needs to
know no other tool's names, and works the same when it is unset.

- **Format:** that of `OTEL_RESOURCE_ATTRIBUTES`: comma-separated `key=value` pairs, values
  percent-encoded, no spaces. A reader skips a pair it cannot parse and keeps the rest; it never
  fails on one (rule 12).
- **Contents:** only what describes the session, within rule 10: its id and its run labels (ynh's
  are `ynh.session.id` and `ynh.label.<key>`). Never `service.*`; a reader ignores any it finds.
- **Merge:** a reader takes the attributes of both variables. For a key both carry,
  `OTEL_RESOURCE_ATTRIBUTES` wins: it is what an operator sets on purpose, and a session started
  by a tool that predates this variable writes only that one, leaving an older session's value in
  `YNR_RESOURCE_ATTRIBUTES`. A tool's own `service.name`, `service.version` and
  `service.instance.id` are not replaced by either.
- **Who sets it:** a tool that starts a session (`ynh run`) sets it on every start, replacing what
  it inherited, with the session's own id and labels, the values it adds to
  `OTEL_RESOURCE_ATTRIBUTES`. With nothing to put in it, it removes it. Every other tool passes it
  on unchanged. A tool that wants the parent session's id reads it by the merge above before it
  replaces the variable.
- **Where a vendor does not pass its environment on**, the tool that starts the session also names
  the variable in that vendor's configuration for each MCP server it writes (below).
- **Read once, at process start** (rule 1). A server that several sessions share holds at most one
  session's value, so its records cannot be placed in the others.

#### What each vendor passes on

Seen 2026-12-24 on macOS: headless runs of each CLI with both variables set, recording what its
child processes received. "Both" means both variables arrived unchanged; "`YNR_` only" means
`YNR_RESOURCE_ATTRIBUTES` arrived and `OTEL_RESOURCE_ATTRIBUTES` did not.

| Vendor (version) | Shell command | Hook | MCP server (stdio) |
|---|---|---|---|
| Claude Code (2.1.358) | `YNR_` only | `YNR_` only | `YNR_` only |
| Codex (0.180.0) | both | both | neither; `YNR_` when the server's `env_vars` names it |
| Copilot CLI (1.0.129) | `YNR_` only | `YNR_` only | both |
| OpenCode (2.5.1) | both | not checked | both |
| Cursor agent (2026.12.15) | both | both | neither; `YNR_` when the server's `env` has `"YNR_RESOURCE_ATTRIBUTES": "${env:YNR_RESOURCE_ATTRIBUTES}"` |

- Claude Code gave the same result with its telemetry on and off. The other vendors' own telemetry
  was not turned on.
- With the variable unset, Cursor hands the server the text `${env:YNR_RESOURCE_ATTRIBUTES}`, which
  is not a pair, so a reader skips it.
- Interactive sessions were not checked, nor OpenCode's background service (it was run with
  `--standalone`). A service that outlives the run that started it would not have a later session's
  environment.

**Each tool records its own design where its decisions live:**

| Tool | Where | Why there |
|---|---|---|
| ynm | a new ADR | ynm's ADRs were consolidated at v0.1.0, so changes get a new ADR |
| ynf | addenda to ADR-002, 007, 009, 010, 011 and 012 | ynf's ADRs are drafts in the build phase |
| ynh | a docs page | ynh records decisions in its docs |

**The asks, one issue per tool:**

| Tool | Issue | Scope |
|---|---|---|
| ynh | [eyelock/ynh#514](https://github.com/eyelock/ynh/issues/514) | `ynh agent run`: spool output, joining ynf's trace, the relay setting and vendor configuration, the slim `ynr` in the base image, conformance against the stub vendor; and `ynh run`'s own `ynh.session` record for every launch and vendor, with the vendor's telemetry wired to a relay and joined to it (ADR-004) |
| ynf | [eyelock/ynf#86](https://github.com/eyelock/ynf/issues/86) | step traces linked through intake spans, the CloudEvents mirror, lane ids, run folders, quotas and manifests, starting `ynr serve` when configured, the full-chain conformance check |
| ynm | [eyelock/ynm#62](https://github.com/eyelock/ynm/issues/62) | an `otel` audit provider, server spans, trace context in, spool output, `services/ynm/` when hosted, a lazily loaded SDK |

## Alternatives

- **Each tool designs its own telemetry.** Not chosen: names, propagation and content rules would
  drift, and the dashboards would have to know each tool's dialect.
- **ynr writes the instrumentation in each repository.** Not chosen: it couples ynr to every
  tool's internals and breaks NFR-8.

## Consequences

- A new YN* tool joins by meeting this list; nothing in ynr changes.
- A tool that meets the contract also works with any OpenTelemetry backend, without ynr.

## Open questions

- Whether the relay should keep a hashed form of a host or path attribute instead of dropping it,
  so runs on one machine can still be grouped. Until that is decided, it drops them.
- Whether the relay drops a vendor's `user.name`. ADR-002 puts a person's host-qualified handle
  in `user.name`, so a handle there is allowed, but a vendor may put a display name there. The
  relay keeps it for now.

## History

- 2026-10-05: drafted.
- 2026-10-31: no paths or host names in exported attributes, enforced for vendor CLIs by the relay
  (decided in the review of [ynh #649](https://github.com/eyelock/ynh/pull/649)).
- 2026-10-31: the relay also drops `user.email`, `user.full_name` and any value that is an email
  address, enforcing rule 10's ban on email addresses and names for vendor CLIs.
- 2026-11-01: rule 10 allows a vendor's tool details only behind the relay's strip list
  (`tool_input` and `tool_parameters` dropped whole), and keeps account ids (`user.id`,
  `user.account_uuid`, `user.account_id`, `organization.id`) only as a keyed HMAC-SHA-256, the key
  held outside the spool and the ids dropped when there is none. This settles the account-id
  question from [ynr #87](https://github.com/eyelock/ynr/pull/87).
- 2026-11-03: rule 10 says what a run label may be (a user-chosen id, with key and value patterns, at
  most 16 per run, refused at the source, rule 8's cardinality limit applying), for any vendor.
- 2026-11-07: any-vendor telemetry through ynh. The ynh row names `ynh run`'s own `ynh.session`
  record for every launch and vendor, the vendor's telemetry only enriching it; rule 3 notes that a
  vendor ignoring `TRACEPARENT` is joined by `ynh.session.id` and the relay's stamp; rule 10 says
  `ynh.session.id` is an id, not content, and that a per-launch relay holds no HMAC key. This
  supersedes ynw-8kl decision A1 as [ynr #95](https://github.com/eyelock/ynr/pull/95) recorded it
  (ynw-17g.27, from the design in ynw-17g.20).
- 2026-11-09: `ynh.session.id` is the one named exception to rule 8: allowed on vendor metrics, one
  value per launch, dropped or rolled up by ynr before rollups (ynw-j4a7, option B; ynw-8w20).
- 2026-11-23: rule 10 names `ynr conformance`'s scrub check as its check that the relay strips
  (ynr #155).
- 2026-11-23: ynr drops identifying attributes from a data point as it rolls up (ynr #162):
  `session.id`, `ynh.session.id`, `user.id`, `user.account_uuid`, `user.account_id`,
  `organization.id`, `gen_ai.conversation.id`, `event.timestamp`, `event.sequence`, and any name
  ending `.id`, `_id` or `.uuid`, so none is a rollup dimension kept 13 months outside erasure.
  Each session's cumulative total still counts in the day: series are kept apart by their full
  attributes and the names are dropped only from the rollup's row. In the month it counts only as
  far as the series can be told apart without an id: each daily row carries `series_start` (the
  day the series started), the month keeps each series' last day and sums them, and two series
  that share every kept attribute and start on the same day are counted as one, so the month can
  undercount then. The names come from reading the pinned
  Claude Code list (`internal/relay/claude-code-attributes.txt`, 2.1.326), which does not say
  which signal carries a name; the list was not re-probed against a live Claude Code for this
  change, so the item "check the attribute list against Claude Code's actual metrics" in
  ynr #162 stays open. Rollups already written keep what they held until re-rolled.
- 2026-12-12: the rollup keeps an allowlist of data-point attributes, replacing the 2026-11-23
  denylist (ynr #162, decided by the human). Only the named dimensions in `rollupAllowed`
  (`internal/query/rollup_full.go`) are kept; anything else, an id or a new attribute not yet read,
  is dropped from the daily and monthly rollup. Rollups already written keep their old ids until
  re-rolled and are not rewritten. Checking the allowlist against Claude Code's actual metrics at
  the pinned version is still open (ynw-p8t4i).
- 2026-12-12: the allowlist checked against Claude Code (ynw-p8t4i, ynr #162; the human approved one
  run of `scripts/probe-claude-code-otel.sh`, and it ran once). The only Claude Code installed was
  2.1.346, not the pin 2.1.326, and no 2.1.326 binary was available, so this is a check at 2.1.346.
  All 16 names in `rollupAllowed` were exported: `model`, `gen_ai.response.model`,
  `gen_ai.request.model`, `gen_ai.system`, `gen_ai.provider.name`, `gen_ai.operation.name`, `type`,
  `query_source`, `speed`, `effort`, `decision`, `source`, `tool_name`, `success`, `terminal.type`
  and `permission_mode`; none was missing, so the list and its test are unchanged. The probe
  collects names from metrics, logs and traces together and does not say which signal carried
  each, so it shows each name exists, not that each is a metric data-point attribute; a name that is
  not on a metric is simply never kept. Cardinality, read as a kind of work with few values: low for
  `model`, `gen_ai.response.model`, `gen_ai.request.model` (a handful of models), `gen_ai.system`
  and `gen_ai.provider.name` (one provider), `gen_ai.operation.name`, `type`, `speed`, `effort`,
  `decision`, `source`, `success`, `terminal.type` and `permission_mode` (fixed small sets), and
  `query_source` (a fixed set of kinds of query); `tool_name` is bounded but grows with the tools
  installed (MCP tool names), so it is the one to watch, and it stays because it is a kind of work
  and not an id. 23 names the probe saw are not on the attribute list (`gen_ai.usage.*` token
  counts, `canonical_model`, `server.address`, `server.port`, `prompt_text`, `user_prompt`,
  `response`, `full_command` and others); none is added to the allowlist, so each is dropped from
  rollups, and adding them to the relay list (`claude-code-attributes.txt`) is a separate step
  that comes with moving the pin.
- 2026-12-14: the pin moved from Claude Code 2.1.326 to 2.1.347 (ynw-isro1, ynr #198, ynr #200). No
  probe was run for this move: the 23 names added to `claude-code-attributes.txt` are the ones the
  2026-12-12 probe (human-approved, run once, at 2.1.346) saw outside the list, and the 55 names added
  after review are the ones a standing relay received from Claude Code 2.1.347 between 2026-12-13 and
  2026-12-14 (names read from `ynr doctor`'s record of them). Each of those 55 was read by the shape of
  its values in the real spool (type, length, how many distinct values; enum and count values only),
  and none carries content. The list header says so. The relay now strips the content names itself
  (`user_prompt`, `prompt_text`, `prompt`, `response`, `llm_request.context`, `full_command`,
  `bash_argv0`, `gen_ai.tool.definitions`), so they are on the list and stripped. The probe is not yet
  re-run at 2.1.347; it needs a human's approval, and the item stays open in ynr #162.
- 2026-12-22: rule 10 holds OpenCode to an allow-list: the relay keeps the model call's span only and
  drops its logs and metrics
  ([ynr #214](https://github.com/eyelock/ynr/issues/214)).
- 2026-12-23: rule 10 holds Claude Code's records to the verified attribute names and drops their
  raw error strings, so tool details can be on behind the relay
  ([ynr #237](https://github.com/eyelock/ynr/issues/237)).
- 2026-12-24: rule 10 keeps a shell call's program name (`bash_argv0`), only when it is on ynr's
  own list ([ynr #239](https://github.com/eyelock/ynr/issues/239)). This replaces the 2026-12-14
  entry's stripping of `bash_argv0`.
- 2026-12-24: rule 10's relay drops every class ynh's telemetry spec 5.1.1 names, for every vendor:
  prompt, task, tool input and output, error text and file path attributes, span status messages and
  log bodies that are not the event name.
- 2026-12-24: rules 2 and 4 name the session resource variable, `YNR_RESOURCE_ATTRIBUTES`, its
  format and merge, and what each vendor passes on
  ([ynr #225](https://github.com/eyelock/ynr/issues/225), from the design in
  [ynr #217](https://github.com/eyelock/ynr/issues/217)). No tool sets or reads it yet:
  [ynh #1361](https://github.com/eyelock/ynh/issues/1361) and
  [ynm #253](https://github.com/eyelock/ynm/issues/253) build that, and `ynr conformance` does not
  check it.
- 2026-12-29: `ynr conformance` checks that a tool merges the session resource variable
  ([ynr #259](https://github.com/eyelock/ynr/issues/259), [ADR-008](008-conformance-in-ci.md#addenda)).
  This replaces the 2026-12-24 entry's note that it does not.
- 2026-12-29: ynh's [telemetry spec](https://github.com/eyelock/ynh/blob/develop/docs/spec/telemetry.md) is the normative text for the shared contract, and ynr
  folds label values past the cap of 100 per key into `(other)`
  ([ynr #208](https://github.com/eyelock/ynr/issues/208)).
- 2026-12-29: rule 10's relay derives one value from `full_command` before it strips it: the program
  a shell call names, as `ynr.shell.program`, from the same list, which gains `ynh`, `ynm`, `ynf`,
  `ynr`, `termq` and `bd` ([ynr #242](https://github.com/eyelock/ynr/issues/242)). Until then
  nothing was derived from the stripped tool details.
