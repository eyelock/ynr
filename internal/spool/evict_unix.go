//go:build unix

package spool

import (
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
)

// Evict keeps the spool within maxBytes (ADR-004). When the store has been unreachable long
// enough for the spool to reach its cap, it deletes the oldest closed files first, and counts
// each file it removed, and its bytes, in Evicted and EvictedBytes, so an outage can never fill
// the disk and the loss is never silent. An abandoned open file (AbandonedAfter) counts as closed.
// Other open files are never evicted, since a writer may be appending to them; each writer caps
// its own. Only regular files with one link are counted or deleted, so a link planted in a writer
// folder can never make ynr delete what it points to.
func (r *Reader) Evict(maxBytes int64) error {
	if maxBytes <= 0 {
		return nil
	}
	writers, err := Writers(r.Root, r.Counters)
	if err != nil {
		return err
	}
	type file struct {
		path string
		size int64
		mod  time.Time
		w    Writer
		open bool
	}
	var closed []file
	var total int64
	for _, w := range writers {
		entries, err := os.ReadDir(w.Dir)
		if err != nil {
			continue // gone, or not readable: the reader counts what it refuses
		}
		for _, e := range entries {
			if !e.Type().IsRegular() || !strings.HasSuffix(e.Name(), ClosedSuffix) {
				continue
			}
			p := filepath.Join(w.Dir, e.Name())
			fi, err := os.Lstat(p)
			if err != nil || !fi.Mode().IsRegular() {
				continue
			}
			if st, ok := fi.Sys().(*syscall.Stat_t); !ok || st.Nlink != 1 {
				continue
			}
			total += fi.Size()
			open := strings.HasSuffix(e.Name(), OpenSuffix)
			if !open || r.abandoned(w, p, fi.ModTime()) {
				closed = append(closed, file{p, fi.Size(), fi.ModTime(), w, open})
			}
		}
	}
	if total <= maxBytes {
		return nil
	}
	sort.Slice(closed, func(i, j int) bool { return closed[i].mod.Before(closed[j].mod) })
	var errs []error
	for _, f := range closed {
		if total <= maxBytes {
			break
		}
		if f.open && !r.stillAbandoned(f.w, f.path, f.size) {
			continue
		}
		if err := os.Remove(f.path); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				total -= f.size // already gone: room made, but not by this eviction
			} else {
				errs = append(errs, err)
			}
			continue
		}
		total -= f.size
		r.Counters.Evicted.Add(1)
		r.Counters.EvictedBytes.Add(f.size)
	}
	return errors.Join(errs...)
}
