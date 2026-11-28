package main

// Review 3379 B3: the function table names a package's functions by its
// symbol prefix (pathToPrefix), not its import path, so a match on the
// import path declared no test of example.com/yaml.v3 and exec passed a
// failing package. B4: a binary whose build info is not <pkg>.test.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// TestPathToPrefix: go1.27.3 cmd/internal/objabi/path_test.go's
// escapeTests, verbatim, then the bytes it has no row for.
func TestPathToPrefix(t *testing.T) {
	for _, c := range []struct{ path, want string }{
		{"foo/bar/v1", "foo/bar/v1"},
		{"foo/bar/v.1", "foo/bar/v%2e1"},
		{"f.o.o/b.a.r/v1", "f.o.o/b.a.r/v1"},
		{"f.o.o/b.a.r/v.1", "f.o.o/b.a.r/v%2e1"},
		{"f.o.o/b.a.r/v..1", "f.o.o/b.a.r/v%2e%2e1"},
		{"f.o.o/b.a.r/v..1.", "f.o.o/b.a.r/v%2e%2e1%2e"},
		{"f.o.o/b.a.r/v%1", "f.o.o/b.a.r/v%251"},
		{"runtime", "runtime"},
		{"sync/atomic", "sync/atomic"},
		{"golang.org/x/tools/godoc", "golang.org/x/tools/godoc"},
		{"foo.bar/baz.quux", "foo.bar/baz%2equux"},
		{"", ""},
		{"%foo%bar", "%25foo%25bar"},
		{"\x01\x00\x7F☺", "%01%00%7f%e2%98%ba"},
		// Not in objabi's table: space, '"', the bytes either side of the
		// bounds (' ' and '!', 0x7E and 0x7F), a '.' with no '/', a '.'
		// just before and just after the last '/'.
		{"a b/\"c\"", "a%20b/%22c%22"},
		{"x/!~\x7f", "x/!~%7f"},
		{"yaml.v3", "yaml%2ev3"},
		{"x./.y", "x./%2ey"},
		{"x/pé_test", "x/p%c3%a9_test"},
	} {
		if got := pathToPrefix(c.path); got != c.want {
			t.Errorf("pathToPrefix(%q) = %q, want %q", c.path, got, c.want)
		}
	}
}

// TestDeclaredFuncs: the tests and functions of a package, matched by the
// escaped prefixes of pkg and pkg_test, never by the raw import path, and
// never a function of a package whose path only starts with pkg's prefix.
// A '%' path cannot be built (cmd/go refuses it in _testmain.go), so it is
// only here.
func TestDeclaredFuncs(t *testing.T) {
	for _, c := range []struct {
		pkg   string
		names []string
		tests []string
		funcs int
	}{
		{"x/p%q", []string{"x/p%25q.TestA", "x/p%25q_test.TestB", "x/p%q.TestRaw", "x/p%25q.helper"}, []string{"TestA", "TestB"}, 3},
		{"x/pé", []string{"x/p%c3%a9.TestA", "x/pé.TestRaw", "x/p%c3%a9_test.init"}, []string{"TestA"}, 2},
		{"x/yaml.v3", []string{"x/yaml%2ev3.TestA", "x/yaml%2ev3_test.TestB", "x/yaml.v3.TestRaw"}, []string{"TestA", "TestB"}, 2},
		{"a.b/c.d", []string{"a.b/c%2ed.TestA", "a.b/c%2ed.(*T).TestM", "a.b/c%2ed.TestA.func1"}, []string{"TestA"}, 3},
		{"x/a", []string{"x/a.b/c.TestF", "x/a.b/c.F[go.shape.int]", "x/a_test.b/c.TestG"}, nil, 0},
		{"x/a", []string{"x/a.F[go.shape.struct { x/b.T }]", "x/a.TestA"}, []string{"TestA"}, 2},
		{"x/a", nil, nil, 0},
	} {
		d := declaredFuncs(c.pkg, c.names)
		if got := slices.Sorted(maps.Keys(d.tests)); fmt.Sprint(got) != fmt.Sprint(c.tests) || d.funcs != c.funcs {
			t.Errorf("declaredFuncs(%q, %q) = tests %v, funcs %d; want %v, %d", c.pkg, c.names, got, d.funcs, c.tests, c.funcs)
		}
	}
}

// pathShapeTests is a package whose TestA fails, with TestB and an external
// test package's TestC passing.
var pathShapeTests = map[string]string{
	"a_test.go":   "package p\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) { t.Fatal(\"TestA fails\") }\n\nfunc TestB(t *testing.T) {}\n",
	"ext_test.go": "package p_test\n\nimport \"testing\"\n\nfunc TestC(t *testing.T) {}\n",
}

