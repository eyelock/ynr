package conformance

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// binDir holds the fake tool, named fake, and the stub vendor, built once for the tests.
var binDir string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "ynr-conformance-test-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	binDir = dir
	for out, pkg := range map[string]string{"fake": "./testdata/faketool", "ynr-stub-vendor": "../../cmd/ynr-stub-vendor"} {
		cmd := exec.Command("go", "build", "-o", filepath.Join(dir, out), pkg)
		if b, err := cmd.CombinedOutput(); err != nil {
			fmt.Fprintf(os.Stderr, "building %s: %v\n%s", pkg, err, b)
			_ = os.RemoveAll(dir)
			os.Exit(1)
		}
	}
	// A stand-in for ynm: `export` prints the store's log, `remember` appends a record to it.
	// Like ynm, it keeps its store in $YNM_HOME.
	fakeYnm := "#!/bin/sh\n: \"${YNM_HOME:?}\"\nmkdir -p \"$YNM_HOME\"\nlog=\"$YNM_HOME/log.jsonl\"\ntouch \"$log\"\n" +
		"case \"$1\" in\nexport) cat \"$log\" ;;\n" +
		"remember) n=$(wc -l < \"$log\" | tr -d ' '); printf '{\"v\":1,\"id\":\"R%s\",\"memoryId\":\"M%s\",\"op\":\"create\",\"type\":\"semantic\",\"level\":\"personal\",\"namespace\":\"user/x\",\"content\":\"%s\"}\\n' \"$n\" \"$n\" \"$3\" >> \"$log\" ;;\n" +
		"*) exit 2 ;;\nesac\n"
	if err := os.WriteFile(filepath.Join(dir, "ynm"), []byte(fakeYnm), 0o700); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	_ = os.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

// conformanceFile writes a conformance file for the fake tool with the given scenarios.
func conformanceFile(t *testing.T, scenarios string) string {
	t.Helper()
	reg, err := filepath.Abs("testdata/registry")
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "conformance.yaml")
	body := fmt.Sprintf("service: fake\nregistry: %s\nvendor: ynr-stub-vendor\nvendor_aliases: [claude]\nscenarios:\n%s", reg, scenarios)
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

const converged = `  - name: run, converged
    run: fake run --task @canary:prompt
    expect: { outcome: converged }
`

func runFake(t *testing.T, breaks string) *Report {
	t.Helper()
	return runScenarios(t, converged, map[string]string{"FAKE_BREAK": breaks})
}

