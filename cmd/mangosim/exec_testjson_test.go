package main

import (
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"go.escoza.com/mangosim/host"
)

// TestExecArgs: execArgs runs a guest with error marks under
// -test.v=test2json whatever the user asked (only that mode marks a
// t.Error line), a guest without them under -test.v=true unless go test
// -json asked for test2json, and json is true only for that request.
func TestExecArgs(t *testing.T) {
	for _, c := range []struct {
		args    []string
		verbose bool
		json    bool
	}{
		{nil, false, false},
		{[]string{"-test.v"}, true, false},
		{[]string{"-test.v=true"}, true, false},
		{[]string{"-test.v=false"}, false, false},
		{[]string{"-test.v=test2json"}, true, true},
	} {
		for _, marks := range []errMarks{withErrMarks, noErrMarks} {
			in := append([]string{"-test.count=1"}, c.args...)
			in = append(in, "-test.run=^TestX$")
			base, run, verbose, list, json := execArgs(in, marks)
			wantV := "-test.v=true"
			if bool(marks) || c.json {
				wantV = "-test.v=test2json"
			}
			if want := []string{"-test.count=1", wantV}; !slices.Equal(base, want) {
				t.Errorf("execArgs(%q, marks=%v) base = %q, want %q", in, marks, base, want)
			}
			if run != "^TestX$" || list != "" || verbose != c.verbose || json != c.json {
				t.Errorf("execArgs(%q, marks=%v) = run %q list %q verbose %v json %v; want run ^TestX$, verbose %v, json %v", in, marks, run, list, verbose, json, c.verbose, c.json)
			}
		}
	}
}

// markerBytes are the bytes test2json framing writes: ^V frames, ^O and ^N
// error marks, ESC escapes. None may reach a plain go test terminal (RR4).
var markerBytes = regexp.MustCompile("[\x16\x0f\x0e\x1b]")

// TestExecPrintSink: a guest with error marks runs under -test.v=test2json
// (the trace header records it) whether or not go test -json asked; without
// -json the printed output is the plain layout (the subtest verdicts
// indented under the parent's, after it, and no marker byte), and with -json
// it is the framed stream as written (each subtest's verdict framed, at
// column 0, where go test -json's test2json reads it).
func TestExecPrintSink(t *testing.T) {
	wasm := buildTestWasm(t, subtestsDir)
	b, err := os.ReadFile(wasm)
	if err != nil {
		t.Fatal(err)
	}
	if !guestErrMarks(b) {
		t.Fatalf("the host Go's guest has no error marks (testing.escapeMarkers): this test needs Go 1.27 or newer")
	}
	env := func() map[string]string { return map[string]string{"MANGOSIM_SEEDS": "1:1", "MANGOSIM_J": "1"} }
	rc, plain, rep := runExec(t, subtestsDir, wasm, env(), "-test.v=true", "-test.run=^TestParent$")
	if rc != 1 {
		t.Fatalf("plain: exit %d, want 1\n%s", rc, plain)
	}
	if markerBytes.MatchString(plain) {
		t.Errorf("plain: a test2json marker byte reached the output:\n%q", plain)
	}
	parent, sub := strings.Index(plain, "\n--- FAIL: TestParent ("), strings.Index(plain, "\n    --- FAIL: TestParent/Bad (")
	if parent < 0 || sub < parent {
		t.Errorf("plain: want --- FAIL: TestParent, then the indented --- FAIL: TestParent/Bad, as go test -v prints them:\n%s", plain)
	}
	tt := testByName(rep, "TestParent")
	if tt == nil || len(tt.Seeds) != 1 || tt.Seeds[0].Trace == "" {
		t.Fatalf("TestParent: %+v, want one seed with a recorded trace", tt)
	}
	tb, err := os.ReadFile(tt.Seeds[0].Trace)
	if err != nil {
		t.Fatal(err)
	}
	h, _, err := host.ReadTraceFile(tb, host.TraceForView)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(h.Args, "-test.v=test2json") {
		t.Errorf("plain: trace header args %q, want -test.v=test2json (a guest with error marks)", h.Args)
	}
	rc, framed, _ := runExec(t, subtestsDir, wasm, env(), "-test.v=test2json", "-test.run=^TestParent$")
	if rc != 1 {
		t.Fatalf("-json: exit %d, want 1\n%s", rc, framed)
	}
	if !strings.Contains(framed, "\n\x16--- FAIL: TestParent/Bad (") {
		t.Errorf("-json: want the subtest's verdict framed with ^V at column 0, as written:\n%q", framed)
	}
}

// nonlbannerDir is the fixture of TestExecNoNewlineBanner.
const nonlbannerDir = "testdata/exec/nonlbanner"

