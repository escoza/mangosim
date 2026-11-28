package e2e

import (
	"slices"
	"strings"
	"testing"

	"go.escoza.com/mangosim/raftguest/scenario"
	"go.escoza.com/mangosim/sim"
)

// flagNames are the flag names (without "-") in args.
func flagNames(args []string) []string {
	var n []string
	for _, a := range args {
		if strings.HasPrefix(a, "-") {
			n = append(n, strings.TrimLeft(a, "-"))
		}
	}
	return n
}

// The guest accepts every flag scenario.Config passes it with each knob
// that adds one on (-liveness: -client-stop and -dump; -getput; -bug), and
// runs a real workload under -liveness: before the fix every node exited 2
// at boot (ops=0) and the overnight sweep counted 872,000 such runs ok.
func TestEveryScenarioFlagRunsOps(t *testing.T) {
	o := sim.Defaults()
	o.Faults, o.Liveness, o.GetPut, o.Bugs = 0, true, true, "nosync"
	cfg := scenario.Config(1, o)
	got := append(flagNames(cfg.Args(0)), flagNames(cfg.Args(o.Servers))...)
	for _, f := range []string{"id", "n", "read", "role", "getput", "bug", "client-stop", "dump"} {
		if !slices.Contains(got, f) {
			t.Fatalf("scenario.Config passes %v; the test misses -%s (update its knobs)", got, f)
		}
	}
	out, err := scenario.Run(wasm, 1, o)
	if err != nil {
		t.Fatal(err)
	}
	r := out.Report
	if len(r.Vacuous) > 0 || strings.Contains(string(out.Result.Trace), " exit 2\n") {
		t.Fatalf("a node rejected a flag: vacuous %q", r.Vacuous)
	}
	if out.Bad() || r.Ops < 100 || r.Dumps != 3 || r.Liveness == nil || len(r.Liveness.Inconclusive) > 0 {
		t.Fatalf("no real liveness run: %s, liveness %+v", r.Summary(), r.Liveness)
	}
}

// A flag the guest does not define makes the run vacuous: inconclusive, a
// warning, never a clean pass, and no violation either.
func TestRejectedFlagIsVacuous(t *testing.T) {
	o := sim.Defaults()
	o.Faults, o.ExtraArgs = 0, []string{"-no-such-flag"}
	out, err := scenario.Run(wasm, 1, o)
	if err != nil {
		t.Fatal(err)
	}
	r := out.Report
	if out.Bad() || r.Ops != 0 || len(r.Vacuous) != 5 || !slices.Contains(r.Inconclusive(), r.Vacuous[1]) ||
		!strings.Contains(r.Vacuous[1], "n0.0 exited 2 at 0s") {
		t.Fatalf("vacuous %q, inconclusive %q, %s; want ops=0 plus 4 usage exits, inconclusive, no violation", r.Vacuous, r.Inconclusive(), r.Summary())
	}
}
