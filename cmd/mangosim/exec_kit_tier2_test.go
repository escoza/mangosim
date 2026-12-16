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
	"go.escoza.com/mangosim/mangosim/crashtest"
)

// kitTier2Dir is the fixture of the crash kit's Tier 2 exec tests: one
// file-per-key store, correct by default, whose planted bugs the kit's Tier 2
// surfaces (testdata/exec/kittier2). MANGOSIM_DEMO_BUG plants a bug; unset,
// the store is the correct twin. The workload always runs with the store's
// Maintain set, two clean reopens and reads while it closes.
const (
	kitTier2Dir  = "testdata/exec/kittier2"
	kitTier2Test = "TestTier2Store"
)

// tier2Row is one planted bug and the verdict mangosim exec must give it:
// the roll-up over the row's seeds, the crash-kit rules a failing seed's
// trace names — exactly one of the row's, nil for a part-4 failure, whose
// trace names no rule — and a piece of the failure the trace must hold.
type tier2Row struct {
	bug    string   // the MANGOSIM_DEMO_BUG value that plants the bug
	rollup string   // the roll-up over the row's seeds
	rules  []string // the rules a failing seed may name, exactly one of these; nil = no rule
	want   string   // a piece of the failure line the trace must hold; "" = the rule line only
	seeds  string   // the row's seed range, as MANGOSIM_SEEDS reads it
}

// kitTier2Rows is one row per planted bug of the fixture. The seed ranges are
// the per-test ranges (the suite's time); the 1:200 sweeps are recorded in the
// pull request. refuse and maintain-breaks-puts are part-4's bugs: the store
// call's error lands on a healthy disk, so a run with no fault that can fail a
// call fails it — faults and their off baseline alike (stable-fail) — while
// maintain-drop-newest, maintain-resurrect and maintain-late are the crash
// cut's (fault-fail: the loss shows only at a power loss).
var kitTier2Rows = []tier2Row{
	{bug: "refuse", rollup: rollStableFail, rules: nil,
		want: "returned an error, so the workload ended there: input/output error", seeds: "1:6"},
	{bug: "maintain-breaks-puts", rollup: rollStableFail, rules: nil,
		want: "returned an error, so the workload ended there: store: compaction left the memtable read-only", seeds: "1:6"},
	{bug: "open-second-fails", rollup: rollStableFail,
		rules: []string{crashtest.RuleOpensAfterCrash}, seeds: "1:6"},
	{bug: "maintain-drop-newest", rollup: rollFaultFail,
		rules: []string{crashtest.RuleAckedSurvives}, seeds: "1:8"},
	{bug: "maintain-resurrect", rollup: rollFaultFail,
		rules: []string{crashtest.RuleAckedSurvives}, seeds: "1:24"},
	{bug: "maintain-late", rollup: rollFaultFail,
		rules: []string{crashtest.RuleAckedSurvives}, seeds: "1:24"},
	{bug: "close-loses-last", rollup: rollStableFail,
		rules: []string{crashtest.RuleAckedSurvives}, want: "while the store was closing", seeds: "1:6"},
	{bug: "close-unmaps", rollup: rollStableFail,
		rules: []string{crashtest.RuleAckedSurvives}, want: "while the store was closing", seeds: "1:6"},
}

// tier2Problems returns one line per failing seed of tt whose trace does not
// match its row — no rule or a second one where the row wants one of rules,
// any rule where it wants none, a missing want — and one line for a failing
// seed whose faults-off baseline reads wrong, and one for a row with no
// failing seed. It walks every failing seed, not the one mangosim exec
// prints: a bug can fail right on the printed seed and wrong on a later one.
func tier2Problems(tt *execTest, row tier2Row) []string {
	var problems []string
	failing := 0
	for i := range tt.Seeds {
		s := &tt.Seeds[i]
		if s.Class != clsFail && s.Class != clsFaultFail {
			continue
		}
		failing++
		tr, err := os.ReadFile(s.Trace)
		if err != nil {
			problems = append(problems, fmt.Sprintf("seed %d (%s): its trace: %v", s.Seed, s.Class, err))
			continue
		}
		named := kitRulesIn(string(tr))
		switch {
		case row.rules == nil && len(named) > 0:
			problems = append(problems, fmt.Sprintf("seed %d: the trace names %q, want the part-4 failure and no rule", s.Seed, named))
		case row.rules != nil && len(named) == 0:
			problems = append(problems, fmt.Sprintf("seed %d: the trace names no crash-kit rule, want one of %q", s.Seed, row.rules))
		case row.rules != nil && (len(named) > 1 || !slices.Contains(row.rules, named[0])):
			problems = append(problems, fmt.Sprintf("seed %d: the trace names %q, want one of %q", s.Seed, named, row.rules))
		}
		if row.want != "" && !strings.Contains(string(tr), row.want) {
			problems = append(problems, fmt.Sprintf("seed %d: the trace lacks %q", s.Seed, row.want))
		}
		wantBaseline := clsFail
		if s.Class == clsFaultFail {
			wantBaseline = clsPass
		}
		if s.Baseline != wantBaseline {
			problems = append(problems, fmt.Sprintf("seed %d (%s): faults-off baseline %s, want %s", s.Seed, s.Class, s.Baseline, wantBaseline))
		}
	}
	if failing == 0 {
		problems = append(problems, "no failing seed")
	}
	return problems
}

