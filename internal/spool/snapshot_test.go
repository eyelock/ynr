package spool

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestSnapshot: a snapshot reads from the committed offsets, skips files older than it was told,
// keeps to a run's budget, follows a file closed since it was listed, and changes nothing.
func TestSnapshot(t *testing.T) {
	root := t.TempDir()
	if err := Init(root); err != nil {
		t.Fatal(err)
	}
	local := filepath.Join(root, LocalDir)
	write := func(name, content string) string {
		p := filepath.Join(local, name)
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	old := write("old.jsonl", "old\n")
	past := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(old, past, past); err != nil {
		t.Fatal(err)
	}
	shipped := write("a"+OpenSuffix, "one\n")
	reader, err := NewReader(root, 0)
	if err != nil {
		t.Fatal(err)
	}
	reader.Ship = func(Writer, string, int64, int64) error { return nil }
	reader.Force = true
	if err := os.Rename(old, old+".aside"); err != nil {
		t.Fatal(err)
	}
	if err := reader.Poll(context.Background(), func(Writer, []byte) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(old+".aside", old); err != nil {
		t.Fatal(err)
	}
	write("a"+OpenSuffix, "one\ntwo\n")
	b := write("b"+OpenSuffix, "three\n")
	before, err := os.ReadFile(filepath.Join(root, StateDir, "positions.json"))
	if err != nil {
		t.Fatal(err)
	}

	from := map[string]int64{}
	s, err := NewSnapshot(root, 0, time.Now().Add(-24*time.Hour), func(source string, at int64) { from[source] = at })
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	err = s.Poll(context.Background(), func(_ Writer, line []byte) error {
		// b is closed after the folder was listed and before it is opened.
		if string(line) == "two" {
			if err := os.Rename(b, filepath.Join(local, "b"+ClosedSuffix)); err != nil {
				t.Fatal(err)
			}
		}
		lines = append(lines, string(line))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) != 2 || lines[0] != "two" || lines[1] != "three" {
		t.Fatalf("lines = %q", lines)
	}
	if from["local.a"] != 4 || from["local.b"] != 0 || len(from) != 2 {
		t.Fatalf("from = %v", from)
	}
	after, err := os.ReadFile(filepath.Join(root, StateDir, "positions.json"))
	if err != nil || string(after) != string(before) {
		t.Fatalf("positions changed: %s %s %v", before, after, err)
	}
	for _, p := range []string{shipped, old, filepath.Join(local, "b"+ClosedSuffix)} {
		if _, err := os.Stat(p); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSnapshotKeepsToARunsBudget(t *testing.T) {
	root := t.TempDir()
	if err := Init(root); err != nil {
		t.Fatal(err)
	}
	run := filepath.Join(root, RunsDir, "r1")
	if err := os.MkdirAll(run, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(run, "a.jsonl"), []byte("one\ntwo\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := NewSnapshot(root, 0, time.Time{}, func(string, int64) {})
	if err != nil {
		t.Fatal(err)
	}
	s.RunBudget = func(Writer) int64 { return 4 }
	var n int
	if err := s.Poll(context.Background(), func(Writer, []byte) error { n++; return nil }); err != nil {
		t.Fatal(err)
	}
	if n != 1 || s.Counters.OverBudget.Load() != 1 {
		t.Fatalf("lines = %d, over = %d", n, s.Counters.OverBudget.Load())
	}
}
