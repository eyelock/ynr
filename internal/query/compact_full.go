//go:build full

package query

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/eyelock/ynr/internal/store"
)

// Compact compacts every closed hour in the lookback that has batches its manifest does not
// cover, and deletes what newer manifests have made redundant once it has been kept long enough.
// A new part holds the hour's previous part and its new batches, so batches can be deleted.
func Compact(ctx context.Context, r store.Reader, c Compaction, now time.Time) (compacted int, err error) {
	now = now.UTC()
	if c.CatchUp {
		if c, err = backToTheOldestNotRolledUp(ctx, r, c, now); err != nil {
			return 0, err
		}
	}
	last := now.Add(-time.Hour - c.Grace).Truncate(time.Hour) // the last hour closed for long enough
	var errs []error
	days := map[time.Time]bool{}   // days whose item index must be rewritten
	rolled := map[time.Time]bool{} // days whose rollups must be rewritten
	lookStart := now.Add(-c.Lookback).Truncate(time.Hour)
	// When the erasure list has changed, hours older than the lookback and inside the retention
	// are swept too: only an hour that holds an erased handle is compacted there.
	start, sweepDone := c.sweepStart(now)
	for _, sig := range signals {
		for t := start; !t.After(last); t = t.Add(time.Hour) {
			swept := t.Before(lookStart)
			h, err := ReadHour(ctx, r, sig.name, t)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			// An hour whose parts still hold an erased handle is compacted again, masked, and
			// what held the handle is deleted at once rather than after Keep (ADR-005).
			affected, err := holdsErased(ctx, r, h)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			if (len(h.Batches) > 0 && !swept) || affected {
				// Take the hour's lease, then read the hour again: another central may have
				// compacted it since it was listed, and one manifest per round is enough.
				var did bool
				held, err := withLease(ctx, r, LeaseKey(sig.name, t), c.Holder, c.LeaseTTL, func() time.Time { return time.Now() },
					func(ctx context.Context) error {
						cur, err := ReadHour(ctx, r, sig.name, t)
						if err != nil {
							return err
						}
						aff := false
						if affected {
							if aff, err = holdsErased(ctx, r, cur); err != nil {
								return err
							}
						}
						h, affected = cur, aff
						if (len(cur.Batches) == 0 || swept) && !aff {
							return nil
						}
						did = true
						return compactHour(ctx, r, sig, t, cur, now)
					})
				if err != nil {
					errs = append(errs, fmt.Errorf("compacting %s %s: %w", sig.name, t.Format("2006-01-02T15"), err))
					continue
				}
				if !held {
					continue // another central is compacting it
				}
				if did {
					compacted++
					if slices.Contains(indexed, sig.name) {
						days[t.Truncate(24*time.Hour)] = true
					}
					if sig.name != store.Logs {
						rolled[t.Truncate(24*time.Hour)] = true
					}
					if h, err = ReadHour(ctx, r, sig.name, t); err != nil {
						errs = append(errs, err)
						continue
					}
				}
			}
			keep := c.Keep
			if affected {
				keep = 0
			} else if swept {
				continue // outside the lookback only erasure touches an hour
			}
			errs = append(errs, prune(ctx, r, h, keep, now))
		}
	}
	// A day with compacted hours but no index, after a crash between the two, is indexed too.
	for t := now.Add(-c.Lookback).Truncate(24 * time.Hour); !t.After(last); t = t.Add(24 * time.Hour) {
		if !days[t] {
			missing, err := indexMissing(ctx, r, t)
			errs = append(errs, err)
			days[t] = missing
		}
	}
	for day, rebuild := range days {
		if rebuild {
			errs = append(errs, buildIndex(ctx, r, day))
		}
	}
	errs = append(errs, rollUp(ctx, r, c, now, rolled))
	err = errors.Join(errs...)
	if err == nil && ctx.Err() == nil {
		sweepDone()
	}
	return compacted, err
}

// rollUp writes the rollups of each closed day in the lookback whose hours were compacted in
// this pass, or that has compacted hours but no rollup, then of each closed month holding one.
func rollUp(ctx context.Context, r store.Reader, c Compaction, now time.Time, touched map[time.Time]bool) error {
	var errs []error
	months := map[time.Time]bool{}
	for d := now.Add(-c.Lookback).Truncate(24 * time.Hour); !d.Add(24 * time.Hour).Add(time.Hour + c.Grace).After(now); d = d.AddDate(0, 0, 1) {
		need, costOnly := touched[d], false
		if !need {
			have, err := exists(ctx, r, store.RollupKey(store.RollupRuns, store.Daily, d))
			if err == nil && have {
				// A day with a runs rollup and no cost rollup was rolled up by an earlier ynr. Only
				// its cost rollup is added: its runs and metrics rollups are never rewritten.
				costOnly = true
				have, err = exists(ctx, r, store.RollupKey(store.RollupCost, store.Daily, d))
			}
			if err != nil {
				errs = append(errs, err)
				continue
			}
			if !have {
				for _, sig := range []string{store.Traces, store.Metrics} {
					ks, err := r.List(ctx, "compacted/"+sig+"/"+d.Format("2006/01/02")+"/")
					errs = append(errs, err)
					need = need || len(ks) > 0
				}
			}
		}
		if need {
			roll := rollDay
			if costOnly {
				roll = backfillCost
			}
			if err := roll(ctx, r, d); err != nil {
				errs = append(errs, err)
				continue
			}
			months[time.Date(d.Year(), d.Month(), 1, 0, 0, 0, 0, time.UTC)] = true
		}
	}
	for m := range months {
		if !m.AddDate(0, 1, 0).Add(time.Hour + c.Grace).After(now) {
			errs = append(errs, rollMonth(ctx, r, m))
		}
	}
	return errors.Join(errs...)
}

