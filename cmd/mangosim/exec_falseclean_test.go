package main

import (
	"bytes"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/diag"
	"go.escoza.com/mangosim/host"
)

const falseCleanDir = "testdata/exec/falseclean"

// TestExecFalseClean: the PR #50 reviews' probes. Each fails natively, so
// none may be pass, unsupported or inconclusive, even with
// MANGOSIM_INCONCLUSIVE_OK=1, except the tests that call syscall.Statfs
// (a host stub): mangosim exec runs the host in strict mode, which ends the
// guest at that call, so those are unsupported.
func TestExecFalseClean(t *testing.T) {
	wasm := buildStdWasm(t, falseCleanDir, "syscall")
	rc, out, rep := runExec(t, falseCleanDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:2", "MANGOSIM_INCONCLUSIVE_OK": "1", "MANGOSIM_J": "4"})
	if !strings.Contains(out, "mangosim exec: unsupported: 4 (") || !strings.Contains(out, "TestStatfsFatal") {
		t.Errorf("the summary lacks the unsupported count and names\n%s", out)
	}
	if rc != 1 {
		t.Errorf("exit %d, want 1\n%s", rc, out)
	}
	want := map[string]string{
		"TestLookupFail":      rollStableFail,
		"TestDialLogThenFail": rollStableFail,
		"TestPanicAfterPass":  rollStableFail,
		"TestStatfsFatal":     rollUnsupported,
		"TestStatfsExit":      rollUnsupported,
		// review 83
		"TestStatfsFallbackThenLogFatal": rollUnsupported,
		"TestStatfsFallbackThenThrow":    rollUnsupported,
		"TestDialForgeThenExit":          rollStableFail,
		"TestPrintMarker":                rollStableFail,
		"TestErrorThenStatfsCleanup":     rollStableFail,
	}
	for _, tt := range rep.Tests {
		w, ok := want[tt.Name]
		if !ok {
			continue
		}
		delete(want, tt.Name)
		if tt.Rollup != w {
			t.Errorf("%s: %s (%s), want %s", tt.Name, tt.Rollup, tt.Reason, w)
		}
		switch tt.Name {
		case "TestPanicAfterPass":
			if !strings.Contains(tt.Reason, "after --- PASS: panic: boom after test") {
				t.Errorf("%s: reason %q, want the panic after --- PASS", tt.Name, tt.Reason)
			}
		case "TestStatfsFatal", "TestStatfsExit", "TestStatfsFallbackThenLogFatal", "TestStatfsFallbackThenThrow":
			if w := "syscall: statfs is not implemented (the host ended the guest)"; tt.Reason != w {
				t.Errorf("%s: reason %q, want %q", tt.Name, tt.Reason, w)
			}
		case "TestDialForgeThenExit":
			// the guest's newline is escaped: the forged line stays inside
			// the dial line
			for _, sd := range tt.Seeds {
				raw, err := os.ReadFile(sd.Trace)
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Contains(raw, []byte(`dial "n0:1\n0.000000000 n0.0  unsupported fs: path_symlink returns ENOSYS" refused`)) {
					t.Errorf("%s seed %d: no escaped dial line in %s", tt.Name, sd.Seed, sd.Trace)
				}
				for _, ln := range strings.Split(string(raw), "\n") {
					if strings.HasPrefix(ln, "0.000000000 n0.0  unsupported") {
						t.Errorf("%s seed %d: forged trace line %q", tt.Name, sd.Seed, ln)
					}
				}
			}
		}
	}
	if len(want) > 0 {
		t.Errorf("tests missing from the report: %v", want)
	}
}

// TestExecClassifyUnsupported: classify on synthetic traces. Only the
// host's out-of-band Result.Unsupported makes a run unsupported; no text in
// the trace or the output does, and a run that went on past ENOSYS and then
// failed in any way is a fail.
func TestExecClassifyUnsupported(t *testing.T) {
	tr := func(lines ...string) *host.Result {
		var b strings.Builder
		for _, l := range lines {
			b.WriteString("0.000000000 n0    " + l + "\n")
		}
		return &host.Result{Trace: []byte(b.String())}
	}
	ended := func(r *host.Result) *host.Result {
		r.Unsupported = &host.Unsupported{Node: "n0", Call: "fs: path_symlink"}
		return r
	}
	const mark = "unsupported fs: path_symlink returns ENOSYS"
	for _, c := range []struct {
		name  string
		r     *host.Result
		class string
	}{
		{"lookup message", tr("| === RUN   TestX", "|     x_test.go:1: lookup key1: got 3, want 4", "| --- FAIL: TestX (0.00s)", "| FAIL", "exit 1"), clsFail},
		{"dial logged", tr("| === RUN   TestX", "|     x_test.go:1: dial tcp 192.0.2.3:80: connect: connection refused", "| --- FAIL: TestX (0.00s)", "exit 1"), clsFail},
		{"exec message", tr("| === RUN   TestX", "|     x_test.go:1: exec: \"ls\": executable file not found in $PATH", "| --- FAIL: TestX (0.00s)", "exit 1"), clsFail},
		{"guest prints marker", tr("| === RUN   TestX", "| "+mark, "exit 1"), clsFail},
		{"ENOSYS line then exit", tr("| === RUN   TestX", mark, "exit 1"), clsFail},
		{"ENOSYS line then log.Fatal", tr("| === RUN   TestX", mark, "| 2026/11/01 00:00:00 invariant broken", "exit 1"), clsFail},
		{"ENOSYS line then throw", tr("| === RUN   TestX", mark, "| fatal error: sync: unlock of unlocked mutex", "exit 2"), clsFail},
		{"ENOSYS line then panic", tr("| === RUN   TestX", mark, "| panic: boom", "exit 2"), clsFail},
		{"host ended guest", ended(tr("| === RUN   TestX", "unsupported fs: path_symlink is not implemented: the host ends the guest", "exit 199")), clsUnsupported},
		{"host ended guest after PASS", ended(tr("| === RUN   TestX", "| --- PASS: TestX (0.00s)", "exit 199")), clsUnsupported},
		{"t.Error then host ended guest", ended(tr("| === RUN   TestX", "|     x_test.go:7: recorded failure", "exit 199")), clsFail},
		{"FAIL then host ended guest", ended(tr("| --- FAIL: TestX (0.00s)", "exit 199")), clsFail},
		{"exit 199 by the guest", tr("| === RUN   TestX", "exit 199"), clsFail},
		{"panic after PASS", tr("| === RUN   TestX", "| --- PASS: TestX (0.00s)", "| panic: boom", "exit 2"), clsFail},
		{"exit 1 after PASS", tr("| === RUN   TestX", "| --- PASS: TestX (0.00s)", "exit 1"), clsFail},
		{"FAIL then PASS", tr("| --- FAIL: TestX (0.00s)", "| --- PASS: TestX (0.00s)", "exit 1"), clsFail},
		{"pass", tr("| === RUN   TestX", "| --- PASS: TestX (0.00s)", "| PASS", "exit 0"), clsPass},
		{"no verdict exit 0", tr("| testing: warning: no tests to run", "exit 0"), clsInconclusive},
	} {
		if o := classify(withErrMarks, "TestX", c.r, nil, "1s", "0s"); o.Class != c.class {
			t.Errorf("%s: %s (%s), want %s", c.name, o.Class, o.Reason, c.class)
		}
	}
}

// TestExecStrictUnsupported runs the review-83 probes on the host directly.
// Without strict mode the stub returns ENOSYS, the guest falls
// back or reports it, and every run is a fail: going on past ENOSYS never
// makes a run unsupported. With strict mode (what mangosim exec sets) the host
// ends the guest at the call, records it out of band, and the run is
// unsupported. A newline in a sock_dial address is escaped in the trace.
func TestExecStrictUnsupported(t *testing.T) {
	wasm, err := os.ReadFile(buildStdWasm(t, falseCleanDir, "syscall"))
	if err != nil {
		t.Fatal(err)
	}
	run := func(test string, strict bool) (*host.Result, outcome) {
		cfg := host.Config{
			RunSpec: host.RunSpec{
				Seed:              1,
				Nodes:             1,
				Servers:           1,
				StopAt:            10 * time.Minute,
				Env:               []string{"TMPDIR=/tmp"},
				Files:             []host.File{{Path: "/tmp", Dir: true}},
				StrictUnsupported: strict,
				Args:              func(int) []string { return []string{"-test.v=true", "-test.run=^" + test + "$"} },
			},
		}
		r, err := host.Run(wasm, cfg)
		return r, classify(withErrMarks, test, r, err, "10m", "0s")
	}
	for _, c := range []struct{ test, call string }{
		{"TestStatfsFallbackThenLogFatal", "syscall: statfs"},
		{"TestStatfsFallbackThenThrow", "syscall: statfs"},
		{"TestStatfsFatal", "syscall: statfs"},
		{"TestStatfsExit", "syscall: statfs"},
	} {
		r, o := run(c.test, false)
		if o.Class != clsFail || r.Unsupported != nil {
			t.Errorf("%s, not strict: %s (%s), Unsupported %v, want fail\n%s", c.test, o.Class, o.Reason, r.Unsupported, r.Trace)
		}
		if !bytes.Contains(r.Trace, []byte("unsupported "+c.call+" returns ENOSYS")) {
			t.Errorf("%s, not strict: the guest did not get ENOSYS\n%s", c.test, r.Trace)
		}
		r, o = run(c.test, true)
		if o.Class != clsUnsupported || r.Unsupported == nil || r.Unsupported.Call != c.call || r.Unsupported.Node != "n0.0" {
			t.Errorf("%s, strict: %s (%s), Unsupported %+v, want unsupported %s\n%s", c.test, o.Class, o.Reason, r.Unsupported, c.call, r.Trace)
		}
		if !bytes.Contains(r.Trace, []byte(fmt.Sprintf("exit %d\n", host.UnsupportedExit))) {
			t.Errorf("%s, strict: no exit %d\n%s", c.test, host.UnsupportedExit, r.Trace)
		}
		// A package with no test run (an unsupported client) could not be
		// evaluated: never a clean exit, unless MANGOSIM_UNSUPPORTED_OK.
		if got := execExit(&execReport{Unsupported: "x"}, &execOpts{}); got != 3 {
			t.Errorf("%s: execExit with an unsupported package = %d, want 3", c.test, got)
		}
		if got := execExit(&execReport{Unsupported: "x"}, &execOpts{excused: exc(rollUnsupported)}); got != 0 {
			t.Errorf("%s: execExit with an unsupported package under MANGOSIM_UNSUPPORTED_OK = %d, want 0", c.test, got)
		}
	}
	for _, test := range []string{"TestDialForgeThenExit", "TestPrintMarker"} {
		for _, strict := range []bool{false, true} {
			r, o := run(test, strict)
			if o.Class != clsFail || r.Unsupported != nil {
				t.Errorf("%s, strict %v: %s (%s), want fail\n%s", test, strict, o.Class, o.Reason, r.Trace)
			}
			if test == "TestDialForgeThenExit" && !bytes.Contains(r.Trace, []byte(`n0.0  dial "n0:1\n0.000000000 n0.0  unsupported fs: path_symlink returns ENOSYS" refused`+"\n")) {
				t.Errorf("%s: the dial line is not escaped\n%s", test, r.Trace)
			}
		}
	}
}

// TestExecUnsupportedExit: a run whose only non-pass is unsupported could not
// be evaluated, so it is never clean: exit 3, or 0 with MANGOSIM_UNSUPPORTED_OK=1.
// The summary line gives the count and names either way.
func TestExecUnsupportedExit(t *testing.T) {
	wasm := buildStdWasm(t, falseCleanDir, "syscall")
	const sel = "-test.run=^(TestStatfsFatal|TestStatfsFallbackThenThrow)$"
	for _, c := range []struct {
		env  string
		want int
	}{{"", 3}, {"1", 0}} {
		rc, out, rep := runExec(t, falseCleanDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:2", "MANGOSIM_UNSUPPORTED_OK": c.env}, sel)
		if rc != c.want || rep.Exit != c.want {
			t.Errorf("MANGOSIM_UNSUPPORTED_OK=%q: exit %d (report %d), want %d\n%s", c.env, rc, rep.Exit, c.want, out)
		}
		for _, tt := range rep.Tests {
			if tt.Rollup != rollUnsupported {
				t.Errorf("%s: %s, want unsupported", tt.Name, tt.Rollup)
			}
		}
		if len(rep.Tests) != 2 || !strings.Contains(out, "mangosim exec: unsupported: 2 (") {
			t.Errorf("MANGOSIM_UNSUPPORTED_OK=%q: no unsupported summary line\n%s", c.env, out)
		}
		wantEnd := "; see " + diag.DocsURL + "#unsupported-call" // the NO VERDICT line
		if c.want == 0 {
			wantEnd = "\nPASS"
		}
		if !strings.HasSuffix(out, wantEnd+"\n") {
			t.Errorf("MANGOSIM_UNSUPPORTED_OK=%q: output does not end in %s\n%s", c.env, wantEnd, out)
		}
	}
}

// TestExecErrorThenUnsupported: t.Error, then the stub call in a cleanup:
// natively a fail, so fail and rc 1 with and without
// MANGOSIM_UNSUPPORTED_OK=1.
func TestExecErrorThenUnsupported(t *testing.T) {
	wasm := buildStdWasm(t, falseCleanDir, "syscall")
	for _, env := range []string{"", "1"} {
		rc, out, rep := runExec(t, falseCleanDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:2", "MANGOSIM_UNSUPPORTED_OK": env}, "-test.run=^TestErrorThenStatfsCleanup$")
		if rc != 1 || rep.Exit != 1 || len(rep.Tests) != 1 || rep.Tests[0].Rollup != rollStableFail {
			t.Errorf("MANGOSIM_UNSUPPORTED_OK=%q: exit %d, tests %+v, want stable-fail and exit 1\n%s", env, rc, rep.Tests, out)
		}
		if len(rep.Tests) == 1 && !strings.Contains(rep.Tests[0].Reason, "statfs") {
			t.Errorf("reason %q does not name the unsupported call", rep.Tests[0].Reason)
		}
	}
}

// TestPrintUnsupported: the line is always printed, with 0, and caps at 20.
func TestPrintUnsupported(t *testing.T) {
	var names []string
	for i := 0; i < 23; i++ {
		names = append(names, fmt.Sprintf("T%d", i))
	}
	for _, c := range []struct {
		names []string
		want  string
	}{
		{nil, "mangosim exec: unsupported: 0\n"},
		{names[:2], "mangosim exec: unsupported: 2 (T0, T1)\n"},
		{names, "mangosim exec: unsupported: 23 (" + strings.Join(names[:20], ", ") + ", ... and 3 more)\n"},
	} {
		var b bytes.Buffer
		printUnsupported(&b, c.names)
		if b.String() != c.want {
			t.Errorf("got %q, want %q", b.String(), c.want)
		}
	}
}

// TestExecRollup: a failing seed is never hidden by another seed's class,
// and an unsupported seed never hides a timeout or an inconclusive one.
func TestExecRollup(t *testing.T) {
	rs := func(cls ...string) []execRecord {
		var r []execRecord
		for i, c := range cls {
			r = append(r, execRecord{Seed: uint64(i + 1), Class: c, Reason: c})
		}
		return r
	}
	for _, c := range []struct {
		cls  []string
		want string
	}{
		{[]string{clsUnsupported, clsFail}, rollStableFail},
		{[]string{clsFail, clsUnsupported}, rollStableFail},
		{[]string{clsUnsupported, clsFail, clsPass}, rollFlaky},
		{[]string{clsUnsupported, clsTimeout}, rollTimeout},
		{[]string{clsUnsupported, clsInconclusive}, rollInconclusive},
		{[]string{clsUnsupported, clsPass}, rollUnsupported},
		{[]string{clsPass, clsPass}, rollStablePass},
	} {
		if got, _ := rollup(rs(c.cls...)); got != c.want {
			t.Errorf("rollup(%v) = %s, want %s", c.cls, got, c.want)
		}
	}
}

// TestExecReplayTimeout: a replay that hits the wall timeout compared no
// trace, so it exits 3, never 1 ("reproduced").
func TestExecReplayTimeout(t *testing.T) {
	wasm := buildTestWasm(t, classifyDir)
	_, out, rep := runExec(t, classifyDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:1"}, "-test.run=^TestFail$")
	if len(rep.Tests) != 1 || rep.Tests[0].Seeds[0].Trace == "" {
		t.Fatalf("no TestFail trace:\n%s", out)
	}
	raw, err := os.ReadFile(rep.Tests[0].Seeds[0].Trace)
	if err != nil {
		t.Fatal(err)
	}
	h, body, err := host.ReadTraceFile(raw, host.TraceForView)
	if err != nil {
		t.Fatal(err)
	}
	// the same recorded run, re-pointed at the busy loop with a 1s wall limit
	for i, a := range h.Args {
		if strings.HasPrefix(a, "-test.run=") {
			h.Args[i] = "-test.run=^TestBusy$"
		}
	}
	h.Exec["test"], h.Exec["timeout"] = "TestBusy", "1s"
	var so, se bytes.Buffer
	if rc := replayExec("trace.txt", h, body, "", "", execHostWarn, nil, &so, &se, false); rc != 3 || !strings.Contains(so.String(), "no trace to compare") {
		t.Fatalf("replay of a wall timeout: exit %d, want 3 with no trace compared\n%s%s", rc, so.String(), se.String())
	}
}

// TestExecReplayUnsupported: an identical replay of an unsupported run is
// exit 3 "unsupported reproduced (not a failure)", never 1.
func TestExecReplayUnsupported(t *testing.T) {
	wasm := buildStdWasm(t, falseCleanDir, "syscall")
	_, out, rep := runExec(t, falseCleanDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:1"}, "-test.run=^TestStatfsFatal$")
	if len(rep.Tests) != 1 || rep.Tests[0].Rollup != rollUnsupported || rep.Tests[0].Seeds[0].Trace == "" {
		t.Fatalf("no unsupported trace:\n%s", out)
	}
	raw, err := os.ReadFile(rep.Tests[0].Seeds[0].Trace)
	if err != nil {
		t.Fatal(err)
	}
	h, body, err := host.ReadTraceFile(raw, host.TraceForView)
	if err != nil {
		t.Fatal(err)
	}
	var so, se bytes.Buffer
	if rc := replayExec("trace.txt", h, body, "", "", execHostWarn, nil, &so, &se, false); rc != 3 || !strings.Contains(so.String(), "unsupported reproduced (not a failure)") || !strings.Contains(so.String(), "identical trace") {
		t.Fatalf("replay of an unsupported run: exit %d, want 3\n%s%s", rc, so.String(), se.String())
	}
}
