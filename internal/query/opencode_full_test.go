//go:build full

package query

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/eyelock/ynr/internal/relay"
	"github.com/eyelock/ynr/internal/store"
)

// relayedOpenCodeRun replays the captured OpenCode run (the relay's fixture) through a relay and
// returns the trace lines it spooled, which is what a store is shipped.
func relayedOpenCodeRun(t *testing.T) (lines [][]byte) {
	t.Helper()
	dir := t.TempDir()
	r, err := relay.New(relay.Config{Dir: dir, Home: "/nowhere"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- r.Serve(ctx) }()

	f, err := os.Open("../relay/testdata/opencode-run.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		var e struct {
			Path string          `json:"path"`
			Body json.RawMessage `json:"body"`
		}
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			t.Fatal(err)
		}
		resp, err := http.Post(r.Endpoint()+"/opencode"+e.Path, "application/json", bytes.NewReader(e.Body))
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("POST %s: %s", e.Path, resp.Status)
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	err = filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(path)
		for _, l := range bytes.Split(b, []byte("\n")) {
			if bytes.Contains(l, []byte(`"resourceSpans"`)) {
				lines = append(lines, l)
			}
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return lines
}

// TestCostCountsOpenCodeModelCalls: ynr #216. The capture holds three SessionStep.attempt spans,
// one of them a failed attempt with no usage, under one ynh.session.id. cost sums them into that
// run under its seat, and leaves out the run's ynh.run span so nothing is counted twice.
func TestCostCountsOpenCodeModelCalls(t *testing.T) {
	r := openStore(t)
	// The capture's own time.
	at := time.Unix(0, 1797980468192750125).UTC()
	window := Params{Since: at.Add(-time.Hour), Until: at.Add(time.Hour)}
	ship(t, r, store.Traces, at, "local.a", relayedOpenCodeRun(t)...)
	ship(t, r, store.Traces, at, "local.b",
		sessionSpan(t, at, "PROBE-SESSION-1", "ryder"),
		traceLine(t, span{trace: traceA, id: "1111111111111111", name: "ynh.run", start: at, dur: time.Minute,
			res: map[string]any{"service.name": "ynh"},
			attrs: map[string]any{"ynh.session.id": "PROBE-SESSION-1", "ynh.run.cost_usd": 99.0,
				"gen_ai.usage.input_tokens": 9999, "gen_ai.response.model": "m1"}}))

	got := rows(run(t, r, "cost", window))
	want := []string{"ryder m1 1 0.0075 2000 100 <nil> <nil>"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("cost = %v\nwant %v", got, want)
	}
}

// TestCostReadsOpenCodeCacheTokens: the capture has no cache tokens, so a span of the same shape
// shows that both are read, the writes by OpenCode's own attribute name.
func TestCostReadsOpenCodeCacheTokens(t *testing.T) {
	r := openStore(t)
	d := now.Add(-time.Hour)
	ship(t, r, store.Traces, d, "local.a", traceLine(t,
		span{trace: traceA, id: "1111111111111111", name: "SessionStep.attempt", start: d, dur: time.Second,
			res: map[string]any{"service.name": "opencode", "ynh.session.id": "s"},
			attrs: map[string]any{"gen_ai.request.model": "m1", "gen_ai.usage.input_tokens": 3, "gen_ai.usage.output_tokens": 4,
				"gen_ai.usage.cache_read.input_tokens": 5, "gen_ai.usage.cache_creation.input_tokens": 6,
				"opencode.usage.cost_usd": 0.5}},
		// another service's span of that name is not a model call of OpenCode's
		span{trace: traceA, id: "2222222222222222", name: "SessionStep.attempt", start: d, dur: time.Second,
			res:   map[string]any{"service.name": "other", "ynh.session.id": "s"},
			attrs: map[string]any{"gen_ai.usage.input_tokens": 100}}))

	got := rows(run(t, r, "cost", Params{}))
	want := []string{"(unknown) m1 1 0.5 3 4 5 6"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("cost = %v\nwant %v", got, want)
	}
}

// TestLongCostCountsVendorSpend: ynr #241. A window over 7 days counts the Claude Code and
// OpenCode model calls a shorter one counts, from records and from rollups, and a run received on
// both sides of midnight is counted once.
func TestLongCostCountsVendorSpend(t *testing.T) {
	r := openStore(t)
	midnight := now.Truncate(24 * time.Hour).Add(-3 * 24 * time.Hour)
	before, after := midnight.Add(-time.Minute), midnight.Add(time.Minute)
	put := func(at time.Time, id, name, session, model string, cost float64) {
		t.Helper()
		attrs := map[string]any{"model": model, "cost_usd": cost}
		res := map[string]any{"service.name": "claude-code", "ynh.session.id": session}
		if name == "SessionStep.attempt" {
			attrs = map[string]any{"gen_ai.request.model": model, "opencode.usage.cost_usd": cost}
			res["service.name"] = "opencode"
		}
		ship(t, r, store.Traces, at, "local.a", traceLine(t,
			span{trace: traceA, id: id, name: name, start: at, dur: time.Second, res: res, attrs: attrs}))
	}
	// Model calls either side of midnight, and the ynh.run span that totals them.
	put(before, "1111111111111111", "claude_code.llm_request", "a", "m1", 0.7)
	put(after, "2222222222222222", "claude_code.llm_request", "a", "m1", 0.25)
	put(after, "3333333333333333", "ynh.run", "a", "m1", 0.95)
	// A ynh.run span received before midnight and its model call after it: the span stands.
	put(before, "4444444444444444", "ynh.run", "b", "m2", 0.5)
	put(after, "5555555555555555", "SessionStep.attempt", "b", "m2", 0.5)
	// An OpenCode run with no ynh.run span.
	put(after, "6666666666666666", "SessionStep.attempt", "c", "m3", 0.125)

	long := Params{Since: now.Add(-10 * 24 * time.Hour), Until: now}
	want := []string{
		"(all seats) m1 1 0.95 <nil> <nil> <nil> <nil>",
		"(all seats) m2 1 0.5 <nil> <nil> <nil> <nil>",
		"(all seats) m3 1 0.125 <nil> <nil> <nil> <nil>",
	}
	check := func(when string) {
		t.Helper()
		res := run(t, r, "cost", long)
		if got := rows(res); !slices.Equal(got, want) || res.Note != "" {
			t.Fatalf("%s: %v, note %q", when, got, res.Note)
		}
	}
	check("from records")
	c := Compaction{Grace: 10 * time.Minute, Keep: time.Hour, Lookback: 100 * 24 * time.Hour}
	if _, err := Compact(context.Background(), r, c, now); err != nil {
		t.Fatal(err)
	}
	check("rolled up")
	for _, k := range keys(t, r, "compacted/") {
		if err := r.Delete(context.Background(), k); err != nil {
			t.Fatal(err)
		}
	}
	for _, k := range keys(t, r, "traces/") {
		if err := r.Delete(context.Background(), k); err != nil {
			t.Fatal(err)
		}
	}
	check("rollups alone")

	// Days rolled up before there was a cost rollup, their records gone: ynh.run spans only, said so.
	for _, k := range keys(t, r, "rollups/cost/") {
		if err := r.Delete(context.Background(), k); err != nil {
			t.Fatal(err)
		}
	}
	res := run(t, r, "cost", long)
	q, _ := Lookup("cost")
	if res.Note == "" || res.Note != q.RollupNote {
		t.Fatalf("old rollups: %v, note %q", rows(res), res.Note)
	}
	var b bytes.Buffer
	if err := EncodeJSON(&b, q, Params{}, res); err != nil {
		t.Fatal(err)
	}
	if _, back, err := DecodeJSON(&b); err != nil || back.Note != res.Note {
		t.Fatalf("note through JSON: %v", err)
	}
}

// TestSessionsCountOpenCodeModelCalls: ynr #216. An unended OpenCode session with model-call spans
// has vendor telemetry, so it is open and then stale, and its requests, tokens and cost are read
// from those spans, not from its ynh.run span.
func TestSessionsCountOpenCodeModelCalls(t *testing.T) {
	r := openStore(t)
	at := time.Unix(0, 1797980468192750125).UTC()
	ship(t, r, store.Traces, at, "local.a", relayedOpenCodeRun(t)...)
	ship(t, r, store.Traces, at, "local.b", traceLine(t,
		span{trace: traceA, id: "1111111111111111", name: "ynh.run", start: at, dur: time.Second,
			res:   map[string]any{"service.name": "ynh"},
			attrs: map[string]any{"ynh.session.id": "PROBE-SESSION-1", "gen_ai.usage.input_tokens": 9999}}))

	for until, outcome := range map[time.Duration]string{time.Minute: OutcomeOpen, time.Hour: OutcomeStale} {
		res := run(t, r, "sessions", Params{Since: at.Add(-time.Hour), Until: at.Add(until)})
		row := bySession(res)["PROBE-SESSION-1"]
		for col, want := range map[string]any{"outcome": outcome, "vendor_telemetry": true,
			"requests": int64(3), "input_tokens": "2000", "output_tokens": "100", "cost_usd": 0.0075} {
			got := row[col]
			if col == "input_tokens" || col == "output_tokens" {
				got = fmt.Sprint(got)
			}
			if !sameValue(got, want) {
				t.Errorf("until %v: %s = %v (%T), want %v", until, col, got, got, want)
			}
		}
	}
}
