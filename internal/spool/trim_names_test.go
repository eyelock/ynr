//go:build unix

package spool

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// The exporters' record of what they removed is neither read nor counted as a stray file.
func TestPollSkipsExporterTrimFiles(t *testing.T) {
	root := t.TempDir()
	if err := Init(root); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{".ynm.trim", ".ynm.trim-at", ".ynm.trim-rm-0123456789abcdef"} {
		if err := os.WriteFile(filepath.Join(root, LocalDir, n), []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	r, err := NewReader(root, 0)
	if err != nil {
		t.Fatal(err)
	}
	err = r.Poll(context.Background(), func(Writer, []byte) error {
		t.Error("a trim file was read")
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := r.Counters.Ignored.Load(); got != 0 {
		t.Errorf("ignored = %d, want 0", got)
	}
}
