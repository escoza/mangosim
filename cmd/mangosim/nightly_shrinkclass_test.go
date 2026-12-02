package main

import (
	"context"
	"flag"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/checker"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/nightly"
	"go.escoza.com/mangosim/raftguest/scenario"
	"go.escoza.com/mangosim/sim"
)

// planClasses are the violation classes a plan shows on the guest, run the
// way raftsim -plan runs it (its own args).
func planClasses(t *testing.T, wasm []byte, p *host.Plan) []string {
	t.Helper()
	o := planOptions(t, p)
	o.Plan = p
	out, err := scenario.Run(wasm, p.Seed, o)
	if err != nil {
		t.Fatal(err)
	}
	return out.Report.Classes()
}

func showsClass(classes []string, want string) bool {
	return slices.ContainsFunc(classes, func(c string) bool { return checker.ClassIs(c, want) })
}

// The nightly's own hitShrinker (shrinkClass) on the real raft guest, with
// a small budget like the guard tests (review 311: every other test swaps
// in a model shrinker, so nothing ran the `-class` the per-class shrink
// rests on):
//   - a class the seed plan shows is kept: the plan is written at out, its
//     log next to it (shrunk.json: shrink.log; shrunk.2.json: shrink.2.log)
//     says it kept that class, and the written plan still shows it;
//   - a class the seed plan does not show fails, and writes no plan. Without
//     -class, mangosim shrink would keep the plan's first class instead and
//     succeed, so the nightly would sign and file the asked class with
//     another class's minimal plan.
//
// Seed 2: at stream layout 3 seed 1's plan shows no violation; seed 2, the
// lowest of 1-30 that shows one, shows state machine safety, acked write
// lost and linearizability, and not election safety.
func TestNightlyShrinkClassRealGuest(t *testing.T) {
	// The shrink and every planClasses run check in this process, so raise
	// the checker's 20 s porcupine budget, which a loaded box can outrun
	// mid-shrink (#212 review 317; R25: no test depends on load).
	old := checker.LinTimeout
	checker.LinTimeout = 5 * time.Minute
	t.Cleanup(func() { checker.LinTimeout = old })
	wasmPath, wasm := buildRaft(t)
	o := sim.Defaults()
	fs := flag.NewFlagSet("seed", flag.ContinueOnError)
	resolve := sim.Register(fs, &o)
	if err := fs.Parse([]string{"-faults", "3", "-bug", "nosync", "-mix", "powerall=1"}); err != nil {
		t.Fatal(err)
	}
	if err := resolve(); err != nil {
		t.Fatal(err)
	}
	start, err := scenario.PlanFor(2, o, scenario.GuestOf(wasm))
	if err != nil {
		t.Fatal(err)
	}
	classes := planClasses(t, wasm, start)
	if len(classes) == 0 {
		t.Fatal("seed 2 under -bug nosync -mix powerall=1 shows no violation: the test needs one")
	}
	t.Logf("seed plan shows %q", classes)

	n := &nightlyRun{cfg: &nightly.Config{ShrinkBudget: 6, SeedTimeout: 5 * time.Minute}, runDir: t.TempDir(), runID: "n1",
		wasmPath: wasmPath, cache: nightlyCache(), ctx: context.Background(), hitDeadline: time.Now().Add(time.Hour)}
	rec := &nightly.HitRecord{Hit: nightly.Hit{Run: "n1", Seed: 2}, Dir: "hits/seed-2"}
	writePlan(t, n, path.Join(rec.Dir, "faults.json"), start)
	file := func(name string) string { return filepath.Join(n.runDir, "hits", "seed-2", name) }

	// Shown classes: the first one into shrunk.json, the last one (the
	// first again when there is only one) into shrunk.2.json.
	for _, tc := range []struct{ class, out, log string }{
		{classes[0], "shrunk.json", "shrink.log"},
		{classes[len(classes)-1], "shrunk.2.json", "shrink.2.log"},
	} {
		ok, note := n.shrinkClass(rec, tc.class, path.Join(rec.Dir, tc.out))
		log, err := os.ReadFile(file(tc.log))
		if err != nil {
			t.Fatalf("%s: no %s: %v", tc.class, tc.log, err)
		}
		if !ok {
			t.Fatalf("%s: shrink failed: %s\n%s", tc.class, note, log)
		}
		if !strings.Contains(string(log), `keeping "`+tc.class+`"`) {
			t.Errorf("%s: %s does not say it kept the class:\n%s", tc.class, tc.log, log)
		}
		b, err := os.ReadFile(file(tc.out))
		if err != nil {
			t.Fatalf("%s: plan not written at %s: %v", tc.class, tc.out, err)
		}
		p, _, err := host.ParsePlan(b)
		if err != nil {
			t.Fatal(err)
		}
		if got := planClasses(t, wasm, p); !showsClass(got, tc.class) {
			t.Errorf("%s: the shrunk plan %s shows %q, not the class it was shrunk for", tc.class, tc.out, got)
		}
		if kinds := n.planKinds(path.Join(rec.Dir, tc.out)); len(kinds) > len(start.Faults) {
			t.Errorf("%s: shrunk plan has kinds %v, more faults than the seed's %d", tc.class, kinds, len(start.Faults))
		}
	}

	// A class the plan does not show.
	absent := ""
	for _, c := range []string{"election safety", "linearizability", "leader completeness", "state machine safety", "log matching"} {
		if !showsClass(classes, c) {
			absent = c
			break
		}
	}
	if absent == "" {
		t.Fatalf("the seed plan shows every candidate class %q", classes)
	}
	ok, note := n.shrinkClass(rec, absent, path.Join(rec.Dir, "shrunk.3.json"))
	log, _ := os.ReadFile(file("shrink.3.log"))
	if ok {
		t.Fatalf("shrinking for %q, which the plan does not show, succeeded (note %q):\n%s", absent, note, log)
	}
	if !strings.Contains(note, "shrink exited") {
		t.Errorf("note %q, want the shrink's exit code", note)
	}
	if !strings.Contains(string(log), "does not show") {
		t.Errorf("shrink.3.log does not say the plan lacks the class:\n%s", log)
	}
	if _, err := os.Stat(file("shrunk.3.json")); err == nil {
		t.Error("a failed shrink wrote a plan")
	}
}
