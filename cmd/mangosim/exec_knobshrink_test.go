package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/shrink"
)

// TestParseKnobPinsRows: parseKnobPins reads a plan's MANGOSIM_KNOBS into the
// shrink's knobs in list order and refuses every value that is not a pin
// list: the empty one, everything knobparse.Parse refuses (an empty token,
// no "=", a non-int value, a doubled name, a name with whitespace, a
// trailing comma, an "off" form with anything after or around it, the
// look-alikes "OFF" and "\ta=1"), and every draw form, since under draw an
// unpinned name is drawn. "off" is the empty form, and a pin's value is
// canonicalized to what the parser read ("a=01" pins 1).
func TestParseKnobPinsRows(t *testing.T) {
	for _, c := range []struct {
		v     string
		knobs []shrink.Knob
		ok    bool
	}{
		{"a=1", []shrink.Knob{{Flag: "a", Value: "1"}}, true},
		{"a=1,b=20", []shrink.Knob{{Flag: "a", Value: "1"}, {Flag: "b", Value: "20"}}, true},
		{"b=20,a=1", []shrink.Knob{{Flag: "b", Value: "20"}, {Flag: "a", Value: "1"}}, true},
		{"a=-3", []shrink.Knob{{Flag: "a", Value: "-3"}}, true},
		{"a=01", []shrink.Knob{{Flag: "a", Value: "1"}}, true}, // the parser's int, canonicalized
		{"off", nil, true},
		{"", nil, false},
		{"draw", nil, false},
		{"draw,a=1", nil, false},
		{"draw,a=1,b=20", nil, false},
		{"a", nil, false},
		{"a=x", nil, false},
		{"a=1,,b=2", nil, false},
		{",", nil, false},
		{"=1", nil, false},
		{"a=1,a=2", nil, false},
		{"a=1,a=1", nil, false},
		{"a=1,b=2,a=1", nil, false},
		{"a=1,", nil, false},
		{"draw,", nil, false},
		{"a=1,draw", nil, false},
		{"draw,draw", nil, false},
		{" a=1", nil, false},
		{"a=1 ", nil, false},
		{"\ta=1", nil, false},
		{"a=1\t", nil, false},
		{"off,a=1", nil, false},
		{"off ", nil, false},
		{"OFF", nil, false},
	} {
		knobs, ok := parseKnobPins(c.v)
		if ok != c.ok || !slices.Equal(knobs, c.knobs) {
			t.Errorf("parseKnobPins(%q) = %v, ok %v; want %v, ok %v", c.v, knobs, ok, c.knobs, c.ok)
		}
	}
}

