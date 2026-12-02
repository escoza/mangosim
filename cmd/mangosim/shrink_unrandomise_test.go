package main

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"go.escoza.com/mangosim/checker"
	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/raftguest/scenario"
	"go.escoza.com/mangosim/sim"
)

// planOptions parses a plan's args the way raftsim -plan does.
func planOptions(t *testing.T, p *host.Plan) sim.RaftOptions {
	t.Helper()
	o := sim.Defaults()
	fs := flag.NewFlagSet("plan", flag.ContinueOnError)
	resolve := sim.Register(fs, &o)
	if err := fs.Parse(p.Args); err != nil || resolve() != nil {
		t.Fatalf("plan args %v: %v", p.Args, err)
	}
	return o
}

func lineWith(out, prefix string) string {
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, prefix) {
			return l
		}
	}
	return ""
}

// Q6 PR 3, end to end: the swarm plan a sweep writes for seed 2 under
// -swarm -bug nosync (PR 2's fixture: faults.json is PlanFor of the seed,
// TestSweepSwarmPlanReplays) shrinks with its drawn knobs un-randomised.
//   - Every knob the draw set is reset, or "needed" (and then resetting it
//     in the shrunk plan really loses the class), or "not tried" (a knob
//     that shapes the seeded draw while the plan still needs a fault).
//   - The written args carry exactly the knobs left, and the plan replays
//     (shrinkRun1's rc 0 is its replay check: same trace hash).
//   - Marked derived, the same plan also gets its draw knobs reset, and the
//     written generator is the draw of the reset options.
//
// The planted nosync bug needs a power loss, so on the stock guest a plan
// keeps one fault; the rate-only result (raft-wal #32: only -enospc left)
// needs the raft-wal guest and is shown in the PR, not here.
func TestShrinkCmdSwarmPlan(t *testing.T) {
	wasmPath, wasm := buildRaft(t)
	const seed = 2
	base := sim.Defaults()
	base.Swarm, base.Bugs = true, "nosync"
	g := scenario.GuestOf(wasm)
	start, err := scenario.PlanFor(seed, base, g)
	if err != nil {
		t.Fatal(err)
	}
	ro, _, err := scenario.Resolve(seed, base, g)
	if err != nil {
		t.Fatal(err)
	}
	drawn := scenario.NonDefaultKnobs(ro)
	var nonDraw, draw int
	for _, k := range drawn {
		if k.Draw {
			draw++
		} else {
			nonDraw++
		}
	}
	if nonDraw == 0 || draw == 0 {
		t.Fatalf("seed %d draws knobs %+v: the test needs both kinds", seed, drawn)
	}
	dir := t.TempDir()
	for _, derived := range []bool{false, true} {
		sp := start.Clone()
		sp.Derived = derived
		in, out := filepath.Join(dir, "faults.json"), filepath.Join(dir, "shrunk.json")
		if err := os.WriteFile(in, sp.Marshal(), 0o644); err != nil {
			t.Fatal(err)
		}
		var so, se bytes.Buffer
		if rc := shrinkRun1([]string{"-wasm", wasmPath, "-plan", in, "-budget", "24", "-q", "-o", out}, &so, &se, shrinkLimits{}, new(int)); rc != 0 {
			t.Fatalf("derived=%v: mangosim shrink rc=%d\n%s\n%s", derived, rc, so.String(), se.String())
		}
		line := lineWith(so.String(), "un-randomised: ")
		if line == "" || lineWith(so.String(), "args: ") == "" {
			t.Fatalf("derived=%v: no un-randomised/args lines:\n%s", derived, so.String())
		}
		t.Logf("derived=%v: %s", derived, line)
		b, _ := os.ReadFile(out)
		p, _, err := host.ParsePlan(b)
		if err != nil {
			t.Fatal(err)
		}
		fo := planOptions(t, p)
		left := map[string]string{}
		for _, k := range scenario.NonDefaultKnobs(fo) {
			left[k.Flag] = k.Value
		}
		resets := 0
		for _, k := range drawn {
			v, kept := left[k.Flag]
			switch {
			case !kept:
				resets++
				if !strings.Contains(line, k.Flag+" "+k.Value+" -> ") {
					t.Errorf("derived=%v: %s reset but not in %q", derived, k.Flag, line)
				}
			case v != k.Value:
				t.Errorf("derived=%v: %s is %q, neither drawn %q nor default", derived, k.Flag, v, k.Value)
			case k.Draw && !derived && len(p.Faults) > 0:
				if !strings.Contains(line, "not tried: ") || !strings.Contains(line[strings.Index(line, "not tried: "):], k.Flag) {
					t.Errorf("draw knob %s kept with faults left, not listed as not tried: %q", k.Flag, line)
				}
			default:
				// Needed: the shrunk plan with it reset loses the class.
				if !strings.Contains(line, "needed: ") {
					t.Errorf("derived=%v: %s kept but not needed in %q", derived, k.Flag, line)
				}
				o2 := scenario.ResetKnobs(fo, k.Flag)
				q := p.Clone()
				if k.Draw {
					if q.Gen, err = scenario.DrawOf(q.Seed, o2); err != nil {
						t.Fatal(err)
					}
				}
				o2.Plan = q
				r, err := scenario.Run(wasm, q.Seed, o2)
				if err == nil {
					for _, c := range r.Report.Classes() {
						if checker.ClassIs(c, "state machine safety") {
							t.Errorf("derived=%v: %s said needed, but the plan without it still violates", derived, k.Flag)
						}
					}
				}
			}
		}
		if resets == 0 {
			t.Errorf("derived=%v: no knob reset", derived)
		}
		if derived {
			if !p.Derived {
				t.Error("a derived start wrote a non-derived plan")
			}
			want, err := scenario.DrawOf(p.Seed, fo)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(p.Gen, want) {
				t.Errorf("written generator %+v, the draw of the written args is %+v", p.Gen, want)
			}
			drawReset := false
			for _, k := range drawn {
				if _, kept := left[k.Flag]; k.Draw && !kept {
					drawReset = true
				}
			}
			if !drawReset {
				t.Errorf("derived start: no draw knob reset: %q", line)
			}
		} else if !reflect.DeepEqual(p.Gen, start.Gen) {
			t.Errorf("no draw knob reset, but the generator changed: %+v, was %+v", p.Gen, start.Gen)
		}
	}

	// -unrandomise=false: the knobs stay as drawn.
	out := filepath.Join(dir, "plain.json")
	in := filepath.Join(dir, "faults.json")
	os.WriteFile(in, start.Marshal(), 0o644)
	var so, se bytes.Buffer
	if rc := shrinkRun1([]string{"-wasm", wasmPath, "-plan", in, "-budget", "4", "-q", "-unrandomise=false", "-o", out}, &so, &se, shrinkLimits{}, new(int)); rc != 0 {
		t.Fatalf("-unrandomise=false: rc=%d\n%s\n%s", rc, so.String(), se.String())
	}
	b, _ := os.ReadFile(out)
	p, _, err := host.ParsePlan(b)
	if err != nil {
		t.Fatal(err)
	}
	if got := scenario.NonDefaultKnobs(planOptions(t, p)); !reflect.DeepEqual(got, drawn) {
		t.Errorf("-unrandomise=false: knobs %+v, drawn %+v", got, drawn)
	}
	if strings.Contains(so.String(), "un-randomised") {
		t.Errorf("-unrandomise=false printed an un-randomised line:\n%s", so.String())
	}
}

