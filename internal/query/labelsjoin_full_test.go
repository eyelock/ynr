//go:build full

package query

import (
	"fmt"
	"testing"
	"time"

	"go.opentelemetry.io/collector/pdata/pmetric"

	"github.com/eyelock/ynr/internal/store"
)

// joinFixture is two sessions, labelled only on ynh's own records: aaaa (wheelhouse:a) has
// ended, so it has a ynh.session span, and bbbb (wheelhouse:b) is running, so it has only its
// started event. No vendor record carries a label (ynh telemetry spec 7.6).
func joinFixture(t *testing.T) store.Reader {
	r := openStore(t)
	d := now.Add(-time.Hour)
	ynh := func(wheelhouse string) map[string]any {
		return map[string]any{"service.name": "ynh", "ynh.label.wheelhouse": wheelhouse}
	}
	vendor := func(sid string) map[string]any {
		return map[string]any{"service.name": "claude-code", "ynh.session.id": sid}
	}
	llm := func(trace, id, sid string, cost float64) span {
		return span{trace: trace, id: id, name: "claude_code.llm_request", start: d, dur: time.Second, res: vendor(sid),
			attrs: map[string]any{"model": "m", "input_tokens": 1, "output_tokens": 1, "cost_usd": cost}}
	}
	ship(t, r, store.Traces, d, "local.a",
		traceLine(t,
			span{trace: traceA, id: "1111111111111111", name: "ynh.session", start: d, dur: time.Minute, res: ynh("a"),
				attrs: map[string]any{"ynh.session.id": "aaaa", "ynh.harness.name": "ryder"}},
			llm(traceB, "2222222222222222", "aaaa", 0.5),
			llm(traceC, "3333333333333333", "bbbb", 0.25)))
	ship(t, r, store.Logs, d, "local.a",
		eventLine(t, "ynh.session.started", d, ynh("b"),
			map[string]any{"ynh.session.id": "bbbb", "ynh.harness.name": "reni"}),
		eventLine(t, "api_request", d, vendor("aaaa"), map[string]any{"cost_usd": 0.5}),
		eventLine(t, "api_request", d, vendor("bbbb"), map[string]any{"cost_usd": 0.25}))
	delta := pmetric.AggregationTemporalityDelta
	ship(t, r, store.Metrics, d, "local.a",
		usageLine(t, "claude_code.cost.usage", delta, 0.5, d, d, vendor("aaaa"), nil),
		usageLine(t, "claude_code.cost.usage", delta, 0.25, d, d, vendor("bbbb"), nil))
	return r
}

// --label selects runs through the ynh.session.id join, so a vendor record with no label of its
// own is counted for a labelled run (ynr #289).
func TestLabelSelectsRunsThroughTheSessionJoin(t *testing.T) {
	r := joinFixture(t)
	for _, tc := range []struct{ label, sid, seat, cost string }{
		{"wheelhouse:a", "aaaa", "ryder", "0.5"},
		{"wheelhouse:b", "bbbb", "reni", "0.25"},
	} {
		p := Params{Labels: []string{tc.label}}
		for _, name := range []string{"cost", "seats", "subagents", "accounts"} {
			res := run(t, r, name, p)
			if len(res.Rows) != 1 || fmt.Sprint(res.Rows[0][col(t, res, "cost_usd")]) != tc.cost {
				t.Errorf("%s %s = %v, want one row costing %s", name, tc.label, rows(res), tc.cost)
				continue
			}
			if name == "cost" || name == "seats" || name == "subagents" {
				if got := fmt.Sprint(res.Rows[0][col(t, res, "seat")]); got != tc.seat {
					t.Errorf("%s %s seat = %s", name, tc.label, got)
				}
			}
		}
		for _, name := range []string{"session", "session-attributes"} {
			p.Arg = tc.sid
			// ynh's record of the launch, the vendor's span and event, and, for
			// session-attributes, its metric point
			want := 3
			if name == "session-attributes" {
				want = 4
			}
			if res := run(t, r, name, p); len(res.Rows) != want {
				t.Errorf("%s %s = %v, want %d rows", name, tc.label, rows(res), want)
			}
		}
	}
	for id, label := range map[string]string{traceB + "/2222222222222222": "wheelhouse:a", traceC + "/3333333333333333": "wheelhouse:b"} {
		if res := run(t, r, "span-attributes", Params{Arg: id, Labels: []string{label}}); len(res.Rows) != 1 {
			t.Errorf("span-attributes %s = %v, want the span", label, rows(res))
		}
	}
	for _, name := range []string{"cost", "seats", "subagents", "accounts"} {
		if res := run(t, r, name, Params{Labels: []string{"wheelhouse:c"}}); len(res.Rows) != 0 {
			t.Errorf("%s with a label no run has = %v", name, rows(res))
		}
	}
}

