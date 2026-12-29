//go:build full

package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/receiver/receivertest"

	"github.com/eyelock/ynr/internal/collector/spoolreceiver"
	"github.com/eyelock/ynr/internal/query"
	"github.com/eyelock/ynr/internal/spool"
	"github.com/eyelock/ynr/internal/store"
)

// spoolAt is when the records happened: just now, since ynr serve files a batch under the hour it
// shipped it.
var spoolAt = strconv.FormatInt(time.Now().Add(-10*time.Minute).UnixNano(), 10)

// fresh is a line with its times moved to just now.
func fresh(line string) string {
	return strings.NewReplacer("1791235800000000000", spoolAt, "1791235890000000000", spoolAt, "1791235700000000000", spoolAt).Replace(line)
}

// aRun is runLine as another run of the same session, told apart by its span id.
func aRun(spanID string) string {
	return strings.Replace(fresh(runLine), "eee19b7ec3c1b174", spanID, 1)
}

// aPoint is one delta cost point: a metric has no id, so only the source of its batch can keep it
// from being counted twice.
const aPoint = `{"resourceMetrics":[{"resource":{"attributes":[{"key":"ynh.session.id","value":{"stringValue":"s1"}}]},` +
	`"scopeMetrics":[{"metrics":[{"name":"claude_code.cost.usage","sum":{"aggregationTemporality":1,"dataPoints":[` +
	`{"timeUnixNano":"1791235800000000000","startTimeUnixNano":"1791235700000000000","asDouble":0.25}]}}]}]}]}`

// aPoint2 is another point of the same series: the same content would be one record.
var aPoint2 = strings.Replace(aPoint, "0.25", "0.5", 1)

