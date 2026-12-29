//go:build full

package query

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/eyelock/ynr/internal/store"
)

// Label values past the cap of one key fold into (other): the values most sessions carry keep
// their names, and another key is counted on its own.
func TestSessionsFoldLabelValuesPastTheCap(t *testing.T) {
	r := openStore(t)
	var lines [][]byte
	session := func(n int, batch string) {
		lines = append(lines, started(t, fmt.Sprintf("%032x", n), "builder", now.Add(-time.Hour),
			map[string]any{"ynh.label.batch": batch, "ynh.label.wheelhouse": "ynw"}))
	}
	// Two more values than the cap, in name order, and the last one of them on two sessions.
	for i := range labelValueCap + 2 {
		session(i+1, fmt.Sprintf("b%03d", i))
	}
	session(labelValueCap+3, fmt.Sprintf("b%03d", labelValueCap+1))
	ship(t, r, store.Logs, now.Add(-20*time.Minute), "local.ynh-1-000001", lines...)

	res := run(t, r, "sessions", Params{})
	got := map[string]int{}
	c := col(t, res, "labels")
	for _, row := range res.Rows {
		got[fmt.Sprint(row[c])]++
	}
	named := func(i int) string { return fmt.Sprintf("batch:b%03d,wheelhouse:ynw", i) }
	other := "batch:" + LabelOther + ",wheelhouse:ynw"
	if got[other] != 2 || got[named(labelValueCap+1)] != 2 || got[named(0)] != 1 || got[named(labelValueCap-2)] != 1 {
		t.Errorf("labels = %v", got)
	}
	if got[named(labelValueCap-1)] != 0 || got[named(labelValueCap)] != 0 {
		t.Errorf("a value past the cap is named: %v", got)
	}

	// A filter still reads the recorded value, and one value is under the cap.
	res = run(t, r, "sessions", Params{Labels: []string{fmt.Sprintf("batch:b%03d", labelValueCap)}})
	if len(res.Rows) != 1 || !strings.HasPrefix(fmt.Sprint(res.Rows[0][col(t, res, "labels")]), fmt.Sprintf("batch:b%03d,", labelValueCap)) {
		t.Errorf("filtered = %v", rows(res))
	}
}