// TestExecNoNewlineBanner (review 3758): a guest whose TestMain prints a
// banner with no newline puts its first frame mid-line, and a test that
// then ends with no verdict line (os.Exit after t.Error; a hang that
// -test.timeout ends) leaves no column-0 frame and no --- line. No marker
// byte reaches the plain print (the records' out), the guest's plain lines
// or failKey, and the banner and the test's lines are there.
func TestExecNoNewlineBanner(t *testing.T) {
	wasm := buildTestWasm(t, nonlbannerDir)
	b, err := os.ReadFile(wasm)
	if err != nil {
		t.Fatal(err)
	}
	if !guestErrMarks(b) {
		t.Fatalf("the host Go's guest has no error marks (testing.escapeMarkers): this test needs Go 1.27 or newer")
	}
	t.Cleanup(func() { execRunHook = nil })
	for _, c := range []struct{ test, class, line string }{
		{"TestExit", clsFail, "nonlbanner_test.go:24: boom"},
		{"TestHang", clsTimeout, "nonlbanner_test.go:30: waiting"},
	} {
		var mu sync.Mutex
		var runs []*host.Result
		execRunHook = func(r *host.Result) {
			mu.Lock()
			defer mu.Unlock()
			runs = append(runs, r)
		}
		env := map[string]string{"MANGOSIM_SEEDS": "1:1", "MANGOSIM_J": "1"}
		rc, plain, _ := runExec(t, nonlbannerDir, wasm, env, "-test.v=true", "-test.run=^"+c.test+"$")
		execRunHook = nil
		if rc != 1 {
			t.Errorf("%s: exit %d, want 1\n%s", c.test, rc, plain)
		}
		noMarker(t, c.test+" plain print", plain)
		if want := "starting === RUN   " + c.test + "\n"; !strings.Contains(plain, want) || !strings.Contains(plain, c.line) {
			t.Errorf("%s: want %q and %q in the plain print:\n%s", c.test, want, c.line, plain)
		}
		if len(runs) == 0 {
			t.Fatalf("%s: no run hooked", c.test)
		}
		for i, r := range runs {
			what := c.test + " run " + strconv.Itoa(i)
			if r == nil {
				t.Fatalf("%s: no result", what)
			}
			oc := classify(withErrMarks, c.test, r, nil, "10m0s", "0s")
			if oc.Class != c.class {
				t.Errorf("%s: class %s, want %s", what, oc.Class, c.class)
			}
			if !markerBytes.MatchString(strings.Join(oc.Out.asWritten(), "\n")) {
				t.Errorf("%s: the stream as written holds no marker byte: the test is vacuous", what)
			}
			noMarker(t, what+" plain lines (execRecord.out)", strings.Join(oc.Out.plain(), "\n"))
			noMarker(t, what+" failKey", failKey(c.test, oc))
		}
	}
}

// TestExecFaultSurfacedJSON: the fault-surfaced tag reads the plain lines
// (attribute takes guestOut.plain()), so go test -json tags the same
// fault-fail seeds as plain go test. Before, under -json it read the framed
// lines, where testing's ^O hides the t.Error line it looks for: E1 found
// the tag on 62 of 89 fault-fail seeds plain and on none under -json.
func TestExecFaultSurfacedJSON(t *testing.T) {
	wasm := buildTestWasm(t, faultsDir)
	tags := func(args ...string) map[uint64]string {
		env := map[string]string{"MANGOSIM_SEEDS": "1:50", "MANGOSIM_FAULTS": "disk"}
		_, _, rep := runExec(t, faultsDir, wasm, env, append([]string{"-test.run=^TestFsyncErrModel$"}, args...)...)
		tt := testByName(rep, "TestFsyncErrModel")
		if tt == nil || len(tt.Seeds) != 50 {
			t.Fatalf("%q: TestFsyncErrModel %+v, want 50 seeds", args, tt)
		}
		m := map[uint64]string{}
		for _, s := range tt.Seeds {
			m[s.Seed] = s.Class + " " + s.Tag
		}
		return m
	}
	plain, framed := tags(), tags("-test.v=test2json")
	surfaced := 0
	for seed, p := range plain {
		if framed[seed] != p {
			t.Errorf("seed %d: plain %q, -json %q: the tag must not depend on the print mode", seed, p, framed[seed])
		}
		if strings.HasSuffix(p, " "+tagFaultSurfaced) {
			surfaced++
		}
	}
	if surfaced == 0 {
		t.Errorf("no seed of 1:50 is a surfaced fault-fail: the comparison is vacuous\n%v", plain)
	}
}
