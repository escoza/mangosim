package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/internal/diskkeep"
)

// noDir fails when dir exists: a refused run must not create it.
func noDir(t *testing.T, dir string) {
	t.Helper()
	if _, err := os.Stat(dir); err == nil {
		t.Errorf("%s exists: a refused run must not create the directory", dir)
	}
}

func keepReq(t *testing.T, dir, maxMB string) *diskkeep.Request {
	t.Helper()
	req, err := diskkeep.Parse(dir, maxMB, keepFlagName)
	if err != nil {
		t.Fatal(err)
	}
	return req
}

// keepExecWasm builds the fixture's test binary once per test.
func keepExecWasm(t *testing.T) string {
	t.Helper()
	return buildTestWasm(t, keepdiskFixture)
}

// keepExecTrace records seed 1 of the fixture's test name with wasm and
// returns its trace.
func keepExecTrace(t *testing.T, wasm, name string) string {
	t.Helper()
	_, _, rep := runExec(t, keepdiskFixture, wasm, map[string]string{"MANGOSIM_SEEDS": "1:1", "MANGOSIM_J": "1"}, "-test.run=^"+name+"$")
	if len(rep.Tests) != 1 || len(rep.Tests[0].Seeds) != 1 || rep.Tests[0].Seeds[0].Trace == "" {
		t.Fatalf("setup: report %+v", rep.Tests)
	}
	return rep.Tests[0].Seeds[0].Trace
}

// keepRaftWasm is the raft guest, built once for the package's keep-disk tests.
var keepRaftWasm struct {
	sync.Mutex
	b []byte
}

// keepRaftBuild is how keepRaftGuest builds the raft guest; a test swaps it
// for one that ends its caller the way buildRaft does, without building.
var keepRaftBuild = buildRaft

// keepRaftGuest returns the raft guest, built by the first caller. The lock
// is released by defer on every path: buildRaft ends its caller with Skip
// (under -short) or Fatal (no go tool, the build or the read failed), and
// that runtime.Goexit between Lock and Unlock kept the lock for the rest of
// the process, so every later keepRaft blocked until the package timeout
// (the batch gate of 2026-12-02, 17 min in Lock). A build that ended that
// way leaves b nil, so each later caller builds again and skips or fails on
// its own.
func keepRaftGuest(t *testing.T) []byte {
	t.Helper()
	keepRaftWasm.Lock()
	defer keepRaftWasm.Unlock()
	if keepRaftWasm.b == nil {
		_, keepRaftWasm.b = keepRaftBuild(t)
	}
	return keepRaftWasm.b
}

// keepRaft returns a raft trace of seed (3 faults, 6 s) in its own directory
// with raft.wasm beside it (so a replay without -wasm finds it), and that
// wasm's path.
func keepRaft(t *testing.T, seed uint64) (wasmPath, trace string) {
	t.Helper()
	wasm := keepRaftGuest(t)
	tr, _ := seedTrace(t, wasm, seed, 3, 6*time.Second)
	wasmPath = filepath.Join(filepath.Dir(tr), "raft.wasm")
	if err := os.WriteFile(wasmPath, wasm, 0o644); err != nil {
		t.Fatal(err)
	}
	return wasmPath, tr
}

// keepFront is one front end of a replay with the capture: the flag of
// mangosim replay, or MANGOSIM_KEEP_DISK under mangosim exec with
// MANGOSIM_REPLAY. dir "" runs without the setting.
type keepFront struct {
	origin string
	run    func(trace, dir string, extra ...string) (int, string, string)
}

var keepFlag = keepFront{keepFlagName, func(trace, dir string, extra ...string) (int, string, string) {
	args := append([]string(nil), extra...)
	if dir != "" {
		args = append(args, "-keep-disk", dir)
	}
	return runReplay(append(args, trace)...)
}}

var keepEnv = keepFront{keepEnvName, func(trace, dir string, _ ...string) (int, string, string) {
	env := map[string]string{"MANGOSIM_REPLAY": trace}
	if dir != "" {
		env["MANGOSIM_KEEP_DISK"] = dir
	}
	var so, se bytes.Buffer
	rc := execMain([]string{"pkg.test", "-test.paniconexit0"}, func(k string) string { return env[k] }, &so, &se)
	return rc, so.String(), se.String()
}}

