package scenario

import (
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/sim"
)

// SwarmKnob is one dimension of a swarm draw (Q6) as the raftsim flag that
// carries it. swarmKnobs is the one list of them: shrink's un-randomise
// step (mangosim shrink) takes its knobs, their order and their resets from it,
// and TestSwarmKnobsCoverChoice fails when host.SwarmChoice or
// host.SwarmModes gains a dimension the list lacks, so a new swarm knob
// cannot be silently left out of shrinking.
type SwarmKnob struct {
	Flag string // the raftsim flag, as sim.Args writes it
	// Choice are the host.SwarmChoice fields (JSON names) the flag
	// carries; Modes the swarm modes (host.SwarmMode*) that draw it.
	Choice, Modes []string
	// Draw: the knob shapes the seeded fault draw (host.Plan.Gen), so
	// resetting it changes the run's random streams (shrink.Knob.Draw).
	Draw bool
	// Workload: a guest -args flag; shrink's workload step shrinks it
	// (toward fewer clients), so it is not an un-randomise knob.
	Workload bool
	// reset sets the knob in o to its value in d (Defaults()).
	reset func(o *sim.RaftOptions, d sim.RaftOptions)
	// held, when set, reports that the knob's value in o is part of a
	// choice the run made that un-randomising must not split (R4), so it is
	// not an un-randomise knob there (NonDefaultKnobs). d is Defaults().
	held func(o sim.RaftOptions, d sim.RaftOptions) bool
}

// swarmKnobs in un-randomise order:
// the modes, then the rates, then the draw knobs, then the clients.
var swarmKnobs = []SwarmKnob{
	// -fsyncerr is half of the disk model (FS, FsyncErr). A swarm draws it
	// over the base filesystem and never draws -fs, so a run whose -fs is
	// not the default one chose its whole model (e.g. -fs posix -fsyncerr
	// posix, disk.Strict): resetting -fsyncerr alone there would write a
	// mixed model that no run chose. Under the default filesystem the reset
	// gives the default model.
	{Flag: "-fsyncerr", Choice: []string{"fsyncerr"}, Modes: []string{host.SwarmModeFsyncErr},
		reset: func(o *sim.RaftOptions, d sim.RaftOptions) { o.FsyncErr = d.FsyncErr },
		held:  func(o sim.RaftOptions, d sim.RaftOptions) bool { return o.FS != d.FS }},
	{Flag: "-tornprofile", Choice: []string{"tornprofile"}, Modes: []string{host.SwarmModeTornProfile},
		reset: func(o *sim.RaftOptions, d sim.RaftOptions) { o.TornProfile = d.TornProfile }},
	{Flag: "-schedmode", Choice: []string{"sched"}, Modes: []string{host.SwarmModeSched},
		reset: func(o *sim.RaftOptions, d sim.RaftOptions) { o.Sched = d.Sched }},
	{Flag: "-eio", Choice: []string{"eio"}, reset: func(o *sim.RaftOptions, d sim.RaftOptions) { o.EIO = d.EIO }},
	{Flag: "-enospc", Choice: []string{"enospc"}, reset: func(o *sim.RaftOptions, d sim.RaftOptions) { o.ENOSPC = d.ENOSPC }},
	{Flag: "-lostfsync", Choice: []string{"lostfsync"}, reset: func(o *sim.RaftOptions, d sim.RaftOptions) { o.LostFsync = d.LostFsync }},
	{Flag: "-drop", Choice: []string{"drop"}, reset: func(o *sim.RaftOptions, d sim.RaftOptions) { o.Drop = d.Drop }},
	{Flag: "-fsynclat", Choice: []string{"fsynclat"}, reset: func(o *sim.RaftOptions, d sim.RaftOptions) { o.FsyncLat = d.FsyncLat }},
	{Flag: "-servers", Choice: []string{"servers"}, Draw: true, reset: func(o *sim.RaftOptions, d sim.RaftOptions) { o.Servers = d.Servers }},
	{Flag: "-mix", Choice: []string{"mix"}, Modes: []string{host.SwarmModePersistent}, Draw: true,
		reset: func(o *sim.RaftOptions, d sim.RaftOptions) { o.Mix, o.MixSpec = d.Mix, d.MixSpec }},
	{Flag: "-faults", Choice: []string{"faults"}, Draw: true, reset: func(o *sim.RaftOptions, d sim.RaftOptions) { o.Faults = d.Faults }},
	{Flag: "-clients", Choice: []string{"clients"}, Workload: true,
		reset: func(o *sim.RaftOptions, d sim.RaftOptions) {
			o.ExtraArgs = dropValueFlag(o.ExtraArgs, "clients")
			if len(o.ExtraArgs) == 0 {
				o.ExtraArgs = d.ExtraArgs
			}
		}},
}

// KnobValue is a swarm knob's state in some options: its value and its
// default as sim.Args spells them ("" when sim.Args writes no such flag).
type KnobValue struct {
	Flag    string // flag as typed, including the leading dash (e.g. "-eio")
	Value   string // the flag's value in the options; "" = sim.Args writes no such flag
	Default string // the flag's value in Defaults(); "" = no such flag
	Draw    bool   // true if a swarm draw can set this knob
}

// NonDefaultKnobs are the un-randomise knobs (not the workload ones) whose
// value in o differs from Defaults(), in un-randomise order, less the ones
// o holds as part of a choice (SwarmKnob.held: -fsyncerr under a -fs other
// than the default). A run typed with default options has none.
func NonDefaultKnobs(o sim.RaftOptions) []KnobValue {
	dopt := sim.Defaults()
	got, def := sim.Args(o), sim.Args(dopt)
	var out []KnobValue
	for _, k := range swarmKnobs {
		v, d := flagValue(got, k.Flag), flagValue(def, k.Flag)
		if !k.Workload && v != d && (k.held == nil || !k.held(o, dopt)) {
			out = append(out, KnobValue{Flag: k.Flag, Value: v, Default: d, Draw: k.Draw})
		}
	}
	return out
}

// ResetKnobs is o with the named swarm knobs at their Defaults() value. It
// panics on a flag that is not a swarm knob.
func ResetKnobs(o sim.RaftOptions, flags ...string) sim.RaftOptions {
	d := sim.Defaults()
	for _, f := range flags {
		found := false
		for _, k := range swarmKnobs {
			if k.Flag == f {
				k.reset(&o, d)
				found = true
			}
		}
		if !found {
			panic("scenario.ResetKnobs: not a swarm knob: " + f)
		}
	}
	return o
}

// DrawOf is the seeded fault draw (host.Plan.Gen) a run of seed under the
// resolved options o makes, nil for none: a plan run with it as its
// generator consumes the random streams a seeded run of o does.
func DrawOf(seed uint64, o sim.RaftOptions) (*host.PlanGen, error) {
	o.Plan, o.Branch = nil, nil
	p, err := host.GeneratePlan(Config(seed, o))
	if err != nil {
		return nil, err
	}
	return p.Gen, nil
}

// flagValue is the value sim.Args output args gives the valued flag f
// ("" if absent). A flag name never equals a value token there: values are
// numbers, durations, mode names, a mix spec, or a space-joined -args.
func flagValue(args []string, f string) string {
	v := ""
	for i := 0; i+1 < len(args); i++ {
		if args[i] == f {
			v = args[i+1]
		}
	}
	return v
}
