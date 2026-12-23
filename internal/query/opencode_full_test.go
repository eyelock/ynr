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