// checkKept runs f without and with the capture: the same exit code, the same
// stdout plus one line, and a tree with MANIFEST.json. It returns the tree.
func checkKept(t *testing.T, f keepFront, trace string, extra ...string) string {
	t.Helper()
	rc0, so0, se0 := f.run(trace, "", extra...)
	dir := filepath.Join(t.TempDir(), "keep")
	rc1, so1, se1 := f.run(trace, dir, extra...)
	rest0, add0 := keepSplit(so0)
	rest1, add1 := keepSplit(so1)
	if rc1 != rc0 || rest1 != rest0 || len(add0) != 0 || !strings.Contains(strings.Join(add1, "\n"), f.origin) {
		t.Errorf("%s: exit %d vs %d without; added %q\n--- without\n%s%s--- with\n%s%s", f.origin, rc1, rc0, add1, so0, se0, so1, se1)
	}
	readKeepManifest(t, dir)
	return dir
}

// checkRefused runs f with the capture and wants exit 2 naming the setting as
// typed and why, no verdict line, and no DIR.
func checkRefused(t *testing.T, f keepFront, trace, why string, extra ...string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "keep")
	rc, so, se := f.run(trace, dir, extra...)
	if rc != 2 || !strings.Contains(se, f.origin) || !strings.Contains(se, why) {
		t.Errorf("%s: exit %d, want 2 naming it and %q\n%s%s", f.origin, rc, why, so, se)
	}
	if strings.Contains(so, "identical trace") || strings.Contains(so, "reproduced") {
		t.Errorf("%s: a refusal printed a verdict: %q", f.origin, so)
	}
	noDir(t, dir)
}

