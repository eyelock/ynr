package spool

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// ErrMalformed is returned by a Handler for a line it cannot parse; the line is skipped and
// counted.
var ErrMalformed = errors.New("spool: malformed line")

// Handler is given each complete line in a writer folder, in order. It returns nil once the line
// is handed on, ErrMalformed to skip it, or any other error to stop: the line and everything
// after it is read again on the next poll.
type Handler func(w Writer, line []byte) error

// DefaultMaxLine bounds a line's length; longer lines are skipped and counted.
const DefaultMaxLine = 4 << 20

// Suffixes of spool files: an open file is renamed to the closed suffix when its writer closes it
// (ADR-004).
const (
	OpenSuffix   = ".open.jsonl"
	ClosedSuffix = ".jsonl"
)

// DefaultRunBudget is how many bytes are read from a run folder when its manifest names no budget:
// ynf's default run quota (ADR-003).
const DefaultRunBudget = 64 << 20

// Reader reads a spool root.
type Reader struct {
	Root     string
	MaxLine  int
	Counters *Counters
	// RunUser returns the user a run writes as, from its manifest, which ynf writes out of the
	// run's reach. A run in an image writes as the image's user, not the folder's owner, so its
	// files are accepted from that user too. Nil, or false, accepts only the folder's owner.
	RunUser func(w Writer) (uid uint32, ok bool)
	// RunBudget returns how many bytes may be read from a run's folder (ADR-003). Past it the
	// reader stops reading that folder, counts it in Counters.OverBudget, and OverBudget(w) is
	// true, so the handler can mark the records still shipped. Nil means no limit. A budget
	// counts bytes read since the reader started.
	RunBudget func(w Writer) int64

	// Ship, when set, makes the reader batch (ADR-005): a file is read only once it is due,
	// and after its new lines have gone to the handler, Ship is called with the file's source
	// name and the byte range read. The position is committed only if Ship succeeds, so a batch
	// is never lost between reading and shipping. Without Ship every poll reads everything new.
	Ship func(w Writer, source string, from, to int64) error
	// ShipAge and ShipBytes say when a file is due: once its unshipped bytes are ShipAge old or
	// reach ShipBytes. A closed file is always due.
	ShipAge   time.Duration
	ShipBytes int64
	// Force makes every file due, for the final flush on shutdown.
	Force bool

	pos     *positions
	used    map[string]int64     // bytes read from each run folder
	over    map[string]bool      // run folders cut off for exceeding their budget
	pending map[string]time.Time // when each file's unshipped bytes were first seen
	now     func() time.Time

	// A follower (NewFollower) only watches: it keeps positions in memory, never deletes, and
	// on its first poll starts at the end of each file unless fromStart.
	follow, fromStart, primed bool
	// A snapshot (NewSnapshot) is a follower that reads once. It skips files last written before
	// notBefore, keeps to the runs' budgets, and tells taken where it started in each file it read.
	snapshot  bool
	notBefore time.Time
	taken     func(source string, from int64)
}

// NewFollower opens a spool root to watch, for ynr tail: the same hostile-input rules as the
// reader that ships, but nothing is committed or deleted, so it never disturbs ynr serve. A
// closed file that ynr serve deletes before the follower reaches its end is missed: a follower
// is a live view, not a record.
func NewFollower(root string, maxLine int, fromStart bool) (*Reader, error) {
	if _, _, err := dirOwnerAndDev(root); err != nil {
		return nil, err
	}
	if maxLine <= 0 {
		maxLine = DefaultMaxLine
	}
	return &Reader{Root: root, MaxLine: maxLine, Counters: &Counters{}, pos: &positions{Files: map[string]int64{}},
		pending: map[string]time.Time{}, now: time.Now, follow: true, fromStart: fromStart}, nil
}

// NewSnapshot opens a spool root to read once what ynr serve has not shipped yet, for a query made
// without it. Like a follower it commits and deletes nothing. It starts each file where the
// shipping reader last committed, and skips a file last written before notBefore. RunUser and
// RunBudget apply as they do to the shipping reader. taken is told each file it took lines from,
// by its Source name, and the offset it started at.
func NewSnapshot(root string, maxLine int, notBefore time.Time, taken func(source string, from int64)) (*Reader, error) {
	r, err := NewFollower(root, maxLine, true)
	if err != nil {
		return nil, err
	}
	pos, err := loadPositions(root)
	if err != nil {
		return nil, err
	}
	pos.path = "" // never saved
	r.pos, r.snapshot, r.notBefore, r.taken = pos, true, notBefore, taken
	r.used, r.over = map[string]int64{}, map[string]bool{}
	return r, nil
}

// Init creates a spool root with its state folder and the laptop's local writer folder.
func Init(root string) error {
	if err := os.MkdirAll(root, 0o755); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(root, StateDir), 0o700); err != nil {
		return err
	}
	return os.MkdirAll(filepath.Join(root, LocalDir), 0o700)
}