// R4 under the ext4+linux default (WP4): `mangosim shrink` of a run that names
// the strict model (-fs posix -fsyncerr posix), from -seed or from the plan
// such a run writes, keeps that model. -fsyncerr differs from the default
// (linux) there, but it is half of a model the run chose (a swarm never
// draws -fs), so it is no un-randomise knob: the written args keep
// -fsyncerr posix and no un-randomised line names it. Resetting it would
// write -fs posix -fsyncerr linux, a model neither the user nor a sweep ran.
func TestShrinkKeepsExplicitModel(t *testing.T) {
	wasmPath, wasm := buildRaft(t)
	strict := append(append([]string(nil), planted...), "-fs", "posix", "-fsyncerr", "posix")
	o := planOptions(t, &host.Plan{Args: strict})
	if o.Model() != disk.Strict {
		t.Fatalf("args %v: model %v, want the strict model", strict, o.Model())
	}
	seed := uint64(0)
	for s := uint64(1); s <= 30 && seed == 0; s++ {
		if r, err := scenario.Run(wasm, s, o); err == nil && len(r.Report.Violations) > 0 {
			seed = s
		}
	}
	if seed == 0 {
		t.Fatalf("no seed in 1..30 violates under %v: the test shrinks nothing", strict)
	}
	start, err := scenario.PlanFor(seed, o, scenario.GuestOf(wasm))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	in := filepath.Join(dir, "faults.json")
	if err := os.WriteFile(in, start.Marshal(), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name string
		args []string
	}{
		{"-seed", append([]string{"-seed", fmt.Sprint(seed)}, strict...)},
		{"-plan", []string{"-plan", in}},
	} {
		out := filepath.Join(dir, strings.TrimPrefix(c.name, "-")+".json")
		args := append([]string{"-wasm", wasmPath, "-budget", "8", "-o", out}, c.args...)
		var so, se bytes.Buffer
		if rc := shrinkRun1(args, &so, &se, shrinkLimits{}, new(int)); rc != 0 {
			t.Fatalf("%s: mangosim shrink rc=%d\n%s\n%s", c.name, rc, so.String(), se.String())
		}
		for _, l := range strings.Split(so.String(), "\n") {
			if strings.Contains(l, "un-randomised") && strings.Contains(l, "-fsyncerr") {
				t.Errorf("%s (seed %d): un-randomise touched the chosen model: %q", c.name, seed, l)
			}
		}
		b, err := os.ReadFile(out)
		if err != nil {
			t.Fatal(err)
		}
		p, _, err := host.ParsePlan(b)
		if err != nil {
			t.Fatal(err)
		}
		if m := planOptions(t, p).Model(); m != disk.Strict {
			t.Errorf("%s (seed %d): written plan args %v run %v, want the strict model", c.name, seed, p.Args, m)
		}
		if j := " " + strings.Join(p.Args, " ") + " "; !strings.Contains(j, " -fsyncerr posix ") || !strings.Contains(j, " -fs posix ") {
			t.Errorf("%s (seed %d): written plan args %v lack -fs posix -fsyncerr posix", c.name, seed, p.Args)
		}
	}
}