// writePkg writes files into a new package directory for import path pkg:
// a module of that path, or with gopath a GOPATH tree (cmd/go refuses a
// non-ASCII module path, not a GOPATH import path). A file may be in a
// subdirectory (a dependency package of the module), which is created. It
// returns the directory and the environment go needs to build there.
func writePkg(t *testing.T, pkg string, gopath bool, files map[string]string) (string, []string) {
	t.Helper()
	root := t.TempDir()
	dir, env := root, []string{"GO111MODULE=on"}
	if gopath {
		dir, env = filepath.Join(root, "src", filepath.FromSlash(pkg)), []string{"GO111MODULE=off", "GOPATH=" + root}
		files = maps.Clone(files)
	} else {
		files = maps.Clone(files)
		files["go.mod"] = "module " + pkg + "\n\ngo 1.24\n"
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for n, s := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, n)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, n), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir, env
}

// goWasm runs `go <args> -o <out> .` in dir for wasip1 with env added.
func goWasm(t *testing.T, dir string, env []string, args ...string) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "out.wasm")
	cmd := exec.Command("go", append(args, "-o", out, ".")...)
	cmd.Dir = dir
	cmd.Env = append(append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm"), env...)
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go %v in %s: %v\n%s", args, dir, err, b)
	}
	return out
}

// execPathRun runs mangosim exec on wasm in dir (an absolute directory) with one
// seed, and returns its exit code, stdout, stderr and the report.
func execPathRun(t *testing.T, dir, wasm string) (int, string, string, *execReport) {
	t.Helper()
	t.Chdir(dir)
	env := map[string]string{"MANGOSIM_SEEDS": "1:1", "MANGOSIM_OUT": t.TempDir()}
	var so, se bytes.Buffer
	rc := execMain([]string{wasm, "-test.paniconexit0", "-test.timeout=10m0s"}, func(k string) string { return env[k] }, &so, &se)
	var rep execReport
	if b, err := os.ReadFile(filepath.Join(execPkgOut(t, env["MANGOSIM_OUT"], dir), "report.json")); err == nil {
		if err := json.Unmarshal(b, &rep); err != nil {
			t.Fatal(err)
		}
	}
	return rc, so.String(), se.String(), &rep
}

// TestExecImportPathShapes (review 3379 B3): for import paths the linker
// escapes (a dotted last element, a non-ASCII element) and ones it does
// not (a dot in an earlier element), exec runs the package's tests and its
// failing TestA fails it: exit 1, never a pass with no test run.
// x/yaml.v3 also runs through real `go test -exec`, as a subtest of its
// own: -short skips that subtest alone (review 1481), and the rows above
// keep their result. The fail-closed check's bound (no function under the
// prefixes): a package whose one function is its failing TestA still runs
// it, and one with no function and no test passes with none run, as before.
func TestExecImportPathShapes(t *testing.T) {
	three := map[string]string{"TestA": rollStableFail, "TestB": rollStablePass, "TestC": rollStablePass}
	for _, c := range []struct {
		pkg    string
		gopath bool
		files  map[string]string
		rc     int
		want   map[string]string
	}{
		{"a.b/c.d", false, pathShapeTests, 1, three},
		{"x/yaml.v3", false, pathShapeTests, 1, three},
		{"x/nats.go", false, pathShapeTests, 1, three},
		{"example.com/a.b/p", false, pathShapeTests, 1, three},
		{"example.com/pé", true, pathShapeTests, 1, three},
		{"x/one.v1", false, map[string]string{"a_test.go": "package p\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) { t.Fatal(\"TestA fails\") }\n"},
			1, map[string]string{"TestA": rollStableFail}},
		{"x/none.v1", false, map[string]string{"a_test.go": "package p\n"}, 0, map[string]string{}},
	} {
		t.Run(c.pkg, func(t *testing.T) {
			dir, env := writePkg(t, c.pkg, c.gopath, c.files)
			rc, so, se, rep := execPathRun(t, dir, goWasm(t, dir, env, "test", "-c"))
			got := map[string]string{}
			for _, tt := range rep.Tests {
				got[tt.Name] = tt.Rollup
			}
			if rc != c.rc || !maps.Equal(got, c.want) || strings.Contains(se, "listing tests") {
				t.Errorf("exit %d, tests %v; want exit %d, %v\nstdout %s\nstderr %s", rc, got, c.rc, c.want, so, se)
			}
		})
	}
	t.Run("go test -exec", func(t *testing.T) {
		if testing.Short() || runtime.GOOS == "windows" {
			t.Skip("builds mangosim and runs go test -exec")
		}
		dir, _ := writePkg(t, "x/yaml.v3", false, pathShapeTests)
		rc, actions, _ := goTestExec(t, buildMangosim(t), dir)
		if want := map[string]string{"TestA": "fail", "TestB": "pass", "TestC": "pass", "": "fail"}; rc != 1 || !maps.Equal(actions, want) {
			t.Errorf("go test -exec x/yaml.v3: exit %d, actions %v; want exit 1, %v", rc, actions, want)
		}
	})
}

// noFuncPkg is a package with no function of its own: its one import is
// blank, for the init of a dependency.
const noFuncPkg = "package p\n\nimport _ \"x/none.v1/dep\"\n"

// funcPkg is that package with one function that is no test, its init, so
// the binary's function table has a function of the package under test.
const funcPkg = "package p\n\nimport _ \"x/none.v1/dep\"\n\nvar began bool\n\nfunc init() { began = true }\n"

