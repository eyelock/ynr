//go:build full

package query

import (
	"context"
	"strings"
	"time"

	"github.com/eyelock/ynr/internal/store"
)

// backToTheOldestNotRolledUp widens c's lookback to every batch the store holds, and to every
// compacted hour of a day with no rollup. ynr may not have run for longer than the lookback, and
// what is older must be rolled up before retention deletes it. An earlier run may have compacted a
// day before it closed, leaving no batch and no rollup.
func backToTheOldestNotRolledUp(ctx context.Context, r store.Reader, c Compaction, now time.Time) (Compaction, error) {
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
