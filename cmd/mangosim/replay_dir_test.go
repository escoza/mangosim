package main

// The package directory by name: `mangosim replay -dir` and `mangosim shrink
// -exec -dir` mount the directory given, so an exec trace or a report bundle
// replays from any working directory (plan PR 3, item 2). Given, the directory
// is the only candidate and its mount sha256 still decides: a wrong or missing
// one is refused (exit 2), never replaced by the recorded directory or the
// checkout.

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"go.escoza.com/mangosim/host"
)

// TestReplayDirFlag records an exec trace, copies its package directory to
// another path, and replays the trace from an empty working directory with
// -dir naming the copy. The recorded directory is gone, so -dir is the only
// way to find the package: without it the replay is refused (exit 2), and
// with it the replay prints the identical-trace line and the recorded exit
// code. On origin/main the flag does not exist (exit 2, "flag provided but
// not defined").
func TestReplayDirFlag(t *testing.T) {
	dir, trace, h, _ := recordExecHostFixture(t)
	pkg := copyDir(t, dir)
	t.Chdir(t.TempDir()) // an empty working directory, outside any module
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(h.Exec["dir"]); err == nil {
		t.Fatalf("the recorded package directory %s still exists", h.Exec["dir"])
	}

	// Control: without -dir there is no package directory to mount.
	rc, so, se := runReplay(trace)
	if rc != 2 || so != "" || !strings.Contains(se, "not in the current checkout") {
		t.Fatalf("control replay without -dir: rc=%d\nstdout=%q\nstderr=%q", rc, so, se)
	}

	wantRC, _ := replayExecExit(clsFail)
	rc, so, se = runReplay("-dir", pkg, trace)
	if rc != wantRC || se != "" || !strings.Contains(so, "identical trace "+h.TraceSHA256) {
		t.Fatalf("-dir replay: rc=%d (want %d)\nstdout=%q\nstderr=%q", rc, wantRC, so, se)
	}
}

