// Package raft is the hashicorp/raft target: the raftguest scenario as a
// sim.Target (the registry entry targets.All holds), the per-seed runner
// mangosim sweep and the nightly drive, and the bounded scenario runs behind
// both. The same runner serves the family targets (Families: the kit guests
// badger and rosedb, each under its own registry name, its Family naming
// raft). See SPEC.md.
package raft

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"strings"

	"go.escoza.com/mangosim/checker"
	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/raftguest/scenario"
	"go.escoza.com/mangosim/shard"
	"go.escoza.com/mangosim/sim"
)

// raftName is the registry name of the raft target: Target.Name, and the
// name the runner New builds reports (a constant: Target's literal names
// New, so New cannot read Target).
const raftName = "raft"

// Target is the raft registry entry (targets.All).
var Target = sim.Target{
	Name:    raftName,
	Summary: "hashicorp/raft 3-node kv (raftguest)",
	Guest:   "./raftguest",
	Modfile: "targets/raft/modfiles/raft-4c8f61a.mod",
	WASM:    "raft.wasm",
	Flags:   flags,
	Seed:    New,
}

// Badger is the badger family entry (Families): the badger guest
// (adapters/badger, built by its build.sh) run by the raft runner.
var Badger = family("badger", "badger v4 store, one server (adapters/badger): the raft runner's family", "badger.wasm", "./adapters/badger/guest")

// Rosedb is the rosedb family entry (Families): the rosedb guest
// (adapters/rosedb, built by its build.sh) run by the raft runner.
var Rosedb = family("rosedb", "rosedb store, one server (adapters/rosedb): the raft runner's family", "rosedb.wasm", "./adapters/rosedb/guest")

// Families are the family targets of the raft runner: kit guests that
// `mangosim sweep -target <name>` runs through this package, each a
// targets.All entry under its own name (the spelling of artifactreg.Targets).
// An entry is Target with its own Name, Summary, WASM and Guest, and Family
// naming the raft target: the scenario, the flags, the checks and the
// per-seed runner are the raft target's, so a family seed and the raft seed
// run from the same guest and options have the same trace. Only the name
// differs, and it is the name the shard directory, the record and the trace
// header carry. A new family is one line here and one in targets.All (name
// order).
var Families = []sim.Target{Badger, Rosedb}

// family is the registry entry of a family target: Target under name, with
// the summary, the wasm and the guest package of that guest, and Family set
// to the raft target's name. Modfile is raftguest's and does not apply to
// another guest; Flags stay Target's, and the runner is the one New builds,
// under the family's name (newNamed).
func family(name, summary, wasm, guest string) sim.Target {
	t := Target
	t.Name, t.Summary, t.WASM, t.Guest, t.Modfile = name, summary, wasm, guest, ""
	t.Family, t.Seed = raftName, newNamed(name)
	return t
}

// flags registers the raft scenario flags (sim.Register, shared with
// raftsim, replay and shrink) on fs; call resolve after parsing.
func flags(fs *flag.FlagSet) (o *sim.RaftOptions, resolve func() error) {
	d := sim.Defaults()
	o = &d
	return o, sim.Register(fs, o)
}

// New builds the per-seed raft runner (Target.Seed).
func New(s sim.SeedSpec) shard.Target { return newNamed(raftName)(s) }

// newNamed is the Seed constructor of a registry entry: the runner New
// builds, reporting name (Name, the trace header's Target, the record's
// target). The run itself does not read the name: a family seed and the raft
// seed drawn from the same guest, options and bounds have the same trace.
func newNamed(name string) func(sim.SeedSpec) shard.Target {
	return func(s sim.SeedSpec) shard.Target {
		return &target{name: name, wasm: s.Wasm, o: s.O, optArgs: sim.Args(s.O), noRelax: s.NoRelax, bounds: s.Bounds}
	}
}

// target adapts the hashicorp/raft scenario to shard.Target.
type target struct {
	// name is the registry name the runner reports (Name): Target's ("raft")
	// or a family's. Empty on a zero target: no registered runner is built
	// without it (New, newNamed).
	name string
	// wasm is the guest module bytes the runner instantiates per seed.
	wasm []byte
	// o is the resolved scenario options (sim.RaftOptions, from the flags).
	o sim.RaftOptions
	// optArgs are the raftsim flags that reproduce a seed (the trace
	// header's Args; also the args of its fault plan).
	optArgs []string
	// noRelax turns the relax check off (-no-relax-check). It is not in
	// Options: the check is metadata and changes no result.
	noRelax bool
	// bounds stop a runaway seed (-seed-timeout, -seed-timeout-preempt).
	// Not in Options: they change no finished seed's result, and a seed
	// they stop is an error, not a verdict.
	bounds sim.Bounds
}