// A ynh.run span names its session's labels too, and they win over a label on the vendor's record.
func TestSessionLabelsBeatAVendorRecordsOwn(t *testing.T) {
	r := openStore(t)
	d := now.Add(-time.Hour)
	ship(t, r, store.Traces, d, "local.a", traceLine(t,
		span{trace: traceA, id: "1111111111111111", name: "ynh.run", start: d, dur: time.Minute,
			res: map[string]any{"ynh.label.wheelhouse": "a", "ynh.session.id": "cccc"}},
		span{trace: traceB, id: "2222222222222222", name: "claude_code.llm_request", start: d, dur: time.Second,
			res:   map[string]any{"ynh.label.wheelhouse": "other", "ynh.session.id": "cccc"},
			attrs: map[string]any{"model": "m", "cost_usd": 0.5}}))
	res := run(t, r, "cost", Params{Labels: []string{"wheelhouse:a"}})
	if len(res.Rows) != 1 || fmt.Sprint(res.Rows[0][col(t, res, "cost_usd")]) != "0.5" {
		t.Errorf("wheelhouse:a = %v", rows(res))
	}
	if res := run(t, r, "cost", Params{Labels: []string{"wheelhouse:other"}}); len(res.Rows) != 0 {
		t.Errorf("wheelhouse:other = %v", rows(res))
	}
}

// A running session that started before the window has only an older started event to name its
// labels, so --label reads back for it (ynr #289).
func TestLabelFindsASessionThatStartedBeforeTheWindow(t *testing.T) {
	r := openStore(t)
	start, d := now.Add(-50*time.Hour), now.Add(-time.Minute)
	vendor := map[string]any{"service.name": "claude-code", "ynh.session.id": "dddd"}
	ship(t, r, store.Logs, start, "local.a", eventLine(t, "ynh.session.started", start,
		map[string]any{"service.name": "ynh", "ynh.label.wheelhouse": "a"},
		map[string]any{"ynh.session.id": "dddd", "ynh.harness.name": "ryder"}))
	ship(t, r, store.Traces, d, "local.a", traceLine(t, span{trace: traceA, id: "1111111111111111",
		name: "claude_code.llm_request", start: d, dur: time.Second, res: vendor,
		attrs: map[string]any{"model": "m", "cost_usd": 0.5}}))
	ship(t, r, store.Logs, d, "local.a", eventLine(t, "api_request", d, vendor, map[string]any{"cost_usd": 0.5}))
	ship(t, r, store.Metrics, d, "local.a", usageLine(t, "claude_code.cost.usage",
		pmetric.AggregationTemporalityDelta, 0.5, d, d, vendor, nil))

	for name, p := range map[string]Params{
		"cost": {}, "seats": {}, "subagents": {}, "accounts": {},
		"session": {Arg: "dddd"}, "session-attributes": {Arg: "dddd"},
		"span-attributes": {Arg: traceA + "/1111111111111111"},
	} {
		p.Since, p.Labels = now.Add(-24*time.Hour), []string{"wheelhouse:a"}
		res := run(t, r, name, p)
		// session and session-attributes list each of the window's records.
		want := map[string]int{"session": 2, "session-attributes": 3}[name]
		if len(res.Rows) != max(want, 1) {
			t.Errorf("%s = %v, want %d rows", name, rows(res), max(want, 1))
		}
	}
}
