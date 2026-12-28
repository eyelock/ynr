//go:build unix

package spool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// collect polls a new reader over root, as a restarted ynr serve would, and returns the lines.
func collect(t *testing.T, root string) []string {
	t.Helper()
	r, err := NewReader(root, 0)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	if err := r.Poll(context.Background(), func(_ Writer, line []byte) error {
		got = append(got, string(line))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return got
}

// rekey rewrites every saved position as an earlier ynr keyed it, with another device number,
// as after a reboot on macOS.
func rekey(t *testing.T, root, path string) {
	t.Helper()
	_, id, _ := openForTest(t, path)
	p, err := loadPositions(root)
	if err != nil {
		t.Fatal(err)
	}
	var off int64
	for _, v := range p.Files {
		off = v
	}
	p.Files = map[string]int64{fmt.Sprintf("%d:%d", id.Dev+1, id.Ino): off}
	if err := p.save(); err != nil {
		t.Fatal(err)
	}
}

func openForTest(t *testing.T, path string) (uint32, identity, int64) {
	t.Helper()
	owner, dev, err := dirOwnerAndDev(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	f, id, size, err := openSafe(path, []uint32{owner}, dev)
	if err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	return owner, id, size
}

func openFile(t *testing.T, lines string) (root, path string) {
	t.Helper()
	root = t.TempDir()
	if err := Init(root); err != nil {
		t.Fatal(err)
	}
	path = filepath.Join(root, LocalDir, "a"+OpenSuffix)
	if err := os.WriteFile(path, []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
	return root, path
}

func TestSavedPositionSurvivesANewDeviceNumber(t *testing.T) {
	root, path := openFile(t, "one\ntwo\n")
	collect(t, root)

	// The saved key holds no device number.
	b, err := os.ReadFile(filepath.Join(root, StateDir, "positions.json"))
	if err != nil {
		t.Fatal(err)
	}
	var p positions
	if err := json.Unmarshal(b, &p); err != nil {
		t.Fatal(err)
	}
	_, id, _ := openForTest(t, path)
	if _, ok := p.Files[fmt.Sprintf("local.a:%d", id.Ino)]; !ok || len(p.Files) != 1 {
		t.Fatalf("saved positions = %v", p.Files)
	}

	// An earlier ynr's key, saved under the old device number, still matches.
	rekey(t, root, path)
	if got := collect(t, root); len(got) != 0 {
		t.Fatalf("read again after the device number changed: %v", got)
	}
}

// An earlier ynr's keys are looked up by inode: the file's device first, else the smallest offset
// that fits the file, and never one forgotten since.
func TestLookupOfAnEarlierKey(t *testing.T) {
	p := &positions{Files: map[string]int64{"1:7": 30, "2:7": 10, "3:7": 90, "1:77": 5, "local.a:7": 1, "x:7": 2}}
	want := func(dev uint64, off int64, found bool) {
		t.Helper()
		got, ok := p.lookup("local.b:7", identity{Dev: dev, Ino: 7}, 50)
		if got != off || ok != found {
			t.Fatalf("lookup on device %d = %d, %v; want %d, %v", dev, got, ok, off, found)
		}
	}
	want(1, 30, true)
	want(9, 10, true)
	delete(p.Files, "2:7")
	want(9, 30, true)
	delete(p.Files, "1:7")
	want(9, 0, false)
}

func TestReplacedFileIsReadFromTheStart(t *testing.T) {
	root, path := openFile(t, "one\n")
	collect(t, root)
	tmp := filepath.Join(root, "new")
	if err := os.WriteFile(tmp, []byte("new\nnewer\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, path); err != nil {
		t.Fatal(err)
	}
	if got := collect(t, root); !slices.Equal(got, []string{"new", "newer"}) {
		t.Fatalf("got %v", got)
	}
}

// A file the poll never reached keeps its position when an earlier one fails to ship.
func TestFailedPollForgetsNoPosition(t *testing.T) {
	root, _ := openFile(t, "one\n")
	collect(t, root)
	if err := os.WriteFile(filepath.Join(root, LocalDir, "0"+OpenSuffix), []byte("first\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r, err := NewReader(root, 0)
	if err != nil {
		t.Fatal(err)
	}
	down := errors.New("down")
	if err := r.Poll(context.Background(), func(Writer, []byte) error { return down }); !errors.Is(err, down) {
		t.Fatalf("Poll = %v", err)
	}
	if got := collect(t, root); !slices.Equal(got, []string{"first"}) {
		t.Fatalf("got %v", got)
	}
}
