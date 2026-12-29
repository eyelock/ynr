//go:build unix

package spoolexporter

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	testUUID = "3f2c1b9a-7d4e-4c1b-9a2f-0123456789ab"
	testULID = "01JF8ZK3M5Q7R9S1T2V3W4X5Y6"
	testHex  = "0123456789abcdef"
)

var line40 = []byte(strings.Repeat("x", 39) + "\n")

func spoolDir(t *testing.T, path ...string) string {
	t.Helper()
	dir := filepath.Join(append([]string{t.TempDir()}, path...)...)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

// put writes a file of size bytes, last written age ago.
func put(t *testing.T, dir, name string, size int64, age time.Duration) string {
	t.Helper()
	p := filepath.Join(dir, name)
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(size); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	mod := time.Now().Add(-age)
	if err := os.Chtimes(p, mod, mod); err != nil {
		t.Fatal(err)
	}
	return p
}

// old is the name of a closed file of service, numbered n.
func old(service, id string, n int) string { return fmt.Sprintf("%s-%s-%06d.jsonl", service, id, n) }

func exists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

// matching counts the service's spool files in dir and their bytes.
func matching(t *testing.T, dir, service string) (int, int64) {
	t.Helper()
	re := servicePattern(service)
	var files int
	var total int64
	for _, n := range spoolFiles(t, dir) {
		if !re.MatchString(n) {
			continue
		}
		fi, err := os.Lstat(filepath.Join(dir, n))
		if err != nil {
			t.Fatal(err)
		}
		files++
		total += fi.Size()
	}
	return files, total
}

// removedRecords reads .<service>.trim as a reader does: the last line of each
// pass, added up.
func removedRecords(t *testing.T, dir, service string) (passes, files int, size int64, through string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "."+service+".trim"))
	if os.IsNotExist(err) {
		return 0, 0, 0, ""
	}
	if err != nil {
		t.Fatal(err)
	}
	last := map[string]trimRecord{}
	for _, l := range bytes.Split(bytes.TrimSpace(data), []byte("\n")) {
		var r trimRecord
		if err := json.Unmarshal(l, &r); err != nil || r.Pass == "" || r.At == "" {
			t.Fatalf("bad record %q: %v", l, err)
		}
		last[r.Pass] = r
	}
	for _, r := range last {
		files += r.Files
		size += r.Bytes
		through = max(through, r.Through)
	}
	return len(last), files, size, through
}

func writeAndClose(dir, service string, lim trimLimits) *Writer {
	w := NewWriter(Options{Dir: dir, Service: service, InstanceID: testUUID})
	w.limits = lim
	w.writeLine(line40, 1)
	w.Close()
	return w
}

func limits(bytes int64, files int) trimLimits {
	return trimLimits{bytes, files, time.Minute, time.Minute}
}

func TestTrim_Folders(t *testing.T) {
	for _, tt := range []struct {
		path []string
		want bool
	}{
		{[]string{"spool", "local"}, true},
		{[]string{"spool", "factory"}, true},
		{[]string{"spool", "runs", "local"}, false},
		{[]string{"spool", "services", "factory"}, false},
		{[]string{"spool", "runs", "01J9"}, false},
		{[]string{"ynr", "spool"}, false},
	} {
		dir := spoolDir(t, tt.path...)
		p := put(t, dir, old("ynm", testUUID, 90), 100, time.Hour)
		w := writeAndClose(dir, "ynm", limits(10, 100))
		if got := !exists(p); got != tt.want {
			t.Errorf("%v: trimmed = %v, want %v", tt.path, got, tt.want)
		}
		if st := w.Stats(); st != (Stats{}) {
			t.Errorf("%v: stats = %+v", tt.path, st)
		}
	}
}

