package main

// Regression tests from the 2026-11-03 bug hunt of mangosim exec's test
// selection and mount (BH1, BH8, BH9). Each failed at origin/main 98c2d1f.

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const (
	skipflagDir = "testdata/exec/skipflag"
	symlinkDir  = "testdata/exec/symlink"
)

// BH1: go test -skip=TestB: -test.list ignores -test.skip, so mangosim exec
// listed TestB, ran it alone with -test.skip=TestB, got "no tests to run" and
// called it inconclusive (exit 3) where go test is ok. A test that the user's
// -test.skip excludes is not run at all; a skip pattern with a subtest part
// still runs the test (the guest skips the subtests), as go test does.
func TestExecSkipFlag(t *testing.T) {
	wasm := buildTestWasm(t, skipflagDir)
	for _, c := range []struct {
		name  string
		args  []string
		tests []string
	}{
		{"one", []string{"-test.run=^Test[AB]$", "-test.skip=TestB"}, []string{"TestA"}},
		{"alternation", []string{"-test.skip=^TestA$|B"}, []string{"TestC"}},
		{"subtest part", []string{"-test.skip=TestC/x"}, []string{"TestA", "TestB", "TestC"}},
		{"all", []string{"-test.skip=."}, nil},
		{"separate value", []string{"-test.skip", "TestB"}, []string{"TestA", "TestC"}},
		{"last wins", []string{"-test.skip=TestA", "-test.skip=TestB"}, []string{"TestA", "TestC"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			rc, out, rep := runExec(t, skipflagDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:1"}, c.args...)
			var got []string
			for _, tt := range rep.Tests {
				got = append(got, tt.Name)
				if tt.Rollup != rollStablePass {
					t.Errorf("%s %s (%s), want stable-pass", tt.Name, tt.Rollup, tt.Reason)
				}
			}
			if rc != 0 || strings.Join(got, ",") != strings.Join(c.tests, ",") {
				t.Errorf("%v: exit %d, tests %v; want exit 0, tests %v\n%s", c.args, rc, got, c.tests, out)
			}
		})
	}
	// The subtest part reaches the guest: TestC/x is skipped, TestC/y runs.
	_, out, _ := runExec(t, skipflagDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:1"}, "-test.run=^TestC$", "-test.skip=TestC/x", "-test.v=true")
	if strings.Contains(out, "TestC/x") || !strings.Contains(out, "--- PASS: TestC/y") {
		t.Errorf("-test.skip=TestC/x: want TestC/y run and TestC/x not:\n%s", out)
	}
}

func TestSkipExcludes(t *testing.T) {
	for _, c := range []struct {
		skip, name string
		want       bool
	}{
		{"TestB", "TestB", true},
		{"TestB", "TestBar", true}, // unanchored, as the testing package matches
		{"TestB", "TestA", false},
		{"^TestB$", "TestBar", false},
		{"TestA|TestB", "TestB", true},
		{"TestB/x", "TestB", false},       // only subtests
		{"TestB/x|TestB", "TestB", false}, // the first matching alternative decides, as in testing
		{"TestB|TestB/x", "TestB", true},
		{"Test[/]B", "Test/B", true}, // "/" in brackets does not split
		{"(TestA|TestB)", "TestB", true},
		{"Test B", "Test_B", true}, // spaces are rewritten to "_"
		{"[", "TestB", false},      // invalid: never excludes (the guest reports it)
		{"", "TestB", false},
	} {
		if got := skipExcludes(c.skip, c.name); got != c.want {
			t.Errorf("skipExcludes(%q, %q) = %v, want %v", c.skip, c.name, got, c.want)
		}
	}
}

// BH8: a $ZONEINFO that does not name a readable file from the package
// directory (a stale path, or one relative to where the user ran go test:
// go test runs mangosim exec in the package directory) mounted no time zone
// database at all, though $GOROOT's is there; natively time.LoadLocation
// falls back to it. mangosim exec falls back too, with a warning.
func TestExecZoneinfoFallback(t *testing.T) {
	out, err := exec.Command("go", "env", "GOROOT").Output()
	if err != nil {
		t.Fatal(err)
	}
	goroot := strings.TrimSpace(string(out))
	if !regularFile(filepath.Join(goroot, "lib", "time", "zoneinfo.zip")) {
		t.Skip("no GOROOT zoneinfo.zip")
	}
	wasm := buildTestWasm(t, tzDir)
	for _, z := range []string{filepath.Join(filepath.Base(moduleRoot()), "zoneinfo.zip"), filepath.Join(t.TempDir(), "missing.zip"), t.TempDir()} {
		rc, so, se := execMainIn(t, tzDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:1", "MANGOSIM_OUT": t.TempDir(), "GOROOT": goroot, "ZONEINFO": z}, "-test.run=^TestZone$")
		if rc != 0 {
			t.Errorf("ZONEINFO=%s: exit %d, want 0: GOROOT's zoneinfo.zip exists (go test passes natively)\n%s", z, rc, so)
		}
		if !strings.Contains(se, "mangosim exec: warning: ZONEINFO=") || !strings.Contains(se, "$GOROOT/lib/time/zoneinfo.zip") {
			t.Errorf("ZONEINFO=%s: no fallback warning in stderr:\n%s", z, se)
		}
	}
	// No database anywhere: still none (and the test fails as before), with
	// the warning saying so.
	rc, so, se := execMainIn(t, tzDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:1", "MANGOSIM_OUT": t.TempDir(), "GOROOT": t.TempDir(), "ZONEINFO": "nosuch.zip"}, "-test.run=^TestZone$")
	if rc != 1 || !strings.Contains(se, "no time zone database is mounted") {
		t.Errorf("no database: exit %d, want 1 with a warning\nstdout: %s\nstderr: %s", rc, so, se)
	}
}

// BH9: snapshotDir skipped every non-regular entry, so a fixture reached
// through a symlink was missing on the simulated disk, silently. Symlinks
// inside the tree being copied are followed (files and directories); one
// that leads outside it (outside the module root, for a module mount), is
// broken, or loops is skipped with a warning naming the package under test.
// The fixture's escape.txt pointed at a sibling package of the checkout, so
// under the module mount it is inside the tree and is copied; its broken and
// looping links are still skipped and warned about.
func TestExecSymlinkFixture(t *testing.T) {
	for _, l := range []string{"link.txt", "dirlink", "loop", "escape.txt", "broken.txt"} {
		if fi, err := os.Lstat(filepath.Join(testWd, symlinkDir, "testdata", l)); err != nil || fi.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("fixture testdata/%s is not a symlink (%v): a checkout without symlinks", l, err)
		}
	}
	nat := exec.Command("go", "test", "-count=1", "-run=^TestReadLink$", ".")
	nat.Dir = filepath.Join(testWd, symlinkDir)
	nat.Env = append(os.Environ(), "GOOS=", "GOARCH=")
	if b, err := nat.CombinedOutput(); err != nil {
		t.Fatalf("native go test fails too: %v\n%s", err, b)
	}
	wasm := buildTestWasm(t, symlinkDir)
	rc, so, se := execMainIn(t, symlinkDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:1", "MANGOSIM_OUT": t.TempDir()})
	if rc != 0 {
		t.Errorf("exit %d, want 0 (native go test passes)\n%s", rc, so)
	}
	for _, w := range []string{
		"testdata/loop -> ", "loops back",
		"testdata/broken.txt", "broken",
	} {
		if !strings.Contains(se, w) {
			t.Errorf("stderr has no %q:\n%s", w, se)
		}
	}
	if n := strings.Count(se, "mangosim exec: warning: skipped symlink"); n != 2 {
		t.Errorf("%d skipped-symlink warnings, want 2 (loop, broken):\n%s", n, se)
	}
}
