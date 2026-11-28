package main

import (
	"flag"
	"io"
	"slices"
	"strings"
	"testing"

	"go.escoza.com/mangosim/raftguest/scenario"
	"go.escoza.com/mangosim/sim"
	"go.escoza.com/mangosim/targets/raft"
)

// -schedmode random is the default order, so it must not change the sweep run
// id (older results stay valid); fifo and each pct depth are different sweeps.
func TestSweepRunIDSchedMode(t *testing.T) {
	base := sweepRunID(t, nil)
	for _, v := range []string{"random", ""} {
		if got := sweepRunID(t, []string{"-schedmode=" + v}); got != base {
			t.Errorf("-schedmode=%q changed the run id", v)
		}
	}
	seen := map[string]string{base: "default"}
	for _, v := range []string{"fifo", "pct:0", "pct:1", "pct:4", "pct:16"} {
		id := sweepRunID(t, []string{"-schedmode=" + v})
		if prev, dup := seen[id]; dup {
			t.Errorf("-schedmode=%s has the run id of %s", v, prev)
		}
		seen[id] = v
	}
}

// An invalid mode is refused at flag-resolution time, with the flag's name.
func TestSchedModeRejected(t *testing.T) {
	for _, v := range []string{"lifo", "pct", "pct:", "pct:17", "pct:04", "pct:-1", "FIFO"} {
		fs := flag.NewFlagSet("sweep", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		_, resolve := raft.Target.Flags(fs)
		if err := fs.Parse([]string{"-schedmode=" + v}); err != nil {
			t.Fatal(err)
		}
		if err := resolve(); err == nil || !strings.Contains(err.Error(), "schedmode") {
			t.Errorf("-schedmode=%s: err = %v, want a schedmode error", v, err)
		}
	}
}

// The mode survives the option-args round trip that header args, plans, shrink
// and the nightly use; the default writes nothing, so those stay as they were.
func TestSchedModeOptionArgs(t *testing.T) {
	for _, v := range []string{"", "random"} {
		o := sim.Defaults()
		o.Sched = v
		if slices.Contains(sim.Args(o), "-schedmode") {
			t.Errorf("Sched %q writes -schedmode", v)
		}
	}
	for _, v := range []string{"fifo", "pct:4"} {
		o := sim.Defaults()
		o.Sched = v
		args := sim.Args(o)
		fs := flag.NewFlagSet("replay", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		back := sim.Defaults()
		resolve := sim.Register(fs, &back)
		if err := fs.Parse(args); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		if err := resolve(); err != nil {
			t.Fatal(err)
		}
		if back.Sched != v {
			t.Errorf("round trip of %q gave %q (args %v)", v, back.Sched, args)
		}
		if cmd := scenario.ReplayCommand(1, o, scenario.GuestWithSched(true)); !strings.Contains(cmd, " -schedmode "+v) {
			t.Errorf("ReplayCommand lacks -schedmode %s: %s", v, cmd)
		}
	}
}
