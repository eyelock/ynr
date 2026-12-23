package spool

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestSnapshotStartsWhereShippingStoppedAndDisturbsNothing: a query made while no ynr serve runs
// reads what serve has not shipped, and serve then ships it as if nobody had looked.
func TestSnapshotStartsWhereShippingStoppedAndDisturbsNothing(t *testing.T) {
	root := setup(t)
	open := filepath.Join(root, "local", "ynh-1-0001"+OpenSuffix)
	writeFile(t, open, "shipped\n")
	if g := poll(t, newReader(t, root, 0)); len(g) != 1 {
		t.Fatalf("shipping read %v", g)
	}
	appendFile(t, open, "waiting\n")
	closed := filepath.Join(root, "local", "ynh-1-0002"+ClosedSuffix)
	writeFile(t, closed, "closed\n")
	old := filepath.Join(root, "local", "ynh-1-0003"+ClosedSuffix)
	writeFile(t, old, "old\n")
	long := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(old, long, long); err != nil {
		t.Fatal(err)
	}
	positions := filepath.Join(root, StateDir, "positions.json")
	before, err := os.ReadFile(positions)
	if err != nil {
		t.Fatal(err)
	}
	s, err := NewSnapshot(root, 0, time.Now().Add(-24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if g := poll(t, s); len(g) != 2 || g[0].line != "waiting" || g[1].line != "closed" {
		t.Fatalf("snapshot = %v", g)
	}
	after, err := os.ReadFile(positions)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatalf("a snapshot committed positions: %s, was %s", after, before)
	}
	if g := poll(t, newReader(t, root, 0)); len(g) != 3 {
		t.Fatalf("shipping then read %v, want all it had not shipped", g)
	}
}

func TestSnapshotOfNoSpool(t *testing.T) {
	if _, err := NewSnapshot(filepath.Join(t.TempDir(), "none"), 0, time.Time{}); !os.IsNotExist(err) {
		t.Fatalf("err = %v, want not exist", err)
	}
}

// TestSnapshotFollowsAFileClosedWhileItReads: a writer closes a file by renaming it, and a snapshot
// has no next poll to find it under its new name.
func TestSnapshotFollowsAFileClosedWhileItReads(t *testing.T) {
	root := setup(t)
	first := filepath.Join(root, "local", "ynh-1-0001"+OpenSuffix)
	second := filepath.Join(root, "local", "ynh-1-0002"+OpenSuffix)
	writeFile(t, first, "one\n")
	writeFile(t, second, "two\n")
	s, err := NewSnapshot(root, 0, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	err = s.Poll(context.Background(), func(_ Writer, line []byte) error {
		if string(line) == "one" {
			if err := os.Rename(second, filepath.Join(root, "local", "ynh-1-0002"+ClosedSuffix)); err != nil {
				t.Fatal(err)
			}
		}
		lines = append(lines, string(line))
		return nil
	})
	if err != nil || len(lines) != 2 || lines[1] != "two" {
		t.Fatalf("snapshot = %v, %v", lines, err)
	}
}

func TestSnapshotKeepsToARunsBudget(t *testing.T) {
	root := setup(t)
	dir := filepath.Join(root, "runs", "r1")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "ynh-1-0001"+OpenSuffix), "aaaa\nbbbb\ncccc\n")
	s, err := NewSnapshot(root, 0, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	s.RunBudget = func(Writer) int64 { return 10 }
	if g := poll(t, s); len(g) != 2 || s.Counters.OverBudget.Load() != 1 {
		t.Fatalf("snapshot read %v, %d over budget", g, s.Counters.OverBudget.Load())
	}
}
