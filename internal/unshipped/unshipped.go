// Package unshipped reads what is in the spool and not yet in the store, for a query made while no
// ynr serve is running. It writes the records as batch files of the shape ynr serve ships, stamped
// the same way, so the named queries read them as they read the store's. The spool is only read:
// no position is committed and no file is deleted.
package unshipped

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"time"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/ptrace"

	"github.com/eyelock/ynr/internal/spool"
	"github.com/eyelock/ynr/internal/stamp"
	"github.com/eyelock/ynr/internal/store"
)

// Read writes the unshipped records of the given signals, from spool files written since the given
// time, into dir. Lines that do not hold the text mentions are left out, unless it is empty. It
// returns the files by signal and how many lines they hold. A spool that does not exist yet holds
// nothing.
func Read(ctx context.Context, root, dir string, since time.Time, signals []string, mentions string) (map[string][]string, int64, error) {
	r, err := spool.NewSnapshot(root, 0, since)
	if errors.Is(err, os.ErrNotExist) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	manifests := map[string]manifest{}
	of := func(w spool.Writer) manifest { return readManifest(root, w, manifests) }
	r.RunUser = func(w spool.Writer) (uint32, bool) {
		if m := of(w).m; m != nil && m.UID != nil {
			return *m.UID, true
		}
		return 0, false
	}
	r.RunBudget = func(w spool.Writer) int64 { return of(w).m.Budget() }
	out := &writers{dir: dir, open: map[string]*writer{}}
	var lines int64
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
		lines++
		return out.write(signal, b)
	})
	if cerr := out.close(); err == nil {
		err = cerr
	}
	if err != nil {
		return nil, 0, err
	}
	return out.files(), lines, nil
}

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

// stamped is the line with ynr's own attributes on each resource, as ynr serve ships it, except which
// collector received it and when: none has yet.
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

type manifest struct {
	m       *stamp.Manifest
	warning string
}

// readManifest is a run's manifest, read once, with the warning ynr serve would record without one.
func readManifest(root string, w spool.Writer, cache map[string]manifest) manifest {
	if w.Class != spool.Run {
		return manifest{}
	}
	if m, ok := cache[w.Name]; ok {
		return m
	}
	var out manifest
	b, err := spool.ReadManifest(root, w.Name)
	switch {
	case errors.Is(err, spool.ErrRejected):
		out.warning = stamp.BadManifest
	case err != nil:
		out.warning = stamp.NoManifest
	default:
		m, ok := stamp.ParseManifest(b, w.Name)
		if ok {
			out.m = m
		} else {
			out.warning = stamp.BadManifest
		}
	}
	cache[w.Name] = out
	return out
}

// writers are the batch files, one for each signal seen.
type writers struct {
	dir  string
	open map[string]*writer
}

type writer struct {
	f  *os.File
	bw *bufio.Writer
	zw *gzip.Writer
}

func (ws *writers) path(signal string) string { return filepath.Join(ws.dir, signal+".jsonl.gz") }

func (ws *writers) write(signal string, line []byte) error {
	w := ws.open[signal]
	if w == nil {
		f, err := os.OpenFile(ws.path(signal), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		bw := bufio.NewWriterSize(f, 1<<20)
		zw, err := gzip.NewWriterLevel(bw, gzip.BestSpeed)
		if err != nil {
			_ = f.Close()
			return err
		}
		w = &writer{f, bw, zw}
		ws.open[signal] = w
	}
	if _, err := w.zw.Write(line); err != nil {
		return err
	}
	_, err := w.zw.Write([]byte{'\n'})
	return err
}

func (ws *writers) close() error {
	var errs []error
	for _, w := range ws.open {
		errs = append(errs, w.zw.Close(), w.bw.Flush(), w.f.Close())
	}
	return errors.Join(errs...)
}

func (ws *writers) files() map[string][]string {
	out := map[string][]string{}
	for signal := range ws.open {
		out[signal] = []string{ws.path(signal)}
	}
	return out
}