// TestKnobPlanRows: knobPlan returns the plan itself for a candidate with no
// knobs, rewrites MANGOSIM_KNOBS from the candidate's knobs (dropping any old
// argument), and writes "off" when every knob is reset. An argument whose name
// only starts with MANGOSIM_KNOBS stays: a longer name, a bare name, another
// argument's value. The input plan is not modified.
func TestKnobPlanRows(t *testing.T) {
	knob := func(flag, value string) shrink.Knob { return shrink.Knob{Flag: flag, Value: value} }
	for _, c := range []struct {
		name string
		cand shrink.Candidate
		want []string // the resulting Args
	}{
		{"nil knobs", shrink.Candidate{Plan: &host.Plan{Args: []string{"MANGOSIM_FAULTS=disk"}}}, []string{"MANGOSIM_FAULTS=disk"}},
		{"both reset", shrink.Candidate{Plan: &host.Plan{Args: []string{"MANGOSIM_FAULTS=disk"}}, Knobs: []shrink.Knob{knob("a", ""), knob("b", "")}}, []string{"MANGOSIM_FAULTS=disk", "MANGOSIM_KNOBS=off"}},
		{"one reset", shrink.Candidate{Plan: &host.Plan{Args: []string{"MANGOSIM_FAULTS=disk"}}, Knobs: []shrink.Knob{knob("a", ""), knob("b", "20")}}, []string{"MANGOSIM_FAULTS=disk", "MANGOSIM_KNOBS=b=20"}},
		{"none reset", shrink.Candidate{Plan: &host.Plan{Args: []string{"MANGOSIM_FAULTS=disk"}}, Knobs: []shrink.Knob{knob("a", "1"), knob("b", "20")}}, []string{"MANGOSIM_FAULTS=disk", "MANGOSIM_KNOBS=a=1,b=20"}},
		{"old argument dropped", shrink.Candidate{Plan: &host.Plan{Args: []string{"MANGOSIM_FAULTS=disk", "MANGOSIM_KNOBS=a=9", "MANGOSIM_SCHED=pct:3"}}, Knobs: []shrink.Knob{knob("a", "1")}}, []string{"MANGOSIM_FAULTS=disk", "MANGOSIM_SCHED=pct:3", "MANGOSIM_KNOBS=a=1"}},
		{"two old arguments dropped", shrink.Candidate{Plan: &host.Plan{Args: []string{"MANGOSIM_KNOBS=a=9", "MANGOSIM_FAULTS=disk", "MANGOSIM_KNOBS=a=8"}}, Knobs: []shrink.Knob{knob("a", "1")}}, []string{"MANGOSIM_FAULTS=disk", "MANGOSIM_KNOBS=a=1"}},
		{"only old arguments", shrink.Candidate{Plan: &host.Plan{Args: []string{"MANGOSIM_KNOBS=a=9", "MANGOSIM_KNOBS=off"}}, Knobs: []shrink.Knob{knob("a", "")}}, []string{"MANGOSIM_KNOBS=off"}},
		{"near miss: longer name", shrink.Candidate{Plan: &host.Plan{Args: []string{"MANGOSIM_KNOBSX=1"}}, Knobs: []shrink.Knob{knob("a", "1")}}, []string{"MANGOSIM_KNOBSX=1", "MANGOSIM_KNOBS=a=1"}},
		{"near miss: no equals sign", shrink.Candidate{Plan: &host.Plan{Args: []string{"MANGOSIM_KNOBS"}}, Knobs: []shrink.Knob{knob("a", "1")}}, []string{"MANGOSIM_KNOBS", "MANGOSIM_KNOBS=a=1"}},
		{"near miss: another argument's value", shrink.Candidate{Plan: &host.Plan{Args: []string{"X=MANGOSIM_KNOBS=a=1"}}, Knobs: []shrink.Knob{knob("a", "1")}}, []string{"X=MANGOSIM_KNOBS=a=1", "MANGOSIM_KNOBS=a=1"}},
	} {
		in := c.cand.Plan
		before := slices.Clone(in.Args)
		got := knobPlan(c.cand)
		if !slices.Equal(got.Args, c.want) {
			t.Errorf("%s: knobPlan args %q, want %q", c.name, got.Args, c.want)
		}
		if c.cand.Knobs != nil && got == in {
			t.Errorf("%s: knobPlan returned the input plan, want a clone", c.name)
		}
		if !slices.Equal(in.Args, before) {
			t.Errorf("%s: knobPlan modified the input plan: %q, was %q", c.name, in.Args, before)
		}
		var pins int
		for _, a := range got.Args {
			if strings.HasPrefix(a, knobsEnv+"=") {
				pins++
			}
		}
		if c.cand.Knobs != nil && pins != 1 {
			t.Errorf("%s: knobPlan args %q carry %d %s arguments, want exactly 1", c.name, got.Args, pins, knobsEnv)
		}
	}
}

