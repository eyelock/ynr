//go:build full

package query

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/eyelock/ynr/internal/store"
)

func attrsJSON(t *testing.T, res *Result, row int, column string) string {
	t.Helper()
	b, err := json.Marshal(res.Rows[row][col(t, res, column)])
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestAttributeQueries: every attribute of a session's spans, logs and metric points, and of one
// span, from the store's batches and from the hot tier, with an erased handle masked.
func TestAttributeQueries(t *testing.T) {
	SetErasure([]string{"github.com/gone"})
	t.Cleanup(func() { SetErasure(nil) })
	r := openStore(t)
	at := now.Add(-time.Hour)
	res := map[string]any{"service.name": "claude-code", "user.name": "github.com/gone", "ynh.session.id": "abc"}
	ship(t, r, store.Traces, at, "local.a", traceLine(t,
		span{trace: traceA, id: "aaaaaaaaaaaaaaaa", name: "claude_code.tool", start: at, dur: time.Second, res: res,
			attrs: map[string]any{"tool_name": "Bash", "duration_ms": 12, "odd.key": "it's \"quoted\""}},
		span{trace: traceA, id: "bbbbbbbbbbbbbbbb", name: "other", start: at, dur: time.Second,
			res: map[string]any{"ynh.session.id": "another"}}))
	ship(t, r, store.Logs, at, "local.a",
		eventLine(t, "", at.Add(time.Second), res, map[string]any{"kept": "a log with no event name"}))
	ship(t, r, store.Metrics, at, "local.a",
		usageLine(t, "claude_code.token.usage", 1, 5, at, at.Add(2*time.Second), res, map[string]any{"type": "input"}))

	check := func(session, one *Result) {
		t.Helper()
		var records []string
		for _, row := range session.Rows {
			records = append(records, row[col(t, session, "record")].(string))
		}
		if got := strings.Join(records, ","); got != "span,log,metric" {
			t.Fatalf("records = %s", got)
		}
		if got, want := attrsJSON(t, session, 0, "attributes"), `{"duration_ms":"12","odd.key":"it's \"quoted\"","tool_name":"Bash"}`; got != want {
			t.Errorf("span attributes = %s, want %s", got, want)
		}
		for i := range session.Rows {
			if got := attrsJSON(t, session, i, "resource"); !strings.Contains(got, `"user.name":"(erased)"`) || strings.Contains(got, "gone") {
				t.Errorf("resource %d = %s", i, got)
			}
		}
		if len(one.Rows) != 1 || one.Rows[0][col(t, one, "name")] != "claude_code.tool" {
			t.Fatalf("span = %v", rows(one))
		}
		if a, b := attrsJSON(t, one, 0, "attributes"), attrsJSON(t, session, 0, "attributes"); a != b {
			t.Errorf("span attributes = %s, want %s", a, b)
		}
	}
	spanArg := strings.ToUpper(traceA) + "/AAAAAAAAAAAAAAAA"
	check(run(t, r, "session-attributes", Params{Arg: "abc"}), run(t, r, "span-attributes", Params{Arg: spanArg}))

	h, err := OpenHot(context.Background(), filepath.Join(t.TempDir(), "hot.db"), r, 30*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close() })
	h.now = func() time.Time { return now }
	if err := h.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	hot := func(name, arg string) *Result {
		q, _ := Lookup(name)
		res, err := h.Run(context.Background(), q, Params{Arg: arg, Since: now.Add(-q.Since), Until: now.Add(time.Minute)})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	check(hot("session-attributes", "abc"), hot("span-attributes", spanArg))
}
