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

// crashKitDir is the fixture of the crash kit's exec tests (RunKV): a store
// that keeps its data in memory and ignores its directory, and a Sync store
// whose write path fails once.
const crashKitDir = "testdata/exec/crashkit"

// kitVacuous is RunKV's failure for a store that gave the crash nothing to
// follow, and the helper's log line for that scope, as the guest prints them
// (mangosim/crashtest kv.go kvRecover, crash.go crashRecover).
const (
	kitVacuous    = "crashtest: vacuous run: the store wrote nothing to the directory it was opened on, so the host had no disk operation to crash after and no crash was injected; only the uncrashed store was checked"
	kitNoDiskOpLn = "crashtest: no crash was injected (the run crashes at a seeded disk operation, but this scope counted none: write changed nothing on the disk)"
)

// kitRules are the rule ids a crash cut makes the store break, as their
// failure lines start: the torn file is prefix-consistency; another rule
// still says the store broke under a crash, never the helper.
var kitRules = []string{"prefix-consistency: ", "acked-survives: ", "no-resurrection: "}

// emptyPlanFile is a plan file with no fault at all.
func emptyPlanFile(t *testing.T) string {
	t.Helper()
	f := filepath.Join(t.TempDir(), "empty.json")
	if err := os.WriteFile(f, []byte(`{"format":"mangosim-fault-plan","version":3,"seed":1,"faults":[]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	return f
}

// kitStablePass runs the fixture's test name under env and wants exit 0 and
// stable-pass over n seeds.
func kitStablePass(t *testing.T, wasm, name string, env map[string]string, n int) {
	t.Helper()
	rc, out, rep := runExec(t, crashKitDir, wasm, env, "-test.run=^"+name+"$")
	if tt := testByName(rep, name); rc != 0 || tt == nil || tt.Rollup != rollStablePass || len(tt.Seeds) != n {
		t.Fatalf("%s under %v: exit %d, %+v; want exit 0 and stable-pass over %d seeds\n%s", name, env, rc, tt, n, out)
	}
}

// TestExecKitNothingWritten: under mangosim exec (CrashSeeded) a RunKV store
// that never writes to its directory fails as a vacuous run at every seed,
// naming the cause, so the test is stable-fail with no fault injected and no
// crash anywhere. The same store under a plan with no crash-point (CrashPlan:
// the baseline a shrink re-runs) passes, as it does with faults off.
// Before, the host's -1 read as "no crash" for both CrashOff and this case,
// and the test was stable-pass with no crash ever injected.
func TestExecKitNothingWritten(t *testing.T) {
	wasm := buildTestWasm(t, crashKitDir)
	rc, out, rep := runExec(t, crashKitDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:5", "MANGOSIM_J": "2"}, "-test.run=^TestInMemoryStore$")
	tt := testByName(rep, "TestInMemoryStore")
	if rc != 1 || tt == nil || tt.Rollup != rollStableFail || len(tt.Seeds) != 5 {
		t.Fatalf("in-memory store under CrashSeeded: exit %d, %+v; want exit 1, stable-fail over 5 seeds\n%s", rc, tt, out)
	}
	for _, s := range tt.Seeds {
		if s.Class != clsFail || s.FaultsInjected != 0 || s.Baseline != "" || s.Trace == "" {
			t.Errorf("seed %d: %+v, want class fail, no fault injected, no baseline and a trace", s.Seed, s)
			continue
		}
		if tr := mustRead(t, s.Trace); !strings.Contains(tr, kitVacuous) || !strings.Contains(tr, kitNoDiskOpLn) {
			t.Errorf("seed %d: the trace lacks the vacuous failure or the no-disk-operation line:\n%s", s.Seed, tr)
		}
	}
	if strings.Contains(out, "crash scope: power loss") {
		t.Errorf("a crash was injected for a store that wrote nothing:\n%s", out)
	}
	kitStablePass(t, wasm, "TestInMemoryStore", map[string]string{"MANGOSIM_PLAN": emptyPlanFile(t)}, 1)
}

// TestExecKitSyncStoreEarlyError: a Sync store whose 10th call fails and
// whose Close keeps what no Sync acked off the disk. Under CrashSeeded its
// real crash bug (a torn file) is fault-fail: the failing seeds fail under
// faults and their faults-off baselines pass. Under a plan with no
// crash-point (k = 0: the workload ended at the failed call, with no crash)
// it passes. Before, the calls no Sync acked were read as acked with no
// crash, so the baselines and the plan run failed acked-survives, and
// mangosim exec called the real bug flaky.
func TestExecKitSyncStoreEarlyError(t *testing.T) {
	const name, run = "TestSyncStoreEarlyError", "-test.run=^TestSyncStoreEarlyError$"
	const earlyEnd = "crashtest: op 10 of 41 (delete k000003) returned an error, so the workload ended there: input/output error"
	wasm := buildTestWasm(t, crashKitDir)
	rc, out, rep := runExec(t, crashKitDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:8", "MANGOSIM_J": "4"}, run)
	tt := testByName(rep, name)
	if rc != 1 || tt == nil || tt.Rollup != rollFaultFail || len(tt.Seeds) != 8 {
		t.Fatalf("Sync store under CrashSeeded: exit %d, %+v; want exit 1 and fault-fail over 8 seeds\n%s", rc, tt, out)
	}
	failed := 0
	for i := range tt.Seeds {
		s := &tt.Seeds[i]
		switch s.Class {
		case clsFaultFail:
			failed++
			tr := mustRead(t, s.Trace)
			broke := slices.ContainsFunc(kitRules, func(r string) bool { return strings.Contains(tr, r) })
			if s.Baseline != clsPass || !strings.Contains(s.FaultKinds, host.FCrashPoint) || !broke || !strings.Contains(tr, earlyEnd) {
				t.Errorf("seed %d: %+v, want a passing faults-off baseline, a crash-point, and the early end and a broken rule in the trace:\n%s", s.Seed, s, tr)
			}
		case clsPass:
		default:
			t.Errorf("seed %d: class %s (%s); under faults a failing seed is fault-fail, or the test is flaky:\n%s", s.Seed, s.Class, s.Reason, out)
		}
	}
	if failed == 0 {
		t.Errorf("no seed of 1:8 lost a value at a crash cut, so the baselines were never run:\n%s", out)
	}
	kitStablePass(t, wasm, name, map[string]string{"MANGOSIM_PLAN": emptyPlanFile(t)}, 1)
}

// TestExecKitDeleteOnlyPut: the review's probe shape (round 1, BLOCKING 1),
// a crash-correct file-per-key store without Sync whose Delete of an absent
// key writes nothing, at Ops: 1. When kvGenerate's forced Put fired only on
// all-Sync lists (it counted a Delete as a write), a seed whose one draw was
// a Delete wrote nothing on such a store: the scope counted no candidate,
// crash_end answered -2, and a store that broke no rule failed as vacuous
// (6 of 16 seeds in the probe). Now every list holds a Put, and a Put writes
// by the store's contract, so every seed writes, gets its crash candidates,
// and passes with a crash injected.
func TestExecKitDeleteOnlyPut(t *testing.T) {
	const name = "TestFilePerKeyStore"
	wasm := buildTestWasm(t, crashKitDir)
	rc, out, rep := runExec(t, crashKitDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:16", "MANGOSIM_J": "4"}, "-test.run=^"+name+"$")
	tt := testByName(rep, name)
	if rc != 0 || tt == nil || tt.Rollup != rollStablePass || len(tt.Seeds) != 16 {
		t.Fatalf("%s under CrashSeeded: exit %d, %+v; want exit 0 and stable-pass over 16 seeds\n%s", name, rc, tt, out)
	}
	for _, s := range tt.Seeds {
		if s.Class != clsPass || s.TraceSHA256 == "" || s.FaultsInjected == 0 || !strings.Contains(s.FaultKinds, host.FCrashPoint) {
			t.Errorf("seed %d: %+v, want class pass with a trace hash and an injected crash-point", s.Seed, s)
			continue
		}
		// A passing seed keeps no trace file; a failing one does, and it
		// must not be the vacuous failure of a store that wrote nothing.
		if s.Trace != "" {
			tr := mustRead(t, s.Trace)
			if strings.Contains(tr, kitVacuous) || strings.Contains(tr, kitNoDiskOpLn) {
				t.Errorf("seed %d: a store that wrote for its Put read as one that wrote nothing:\n%s", s.Seed, tr)
			}
		}
	}
}

// crashkvDir is the crash kit's key-value example: one planted bug per crash
// kit rule, selected by MANGOSIM_DEMO_BUG (examples/crashkv/store.go).
const crashkvDir = "../../examples/crashkv"

// crashlogDir is the crash kit's log example: a segmented append log whose
// planted bugs are selected by MANGOSIM_DEMO_BUG (examples/crashlog/store.go).
const crashlogDir = "../../examples/crashlog"

// crashqueueDir is the crash kit's queue example: a durable FIFO queue whose
// planted bugs are selected by MANGOSIM_DEMO_BUG (examples/crashqueue/store.go).
const crashqueueDir = "../../examples/crashqueue"

// kitKillRules are the crash kit's four rule ids as their failure lines
// start. The ids come from mangosim/crashtest's exported constants, one
// source of truth (rules.go); the ": " keeps one id from matching another's
// message.
var kitKillRules = []string{
	crashtest.RuleAckedSurvives,
	crashtest.RuleNoResurrection,
	crashtest.RulePrefixConsistency,
	crashtest.RuleOpensAfterCrash,
}

// kitKill is one row of kitKills: a planted bug of a crash kit example and
// the one rule it must break under mangosim exec.
type kitKill struct {
	dir   string // the example's directory, relative to this package's tests
	test  string // the example's test name to run under mangosim exec
	bug   string // the MANGOSIM_DEMO_BUG value that plants the bug
	rule  string // the crash-kit rule the bug must break, and no other
	seeds string // the row's seed range, as MANGOSIM_SEEDS reads it
	fs    string // MANGOSIM_FS override; "" = default (ext4), "posix" for torn-append rows (nocrc, strict-open)
}

// kitKills is the crash kit plan's kill matrix (section 6): each row is one
// planted bug of a crash kit example and the one rule it must break under
// mangosim exec. The seed range is the example's measurement. crashkv's
// chunk-split is not a row: it is flaky (it fails with faults off too) and
// breaks two rules. crashlog has no remove, so no bug of it breaks
// no-resurrection; crashqueue's pop-nosync is the queue's no-resurrection row.
// The nocrc and strict-open bugs specifically exercise a torn unsynced append
// at any instant (a posix-only tear, absent under ext4's writeback timing), so
// those rows pin MANGOSIM_FS=posix; every other row and control runs under the
// ext4 crash default.
var kitKills = []kitKill{
	{crashkvDir, "TestCrashKV", "nosync", crashtest.RuleAckedSurvives, "1:50", ""},
	{crashkvDir, "TestCrashKV", "delete-nosync", crashtest.RuleNoResurrection, "1:50", ""},
	{crashkvDir, "TestCrashKV", "nocrc", crashtest.RulePrefixConsistency, "1:50", "posix"},
	{crashkvDir, "TestCrashKV", "strict-open", crashtest.RuleOpensAfterCrash, "1:50", "posix"},
	{crashkvDir, "TestCrashKVModel", "nosync", crashtest.RuleAckedSurvives, "1:50", ""},
	{crashkvDir, "TestCrashKVModel", "delete-nosync", crashtest.RuleNoResurrection, "1:50", ""},
	{crashkvDir, "TestCrashKVModel", "nocrc", crashtest.RulePrefixConsistency, "1:50", "posix"},
	{crashkvDir, "TestCrashKVModel", "strict-open", crashtest.RuleOpensAfterCrash, "1:50", "posix"},
	{crashlogDir, "TestCrashLog", "nosync", crashtest.RuleAckedSurvives, "1:50", ""},
	{crashlogDir, "TestCrashLog", "roll-early", crashtest.RulePrefixConsistency, "1:50", ""},
	{crashlogDir, "TestCrashLog", "nocrc", crashtest.RulePrefixConsistency, "1:50", "posix"},
	{crashlogDir, "TestCrashLog", "strict-open", crashtest.RuleOpensAfterCrash, "1:50", "posix"},
	{crashqueueDir, "TestCrashQueue", "nosync", crashtest.RuleAckedSurvives, "1:50", ""},
	{crashqueueDir, "TestCrashQueue", "pop-nosync", crashtest.RuleNoResurrection, "1:50", ""},
	{crashqueueDir, "TestCrashQueue", "nocrc", crashtest.RulePrefixConsistency, "1:50", "posix"},
	{crashqueueDir, "TestCrashQueue", "strict-open", crashtest.RuleOpensAfterCrash, "1:50", "posix"},
}

// kitControl is one control run of TestExecKitKills: the example's correct
// store, which must pass every seed with no bug planted.
type kitControl struct {
	dir  string // the example's directory, spelled as kitKill.dir is
	test string // the example's test name to run under mangosim exec
}

// kitControlList is the hand-written list of control runs: one per crash kit
// example test. TestKitControlsCoversEveryExample pins kitControls against
// it, and TestExecKitKills compares the controls it actually ran against it,
// so an example's rows leaving kitKills, or the kill loop ranging over a
// subset, fails instead of passing silently.
var kitControlList = []kitControl{
	{crashkvDir, "TestCrashKV"},
	{crashkvDir, "TestCrashKVModel"},
	{crashlogDir, "TestCrashLog"},
	{crashqueueDir, "TestCrashQueue"},
}

// kitControls derives TestExecKitKills's control list from kitKills: the
// unique (dir, test) pairs of the rows, in row order. One control per
// example test, so a row added for a new example or a new test brings its
// control with it, and an example cannot lose its control while its rows
// stay.
func kitControls(rows []kitKill) []kitControl {
	var out []kitControl
	for _, r := range rows {
		c := kitControl{dir: r.dir, test: r.test}
		if !slices.Contains(out, c) {
			out = append(out, c)
		}
	}
	return out
}

// TestKitControlsCoversEveryExample pins the derivation the kill test's
// controls run on against the hand-written kitControlList: kitControls holds
// every unique (dir, test) pair of kitKills exactly once, in row order. The
// list is checked non-empty first, so an empty kitKills fails.
func TestKitControlsCoversEveryExample(t *testing.T) {
	if len(kitControlList) == 0 {
		t.Fatal("kitControlList is empty")
	}
	if got := kitControls(kitKills); !slices.Equal(got, kitControlList) {
		t.Errorf("kitControls(kitKills) = %v, want the hand-written list %v", got, kitControlList)
	}
}

// ruleLine reports whether out holds rule's failure line: the crashtest
// message starts with "<rule>: ".
func ruleLine(out, rule string) bool { return strings.Contains(out, rule+": ") }

// kitRulesIn returns the crash kit's rule ids whose failure lines text
// holds, in kitKillRules order; nil = none.
func kitRulesIn(text string) []string {
	var named []string
	for _, r := range kitKillRules {
		if ruleLine(text, r) {
			named = append(named, r)
		}
	}
	return named
}

// killRuleProblems returns one line per failing seed of tt whose trace does
// not name exactly rule, and one for a row with no failing seed. A failing
// seed is a fail or a fault-fail record (execTest.Failing), and every one's
// trace is read, not the output of the one seed mangosim exec prints
// (exec_report.go report, shownSeed): a bug can break a second rule on a
// seed it does not print (#2284 review).
func killRuleProblems(tt *execTest, rule string) []string {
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
		case len(named) == 0:
			problems = append(problems, fmt.Sprintf("seed %d: the trace names no crash-kit rule, want %q", s.Seed, rule))
		case !slices.Contains(named, rule) || len(named) > 1:
			problems = append(problems, fmt.Sprintf("seed %d: the trace names %q, want only %q", s.Seed, named, rule))
		}
	}
	if failing == 0 {
		problems = append(problems, "no failing seed")
	}
	return problems
}

// TestKillRuleProblems is the negative test of the kill rows' per-seed rule
// check. Each case is one row's seeds, with the trace each failing seed
// left, and the lines killRuleProblems must return. In the two-rule case
// the first failing seed, the one mangosim exec prints, is clean and the
// bad seed sits between clean failing seeds: a walk that keeps only the
// first or only the last failing seed returns nothing.
func TestKillRuleProblems(t *testing.T) {
	const own, other = crashtest.RuleNoResurrection, crashtest.RulePrefixConsistency
	line := func(rule string) string { // a violation line as a trace file holds it
		return "0.000000000 n0.0  |     kv.go:468: crashtest: " + rule + ": key k000002: holds the value of put version 4 (seed=9)\n"
	}
	dir := t.TempDir()
	// written numbers the trace files, so no two cases share one.
	written := 0
	seed := func(n uint64, class, trace string) execRecord { // trace is the seed's trace text; "" = it kept none
		s := execRecord{Seed: n, Class: class}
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
	cases := []struct {
		name  string       // case label
		seeds []execRecord // a row's seeds, in seed order
		want  []string     // the lines killRuleProblems returns, in seed order; nil = none
	}{
		{"every failing seed names only the rule", []execRecord{
			seed(1, clsFaultFail, line(own)), seed(2, clsPass, ""), seed(3, clsFaultFail, line(own))}, nil},
		{"the printed seed is clean, a later failing seed names a second rule, the last is clean", []execRecord{
			seed(1, clsFaultFail, line(own)), seed(2, clsPass, ""), seed(3, clsFaultFail, line(own)+line(other)), seed(4, clsPass, ""), seed(5, clsFaultFail, line(own))},
			[]string{fmt.Sprintf("seed 3: the trace names %q, want only %q", []string{own, other}, own)}},
		{"a later failing seed names only the other rule", []execRecord{
			seed(1, clsFaultFail, line(own)), seed(2, clsPass, ""), seed(3, clsFaultFail, line(other))},
			[]string{fmt.Sprintf("seed 3: the trace names %q, want only %q", []string{other}, own)}},
		{"a later failing seed names no rule", []execRecord{
			seed(1, clsFaultFail, line(own)), seed(2, clsPass, ""), seed(3, clsFaultFail, "0.000000000 n0.0  |     store_test.go:52: open: input/output error (seed=3)\n")},
			[]string{fmt.Sprintf("seed 3: the trace names no crash-kit rule, want %q", own)}},
		{"a plain fail is a failing seed", []execRecord{
			seed(1, clsFaultFail, line(own)), seed(2, clsFail, line(other))},
			[]string{fmt.Sprintf("seed 2: the trace names %q, want only %q", []string{other}, own)}},
		{"a failing seed kept no trace", []execRecord{
			seed(1, clsFaultFail, line(own)), {Seed: 3, Class: clsFaultFail, Trace: missing}},
			[]string{fmt.Sprintf("seed 3 (fault-fail): its trace: %v", readErr)}},
		{"no failing seed", []execRecord{
			seed(1, clsPass, ""), seed(2, clsPass, "")}, []string{"no failing seed"}},
	}
	for _, c := range cases {
		if got := killRuleProblems(&execTest{Name: "TestCrashKV", Seeds: c.seeds}, own); !slices.Equal(got, c.want) {
			t.Errorf("%s: problems = %q, want %q", c.name, got, c.want)
		}
	}
}

// TestExecKitKills is the crash kit plan's kill matrix (section 6): every
// planted bug of examples/crashkv, examples/crashlog and examples/crashqueue
// under mangosim exec is fault-fail, and every failing seed's trace names its
// own rule and no other (killRuleProblems); the correct store of each example
// (kitControls, pinned to the hand-written kitControlList) is stable-pass. The
// derived list is checked against the hand-written one before any control
// subtest runs, so the check holds whatever -run selects; a control whose
// subtest was entered but returned without completing (a t.Skip survives the
// subtest itself) fails the parent, so a skipped or unfinished control fails
// while a subtest -run filtered out never enters and is not required. Each
// crashkv nosync row replays its first failing seed to the identical trace
// and shrinks it to the one
// crash-point that still fails. Before, no test in cmd/mangosim ran the
// examples, so a host or crashtest change could make a planted bug pass,
// or fail on the wrong rule, unnoticed.
func TestExecKitKills(t *testing.T) {
	wasm := map[string]string{}
	for _, row := range kitKills {
		if wasm[row.dir] == "" {
			wasm[row.dir] = buildTestWasm(t, row.dir)
		}
	}
	for _, row := range kitKills {
		t.Run(row.test+"/"+row.bug, func(t *testing.T) {
			env := map[string]string{
				"MANGOSIM_DEMO_BUG": row.bug,
				"MANGOSIM_SEEDS":    row.seeds,
				"MANGOSIM_J":        "4",
			}
			if row.fs != "" {
				env[execFSEnv] = row.fs
			}
			rc, out, rep := runExec(t, row.dir, wasm[row.dir], env, "-test.run=^"+row.test+"$")
			tt := testByName(rep, row.test)
			if rc != 1 || tt == nil || tt.Rollup != rollFaultFail || len(tt.Failing) == 0 {
				t.Fatalf("kill row %s bug %q: exit %d, %+v; want exit 1, fault-fail and a failing seed\n%s", row.dir, row.bug, rc, tt, out)
			}
			// Every failing seed's trace names the row's rule and none of
			// the other three; out holds one seed's output.
			if p := killRuleProblems(tt, row.rule); len(p) > 0 {
				t.Errorf("kill row %s bug %q: not every failing seed's trace names only %q:\n%s\nmangosim exec printed:\n%s", row.dir, row.bug, row.rule, strings.Join(p, "\n"), out)
			}
			// Replay and shrink stay on crashkv's nosync rows (section 6's
			// plan): one example's failing seed stands for the helper's
			// replay and shrink, which TestExecCrashRecover and
			// TestExecCrashShrink cover per example otherwise.
			if row.dir == crashkvDir && row.bug == "nosync" {
				rec := firstSeed(tt, clsFaultFail)
				if rec == nil {
					t.Fatalf("kill row %s bug %q: no fault-fail seed to replay", row.dir, row.bug)
				}
				kitKillReplayShrink(t, row.dir, row.test, wasm[row.dir], rec)
			}
		})
	}
	// The derived control list is checked against the hand-written one here,
	// outside t.Run and before any control runs, as the check read before it
	// moved under the oracle: a closure -run filtered out is never entered,
	// so a list check on what the closures did would fail every filtered run.
	// Completion is per entered closure instead: not t.Parallel (R27), the
	// closure has returned before t.Run returns, so its flags are read from
	// the loop; a closure that returns without completing (a t.Skip, the
	// #2353 r2 follow-up, survives the subtest itself) fails the parent.
	list := kitControls(kitKills)
	if !slices.Equal(list, kitControlList) {
		t.Errorf("TestExecKitKills's control list %v, want the hand-written list %v", list, kitControlList)
	}
	for _, c := range list {
		var entered, completed bool
		t.Run("control/"+c.test, func(t *testing.T) {
			entered = true
			rc, out, rep := runExec(t, c.dir, wasm[c.dir], map[string]string{"MANGOSIM_SEEDS": "1:50", "MANGOSIM_J": "4"}, "-test.run=^"+c.test+"$")
			if tt := testByName(rep, c.test); rc != 0 || tt == nil || tt.Rollup != rollStablePass || len(tt.Seeds) != 50 {
				t.Fatalf("control %s %s: exit %d, %+v; want exit 0 and stable-pass over 50 seeds\n%s", c.dir, c.test, rc, tt, out)
			}
			completed = true
		})
		if entered && !completed {
			t.Errorf("control %s %s: its subtest was entered and returned without completing; a skipped or unfinished control must fail", c.dir, c.test)
		}
	}
}

// kitKillReplayShrink replays one failing seed of the nosync row to the
// identical trace, shrinks it to the one crash-point, and replays that plan
// to the same fault-fail: TestExecCrashRecover's replay and
// TestExecCrashShrink's shrink, on examples/crashkv.
func kitKillReplayShrink(t *testing.T, dir, test, wasm string, rec *execRecord) {
	t.Helper()
	var so, se bytes.Buffer
	if rc, _ := replayFile(rec.Trace, "", "", &so, &se); rc != 1 || !strings.Contains(so.String(), "identical trace "+rec.TraceSHA256) {
		t.Fatalf("mangosim replay %s: rc %d, want exit 1 and identical trace %s\n%s%s", rec.Trace, rc, rec.TraceSHA256, so.String(), se.String())
	}
	shrunk := filepath.Join(t.TempDir(), "shrunk.json")
	so.Reset()
	se.Reset()
	if rc := shrinkCmd([]string{"-exec", rec.Trace, "-o", shrunk, "-budget", "40", "-q"}, &so, &se); rc != 0 {
		t.Fatalf("mangosim shrink -exec %s: rc %d\n%s%s", rec.Trace, rc, so.String(), se.String())
	}
	p, cps := crashPoints(t, shrunk)
	if len(p.Faults) != 1 || len(cps) != 1 {
		t.Fatalf("shrunk plan of seed %d: %+v, want the one crash-point\n%s", rec.Seed, p.Faults, so.String())
	}
	rc, out, rep := runExec(t, dir, wasm, map[string]string{"MANGOSIM_DEMO_BUG": "nosync", "MANGOSIM_PLAN": shrunk}, "-test.run=^"+test+"$")
	if tt := testByName(rep, test); rc != 1 || tt == nil || len(tt.Seeds) != 1 || tt.Seeds[0].Class != clsFaultFail {
		t.Errorf("shrunk plan replay: exit %d, %+v; want exit 1 and fault-fail\n%s", rc, tt, out)
	}
}