// TestStripKnobPlanArgRows: stripKnobPlanArg returns a clone of the plan with
// every MANGOSIM_KNOBS argument removed and every other argument kept: one
// argument at the start, the middle or the end, two of them with another
// argument between, every argument, or none. The near misses stay: a longer
// name, a bare name without "=", and a name that is another argument's value.
// The input plan is not modified.
func TestStripKnobPlanArgRows(t *testing.T) {
	for _, c := range []struct {
		name string
		args []string
		want []string
	}{
		{"empty", nil, []string{}},
		{"no knob argument", []string{"MANGOSIM_FAULTS=disk"}, []string{"MANGOSIM_FAULTS=disk"}},
		{"one at the start", []string{"MANGOSIM_KNOBS=a=9", "MANGOSIM_FAULTS=disk"}, []string{"MANGOSIM_FAULTS=disk"}},
		{"one in the middle", []string{"MANGOSIM_FAULTS=disk", "MANGOSIM_KNOBS=a=9", "MANGOSIM_SCHED=pct:3"}, []string{"MANGOSIM_FAULTS=disk", "MANGOSIM_SCHED=pct:3"}},
		{"one at the end", []string{"MANGOSIM_FAULTS=disk", "MANGOSIM_KNOBS=a=9"}, []string{"MANGOSIM_FAULTS=disk"}},
		{"two old arguments", []string{"MANGOSIM_KNOBS=a=9", "MANGOSIM_FAULTS=disk", "MANGOSIM_KNOBS=a=8"}, []string{"MANGOSIM_FAULTS=disk"}},
		{"every argument a knob argument", []string{"MANGOSIM_KNOBS=a=1", "MANGOSIM_KNOBS=off"}, []string{}},
		{"near miss: longer name", []string{"MANGOSIM_KNOBSX=1"}, []string{"MANGOSIM_KNOBSX=1"}},
		{"near miss: no equals sign", []string{"MANGOSIM_KNOBS"}, []string{"MANGOSIM_KNOBS"}},
		{"near miss: another argument's value", []string{"X=MANGOSIM_KNOBS=a=1"}, []string{"X=MANGOSIM_KNOBS=a=1"}},
	} {
		in := &host.Plan{Args: slices.Clone(c.args)}
		before := slices.Clone(in.Args)
		got := stripKnobPlanArg(in)
		if !slices.Equal(got.Args, c.want) {
			t.Errorf("%s: stripKnobPlanArg args %q, want %q", c.name, got.Args, c.want)
		}
		if got == in {
			t.Errorf("%s: stripKnobPlanArg returned the input plan, want a clone", c.name)
		}
		if !slices.Equal(in.Args, before) {
			t.Errorf("%s: stripKnobPlanArg modified the input plan: %q, was %q", c.name, in.Args, before)
		}
	}
}

// knobsShrinkPlan shrinks trace with -exec and returns the plan it wrote.
func knobsShrinkPlan(t *testing.T, trace string, extra ...string) (*host.Plan, string, string) {
	t.Helper()
	shrunk := filepath.Join(t.TempDir(), "shrunk.json")
	var so, se bytes.Buffer
	args := append([]string{"-exec", trace, "-o", shrunk, "-budget", "40"}, extra...)
	if rc := shrinkCmd(args, &so, &se); rc != 0 {
		t.Fatalf("mangosim shrink -exec %s: rc %d\n%s%s", trace, rc, so.String(), se.String())
	}
	b, err := os.ReadFile(shrunk)
	if err != nil {
		t.Fatal(err)
	}
	p, _, err := host.ParsePlan(b)
	if err != nil {
		t.Fatalf("%s: %v", shrunk, err)
	}
	return p, so.String(), se.String()
}

// knobArg returns the plan's single MANGOSIM_KNOBS argument, or "" when it
// has none, and fails when it has more than one.
func knobArg(t *testing.T, p *host.Plan) string {
	t.Helper()
	var got []string
	for _, a := range p.Args {
		if strings.HasPrefix(a, knobsEnv+"=") {
			got = append(got, a)
		}
	}
	if len(got) > 1 {
		t.Fatalf("the plan args %q hold %d %s arguments, want at most 1", p.Args, len(got), knobsEnv)
	}
	if len(got) == 0 {
		return ""
	}
	return strings.TrimPrefix(got[0], knobsEnv+"=")
}

