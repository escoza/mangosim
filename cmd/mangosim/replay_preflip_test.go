package main

// The pre-flip fixtures (testdata/preflip, see its README.md) are traces
// recorded at b2a99bc3 (the WP4 branch; the simulator code is main's) with no
// -fs/-fsyncerr: the strict disk model. Every mangosim replay site replays its
// fixture here and must reproduce it — also after the disk-model default
// flips (WP4): a site that leaks either half of the new default (the -fs
// filesystem profile or the -fsyncerr failed-fsync model) into a pre-flip
// trace fails here. The raft fixtures are faulted runs on which each half
// alone diverges (see testdata/preflip/README.md); the execfsync fixture is
// a run of a guest test whose outcome and trace differ between the two
// failed-fsync models; the execnone fixture covers the armless path
// (MANGOSIM_FAULTS=none), where the run's whole model is host.Config.Disk.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/checker"
	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/sim"
)

// preflipTrace reads and parses one fixture, and checks the committed body
// against the hash its header pins: a fixture that does not match its own
// header is a broken oracle, not a replay result.
func preflipTrace(t *testing.T, name string) (host.Header, []byte) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "preflip", name))
	if err != nil {
		t.Fatalf("read the pre-flip fixture %s (record it per testdata/preflip/README.md): %v", name, err)
	}
	h, body, err := host.ReadTraceFile(raw, host.TraceForView)
	if err != nil {
		t.Fatalf("parse the pre-flip fixture %s: %v", name, err)
	}
	if s := sha256.Sum256(body); hex.EncodeToString(s[:]) != h.TraceSHA256 {
		t.Fatalf("fixture %s: body sha %s does not match the header's trace_sha256 %s", name, hex.EncodeToString(s[:]), h.TraceSHA256)
	}
	return h, body
}

// execHeaderForReplay returns the fixture header as loadExecRun may see it on
// this checkout. Exec headers pin the exact host build, Go toolchain and
// guest bytes (loadExecRun's Diff is hard, with no warn-and-compare mode),
// and every checkout stamps its own host version, so the fixture's host and
// go fields cannot survive the trip. The recorded guest cannot either: an
// exec trace's op faults target op indices of one binary and its body hash
// pins that binary's every byte, and the fixture's binary was built by go
// test without -trimpath (see testdata/preflip/README.md), so its bytes pin
// the recording box's absolute paths and no checkout rebuilds them. The
// header is therefore re-pinned to this tree's own -trimpath build of the
// fixture's module (which links only the standard library, so later mangosim
// PRs cannot move it) and to this checkout's package directory. What still
// pins the recorded run is the mount hash
// (this checkout's package directory and zoneinfo must hash to the recorded
// one), the plan, the args, the env and the body.
func execHeaderForReplay(t *testing.T, want host.Header, wasm []byte, pkgDir string) host.Header {
	t.Helper()
	h := want
	// h's own Exec map: h := want copied the struct, not the map, and the
	// re-pins below must not reach the caller's recorded Exec.
	h.Exec = maps.Clone(want.Exec)
	if h.Exec == nil {
		h.Exec = map[string]string{}
	}
	h.Host, h.Go = host.HostVersion(), runtime.Version()
	s := sha256.Sum256(wasm)
	h.GuestSHA256 = hex.EncodeToString(s[:])
	// The preflip fixtures were recorded without a guest_dir, so the
	// recorded Exec["dir"] (an absolute path on the box that recorded
	// them) is the only directory resolveExecMount tries — and, with no
	// guest_dir, also the prefix of every guest path the mount hash
	// covers. As recorded, the fixtures load only on that box, in that
	// job's directory (found there by accident while the recording's
	// scratch dir survives autoclean; everywhere else loadExecRun
	// refuses). Re-pin dir to this checkout's package directory and keep
	// the recorded guest paths under guest_dir, so the mount hash still
	// covers the same layout; the time zone database likewise
	// (zoneinfo_src re-pinned to this box's own, whose bytes the mount
	// hash and zoneinfo_sha256 still pin: the same Go toolchain ships
	// the same database — a different one is a re-record, per
	// testdata/preflip/README.md).
	if h.Exec["guest_dir"] == "" {
		h.Exec["guest_dir"] = h.Exec["dir"]
	}
	h.Exec["dir"] = pkgDir
	if z, _, _, err := execZoneinfo(os.Getenv); err == nil && z != "" {
		h.Exec["zoneinfo_src"] = z
	}
	return h
}