// NewReader opens an existing spool root.
func NewReader(root string, maxLine int) (*Reader, error) {
	if _, _, err := dirOwnerAndDev(root); err != nil {
		return nil, err
	}
	pos, err := loadPositions(root)
	if err != nil {
		return nil, err
	}
	if maxLine <= 0 {
		maxLine = DefaultMaxLine
	}
	return &Reader{Root: root, MaxLine: maxLine, Counters: &Counters{}, pos: pos, used: map[string]int64{}, over: map[string]bool{}, pending: map[string]time.Time{}, now: time.Now}, nil
}

// Poll reads every writer folder once, handing each new complete line to h. A file's position
// is committed only after h has accepted its lines, and a closed file is deleted only once
// everything in it is committed, so a crash re-reads rather than loses (shipping is at least
// once, ADR-004). An open file that AbandonedAfter has made abandoned counts as closed.
func (r *Reader) Poll(ctx context.Context, h Handler) (err error) {
	writers, err := Writers(r.Root, r.Counters)
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	defer func() {
		r.primed = true
		// A poll that stopped early has not seen every file, so it forgets none.
		if err == nil {
			r.pos.prune(seen)
			for k := range r.pending {
				if !seen[k] {
					delete(r.pending, k)
				}
			}
		}
		_ = r.pos.save()
	}()
	for _, w := range writers {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := r.pollWriter(ctx, w, h, seen); err != nil {
			return err
		}
	}
	return nil
}

func (r *Reader) pollWriter(ctx context.Context, w Writer, h Handler, seen map[string]bool) error {
	owner, dev, err := dirOwnerAndDev(w.Dir)
	if err != nil {
		if errors.Is(err, ErrRejected) {
			r.Counters.Rejected.Add(1)
			return nil
		}
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	// A writer folder may be its own volume, such as a run's size-limited one: each file is
	// checked against its folder's device, and nlink == 1 already refuses hard links.
	owners := []uint32{owner}
	if w.Class == Run && r.RunUser != nil {
		if uid, ok := r.RunUser(w); ok && uid != owner {
			owners = append(owners, uid)
		}
	}
	entries, err := os.ReadDir(w.Dir)
	if err != nil {
		return err
	}
	var names []string
	for _, e := range entries {
		n := e.Name()
		if n == RelayLockName || n == RelayAttrsName || n == RelayAttrsName+".tmp" {
			continue // a standing relay's record of itself, not a spool file
		}
		if trimRecordName(n) {
			continue // the exporters' record of what they removed
		}
		if !strings.HasSuffix(n, ClosedSuffix) {
			r.Counters.Ignored.Add(1)
			continue
		}
		if !e.Type().IsRegular() {
			r.Counters.Rejected.Add(1)
			continue
		}
		if r.snapshot {
			if fi, err := e.Info(); err == nil && fi.ModTime().Before(r.notBefore) {
				continue
			}
		}
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := r.pollFile(w, filepath.Join(w.Dir, n), owners, dev, h, seen); err != nil {
			return err
		}
	}
	return nil
}

// trimRecordName reports whether n is a file the spool exporters keep about their own clean-up:
// .<service>.trim, what was removed, .<service>.trim-at, when a pass last started, and
// .<service>.trim-rm-<id>, a file in the instant it is removed (ADR-004).
func trimRecordName(n string) bool {
	return strings.HasPrefix(n, ".") && (strings.HasSuffix(n, ".trim") || strings.HasSuffix(n, ".trim-at") || strings.Contains(n, ".trim-rm-"))
}

// OverBudget reports whether the run's folder is, or is about to be, cut off for exceeding its
// budget. The handler asks it for each line, so the lines read before the cut carry the warning.
func (r *Reader) OverBudget(w Writer) bool { return r.over[w.Rel] }

// budgetLeft returns how many more bytes may be read from a run's folder, and whether a budget
// applies.
func (r *Reader) budgetLeft(w Writer) (int64, bool) {
	if r.RunBudget == nil || w.Class != Run || (r.follow && !r.snapshot) {
		return 0, false
	}
	return max(r.RunBudget(w)-r.used[w.Rel], 0), true
}

func (r *Reader) cutOff(w Writer) {
	if !r.over[w.Rel] {
		r.over[w.Rel] = true
		r.Counters.OverBudget.Add(1)
	}
}

func (r *Reader) pollFile(w Writer, path string, owners []uint32, dev uint64, h Handler, seen map[string]bool) error {
	f, id, size, err := openSafe(path, owners, dev)
	if err != nil {
		if errors.Is(err, ErrRejected) {
			r.Counters.Rejected.Add(1)
			return nil
		}
		if errors.Is(err, os.ErrNotExist) {
			// Closed since it was listed: a snapshot has no next poll to find it in.
			if name, open := strings.CutSuffix(path, OpenSuffix); open && r.snapshot {
				return r.pollFile(w, name+ClosedSuffix, owners, dev, h, seen)
			}
			return nil
		}
		return err
	}
	defer func() { _ = f.Close() }()
	key := positionKey(Source(w, path), id)
	seen[key] = true
	offset, known := r.pos.lookup(key, id, size)
	if r.follow && !known && !r.primed && !r.fromStart {
		offset = size // a follower starts at the end of what was there before it
	}
	if offset > size {
		offset = 0 // replaced or truncated: start again
	}
	closed := !strings.HasSuffix(path, OpenSuffix)
	abandoned := false
	if !closed && !r.follow {
		fi, err := f.Stat()
		if err != nil {
			return err
		}
		abandoned = r.abandoned(w, path, fi.ModTime())
	}
	if known {
		r.pos.Files[key] = offset // an entry under an earlier key moves to this one
	}
	if r.Ship != nil && !r.due(key, size-offset, closed || abandoned) {
		return nil
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return err
	}
	// Whole lines are read while they fit the run's budget; the rest stays unread in the file.
	limit, cut := size-offset, false
	if left, ok := r.budgetLeft(w); ok && limit > left {
		limit, cut = left, true
		r.cutOff(w)
	}
	consumed, handErr := r.readLines(w, bufio.NewReaderSize(io.LimitReader(f, limit), 64<<10), h)
	if r.snapshot && consumed > 0 {
		r.taken(Source(w, path), offset)
	}
	if w.Class == Run && (!r.follow || r.snapshot) {
		r.used[w.Rel] += consumed
	}
	if r.Ship != nil && consumed > 0 {
		if err := r.Ship(w, Source(w, path), offset, offset+consumed); err != nil {
			return fmt.Errorf("%s: shipping: %w", w.Rel, err)
		}
	}
	delete(r.pending, key)
	committed := offset + consumed
	if cut {
		// Never deleted or counted malformed: it is left for ynf's run capture.
		r.pos.Files[key] = committed
		if err := r.pos.save(); err != nil {
			return err
		}
		return handErr
	}
	// An abandoned file counts as closed, unless it was written to while it was being read.
	closed = closed || (abandoned && handErr == nil && r.stillAbandoned(w, path, size))
	if handErr == nil && closed && committed < size {
		// A closed file ending without a newline: the remainder can never become a line.
		r.Counters.Malformed.Add(1)
		committed = size
	}
	if handErr == nil && closed && committed == size && !r.follow {
		delete(r.pos.Files, key)
		delete(seen, key)
		if err := os.Remove(path); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil // already gone: not this reader's removal to count
			}
			return err
		}
		r.Counters.Deleted.Add(1)
		return nil
	}
	r.pos.Files[key] = committed
	if err := r.pos.save(); err != nil {
		return err
	}
	return handErr
}

