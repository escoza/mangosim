package main

import (
	"strings"
	"testing"
)

const subtestsDir = "testdata/exec/subtests"

func TestSplitRunPattern(t *testing.T) {
	for _, c := range []struct{ in, top, rest string }{
		{"", "", ""},
		{"^TestX$", "^TestX$", ""},
		{"^TestX$/^Sub$", "^TestX$", "^Sub$"},
		{"^T$/a/b", "^T$", "a/b"},
		{"^T$/", "^T$", ""},
		{"T[/]x/Sub", "T[/]x", "Sub"},
		{"T(a/b)/Sub", "T(a/b)", "Sub"},
		{`T\/x/Sub`, `T\/x`, "Sub"},
	} {
		if top, rest := splitRunPattern(c.in); top != c.top || rest != c.rest {
			t.Errorf("splitRunPattern(%q) = %q, %q; want %q, %q", c.in, top, rest, c.top, c.rest)
		}
	}
}

// Two or more top-level alternatives (split at every top-level "|", before
// or after a "/", as the testing package splits) with a top-level "/" in any
// of them would run the subtest part against every alternative, or never list
// a later one: refuse it. "|" inside brackets, parens or escapes, "|" without
// "/", and "/" without a top-level "|" are fine.
func TestCheckRunPattern(t *testing.T) {
	for _, c := range []struct {
		in  string
		bad bool
	}{
		{"", false},
		{"A", false},
		{"A/x", false},    // 1 alternative with "/"
		{"A/x/y", false},  // 1 alternative, 3 elements
		{"A|B", false},    // 2 alternatives, no "/"
		{"A|B|C", false},  // 3 alternatives, no "/"
		{"A|B/x", true},   // "/" in the last of 2
		{"A/x|B", true},   // "/" in the first of 2 (hunt E1: TestC/x|TestA)
		{"A|B/x|C", true}, // "/" in the middle of 3
		{"A|B|C/x", true}, // "/" in the last of 3
		{"A/x|B|C", true}, // "/" in the first of 3
		{"A/|B", true},    // an empty subtest element still splits
		{"|A/x", true},    // an empty first alternative
		{"A/x|", true},    // an empty last alternative
		{"^A$|^B$/^x$", true},
		{"(A|B)/x", false}, // "|" inside parens
		{"A/(x|y)", false}, // "|" inside parens after "/"
		{"A[|]B/x", false}, // "|" inside brackets
		{"A/x[|]y", false},
		{`A\|B/x`, false}, // escaped "|"
		{`A/x\|y`, false},
		{"A[/]x|B", false}, // "/" inside brackets
		{"(A/x)|B", false}, // "/" inside parens
		{"A/x|y", true},
		{"A/b|c/d", true},
	} {
		if err := checkRunPattern(c.in); (err != nil) != c.bad {
			t.Errorf("checkRunPattern(%q) = %v; want error %v", c.in, err, c.bad)
		}
	}
}

