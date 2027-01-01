# Add ynr conformance to a tool's CI

Make the instrumentation contract ([ADR-006](../adr/006-sibling-instrumentation-contract.md)) a
required check on a tool's main branch, with no model, no secret and no running ynr. The check is
strict in CI and never touches production ([ADR-008](../adr/008-conformance-in-ci.md)).

## What you need

- A tool that already writes telemetry through the spool exporter for its language, and has its own
  Weaver registry that `<tool> telemetry registry --format json` prints ([ADR-007](../adr/007-tool-owned-registries.md)).
- The tool built and on `PATH` in CI, under the name its scenarios use.
- A GitHub Actions runner on Linux. The same steps work anywhere `gh` and `tar` do.

## Write the conformance file

Create `.ynr/conformance.yaml` in the tool's repository:

```yaml
service: ynh
registry: telemetry/registry            # the tool's own Weaver registry, relative to the repository root
vendor: ynr-stub-vendor                 # the deterministic vendor CLI; no model, no secrets
vendor_aliases: [claude]                # optional: other names the stub answers to on PATH
units: [ynh.run]                        # optional: span names that are units of work
scenarios:
  - name: agent run, converged
    run: ynh agent run --harness testdata/harness --task @canary:prompt
    expect: { outcome: converged }
  - name: agent run, budget
    run: ynh agent run --harness testdata/harness --max-turns 1 --task @canary:prompt
    expect: { outcome: budget }
```

| Key | Meaning |
|---|---|
| `service` | The tool's `service.name`, and its prefix: records of `ynh` are named `ynh.*`. Required. |
| `registry` | The path to the tool's registry folder, relative to where `ynr conformance` runs. |
| `vendor` | The stub vendor's command name, found by bare name on `PATH`. |
| `vendor_aliases` | Further names the stub answers to, such as `claude`, for a tool that starts the vendor CLI by its own name. |
| `units` | The spans that are units of work, for the started-event and outcome rules. Without it, a unit of work is a direct child of the `TRACEPARENT` span, or a span a `<unit>.started` event names. |
| `scenarios` | At least one. Each has a `name`, a `run` command and `expect.outcome`, the outcome the unit-of-work span must end with. |

Each `run` command goes through `sh -c` from the repository root, so paths such as
`testdata/harness` work as written. `@canary:<kind>` becomes a unique random string on each run,
where `<kind>` is `prompt`, `ticket`, `file`, `memory` or `secret`; the check then fails if that
string appears in any record. Unknown keys and unknown canary kinds are errors.

## Put ynr and the stub vendor on PATH in CI

A tool finds `ynr` and the stub vendor only by their bare names on `PATH`, so the job downloads a
pinned release, checks it against the release's checksums, and adds the folder to `PATH`. This is the
job ynf runs:

```yaml
conformance:
  runs-on: ubuntu-latest
  env:
    YNR_VERSION: 0.2.2
  steps:
    - uses: actions/checkout@v7
    - name: ynr and its stub vendor, checked against the release's checksums
      env:
        GH_TOKEN: ${{ github.token }}
      run: |
        set -euo pipefail
        dl="$RUNNER_TEMP/ynr-download"
        bin="$RUNNER_TEMP/ynr-bin"
        mkdir -p "$dl" "$bin"
        ynr="ynr_${YNR_VERSION}_linux_amd64.tar.gz"
        stub="ynr-stub-vendor_${YNR_VERSION}_linux_amd64.tar.gz"
        gh release download "v${YNR_VERSION}" -R eyelock/ynr -D "$dl" -p "$ynr" -p "$stub" -p checksums.txt
        cd "$dl"
        grep -E " (${ynr}|${stub})\$" checksums.txt > wanted.txt
        [ "$(wc -l < wanted.txt)" -eq 2 ]
        sha256sum --check --strict wanted.txt
        tar -xzf "$ynr" -C "$bin" ynr
        tar -xzf "$stub" -C "$bin" ynr-stub-vendor
        echo "$bin" >> "$GITHUB_PATH"
    # ...build the tool and put it on PATH, then:
    - name: ynr conformance
      run: |
        ynr version
        ynr conformance --format json | tee "$RUNNER_TEMP/conformance.json"
```

ynr is a public repository, so `github.token` can download its releases; no other secret is needed.
Both archives are the slim build, which is all `ynr conformance` needs. Raise `YNR_VERSION` on
purpose when you want a newer check.

## Make it a required check

