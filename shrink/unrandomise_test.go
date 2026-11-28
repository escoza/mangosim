package shrink

import (
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/host"
)

// keepsClassFixture is TestShrinkKeepsClass's run: the bug needs faults 1
// and 4, two clients and a late client stop.
func keepsClassFixture() (Candidate, Test, Options) {
	test := func(c Candidate) ([]string, string, error) {
		switch {
		case has(c, 1) && has(c, 4):
			for _, e := range c.Plan.Faults {
				if e.ID == 4 && e.Dur.D() < 500*time.Millisecond {
					return []string{"election safety"}, "short", nil
				}
			}
			if c.Workload.Clients == 1 {
				return nil, "clean", nil
			}
			if c.Workload.ClientStop != 0 && c.Workload.ClientStop < 9*time.Second {
				return nil, "clean", nil
			}
			return []string{"linearizability", "log matching (stored entries)"}, "bug", nil
		case has(c, 1):
			return []string{"election safety"}, "other", nil
		}
		return nil, "clean", nil
	}
	return Candidate{Plan: plan(6)}, test, Options{Class: "log matching", Budget: 50, Clients: 3,
		ClientStart: 2 * time.Second, ClientStop: 16 * time.Second}
}

func durOf(v string) host.Dur { d, _ := time.ParseDuration(v); return host.Dur(d) }

// mergeFixture is TestShrinkMergeRetime's run: two isolations that merge
// once the pause moves 150ms earlier.
func mergeFixture() (Candidate, Test, Options) {
	s := durOf
	p := &host.Plan{Format: host.PlanFormat, Version: host.PlanVersion, Seed: 1, Faults: []host.FaultEvent{
		{ID: 5, At: s("2s"), Kind: host.FIsolate, Dur: s("1s")},
		{ID: 4, At: s("2.5s"), Kind: host.FIsolate, Dur: s("1.5s"), OneWay: true},
		{ID: 3, At: s("6s"), Kind: host.FPause, Nodes: []int{2}, Dur: s("1s")},
		{ID: 1, At: s("7s"), Kind: host.FKill, Nodes: []int{2}, Dur: s("1s")},
	}}
	test := func(c Candidate) ([]string, string, error) {
		var iso []host.FaultEvent
		var pause *host.FaultEvent
		for i, e := range c.Plan.Faults {
			switch e.Kind {
			case host.FIsolate:
				iso = append(iso, e)
			case host.FPause:
				pause = &c.Plan.Faults[i]
			}
		}
		if pause == nil || pause.Dur != s("1s") {
			return nil, "", nil
		}
		if len(iso) == 2 && pause.At == s("6s") {
			return []string{"log matching (stored entries)"}, "orig", nil
		}
		if len(iso) == 1 && iso[0].At == s("2s") && iso[0].Dur == s("2s") && !iso[0].OneWay && iso[0].ID == 4 && pause.At == s("5.85s") {
			return []string{"log matching (stored entries)"}, "merged", nil
		}
		return []string{"linearizability"}, "other", nil
	}
	return Candidate{Plan: p}, test, Options{Budget: 50}
}

// With no knobs (or only knobs already at their default) shrinking is
// exactly what it was before un-randomising existed: the same runs, steps,
// best run and derived list as the goldens taken on origin/main 5b01c65.
func TestShrinkNoKnobsUnchanged(t *testing.T) {
	golden := []struct {
		name    string
		fixture func() (Candidate, Test, Options)
		runs    int
		id      string
		steps   []string
		derived []string
	}{
		{"keeps-class", keepsClassFixture, 25, "bug", []string{"drop faults [0]", "drop faults [2 3]", "drop faults [5]",
			"halve fault 1 (partition) window", "halve fault 1 (partition) window", "halve fault 1 (partition) window",
			"halve fault 4 (partition) window", "halve fault 4 (partition) window", "clients 2",
			"client stop 11.3s", "client stop 10.1s", "client stop 9.5s", "client stop 9.2s"}, nil},
		{"merge", mergeFixture, 15, "merged", []string{"drop faults [1]",
			"merge faults 5+4 (isolate-leader) into id 4 at 2s for 2s, fault 3 moved -150ms"},
			[]string{"merge faults 5+4 (isolate-leader) into id 4 at 2s for 2s, fault 3 moved -150ms"}},
	}
	atDefault := []Knob{{Flag: "-eio", Value: "", Default: ""}, {Flag: "-servers", Value: "3", Default: "3", Draw: true}}
	for _, g := range golden {
		for _, knobs := range [][]Knob{nil, atDefault} {
			c, test, o := g.fixture()
			c.Knobs = knobs
			runs := 0
			counted := func(c Candidate) ([]string, string, error) { runs++; return test(c) }
			r, err := Shrink(c, counted, o)
			if err != nil {
				t.Fatal(err)
			}
			if r.Runs != g.runs || runs != g.runs || r.ID != g.id || strings.Join(r.Steps, "|") != strings.Join(g.steps, "|") ||
				strings.Join(r.Derived, "|") != strings.Join(g.derived, "|") {
				t.Errorf("%s, knobs %v: runs %d (counted %d) id %s\nsteps %q\nderived %q", g.name, knobs, r.Runs, runs, r.ID, r.Steps, r.Derived)
			}
		}
	}
}

