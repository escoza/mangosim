package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/mangosim/crashtest"
)

// kitSeeds returns the seed count a MANGOSIM_SEEDS range spells: "1:200" is
// 200. A range it cannot read fails the test.
func kitSeeds(t *testing.T, seeds string) int {
	t.Helper()
	_, b, ok := strings.Cut(seeds, ":")
	if !ok {
		t.Fatalf("control seed range %q: no colon", seeds)
	}
	n, err := strconv.Atoi(b)
	if err != nil || n <= 0 {
		t.Fatalf("control seed range %q: %v", seeds, err)
	}
	return n
}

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
// whose Close keeps what no Sync acked off the disk. The call fails on a
// healthy disk, so it is part 4's failure now: the host's crash_faulted
// answers no under a crash-point-only run (a crash-point changes the image,
// never a live call's outcome) and under the empty plan a shrink re-runs, so
// every seed fails with faults and with faults off, and the empty-plan run
// fails as well. Where the crash cut keeps every synced write, the trace
// carries the store call's error and no rule; where it tears one, it carries
// the rule the tear breaks and no part-4 line. Before crash_faulted, the
// error read as the fault's: the run was fault-fail on the seeds whose cut
// tore a write, and the empty-plan baseline passed.
func TestExecKitSyncStoreEarlyError(t *testing.T) {
	const name, run = "TestSyncStoreEarlyError", "-test.run=^TestSyncStoreEarlyError$"
	const earlyEnd = "crashtest: op 10 of 41 (delete k000003) returned an error, so the workload ended there: input/output error"
	wasm := buildTestWasm(t, crashKitDir)
	rc, out, rep := runExec(t, crashKitDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:8", "MANGOSIM_J": "4"}, run)
	tt := testByName(rep, name)
	if rc != 1 || tt == nil || tt.Rollup != rollStableFail || len(tt.Seeds) != 8 {
		t.Fatalf("Sync store under CrashSeeded: exit %d, %+v; want exit 1 and stable-fail over 8 seeds\n%s", rc, tt, out)
	}
	ruleSeeds, part4Seeds := 0, 0
	for i := range tt.Seeds {
		s := &tt.Seeds[i]
		if s.Class != clsFail || s.Baseline != clsFail || !strings.Contains(s.FaultKinds, host.FCrashPoint) {
			t.Errorf("seed %d: %+v, want class fail with a failing faults-off baseline and a crash-point\n%s", s.Seed, s, out)
			continue
		}
		tr := mustRead(t, s.Trace)
		named := kitRulesIn(tr)
		switch {
		case len(named) == 0:
			if !strings.Contains(tr, earlyEnd) {
				t.Errorf("seed %d: the trace names no rule and lacks the store call's error:\n%s", s.Seed, tr)
			}
			part4Seeds++
		case len(named) == 1:
			ruleSeeds++
		default:
			t.Errorf("seed %d: the trace names %q, want one rule or the store call's error alone:\n%s", s.Seed, named, tr)
		}
	}
	if ruleSeeds == 0 {
		t.Errorf("no seed of 1:8 lost a value at the crash cut, so the crash bug never showed:\n%s", out)
	}
	if part4Seeds == 0 {
		t.Errorf("no seed of 1:8 failed on the store call's error alone:\n%s", out)
	}
	// The empty plan (the baseline a shrink re-runs) holds no fault that can
	// fail a call, so crash_faulted answers no and the run fails the way the
	// plain one does.
	if rc, out, rep = runExec(t, crashKitDir, wasm, map[string]string{"MANGOSIM_PLAN": emptyPlanFile(t)}, run); rc != 1 {
		t.Fatalf("Sync store under the empty plan: exit %d, %+v; want exit 1: a plan with no call-failing fault answers no\n%s", rc, testByName(rep, name), out)
	}
	if tt := testByName(rep, name); tt == nil || len(tt.Seeds) != 1 || tt.Seeds[0].Class != clsFail {
		t.Errorf("the empty-plan run: %+v, want one failing seed\n%s", tt, out)
	}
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

// kitKillRules are the crash kit's seven rule ids as their failure lines
// start. The ids come from mangosim/crashtest's exported constants, one
// source of truth (rules.go); the ": " keeps one id from matching another's
// message.
var kitKillRules = []string{
	crashtest.RuleAckedSurvives,
	crashtest.RuleNoResurrection,
	crashtest.RulePrefixConsistency,
	crashtest.RuleReadableAfterCrash,
	crashtest.RuleOpensAfterCrash,
	crashtest.RuleAtomicBatch,
	crashtest.RuleWritesAfterRecovery,
}

// kitKill is one row of kitKills: a planted bug of a crash kit example, the
// verdict mangosim exec must give it, and the rules a failing seed's trace
// may name — as tier2Row is for the Tier 2 fixture (exec_kit_tier2_test.go).
type kitKill struct {
	dir      string   // the example's directory, relative to this package's tests
	test     string   // the example's test name to run under mangosim exec
	bug      string   // the MANGOSIM_DEMO_BUG value that plants the bug
	rules    []string // the crash-kit rules a failing seed may name: exactly one of these, or with mustName any of these
	seeds    string   // the row's seed range, as MANGOSIM_SEEDS reads it
	fs       string   // MANGOSIM_FS override; "" = default (ext4), "posix" for torn-append rows (nocrc, strict-open)
	roll     string   // the rollup the row wants; "" fault-fail (the bug needs the crash), otherwise as tier2Row.rollup
	mustName string   // when set: a piece of the failure every failing seed's trace must hold, as a write's name in a violation; such a write's call holds several ops, so one crash may break several of rules
}

// kitKills is the crash kit plan's kill matrix (section 6): each row is one
// planted bug of a crash kit example and the verdict mangosim exec must give
// it. The seed range is the example's measurement. crashkv's chunk-split is
// not a row: it is flaky (it fails with faults off too) and breaks two rules.
// crashlog has no remove, so no bug of it breaks no-resurrection;
// crashqueue's pop-nosync is the queue's no-resurrection row. The nocrc and
// strict-open bugs specifically exercise a torn unsynced append at any
// instant (a posix-only tear, absent under ext4's writeback timing), so those
// rows pin MANGOSIM_FS=posix, as the maintain-no-sync rows do (below); every
// other row and every control runs under the ext4 crash default. The gap rows run the shapes' Maintain and Reopens
// workloads: maintain-no-sync needs the crash (fault-fail) and the posix disk,
// because ext4 writes a file's data out when a rename puts it over an existing
// name (auto_da_alloc), so there the missing fsync loses nothing; the log's
// reopen-drops-last fails every clean run's reopen check (stable-fail); the
// queue's fails every seed too (stable-fail) once the step runs, but what
// breaks depends on the state the reopen meets: an undelivered record
// lost is a hole or an empty queue short of a message (prefix-consistency,
// acked-survives); a delivered record lost shifts the store's popped count,
// and a message an earlier pop took comes back (no-resurrection); on a seed
// where neither shows, the write-after-recovery step's reopen drops its
// last push (writes-after-recovery). The keep-torn-tail rows need a torn
// last record, so they pin posix as nocrc and strict-open do; they fail
// only at the step after the recovery (writes-after-recovery).
// import-no-sync may break two rules, also on one seed: a lost import of a
// put is acked-survives, a lost import of a delete brings the key back, and
// one crash can lose both.
var kitKills = []kitKill{
	{crashkvDir, "TestCrashKV", "nosync", one(crashtest.RuleAckedSurvives), "1:50", "", "", ""},
	{crashkvDir, "TestCrashKV", "delete-nosync", one(crashtest.RuleNoResurrection), "1:50", "", "", ""},
	{crashkvDir, "TestCrashKV", "nocrc", one(crashtest.RulePrefixConsistency), "1:50", "posix", "", ""},
	{crashkvDir, "TestCrashKV", "strict-open", one(crashtest.RuleOpensAfterCrash), "1:50", "posix", "", ""},
	{crashkvDir, "TestCrashKV", "keep-torn-tail", one(crashtest.RuleWritesAfterRecovery), "1:50", "posix", "", ""},
	{crashkvDir, "TestCrashKVBatch", "batch-split", one(crashtest.RuleAtomicBatch), "1:50", "", "", ""},
	{crashkvDir, "TestCrashKVModel", "nosync", one(crashtest.RuleAckedSurvives), "1:50", "", "", ""},
	{crashkvDir, "TestCrashKVModel", "delete-nosync", one(crashtest.RuleNoResurrection), "1:50", "", "", ""},
	{crashkvDir, "TestCrashKVModel", "nocrc", one(crashtest.RulePrefixConsistency), "1:50", "posix", "", ""},
	{crashkvDir, "TestCrashKVModel", "strict-open", one(crashtest.RuleOpensAfterCrash), "1:50", "posix", "", ""},
	{crashkvDir, "TestCrashKVWrites", "import-no-sync", []string{crashtest.RuleAckedSurvives, crashtest.RuleNoResurrection}, "1:200", "", "", `by "import"`},
	{crashlogDir, "TestCrashLog", "nosync", one(crashtest.RuleAckedSurvives), "1:50", "", "", ""},
	{crashlogDir, "TestCrashLog", "roll-early", one(crashtest.RulePrefixConsistency), "1:50", "", "", ""},
	{crashlogDir, "TestCrashLog", "nocrc", one(crashtest.RulePrefixConsistency), "1:50", "posix", "", ""},
	{crashlogDir, "TestCrashLog", "strict-open", one(crashtest.RuleOpensAfterCrash), "1:50", "posix", "", ""},
	{crashlogDir, "TestCrashLog", "keep-torn-tail", one(crashtest.RuleWritesAfterRecovery), "1:50", "posix", "", ""},
	{crashqueueDir, "TestCrashQueue", "nosync", one(crashtest.RuleAckedSurvives), "1:50", "", "", ""},
	{crashqueueDir, "TestCrashQueue", "pop-nosync", one(crashtest.RuleNoResurrection), "1:50", "", "", ""},
	{crashqueueDir, "TestCrashQueue", "nocrc", one(crashtest.RulePrefixConsistency), "1:50", "posix", "", ""},
	{crashqueueDir, "TestCrashQueue", "strict-open", one(crashtest.RuleOpensAfterCrash), "1:50", "posix", "", ""},
	{crashqueueDir, "TestCrashQueue", "keep-torn-tail", one(crashtest.RuleWritesAfterRecovery), "1:50", "posix", "", ""},
	{crashlogDir, "TestCrashLogMaintain", "maintain-no-sync", one(crashtest.RuleAckedSurvives), "1:200", "posix", "", ""},
	{crashlogDir, "TestCrashLogReopens", "reopen-drops-last", one(crashtest.RuleAckedSurvives), "1:200", "", rollStableFail, ""},
	{crashqueueDir, "TestCrashQueueMaintain", "maintain-no-sync", one(crashtest.RuleAckedSurvives), "1:200", "posix", "", ""},
	{crashqueueDir, "TestCrashQueueReopens", "reopen-drops-last", []string{crashtest.RulePrefixConsistency, crashtest.RuleAckedSurvives, crashtest.RuleNoResurrection, crashtest.RuleWritesAfterRecovery}, "1:200", "", rollStableFail, ""},
}

// one is rule as a one-element list, for the rows that break one rule.
func one(rule string) []string { return []string{rule} }

// kitControl is one control run of TestExecKitKills: the example's correct
// store, which must pass every seed with no bug planted.
type kitControl struct {
	dir   string // the example's directory, spelled as kitKill.dir is
	test  string // the example's test name to run under mangosim exec
	seeds string // the seed range, as its rows' first spells it
}

// kitControlList is the hand-written list of control runs: one per crash kit
// example test. TestKitControlsCoversEveryExample pins kitControls against
// it, and TestExecKitKills compares the controls it actually ran against it,
// so an example's rows leaving kitKills, or the kill loop ranging over a
// subset, fails instead of passing silently.
var kitControlList = []kitControl{
	{crashkvDir, "TestCrashKV", "1:50"},
	{crashkvDir, "TestCrashKVBatch", "1:50"},
	{crashkvDir, "TestCrashKVModel", "1:50"},
	{crashkvDir, "TestCrashKVWrites", "1:200"},
	{crashlogDir, "TestCrashLog", "1:50"},
	{crashqueueDir, "TestCrashQueue", "1:50"},
	{crashlogDir, "TestCrashLogMaintain", "1:200"},
	{crashlogDir, "TestCrashLogReopens", "1:200"},
	{crashqueueDir, "TestCrashQueueMaintain", "1:200"},
	{crashqueueDir, "TestCrashQueueReopens", "1:200"},
}

// kitControls derives TestExecKitKills's control list from kitKills: the
// unique (dir, test) pairs of the rows, in row order, each with its first
// row's seed range. One control per example test, so a row added for a new
// example or a new test brings its control with it, and an example cannot
// lose its control while its rows stay.
func kitControls(rows []kitKill) []kitControl {
	var out []kitControl
	for _, r := range rows {
		c := kitControl{dir: r.dir, test: r.test, seeds: r.seeds}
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
// not name exactly one of rules — with several, one or more of rules and no
// other — and one for a row with no failing seed. A
// failing seed is a fail or a fault-fail record (execTest.Failing), and every
// one's trace is read, not the output of the one seed mangosim exec prints
// (exec_report.go report, shownSeed): a bug can break a second rule on a
// seed it does not print (#2284 review).
func killRuleProblems(tt *execTest, rules []string, several bool) []string {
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
		other := slices.ContainsFunc(named, func(r string) bool { return !slices.Contains(rules, r) })
		switch {
		case len(named) == 0:
			problems = append(problems, fmt.Sprintf("seed %d: the trace names no crash-kit rule, want one of %q", s.Seed, rules))
		case other || (len(named) > 1 && !several):
			problems = append(problems, fmt.Sprintf("seed %d: the trace names %q, want one of %q", s.Seed, named, rules))
		}
	}
	if failing == 0 {
		problems = append(problems, "no failing seed")
	}
	return problems
}

// killNameProblems returns one line per failing seed of tt whose trace does
// not hold want, and one for a row with no failing seed. It is the write's
// name check of the kill rows (kitKill.mustName): a lost write of the
// store's own must name the write, not only the rule. It reads every failing
// seed's trace, as killRuleProblems does.
func killNameProblems(tt *execTest, want string) []string {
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
		if !strings.Contains(string(tr), want) {
			problems = append(problems, fmt.Sprintf("seed %d: the trace does not name the write (%q)", s.Seed, want))
		}
	}
	if failing == 0 {
		problems = append(problems, "no failing seed")
	}
	return problems
}

// TestKillNameProblems is the negative test of the kill rows' write-name
// check: a failing seed whose trace names the rule but not the write is a
// problem, a missing trace is a problem of its own, a passing seed is not a
// failing seed, and a row with no failing seed is one.
func TestKillNameProblems(t *testing.T) {
	const want = `by "import"`
	line := func(good bool) string { // a violation line as a trace file holds it
		if good {
			return "0.000000000 n0.0  |     kv.go:468: crashtest: acked-survives: key k000003: absent, want put version 4 " + want + " (seed=9)\n"
		}
		return "0.000000000 n0.0  |     kv.go:468: crashtest: acked-survives: key k000003: absent, want put version 4 (seed=9)\n"
	}
	dir := t.TempDir()
	written := 0
	seed := func(n uint64, class, trace string) execRecord {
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
		name  string
		seeds []execRecord
		want  []string
	}{
		{"every failing seed names the write", []execRecord{
			seed(1, clsFaultFail, line(true)), seed(2, clsPass, ""), seed(3, clsFaultFail, line(true))}, nil},
		{"a failing seed names the rule but not the write", []execRecord{
			seed(1, clsFaultFail, line(true)), seed(2, clsPass, ""), seed(3, clsFaultFail, line(false)), seed(4, clsFaultFail, line(true))},
			[]string{fmt.Sprintf("seed 3: the trace does not name the write (%q)", want)}},
		{"every failing seed misses it", []execRecord{
			seed(1, clsFaultFail, line(false))},
			[]string{fmt.Sprintf("seed 1: the trace does not name the write (%q)", want)}},
		{"a failing seed kept no trace", []execRecord{
			seed(1, clsFaultFail, line(true)), {Seed: 3, Class: clsFail, Trace: missing}},
			[]string{fmt.Sprintf("seed 3 (fail): its trace: %v", readErr)}},
		{"no failing seed", []execRecord{
			seed(1, clsPass, ""), seed(2, clsPass, "")}, []string{"no failing seed"}},
	}
	for _, c := range cases {
		if got := killNameProblems(&execTest{Name: "TestCrashKVWrites", Seeds: c.seeds}, want); !slices.Equal(got, c.want) {
			t.Errorf("%s: problems = %q, want %q", c.name, got, c.want)
		}
	}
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
		rules []string     // the row's allowed rules; nil = one(own)
		seeds []execRecord // a row's seeds, in seed order
		want  []string     // the lines killRuleProblems returns, in seed order; nil = none
	}{
		{"every failing seed names only the rule", nil, []execRecord{
			seed(1, clsFaultFail, line(own)), seed(2, clsPass, ""), seed(3, clsFaultFail, line(own))}, nil},
		{"the printed seed is clean, a later failing seed names a second rule, the last is clean", nil, []execRecord{
			seed(1, clsFaultFail, line(own)), seed(2, clsPass, ""), seed(3, clsFaultFail, line(own)+line(other)), seed(4, clsPass, ""), seed(5, clsFaultFail, line(own))},
			[]string{fmt.Sprintf("seed 3: the trace names %q, want one of %q", []string{own, other}, []string{own})}},
		{"a later failing seed names only the other rule", nil, []execRecord{
			seed(1, clsFaultFail, line(own)), seed(2, clsPass, ""), seed(3, clsFaultFail, line(other))},
			[]string{fmt.Sprintf("seed 3: the trace names %q, want one of %q", []string{other}, []string{own})}},
		{"a later failing seed names no rule", nil, []execRecord{
			seed(1, clsFaultFail, line(own)), seed(2, clsPass, ""), seed(3, clsFaultFail, "0.000000000 n0.0  |     store_test.go:52: open: input/output error (seed=3)\n")},
			[]string{fmt.Sprintf("seed 3: the trace names no crash-kit rule, want one of %q", []string{own})}},
		{"a plain fail is a failing seed", nil, []execRecord{
			seed(1, clsFaultFail, line(own)), seed(2, clsFail, line(other))},
			[]string{fmt.Sprintf("seed 2: the trace names %q, want one of %q", []string{other}, []string{own})}},
		{"a failing seed kept no trace", nil, []execRecord{
			seed(1, clsFaultFail, line(own)), {Seed: 3, Class: clsFaultFail, Trace: missing}},
			[]string{fmt.Sprintf("seed 3 (fault-fail): its trace: %v", readErr)}},
		{"no failing seed", nil, []execRecord{
			seed(1, clsPass, ""), seed(2, clsPass, "")}, []string{"no failing seed"}},
		// A row that lists two rules, as the queue's reopen-drops-last does:
		// either alone is fine, both at once are not.
		{"two rules, each seed names one of them", []string{own, other}, []execRecord{
			seed(1, clsFaultFail, line(own)), seed(2, clsFail, line(other))}, nil},
		{"two rules, a seed names both", []string{own, other}, []execRecord{
			seed(1, clsFaultFail, line(own)+line(other))},
			[]string{fmt.Sprintf("seed 1: the trace names %q, want one of %q", []string{own, other}, []string{own, other})}},
	}
	for _, c := range cases {
		rules := c.rules
		if rules == nil {
			rules = []string{own}
		}
		if got := killRuleProblems(&execTest{Name: "TestCrashKV", Seeds: c.seeds}, rules, false); !slices.Equal(got, c.want) {
			t.Errorf("%s: problems = %q, want %q", c.name, got, c.want)
		}
	}
	// With several (a row whose write call holds several ops) a seed may name
	// both of the row's rules, and still no rule the row does not list.
	both := &execTest{Name: "TestCrashKVWrites", Seeds: []execRecord{
		seed(1, clsFaultFail, line(own)+line(other)), seed(2, clsFaultFail, line(other))}}
	if got := killRuleProblems(both, []string{own, other}, true); len(got) != 0 {
		t.Errorf("several, both rules listed: problems = %q, want none", got)
	}
	want := []string{
		fmt.Sprintf("seed 1: the trace names %q, want one of %q", []string{own, other}, []string{own}),
		fmt.Sprintf("seed 2: the trace names %q, want one of %q", []string{other}, []string{own})}
	if got := killRuleProblems(both, []string{own}, true); !slices.Equal(got, want) {
		t.Errorf("several, a rule the row does not list: problems = %q, want %q", got, want)
	}
}

// TestExecKitKills is the crash kit plan's kill matrix (section 6): every
// planted bug of examples/crashkv, examples/crashlog and examples/crashqueue
// under mangosim exec fails on the rollup its row wants (fault-fail;
// stable-fail where a clean run catches the bug too, as both
// reopen-drops-last rows do), and every failing seed's trace names exactly one of its row's
// rules (killRuleProblems); the correct store of each example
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
	// One build per distinct dir, all three concurrently: the builds are
	// independent go invocations (buildTestWasms), and serially they cost
	// about 20 s of this test's wall time.
	var dirs []string
	for _, row := range kitKills {
		if !slices.Contains(dirs, row.dir) {
			dirs = append(dirs, row.dir)
		}
	}
	built := buildTestWasms(t, dirs...)
	wasm := map[string]string{}
	for i, dir := range dirs {
		wasm[dir] = built[i]
	}
	for _, row := range kitKills {
		t.Run(row.test+"/"+row.bug, func(t *testing.T) {
			wantRoll := row.roll
			if wantRoll == "" {
				wantRoll = rollFaultFail
			}
			env := map[string]string{
				"MANGOSIM_DEMO_BUG": row.bug,
				"MANGOSIM_SEEDS":    row.seeds,
				// J is the harness's per-seed worker count only: the seeds
				// are independent and each seed's verdict is the same at
				// any J, so the box's spare cores shorten the 50- and
				// 200-seed rows without touching a verdict.
				"MANGOSIM_J": "8",
			}
			if row.fs != "" {
				env[execFSEnv] = row.fs
			}
			rc, out, rep := runExec(t, row.dir, wasm[row.dir], env, "-test.run=^"+row.test+"$")
			tt := testByName(rep, row.test)
			if rc != 1 || tt == nil || tt.Rollup != wantRoll || len(tt.Failing) == 0 {
				t.Fatalf("kill row %s bug %q: exit %d, %+v; want exit 1, %s and a failing seed\n%s", row.dir, row.bug, rc, tt, wantRoll, out)
			}
			// Every failing seed's trace names the row's rule and none of
			// the others; out holds one seed's output.
			if p := killRuleProblems(tt, row.rules, row.mustName != ""); len(p) > 0 {
				t.Errorf("kill row %s bug %q: not every failing seed's trace names one of %q:\n%s\nmangosim exec printed:\n%s", row.dir, row.bug, row.rules, strings.Join(p, "\n"), out)
			}
			// A row that names a write checks that every failing seed's
			// trace names it too: a lost write of the store's own is named.
			if row.mustName != "" {
				if p := killNameProblems(tt, row.mustName); len(p) > 0 {
					t.Errorf("kill row %s bug %q: not every failing seed's trace names %q:\n%s", row.dir, row.bug, row.mustName, strings.Join(p, "\n"))
				}
			}
			// Replay and shrink stay on crashkv's nosync rows (section 6's
			// plan): one example's failing seed stands for the helper's
			// replay and shrink, which TestExecCrashRecover and
			// TestExecCrashShrink cover per example otherwise. The
			// keep-torn-tail row of TestCrashKV is replayed and shrunk too:
			// its failure comes from the write-after-recovery step, after the
			// crash scope, so the trace and the one crash-point must still
			// reproduce it.
			if row.dir == crashkvDir && (row.bug == "nosync" || row.test == "TestCrashKV" && row.bug == "keep-torn-tail") {
				rec := firstSeed(tt, clsFaultFail)
				if rec == nil {
					t.Fatalf("kill row %s bug %q: no fault-fail seed to replay", row.dir, row.bug)
				}
				kitKillReplayShrink(t, row.dir, row.test, row.bug, wasm[row.dir], rec)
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
		n := kitSeeds(t, c.seeds)
		t.Run("control/"+c.test, func(t *testing.T) {
			entered = true
			rc, out, rep := runExec(t, c.dir, wasm[c.dir], map[string]string{"MANGOSIM_SEEDS": c.seeds, "MANGOSIM_J": "8"}, "-test.run=^"+c.test+"$")
			if tt := testByName(rep, c.test); rc != 0 || tt == nil || tt.Rollup != rollStablePass || len(tt.Seeds) != n {
				t.Fatalf("control %s %s: exit %d, %+v; want exit 0 and stable-pass over %d seeds\n%s", c.dir, c.test, rc, tt, n, out)
			}
			completed = true
		})
		if entered && !completed {
			t.Errorf("control %s %s: its subtest was entered and returned without completing; a skipped or unfinished control must fail", c.dir, c.test)
		}
	}
}

// kitReadableDir is the fixture of the readable-after-crash rule's exec test
// (TestExecKitReadable): a file-per-key store whose Put makes the key's name
// durable but returns before the value's bytes are, so a crash leaves a value
// file torn, and whose Get verifies a length-and-checksum envelope and
// answers a torn file with an error (testdata/exec/kitreadable). The store
// always opens, and a delete is durable, so a failing seed breaks this rule
// and no other.
const kitReadableDir = "testdata/exec/kitreadable"

// readableFatal matches the rule's reported line in a trace: the location is
// the rule's own site in rules.go (TestKVReportSites), so a logged violation
// line, which a Logf prints with the crashtest: prefix and another file's
// location, cannot match.
var readableFatal = regexp.MustCompile(`rules\.go:\d+: ` + crashtest.RuleReadableAfterCrash + `: key k`)

// TestExecKitReadable: under mangosim exec the torn-read store fails
// readable-after-crash. Every seed's faults-off baseline passes (with no
// crash the store is exact), every failing seed is fault-fail whose trace
// fails on this rule alone, at least one seed fails, and report.md's failure
// text for the test starts with the rule. Before the rule, the same run
// stopped with "crashtest: Get(...) after recovery", a message about the
// glue, not the store.
func TestExecKitReadable(t *testing.T) {
	const name = "TestReadableStore"
	env := map[string]string{"MANGOSIM_SEEDS": "1:12", "MANGOSIM_J": "4"}
	wasm := buildTestWasm(t, kitReadableDir)
	rc, out, rep := runExec(t, kitReadableDir, wasm, env, "-test.run=^"+name+"$")
	tt := testByName(rep, name)
	if rc != 1 || tt == nil || tt.Rollup != rollFaultFail || len(tt.Failing) == 0 {
		t.Fatalf("torn-read store under CrashSeeded: exit %d, %+v; want exit 1, fault-fail and a failing seed\n%s", rc, tt, out)
	}
	readable := 0
	for i := range tt.Seeds {
		s := &tt.Seeds[i]
		if s.Class != clsFail && s.Class != clsFaultFail {
			if s.Class != clsPass {
				t.Errorf("seed %d: class %s (%s), want pass or fault-fail:\n%s", s.Seed, s.Class, s.Reason, out)
			}
			continue
		}
		if s.Baseline != clsPass {
			t.Errorf("seed %d (%s): faults-off baseline %s, want pass\n%s", s.Seed, s.Class, s.Baseline, out)
		}
		tr := mustRead(t, s.Trace)
		if named := kitRulesIn(tr); len(named) != 1 || named[0] != crashtest.RuleReadableAfterCrash {
			t.Errorf("seed %d (%s): the trace names %q, want only %q", s.Seed, s.Class, named, crashtest.RuleReadableAfterCrash)
		}
		if !readableFatal.MatchString(tr) {
			t.Errorf("seed %d (%s): the trace does not fail on the rule (its site's line):\n%s", s.Seed, s.Class, tr)
		}
		if strings.Contains(tr, "after recovery:") {
			t.Errorf("seed %d (%s): the read error stayed the plain no-rule message:\n%s", s.Seed, s.Class, tr)
		}
		readable++
	}
	if readable == 0 {
		t.Errorf("no seed of 1:12 failed on %s:\n%s", crashtest.RuleReadableAfterCrash, out)
	}
	// The failure text the run reports starts with the rule: the printed
	// seed's output (report.md's row points at the same traces) holds the
	// rule's site line, and every failing seed fails on this rule alone.
	if !readableFatal.MatchString(out) {
		t.Errorf("the printed failure does not start with %s:\n%s", crashtest.RuleReadableAfterCrash, out)
	}
}

// kitKillReplayShrink replays one failing seed of a row of bug to the
// identical trace, shrinks it to the one crash-point, and replays that plan
// to the same fault-fail: TestExecCrashRecover's replay and
// TestExecCrashShrink's shrink, on examples/crashkv. The plan records the
// disk profile, so a posix row's plan re-runs on posix.
func kitKillReplayShrink(t *testing.T, dir, test, bug, wasm string, rec *execRecord) {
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
	rc, out, rep := runExec(t, dir, wasm, map[string]string{"MANGOSIM_DEMO_BUG": bug, "MANGOSIM_PLAN": shrunk}, "-test.run=^"+test+"$")
	if tt := testByName(rep, test); rc != 1 || tt == nil || len(tt.Seeds) != 1 || tt.Seeds[0].Class != clsFaultFail {
		t.Errorf("shrunk plan replay: exit %d, %+v; want exit 1 and fault-fail\n%s", rc, tt, out)
	}
}