// TestTier2Problems is the negative test of the kill rows' per-seed check.
// Each case is one row's seeds, with the trace each failing seed left, and
// the lines tier2Problems must return. In the two-rule case the first
// failing seed, the one mangosim exec prints, is clean and the bad seed sits
// between clean failing seeds, so a walk that keeps only the first or only
// the last failing seed returns nothing.
func TestTier2Problems(t *testing.T) {
	const own, other = crashtest.RuleAckedSurvives, crashtest.RuleNoResurrection
	line := func(rule string) string { // a violation line as a trace file holds it
		return "0.000000000 n0.0  |     kv.go:950: crashtest: " + rule + ": key k000005: absent, want put version 4 (seed=9)\n"
	}
	dir := t.TempDir()
	written := 0
	seed := func(n uint64, class, baseline, trace string) execRecord { // trace "" = it kept none
		s := execRecord{Seed: n, Class: class, Baseline: baseline}
		if trace != "" {
			written++
			s.Trace = filepath.Join(dir, fmt.Sprintf("trace-%d.txt", written))
			if err := os.WriteFile(s.Trace, []byte(trace), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return s
	}
	missing := filepath.Join(dir, "missing.txt")
	_, readErr := os.ReadFile(missing)
	part4 := "    kv.go:441: crashtest: op 18 of 80 (put k000004 56) returned an error, so the workload ended there: input/output error (seed=7)\n"
	cases := []struct {
		name  string
		row   tier2Row
		seeds []execRecord
		want  []string
	}{
		{"every failing seed names the rule", tier2Row{bug: "x", rules: []string{own}},
			[]execRecord{seed(1, clsFaultFail, clsPass, line(own)), seed(2, clsPass, "", ""), seed(3, clsFaultFail, clsPass, line(own))}, nil},
		{"the printed seed is clean, a later failing seed names a second rule, the last is clean", tier2Row{bug: "x", rules: []string{own}},
			[]execRecord{seed(1, clsFaultFail, clsPass, line(own)), seed(2, clsPass, "", ""), seed(3, clsFaultFail, clsPass, line(own)+line(other)), seed(4, clsPass, "", ""), seed(5, clsFaultFail, clsPass, line(own))},
			[]string{fmt.Sprintf("seed 3: the trace names %q, want one of %q", []string{own, other}, []string{own})}},
		{"a later failing seed names only the other rule", tier2Row{bug: "x", rules: []string{own}},
			[]execRecord{seed(1, clsFaultFail, clsPass, line(own)), seed(3, clsFaultFail, clsPass, line(other))},
			[]string{fmt.Sprintf("seed 3: the trace names %q, want one of %q", []string{other}, []string{own})}},
		{"a rule row whose trace names no rule", tier2Row{bug: "x", rules: []string{own}},
			[]execRecord{seed(1, clsFaultFail, clsPass, part4)},
			[]string{fmt.Sprintf("seed 1: the trace names no crash-kit rule, want one of %q", []string{own})}},
		{"a part-4 row whose trace names a rule", tier2Row{bug: "x", rules: nil, want: "returned an error"},
			[]execRecord{seed(1, clsFail, clsFail, line(own)+part4)},
			[]string{fmt.Sprintf("seed 1: the trace names %q, want the part-4 failure and no rule", []string{own})}},
		{"a part-4 row whose trace holds only the failure", tier2Row{bug: "x", rules: nil, want: "returned an error"},
			[]execRecord{seed(1, clsFail, clsFail, part4)}, nil},
		{"a failing seed with no trace path", tier2Row{bug: "x", rules: []string{own}},
			[]execRecord{{Seed: 5, Class: clsFail, Baseline: clsFail, Trace: ""}},
			[]string{"seed 5 (fail): its trace: open : no such file or directory"}},
		{"a part-4 row whose trace lacks the failure", tier2Row{bug: "x", rules: nil, want: "returned an error"},
			[]execRecord{seed(1, clsFail, clsFail, "0.000000000 n0.0  |     kv.go:629: crashtest: kv workload gen=1\n")},
			[]string{fmt.Sprintf("seed 1: the trace lacks %q", "returned an error")}},
		{"a fault-fail seed whose baseline failed", tier2Row{bug: "x", rules: []string{own}},
			[]execRecord{seed(1, clsFaultFail, clsFail, line(own))},
			[]string{"seed 1 (fault-fail): faults-off baseline fail, want pass"}},
		{"a stable-fail seed whose baseline passed", tier2Row{bug: "x", rules: []string{own}},
			[]execRecord{seed(1, clsFail, clsPass, line(own))},
			[]string{"seed 1 (fail): faults-off baseline pass, want fail"}},
		{"a failing seed kept no trace", tier2Row{bug: "x", rules: []string{own}},
			[]execRecord{seed(1, clsFaultFail, clsPass, line(own)), {Seed: 4, Class: clsFaultFail, Baseline: clsPass, Trace: missing}},
			[]string{fmt.Sprintf("seed 4 (fault-fail): its trace: %v", readErr)}},
		{"no failing seed", tier2Row{bug: "x", rules: []string{own}},
			[]execRecord{seed(1, clsPass, "", ""), seed(2, clsPass, "", "")}, []string{"no failing seed"}},
	}
	for _, c := range cases {
		if got := tier2Problems(&execTest{Name: kitTier2Test, Seeds: c.seeds}, c.row); !slices.Equal(got, c.want) {
			t.Errorf("%s: problems = %q, want %q", c.name, got, c.want)
		}
	}
}

// TestExecKitTier2Kills is the Tier 2 fixture's kill matrix: every planted
// bug under mangosim exec fails with the verdict its row pins, and every
// failing seed's trace matches its row (tier2Problems); the correct twin is
// stable-pass over its seeds. Before these tests, the fixture's bugs were
// never run under mangosim exec, so a kit change could make one pass, fail
// on the wrong rule, or report a part-4 failure as a rule, unnoticed.
func TestExecKitTier2Kills(t *testing.T) {
	wasm := buildTestWasm(t, kitTier2Dir)
	for _, row := range kitTier2Rows {
		t.Run(row.bug, func(t *testing.T) {
			env := map[string]string{
				"MANGOSIM_DEMO_BUG": row.bug,
				"MANGOSIM_SEEDS":    row.seeds,
				"MANGOSIM_J":        "4",
			}
			rc, out, rep := runExec(t, kitTier2Dir, wasm, env, "-test.run=^"+kitTier2Test+"$")
			tt := testByName(rep, kitTier2Test)
			if rc != 1 || tt == nil || tt.Rollup != row.rollup || len(tt.Seeds) == 0 {
				t.Fatalf("kill row %q: exit %d, %+v; want exit 1, %s over %s seeds\n%s", row.bug, rc, tt, row.rollup, row.seeds, out)
			}
			if p := tier2Problems(tt, row); len(p) > 0 {
				t.Errorf("kill row %q: not every failing seed matches its row:\n%s\nmangosim exec printed:\n%s", row.bug, strings.Join(p, "\n"), out)
			}
		})
	}
	t.Run("control/twin", func(t *testing.T) {
		rc, out, rep := runExec(t, kitTier2Dir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:12", "MANGOSIM_J": "4"}, "-test.run=^"+kitTier2Test+"$")
		if tt := testByName(rep, kitTier2Test); rc != 0 || tt == nil || tt.Rollup != rollStablePass || len(tt.Seeds) != 12 {
			t.Fatalf("the twin: exit %d, %+v; want exit 0 and stable-pass over 12 seeds\n%s", rc, tt, out)
		}
	})
}

// eioPlanFile writes a one-fault plan whose disk-eio fires at the op'th
// fault-eligible disk op: the smallest plan that makes the host's
// crash_faulted answer yes.
func eioPlanFile(t *testing.T, op int) string {
	t.Helper()
	f := filepath.Join(t.TempDir(), "eio.json")
	body := fmt.Sprintf(`{"format":"mangosim-fault-plan","version":4,"seed":1,"target":"exec:%s","args":["MANGOSIM_FAULTS=none","MANGOSIM_FS=ext4"],"faults":[{"id":0,"kind":"disk-eio","op":%d,"nodes":[0]}]}`, kitTier2Test, op)
	if err := os.WriteFile(f, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return f
}

// runTier2Plan runs the fixture's test once under MANGOSIM_PLAN and the given
// bug, and returns the seed's record.
func runTier2Plan(t *testing.T, wasm, bug, plan, seeds string) *execRecord {
	t.Helper()
	env := map[string]string{"MANGOSIM_PLAN": plan, "MANGOSIM_SEEDS": seeds, "MANGOSIM_J": "1"}
	if bug != "" {
		env["MANGOSIM_DEMO_BUG"] = bug
	}
	rc, out, rep := runExec(t, kitTier2Dir, wasm, env, "-test.run=^"+kitTier2Test+"$")
	tt := testByName(rep, kitTier2Test)
	if tt == nil || len(tt.Seeds) != 1 {
		t.Fatalf("plan %s bug %q: exit %d, %+v; want one seed\n%s", plan, bug, rc, tt, out)
	}
	return &tt.Seeds[0]
}

// TestExecKitTier2RefusePart4 is B1 end to end through mangosim exec: the
// refuse bug's part-4 failure — a store call's error on a healthy disk, with
// no fault that can fail one — survives its own recorded plan replayed
// through MANGOSIM_PLAN and the plan shrink -exec reduces it to (crash-points
// alone answer no, so the error stays the store's own); a plan that holds a
// real disk-eio makes the host answer yes, so the same error only ends the
// workload and the run passes — with the EIO injected (op 40, inside the
// workload) and with it configured but never reached (op 80). The twin under
// the same plan is the control. Before faultCapableConfig's window rule, any
// plan at all answered yes, so the failure vanished under its own replay and
// shrink.
func TestExecKitTier2RefusePart4(t *testing.T) {
	const wantErr = "returned an error, so the workload ended there: input/output error"
	wasm := buildTestWasm(t, kitTier2Dir)
	rc, out, rep := runExec(t, kitTier2Dir, wasm, map[string]string{"MANGOSIM_DEMO_BUG": "refuse", "MANGOSIM_SEEDS": "1:2", "MANGOSIM_J": "2"}, "-test.run=^"+kitTier2Test+"$")
	tt := testByName(rep, kitTier2Test)
	if rc != 1 || tt == nil || tt.Rollup != rollStableFail {
		t.Fatalf("refuse seeds 1:2: exit %d, %+v; want exit 1 and stable-fail\n%s", rc, tt, out)
	}
	rec := firstSeed(tt, clsFail)
	if rec == nil || rec.Trace == "" || rec.FaultPlan == "" {
		t.Fatalf("refuse seeds 1:2: no failing seed with a trace and a fault plan: %+v", rec)
	}
	// Its own recorded plan fails: the plan's faults are the crash-point
	// alone, which cannot fail a call.
	tr := mustRead(t, rec.Trace)
	if !strings.Contains(tr, wantErr) {
		t.Fatalf("refuse seed %d: its trace lacks the part-4 failure:\n%s", rec.Seed, tr)
	}
	if s := runTier2Plan(t, wasm, "refuse", rec.FaultPlan, fmt.Sprintf("%d:%d", rec.Seed, rec.Seed)); s.Class != clsFail {
		t.Errorf("the recorded plan %s: seed class %s (%s), want fail: the part-4 failure survives its own plan\n%s", rec.FaultPlan, s.Class, s.Reason, out)
	}
	// shrink -exec reduces the recorded plan to what still fails: crash-points
	// alone, or none — and the replay of it fails all the same.
	var so, se bytes.Buffer
	shrunk := filepath.Join(t.TempDir(), "shrunk.json")
	if rc := shrinkCmd([]string{"-exec", rec.Trace, "-o", shrunk, "-budget", "40", "-q"}, &so, &se); rc != 0 {
		t.Fatalf("mangosim shrink -exec %s: rc %d\n%s%s", rec.Trace, rc, so.String(), se.String())
	}
	p, _ := crashPoints(t, shrunk)
	for _, e := range p.Faults {
		if e.Kind != host.FCrashPoint {
			t.Errorf("the shrunk plan holds %q, want crash-points alone: a fault that can fail a call must not survive the shrink of a part-4 failure", e.Kind)
		}
	}
	if s := runTier2Plan(t, wasm, "refuse", shrunk, fmt.Sprintf("%d:%d", rec.Seed, rec.Seed)); s.Class != clsFail {
		t.Errorf("the shrunk plan %s: seed class %s (%s), want fail: the part-4 failure survives the shrink\n%s", shrunk, s.Class, s.Reason, out)
	}
	// A real disk-eio answers yes: injected inside the workload (op 40), and
	// configured but never reached (op 80, past the run's last disk op). The
	// same store error only ends the workload, so the seed passes.
	for _, op := range []int{40, 80} {
		plan := eioPlanFile(t, op)
		s := runTier2Plan(t, wasm, "refuse", plan, "1:1")
		if s.Class != clsPass {
			t.Errorf("refuse under the disk-eio plan at op %d: class %s (%s), want pass: a fault that can fail a call makes crash_faulted answer yes\n%s", op, s.Class, s.Reason, out)
		}
		if op == 40 && s.FaultsInjected < 1 {
			t.Errorf("refuse under the disk-eio plan at op 40: %d faults injected, want at least 1: the op must fire inside the workload", s.FaultsInjected)
		}
	}
	// The control: the twin under the same plan passes.
	if s := runTier2Plan(t, wasm, "", eioPlanFile(t, 40), "1:1"); s.Class != clsPass {
		t.Errorf("the twin under the disk-eio plan: class %s (%s), want pass", s.Class, s.Reason)
	}
}
