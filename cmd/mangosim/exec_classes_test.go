package main

// The class registry's exhaustiveness test (the plan document
// PR2): one synthetic record per class of execClasses through every consumer
// of the class strings — rollup, rollTest, execExit, shownSeed, the md and
// json report, and replayExecExit — so a class that reaches a consumer only
// through its fail-closed default, or with an empty reason, fails here
// (R1's pattern: the table is the one list, and this test walks it).

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/host"
)

// classRollups is what one seed of each class rolls up to, and that roll-up's
// exit code with no MANGOSIM_*_OK excuse. It names every entry of execClasses,
// so a class added to the table without a row here fails the count check, and
// a row without the class fails the walk.
var classRollups = map[string]struct {
	roll string
	exit int
}{
	clsPass:         {rollStablePass, 0},
	clsFail:         {rollStableFail, 1},
	clsFaultFail:    {rollFaultFail, 1},
	clsTimeout:      {rollTimeout, 1},
	clsWatchdog:     {rollWatchdog, 1},
	clsInconclusive: {rollInconclusive, 3},
	clsUnsupported:  {rollUnsupported, 3},
	clsInternal:     {rollInternal, 2},
}

// classRank is the documented rank of rollup and shownSeed (the rollup comment
// in exec_classify.go): internal > fail > fault-fail > timeout > watchdog >
// inconclusive > unsupported > pass. TestClassPairs checks every pair of
// classes against it, in both record orders, so an order mutant (a class
// moved in either switch) cannot survive the way a one-class-at-a-time walk
// lets it.
var classRank = map[string]int{
	clsInternal: 0, clsFail: 1, clsFaultFail: 2, clsTimeout: 3, clsWatchdog: 4,
	clsInconclusive: 5, clsUnsupported: 6, clsPass: 7,
}

// TestClassPairs walks every unordered pair of execClasses: the rollup and the
// shownSeed of {a, b} in both orders must match the documented rank table.
// The two mixes a bare rank cannot express are checked too: fail beside
// fault-fail rolls up fault-fail, and fail beside pass rolls up flaky; and an
// internal seed's reason must count the failing seed beside it (review r1's
// survivors A, B, B2, C, C2 and D each break exactly one of these rows).
func TestClassPairs(t *testing.T) {
	if len(classRank) != len(execClasses) {
		t.Fatalf("%d classes in execClasses but %d in classRank (execClasses: %v)", len(execClasses), len(classRank), execClasses)
	}
	for _, a := range execClasses {
		if _, ok := classRank[a]; !ok {
			t.Fatalf("class %q is in execClasses but classRank has no row for it", a)
		}
		for _, b := range execClasses {
			if classRank[b] > classRank[a] {
				continue // one row per unordered pair; both orders below
			}
			t.Run(a+"+"+b, func(t *testing.T) {
				ra, rb := classRank[a], classRank[b]
				hi, lo := a, b
				if rb < ra {
					hi, lo = b, a
				}
				// The roll-up the rank table documents for the pair.
				wantRoll := classRollups[hi].roll
				switch {
				case hi == clsFail && lo == clsFaultFail:
					wantRoll = rollFaultFail
				case hi == clsFail && lo == clsPass:
					wantRoll = rollFlaky
				}
				// The shown seed: the record whose class ranks first.
				wantShown := 0 // recs[0] is a, recs[1] is b
				if rb < ra {
					wantShown = 1
				}
				for _, order := range [][2]string{{a, b}, {b, a}} {
					w, s := wantRoll, wantShown
					if order[0] != a { // swapped: the winner's index moves with it
						s = 1 - wantShown
					}
					recs := []execRecord{{Test: "TestX", Seed: 1, Class: order[0], Reason: "r " + order[0]}, {Test: "TestX", Seed: 2, Class: order[1], Reason: "r " + order[1]}}
					roll, why := rollup(recs)
					if roll != w {
						t.Errorf("rollup of %s+%s: %q, want %q (rank %s > %s)", order[0], order[1], roll, w, hi, lo)
					}
					if i := shownSeed(recs); i != s {
						t.Errorf("shownSeed of %s+%s: %d (%s), want %d (%s)", order[0], order[1], i, recs[i].Class, s, recs[s].Class)
					}
					// An internal seed names the failing seed beside it, so a
					// watchdog (or any failing class) is never dropped from
					// that count (review r1's mutant D).
					if order[0] == clsInternal || order[1] == clsInternal {
						other := order[0]
						if other == clsInternal {
							other = order[1]
						}
						failing := map[string]bool{clsFail: true, clsFaultFail: true, clsTimeout: true, clsWatchdog: true}
						if failing[other] && !strings.Contains(why, "(1 other seeds also fail or time out)") {
							t.Errorf("rollup of internal+%s: reason %q does not count the other failing seed", other, why)
						}
					}
				}
			})
		}
	}
}

