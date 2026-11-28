package main

// C4 (11-26 hunt): a list run runs TestMain, so a line TestMain prints that
// looks like a test name was taken for a test; it ran alone, printed
// "no tests to run" and made exec exit 3 where go test is ok. listTests keeps
// a line only when it names a test function the binary declares, each name
// once, in first-seen order.

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const testmainDir = "testdata/exec/testmainprint"

// TestExecTestMainPrint: the tests exec runs for a TestMain that prints Test
// words. dup is TestMain printing TestA where TestA is a test: TestA is kept
// and run once. otherpkg prints the names of top-level Test functions of
// other packages the binary links (testing/fstest.TestFS): not declared here.
func TestExecTestMainPrint(t *testing.T) {
	for _, c := range []struct {
		name  string
		dir   string
		args  []string
		tests []string
	}{
		{"hunt repro", "one", nil, []string{"TestA"}},
		{"run selects only the printed word", "one", []string{"-test.run=^TestSetupDone$"}, nil},
		{"two Test words, one twice", "two", nil, []string{"TestA", "Test_A"}},
		{"prints nothing, external test package", "none", nil, []string{"TestA", "TestB", "TestC"}},
		{"prints a real test name", "dup", nil, []string{"TestA", "TestB"}},
		{"prints a real test name, run selects it", "dup", []string{"-test.run=^TestA$"}, []string{"TestA"}},
		{"package main", "mainpkg", nil, []string{"TestA"}},
		{"prints test-named functions of other packages", "otherpkg", nil, []string{"TestA"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := filepath.Join(testmainDir, c.dir)
			wasm := buildTestWasm(t, dir)
			rc, out, rep := runExec(t, dir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:1"}, c.args...)
			var got []string
			for _, tt := range rep.Tests {
				got = append(got, tt.Name)
				if tt.Rollup != rollStablePass {
					t.Errorf("%s %s (%s), want stable-pass", tt.Name, tt.Rollup, tt.Reason)
				}
			}
			if rc != 0 || strings.Join(got, ",") != strings.Join(c.tests, ",") {
				t.Errorf("%s %v: exit %d, tests %v; want exit 0, tests %v\n%s", c.dir, c.args, rc, got, c.tests, out)
			}
		})
	}
}

// TestExecTestMainWhere (C4 round 2, review B1): the product of where
// TestMain prints a word {in the real list run only, only when -test.list is
// ^$ (a run exec does not make: the review's probe), in every list run} by
// what the word is {a declared test, TestA, failing under -fail; a word that
// is no test: undeclared, a closure, value methods (TestM), TestInl, a function
// inlined everywhere, whose name the function name table holds only as an
// inlined callee (TestExecFuncTableModes)} by whether TestA fails.
// The guest's output never adds or removes a test: the tests are always
// [TestA TestB], each once, and the exit is 1 exactly when TestA fails.
func TestExecTestMainWhere(t *testing.T) {
	dir := filepath.Join(testmainDir, "where")
	wasm := buildTestWasm(t, dir)
	for _, where := range []string{"list", "empty", "both"} {
		for _, word := range []string{"TestA", "TestGhost", "TestA.func1,TestR.Run,TestM", "TestInl"} {
			for _, fail := range []bool{false, true} {
				args := []string{"-where=" + where, "-word=" + word, fmt.Sprintf("-fail=%v", fail)}
				t.Run(strings.Join(args, " "), func(t *testing.T) {
					rc, out, rep := runExec(t, dir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:1"}, args...)
					want, roll := 0, map[string]string{"TestA": rollStablePass, "TestB": rollStablePass}
					if fail {
						want, roll["TestA"] = 1, rollStableFail
					}
					var got []string
					for _, tt := range rep.Tests {
						got = append(got, tt.Name)
						if tt.Rollup != roll[tt.Name] {
							t.Errorf("%s %s (%s), want %s", tt.Name, tt.Rollup, tt.Reason, roll[tt.Name])
						}
					}
					if rc != want || strings.Join(got, ",") != "TestA,TestB" {
						t.Errorf("exit %d, tests %v; want exit %d, tests [TestA TestB]\n%s", rc, got, want, out)
					}
				})
			}
		}
	}
}

// TestExecTestMainListFail: a list run that exits non-zero, does not exit by
// MANGOSIM_VIRTUAL_LIMIT (review B2), or a binary whose Go function table
// is corrupt (bad magic, ptrSize 4, nfunc past memory) fails the listing: exit 2, the reason on stderr, no test
// run, never an unfiltered list.
func TestExecTestMainListFail(t *testing.T) {
	none := buildTestWasm(t, filepath.Join(testmainDir, "none"))
	// The function table's header in the module file (its first 8 bytes and
	// nfunc hold no run of 8 zero bytes, which the linker would leave out).
	nb, err := os.ReadFile(none)
	if err != nil {
		t.Fatal(err)
	}
	hdr := []byte{0xf1, 0xff, 0xff, 0xff, 0, 0, 1, 8}
	at := bytes.Index(nb, hdr)
	if at < 0 || bytes.Count(nb, hdr) != 1 || nb[at+11] != 0 {
		t.Fatalf("pcHeader at %d, %d copies: want one header with nfunc < 1<<24", at, bytes.Count(nb, hdr))
	}
	patched := func(i int, b byte) string {
		p := bytes.Clone(nb)
		p[at+i] = b
		f := filepath.Join(t.TempDir(), "patched.wasm")
		if err := os.WriteFile(f, p, 0o644); err != nil {
			t.Fatal(err)
		}
		return f
	}
	for _, c := range []struct {
		name, dir, wasm string
		env             map[string]string
		args            []string
		want            []string // on stderr
	}{
		{"list run exits 7", "where", "", nil, []string{"-exit7"}, []string{"listing tests: the test binary exited 7", "TestNotATest"}},
		{"list run stops at the limit", "where", "", map[string]string{"MANGOSIM_VIRTUAL_LIMIT": "2s"}, []string{"-hang"},
			[]string{"listing tests: the test binary did not exit by MANGOSIM_VIRTUAL_LIMIT (2s)", "TestHangLine"}},
		{"function table: bad magic", "none", patched(0, 0xf0), nil, nil, []string{"listing tests: no Go function table (pclntab) in the module's data: 0 valid headers"}},
		{"function table: ptrSize 4", "none", patched(7, 4), nil, nil, []string{"listing tests: no Go function table (pclntab) in the module's data: ", "ptrSize 4"}},
		{"function table: nfunc past memory", "none", patched(11, 0x7f), nil, nil, []string{"listing tests: header at ", "runs past memory"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := filepath.Join(testmainDir, c.dir)
			wasm := c.wasm
			if wasm == "" {
				wasm = buildTestWasm(t, dir)
			}
			t.Chdir(filepath.Join(testWd, dir))
			env := map[string]string{"MANGOSIM_SEEDS": "1:1", "MANGOSIM_OUT": t.TempDir()}
			for k, v := range c.env {
				env[k] = v
			}
			var so, se bytes.Buffer
			rc := execMain(append([]string{wasm, "-test.paniconexit0", "-test.timeout=10m0s"}, c.args...), func(k string) string { return env[k] }, &so, &se)
			if rc != 2 {
				t.Errorf("exit %d, want 2\nstdout %s\nstderr %s", rc, so.String(), se.String())
			}
			for _, w := range c.want {
				if !strings.Contains(se.String(), w) {
					t.Errorf("stderr %q lacks %q", se.String(), w)
				}
			}
			if strings.Contains(so.String(), "TestA") {
				t.Errorf("a test ran after the listing failed:\n%s", so.String())
			}
		})
	}
}

// TestIsTestFunc: a list line is a test name only in the exact form the
// testing package lists; every other shape is refused.
func TestIsTestFunc(t *testing.T) {
	for _, s := range []string{"Test", "TestA", "Test_a", "TestÄ", "Test1", "Example", "ExampleF_suffix", "Fuzz", "FuzzX", "Benchmark", "BenchmarkX"} {
		if !isTestFunc(s) {
			t.Errorf("isTestFunc(%q) = false, want true", s)
		}
	}
	for _, s := range []string{"", "Tes", "Testa", "Testä", "Examplef", "TestA\r", "TestA ", " TestA", "TestA # comment", "TestA TestB", "TestA\tTestB",
		"TestA.func1", "TestR.Run", "(*T).TestM", "Test-A", "Test/sub", "helper", "MyTestA", "test"} {
		if isTestFunc(s) {
			t.Errorf("isTestFunc(%q) = true, want false", s)
		}
	}
}
