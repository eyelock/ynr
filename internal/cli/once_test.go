package cli

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eyelock/ynr/internal/spool"
	"github.com/eyelock/ynr/internal/store"
)

const onceSpan = `{"resourceSpans":[{"scopeSpans":[{"spans":[{"traceId":"0102030405060708090a0b0c0d0e0f10","spanId":"0102030405060708","name":"ynh.run"}]}]}]}` + "\n"

func onceSpool(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	if err := spool.Init(root); err != nil {
		t.Fatal(err)
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(root, spool.LocalDir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func left(t *testing.T, root string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(root, spool.LocalDir))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func TestServeOnceShipsEverythingAndExits(t *testing.T) {
	t.Setenv("YNR_UPSTREAM", "")
	t.Setenv("YNR_UI", "")
	root := onceSpool(t, map[string]string{"a.jsonl": onceSpan, "b.open.jsonl": onceSpan})
	dir := t.TempDir()
	// The second run finds nothing new: what the first shipped is committed.
	for i, want := range []string{"read 2 lines, deleted 1 shipped files", "read 0 lines, deleted 0 shipped files"} {
		code, _, errOut := run("serve", "--once", "--spool", root, "--store", store.FolderURL(dir))
		if code != ExitOK || !strings.Contains(errOut, want) {
			t.Fatalf("run %d: code %d stderr %q", i, code, errOut)
		}
	}
	// The closed file goes, the open one stays for its writer, and neither waits for --poll or an age.
	if got := left(t, root); len(got) != 1 || got[0] != "b.open.jsonl" {
		t.Fatalf("spool holds %v", got)
	}
	r, err := store.OpenReader(store.FolderURL(dir))
	if err != nil {
		t.Fatal(err)
	}
	keys, err := r.List(t.Context(), store.Traces+"/")
	if err != nil || len(keys) != 2 {
		t.Fatalf("batches %v %v", keys, err)
	}
	if h, err := spool.Holder(root); err != nil || h != nil {
		t.Fatalf("still locked: %+v %v", h, err)
	}
}

func TestServeOnceAppliesTheCapWhenNothingCanBeShipped(t *testing.T) {
	t.Setenv("YNR_UPSTREAM", "")
	t.Setenv("YNR_UI", "")
	root := onceSpool(t, map[string]string{"a.jsonl": onceSpan, "b.jsonl": onceSpan})
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(root, spool.LocalDir, "a.jsonl"), old, old); err != nil {
		t.Fatal(err)
	}
	// A file where the store keeps its traces fails every batch.
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, store.Traces), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	code, _, errOut := run("serve", "--once", "--spool", root, "--store", store.FolderURL(dir), "--spool-cap", "200")
	if code != ExitAdapter || !strings.Contains(errOut, "not everything was shipped") ||
		!strings.Contains(errOut, "evicted 1 unshipped files") {
		t.Fatalf("code %d stderr %q", code, errOut)
	}
	if got := left(t, root); len(got) != 1 || got[0] != "b.jsonl" {
		t.Fatalf("spool holds %v", got)
	}
}

func TestServeOnceRefusals(t *testing.T) {
	t.Setenv("YNR_UPSTREAM", "")
	t.Setenv("YNR_UI", "")
	root := onceSpool(t, nil)
	code, _, errOut := run("serve", "--once", "--spool", root, "--ui", "127.0.0.1:0")
	if code != ExitConfig || !strings.Contains(errOut, "--once") {
		t.Fatalf("ui: code %d stderr %q", code, errOut)
	}
	l, err := spool.Acquire(root)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Release()
	code, _, errOut = run("serve", "--once", "--spool", root, "--store", store.FolderURL(t.TempDir()))
	if code != ExitAdapter || !strings.Contains(errOut, "already served") {
		t.Fatalf("served: code %d stderr %q", code, errOut)
	}
}

// With no store the upstream commits the spool: everything is sent before serve returns, and the
// pass waits for the exporters of every signal to have started.
func TestServeOnceWithoutAStore(t *testing.T) {
	t.Setenv("YNR_UPSTREAM", "")
	t.Setenv("YNR_UI", "")
	var got atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { got.Add(1) }))
	defer srv.Close()
	root := onceSpool(t, map[string]string{"a.jsonl": onceSpan})
	code, _, errOut := run("serve", "--once", "--spool", root, "--store", "", "--upstream", srv.URL)
	if code != ExitOK || got.Load() != 1 || len(left(t, root)) != 0 {
		t.Fatalf("code %d, %d requests, stderr %q", code, got.Load(), errOut)
	}
}

// With a store and an upstream, a backlog longer than the long-running queue all reaches the
// upstream.
func TestServeOnceSendsAWholeBacklogUpstream(t *testing.T) {
	t.Setenv("YNR_UPSTREAM", "")
	t.Setenv("YNR_UI", "")
	var got atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		time.Sleep(time.Millisecond)
		got.Add(1)
	}))
	defer srv.Close()
	const lines = 1500
	root := onceSpool(t, map[string]string{"a.jsonl": strings.Repeat(onceSpan, lines)})
	code, _, errOut := run("serve", "--once", "--spool", root, "--store", store.FolderURL(t.TempDir()), "--upstream", srv.URL)
	if code != ExitOK || got.Load() != lines || strings.Contains(errOut, "not sent upstream") {
		t.Fatalf("code %d, %d requests, stderr %q", code, got.Load(), errOut)
	}
}

// An upstream that cannot take a line is left alone for the rest of the pass, and the store still
// gets everything.
func TestServeOnceStopsSendingToAnUnavailableUpstream(t *testing.T) {
	t.Setenv("YNR_UPSTREAM", "")
	t.Setenv("YNR_UI", "")
	var got atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		got.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	root := onceSpool(t, map[string]string{"a.jsonl": strings.Repeat(onceSpan, 100)})
	code, _, errOut := run("serve", "--once", "--spool", root, "--store", store.FolderURL(t.TempDir()), "--upstream", srv.URL)
	// One line's retries: a handful of requests, not one or more for each of the 100.
	if code != ExitOK || got.Load() > 10 || len(left(t, root)) != 0 {
		t.Fatalf("code %d, %d requests, stderr %q", code, got.Load(), errOut)
	}
}
