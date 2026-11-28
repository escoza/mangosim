package main

// A guest the linear memory cap ended (host.Result.MemCapHit) is
// inconclusive, not fail: the RE-4 bbolt run's TestDB_Put_VeryLarge died of
// "fatal error: out of memory" at wasm32's 4 GiB on 11 of 20 seeds and rolled
// up flaky.

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"go.escoza.com/mangosim/host"
)

// capTrace is a synthetic trace of the test node n0.0, one line per entry,
// with MemCapHit set to hit.
func capTrace(hit []string, lines ...string) *host.Result {
	var b strings.Builder
	for _, l := range lines {
		b.WriteString("0.000000000 n0.0      " + l + "\n")
	}
	return &host.Result{Trace: []byte(b.String()), MemCapHit: hit}
}

// withLines is base followed by more, in a new slice.
func withLines(base []string, more ...string) []string {
	return append(append([]string(nil), base...), more...)
}

// oomLines are the RE-4 seed's output shape under go test -json
// (-test.v=test2json, so the RUN line is ^V-framed): the Go runtime's own
// death on the refused memory.grow, with no verdict for the test.
var oomLines = []string{
	"| \x16=== RUN   TestDB_Put_VeryLarge",
	"|     btesting.go:54: Opening bbolt DB at: /tmp/TestDB_Put_VeryLarge4214751875/001/db",
	"| runtime: out of memory: cannot allocate 1073741824-byte block (3893723136 in use)",
	"| fatal error: out of memory",
	"|",
	"| goroutine 8 gp=0x503180 m=0 mp=0x466f00 [running]:",
	"| runtime.throw({0x1982f, 0xd})",
}

// plainOOM is oomLines under plain go test or -v: no ^V frame.
var plainOOM = withLines([]string{"| === RUN   TestDB_Put_VeryLarge"}, oomLines[1:]...)

