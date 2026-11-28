// Package pebble is the cockroachdb/pebble target: the pebble guest
// (adapters/pebble/guest, its own module) as a sim.Target (the registry entry
// targets.All holds), judged per seed by the pebble checker
// (targets/pebble/check: the kit plus the fail-stop window,
// open-teardown-panic and the read-back rule, which the generic checker.Check
// lacks; adapters/pebble/README.md "Fail-stop"). `mangosim sweep -target pebble`
// runs it. See SPEC.md.
package pebble

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"slices"

	"go.escoza.com/mangosim/checker"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/raftguest/scenario"
	"go.escoza.com/mangosim/shard"
	"go.escoza.com/mangosim/sim"
	"go.escoza.com/mangosim/targets/pebble/check"
	"go.escoza.com/mangosim/targets/raft"
)

// Target is the pebble registry entry (targets.All).
var Target = sim.Target{
	Name:    "pebble",
	Summary: "cockroachdb/pebble v2.1.7 store, one server (adapters/pebble/guest)",
	Guest:   "./adapters/pebble/guest",
	Modfile: "",
	WASM:    "pebble.wasm",
	Flags:   flags,
	Seed:    New,
}

// defaults are the flags the target starts from, in order, over
// sim.Defaults(): the adapter's scenario (main_test.go opts: one server) and
// the fault mix of its target arm (arms_test.go "ext4", README "Disk model").
// The disk model (ext4, fsyncerr linux) is sim.Defaults()'s, disk.DefaultModel
// (R1): no row here. No disk error rate: the sweep's row adds -eio 0.00005,
// and the pre-flight's faults-0 stage drops -eio, so a default rate here would
// leave EIO on at -faults 0.
var defaults = [][2]string{
	{"servers", "1"}, {"faults", "4"}, {"mix", "kill=3,power=3,slowdisk=1,clock=1"},
	{"torn", "true"}, {"tornprofile", "ordered"},
}

// flags registers the scenario flags (sim.Register) on fs with the pebble
// defaults set over sim.Defaults() (-h shows the value a run uses); call
// resolve after parsing. A default that does not parse is resolve's error,
// so a bad table row fails the command, never runs raft's value.
func flags(fs *flag.FlagSet) (*sim.RaftOptions, func() error) {
	d := sim.Defaults()
	o := &d
	resolve := sim.Register(fs, o)
	var bad error
	for _, kv := range defaults {
		f := fs.Lookup(kv[0])
		if f == nil {
			bad = fmt.Errorf("pebble default -%s: no such flag", kv[0])
			break
		}
		if err := f.Value.Set(kv[1]); err != nil {
			bad = fmt.Errorf("pebble default -%s %s: %w", kv[0], kv[1], err)
			break
		}
		f.DefValue = f.Value.String()
	}
	return o, func() error {
		if bad != nil {
			return bad
		}
		return resolve()
	}
}

// New builds the per-seed pebble runner (Target.Seed). SeedSpec.NoRelax is
// ignored: pebble has no relax re-run (SPEC.md).
func New(s sim.SeedSpec) shard.Target {
	return &target{wasm: s.Wasm, o: s.O, args: sim.Args(s.O), bounds: s.Bounds}
}

// target adapts the pebble scenario to shard.Target.
type target struct {
	// wasm is the guest module bytes the runner instantiates per seed.
	wasm []byte
	// o is the resolved scenario options (sim.RaftOptions, from the flags).
	o sim.RaftOptions
	// args are the scenario flags that reproduce a seed after its -seed pair
	// (the trace header's Args).
	args []string
	// bounds stop a runaway seed (-seed-timeout, -seed-timeout-preempt). Not
	// in Options: they change no finished seed's result, and a seed they stop
	// is an error, not a verdict.
	bounds sim.Bounds
}

func (t *target) Name() string { return "pebble" }

// Options is the run id (sim.RunID), as raft's.
func (t *target) Options() json.RawMessage { return sim.RunID(t.o) }

// Run runs the seed once under the bounds (raft.RunBounded: the same error
// prefixes) and judges its trace with the pebble checker alone (Outcome).
func (t *target) Run(seed uint64) (*shard.Outcome, error) {
	out, err := raft.RunBounded(t.bounds, context.Background(), t.wasm, seed, t.o)
	if err != nil {
		return nil, err
	}
	return Outcome(out, check.Check(out.Result.Trace, check.Config{Servers: out.Options.Servers}))
}

