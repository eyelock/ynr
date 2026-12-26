# ynr

**Your named reporting**: the observation plane for the ynh, ynm and ynf software factory, built on
OpenTelemetry. Tools write telemetry into a crash-safe file spool; `ynr serve` reads it, stamps
where each record came from, and ships it on. The design is in [the ADRs](docs/adr/README.md),
and the build order in [ADR-009](docs/adr/009-walking-skeleton.md).

**Documentation:** https://eyelock.github.io/ynr/ has a tutorial, how-to guides, a reference and
explanations. It is built from [`docs/`](docs) on `main`, so it shows the latest release.

**Status:** the walking skeleton's four slices are done. `ynr serve` reads the spool and ships
stamped batches to a store, by default a folder on this machine, and can also forward to an
OTLP/HTTP endpoint such as a local Jaeger. `ynr relay` receives a vendor CLI's OTLP, such as
Claude Code's, into a spool folder. The full build adds DuckDB: `ynr serve` keeps a hot tier,
compacts the store and writes rollups, `ynr query` asks it (or reads the store and the spool itself), and
`--ui` serves a local dashboard. `ynr central` does the same over a shared S3 store, with
compaction leases and a dashboard behind OpenID Connect sign-in. ynr learns the tools' telemetry
registries, and `ynr conformance` checks a tool against the instrumentation contract.

## Install

```bash
brew install eyelock/tap/ynr
```

This is the full build, with DuckDB. The slim build is a separate download on each release; see
[Install ynr](docs/how-to/install.md).

## Try it

```bash
make build
docker run --rm -d --name jaeger -p 16686:16686 -p 4318:4318 jaegertracing/jaeger:latest
./bin/ynr serve --upstream http://localhost:4318      # foreground; Ctrl-C to stop; also stores batches
./bin/ynr info                                        # in another terminal
```

`ynr serve` creates the spool at `$XDG_STATE_HOME/ynr/spool` (or `~/.local/state/ynr/spool`) on
first start, and `ynr init` creates it with no `ynr serve`. Anything a tool writes into its `local/` folder as OTLP JSON lines then appears in
Jaeger at http://localhost:16686.

Ask the store what happened, with the full build (DuckDB, so cgo):

```bash
make full
./bin/ynr-full query                                  # the named queries
./bin/ynr-full query runs                             # runs by outcome for each lane, last day
./bin/ynr-full query cost --since 7d --format json    # cost and tokens by seat and model
./bin/ynr-full query item github.com/eyelock/ynr#12   # one work item's history
./bin/ynr-full query trace <trace id>                 # one trace as a tree
```

## Use it with your AI assistant

The `ynr-guide` plugin teaches your assistant to set ynr up and troubleshoot it.

```bash
claude plugin marketplace add eyelock/ynr && claude plugin install ynr-guide@ynr
copilot plugin marketplace add eyelock/ynr && copilot plugin install ynr-guide@ynr
codex plugin marketplace add eyelock/ynr && codex plugin add ynr-guide@ynr
```

To add the skill to a ynh harness of your own:

```bash
ynh include add <harness> github.com/eyelock/ynr --path .agents --pick skills/ynr-guide
```

To work on ynr itself, see [AGENTS.md](AGENTS.md).

## The spool exporters

Other tools write the spool with one of two packages, each depending only on its language's
OpenTelemetry SDK and on nothing else in ynr. ynr's tests read what both write.

- **Go:** [`spoolexporter/`](spoolexporter), the module `github.com/eyelock/ynr/spoolexporter`,
  released with tags `spoolexporter/vX.Y.Z`. It can also send to an operator's
  `OTEL_EXPORTER_OTLP_*` endpoint over OTLP/HTTP, as OTLP/JSON or OTLP/protobuf as the
  `OTEL_EXPORTER_OTLP_PROTOCOL` setting chooses (`net/http` and a small `protowire` encoder; no gRPC).
- **npm:** [`spoolexporter/js/`](spoolexporter/js), the package `@eyelock/otel-spool-exporter`,
  published to GitHub Packages by the same tags. Installing it needs an `.npmrc` with
  `@eyelock:registry=https://npm.pkg.github.com` and a token that can read packages. It writes
  the spool only; it has no network exporter yet.

## Develop

```bash
make check    # formatting, vet, lint, and tests with the race detector, in both builds
make build    # bin/ynr, plus linux builds for images
make full     # bin/ynr-full, the full build with DuckDB
```

`go.work` builds ynr against the spool exporter in this repository; `go.mod` requires its last
release, which is what `go install github.com/eyelock/ynr/cmd/ynr@<version>` uses. After
releasing a new `spoolexporter/v*`, raise that requirement by hand
([how](docs/how-to/cut-a-release.md#the-spool-exporters)); Dependabot ignores it. `go.work.sum` is committed beside
`go.work`, like `go.sum`, so CI verifies the workspace's checksums; `make check` regenerates it, so
commit any change it shows rather than discarding it.

Work goes on feature branches into `develop` by pull request; `main` moves only by release
(gitflow, as in ynh, ynm and ynf). The repository's own settings are Terraform in
[`infra/`](infra/README.md).

## Contributing and license

See [CONTRIBUTING.md](CONTRIBUTING.md), the [Code of Conduct](CODE_OF_CONDUCT.md) and
[SECURITY.md](SECURITY.md). ynr is released under the [MIT License](LICENSE).
