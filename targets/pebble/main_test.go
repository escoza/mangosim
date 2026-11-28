package pebble

// Scenario tests: build the guest with `mangosim build` (it applies the compat
// entries for pebble/v2 v2.1.7 and procfs v0.10.1; a plain wasip1 go build
// does not) and run it under the host (one pebble server, one client node,
// -servers 1).

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/raftguest/scenario"
	"go.escoza.com/mangosim/sim"

	"go.escoza.com/mangosim/targets/pebble/check"
)

var wasm []byte

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "pebble")
	if err != nil {
		panic(err)
	}
	out := filepath.Join(dir, "pebble.wasm")
	cmd := exec.Command("bash", "../../adapters/pebble/build.sh", out)
	if b, err := cmd.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "building pebble guest: %v\n%s", err, b)
		os.Exit(1)
	}
	if wasm, err = os.ReadFile(out); err != nil {
		panic(err)
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// fullMix is the fault mix of the target line (README "Sweep target").
const fullMix = "kill=3,power=3,slowdisk=1,clock=1"

// opts is the registered disk arm: -fs ext4, -torn ordered, -fsyncerr linux
// (the rows README-pebble-fidelity.md says match Linux), faults from mix.
func opts(t *testing.T, faults int, mix string) sim.RaftOptions {
	o := sim.Defaults()
	o.Servers, o.Faults = 1, faults
	o.FS, o.FsyncErr = disk.FSExt4, disk.FsyncErrLinux
	o.Torn, o.TornProfile = true, disk.TornOrdered
	if mix != "" {
		if err := host.ParseMix(mix, &o.Mix); err != nil {
			t.Fatal(err)
		}
		o.MixSpec = mix
	}
	return o
}

// warm compiles the guest for o before a deadline starts: the first host.Run
// of a process compiles it, a minute or more under -race on a loaded box
// (host/watchdog_test.go warmCtx). Precompile is a pool hit once warm; o.Ctx is
// set on the warm copy only to give the compile the context-done checks the run
// has (they are part of the compiled module).
func warm(t *testing.T, o sim.RaftOptions) {
	t.Helper()
	wc, stop := context.WithCancel(context.Background())
	defer stop()
	o.Ctx = wc
	if err := host.Precompile(wasm, scenario.Config(1, o)); err != nil {
		t.Fatal(err)
	}
}

func run(t *testing.T, seed uint64, o sim.RaftOptions) (*scenario.Outcome, *check.Report) {
	t.Helper()
	warm(t, o)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	o.Ctx = ctx
	out, err := scenario.Run(wasm, seed, o)
	if err != nil {
		t.Fatal(err)
	}
	return out, check.Check(out.Result.Trace, check.Config{Servers: 1})
}

// Fault-free: the workload really runs (writes acked, the dump reopen finds
// them all, flushes, compactions and WAL rotations happen, the client reaches
// CLIENT DONE) and nothing is flagged.
func TestFaultFreeClean(t *testing.T) {
	out, r := run(t, 1, opts(t, 0, ""))
	t.Log(r.Summary())
	if out.Bad() || !r.OK() || len(r.Warnings) != 0 {
		t.Fatalf("fault-free seed 1 not clean: %s / %v", r.Summary(), out.Report.Violations)
	}
	s := r.Stats
	if !s.Done || !s.Dumped || s.Acked == 0 || s.Puts == 0 || s.Effects < s.Acked {
		t.Fatalf("vacuous or incomplete run: %s", r.Summary())
	}
	if s.Flushes < 3 || s.Compactions < 1 || s.WALs < 3 {
		t.Fatalf("no flush/compaction/WAL pressure: %s", r.Summary())
	}
}

// The deadline starts after the compile: on a Compiler that has compiled
// nothing, warm compiles the guest, and the run under the deadline compiles
// nothing more (a Fast run takes the warm runtime from the pool).
func TestDeadlineStartsAfterCompile(t *testing.T) {
	c, err := host.NewCompiler("")
	if err != nil {
		t.Fatal(err)
	}
	o := opts(t, 0, "")
	o.Compiler = c
	warm(t, o)
	n := c.Compiles()
	if n == 0 {
		t.Fatal("warm compiled nothing: the deadline would start before the compile")
	}
	run(t, 1, o)
	if m := c.Compiles(); m != n {
		t.Fatalf("the run under the deadline compiled %d more times", m-n)
	}
}
