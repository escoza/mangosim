package scenario

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/sim"
)

// Every swarm dimension is a knob shrink knows (Q6 PR 3): each
// host.SwarmChoice field (but Modes, which records the space) is carried by
// exactly one swarmKnobs entry, every entry names real fields, and every
// swarm mode is drawn by some knob. Adding a field or a mode to the draw
// without a knob here fails this test; so does a stale knob.
func TestSwarmKnobsCoverChoice(t *testing.T) {
	fields := map[string]bool{}
	ct := reflect.TypeOf(host.SwarmChoice{})
	for i := 0; i < ct.NumField(); i++ {
		name, _, _ := strings.Cut(ct.Field(i).Tag.Get("json"), ",")
		if name == "" || name == "-" {
			t.Fatalf("SwarmChoice.%s has no JSON name: give it one and a knob", ct.Field(i).Name)
		}
		if name != "modes" {
			fields[name] = true
		}
	}
	carried := map[string]string{}
	flags := map[string]bool{}
	for _, k := range swarmKnobs {
		if flags[k.Flag] {
			t.Errorf("knob %s listed twice", k.Flag)
		}
		flags[k.Flag] = true
		if k.reset == nil {
			t.Errorf("knob %s has no reset", k.Flag)
		}
		for _, c := range k.Choice {
			if !fields[c] {
				t.Errorf("knob %s carries %q, not a SwarmChoice field", k.Flag, c)
			}
			if prev, ok := carried[c]; ok {
				t.Errorf("SwarmChoice field %q carried by both %s and %s", c, prev, k.Flag)
			}
			carried[c] = k.Flag
		}
		for _, m := range k.Modes {
			if !slices.Contains(host.SwarmModes, m) {
				t.Errorf("knob %s names mode %q, not in host.SwarmModes", k.Flag, m)
			}
		}
	}
	for f := range fields {
		if _, ok := carried[f]; !ok {
			t.Errorf("SwarmChoice field %q is a swarm dimension no knob carries: add it to swarmKnobs (knobs.go) so shrink un-randomises it", f)
		}
	}
	for _, m := range host.SwarmModes {
		drawn := false
		for _, k := range swarmKnobs {
			drawn = drawn || slices.Contains(k.Modes, m)
		}
		if !drawn {
			t.Errorf("swarm mode %q draws no knob: add it to a swarmKnobs entry's Modes", m)
		}
	}
	// The order of the plan document 1.1: modes, rates,
	// draw knobs, workload.
	rank := func(k SwarmKnob) int {
		switch {
		case k.Workload:
			return 3
		case k.Draw:
			return 2
		case len(k.Modes) > 0:
			return 0
		}
		return 1
	}
	for i := 1; i < len(swarmKnobs); i++ {
		if rank(swarmKnobs[i]) < rank(swarmKnobs[i-1]) {
			t.Errorf("knob %s after %s: want modes, rates, draw knobs, workload", swarmKnobs[i].Flag, swarmKnobs[i-1].Flag)
		}
	}
}

// What a draw actually sets is what the knobs reset. Over many seeds with
// every mode on, on guests with and without the sched set: resetting one
// knob changes exactly that knob's flag (to its default spelling), and
// resetting all of them gives back the base options' flags, so no drawn
// configuration survives un-randomising. A field ApplySwarm starts to set
// without a knob leaves a flag behind and fails here, even if it is not in
// SwarmChoice.
func TestSwarmKnobsResetEveryDraw(t *testing.T) {
	base := sim.Defaults()
	base.Bugs, base.ExtraArgs = "nosync", []string{"-store", "wal"} // not swarm knobs: they stay
	all := make([]string, 0, len(swarmKnobs))
	for _, k := range swarmKnobs {
		all = append(all, k.Flag)
	}
	sp := base.SwarmSpace()
	sp.Modes = host.SwarmModes
	nonDefault := map[string]int{}
	for _, g := range []Guest{GuestWithSched(false), GuestWithSched(true)} {
		for seed := uint64(1); seed <= 300; seed++ {
			o := ApplySwarm(host.SwarmDraw(seed, sp), base, g)
			args := sim.Args(o)
			if got, want := strings.Join(sim.Args(ResetKnobs(o, all...)), " "), strings.Join(sim.Args(base), " "); got != want {
				t.Fatalf("seed %d: all knobs reset gives %s, want the base %s (drawn: %v)", seed, got, want, args)
			}
			for _, k := range swarmKnobs {
				r := sim.Args(ResetKnobs(o, k.Flag))
				for _, f := range flagsOf(args, r) {
					if f != k.Flag && !(k.Workload && f == "-args") {
						t.Fatalf("seed %d: resetting %s changed %s: %v -> %v", seed, k.Flag, f, args, r)
					}
				}
			}
			for _, kv := range NonDefaultKnobs(o) {
				nonDefault[kv.Flag]++
			}
		}
	}
	// Every un-randomise knob is drawn non-default on some seed (else the
	// loop above proves nothing about it).
	for _, k := range swarmKnobs {
		if !k.Workload && nonDefault[k.Flag] == 0 {
			t.Errorf("knob %s is never drawn non-default in 600 draws", k.Flag)
		}
	}
	t.Logf("non-default knob counts over 600 draws: %v", nonDefault)
}

