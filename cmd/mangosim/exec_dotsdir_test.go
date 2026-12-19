package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"go.escoza.com/mangosim/host"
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

// dotsWd is root/dir and its spelling through root/sub/.. (root/sub is
// made): one directory, the second the way a shell whose TMPDIR has a ".."
// spells a t.TempDir() under it. Joined by hand: filepath.Join would clean
// the ".." away.
func dotsWd(t *testing.T, root string) (dir, dotted string) {
	t.Helper()
	if err := os.Mkdir(filepath.Join(root, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	dir = filepath.Join(root, "dir")
	dotted = filepath.Join(root, "sub") + string(filepath.Separator) + ".." + string(filepath.Separator) + "dir"
	if dotted == dir {
		t.Fatalf("fixture %q has no \"..\"", dotted)
	}
	return dir, dotted
}

// TestResolveExecMountZoneDotsWd: a -trimpath trace recorded before the
// header's pkg_rel (its package is the one the replay runs in), resolved from
// that package's directory spelled through ".." with the recorded directory
// gone. The mount of a -trimpath trace is path-independent (every file is
// under guest_dir), so the working directory's snapshot matches the recorded
// sha, and that directory is what resolveExecMountZone returns: cleaned of
// "..", as execPrepare cleans the one mangosim exec records. Until it was,
// the ".." spelling itself came back, and the shrink's replay line (the next
// test) printed its cd.
func TestResolveExecMountZoneDotsWd(t *testing.T) {
	root := filepath.Clean(t.TempDir())
	pkg, dotted := dotsWd(t, root)
	envWrite(t, pkg, "go.mod", "module example.com/dots\n\ngo 1.24\n")
	envWrite(t, pkg, "dots_test.go", "package dots\n\nimport \"testing\"\n\n// TestPass passes.\nfunc TestPass(t *testing.T) {}\n")
	mount, err := snapshotDir(pkg, execVirtualDir, false, pkg, "", "")
	if err != nil {
		t.Fatal(err)
	}
	trace := filepath.Join(root, "trace.txt")
	if err := os.WriteFile(trace, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	// The header as a mangosim before pkg_rel wrote it: the recorded
	// directory is gone.
	h := host.Header{Exec: map[string]string{"dir": filepath.Join(root, "gone"), "guest_dir": execVirtualDir, "mount_sha256": mount.sha}}
	t.Chdir(dotted) // sets PWD to the ".." spelling (TestExecDotsDir)
	dir, _, _, err := resolveExecMountZone(trace, h, func(string) string { return "" }, "", "")
	if err != nil {
		t.Fatalf("resolveExecMountZone from %s: %v", dotted, err)
	}
	if dir != pkg {
		t.Errorf("dir = %q, want the package directory cleaned of \"..\", %q", dir, pkg)
	}
}

// TestShrinkLegacyDotsWd: mangosim shrink -exec of such a trace, the user's
// path: the shrink runs, and its replay line's cd is the clean directory, the
// one mangosim exec's report records (TestExecDotsDir). Until the
// working-directory candidate was cleaned the line read cd '<...>/sub/../dir'.
func TestShrinkLegacyDotsWd(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a test binary and runs the shrink")
	}
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go")
	}
	root := filepath.Clean(t.TempDir())
	rec, out := filepath.Join(root, "rec"), filepath.Join(root, "out")
	// The shrinkkey fixture in a module of its own, built with -trimpath.
	envWrite(t, rec, "go.mod", "module example.com/legacy\n\ngo 1.24\n")
	a, err := os.ReadFile(filepath.Join(testWd, shrinkkeyDir, "a_test.go"))
	if err != nil {
		t.Fatal(err)
	}
	envWrite(t, rec, "a_test.go", string(a))
	wasm := buildTestWasm(t, rec, "-trimpath")
	// Recorded as shrinkkeySeed records it: TestTwoErrors under
	// MANGOSIM_FAULTS=disk; a fault-fail seed with two or more faults.
	t.Run("record", func(t *testing.T) {
		t.Chdir(rec)
		env := map[string]string{"MANGOSIM_FAULTS": "disk", "MANGOSIM_SEEDS": "1:8", "MANGOSIM_J": "4", "MANGOSIM_OUT": out}
		var so, se bytes.Buffer
		rc := execMain([]string{wasm, "-test.paniconexit0", "-test.timeout=10m0s", "-test.run=^TestTwoErrors$"}, func(k string) string { return env[k] }, &so, &se)
		if rc != 1 {
			t.Fatalf("recording: exit %d, want 1 (a failing run)\nstdout:\n%s\nstderr:\n%s", rc, so.String(), se.String())
		}
	})
	rb, err := os.ReadFile(filepath.Join(execPkgOut(t, out, rec), "report.json"))
	if err != nil {
		t.Fatal(err)
	}
	var rep execReport
	if err := json.Unmarshal(rb, &rep); err != nil {
		t.Fatal(err)
	}
	tt := testByName(&rep, "TestTwoErrors")
	if tt == nil {
		t.Fatalf("no TestTwoErrors record\n%s", rb)
	}
	var seed *execRecord
	for i := range tt.Seeds {
		if s := &tt.Seeds[i]; s.Class == clsFaultFail && s.FaultsInjected >= 2 {
			seed = s
			break
		}
	}
	if seed == nil {
		t.Fatalf("no fault-fail seed with 2+ faults in 1:8\n%s", rb)
	}
	// Its trace as a mangosim before pkg_rel and the module mount wrote it:
	// pkg, pkg_rel and mount dropped, and mount_sha256 re-pinned to the
	// package snapshot at the virtual package directory - what that mangosim
	// recorded of a -trimpath run. The rest of the header and the body are
	// as recorded.
	raw, err := os.ReadFile(seed.Trace)
	if err != nil {
		t.Fatal(err)
	}
	h, body, err := host.ReadTraceFile(raw, host.TraceForRerun)
	if err != nil {
		t.Fatal(err)
	}
	if h.Exec["pkg_rel"] == "" || h.Exec["guest_dir"] == "" {
		t.Fatalf("the recorded header has pkg_rel %q, guest_dir %q; want a -trimpath trace with a module-relative path", h.Exec["pkg_rel"], h.Exec["guest_dir"])
	}
	delete(h.Exec, "pkg")
	delete(h.Exec, "pkg_rel")
	delete(h.Exec, "mount")
	h.Exec["guest_dir"] = execVirtualDir // where that mangosim put a -trimpath package
	// The recorded directory is gone; the package is root/dir, reached as
	// root/sub/../dir: the working directory is the one candidate left.
	pkg, dotted := dotsWd(t, root)
	if err := os.Rename(rec, pkg); err != nil {
		t.Fatal(err)
	}
	pkgMount, err := snapshotDir(pkg, execVirtualDir, false, pkg, h.Exec["zoneinfo_src"], h.Exec["zoneinfo_guest"])
	if err != nil {
		t.Fatal(err)
	}
	h.Exec["mount_sha256"] = pkgMount.sha
	legacy := filepath.Join(root, "legacy", "trace.txt")
	envWrite(t, filepath.Dir(legacy), filepath.Base(legacy), string(h.Marshal(body)))
	t.Run("shrink", func(t *testing.T) {
		t.Chdir(dotted)
		plan := filepath.Join(root, "shrunk.json")
		var so, se bytes.Buffer
		if rc := shrinkExecCmd([]string{legacy, "-o", plan, "-q"}, &so, &se); rc != 0 {
			t.Fatalf("shrink: exit %d, want 0\nstdout:\n%s\nstderr:\n%s", rc, so.String(), se.String())
		}
		if line := "cd " + shellQuote(pkg) + " && "; !strings.Contains(so.String(), line) {
			t.Errorf("the replay line's cd is not %s:\n%s", shellQuote(pkg), so.String())
		}
	})
}