// TestExecHeaderForReplayCopiesExec pins that the header execHeaderForReplay
// returns carries its own Exec map: the helper re-pins dir and guest_dir by
// writing into h.Exec, and h := want copies the Header struct but not its
// map, so without a clone those writes land in the caller's recorded header
// too — a later check against want then reads what the helper wrote, not
// what the fixture recorded — and a nil Exec panics. Only dir and guest_dir
// are asserted: zoneinfo_src depends on the box.
func TestExecHeaderForReplayCopiesExec(t *testing.T) {
	const pkgDir = "/this/checkout/pkg"
	t.Run("caller's map is unchanged", func(t *testing.T) {
		want := host.Header{Exec: map[string]string{"dir": "/recorded/dir"}}
		before := map[string]string{"dir": "/recorded/dir"}
		got := execHeaderForReplay(t, want, []byte("wasm"), pkgDir)
		if !maps.Equal(want.Exec, before) {
			t.Fatalf("execHeaderForReplay wrote into the caller's Exec map: want %v, got %v", before, want.Exec)
		}
		if d := got.Exec["dir"]; d != pkgDir {
			t.Fatalf("the returned header's Exec[dir] is %q, want this checkout's package directory %q", d, pkgDir)
		}
		if g := got.Exec["guest_dir"]; g != "/recorded/dir" {
			t.Fatalf("the returned header's Exec[guest_dir] is %q, want the recorded /recorded/dir", g)
		}
	})
	t.Run("guest_dir already recorded", func(t *testing.T) {
		want := host.Header{Exec: map[string]string{"dir": "/recorded/dir", "guest_dir": "/g"}}
		before := map[string]string{"dir": "/recorded/dir", "guest_dir": "/g"}
		got := execHeaderForReplay(t, want, []byte("wasm"), pkgDir)
		if !maps.Equal(want.Exec, before) {
			t.Fatalf("execHeaderForReplay wrote into the caller's Exec map: want %v, got %v", before, want.Exec)
		}
		if g := got.Exec["guest_dir"]; g != "/g" {
			t.Fatalf("the returned header's Exec[guest_dir] is %q, want the recorded /g kept as is", g)
		}
	})
	t.Run("nil Exec", func(t *testing.T) {
		want := host.Header{}
		got := execHeaderForReplay(t, want, []byte("wasm"), pkgDir)
		if want.Exec != nil {
			t.Fatalf("execHeaderForReplay put a map in the caller's nil Exec: %v", want.Exec)
		}
		if d := got.Exec["dir"]; d != pkgDir {
			t.Fatalf("the returned header's Exec[dir] is %q, want this checkout's package directory %q", d, pkgDir)
		}
	})
}

// preflipExecRun drives the exec header path both exec entry points share:
// loadExecRun (exec_shrink.go:52), which replayExec (exec.go:1509) and
// shrinkExecCmd (exec_shrink.go:207) both call first: it Diff-checks the
// header against the build, resolves the package mount, and looks up the
// fault profile the trace names. dir is the fixture's package directory.
func preflipExecRun(t *testing.T, name, dir string) *execRun {
	t.Helper()
	want, _ := preflipTrace(t, name)
	wasmPath := buildTestWasm(t, filepath.Join(testWd, dir), "-trimpath", "-buildvcs=false")
	wasm, err := os.ReadFile(wasmPath)
	if err != nil {
		t.Fatal(err)
	}
	x, err := loadExecRun(filepath.Join("testdata", "preflip", name), execHeaderForReplay(t, want, wasm, filepath.Join(testWd, dir)), wasmPath, "", execHostWarn, false, io.Discard)
	if err != nil {
		t.Fatalf("loadExecRun of the fixture (the header path replayExec and shrink -exec share): %v", err)
	}
	return x
}

// preflipExecDrive runs the fixture for real through execRun.run — the path
// a replay's or a shrink's re-run takes (exec_shrink.go:126) — with the
// header's own plan, and returns the run, its host.Result and its outcome.
// This is the disk model the re-run actually arms: host.Config.Disk (what
// host.Run builds the disks from, and the only model source when the run
// arms nothing) plus the arm the profile builds inside the fault window
// (disk.SetMode copies the failed-fsync model, not the FS profile, so the
// FS half lives on the config alone). The context deadline bounds a
// livelock (a run that never ends fails the test, not the 10m timeout).
func preflipExecDrive(t *testing.T, name, dir string) (*execRun, *host.Result, outcome) {
	t.Helper()
	x := preflipExecRun(t, name, dir)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	r, oc := x.run(ctx, x.crash, x.h.Plan)
	if r == nil {
		t.Fatalf("execRun.run of the fixture returned no result (class %s)", oc.Class)
	}
	return x, r, oc
}