// flagsOf are the flags whose values differ between two sim.Args outputs.
func flagsOf(a, b []string) []string {
	va, vb := map[string]string{}, map[string]string{}
	for _, p := range []struct {
		args []string
		m    map[string]string
	}{{a, va}, {b, vb}} {
		for i := 0; i < len(p.args); i++ {
			tok := p.args[i]
			if !strings.HasPrefix(tok, "-") || strings.Contains(tok, "=") || strings.Contains(tok, " ") {
				continue
			}
			if i+1 < len(p.args) {
				p.m[tok] = p.args[i+1]
			} else {
				p.m[tok] = "true"
			}
		}
	}
	var out []string
	for f, v := range va {
		if vb[f] != v {
			out = append(out, f)
		}
	}
	for f := range vb {
		if _, ok := va[f]; !ok {
			out = append(out, f)
		}
	}
	return out
}

// A typed default run has no knobs; a swarm run lists its non-default ones
// in un-randomise order with their default spellings.
func TestNonDefaultKnobs(t *testing.T) {
	if k := NonDefaultKnobs(sim.Defaults()); len(k) != 0 {
		t.Fatalf("defaults have knobs %v", k)
	}
	o := sim.Defaults()
	o.ENOSPC, o.Servers, o.Faults, o.ExtraArgs = 0.002, 5, 0, []string{"-clients", "1"}
	got := NonDefaultKnobs(o)
	want := []KnobValue{{"-enospc", "0.002", "", false}, {"-servers", "5", "3", true}, {"-faults", "0", "6", true}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("knobs %+v, want %+v", got, want)
	}
	if r := ResetKnobs(o, "-servers", "-faults"); r.Servers != 3 || r.Faults != 6 || r.ENOSPC != 0.002 {
		t.Fatalf("reset %+v", r)
	}
}

// -fsyncerr is an un-randomise knob only under the default filesystem (R4,
// WP4): a run that names another -fs chose its whole disk model, and
// resetting -fsyncerr alone there would write a mixed model no run chose.
// Every FS x FsyncErr cell is checked against that rule, and a swarm draw
// of -fsyncerr is un-randomised over the default base and held over the
// strict one.
func TestNonDefaultKnobsHoldsChosenModel(t *testing.T) {
	d := sim.Defaults()
	cells := 0
	for _, fs := range []disk.FSProfile{disk.FSPosix, disk.FSExt4, disk.FSXFS} {
		for fe := disk.FsyncErrPosix; fe <= disk.FsyncErrLinux; fe++ {
			o := sim.Defaults()
			o.FS, o.FsyncErr = fs, fe
			var want []KnobValue
			if fs == d.FS && fe != d.FsyncErr {
				want = []KnobValue{{"-fsyncerr", fe.String(), d.FsyncErr.String(), false}}
			}
			if got := NonDefaultKnobs(o); !reflect.DeepEqual(got, want) {
				t.Errorf("fs=%v fsyncerr=%v: knobs %+v, want %+v", fs, fe, got, want)
			}
			cells++
		}
	}
	if cells != 6 || d.FS != disk.FSExt4 {
		t.Fatalf("%d cells, default fs %v: the table does not cover the rule", cells, d.FS)
	}

	// A swarm draw of -fsyncerr (the opt-in mode) over each base.
	for _, c := range []struct {
		name string
		base sim.RaftOptions
		want bool // some seed's draw is an un-randomise knob
	}{
		{"default base", sim.Defaults(), true},
		{"strict base", func() sim.RaftOptions {
			o := sim.Defaults()
			o.FS, o.FsyncErr = disk.Strict.FS, disk.Strict.FsyncErr
			return o
		}(), false},
	} {
		sp := c.base.SwarmSpace()
		sp.Modes = []string{host.SwarmModeFsyncErr}
		seen := false
		for seed := uint64(1); seed <= 60; seed++ {
			o := ApplySwarm(host.SwarmDraw(seed, sp), c.base, GuestWithSched(false))
			for _, k := range NonDefaultKnobs(o) {
				if k.Flag == "-fsyncerr" {
					seen = true
				}
			}
		}
		if seen != c.want {
			t.Errorf("%s: -fsyncerr un-randomise knob seen over 60 draws = %v, want %v", c.name, seen, c.want)
		}
	}
}

// DrawOf is the generator PlanFor writes, and nil without random faults.
func TestDrawOf(t *testing.T) {
	o := sim.Defaults()
	p, err := PlanFor(7, o, GuestWithSched(false))
	if err != nil {
		t.Fatal(err)
	}
	g, err := DrawOf(7, o)
	if err != nil || g == nil || !reflect.DeepEqual(*g, *p.Gen) {
		t.Fatalf("DrawOf %+v (%v), PlanFor's %+v", g, err, p.Gen)
	}
	o.Faults = 0
	if g, err := DrawOf(7, o); err != nil || g != nil {
		t.Fatalf("no faults: %+v %v", g, err)
	}
}