// TestClassesExhaustive runs one record per class through every switch that
// consumes a class or roll-up string.
func TestClassesExhaustive(t *testing.T) {
	if len(classRollups) != len(execClasses) {
		t.Fatalf("%d classes in execClasses but %d expected roll-ups: a class was added or removed without the other list (execClasses: %v)", len(execClasses), len(classRollups), execClasses)
	}
	// A class not in the registry is inconclusive to the exit rule
	// (fail-closed), never a pass.
	if got := seedExitClass("bogus"); got != rollInconclusive {
		t.Errorf("seedExitClass of an unknown class = %q, want %q", got, rollInconclusive)
	}
	seen := map[string]bool{}
	for _, cls := range execClasses {
		if cls == "" || seen[cls] {
			t.Fatalf("execClasses holds %q twice or empty (%v)", cls, execClasses)
		}
		seen[cls] = true
		w, ok := classRollups[cls]
		if !ok {
			t.Fatalf("class %q is in execClasses but classRollups has no row for it", cls)
		}
		t.Run(cls, func(t *testing.T) {
			reason := "reason of " + cls
			recs := []execRecord{{Test: "TestX", Seed: 1, Class: cls, Reason: reason}}
			roll, why := rollup(recs)
			if roll != w.roll {
				t.Errorf("rollup of one %s seed: %q, want %q", cls, roll, w.roll)
			}
			if cls != clsPass && why == "" {
				t.Errorf("rollup of one %s seed: reason is empty", cls)
			}
			// seedExitClass: what one seed of the class adds to the exit
			// rule's counts is its roll-up, except pass and fail, whose
			// meaning is the test's roll-up.
			wantSeed := w.roll
			if cls == clsPass || cls == clsFail {
				wantSeed = ""
			}
			if got := seedExitClass(cls); got != wantSeed {
				t.Errorf("seedExitClass(%s) = %q, want %q", cls, got, wantSeed)
			}
			one := &execReport{Tests: []execTest{rollTest("TestX", recs)}}
			if rc := execExit(one, &execOpts{}); rc != w.exit {
				t.Errorf("execExit of %s (%s): %d, want %d", roll, cls, rc, w.exit)
			}
			// No MANGOSIM_*_OK excuse reaches a failing or internal roll-up: with
			// all three set the exit must not move (review r1's mutant E let
			// MANGOSIM_INCONCLUSIVE_OK excuse a watchdog).
			if w.exit == 1 || w.exit == 2 {
				if rc := execExit(one, &execOpts{excused: exc(rollFlaky, rollInconclusive, rollUnsupported)}); rc != w.exit {
					t.Errorf("execExit of %s with every MANGOSIM_*_OK excuse: %d, want %d (no excuse covers it)", roll, rc, w.exit)
				}
			}
			// rollTest carries the roll-up and its reason into the report.
			tt := rollTest("TestX", recs)
			if tt.Rollup != w.roll || tt.Reason != why {
				t.Errorf("rollTest: %q (%q), want %q (%q)", tt.Rollup, tt.Reason, w.roll, why)
			}
			// shownSeed picks a seed of the class over a passing seed (the
			// class-priority walk: every non-pass class must be in it); for
			// pass, the lowest seed is shown.
			recs = append([]execRecord{{Test: "TestX", Seed: 0, Class: clsPass}}, recs...)
			want := 1
			if cls == clsPass {
				want = 0
			}
			if i := shownSeed(recs); i != want {
				t.Errorf("shownSeed of a pass seed and a %s seed: %d, want %d", cls, i, want)
			}
			// The md and json report render the roll-up with its reason, not
			// an empty cell or a refused marshal.
			rep := &execReport{Package: "p", Dir: "/d", GuestSHA256: "0123456789abcdef", MountSHA256: "0123456789abcdef",
				Host: "h", Seeds: "1:1", Faults: "none", Timeout: "1m0s", Net: "simnet", StdSets: "none", Sched: "none",
				Compat: "none", Counts: [][2]any{{roll, 1}}, Tests: []execTest{tt}, Exit: w.exit}
			out := t.TempDir()
			if err := writeExecReport(out, rep); err != nil {
				t.Fatalf("writeExecReport: %v", err)
			}
			md, err := os.ReadFile(filepath.Join(out, "report.md"))
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Contains(md, []byte("| TestX | "+roll+" | ")) {
				t.Errorf("report.md has no %s row:\n%s", roll, md)
			}
			var back execReport
			b, err := os.ReadFile(filepath.Join(out, "report.json"))
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(b, &back); err != nil {
				t.Fatalf("report.json of a %s roll-up does not unmarshal: %v", roll, err)
			}
			if len(back.Tests) != 1 || back.Tests[0].Rollup != roll || back.Tests[0].Reason != why {
				t.Errorf("report.json: %+v, want one test rolled up to %q", back.Tests, roll)
			}
			// replayExecExit never answers a known class with its fail-closed
			// default ("not a known mangosim exec class").
			rc, note := replayExecExit(cls)
			if strings.Contains(note, "not a known mangosim exec class") {
				t.Errorf("replayExecExit(%q) = %d, %q: the fail-closed default", cls, rc, note)
			}
			if rc != w.exit {
				t.Errorf("replayExecExit(%q) = %d, want %d (a replaying failure reproduces, a pass passes)", cls, rc, w.exit)
			}
		})
	}
}

