package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/eyelock/ynr/internal/collector"
	"github.com/eyelock/ynr/internal/query"
	"github.com/eyelock/ynr/internal/store"
)

// serveOnce is ynr serve --once: one shipment of the whole spool, the spool cap, and one pass of
// what serve does to its store. The caller holds the spool's lock.
func serveOnce(ctx context.Context, s collector.Settings, c query.Compaction, p store.Retention, stderr io.Writer) int {
	n, err := collector.RunOnce(ctx, s)
	_, _ = fmt.Fprintf(stderr, "ynr: once: read %d lines, deleted %d shipped files, evicted %d unshipped files (%d bytes)\n",
		n.Lines, n.Deleted, n.Evicted, n.EvictedBytes)
	code := ExitOK
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "ynr: not everything was shipped; the spool keeps the rest: %v\n", err)
		code = ExitAdapter
	}
	if s.Store == "" || ctx.Err() != nil {
		return code
	}
	r, err := store.OpenReader(s.Store)
	if err != nil {
		return code // a store that can only be written to is left to whoever reads it
	}
	// Compaction goes first: it makes the rollups that outlive the records retention deletes, so
	// if it fails, nothing is deleted.
	now := time.Now()
	c, err = backToTheOldestNotRolledUp(ctx, r, c, now)
	if err == nil {
		_, err = query.Compact(ctx, r, c, now)
	}
	if err != nil && !errors.Is(err, query.ErrSlim) {
		_, _ = fmt.Fprintf(stderr, "ynr: compaction: %v\n", err)
		return ExitAdapter
	}
	if _, err := store.Retain(ctx, r, p, now); err != nil {
		_, _ = fmt.Fprintf(stderr, "ynr: retention: %v\n", err)
		return ExitAdapter
	}
	return code
}

// backToTheOldestNotRolledUp widens c's lookback to every batch the store holds, and to every
// compacted hour of a day with no rollup. --once may not have run for longer than the lookback, and
// what is older must be rolled up before retention deletes it. An earlier run may have compacted a
// day before it closed, leaving no batch and no rollup.
func backToTheOldestNotRolledUp(ctx context.Context, r store.Reader, c query.Compaction, now time.Time) (query.Compaction, error) {
	rolled := map[string]bool{}
	for _, kind := range []string{store.RollupRuns, store.RollupCost} {
		keys, err := r.List(ctx, "rollups/"+kind+"/daily/")
		if err != nil {
			return c, err
		}
		for _, k := range keys {
			rolled[k] = true
		}
	}
	// Logs have no rollup, so only their batches count.
	for _, prefix := range []string{
		store.Traces + "/", store.Logs + "/", store.Metrics + "/",
		"compacted/" + store.Traces + "/", "compacted/" + store.Metrics + "/",
	} {
		keys, err := r.List(ctx, prefix)
		if err != nil {
			return c, err
		}
		for _, k := range keys {
			from, _, _, ok := store.Span(k)
			if !ok {
				continue
			}
			if strings.HasPrefix(k, "compacted/") &&
				rolled[store.RollupKey(store.RollupRuns, store.Daily, from)] &&
				rolled[store.RollupKey(store.RollupCost, store.Daily, from)] {
				continue
			}
			c.Lookback = max(c.Lookback, now.Sub(from))
		}
	}
	return c, nil
}
