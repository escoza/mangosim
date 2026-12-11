package main

import (
	"bytes"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"go.escoza.com/mangosim/host"
)

const (
	// knobsDir is the fixture of the knob package's exec tests: TestKnobsShow
	// and TestKnobsFail each draw knob a over 1 to 1000 (default 7) and knob
	// b among 10, 20 and 30 (default 3), and log "a=<n> b=<n>".
	knobsDir = "testdata/exec/knobs"
	// knobsFaults is the fault profile of the fault-fail rows
	// (exec_faults_test.go), under which a failing seed records a plan.
	knobsFaults = "disk"
)

var (
	// knobLineRE matches the EV knob line of a drawn or pinned knob, as the
	// guest wrote it.
	knobLineRE = regexp.MustCompile(`^EV knob name=(\S+) value=(-?\d+) from=(draw|pin)$`)
	// knobsLoggedRE is the fixture's log line.
	knobsLoggedRE = regexp.MustCompile(`a=(\d+) b=(\d+)`)
	// shrinkTraceRE is the trace hash mangosim shrink -exec prints for the
	// run it ended on.
	shrinkTraceRE = regexp.MustCompile(`\(trace ([0-9a-f]{12})\)`)
)

// knobLines returns the EV knob lines of a trace, cut from the host's
// "<time> <node> | " prefix, in trace order.
func knobLines(trace string) []string {
	var lines []string
	for _, l := range strings.Split(trace, "\n") {
		if _, text, ok := strings.Cut(l, " | "); ok && strings.HasPrefix(text, "EV knob ") {
			lines = append(lines, text)
		}
	}
	return lines
}

// knobsLogged returns the a and b the fixture's test logged in trace.
func knobsLogged(t *testing.T, trace string) (a, b string) {
	t.Helper()
	m := knobsLoggedRE.FindStringSubmatch(trace)
	if m == nil {
		t.Fatalf("the fixture logged no \"a=<n> b=<n>\" line:\n%s", trace)
	}
	return m[1], m[2]
}

// knobsTrace returns the header and the body of the trace at path.
func knobsTrace(t *testing.T, path string) (host.Header, string) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	h, body, err := host.ReadTraceFile(raw, host.TraceForView)
	if err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return h, string(body)
}

// planReplayEnv is the environment of a plan replay line for a seed of h:
// MANGOSIM_PLAN, and the guest variables the header recorded
// (replayEnvPrefix's rule), so the re-run draws what the recorded run drew.
// A plan that carries its own MANGOSIM_KNOBS pins (planKnobsArg) leaves the
// recorded value out, as replayEnvPrefix does: the plan file sets them.
func planReplayEnv(t *testing.T, h host.Header, plan string) map[string]string {
	t.Helper()
	b, err := os.ReadFile(plan)
	if err != nil {
		t.Fatal(err)
	}
	p, _, err := host.ParsePlan(b)
	if err != nil {
		t.Fatalf("%s: %v", plan, err)
	}
	_, planPins := planKnobsArg(p)
	env := map[string]string{"MANGOSIM_PLAN": plan}
	for _, kv := range h.Env {
		k, v, _ := strings.Cut(kv, "=")
		if !slices.Contains(execGuestEnv, k) || (k == knobsEnv && planPins) {
			continue
		}
		env[k] = v
	}
	return env
}

// runKnobs runs the fixture's test name under env, at seeds when seeds is
// not "" (a plan names its own), and returns its report entry and mangosim
// exec's output. The test fails at every seed it runs.
func runKnobs(t *testing.T, wasm, name, seeds string, env map[string]string) (*execTest, string) {
	t.Helper()
	if seeds != "" {
		env["MANGOSIM_SEEDS"] = seeds
	}
	rc, out, rep := runExec(t, knobsDir, wasm, env, "-test.run=^"+name+"$")
	tt := testByName(rep, name)
	if rc != 1 || tt == nil || tt.Rollup != rollStableFail || len(tt.Seeds) == 0 {
		t.Fatalf("%s under %v: exit %d, %+v; want exit 1 and stable-fail\n%s", name, env, rc, tt, out)
	}
	return tt, out
}