func TestClassifyMemCap(t *testing.T) {
	const test = "TestDB_Put_VeryLarge"
	n0 := []string{"n0.0"}
	const trap = "error wasm error: unreachable"
	const hostPanic = "error runtime error: index out of range [3] with length 3 (recovered by wazero)"
	timeoutPanic := []string{"| === RUN   " + test, "| panic: test timed out after 1s", "| \trunning tests:", "exit 2"}
	// jrun is the ^V-framed RUN line of -test.v=test2json: only after one is
	// a ^O testing's mark (scanVerdict)
	jrun := "| \x16=== RUN   " + test
	unsup := func(r *host.Result) *host.Result {
		r.Unsupported = &host.Unsupported{Node: "n0.0", Call: "fs: path_link"}
		return r
	}
	for _, c := range []struct {
		name, class, reason string // reason: a substring the Reason must hold
		r                   *host.Result
	}{
		{"capped, no verdict", clsInconclusive, "memory cap: n0.0 (guest linear memory limit 4 GiB", capTrace(n0, withLines(oomLines, "exit 2")...)},
		{"capped after --- PASS", clsInconclusive, "memory cap: n0.0", capTrace(n0, withLines([]string{"| === RUN   " + test, "| --- PASS: " + test + " (0.10s)"}, withLines(oomLines[2:], "exit 2")...)...)},
		{"capped, exit 0 after --- PASS", clsInconclusive, "memory cap: n0.0", capTrace(n0, "| --- PASS: "+test+" (0.10s)", "| PASS", "exit 0")},
		{"capped, a child's hit", clsInconclusive, "memory cap: n0.0/p4", capTrace([]string{"n0.0/p4"}, "| --- PASS: "+test+" (0.10s)", "| PASS", "exit 0")},
		{"capped, two incarnations", clsInconclusive, "memory cap: n0.0, memory cap: n0.0/p4", capTrace([]string{"n0.0", "n0.0/p4"}, withLines(oomLines, "exit 2")...)},
		{"capped after --- FAIL stays fail", clsFail, "", capTrace(n0, withLines([]string{"| === RUN   " + test, "|     x_test.go:9: bad", "| --- FAIL: " + test + " (0.10s)"}, withLines(oomLines[2:], "exit 2")...)...)},
		// a failure marked before the cap is a fail wherever it sits in the
		// line: guest output with no newline joins the next line (scanVerdict)
		{"capped, ^O at line start", clsFail, "then memory cap: n0.0", capTrace(n0, withLines([]string{jrun, "| \x0f    x_test.go:9: boom\x0e"}, withLines(oomLines[2:], "exit 2")...)...)},
		{"capped, ^O mid-line after a partial line", clsFail, "then memory cap: n0.0", capTrace(n0, withLines([]string{jrun, "| .\x0f    x_test.go:9: boom\x0e"}, withLines(oomLines[2:], "exit 2")...)...)},
		{"capped, ^O at line end", clsFail, "then memory cap: n0.0", capTrace(n0, withLines([]string{jrun, "| ...\x0f"}, withLines(oomLines[2:], "exit 2")...)...)},
		{"capped, escaped ^O (t.Log of one) stays inconclusive", clsInconclusive, "memory cap: n0.0", capTrace(n0, withLines([]string{jrun, "| .    x_test.go:9: note \x1b\x0f"}, withLines(oomLines[2:], "exit 2")...)...)},
		{"capped, escaped ^[ then ^O is a fail", clsFail, "then memory cap: n0.0", capTrace(n0, withLines([]string{jrun, "| .    x_test.go:9: note \x1b\x1b\x0f    x_test.go:10: boom"}, withLines(oomLines[2:], "exit 2")...)...)},
		{"capped after a subtest's --- FAIL", clsFail, "then memory cap: n0.0", capTrace(n0, withLines([]string{"| === RUN   " + test, "|     --- FAIL: " + test + "/sub (0.00s)"}, withLines(oomLines[2:], "exit 2")...)...)},
		{"capped after a joined --- FAIL", clsFail, "", capTrace(n0, withLines([]string{"| === RUN   " + test, "| .--- FAIL: " + test + " (0.10s)"}, withLines(oomLines[2:], "exit 2")...)...)},
		{"capped after a ^V --- FAIL mid-line", clsFail, "", capTrace(n0, withLines([]string{jrun, "| .\x16--- FAIL: " + test + " (0.10s)"}, withLines(oomLines[2:], "exit 2")...)...)},
		{"capped, ^O then a trap", clsFail, "then memory cap: n0.0", capTrace(n0, withLines([]string{jrun, "| .\x0f    x_test.go:9: boom"}, withLines(oomLines[2:], trap, "exit 255")...)...)},
		{"capped, ^O then a host panic is internal", clsInternal, "recovered by wazero", capTrace(n0, withLines([]string{jrun, "| .\x0f    x_test.go:9: boom"}, withLines(oomLines[2:], hostPanic, "exit 255")...)...)},
		{"capped, unsupported after ^O", clsFail, "then memory cap: n0.0", unsup(capTrace(n0, jrun, "| .\x0f    x_test.go:9: boom", "exit 199"))},
		{"uncapped, ^O then exit 2", clsFail, "exit 2 without a verdict", capTrace(nil, withLines([]string{jrun, "| .\x0f    x_test.go:9: boom"}, withLines(oomLines[2:], "exit 2")...)...)},
		// plain go test and -v mark nothing and print a t.Log's ^O raw: with
		// no ^V frame a ^O is the test's text, and any test log line (it may
		// be a t.Error) is a fail (scanVerdict)
		{"capped, plain: a raw ^O (test output) stays inconclusive", clsInconclusive, "memory cap: n0.0", capTrace(n0, withLines([]string{"| === RUN   " + test, "| .note \x0f"}, withLines(oomLines[2:], "exit 2")...)...)},
		{"capped, plain: a ^O at line start stays inconclusive", clsInconclusive, "memory cap: n0.0", capTrace(n0, withLines([]string{"| === RUN   " + test, "| \x0fboom"}, withLines(oomLines[2:], "exit 2")...)...)},
		{"capped, plain: no log line stays inconclusive", clsInconclusive, "memory cap: n0.0", capTrace(n0, withLines(plainOOM[:1], withLines(oomLines[2:], "exit 2")...)...)},
		{"capped, plain: the RE-4 seed (one log line) is a fail", clsFail, "then memory cap: n0.0", capTrace(n0, withLines(plainOOM, "exit 2")...)},
		{"capped, plain: a t.Log of a ^O is a fail", clsFail, "then memory cap: n0.0", capTrace(n0, withLines([]string{"| === RUN   " + test, "|     x_test.go:9: note \x0f"}, withLines(oomLines[2:], "exit 2")...)...)},
		{"capped, plain: a joined log line is a fail", clsFail, "then memory cap: n0.0", capTrace(n0, withLines([]string{"| === RUN   " + test, "| .    x_test.go:9: boom"}, withLines(oomLines[2:], "exit 2")...)...)},
		{"capped, plain: a log line at column 0 is a fail", clsFail, "then memory cap: n0.0", capTrace(n0, withLines(plainOOM[:1], withLines([]string{"| x_test.go:9: boom"}, withLines(oomLines[2:], "exit 2")...)...)...)},
		{"capped, plain: a log line then a trap is a fail", clsFail, "then memory cap: n0.0", capTrace(n0, withLines(plainOOM, trap, "exit 255")...)},
		{"capped, json: a log line stays inconclusive", clsInconclusive, "memory cap: n0.0", capTrace(n0, withLines([]string{jrun, "|     x_test.go:9: note"}, withLines(oomLines[2:], "exit 2")...)...)},
		{"capped, json: a t.Log after TestMain output stays inconclusive", clsInconclusive, "memory cap: n0.0", capTrace(n0, withLines([]string{"| setup done", jrun, "|     x_test.go:9: note"}, withLines(oomLines[2:], "exit 2")...)...)},
		{"capped, TestMain output before the first frame", clsFail, "then memory cap: n0.0", capTrace(n0, withLines([]string{"| setup done", jrun, "| \x0f    x_test.go:9: boom"}, withLines(oomLines[2:], "exit 2")...)...)},
		{"capped, an escaped ^V is no frame", clsInconclusive, "memory cap: n0.0", capTrace(n0, withLines([]string{"| \x1b\x16=== RUN   " + test, "| \x0fboom"}, withLines(oomLines[2:], "exit 2")...)...)},
		{"capped, another test's --- FAIL text", clsInconclusive, "memory cap: n0.0", capTrace(n0, withLines([]string{jrun, "|     x_test.go:9: --- FAIL: " + test + "X (0.10s)"}, withLines(oomLines[2:], "exit 2")...)...)},
		{"capped, then a trap", clsInconclusive, "memory cap: n0.0", capTrace(n0, withLines(oomLines, trap, "exit 255")...)},
		{"capped, host panic is internal", clsInternal, "recovered by wazero", capTrace(n0, withLines(oomLines, hostPanic, "exit 255")...)},
		{"capped, -test.timeout panic is timeout", clsTimeout, "-test.timeout", capTrace(n0, timeoutPanic...)},
		{"capped, virtual limit is timeout", clsTimeout, "MANGOSIM_VIRTUAL_LIMIT", &host.Result{Trace: []byte("0.0 n0.0 | === RUN   " + test + "\n0.0 sim stop\n0.0 n0.0 exit 137\n"), MemCapHit: []string{"n0.0/p4"}}},
		{"capped and unsupported", clsInconclusive, "memory cap: n0.0", unsup(capTrace(n0, "| === RUN   "+test, "exit 199"))},
		{"capped, unsupported after json log output", clsInconclusive, "memory cap: n0.0", unsup(capTrace(n0, jrun, "|     x_test.go:9: bad", "exit 199"))},
		{"capped, plain: unsupported after log output is a fail", clsFail, "then memory cap: n0.0", unsup(capTrace(n0, "| === RUN   "+test, "|     x_test.go:9: bad", "exit 199"))},
		// negatives: without the hit the same runs keep their classes
		{"uncapped, no verdict", clsFail, "exit 2 without a verdict for the test", capTrace(nil, withLines(oomLines, "exit 2")...)},
		{"uncapped, after --- PASS", clsFail, "exit 2 after --- PASS", capTrace(nil, withLines([]string{"| --- PASS: " + test + " (0.10s)"}, withLines(oomLines[2:], "exit 2")...)...)},
		{"uncapped, trap", clsFail, "crashed", capTrace(nil, withLines(oomLines, trap, "exit 255")...)},
		{"uncapped, empty hit", clsFail, "exit 2 without a verdict", capTrace([]string{}, withLines(oomLines, "exit 2")...)},
		{"uncapped pass", clsPass, "", capTrace(nil, "| --- PASS: "+test+" (0.10s)", "| PASS", "exit 0")},
		{"uncapped, ^V --- PASS mid-line", clsPass, "", capTrace(nil, "| .\x16--- PASS: "+test+" (0.10s)", "| \x16PASS", "exit 0")},
		{"uncapped, escaped ^V is the test's text", clsInconclusive, "exit 0 without a verdict", capTrace(nil, "| .\x1b\x16--- PASS: "+test+" (0.10s)", "exit 0")},
		{"unsupported after joined failure output", clsFail, "failure output before", unsup(capTrace(nil, "| === RUN   "+test, "| .    x_test.go:9: bad", "exit 199"))},
		{"unsupported after ^O failure output", clsFail, "failure output before", unsup(capTrace(nil, "| === RUN   "+test, "| \x0f    x_test.go:9: bad\x0e", "exit 199"))},
		{"unsupported, no failure output", clsUnsupported, "fs: path_link", unsup(capTrace(nil, "| === RUN   "+test, "| .=x.go:9: bad", "exit 199"))},
		{"uncapped, two ^V: the last frames the verdict", clsPass, "", capTrace(nil, "| \x16x\x16--- PASS: "+test+" (0.10s)", "exit 0")},
	} {
		o := classify(test, c.r, nil, "60s", "0s")
		if o.Class != c.class || !strings.Contains(o.Reason, c.reason) {
			t.Errorf("%s: %s (%s); want %s with a reason holding %q", c.name, o.Class, o.Reason, c.class, c.reason)
		}
		if c.class == clsInconclusive && o.Skipped {
			t.Errorf("%s: Skipped set on a capped run", c.name)
		}
	}
	// host.Run's own errors stay first: a wall timeout of a capped run is a
	// timeout, its reason the wall limit's.
	if o := classify(test, capTrace(n0, oomLines...), host.ErrStopped, "60s", "0s"); o.Class != clsTimeout {
		t.Errorf("capped, wall timeout: %s (%s); want timeout", o.Class, o.Reason)
	}
}

