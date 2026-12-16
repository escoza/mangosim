package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/nightly"
	"go.escoza.com/mangosim/raftguest/scenario"
	"go.escoza.com/mangosim/shard"
	"go.escoza.com/mangosim/sim"
	"go.escoza.com/mangosim/targets"
	"go.escoza.com/mangosim/targets/raft"
)

// checkHeaderModel is the writer property every trace writer must hold: the
// header of the trace file it wrote (read as every replay site reads it,
// host.ReadTraceFile) records ran, the disk model the run ran, which is not
// disk.Strict (a strict run cannot tell a writer that records the model from
// one that drops it); and the model its replay site re-derives from that
// header (rederive) is the recorded one, so the replay's Diff has no disk
// line. A writer that records another model than the run's (the
// pre-swarm-draw options, disk.Strict, a dropped field) makes a fresh trace
// refuse its own replay, or replay under another model.
func checkHeaderModel(t *testing.T, writer string, file []byte, ran disk.Model, rederive func(host.Header) (disk.Model, error)) {
	t.Helper()
	if ran == disk.Strict {
		t.Fatalf("%s: the run is strict, so the check cannot tell the models apart", writer)
	}
	h, _, err := host.ReadTraceFile(file, host.TraceForView)
	if err != nil {
		t.Fatalf("%s: %v", writer, err)
	}
	rec, err := h.DiskModel()
	if err != nil || h.Disk == "" || rec != ran {
		t.Fatalf("%s: header disk %q (%v, %v), want the run's model %v", writer, h.Disk, rec, err, ran)
	}
	re, err := rederive(h)
	if err != nil {
		t.Fatalf("%s: re-deriving the model from the header: %v", writer, err)
	}
	if re != rec {
		t.Fatalf("%s: the replay re-derives %v from the header (args %q), but the header records %v", writer, re, h.Args, rec)
	}
	got := h
	got.Disk = re.String()
	if d := h.Diff(got); len(d) > 0 {
		t.Fatalf("%s: Diff of the re-derived model: %q", writer, d)
	}
}

// raftRederive is the model a raft replay site runs (mangosim replay, -from, the
// fork replays, the nightly's confirmations: optionsFromHeader).
func raftRederive(h host.Header) (disk.Model, error) {
	ho, err := optionsFromHeader(h, io.Discard)
	if err != nil {
		return disk.Model{}, err
	}
	return ho.o.Model(), nil
}

// checkHeaderTarget is the step 7 writer property beside checkHeaderModel:
// the trace file a writer wrote names, in Header.Target, the registry target
// that ran (the one string targets.Lookup accepts), so `mangosim replay`
// dispatches on it. want names it; "" never passes, because a writer that
// drops the field makes its traces read as pre-step-7 raft traces.
func checkHeaderTarget(t *testing.T, writer string, file []byte, want string) {
	t.Helper()
	h, _, err := host.ReadTraceFile(file, host.TraceForView)
	if err != nil {
		t.Fatalf("%s: %v", writer, err)
	}
	if h.Target != want {
		t.Fatalf("%s: header Target %q, want the registry name %q", writer, h.Target, want)
	}
}

// Every raft trace writer in mangosim records the model its run ran, and the
// replay re-derives the same one from the header: mangosim sweep with and
// without -swarm (the raft target's Artifacts), the nightly's cases
// (caseTarget.Artifacts) and mangosim replay -branch's forks (replayBranch).
// mangosim exec is TestExecReplayRecordedModel, raftsim
// TestRaftsimReplayDiskModel and sim TestReplayRecordedDiskModel.
func TestHeaderWritersRoundTrip(t *testing.T) {
	fake := []byte("not a real guest")
	ext4Linux := disk.Model{FS: disk.FSExt4, FsyncErr: disk.FsyncErrLinux}
	oc := &shard.Outcome{Trace: []byte("0.000000000 sim x\n")}

	// mangosim sweep -swarm: the drawn model, not the sweep's own options.
	sw := sim.Defaults()
	sw.Swarm, sw.SwarmModes = true, []string{host.SwarmModeFsyncErr}
	sw.FS = disk.FSXFS
	var seed uint64
	var ran disk.Model
	for s := uint64(1); s <= 100 && seed == 0; s++ {
		ro, _, err := scenario.Resolve(s, sw, scenario.GuestOf(fake))
		if err != nil {
			t.Fatal(err)
		}
		if ro.FsyncErr != disk.FsyncErrPosix {
			seed, ran = s, ro.Model()
		}
	}
	if seed == 0 {
		t.Fatal("no seed in 1..100 draws a non-posix -fsyncerr")
	}
	swarm := raft.New(sim.SeedSpec{Wasm: fake, O: sw})
	checkHeaderModel(t, "sweep -swarm", swarm.Artifacts(seed, oc)["trace.txt"], ran, raftRederive)
	checkHeaderTarget(t, "sweep -swarm", swarm.Artifacts(seed, oc)["trace.txt"], "raft")

	// mangosim sweep without -swarm: the sweep's own options.
	po := sim.Defaults()
	scenario.ApplyModel(&po, ext4Linux)
	plain := raft.New(sim.SeedSpec{Wasm: fake, O: po})
	checkHeaderModel(t, "sweep", plain.Artifacts(3, oc)["trace.txt"], ext4Linux, raftRederive)
	checkHeaderTarget(t, "sweep", plain.Artifacts(3, oc)["trace.txt"], "raft")

	// The nightly's case artifacts, built the way the nightly builds them
	// (resolveCase), so the header names the registry target whose flags
	// parsed the case's options.
	nrt, err := targets.Lookup(defaultTargetName)
	if err != nil {
		t.Fatal(err)
	}
	cs, err := resolveCase(nrt, ".", nightly.Case{Name: "writer-case", Seed: 5, Expect: nightly.ExpectClean}, "regression")
	if err != nil {
		t.Fatal(err)
	}
	ct := &caseTarget{wasm: fake, cases: []*caseSpec{cs}}
	checkHeaderModel(t, "nightly", ct.Artifacts(0, oc)["trace.txt"], cs.opts.Model(), raftRederive)
	checkHeaderTarget(t, "nightly", ct.Artifacts(0, oc)["trace.txt"], "raft")

	// mangosim replay -branch: the fork of a trace recorded under ext4+linux,
	// written by replayBranch, records ext4+linux and replays identical.
	if testing.Short() {
		return
	}
	wasmPath, wasm := buildRaft(t)
	trace, _ := seedTraceModel(t, wasm, 2, 3, 6*time.Second, ext4Linux)
	dir, _ := branchTraces(t, wasmPath, trace, "2s", "1:1")
	fork := filepath.Join(dir, "fork-2-2s-1.trace")
	raw, err := os.ReadFile(fork)
	if err != nil {
		t.Fatal(err)
	}
	checkHeaderModel(t, "replay -branch", raw, ext4Linux, raftRederive)
	checkHeaderTarget(t, "replay -branch", raw, "raft")
	if rc, so, se := replayArgs(t, wasmPath, fork); (rc != 0 && rc != 1) || !strings.Contains(so, "trace identical to "+fork) {
		t.Fatalf("replay of the ext4+linux fork: rc=%d, want it identical\n%s\n%s", rc, so, se)
	}
}

