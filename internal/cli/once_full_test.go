//go:build full

package cli

import (
	"bytes"
	"compress/gzip"
	"strings"
	"testing"
	"time"

	"github.com/eyelock/ynr/internal/query"
	"github.com/eyelock/ynr/internal/store"
)

// A batch older than retention, from a run long ago, is rolled up before it is deleted.
func TestServeOnceRollsUpWhatRetentionIsAboutToDelete(t *testing.T) {
	t.Setenv("YNR_UPSTREAM", "")
	t.Setenv("YNR_UI", "")
	dir := t.TempDir()
	r, err := store.OpenReader(store.FolderURL(dir))
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Add(-20 * 24 * time.Hour)
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	_, _ = zw.Write([]byte(onceSpan))
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := r.Put(t.Context(), store.BatchKey(store.Traces, at, "laptop", store.NewULID(at), "local.x", 0, 1), gz.Bytes()); err != nil {
		t.Fatal(err)
	}
	code, _, errOut := run("serve", "--once", "--spool", onceSpool(t, nil), "--store", store.FolderURL(dir))
	if code != ExitOK || strings.Contains(errOut, "compaction:") {
		t.Fatalf("code %d stderr %q", code, errOut)
	}
	day := at.Truncate(24 * time.Hour)
	rollups, err := r.List(t.Context(), "rollups/")
	if err != nil || !strings.Contains(strings.Join(rollups, " "), store.RollupKey(store.RollupRuns, store.Daily, day)) {
		t.Fatalf("rollups %v %v", rollups, err)
	}
	batches, err := r.List(t.Context(), store.Traces+"/")
	if err != nil || len(batches) != 0 {
		t.Fatalf("batches %v %v", batches, err)
	}
}

// Two earlier runs on one day compact it and delete its batches before it closes, so it has parts
// and no rollup. A run more than the lookback later still rolls it up.
func TestServeOnceRollsUpACompactedDayWithNoBatches(t *testing.T) {
	t.Setenv("YNR_UPSTREAM", "")
	t.Setenv("YNR_UI", "")
	dir := t.TempDir()
	r, err := store.OpenReader(store.FolderURL(dir))
	if err != nil {
		t.Fatal(err)
	}
	day := time.Now().UTC().Add(-10 * 24 * time.Hour).Truncate(24 * time.Hour)
	at := day.Add(8 * time.Hour)
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	_, _ = zw.Write([]byte(onceSpan))
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := r.Put(t.Context(), store.BatchKey(store.Traces, at, "laptop", store.NewULID(at), "local.x", 0, 1), gz.Bytes()); err != nil {
		t.Fatal(err)
	}
	c := serveCompaction(7*24*time.Hour, 7*24*time.Hour)
	for _, hour := range []time.Duration{10, 12} {
		if _, err := query.Compact(t.Context(), r, c, day.Add(hour*time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	for prefix, want := range map[string]int{store.Traces + "/": 0, "rollups/": 0} {
		if keys, err := r.List(t.Context(), prefix); err != nil || len(keys) != want {
			t.Fatalf("before: %s %v %v", prefix, keys, err)
		}
	}
	code, _, errOut := run("serve", "--once", "--spool", onceSpool(t, nil), "--store", store.FolderURL(dir))
	if code != ExitOK || strings.Contains(errOut, "compaction:") {
		t.Fatalf("code %d stderr %q", code, errOut)
	}
	rollups, err := r.List(t.Context(), "rollups/")
	if err != nil || !strings.Contains(strings.Join(rollups, " "), store.RollupKey(store.RollupRuns, store.Daily, day)) {
		t.Fatalf("rollups %v %v", rollups, err)
	}
}

// ynr serve restarted after more than the retention and its lookback: retention, which runs
// before the first compaction, keeps the day that was never rolled up; compaction reaches back
// to roll it up; and only then does retention delete it (ynr #263).
func TestServeRestartRollsUpBeforeRetentionDeletes(t *testing.T) {
	r, err := store.OpenReader(store.FolderURL(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	day := now.Add(-20 * 24 * time.Hour).Truncate(24 * time.Hour)
	at := day.Add(8 * time.Hour)
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	_, _ = zw.Write([]byte(onceSpan))
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := r.Put(t.Context(), store.BatchKey(store.Traces, at, "laptop", store.NewULID(at), "local.x", 0, 1), gz.Bytes()); err != nil {
		t.Fatal(err)
	}
	c := serveCompaction(7*24*time.Hour, 7*24*time.Hour)
	// Before serve stopped it compacted the hour, but the day had not closed.
	if _, err := query.Compact(t.Context(), r, c, day.Add(10*time.Hour)); err != nil {
		t.Fatal(err)
	}
	p := store.LaptopRetention
	p.HoldUnrolled = true
	count := func(prefix string) int {
		t.Helper()
		keys, err := r.List(t.Context(), prefix)
		if err != nil {
			t.Fatal(err)
		}
		return len(keys)
	}
	if _, err := store.Retain(t.Context(), r, p, now); err != nil {
		t.Fatal(err)
	}
	if count("compacted/") == 0 {
		t.Fatal("retention deleted a day that was not rolled up")
	}
	if _, err := query.Compact(t.Context(), r, c, now); err != nil {
		t.Fatal(err)
	}
	rollups, err := r.List(t.Context(), "rollups/")
	if err != nil || !strings.Contains(strings.Join(rollups, " "), store.RollupKey(store.RollupRuns, store.Daily, day)) {
		t.Fatalf("rollups %v %v", rollups, err)
	}
	if _, err := store.Retain(t.Context(), r, p, now); err != nil {
		t.Fatal(err)
	}
	if n := count("compacted/") + count(store.Traces+"/"); n != 0 {
		t.Fatalf("%d records left after the day was rolled up", n)
	}
}
