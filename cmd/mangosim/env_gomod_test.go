package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"go.escoza.com/mangosim/internal/goflags"
)

// gomodPaired is the pairing of mangosim env's output, as envVars reads it:
// MANGOSIM_ENV_GOMOD is set exactly when GOFLAGS has a file of one of mangosim
// env's compat-* directories (the module copies, or the cache): the -modfile
// it wrote, or, when it wrote none, its -overlay (the module under test
// alone, a vendor tree), or its -overlay beside a -modfile of the caller's
// that the env kept (mangosim env -modfile F, compat writing no modfile).
func gomodPaired(gf, gomod string) bool {
	compat := func(f string) bool { return strings.HasPrefix(filepath.Base(filepath.Dir(f)), "compat-") }
	paired := false
	if f, _ := goflags.Value(gf, "modfile"); compat(f) {
		paired = true
	}
	if o, _ := goflags.Value(gf, "overlay"); compat(o) {
		paired = true
	}
	return (gomod != "") == paired
}

// TestEnvVarsGomodPairing: gomodPaired reads GOFLAGS as the go command does
// (the last -modfile wins, quoted fields, both spellings), and the malformed
// shapes of each line.
func TestEnvVarsGomodPairing(t *testing.T) {
	const ours, cache = "./.mangosim/compat-k/mangosim.mod", "/c/mangosim/compat-1a2b3c4d5e6f7a8b-cache/mangosim.mod"
	for _, c := range []struct {
		name, goflags, gomod string
		want                 bool
	}{
		{"set with our modfile", "-mod=mod -modfile=" + ours + " -trimpath", "/m/go.mod", true},
		{"set with the cache's modfile", "-modfile=" + cache, "/m/go.mod", true},
		{"unset without a modfile", "-mod=mod -trimpath", "", true},
		{"unset with the caller's modfile", "-modfile=alt.mod", "", true},
		{"set without a modfile", "-mod=mod -trimpath", "/m/go.mod", false},
		{"set with the caller's modfile", "-modfile=alt.mod", "/m/go.mod", false},
		{"unset with our modfile", "-modfile=" + ours, "", false},
		{"unset with the cache's modfile", "-modfile=" + cache, "", false},

		// The go command's reading of GOFLAGS.
		{"quoted field", "'-modfile=" + ours + "' -trimpath", "/m/go.mod", true},
		{"double-dash spelling", "--modfile=" + ours, "/m/go.mod", true},
		{"the last -modfile wins: ours", "-modfile=alt.mod -modfile=" + ours, "/m/go.mod", true},
		{"the last -modfile wins: the caller's", "-modfile=" + ours + " -modfile=alt.mod", "/m/go.mod", false},
		{"set with the env's -overlay alone", "-mod=vendor -overlay=./.mangosim/compat-k/overlay.json -trimpath", "/m/go.mod", true},
		{"unset without the env's -overlay", "-mod=vendor -overlay=/c/std-1/overlay.json", "", true},
		{"set with the caller's -modfile beside the env's -overlay", "-mod=mod -modfile=alt.mod -overlay=./.mangosim/compat-k/overlay.json", "/m/go.mod", true},
		{"unset with the caller's -modfile beside another overlay", "-mod=mod -modfile=alt.mod -overlay=/c/std-1/overlay.json", "", true},
		{"a later flag on the same line", "-modfile=" + ours + " -overlay=/c/std-1/overlay.json", "/m/go.mod", true},
		{"another flag in between", "-modfile=" + ours + " -mod=mod", "/m/go.mod", true},

		// Malformed shapes.
		{"empty GOFLAGS, unset", "", "", true},
		{"empty GOFLAGS, set", "", "/m/go.mod", false},
		{"CRLF", "-modfile=" + ours + "\r\n-trimpath\r\n", "/m/go.mod", true},
		{"trailing space", "-modfile=" + ours + "  ", "/m/go.mod", true},
		{"leading space", "   -modfile=" + ours, "/m/go.mod", true},
		{"trailing comment", "-modfile=" + ours + " # go mod tidy", "/m/go.mod", true},
		{"a # is no comment to the go command: the later -modfile wins", "-modfile=" + ours + " # -modfile=alt.mod", "/m/go.mod", false},
		{"empty line", "-modfile=" + ours + "\n\n-trimpath", "/m/go.mod", true},
		{"a prefix of the word", "-modfilex=" + ours, "/m/go.mod", false},
		{"an extension of the word", "-modfiles=" + ours, "/m/go.mod", false},
		{"the word without a value", "-modfile", "/m/go.mod", false},
		{"the word with an empty value", "-modfile=", "/m/go.mod", false},
		{"a directory without the prefix", "-modfile=/c/mangosim/notcompat/mangosim.mod", "/m/go.mod", false},
		{"a directory named by a prefix of the word", "-modfile=./.mangosim/compat/mangosim.mod", "/m/go.mod", false},
		{"a directory instead of a file", "-modfile=./.mangosim/compat-k", "/m/go.mod", false},
		{"two words", "-modfile=" + ours + " /m/go.mod", "/m/go.mod", true},
	} {
		if got := gomodPaired(c.goflags, c.gomod); got != c.want {
			t.Errorf("%s: gomodPaired(%q, %q) = %v, want %v", c.name, c.goflags, c.gomod, got, c.want)
		}
	}
}