// assertStrictDiskModel fails unless the run's disks ended in the strict
// model the fixture was recorded under: Result.DiskModel names the disks'
// fault models, so an FS-profile leak on host.Config.Disk shows as
// "fs=ext4" here whatever the arm did (SetMode never copies FS).
func assertStrictDiskModel(t *testing.T, name string, r *host.Result) {
	t.Helper()
	if want := "fsync=posix torn=off"; r.DiskModel != want {
		t.Fatalf("%s re-runs under disk model %q, want %q (the model it was recorded under; the run's config must keep seeding the strict model, not the new default)", name, r.DiskModel, want)
	}
}

// preflipFsyncErrCounts reads the two counts out of the fixture's recorded
// error line ("second fd's N fsync errors after M failed fsyncs of the
// first"): M > 0 is what makes the fixture feel a failed-fsync-model leak
// (under FsyncErrLinux the second descriptor's first fsync reports the
// pending writeback error, whether or not its own draw fails).
func preflipFsyncErrCounts(t *testing.T, body []byte) (n2, n1 int) {
	t.Helper()
	m := regexp.MustCompile(`second fd's (\d+) fsync errors after (\d+) failed fsyncs of the first`).FindSubmatch(body)
	if m == nil {
		t.Fatalf("the execfsync fixture's body has no fsync-model probe failure line (re-record it per testdata/preflip/README.md)")
	}
	for _, d := range m[1] {
		n2 = n2*10 + int(d-'0')
	}
	for _, d := range m[2] {
		n1 = n1*10 + int(d-'0')
	}
	return n2, n1
}

// preflipInconclusiveTail ends the verdict line replay.go's reportReplay
// prints for an identical run that is INCONCLUSIVE.
const preflipInconclusiveTail = ", and the run is INCONCLUSIVE: a check could not decide, so this is not a pass (exit 1)"

// wantNoAckedOpReplay checks the verdict of a replay of raft.txt (seed 24)
// or fork.txt (seed 112). Every op of both runs failed or timed out
// (ok_w=0 ok_r=0), and both stop at 12s, before the guest asks for the
// logs, so the one reason is checker.NoAckedOp (checker SPEC.md
// invariant 22): exit 1 as INCONCLUSIVE, never a pass. The reason and the
// verdict line are matched as whole stdout lines, and the verdict line
// must carry the reproduction text same, so a violating, differing or
// refused replay (which prints another verdict line or none) fails here.
func wantNoAckedOpReplay(t *testing.T, what string, rc int, so, se *bytes.Buffer, same string) {
	t.Helper()
	var reasons, verdicts []string
	for _, l := range strings.Split(so.String(), "\n") {
		if r, ok := strings.CutPrefix(l, "  INCONCLUSIVE "); ok {
			reasons = append(reasons, r)
		}
		if strings.HasPrefix(l, "  replay: ") {
			verdicts = append(verdicts, l)
		}
	}
	okVerdict := len(verdicts) == 1 && strings.HasSuffix(verdicts[0], preflipInconclusiveTail) && strings.Contains(verdicts[0], same)
	if rc != sim.ReplayInconclusive.ExitCode() || len(reasons) != 1 || reasons[0] != checker.NoAckedOp || !okVerdict {
		t.Fatalf("%s: rc=%d with reasons %q and verdict lines %q, want rc=%d, the one line %q and one verdict line with %q ending %q\nstdout:\n%sstderr:\n%s",
			what, rc, reasons, verdicts, sim.ReplayInconclusive.ExitCode(), "  INCONCLUSIVE "+checker.NoAckedOp, same, preflipInconclusiveTail, so.String(), se.String())
	}
}

// TestPreflipReplayRaft is the raft site: replayFileRelax reads the trace
// (replay.go:145) and parses its args into options (replay.go:282). The
// fixture's hard header diff against this tree's guest must be empty, and
// the replay must end in "trace identical". The fixture is a faulted run on
// which the strict model diverges from ext4 (the -fs half of the flip) and
// from the linux failed-fsync model (the -fsyncerr half) each alone, so a
// leak of either half into the replay fails this test.
func TestPreflipReplayRaft(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the raft guest")
	}
	const name = "raft.txt"
	want, _ := preflipTrace(t, name)
	wasmPath, wasm := buildRaft(t)
	if hard, _ := want.DiffSplit(host.NewHeader(wasm, want.Seed, want.Args, disk.Strict)); len(hard) > 0 {
		t.Fatalf("the fixture's guest does not match this tree's raft guest; re-record it per testdata/preflip/README.md:\n  %s", strings.Join(hard, "\n  "))
	}
	var so, se bytes.Buffer
	file := filepath.Join("testdata", "preflip", name)
	rc, _ := replayFileRelax(file, wasmPath, "", nightlyCache(), false, false, nil, &so, &se, false)
	wantNoAckedOpReplay(t, "mangosim replay of the fixture", rc, &so, &se, "trace identical to "+file)
	if !strings.Contains(so.String(), "trace identical to "+file) || strings.Contains(so.String(), "DIFFERS") {
		t.Fatalf("the replay did not reproduce the fixture:\n%s\n%s", so.String(), se.String())
	}
}