// Name is the registry name the runner was built under: Target's ("raft")
// or a family's (newNamed). The shard directory (shard.Spec.Prefix), the
// record and the trace header (Artifacts) carry it.
func (t *target) Name() string { return t.name }

// Options is the run id (sim.RunID): the canonical JSON of every setting
// that changes a seed's result, defaults resolved, the mix as the weights
// actually drawn from. -j, -fast and -cache are not in it (they do not
// change results).
func (t *target) Options() json.RawMessage { return sim.RunID(t.o) }

func (t *target) Run(seed uint64) (*shard.Outcome, error) {
	out, err := RunBounded(t.bounds, context.Background(), t.wasm, seed, t.o)
	if err != nil {
		return nil, err
	}
	return t.outcome(seed, out)
}

// outcome is the sweep record of seed's run out: Outcome, then the
// vacuous, inconclusive and relax-check rules of the sweep.
func (t *target) outcome(seed uint64, out *scenario.Outcome) (*shard.Outcome, error) {
	r := Outcome(out)
	if v := out.Report.Vacuous; len(v) > 0 && !r.Bad {
		// No workload ran (a guest rejected a flag, ops=0): errored, never
		// ok. With violations the seed stays bad, the reasons alongside.
		return nil, fmt.Errorf("%s", strings.Join(v, "; "))
	}
	r.Inconclusive = out.Report.Inconclusive() // as the nightly's seedTarget: never ok
	if len(r.Inconclusive) > 0 && !r.Bad {
		r.Trace = out.Result.Trace // kept, as for a failing seed
	}
	if r.Bad && !t.noRelax {
		// The same Resolve/PlanFor path as replay (scenario.RelaxCheck), from
		// the options the sweep ran with, under the same wall bound as the
		// main run (RelaxBounded): a replay that stalls must not hold the
		// slot either. A failed check leaves the seed untagged, with the error
		// in relax.json; it never changes the verdict.
		var info any
		if rr, err := RelaxBounded(t.bounds, context.Background(), t.wasm, seed, t.o); err != nil {
			info = map[string]string{"error": err.Error()}
		} else {
			r.Relax, info = rr.Tag, rr
		}
		r.RelaxInfo, _ = json.Marshal(info)
	}
	return r, nil
}

// Outcome is the shard record of one scenario run (also the nightly's).
func Outcome(out *scenario.Outcome) *shard.Outcome {
	r := shard.FromRun(out.Result) // carries the -mem cap to the runner: a capped seed is never clean
	r.Bad, r.Summary = out.Bad(), out.Report.Summary()
	// The PR-4 record fields, the report's own counts (checker.countTags, computed once): the
	// sweep readers read them instead of the summary string.
	r.ClientOps = out.Report.ClientOps
	r.AmnesiaTagged, r.AmnesiaUntagged = out.Report.AmnesiaTagged, out.Report.AmnesiaUntagged
	r.LivenessDamaged = out.Report.LivenessDamaged > 0
	shard.FillFaults(r, out.Result.Trace) // kinds= counts the raft target too
	if out.Swarm != nil {
		r.Swarm, _ = json.Marshal(out.Swarm)
	}
	r.Violations = append(r.Violations, out.Report.Violations...)
	if r.Bad {
		r.Trace = out.Result.Trace
		r.DiskModel, r.StrictTags = out.Result.DiskModel, out.Result.StrictTags // D9 labels, metadata only
		if len(r.Violations) == 0 {
			r.Violations = []checker.Violation{checker.NewViolation(out.Report.Summary())}
		}
	}
	return r
}

// replayArgs are the raftsim flags that reproduce seed (the trace header's Args).
// Under -swarm these are the seed's drawn flags without -swarm (so a plan or
// trace replays on a host with no swarm mode), plus the choice for
// Header.Swarm; without it, the sweep's own flags and a nil choice. m is the
// seed's disk model (Header.Disk), the drawn one under -swarm.
func (t *target) replayArgs(seed uint64) (args []string, c *host.SwarmChoice, m disk.Model) {
	if !t.o.Swarm {
		return append([]string{"-seed", fmt.Sprint(seed)}, t.optArgs...), nil, t.o.Model()
	}
	ro, c, err := scenario.Resolve(seed, t.o, scenario.GuestOf(t.wasm))
	if err != nil { // unreachable: a sweep has no -plan or -branch
		return append([]string{"-seed", fmt.Sprint(seed)}, t.optArgs...), nil, t.o.Model()
	}
	return append([]string{"-seed", fmt.Sprint(seed)}, sim.Args(ro)...), c, ro.Model()
}

