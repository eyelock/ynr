# CLI

```
ynr <command> [flags]
```

This page is written from the full build's usage text. A command or flag marked **full** exists
only in the full build; the slim build refuses it with a message that says so. A flag is written as
`--name`; the single-dash form `-name` is also accepted.

## Exit codes

| Code | Meaning |
|---|---|
| 0 | Success. |
| 1 | `ynr doctor` found a `warn` or `fail`; or `ynr conformance` failed a check. |
| 2 | Usage: a bad flag or argument, an unknown command or query, a bad `--since`. |
| 20 | An adapter failed: the spool, the collector, the store or the upstream. |
| 30 | A setting is invalid, or the command needs the full build. |

## Commands

| Command | Build | Does |
|---|---|---|
| `ynr version` | both | Prints the version and the build: `v0.2.2 (full)`. |
| `ynr info` | both | Prints the version, the build, the capabilities version, the spool root, and whether a `ynr serve` holds the spool. |
| `ynr init` | both | Creates the spool's folders, and exits. |
| `ynr doctor` | both | Checks this machine's setup. Only reads. |
| `ynr serve` | both; some flags full | Reads the spool, stamps, ships to a store. |
| `ynr central` | full | Reads a shared store; hot tier, compaction, queries, dashboard behind sign-in. |
| `ynr relay` | both | Receives OTLP/HTTP from a vendor CLI into a spool folder. |
| `ynr telemetry registry` | both | Prints the names ynr itself writes. |
| `ynr conformance` | both | Runs a tool's conformance scenarios. |
| `ynr tail` | both | Follows what tools write to the spool. |
| `ynr query` | full | Asks a named query. With no name, lists them. |

### ynr info

```
ynr info [--spool <root>] [--format text|json]
```

| Flag | Default | Meaning |
|---|---|---|
| `--spool` | `$XDG_STATE_HOME/ynr/spool`, or `~/.local/state/ynr/spool` | The spool root. `YNR_SPOOL_ROOT` sets the default. |
| `--format` | `text` | `text` or `json`. |

With `--format json` the output has `version`, `build`, `capabilities`, `spool`, `serving`, which
is `null` or an object with `pid` and `since`, and `relay`, the standing relay writing into the
spool's `local/` folder: `null` or an object with `pid`, `since`, `endpoint` and `capabilities`, the
running relay's own.

