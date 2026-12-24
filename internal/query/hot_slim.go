//go:build !full

package query

import (
	"context"
	"time"

	"github.com/eyelock/ynr/internal/store"
)

// ServeHot is not available in the slim build, which has no DuckDB (ADR-001).
func ServeHot(context.Context, HotConfig) error { return ErrSlim }

// Compact needs DuckDB, which the slim build does not carry.
func Compact(context.Context, store.Reader, Compaction, time.Time) (int, error) { return 0, ErrSlim }
