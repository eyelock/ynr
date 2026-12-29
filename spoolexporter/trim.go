package spoolexporter

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// The limit on one service's files in a trimmed folder, and the rules of the
// pass that keeps to it (see "The folder limit" in the package comment).
const (
	DefaultMaxFolderBytes = 256 << 20
	DefaultMaxFolderFiles = 50_000

	trimEvery  = time.Hour
	trimAbsent = 7 * 24 * time.Hour // an open file unwritten this long was left by a killed writer
	listFor    = 300 * time.Millisecond
	removeFor  = 200 * time.Millisecond
	listBatch  = 256
)

// trimLimits bounds one pass. Tests make them small.
type trimLimits struct {
	bytes     int64
	files     int
	listFor   time.Duration
	removeFor time.Duration
}

var defaultTrimLimits = trimLimits{DefaultMaxFolderBytes, DefaultMaxFolderFiles, listFor, removeFor}

// trimmedFolder reports whether dir is one the writers keep within the limit:
// named local or factory, and not inside runs or services. No other folder is
// trimmed.
func trimmedFolder(dir string) bool {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return false
	}
	if base := filepath.Base(abs); base != "local" && base != "factory" {
		return false
	}
	parent := filepath.Base(filepath.Dir(abs))
	return parent != "runs" && parent != "services"
}

// servicePattern matches the spool files of service: <service>-<id>-<seq>,
// open or closed, where id is a UUID, a ULID, all digits, or 16 or more hex
// digits. A name with another id is left alone, so the service "ynr" never
// matches the relay's "ynr-relay-<pid>-<seq>".
func servicePattern(service string) *regexp.Regexp {
	const id = `(?:[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}` +
		`|[0-7][0-9A-HJKMNP-TV-Za-hjkmnp-tv-z]{25}` +
		`|[0-9]+` +
		`|[0-9a-fA-F]{16,})`
	return regexp.MustCompile(`^` + regexp.QuoteMeta(service) + `-` + id + `-[0-9]{6,}(?:\.open)?\.jsonl$`)
}

// trimRecord is one line of .<service>.trim. A reader takes the last line of
// each pass, adds up files and bytes, and takes the latest through.
type trimRecord struct {
	Pass  string `json:"pass"`
	At    string `json:"at"`
	Files int    `json:"files"`
	Bytes int64  `json:"bytes"`
	// Through is the modification time of the newest file removed, absent
	// when none was.
	Through string `json:"through,omitempty"`
}

// record appends one line to .<service>.trim, and reports whether it did.
func (w *Writer) record(pass string, files int, bytes int64, through time.Time) bool {
	rec := trimRecord{Pass: pass, At: w.now().UTC().Format(time.RFC3339Nano), Files: files, Bytes: bytes}
	if !through.IsZero() {
		rec.Through = through.UTC().Format(time.RFC3339Nano)
	}
	line, err := json.Marshal(rec)
	if err == nil {
		err = appendLine(filepath.Join(w.opts.Dir, "."+w.opts.Service+".trim"), append(line, '\n'))
	}
	if err != nil {
		w.errors.Add(1)
		return false
	}
	return true
}

func passID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// claimPrefix starts the name a file has for the instant it is being removed.
func (w *Writer) claimPrefix() string { return "." + w.opts.Service + ".trim-rm-" }

// remove removes path and reports whether this call removed it, and whether
// it is gone. The file is renamed first: macOS lets two removals of one file
// both succeed, but only one rename of it, so each removal is counted once.
func (w *Writer) remove(path string) (removed, gone bool) {
	claim := filepath.Join(w.opts.Dir, w.claimPrefix()+passID())
	switch err := os.Rename(path, claim); {
	case errors.Is(err, fs.ErrNotExist):
		return false, true
	case err != nil:
		w.errors.Add(1)
		return false, false
	}
	// A claim left behind here is removed by the next listing.
	if err := os.Remove(claim); err != nil && !errors.Is(err, fs.ErrNotExist) {
		w.errors.Add(1)
	}
	return true, true
}

// dropOldest removes this writer's oldest closed files, counted like any other
// removal, until n more bytes fit under its cap. w.mu is held.
func (w *Writer) dropOldest(n int64) {
	if !trimSupported || n > w.opts.MaxBytes {
		return
	}
	for w.diskBytes+n > w.opts.MaxBytes && len(w.closed) > 0 {
		c := w.closed[0]
		fi, err := os.Lstat(c.path)
		if err == nil {
			if !ownFile(fi) {
				return
			}
			pass := passID()
			if !w.record(pass, 1, fi.Size(), fi.ModTime()) {
				return
			}
			removed, gone := w.remove(c.path)
			if !removed {
				w.record(pass, 0, 0, time.Time{})
			}
			if !gone {
				return
			}
		} else if !errors.Is(err, fs.ErrNotExist) {
			w.errors.Add(1)
			return
		}
		w.diskBytes -= c.size
		w.closed = w.closed[1:]
	}
}

