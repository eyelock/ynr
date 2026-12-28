# 1. Build ynr and look around

Build the full binary, keep everything the tutorial makes in one folder, and ask ynr three
questions that work before anything is running.

## Build ynr

Use terminal C. Clone the repository and build the full build, which includes DuckDB:

```bash
git clone https://github.com/eyelock/ynr
cd ynr
make full
```

The binary is `bin/ynr-full`. The tutorial folder will hold a copy of it named `ynr`, so that
`ynr` is found on your `PATH` the way every YN tool finds the others:

```bash
mkdir -p ~/ynr-tutorial/bin
cp bin/ynr-full ~/ynr-tutorial/bin/ynr
```

## Keep everything in one folder

ynr keeps its spool under `$XDG_STATE_HOME` and its store under `$XDG_DATA_HOME`. Point both into
the tutorial folder, and put its `bin` on the `PATH`. Put the lines in a file so each terminal can
load them:

```bash
cat > ~/ynr-tutorial/env.sh <<'EOF'
export XDG_STATE_HOME="$HOME/ynr-tutorial/state"
export XDG_DATA_HOME="$HOME/ynr-tutorial/data"
export PATH="$HOME/ynr-tutorial/bin:$PATH"
EOF
. ~/ynr-tutorial/env.sh
```

Do `. ~/ynr-tutorial/env.sh` in every terminal you open for this track.

## Ask three questions

```bash
ynr version
```

Expected:

```text
v0.2.0-14-g47b1a89 (full)
```

The last word is the build. A clone built from a tag prints just the tag, such as `v0.2.2`.

```bash
ynr info
```

Expected:

```text
version       v0.2.0-14-g47b1a89 (full)
capabilities  0.2.0
spool         /Users/you/ynr-tutorial/state/ynr/spool
serving       no
relay         no
```

`spool` is where tools write. It is under your tutorial folder because of `XDG_STATE_HOME`.
`serving` says whether a `ynr serve` holds that spool. Nothing does yet. `relay` says whether a
standing `ynr relay` on a fixed port, such as a Wheelhouse's, writes into it. The relay you start
in lesson 3 picks a fresh port each time, so it never shows here.

```bash
ynr doctor
```

Expected:

```text
ynr v0.2.0-14-g47b1a89 (full)
ok    otlp      no OTEL_EXPORTER_OTLP_*ENDPOINT set, so tools write to ynr's spool
ok    path      ynr on PATH is this one: /Users/you/ynr-tutorial/bin/ynr
warn  spool     /Users/you/ynr-tutorial/state/ynr/spool/local does not exist yet, so tools write nothing; run `ynr init`, or without ynr `mkdir -p -m 700 "/Users/you/ynr-tutorial/state/ynr/spool/local"`
ok    serve     no ynr serve, and none ran in the last 7 days; tools record without one
ok    relay     no standing ynr relay writes into /Users/you/ynr-tutorial/state/ynr/spool/local
ok    backlog   no spool to read
ok    store     file:///Users/you/ynr-tutorial/data/ynr/store (0 rollup files)
ok    queries   no hot tier answering: ynr query reads the store and the spool itself, and needs the full build
```

`doctor` only reads; it starts and changes nothing. It exits 1 while any line says `warn` or
`fail`. The one warning is what you expect before the spool exists. In the next lesson `ynr serve`
creates it.

Next: [2. Start ynr serve](02-start-ynr-serve.md).
