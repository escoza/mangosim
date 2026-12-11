package main

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// envGomodName is the variable mangosim env exports with the go.mod its
// -modfile is for, and mangosim exec reads back. By its literal: the tests
// that name it compile on a code without it, and fail by assertion there.
const envGomodName = "MANGOSIM_ENV_GOMOD"

// The line mangosim exec prints for a test binary under another module than
// its shell's mangosim env: how it begins, and how it ends.
const (
	envModuleRefusal = "the mangosim env of this shell is for "
	envEvalAdvice    = `rerun eval "$(mangosim env)"`
)

// envModule is the module path in <parent>/<name>, with one passing test in
// its root package; it returns the module's directory.
func envModule(t *testing.T, parent, name, path string) string {
	t.Helper()
	dir := filepath.Join(parent, name)
	envWrite(t, dir, "go.mod", "module "+path+"\n\ngo 1.24\n")
	envPkg(t, dir, name)
	return dir
}

// envPkg is the package name in dir, with one passing test.
func envPkg(t *testing.T, dir, name string) {
	t.Helper()
	envWrite(t, dir, name+"_test.go", "package "+name+"\n\nimport \"testing\"\n\nfunc TestPass(t *testing.T) {}\n")
}

// envWrite writes the file name with the text s to dir, making dir.
func envWrite(t *testing.T, dir, name, s string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

// execEnvRun runs mangosim exec in dir (absolute) on the test binary wasm
// with env as its whole environment and the test flags go test passes, and
// returns the exit code, stdout and stderr.
func execEnvRun(t *testing.T, dir, wasm string, env map[string]string) (int, string, string) {
	t.Helper()
	t.Chdir(dir)
	var so, se bytes.Buffer
	rc := execMain([]string{wasm, "-test.paniconexit0", "-test.timeout=10m0s"}, func(k string) string { return env[k] }, &so, &se)
	return rc, so.String(), se.String()
}

// TestExecEnvModule: mangosim exec refuses, with exit 2 and before it makes
// the output directory, a test binary of the main module when the go.mod its
// shell's mangosim env names is not the one above the working directory. It
// runs the binary when that go.mod is the same file, by file and not by path
// (a symlink to the module, or to its go.mod), and when the variable is
// unset or exported empty. The table
// crosses the three conditions of the comparison (the variable's file exists,
// the directory's go.mod exists, they are the same file) over every shape
// each can take. One binary, built in the fixture module A; a second, built
// in a copy of A whose go.mod is then removed.
func TestExecEnvModule(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a test binary")
	}
	parent := t.TempDir()
	a := envModule(t, parent, "a", "example.com/a")
	b := envModule(t, parent, "b", "example.com/b")
	envPkg(t, filepath.Join(a, "sub", "pkg"), "pkg")
	envPkg(t, filepath.Join(a, "tools"), "tools")
	envWrite(t, filepath.Join(a, "tools"), "go.mod", "module example.com/a/tools\n\ngo 1.24\n")
	link := filepath.Join(parent, "link")
	if err := os.Symlink(a, link); err != nil {
		t.Skipf("symlink: %v", err)
	}
	linkmod := filepath.Join(parent, "linkmod")
	if err := os.Symlink(filepath.Join(a, "go.mod"), linkmod); err != nil {
		t.Skipf("symlink: %v", err)
	}
	wasm := buildTestWasm(t, a)
	// The refusal names a directory without a go.mod as execPrepare cleans
	// the working directory (#1818), so these two are cleaned here too: a
	// t.TempDir() under a TMPDIR with a ".." keeps that spelling.
	gone := filepath.Clean(copyDir(t, a))
	gwasm := buildTestWasm(t, gone)
	if err := os.Remove(filepath.Join(gone, "go.mod")); err != nil {
		t.Fatal(err)
	}
	amod, bmod := filepath.Join(a, "go.mod"), filepath.Join(b, "go.mod")
	acopy, outside := copyDir(t, a), filepath.Clean(t.TempDir())
	for _, c := range []struct {
		name   string
		set    bool     // the variable is exported (else unset)
		gomod  string   // its value
		dir    string   // the working directory of mangosim exec
		refuse bool     // exit 2, the refusal line, no output directory
		names  []string // what else the refusal names
	}{
		{"another module", true, amod, b, true, []string{bmod}},
		{"own module, its root", true, amod, a, false, nil},
		{"own module, a package below the root", true, amod, filepath.Join(a, "sub", "pkg"), false, nil},
		{"a module nested in it", true, amod, filepath.Join(a, "tools"), true, []string{filepath.Join(a, "tools", "go.mod")}},
		{"its go.mod through a symlink", true, filepath.Join(link, "go.mod"), a, false, nil},
		{"its go.mod through a symlink to the file", true, linkmod, a, false, nil},
		{"a copy of it at another path", true, amod, acopy, true, []string{filepath.Join(acopy, "go.mod")}},
		{"the go.mod removed after the build", true, filepath.Join(gone, "go.mod"), gone, true, []string{gone + " (no go.mod above it)"}},
		{"the module gone, in another module", true, filepath.Join(parent, "nowhere", "go.mod"), b, true, []string{bmod}},
		{"a directory with no module of its own", true, amod, outside, true, []string{outside + " (no go.mod above it)"}},
		{"unset", false, "", b, false, nil},
		{"exported empty", true, "", b, false, nil},
	} {
		out := t.TempDir()
		env := map[string]string{"MANGOSIM_OUT": out, "MANGOSIM_SEEDS": "1:2", "MANGOSIM_J": "2", "MANGOSIM_TIMEOUT": "3s"}
		if c.set {
			env[envGomodName] = c.gomod
		}
		w := wasm
		if c.dir == gone {
			w = gwasm
		}
		rc, so, se := execEnvRun(t, c.dir, w, env)
		if !c.refuse {
			if rc != 0 || !strings.Contains(so, "stable-pass") || strings.Contains(se, envModuleRefusal) {
				t.Errorf("%s: exit %d, want 0 and a passing run\nstdout:\n%s\nstderr:\n%s", c.name, rc, so, se)
			}
			continue
		}
		for _, s := range append([]string{"mangosim exec: " + envModuleRefusal + c.gomod + ", not for ", envEvalAdvice}, c.names...) {
			if !strings.Contains(se, s) {
				t.Errorf("%s: stderr lacks %q:\n%s", c.name, s, se)
			}
		}
		if rc != 2 {
			t.Errorf("%s: exit %d, want 2\nstdout:\n%s\nstderr:\n%s", c.name, rc, so, se)
		}
		if _, err := os.Stat(execPkgOut(t, out, c.dir)); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s: the output directory exists after the refusal (%v)", c.name, err)
		}
	}

	// Malformed values: anything but the go.mod file itself is refused, by
	// the refusal that names the value as given, from the module it is for.
	for _, c := range []struct{ name, gomod string }{
		{"a directory", a},
		{"a trailing space", amod + " "},
		{"a trailing newline", amod + "\n"},
		{"CRLF", amod + "\r\n"},
		{"a trailing comment", amod + " # go.mod"},
		{"two words", amod + " " + bmod},
		{"a prefix of the path", amod[:len(amod)-2]},
		{"an extension of the path", amod + ".bak"},
	} {
		env := map[string]string{"MANGOSIM_OUT": t.TempDir(), "MANGOSIM_SEEDS": "1:2", envGomodName: c.gomod}
		rc, so, se := execEnvRun(t, a, wasm, env)
		if rc != 2 || !strings.Contains(se, envModuleRefusal+c.gomod+", not for "+amod) {
			t.Errorf("%s: exit %d, want 2 and the refusal naming the value and %s\nstdout:\n%s\nstderr:\n%s", c.name, rc, amod, so, se)
		}
	}

	// The variable unset or empty under GOFLAGS with a file mangosim env
	// made (an older mangosim's eval, or GOFLAGS copied without the
	// variable), in B with A's binary: refused when that file is a compat
	// directory's with a source.json (its -modfile when the source.json
	// records one, else its -overlay: a vendor tree's, or the module under
	// test alone, whose keys another module's go test would miss); run with
	// a -modfile of the caller's own, a relative -modfile, or none. The go
	// command reads the last -modfile, and so does the check.
	cdir := filepath.Join(parent, "cache", "compat-k")
	ours := filepath.Join(cdir, "mangosim.mod")
	envWrite(t, cdir, "source.json", `{"key":"k","modfile":"`+amod+`","overlay":"`+filepath.Join(cdir, "overlay.json")+`","mangosim_mod":"`+ours+`"}`)
	vdir := filepath.Join(parent, "cache", "compat-v")
	envWrite(t, vdir, "source.json", `{"key":"v","modfile":"`+amod+`","overlay":"`+filepath.Join(vdir, "overlay.json")+`"}`)
	user := filepath.Join(a, "alt.mod")
	modfileOf := "-modfile=" + ours
	for _, c := range []struct {
		name     string
		set      bool   // the variable is exported empty (else unset)
		goflags  string // GOFLAGS of mangosim exec
		refuse   bool
		artifact string // what the refusal names: the file of mangosim env's that GOFLAGS carry
	}{
		{"unset, mangosim env's -modfile", false, "-mod=mod -modfile=" + ours + " -trimpath", true, modfileOf},
		{"empty, mangosim env's -modfile", true, "-modfile=" + ours, true, modfileOf},
		{"unset, mangosim env's -modfile after the caller's", false, "-modfile=" + user + " -modfile=" + ours, true, modfileOf},
		{"unset, the caller's own -modfile", false, "-modfile=" + user, false, ""},
		{"empty, the caller's own -modfile", true, "-modfile=" + user, false, ""},
		{"unset, the caller's -modfile after mangosim env's", false, "-modfile=" + ours + " -modfile=" + user, false, ""},
		{"unset, a -modfile next to a vendor tree's source.json", false, "-modfile=" + filepath.Join(vdir, "mangosim.mod"), false, ""},
		{"unset, a vendor tree's -overlay alone", false, "-overlay=" + filepath.Join(vdir, "overlay.json"), true, "-overlay=" + filepath.Join(vdir, "overlay.json")},
		{"unset, mangosim env's -overlay without its -modfile", false, "-overlay=" + filepath.Join(cdir, "overlay.json"), true, "-overlay=" + filepath.Join(cdir, "overlay.json")},
		{"unset, a relative -modfile", false, "-modfile=cache/compat-k/mangosim.mod", false, ""},
		{"unset, no -modfile", false, "-mod=mod -trimpath", false, ""},
	} {
		out := t.TempDir()
		env := map[string]string{"MANGOSIM_OUT": out, "MANGOSIM_SEEDS": "1:2", "MANGOSIM_J": "2", "MANGOSIM_TIMEOUT": "3s", "GOFLAGS": c.goflags}
		if c.set {
			env[envGomodName] = ""
		}
		rc, so, se := execEnvRun(t, b, wasm, env)
		if !c.refuse {
			if rc != 0 || !strings.Contains(so, "stable-pass") || strings.Contains(se, "mangosim exec: the ") {
				t.Errorf("%s: exit %d, want 0 and a passing run\nstdout:\n%s\nstderr:\n%s", c.name, rc, so, se)
			}
			continue
		}
		for _, s := range []string{"mangosim exec: the GOFLAGS of this shell carry the " + c.artifact + " of a mangosim env, but not the module it is for (" + envGomodName + " is unset or empty): ", envEvalAdvice} {
			if !strings.Contains(se, s) {
				t.Errorf("%s: stderr lacks %q:\n%s", c.name, s, se)
			}
		}
		if rc != 2 {
			t.Errorf("%s: exit %d, want 2\nstdout:\n%s\nstderr:\n%s", c.name, rc, so, se)
		}
		if _, err := os.Stat(execPkgOut(t, out, b)); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s: the output directory exists after the refusal (%v)", c.name, err)
		}
	}
}