Add the job to the jobs your "all clear" job needs, and require that one check on `main`, as
[BRANCH_PROTECTION.md](https://github.com/eyelock/ynr/blob/develop/.github/BRANCH_PROTECTION.md)
describes for ynr itself. A failure blocks the merge.

## Run it locally

With `ynr`, `ynr-stub-vendor` and the tool on `PATH`, from the tool's repository root:

```bash
ynr conformance
```

It prints one line for each run of each scenario, then a line for each check with `PASS`, `FAIL` or
`SKIPPED`, and ends with `conformance: ok` or `conformance: FAILED`. It exits 0 when every check
that can run passes, 1 when any fails, and 30 when the file cannot be read. `--format json` prints
the whole report; `--keep` keeps the temporary spools for looking at what was written; `--timeout`
bounds one run of a scenario (60 seconds by default) and `--flush-limit` is the tool's bound on its
flush at exit (2 seconds by default).

## The session resource variable check

Every run of a scenario sets both resource variables. `OTEL_RESOURCE_ATTRIBUTES` holds
`conformance.marker`. `YNR_RESOURCE_ATTRIBUTES`, the
[session resource variable](../adr/006-sibling-instrumentation-contract.md#the-session-resource-variable),
holds `conformance.session` and a second, different value of `conformance.marker`. In the runs with
a spool only and with an operator endpoint, rule 2's `session resource variable` line fails if a
record of the tool's lacks `conformance.session`, or carries the second `conformance.marker`: the
standard variable must win. Neither attribute is the tool's to declare in its registry.

It needs no setting, so a tool is held to it from the first pin of a `ynr` release that has it
(v0.8.0). Raise a tool's pin only once the branch that CI checks merges the variable into the
tool's own records, or the check fails:

1. Release `ynr` with the check.
2. Raise the pin of each tool that already merges the variable.
3. For each other tool, merge the variable first, then raise the pin. A job that raises the pin by
   itself, as ynf's weekly bump does, fails its pull request until then.

[ADR-008](../adr/008-conformance-in-ci.md#addenda) records where ynm, ynh and ynf stood.

## What the scrub check does

Rule 10 has a second check beside the canary strings. Every run of `ynr conformance` starts the
relay in its own build, sends it a fixture of vendor records (a span, a metric and a log record)
carrying `cwd`, `host.name`, `user.email`, `tool_input`, `tool_parameters` and the four account ids
(`user.id`, `user.account_uuid`, `user.account_id`, `organization.id`), and the names that carry prompts,
task text, tool inputs and outputs, error text, file paths and process identity
([CLI reference](../reference/cli.md#ynr-relay)), with content in a log body and a span status message, and
reads the spool the relay wrote. Each record also carries a whole email address and a path under the
home folder as the values of keys the relay has no reason to drop by name: on their own, in a map and
in a list, and on Claude Code records under verified names. The fixture also has Claude Code records, carrying an attribute name that is not verified and
a raw error string, a command line in `full_command` and `tool_parameters`, and `bash_argv0` holding
an unlisted value, a path and an assignment, and one record with `bash_argv0` `git`. Its
`claude_code.tool` spans hold a secret in `full_command` as the program, after `cd`, as a path, as an
assignment's value and as an argument, one of them as `cd <secret> && make`; other records send a
`ynr.shell.program` of their own. It fails if any
of those keys is still there (`bash_argv0` excepted), if an account id's raw value is, if the
unverified attribute, the error string, any content or any part of the command line is, if the email
address or the home path is, if a sender's
`ynr.shell.program` is, if `git` did not arrive or `ynr.shell.program` `make` was not derived, and
also if the fixture never reached the spool. It needs no scenario and no setting, only a `HOME` that
is an absolute folder other than the root (without one the check fails as not run), and it runs once per
scenario in the report. It checks the relay that ships in the `ynr` you pinned, so bumping the pin brings the check, and
the relay it checks, together.

## What rule 13 checks

When `ynm` is on `PATH`, every run of a scenario gets its own empty `YNM_HOME`, and any other `YNM_*`
variable is dropped from the environment, so ynm never opens your own store. Before the first run
and after the last, `ynr conformance` runs `ynm export` from the folder it was invoked in, which
reads the scratch personal store and the repository's project store, if it has one. Rule 13 fails
if any record was added, changed or removed in between, or if any holds a planted canary. A
conformance run has no reason to write memory, so there is no exemption for a scenario that does.
The report names the records by id, type and level, never by content.

## What it skips

A check that cannot run says `SKIPPED` and does not fail the job:

- Weaver's checks (`weaver registry check` on the registry, then the live check of the records) run only
  when `weaver` is on `PATH`. Install a pinned release in the job, as ynr's own `ci.yml` does, so they run. The
  live check replays the tool's own records (those whose `service.name` is the tool's) to `weaver registry live-check`
  and fails the check on any violation, such as an attribute neither your registry nor the semantic conventions it
  depends on declare. The report's `names: Weaver live check` line says it ran.
- Rule 4 is skipped when no process the tool started wrote spans, and HTTP calls between tools are
  not checked.
- Rule 13, that telemetry never reaches ynm's memory, is skipped when `ynm` is not on `PATH`, or when
  `ynm export` fails in the scratch store.
- Rules 6 and 9 need judgement. The report prints span counts and names for review instead.
