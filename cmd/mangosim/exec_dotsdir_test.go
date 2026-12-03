package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestExecDotsDir: mangosim exec runs in a package directory whose path goes
// through "..", as one under a t.TempDir() does whenever TMPDIR has one
// (os.MkdirTemp joins its directory and the name by concatenation, and
// t.Chdir sets PWD to that spelling, which os.Getwd returns in place of the
// kernel's). The disk model refuses a ".." component, so until execPrepare
// cleaned the directory every seed of every test died before it ran with
// "host: preload <dir>/<file>: disk errno 63" (five cmd/mangosim tests under
// a dispatch TMPDIR spelled <scratch>/gosim2/../tmp). The guest sees the clean
// path: its PWD, the mount and the report's dir are the directory's own, with
// no ".." in them.
func TestExecDotsDir(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a test binary")
	}
	// root/sub/.. is root, spelled with a "..".
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", filepath.Join(root, "sub")+string(filepath.Separator)+"..")
	t.Setenv("GOTMPDIR", "") // t.TempDir goes under GOTMPDIR when it is set; "" sends it to TMPDIR
	// A subtest: t.TempDir's parent is made once per test, under the TMPDIR
	// of that moment (the parent's was made before TMPDIR changed).
	t.Run("exec", func(t *testing.T) {
		tmp := t.TempDir()
		if !strings.Contains(tmp, string(filepath.Separator)+".."+string(filepath.Separator)) {
			t.Fatalf("t.TempDir() = %q under TMPDIR %q, want a path through \"..\"", tmp, os.Getenv("TMPDIR"))
		}
		// Joined by hand: filepath.Join would clean the ".." away.
		dir := tmp + string(filepath.Separator) + "dots"
		clean := filepath.Clean(dir)
		if dir == clean {
			t.Fatalf("fixture %q has no \"..\"", dir)
		}
		envWrite(t, dir, "go.mod", "module example.com/dots\n\ngo 1.24\n")
		envWrite(t, dir, "dots_test.go", "package dots\n\nimport (\n\t\"fmt\"\n\t\"os\"\n\t\"testing\"\n)\n\n// TestPWD prints the directory the guest runs in.\nfunc TestPWD(t *testing.T) { fmt.Println(\"guestpwd\", os.Getenv(\"PWD\")) }\n")
		wasm := buildTestWasm(t, dir)
		out := filepath.Join(root, "out")
		t.Chdir(dir) // sets PWD to the ".." spelling, as the tests under dispatch had it
		var so, se bytes.Buffer
		env := map[string]string{"MANGOSIM_OUT": out, "MANGOSIM_SEEDS": "1:2", "MANGOSIM_J": "2", "MANGOSIM_TIMEOUT": "3s"}
		rc := execMain([]string{wasm, "-test.paniconexit0", "-test.timeout=10m0s", "-test.v"}, func(k string) string { return env[k] }, &so, &se)
		if rc != 0 || !strings.Contains(so.String(), "stable-pass") {
			t.Errorf("exit %d, want 0 and a passing run\nstdout:\n%s\nstderr:\n%s", rc, so.String(), se.String())
		}
		// The guest's PWD is the clean path, where the mount put the package.
		if !strings.Contains(so.String(), "guestpwd "+clean+"\n") {
			t.Errorf("the guest's PWD is not %s:\n%s", clean, so.String())
		}
		// So is the directory the report records (the replay lines' cd).
		var rep execReport
		if b, err := os.ReadFile(filepath.Join(execPkgOut(t, out, dir), "report.json")); err != nil {
			t.Fatal(err)
		} else if err := json.Unmarshal(b, &rep); err != nil {
			t.Fatal(err)
		}
		if rep.Dir != clean {
			t.Errorf("report dir %q, want %q", rep.Dir, clean)
		}
	})
}