// TestPreflipReplayFrom is the -from resume site: loadFrom reads the trace
// (replay_fork.go:53) through the same optionsFromHeader as the plain
// replay, snapshots the recorded seed at the branch point and checks the
// rest of the trace reproduces. Both halves of the flip diverge on the
// fixture after the 2s branch point, so a leak of either fails here too.
func TestPreflipReplayFrom(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the raft guest")
	}
	const name = "raft.txt"
	preflipTrace(t, name)
	wasmPath, _ := buildRaft(t)
	var so, se bytes.Buffer
	rf := replayFromFlags{from: filepath.Join("testdata", "preflip", name), at: 2 * time.Second}
	rc := replayFrom(rf, wasmPath, nightlyCache(), &so, &se)
	wantNoAckedOpReplay(t, "mangosim replay -from of the fixture", rc, &so, &se, "trace matches "+rf.from)
	if !strings.Contains(so.String(), "trace matches "+rf.from) || strings.Contains(so.String(), "DIFFERS") {
		t.Fatalf("the resume did not reproduce the fixture:\n%s\n%s", so.String(), se.String())
	}
}

// TestPreflipReplayFork is the fork site: a fork trace (Header.Fork, written
// by mangosim replay -from -branch) reaches replayFileRelax like a plain trace
// and is replayed by replayForkTrace from its snapshot. The fork's base run
// and its branch must both reproduce, under the model the base recorded.
func TestPreflipReplayFork(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the raft guest")
	}
	const name = "fork.txt"
	preflipTrace(t, name)
	wasmPath, _ := buildRaft(t)
	var so, se bytes.Buffer
	file := filepath.Join("testdata", "preflip", name)
	rc, _ := replayFileRelax(file, wasmPath, "", nightlyCache(), false, false, nil, &so, &se, false)
	wantNoAckedOpReplay(t, "mangosim replay of the fork fixture", rc, &so, &se, "trace identical to "+file)
	if !strings.Contains(so.String(), "trace identical to "+file) || strings.Contains(so.String(), "DIFFERS") {
		t.Fatalf("the replay did not reproduce the fork fixture:\n%s\n%s", so.String(), se.String())
	}
}

// TestPreflipReplayExec is the exec replay site run for real: the fixture
// (a failing run of the faults package's TestFsyncErrModel) loads through
// loadExecRun — the header path replayExec (exec.go:1509) runs first — and
// execRun.run then re-runs the recorded (test, seed) with the header's own
// plan. The re-run must reproduce the recorded failure mode and stay on the
// strict model: the run's disks report fsync=posix torn=off (host.Config.Disk
// is the only FS source: SetMode never copies FS), and a trace line
// "EIO (pending errseq)" appears only under a linux failed-fsync model, so
// its absence pins the -fsyncerr half. The error line's two counts must
// match the recorded ones: the same plan must fail the same probe the same
// way on every checkout (the second count is what keeps the probe
// non-vacuous: at least one of the first fd's fsyncs failed).
func TestPreflipReplayExec(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the exec fixture's test binary")
	}
	const name, dir = "execfsync.txt", "testdata/exec/faults"
	want, body := preflipTrace(t, name)
	if want.Exec["faults"] != "disk" {
		t.Fatalf("the fixture names fault profile %q, want the recorded \"disk\"", want.Exec["faults"])
	}
	n2, n1 := preflipFsyncErrCounts(t, body)
	if n1 == 0 {
		t.Fatalf("the fixture recorded a run with no failed fsync on the first fd: the failed-fsync half of the flip cannot diverge on it (re-record per testdata/preflip/README.md)")
	}
	_, r, oc := preflipExecDrive(t, name, dir)
	assertStrictDiskModel(t, name, r)
	if oc.Class != clsFaultFail && oc.Class != clsFail {
		t.Fatalf("the re-run's class is %s, want a failing one (the recorded run failed)", oc.Class)
	}
	if strings.Contains(string(r.Trace), "(pending errseq)") {
		t.Fatalf("the re-run traces a pending writeback error, which only a linux failed-fsync model produces:\n%s", pendingLines(r.Trace))
	}
	wantLine := fmt.Sprintf("second fd's %d fsync errors after %d failed fsyncs of the first", n2, n1)
	if got := string(regexp.MustCompile(`second fd's \d+ fsync errors after \d+ failed fsyncs of the first`).Find(r.Trace)); got != wantLine {
		t.Fatalf("the re-run's failure line is %q, want the recorded %q (the plan must fail the same probe the same way)", got, wantLine)
	}
}

