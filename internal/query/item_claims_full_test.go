//go:build full

package query

import (
	"testing"
	"time"

	"github.com/eyelock/ynr/internal/store"
)

func claimEvent(t *testing.T, name, bead, session, seat string, at time.Time) []byte {
	return eventLine(t, name, at, map[string]any{"service.name": "ynh"},
		map[string]any{"ynh.item.key": bead, "ynh.session.id": session, "ynh.harness.name": seat})
}

func claimFixture(t *testing.T) store.Reader {
	r := openStore(t)
	ship(t, r, store.Logs, now.Add(-time.Hour), "local.a",
		claimEvent(t, EventItemClaimed, "ynw-aaa", "s1", "ryder", now.Add(-50*time.Minute)),
		claimEvent(t, EventItemClosed, "ynw-aaa", "s1", "ryder", now.Add(-40*time.Minute)),
		claimEvent(t, EventItemClaimed, "ynw-bbb", "s1", "ryder", now.Add(-35*time.Minute)),
		claimEvent(t, EventItemReleased, "ynw-bbb", "s1", "ryder", now.Add(-30*time.Minute)),
		claimEvent(t, EventItemClaimed, "ynw-bbb", "s2", "gahan", now.Add(-20*time.Minute)),
		claimEvent(t, EventItemClaimed, "ynw-ccc", "s2", "gahan", now.Add(-10*time.Minute)))
	return r
}

func TestItemShowsClaimAndClose(t *testing.T) {
	res := run(t, claimFixture(t), "item", Params{Arg: "ynw-aaa"})
	n, s, se := col(t, res, "name"), col(t, res, "session"), col(t, res, "seat")
	if len(res.Rows) != 2 || res.Rows[0][n] != EventItemClaimed || res.Rows[1][n] != EventItemClosed ||
		res.Rows[0][s] != "s1" || res.Rows[1][se] != "ryder" {
		t.Fatalf("item = %v", rows(res))
	}
}

func TestItemAcrossSessionsAndSeats(t *testing.T) {
	res := run(t, claimFixture(t), "item", Params{Arg: "ynw-bbb"})
	n, s, se := col(t, res, "name"), col(t, res, "session"), col(t, res, "seat")
	if len(res.Rows) != 3 || res.Rows[1][n] != EventItemReleased || res.Rows[2][s] != "s2" || res.Rows[2][se] != "gahan" {
		t.Fatalf("item = %v (want the release, then a claim by another seat in another session)", rows(res))
	}
}

func TestClaimWithNoCloseStaysClaimed(t *testing.T) {
	res := run(t, claimFixture(t), "item", Params{Arg: "ynw-ccc"})
	if len(res.Rows) != 1 || res.Rows[0][col(t, res, "name")] != EventItemClaimed {
		t.Fatalf("item = %v", rows(res))
	}
}

func TestItemsFillFromClaims(t *testing.T) {
	res := run(t, claimFixture(t), "items", Params{})
	item, cl, ss, lo := col(t, res, "item"), col(t, res, "claims"), col(t, res, "sessions"), col(t, res, "last_outcome")
	got := map[string][]any{}
	for _, row := range res.Rows {
		got[row[item].(string)] = []any{row[cl], row[ss], row[lo]}
	}
	want := map[string][]any{
		"ynw-aaa": {int64(1), int64(1), "closed"},
		"ynw-bbb": {int64(2), int64(2), "claimed"}, // released by s1, then claimed again by s2
		"ynw-ccc": {int64(1), int64(1), "claimed"},
	}
	if len(got) != 3 {
		t.Fatalf("items = %v", rows(res))
	}
	for k, w := range want {
		for i := range w {
			if got[k][i] != w[i] {
				t.Fatalf("items %s = %v, want %v", k, got[k], w)
			}
		}
	}
}

// A session claiming two beads shows two items, both claimed in that one session.
func TestOneSessionTwoItems(t *testing.T) {
	res := run(t, claimFixture(t), "item", Params{Arg: "ynw-aaa"})
	a := res.Rows[0][col(t, res, "session")]
	res = run(t, claimFixture(t), "item", Params{Arg: "ynw-bbb"})
	b := res.Rows[0][col(t, res, "session")]
	if a != "s1" || b != "s1" {
		t.Fatalf("first claims were in sessions %v and %v, want both s1", a, b)
	}
	res = run(t, claimFixture(t), "items", Params{})
	n := 0
	for _, row := range res.Rows {
		if row[col(t, res, "item")] == "ynw-aaa" || row[col(t, res, "item")] == "ynw-bbb" {
			n++
		}
	}
	if n != 2 {
		t.Fatalf("items = %v", rows(res))
	}
}
