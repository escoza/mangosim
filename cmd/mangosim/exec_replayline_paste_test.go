package main

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The plan replay lines (mangosim exec's report, mangosim shrink -exec) carry
// the knobs the trace header records (P5). The tests here run the printed
// lines the way a user pastes them; exec_replayline_test.go covers the helper
// both printers share.

// chargedKnobs is what a replay line of a run chargedRecord recorded sets
// before ` mangosim exec `: MANGOSIM_CLOCK_CHARGE=1us, the hunt's knob.
const chargedKnobs = " MANGOSIM_CLOCK_CHARGE=1us"

// chargedRecord records TestSpin of the clockspin fixture under
// MANGOSIM_FAULTS=disk and MANGOSIM_CLOCK_CHARGE=1us and returns its first
// failing record. TestSpin spins on the clock (time.Since): with the charge
// on, the clock moves and it takes one branch; with the charge off, the
// other. So the knob is part of its trace, and the same plan file run
// without it (a plan carries the fault tune, not the clock charge) is
// another trace: a replay line that drops the knob cannot pass the tests
// below by accident.
func chargedRecord(t *testing.T) *execRecord {
	t.Helper()
	const test = "TestSpin"
	wasm := buildTestWasm(t, filepath.Join(testWd, clockspinDir))
	env := map[string]string{"MANGOSIM_FAULTS": "disk", "MANGOSIM_SEEDS": "1:3", "MANGOSIM_J": "2", "MANGOSIM_CLOCK_CHARGE": "1us"}
	rc, out, rep := runExec(t, clockspinDir, wasm, env, "-test.run=^"+test+"$")
	tt := testByName(rep, test)
	if rc != 1 || tt == nil || firstSeed(tt, clsFail) == nil {
		t.Fatalf("recording under%s: exit %d, no failing seed of %s\n%s", chargedKnobs, rc, test, out)
	}
	rec := firstSeed(tt, clsFail)
	if rec.PlanReplay == "" || rec.FaultPlan == "" {
		t.Fatalf("%s seed %d (%s): no plan, so no plan replay line\n%s", test, rec.Seed, rec.Class, out)
	}
	_, out, rep = runExec(t, clockspinDir, wasm, map[string]string{"MANGOSIM_PLAN": rec.FaultPlan}, "-test.run=^"+test+"$")
	if tt = testByName(rep, test); tt == nil || len(tt.Seeds) != 1 || tt.Seeds[0].TraceSHA256 == "" || tt.Seeds[0].TraceSHA256 == rec.TraceSHA256 {
		got := ""
		if tt != nil && len(tt.Seeds) == 1 {
			got = tt.Seeds[0].TraceSHA256
		}
		t.Fatalf("precondition: the plan without%s gave trace %s; the recorded run with it is %s. The knob does not move this fixture's trace, so a replay line that drops it would not be caught\n%s", chargedKnobs, got, rec.TraceSHA256, out)
	}
	return rec
}

// pasteEnv is this process's environment as a shell that inherits no mangosim
// setting: every variable but MANGOSIM_*, with bin's directory first on PATH.
//
// The one MANGOSIM_ variable it sets is MANGOSIM_CACHE, the test's compile
// cache: where compiled code is kept is no run setting (it records no header
// key, TestExecReplayLineHeaderKeys), and without it the pasted exec would
// compile into the user cache dir, which a test run must not grow.
func pasteEnv(bin string) []string {
	env := []string{"PATH=" + filepath.Dir(bin) + string(os.PathListSeparator) + os.Getenv("PATH"), "MANGOSIM_CACHE=" + nightlyCache()}
	for _, kv := range os.Environ() {
		if name, _, _ := strings.Cut(kv, "="); name != "PATH" && !strings.HasPrefix(name, "MANGOSIM_") {
			env = append(env, kv)
		}
	}
	return env
}

// pastedReplayLine runs line, a replay line mangosim printed, the way a user
// pastes it: `bash -c line`, with mangosim (bin) first on PATH and this
// process's environment minus every MANGOSIM_ variable. It returns bash's
// exit code, the output, and the report the line's mangosim exec names in its
// last line. That report's directory is removed afterwards: a line without
// MANGOSIM_OUT writes under the module's mangosim-out, as it does for a user.
func pastedReplayLine(t *testing.T, bin, line string) (int, string, *execReport) {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	out := filepath.Join(moduleRoot(), "mangosim-out")
	_, statErr := os.Stat(out)
	var so, se bytes.Buffer
	c := exec.Command(bash, "-c", line)
	c.Dir = t.TempDir()
	c.Env = pasteEnv(bin)
	c.Stdout, c.Stderr = &so, &se
	rc := 0
	if err := c.Run(); err != nil {
		var ee *exec.ExitError
		if !errors.As(err, &ee) {
			t.Fatal(err)
		}
		rc = ee.ExitCode()
	}
	const last = "mangosim exec: report "
	i := strings.LastIndex(so.String(), last)
	if i < 0 {
		t.Fatalf("the pasted line printed no report line (exit %d):\n%s%s", rc, so.String(), se.String())
	}
	// The line ends at the verdict line after it.
	report, _, _ := strings.Cut(so.String()[i+len(last):], "\n")
	report = strings.TrimSpace(report)
	t.Cleanup(func() {
		os.RemoveAll(filepath.Dir(report))
		if errors.Is(statErr, fs.ErrNotExist) {
			os.RemoveAll(out)
		}
	})
	b, err := os.ReadFile(strings.TrimSuffix(report, ".md") + ".json")
	if err != nil {
		t.Fatal(err)
	}
	var rep execReport
	if err := json.Unmarshal(b, &rep); err != nil {
		t.Fatal(err)
	}
	return rc, so.String() + se.String(), &rep
}

// oneRecord is the single (test, seed) record of the report a pasted line's
// mangosim exec wrote, or nil when there is not exactly one.
func oneRecord(rep *execReport) *execRecord {
	if len(rep.Tests) != 1 || len(rep.Tests[0].Seeds) != 1 {
		return nil
	}
	return &rep.Tests[0].Seeds[0]
}

// wholeKnobs is what a replay line of a run wholeRecord recorded sets before
// ` mangosim exec `: the whole binary, no knob.
const wholeKnobs = " MANGOSIM_WHOLE=1"

// wholeRecord records the faults fixture's whole binary (MANGOSIM_WHOLE=1)
// under MANGOSIM_FAULTS=net, seeds 1 to 6, and returns its first failing
// record. The fixture has several tests, so a replay line that drops
// MANGOSIM_WHOLE=1 lists them and runs each alone: another report, with one
// record per test, and no record of the whole binary.
func wholeRecord(t *testing.T) *execRecord {
	t.Helper()
	wasm := buildTestWasm(t, filepath.Join(testWd, faultsDir))
	env := map[string]string{"MANGOSIM_WHOLE": "1", "MANGOSIM_FAULTS": "net", "MANGOSIM_SEEDS": "1:6", "MANGOSIM_J": "2"}
	_, out, rep := runExec(t, faultsDir, wasm, env)
	tt := testByName(rep, displayName(""))
	if tt == nil || len(rep.Tests) != 1 || firstSeed(tt, clsFaultFail) == nil {
		t.Fatalf("recording under%s: %d tests, no failing seed of the whole binary\n%s", wholeKnobs, len(rep.Tests), out)
	}
	rec := firstSeed(tt, clsFaultFail)
	if rec.PlanReplay == "" || rec.FaultPlan == "" {
		t.Fatalf("seed %d (%s): no plan, so no plan replay line\n%s", rec.Seed, rec.Class, out)
	}
	return rec
}

// checkExecPaste pastes rec's plan replay line (bin first on PATH, no
// MANGOSIM_ variable inherited) and wants the recorded run again: exit 1,
// one record of the same test, class and trace, and knobs set before
// ` mangosim exec `.
func checkExecPaste(t *testing.T, bin string, rec *execRecord, knobs string) {
	t.Helper()
	rc, out, rep := pastedReplayLine(t, bin, rec.PlanReplay)
	got := oneRecord(rep)
	if rc != 1 || got == nil {
		t.Fatalf("the pasted line: exit %d, %d tests in its report, want exit 1 (the fault failure again) and one record\nline: %s\n%s", rc, len(rep.Tests), rec.PlanReplay, out)
	}
	if got.Test != rec.Test || got.Class != rec.Class || got.TraceSHA256 != rec.TraceSHA256 {
		t.Fatalf("the pasted line ran %s, class %s, trace %s; the recorded run was %s, %s, %s\nline: %s\n%s", got.Test, got.Class, got.TraceSHA256, rec.Test, rec.Class, rec.TraceSHA256, rec.PlanReplay, out)
	}
	if head, _, ok := strings.Cut(rec.PlanReplay, " mangosim exec "); !ok || !strings.Contains(head, knobs) {
		t.Errorf("the line does not set%s before mangosim exec:\n%s", knobs, rec.PlanReplay)
	}
}

// TestExecReplayLineKnobs (P5): the plan replay line mangosim exec prints
// carries the knobs its trace header records. Pasted into a shell that
// inherits no MANGOSIM_ variable, it runs the recorded trace again (the
// hunt's symptom was another sha: cf74a511 for the recorded ebd76bfd).
func TestExecReplayLineKnobs(t *testing.T) {
	checkExecPaste(t, goldenBuildMangosim(t), chargedRecord(t), chargedKnobs)
}

// TestExecReplayLineWhole (P5): the plan replay line of a whole-binary run
// sets MANGOSIM_WHOLE=1, so pasted it runs the whole binary once more, not
// each of the fixture's tests alone (review 3358: 5 tests ran instead of
// the recorded trace).
func TestExecReplayLineWhole(t *testing.T) {
	checkExecPaste(t, goldenBuildMangosim(t), wholeRecord(t), wholeKnobs)
}

// shrinkReplayLine is the replay line in shrink -exec's output: what follows
// its `mangosim shrink: replay: ` label, the part a user pastes.
func shrinkReplayLine(t *testing.T, out string) string {
	t.Helper()
	const label = "mangosim shrink: replay: "
	for _, l := range strings.Split(out, "\n") {
		if rest, ok := strings.CutPrefix(l, label); ok {
			return rest
		}
	}
	t.Fatalf("no replay line in shrink's output:\n%s", out)
	return ""
}

// checkShrinkPaste shrinks rec's trace with mangosim shrink -exec, pastes the
// replay line it prints (bin first on PATH, no MANGOSIM_ variable inherited)
// and wants the shrunk plan's failure under the recorded knobs: one record of
// rec's test, class fail, whose trace is the one shrink's own last run of
// that plan had and printed, and knobs set before ` mangosim exec `.
func checkShrinkPaste(t *testing.T, bin string, rec *execRecord, knobs string) {
	t.Helper()
	var so, se bytes.Buffer
	if rc := shrinkCmd([]string{"-exec", rec.Trace, "-o", filepath.Join(t.TempDir(), "shrunk.json"), "-budget", "40", "-q"}, &so, &se); rc != 0 {
		t.Fatalf("mangosim shrink -exec: rc %d\n%s%s", rc, so.String(), se.String())
	}
	line := shrinkReplayLine(t, so.String())
	// The trace of shrink's final run of the written plan, as it printed it.
	const mark = "(trace "
	sum, _, _ := strings.Cut(so.String()[strings.LastIndex(so.String(), mark)+len(mark):], ")")
	if _, err := hex.DecodeString(sum); err != nil || len(sum) != 12 {
		t.Fatalf("shrink's summary does not end in a 12-hex trace sha (got %q, %v):\n%s", sum, err, so.String())
	}
	rc, out, rep := pastedReplayLine(t, bin, line)
	got := oneRecord(rep)
	if rc != 1 || got == nil {
		t.Fatalf("the pasted line: exit %d, %d tests in its report, want exit 1 (the fault failure again) and one record\nline: %s\n%s", rc, len(rep.Tests), line, out)
	}
	if got.Test != rec.Test || got.Class != rec.Class || !strings.HasPrefix(got.TraceSHA256, sum) {
		t.Fatalf("the pasted shrink line ran %s, class %s, trace %s; shrink's own last run of the plan was %s, %s, trace %s\nline: %s\n%s", got.Test, got.Class, got.TraceSHA256, rec.Test, rec.Class, sum, line, out)
	}
	if head, _, ok := strings.Cut(line, " mangosim exec "); !ok || !strings.Contains(head, knobs) {
		t.Errorf("the line does not set%s before mangosim exec:\n%s", knobs, line)
	}
}

// TestExecShrinkReplayLineKnobs (P5, the sibling the hunt did not
// reproduce): the replay line mangosim shrink -exec prints carries the same
// knobs, so pasted into a shell that inherits no MANGOSIM_ variable it runs
// the shrunk plan under the recorded ones.
func TestExecShrinkReplayLineKnobs(t *testing.T) {
	bin := goldenBuildMangosim(t)
	checkShrinkPaste(t, bin, chargedRecord(t), chargedKnobs)
}

// TestExecShrinkReplayLineWhole (P5): shrink -exec of a whole-binary trace
// prints a replay line with MANGOSIM_WHOLE=1, so pasted it runs the shrunk
// plan on the whole binary, not on each test alone.
func TestExecShrinkReplayLineWhole(t *testing.T) {
	bin := goldenBuildMangosim(t)
	checkShrinkPaste(t, bin, wholeRecord(t), wholeKnobs)
}