`capabilities` `0.2.0` or later means `ynr relay` holds Claude Code's records to the verified
attribute names and drops their raw error strings ([ynr relay](#ynr-relay)), so Claude Code's tool
details may be on behind it. A relay ynr starts for a run or a launch has the top-level
`capabilities`. A standing relay may have been started by an older ynr, so read `relay.capabilities`
for one: a relay older than 0.2.0 reports none.

### ynr init

```
ynr init [--spool <root>]
```

Creates the folders `ynr serve` creates, so that tools record with no `ynr serve`, and exits. It is
safe to run again. `--spool` is as for `info`.

### ynr doctor

```
ynr doctor [--spool <root>] [--store <url>] [--format text|json]
```

| Flag | Default | Meaning |
|---|---|---|
| `--spool` | the spool root, as for `info` | The spool to check. `YNR_SPOOL_ROOT`. |
| `--store` | `file://$XDG_DATA_HOME/ynr/store`, or `file://~/.local/share/ynr/store` | The store `ynr serve` ships to. `YNR_STORE`. |
| `--format` | `text` | `text` or `json`: `version`, `build` and `checks`, each with `name`, `status` and `detail`. |

Checks, in order: `otlp`, `path`, `spool`, `serve`, `relay`, `vendor`, `backlog`, `store`, `queries`, then one
`limit` for each service with files or removals in the spool. Each is `ok`, `warn` or `fail`. Exit 1 if any is not `ok`.

### ynr serve

```
ynr serve [--spool <root>] [--store <url>] [--upstream <otlp-http-endpoint>] [--upstream-header name=value]
          [--collector-id <id>] [--collector-instance <id>] [--poll 1s]
          [--max-line <bytes>] [--spool-cap <bytes>] [--hot-window 168h] [--retain 168h]
          [--retain-bytes <bytes>] [--erase <file>] [--ui 127.0.0.1:4319]
          [--registry-tools ynh,ynf,ynm] [--debug]
ynr serve --once [the flags above, but not --ui]
```

Runs in the foreground until Ctrl-C or `SIGTERM`. With [`--once`](#ynr-serve---once) it exits on its own.

| Flag | Default | Meaning |
|---|---|---|
| `--spool` | the spool root | The spool root. `YNR_SPOOL_ROOT`. |
| `--store` | the laptop folder store | The object store to ship batches to, such as `file:///path` or `s3://bucket?region=...`. An empty value ships only to the upstream. `YNR_STORE`. |
| `--upstream` | none | An OTLP/HTTP endpoint to also forward to, such as `http://localhost:4318`. With a store, the upstream is a best-effort copy; without one, it commits the spool. `YNR_UPSTREAM`. |
| `--upstream-header` | none | A header to send on every upstream export, `name=value`, such as `x-honeycomb-team=KEY`. Repeatable. Added to `OTEL_EXPORTER_OTLP_HEADERS`, and wins over it for the same name. |
| `--collector-id` | `local-<host>` | This collector's identity: a runner pool or a host. Matches `^[a-z0-9][a-z0-9._-]{0,62}$`. A hostname too long for that is shortened and ends in a hash of the whole name. `YNR_COLLECTOR_ID`. |
| `--collector-instance` | none | The job within the pool, recorded as data. `YNR_COLLECTOR_INSTANCE`. |
| `--poll` | `1s` | How often to read the spool. |
| `--max-line` | `4194304` | The longest line accepted, in bytes. Longer lines are skipped and counted. |
| `--spool-cap` | `1073741824` | The most the spool may hold, in bytes. Over it, the oldest closed and [abandoned](spool.md#what-ynr-serve-does-to-it) files are evicted and counted. |
| `--hot-window` | `168h` | **full.** How far back the hot tier holds records, for queries. A span is held until it ended that long ago. |
| `--retain` | `168h` | How long a folder store keeps records. A day not yet rolled up is kept longer ([Retention](store.md#retention)). Rollups are kept 13 months. Records are deleted this way only when `--store` is a folder; a bucket's lifecycle rules do that on S3. On any store it also sets how far back an `--erase` sweep reaches, or `--hot-window` does if longer, so on S3 keep one of them at least as long as the bucket's lifecycle expiry. |
| `--retain-bytes` | `1073741824` | The most a folder store's records may take, in bytes; the oldest go first. `0` is no cap. Applies only to a folder store. |
| `--erase` | none | A file of handles to erase, one on each line. `YNR_ERASE`. |
| `--ui` | off | **full.** Serves the local dashboard on this address, which must be loopback (`127.0.0.1`, `::1` or `localhost`). `YNR_UI`. |
| `--registry-tools` | none | Tools whose telemetry registries to learn at startup, comma separated, each run by bare name on `PATH` as `<tool> telemetry registry --format json`. A tool that is missing or fails is logged and skipped. `YNR_REGISTRY_TOOLS`. |
| `--debug` | off | Also prints a summary of what is shipped, and the embedded Collector's info-level log lines (`ynr: collector info: ...`), which are otherwise left out: only its warnings and errors show. |
| `--once` | off | Does one pass and exits: see [`ynr serve --once`](#ynr-serve---once). |

With `--upstream`, serve also reads these standard variables for the upstream exporter: `OTEL_EXPORTER_OTLP_HEADERS`
(comma-separated `name=value`, values percent-encoded), `OTEL_EXPORTER_OTLP_COMPRESSION` (`gzip`, the default, or `none`),
`OTEL_EXPORTER_OTLP_CERTIFICATE` (a PEM CA file for the upstream's certificate), and `OTEL_EXPORTER_OTLP_CLIENT_CERTIFICATE`
and `OTEL_EXPORTER_OTLP_CLIENT_KEY` (PEM files for mutual TLS). The signal-specific variants (`..._TRACES_HEADERS` and the
like) are not read. A malformed value stops serve with exit code 30.

At least one of `--store` and `--upstream` is needed. In the full build `ynr serve` also keeps the
hot tier, compacts, and answers `ynr query` on a
Unix socket: `serve.sock` in the spool's `.ynr` folder, or under the temporary directory when that
path is too long for a socket. `ynr query` and `ynr doctor` derive the same path from the spool root.

#### ynr serve --once

For a machine that runs no `ynr serve`. It takes the spool's lock, so it is refused while a `ynr serve`
holds the spool, and then:

1. Ships every complete line in the spool, whatever its age, and deletes the closed and [abandoned](spool.md#what-ynr-serve-does-to-it)
   files it shipped.
2. Applies `--spool-cap`, even when shipping failed.
3. With a store: compacts it once (**full**), back to its oldest batch or the oldest day still to be
   rolled up, then applies `--retain` and `--retain-bytes` once to a folder store. If compaction fails,
   nothing is deleted from the store.

With a store and `--upstream`, the pass also sends each line to the upstream and waits for the answer
before the next, so a large backlog arrives whole, and a slow upstream makes the run slower. The first
line the upstream cannot take, after a few seconds of retries (or 30 seconds with no answer), is the
last one tried: the rest of the pass goes to the store only, stderr warns how many lines were not sent
upstream, and they are not sent again. A line the upstream refuses outright (most 4xx answers) is
counted in that warning and the pass carries on. The exit code does not cover the upstream copy.

It runs no hot tier, dashboard or Unix socket, and `--ui` is refused. It prints this line on stderr:

```
ynr: once: read 12 lines, deleted 3 shipped files, evicted 0 unshipped files (0 bytes)
```

It exits 0 when everything was shipped (to the store, or to the upstream if there is no store), and 20 when something was not (the spool keeps it, up to the cap), when
it was interrupted, when another `ynr serve` holds the spool, or when compaction or retention failed.
An hour is compacted only once it has been closed for 10 minutes, so what one run ships is compacted by a
later one. A run can take minutes when there is a large backlog.

### ynr central

```
ynr central --store <url> [--hot-window 6h] [--socket <path>] [--state <folder>] [--poll 5s]
            [--compact-lookback 24h] [--compact-every 5m] [--erase <file>] [--erase-reach 720h]
            [--ui <addr> --oidc-issuer <url> --oidc-client-id <id> --oidc-redirect-url <url>
             --allow-emails <list> | --allow-domain <domain> | --allow-group <group>
             [--group-claim groups] [--session-ttl 8h]]
            [--retain 168h] [--retain-bytes <bytes>]
```

**Full build only.**

| Flag | Default | Meaning |
|---|---|---|
| `--store` | none | The shared object store to read. Required. `YNR_STORE`. |
| `--hot-window` | `6h` | How far back the hot tier holds records. A span is held until it ended that long ago. |
| `--state` | `$XDG_STATE_HOME/ynr/central`, or `~/.local/state/ynr/central` | The folder for the hot tier's database, which only this user can open. A cache: deleting it loses nothing. `YNR_CENTRAL_STATE`. |
| `--socket` | `central.sock` in `--state` | The Unix socket to answer queries on. When that path is too long for a socket, the default is a name derived from the absolute `--state` under the temporary directory. `YNR_CENTRAL_SOCKET`. |
| `--poll` | `5s` | How often to poll the store for new batches. |
| `--compact-lookback` | `24h` | How far back hours are compacted. A folder store is compacted further back where a day is still to be rolled up. |
| `--compact-every` | `5m` | How often compaction runs. |
| `--erase` | none | A file of handles to erase. `YNR_ERASE`. |
| `--erase-reach` | `720h` | How far back the sweep reaches when the `--erase` list is new or changed, past `--compact-lookback`. Match the bucket's lifecycle expiry (30 days by default). With a folder store the sweep reaches at least `--retain` too, the longer of the two. `ynr serve` sweeps its `--retain` (7 days by default), or `--hot-window` if longer. |
| `--ui` | off | Serves the dashboard behind sign-in on this address, such as `0.0.0.0:4320`. Refused unless sign-in is configured. `YNR_UI`. |
| `--oidc-issuer` | none | The OpenID Connect issuer URL. `YNR_OIDC_ISSUER`. |
| `--oidc-client-id` | none | The client id registered with the issuer. `YNR_OIDC_CLIENT_ID`. |
| `--oidc-redirect-url` | none | The dashboard's public sign-in return URL, ending `/auth/callback`; its host is the only `Host` answered. `YNR_OIDC_REDIRECT_URL`. |
| `--allow-emails` | none | Comma-separated emails that may sign in. `YNR_ALLOW_EMAILS`. |
| `--allow-domain` | none | An email domain whose users may sign in. `YNR_ALLOW_DOMAIN`. |
| `--allow-group` | none | A group whose members may sign in. `YNR_ALLOW_GROUP`. |
| `--group-claim` | `groups` | The ID-token claim that lists a user's groups. `YNR_GROUP_CLAIM`. |
| `--session-ttl` | `8h` | How long a sign-in lasts. |
| `--retain` | `168h` | How long a folder store keeps records. Applies only when `--store` is a folder; a bucket's lifecycle rules do this on S3. |
| `--retain-bytes` | `0` | The most a folder store's records may take. `0` is no cap. |

The client secret and the session secret are read from the environment only: `YNR_OIDC_CLIENT_SECRET`
and `YNR_SESSION_SECRET`. See [Sign-in (OIDC)](sign-in.md).

### ynr relay

```
ynr relay --spool <writer folder> [--listen 127.0.0.1:0] [--format text|json]
          [--max-request <bytes>] [--max-memory <bytes>] [--rate <per second>]
          [--resource-attr <key=value>]... [--registry-tools ynh] [--key-file <path>] [--exit-on-stdin-eof]
```

Prints its OTLP/HTTP endpoint as its first line of output, then runs until stopped (Ctrl-C,
`SIGTERM`, or with `--exit-on-stdin-eof` its standard input closing), flushing what it received. On
exit it prints a line on stderr counting what it accepted, refused and stripped. A hang-up (`SIGHUP`) ends
it at once, without a flush or that line, unless it was started under `nohup`.

| Flag | Default | Meaning |
|---|---|---|
| `--spool` | none | The writer folder to write into, such as a run's folder. Required. `YNR_SPOOL`. |
| `--listen` | `127.0.0.1:0` | A loopback address; port `0` picks a free port. Any other address is refused. |
| `--format` | `text` | The first line of output: the endpoint as text, or `{"endpoint":...,"pid":...}` as `json`. |
| `--max-request` | `4194304` | The largest request accepted, in bytes after decompression. |
| `--max-memory` | `67108864` | The most bytes of requests held at once. |
| `--rate` | `100` | Requests accepted a second, sustained (burst 200). |
| `--resource-attr` | none | `key=value`, repeatable. Sets the attribute on the resource of every span, metric and log record the relay writes, replacing a value the vendor sent for the same key. The key must be an attribute a `--registry-tools` registry declares, such as `ynh.session.id`; any other key, a key on the strip list, an empty value, a value the strip rules would drop (an email address, or the home folder or a path under it), an unreadable registry, or a registry that lists an attribute outside its own tool's prefix is refused at start-up, and so is any `--resource-attr` on a standing relay (a fixed `--listen` port), which serves many launches and cannot know which one a record belongs to (ADR-004). |
| `--registry-tools` | `ynh` | The tools whose registries say which `--resource-attr` keys are allowed, each run by bare name on `PATH` as `<tool> telemetry registry --format json`. Read only when `--resource-attr` is given. `YNR_REGISTRY_TOOLS`. |
| `--key-file` | none | The file holding the key that hashes account ids (below): 32 bytes, raw or as 64 hex characters, mode `0600`. A file that group or others can read, that lies under the spool folder or root, that is not a regular file, or that is the wrong size is refused at start-up. `YNR_RELAY_KEY_FILE`. The key's value is never taken from the environment. |
| `--exit-on-stdin-eof` | off | Also stops when standard input closes, so the relay ends with the process that started it. |

It accepts OTLP/HTTP, protobuf or JSON, optionally gzipped, on `/v1/traces`, `/v1/metrics` and
`/v1/logs`.

**OpenCode** has its own paths, `/opencode/v1/traces`, `/opencode/v1/logs` and
`/opencode/v1/metrics` (its `OTEL_EXPORTER_OTLP_ENDPOINT` is the relay's endpoint with `/opencode`
on the end), and is held to an allow-list, not the strip list below, because nearly all it sends
holds paths under the home folder and one log record holds the command line, prompt included. The
same list applies on the ordinary `/v1` paths to records whose `service.name` is `opencode`. Only
the model call, the span `SessionStep.attempt`, is kept, one for each attempt: a call that is retried
also leaves the failed attempt's span, with no usage. On it are kept:

- the trace and span ids, kind, start and end, and status code;
- the attributes `session.id`, `gen_ai.provider.name`, `gen_ai.request.model`, `gen_ai.agent.name`,
  `gen_ai.response.finish_reasons`, `gen_ai.usage.input_tokens`, `gen_ai.usage.output_tokens`,
  `gen_ai.usage.cache_read.input_tokens`, `gen_ai.usage.cache_creation.input_tokens`,
  `opencode.usage.cost_usd` and `opencode.llm.first_output_ms`;
- on the resource, `service.name`, `service.version` and every `ynh.*` attribute.

The parent span id is cleared, since the parent is not kept, and events, links, trace state, status
message and scope go. The strip rules below then apply to what is left. OpenCode's logs and metrics
are answered `200` and dropped. The relay counts what it kept out and prints the count when it stops.
Verified on OpenCode 2.5.1.

With a fixed `--listen` port it is a standing relay, such as a Wheelhouse's (ADR-004): it records
its pid, start time, endpoint and capabilities in `.ynr-relay.lock` in its folder, which `ynr info`
and `ynr doctor` read for the spool's `local/` folder, and it refuses to start while another standing relay
holds that folder. When the port is taken it says so, naming the relay that holds it if that relay
writes into the same folder. A relay on port `0`, such as a run's, records nothing.

Claude Code's records (instrumentation scope `com.anthropic.claude_code`) are also held to an
allow-list, since `OTEL_LOG_TOOL_DETAILS=1` may be on: on a span, a span event or link, a data
point, an exemplar or a log record, an attribute is kept only when its name is on the list verified
for the pinned Claude Code version (`internal/relay/claude-code-attributes.txt`, version in
`internal/relay/vendor.go`) and its value is a scalar or a list of scalars. `error`, which holds raw
error strings, is dropped although it is on the list, and so is a span's status message;
`error_type`, `error_class` and `error_code` are kept. Resource and scope attributes are not held to
the list, and the strip rules below apply to them as to any vendor's.

The relay counts the names it dropped for not being on that list, except a copy of the record's
resource: Claude Code copies resource attributes, run labels (`ynh.label.<key>`) among them, onto
every record, so a name its resource holds with the same value is dropped from the record and not
counted. A standing
relay writes the names and counts, never values, to `.ynr-relay-attrs.json` in its folder, which
`ynr doctor` shows as the `vendor` check, and every relay prints them when it stops. See
[Re-verify the Claude Code attribute list](../how-to/re-verify-the-claude-code-attribute-list.md).

The default limits fit many seats at once. A Claude Code process sends well under one request a
second, and a test sends 160 requests from 40 senders, one connection each, at one instant through one relay
without a refusal. The operating system's listen queue bounds how many new connections can arrive in
the same instant (128 on macOS, `kern.ipc.somaxconn`); the relay accepts as fast as Go does, and a
burst above the queue is reset by the kernel before the relay sees it, so an exporter should keep
its connection open and retry a refused connect, as OTLP exporters do. Against `--max-memory`, an uncompressed request of known length counts its own length;
a gzipped or chunked one counts the full `--max-request`, so 16 of those at most are read at
once at the defaults, and more are refused with `503` and `Retry-After`.

Before writing a request to the spool, it strips the attributes that name a person, the machine,
the user or a path on it (ADR-006, rule 10), wherever they appear in traces, metrics and logs: on the resource,
the scope, a span, a span event or link, a data point or exemplar, or a log record. It drops:

- `user.email`, `user.full_name`, `cwd`, `host.name`, `host.id`, `host.ip`, `host.mac`, `process.owner`, `process.command`,
  `process.command_line`, `process.command_args`, `process.executable.path`, and the tool details Claude Code adds under
  `OTEL_LOG_TOOL_DETAILS=1`, `tool_input` and `tool_parameters`, dropped whole whatever their value (the seat name of a desk
  subagent survives on `agent.name`, `agent_type` and `subagent_type`);
- prompts and task text: `user_prompt`, `prompt_text`, `prompt`, `response`, `llm_request.context`, `gen_ai.prompt`,
  `gen_ai.completion`, `gen_ai.input.messages`, `gen_ai.output.messages`, `gen_ai.system_instructions`, `request_text`,
  `response_text`, `task`, `task_text`, `task_description`, `task.description`;
- tool inputs and outputs: `arguments`, `output`, `input`, `function_args`, `full_command`,
  `gen_ai.tool.definitions`, `gen_ai.tool.call.arguments`, `gen_ai.tool.call.result`;
- error message text: `error`, `error.message`, `error_message`, `exception.message`, `exception.stacktrace`
  (`error.type`, `error_type`, `error_class` and `error_code` are kept);
- file paths: `file_path`, `file.path`, `path`, `directory`, `code.filepath`, `code.file.path`,
  `code.stacktrace`, `process.working_directory`;
- any attribute whose whole value is an email address (a sentence or URL mentioning one is kept);
- any attribute whose value is the user's home folder or an absolute path under it;
- `bash_argv0`, the program a Claude Code shell call ran, unless its whole value is a word on the
  list compiled into ynr
  ([shellprog.go](../../internal/shellprog/shellprog.go)); `full_command` and the other content
  attributes (`prompt`, `response` and the like) are dropped whole;
- `ynr.shell.program`, which only the relay sets: a sender's is dropped whatever its value.

Before it drops `full_command` from a Claude Code `claude_code.tool` span, the relay reads which
program the command names and adds it to the span as `ynr.shell.program`, only when it is a word on
the same list ([what it reads](named-queries.md#the-program-of-a-shell-call)). It needs Claude
Code's tool details (`OTEL_LOG_TOOL_DETAILS=1`), without which there is no `full_command`.

A list holding such a value is dropped whole; inside a map value, just the offending keys go.
`user.name`, which ADR-002 uses for a person's host-qualified handle, is kept until ADR-006
settles it.

Account ids, `user.id`, `user.account_uuid`, `user.account_id` and `organization.id`, are never
kept raw (ADR-006 rule 10). With `--key-file` the relay replaces each, wherever it appears, by
`<key id>:<hex HMAC-SHA-256 of the id under the key>`: the same id and key always give the same
value, so an account groups together across records and relay restarts, and the value cannot be
read back. The key id is 8 hex characters derived one way from the key, so a reader can tell which
key made a value. The key is never written to the spool, a log, the exit line or `ynr info`. With
no key, as in a per-run relay, the relay drops the four attributes and counts them as stripped.
Losing or changing the key breaks the grouping across the change: an account before and after
counts as two, nothing older is exposed, and two Wheelhouses with different keys cannot be linked.

The other attributes are dropped, not hashed. The count is the `attributes stripped` figure in the exit line.

The relay also empties every span status message, and every log record body that is not the record's event name
(the event name, the `event.name` attribute, or `claude_code.` before that attribute). Neither is counted as
stripped. Span names are not scrubbed.

`--resource-attr` runs after that, so it has the last word on its keys. A relay belongs to one
launch, so stamping the launch's `ynh.session.id` joins a vendor's records to that launch even when
the vendor ignores `TRACEPARENT` and `OTEL_RESOURCE_ATTRIBUTES`, as interactive Claude Code does.
It reaches metrics too: `ynh.session.id` is the named exception to ADR-006 rule 8 (one value per
launch, dropped or rolled up by ynr before rollups; ADR-004). The stamp adds only the value it is
given, never content (ADR-006 rule 10), and is not counted as stripping.

### ynr telemetry registry

```
ynr telemetry registry [--format text|json]
```

Prints the names ynr itself writes: `ynr.provenance`, `ynr.provenance.warning`, `ynr.collector.id`,
`ynr.collector.instance`, `ynr.received_at`, `ynr.shell.program`, `ynr.registry` and `ynr.registry.name`; it declares no metrics. `--format json` prints the registry as JSON, in the shape every YN tool's
`telemetry registry --format json` prints: `tool`, `version`, `semantic_conventions`, `attributes`,
`spans`, `events` and `metrics`.

### ynr conformance

```
ynr conformance [--file .ynr/conformance.yaml] [--format text|json] [--timeout 60s]
                [--flush-limit 2s] [--keep]
```

| Flag | Default | Meaning |
|---|---|---|
| `--file` | `.ynr/conformance.yaml` | The tool's conformance file. |
| `--format` | `text` | `text` or `json`. |
| `--timeout` | `60s` | The longest one run of a scenario may take. |
| `--flush-limit` | `2s` | The tool's bound on its flush at exit (rule 12). |
| `--keep` | off | Keeps the temporary folders, for looking at what was written. |

Every run sets `OTEL_RESOURCE_ATTRIBUTES` and `YNR_RESOURCE_ATTRIBUTES`, and rule 2 fails if an
attribute of the second is missing from the tool's records, or wins a key both carry
([the check](../how-to/add-conformance-to-ci.md#the-session-resource-variable-check)).

Exit 1 if any check fails, 30 if the file cannot be read. The stub vendor and the tool under test
are found by bare name on `PATH`, and so is `ynm`, for rule 13: with it present, each scenario's runs get a
scratch `YNM_HOME` (other `YNM_*` variables are dropped), and the check fails if `ynm export` shows a record
added, changed or removed, or a canary in one. Without `ynm` that rule is skipped. Every run also starts an
in-process relay and sends the scrub fixture through it, and fails (exit 1), independent of the scenarios, if a
scrubbed key, account id, email address or home path sent as another key's value, unverified Claude Code
attribute or raw Claude Code error string reaches the relay's spool: see
[What the scrub check does](../how-to/add-conformance-to-ci.md#what-the-scrub-check-does). The file's format is in
[Add ynr conformance to a tool's CI](../how-to/add-conformance-to-ci.md).

### ynr tail

```
ynr tail [--spool <root>] [--service <name>] [--item <key>] [--from-start] [--format text|json]
```

| Flag | Default | Meaning |
|---|---|---|
| `--spool` | the spool root | The spool root. `YNR_SPOOL_ROOT`. |
| `--service` | all | Only this service's records, such as `ynh`. |
| `--item` | all | Only this work item's records, by its key. |
| `--from-start` | off | Begin with what the spool already holds, not only what comes next. |
| `--poll` | `500ms` | How often to look for new lines. |
| `--format` | `text` | `text`, or `json` for one object a line. |

Follows until Ctrl-C. It only watches: `ynr serve` still ships everything. Times are UTC.

### ynr query

```
ynr query [<name> [<argument>] [--store <url>] [--since 7d] [--until <time>] [--lane <id>] [--label key:value]...
           [--format text|json] [--socket <path>] [--spool <root>] [--erase <file>]]
```

**Full build.** With no name, lists the [named queries](named-queries.md). The argument may come
before or after the flags.

| Flag | Default | Meaning |
|---|---|---|
| `--since` | the query's own window | The start of the window: a duration back from now (`24h`, `7d`) or an RFC 3339 time. |
| `--until` | now | The end of the window, the same way. |
| `--lane` | all | Only this lane's records, where the query takes one. |
| `--label` | none | Only runs carrying this [run label](../adr/006-sibling-instrumentation-contract.md), written `key:value` (`wheelhouse:ynw`). Repeat it to require several: every one must match. A vendor's record takes its session's labels, joined by `ynh.session.id` ([named queries](named-queries.md)). A label that breaks rule 10's grammar is refused (exit 2). Refused too for `runs` and `cost` over a window longer than 7 days, which read rollups that keep no labels. Applies to `runs`, `recent`, `items`, `item`, `cost`, `sessions`, `session`, `session-attributes`, `span-attributes`, `seats`, `subagents` and `accounts`; `trace` ignores it. |
| `--format` | `text` | `text` or `json`, a [versioned contract](named-queries.md#json-answers). |
| `--spool` | the spool root | The spool root of the `ynr serve` to ask, and to [read when no server answers](named-queries.md#what-is-read). `YNR_SPOOL_ROOT`. |
| `--socket` | none | The Unix socket of the `ynr central` to ask. Without it, `ynr query` asks the `ynr central` whose state folder is `YNR_CENTRAL_STATE` (default `$XDG_STATE_HOME/ynr/central`), at the same default socket central derives, however long that folder's path. `YNR_CENTRAL_SOCKET`. |
| `--store` | the laptop folder store | Read only this store, instead of asking a server or reading the spool. `YNR_STORE`. |
| `--erase` | none | A file of handles to mask, for a direct read. `YNR_ERASE`. |

Where the answer comes from, in order: if `--store` is given, the store is read directly; otherwise
the server at `--socket` is asked, or else the `ynr serve` on `--spool` and then the `ynr central` on the default state folder; and if none answers,
the store and the [unshipped spool](named-queries.md#what-is-read) are read directly. `YNR_STORE` set in the environment
does not turn the spool off; only the `--store` flag does. A given `--socket` that nothing answers is an error (exit 20), not a
fallback. The slim build can only ask a running full `ynr serve`.

Exit 2 for an unknown query, a missing argument, an argument to a query that takes none, or a bad
window.