// firstDiff describes where a and b, two texts, first differ.
func firstDiff(a, b string) string {
	x, y := strings.Split(a, "\n"), strings.Split(b, "\n")
	n := min(len(x), len(y))
	for i := 0; i < n; i++ {
		if x[i] != y[i] {
			return fmt.Sprintf("line %d:\n  with the knob calls:    %q\n  without the knob calls: %q", i+1, x[i], y[i])
		}
	}
	return fmt.Sprintf("their first %d lines equal; %d and %d lines", n, len(x), len(y))
}

// shortHash is the first 12 hex digits of a trace hash, as mangosim prints
// it (s itself when it is shorter).
func shortHash(s string) string {
	if len(s) < 12 {
		return s
	}
	return s[:12]
}

// TestExecKnobsOff: with MANGOSIM_KNOBS unset the fixture's knobs are their
// defaults at every seed and no trace holds an EV knob line, so a harness
// that adds knob calls records what it recorded before.
func TestExecKnobsOff(t *testing.T) {
	wasm := buildTestWasm(t, knobsDir)
	tt, _ := runKnobs(t, wasm, "TestKnobsFail", "1:4", map[string]string{"MANGOSIM_J": "2"})
	if len(tt.Seeds) != 4 {
		t.Fatalf("%d seeds, want 4", len(tt.Seeds))
	}
	for _, s := range tt.Seeds {
		tr := mustRead(t, s.Trace)
		if lines := knobLines(tr); len(lines) != 0 {
			t.Errorf("seed %d: EV knob lines with MANGOSIM_KNOBS unset: %q", s.Seed, lines)
		}
		if a, b := knobsLogged(t, tr); a != "7" || b != "3" {
			t.Errorf("seed %d: a=%s b=%s, want the defaults 7 and 3", s.Seed, a, b)
		}
	}
}

// TestExecKnobsOffIdentical is the control for TestExecKnobsOff: with
// MANGOSIM_KNOBS unset, the trace of the test that asks for the knobs and
// the trace of the same test without the calls are equal at the same seed
// once the test's name is masked. Asking for a knob with draws off writes
// no line, draws nothing and moves no other line.
func TestExecKnobsOffIdentical(t *testing.T) {
	wasm := buildTestWasm(t, knobsDir)
	knobs, _ := runKnobs(t, wasm, "TestKnobsFail", "1:4", map[string]string{"MANGOSIM_J": "2"})
	plain, pout := runKnobs(t, wasm, "TestPlainFail", "1:4", map[string]string{"MANGOSIM_J": "2"})
	if len(knobs.Seeds) != 4 || len(plain.Seeds) != 4 {
		t.Fatalf("%d and %d seeds, want 4 of each\n%s", len(knobs.Seeds), len(plain.Seeds), pout)
	}
	for i := range knobs.Seeds {
		a, b := &knobs.Seeds[i], &plain.Seeds[i]
		if a.Seed != b.Seed {
			t.Fatalf("seed %d beside seed %d", a.Seed, b.Seed)
		}
		_, kb := knobsTrace(t, a.Trace)
		_, pb := knobsTrace(t, b.Trace)
		kb = strings.ReplaceAll(kb, "TestKnobsFail", "TEST")
		pb = strings.ReplaceAll(pb, "TestPlainFail", "TEST")
		if kb != pb {
			t.Errorf("seed %d: the trace with the knob calls and the one without differ; %s", a.Seed, firstDiff(kb, pb))
		}
	}
}

// TestExecKnobsDraw: under MANGOSIM_KNOBS=draw every seed's trace holds one
// EV knob line for a and one for b, each from=draw and equal to the value
// the test logged, and a takes at least two values over 8 seeds.
func TestExecKnobsDraw(t *testing.T) {
	wasm := buildTestWasm(t, knobsDir)
	tt, _ := runKnobs(t, wasm, "TestKnobsFail", "1:8", map[string]string{"MANGOSIM_KNOBS": "draw", "MANGOSIM_J": "4"})
	if len(tt.Seeds) != 8 {
		t.Fatalf("%d seeds, want 8", len(tt.Seeds))
	}
	distinct := map[string]bool{}
	for _, s := range tt.Seeds {
		tr := mustRead(t, s.Trace)
		knobs := map[string]string{} // by name: "<from> <value>"
		for _, l := range knobLines(tr) {
			m := knobLineRE.FindStringSubmatch(l)
			if m == nil {
				t.Errorf("seed %d: knob line %q is not \"EV knob name=<n> value=<v> from=<draw|pin>\"", s.Seed, l)
				continue
			}
			knobs[m[1]] = m[3] + " " + m[2]
		}
		a, b := knobsLogged(t, tr)
		if knobs["a"] != "draw "+a || knobs["b"] != "draw "+b {
			t.Errorf("seed %d: the test logged a=%s b=%s, but the trace's knob lines are %v", s.Seed, a, b, knobs)
			continue
		}
		distinct[a] = true
	}
	if len(distinct) < 2 {
		t.Errorf("a took %d value(s) over 8 seeds (%v); want at least 2: the guest's seed source gave every seed the same draw", len(distinct), distinct)
	}
}

