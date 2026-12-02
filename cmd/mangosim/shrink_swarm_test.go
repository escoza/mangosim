package main

import (
	"bytes"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/raftguest/scenario"
	"go.escoza.com/mangosim/sim"
)

// Q6, end to end: `mangosim shrink -seed N -swarm` draws seed N's configuration,
// shrinks the resulting ordinary plan, and writes a plan that
//   - carries the drawn flags and no -swarm (so it replays anywhere),
//   - is exactly what shrinking the same seed with those flags typed out gives,
//   - still violates when run the way `raftsim -plan` runs it.
//
// Seed 2 under -swarm -bug nosync draws 3 servers, 4 clients, 10 faults and
// a mix with power loss; the planted bug violates on it (see
// TestSweepSwarmPlanReplays).
func TestShrinkCmdSwarmSeed(t *testing.T) {
	wasmPath, wasm := buildRaft(t)
	const seed = 2
	dir := t.TempDir()
	swarmOut := filepath.Join(dir, "swarm.json")
	var so, se bytes.Buffer
	args := []string{"-wasm", wasmPath, "-seed", "2", "-swarm", "-bug", "nosync", "-budget", "10", "-q", "-o", swarmOut}
	if rc := shrinkRun1(args, &so, &se, shrinkLimits{}, new(int)); rc != 0 {
		t.Fatalf("mangosim shrink -seed %d -swarm: rc=%d\n%s\n%s", seed, rc, so.String(), se.String())
	}
	b, err := os.ReadFile(swarmOut)
	if err != nil {
		t.Fatal(err)
	}
	p, _, err := host.ParsePlan(b)
	if err != nil {
		t.Fatal(err)
	}

	// The drawn flags are in the plan, -swarm is not.
	base := sim.Defaults()
	base.Swarm, base.Bugs = true, "nosync"
	ro, choice, err := scenario.Resolve(seed, base, scenario.GuestWithSched(false))
	if err != nil {
		t.Fatal(err)
	}
	if choice.Faults == 0 || p.Seed != seed {
		t.Fatalf("seed %d: draw %+v, plan seed %d: the test does not exercise a shrink", seed, choice, p.Seed)
	}
	joined := strings.Join(p.Args, " ")
	if strings.Contains(joined, "swarm") {
		t.Errorf("shrunk plan args hold swarm: %v", p.Args)
	}
	for _, want := range []string{"-bug nosync", "-servers 3", "-clients 4"} {
		if !strings.Contains(joined, want) {
			t.Errorf("shrunk plan args %v lack %q (drawn flags: %v)", p.Args, want, sim.Args(ro))
		}
	}
	if len(p.Faults) >= choice.Faults {
		t.Errorf("shrink removed nothing: %d faults of %d drawn", len(p.Faults), choice.Faults)
	}

	// Typing the drawn flags by hand shrinks to the identical plan.
	typedOut := filepath.Join(dir, "typed.json")
	targs := append([]string{"-wasm", wasmPath, "-seed", "2", "-budget", "10", "-q", "-o", typedOut}, sim.Args(ro)...)
	var so2, se2 bytes.Buffer
	if rc := shrinkRun1(targs, &so2, &se2, shrinkLimits{}, new(int)); rc != 0 {
		t.Fatalf("shrink with typed flags: rc=%d\n%s\n%s", rc, so2.String(), se2.String())
	}
	tb, _ := os.ReadFile(typedOut)
	if !bytes.Equal(b, tb) {
		t.Errorf("-swarm and the drawn flags typed out shrank to different plans:\n%s\nvs\n%s", b, tb)
	}

	// The written plan, run as raftsim -plan runs it, still violates.
	po := sim.Defaults()
	pfs := flag.NewFlagSet("plan", flag.ContinueOnError)
	resolve := sim.Register(pfs, &po)
	if err := pfs.Parse(p.Args); err != nil || resolve() != nil {
		t.Fatalf("plan args %v: %v", p.Args, err)
	}
	po.Plan = p
	out, err := scenario.Run(wasm, p.Seed, po)
	if err != nil {
		t.Fatal(err)
	}
	if !out.Bad() {
		t.Errorf("the shrunk plan no longer violates: %s", out.Report.Summary())
	}
	t.Logf("seed %d: %d drawn faults -> %d; args %v", seed, choice.Faults, len(p.Faults), p.Args)
}
