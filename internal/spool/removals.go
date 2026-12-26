package spool

import (
	"bufio"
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

// Removal is what one tool removed from one folder to keep it within its limit, as its
// .<service>.trim file records it (ADR-004).
type Removal struct {
	Service string
	// Folder is local, factory or runs.
	Folder string
	Files  int
	Bytes  int64
	// Through is the modification time of the newest file removed; zero when none was.
	Through time.Time
}

// ynfTrim is ynf's record of the run folders it removed, kept in manifests/.
const ynfTrim = ".ynf.trim"

// maxTrimBytes is how much of the end of a trim file is read: years of one line an hour.
const maxTrimBytes = 16 << 20

// Removals reads the trim files of local/ and factory/, and ynf's in manifests/. The last line
// of each pass counts. A file the reader's rules refuse, and a line that does not parse, are
// skipped; what could be read is returned with any error.
func Removals(root string) ([]Removal, error) {
	var out []Removal
	var errs []error
	for _, folder := range []string{LocalDir, FactoryDir, ManifestsDir} {
		dir := filepath.Join(root, folder)
		owner, dev, err := dirOwnerAndDev(dir)
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, ErrRejected) {
				errs = append(errs, err)
			}
			continue
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, e := range entries {
			name := e.Name()
			service, ok := strings.CutSuffix(name, ".trim")
			service, dot := strings.CutPrefix(service, ".")
			if !ok || !dot || !ValidName(service) || (folder == ManifestsDir && name != ynfTrim) {
				continue
			}
			r, err := readTrim(filepath.Join(dir, name), owner, dev)
			if err != nil {
				if !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, ErrRejected) {
					errs = append(errs, err)
				}
				continue
			}
			r.Service, r.Folder = service, folder
			if folder == ManifestsDir {
				r.Folder = RunsDir
			}
			out = append(out, r)
		}
	}
	return out, errors.Join(errs...)
}

func readTrim(path string, owner uint32, dev uint64) (Removal, error) {
	var sum Removal
	f, _, size, err := openSafe(path, []uint32{owner}, dev)
	if err != nil {
		return sum, err
	}
	defer func() { _ = f.Close() }()
	if size > maxTrimBytes {
		if _, err := f.Seek(size-maxTrimBytes, io.SeekStart); err != nil {
			return sum, err
		}
	}
	type line struct {
		Pass    string    `json:"pass"`
		Files   int       `json:"files"`
		Bytes   int64     `json:"bytes"`
		Through time.Time `json:"through"`
	}
	passes := map[string]line{}
	s := bufio.NewScanner(io.LimitReader(f, maxTrimBytes))
	for s.Scan() {
		var l line
		if json.Unmarshal(s.Bytes(), &l) == nil && l.Pass != "" && l.Files >= 0 && l.Bytes >= 0 {
			passes[l.Pass] = l
		}
	}
	for _, l := range passes {
		sum.Files += l.Files
		sum.Bytes += l.Bytes
		if l.Through.After(sum.Through) {
			sum.Through = l.Through
		}
	}
	return sum, s.Err()
}

// Usage is what one tool's files take in one folder.
type Usage struct {
	Service, Folder string
	Files           int
	Bytes           int64
}

// spoolName is a spool file's name, <service>-<id>-<seq>, with the ids the exporters' trim knows:
// a UUID, a ULID, all digits, or 16 or more hex digits. The service is taken as short as it can be.
var spoolName = regexp.MustCompile(`^(.+?)-(?:[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}` +
	`|[0-7][0-9A-HJKMNP-TV-Za-hjkmnp-tv-z]{25}|[0-9]+|[0-9a-fA-F]{16,})-[0-9]{6,}(?:\.open)?\.jsonl$`)

// Usages counts each service's files in local/ and factory/, and everything under runs/, which
// ynf limits as one. Links are not followed.
func Usages(root string) []Usage {
	var out []Usage
	for _, folder := range []string{LocalDir, FactoryDir} {
		dir := filepath.Join(root, folder)
		if _, _, err := dirOwnerAndDev(dir); err != nil {
			continue
		}
		entries, _ := os.ReadDir(dir)
		by := map[string]*Usage{}
		for _, e := range entries {
			m := spoolName.FindStringSubmatch(e.Name())
			if m == nil || !e.Type().IsRegular() {
				continue
			}
			fi, err := e.Info()
			if err != nil {
				continue
			}
			u := by[m[1]]
			if u == nil {
				u = &Usage{Service: m[1], Folder: folder}
				by[m[1]] = u
			}
			u.Files++
			u.Bytes += fi.Size()
		}
		for _, u := range by {
			out = append(out, *u)
		}
	}
	runs := Usage{Service: "ynf", Folder: RunsDir}
	_ = filepath.WalkDir(filepath.Join(root, RunsDir), func(_ string, e fs.DirEntry, err error) error {
		if err == nil && e.Type().IsRegular() {
			if fi, err := e.Info(); err == nil {
				runs.Files++
				runs.Bytes += fi.Size()
			}
		}
		return nil
	})
	if runs.Files > 0 {
		out = append(out, runs)
	}
	slices.SortFunc(out, func(a, b Usage) int {
		if c := strings.Compare(a.Folder, b.Folder); c != 0 {
			return c
		}
		return strings.Compare(a.Service, b.Service)
	})
	return out
}

// ServedWithin reports whether a ynr serve holds root, or one ran within d of now: every poll
// rewrites positions.json.
func ServedWithin(root string, now time.Time, d time.Duration) bool {
	if info, err := Holder(root); err == nil && info != nil {
		return true
	}
	fi, err := os.Stat(filepath.Join(root, StateDir, "positions.json"))
	return err == nil && now.Sub(fi.ModTime()) <= d
}