// TestShrinkExecKnobNeeded: TestKnobsNeedA fails only while a is not its
// default, so the shrink keeps a and resets b. The shrunk plan pins a alone
// (pins-only: the reset of b is its default), the summary names the kept and
// the reset knob, and without -q the first accepted step is the reset of b,
// before any fault is removed.
func TestShrinkExecKnobNeeded(t *testing.T) {
	wasm := buildTestWasm(t, knobsDir)
	tt, out := runKnobs(t, wasm, "TestKnobsNeedA", "1:1", map[string]string{
		"MANGOSIM_KNOBS": "draw", "MANGOSIM_FAULTS": knobsFaults, "MANGOSIM_FAULTS_MIN": "1", "MANGOSIM_J": "1"})
	rec := firstSeed(tt, clsFail)
	if rec == nil || rec.FaultPlan == "" {
		t.Fatalf("no failing seed with a plan:\n%s", out)
	}
	trace := mustRead(t, rec.Trace)
	a, b := knobsLogged(t, trace)
	if a == "0" || b == "0" {
		t.Fatalf("seed %d drew a=%s b=%s, want both drawn away from the default 0", rec.Seed, a, b)
	}

	p, so, _ := knobsShrinkPlan(t, rec.Trace, "-q")
	if got, want := knobArg(t, p), "a="+a; got != want {
		t.Errorf("the shrunk plan holds %s=%q, want %q", knobsEnv, got, want)
	}
	if want := fmt.Sprintf("mangosim shrink: knobs: kept a=%s; reset b\n", a); !strings.Contains(so, want) {
		t.Errorf("stdout has no %q line:\n%s", strings.TrimSuffix(want, "\n"), so)
	}

	// Without -q, the library logs every run: the first KEPT step is b's
	// reset, and it comes before any fault-removal step.
	_, _, se := knobsShrinkPlan(t, rec.Trace)
	want := fmt.Sprintf("un-randomised: b %s -> default", b)
	kept, drop := -1, -1
	lines := strings.Split(se, "\n")
	for i, l := range lines {
		if kept < 0 && strings.Contains(l, "KEPT") {
			kept = i
		}
		if drop < 0 && strings.Contains(l, "drop faults") {
			drop = i
		}
	}
	if kept < 0 {
		t.Fatalf("stderr has no accepted step:\n%s", se)
	}
	if !strings.Contains(lines[kept], want) {
		t.Errorf("the first accepted step is %q, want it to hold %q", lines[kept], want)
	}
	if drop >= 0 && drop < kept {
		t.Errorf("a fault-removal step comes before the knob reset:\n%s", se)
	}
}

// TestShrinkExecKnobAllReset: TestKnobsFail fails whatever the knobs, so the
// shrink resets both. The shrunk plan says MANGOSIM_KNOBS=off (both knobs at
// their default), the replay line does not repeat the recorded value (the
// plan carries the argument), and -unrandomise=false keeps K2's pins.
func TestShrinkExecKnobAllReset(t *testing.T) {
	wasm := buildTestWasm(t, knobsDir)
	tt, out := runKnobs(t, wasm, "TestKnobsFail", "1:1", map[string]string{
		"MANGOSIM_KNOBS": "draw", "MANGOSIM_FAULTS": knobsFaults, "MANGOSIM_FAULTS_MIN": "1", "MANGOSIM_J": "1"})
	rec := firstSeed(tt, clsFail)
	if rec == nil || rec.FaultPlan == "" {
		t.Fatalf("no failing seed with a plan:\n%s", out)
	}
	trace := mustRead(t, rec.Trace)
	a, b := knobsLogged(t, trace)

	p, so, _ := knobsShrinkPlan(t, rec.Trace, "-q")
	if got := knobArg(t, p); got != "off" {
		t.Errorf("the shrunk plan holds %s=%q, want off", knobsEnv, got)
	}
	if want := "mangosim shrink: knobs: kept none; reset a, b\n"; !strings.Contains(so, want) {
		t.Errorf("stdout has no %q line:\n%s", strings.TrimSuffix(want, "\n"), so)
	}
	for _, l := range strings.Split(so, "\n") {
		if strings.HasPrefix(l, "mangosim shrink: replay: ") && strings.Contains(l, knobsEnv+"=") {
			t.Errorf("the replay line repeats %s although the plan carries it:\n%s", knobsEnv, l)
		}
	}

	// -unrandomise=false keeps the plan's K2 pins unchanged.
	kept, _, _ := knobsShrinkPlan(t, rec.Trace, "-q", "-unrandomise=false")
	want := "a=" + a + ",b=" + b
	if got := knobArg(t, kept); got != want {
		t.Errorf("-unrandomise=false: the shrunk plan holds %s=%q, want %q", knobsEnv, got, want)
	}
}

