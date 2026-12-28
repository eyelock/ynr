---
name: ynr-dev
description: Contributor workflow for the ynr codebase. Says how to build, test, lint, find the code and ship a change. Use when changing anything in the ynr repository.
---

# Develop ynr

Read `CONTRIBUTING.md` first. It has what you need installed, the checks, the code
style and the pull request rules. `make help` lists the targets, and the `Makefile`
explains each one.

| Where | What |
|---|---|
| `cmd/ynr/` | the binary |
| `cmd/ynr-stub-vendor/` | the stand-in vendor CLI that `ynr conformance` uses |
| `internal/` | the code; `internal/cli/` holds the commands and the usage text |
| `spoolexporter/` | the Go spool exporter, a module of its own; `spoolexporter/js/` is the npm one |
| `docs/` | the published docs; design decisions are in `docs/adr/` |
| `telemetry/registry/` | the OpenTelemetry names ynr writes |
| `infra/` | the repository settings and the AWS store, in Terraform |

Run `make check` before you push. Use the Make targets, not raw `go` or
`golangci-lint`: they cover every module and both builds.