// TestExecHeaderRoundTrip records one real run with every knob set to a
// distinctive value and reads the trace back through loadExecRun (the path
// mangosim replay and mangosim shrink -exec take): every knob the runner writes
// into the header comes back as the same typed value, the watchdog included.
// A knob that only writeExecTrace writes and loadExecRun ignores would make
// a replay re-run differently than it was recorded.
func TestExecHeaderRoundTrip(t *testing.T) {
	wasm := buildTestWasm(t, filepath.Join(testWd, classifyDir))
	env := map[string]string{"MANGOSIM_SEEDS": "1:1", "MANGOSIM_TIMEOUT": "7s", "MANGOSIM_WATCHDOG": "3s",
		"MANGOSIM_FAULTS": "net", "MANGOSIM_FAULT_RATE": "2", "MANGOSIM_NETCLOSE": "linux",
		"MANGOSIM_CLOCK_CHARGE": "2us", "MANGOSIM_SPIN_YIELD": "1ms", "MANGOSIM_VIRTUAL_LIMIT": "9m"}
	rc, out, rep := runExec(t, classifyDir, wasm, env, "-test.run=^TestFail$")
	tt := testByName(rep, "TestFail")
	if rc != 1 || tt == nil || len(tt.Seeds) != 1 || tt.Seeds[0].Trace == "" {
		t.Fatalf("exit %d, %+v, want exit 1 and TestFail's recorded trace\n%s", rc, tt, out)
	}
	trace := tt.Seeds[0].Trace
	b, err := os.ReadFile(trace)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"watchdog":"3s"`) {
		t.Errorf("trace header does not record the watchdog:\n%s", b)
	}
	h, _, err := host.ReadTraceFile(b, host.TraceForView)
	if err != nil {
		t.Fatal(err)
	}
	x, err := loadExecRun(trace, h, "", "", execHostWarn, false, io.Discard)
	if err != nil {
		t.Fatalf("loadExecRun: %v", err)
	}
	if x.timeout != 7*time.Second || x.watchdog != 3*time.Second || x.vlimit != 9*time.Minute ||
		x.clockCharge != 2*time.Microsecond || x.spinYield != time.Millisecond || x.tune.Rate != "2" ||
		x.tune.Close != host.CloseLinux {
		t.Errorf("loadExecRun read back timeout=%v watchdog=%v vlimit=%v clockCharge=%v spinYield=%v rate=%q close=%v, want 7s 3s 9m0s 2us 1ms 2 linux",
			x.timeout, x.watchdog, x.vlimit, x.clockCharge, x.spinYield, x.tune.Rate, x.tune.Close)
	}
}

// TestExecReplayHashesOnce: the path mangosim replay and mangosim shrink
// -exec take (loadExecRun) hashes the test binary once, when it loads it
// (host.Load; the header check, the Fast verdict and the first compile take
// the Module), and a re-run adds none (host.RunModule), so a shrink over
// many plans hashes once per process (exec speed PR 3). Mutant "a per-run
// hash left in the re-run" (run through host.Run(x.wasm)): 1 + runs.
func TestExecReplayHashesOnce(t *testing.T) {
	wasm := buildTestWasm(t, filepath.Join(testWd, classifyDir))
	rc, out, rep := runExec(t, classifyDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:1"}, "-test.run=^TestFail$")
	tt := testByName(rep, "TestFail")
	if rc != 1 || tt == nil || len(tt.Seeds) != 1 || tt.Seeds[0].Trace == "" {
		t.Fatalf("exit %d, %+v, want exit 1 and TestFail's recorded trace\n%s", rc, tt, out)
	}
	trace := tt.Seeds[0].Trace
	b, err := os.ReadFile(trace)
	if err != nil {
		t.Fatal(err)
	}
	h, _, err := host.ReadTraceFile(b, host.TraceForView)
	if err != nil {
		t.Fatal(err)
	}
	before := host.ModuleHashes()
	x, err := loadExecRun(trace, h, "", "", execHostWarn, false, io.Discard)
	if err != nil {
		t.Fatalf("loadExecRun: %v", err)
	}
	if got := host.ModuleHashes() - before; got != 1 {
		t.Fatalf("loadExecRun hashed the module %d times, want 1 (Load)", got)
	}
	n := host.ModuleHashes()
	for i := 0; i < 3; i++ {
		r, oc := x.run(context.Background(), x.crash, nil)
		if r == nil {
			t.Fatalf("re-run %d: no result (%+v)", i, oc)
		}
	}
	if got := host.ModuleHashes() - n; got != 0 {
		t.Fatalf("three re-runs hashed the module %d times, want 0", got)
	}
}

// TestExecHeaderWatchdogForms: a trace header whose watchdog is not a
// duration, or is negative, is refused by loadExecRun (fail closed, R22),
// while the old-trace form — no watchdog key at all, from before the knob
// existed — replays with the watchdog off, as it was recorded.
func TestExecHeaderWatchdogForms(t *testing.T) {
	wasm := buildTestWasm(t, filepath.Join(testWd, classifyDir))
	rc, out, rep := runExec(t, classifyDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:1", "MANGOSIM_WATCHDOG": "3s"}, "-test.run=^TestFail$")
	tt := testByName(rep, "TestFail")
	if rc != 1 || tt == nil || tt.Seeds[0].Trace == "" {
		t.Fatalf("exit %d, %+v, want exit 1 and a recorded trace\n%s", rc, tt, out)
	}
	trace := tt.Seeds[0].Trace
	for _, wd := range []string{"fast", "-1s"} {
		p := traceWithWatchdog(t, trace, func(h *host.Header) { h.Exec["watchdog"] = wd })
		h, _, err := host.ReadTraceFile(readTraceBytes(t, p), host.TraceForView)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := loadExecRun(p, h, "", "", execHostWarn, false, io.Discard); err == nil || !strings.Contains(err.Error(), "bad exec header") {
			t.Errorf("loadExecRun(watchdog %q) = %v, want a bad-exec-header refusal", wd, err)
		}
	}
	// The pre-PR2 form: the header has no watchdog key.
	p := traceWithWatchdog(t, trace, func(h *host.Header) { delete(h.Exec, "watchdog") })
	h, _, err := host.ReadTraceFile(readTraceBytes(t, p), host.TraceForView)
	if err != nil {
		t.Fatal(err)
	}
	x, err := loadExecRun(p, h, "", "", execHostWarn, false, io.Discard)
	if err != nil {
		t.Fatalf("a trace without a watchdog key (recorded before the knob existed) must replay with the knob off: %v", err)
	}
	if x.watchdog != 0 {
		t.Errorf("watchdog of a trace without the key: %v, want 0 (off)", x.watchdog)
	}
}

// traceWithWatchdog rewrites a recorded trace's header through the host's own
// header marshal (the same writer mangosim uses) after applying edit, so a
// test can feed the replay and shrink paths a run with modified header fields
// or knob values.
func traceWithWatchdog(t *testing.T, trace string, edit func(*host.Header)) string {
	t.Helper()
	b := readTraceBytes(t, trace)
	h, body, err := host.ReadTraceFile(b, host.TraceForRerun)
	if err != nil {
		t.Fatal(err)
	}
	edit(&h)
	p := filepath.Join(t.TempDir(), "trace.txt")
	if err := os.WriteFile(p, h.Marshal(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func readTraceBytes(t *testing.T, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