func TestTrim_WhichFiles(t *testing.T) {
	dir := spoolDir(t, "local")
	day := 24 * time.Hour
	remove := []string{
		put(t, dir, old("ynr", testUUID, 90), 100, time.Hour),
		put(t, dir, old("ynr", testULID, 1), 100, time.Hour),
		put(t, dir, old("ynr", "4182", 1), 100, time.Hour),
		put(t, dir, old("ynr", testHex, 1), 100, time.Hour),
		put(t, dir, "ynr-"+testHex+"-000002.open.jsonl", 100, 8*day),
	}
	keep := []string{
		put(t, dir, old("ynr-relay", "123", 1), 100, time.Hour), // another service
		put(t, dir, old("ynm", testUUID, 1), 100, time.Hour),
		put(t, dir, old("ynr", "my-host", 1), 100, time.Hour), // another id shape
		put(t, dir, old("ynr", "abc123", 1), 100, time.Hour),
		put(t, dir, "ynr-"+testHex+"-000003.open.jsonl", 100, 6*day),
	}
	linked := put(t, dir, old("ynr", testUUID, 92), 100, time.Hour)
	if err := os.Link(linked, filepath.Join(t.TempDir(), "second")); err != nil {
		t.Fatal(err)
	}
	target := put(t, t.TempDir(), "target", 100, time.Hour)
	link := filepath.Join(dir, old("ynr", testUUID, 93))
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	writeAndClose(dir, "ynr", limits(10, 100))
	for _, p := range remove {
		if exists(p) {
			t.Errorf("%s was kept", filepath.Base(p))
		}
	}
	for _, p := range append(keep, linked, link, target) {
		if !exists(p) {
			t.Errorf("%s was removed", filepath.Base(p))
		}
	}
}

func TestTrim_OldestDownToNineTenthsAndCounted(t *testing.T) {
	for _, tt := range []struct {
		name string
		lim  trimLimits
		left int // of the 20 old files; the writer's own 40-byte file stays too
	}{
		{"over the bytes", limits(1040, 1000), 8}, // 936 = 40 + 8*100
		{"over the files", limits(1<<20, 10), 8},  // 9 files
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := spoolDir(t, "local")
			var paths []string
			for i := range 20 {
				paths = append(paths, put(t, dir, old("ynm", testUUID, i+10), 100, time.Duration(40-i)*time.Hour))
			}
			newestRemoved, err := os.Lstat(paths[19-tt.left])
			if err != nil {
				t.Fatal(err)
			}
			writeAndClose(dir, "ynm", tt.lim)
			for i, p := range paths {
				if got, want := exists(p), i >= 20-tt.left; got != want {
					t.Errorf("file %d kept = %v, want %v", i, got, want)
				}
			}
			passes, files, size, through := removedRecords(t, dir, "ynm")
			want := 20 - tt.left
			if passes != 1 || files != want || size != int64(want)*100 {
				t.Errorf("recorded %d passes, %d files, %d bytes; want 1, %d, %d", passes, files, size, want, want*100)
			}
			if got := newestRemoved.ModTime().UTC().Format(time.RFC3339Nano); through != got {
				t.Errorf("through = %s, want %s", through, got)
			}
		})
	}
}

// A pass runs at most once an hour for a service; a long-lived writer runs one
// after a write once the hour has passed.
func TestTrim_Hourly(t *testing.T) {
	dir := spoolDir(t, "local")
	now := time.Now()
	w := NewWriter(Options{Dir: dir, Service: "ynm", InstanceID: testUUID})
	w.limits, w.now = limits(100, 100), func() time.Time { return now }
	w.writeLine(line40, 1) // the first pass, with nothing to do
	p := put(t, dir, old("ynm", testUUID, 90), 500, time.Hour)
	now = now.Add(59 * time.Minute)
	w.writeLine(line40, 1)
	writeAndClose(dir, "ynm", limits(100, 100))
	if !exists(p) {
		t.Fatal("removed within the hour")
	}
	now = now.Add(2 * time.Minute)
	w.writeLine(line40, 1)
	if exists(p) {
		t.Error("kept after the hour")
	}
	w.Close()
}

