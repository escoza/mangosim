package main

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/host"
)

const shrinkkeyDir = "testdata/exec/shrinkkey"

// shrinkkeyRec is the first fault-fail seed of shrinkkey's TestTwoErrors
// with 2 or more faults, whose fail key is the bare "fail"; built and run
// once per process (its trace lives in a directory the tests do not remove).
var shrinkkeyRec *execRecord

func shrinkkeySeed(t *testing.T) *execRecord {
	t.Helper()
	if shrinkkeyRec != nil {
		return shrinkkeyRec
	}
	dir, err := os.MkdirTemp("", "mangosim-shrinkkey")
	if err != nil {
		t.Fatal(err)
	}
	wasm := buildTestWasm(t, filepath.Join(testWd, shrinkkeyDir))
	keep := filepath.Join(dir, "pkg.test.wasm")
	if b, err := os.ReadFile(wasm); err != nil || os.WriteFile(keep, b, 0o755) != nil {
		t.Fatalf("copy %s: %v", wasm, err)
	}
	_, out, rep := runExec(t, shrinkkeyDir, keep, map[string]string{"MANGOSIM_FAULTS": "disk", "MANGOSIM_SEEDS": "1:8", "MANGOSIM_J": "4", "MANGOSIM_OUT": filepath.Join(dir, "out")}, "-test.run=^TestTwoErrors$")
	tt := testByName(rep, "TestTwoErrors")
	if tt == nil {
		t.Fatalf("no TestTwoErrors record\n%s", out)
	}
	for i := range tt.Seeds {
		if s := &tt.Seeds[i]; s.Class == clsFaultFail && s.FaultsInjected >= 2 {
			shrinkkeyRec = s
			return s
		}
	}
	t.Fatalf("no fault-fail seed with 2+ faults in 1:8\n%s", out)
	return nil
}

// TestFailKeyTimeout: failKey keys a virtual-time timeout apart from a wall
// one (decision 0046): the two classify cases that are virtual time are
// keyVirtTimeout, the runErrOutcome wall timeout and the other classes keep
// their bare class, and a plain fail keeps its locations. Each row is built
// through classify or runErrOutcome, never by hand-setting the flag.
func TestFailKeyTimeout(t *testing.T) {
	tr := func(stop bool, lines ...string) *host.Result {
		var b strings.Builder
		for _, l := range lines {
			b.WriteString("0.000000000 n0.0      " + l + "\n")
		}
		if stop {
			b.WriteString("0.000000000 sim      stop\n")
			b.WriteString("0.000000000 n0.0      exit 137\n")
		}
		return &host.Result{Trace: []byte(b.String())}
	}
	timeoutPanic := []string{"| === RUN   TestX", "| panic: test timed out after 10m0s", "| \trunning tests:", "| \t\tTestX (10m0s)", "exit 2"}
	vlimit := tr(true, "| === RUN   TestX")
	vlimit.VirtEnd = time.Minute
	rows := []struct {
		name string
		oc   outcome
		want string
	}{
		{"-test.timeout panic", classify(withErrMarks, "TestX", tr(false, timeoutPanic...), nil, "10m", "0s"), keyVirtTimeout},
		{"MANGOSIM_VIRTUAL_LIMIT stop", classify(withErrMarks, "TestX", vlimit, nil, "10m", "0s"), keyVirtTimeout},
		{"wall timeout", runErrOutcome(host.ErrStopped, "1s", "0s"), clsTimeout},
		{"watchdog", runErrOutcome(&host.WatchdogError{Node: "n0.0", Virt: time.Second, Step: 1}, "1s", "1s"), clsWatchdog},
		{"inconclusive", classify(withErrMarks, "TestX", tr(false, "| === RUN   TestX"), nil, "10m", "0s"), clsInconclusive},
		{"plain fail", classify(withErrMarks, "TestX", tr(false, "| === RUN   TestX", "|     x_test.go:10: a", "| --- FAIL: TestX (0.01s)", "exit 1"), nil, "10m", "0s"), "fail (x_test.go:10)"},
	}
	for _, r := range rows {
		if got := failKey("TestX", r.oc); got != r.want {
			t.Errorf("%s: class %s (%s), key %q, want %q", r.name, r.oc.Class, r.oc.Reason, got, r.want)
		}
	}
}

// A bare "fail" key (no file:line, no panic, no trap) keeps only runs that
// fail the same way: the candidate that fails at a location, "fail
// (a_test.go:N)", is another failure, rejected, not kept to then fail the
// final check (exit 1, "did NOT reproduce"). The shrink exits 0 with a plan
// of 2 or more faults (the fixture's bare failure needs two errors).
func TestShrinkExecBareFailKey(t *testing.T) {
	rec := shrinkkeySeed(t)
	plan := filepath.Join(t.TempDir(), "s.json")
	var so, se bytes.Buffer
	rc := shrinkCmd([]string{"-exec", rec.Trace, "-o", plan, "-budget", "30"}, &so, &se)
	if rc != 0 || !strings.Contains(so.String(), `keeps "fail" (trace `) {
		t.Fatalf("seed %d (%d faults): shrink rc %d, want 0 keeping the bare \"fail\"\nstdout:\n%s\nstderr:\n%s", rec.Seed, rec.FaultsInjected, rc, so.String(), se.String())
	}
	if strings.Contains(se.String(), "KEPT     faults=1 ") {
		t.Errorf("a 1-fault candidate (the located failure) was kept:\n%s", se.String())
	}
	b, err := os.ReadFile(plan)
	if err != nil {
		t.Fatal(err)
	}
	p, _, err := host.ParsePlan(b)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Faults) < 2 {
		t.Errorf("shrunk to %d faults; the bare failure needs 2", len(p.Faults))
	}
}

// shrinkSummary matches shrink -exec's summary line: its run count and
// whatever follows the trace hash.
var shrinkSummary = regexp.MustCompile(`(?m)^mangosim shrink: exec:TestTwoErrors: \d+ -> \d+ faults in (\d+) runs, keeps "fail" \(trace [0-9a-f]{12}\)(.*)$`)

// A shrink -exec cut short by -budget says so on its summary line; one that
// finished does not. The finished run's count R is the boundary: -budget R
// finishes, R-1 is cut (the final replay check is one of the budget).
func TestShrinkExecBudgetNote(t *testing.T) {
	rec := shrinkkeySeed(t)
	run := func(budget int) (int, string) {
		t.Helper()
		var so, se bytes.Buffer
		rc := shrinkCmd([]string{"-exec", rec.Trace, "-o", filepath.Join(t.TempDir(), "s.json"), "-budget", strconv.Itoa(budget), "-q"}, &so, &se)
		m := shrinkSummary.FindStringSubmatch(so.String())
		if rc != 0 || m == nil {
			t.Fatalf("-budget %d: rc %d, no summary line\nstdout:\n%s\nstderr:\n%s", budget, rc, so.String(), se.String())
		}
		n, _ := strconv.Atoi(m[1])
		return n, m[2]
	}
	const note = " (budget reached: may not be minimal; raise -budget)"
	full, tail := run(40)
	if tail != "" || full >= 40 {
		t.Fatalf("-budget 40: %d runs, tail %q: want a finished shrink, no note", full, tail)
	}
	for _, r := range []struct {
		budget int
		note   bool
	}{{full - 1, true}, {full, false}, {full + 1, false}, {2, true}} {
		if _, tail := run(r.budget); (tail == note) != r.note || tail != "" && tail != note {
			t.Errorf("-budget %d (finished in %d): summary tail %q, want note %v", r.budget, full, tail, r.note)
		}
	}
}
