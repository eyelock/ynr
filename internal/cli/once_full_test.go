//go:build full

package cli

import (
	"bytes"
	"compress/gzip"
	"strings"
	"testing"
	"time"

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
