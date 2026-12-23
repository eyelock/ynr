//go:build full

package query

import (
	"context"
	"strconv"
	"strings"

	"github.com/eyelock/ynr/internal/store"
)

// skipShipped is a store without the batches whose records were read from the spool.
type skipShipped struct {
	store.Reader
	from map[string]int64
}

func (s skipShipped) List(ctx context.Context, prefix string) ([]string, error) {
	keys, err := s.Reader.List(ctx, prefix)
	if err != nil {
		return nil, err
	}
	out := keys[:0]
	for _, k := range keys {
		if b, err := store.ParseBatch(k); err != nil || !s.read(b.Source) {
			out = append(out, k)
		}
	}
	return out, nil
}

// read reports whether a batch's source, <file>-<from>-<to>, is a part of a file that was read.
func (s skipShipped) read(source string) bool {
	rest, _, ok := cutLast(source)
	if !ok {
		return false
	}
	file, start, ok := cutLast(rest)
	if !ok {
		return false
	}
	from, err := strconv.ParseInt(start, 10, 64)
	read, known := s.from[file]
	return err == nil && known && from >= read
}

func cutLast(s string) (before, after string, ok bool) {
	i := strings.LastIndexByte(s, '-')
	if i < 0 {
		return s, "", false
	}
	return s[:i], s[i+1:], true
}
