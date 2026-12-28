package spool

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// quiet writes a file last written d ago.
func quiet(t *testing.T, path, content string, d time.Duration) {
	t.Helper()
	writeFile(t, path, content)
	when := time.Now().Add(-d)
	if err := os.Chtimes(path, when, when); err != nil {
		t.Fatal(err)
	}
}

func exists(path string) bool { _, err := os.Lstat(path); return err == nil }

const (
	old   = AbandonedAfter + time.Hour
	young = AbandonedAfter - time.Hour
)

func TestKilledWritersFileIsShippedThenDeleted(t *testing.T) {
	root := setup(t)
	gone := []string{
		filepath.Join(root, "local", "ynh-a-000001"+OpenSuffix),
		filepath.Join(root, "factory", "ynf-b-000001"+OpenSuffix),
	}
	kept := []string{
		filepath.Join(root, "runs", "run-1", "ynh-c-000001"+OpenSuffix),
		filepath.Join(root, "services", "ynm", "ynm-d-000001"+OpenSuffix),
	}
	for _, p := range append(gone, kept...) {
		quiet(t, p, "a\npart", old)
	}
	live := filepath.Join(root, "local", "ynm-e-000001"+OpenSuffix)
	quiet(t, live, "a\npart", young)

	r := newReader(t, root, 0)
	// Shipping in batches, with nothing due by age or size: an abandoned file is due at once.
	r.ShipAge = time.Hour
	shipped := 0
	r.Ship = func(Writer, string, int64, int64) error { shipped++; return nil }
	if g := poll(t, r); len(g) != len(gone) {
		t.Fatalf("lines = %v, want one from each abandoned file", g)
	}
	if shipped != len(gone) {
		t.Fatalf("batches shipped = %d, want %d", shipped, len(gone))
	}
	for _, p := range gone {
		if exists(p) {
			t.Errorf("%s was not deleted", p)
		}
	}
	for _, p := range append(kept, live) {
		if !exists(p) {
			t.Errorf("%s was deleted", p)
		}
	}
	if d, m := r.Counters.Deleted.Load(), r.Counters.Malformed.Load(); d != 2 || m != 2 {
		t.Errorf("deleted = %d, malformed = %d, want 2 and 2", d, m)
	}
}

func TestAbandonedFileIsKeptUntilShipped(t *testing.T) {
	root := setup(t)
	f := filepath.Join(root, "local", "ynh-a-000001"+OpenSuffix)
	quiet(t, f, "a\n", old)
	r := newReader(t, root, 0)
	err := r.Poll(t.Context(), func(Writer, []byte) error { return os.ErrDeadlineExceeded })
	if err == nil || !exists(f) {
		t.Fatalf("err = %v, exists = %v, want a failed hand-off to keep the file", err, exists(f))
	}
}

func TestFileWrittenWhileReadIsKept(t *testing.T) {
	root := setup(t)
	f := filepath.Join(root, "local", "ynh-a-000001"+OpenSuffix)
	quiet(t, f, "a\npart", old)
	r := newReader(t, root, 0)
	if err := r.Poll(t.Context(), func(Writer, []byte) error { appendFile(t, f, "ial\n"); return nil }); err != nil {
		t.Fatal(err)
	}
	if !exists(f) || r.Counters.Malformed.Load() != 0 {
		t.Fatalf("exists = %v, malformed = %d", exists(f), r.Counters.Malformed.Load())
	}
	if g := poll(t, r); len(g) != 1 || g[0].line != "partial" {
		t.Fatalf("second poll = %v", g)
	}
}

func TestStandingRelaysOpenFileIsLeftAlone(t *testing.T) {
	root := setup(t)
	dir := filepath.Join(root, "local")
	live := filepath.Join(dir, "ynr-relay-42-000001"+OpenSuffix)
	dead := filepath.Join(dir, "ynr-relay-4-000001"+OpenSuffix)
	quiet(t, live, "a\n", old)
	quiet(t, dead, "b\n", old)
	lock, err := AcquireRelay(dir, RelayInfo{PID: 42})
	if err != nil {
		t.Fatal(err)
	}
	r := newReader(t, root, 0)
	poll(t, r)
	if !exists(live) || exists(dead) {
		t.Fatalf("live exists = %v, dead exists = %v", exists(live), exists(dead))
	}
	if err := r.Evict(1); err != nil {
		t.Fatal(err)
	}
	if !exists(live) {
		t.Fatal("the live relay's file was evicted")
	}
	lock.Release()
	poll(t, r)
	if exists(live) {
		t.Fatal("the file of a relay that holds no lock was kept")
	}
}

func TestEvictAbandonedFiles(t *testing.T) {
	root := setup(t)
	dir := filepath.Join(root, "local")
	killed := filepath.Join(dir, "ynh-a-000001"+OpenSuffix)
	newer := filepath.Join(dir, "ynh-b-000001"+ClosedSuffix)
	open := filepath.Join(dir, "ynh-c-000001"+OpenSuffix)
	quiet(t, killed, "12345678\n", old)
	quiet(t, newer, "12345678\n", time.Hour)
	quiet(t, open, "12345678\n", young)
	r := newReader(t, root, 0)
	if err := r.Evict(18); err != nil {
		t.Fatal(err)
	}
	if exists(killed) || !exists(newer) || !exists(open) {
		t.Fatalf("killed = %v, newer = %v, open = %v", exists(killed), exists(newer), exists(open))
	}
	if n, b := r.Counters.Evicted.Load(), r.Counters.EvictedBytes.Load(); n != 1 || b != 9 {
		t.Fatalf("evicted = %d files, %d bytes", n, b)
	}
}

// A file something else removed between the listing and the removal is not counted.
func TestOnlyARemovalThatSucceededIsCounted(t *testing.T) {
	root := setup(t)
	f := filepath.Join(root, "local", "ynh-a-000001"+ClosedSuffix)
	writeFile(t, f, "a\n")
	r := newReader(t, root, 0)
	if err := r.Poll(t.Context(), func(Writer, []byte) error { return os.Remove(f) }); err != nil {
		t.Fatal(err)
	}
	if n := r.Counters.Deleted.Load(); n != 0 {
		t.Fatalf("deleted = %d, want 0", n)
	}
}