// TestExecRefusesOtherModuleEnv is the user's path. `eval "$(mangosim env)"`
// in module A (the x/sys fixture, so a -modfile is exported), then go test
// -exec 'mangosim exec' in module B fails with the refusal naming both go.mod
// files and prints no ok line. In A, below its root, the run passes. In A,
// for a standard-library package, it passes too: the check is for the main
// module's packages, not for one outside the build's main module. A second
// eval in B, with A's variables still in the shell, replaces them (that eval
// prints `unset MANGOSIM_ENV_GOMOD`), and the run in B passes.
func TestExecRefusesOtherModuleEnv(t *testing.T) {
	if testing.Short() {
		t.Skip("builds mangosim, copies x/sys and runs go test -exec four times")
	}
	offlineEnv(t)
	ver := xsysEnvVersion(t)
	parent := t.TempDir()
	a := xsysFixture(t, parent, "a", ver)
	b := envModule(t, parent, "b", "example.com/b")
	bin := buildMangosim(t)
	soA, _, _ := envCompat(t, a)
	amod, bmod := filepath.Join(a, "go.mod"), filepath.Join(b, "go.mod")
	if v := envVars(t, soA)[envGomodName]; v != amod {
		t.Fatalf("%s = %q after an eval in A, want %q:\n%s", envGomodName, v, amod, soA)
	}
	refusal := "mangosim exec: " + envModuleRefusal + amod + ", not for " + bmod + ": " + envEvalAdvice
	out, ok := evalGoTest(t, b, soA, bin, t.TempDir(), ".")
	if ok || !strings.Contains(out, refusal) || regexp.MustCompile(`(?m)^ok\b`).MatchString(out) {
		t.Errorf("in B with A's eval: want a failure with the refusal and no ok line\n%s", out)
	}
	if out, ok := evalGoTest(t, filepath.Join(a, "sub"), soA, bin, t.TempDir(), "."); !ok || !regexp.MustCompile(`(?m)^ok\s+xsysmod/sub\b`).MatchString(out) {
		t.Errorf("in A below its root, with A's eval: want ok\n%s", out)
	}
	if out, ok := evalGoTest(t, a, soA, bin, t.TempDir(), "unicode/utf16"); !ok || !regexp.MustCompile(`(?m)^ok\s+unicode/utf16\b`).MatchString(out) {
		t.Errorf("in A for a standard-library package, with A's eval: want ok\n%s", out)
	}
	// A's eval without the variable, as an older mangosim's eval leaves the
	// shell: B is refused all the same; a standard-library package is not.
	old := soA + "\nunset " + envGomodName + "\n"
	if out, ok := evalGoTest(t, b, old, bin, t.TempDir(), "."); ok || !strings.Contains(out, "mangosim exec: the GOFLAGS of this shell carry the -modfile=") || !strings.Contains(out, envEvalAdvice) || regexp.MustCompile(`(?m)^ok\b`).MatchString(out) {
		t.Errorf("in B with A's eval, the variable unset: want a failure with the refusal and no ok line\n%s", out)
	}
	if out, ok := evalGoTest(t, a, old, bin, t.TempDir(), "unicode/utf16"); !ok || !regexp.MustCompile(`(?m)^ok\s+unicode/utf16\b`).MatchString(out) {
		t.Errorf("in A for a standard-library package, with A's eval and the variable unset: want ok\n%s", out)
	}
	rc, soB, seB := runEnv(t, b)
	if rc != 0 {
		t.Fatalf("mangosim env in B: exit %d\n%s%s", rc, soB, seB)
	}
	if !strings.Contains(soB, "unset "+envGomodName+"\n") {
		t.Errorf("the eval in B does not unset %s:\n%s", envGomodName, soB)
	}
	if out, ok := evalGoTest(t, b, soA+"\n"+soB, bin, t.TempDir(), "."); !ok || !regexp.MustCompile(`(?m)^ok\s+example.com/b\b`).MatchString(out) {
		t.Errorf("in B after a second eval there, with A's variables in place: want ok\n%s", out)
	}
}