// TestMemCapFaultFail: a faulted run that printed --- FAIL before the cap is
// a fail, so the faults-off baseline still runs and a passing one makes it a
// fault-fail; a faulted run the cap ended with no verdict is inconclusive and
// is never attributed.
func TestMemCapFaultFail(t *testing.T) {
	const test = "TestX"
	n0 := []string{"n0.0"}
	faulted := capTrace(n0, "| === RUN   TestX", "disk: EIO write /tmp/db", "| --- FAIL: TestX (0.00s)", "| fatal error: out of memory", "exit 2")
	o := classify(test, faulted, nil, "60s", "0s")
	if o.Class != clsFail || !o.Fault || !strings.Contains(o.Reason, "fault: a fault was injected") {
		t.Fatalf("capped after a faulted --- FAIL: %s (%s, fault %v); want a fault fail", o.Class, o.Reason, o.Fault)
	}
	faults := []host.FaultEvent{{Kind: "EIO"}}
	rec := execRecord{Test: test, Class: o.Class, Reason: o.Reason}
	attribute(&rec, test, o.Out, faults, classify(test, capTrace(nil, "| --- PASS: TestX (0.00s)", "| PASS", "exit 0"), nil, "60s", "0s"))
	if rec.Class != clsFaultFail {
		t.Errorf("baseline pass: %s (%s); want fault-fail", rec.Class, rec.Reason)
	}
	// a capped baseline (no verdict) does not attribute the failure, and
	// does not hide it either: the record stays a fail
	rec = execRecord{Test: test, Class: o.Class, Reason: o.Reason}
	attribute(&rec, test, o.Out, faults, classify(test, capTrace(n0, withLines(oomLines, "exit 2")...), nil, "60s", "0s"))
	if rec.Class != clsFail || !strings.Contains(rec.Reason, "baseline was inconclusive (memory cap: n0.0") {
		t.Errorf("capped baseline: %s (%s); want fail, baseline inconclusive", rec.Class, rec.Reason)
	}
	// a fault before the cap with no verdict: inconclusive, never a fail
	if o := classify(test, capTrace(n0, "| === RUN   TestX", "disk: EIO write /tmp/db", "| fatal error: out of memory", "exit 2"), nil, "60s", "0s"); o.Class != clsInconclusive {
		t.Errorf("faulted, capped, no verdict: %s (%s); want inconclusive", o.Class, o.Reason)
	}
}

