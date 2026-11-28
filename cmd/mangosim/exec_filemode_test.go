package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// filemodeDir is the fixture of TestExecFileMode, a module of its own (so
// a copy of it builds on its own): a package whose test stats its data.txt
// by a relative path.
const filemodeDir = "testdata/exec/filemode"

// filemodeMark begins the line the fixture's test prints for the mode it
// saw (modeMark in testdata/exec/filemode/filemode_test.go).
const filemodeMark = "FILEMODE "

// filemodeSnapshotMode is the mode mangosim exec's package snapshot gives a
// file: no permission bits (docs/exec.md, "File modes").
const filemodeSnapshotMode = "-rw-------"

// filemodeHostMode is the mode TestExecFileMode gives the copy's data.txt
// before it runs the fixture: every permission bit the snapshot drops.
const filemodeHostMode = "-rwxr-xr-x"

// TestExecFileMode: under mangosim exec a package file reports -rw-------
// on every seed, whatever its mode on the host (docs/exec.md, "File
// modes"). The fixture is copied to a temporary directory and the copy's
// data.txt gets 0o755. Two controls run before the exec run: os.Stat on
// the host copy reports -rwxr-xr-x, and the fixture run natively in the
// copy reports the same mode and fails on it (the fixture reads the file
// it is given, and its verdict follows the mode). Under exec the fixture
// must pass on all three seeds, and the mode line exec prints must read
// -rw-------. exec prints one seed's output per test, so what the other
// two seeds saw shows in the fixture's own verdict alone.
func TestExecFileMode(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go")
	}
	pkg := copyDir(t, filepath.Join(testWd, filemodeDir))
	data := filepath.Join(pkg, "data.txt")
	if err := os.Chmod(data, 0o755); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(data)
	if err != nil {
		t.Fatal(err)
	}
	if err := filemodeVerdict([]string{fi.Mode().String()}, filemodeHostMode); err != nil {
		t.Fatalf("os.Stat %s: %v (after chmod 0o755)", data, err)
	}
	nat, natErr := goIn(pkg, "test", "-count=1", "-run=^TestFileMode$", ".")
	natModes := filemodeModes(string(nat))
	if natErr == nil || filemodeVerdict(natModes, filemodeHostMode) != nil {
		t.Fatalf("run natively in the copy, the fixture reports %q and exits with %v; want %q on its mode line and a failing exit:\n%s", natModes, natErr, []string{filemodeHostMode}, nat)
	}
	wasm := buildTestWasm(t, pkg)
	r := pathExec(t, pkg, wasm)
	if ts := r.rep.Tests; len(ts) != 1 || ts[0].Name != "TestFileMode" || len(ts[0].Seeds) != 3 {
		var got []string
		for _, tt := range ts {
			got = append(got, fmt.Sprintf("%s x%d (%s)", tt.Name, len(tt.Seeds), tt.Rollup))
		}
		t.Fatalf("under mangosim exec the report holds %s; want TestFileMode alone on seeds 1:3\nstdout:\n%s\nstderr:\n%s", strings.Join(got, ", "), r.stdout, r.stderr)
	}
	for _, s := range r.rep.Tests[0].Seeds {
		if s.Class != clsPass {
			t.Errorf("under mangosim exec, seed %d: %s (%s)", s.Seed, s.Class, s.Reason)
		}
	}
	if err := filemodeVerdict(filemodeModes(r.stdout), filemodeSnapshotMode); err != nil {
		t.Errorf("under mangosim exec, %v\nstdout:\n%s\nstderr:\n%s", err, r.stdout, r.stderr)
	}
}

// filemodeModes returns what follows filemodeMark on every line of out
// that begins with it: the rest of the line, whole. It reads no file (no
// path can be a directory), trims nothing and matches nothing short of the
// whole mark. A line with anything else on it (a carriage return, a blank,
// a comment, a second word) gives a mode that equals no mode string; an
// empty, indented or otherwise marked line gives none.
func filemodeModes(out string) []string {
	var modes []string
	for _, l := range strings.Split(out, "\n") {
		if m, ok := strings.CutPrefix(l, filemodeMark); ok {
			modes = append(modes, m)
		}
	}
	return modes
}

// filemodeVerdict is nil when modes holds at least one mode and every one
// is want; else an error that says which is not so.
func filemodeVerdict(modes []string, want string) error {
	if len(modes) == 0 {
		return errors.New("no mode line in the output")
	}
	for _, m := range modes {
		if m != want {
			return fmt.Errorf("mode lines %q, want %q on every line", modes, want)
		}
	}
	return nil
}

// TestFilemodeLines: what the two above make of a run's output. out is the
// fixture test's output as go test or mangosim exec prints it, modes what
// filemodeModes reads in it, and ok whether filemodeVerdict then finds
// -rw------- on every mode line. The first three rows are at equality; the
// next three are the other side of it; the rest are the malformed shapes of
// a line.
func TestFilemodeLines(t *testing.T) {
	for _, c := range []struct {
		name  string
		out   string
		modes []string
		ok    bool
	}{
		{"one line", "FILEMODE -rw-------\n", []string{"-rw-------"}, true},
		{"among the test's own lines", "=== RUN   TestFileMode\nFILEMODE -rw-------\n--- PASS: TestFileMode (0.00s)\n", []string{"-rw-------"}, true},
		{"twice", "FILEMODE -rw-------\nFILEMODE -rw-------\n", []string{"-rw-------", "-rw-------"}, true},
		{"the host's mode", "FILEMODE -rwxr-xr-x\n", []string{"-rwxr-xr-x"}, false},
		{"a bad line first", "FILEMODE -rwxr-xr-x\nFILEMODE -rw-------\n", []string{"-rwxr-xr-x", "-rw-------"}, false},
		{"a bad line last", "FILEMODE -rw-------\nFILEMODE -rwxr-xr-x\n", []string{"-rw-------", "-rwxr-xr-x"}, false},
		{"CRLF", "FILEMODE -rw-------\r\n", []string{"-rw-------\r"}, false},
		{"a trailing space", "FILEMODE -rw------- \n", []string{"-rw------- "}, false},
		{"a trailing comment", "FILEMODE -rw------- # regular\n", []string{"-rw------- # regular"}, false},
		{"two words", "FILEMODE -rw------- -rwxr-xr-x\n", []string{"-rw------- -rwxr-xr-x"}, false},
		{"no text after the mark", "FILEMODE \n", []string{""}, false},
		{"an empty line", "\n\n", nil, false},
		{"no output", "", nil, false},
		{"indented", " FILEMODE -rw-------\n", nil, false},
		{"a prefix of the mark", "FILEMOD -rw-------\nFILE -rw-------\n", nil, false},
		{"an extension of the mark", "FILEMODES -rw-------\nFILEMODE-X -rw-------\n", nil, false},
		{"another case", "filemode -rw-------\n", nil, false},
	} {
		got := filemodeModes(c.out)
		err := filemodeVerdict(got, filemodeSnapshotMode)
		if !slices.Equal(got, c.modes) || (err == nil) != c.ok {
			t.Errorf("%s: filemodeModes = %q (want %q), filemodeVerdict = %v (want ok %t)", c.name, got, c.modes, err, c.ok)
		}
	}
}