// swarmKnobs is a swarm run's knobs, in the order the command builds them
// (modes, rates, then the draw knobs).
func swarmKnobs() []Knob {
	return []Knob{
		{Flag: "-fsyncerr", Value: "linux"},
		{Flag: "-tornprofile", Value: "ordered"},
		{Flag: "-eio", Value: "0.00131"},
		{Flag: "-enospc", Value: "0.002"},
		{Flag: "-drop", Value: "0.000417"},
		{Flag: "-fsynclat", Value: "4.2ms"},
		{Flag: "-servers", Value: "5", Default: "3", Draw: true},
		{Flag: "-mix", Value: "partition=1,oneway=0,leader=4,kill=2,power=0,powerall=0,pause=3,clock=1,slowdisk=0", Draw: true},
		{Flag: "-faults", Value: "9", Default: "6", Draw: true},
	}
}

func knob(c Candidate, flag string) Knob {
	for _, k := range c.Knobs {
		if k.Flag == flag {
			return k
		}
	}
	return Knob{}
}

// The rate-only bug (raft-wal #32's shape): the run fails iff -enospc is
// on, whatever the faults. Un-randomising resets every other knob, keeps
// -enospc, drops every fault, and only then resets the draw knobs, which
// mark the plan derived; all within budget.
func TestShrinkUnrandomise(t *testing.T) {
	runs := 0
	test := func(c Candidate) ([]string, string, error) {
		runs++
		for _, k := range c.Knobs {
			if k.Draw && k.AtDefault() && len(c.Plan.Faults) > 0 {
				t.Errorf("draw knob %s reset with %d faults left in a non-derived plan", k.Flag, len(c.Plan.Faults))
			}
		}
		if !knob(c, "-enospc").AtDefault() {
			return []string{"store append refused"}, c.key(), nil
		}
		return nil, "clean", nil
	}
	var log strings.Builder
	r, err := Shrink(Candidate{Plan: plan(5), Knobs: swarmKnobs()}, test, Options{Budget: 30, Log: &log})
	t.Logf("%s", log.String())
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range r.Best.Knobs {
		if k.Flag == "-enospc" {
			if k.Value != "0.002" {
				t.Errorf("-enospc reset to %q, the bug needs it", k.Value)
			}
		} else if !k.AtDefault() {
			t.Errorf("knob %s still %q, want its default %q", k.Flag, k.Value, k.Default)
		}
	}
	if len(r.Best.Plan.Faults) != 0 || len(r.Untried) != 0 {
		t.Errorf("faults left: %v; untried knobs %q", r.Best.Plan.Faults, r.Untried)
	}
	wantFirst := []string{"un-randomised: -fsyncerr linux -> default", "un-randomised: -tornprofile ordered -> default",
		"un-randomised: -eio 0.00131 -> default", "un-randomised: -drop 0.000417 -> default", "un-randomised: -fsynclat 4.2ms -> default"}
	if len(r.Steps) < len(wantFirst) || strings.Join(r.Steps[:len(wantFirst)], "|") != strings.Join(wantFirst, "|") {
		t.Errorf("steps %q, want them to start with %q", r.Steps, wantFirst)
	}
	wantDerived := []string{"un-randomised: -servers 5 -> 3",
		"un-randomised: -mix partition=1,oneway=0,leader=4,kill=2,power=0,powerall=0,pause=3,clock=1,slowdisk=0 -> default",
		"un-randomised: -faults 9 -> 6"}
	if strings.Join(r.Derived, "|") != strings.Join(wantDerived, "|") {
		t.Errorf("derived %q, want %q", r.Derived, wantDerived)
	}
	if r.Runs > 30 || runs != r.Runs {
		t.Errorf("runs %d (counted %d), budget 30", r.Runs, runs)
	}
}

// Draw knobs stay while a fault is needed and the plan is a subset of the
// original run; a derived start plan lets them go.
func TestShrinkUnrandomiseDrawKnobsLast(t *testing.T) {
	test := func(c Candidate) ([]string, string, error) {
		if !has(c, 1) {
			return nil, "clean", nil
		}
		return []string{"log matching"}, c.key(), nil
	}
	r, err := Shrink(Candidate{Plan: plan(4), Knobs: swarmKnobs()}, test, Options{Budget: 50, NoMerge: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Best.Plan.Faults) != 1 || len(r.Derived) != 0 {
		t.Fatalf("faults %v derived %q", r.Best.Plan.Faults, r.Derived)
	}
	if got := strings.Join(r.Untried, " "); got != "-servers -mix -faults" {
		t.Errorf("untried %q, want the draw knobs", got)
	}
	for _, k := range r.Best.Knobs {
		if k.AtDefault() == k.Draw {
			t.Errorf("knob %s (draw %v) at %q", k.Flag, k.Draw, k.Value)
		}
	}
	derivedStart := plan(4)
	derivedStart.Derived = true
	r, err = Shrink(Candidate{Plan: derivedStart, Knobs: swarmKnobs()}, test, Options{Budget: 50, NoMerge: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range r.Best.Knobs {
		if !k.AtDefault() {
			t.Errorf("derived start: knob %s still %q", k.Flag, k.Value)
		}
	}
	if len(r.Derived) != 3 {
		t.Errorf("derived start: derived %q, want the 3 draw resets", r.Derived)
	}
}

// The memo of tried runs tells candidates apart by their knobs, and clones
// do not share them.
func TestShrinkKeyHasKnobs(t *testing.T) {
	a := Candidate{Plan: plan(2), Knobs: swarmKnobs()}
	b := a.clone()
	b.Knobs[0].Value = b.Knobs[0].Default
	if a.key() == b.key() {
		t.Fatal("knob reset does not change the key")
	}
	if a.Knobs[0].Value != "linux" {
		t.Fatal("clone shares the knob slice")
	}
	if (Candidate{Plan: plan(2)}).key() != (Candidate{Plan: plan(2), Knobs: []Knob{}}).key() {
		t.Fatal("an empty knob list keys differently from none")
	}
}