// TestExecKnobsHeader: under draw the trace header's environment records
// MANGOSIM_KNOBS, which a replay runs with. The seed's plan now pins the
// drawn values (K2), so its plan replay line names the plan and does not
// repeat the variable. MANGOSIM_FAULTS_MIN=1 gives every seed a fault, so
// every seed has a plan replay line to read.
func TestExecKnobsHeader(t *testing.T) {
	wasm := buildTestWasm(t, knobsDir)
	tt, _ := runKnobs(t, wasm, "TestKnobsFail", "1:4", map[string]string{
		"MANGOSIM_KNOBS": "draw", "MANGOSIM_FAULTS": knobsFaults, "MANGOSIM_FAULTS_MIN": "1", "MANGOSIM_J": "2"})
	var rec *execRecord
	for i := range tt.Seeds {
		if tt.Seeds[i].PlanReplay != "" {
			rec = &tt.Seeds[i]
			break
		}
	}
	if rec == nil {
		t.Fatalf("no seed of 1:4 recorded a plan replay line under MANGOSIM_FAULTS=%s with MANGOSIM_FAULTS_MIN=1", knobsFaults)
	}
	if strings.Contains(rec.PlanReplay, " MANGOSIM_KNOBS=") {
		t.Errorf("plan replay line repeats MANGOSIM_KNOBS although the plan pins the values:\n%s", rec.PlanReplay)
	}
	if h, _ := knobsTrace(t, rec.Trace); !slices.Contains(h.Env, "MANGOSIM_KNOBS=draw") {
		t.Errorf("the trace header's environment %q does not hold MANGOSIM_KNOBS=draw", h.Env)
	}
}

