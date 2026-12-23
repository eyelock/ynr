package query

import (
	"context"
	"time"
)

// Unshipped is what the spool holds and nobody has shipped, read beside the store (ADR-005).
type Unshipped struct {
	// Batches are files of each signal in the shape ynr serve ships.
	Batches map[string][]string
	// From is, for each spool file read, by its source name, the offset reading started at. A
	// batch in the store from that file at or after it holds records Batches already has.
	From map[string]int64
	// Received is when the records count as received, for the rollups' days.
	Received time.Time
}

// SpoolReader reads the unshipped records of the given signals, from spool files written since the
// given time. Lines that do not hold the text mentions are left out, unless it is empty. done removes
// what it wrote, once the query has run.
type SpoolReader func(ctx context.Context, signals []string, since time.Time, mentions string) (u Unshipped, done func(), err error)
