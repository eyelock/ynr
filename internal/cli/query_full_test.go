//go:build full

package cli

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/eyelock/ynr/internal/spool"
	"github.com/eyelock/ynr/internal/store"
)

// A ynh.run span as Claude Code's run through ynh would ship it.
const runLine = `{"resourceSpans":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"ynh"}}]},` +
	`"scopeSpans":[{"spans":[{"traceId":"5b8efff798038103d269b633813fc60c","spanId":"eee19b7ec3c1b174",` +
	`"name":"ynh.run","kind":1,"startTimeUnixNano":"1791235800000000000","endTimeUnixNano":"1791235890000000000",` +
	`"attributes":[{"key":"ynh.run.outcome","value":{"stringValue":"converged"}},` +
	`{"key":"gen_ai.response.model","value":{"stringValue":"claude-opus-5-5"}},` +
	`{"key":"ynh.run.cost_usd","value":{"doubleValue":0.75}}]}]}]}]}`

func TestQueryReadsTheStore(t *testing.T) {
	dir := t.TempDir()
	s, err := store.Open(store.FolderURL(dir))
	if err != nil {
		t.Fatal(err)
	}
	at := time.Unix(0, 1791235800000000000).UTC()
	now = func() time.Time { return at.Add(time.Hour) }
	defer func() { now = time.Now }()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	_, _ = zw.Write([]byte(runLine + "\n"))
	_ = zw.Close()
	key := store.BatchKey(store.Traces, at.Add(2*time.Minute), "laptop", store.NewULID(at), "local.ynh-1", 0, 1)
	if err := s.Put(context.Background(), key, buf.Bytes()); err != nil {
		t.Fatal(err)
	}

	code, out, errs := run("query", "runs", "--store", store.FolderURL(dir))
	if code != ExitOK {
		t.Fatalf("runs = %d %s", code, errs)
	}
	if !strings.Contains(out, "(by hand)") || !strings.Contains(out, "converged") || !strings.Contains(out, "0.75") {
		t.Fatalf("runs text =\n%s", out)
	}

	code, out, errs = run("query", "cost", "--format", "json", "--store", store.FolderURL(dir))
	if code != ExitOK {
		t.Fatalf("cost = %d %s", code, errs)
	}
	var doc struct {
		Query string           `json:"query"`
		Rows  []map[string]any `json:"rows"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if doc.Query != "cost" || len(doc.Rows) != 1 || doc.Rows[0]["model"] != "claude-opus-5-5" || doc.Rows[0]["cost_usd"] != 0.75 {
		t.Fatalf("cost json = %s", out)
	}
	if i := strings.Index(out, `"model"`); i < 0 || i > strings.Index(out, `"runs"`) {
		t.Fatalf("columns out of order: %s", out)
	}

	code, out, _ = run("query", "trace", "5B8EFFF798038103D269B633813FC60C", "--store", store.FolderURL(dir))
	if code != ExitOK || !strings.Contains(out, "ynh.run") || strings.Contains(out, "depth") {
		t.Fatalf("trace = %d\n%s", code, out)
	}
}

// TestQueryReadsTheSpoolWithNothingRunning: with no ynr serve, what a tool wrote is only in the
// spool, and the query answers from it. Naming a store reads that store alone.
func TestQueryReadsTheSpoolWithNothingRunning(t *testing.T) {
	root := t.TempDir()
	if err := spool.Init(root); err != nil {
		t.Fatal(err)
	}
	at := time.Unix(0, 1791235800000000000).UTC()
	now = func() time.Time { return at.Add(time.Hour) }
	defer func() { now = time.Now }()
	path := filepath.Join(root, spool.LocalDir, "ynh-1-0001"+spool.OpenSuffix)
	if err := os.WriteFile(path, []byte(runLine+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	empty := store.FolderURL(t.TempDir())
	t.Setenv("YNR_STORE", empty)
	temp := t.TempDir()
	t.Setenv("TMPDIR", temp)
	code, out, errs := run("query", "cost", "--format", "json", "--spool", root)
	if code != ExitOK || !strings.Contains(out, "claude-opus-5-5") || !strings.Contains(out, `"unshipped_lines":1`) || !strings.Contains(out, `"version":1`) {
		t.Fatalf("cost = %d %s %s", code, out, errs)
	}
	if _, err := os.Stat(filepath.Join(root, spool.StateDir, "positions.json")); !os.IsNotExist(err) {
		t.Fatal("the query committed a position")
	}
	if left, _ := filepath.Glob(filepath.Join(temp, "ynr-query-*")); len(left) != 0 {
		t.Fatalf("the query left spool records in %v", left)
	}

	// The rollups hold only what was shipped, so a window they answer does not read the spool.
	code, out, errs = run("query", "cost", "--format", "json", "--spool", root, "--since", "30d")
	if code != ExitOK || strings.Contains(out, "unshipped_lines") {
		t.Fatalf("over 30 days = %d %s %s", code, out, errs)
	}
	code, out, errs = run("query", "cost", "--format", "json", "--spool", root, "--store", empty)
	if code != ExitOK || strings.Contains(out, "claude-opus-5-5") || strings.Contains(out, "unshipped_lines") {
		t.Fatalf("with --store = %d %s %s", code, out, errs)
	}
}

// TestQueryAnswersWithoutASpoolItCannotRead: the store alone answers, and the query says so.
func TestQueryAnswersWithoutASpoolItCannotRead(t *testing.T) {
	root := t.TempDir()
	if err := spool.Init(root); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, spool.StateDir, "positions.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("YNR_STORE", store.FolderURL(t.TempDir()))
	code, _, errs := run("query", "sessions", "--spool", root)
	if code != ExitOK || !strings.Contains(errs, "warning: answering without what is still in the spool") {
		t.Fatalf("query = %d %q", code, errs)
	}
}

// TestQueryMasksErasedHandlesFromTheSpool: a person erased from the store is erased from what is
// still in the spool too.
func TestQueryMasksErasedHandlesFromTheSpool(t *testing.T) {
	root := t.TempDir()
	if err := spool.Init(root); err != nil {
		t.Fatal(err)
	}
	at := time.Unix(0, 1791235800000000000).UTC()
	now = func() time.Time { return at.Add(time.Hour) }
	defer func() { now = time.Now }()
	line := strings.Replace(runLine, `"attributes":[{"key":"ynh.run.outcome"`, `"attributes":[{"key":"user.name","value":{"stringValue":"alex"}},{"key":"ynh.run.outcome"`, 1)
	if err := os.WriteFile(filepath.Join(root, spool.LocalDir, "ynh-1-0001"+spool.OpenSuffix), []byte(line+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("YNR_STORE", store.FolderURL(t.TempDir()))
	if _, out, _ := run("query", "recent", "--spool", root); !strings.Contains(out, "alex") {
		t.Fatalf("before erasing = %s", out)
	}
	list := filepath.Join(t.TempDir(), "erase.txt")
	if err := os.WriteFile(list, []byte("alex\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, out, errs := run("query", "recent", "--spool", root, "--erase", list); code != ExitOK || strings.Contains(out, "alex") || !strings.Contains(out, "(erased)") {
		t.Fatalf("after erasing = %d %s %s", code, out, errs)
	}
}

// TestQueryAsksTheRunningServer: with ynr serve running, ynr query is answered by its hot tier.
// No store is configured for ynr query itself, so a direct read would fail.
func TestQueryAsksTheRunningServer(t *testing.T) {
	root, err := os.MkdirTemp("", "ynr") // short: the socket lives under it
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(root) }()
	dir := t.TempDir()
	s, err := store.Open(store.FolderURL(dir))
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	_, _ = zw.Write([]byte(strings.ReplaceAll(runLine, `"1791235800000000000"`, `"`+strconv.FormatInt(at.Add(-time.Minute).UnixNano(), 10)+`"`) + "\n"))
	_ = zw.Close()
	if err := s.Put(context.Background(), store.BatchKey(store.Traces, at, "laptop", store.NewULID(at), "local.a", 0, 1), buf.Bytes()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan int, 1)
	go func() {
		var out, errb bytes.Buffer
		done <- Run(ctx, []string{"serve", "--spool", root, "--store", store.FolderURL(dir), "--poll", "50ms"}, &out, &errb)
	}()
	t.Setenv("YNR_STORE", "")
	deadline := time.Now().Add(15 * time.Second)
	for {
		code, out, errs := run("query", "cost", "--spool", root)
		if code == ExitOK && strings.Contains(out, "claude-opus-5-5") {
			break
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatalf("query = %d %q %q", code, out, errs)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if code, _, errs := run("query", "item", "--spool", root); code != ExitUsage {
		t.Errorf("a bad request = %d %q", code, errs)
	}
	cancel()
	if code := <-done; code != ExitOK {
		t.Fatalf("serve = %d", code)
	}
}

// TestQueryAsksCentral: ynr central runs over a shared store and ynr query --socket asks it, with
// no store configured for the query itself. A second central refuses to share its socket.
func TestQueryAsksCentral(t *testing.T) {
	dir, err := os.MkdirTemp("", "ynr") // short: the socket lives under it
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	shared := t.TempDir()
	s, err := store.Open(store.FolderURL(shared))
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	_, _ = zw.Write([]byte(strings.ReplaceAll(runLine, `"1791235800000000000"`, `"`+strconv.FormatInt(at.Add(-time.Minute).UnixNano(), 10)+`"`) + "\n"))
	_ = zw.Close()
	if err := s.Put(context.Background(), store.BatchKey(store.Traces, at, "pool-a", store.NewULID(at), "local.a", 0, 1), buf.Bytes()); err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(dir, "c.sock")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan int, 1)
	go func() {
		var out, errb bytes.Buffer
		done <- Run(ctx, []string{"central", "--store", store.FolderURL(shared), "--state", filepath.Join(dir, "state"),
			"--socket", socket, "--poll", "50ms"}, &out, &errb)
	}()
	t.Setenv("YNR_STORE", "")
	t.Setenv("YNR_SPOOL_ROOT", "")
	deadline := time.Now().Add(15 * time.Second)
	for {
		code, out, errs := run("query", "cost", "--socket", socket)
		if code == ExitOK && strings.Contains(out, "claude-opus-5-5") {
			break
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatalf("query = %d %q %q", code, out, errs)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if code, _, errs := run("central", "--store", store.FolderURL(shared), "--state", filepath.Join(dir, "state2"), "--socket", socket); code != ExitAdapter || !strings.Contains(errs, "already answering") {
		t.Errorf("a second central on the socket = %d %q", code, errs)
	}
	cancel()
	if code := <-done; code != ExitOK {
		t.Fatalf("central = %d", code)
	}
	if code, _, errs := run("query", "cost", "--socket", socket); code != ExitAdapter || !strings.Contains(errs, "central running") {
		t.Errorf("asking a stopped central = %d %q", code, errs)
	}
}

// TestQueryFindsCentralWithADeepStateFolder: a state folder too deep for a socket puts central's
// socket under the temporary directory, and ynr query, told only the same state folder, derives
// that same path with no --socket.
func TestQueryFindsCentralWithADeepStateFolder(t *testing.T) {
	dir, err := os.MkdirTemp("", "ynr")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	t.Setenv("TMPDIR", dir)
	state := filepath.Join(dir, strings.Repeat("deep-state-folder-", 8), "central")
	if len(filepath.Join(state, "central.sock")) <= maxSocket {
		t.Fatal("the state folder is not deep enough to test")
	}
	shared := t.TempDir()
	s, err := store.Open(store.FolderURL(shared))
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	_, _ = zw.Write([]byte(strings.ReplaceAll(runLine, `"1791235800000000000"`, `"`+strconv.FormatInt(at.Add(-time.Minute).UnixNano(), 10)+`"`) + "\n"))
	_ = zw.Close()
	if err := s.Put(context.Background(), store.BatchKey(store.Traces, at, "pool-a", store.NewULID(at), "local.a", 0, 1), buf.Bytes()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan int, 1)
	go func() {
		var out, errb bytes.Buffer
		done <- Run(ctx, []string{"central", "--store", store.FolderURL(shared), "--state", state, "--poll", "50ms"}, &out, &errb)
	}()
	t.Setenv("YNR_STORE", "")
	t.Setenv("YNR_SPOOL_ROOT", "")
	t.Setenv("YNR_CENTRAL_STATE", state)
	deadline := time.Now().Add(15 * time.Second)
	for {
		code, out, errs := run("query", "cost")
		if code == ExitOK && strings.Contains(out, "claude-opus-5-5") {
			break
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatalf("query = %d %q %q", code, out, errs)
		}
		time.Sleep(100 * time.Millisecond)
	}
	cancel()
	if code := <-done; code != ExitOK {
		t.Fatalf("central = %d", code)
	}
}