// TestMemCapRollup: the RE-4 mix, 9 passing seeds and 11 capped ones, rolls
// up inconclusive (exit 3), never flaky or a pass. MANGOSIM_FLAKY_OK does not
// excuse it; MANGOSIM_INCONCLUSIVE_OK does. A real failing seed beside the
// capped ones still makes the test flaky (the cap hides no failure).
func TestMemCapRollup(t *testing.T) {
	const test = "TestDB_Put_VeryLarge"
	capped := classify(test, capTrace([]string{"n0.0"}, withLines(oomLines, "exit 2")...), nil, "60s", "0s")
	passed := classify(test, capTrace(nil, "| --- PASS: "+test+" (0.10s)", "| PASS", "exit 0"), nil, "60s", "0s")
	failed := classify(test, capTrace(nil, "| --- FAIL: "+test+" (0.10s)", "| FAIL", "exit 1"), nil, "60s", "0s")
	recs := func(cls ...outcome) []execRecord {
		var out []execRecord
		for i, o := range cls {
			out = append(out, execRecord{Test: test, Seed: uint64(i + 1), Class: o.Class, Reason: o.Reason})
		}
		return out
	}
	var mix []outcome
	for s := 1; s <= 20; s++ {
		if s <= 4 || s == 10 || s == 11 || s == 12 || s == 14 || s == 16 || s == 17 || s == 19 {
			mix = append(mix, capped)
		} else {
			mix = append(mix, passed)
		}
	}
	for _, c := range []struct {
		name       string
		recs       []execRecord
		roll       string
		exit       [4]int // default, MANGOSIM_FLAKY_OK, MANGOSIM_INCONCLUSIVE_OK, both
		reasonPart string
	}{
		{"9 pass + 11 capped", recs(mix...), rollInconclusive, [4]int{3, 3, 0, 0}, "memory cap: n0.0"},
		{"every seed capped", recs(capped, capped, capped), rollInconclusive, [4]int{3, 3, 0, 0}, "memory cap: n0.0"},
		{"capped beside a real fail and a pass", recs(passed, capped, failed), rollFlaky, [4]int{1, 3, 1, 0}, "1 of 3 seeds fail"},
		{"capped beside a real fail", recs(capped, failed), rollStableFail, [4]int{1, 1, 1, 1}, ""},
	} {
		tr := rollTest(test, c.recs)
		if tr.Rollup != c.roll || !strings.Contains(tr.Reason, c.reasonPart) {
			t.Errorf("%s: rollup %s (%s); want %s holding %q", c.name, tr.Rollup, tr.Reason, c.roll, c.reasonPart)
		}
		rep := &execReport{Tests: []execTest{tr}}
		for i, o := range []*execOpts{{}, {flakyOK: true}, {incOK: true}, {flakyOK: true, incOK: true}} {
			if got := execExit(rep, o); got != c.exit[i] {
				t.Errorf("%s: exit %d under %s; want %d", c.name, got, fmt.Sprintf("flakyOK=%v incOK=%v", o.flakyOK, o.incOK), c.exit[i])
			}
		}
	}
}