// TestPreflipExecNone is the armless exec path: a MANGOSIM_FAULTS=none trace
// (the classify fixture's deliberate failure) arms nothing, so execRun.run
// builds no arm and the run's whole disk model is host.Config.Disk — the
// one place a leak into the armless re-run can land. The re-run must fail
// the same deliberate failure on the strict model.
func TestPreflipExecNone(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the exec fixture's test binary")
	}
	const name, dir = "execnone.txt", "testdata/exec/classify"
	want, _ := preflipTrace(t, name)
	if want.Exec["faults"] != "none" || want.Plan != nil {
		t.Fatalf("the fixture is not a MANGOSIM_FAULTS=none, plan-less trace (faults %q, plan %v)", want.Exec["faults"], want.Plan != nil)
	}
	_, r, oc := preflipExecDrive(t, name, dir)
	assertStrictDiskModel(t, name, r)
	if oc.Class != clsFail {
		t.Fatalf("the re-run's class is %s, want fail (the recorded run failed its deliberate failure)", oc.Class)
	}
	if !strings.Contains(string(r.Trace), "deliberate failure") {
		t.Fatalf("the re-run does not reproduce the fixture's deliberate failure:\n%s", string(r.Trace))
	}
}

// TestPreflipShrinkExec is the shrink -exec site: shrinkExecCmd
// (exec_shrink.go:197) parses the trace through host.ReadTraceFile and
// fails closed on a trace it cannot shrink — a non-exec trace, or one with
// no fault plan — before it re-runs anything; and the exec fixture itself
// loads through the same loadExecRun the shrink calls, with the profile and
// plan the header names. As with the replay site, this proves the shrink's
// header path and its refusals, not an end-to-end shrink (which needs the
// recording's exact binary; TestPreflipReplayExec drives the re-run).
func TestPreflipShrinkExec(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the exec fixture's test binary")
	}
	t.Run("guards", func(t *testing.T) {
		raft := filepath.Join("testdata", "preflip", "raft.txt")
		var so, se bytes.Buffer
		if rc := shrinkExecCmd([]string{raft}, &so, &se); rc != 2 || !strings.Contains(se.String(), "is not a mangosim exec trace") {
			t.Fatalf("shrink -exec of a raft trace: rc=%d, want 2 with the exec-target refusal\nstdout:\n%sstderr:\n%s", rc, so.String(), se.String())
		}
		want, body := preflipTrace(t, "exec.txt")
		h := want
		h.Plan = nil
		planless := filepath.Join(t.TempDir(), "exec.txt")
		if err := os.WriteFile(planless, h.Marshal(body), 0o644); err != nil {
			t.Fatal(err)
		}
		so, se = bytes.Buffer{}, bytes.Buffer{}
		if rc := shrinkExecCmd([]string{planless}, &so, &se); rc != 2 || !strings.Contains(se.String(), "has no fault plan") {
			t.Fatalf("shrink -exec of a plan-less exec trace: rc=%d, want 2 with the no-plan refusal\nstdout:\n%sstderr:\n%s", rc, so.String(), se.String())
		}
	})
	t.Run("header", func(t *testing.T) {
		x := preflipExecRun(t, "exec.txt", "testdata/exec/faults")
		if x.h.Exec["faults"] != "disk" {
			t.Fatalf("the fixture names fault profile %q, want the recorded \"disk\"", x.h.Exec["faults"])
		}
		ops, _ := splitPlan(x.h.Plan)
		if _, err := newArm(x.prof, x.tune, ops); err != nil {
			t.Fatalf("the fixture's own plan (%d op faults) does not arm under its profile: %v", len(ops), err)
		}
	})
}

// pendingLines quotes a trace's pending-errseq lines for a failure message.
func pendingLines(trace []byte) string {
	var out []string
	for _, l := range strings.Split(string(trace), "\n") {
		if strings.Contains(l, "(pending errseq)") {
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n")
}
