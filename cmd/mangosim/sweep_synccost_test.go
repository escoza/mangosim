package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/shard"
)

// synccostArmOpts is the fsync-cost plan's arm4 (its step 0 item 1 and
// "Test plan" T7): the pebble target's one server with the
// supervisor's restart-on-exit, 4 faults of the disk-full mix, and the ext4 disk
// arm (-fs ext4, -torn -tornprofile ordered, -fsyncerr linux), no EIO or ENOSPC.
func synccostArmOpts() []string {
	return []string{
		"-target", "pebble", "-servers", "1",
		"-restart-on-exit", "-restart-max", "3",
		"-faults", "4",
		"-mix", "kill=3,power=3,slowdisk=1,clock=1,diskfull=3",
		"-eio", "0", "-enospc", "0",
		"-torn", "-tornprofile", "ordered",
		"-fsyncerr", "linux", "-fs", "ext4",
	}
}

// The user path of the fsync-cost plan, through `mangosim sweep`: seeds
// 613005:613006 of arm4 under -seed-timeout 2m -seed-timeout-preempt. With the
// fsync cost (disk.fsProfile.syncCost; PR B) every fsync of pebble's disk-full
// retry loop advances virtual time, the disk-full window ends and both seeds
// finish: neither record has an error and the sweep exits 0. Without the cost
// the loop never reaches a scheduler step, so -seed-timeout alone never fires
// (step 0's control ran 17m with no record) and the preemptive bound ends
// seed 613006 with a "timeout:" error: the record errors and the sweep exits
// 2; the test fails naming the seed. Seed 613005 passes on the old code too,
// so the test also checks that 613006 drew the disk-full fault
// (host.FDiskFull among Record.Faults): the fault draw that puts it in the
// retry loop. A draw change that drops the fault from 613006 fails here,
// loudly, instead of turning the test into one that the old code passes. The
// guest is built as targets/pebble builds it (adapters/pebble/build.sh:
// `mangosim build` applies the pebble and procfs compat entries; a plain
// wasip1 go build does not).
func TestSweepSyncCostEndsDiskFullRetry(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the pebble guest and runs two seeds under -seed-timeout-preempt; on the e2e list")
	}
	wasmPath := filepath.Join(t.TempDir(), "pebble.wasm")
	if b, err := exec.Command("bash", "../../adapters/pebble/build.sh", wasmPath).CombinedOutput(); err != nil {
		t.Fatalf("building pebble guest: %v\n%s", err, b)
	}
	dir := t.TempDir()
	// The sweep runs as a child process, so the guard below can kill it. An
	// in-process sweep (sweep) could not be stopped from here: a seed's run
	// takes context.Background as its parent (targets/pebble: RunBounded) and
	// shard.Run reads its context only between seeds.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// -j 1: measured on purpose. A same-box A/B (st2-ab-before2 vs
	// st2-ab-after, pg) ran the sweep at -j 2 and it was slower than at
	// -j 1 (42.33 s vs 28.71 s): the two seeds' sims contend for the box's
	// cores instead of overlapping waits, so the run keeps -j 1 and the
	// seeds stay serial.
	extra := []string{"-j", "1", "-seed-timeout", "2m", "-seed-timeout-preempt"}
	args := append([]string{"-test.run=^TestSweepSyncCostHelper$", "--"}, sweepArgs(wasmPath, dir, "613005:613006", synccostArmOpts(), extra...)...)
	cmd := exec.CommandContext(ctx, os.Args[0], args...)
	cmd.Env = append(os.Environ(), "MANGOSIM_SWEEP_HELPER=1")
	var so, se bytes.Buffer
	cmd.Stdout, cmd.Stderr = &so, &se
	cmd.WaitDelay = 30 * time.Second // after a kill, Wait returns once the pipes are given up
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()
	select {
	case <-waited:
	// Two seeds at -j 1, each stopped by the preemptive bound at about 2m: the
	// bound itself is broken if the sweep is still running here.
	case <-time.After(10 * time.Minute):
		cancel() // kills the sweep with its running seed; no goroutine outlives the test
		<-waited
		t.Fatalf("sweep still running after 10m with -seed-timeout 2m -seed-timeout-preempt: no bound stopped a runaway seed (sweep killed)\n%s%s", so.String(), se.String())
	}
	rc := cmd.ProcessState.ExitCode()
	sums, err := filepath.Glob(filepath.Join(dir, "pebble", "*", "*", "summary.jsonl"))
	if err != nil || len(sums) != 1 {
		t.Fatalf("summaries %v (%v), want one\nrc %d\n%s%s", sums, err, rc, so.String(), se.String())
	}
	sb, err := os.ReadFile(sums[0])
	if err != nil {
		t.Fatalf("reading %s: %v\nrc %d\n%s%s", sums[0], err, rc, so.String(), se.String())
	}
	recs, err := shard.ReadSummary(sb)
	if err != nil || len(recs) != 2 {
		t.Fatalf("records %d (%v), want 2: both seeds finish\nrc %d\n%s%s", len(recs), err, rc, so.String(), se.String())
	}
	seen := make(map[uint64]bool, len(recs))
	for _, rec := range recs {
		t.Logf("seed %d: faults %v, steps %d, virt_end %s, error %q", rec.Seed, rec.Faults, rec.Steps, rec.VirtEnd, rec.Error)
		if rec.Seed != 613005 && rec.Seed != 613006 {
			t.Errorf("record for seed %d, want 613005 or 613006", rec.Seed)
		}
		if seen[rec.Seed] {
			t.Errorf("two records for seed %d, want one per seed", rec.Seed)
		}
		seen[rec.Seed] = true
	}
	// 613006 is the seed that catches the old code, and it can catch it only
	// through its draw: the disk-full fault must be among the kinds it
	// exercised (Record.Faults), else no retry loop starts and the old code
	// passes it. A necessary condition only: 613005 draws the fault too and
	// still passes on the old code (what matters is when its window falls),
	// so a draw change that moves the fault without dropping it is caught
	// only by a run on a build without the cost, which this test cannot make.
	// An errored record lists no faults (shard.Run fills them from the
	// finished run); the rc check below reports that error.
	var catching *shard.Record
	for i := range recs {
		if recs[i].Seed == 613006 {
			catching = &recs[i]
		}
	}
	if catching == nil {
		t.Fatalf("no record for seed 613006 (the seed that catches the old code)\n%s%s", so.String(), se.String())
	}
	if catching.Error == "" && !slices.Contains(catching.Faults, host.FDiskFull) {
		t.Errorf("seed 613006 exercised faults %v, want %s among them: without the disk-full fault the old code passes this seed and the test no longer catches it", catching.Faults, host.FDiskFull)
	}
	// The exit code is the one check on the runs: a record with an error (the
	// preemptive bound's "timeout:" on the old code) or an inconclusive check
	// makes it 2 (sweepCmd), and its stderr names the errored seeds.
	if rc != 0 {
		msg := fmt.Sprintf("sweep rc %d, want 0 (step 0: runs=2 bad=0 errors=0 inconclusive=0)", rc)
		for _, rec := range recs {
			if shard.WallStopped(rec.Error) {
				msg += fmt.Sprintf("\nseed %d: stopped by the wall-time bound (-seed-timeout 2m, preempt): %q: the fsync cost did not end the disk-full retry loop", rec.Seed, rec.Error)
			}
		}
		t.Errorf("%s\n%s%s", msg, so.String(), se.String())
	}
}

// TestSweepSyncCostHelper is the child of TestSweepSyncCostEndsDiskFullRetry:
// the Go helper-process pattern (testdata/exec/execproc). It does nothing in
// a normal run; asked through the environment, it runs the sweep named after
// the `--` of its command line and exits with the sweep's rc, so the parent
// can kill it.
func TestSweepSyncCostHelper(t *testing.T) {
	if os.Getenv("MANGOSIM_SWEEP_HELPER") != "1" {
		return
	}
	i := slices.Index(os.Args, "--")
	if i < 0 {
		os.Exit(2)
	}
	os.Exit(sweepCmd(os.Args[i+1:], os.Stdout, os.Stderr))
}