const memcapDir = "testdata/exec/memcap"

// TestExecMemCapReal: real guests at exec's default 4 GiB cap, through
// mangosim exec, in both -test.v modes exec runs a guest in. A grow that
// jumps past the limit is inconclusive with the cap reason
// (host/memgrow.go records the refused grow wazero itself refuses); a
// make the runtime rejects without growing and an exit that only prints
// the out-of-memory text stay fail. A t.Error before the cap is a fail
// under -test.v=test2json, whose ^O marks the line, also when a partial
// line joins it (TestDotThenError), and so is a subtest's t.Error before
// the parent hits the cap (its ^O, and its --- FAIL printed at once); a
// t.Log before the cap is inconclusive there, even of a ^O (test2json
// escapes it). Plain mode marks no t.Error, so there any test log line
// before the cap is a fail (docs/exec.md), t.Log included, and only a seed
// that logged nothing (TestJump) is inconclusive. Every refused grow
// is never allocated, so the run is cheap (max RSS in the PR body);
// TestExecMemCapCreep is the heap that creeps up to it.
func TestExecMemCapReal(t *testing.T) {
	wasm := buildTestWasm(t, memcapDir)
	const capped = "memory cap: n0.0"
	for _, mode := range []struct {
		name string
		args []string
		errT string // the class of a t.Error with no --- FAIL before the cap
		subT string // the class of a subtest's t.Error before the parent hits the cap
		logT string // the class of a t.Log before the cap
	}{
		{"test2json", []string{"-test.v=test2json"}, clsFail, clsFail, clsInconclusive},
		{"plain", nil, clsFail, clsFail, clsFail},
	} {
		t.Run(mode.name, func(t *testing.T) {
			_, _, rep := runExec(t, memcapDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:1", "MANGOSIM_J": "1", "MANGOSIM_TIMEOUT": "120s"}, mode.args...)
			checkMemCapReport(t, rep, map[string]struct{ class, reason string }{
				"TestJump":           {clsInconclusive, capped},
				"TestErrorThenCap":   {mode.errT, capped},
				"TestDotThenError":   {mode.errT, capped},
				"TestSubFailThenCap": {mode.subT, capped},
				"TestLogThenCap":     {mode.logT, capped},
				"TestDotThenLog":     {mode.logT, capped},
				"TestMakeslice":      {clsFail, "exit 2"},
				"TestFakeOOM":        {clsFail, "exit 2"},
			})
		})
	}
}

// TestExecMemCapCreep: a real guest whose heap creeps up to exec's default
// 4 GiB cap in 256 MiB slabs is inconclusive with the cap reason. The
// host's linear memory grows by copying, so it costs gigabytes of RSS
// (measured in the PR body): it runs only with MANGOSIM_MEMCAP_BIG=1, alone
// (go test -p=1, never beside another package's tests).
func TestExecMemCapCreep(t *testing.T) {
	if os.Getenv("MANGOSIM_MEMCAP_BIG") != "1" {
		t.Skip("set MANGOSIM_MEMCAP_BIG=1 to run (a 4 GiB guest heap; run alone)")
	}
	const dir = "testdata/exec/memcapbig"
	wasm := buildTestWasm(t, dir)
	_, _, rep := runExec(t, dir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:1", "MANGOSIM_J": "1", "MANGOSIM_TIMEOUT": "120s"}, "-test.v=test2json")
	checkMemCapReport(t, rep, map[string]struct{ class, reason string }{"TestCreep": {clsInconclusive, "memory cap: n0.0"}})
}

// checkMemCapReport checks that rep holds every test of want with one seed
// of its class and a reason holding its text, and that a fail's reason
// names the cap exactly when its reason text does.
func checkMemCapReport(t *testing.T, rep *execReport, want map[string]struct{ class, reason string }) {
	t.Helper()
	seen := 0
	for _, tt := range rep.Tests {
		w, ok := want[tt.Name]
		if !ok {
			continue
		}
		seen++
		if len(tt.Seeds) != 1 || tt.Seeds[0].Class != w.class || !strings.Contains(tt.Seeds[0].Reason, w.reason) {
			t.Errorf("%s: seeds %+v, want one %s seed with reason containing %q", tt.Name, tt.Seeds, w.class, w.reason)
		}
		if len(tt.Seeds) == 1 && w.class == clsFail && strings.Contains(tt.Seeds[0].Reason, "memory cap") != strings.Contains(w.reason, "memory cap") {
			t.Errorf("%s: reason %q names the cap wrongly", tt.Name, tt.Seeds[0].Reason)
		}
	}
	if seen != len(want) {
		t.Fatalf("report has %d of the %d tests: %+v", seen, len(want), rep.Tests)
	}
}
