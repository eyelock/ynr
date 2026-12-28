package store

import (
	"context"
	"errors"
	"slices"
	"sort"
	"strings"
	"time"
)

// Retention is how long a folder store keeps what it holds, and how big it may grow (ADR-005,
// NFR-15). Rollups are kept longer than records, so long-range views outlive the detail.
type Retention struct {
	// Records is how long batches, compacted parts and the item index are kept.
	Records time.Duration
	// Rollups is how long daily and monthly rollups are kept.
	Rollups time.Duration
	// MaxBytes caps the records' total size; the oldest are deleted first. Zero is no cap.
	MaxBytes int64
	// HoldUnrolled keeps a day's spans and metrics until the day has its rollups, so no day is
	// deleted before it is rolled up: by age, and by MaxBytes for a day that has closed. Set it
	// only where something rolls days up, which a slim build never does.
	HoldUnrolled bool
}

// LaptopRetention is NFR-15's laptop row, rolling 7 days capped at 1 GB, with ADR-005's
// 13 months of rollups.
var LaptopRetention = Retention{Records: 7 * 24 * time.Hour, Rollups: 396 * 24 * time.Hour, MaxBytes: 1 << 30}

// Retained is what one Retain pass deleted.
type Retained struct {
	ByAge, BySize int
	Bytes         int64
}

// Retain deletes what has aged out, then, while the records are over MaxBytes, the oldest
// records a whole span (an hour, or a day of the index) at a time, so an hour never keeps a
// manifest without its part. Keys of no shape it knows are left alone. It does nothing to a store
// that is not a folder: a bucket's lifecycle rules are its retention.
//
// With HoldUnrolled, MaxBytes stops at a closed day still to be rolled up rather than delete
// anything newer in its place. The day still open cannot be rolled up, so the cap applies to it.
func Retain(ctx context.Context, r Reader, p Retention, now time.Time) (Retained, error) {
	var out Retained
	if _, ok := r.(*Folder); !ok {
		return out, nil
	}
	var errs []error
	type unit struct {
		end  time.Time
		keys []string
		size int64
		held bool
	}
	var unrolled func(key string, from time.Time) bool
	if p.HoldUnrolled {
		var err error
		if unrolled, err = unrolledDays(ctx, r); err != nil {
			return out, err
		}
	}
	units := map[time.Time]*unit{}
	var total int64
	for _, prefix := range []string{Traces + "/", Logs + "/", Metrics + "/", "compacted/", "index/", "rollups/"} {
		sizes, err := r.Sizes(ctx, prefix)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for key, size := range sizes {
			from, to, rollup, ok := Span(key)
			if !ok {
				continue
			}
			keep := p.Records
			if rollup {
				keep = p.Rollups
			}
			held := !rollup && unrolled != nil && unrolled(key, from)
			if !held && keep > 0 && now.Sub(to) > keep {
				errs = append(errs, r.Delete(ctx, key))
				out.ByAge++
				out.Bytes += size
				continue
			}
			if rollup {
				continue
			}
			u := units[from]
			if u == nil {
				u = &unit{end: to}
				units[from] = u
			}
			u.keys = append(u.keys, key)
			u.size += size
			u.held = u.held || held
			total += size
		}
	}
	if p.MaxBytes > 0 && total > p.MaxBytes {
		var starts []time.Time
		for t := range units {
			starts = append(starts, t)
		}
		sort.Slice(starts, func(i, j int) bool { return starts[i].Before(starts[j]) })
		for _, t := range starts {
			if total <= p.MaxBytes {
				break
			}
			u := units[t]
			if u.held && t.Before(now.UTC().Truncate(24*time.Hour)) {
				break
			}
			for _, k := range u.keys {
				errs = append(errs, r.Delete(ctx, k))
			}
			out.BySize += len(u.keys)
			out.Bytes += u.size
			total -= u.size
		}
	}
	return out, errors.Join(errs...)
}

// unrolledDays reports which keys hold spans or metrics of a day still to be rolled up. Logs and
// the item index have no rollup, so nothing waits for them. A day has its rollups when it has
// its runs and cost rollups. The oldest day with records may have no cost rollup for good, as
// compaction writes none for a day that may have lost records, so its runs rollup is enough.
func unrolledDays(ctx context.Context, r Reader) (func(string, time.Time) bool, error) {
	signals := []string{Traces + "/", Metrics + "/", "compacted/" + Traces + "/", "compacted/" + Metrics + "/"}
	var oldest time.Time
	for _, prefix := range append(signals, Logs+"/", "compacted/"+Logs+"/") {
		keys, err := r.List(ctx, prefix)
		if err != nil {
			return nil, err
		}
		for _, k := range keys {
			if from, _, _, ok := Span(k); ok && (oldest.IsZero() || from.Before(oldest)) {
				oldest = from
			}
		}
	}
	rolled := map[string]bool{}
	for _, kind := range []string{RollupRuns, RollupCost} {
		keys, err := r.List(ctx, "rollups/"+kind+"/daily/")
		if err != nil {
			return nil, err
		}
		for _, k := range keys {
			rolled[k] = true
		}
	}
	return func(key string, from time.Time) bool {
		if !slices.ContainsFunc(signals, func(p string) bool { return strings.HasPrefix(key, p) }) {
			return false
		}
		day := from.UTC().Truncate(24 * time.Hour)
		return !rolled[RollupKey(RollupRuns, Daily, day)] ||
			(!rolled[RollupKey(RollupCost, Daily, day)] && oldest.Before(day))
	}, nil
}
