# ynr

ynr is the observation plane for ynh, ynm and ynf: a telemetry spool, collector, store and
dashboard on OpenTelemetry. This file is for people and agents changing ynr. To use ynr,
see `README.md` and `docs/`.

## Working here

- Follow `CONTRIBUTING.md`: gitflow, pull requests into `develop`, and read the ADR for
  the behaviour you change.
- `make check` must pass before a push. `make help` lists the other targets.
- The `ynr-dev` skill (`.agents/skills/ynr-dev/`) says where the code lives.

## Agent content

Everything this repository ships for agents is under `.agents/`:

| Path | What it is |
|---|---|
| `.agents/skills/ynr-guide/` | the one skill for people **using** ynr. The `ynr-guide` plugin (the manifests at the repository root) is this skill alone |
| `.agents/skills/ynr-dev/` | for people **developing** ynr. The `ynr-dev` plugin is the whole `.agents/` folder |
| `.agents/harness/plugin.json` | the `ynr-dev` harness: sensors, profiles, focuses and included skills |

The `code-scanning-fix` focus is called by factories. Do not rename it.
