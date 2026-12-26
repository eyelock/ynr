package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/eyelock/ynr/internal/query"
	"github.com/eyelock/ynr/internal/spool"
	"github.com/eyelock/ynr/internal/store"
)

func TestInitTwice(t *testing.T) {
	root := filepath.Join(t.TempDir(), "spool")
	for range 2 {
		if code, _, errOut := run("init", "--spool", root); code != ExitOK {
			t.Fatalf("code %d: %s", code, errOut)
		}
	}
	fi, err := os.Stat(filepath.Join(root, spool.LocalDir))
	if err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("local: %v %v", fi, err)
	}
	if code, _, _ := run("init", "extra"); code != ExitUsage {
		t.Errorf("an argument: code %d", code)
	}
}

func doctorChecks(t *testing.T, root string) map[string]check {
	t.Helper()
	_, out, _ := run("doctor", "--spool", root, "--store", store.FolderURL(t.TempDir()), "--format", "json")
	var rep struct {
		Checks []check `json:"checks"`
	}
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	got := map[string]check{}
	for _, c := range rep.Checks {
		got[c.Name] = c
	}
	return got
}

// A machine set up by the mkdir alone passes, even with a closed file that has long waited.
func TestDoctorMkdirOnly(t *testing.T) {
	root := filepath.Join(t.TempDir(), "spool")
	got := doctorChecks(t, root)
	if c := got["spool"]; c.Status != statusWarn || !strings.Contains(c.Detail, "ynr init --spool") || !strings.Contains(c.Detail, "mkdir -p -m 700") {
		t.Errorf("no folder: %+v", c)
	}
	if err := os.MkdirAll(filepath.Join(root, spool.LocalDir), 0o700); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	writeSpool(t, root, "local/a-1-000001.jsonl", "x\n")
	if err := os.Chtimes(filepath.Join(root, "local", "a-1-000001.jsonl"), old, old); err != nil {
		t.Fatal(err)
	}
	got = doctorChecks(t, root)
	for _, name := range []string{"spool", "serve", "backlog", "queries"} {
		if got[name].Status != statusOK {
			t.Errorf("%s: %+v", name, got[name])
		}
	}
}

func TestDoctorServeStopped(t *testing.T) {
	root := t.TempDir()
	if err := spool.Init(root); err != nil {
		t.Fatal(err)
	}
	writeSpool(t, root, ".ynr/positions.json", "{}")
	got := doctorChecks(t, root)
	for _, name := range []string{"serve", "queries"} {
		if got[name].Status != statusWarn {
			t.Errorf("%s after a recent serve: %+v", name, got[name])
		}
	}
	if c := checkServing(root, time.Now().Add(8*24*time.Hour)); c.Status != statusOK {
		t.Errorf("a serve 8 days ago: %+v", c)
	}
}

// trimLines is a pass that recorded 9 files and removed 2, another pass, and a torn line.
func trimLines(through time.Time) string {
	line := func(pass string, files int, at time.Time) string {
		return fmt.Sprintf(`{"pass":%q,"files":%d,"bytes":%d,"through":%q}`+"\n", pass, files, files<<20, at.Format(time.RFC3339))
	}
	return line("a", 9, through) + line("a", 2, through.Add(-time.Hour)) + line("b", 1, through.Add(-2*time.Hour)) + `{"pass":"c","fi`
}

func TestDoctorLimits(t *testing.T) {
	root := t.TempDir()
	if err := spool.Init(root); err != nil {
		t.Fatal(err)
	}
	through := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	writeSpool(t, root, "local/.ynm.trim", trimLines(through))
	writeSpool(t, root, "local/ynr-relay-123-000001.jsonl", "x\n")
	if err := os.MkdirAll(filepath.Join(root, spool.ManifestsDir), 0o700); err != nil {
		t.Fatal(err)
	}
	writeSpool(t, root, "manifests/.ynf.trim", trimLines(through))
	big := filepath.Join(root, "local", "ynh-0123456789abcdef-000001.jsonl")
	writeSpool(t, root, "local/ynh-0123456789abcdef-000001.jsonl", "")
	if err := os.Truncate(big, 257<<20); err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, c := range checkLimits(root) {
		lines = append(lines, c.Status+" "+c.Detail)
	}
	want := []string{
		"warn ynh in local/: 1 files, 257.0 MiB; over the limit",
		"ok ynm in local/: 0 files, 0.0 MiB; 3 files, 3.0 MiB removed, up to 2026-12-20T11:00:00Z",
		"ok ynr-relay in local/: 1 files",
		"ok ynf in runs/: 0 files, 0.0 MiB; 3 files",
	}
	if len(lines) != len(want) {
		t.Fatalf("%q", lines)
	}
	for i, w := range want {
		if !strings.HasPrefix(lines[i], w) {
			t.Errorf("line %d = %q, want %q", i, lines[i], w)
		}
	}
}

func TestRemovedSince(t *testing.T) {
	root := t.TempDir()
	if err := spool.Init(root); err != nil {
		t.Fatal(err)
	}
	through := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	writeSpool(t, root, "local/.ynm.trim", trimLines(through))
	got := removedSince(root, through.Add(-24*time.Hour))
	if len(got) != 1 || got[0].Service != "ynm" || !got[0].Through.Equal(through.Add(-time.Hour)) {
		t.Errorf("removed = %+v", got)
	}
	if got := removedSince(root, through); got != nil {
		t.Errorf("a window after the removal: %+v", got)
	}
}

func TestQueryWritesRemoved(t *testing.T) {
	q, _ := query.Lookup("runs")
	res := &query.Result{Removed: []query.Removed{{Service: "ynm", Through: time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)}}}
	for format, want := range map[string]string{
		"json": `"removed":[{"service":"ynm","through":"2026-12-20T12:00:00Z"}]`,
		"text": "records may be missing: spool files were removed to keep within the limit (ynm up to 2026-12-20T12:00:00Z)",
	} {
		var out, errOut bytes.Buffer
		if code := write(&out, &errOut, format, q, query.Params{}, res); code != ExitOK {
			t.Fatalf("%s: code %d", format, code)
		}
		got := out.String()
		if format == "text" {
			got = errOut.String()
		}
		if !strings.Contains(got, want) {
			t.Errorf("%s = %q", format, got)
		}
	}
}