// retargetTrace rewrites trace's header with edit into a new file.
func retargetTrace(t *testing.T, trace string, edit func(*host.Header)) string {
	t.Helper()
	raw, err := os.ReadFile(trace)
	if err != nil {
		t.Fatal(err)
	}
	h, body, err := host.ReadTraceFile(raw, host.TraceForRerun)
	if err != nil {
		t.Fatal(err)
	}
	edit(&h)
	out := filepath.Join(filepath.Dir(trace), "edited-"+filepath.Base(trace))
	if err := os.WriteFile(out, h.Marshal(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return out
}

// editTraceBody appends line to trace's body and rewrites the header's
// trace_sha256 to match, into a new file. The trace then passes the header's
// own body check, so its replay runs to its verdict, and the run's trace
// differs from the edited body it is compared with.
func editTraceBody(t *testing.T, trace, line string) string {
	t.Helper()
	raw, err := os.ReadFile(trace)
	if err != nil {
		t.Fatal(err)
	}
	h, body, err := host.ReadTraceFile(raw, host.TraceForRerun)
	if err != nil {
		t.Fatal(err)
	}
	body = append(append([]byte{}, body...), line...)
	sum := sha256.Sum256(body)
	h.TraceSHA256 = hex.EncodeToString(sum[:])
	out := filepath.Join(filepath.Dir(trace), "edited-"+filepath.Base(trace))
	if err := os.WriteFile(out, h.Marshal(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return out
}

// TestKeepDiskEveryReplayKind: every replay kind, through each front end it
// has, either captures (the same exit code and stdout plus one line, and a
// tree with MANIFEST.json) or refuses with exit 2 and no DIR. A bundle and
// -from have no exec form: mangosim exec replays a trace file.
func TestKeepDiskEveryReplayKind(t *testing.T) {
	wasmPath, raftTrace := keepRaft(t, 2)
	t.Run("raft trace", func(t *testing.T) {
		m := readKeepManifest(t, checkKept(t, keepFlag, raftTrace))
		if m.Target != "raft" || m.Seed != 2 || len(m.Captures) == 0 {
			t.Errorf("manifest %+v", m)
		}
		checkKept(t, keepEnv, raftTrace)
	})
	t.Run("exec trace", func(t *testing.T) {
		trace := keepExecTrace(t, keepExecWasm(t), "TestFatal")
		checkKept(t, keepFlag, trace)
		checkKept(t, keepEnv, trace)
	})
	t.Run("bundle", func(t *testing.T) {
		dir, _ := rrBundle(t)
		checkKept(t, keepFlag, dir)
	})
	t.Run("sim trace", func(t *testing.T) {
		trace := walSimTrace(t)
		for _, f := range []keepFront{keepFlag, keepEnv} {
			m := readKeepManifest(t, checkKept(t, f, trace))
			if m.Target != "sim:wal-buggy" || m.Seed != 1 || len(m.Captures) == 0 || m.Captures[0].Point != "power-loss" {
				t.Errorf("%s: manifest %+v", f.origin, m)
			}
		}
	})
	t.Run("fork trace", func(t *testing.T) {
		fork := keepForkTrace(t, wasmPath, raftTrace)
		checkRefused(t, keepFlag, fork, "a fork trace is not captured")
		checkRefused(t, keepEnv, fork, "a fork trace is not captured")
	})
	t.Run("-from", func(t *testing.T) {
		checkRefused(t, keepFlag, raftTrace, "does not go with -from or -branch", "-from", raftTrace, "-at", "1s")
	})
}

// keepForkTrace is one fork trace of raftTrace (replay -branch), with raft.wasm
// beside it.
func keepForkTrace(t *testing.T, wasmPath, raftTrace string) string {
	t.Helper()
	bdir, _ := branchTraces(t, wasmPath, raftTrace, "1s", "3:3")
	var fork string
	filepath.WalkDir(bdir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && fork == "" {
			fork = p
		}
		return nil
	})
	if fork == "" {
		t.Fatalf("no fork trace in %s", bdir)
	}
	b, err := os.ReadFile(wasmPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(fork), "raft.wasm"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	return fork
}

// TestKeepDiskForkTraceRefused: a trace with Header.Fork, and a raft trace
// whose args hold -branch, are refused before the guest is compiled, through
// both front ends; without the setting they replay as before.
func TestKeepDiskForkTraceRefused(t *testing.T) {
	wasmPath, raftTrace := keepRaft(t, 2)
	fork := keepForkTrace(t, wasmPath, raftTrace)
	branchArgs := retargetTrace(t, raftTrace, func(h *host.Header) { h.Args = append(h.Args, "-branch", "1s", "-base", "2") })
	for _, tr := range []string{fork, branchArgs} {
		for _, f := range []keepFront{keepFlag, keepEnv} {
			checkRefused(t, f, tr, "a fork trace is not captured")
			if _, _, se := f.run(tr, ""); strings.Contains(se, "fork trace is not captured") {
				t.Errorf("%s without the setting: %q", filepath.Base(tr), se)
			}
		}
	}
	rc, so, se := keepFlag.run(fork, "")
	if rc != 0 && rc != 1 || !strings.Contains(so, "identical") {
		t.Errorf("the fork trace without the setting: exit %d\n%s%s", rc, so, se)
	}
}

// TestKeepDiskExecEnv: MANGOSIM_KEEP_DISK's own rules under mangosim exec.
func TestKeepDiskExecEnv(t *testing.T) {
	wasm := keepExecWasm(t)
	trace := keepExecTrace(t, wasm, "TestFatal")
	execIn := func(dir string, env map[string]string) (int, string, string) {
		return execMainIn(t, dir, wasm, env)
	}
	t.Run("without replay", func(t *testing.T) {
		dir, out := filepath.Join(t.TempDir(), "keep"), t.TempDir()
		rc, so, se := execIn(keepdiskFixture, map[string]string{"MANGOSIM_KEEP_DISK": dir, "MANGOSIM_OUT": out, "MANGOSIM_SEEDS": "1:1"})
		if rc != 2 || !strings.Contains(se, "MANGOSIM_KEEP_DISK") || !strings.Contains(se, "MANGOSIM_REPLAY") {
			t.Errorf("exit %d\n%s%s", rc, so, se)
		}
		noDir(t, dir)
		if ents, _ := os.ReadDir(out); len(ents) != 0 {
			t.Errorf("a refused run wrote %v under MANGOSIM_OUT", ents)
		}
	})
	t.Run("bound alone", func(t *testing.T) {
		rc, so, se := execIn(keepdiskFixture, map[string]string{"MANGOSIM_REPLAY": trace, "MANGOSIM_KEEP_DISK_MAX_MB": "5"})
		if rc != 2 || !strings.Contains(se, "MANGOSIM_KEEP_DISK_MAX_MB") || strings.Contains(so, "identical") {
			t.Errorf("exit %d\n%s%s", rc, so, se)
		}
	})
	t.Run("non-empty dir", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "x"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		rc, so, se := execIn(keepdiskFixture, map[string]string{"MANGOSIM_REPLAY": trace, "MANGOSIM_KEEP_DISK": dir})
		if rc != 2 || so != "" || !strings.Contains(se, "MANGOSIM_KEEP_DISK") {
			t.Errorf("exit %d, want 2 before the run\n%s%s", rc, so, se)
		}
	})
	t.Run("relative dir, then the same dir again", func(t *testing.T) {
		abs := filepath.Join(t.TempDir(), "keep")
		rel, err := filepath.Rel(filepath.Join(testWd, keepdiskFixture), abs)
		if err != nil || filepath.IsAbs(rel) {
			t.Fatalf("rel %q %v", rel, err)
		}
		rc, so, se := execIn(keepdiskFixture, map[string]string{"MANGOSIM_REPLAY": trace, "MANGOSIM_KEEP_DISK": rel})
		if rc != 1 || !strings.Contains(so, "kept ") || !strings.Contains(so, " in "+abs+"\n") {
			t.Fatalf("exit %d, want 1 and the absolute path\n%s%s", rc, so, se)
		}
		before, err := os.ReadFile(filepath.Join(abs, "MANIFEST.json"))
		if err != nil {
			t.Fatal(err)
		}
		rc, so, se = execIn(keepdiskFixture, map[string]string{"MANGOSIM_REPLAY": trace, "MANGOSIM_KEEP_DISK": abs})
		if rc != 2 || so != "" {
			t.Errorf("a second replay into the tree: exit %d\n%s%s", rc, so, se)
		}
		if after, _ := os.ReadFile(filepath.Join(abs, "MANIFEST.json")); !bytes.Equal(before, after) {
			t.Errorf("the second replay changed the first tree's manifest")
		}
	})
	t.Run("another package", func(t *testing.T) {
		// The header names a package of another module, whose files are
		// not the recorded mount: loadExecRun's refusal, before any capture.
		// (A package of the same module mounts the same module root, so its
		// replay is the recorded run and is not refused.)
		otherPkg := filepath.Join(modFixtureDir, "a")
		other := retargetTrace(t, trace, func(h *host.Header) { h.Exec["dir"] = filepath.Join(testWd, otherPkg) })
		dir := filepath.Join(t.TempDir(), "keep")
		rc, so, se := execIn(otherPkg, map[string]string{"MANGOSIM_REPLAY": other, "MANGOSIM_KEEP_DISK": dir})
		if rc != 2 || strings.Contains(so, "identical") {
			t.Errorf("exit %d, want the package refusal\n%s%s", rc, so, se)
		}
		noDir(t, dir)
	})
}

// TestKeepDiskEnvNeedsReplay: MANGOSIM_KEEP_DISK in a seed-range run is refused,
// and so is a bound without a directory.
func TestKeepDiskEnvNeedsReplay(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "keep")
	for _, env := range []map[string]string{
		{"MANGOSIM_KEEP_DISK": dir},
		{"MANGOSIM_KEEP_DISK": dir, "MANGOSIM_SEEDS": "1:3"},
		{"MANGOSIM_KEEP_DISK_MAX_MB": "5"},
	} {
		var so, se bytes.Buffer
		rc := execMain([]string{"x.wasm"}, func(k string) string { return env[k] }, &so, &se)
		if rc != 2 || se.Len() == 0 {
			t.Errorf("%v: rc=%d %q", env, rc, se.String())
		}
		if _, ok := env["MANGOSIM_KEEP_DISK"]; ok && !strings.Contains(se.String(), "needs MANGOSIM_REPLAY") {
			t.Errorf("%v: stderr %q", env, se.String())
		}
	}
	noDir(t, dir)
}

// TestKeepDiskNoMarksRefused: an exec trace whose test binary has no
// testing.escapeMarkers (the shape of a Go 1.26 build) is refused through both
// front ends before DIR is created; without the setting it replays as before.
func TestKeepDiskNoMarksRefused(t *testing.T) {
	wasm := noMarksFile(t, keepExecWasm(t))
	trace := keepExecTrace(t, wasm, "TestFatal")
	t.Chdir(filepath.Join(testWd, keepdiskFixture))
	for _, f := range []keepFront{keepFlag, keepEnv} {
		checkRefused(t, f, trace, "Go 1.27 or newer")
		if rc, so, se := f.run(trace, ""); rc != 1 {
			t.Errorf("%s without the setting: exit %d\n%s%s", f.origin, rc, so, se)
		}
	}
	if err := keepNeedsMarks(nil, false); err != nil {
		t.Errorf("no request: %v", err)
	}
	if err := keepNeedsMarks(keepReq(t, filepath.Join(t.TempDir(), "k"), ""), true); err != nil {
		t.Errorf("marks present: %v", err)
	}
}

// TestKeepDiskExecNoErrorLine: a failure with no t.Error line is captured at
// the end of the run only (a panic, a bare FailNow), or at the hidden line (a
// raw ^V byte in a t.Log, then a panic), and says which; a pass prints
// neither note.
func TestKeepDiskExecNoErrorLine(t *testing.T) {
	wasm := keepExecWasm(t)
	for _, c := range []struct {
		test   string
		hidden bool
	}{{"TestPanic", false}, {"TestFailNow", false}, {"TestRawMark", true}} {
		t.Run(c.test, func(t *testing.T) {
			trace := keepExecTrace(t, wasm, c.test)
			t.Chdir(filepath.Join(testWd, keepdiskFixture))
			dir := checkKept(t, keepEnv, trace)
			_, so, _ := keepEnv.run(trace, filepath.Join(t.TempDir(), "k2"))
			var hid, end int
			for _, cp := range readKeepManifest(t, dir).Captures {
				switch cp.Dir {
				case "hidden-n0":
					hid++
				case "end-n0":
					end++
				case "fail-n0":
					t.Errorf("fail-n0 for a failure without an error line")
				}
			}
			if end != 1 || (hid == 1) != c.hidden {
				t.Errorf("end-n0 %d, hidden-n0 %d, want 1 and hidden=%v", end, hid, c.hidden)
			}
			hiddenNote := strings.Contains(so, "failed without an unescaped t.Error or t.Fatal line; ")
			endNote := strings.Contains(so, "failed without a t.Error or t.Fatal line (a panic, a bare t.Fail or an exit)")
			if hiddenNote != c.hidden || endNote == c.hidden {
				t.Errorf("hidden note %v, end-only note %v, want hidden=%v\n%s", hiddenNote, endNote, c.hidden, so)
			}
		})
	}
	// A passing test records no trace, so the note's exit-code rule is
	// pinned on keepRun.finish itself: exit 0 (a pass) and exit 2 print no
	// note, exit 1 with no error-line capture does.
	for _, c := range []struct {
		rc       int
		wantNote bool
	}{{0, false}, {1, true}, {3, false}} {
		dir := filepath.Join(t.TempDir(), "keep")
		req := keepReq(t, dir, "")
		sink, err := req.Open(diskkeep.RunInfo{Target: "exec:x", Seed: 1})
		if err != nil {
			t.Fatal(err)
		}
		kr := &keepRun{keep: req, sink: sink, tap: newExecKeepTap(sink), sha: "s", reproduced: true}
		var so, se bytes.Buffer
		if rc := kr.finish(c.rc, &so, &se); rc != c.rc || strings.Contains(so.String(), "failed without") != c.wantNote {
			t.Errorf("finish(%d) = %d, note %v, want note %v\n%s%s", c.rc, rc, !c.wantNote, c.wantNote, so.String(), se.String())
		}
	}
}

// TestExecKeepTrigger: the exec tap's two triggers over stdout line sequences.
// error-mark fires at the first line with testing's ^O mark in a ^V-framed
// stream; hidden-mark at the first line where an ESC may hide a mark; each
// once and independently of the other, and framing is per node.
func TestExecKeepTrigger(t *testing.T) {
	const V, O, ESC = "\x16", "\x0f", "\x1b"
	type ln struct {
		node int
		text string
	}
	n0 := func(ls ...string) []ln {
		out := make([]ln, len(ls))
		for i, l := range ls {
			out[i] = ln{0, l}
		}
		return out
	}
	for _, c := range []struct {
		name  string
		lines []ln
		want  string // trigger@node:line of each error-line capture, in order
	}{
		{"frame then mark", n0(V+"=== RUN   TestX", O+"    x_test.go:5: boom"), "error-mark@0:2"},
		{"frame and mark on one line", n0(V + "=== RUN" + O + " boom"), "error-mark@0:1"},
		{"two marks fire once, at the first", n0(V+"=== RUN", O+"a", O+"b"), "error-mark@0:2"},
		{"mark after text without a newline", n0(V+"=== RUN", "partial"+O+"boom"), "error-mark@0:2"},
		{"mark with no frame: plain mode", n0(O+"logged byte", O+"again"), ""},
		{"ESC before the mark", n0(V+"=== RUN", ESC+O+"x"), "hidden-mark@0:2"},
		{"hidden, then a real mark", n0(V+"=== RUN", ESC+O+"x", O+"y"), "hidden-mark@0:2 error-mark@0:3"},
		{"two hidden lines", n0(ESC+O+"x", ESC+V+"y"), "hidden-mark@0:1"},
		{"a FAIL line with no mark", n0(V+"=== RUN", "--- FAIL: TestX (0.00s)"), ""},
		{"log lines only", n0(V+"=== RUN", "    x_test.go:3: hello", "--- PASS: TestX"), ""},
		{"frame is per node", []ln{{1, V + "=== RUN"}, {0, O + "x"}, {1, "ok"}, {1, O + "y"}}, "error-mark@1:3"},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "keep")
			sink, err := keepReq(t, dir, "").Open(diskkeep.RunInfo{Target: "exec:x", Seed: 1})
			if err != nil {
				t.Fatal(err)
			}
			tap := newExecKeepTap(sink)
			d := disk.New(disk.Mode{}, rand.New(rand.NewPCG(1, 2)))
			for i, l := range c.lines {
				tap.OutLine(l.node, fmt.Sprintf("n%d", l.node), int64(i), []byte(l.text), d)
			}
			if _, err := sink.Close("sha", true); err != nil {
				t.Fatalf("close: %v (a trigger fired twice?)", err)
			}
			var got []string
			for _, cp := range readKeepManifest(t, dir).Captures {
				if cp.Point == "error-line" {
					got = append(got, fmt.Sprintf("%s@%d:%d", cp.Trigger, cp.Node, cp.Line))
				}
			}
			if g := strings.Join(got, " "); g != c.want {
				t.Errorf("captures %q, want %q", g, c.want)
			}
		})
	}
}

