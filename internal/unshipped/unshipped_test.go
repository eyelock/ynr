package unshipped

import (
	"compress/gzip"
	"context"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/eyelock/ynr/internal/spool"
	"github.com/eyelock/ynr/internal/stamp"
	"github.com/eyelock/ynr/internal/store"
)

const (
	trace = `{"resourceSpans":[{"resource":{"attributes":[{"key":"ynr.collector.id","value":{"stringValue":"forged"}}]},` +
		`"scopeSpans":[{"spans":[{"traceId":"5b8efff798038103d269b633813fc60c","spanId":"eee19b7ec3c1b174","name":"wanted"}]}]}]}`
	other = `{"resourceSpans":[{"resource":{},"scopeSpans":[{"spans":[{"traceId":"5b8efff798038103d269b633813fc60d","spanId":"eee19b7ec3c1b175","name":"else"}]}]}]}`
	event = `{"resourceLogs":[{"resource":{},"scopeLogs":[{"logRecords":[{"eventName":"wanted"}]}]}]}`
)

func spoolWith(t *testing.T, lines ...string) string {
	t.Helper()
	root := t.TempDir()
	if err := spool.Init(root); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, spool.LocalDir, "ynh-1-0001"+spool.OpenSuffix)
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return root
}

func read(t *testing.T, path string) string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	zr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestReadWritesTheSignalsAskedForStamped(t *testing.T) {
	root := spoolWith(t, trace, other, "not json", event)
	files, lines, err := Read(context.Background(), root, t.TempDir(), time.Time{}, []string{store.Traces}, "wanted")
	if err != nil || lines != 1 || len(files) != 1 {
		t.Fatalf("read = %v, %d lines, %v", files, lines, err)
	}
	got := read(t, files[store.Traces][0])
	if strings.Count(got, "\n") != 1 || !strings.Contains(got, `"wanted"`) || !strings.Contains(got, "ynr.provenance") {
		t.Fatalf("traces = %s", got)
	}
	// No collector has received it: neither a sender's word for it nor ours stands.
	if strings.Contains(got, "ynr.collector.id") || strings.Contains(got, "ynr.received_at") {
		t.Fatalf("an unshipped record says it was received: %s", got)
	}
	files, lines, err = Read(context.Background(), root, t.TempDir(), time.Time{}, []string{store.Traces, store.Logs}, "")
	if err != nil || lines != 3 || len(files) != 2 {
		t.Fatalf("read all = %v, %d lines, %v", files, lines, err)
	}
}

func TestReadWithoutASpoolIsEmpty(t *testing.T) {
	files, lines, err := Read(context.Background(), filepath.Join(t.TempDir(), "none"), t.TempDir(), time.Time{}, []string{store.Traces}, "")
	if err != nil || lines != 0 || len(files) != 0 {
		t.Fatalf("read = %v, %d lines, %v", files, lines, err)
	}
}

// TestReadStampsARunFromItsManifest: a run's records say what its manifest says, not what the run
// says, and a run past its budget is cut off and marked.
func TestReadStampsARunFromItsManifest(t *testing.T) {
	root := spoolWith(t)
	dir := filepath.Join(root, "runs", "r1")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ynh-1-0001"+spool.OpenSuffix), []byte(trace+"\n"+other+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	files, lines, err := Read(context.Background(), root, t.TempDir(), time.Time{}, []string{store.Traces}, "")
	if err != nil || lines != 2 {
		t.Fatalf("read = %d lines, %v", lines, err)
	}
	if got := read(t, files[store.Traces][0]); !strings.Contains(got, stamp.NoManifest) {
		t.Fatalf("a run with no manifest = %s", got)
	}
	quota := len(trace) + 10
	manifests := filepath.Join(root, spool.ManifestsDir)
	if err := os.MkdirAll(manifests, 0o700); err != nil {
		t.Fatal(err)
	}
	manifest := `{"run":"r1","lane":"a#b","run_quota_bytes":` + strconv.Itoa(quota) + `}`
	if err := os.WriteFile(filepath.Join(manifests, "r1.json"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	files, lines, err = Read(context.Background(), root, t.TempDir(), time.Time{}, []string{store.Traces}, "")
	if err != nil || lines != 1 {
		t.Fatalf("over budget = %d lines, %v", lines, err)
	}
	if got := read(t, files[store.Traces][0]); !strings.Contains(got, stamp.OverBudget) || !strings.Contains(got, "a#b") {
		t.Fatalf("a run over its budget = %s", got)
	}
}