// depInit is the source of package dep, whose init prints lines: what a
// package imported for its side effect leaves in the output of a -test.list
// run of a package that lists no test of its own.
func depInit(lines ...string) string {
	var b strings.Builder
	fmt.Fprint(&b, "package dep\n\nimport \"fmt\"\n\nfunc init() {\n")
	for _, l := range lines {
		fmt.Fprintf(&b, "\tfmt.Println(%q)\n", l)
	}
	fmt.Fprint(&b, "}\n")
	return b.String()
}

// TestExecNoFuncsListOutput (review 1481, the bound of B3's fail-closed
// check): a function table with no function of the package under test
// refuses a -test.list output that has a test name in it, not any output
// that is not empty. The package x/none.v1 has no function of its own and
// lists no test; what its list run prints is its dependency's init. With no
// test name among the lines the listing proceeds and finds no test: exit 0,
// no test in the report, "0 tests" in the summary, PASS and no listing
// error. With one test name, alone or among other lines, the listing fails:
// exit 2, no test run and the error below on stderr. A package with a
// function of its own is not asked: the test name it does not declare is no
// test to run, so that is exit 0 with no test again. Each row checks its
// premise on the built binary (testFuncs).
func TestExecNoFuncsListOutput(t *testing.T) {
	const refused = `listing tests: the test binary's function table has no function of its package x/none.v1 (symbol prefix "x/none%2ev1." or "x/none%2ev1_test."), so its tests cannot be told from what TestMain prints`
	for _, c := range []struct {
		name    string   // the subtest
		pkg     string   // p.go: the source of the package under test
		hasFunc bool     // the function table has a function of the package
		lines   []string // what the dependency's init prints
		refused bool     // the listing fails with refused
	}{
		{"no function, non-test lines", noFuncPkg, false, []string{"dep init", "dep done"}, false},
		{"no function, one test name", noFuncPkg, false, []string{"TestA"}, true},
		{"no function, a test name among non-test lines", noFuncPkg, false, []string{"dep init", "TestA", "dep done"}, true},
		{"a function, a test name among non-test lines", funcPkg, true, []string{"dep init", "TestA", "dep done"}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir, env := writePkg(t, "x/none.v1", false, map[string]string{"a_test.go": "package p\n", "p.go": c.pkg, "dep/dep.go": depInit(c.lines...)})
			wasm := goWasm(t, dir, env, "test", "-c")
			b, err := os.ReadFile(wasm)
			if err != nil {
				t.Fatal(err)
			}
			d, err := testFuncs(b)
			if err != nil || (d.funcs > 0) != c.hasFunc {
				t.Fatalf("testFuncs: %d functions of the package under test, err %v; want hasFunc %v", d.funcs, err, c.hasFunc)
			}
			rc, so, se, rep := execPathRun(t, dir, wasm)
			var ran []string
			for _, tt := range rep.Tests {
				ran = append(ran, tt.Name)
			}
			if c.refused {
				if rc != 2 || len(ran) != 0 || !strings.Contains(se, refused) || strings.Contains(so, "--- ") {
					t.Errorf("exit %d, tests %v; want exit 2, no test run, stderr with %q\nstdout %s\nstderr %s", rc, ran, refused, so, se)
				}
				return
			}
			if rc != 0 || len(ran) != 0 || !strings.Contains(so, "mangosim exec: x/none.v1: 0 tests x seeds 1:1 (") || !strings.HasSuffix(so, "\nPASS\n") || strings.Contains(se, "listing tests") {
				t.Errorf("exit %d, tests %v; want exit 0, no test run, no listing error\nstdout %s\nstderr %s", rc, ran, so, se)
			}
		})
	}
}

// notATestMain is a program that prints test names for any arguments, as a
// -test.list run would.
const notATestMain = "package main\n\nimport \"fmt\"\n\nfunc main() { fmt.Println(\"TestA\"); fmt.Println(\"TestB\") }\n"

// TestExecNotATestBinary: a Go wasip1 program that is no test binary fails
// the listing (exit 2) and runs nothing. Its build info names no <pkg>.test
// (review 3379 B4), or (a module path ending in .test) names a package the
// function table has no function of, which is how a prefix that is not the
// linker's shows (B3's fail-closed check).
func TestExecNotATestBinary(t *testing.T) {
	for _, c := range []struct{ mod, want string }{
		{"example.com/prog", "listing tests: the test binary's build info names no package under test (want the main package <pkg>.test)"},
		{"example.com/prog.test", `listing tests: the test binary's function table has no function of its package example.com/prog (symbol prefix "example.com/prog." or "example.com/prog_test."), so its tests cannot be told from what TestMain prints`},
	} {
		t.Run(c.mod, func(t *testing.T) {
			dir, env := writePkg(t, c.mod, false, map[string]string{"main.go": notATestMain})
			rc, so, se, _ := execPathRun(t, dir, goWasm(t, dir, env, "build"))
			if rc != 2 || !strings.Contains(se, c.want) || strings.Contains(so, "--- ") {
				t.Errorf("exit %d; want exit 2, no test run, stderr with %q\nstdout %s\nstderr %s", rc, c.want, so, se)
			}
		})
	}
}