// fakeTree is a tree of one file of size bytes.
type fakeTree struct{ size int }

func (f fakeTree) Walk(fn func(path []string, dir bool, data []byte) error) error {
	return fn([]string{"big.db"}, false, make([]byte, f.size))
}

// TestKeepDiskFailureExit2: a tree over its bound leaves no MANIFEST.json and
// exits 2 for a reproduced run and for rc 0; a run that is not the recorded
// one keeps its own failing code. The last row is a real raft replay with a
// 1 MiB bound: the verdict is printed and the exit is 2.
func TestKeepDiskFailureExit2(t *testing.T) {
	for _, c := range []struct {
		name       string
		reproduced bool
		rc, want   int
	}{
		{"reproduced rc0", true, 0, 2},
		{"reproduced rc1", true, 1, 2},
		{"different rc1", false, 1, 1},
		{"different rc0", false, 0, 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "keep")
			req := keepReq(t, dir, "1")
			sink, err := req.Open(diskkeep.RunInfo{Target: "t", Seed: 1})
			if err != nil {
				t.Fatal(err)
			}
			sink.End([]string{"n0"}, 0, []diskkeep.Tree{fakeTree{2 << 20}})
			var so, se bytes.Buffer
			if rc := finishKeep(req, sink, "sha", c.reproduced, c.rc, &so, &se); rc != c.want {
				t.Errorf("rc=%d, want %d\n%s", rc, c.want, se.String())
			}
			if !strings.Contains(se.String(), "incomplete (no MANIFEST.json)") {
				t.Errorf("stderr %q", se.String())
			}
			if _, err := os.Stat(filepath.Join(dir, "MANIFEST.json")); err == nil {
				t.Errorf("MANIFEST.json written for a failed tree")
			}
			if strings.Contains(so.String(), "kept ") {
				t.Errorf("success line printed: %q", so.String())
			}
		})
	}
	t.Run("exec replay over 1 MiB", func(t *testing.T) {
		trace := keepExecTrace(t, keepExecWasm(t), "TestBig")
		dir := filepath.Join(t.TempDir(), "keep")
		rc, so, se := keepFlag.run(trace, dir, "-keep-disk-max-mb", "1")
		if rc != 2 || !strings.Contains(so, "identical trace") || !strings.Contains(se, "incomplete (no MANIFEST.json)") {
			t.Errorf("exit %d, want 2 after the verdict\n%s%s", rc, so, se)
		}
		if _, err := os.Stat(filepath.Join(dir, "MANIFEST.json")); err == nil {
			t.Errorf("MANIFEST.json for a tree over its bound")
		}
	})
}