// TestShrinkExecKnobOne: the one-knob fixture TestKnobsNeedOne fails only
// while a is not its default, so the reset of a is rejected and the shrink
// keeps a. The knobs line names a kept and none reset, and the attempted
// reset appears in the log: a start plan with one pin still goes through the
// un-randomise step (a mutant that skips a single-pin plan has neither).
func TestShrinkExecKnobOne(t *testing.T) {
	wasm := buildTestWasm(t, knobsDir)
	tt, out := runKnobs(t, wasm, "TestKnobsNeedOne", "1:1", map[string]string{
		"MANGOSIM_KNOBS": "draw", "MANGOSIM_FAULTS": knobsFaults, "MANGOSIM_FAULTS_MIN": "1", "MANGOSIM_J": "1"})
	rec := firstSeed(tt, clsFail)
	if rec == nil || rec.FaultPlan == "" {
		t.Fatalf("no failing seed with a plan:\n%s", out)
	}
	h, _ := knobsTrace(t, rec.Trace)
	v, ok := planKnobsArg(h.Plan)
	if !ok || !strings.HasPrefix(v, "a=") {
		t.Fatalf("the recorded plan pins %q, want a single a=<v>", v)
	}
	a := strings.TrimPrefix(v, "a=")

	p, so, se := knobsShrinkPlan(t, rec.Trace)
	if got, want := knobArg(t, p), "a="+a; got != want {
		t.Errorf("the shrunk plan holds %s=%q, want %q", knobsEnv, got, want)
	}
	if want := fmt.Sprintf("mangosim shrink: knobs: kept a=%s; reset none\n", a); !strings.Contains(so, want) {
		t.Errorf("stdout has no %q line:\n%s", strings.TrimSuffix(want, "\n"), so)
	}
	if want := fmt.Sprintf("un-randomised: a %s -> default", a); !strings.Contains(se, want) {
		t.Errorf("stderr has no %q step:\n%s", want, se)
	}
}