// trimIfDue runs a pass over the folder when the last one, by any writer of
// this service, started an hour or more ago. One Writer runs at most one an
// hour, so that a pass that set the time back leaves the rest to the next
// process. w.mu is held.
func (w *Writer) trimIfDue() {
	if !w.trimmed || !trimSupported {
		return
	}
	marker := filepath.Join(w.opts.Dir, "."+w.opts.Service+".trim-at")
	now := w.now()
	if !w.passedAt.IsZero() && now.Sub(w.passedAt) < trimEvery {
		return
	}
	fi, err := os.Lstat(marker)
	switch {
	case err == nil:
		// A time far in the future is a clock that moved, not a recent pass.
		if age := now.Sub(fi.ModTime()); !fi.Mode().IsRegular() || (age < trimEvery && age > -trimEvery) {
			return
		}
	case !errors.Is(err, fs.ErrNotExist):
		w.errors.Add(1)
		return
	}
	if di, err := os.Lstat(w.opts.Dir); err != nil || !di.IsDir() {
		return
	}
	// The time is set before the work, so others starting now leave it alone.
	if !w.setTrimTime(marker, now) {
		return
	}
	w.passedAt = now
	w.trim(marker, now)
}

func (w *Writer) setTrimTime(marker string, t time.Time) bool {
	err := createMarker(marker)
	if err == nil {
		err = os.Chtimes(marker, t, t)
	}
	if err != nil {
		w.errors.Add(1)
		return false
	}
	return true
}

type spoolFile struct {
	path string
	size int64
	mod  time.Time
}

func (f spoolFile) young(now time.Time) bool {
	return strings.HasSuffix(f.path, ".open.jsonl") && now.Sub(f.mod) < trimAbsent
}

// list returns this service's files in the folder; cut reports that it did not
// look at them all. After the listing time it stops if it has seen more files
// than the limit. If not, it reads on by name alone, which is much faster than
// looking at each file, and looks at more only when the names show the folder
// holds more files than the limit, until it has seen that many. So a slow
// machine never hides that a folder is over its file limit, over its byte limit
// or not.
func (w *Writer) list() (files []spoolFile, total int64, cut bool) {
	d, err := os.Open(w.opts.Dir)
	if err != nil {
		w.errors.Add(1)
		return nil, 0, false
	}
	defer func() { _ = d.Close() }()
	name := servicePattern(w.opts.Service)
	add := func(e fs.DirEntry) {
		fi, err := e.Info()
		if err != nil || !ownFile(fi) {
			return
		}
		files = append(files, spoolFile{filepath.Join(w.opts.Dir, e.Name()), fi.Size(), fi.ModTime()})
		total += fi.Size()
	}
	var unseen []fs.DirEntry // names read after the listing time, not looked at
	late := false
	start := time.Now()
	for {
		entries, err := d.ReadDir(listBatch)
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), w.claimPrefix()) {
				// Left by a pass killed mid-removal, which had recorded it.
				_ = os.Remove(filepath.Join(w.opts.Dir, e.Name()))
				continue
			}
			if !name.MatchString(e.Name()) {
				continue
			}
			if late {
				unseen = append(unseen, e)
			} else {
				add(e)
			}
		}
		if late && len(files)+len(unseen) > w.limits.files {
			for len(unseen) > 0 && len(files) <= w.limits.files {
				add(unseen[0])
				unseen = unseen[1:]
			}
			if len(files) > w.limits.files {
				return files, total, true
			}
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				w.errors.Add(1)
				return files, total, true
			}
			return files, total, len(unseen) > 0
		}
		if !late && time.Since(start) >= w.limits.listFor {
			// Over the byte limit is no reason to stop: the names are
			// still needed to tell whether the file limit is passed too.
			if len(files) > w.limits.files {
				return files, total, true
			}
			late = true
		}
	}
}

// trim removes this service's oldest files while it is over either limit, down
// to nine tenths of both. Every removal is recorded before it is made, so a
// pass that is killed over-reports and never hides a loss.
func (w *Writer) trim(marker string, now time.Time) {
	lim := w.limits
	files, total, cut := w.list()
	count := len(files)
	if total <= lim.bytes && count <= lim.files {
		return
	}
	slices.SortFunc(files, func(a, b spoolFile) int { return a.mod.Compare(b.mod) })
	var plan []spoolFile
	var planBytes int64
	for _, f := range files {
		if total-planBytes <= lim.bytes/10*9 && count-len(plan) <= lim.files/10*9 {
			break
		}
		if !f.young(now) {
			plan = append(plan, f)
			planBytes += f.size
		}
	}
	if len(plan) == 0 {
		return
	}
	pass := passID()
	if !w.record(pass, len(plan), planBytes, plan[len(plan)-1].mod) {
		return
	}
	var removed int
	var removedBytes int64
	var through time.Time
	// Over the file limit, a pass removes this many before the time stops it,
	// so that a slow machine still gets under the limit in a set number of
	// passes.
	atLeast := 0
	if count > lim.files {
		atLeast = lim.files / 50
	}
	start := time.Now()
	for _, f := range plan {
		if removed >= atLeast && time.Since(start) >= lim.removeFor {
			break
		}
		// Looked at again: a quiet writer may have written since.
		fi, err := os.Lstat(f.path)
		if errors.Is(err, fs.ErrNotExist) {
			total, count = total-f.size, count-1
			continue
		}
		if err != nil || !ownFile(fi) || (spoolFile{f.path, fi.Size(), fi.ModTime()}).young(now) {
			continue
		}
		ok, gone := w.remove(f.path)
		if gone {
			total, count = total-f.size, count-1
		}
		if ok {
			removed++
			removedBytes += fi.Size()
			through = fi.ModTime()
		}
	}
	if removed != len(plan) || removedBytes != planBytes {
		w.record(pass, removed, removedBytes, through)
	}
	// Still over (or not all seen): the next process goes on.
	if removed > 0 && (cut || total > lim.bytes || count > lim.files) {
		w.setTrimTime(marker, now.Add(-trimEvery))
	}
}