// TestKeepDiskNeverOpenedIsError: a replay kind that takes the request and never
// opens it is refused (exit 2), whatever its own code; rc 2 stays quiet.
func TestKeepDiskNeverOpenedIsError(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "keep")
	req := keepReq(t, dir, "")
	for _, rc := range []int{0, 1, 3} {
		var se bytes.Buffer
		if got := keepGuard(req, rc, &se); got != 2 || !strings.Contains(se.String(), "was not applied by this replay kind") {
			t.Errorf("rc %d: guard=%d %q", rc, got, se.String())
		}
	}
	var se bytes.Buffer
	if got := keepGuard(req, 2, &se); got != 2 || se.Len() != 0 {
		t.Errorf("rc 2: guard=%d %q (want a quiet 2)", got, se.String())
	}
	if got := keepGuard(nil, 1, &se); got != 1 {
		t.Errorf("no request: guard=%d", got)
	}
	// Through the exec seam: an open that returns a run without attaching.
	wasm := keepExecWasm(t)
	trace := keepExecTrace(t, wasm, "TestFatal")
	raw, err := os.ReadFile(trace)
	if err != nil {
		t.Fatal(err)
	}
	h, body, err := host.ReadTraceFile(raw, host.TraceForRerun)
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(filepath.Join(testWd, keepdiskFixture))
	var so bytes.Buffer
	se.Reset()
	rc := replayExecKept(h, body, req, func(*keepRun) (runOnce, string, error) {
		x, err := loadExecRun(trace, h, "", "", execHostWarn, false, &se)
		if err != nil {
			return nil, "", err
		}
		return x.run, x.hostWarn, nil // the request is dropped
	}, &so, &se)
	if rc != 2 || !strings.Contains(se.String(), "was not applied by this replay kind") {
		t.Errorf("exec kind that drops the request: rc=%d\n%s%s", rc, so.String(), se.String())
	}
	noDir(t, dir)
}