// Each service has its own hour.
func TestTrim_HourIsPerService(t *testing.T) {
	dir := spoolDir(t, "local")
	writeAndClose(dir, "ynm", limits(100, 100))
	p := put(t, dir, old("ynh", testUUID, 90), 500, time.Hour)
	writeAndClose(dir, "ynh", limits(100, 100))
	if exists(p) {
		t.Error("ynh waited for ynm's hour")
	}
}

func TestTrim_TimeLimits(t *testing.T) {
	t.Run("removal cut short records the truth and sets the time back", func(t *testing.T) {
		dir := spoolDir(t, "local")
		for i := range 5 {
			put(t, dir, old("ynm", testUUID, i+10), 100, time.Hour)
		}
		writeAndClose(dir, "ynm", trimLimits{100, 100, time.Minute, 0})
		passes, files, size, _ := removedRecords(t, dir, "ynm")
		if passes != 1 || files != 0 || size != 0 {
			t.Errorf("recorded %d passes, %d files, %d bytes; want one pass corrected to nothing", passes, files, size)
		}
		if n, _ := matching(t, dir, "ynm"); n != 6 {
			t.Errorf("files = %d, want all 6", n)
		}
		// Nothing was removed, so the pass waits its hour.
		if age := markerAge(t, dir, "ynm"); age > time.Minute {
			t.Errorf("trim time is %v old, want now", age)
		}
	})
	for _, tt := range []struct {
		name  string
		bytes int64 // the limit
		goOn  bool
	}{
		{"listing cut short, already over", 100, true},
		{"listing cut short, not over in what was seen", 1 << 30, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := spoolDir(t, "local")
			for i := range listBatch + 100 {
				put(t, dir, old("ynm", testUUID, i+10), 10, time.Hour)
			}
			// One process runs one pass: its later writes and Close leave the
			// rest to the next one.
			w := NewWriter(Options{Dir: dir, Service: "ynm", InstanceID: testUUID})
			w.limits = trimLimits{tt.bytes, 1 << 20, 0, time.Minute}
			w.writeLine(line40, 1)
			w.writeLine(line40, 1)
			w.Close()
			_, files, _, _ := removedRecords(t, dir, "ynm")
			if (files > 0) != tt.goOn || files > listBatch {
				t.Errorf("removed %d files", files)
			}
			if old := markerAge(t, dir, "ynm") >= time.Hour; old != tt.goOn {
				t.Errorf("time set back = %v, want %v", old, tt.goOn)
			}
			if tt.goOn {
				writeAndClose(dir, "ynm", trimLimits{tt.bytes, 1 << 20, time.Minute, time.Minute})
				if passes, _, _, _ := removedRecords(t, dir, "ynm"); passes != 2 {
					t.Errorf("%d passes, want the next process to go on", passes)
				}
			}
		})
	}
}

// A machine too slow to look at more than one batch of files, or to remove any,
// still gets a folder under its file limit, in a set number of passes.
func TestTrim_SlowMachineKeepsTheFileLimit(t *testing.T) {
	for name, bytes := range map[string]int64{"over files": 1 << 30, "over files and bytes": 1000} {
		t.Run(name, func(t *testing.T) {
			dir := spoolDir(t, "local")
			const files, limit = 1200, 500
			for i := range files {
				put(t, dir, old("ynm", testUUID, i+10), 10, time.Hour)
			}
			// Each pass over the file limit removes at least limit/50 files.
			passes := (files - limit + limit/50) / (limit / 50)
			for range passes {
				writeAndClose(dir, "ynm", trimLimits{bytes, limit, 0, 0})
			}
			if n, _ := matching(t, dir, "ynm"); n > limit {
				t.Errorf("%d files after %d passes, want at most %d", n, passes, limit)
			}
		})
	}
}

