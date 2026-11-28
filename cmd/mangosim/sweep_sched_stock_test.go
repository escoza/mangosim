package main

import (
	"bytes"
	"flag"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/raftguest/scenario"
	"go.escoza.com/mangosim/sim"
)

// A swarm that draws the sched mode on a guest built without the sched set
// does not apply the draw (the guest runs fifo), so the drawn run's header
// args, plan and replay command carry no -schedmode, and `mangosim replay` and
// `raftsim -plan` of the seed work on that same guest.
func TestSwarmSchedDrawOnStockGuestReplays(t *testing.T) {
	wasmPath, wasm := buildRaft(t)
	if host.SchedMode(wasm) != "" {
		t.Skip("the test guest has the sched set")
	}
	o := sim.Defaults()
	o.Swarm, o.SwarmModes, o.Bugs = true, []string{host.SwarmModeSched}, "nosync"
	seed := uint64(0)
	for s := uint64(1); s < 500 && seed == 0; s++ {
		if c := host.SwarmDraw(s, o.SwarmSpace()); strings.HasPrefix(c.Sched, "pct:") {
			seed = s
		}
	}
	if seed == 0 {
		t.Fatal("no seed draws a pct sched mode")
	}
	guest := scenario.GuestOf(wasm)
	out, err := scenario.Run(wasm, seed, o)
	if err != nil {
		t.Fatal(err)
	}
	if out.Swarm == nil || !strings.HasPrefix(out.Swarm.Sched, "pct:") {
		t.Fatalf("the recorded draw lost its sched: %+v", out.Swarm)
	}
	has := func(what string, args []string) {
		t.Helper()
		if slices.Contains(args, "-schedmode") {
			t.Errorf("%s holds -schedmode on a guest without the sched set: %v", what, args)
		}
	}
	has("outcome options", sim.Args(out.Options))
	if cmd := scenario.ReplayCommand(seed, out.Options, guest); strings.Contains(cmd, "-schedmode") {
		t.Errorf("replay command: %s", cmd)
	}
	// The trace header, as raftsim -trace writes it.
	hargs, choice, err := scenario.SwarmHeaderArgs(seed, []string{"-swarm", "-swarm-modes", "sched", "-bug", "nosync"}, o, guest)
	if err != nil {
		t.Fatal(err)
	}
	has("header args", hargs)
	h := host.NewHeader(wasm, seed, hargs, out.Options.Model())
	h.Swarm = choice
	tracePath := filepath.Join(t.TempDir(), "trace.txt")
	if err := os.WriteFile(tracePath, h.Marshal(out.Result.Trace), 0o644); err != nil {
		t.Fatal(err)
	}
	var rso, rse bytes.Buffer
	code := replayCmd([]string{"-wasm", wasmPath, tracePath}, &rso, &rse)
	if (code != 0 && code != 1) || !strings.Contains(rso.String(), "replay: trace identical") {
		t.Errorf("replay rc=%d\n%s\n%s", code, rso.String(), rse.String())
	}
	// raftsim -plan: the plan's args, then the plan.
	p, err := scenario.PlanFor(seed, o, guest)
	if err != nil {
		t.Fatal(err)
	}
	has("plan args", p.Args)
	po := sim.Defaults()
	pfs := flag.NewFlagSet("plan", flag.ContinueOnError)
	resolve := sim.Register(pfs, &po)
	if err := pfs.Parse(p.Args); err != nil || resolve() != nil {
		t.Fatalf("plan args %v: %v", p.Args, err)
	}
	po.Plan = p
	pr, err := scenario.Run(wasm, p.Seed, po)
	if err != nil {
		t.Fatalf("-plan run: %v", err)
	}
	if pr.Result.TraceHash != out.Result.TraceHash {
		t.Errorf("plan run hash %s, swarm run %s", pr.Result.TraceHash, out.Result.TraceHash)
	}
}