// vacuousRun is the class of the pebble checker's "nothing ran" violations;
// it is no bug class (classes and warnClasses drop it).
const vacuousRun = "vacuous run"

// Outcome is the shard record of one pebble seed judged by rep, the verdict
// mapping of the pebblesim driver it replaces: a real violation (any class
// but vacuous run) is bad, with one violation per distinct class (classes);
// else any violation or no ops is an error (errored, never ok); else warnings
// are inconclusive (warnClasses); else ok. A bad or inconclusive seed keeps
// its trace. The summary is the checker's prefixed with ops=N, the client ops
// the driver's seed line printed: the sweep pre-flight and sweep12h.sh read a
// record's client ops from that field (client_ops), and the checker's own
// Summary has none.
func Outcome(out *scenario.Outcome, rep *check.Report) (*shard.Outcome, error) {
	real := slices.ContainsFunc(rep.Violations, func(v checker.Violation) bool { return v.Class() != vacuousRun })
	if !real && (len(rep.Violations) > 0 || ops(rep) == 0) {
		return nil, fmt.Errorf("vacuous: %s", rep.Summary())
	}
	r := shard.FromRun(out.Result) // carries the -mem cap to the runner: a capped seed is never clean
	r.Summary = fmt.Sprintf("ops=%d %s", ops(rep), rep.Summary())
	r.ClientOps = ops(rep)                // the record's client_ops (the sweep readers' ops guard)
	shard.FillFaults(r, out.Result.Trace) // kinds= counts the pebble target too
	switch {
	case real:
		r.Bad = true
		for _, c := range classes(rep.Violations) {
			i := slices.IndexFunc(rep.Violations, func(v checker.Violation) bool { return v.Class() == c })
			r.Violations = append(r.Violations, rep.Violations[i])
		}
		r.Trace = out.Result.Trace
	case len(rep.Warnings) > 0:
		r.Inconclusive = warnClasses(rep.Warnings)
		if len(r.Inconclusive) == 0 {
			r.Inconclusive = rep.Warnings // only vacuous-run warnings: still never ok
		}
		r.Trace = out.Result.Trace
	}
	return r, nil
}

// ops is the client's ops as TestArm counts them: writes acked in the trace
// plus gets.
func ops(rep *check.Report) int { return rep.Stats.AckedSeen + rep.Stats.Gets }

// classes are the distinct classes of vs (the class fixed where each
// violation was made), in first-occurrence order, without "vacuous run" (a
// run that did nothing is no bug class).
func classes(vs []checker.Violation) []string {
	var out []string
	for _, v := range vs {
		if c := v.Class(); c != vacuousRun && !slices.Contains(out, c) {
			out = append(out, c)
		}
	}
	return out
}

// warnClasses are the distinct classes of warning lines (checker.Class, the
// text before the first colon: a warning is a plain line, not a Violation),
// without "vacuous run" (a run that did nothing is no bug class).
func warnClasses(vs []string) []string {
	var out []string
	for _, w := range vs {
		if c := checker.Class(w); c != vacuousRun && !slices.Contains(out, c) {
			out = append(out, c)
		}
	}
	return out
}

// Artifacts stores the failing seed's trace, with the replay header the
// pebblesim driver wrote (the -seed pair plus the run's sim.Args, the disk
// model), and its D2 fault plan (target "pebble"); no faults.json when the
// plan cannot be drawn, as before.
// Under -swarm the args and model are the seed's drawn ones (the driver wrote
// the run's resolved options), else the sweep's own.
func (t *target) Artifacts(seed uint64, o *shard.Outcome) map[string][]byte {
	args, model := append([]string{"-seed", fmt.Sprint(seed)}, t.args...), t.o.Model()
	if t.o.Swarm {
		if ro, _, err := scenario.Resolve(seed, t.o, scenario.GuestOf(t.wasm)); err == nil {
			args, model = append([]string{"-seed", fmt.Sprint(seed)}, sim.Args(ro)...), ro.Model()
		}
	}
	h := host.NewHeader(t.wasm, seed, args, model)
	h.Target = t.Name() // the registry name, so mangosim replay dispatches on it
	files := map[string][]byte{"trace.txt": h.Marshal(o.Trace)}
	if p, err := scenario.PlanFor(seed, t.o, scenario.GuestOf(t.wasm)); err == nil {
		p.Target = t.Name()
		files["faults.json"] = p.Marshal()
	}
	return files
}