// checkNotReproduced runs an edited trace (its replay runs, then differs)
// through f without and with the capture: the same differs exit code both
// ways, the tree opened (the DIR exists), no MANIFEST.json in it, and no kept
// line. It is the two-sided pin of reproduced: a regression that makes a
// differing replay write the manifest fails here.
func checkNotReproduced(t *testing.T, f keepFront, trace, differsLine string) {
	t.Helper()
	rc0, so0, _ := f.run(trace, "")
	if rc0 != 3 || !strings.Contains(so0, differsLine) {
		t.Fatalf("%s: setup: the edited trace without the capture: exit %d\n%s", f.origin, rc0, so0)
	}
	dir := filepath.Join(t.TempDir(), "keep")
	rc, so, se := f.run(trace, dir)
	if rc != rc0 {
		t.Errorf("%s: exit %d with the capture, %d without\n%s\n%s%s", f.origin, rc, rc0, so0, so, se)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Errorf("%s: the capture's DIR was not opened: %v", f.origin, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "MANIFEST.json")); err == nil {
		t.Errorf("%s: MANIFEST.json for a run that is not the recorded one", f.origin)
	}
	if strings.Contains(so, "kept ") {
		t.Errorf("%s: a kept line for a run that is not the recorded one\n%s%s", f.origin, so, se)
	}
}