func markerAge(t *testing.T, dir, service string) time.Duration {
	t.Helper()
	fi, err := os.Lstat(filepath.Join(dir, "."+service+".trim-at"))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Size() != 0 {
		t.Errorf("the trim time file holds %d bytes", fi.Size())
	}
	return time.Since(fi.ModTime())
}

// A file claimed by a pass that was killed before removing it goes with the
// next listing.
func TestTrim_LeftoverClaim(t *testing.T) {
	dir := spoolDir(t, "local")
	p := put(t, dir, ".ynm.trim-rm-0123456789abcdef", 500, time.Hour)
	writeAndClose(dir, "ynm", limits(100, 100))
	if exists(p) {
		t.Error("the claimed file was left")
	}
}

// A pass killed after its record and before its removals over-reports; the
// next one adds its own, so no loss is ever hidden.
func TestTrim_KilledPass(t *testing.T) {
	dir := spoolDir(t, "local")
	p := put(t, dir, old("ynm", testUUID, 10), 500, 2*time.Hour)
	dead := NewWriter(Options{Dir: dir, Service: "ynm", InstanceID: testUUID})
	if !dead.record(passID(), 1, 500, time.Now().Add(-2*time.Hour)) {
		t.Fatal("not recorded")
	}
	writeAndClose(dir, "ynm", limits(100, 100))
	passes, files, size, _ := removedRecords(t, dir, "ynm")
	if exists(p) || passes != 2 || files != 2 || size != 1000 {
		t.Errorf("kept = %v, recorded %d passes, %d files, %d bytes", exists(p), passes, files, size)
	}
}

// Two passes at once count each removal once between them.
func TestTrim_TwoAtOnce(t *testing.T) {
	for range 20 {
		dir := spoolDir(t, "local")
		for i := range 100 {
			put(t, dir, old("ynm", testUUID, i+10), 100, time.Hour)
		}
		var wg sync.WaitGroup
		for range 2 {
			w := NewWriter(Options{Dir: dir, Service: "ynm", InstanceID: testUUID})
			w.limits = limits(1000, 1000)
			wg.Go(func() { w.trim(filepath.Join(dir, ".ynm.trim-at"), time.Now()) })
		}
		wg.Wait()
		left, _ := matching(t, dir, "ynm")
		_, files, size, _ := removedRecords(t, dir, "ynm")
		if files != 100-left || size != int64(files)*100 || left != 9 {
			t.Fatalf("left %d, recorded %d files and %d bytes", left, files, size)
		}
	}
}

func TestWriter_LiveFileRemoved(t *testing.T) {
	dir := spoolDir(t, "local")
	w := NewWriter(Options{Dir: dir, Service: "s", InstanceID: testUUID})
	w.writeLine([]byte("{\"n\":1}\n"), 1)
	first := filepath.Join(dir, "s-"+testUUID+"-000001.open.jsonl")
	if err := os.Remove(first); err != nil {
		t.Fatal(err)
	}
	w.writeLine([]byte("{\"n\":2}\n"), 1)
	w.Close()
	lines := readLines(t, dir)
	if len(lines) != 1 || lines[0]["n"] != float64(2) {
		t.Errorf("lines = %v, want the second written again into the next file", lines)
	}
	if st := w.Stats(); st != (Stats{}) {
		t.Errorf("stats = %+v", st)
	}
	if w.diskBytes != 8 {
		t.Errorf("counted %d bytes, want 8", w.diskBytes)
	}
}

// A file removed after the last write is no error at Close.
func TestWriter_RemovedBeforeClose(t *testing.T) {
	dir := spoolDir(t, "local")
	w := NewWriter(Options{Dir: dir, Service: "s", InstanceID: testUUID})
	w.writeLine(line40, 1)
	if err := os.Remove(filepath.Join(dir, "s-"+testUUID+"-000001.open.jsonl")); err != nil {
		t.Fatal(err)
	}
	w.Close()
	if st := w.Stats(); st != (Stats{}) || w.diskBytes != 0 {
		t.Errorf("stats = %+v, disk = %d", st, w.diskBytes)
	}
}