// TestExecKnobsStable is the probe the knob package was built behind: the
// EV knob lines of a failing seed under MANGOSIM_KNOBS=draw and the disk
// fault profile are the same in the recorded trace, in mangosim replay of
// it, in the re-run of its plan file, and in the run mangosim shrink -exec
// ends on. A knob's value sits where its seed's draw falls in the guest's
// own randomness, so a replay, a plan re-run or a shrink that drew other
// values would need the values pinned in the plan before anything is built
// on them. The plan now pins them (opPlan), so a plan re-run resolves the
// recorded values with from=pin; only their values are guaranteed, because a
// pinned run consumes no knob seed. MANGOSIM_FAULTS_MIN=1 gives the first
// failing seed a fault, so its plan exists and the shrink has one to try.
func TestExecKnobsStable(t *testing.T) {
	wasm := buildTestWasm(t, knobsDir)
	tt, out := runKnobs(t, wasm, "TestKnobsFail", "1:4", map[string]string{
		"MANGOSIM_KNOBS": "draw", "MANGOSIM_FAULTS": knobsFaults, "MANGOSIM_FAULTS_MIN": "1", "MANGOSIM_J": "2"})
	rec := firstSeed(tt, clsFail)
	if rec == nil || rec.FaultPlan == "" || rec.FaultsInjected == 0 || len(rec.TraceSHA256) < 12 {
		t.Fatalf("no failing seed with an injected fault and a plan:\n%s", out)
	}
	orig := knobLines(mustRead(t, rec.Trace))
	if len(orig) != 2 {
		t.Fatalf("seed %d: knob lines %q, want one for a and one for b", rec.Seed, orig)
	}
	h, _ := knobsTrace(t, rec.Trace)
	t.Logf("(a) seed %d, %d faults injected, trace %s: %q", rec.Seed, rec.FaultsInjected, shortHash(rec.TraceSHA256), orig)

	// (b) mangosim replay <trace>. The replayed run fails as the recorded
	// one did, so replay exits 1 (TestExecFaultsDisk reads it so), and it
	// says the trace is identical; the replayed run's own trace is read
	// back to show the lines.
	var so, se bytes.Buffer
	if rc, oc := replayFile(rec.Trace, "", "", &so, &se); rc != 1 || !strings.Contains(so.String(), "identical trace "+rec.TraceSHA256) {
		t.Errorf("(b) mangosim replay %s: rc %d; want 1 (the replayed failure) and an identical trace\n%s%s", rec.Trace, rc, so.String(), se.String())
	} else if oc != nil && oc.Result != nil {
		if lines := knobLines(string(oc.Result.Trace)); !slices.Equal(lines, orig) {
			t.Errorf("(b) the replayed run's knob lines %q, want the recorded %q", lines, orig)
		}
	}

	// (c) the plan replay line's re-run. The plan pins the drawn values, so
	// the re-run resolves them with from=pin instead of drawing; only the
	// values are guaranteed. A pinned run consumes no knob seed, so the
	// guest's later random draws can differ and the trace hash need not equal
	// the recorded one (plan risk: stream position).
	pt, pout := runKnobs(t, wasm, "TestKnobsFail", "", planReplayEnv(t, h, rec.FaultPlan))
	if len(pt.Seeds) != 1 {
		t.Fatalf("(c) the MANGOSIM_PLAN re-run recorded %d seeds, want 1\n%s", len(pt.Seeds), pout)
	}
	pr := &pt.Seeds[0]
	plines := knobLines(mustRead(t, pr.Trace))
	t.Logf("(c) MANGOSIM_PLAN re-run: trace %s, %q", shortHash(pr.TraceSHA256), plines)
	if !maps.Equal(knobValues(plines), knobValues(orig)) {
		t.Errorf("(c) the MANGOSIM_PLAN re-run's knob values %v, want the recorded %v", knobValues(plines), knobValues(orig))
	}
	for name, kl := range knobLinesByName(plines) {
		if kl.from != "pin" {
			t.Errorf("(c) the MANGOSIM_PLAN re-run's knob %s is from=%s, want pin", name, kl.from)
		}
	}

	// (d) mangosim shrink -exec <trace>: the run it ends on, replayed from
	// the plan it wrote, as its own replay line says. -unrandomise=false
	// keeps K2's pins: TestKnobsFail fails whatever the knobs, so K3's
	// default reset would drop both (TestShrinkExecKnobAllReset).
	shrunk := filepath.Join(t.TempDir(), "shrunk.json")
	so, se = bytes.Buffer{}, bytes.Buffer{}
	if rc := shrinkCmd([]string{"-exec", rec.Trace, "-o", shrunk, "-budget", "40", "-q", "-unrandomise=false"}, &so, &se); rc != 0 {
		t.Fatalf("(d) mangosim shrink -exec: rc %d\n%s%s", rc, so.String(), se.String())
	}
	m := shrinkTraceRE.FindStringSubmatch(so.String())
	if m == nil {
		t.Fatalf("(d) mangosim shrink -exec printed no final trace:\n%s%s", so.String(), se.String())
	}
	t.Logf("(d) %s", strings.TrimSpace(so.String()))
	st, sout := runKnobs(t, wasm, "TestKnobsFail", "", planReplayEnv(t, h, shrunk))
	if len(st.Seeds) != 1 {
		t.Fatalf("(d) the shrunk plan's re-run recorded %d seeds, want 1\n%s", len(st.Seeds), sout)
	}
	sr := &st.Seeds[0]
	slines := knobLines(mustRead(t, sr.Trace))
	t.Logf("(d) the shrunk plan's re-run: trace %s, %q", shortHash(sr.TraceSHA256), slines)
	// Both the shrunk run and this re-run of its plan run under the same
	// pins, so the trace hashes agree; the values are the recorded ones, now
	// from=pin.
	if !strings.HasPrefix(sr.TraceSHA256, m[1]) {
		t.Errorf("(d) the shrunk plan's re-run made trace %s; shrink ended on %s", sr.TraceSHA256, m[1])
	}
	if !maps.Equal(knobValues(slines), knobValues(orig)) {
		t.Errorf("(d) the shrunk run's knob values %v, want the recorded %v", knobValues(slines), knobValues(orig))
	}
	for name, kl := range knobLinesByName(slines) {
		if kl.from != "pin" {
			t.Errorf("(d) the shrunk run's knob %s is from=%s, want pin", name, kl.from)
		}
	}
}