// TestKeepDiskNotReproducedNoManifest: a raft trace whose body was edited,
// with the header's trace_sha256 rewritten to match, replays as a different
// run: the replay runs to its verdict and then differs (exit 3, the replay's
// own code, with and without the capture), the tree is opened and holds no
// MANIFEST.json, and no kept line is printed.
func TestKeepDiskNotReproducedNoManifest(t *testing.T) {
	_, trace := keepRaft(t, 2)
	tp := editTraceBody(t, trace, "0 tampered line\n")
	checkNotReproduced(t, keepFlag, tp, "trace DIFFERS")
}

// TestKeepDiskExecNotReproducedNoManifest: the exec twin. An exec trace whose
// body was edited (its header sha rewritten to match) replays, and its run's
// trace differs from the edited body: exit 3 both ways, the tree opened, no
// MANIFEST.json, no kept line, through both front ends.
func TestKeepDiskExecNotReproducedNoManifest(t *testing.T) {
	wasm := keepExecWasm(t)
	trace := keepExecTrace(t, wasm, "TestFatal")
	tp := editTraceBody(t, trace, "0 tampered exec line\n")
	t.Chdir(filepath.Join(testWd, keepdiskFixture))
	for _, f := range []keepFront{keepFlag, keepEnv} {
		checkNotReproduced(t, f, tp, "trace differs")
	}
}

// TestKeepDiskHashEquality: the capture does not change the run. Raft seeds 1
// to 3 and two exec tests (a pass records no trace) replay with and without -keep-disk to an identical
// trace (the recording's), with the same verdict lines and exit code.
func TestKeepDiskHashEquality(t *testing.T) {
	for s := uint64(1); s <= 3; s++ {
		_, trace := keepRaft(t, s)
		_, so, _ := keepFlag.run(trace, filepath.Join(t.TempDir(), "keep"))
		if !strings.Contains(so, "trace identical to") {
			t.Errorf("raft seed %d with the capture is not the recorded trace\n%s", s, so)
		}
		checkKept(t, keepFlag, trace)
	}
	wasm := keepExecWasm(t)
	for _, name := range []string{"TestFatal", "TestPanic"} {
		trace := keepExecTrace(t, wasm, name)
		t.Chdir(filepath.Join(testWd, keepdiskFixture))
		_, so, _ := keepFlag.run(trace, filepath.Join(t.TempDir(), "keep"))
		if !strings.Contains(so, "identical trace") {
			t.Errorf("exec %s with the capture is not the recorded trace\n%s", name, so)
		}
		checkKept(t, keepFlag, trace)
	}
}