// TestStartKnobPinsRows: startKnobPins strips a pin list into the shrink's
// knobs, and returns the plan itself with no knobs for no argument, "off",
// -unrandomise=false, or a value that is not a pin list (which prints the
// note). A plan with two MANGOSIM_KNOBS arguments reads the last and strips
// both, and so does a plan whose only such argument is not its last
// argument.
func TestStartKnobPinsRows(t *testing.T) {
	for _, c := range []struct {
		name        string
		args        []string
		unrandomise bool
		wantArgs    []string
		knobs       []shrink.Knob
		note        bool
	}{
		{"no argument", []string{"MANGOSIM_FAULTS=disk"}, true, []string{"MANGOSIM_FAULTS=disk"}, nil, false},
		{"one pin", []string{"MANGOSIM_FAULTS=disk", "MANGOSIM_KNOBS=a=1"}, true, []string{"MANGOSIM_FAULTS=disk"}, []shrink.Knob{{Flag: "a", Value: "1"}}, false},
		{"several pins", []string{"MANGOSIM_FAULTS=disk", "MANGOSIM_KNOBS=a=1,b=20"}, true, []string{"MANGOSIM_FAULTS=disk"}, []shrink.Knob{{Flag: "a", Value: "1"}, {Flag: "b", Value: "20"}}, false},
		{"two arguments: the last wins, both go", []string{"MANGOSIM_KNOBS=a=1", "MANGOSIM_FAULTS=disk", "MANGOSIM_KNOBS=b=2"}, true, []string{"MANGOSIM_FAULTS=disk"}, []shrink.Knob{{Flag: "b", Value: "2"}}, false},
		{"one argument, not last", []string{"MANGOSIM_KNOBS=a=1", "MANGOSIM_FAULTS=disk"}, true, []string{"MANGOSIM_FAULTS=disk"}, []shrink.Knob{{Flag: "a", Value: "1"}}, false},
		{"off", []string{"MANGOSIM_KNOBS=off"}, true, []string{"MANGOSIM_KNOBS=off"}, nil, false},
		{"bare draw", []string{"MANGOSIM_KNOBS=draw"}, true, []string{"MANGOSIM_KNOBS=draw"}, nil, true},
		{"draw-prefixed", []string{"MANGOSIM_KNOBS=draw,a=5"}, true, []string{"MANGOSIM_KNOBS=draw,a=5"}, nil, true},
		{"unrandomise off", []string{"MANGOSIM_KNOBS=a=1"}, false, []string{"MANGOSIM_KNOBS=a=1"}, nil, false},
	} {
		var se bytes.Buffer
		start, knobs := startKnobPins(&host.Plan{Args: slices.Clone(c.args)}, c.unrandomise, &se)
		if !slices.Equal(start.Args, c.wantArgs) || !slices.Equal(knobs, c.knobs) {
			t.Errorf("%s: startKnobPins = %q, %v; want %q, %v", c.name, start.Args, knobs, c.wantArgs, c.knobs)
		}
		if got := strings.Contains(se.String(), "not a pin list"); got != c.note {
			t.Errorf("%s: note printed %v, want %v:\n%s", c.name, got, c.note, se.String())
		}
	}
}

// TestShrinkExecKnobPreK2: a plan from before K2 carries no MANGOSIM_KNOBS
// argument, so its knobs stay the header's recorded draw: the shrink prints
// no knobs line, no note, and writes a plan with no argument.
func TestShrinkExecKnobPreK2(t *testing.T) {
	wasm := buildTestWasm(t, knobsDir)
	tt, out := runKnobs(t, wasm, "TestKnobsNeedA", "1:1", map[string]string{
		"MANGOSIM_KNOBS": "draw", "MANGOSIM_FAULTS": knobsFaults, "MANGOSIM_FAULTS_MIN": "1", "MANGOSIM_J": "1"})
	rec := firstSeed(tt, clsFail)
	if rec == nil || rec.FaultPlan == "" {
		t.Fatalf("no failing seed with a plan:\n%s", out)
	}
	h, body := knobsTrace(t, rec.Trace)
	if h.Plan == nil {
		t.Fatalf("%s: no plan in the header", rec.Trace)
	}
	stripHeaderKnobs(t, h)
	trace := writeKnobTraceFile(t, h, body)

	p, so, se := knobsShrinkPlan(t, trace)
	if got := knobArg(t, p); got != "" {
		t.Errorf("the shrunk plan holds %s=%q, want no argument (the header's draw still governs)", knobsEnv, got)
	}
	if strings.Contains(so, "mangosim shrink: knobs:") {
		t.Errorf("stdout has a knobs line although the plan pins none:\n%s", so)
	}
	if strings.Contains(se, "not a pin list") {
		t.Errorf("stderr has the not-a-pin-list note although the plan carries no argument:\n%s", se)
	}
}

