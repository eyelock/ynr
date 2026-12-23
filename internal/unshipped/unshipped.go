// Package unshipped reads what is in the spool and not yet in the store, for a query made without
// ynr serve (ADR-005). It writes the records as batch files of the shape ynr serve ships, stamped
// the same way, so the named queries read them as they read the store's. The spool is only read:
// no lock is taken, no position committed and no file moved or deleted.
package unshipped

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/ptrace"

	"github.com/eyelock/ynr/internal/query"
	"github.com/eyelock/ynr/internal/spool"
	"github.com/eyelock/ynr/internal/stamp"
	"github.com/eyelock/ynr/internal/store"
)

// Read writes the unshipped records of the given signals, from spool files written since the given
// time, into dir. Lines that do not hold the text mentions are left out, unless it is empty. A spool
// that does not exist yet holds nothing.
func Read(ctx context.Context, root, dir string, signals []string, since time.Time, mentions string) (query.Unshipped, error) {
	u := query.Unshipped{Batches: map[string][]string{}, From: map[string]int64{}}
	r, err := spool.NewSnapshot(root, 0, since, func(source string, from int64) { u.From[source] = from })
	if errors.Is(err, os.ErrNotExist) {
		return u, nil
	}
	if err != nil {
		return u, err
	}
	manifests := map[string]manifest{}
	of := func(w spool.Writer) manifest {
		if m, ok := manifests[w.Rel]; ok {
			return m
		}
		var m manifest
		m.m, m.warning = stamp.ReadManifest(root, w)
		manifests[w.Rel] = m
		return m
	}
	r.RunUser = func(w spool.Writer) (uint32, bool) {
		if m := of(w).m; m != nil && m.UID != nil {
			return *m.UID, true
		}
		return 0, false
	}
	r.RunBudget = func(w spool.Writer) int64 { return of(w).m.Budget() }
	out := map[string]*writer{}
	text := []byte(mentions)
	err = r.Poll(ctx, func(w spool.Writer, line []byte) error {
		if !bytes.Contains(line, text) {
			return nil
		}
		signal := signalOf(line)
		if signal == "" {
			return spool.ErrMalformed
		}
		if !slices.Contains(signals, signal) {
			return nil
		}
		m := of(w)
		if r.OverBudget(w) {
			m.warning = stamp.OverBudget
		}
		b, err := stamped(signal, line, w, m)
		if err != nil {
			return spool.ErrMalformed
		}
		// DuckDB reads files side by side but one file on one thread, so each signal is split.
		f := out[signal]
		if f == nil || f.size >= splitAt {
			if f != nil {
				if err := f.close(); err != nil {
					return err
				}
				delete(out, signal)
			}
			path := filepath.Join(dir, fmt.Sprintf("%s-%d.jsonl.gz", signal, len(u.Batches[signal])))
			if f, err = create(path); err != nil {
				return err
			}
			out[signal] = f
			u.Batches[signal] = append(u.Batches[signal], path)
		}
		return f.line(b)
	})
	for _, f := range out {
		if cerr := f.close(); err == nil {
			err = cerr
		}
	}
	return u, err
}

// splitAt is how many bytes of lines go in one batch file, much as ynr serve's batches are.
const splitAt = 4 << 20

// signalOf is the signal a line carries: each line is one OTLP export request. Exporters write its
// one key first, so most lines need no parsing.
func signalOf(line []byte) string {
	for _, k := range keys {
		if bytes.HasPrefix(line, k.prefix) {
			return k.signal
		}
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(line, &top); err != nil {
		return ""
	}
	found := ""
	for _, k := range keys {
		if _, ok := top[k.name]; ok {
			if found != "" {
				return ""
			}
			found = k.signal
		}
	}
	return found
}

var keys = []struct {
	name, signal string
	prefix       []byte
}{
	{"resourceSpans", store.Traces, []byte(`{"resourceSpans":`)},
	{"resourceLogs", store.Logs, []byte(`{"resourceLogs":`)},
	{"resourceMetrics", store.Metrics, []byte(`{"resourceMetrics":`)},
}

type manifest struct {
	m       *stamp.Manifest
	warning string
}

// stamped is the line with ynr's own attributes on each resource, as ynr serve ships it, except
// which collector received it and when: none has yet.
func stamped(signal string, line []byte, w spool.Writer, m manifest) ([]byte, error) {
	mark := func(attrs pcommon.Map) {
		stamp.Resource(attrs, w, stamp.Identity{}, m.m, m.warning)
		attrs.Remove(stamp.CollectorID)
		attrs.Remove(stamp.ReceivedAt)
	}
	switch signal {
	case store.Traces:
		td, err := (&ptrace.JSONUnmarshaler{}).UnmarshalTraces(line)
		if err != nil {
			return nil, err
		}
		for i := 0; i < td.ResourceSpans().Len(); i++ {
			mark(td.ResourceSpans().At(i).Resource().Attributes())
		}
		return (&ptrace.JSONMarshaler{}).MarshalTraces(td)
	case store.Logs:
		ld, err := (&plog.JSONUnmarshaler{}).UnmarshalLogs(line)
		if err != nil {
			return nil, err
		}
		for i := 0; i < ld.ResourceLogs().Len(); i++ {
			mark(ld.ResourceLogs().At(i).Resource().Attributes())
		}
		return (&plog.JSONMarshaler{}).MarshalLogs(ld)
	default:
		md, err := (&pmetric.JSONUnmarshaler{}).UnmarshalMetrics(line)
		if err != nil {
			return nil, err
		}
		for i := 0; i < md.ResourceMetrics().Len(); i++ {
			mark(md.ResourceMetrics().At(i).Resource().Attributes())
		}
		return (&pmetric.JSONMarshaler{}).MarshalMetrics(md)
	}
}

// writer is one signal's batch file.
type writer struct {
	f    *os.File
	bw   *bufio.Writer
	zw   *gzip.Writer
	size int
}

func create(path string) (*writer, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	bw := bufio.NewWriterSize(f, 1<<20)
	zw, err := gzip.NewWriterLevel(bw, gzip.BestSpeed)
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return &writer{f: f, bw: bw, zw: zw}, nil
}

func (w *writer) line(b []byte) error {
	w.size += len(b)
	if _, err := w.zw.Write(b); err != nil {
		return err
	}
	_, err := w.zw.Write([]byte{'\n'})
	return err
}

func (w *writer) close() error {
	return errors.Join(w.zw.Close(), w.bw.Flush(), w.f.Close())
}