// TestKeepDiskRelaxRunNotCaptured: a violating raft trace is replayed once more
// under the realistic models (the relax check); that re-run writes nothing
// into the tree, so the tree with the check equals the tree without it.
func TestKeepDiskRelaxRunNotCaptured(t *testing.T) {
	wasmPath, _ := keepRaft(t, 2)
	out := t.TempDir()
	opts := append(append([]string(nil), planted...), "-fs", "posix", "-fsyncerr", "linux")
	if rc, so, se := sweep(t, wasmPath, out, "31:31", opts); rc != 0 {
		t.Fatalf("sweep rc=%d\n%s\n%s", rc, so, se)
	}
	trace := filepath.Join(shardDirs(t, out)[0], "fail", "31", "trace.txt")
	one := filepath.Join(t.TempDir(), "one")
	rc, so, se := runReplay("-wasm", wasmPath, "-keep-disk", one, trace)
	if rc != 1 || !strings.Contains(so, "relax-check: ") || !strings.Contains(so, "kept ") {
		t.Fatalf("exit %d, want 1 with a relax-check line and a tree\n%s%s", rc, so, se)
	}
	two := filepath.Join(t.TempDir(), "two")
	if rc2, so2, se2 := runReplay("-wasm", wasmPath, "-no-relax-check", "-keep-disk", two, trace); rc2 != 1 {
		t.Fatalf("-no-relax-check: exit %d\n%s%s", rc2, so2, se2)
	}
	a, b := readKeepManifest(t, one), readKeepManifest(t, two)
	if fmt.Sprint(a.Captures) != fmt.Sprint(b.Captures) {
		t.Errorf("captures with the relax re-run differ from without:\n%+v\n%+v", a.Captures, b.Captures)
	}
}

// keepLockBuild is keepRaftBuild for the two lock tests: it ends its caller
// the way buildRaft does, Skip (its -short exit) or Fatal (its three build
// exits), without building anything. It prints marker first, so a parent
// that reads the test binary's output can count the callers that got past
// the lock.
func keepLockBuild(exit, marker string) func(*testing.T) (string, []byte) {
	return func(t *testing.T) (string, []byte) {
		fmt.Println(marker)
		if exit == "skip" {
			t.Skip("injected: builds the raft guest")
		}
		t.Fatal("injected: building the raft guest failed")
		return "", nil
	}
}

// TestKeepDiskRaftLockReleased: the first caller's build skips (buildRaft
// under -short), and keepRaft must come back with keepRaftWasm unlocked, so
// the next caller skips on its own instead of blocking on the lock until the
// package timeout (the batch gate of 2026-12-02, 17 min in Lock). The lock
// is read with TryLock, which cannot block: on a leaked lock this fails at
// once, in every test order.
func TestKeepDiskRaftLockReleased(t *testing.T) {
	saved := keepRaftBuild
	t.Cleanup(func() { keepRaftBuild = saved })
	keepRaftBuild = keepLockBuild("skip", "")
	t.Run("first caller's build skips", func(t *testing.T) {
		keepRaft(t, 2)
	})
	if !keepRaftWasm.TryLock() {
		t.Fatal("keepRaftWasm is still locked after the first caller's build skipped: every later keepRaft blocks in Lock")
	}
	keepRaftWasm.Unlock()
	t.Run("second caller skips on its own", func(t *testing.T) {
		keepRaft(t, 2)
	})
}

// TestKeepDiskRaftLockReleasedFatal: the same with a failing build (buildRaft's
// Fatal exits; CI runs without -short, so one of these leaked in the gate). A
// subtest that fails fails its parent too, so the pair runs in a child test
// binary, as TestBuildSignalHelper does: there the first caller's build
// Fatals, and the second caller must get past the lock and reach its own
// build (two marker lines). On a leaked lock the child's second caller blocks
// until its -test.timeout, and the parent fails with the child's output,
// which holds the panic line.
func TestKeepDiskRaftLockReleasedFatal(t *testing.T) {
	const marker = "keepdisk-lock-test: build reached"
	if os.Getenv("MANGOSIM_TEST_KEEP_LOCK") == "fatal" {
		keepRaftBuild = keepLockBuild("fatal", marker)
		t.Run("first caller's build fails", func(t *testing.T) {
			keepRaft(t, 2)
		})
		t.Run("second caller fails on its own", func(t *testing.T) {
			keepRaft(t, 2)
		})
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestKeepDiskRaftLockReleasedFatal$", "-test.count=1", "-test.timeout=30s")
	cmd.Env = append(os.Environ(), "MANGOSIM_TEST_KEEP_LOCK=fatal")
	out, err := cmd.CombinedOutput()
	// The child fails by design (its first caller Fatals); err is shown, not checked.
	if n := strings.Count(string(out), marker); n != 2 {
		t.Fatalf("the second caller did not reach its build after the first caller's failed (marker lines %d, want 2; child: %v):\n%s", n, err, out)
	}
}