// TestShrinkExecKnobStartPlan: the trace's header says MANGOSIM_KNOBS=draw
// and its plan pins a=2. The start candidate's plan passes (2 is the one
// passing choice), so the shrink refuses with "nothing to shrink"; a first
// run under the header's draw instead would fail and carry on.
func TestShrinkExecKnobStartPlan(t *testing.T) {
	wasm := buildTestWasm(t, knobsDir)
	rc, out, rep := runExec(t, knobsDir, wasm, map[string]string{
		"MANGOSIM_KNOBS": "draw", "MANGOSIM_FAULTS": knobsFaults, "MANGOSIM_FAULTS_MIN": "1",
		"MANGOSIM_J": "1", "MANGOSIM_SEEDS": "1:8"}, "-test.run=^TestKnobsPassAtTwo$")
	tt := testByName(rep, "TestKnobsPassAtTwo")
	rec := firstSeed(tt, clsFail)
	if rc != 1 || rec == nil || rec.FaultPlan == "" {
		t.Fatalf("TestKnobsPassAtTwo seeds 1:8: exit %d, %+v\n%s", rc, tt, out)
	}
	h, body := knobsTrace(t, rec.Trace)
	if h.Plan == nil {
		t.Fatalf("%s: no plan in the header", rec.Trace)
	}
	setHeaderKnobs(t, h, "a=2")
	trace := writeKnobTraceFile(t, h, body)

	var so, se bytes.Buffer
	shrunk := filepath.Join(t.TempDir(), "shrunk.json")
	rc = shrinkCmd([]string{"-exec", trace, "-o", shrunk, "-budget", "10", "-q"}, &so, &se)
	if rc != 2 || !strings.Contains(se.String(), "not a failure: nothing to shrink") {
		t.Fatalf("rc %d, want 2 (the start plan's pins pass; the header's draw fails)\n%s%s", rc, so.String(), se.String())
	}
}

// TestShrinkExecKnobUntaken: the start plan pins a and holds one disk-enospc
// event at disk op 1. Resetting a keeps the failure (the test fails either
// way) and turns that op into an unlink, which cannot take ENOSPC, so the
// kept candidate's run leaves the event untaken. -budget 3 stops there, and
// the written plan must find the event by the rewritten plan's key and drop
// it; a key built from the un-rewritten plan misses it, and the final check
// fails on the event the replay line's mangosim exec would refuse.
func TestShrinkExecKnobUntaken(t *testing.T) {
	wasm := buildTestWasm(t, knobsDir)
	tt, out := runKnobs(t, wasm, "TestKnobsExtraOp", "1:1", map[string]string{
		"MANGOSIM_KNOBS": "draw", "MANGOSIM_FAULTS": knobsFaults, "MANGOSIM_FAULTS_MIN": "1", "MANGOSIM_J": "1"})
	rec := firstSeed(tt, clsFail)
	if rec == nil || rec.FaultPlan == "" {
		t.Fatalf("no failing seed with a plan:\n%s", out)
	}
	h, body := knobsTrace(t, rec.Trace)
	if h.Plan == nil {
		t.Fatalf("%s: no plan in the header", rec.Trace)
	}
	if _, ok := planKnobsArg(h.Plan); !ok {
		t.Fatalf("the recorded plan pins no knob: %q", h.Plan.Args)
	}
	// The plan keeps the recorded plan's version with its arguments: a
	// version 4 plan carries MANGOSIM_FS, and versions 1 to 3 must not
	// (host.checkPlanFS).
	h.Plan = &host.Plan{Format: host.PlanFormat, Version: h.Plan.Version, Seed: h.Plan.Seed, Args: h.Plan.Args,
		Faults: []host.FaultEvent{{ID: 0, Kind: host.FDiskENOSPC, Nodes: []int{0}, Op: 1}}}
	trace := writeKnobTraceFile(t, h, body)

	var so, se bytes.Buffer
	shrunk := filepath.Join(t.TempDir(), "shrunk.json")
	rc := shrinkCmd([]string{"-exec", trace, "-o", shrunk, "-budget", "3", "-merge=false"}, &so, &se)
	msg := so.String() + se.String()
	if !strings.Contains(se.String(), "candidate: plan event 0 (disk-enospc at disk op 1) cannot be taken") {
		t.Fatalf("the reset candidate's run did not leave the event untaken (the fixture's op layout moved?): rc %d\n%s", rc, msg)
	}
	if rc != 0 || !strings.Contains(so.String(), ": 1 -> 0 faults in 3 runs") {
		t.Fatalf("mangosim shrink -exec -budget 3: rc %d, want 0 and 1 -> 0 faults\n%s", rc, msg)
	}
	b, err := os.ReadFile(shrunk)
	if err != nil {
		t.Fatal(err)
	}
	p, _, err := host.ParsePlan(b)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Faults) != 0 || !strings.Contains(p.Note, "1 untaken event dropped") {
		t.Fatalf("written plan: %+v (note %q), want no fault and the untaken event dropped", p.Faults, p.Note)
	}
	if got := knobArg(t, p); got != "off" {
		t.Errorf("the shrunk plan holds %s=%q, want off", knobsEnv, got)
	}
}