// TestReplayDirWrongTree gives -dir a tree with one byte changed. The replay
// is refused (exit 2) naming the mount sha256, even from the recorded package
// directory, so -dir is alone and its mount is still hashed: a fallback to the
// recorded directory or the working directory would replay the wrong tree.
func TestReplayDirWrongTree(t *testing.T) {
	dir, trace, h, _ := recordExecHostFixture(t)
	bad := copyDir(t, dir)
	f := filepath.Join(bad, "repro_test.go")
	b, err := os.ReadFile(f)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f, append(b, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	if h.Exec["mount_sha256"] == "" {
		t.Fatal("the recorded header has no mount_sha256")
	}
	short := h.Exec["mount_sha256"][:12]
	for _, cwd := range []struct {
		name string
		dir  string
	}{
		{"from the recorded directory", dir},
		{"from an empty directory", t.TempDir()},
	} {
		t.Run(cwd.name, func(t *testing.T) {
			t.Chdir(cwd.dir)
			rc, so, se := runReplay("-dir", bad, trace)
			if rc != 2 || so != "" {
				t.Fatalf("rc=%d\nstdout=%q\nstderr=%q", rc, so, se)
			}
			if !strings.Contains(se, "trace has mount sha256 "+short) || !strings.Contains(se, bad) {
				t.Fatalf("refusal does not name the mount sha256 and the -dir tree:\n%s", se)
			}
		})
	}
}

// TestReplayDirMissing: -dir naming no directory is refused (exit 2) naming
// the flag, instead of falling back to the recorded directory.
func TestReplayDirMissing(t *testing.T) {
	_, trace, _, _ := recordExecHostFixture(t)
	t.Chdir(t.TempDir())
	missing := filepath.Join(t.TempDir(), "not-there")
	rc, so, se := runReplay("-dir", missing, trace)
	want := "mangosim replay: refusing to replay " + trace + ": -dir " + missing + ": not a directory"
	if rc != 2 || so != "" || !strings.HasPrefix(se, want) || !strings.Contains(se, "pass -dir <the package directory") {
		t.Fatalf("missing -dir: rc=%d\nstdout=%q\nstderr=%q\nwant prefix=%q", rc, so, se, want)
	}
}

// TestExecDirCandidatesDir is the candidate table's alone rule: -dir given is
// the one candidate, made absolute, with nothing looked up in the checkout;
// without it the recorded directory comes first, as before.
func TestExecDirCandidatesDir(t *testing.T) {
	h := host.Header{Exec: map[string]string{
		"dir":       "/recorded/pkg",
		"guest_dir": execVirtualDir,
		"pkg":       "example.com/m/pkg",
		"pkg_rel":   ".",
	}}
	abs, err := filepath.Abs("rel")
	if err != nil {
		t.Fatal(err)
	}
	if dirs, looked := execDirCandidates("trace.txt", h, "rel"); !reflect.DeepEqual(dirs, []string{abs}) || looked != "" {
		t.Errorf("candidates with -dir = %q (looked %q), want only %q", dirs, looked, abs)
	}
	if dirs, _ := execDirCandidates("trace.txt", h, ""); len(dirs) == 0 || dirs[0] != "/recorded/pkg" {
		t.Errorf("candidates without -dir = %q, want the recorded directory first", dirs)
	}
}

// recordShrinkkeyTrimpath records the shrinkkey fixture's fault-fail seed from
// a -trimpath build (buildTestWasm's plain build is not trimpath, and such a
// trace's mount holds the host path), so -dir may name a copy of the package
// elsewhere. It returns the trace, its header and body.
func recordShrinkkeyTrimpath(t *testing.T) (trace string, h host.Header, body []byte) {
	t.Helper()
	dir := filepath.Join(testWd, shrinkkeyDir)
	wasm := buildTestWasm(t, dir, "-trimpath")
	out := t.TempDir()
	_, sout, rep := runExec(t, shrinkkeyDir, wasm, map[string]string{
		"MANGOSIM_FAULTS": "disk", "MANGOSIM_SEEDS": "1:8", "MANGOSIM_J": "4", "MANGOSIM_OUT": out,
	}, "-test.run=^TestTwoErrors$")
	tt := testByName(rep, "TestTwoErrors")
	if tt == nil {
		t.Fatalf("no TestTwoErrors record\n%s", sout)
	}
	for i := range tt.Seeds {
		if s := &tt.Seeds[i]; s.Class == clsFaultFail && s.FaultsInjected >= 2 {
			raw, err := os.ReadFile(s.Trace)
			if err != nil {
				t.Fatal(err)
			}
			h, body, err = host.ReadTraceFile(raw, host.TraceForView)
			if err != nil {
				t.Fatal(err)
			}
			if h.Exec["guest_dir"] == "" {
				t.Fatalf("%s records no guest_dir: not a -trimpath build", s.Trace)
			}
			return s.Trace, h, body
		}
	}
	t.Fatalf("no fault-fail seed with 2+ faults in 1:8\n%s", sout)
	return "", host.Header{}, nil
}

// TestShrinkExecDir: mangosim shrink -exec -dir mounts the directory named,
// from an empty working directory, even when the trace's recorded directory
// is gone, and prints its replay line with that directory. Without -dir the
// rewritten trace's package is not found (exit 2).
func TestShrinkExecDir(t *testing.T) {
	_, h, body := recordShrinkkeyTrimpath(t)
	pkg := copyDir(t, filepath.Join(testWd, shrinkkeyDir))
	gone := filepath.Join(t.TempDir(), "gone")
	p := writeRewrittenTrace(t, h, body, func(hh *host.Header, _ *[]byte) {
		hh.Exec = mapCopy(hh.Exec)
		hh.Exec["dir"] = gone
	})
	t.Chdir(t.TempDir())
	plan := filepath.Join(t.TempDir(), "shrunk.json")

	// Control: without -dir the recorded directory is gone and the empty
	// working directory holds no module.
	var so, se bytes.Buffer
	if rc := shrinkExecCmd([]string{p, "-o", plan, "-q"}, &so, &se); rc != 2 || so.Len() != 0 || !strings.Contains(se.String(), "not in the current checkout") {
		t.Fatalf("control shrink without -dir: rc=%d\nstdout=%q\nstderr=%q", rc, so.String(), se.String())
	}

	so.Reset()
	se.Reset()
	if rc := shrinkExecCmd([]string{p, "-o", plan, "-dir", pkg, "-q"}, &so, &se); rc != 0 {
		t.Fatalf("shrink -exec -dir: rc=%d\nstdout=%q\nstderr=%q", rc, so.String(), se.String())
	}
	if want := "mangosim shrink: replay: cd " + shellQuote(pkg) + " &&"; !strings.Contains(so.String(), want) {
		t.Errorf("shrink's replay line does not name the -dir directory %s:\n%s", pkg, so.String())
	}
}

// TestReplayBundleDir: replay <bundle-dir> -dir mounts the module around the
// directory named, so a bundle replays from an empty working directory;
// without -dir it is refused there (the package is not in any checkout
// around the directory).
func TestReplayBundleDir(t *testing.T) {
	// Recorded and bundled inside a copy of the fixture's module: the
	// checkout's own module mount covers the whole checkout, which no copy
	// rebuilds, while this copy is the module the -dir row mounts again.
	// The second copy is a fresh one, so the -dir replay proves the module
	// around the named package directory is what is matched.
	pkg := copyClassifyModule(t, t.TempDir())
	reportFixture(t) // builds the fixture binary the recording runs
	trace, err := recordClassify(t, filepath.Join(reportFix.dir, "classify.test.wasm"), pkg, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	bundle := reportBundleIn(t, pkg, trace)
	pkg2 := copyClassifyModule(t, t.TempDir())
	t.Chdir(t.TempDir())

	rc, so, se := runReplay(bundle)
	if rc != 2 || so != "" || !strings.Contains(se, "not in the current checkout") {
		t.Fatalf("control bundle replay without -dir: rc=%d\nstdout=%q\nstderr=%q", rc, so, se)
	}

	wantRC, _ := replayExecExit(clsFail)
	rc, so, se = runReplay("-dir", pkg2, bundle)
	if rc != wantRC || se != "" || !strings.Contains(so, "identical trace") {
		t.Fatalf("bundle replay with -dir: rc=%d (want %d)\nstdout=%q\nstderr=%q", rc, wantRC, so, se)
	}
}

// TestReplayShrinkDirNonTrimpath pins -dir alone on a trace built without
// -trimpath (no guest_dir), whose mount holds the host paths of the recorded
// directory. A different tree is refused (exit 2) naming the mount sha256,
// for both replay -dir and shrink -exec -dir, and is never silently replaced
// by the recorded directory that still exists; the recorded directory itself
// is accepted. The replay trace is the pathrepro fixture built without
// -trimpath; the shrink trace is the shrinkkey fixture's fault-fail seed,
// also a plain (not -trimpath) build.
func TestReplayShrinkDirNonTrimpath(t *testing.T) {
	dir := copyFixture(t, t.TempDir(), "checkout")
	w := pathBuild(t, dir, false)
	r := pathExec(t, dir, w)
	trace := r.files["TestPanics/1"]
	if trace == "" {
		t.Fatalf("no trace for TestPanics/1: %v", r.files)
	}
	raw, err := os.ReadFile(trace)
	if err != nil {
		t.Fatal(err)
	}
	h, _, err := host.ReadTraceFile(raw, host.TraceForView)
	if err != nil {
		t.Fatal(err)
	}
	if h.Exec["guest_dir"] != "" {
		t.Fatalf("the trace records guest_dir %q: not a build without -trimpath", h.Exec["guest_dir"])
	}
	if h.Exec["mount_sha256"] == "" {
		t.Fatal("the recorded header has no mount_sha256")
	}
	short := h.Exec["mount_sha256"][:12]
	other := copyDir(t, dir)
	t.Chdir(t.TempDir())

	refusal := func(t *testing.T, label string, rc int, so, se string) {
		t.Helper()
		want := "the package directory or the time zone database changed since the run, or the simulator's own snapshot files did (a mangosim upgrade changes the files every mount holds; trace has mount sha256 " + short + ")"
		if rc != 2 || so != "" || !strings.Contains(se, want) || !strings.Contains(se, other) {
			t.Fatalf("%s: rc=%d (want 2)\nstdout=%q\nstderr=%q\nwant the mount-sha256 refusal naming %s", label, rc, so, se, other)
		}
	}

	t.Run("replay -dir another tree is refused", func(t *testing.T) {
		rc, so, se := runReplay("-dir", other, trace)
		refusal(t, "replay -dir another tree", rc, so, se)
	})
	t.Run("replay -dir the recorded tree is accepted", func(t *testing.T) {
		wantRC, _ := replayExecExit(clsFail)
		rc, so, se := runReplay("-dir", dir, trace)
		if rc != wantRC || se != "" || !strings.Contains(so, "identical trace "+r.traces["TestPanics/1"]) {
			t.Fatalf("rc=%d (want %d)\nstdout=%q\nstderr=%q", rc, wantRC, so, se)
		}
	})

	// shrink needs a run with a fault plan, so it uses the shrinkkey
	// fixture's plain (not -trimpath) fault-fail seed.
	rec := shrinkkeySeed(t)
	raw, err = os.ReadFile(rec.Trace)
	if err != nil {
		t.Fatal(err)
	}
	h, _, err = host.ReadTraceFile(raw, host.TraceForView)
	if err != nil {
		t.Fatal(err)
	}
	if h.Exec["guest_dir"] != "" {
		t.Fatalf("the shrink trace records guest_dir %q: not a build without -trimpath", h.Exec["guest_dir"])
	}
	if h.Exec["mount_sha256"] == "" {
		t.Fatal("the shrink trace has no mount_sha256")
	}
	short = h.Exec["mount_sha256"][:12]
	recDir := h.Exec["dir"]
	other = copyDir(t, recDir)

	t.Run("shrink -exec -dir another tree is refused", func(t *testing.T) {
		var so, se bytes.Buffer
		rc := shrinkExecCmd([]string{rec.Trace, "-o", filepath.Join(t.TempDir(), "shrunk.json"), "-dir", other, "-q"}, &so, &se)
		refusal(t, "shrink -exec -dir another tree", rc, so.String(), se.String())
	})
	t.Run("shrink -exec -dir the recorded tree is accepted", func(t *testing.T) {
		plan := filepath.Join(t.TempDir(), "shrunk.json")
		var so, se bytes.Buffer
		if rc := shrinkExecCmd([]string{rec.Trace, "-o", plan, "-dir", recDir, "-q"}, &so, &se); rc != 0 {
			t.Fatalf("rc=%d (want 0)\nstdout=%q\nstderr=%q", rc, so.String(), se.String())
		}
		if _, err := os.Stat(plan); err != nil {
			t.Fatalf("no plan written: %v", err)
		}
	})
}