// mangosim exec under MANGOSIM_FAULTS=disk-linux records the run's model
// (posix+linux for a non-crash binary; writeExecTrace), and a replay or shrink re-run (loadExecRun,
// replayExec) takes the model from the header, not from the profile table:
// the profile's failed-fsync model is overwritten with the recorded one, the
// FS comes from it, and the build check compares against it, so a header
// whose recorded model differs from what the profile table says is neither
// refused nor re-run under the table's model.
func TestExecReplayRecordedModel(t *testing.T) {
	wasm := buildTestWasm(t, filepath.Join(testWd, classifyDir))
	rc, out, rep := runExec(t, classifyDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:1", "MANGOSIM_FAULTS": "disk-linux"}, "-test.run=^TestFail$")
	tt := testByName(rep, "TestFail")
	if rc != 1 || tt == nil || len(tt.Seeds) != 1 || tt.Seeds[0].Trace == "" {
		t.Fatalf("exit %d, %+v, want exit 1 and TestFail's recorded trace\n%s", rc, tt, out)
	}
	trace := tt.Seeds[0].Trace
	raw := readTraceBytes(t, trace)
	ran := execModel(execProfiles["disk-linux"], disk.FSPosix)
	checkHeaderModel(t, "exec disk-linux", raw, ran, execReplayModel)
	h, body, err := host.ReadTraceFile(raw, host.TraceForView)
	if err != nil {
		t.Fatal(err)
	}
	x, err := loadExecRun(trace, h, "", "", execHostWarn, false, io.Discard)
	if err != nil {
		t.Fatalf("loadExecRun of a fresh disk-linux trace: %v", err)
	}
	if x.model != ran || x.prof.Disk.FsyncErr != ran.FsyncErr {
		t.Fatalf("loadExecRun: model %v, profile fsyncerr %v; want %v", x.model, x.prof.Disk.FsyncErr, ran)
	}
	var so, se bytes.Buffer
	if rc := replayExec(trace, h, body, "", "", execHostWarn, nil, &so, &se, false); rc != 1 || !strings.Contains(so.String(), "identical trace") {
		t.Fatalf("replay of a fresh disk-linux trace: rc %d, want 1 (identical, failing)\n%s%s", rc, so.String(), se.String())
	}

	// The recorded model differs from the profile table's (xfs+posix here,
	// against the recorded posix+linux): the header's wins in every place the
	// re-run reads it.
	other := disk.Model{FS: disk.FSXFS, FsyncErr: disk.FsyncErrPosix}
	h2 := h
	h2.Disk = other.String()
	p := filepath.Join(t.TempDir(), "trace.txt")
	if err := os.WriteFile(p, h2.Marshal(body), 0o644); err != nil {
		t.Fatal(err)
	}
	h2, body2, err := host.ReadTraceFile(readTraceBytes(t, p), host.TraceForView)
	if err != nil {
		t.Fatal(err)
	}
	x, err = loadExecRun(p, h2, "", "", execHostWarn, false, io.Discard)
	if err != nil {
		t.Fatalf("loadExecRun of a header recording %v: %v", other, err)
	}
	if x.model != other || x.prof.Disk.FsyncErr != other.FsyncErr {
		t.Fatalf("loadExecRun of a header recording %v: model %v, profile fsyncerr %v (the profile table's, not the header's)", other, x.model, x.prof.Disk.FsyncErr)
	}
	if c := x.hostConfig(context.Background(), host.CrashSeeded, nil, nil, nil); c.Disk.FS != other.FS {
		t.Fatalf("re-run config FS = %v, want the recorded %v", c.Disk.FS, other.FS)
	}
	so.Reset()
	se.Reset()
	if rc := replayExec(p, h2, body2, "", "", execHostWarn, nil, &so, &se, false); rc == 2 || strings.Contains(se.String(), "refusing") {
		t.Fatalf("replay of a header recording %v: rc %d, refused (the build check compared against another model)\n%s%s", other, rc, so.String(), se.String())
	}
}