func runScenarios(t *testing.T, scenarios string, env map[string]string) *Report {
	t.Helper()
	rep, err := Run(context.Background(), Options{
		File: conformanceFile(t, scenarios), Dir: t.TempDir(), Timeout: 20 * time.Second, KillWait: 4 * time.Second, Env: env, NoWeaver: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

func dump(rep *Report) string {
	var b bytes.Buffer
	rep.WriteText(&b)
	return b.String()
}

func rule(rep *Report, n int) RuleSummary {
	for _, r := range rep.Rules {
		if r.Rule == n {
			return r
		}
	}
	return RuleSummary{}
}

// TestConforming shows a tool that meets the contract passes every rule that can be checked.
func TestConforming(t *testing.T) {
	rep := runFake(t, "")
	if !rep.OK {
		t.Fatalf("a conforming tool failed:\n%s", dump(rep))
	}
	for _, n := range []int{1, 2, 3, 4, 5, 7, 8, 10, 11, 12, 13, 14} {
		if got := rule(rep, n); got.Status != Pass {
			t.Errorf("rule %d: %s %s, want pass\n%s", n, got.Status, got.Detail, dump(rep))
		}
	}
	for _, n := range []int{6, 9} {
		if got := rule(rep, n); got.Status != Skipped {
			t.Errorf("rule %d: %s, want skipped", n, got.Status)
		}
	}
	if len(rep.Scenarios[0].Review) == 0 {
		t.Error("no span counts were printed for review")
	}
}

// TestViolations is ADR-009's exit check: a deliberate violation of each rule fails its check.
func TestViolations(t *testing.T) {
	cases := []struct {
		name  string
		fault string
		rule  int
		// evidence is text the failing check shows.
		evidence string
	}{
		{"no service.name", "noservice", 2, "service.name"},
		{"no service.instance.id", "noinstance", 2, "service.instance.id"},
		{"ignores OTEL_RESOURCE_ATTRIBUTES", "noresattrs", 2, "conformance.marker"},
		{"ignores YNR_RESOURCE_ATTRIBUTES", "nosessionvar", 2, "lacks conformance.session"},
		{"YNR_RESOURCE_ATTRIBUTES wins a shared key", "sessionwins", 2, "has conformance.marker from YNR_RESOURCE_ATTRIBUTES"},
		{"writes with neither target set", "neither", 1, "telemetry-out"},
		{"writes to the spool when an endpoint is set", "bothtargets", 1, "also wrote"},
		{"ignores TRACEPARENT", "ignoretrace", 3, "not in the trace"},
		{"a span with no started event", "nostarted", 5, "has no fake.run.started"},
		{"started event only at the end", "latestarted", 5, "no started event"},
		{"names it does not declare", "unregistered", 7, "fake.mystery"},
		{"printed registry differs", "registrydrift", 7, "fake.git"},
		{"an id on a metric", "highcard", 8, "UUID"},
		{"a canary in a record", "canary", 10, "prompt canary"},
		{"no outcome", "nooutcome", 11, "no outcome"},
		{"no status", "nostatus", 11, "status is unset"},
		{"blocks on a hung endpoint", "hang", 12, "blocks on telemetry"},
		{"telemetry changes the exit code", "badexit", 12, "exit code"},
		{"writes telemetry into ynm", "memory", 13, "added: personal semantic record"},
		{"writes a canary into ynm", "memorycanary", 13, "prompt canary in"},
		{"starts ynr because it found it", "ynrstart", 14, "ynr serve"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rep := runFake(t, tc.fault)
			if rep.OK {
				t.Fatalf("a violation passed:\n%s", dump(rep))
			}
			if got := rule(rep, tc.rule); got.Status != Fail {
				t.Fatalf("rule %d: %s, want fail\n%s", tc.rule, got.Status, dump(rep))
			}
			var found bool
			for _, c := range rep.Scenarios[0].Checks {
				if c.Rule != tc.rule || c.Status != Fail {
					continue
				}
				text := c.Detail + " " + strings.Join(c.Evidence, " ")
				if strings.Contains(text, tc.evidence) {
					found = true
				}
			}
			if !found {
				t.Errorf("rule %d failed, but without evidence containing %q:\n%s", tc.rule, tc.evidence, dump(rep))
			}
		})
	}
}

// TestCanaryNotInReport: the report names the kind of canary, and shows the record, but never
// the planted value itself, so a report is safe to keep.
func TestCanaryNotInReport(t *testing.T) {
	rep := runFake(t, "canary")
	if strings.Contains(dump(rep), "ynrcanary") {
		t.Errorf("the report holds a canary value:\n%s", dump(rep))
	}
}

// TestScenarioWithoutCanary: with nothing planted, rule 10's canary check says it could not check,
// while its scrub check (which plants its own fixture) still runs and passes.
func TestScenarioWithoutCanary(t *testing.T) {
	rep := runScenarios(t, `  - name: plain
    run: fake run --task hello
    expect: { outcome: converged }
`, nil)
	var canary, scrub *Check
	for i, c := range rep.Scenarios[0].Checks {
		switch {
		case c.Rule == 10 && c.Name == "no content":
			canary = &rep.Scenarios[0].Checks[i]
		case c.Rule == 10 && c.Name == "scrubbed keys stay out of the spool":
			scrub = &rep.Scenarios[0].Checks[i]
		}
	}
	if canary == nil || canary.Status != Skipped {
		t.Errorf("rule 10 canary check: %+v, want skipped", canary)
	}
	if scrub == nil || scrub.Status != Pass {
		t.Errorf("rule 10 scrub check: %+v, want pass", scrub)
	}
}

// TestExpectedOutcome: a scenario that expects another outcome fails rule 11.
func TestExpectedOutcome(t *testing.T) {
	rep := runScenarios(t, `  - name: wrong
    run: fake run --task x
    expect: { outcome: budget }
`, nil)
	if got := rule(rep, 11); got.Status != Fail {
		t.Errorf("rule 11: %s, want fail\n%s", got.Status, dump(rep))
	}
}

// TestNonZeroExitIsNotAFailure: a scenario that exits non-zero on purpose, such as a budget
// stop, passes as long as telemetry does not change the code.
func TestNonZeroExitIsNotAFailure(t *testing.T) {
	rep := runScenarios(t, `  - name: budget
    run: fake run --task x
    expect: { outcome: budget }
`, map[string]string{"FAKE_EXIT": "3", "FAKE_OUTCOME": "budget"})
	if got := rule(rep, 12); got.Status != Pass {
		t.Errorf("rule 12: %s\n%s", got.Status, dump(rep))
	}
}

func TestLoadFileRefusals(t *testing.T) {
	cases := map[string]string{
		"no service":     "scenarios:\n  - {name: a, run: b}\n",
		"no scenarios":   "service: x\n",
		"no command":     "service: x\nscenarios:\n  - {name: a}\n",
		"unknown field":  "service: x\nsurprise: 1\nscenarios:\n  - {name: a, run: b}\n",
		"unknown canary": "service: x\nscenarios:\n  - {name: a, run: 'b @canary:wallet'}\n",
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "c.yaml")
			if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := LoadFile(p); err == nil {
				t.Error("accepted")
			}
		})
	}
}