// setHeaderKnobs rewrites h's plan MANGOSIM_KNOBS argument to v (all of them
// replaced, one written), keeping every other argument.
func setHeaderKnobs(t *testing.T, h host.Header, v string) {
	t.Helper()
	if h.Plan == nil {
		t.Fatal("the header carries no plan")
	}
	args := make([]string, 0, len(h.Plan.Args)+1)
	for _, a := range h.Plan.Args {
		if !strings.HasPrefix(a, knobsEnv+"=") {
			args = append(args, a)
		}
	}
	h.Plan.Args = append(args, knobsEnv+"="+v)
}

// stripHeaderKnobs removes h's plan MANGOSIM_KNOBS argument (the pre-K2
// plan form), keeping every other argument and the header's environment.
func stripHeaderKnobs(t *testing.T, h host.Header) {
	t.Helper()
	if h.Plan == nil {
		t.Fatal("the header carries no plan")
	}
	args := make([]string, 0, len(h.Plan.Args))
	for _, a := range h.Plan.Args {
		if !strings.HasPrefix(a, knobsEnv+"=") {
			args = append(args, a)
		}
	}
	h.Plan.Args = args
}

// writeKnobTraceFile writes h with body as a trace and returns its path.
func writeKnobTraceFile(t *testing.T, h host.Header, body string) string {
	t.Helper()
	trace := filepath.Join(t.TempDir(), "trace.txt")
	if err := os.WriteFile(trace, h.Marshal([]byte(body)), 0o644); err != nil {
		t.Fatal(err)
	}
	return trace
}

// TestShrinkExecKnobNotPins: a plan whose MANGOSIM_KNOBS is draw-prefixed
// (draw,a=5 pins a and draws the rest) is not a pin list, so shrink prints
// its note and runs as before. TestKnobsFail fails whatever the knobs, so
// the start run still reproduces and the shrink carries on.
func TestShrinkExecKnobNotPins(t *testing.T) {
	wasm := buildTestWasm(t, knobsDir)
	tt, out := runKnobs(t, wasm, "TestKnobsFail", "1:1", map[string]string{
		"MANGOSIM_KNOBS": "draw", "MANGOSIM_FAULTS": knobsFaults, "MANGOSIM_FAULTS_MIN": "1", "MANGOSIM_J": "1"})
	rec := firstSeed(tt, clsFail)
	if rec == nil || rec.FaultPlan == "" {
		t.Fatalf("no failing seed with a plan:\n%s", out)
	}
	h, body := knobsTrace(t, rec.Trace)
	if h.Plan == nil {
		t.Fatalf("%s: no plan in the header", rec.Trace)
	}
	setHeaderKnobs(t, h, "draw,a=5")
	trace := writeKnobTraceFile(t, h, body)

	_, _, se := knobsShrinkPlan(t, trace)
	want := "mangosim shrink: note: the plan's " + knobsEnv + "=draw,a=5 is not a pin list; its knobs are not reset"
	if !strings.Contains(se, want) {
		t.Errorf("stderr has no %q line:\n%s", want, se)
	}
}