func TestExecRunPatternAlternationRefused(t *testing.T) {
	wasm := buildTestWasm(t, subtestsDir)
	rc, _, _ := runExec(t, subtestsDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:1"}, "-test.run=^TestParent$|^TestNone$/^Good$")
	if rc != 2 {
		t.Errorf("exit %d, want 2", rc)
	}
	// MANGOSIM_WHOLE=1 hands the pattern to go test unchanged.
	rc, _, _ = runExec(t, subtestsDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:1", "MANGOSIM_WHOLE": "1"}, "-test.run=^TestParent$|^TestNone$/^Good$")
	if rc == 2 {
		t.Errorf("MANGOSIM_WHOLE=1: exit 2, want the pattern accepted")
	}
}

// TestExecSubtestPattern: a -test.run pattern with "/" selects the top-level
// test by its first element and the subtests by the rest, as go test does
// (grpc-go runs every test as Test/<Name>).
func TestExecSubtestPattern(t *testing.T) {
	wasm := buildTestWasm(t, subtestsDir)
	for _, c := range []struct {
		name, run string
		rc        int
		tests     []string
	}{
		{"top-level only", "^TestParent$", 1, []string{"TestParent"}},
		{"subtest passes", "^TestParent$/^Good$", 0, []string{"TestParent"}},
		{"subtest fails", "^TestParent$/^Bad$", 1, []string{"TestParent"}},
		{"no subtest matches", "^TestParent$/^Nope$", 0, []string{"TestParent"}},
		{"unanchored top", "Parent/Good", 0, []string{"TestParent"}},
		{"no top-level test", "^TestNone$/^Good$", 0, nil},
	} {
		rc, out, rep := runExec(t, subtestsDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:1"}, "-test.run="+c.run)
		var got []string
		for _, tt := range rep.Tests {
			got = append(got, tt.Name)
		}
		if rc != c.rc || len(got) != len(c.tests) || (len(got) == 1 && got[0] != c.tests[0]) {
			t.Errorf("%s (-test.run=%s): exit %d tests %v; want exit %d tests %v\n%s", c.name, c.run, rc, got, c.rc, c.tests, out)
		}
	}
}

// Exec hunt 2026-11-26, E1: "TestNone/x|TestA" listed no test and exited 0,
// and "TestC/x|TestA" ran TestA inside TestC's run and blamed TestC, where
// go test fails TestA in both. Both are refused now (exit 2, no test run);
// MANGOSIM_WHOLE=1 hands the pattern to the binary, which fails as natively.
func TestExecRunAltSubtestRefused(t *testing.T) {
	const dir = "testdata/exec/runalt"
	wasm := buildTestWasm(t, dir)
	for _, c := range []struct {
		run   string
		whole bool
		rc    int
		tests []string
	}{
		{"TestNone/x|TestA", false, 2, nil},
		{"TestC/x|TestA", false, 2, nil},
		{"TestA|TestC/x", false, 2, nil},
		{"TestNone/x|TestA", true, 1, []string{"(whole binary)"}},
		{"TestC/x|TestA", true, 1, []string{"(whole binary)"}},
		// Accepted: one alternative with "/", or alternatives without it.
		{"TestC/x", false, 0, []string{"TestC"}},
		{"TestA|TestC", false, 1, []string{"TestA", "TestC"}},
	} {
		env := map[string]string{"MANGOSIM_SEEDS": "1:1"}
		if c.whole {
			env["MANGOSIM_WHOLE"] = "1"
		}
		rc, out, rep := runExec(t, dir, wasm, env, "-test.run="+c.run)
		var got []string
		for _, tt := range rep.Tests {
			got = append(got, tt.Name)
		}
		if rc != c.rc || strings.Join(got, ",") != strings.Join(c.tests, ",") {
			t.Errorf("-test.run=%s whole=%v: exit %d tests %v; want exit %d tests %v\n%s", c.run, c.whole, rc, got, c.rc, c.tests, out)
		}
	}
	// A -test.list run lists names and runs nothing: a refused pattern is
	// accepted there, as go test -list accepts it (review r1 of #1474).
	execListAccepted(t, dir, wasm, []string{"-test.run=TestC/x|TestA"}, "TestA\nTestC\n")
	if err := checkRunPattern("TestC/x|TestA"); err == nil || !strings.Contains(err.Error(), "MANGOSIM_WHOLE=1") {
		t.Errorf("checkRunPattern(TestC/x|TestA) = %v; want it to name MANGOSIM_WHOLE=1", err)
	}
}

// execListAccepted runs exec with -test.list=. plus args, with and without
// MANGOSIM_WHOLE=1, and wants exit 0 and exactly the names in want.
func execListAccepted(t *testing.T, dir, wasm string, args []string, want string) {
	t.Helper()
	for _, whole := range []bool{false, true} {
		env := map[string]string{"MANGOSIM_SEEDS": "1:1"}
		if whole {
			env["MANGOSIM_WHOLE"] = "1"
		}
		if rc, out, _ := runExec(t, dir, wasm, env, append([]string{"-test.list=."}, args...)...); rc != 0 || out != want {
			t.Errorf("-test.list=. %v whole=%v: exit %d out %q; want exit 0 out %q", args, whole, rc, out, want)
		}
	}
}

// Exec hunt 2026-11-26, E2: a non-empty -test.bench is refused outside
// MANGOSIM_WHOLE=1 (exit 2, no test run): "-run ^$ -bench ." ran nothing and
// exited 0 where go test fails BenchmarkBad. An empty -test.bench runs no
// benchmark and is accepted; MANGOSIM_WHOLE=1 runs the benchmark and fails.
func TestExecBenchRefused(t *testing.T) {
	const dir = "testdata/exec/bench"
	wasm := buildTestWasm(t, dir)
	for _, c := range []struct {
		args  []string
		whole bool
		rc    int
		tests []string
	}{
		{[]string{"-test.run=^$", "-test.bench=."}, false, 2, nil},
		{[]string{"-test.bench=."}, false, 2, nil},
		{[]string{"-test.bench="}, false, 0, []string{"TestOK"}},
		{nil, false, 0, []string{"TestOK"}},
		{[]string{"-test.run=^$", "-test.bench=."}, true, 1, []string{"(whole binary)"}},
		{[]string{"-test.bench="}, true, 0, []string{"(whole binary)"}},
	} {
		env := map[string]string{"MANGOSIM_SEEDS": "1:1"}
		if c.whole {
			env["MANGOSIM_WHOLE"] = "1"
		}
		rc, out, rep := runExec(t, dir, wasm, env, c.args...)
		var got []string
		for _, tt := range rep.Tests {
			got = append(got, tt.Name)
		}
		if rc != c.rc || strings.Join(got, ",") != strings.Join(c.tests, ",") {
			t.Errorf("%v whole=%v: exit %d tests %v; want exit %d tests %v\n%s", c.args, c.whole, rc, got, c.rc, c.tests, out)
		}
	}
	// A -test.list run lists names and runs no benchmark: -test.bench is
	// accepted there, as go test -list accepts it (review r1 of #1474).
	for _, args := range [][]string{{"-test.bench=."}, {"-test.bench", "."}, {"-test.bench="}, nil} {
		execListAccepted(t, dir, wasm, args, "TestOK\nBenchmarkBad\n")
	}
}

func TestCheckBenchFlag(t *testing.T) {
	for _, c := range []struct {
		args []string
		bad  bool
	}{
		{nil, false},
		{[]string{"-test.bench="}, false},
		{[]string{"-test.bench=."}, true},
		{[]string{"--test.bench=."}, true},
		{[]string{"-test.bench", "."}, true},
		{[]string{"-test.bench=.", "-test.bench="}, false}, // the last one wins, as in the flag package
		{[]string{"-test.bench=", "-test.bench=."}, true},
		{[]string{"-test.benchtime=1x"}, false}, // an extension of the name
		{[]string{"-test.benc=."}, false},       // a prefix of the name
		{[]string{"-test.bench"}, false},        // no value: the flag package rejects it
	} {
		err := checkBenchFlag(c.args)
		if (err != nil) != c.bad {
			t.Errorf("checkBenchFlag(%q) = %v; want error %v", c.args, err, c.bad)
		}
		if err != nil && !strings.Contains(err.Error(), "MANGOSIM_WHOLE=1") {
			t.Errorf("checkBenchFlag(%q) = %v; want it to name MANGOSIM_WHOLE=1", c.args, err)
		}
	}
}