// TestEnvExportsGomod: mangosim env exports MANGOSIM_ENV_GOMOD, the absolute
// go.mod of the module around the working directory, exactly when GOFLAGS
// gets its -modfile (or compat -overlay): from the root and from below it,
// with the caller's own -modfile as the base (the value is still the module's
// go.mod), and in a workspace whose go.work is set aside. With nothing to
// patch, with -compat none and in a workspace whose go.work is refused there
// is no -modfile and the variable is unset.
func TestEnvExportsGomod(t *testing.T) {
	if testing.Short() {
		t.Skip("copies x/sys")
	}
	offlineEnv(t)
	ver := xsysEnvVersion(t)
	parent := t.TempDir()
	a := xsysFixture(t, parent, "a", ver)
	gm, err := os.ReadFile(filepath.Join(a, "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	envWrite(t, a, "alt.mod", string(gm)+"// alt\n")
	ws := t.TempDir()
	w := xsysFixture(t, ws, "m", ver)
	envWrite(t, ws, "go.work", "go 1.24\n\nuse ./m\n")
	wsRef := t.TempDir()
	wRef := xsysFixture(t, wsRef, "m", ver)
	if err := os.MkdirAll(filepath.Join(wsRef, "wsonly"), 0o755); err != nil {
		t.Fatal(err)
	}
	envWrite(t, wsRef, "go.work", "go 1.24\n\nuse (\n\t./m\n\t./wsonly\n)\n")
	envWrite(t, wsRef, "wsonly/go.mod", "module example.com/wsonly\n\ngo 1.24\n")
	envWrite(t, wsRef, "wsonly/w.go", "package wsonly\n")
	envWrite(t, wRef, "w.go", "package xsysmod\n\nimport _ \"example.com/wsonly\"\n")
	v := xsysFixture(t, parent, "v", ver)
	for _, args := range [][]string{{"mod", "tidy"}, {"mod", "vendor"}} {
		c := exec.Command("go", args...)
		c.Dir = v
		if b, err := c.CombinedOutput(); err != nil {
			t.Fatalf("go %v: %v\n%s", args, err, b)
		}
	}
	for _, c := range []struct {
		name    string
		dir     string
		goflags string   // the caller's GOFLAGS; "" = offlineEnv's
		args    []string // mangosim env's, after -std none
		want    string   // the go.mod the variable names; "" = unset
	}{
		{"the module's root", a, "", nil, filepath.Join(a, "go.mod")},
		{"below the root", filepath.Join(a, "sub"), "", nil, filepath.Join(a, "go.mod")},
		{"the caller's own -modfile", a, "-mod=mod -modfile=alt.mod", nil, filepath.Join(a, "go.mod")},
		{"a module with nothing to patch", plainModule(t), "", nil, ""},
		{"-compat none", a, "", []string{"-compat", "none"}, ""},
		{"workspace mode (set aside)", w, "", nil, filepath.Join(w, "go.mod")},
		{"workspace mode (refused)", wRef, "", nil, ""},
		{"a vendor tree: compat's -overlay, no -modfile", v, "-mod=vendor", nil, filepath.Join(v, "go.mod")},
	} {
		t.Setenv("GOFLAGS", "-mod=mod")
		if c.goflags != "" {
			t.Setenv("GOFLAGS", c.goflags)
		}
		rc, so, se := runEnv(t, c.dir, append([]string{"-std", "none"}, c.args...)...)
		if rc != 0 {
			t.Errorf("%s: mangosim env: exit %d\n%s%s", c.name, rc, so, se)
			continue
		}
		if gf := envVars(t, so)["GOFLAGS"]; c.dir == v && (!strings.Contains(gf, "/compat-") || strings.Contains(gf, "-modfile")) {
			t.Errorf("%s: GOFLAGS %q: want compat's -overlay and no -modfile\n%s", c.name, gf, so)
		}
		if got := envVars(t, so)[envGomodName]; got != c.want {
			t.Errorf("%s: %s = %q, want %q\n%s", c.name, envGomodName, got, c.want, so)
		}
		if c.want != "" {
			if !strings.Contains(so, "export "+envGomodName+"=") {
				t.Errorf("%s: no export line for %s:\n%s", c.name, envGomodName, so)
			}
		} else if !strings.Contains(so, "unset "+envGomodName+"\n") {
			t.Errorf("%s: no unset line for %s:\n%s", c.name, envGomodName, so)
		}
	}
}

// TestEnvGomodReEval: a second eval in a shell that has one replaces
// MANGOSIM_ENV_GOMOD, as it does GOFLAGS. After an eval in A (x/sys at one
// version), an eval in B (the other version) names B's go.mod; an eval in a
// module with nothing to patch unsets it; an eval in A again gives the lines
// of the first one.
func TestEnvGomodReEval(t *testing.T) {
	if testing.Short() {
		t.Skip("copies x/sys twice")
	}
	offlineEnv(t)
	v1, v2 := xsysEnvTwoVersions(t)
	parent := t.TempDir()
	a := xsysFixture(t, parent, "a", v1)
	b := xsysFixture(t, parent, "b", v2)
	plain := plainModule(t)
	so1, _, _ := envCompat(t, a, "-std", "none")
	if v := envVars(t, so1)[envGomodName]; v != filepath.Join(a, "go.mod") {
		t.Fatalf("the eval in A: %s = %q, want %q:\n%s", envGomodName, v, filepath.Join(a, "go.mod"), so1)
	}
	evalInto(t, so1)
	so2, _, _ := envCompat(t, b, "-std", "none")
	if v := envVars(t, so2)[envGomodName]; v != filepath.Join(b, "go.mod") {
		t.Errorf("the eval in B after the one in A: %s = %q, want %q:\n%s", envGomodName, v, filepath.Join(b, "go.mod"), so2)
	}
	evalInto(t, so2)
	rc, so3, se3 := runEnv(t, plain, "-std", "none")
	if rc != 0 || !strings.Contains(so3, "unset "+envGomodName+"\n") {
		t.Errorf("the eval in a module with nothing to patch, after the one in B: exit %d, want an unset %s line\n%s%s", rc, envGomodName, so3, se3)
	}
	evalInto(t, so3)
	if so4, _, _ := envCompat(t, a, "-std", "none"); so4 != so1 {
		t.Errorf("the eval in A after the others:\n%s\nfirst:\n%s", so4, so1)
	}
}