// ship runs ynr serve's spool reader once, shipping everything waiting to the store.
func ship(t *testing.T, root, storeURL string) {
	t.Helper()
	ctx := context.Background()
	f := spoolreceiver.NewFactory()
	cfg := f.CreateDefaultConfig().(*spoolreceiver.Config)
	cfg.Root, cfg.CollectorID, cfg.Store = root, "laptop", storeURL
	cfg.PollInterval = time.Hour
	set := receivertest.NewNopSettings(spoolreceiver.Type)
	r, err := f.CreateTraces(ctx, set, cfg, consumertest.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.CreateMetrics(ctx, set, cfg, consumertest.NewNop()); err != nil {
		t.Fatal(err)
	}
	if _, err := f.CreateLogs(ctx, set, cfg, consumertest.NewNop()); err != nil {
		t.Fatal(err)
	}
	if err := r.Start(ctx, componenttest.NewNopHost()); err != nil {
		t.Fatal(err)
	}
	if err := r.Shutdown(ctx); err != nil { // the final poll ships whatever is waiting
		t.Fatal(err)
	}
}

// spoolQuery sets up a spool with one open file, an empty store and a clock just after the records.
func spoolQuery(t *testing.T) (root, storeURL, path string) {
	t.Helper()
	root = t.TempDir()
	if err := spool.Init(root); err != nil {
		t.Fatal(err)
	}
	// One clock for every query, so their answers can be compared.
	at := time.Now()
	now = func() time.Time { return at }
	t.Cleanup(func() { now = time.Now })
	storeURL = store.FolderURL(t.TempDir())
	t.Setenv("YNR_STORE", storeURL)
	t.Setenv("YNR_CENTRAL_STATE", t.TempDir())
	return root, storeURL, filepath.Join(root, spool.LocalDir, "ynh-1-0001"+spool.OpenSuffix)
}

func appendLines(t *testing.T, path string, lines ...string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	for _, l := range lines {
		if _, err := f.WriteString(l + "\n"); err != nil {
			t.Fatal(err)
		}
	}
}

func answers(t *testing.T, root string, extra ...string) string {
	t.Helper()
	var out strings.Builder
	for _, q := range []string{"runs", "cost", "recent", "seats"} {
		code, got, errs := run(append([]string{"query", q, "--spool", root}, extra...)...)
		if code != ExitOK || errs != "" {
			t.Fatalf("%s = %d %s %s", q, code, got, errs)
		}
		out.WriteString(got)
	}
	return out.String()
}

// TestQueryCountsAPartlyShippedFileOnce: the same query answers the same from the spool alone, from
// a file partly shipped, and once ynr serve has shipped all of it. A shipment the position was
// never committed for is not counted twice.
func TestQueryCountsAPartlyShippedFileOnce(t *testing.T) {
	root, storeURL, path := spoolQuery(t)
	appendLines(t, path, aRun("0000000000000001"), fresh(aPoint))

	// The same records, all in the store: what ynr serve would answer from.
	want := func() string {
		r, s, p := spoolQuery(t)
		appendLines(t, p, aRun("0000000000000001"), fresh(aPoint), aRun("0000000000000002"), fresh(aPoint2))
		ship(t, r, s)
		return answers(t, r, "--store", s)
	}()
	t.Setenv("YNR_STORE", storeURL)
	if !strings.Contains(want, "claude-opus-5-5") || !strings.Contains(want, "0.75") {
		t.Fatalf("the shipped answer is missing records:\n%s", want)
	}

	ship(t, root, storeURL)
	appendLines(t, path, aRun("0000000000000002"), fresh(aPoint2))
	if got := answers(t, root); got != want {
		t.Fatalf("partly shipped:\n%s\nwant:\n%s", got, want)
	}

	// Shipped, but the position lost: the batches are of bytes the query reads from the spool.
	if err := os.Remove(filepath.Join(root, spool.StateDir, "positions.json")); err != nil {
		t.Fatal(err)
	}
	if got := answers(t, root); got != want {
		t.Fatalf("position lost:\n%s\nwant:\n%s", got, want)
	}
}

// TestQueryCountsACompactedRecordStillInTheSpoolOnce: a compacted part no longer says which file
// its records came from, so a record it shares with the spool is matched by its identity, though the
// spool's copy has no collector id or received time.
func TestQueryCountsACompactedRecordStillInTheSpoolOnce(t *testing.T) {
	root, storeURL, path := spoolQuery(t)
	appendLines(t, path, aRun("0000000000000001"), fresh(aPoint))
	countsOnceAfterCompaction(t, root, storeURL)
}

// TestQueryCountsACompactedRunRecordStillInTheSpoolOnce: a run folder's records are stamped from
// its manifest too, and removing the collector id and received time reorders the resource's
// attributes, so the identity must not depend on their order.
func TestQueryCountsACompactedRunRecordStillInTheSpoolOnce(t *testing.T) {
	root, storeURL, _ := spoolQuery(t)
	for _, dir := range []string{filepath.Join(spool.RunsDir, "r1"), spool.ManifestsDir} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	appendLines(t, filepath.Join(root, spool.ManifestsDir, "r1.json"),
		`{"run":"r1","lane":"github.com/example-org/cfg#lint","harness":"ynh-lint","focus":"tidy","item":"github.com/eyelock/ynh#77","step":"s3"}`)
	appendLines(t, filepath.Join(root, spool.RunsDir, "r1", "ynh-1-0001"+spool.OpenSuffix), aRun("0000000000000001"), fresh(aPoint))
	countsOnceAfterCompaction(t, root, storeURL)
}

// countsOnceAfterCompaction ships and compacts what is in the spool, loses the position so the
// query reads it all from the spool again, and checks the answers have not changed.
func countsOnceAfterCompaction(t *testing.T, root, storeURL string) {
	t.Helper()
	want := answers(t, root)
	ship(t, root, storeURL)
	r, err := store.OpenReader(storeURL)
	if err != nil {
		t.Fatal(err)
	}
	later := time.Now().Add(2 * time.Hour)
	if n, err := query.Compact(context.Background(), r, query.Compaction{Grace: time.Minute, Keep: 24 * time.Hour, Lookback: 24 * time.Hour}, later); err != nil || n == 0 {
		t.Fatalf("compacted %d, %v", n, err)
	}
	if err := os.Remove(filepath.Join(root, spool.StateDir, "positions.json")); err != nil {
		t.Fatal(err)
	}
	if got := answers(t, root); got != want {
		t.Fatalf("compacted and still in the spool:\n%s\nwant:\n%s", got, want)
	}
}

// TestQueryReadsTheSpoolWithNothingRunning: nothing is committed or left behind, --store names a
// store to read alone, and a long window answered from rollups holds the unshipped records too.
func TestQueryReadsTheSpoolWithNothingRunning(t *testing.T) {
	root, storeURL, path := spoolQuery(t)
	appendLines(t, path, fresh(runLine))
	temp := t.TempDir()
	t.Setenv("TMPDIR", temp)
	for _, since := range []string{"24h", "30d"} {
		code, out, errs := run("query", "cost", "--format", "json", "--spool", root, "--since", since)
		if code != ExitOK || !strings.Contains(out, "claude-opus-5-5") || !strings.Contains(out, `"version":1`) {
			t.Fatalf("cost over %s = %d %s %s", since, code, out, errs)
		}
	}
	if _, err := os.Stat(filepath.Join(root, spool.StateDir, "positions.json")); !os.IsNotExist(err) {
		t.Fatal("the query committed a position")
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != fresh(runLine)+"\n" {
		t.Fatalf("the query changed the spool file: %q %v", b, err)
	}
	if left, _ := filepath.Glob(filepath.Join(temp, "ynr-query-*")); len(left) != 0 {
		t.Fatalf("the query left spool records in %v", left)
	}
	if code, out, errs := run("query", "cost", "--spool", root, "--store", storeURL); code != ExitOK || strings.Contains(out, "claude-opus-5-5") {
		t.Fatalf("with --store = %d %s %s", code, out, errs)
	}
}

// TestQueryAnswersWithoutASpoolItCannotRead: the store alone answers, and the query says so.
func TestQueryAnswersWithoutASpoolItCannotRead(t *testing.T) {
	root, _, _ := spoolQuery(t)
	if err := os.Mkdir(filepath.Join(root, spool.StateDir, "positions.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	code, _, errs := run("query", "runs", "--spool", root)
	if code != ExitOK || !strings.Contains(errs, "warning: answering without what is still in the spool") {
		t.Fatalf("query = %d %q", code, errs)
	}
}

// TestQueryMasksErasedHandlesFromTheSpool: a person erased from the store is erased from what is
// still in the spool too.
func TestQueryMasksErasedHandlesFromTheSpool(t *testing.T) {
	root, _, path := spoolQuery(t)
	appendLines(t, path, strings.Replace(fresh(runLine), `"attributes":[{"key":"ynh.run.outcome"`,
		`"attributes":[{"key":"user.name","value":{"stringValue":"alex"}},{"key":"ynh.run.outcome"`, 1))
	if _, out, errs := run("query", "recent", "--spool", root); !strings.Contains(out, "alex") {
		t.Fatalf("before erasing = %s %v", out, errs)
	}
	list := filepath.Join(t.TempDir(), "erase.txt")
	if err := os.WriteFile(list, []byte("alex\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, out, errs := run("query", "recent", "--spool", root, "--erase", list); code != ExitOK || strings.Contains(out, "alex") || !strings.Contains(out, "(erased)") {
		t.Fatalf("after erasing = %d %s %s", code, out, errs)
	}
}

// TestQueryAnswersTheSameWithAndWithoutServe: a partly shipped file, asked about with nothing
// running and then of a running ynr serve.
func TestQueryAnswersTheSameWithAndWithoutServe(t *testing.T) {
	_, storeURL, _ := spoolQuery(t)
	root, err := os.MkdirTemp("", "ynr") // short: the socket lives under it
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(root) }()
	if err := spool.Init(root); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, spool.LocalDir, "ynh-1-0001"+spool.OpenSuffix)
	appendLines(t, path, aRun("0000000000000001"), fresh(aPoint))
	ship(t, root, storeURL)
	appendLines(t, path, aRun("0000000000000002"), fresh(aPoint2))
	without := answers(t, root)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan int, 1)
	go func() {
		var out, errb strings.Builder
		done <- Run(ctx, []string{"serve", "--spool", root, "--store", storeURL, "--poll", "50ms"}, &out, &errb)
	}()
	defer func() {
		cancel()
		<-done
	}()
	_, socket := hotPaths(root)
	deadline := time.Now().Add(30 * time.Second)
	for {
		var with string
		if _, err := os.Stat(socket); err == nil {
			with = answers(t, root)
		}
		if with == without {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("with ynr serve:\n%s\nwithout:\n%s", with, without)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// TestQueryListsSessionsFromTheSpool: with nothing running, sessions and session read what is still
// in the spool, skipping lines that name no session.
func TestQueryListsSessionsFromTheSpool(t *testing.T) {
	root, _, path := spoolQuery(t)
	const id = "0000000000000000000000000000de5c"
	appendLines(t, path, fresh(`{"resourceLogs":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"ynh"}}]},`+
		`"scopeLogs":[{"logRecords":[{"timeUnixNano":"1791235800000000000","eventName":"ynh.session.started","attributes":[`+
		`{"key":"ynh.session.id","value":{"stringValue":"`+id+`"}},{"key":"ynh.harness.name","value":{"stringValue":"desk"}}]}]}]}]}`), fresh(aPoint))
	code, out, errs := run("query", "sessions", "--spool", root)
	if code != ExitOK || errs != "" || !strings.Contains(out, id) || !strings.Contains(out, "(open, no telemetry)") {
		t.Fatalf("sessions = %d %s %s", code, out, errs)
	}
	code, out, errs = run("query", "session", id, "--spool", root)
	if code != ExitOK || errs != "" || !strings.Contains(out, "ynh.session.started") || !strings.Contains(out, "desk") {
		t.Fatalf("session = %d %s %s", code, out, errs)
	}
}

// TestQuerySessionProgramFromTheSpool: the Claude Code capture read from the spool names the program
// on one row, and shows no value that is not on the list.
func TestQuerySessionProgramFromTheSpool(t *testing.T) {
	root, _, path := spoolQuery(t)
	b, err := os.ReadFile(filepath.Join("..", "query", "testdata", "claude-code-session.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	appendLines(t, path, strings.Split(strings.TrimSpace(string(b)), "\n")...)
	code, out, errs := run("query", "session", "0000000000000000000000000000ca93", "--spool", root,
		"--since", "2026-12-01T00:00:00Z", "--until", "2027-01-01T00:00:00Z", "--format", "json")
	if code != ExitOK || errs != "" {
		t.Fatalf("session = %d %s", code, errs)
	}
	var res struct {
		Columns []string
		Rows    []map[string]any
	}
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatal(err)
	}
	last := len(res.Columns) - 1
	if last < 0 || res.Columns[last] != "program" {
		t.Fatalf("columns = %v", res.Columns)
	}
	var named []string
	for _, row := range res.Rows {
		if row["program"] != nil {
			named = append(named, fmt.Sprintf("%v|%v", row["name"], row["program"]))
		}
	}
	if got, want := strings.Join(named, ","), "claude_code.tool|git"; got != want {
		t.Errorf("rows with a program = %q, want %q", got, want)
	}
}