func TestCanaries(t *testing.T) {
	a, b := newCanaries(), newCanaries()
	cmd := "x @canary:prompt y @canary:secret z @canary:prompt"
	out := a.substitute(cmd)
	if strings.Contains(out, "@canary") || strings.Count(out, a["prompt"]) != 2 || !strings.Contains(out, a["secret"]) {
		t.Errorf("substitute: %q", out)
	}
	if a["prompt"] == b["prompt"] || a["prompt"] == a["ticket"] {
		t.Error("canaries are not unique")
	}
	if got := a.planted(cmd); len(got) != 2 {
		t.Errorf("planted %v", got)
	}
}

func TestIDLike(t *testing.T) {
	for v, want := range map[string]bool{
		"3f2b8c1e-9a4d-4e7f-8b21-5c6d7e8f9a0b": true,
		"01K9Z3M7Q8V5X2N4R6T8W0Y1A3":           true,
		"9f2c4b7e1a2b3c4d":                     true,
		"ABC-123":                              true,
		"item/github.com/eyelock/ynh/issues/7": true,
		"converged":                            false,
		"claude-sonnet":                        false,
		"lint-paydown":                         false,
		"42":                                   false,
	} {
		if got := idLike(v) != ""; got != want {
			t.Errorf("idLike(%q) = %v, want %v", v, got, want)
		}
	}
}

func TestLoadRegistry(t *testing.T) {
	r, err := LoadRegistry("testdata/registry")
	if err != nil {
		t.Fatal(err)
	}
	if !r.Spans["fake.run"] || !r.Events["fake.run.started"] || !r.Metrics["fake.run.count"] {
		t.Errorf("registry: %+v", r)
	}
	if r.limit("fake.run.count", "fake.outcome") != 5 || !r.declaresAttr("fake.run.outcome") {
		t.Errorf("attributes: %+v, limits %+v", r.Attributes, r.limits)
	}
	if _, err := LoadRegistry(t.TempDir()); err == nil {
		t.Error("an empty folder loaded")
	}
}

// TestLoadRegistryIsTheServeLoader checks the loader is internal/registry's, by loading ynr's own
// registry, which only that loader's rules (references, groups) accept.
func TestLoadRegistryIsTheServeLoader(t *testing.T) {
	r, err := LoadRegistry("../../telemetry/registry")
	if err != nil {
		t.Fatal(err)
	}
	if r.Tool != "ynr" || !r.declaresAttr("ynr.provenance") {
		t.Errorf("ynr's registry: tool %q", r.Tool)
	}
}

