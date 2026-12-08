package main

// Repros of the 2026-11-03 cmd/mangosim bug hunt (BH2, BH5, BH6), each failing
// before its fix.

import (
	"strings"
	"testing"

	"go.escoza.com/mangosim/host"
)

const crashTrapDir = "testdata/exec/crashtrap"

// TestExecTrapIsFail (BH5): a guest that crashes on a wasm trap (natively a
// SIGSEGV, a failing test) is a fail, so MANGOSIM_INCONCLUSIVE_OK=1 (meant for
// t.Skip) does not make the package exit 0 and print PASS.
func TestExecTrapIsFail(t *testing.T) {
	wasm := buildTestWasm(t, crashTrapDir)
	for _, env := range []string{"", "1"} {
		rc, out, rep := runExec(t, crashTrapDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:1", "MANGOSIM_INCONCLUSIVE_OK": env}, "-test.run=^TestWildPointer$")
		if rc != 1 || len(rep.Tests) != 1 || rep.Tests[0].Rollup != rollStableFail || rep.Tests[0].Seeds[0].Class != clsFail {
			t.Errorf("MANGOSIM_INCONCLUSIVE_OK=%q: exit %d, tests %+v; want a stable-fail, exit 1\n%s", env, rc, rep.Tests, out)
		} else if r := rep.Tests[0].Reason; !strings.Contains(r, "crashed") || !strings.Contains(r, "out of bounds memory access") {
			t.Errorf("reason %q does not say the binary crashed on the trap", r)
		}
	}
}

// TestExecTimeoutTextIsNotTimeout (BH2): a passing test whose output holds
// the text of the testing package's timeout panic (logged, or printed
// unindented with a verdict after it) passes.
func TestExecTimeoutTextIsNotTimeout(t *testing.T) {
	wasm := buildTestWasm(t, crashTrapDir)
	for _, test := range []string{"TestLogsTimeoutText", "TestPrintsTimeoutText"} {
		rc, out, rep := runExec(t, crashTrapDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:1"}, "-test.run=^"+test+"$")
		if rc != 0 || len(rep.Tests) != 1 || rep.Tests[0].Rollup != rollStablePass {
			t.Errorf("%s: exit %d, tests %+v; want stable-pass, exit 0\n%s", test, rc, rep.Tests, out)
		}
	}
}

// TestClassifyHostErrorAndTimeoutShape: unit cases for BH5 and BH2 on
// synthetic traces of the test node n0.0, with negatives showing a true
// timeout and a true unsupported call are still caught.
func TestClassifyHostErrorAndTimeoutShape(t *testing.T) {
	tr := func(lines ...string) *host.Result {
		var b strings.Builder
		for _, l := range lines {
			b.WriteString("0.000000000 n0.0      " + l + "\n")
		}
		return &host.Result{Trace: []byte(b.String())}
	}
	const trap = "error wasm error: out of bounds memory access"
	timeoutPanic := []string{"| === RUN   TestX", "| panic: test timed out after 1s", "| \trunning tests:", "| \t\tTestX (1s)", "|", "| goroutine 1 [running]:"}
	for _, c := range []struct {
		name  string
		r     *host.Result
		class string
	}{
		// BH5: a host error on the test node is a crash, a fail.
		{"trap", tr("| === RUN   TestX", trap, "exit 255"), clsFail},
		{"trap after PASS", tr("| === RUN   TestX", "| --- PASS: TestX (0.00s)", trap, "exit 255"), clsFail},
		{"trap after FAIL", tr("| --- FAIL: TestX (0.00s)", trap, "exit 255"), clsFail},
		// a child guest's error line is not the test binary's
		{"child trap", &host.Result{Trace: []byte("0.0 n0.0/p4 " + trap + "\n0.0 n0.0/p4 exit 255\n0.0 n0.0 | --- PASS: TestX (0.00s)\n0.0 n0.0 exit 0\n")}, clsPass},
		// a child guest's unsupported call does not excuse the test
		// binary's own crash
		{"trap after a child's unsupported call", func() *host.Result {
			r := tr("| === RUN   TestX", trap, "exit 255")
			r.Unsupported = &host.Unsupported{Node: "n0.0/p4", Call: "fs: path_link"}
			return r
		}(), clsFail},
		// genuine unsupported stays unsupported
		{"unsupported", func() *host.Result {
			r := tr("| === RUN   TestX", "exit 199")
			r.Unsupported = &host.Unsupported{Node: "n0.0", Call: "fs: path_link"}
			return r
		}(), clsUnsupported},
		// BH2: only the real timeout shape is a timeout.
		{"real timeout", tr(append(timeoutPanic, "exit 2")...), clsTimeout},
		{"real timeout under test2json", tr("| === RUN   TestX", "| panic: test timed out after 1s", "| \trunning tests:", "exit 2"), clsTimeout},
		{"logged timeout text", tr("| === RUN   TestX", "|     x_test.go:3: child said: panic: test timed out after 1s", "| --- PASS: TestX (0.00s)", "| PASS", "exit 0"), clsPass},
		{"printed timeout text then verdict", tr("| === RUN   TestX", "| panic: test timed out after 1s", "| --- PASS: TestX (0.00s)", "| PASS", "exit 0"), clsPass},
		{"printed timeout text then test2json verdict", tr("| === RUN   TestX", "| panic: test timed out after 1s", "| "+execVerdictMarker+"--- FAIL: TestX (0.00s)", "exit 1"), clsFail},
		{"indented timeout text", tr("| === RUN   TestX", "|   panic: test timed out after 1s", "exit 2"), clsFail},
		{"child timeout", &host.Result{Trace: []byte("0.0 n0.0/p4 | panic: test timed out after 1s\n0.0 n0.0 | --- PASS: TestX (0.00s)\n0.0 n0.0 exit 0\n")}, clsPass},
	} {
		if o := classify(withErrMarks, "TestX", c.r, nil, "1s", "0s"); o.Class != c.class {
			t.Errorf("%s: %s (%s), want %s", c.name, o.Class, o.Reason, c.class)
		}
	}
}

// TestExecFlakyOKKeepsFaultFail (BH6): MANGOSIM_FLAKY_OK=1 never excuses a
// test with a fault-fail seed: another seed failing with faults off too
// must not lower the exit code below the fault-fail-only one.
func TestExecFlakyOKKeepsFaultFail(t *testing.T) {
	o := &execOpts{excused: exc(rollFlaky)}
	for _, cls := range [][]string{
		{clsFail, clsFaultFail},
		{clsFaultFail, clsFail},
		{clsPass, clsFail, clsFaultFail},
		{clsFaultFail, clsFail, clsUnsupported},
	} {
		var recs []execRecord
		for i, c := range cls {
			recs = append(recs, execRecord{Seed: uint64(i + 1), Class: c, Reason: c})
		}
		roll, reason := rollup(recs)
		if got := exitOf(map[string]int{roll: 1}, o); got != 1 {
			t.Errorf("%v: rollup %s (%s), exit %d under MANGOSIM_FLAKY_OK=1; want 1", cls, roll, reason, got)
		}
	}
	// negative: a plain flaky test (no fault-fail seed) is still excused
	if roll, _ := rollup([]execRecord{{Class: clsPass}, {Class: clsFail}}); roll != rollFlaky || exitOf(map[string]int{roll: 1}, o) != 0 {
		t.Errorf("pass+fail: rollup %s; want flaky, excused by MANGOSIM_FLAKY_OK=1", roll)
	}
}

// TestClassifyHostErrorKinds (BH5 follow-up): only a wasm trap of the guest
// is a crash (fail). A panic in a host import and an InstantiateModule
// failure are mangosim's own fault, not the test's: internal (exit 2).
func TestClassifyHostErrorKinds(t *testing.T) {
	tr := func(errLine string) *host.Result {
		return &host.Result{Trace: []byte("0.0 n0.0 | === RUN   TestX\n0.0 n0.0 " + errLine + "\n0.0 n0.0 exit 255\n")}
	}
	for _, c := range []struct {
		name, line string
		class      string
	}{
		{"trap", "error wasm error: unreachable", clsFail},
		{"quoted multi-line trap", `error "wasm error: integer divide by zero\nwasm stack trace:\n\tmain.f(i32)"`, clsFail},
		{"host import panic", `error "mangosim.fd_read: [0x10, +4) is outside guest memory (recovered by wazero)\nwasm stack trace:\n\tmain.f()"`, clsInternal},
		{"unquoted host import panic", "error mangosim.crc32_update: polynomial 0x1 is not IEEE or Castagnoli (recovered by wazero)", clsInternal},
		{"instantiate failure", `error module[mangosim] import "env.foo": unresolved`, clsInternal},
	} {
		o := classify(withErrMarks, "TestX", tr(c.line), nil, "1s", "0s")
		if o.Class != c.class {
			t.Errorf("%s: %s (%s), want %s", c.name, o.Class, o.Reason, c.class)
		}
		if c.class == clsInternal && !strings.HasPrefix(o.Reason, "host: ") {
			t.Errorf("%s: reason %q", c.name, o.Reason)
		}
	}
}

// TestVerdictLine: every verdict shape ends a timeout panic's window,
// including the binary's closing bare PASS or FAIL (a run without -v prints
// no "--- X:" line).
func TestVerdictLine(t *testing.T) {
	for l, want := range map[string]bool{
		"PASS": true, "FAIL": true, "--- PASS: TestX (0s)": true, "    --- FAIL: TestX/sub (0s)": true,
		execVerdictMarker + "--- SKIP: TestX (0s)": true, execVerdictMarker + "PASS": true,
		"PASSED": false, "FAIL x": false, "panic: test timed out after 1s": false, "--- RUN: TestX": false, "": false,
	} {
		if got := verdictLine(l); got != want {
			t.Errorf("verdictLine(%q) = %v, want %v", l, got, want)
		}
	}
	// A bare closing verdict after a timeout panic means the binary reached
	// a verdict: not a timeout. With none it is.
	for _, v := range []string{"PASS", "FAIL"} {
		if goTimeoutPanic([]string{"panic: test timed out after 1s", v}) {
			t.Errorf("panic then bare %s counted as a timeout", v)
		}
	}
	if !goTimeoutPanic([]string{"panic: test timed out after 1s", "goroutine 1 [running]:"}) {
		t.Error("a real timeout was missed")
	}
}

// TestFaultSurfacedTagNeedsOnlySurfacedFailures (BH6 follow-up): the
// fault-surfaced tag says every failing seed is the test reporting an
// injected error. A fail seed (it fails with faults off) must clear it.
func TestFaultSurfacedTagNeedsOnlySurfacedFailures(t *testing.T) {
	eio := []host.FaultEvent{{Kind: host.FDiskEIO}}
	surfacedOut := []string{"=== RUN   TestA", "    a_test.go:9: fsync: I/O error", "--- FAIL: TestA (0.00s)"}
	plainOut := []string{"=== RUN   TestA", "    a_test.go:12: contents differ", "--- FAIL: TestA (0.00s)"}
	failing := func(seed uint64, out []string, base string) execRecord {
		rec := execRecord{Seed: seed, Class: clsFail}
		attribute(&rec, "TestA", out, errBlocks{rule: rulePlain}, eio, outcome{Class: base})
		return rec
	}
	s1 := failing(1, surfacedOut, clsPass) // fails only under faults, names the injected EIO
	s2 := failing(2, plainOut, clsFail)    // fails with faults off too
	s3 := failing(3, plainOut, clsPass)    // fault-fail, but not surfaced
	if s1.Class != clsFaultFail || s1.Tag != tagFaultSurfaced || s2.Class != clsFail || s3.Class != clsFaultFail || s3.Tag != "" {
		t.Fatalf("attribute: %+v %+v %+v", s1, s2, s3)
	}
	for _, c := range []struct {
		name string
		recs []execRecord
		tag  string
	}{
		{"surfaced only", []execRecord{s1, {Seed: 4, Class: clsPass}}, tagFaultSurfaced},
		{"surfaced and a faults-off fail", []execRecord{s1, s2}, ""},
		{"faults-off fail first", []execRecord{s2, s1}, ""},
		{"surfaced and an unsurfaced fault-fail", []execRecord{s1, s3}, ""},
	} {
		if roll, _ := rollup(c.recs); roll != rollFaultFail {
			t.Errorf("%s: rollup %s, want %s", c.name, roll, rollFaultFail)
		}
		if tag := faultSurfacedTag(c.recs); tag != c.tag {
			t.Errorf("%s: tag %q, want %q", c.name, tag, c.tag)
		}
	}
}