func TestWriter_AtItsCapRemovesItsOldest(t *testing.T) {
	dir := spoolDir(t, "local")
	w := NewWriter(Options{Dir: dir, Service: "s", InstanceID: testUUID, MaxFileBytes: 40, MaxBytes: 80})
	for range 5 {
		w.writeLine(line40, 1)
	}
	w.Close()
	if st := w.Stats(); st != (Stats{}) {
		t.Errorf("stats = %+v, want nothing dropped", st)
	}
	var names []string
	for _, n := range spoolFiles(t, dir) {
		if !strings.HasPrefix(n, ".") {
			names = append(names, n)
		}
	}
	want := []string{"s-" + testUUID + "-000004.jsonl", "s-" + testUUID + "-000005.jsonl"}
	if !slices.Equal(names, want) {
		t.Errorf("files = %v, want %v", names, want)
	}
	if passes, files, size, _ := removedRecords(t, dir, "s"); passes != 3 || files != 3 || size != 120 {
		t.Errorf("recorded %d passes, %d files, %d bytes; want 3, 3, 120", passes, files, size)
	}
}

// Without a record there is no removal: nothing is lost uncounted.
func TestTrim_FailsOpen(t *testing.T) {
	dir := spoolDir(t, "local")
	p := put(t, dir, old("ynm", testUUID, 10), 500, time.Hour)
	if err := os.Mkdir(filepath.Join(dir, ".ynm.trim"), 0o700); err != nil {
		t.Fatal(err)
	}
	w := writeAndClose(dir, "ynm", limits(100, 100))
	if st := w.Stats(); !exists(p) || st.Errors == 0 || st.Dropped != 0 {
		t.Errorf("kept = %v, stats = %+v", exists(p), st)
	}
}

// ynh, ynm and ynf each write many short processes into local/ with no reader
// running: each stays within its limit.
func TestTrim_ManyProcessesStayWithinTheLimit(t *testing.T) {
	dir := spoolDir(t, "local")
	lim := limits(2000, 1000)
	tools := map[string]string{"ynh": testUUID, "ynm": testUUID, "ynf": testULID}
	clock := time.Now()
	for i := range 300 {
		for service, id := range tools {
			w := NewWriter(Options{Dir: dir, Service: service, InstanceID: id[:len(id)-3] + fmt.Sprintf("%03d", i)})
			w.limits, w.now = lim, func() time.Time { return clock }
			w.writeLine(line40, 1)
			w.Close()
		}
		clock = clock.Add(5 * time.Minute)
	}
	for service := range tools {
		// The limit plus up to an hour's writing: twelve processes of 40 bytes.
		if _, total := matching(t, dir, service); total > lim.bytes+12*40 {
			t.Errorf("%s holds %d bytes, over %d", service, total, lim.bytes)
		}
		left, _ := matching(t, dir, service)
		if _, files, _, _ := removedRecords(t, dir, service); files != 300-left {
			t.Errorf("%s: %d files left, %d recorded as removed", service, left, files)
		}
	}
}

// The real limits: 256 MiB of sparse files.
func TestTrim_DefaultLimits(t *testing.T) {
	dir := spoolDir(t, "factory")
	for i := range 33 {
		put(t, dir, old("ynm", testUUID, i+10), 8<<20, time.Duration(50-i)*time.Hour)
	}
	w := NewWriter(Options{Dir: dir, Service: "ynm", InstanceID: testUUID})
	w.writeLine(line40, 1)
	w.Close()
	if _, total := matching(t, dir, "ynm"); total > DefaultMaxFolderBytes/10*9 {
		t.Errorf("holds %d bytes", total)
	}
}