// TestRunsInTheInvokedFolder shows a scenario's command runs in the folder conformance was
// invoked from, so repo-relative paths work, and that the folder is also in YNR_CONFORMANCE_ROOT.
func TestRunsInTheInvokedFolder(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "marker.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	scn := `  - name: run, converged
    run: test -f marker.txt && test "$YNR_CONFORMANCE_ROOT" -ef . && fake run --task @canary:prompt
    expect: { outcome: converged }
`
	rep, err := Run(context.Background(), Options{
		File: conformanceFile(t, scn), Dir: dir, Timeout: 20 * time.Second, KillWait: 4 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !rep.OK {
		t.Fatalf("the scenario did not run in the invoked folder:\n%s", dump(rep))
	}
}

// TestMemoryIsolated shows the runs get a scratch YNM_HOME and not the operator's: a ynm store
// named by the inherited environment is neither read nor written.
func TestMemoryIsolated(t *testing.T) {
	real := t.TempDir()
	t.Setenv("YNM_HOME", real)
	rep := runFake(t, "memory")
	if got := rule(rep, 13); got.Status != Fail {
		t.Fatalf("rule 13: %s, want fail\n%s", got.Status, dump(rep))
	}
	if ents, _ := os.ReadDir(real); len(ents) != 0 {
		t.Errorf("the operator's YNM_HOME was touched: %v", ents)
	}
}

// needWeaver skips, or when YNR_REQUIRE_WEAVER is set fails, a test that needs weaver. CI sets it, which installs Weaver: a missing weaver is then a failure, not a
// skip, so the live check cannot quietly stop running.
func needWeaver(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("weaver"); err != nil {
		if os.Getenv("YNR_REQUIRE_WEAVER") != "" {
			t.Fatal("YNR_REQUIRE_WEAVER is set, but weaver is not on the PATH")
		}
		t.Skip("weaver is not on the PATH")
	}
}

func runWithWeaver(t *testing.T, breaks string) *Report {
	t.Helper()
	rep, err := Run(context.Background(), Options{
		File: conformanceFile(t, converged), Dir: t.TempDir(), Timeout: 20 * time.Second, KillWait: 4 * time.Second,
		Env: map[string]string{"FAKE_BREAK": breaks},
	})
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

func liveCheck7(rep *Report) *Check {
	for i, c := range rep.Scenarios[0].Checks {
		if c.Rule == 7 && strings.Contains(c.Name, "live check") {
			return &rep.Scenarios[0].Checks[i]
		}
	}
	return nil
}

// TestWeaverLiveCheckRuns: a conforming tool passes Weaver's live check, and the check ran: it
// is a pass, not a skip.
func TestWeaverLiveCheckRuns(t *testing.T) {
	needWeaver(t)
	rep := runWithWeaver(t, "")
	c := liveCheck7(rep)
	if c == nil || c.Status != Pass {
		t.Fatalf("Weaver's live check did not pass:\n%s", dump(rep))
	}
	if !rep.OK {
		t.Fatalf("a conforming tool failed:\n%s", dump(rep))
	}
}

// TestWeaverLiveCheckFindsForeignAttribute: an attribute outside the tool's prefix that no registry
// declares passes ynr's own name check but fails Weaver's live check.
func TestWeaverLiveCheckFindsForeignAttribute(t *testing.T) {
	needWeaver(t)
	rep := runWithWeaver(t, "foreignattr")
	c := liveCheck7(rep)
	if c == nil || c.Status != Fail {
		t.Fatalf("Weaver's live check did not fail:\n%s", dump(rep))
	}
	if !strings.Contains(c.Detail+strings.Join(c.Evidence, " "), "acme.undeclared") {
		t.Errorf("the failure does not name the attribute:\n%s", dump(rep))
	}
	if rep.OK {
		t.Fatal("the report passed")
	}
}

// TestRule5TornTail: a kill may tear the write in flight (a partial last line), which is not a
// failure; a complete line that does not parse, as a batch written in several writes leaves, is.
func TestRule5TornTail(t *testing.T) {
	good := `{"resourceLogs":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"fake"}}]},"scopeLogs":[{"logRecords":[{"body":{"stringValue":"fake.run.started"},"traceId":"0102030405060708090a0b0c0d0e0f10","spanId":"0102030405060708"}]}]}]}`
	cases := []struct {
		name, body string
		malformed  int
		torn       int
	}{
		{"whole lines", good + "\n", 0, 0},
		{"torn tail", good + "\n" + good[:40], 0, 1},
		{"a writer carried on past a torn write", good + "\n" + good[:40] + "\n" + good[40:] + "\n", 2, 0},
		{"batch split in two writes, killed between them", good + "\n" + good[:40], 0, 1},
		{"batch split in two writes, both landed", good + "\n" + good[:40] + good[40:] + "\n", 0, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			if err := os.MkdirAll(filepath.Join(root, "local"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, "local", "w.open.jsonl"), []byte(tc.body), 0o600); err != nil {
				t.Fatal(err)
			}
			c, err := readCapture(root)
			if err != nil {
				t.Fatal(err)
			}
			if c.Malformed != tc.malformed || len(c.Torn) != tc.torn {
				t.Errorf("malformed %d torn %d, want %d and %d", c.Malformed, len(c.Torn), tc.malformed, tc.torn)
			}
		})
	}
}

// TestRule5KillRun drives rule 5's kill run through the fake tool: a kill that leaves a torn last
// line passes, with a note saying so; one that leaves a complete line that does not parse fails.
func TestRule5KillRun(t *testing.T) {
	kill := func(t *testing.T, fault string) Check {
		t.Helper()
		rep := runFake(t, fault)
		for _, c := range rep.Scenarios[0].Checks {
			if c.Rule == 5 && strings.Contains(c.Name, "survive a kill") {
				return c
			}
		}
		t.Fatalf("no rule 5 kill check:\n%s", dump(rep))
		return Check{}
	}
	t.Run("torn tail passes with a note", func(t *testing.T) {
		c := kill(t, "tornlast")
		if c.Status != Pass || !strings.Contains(c.Detail, "torn by the kill") {
			t.Errorf("rule 5 kill check: %s %q, want pass noting the torn tail", c.Status, c.Detail)
		}
	})
	t.Run("a complete malformed line fails", func(t *testing.T) {
		c := kill(t, "badline")
		const want = "1 complete spool line(s) do not parse; one possible cause is a batch written in several writes"
		if c.Status != Fail || c.Detail != want {
			t.Errorf("rule 5 kill check: %s %q, want fail with %q", c.Status, c.Detail, want)
		}
	})
	t.Run("an undamaged kill run has no note", func(t *testing.T) {
		c := kill(t, "")
		if c.Status != Pass || strings.Contains(c.Detail, "torn") {
			t.Errorf("rule 5 kill check: %s %q, want a plain pass", c.Status, c.Detail)
		}
	})
}