// indexMissing reports whether a day has compacted hours but no item index.
func indexMissing(ctx context.Context, r store.Reader, day time.Time) (bool, error) {
	key := store.IndexKey(day)
	keys, err := r.List(ctx, key[:strings.LastIndexByte(key, '/')+1])
	if err != nil || slices.Contains(keys, key) {
		return false, err
	}
	for _, sig := range indexed {
		ks, err := r.List(ctx, "compacted/"+sig+"/"+day.Format("2006/01/02")+"/")
		if err != nil {
			return false, err
		}
		if len(ks) > 0 {
			return true, nil
		}
	}
	return false, nil
}

func compactHour(ctx context.Context, r store.Reader, sig signal, hour time.Time, h *Hour, now time.Time) error {
	// The next number is one past every part and manifest in the hour, not just the latest
	// manifest's: a part left without its manifest by a crash would otherwise be chosen again,
	// and the create-only Put would fail on it forever. The orphan is then superseded and pruned.
	n := 1
	for _, k := range h.All {
		if m, _, err := store.ParseCompacted(k); err == nil && m >= n {
			n = m + 1
		}
	}
	var covered []string
	var parts []string
	if h.Manifest != nil {
		covered = append(covered, h.Manifest.Batches...)
		var err error
		if parts, err = local(ctx, r, h.Parts); err != nil {
			return err
		}
	}
	batches, err := local(ctx, r, h.Batches)
	if err != nil {
		return err
	}
	partKey := store.PartKey(sig.name, hour, n)

	tmp, err := os.MkdirTemp("", "ynr-compact-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	out := filepath.Join(tmp, "part.parquet")

	db, err := sql.Open("duckdb", "")
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	setup := macroSQL() + batchSQL(map[string][]string{sig.name: batches}) +
		combinedSQL(map[string][]string{sig.name: parts})
	if _, err := db.ExecContext(ctx, setup); err != nil {
		return err
	}
	// The part keeps each record once, ordered by time, and names itself as every record's file.
	copySQL := fmt.Sprintf("COPY (SELECT * REPLACE (%s AS file) FROM %s ORDER BY time, record_id) TO %s (FORMAT parquet, COMPRESSION zstd, "+schemaKV+")",
		literal(partKey), sig.table, literal(out))
	if _, err := db.ExecContext(ctx, copySQL); err != nil {
		return err
	}
	var records int64
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM "+parquet([]string{out})).Scan(&records); err != nil {
		return err
	}
	data, err := os.ReadFile(out)
	if err != nil {
		return err
	}
	if err := r.Put(ctx, partKey, data); err != nil {
		return err
	}
	m := Manifest{Signal: sig.name, Hour: hour.UTC(), N: n, Parts: []string{partKey},
		Batches: append(covered, h.Batches...), Records: records, Compacted: now}
	slices.Sort(m.Batches)
	m.Batches = slices.Compact(m.Batches)
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	// The manifest last: until it lands, readers read the batches, and the part is unused.
	return r.Put(ctx, store.ManifestKey(sig.name, hour, n), append(b, '\n'))
}

// holdsErased reports whether an hour's compacted parts hold a handle on the erasure list.
func holdsErased(ctx context.Context, r store.Reader, h *Hour) (bool, error) {
	if h.Manifest == nil || len(Erasure()) == 0 {
		return false, nil
	}
	locs, err := local(ctx, r, h.Parts)
	if err != nil {
		return false, err
	}
	db, err := sql.Open("duckdb", "")
	if err != nil {
		return false, err
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(ctx, macroSQL()); err != nil {
		return false, err
	}
	var n int64
	err = db.QueryRowContext(ctx, `SELECT count(*) FROM `+parquet(locs)+`
WHERE erased(actor) OR len(list_filter(resource || attributes, lambda a: a.k = 'user.name' AND erased(a.v))) > 0`).Scan(&n)
	return n > 0, err
}

// prune deletes, once the latest manifest is older than keep, the batches it covers and the
// parts and manifests it supersedes.
func prune(ctx context.Context, r store.Reader, h *Hour, keep time.Duration, now time.Time) error {
	if h.Manifest == nil || now.Sub(h.Manifest.Compacted) < keep {
		return nil
	}
	latest := map[string]bool{store.ManifestKey(h.Manifest.Signal, h.Manifest.Hour, h.Manifest.N): true}
	for _, p := range h.Manifest.Parts {
		latest[p] = true
	}
	var errs []error
	for _, k := range h.Covered {
		errs = append(errs, r.Delete(ctx, k))
	}
	for _, k := range h.All {
		if !latest[k] {
			errs = append(errs, r.Delete(ctx, k))
		}
	}
	return errors.Join(errs...)
}

// erasureSum names the current erasure list, whatever its order.
func erasureSum() string {
	h := Erasure()
	slices.Sort(h)
	return strings.Join(slices.Compact(h), "\n")
}

// sweepStart is the first hour Compact visits: the start of the lookback, or the start of the
// retention when the erasure list is not empty and has changed since the last sweep. done records
// the sweep, once the pass succeeded.
func (c Compaction) sweepStart(now time.Time) (start time.Time, done func()) {
	start = now.Add(-c.Lookback).Truncate(time.Hour)
	sum := erasureSum()
	if sum == "" || c.Retention <= c.Lookback {
		return start, func() {}
	}
	if c.Swept != nil && c.Swept.Is(sum) {
		return start, func() {}
	}
	start = now.Add(-c.Retention).Truncate(time.Hour)
	return start, func() {
		if c.Swept != nil {
			c.Swept.Set(sum)
		}
	}
}