// readLines hands each complete line to h and returns how many bytes were consumed: only whole
// lines count, so a trailing partial line is read again on the next poll. The line passed to h is
// only valid during the call.
func (r *Reader) readLines(w Writer, br *bufio.Reader, h Handler) (int64, error) {
	var consumed, pending int64
	var buf []byte
	oversized := false
	reset := func() { buf, pending, oversized = buf[:0], 0, false }
	for {
		chunk, err := br.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			pending += int64(len(chunk))
			if !oversized && len(buf)+len(chunk) <= r.MaxLine+1 {
				buf = append(buf, chunk...)
			} else {
				oversized, buf = true, buf[:0]
			}
			continue
		}
		if errors.Is(err, io.EOF) {
			return consumed, nil
		}
		if err != nil {
			return consumed, err
		}
		total := pending + int64(len(chunk))
		if oversized || len(buf)+len(chunk)-1 > r.MaxLine {
			r.Counters.Oversized.Add(1)
			consumed += total
			reset()
			continue
		}
		line := append(buf, chunk...)
		line = line[:len(line)-1]
		if n := len(line); n > 0 && line[n-1] == '\r' {
			line = line[:n-1]
		}
		if len(bytes.TrimSpace(line)) == 0 {
			consumed += total
			reset()
			continue
		}
		switch herr := h(w, line); {
		case herr == nil:
			r.Counters.Lines.Add(1)
		case errors.Is(herr, ErrMalformed):
			r.Counters.Malformed.Add(1)
		default:
			return consumed, fmt.Errorf("%s: %w", w.Rel, herr)
		}
		consumed += total
		reset()
	}
}

// due reports whether a file's unshipped bytes should be read and shipped now.
func (r *Reader) due(key string, unshipped int64, closed bool) bool {
	if r.Force || closed || unshipped <= 0 || (r.ShipBytes > 0 && unshipped >= r.ShipBytes) {
		return true
	}
	first, ok := r.pending[key]
	if !ok {
		r.pending[key] = r.now()
		return r.ShipAge <= 0
	}
	return r.now().Sub(first) >= r.ShipAge
}

// Source names a spool file in batch keys: its writer folder and its name without the suffix,
// the same whether the file is still open or closed.
func Source(w Writer, path string) string {
	base := filepath.Base(path)
	base = strings.TrimSuffix(base, OpenSuffix)
	base = strings.TrimSuffix(base, ClosedSuffix)
	return strings.ReplaceAll(w.Rel, "/", ".") + "." + base
}
