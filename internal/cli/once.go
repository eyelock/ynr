package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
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
	c, err = backToTheOldestBatch(ctx, r, c, now)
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

// backToTheOldestBatch widens c's lookback to every batch the store holds. --once may not have run
// for longer than the lookback, and what is older must be rolled up before retention deletes it.
func backToTheOldestBatch(ctx context.Context, r store.Reader, c query.Compaction, now time.Time) (query.Compaction, error) {
	for _, signal := range []string{store.Traces, store.Logs, store.Metrics} {
		keys, err := r.List(ctx, signal+"/")
		if err != nil {
			return c, err
		}
		for _, k := range keys {
			if from, _, _, ok := store.Span(k); ok {
				c.Lookback = max(c.Lookback, now.Sub(from))
			}
		}
	}
	return c, nil
}
