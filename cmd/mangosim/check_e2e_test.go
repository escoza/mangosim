package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"go.escoza.com/mangosim/internal/goflags"
	"go.escoza.com/mangosim/stdoverlay"
)

// This file reaches mangosim check only through the commands table, so it
// builds on a tree without the command and fails there: "check" is an unknown
// command, exit 2.

// checkGoldenDir holds one file per mangosim check case of TestGoldenCheck,
// rewritten by -update. It is not under testdata/golden, whose every file
// TestGoldenCLI must produce.
const checkGoldenDir = "testdata/check-golden"

// checkModule writes a module "fx" into a temporary directory with a copy of
// each named fixture of the diag package (diag/testdata/fixtures/<name>) and
// the extra files (path relative to the module root, contents), and returns
// the module root. No dependencies, so it builds with GOPROXY=off.
func checkModule(t *testing.T, fixtures []string, extra map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{"go.mod": "module fx\n\ngo 1.24\n"}
	for k, v := range extra {
		files[k] = v
	}
	for _, name := range fixtures {
		src := filepath.Join(testWd, "..", "..", "diag", "testdata", "fixtures", name)
		err := filepath.WalkDir(src, func(p string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			b, err := os.ReadFile(p)
			rel, _ := filepath.Rel(src, p)
			files[filepath.Join(name, rel)] = string(b)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for rel, s := range files {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// checkOffline is a bare shell for mangosim check: offline, no GOFLAGS, no
// earlier mangosim env, its own user cache dir (the overlay is written there)
// and the build cache it had before, so the wasip1 builds stay warm.
func checkOffline(t *testing.T) {
	t.Helper()
	b, err := exec.Command("go", "env", "GOCACHE").Output()
	if err != nil {
		t.Fatalf("go env GOCACHE: %v", err)
	}
	t.Setenv("GOCACHE", strings.TrimSpace(string(b)))
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("GOPROXY", "off")
	t.Setenv("GOSUMDB", "off")
	t.Setenv("GOFLAGS", "")
	for _, kv := range os.Environ() {
		if k, _, _ := strings.Cut(kv, "="); strings.HasPrefix(k, "MANGOSIM_") {
			t.Setenv(k, "")
			os.Unsetenv(k)
		}
	}
}

// checkRun runs mangosim check with args in dir as main does, through the
// commands table, and returns its exit code, stdout and stderr. An unknown
// command is exit 2, as in main.
func checkRun(t *testing.T, dir string, args ...string) (int, string, string) {
	t.Helper()
	t.Chdir(dir)
	var so, se bytes.Buffer
	for _, c := range commands {
		if c.name == "check" {
			rc := c.run(args, &so, &se)
			return rc, so.String(), se.String()
		}
	}
	return 2, "", fmt.Sprintf("mangosim: unknown command %q\n", "check")
}

// checkMmapBody calls syscall.Mmap, a wasip1 limit; checkVetBody is a test
// with a go vet finding. Each follows a package clause.
const (
	checkMmapBody = "import \"syscall\"\n\nfunc M() { _, _ = syscall.Mmap(0, 0, 0, 0, 0) }\n"
	checkVetBody  = "import (\n\t\"fmt\"\n\t\"testing\"\n)\n\nfunc TestP(t *testing.T) { fmt.Printf(\"%d\\n\", \"s\") }\n"
)

// TestGoldenCheck runs mangosim check on one module per case and pins the exit
// code and the output: 0 for a package that builds for wasip1 (flock among
// them: the syscall standard-library set defines it), 3 with one "mangosim:
// unsupported:" line per limit (mmap, arch, oshelper; MANGOSIM_UNSUPPORTED_OK
// does not change it), 1 for a compile error that fails natively too at the
// same file:line, 2 for flags GOFLAGS cannot carry. A limit beside a real
// error is 3 (3 wins over 1), with a line for each. A native error no wasip1
// failure is (nativeonly: its broken file is !wasip1) is a "fails natively
// only" line and decides no code: 3 beside a limit, 1 beside a real error,
// and 3 when it is in the limit's own package: limvet (go vet's finding in
// the test of a package that has a limit, which vet reaches only natively,
// where the package compiles) and limext (a type error in a linux-only
// external test of a package that has a limit). A go vet finding in a test
// file (vettest: both targets; vetwasip1: a _wasip1_test.go file) is a "vet"
// line on its own package, exit 1, never a compile error or a limit, and 3
// beside a limit whichever comes first (avet sorts before mmap). A real
// error in a dependency (dep-error) is one line: the importer that fails
// natively only through it gets no "fails natively only" line. Review
// 3229's probes: synmask (a syntax error in a linux-only file stops the
// native compiler before it type-checks b.go, whose type error the wasip1
// build reports) is 2, the native output cannot show the miss; firstmsg
// (two Mmap calls, one on a line with a native "declared and not used")
// is 3 with the limit line at the first call, each error line once. Hunt
// 11-26: a limit on the line of a native type error (sameline) is 3 with
// both lines, as when they are apart (apart); a pattern not found is 1
// alone (nosuch) and beside a package that builds (clean), and 2 beside a
// limit, whose native half then blames no package. go
// names a setup failure by the target: a type error or a limit in dep's
// dependency, whose native-only file does not load (dep, deplim), is 2, and
// so is one that only a setup-failed target reaches natively while the
// wasip1 graph reaches it from a target that loads (tagged); a limit that a
// target past setup compiles too (shared), or a setup failure in a package
// that does not reach the limit (unrelated, unrelated-clean), stays 3. The tags
// cases show -tags reaching both halves: in the wasip1 half (a limit behind
// the tag is 3, not 0) and in the native half (an error behind the tag is 1,
// not 3). The modfile cases do the same for -modfile, from the command line
// or the caller's GOFLAGS: rng ranges over an int, which alt.mod's go 1.21
// makes a compile error, so the right answer is 1; a native half without
// alt.mod would build (3), a wasip1 half without it would build (0). The
// command line's -modfile wins over the caller's in both halves. The module
// path and the host's GOOS/GOARCH are replaced by $MOD and $HOST.
func TestGoldenCheck(t *testing.T) {
	if testing.Short() {
		t.Skip("writes the standard library overlay")
	}
	checkOffline(t)
	dir := checkModule(t, []string{"clean", "flock", "mmap", "arch", "oshelper", "realerror", "both", "nativeonly", "vettest", "vetwasip1"}, map[string]string{
		"tagged/a.go":   "package tagged\n\nfunc A() int { return 1 }\n",
		"tagged/bad.go": "//go:build bad\n\npackage tagged\n\nvar _ = nope\n",
		"taglim/a.go":   "package taglim\n\nfunc A() int { return 1 }\n",
		"taglim/lim.go": "//go:build lim\n\npackage taglim\n\nimport \"syscall\"\n\nvar _ = syscall.Mmap\n",
		"rng/r.go":      "package rng\n\nfunc R() (n int) {\n\tfor i := range 10 {\n\t\tn += i\n\t}\n\treturn n\n}\n",
		"alt.mod":       "module fx\n\ngo 1.21\n",
		"mid.mod":       "module fx\n\ngo 1.24\n",
		// P1 and P5 of review 3220, and a go vet finding sorted before a limit
		"limvet/limvet.go":                "package limvet\n\n" + checkMmapBody,
		"limvet/limvet_test.go":           "package limvet\n\n" + checkVetBody,
		"limext/limext.go":                "package limext\n\n" + checkMmapBody,
		"limext/limext_ext_linux_test.go": "package limext_test\n\nvar _ int = \"x\"\n",
		"avet/avet.go":                    "package avet\n\nfunc A() int { return 1 }\n",
		"avet/avet_test.go":               "package avet\n\n" + checkVetBody,
		// a real error in a dependency: its importer fails natively too, and is no line of its own
		"deperr/deperr.go":      "package deperr\n\nimport \"fx/deperr/inner\"\n\nvar Y = inner.X\n",
		"deperr/inner/inner.go": "package inner\n\nvar X int = \"x\"\n",
		// review 3229: a native syntax error hides a shared type error; a limit behind an error's line
		"synmask/a_linux.go": "package synmask\n\nfunc (\n",
		"synmask/b.go":       "package synmask\n\nvar _ int = \"x\"\n",
		// review round 3: a native-only load error ("[setup failed]") hides a shared type error
		"imp/a_linux.go":     "package imp\n\nimport _ \"nonexist.example/x\"\n",
		"imp/b.go":           "package imp\n\nvar _ int = \"x\"\n",
		"impstd/a_linux.go":  "package impstd\n\nimport _ \"nosuchstdpkg\"\n",
		"impstd/b.go":        "package impstd\n\nvar _ int = \"x\"\n",
		"cyc/a_linux.go":     "package cyc\n\nimport _ \"fx/cyc/inner\"\n",
		"cyc/b.go":           "package cyc\n\nvar _ int = \"x\"\n",
		"cyc/inner/inner.go": "package inner\n\nimport _ \"fx/cyc\"\n",
		// review round 4: go names a setup failure by the target, here dep, not by
		// dep/c, whose linux-only file does not load and whose shared type error
		// the native build never reaches
		"dep/a.go":            "package dep\n\nimport _ \"fx/dep/c\"\n",
		"dep/c/b.go":          "package c\n\nvar _ int = \"x\"\n",
		"dep/c/c_linux.go":    "package c\n\nimport _ \"nonexist.example/x\"\n",
		"deplim/a.go":         "package deplim\n\nimport _ \"fx/deplim/c\"\n",
		"deplim/c/c.go":       "package c\n\n" + checkMmapBody,
		"deplim/c/c_linux.go": "package c\n\nimport _ \"nonexist.example/x\"\n",
		// t does not load natively; u, which loads, reaches f too, so go compiled f
		"shr/t/t.go":       "package t\n\nimport _ \"fx/shr/f\"\n",
		"shr/t/t_linux.go": "package t\n\nimport _ \"nonexist.example/x\"\n",
		"shr/u/u.go":       "package u\n\nimport _ \"fx/shr/f\"\n",
		"shr/f/f.go":       "package f\n\n" + checkMmapBody,
		// f is reached natively only by t, which does not load, and for wasip1
		// only by u, which loads: the wasip1 package graph says go compiled f
		"tg/t/t.go":        "package t\n",
		"tg/t/t_linux.go":  "package t\n\nimport (\n\t_ \"fx/tg/f\"\n\t_ \"nonexist.example/x\"\n)\n",
		"tg/u/u.go":        "package u\n",
		"tg/u/u_wasip1.go": "package u\n\nimport _ \"fx/tg/f\"\n",
		"tg/f/f.go":        "package f\n\nvar _ int = \"x\"\n",
		// review round 4's probes: a native-only load error in an external test
		// (ext), beside a shared type error in the external test (ext2); a setup
		// failure in a package that does not import the limit's (unrel, unrel2)
		"ext/f.go":             "package ext\n\n" + checkMmapBody,
		"ext/x_linux_test.go":  "package ext_test\n\nimport _ \"nonexist.example/x\"\n",
		"ext2/f.go":            "package ext2\n\nfunc A() int { return 1 }\n",
		"ext2/x_test.go":       "package ext2_test\n\nvar _ int = \"x\"\n",
		"ext2/y_linux_test.go": "package ext2_test\n\nimport _ \"nonexist.example/x\"\n",
		"unrel/a/f.go":         "package a\n\n" + checkMmapBody,
		"unrel/a/a_linux.go":   "package a\n\nvar _ int = \"x\"\n",
		"unrel/c/c.go":         "package c\n",
		"unrel/c/c_linux.go":   "package c\n\nimport _ \"nonexist.example/x\"\n",
		"unrel2/a/f.go":        "package a\n\n" + checkMmapBody,
		"unrel2/c/c.go":        "package c\n",
		"unrel2/c/c_linux.go":  "package c\n\nimport _ \"nonexist.example/x\"\n",
		// hunt 11-26 C1: a limit on the line of a native error, and the two apart
		"sameline/f.go": "package sameline\n\nimport \"syscall\"\n\nfunc A() { _, _ = syscall.Mmap(0, 0, 0, 0, 0); var _ int = \"x\" }\n",
		"apart/f.go":    "package apart\n\nimport \"syscall\"\n\nfunc A() {\n\t_, _ = syscall.Mmap(0, 0, 0, 0, 0)\n\tvar _ int = \"x\"\n}\n",
		"firstmsg/f.go": "package firstmsg\n\nimport \"syscall\"\n\nfunc A() { m, err := syscall.Mmap(0, 0, 0, 0, 0) }\n\nfunc B() { _, _ = syscall.Mmap(0, 0, 0, 0, 0) }\n",
		// review round 5: natively go fails first in d, which c imports, so it
		// never compiles c, whose shared type error (or limit) it never reaches
		"bfdep/a.go":         "package bfdep\n\nimport _ \"fx/bfdep/c\"\n",
		"bfdep/c/c.go":       "package c\n\nimport _ \"fx/bfdep/d\"\n\nvar _ int = \"x\"\n",
		"bfdep/d/d.go":       "package d\n",
		"bfdep/d/d_linux.go": "package d\n\nvar _ int = \"x\"\n",
		"bfsyn/a.go":         "package bfsyn\n\nimport _ \"fx/bfsyn/c\"\n",
		"bfsyn/c/c.go":       "package c\n\nimport _ \"fx/bfsyn/d\"\n\nvar _ int = \"x\"\n",
		"bfsyn/d/d.go":       "package d\n",
		"bfsyn/d/d_linux.go": "package d\n\nfunc (\n",
		"bflim/a.go":         "package bflim\n\nimport _ \"fx/bflim/c\"\n",
		"bflim/c/c.go":       "package c\n\nimport _ \"fx/bflim/d\"\n\n" + checkMmapBody,
		"bflim/d/d.go":       "package d\n",
		"bflim/d/d_linux.go": "package d\n\nvar _ int = \"x\"\n",
		// review round 6: e's external (extu) or internal (intu) test file does
		// not load natively, so go ends e [setup failed], but it compiled plain
		// e for u, whose limit is judged; in extd plain e fails natively too,
		// so go never compiled u
		"extu/e/e.go":            "package e\n\nfunc A() {}\n",
		"extu/e/x_linux_test.go": "package e_test\n\nimport _ \"nonexist.example/x\"\n",
		"extu/u/u.go":            "package u\n\nimport _ \"fx/extu/e\"\n\n" + checkMmapBody,
		"intu/e/e.go":            "package e\n\nfunc A() {}\n",
		"intu/e/x_linux_test.go": "package e\n\nimport _ \"nonexist.example/x\"\n",
		"intu/u/u.go":            "package u\n\nimport _ \"fx/intu/e\"\n\n" + checkMmapBody,
		"extd/e/e.go":            "package e\n\nfunc A() {}\n",
		"extd/e/e_linux.go":      "package e\n\nvar _ int = \"x\"\n",
		"extd/e/x_linux_test.go": "package e_test\n\nimport _ \"nonexist.example/x\"\n",
		"extd/u/u.go":            "package u\n\nimport _ \"fx/extd/e\"\n\n" + checkMmapBody,
		// the same e under c, which no target names: only e's "# e" compile
		// block shows that go never compiled c
		"extn/e/e.go":            "package e\n\nfunc A() {}\n",
		"extn/e/e_linux.go":      "package e\n\nvar _ int = \"x\"\n",
		"extn/e/x_linux_test.go": "package e_test\n\nimport _ \"nonexist.example/x\"\n",
		"extn/c/c.go":            "package c\n\nimport _ \"fx/extn/e\"\n\n" + checkMmapBody,
		"extn/a/a.go":            "package a\n\nimport _ \"fx/extn/c\"\n",
	})
	cases := []struct {
		name string
		env  []string // set for this case only
		args []string
		rc   int
	}{
		{"clean", nil, []string{"./clean"}, 0},
		{"flock", nil, []string{"./flock"}, 0},
		{"mmap", nil, []string{"./mmap"}, 3},
		{"mmap-unsupported-ok", []string{"MANGOSIM_UNSUPPORTED_OK", "1"}, []string{"./mmap"}, 3},
		{"arch", nil, []string{"./arch"}, 3},
		{"oshelper", nil, []string{"./oshelper"}, 3},
		{"realerror", nil, []string{"./realerror"}, 1},
		{"both", nil, []string{"./both"}, 1},
		{"limit-and-error", nil, []string{"./mmap", "./realerror"}, 3},
		{"limit-and-vet-package", nil, []string{"./limvet"}, 3},
		{"limit-and-ext-test", nil, []string{"./limext"}, 3},
		{"vet-and-limit", nil, []string{"./avet", "./mmap"}, 3},
		{"dep-error", nil, []string{"./deperr"}, 1},
		{"native-stops-early", nil, []string{"./synmask"}, 2},
		{"native-setup-import", nil, []string{"./imp"}, 2},
		{"native-setup-std", nil, []string{"./impstd"}, 2},
		{"native-setup-cycle", nil, []string{"./cyc"}, 2},
		{"native-setup-dep", nil, []string{"./dep"}, 2},
		{"native-setup-dep-limit", nil, []string{"./deplim"}, 2},
		{"native-setup-shared", nil, []string{"./shr/t", "./shr/u"}, 3},
		{"native-setup-tagged", nil, []string{"./tg/t", "./tg/u"}, 2},
		{"native-setup-ext", nil, []string{"./ext"}, 2},
		{"native-setup-ext2", nil, []string{"./ext2"}, 2},
		{"native-setup-unrelated", nil, []string{"./unrel/a", "./unrel/c"}, 3},
		{"native-setup-unrelated-clean", nil, []string{"./unrel2/a", "./unrel2/c"}, 3},
		{"native-build-dep", nil, []string{"./bfdep"}, 2},
		{"native-build-dep-syntax", nil, []string{"./bfsyn"}, 2},
		{"native-build-dep-limit", nil, []string{"./bflim"}, 2},
		{"native-setup-ext-importer", nil, []string{"./extu/e", "./extu/u"}, 3},
		{"native-setup-ext-importer-rev", nil, []string{"./extu/u", "./extu/e"}, 3},
		{"native-setup-int-importer", nil, []string{"./intu/e", "./intu/u"}, 3},
		{"native-setup-ext-dep-fails", nil, []string{"./extd/e", "./extd/u"}, 2},
		{"native-setup-ext-dep-fails-below", nil, []string{"./extn/e", "./extn/a"}, 2},
		{"limit-behind-error-line", nil, []string{"./firstmsg"}, 3},
		{"limit-on-error-line", nil, []string{"./sameline"}, 3},
		{"limit-apart-from-error", nil, []string{"./apart"}, 3},
		{"pattern-not-found", nil, []string{"./nosuch"}, 1},
		{"pattern-and-clean", nil, []string{"./clean", "./nosuch"}, 1},
		{"pattern-and-limit", nil, []string{"./mmap", "./nosuch"}, 2},
		{"limit-and-native-only", nil, []string{"./mmap", "./nativeonly"}, 3},
		{"error-and-native-only", nil, []string{"./realerror", "./nativeonly"}, 1},
		{"vet-test", nil, []string{"./vettest"}, 1},
		{"vet-wasip1", nil, []string{"./vetwasip1"}, 1},
		{"tags-off", nil, []string{"./tagged", "./taglim"}, 0},
		{"tags-native", nil, []string{"-tags=bad", "./tagged"}, 1},
		{"tags-wasip1", nil, []string{"./taglim", "-tags", "lim"}, 3},
		{"tags-space", nil, []string{"-tags", "a b", "./clean"}, 2},
		{"modfile-tab", nil, []string{"-modfile", "a\tb", "./clean"}, 2},
		{"modfile-off", nil, []string{"./rng"}, 0},
		{"modfile", nil, []string{"-modfile=alt.mod", "./rng"}, 1},
		{"modfile-goflags", []string{"GOFLAGS", "-modfile=alt.mod"}, []string{"./rng"}, 1},
		{"modfile-over-goflags", []string{"GOFLAGS", "-modfile=mid.mod"}, []string{"./rng", "-modfile", "alt.mod"}, 1},
		{"modfile-over-goflags-ok", []string{"GOFLAGS", "-modfile=alt.mod"}, []string{"-modfile=mid.mod", "./rng"}, 0},
	}
	host := runtime.GOOS + "/" + runtime.GOARCH
	// $MOD stands for the module root in both of its forms: dir as t.TempDir
	// returned it (not clean under a TMPDIR containing "..") and its clean
	// form, which is the one go prints.
	lit := goldenCleanForms([][2]string{{dir, "$MOD"}, {host, "$HOST"}})
	got := map[string]string{}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			for i := 0; i < len(c.env); i += 2 {
				t.Setenv(c.env[i], c.env[i+1])
			}
			rc, so, se := checkRun(t, dir, c.args...)
			if strings.Contains(se, stdoverlay.UnknownVersionPhrase) {
				skipNoOverlayStderr(t, rc, se)
			}
			if rc != c.rc {
				t.Errorf("mangosim check %s: exit %d, want %d\nstdout:\n%s\nstderr:\n%s", strings.Join(c.args, " "), rc, c.rc, so, se)
			}
			out := fmt.Sprintf("exit %d\n--- stdout\n%s--- stderr\n%s", rc, so, se)
			got[c.name] = goldenReplaceAll(out, lit)
		})
	}
	gdir := filepath.Join(testWd, checkGoldenDir)
	if *updateGolden {
		os.RemoveAll(gdir)
		if err := os.MkdirAll(gdir, 0o755); err != nil {
			t.Fatal(err)
		}
		for k, v := range got {
			if err := os.WriteFile(filepath.Join(gdir, k), []byte(v), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return
	}
	for _, c := range cases {
		b, err := os.ReadFile(filepath.Join(gdir, c.name))
		if err != nil {
			t.Errorf("%s: %v (run with -update)", c.name, err)
			continue
		}
		if string(b) != got[c.name] {
			t.Errorf("%s: output differs from %s (run with -update):\n%s", c.name, checkGoldenDir, lineDiff(string(b), got[c.name]))
		}
	}
	files, _ := os.ReadDir(gdir)
	if len(files) != len(cases) {
		t.Errorf("%s has %d files, want one per case (%d): a stale golden", checkGoldenDir, len(files), len(cases))
	}
}

// TestCheckUsesEnvFlags: mangosim check -x prints, first, exactly what mangosim env
// prints for the same directory, and the same bytes in a shell that already
// evaluated mangosim env (whose exported GOFLAGS carries mangosim's own overlay
// flags): the wasip1 half builds with mangosim env's environment, and neither
// half takes the exported GOFLAGS as the caller's. The case fails to build
// for wasip1, so the native half's line is in the output too.
func TestCheckUsesEnvFlags(t *testing.T) {
	if testing.Short() {
		t.Skip("writes the standard library overlay")
	}
	checkOffline(t)
	dir := checkModule(t, []string{"mmap"}, nil)
	rc, envOut, se := runEnv(t, dir)
	if rc != 0 {
		skipNoOverlayStderr(t, rc, se)
	}
	rc, _, bare := checkRun(t, dir, "-x", "./mmap")
	if rc != 3 || !strings.HasPrefix(bare, envOut) {
		t.Fatalf("bare shell: exit %d; stderr does not start with mangosim env's output\nmangosim env:\n%s\nmangosim check -x stderr:\n%s", rc, envOut, bare)
	}
	vars := envVars(t, envOut)
	n := 0
	for _, l := range strings.Split(envOut, "\n") {
		if kv, ok := strings.CutPrefix(l, "export "); ok {
			k, _, _ := strings.Cut(kv, "=")
			t.Setenv(k, vars[k])
			n++
		}
	}
	if vars["GOFLAGS"] == "" || n == 0 {
		t.Fatalf("mangosim env exported no GOFLAGS:\n%s", envOut)
	}
	if _, again, _ := runEnv(t, dir); again != envOut {
		t.Fatalf("mangosim env differs in the evaluated shell:\n%s", lineDiff(envOut, again))
	}
	rc, _, evald := checkRun(t, dir, "-x", "./mmap")
	if rc != 3 || evald != bare {
		t.Errorf("evaluated shell: exit %d; mangosim check -x stderr differs from the bare shell's:\n%s", rc, lineDiff(bare, evald))
	}
}

// TestCheckModfileCompat: -modfile with a compat overlay, whose own modfile
// (made from the -modfile given) must stay in the wasip1 half. xsysmod's test
// imports x/sys/unix, which builds for wasip1 only through the overlay's
// replace directives, so a wasip1 half on alt.mod itself fails while the
// native half builds: 3 instead of 0. rng.go ranges over an int, which
// mid.mod's go 1.21 makes a compile error, so a half that took the caller's
// -modfile=mid.mod over the command line's alt.mod gives 1. The cells are
// {caller's GOFLAGS has -modfile: no, yes} with the compat overlay bringing a
// modfile and check -modfile given.
func TestCheckModfileCompat(t *testing.T) {
	if testing.Short() {
		t.Skip("writes the standard library overlay")
	}
	checkOffline(t)
	ver := xsysEnvVersion(t)
	dir := xsysFixture(t, t.TempDir(), "m", ver)
	gm, err := os.ReadFile(filepath.Join(dir, "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"rng.go":  "package xsysmod\n\nfunc R() (n int) {\n\tfor i := range 10 {\n\t\tn += i\n\t}\n\treturn n\n}\n",
		"alt.mod": string(gm),
		"mid.mod": strings.Replace(string(gm), "\ngo 1.24\n", "\ngo 1.21\n", 1),
	}
	if files["mid.mod"] == files["alt.mod"] {
		t.Fatalf("go.mod has no go 1.24 line to change:\n%s", gm)
	}
	for name, s := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		name    string
		goflags string // the caller's GOFLAGS; the fixture has no go.sum
		rc      int
	}{
		{"caller-none", "-mod=mod", 0},
		{"caller-modfile", "-mod=mod -modfile=mid.mod", 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("GOFLAGS", c.goflags)
			rc, so, se := checkRun(t, dir, "-x", "-modfile=alt.mod", ".")
			if strings.Contains(se, stdoverlay.UnknownVersionPhrase) {
				skipNoOverlayStderr(t, rc, se)
			}
			if rc != c.rc || !regexp.MustCompile(`(?m)^export GOFLAGS='[^']*-modfile=\S*/compat-[0-9a-f]+/mangosim\.mod `).MatchString(se) {
				t.Errorf("GOFLAGS=%q mangosim check -modfile=alt.mod: exit %d, want %d, and the compat overlay's -modfile in the wasip1 half\nstdout:\n%s\nstderr:\n%s", c.goflags, rc, c.rc, so, se)
			}
		})
	}
}

// TestCheckNativeEnv: the go command of the native half really runs with the
// host's GOOS and GOARCH and GOFLAGS = the caller's own flags plus -modfile
// and -tags, never mangosim's -overlay, -trimpath or compat flags, both in a bare
// shell and in one that evaluated mangosim env (whose GOFLAGS is mangosim's); and
// -x prints exactly that environment and command. A logging wrapper stands in
// for the go tool of the plan and execs the real one, so the test reads what
// the process got, not what was planned.
func TestCheckNativeEnv(t *testing.T) {
	if testing.Short() {
		t.Skip("writes the standard library overlay")
	}
	checkOffline(t)
	dir := checkModule(t, []string{"mmap"}, map[string]string{"alt.mod": "module fx\n\ngo 1.24\n"})
	const user = "-buildvcs=false"
	const want = user + " -modfile=alt.mod -tags=t1,t2"
	t.Setenv("GOFLAGS", user)
	check := func(t *testing.T) {
		t.Helper()
		t.Chdir(dir)
		f, ok := parseCheck([]string{"-x", "-tags=t1,t2", "./mmap", "-modfile=alt.mod"}, io.Discard)
		if !ok {
			t.Fatal("parseCheck refused the flags")
		}
		p, err := planCheck(f)
		if err != nil {
			skipNoOverlay(t, err)
		}
		goBin, err := exec.LookPath(p.env.goCmd)
		if err != nil {
			t.Fatal(err)
		}
		tmp := t.TempDir()
		logf, wrap := filepath.Join(tmp, "go.log"), filepath.Join(tmp, "go")
		script := "#!/bin/sh\nprintf '%s\\t%s\\t%s\\t%s\\n' \"$GOOS\" \"$GOARCH\" \"$GOFLAGS\" \"$*\" >> " + shellQuote(logf) + "\nexec " + shellQuote(goBin) + " \"$@\"\n"
		if err := os.WriteFile(wrap, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		if found, err := exec.LookPath(wrap); err != nil || found != wrap || goBin == wrap {
			t.Fatalf("the wrapper %s is not what runs (found %q, %v; real go %s)", wrap, found, err, goBin)
		}
		p.env.goCmd = wrap
		var se bytes.Buffer
		r := runCheck(context.Background(), p, &se)
		if rc := checkExit(r); rc != 3 {
			t.Fatalf("exit %d, want 3 (mmap is a limit)\n%s", rc, se.String())
		}
		b, err := os.ReadFile(logf)
		if err != nil {
			t.Fatalf("the wrapper never ran: %v", err)
		}
		var native [][]string
		for _, l := range strings.Split(strings.TrimSuffix(string(b), "\n"), "\n") {
			if c := strings.Split(l, "\t"); len(c) == 4 && c[0] == runtime.GOOS && c[1] == runtime.GOARCH {
				native = append(native, c)
			}
		}
		args := "test -c -o " + os.DevNull + " ./mmap"
		if len(native) != 1 || native[0][2] != want || native[0][3] != args {
			t.Fatalf("native go commands %q, want one with GOFLAGS %q and args %q; all:\n%s", native, want, args, b)
		}
		x := fmt.Sprintf("# on failure: the diagnosis, then the native half: GOOS=%s GOARCH=%s GOFLAGS=%s %s %s\n", runtime.GOOS, runtime.GOARCH, shellQuote(native[0][2]), wrap, args)
		if !strings.Contains(se.String(), x) {
			t.Errorf("-x does not print the native half as it ran:\nwant %q\nstderr:\n%s", x, se.String())
		}
	}
	t.Run("bare", check)
	rc, envOut, se := runEnv(t, dir)
	if rc != 0 {
		skipNoOverlayStderr(t, rc, se)
	}
	vars := envVars(t, envOut)
	if !strings.Contains(vars["GOFLAGS"], "-overlay=") {
		t.Fatalf("mangosim env exported no -overlay in GOFLAGS:\n%s", envOut)
	}
	for k, v := range vars {
		if strings.Contains(envOut, "export "+k+"=") {
			t.Setenv(k, v)
		}
	}
	t.Run("evaluated", check)
}

// TestCheckPlanKeepsGoflagsValues: a -modfile value holding a Unicode space
// the go command does not split at, given with -tags, reaches both halves'
// GOFLAGS as one flag, and the real go command reads it (go list -m with
// that GOFLAGS prints the alternate go.mod's module path).
func TestCheckPlanKeepsGoflagsValues(t *testing.T) {
	if testing.Short() {
		t.Skip("writes the standard library overlay")
	}
	checkOffline(t)
	t.Setenv("GOFLAGS", "")
	for _, r := range []rune{'\v', '\f', '\u0085', ' '} {
		mod := "alt" + string(r) + "x.mod"
		dir := checkModule(t, nil, map[string]string{mod: "module altfx\n\ngo 1.24\n"})
		t.Chdir(dir)
		f, ok := parseCheck([]string{"-modfile=" + mod, "-tags=foo", "."}, io.Discard)
		if !ok {
			t.Fatalf("U+%04X: parseCheck refused -modfile=%q", r, mod)
		}
		p, err := planCheck(f)
		if err != nil {
			skipNoOverlay(t, err)
		}
		if got := goflags.Fields(p.native); len(got) != 2 || got[0] != "-modfile="+mod || got[1] != "-tags=foo" {
			t.Errorf("U+%04X: native GOFLAGS %q", r, p.native)
		}
		for _, kv := range p.env.kvs {
			if g, ok := strings.CutPrefix(kv, "GOFLAGS="); ok {
				for _, fl := range goflags.Fields(g) {
					if !strings.HasPrefix(fl, "-") {
						t.Errorf("U+%04X: guest GOFLAGS %q has the non-flag %q", r, g, fl)
					}
				}
			}
		}
		cmd := exec.Command(p.env.goCmd, "list", "-m")
		cmd.Env = append(os.Environ(), "GOFLAGS="+p.native)
		if out, err := cmd.CombinedOutput(); err != nil || strings.TrimSpace(string(out)) != "altfx" {
			t.Errorf("U+%04X: GOFLAGS=%q go list -m: %v\n%s", r, p.native, err, out)
		}
	}
}