// Artifacts stores the failing seed's trace and its fault plan. faults.json
// is a D2 plan file (format mangosim-fault-plan, version 1; the pre-D2 file had
// no version field): `raftsim -plan faults.json` reproduces the seed's trace
// on the same guest, and `mangosim shrink -plan faults.json` minimises it.
// The trace header's Target is the runner's name, a family's included; the
// plan keeps the "raft" that scenario.PlanFor writes, the target whose
// scenario and flags replay and shrink it (mangosim shrink -plan takes it as
// the default target's).
func (t *target) Artifacts(seed uint64, o *shard.Outcome) map[string][]byte {
	args, choice, model := t.replayArgs(seed)
	var fj []byte
	h := host.NewHeader(t.wasm, seed, args, model)
	h.Target = t.name // the registry name the runner was built under, so mangosim replay dispatches on it
	if p, err := scenario.PlanFor(seed, t.o, scenario.GuestOf(t.wasm)); err != nil {
		fj, _ = json.Marshal(map[string]string{"error": err.Error()}) // unreachable: a sweep has no -branch
	} else {
		fj = p.Marshal()
		h.Liveness = p.Liveness     // the core the run drew (K5); nil without -liveness
		h.Supervisor = p.Supervisor // nil without -restart-on-exit
	}
	h.Swarm = choice
	h.Yield = t.o.Yield
	files := map[string][]byte{
		"trace.txt":   h.Marshal(o.Trace),
		"faults.json": fj,
	}
	if o.RelaxInfo != nil {
		files["relax.json"] = append(append([]byte(nil), o.RelaxInfo...), '\n')
	}
	return files
}

// RelaxBounded replays seed under o with the realistic models
// (scenario.RelaxCheck) under the same wall bound as the main run: its
// options come from Apply, so a replay that stalls frees the slot exactly
// as a stalled main run does. A stopped replay is an error like any other
// RelaxCheck error: it leaves the seed untagged and never changes the
// verdict (the main run already decided it).
func RelaxBounded(b sim.Bounds, parent context.Context, wasm []byte, seed uint64, o sim.RaftOptions) (*scenario.RelaxResult, error) {
	ro, cancel := b.Apply(parent, o)
	if cancel != nil {
		defer cancel()
	}
	return scenario.RelaxCheck(wasm, seed, ro)
}

// RunBounded runs one scenario under the bounds. parent is used only under Preempt
// (the night's deadline); without it the run takes no Ctx, so nothing is
// compiled stoppable. The error of a stopped run says which bound stopped
// it, by prefix: "watchdog:" (the D4 watchdog), "wall limit:" (WallLimit
// at a step boundary), "timeout:" (WallLimit under Preempt, or the parent's
// deadline; the nightly quarantines it under that name). A guest panic is
// quarantined as a "panic:" error only under Preempt (the nightly, as
// runLimited always did); without it (mangosim sweep) the panic propagates
// with its stack and stops the sweep, as before the bounds: a panic is a
// host bug to fix, not one errored seed among thousands.
func RunBounded(b sim.Bounds, parent context.Context, wasm []byte, seed uint64, o sim.RaftOptions) (out *scenario.Outcome, err error) {
	defer func() {
		if b.Preempt {
			if p := recover(); p != nil {
				out, err = nil, fmt.Errorf("panic: %v", p)
			}
		}
	}()
	o, cancel := b.Apply(parent, o)
	if cancel != nil {
		defer cancel()
	}
	out, err = scenario.Run(wasm, seed, o)
	if err != nil {
		// The watchdog check comes first: host.Run wraps the WatchdogError
		// together with ErrStopped, so the ErrStopped branch below would file
		// every watchdog stop as a plain timeout. The wrapped *WatchdogError
		// names the node and the stuck step; the bound is the armed window.
		var wd *host.WatchdogError
		switch {
		case errors.As(err, &wd):
			err = fmt.Errorf("watchdog: seed %d stopped by the watchdog (bound %v): %w", seed, b.Watchdog, err)
		case errors.Is(err, host.ErrWallLimit):
			err = fmt.Errorf("wall limit: seed %d did not finish within %v of wall time and was stopped at a scheduler step (-seed-timeout; a runaway seed, or a limit too short for it): %w", seed, b.WallLimit, err)
		case errors.Is(err, host.ErrStopped):
			err = fmt.Errorf("timeout: seed %d did not finish within %v of wall time (a guest spinning without yielding?): %w", seed, b.WallLimit, err)
		}
	}
	return out, err
}
