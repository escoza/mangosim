// Package memberlist is the hashicorp/memberlist target: the memberlist
// guest (adapters/memberlist/guest, its own module) as a sim.Target (the
// registry entry targets.All holds), judged per seed by the memberlist
// checker (targets/memberlist/check: the three SWIM promises over the
// gossip trace, which the generic checker.Check, that knows raft and the K2
// kit events, lacks). `mangosim sweep -target memberlist` runs it. A violating
// seed is judged against the known-bug registry (knownbug.Judge, target
// "memberlist"): a seed whose every violation a row explains carries the
// ids in Known and known=<ids> in its summary, and stays bad (a known seed
// is a bad seed), as the mlsim driver judged before. See SPEC.md.
package memberlist

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"go.escoza.com/mangosim/checker"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/knownbug"
	"go.escoza.com/mangosim/raftguest/scenario"
	"go.escoza.com/mangosim/shard"
	"go.escoza.com/mangosim/sim"
	"go.escoza.com/mangosim/targets/memberlist/check"
	"go.escoza.com/mangosim/targets/raft"
)

// Target is the memberlist registry entry (targets.All).
var Target = sim.Target{
	Name:    "memberlist",
	Summary: "hashicorp/memberlist v0.7.0 gossip membership, five servers (adapters/memberlist/guest)",
	Guest:   "adapters/memberlist/guest",
	Modfile: "adapters/memberlist/go.mod",
	WASM:    "memberlist.wasm",
	Flags:   flags,
	Seed:    New,
}

// sweepMix is the fault mix of a sweep run (the adapter tests use the same).
const sweepMix = "partition=3,oneway=2,kill=2,pause=2,clock=2"

// defaults are the flags the target starts from, in order, over
// sim.Defaults(): the adapter's scenario (5 servers, the sweep's fault
// count, the settle window) and the sweep mix. The sweep mix is the -mix
// default, so resolve parses it into o.Mix (setting only o.MixSpec would
// leave Mix zero, i.e. host.DefaultMix with isolate-leader, which memberlist
// has no leader for). No disk row: memberlist has no disk.
var defaults = [][2]string{
	{"servers", "5"}, {"faults", "4"}, {"stop", "60s"}, {"mix", sweepMix},
}

// flags registers the scenario flags (sim.Register) on fs with the
// memberlist defaults set over sim.Defaults() (-h shows the value a run
// uses); call resolve after parsing. A default that does not parse is
// resolve's error, so a bad table row fails the command, never runs raft's
// value.
func flags(fs *flag.FlagSet) (*sim.RaftOptions, func() error) {
	d := sim.Defaults()
	o := &d
	resolve := sim.Register(fs, o)
	var bad error
	for _, kv := range defaults {
		f := fs.Lookup(kv[0])
		if f == nil {
			bad = fmt.Errorf("memberlist default -%s: no such flag", kv[0])
			break
		}
		if err := f.Value.Set(kv[1]); err != nil {
			bad = fmt.Errorf("memberlist default -%s %s: %w", kv[0], kv[1], err)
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

// registry is the known-bug registry, parsed once per process.
var registry = sync.OnceValues(knownbug.Load)

// New builds the per-seed memberlist runner (Target.Seed). A registry that
// fails to load errors every seed (Run returns regErr; fail closed), never
// a silent "not judged".
func New(s sim.SeedSpec) shard.Target {
	reg, err := registry()
	return newTarget(s, reg, err)
}

// newTarget is New with the registry (and its load error) injected, as the
// driver's loader was in the mlsim tests.
func newTarget(s sim.SeedSpec, reg knownbug.Registry, regErr error) shard.Target {
	return &target{wasm: s.Wasm, o: s.O, args: sim.Args(s.O), bounds: s.Bounds, reg: reg, regErr: regErr}
}

// target adapts the memberlist scenario to shard.Target.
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
	// reg is the known-bug registry the target judges with (knownbug.Load,
	// parsed once per process); nil = no registry (nothing is known).
	reg knownbug.Registry
	// regErr is the error knownbug.Load returned, if any; Run fails every
	// seed with it instead of running unjudged (fail closed).
	regErr error
}

func (t *target) Name() string { return "memberlist" }

// Options is the run id (sim.RunID), as raft's.
func (t *target) Options() json.RawMessage { return sim.RunID(t.o) }

// Run runs the seed once under the bounds (raft.RunBounded: the same error
// prefixes) and judges its trace with the memberlist checker alone
// (Outcome). A registry that failed to load fails the seed before it runs.
func (t *target) Run(seed uint64) (*shard.Outcome, error) {
	if t.regErr != nil {
		return nil, t.regErr
	}
	out, err := raft.RunBounded(t.bounds, context.Background(), t.wasm, seed, t.o)
	if err != nil {
		return nil, err
	}
	return t.Outcome(out, check.Check(out.Result.Trace, check.Config{Servers: out.Options.Servers, Every: guestEvery(out.Options.ExtraArgs)}))
}

// Outcome is the shard record of one memberlist seed judged by rep, the
// verdict mapping of the mlsim driver it replaces: a real violation (any
// class but "vacuous run") is bad, with one violation per distinct class
// (classes) and its trace kept, judged against the registry (judge) so a
// seed whose every violation a row explains carries the ids (Known, still
// bad) and known=<ids> before end= in its summary (withKnown), with its
// warning classes as inconclusive when it also has warnings (the driver's
// known-warn); else any violation or no ops is an error (vacuous, never
// ok); else warnings are inconclusive (their classes, WarningClasses) with
// the trace kept; else ok. The summary is the checker's own (check.Summary:
// ops=N ... end=<t>: verdict), the mlsim seed line's middle.
func (t *target) Outcome(out *scenario.Outcome, rep *check.Report) (*shard.Outcome, error) {
	real := slices.ContainsFunc(rep.Violations, func(v checker.Violation) bool { return v.Class() != "vacuous run" })
	if !real && (len(rep.Violations) > 0 || rep.Stats.Ops() == 0) {
		return nil, fmt.Errorf("vacuous: %s", rep.Summary())
	}
	r := shard.FromRun(out.Result) // carries the -mem cap to the runner: a capped seed is never clean
	r.Summary = rep.Summary()
	r.ClientOps = rep.Stats.Ops()         // the record's client_ops (the sweep readers' ops guard)
	shard.FillFaults(r, out.Result.Trace) // kinds= counts the memberlist target too
	switch {
	case real:
		r.Bad = true
		for _, c := range classes(rep) {
			i := slices.IndexFunc(rep.Violations, func(v checker.Violation) bool { return v.Class() == c })
			r.Violations = append(r.Violations, rep.Violations[i])
		}
		r.Trace = out.Result.Trace
		if ids := t.judge(rep); len(ids) > 0 {
			r.Known, r.Summary = ids, withKnown(rep.Summary(), ids)
			if len(rep.Warnings) > 0 { // known-warn: bad, known, never ok
				r.Inconclusive = rep.WarningClasses()
			}
		}
	case len(rep.Warnings) > 0:
		r.Inconclusive = rep.WarningClasses()
		r.Trace = out.Result.Trace
	}
	return r, nil
}

// judge is driver.Judge (driver/driver.go:254-266) for this target: on a
// violating report, the ids that explain every violation; nil otherwise.
// The one knownbug.Judge call of this package (TestJudgesCallKnownbug).
func (t *target) judge(rep *check.Report) []string {
	ids, ok := knownbug.Judge(t.reg, Target.Name, knownRun(rep))
	if !ok {
		return nil
	}
	return ids
}

// classes are the report's classes without "vacuous run" (a run that did
// nothing is no bug class): the violations of a bad seed, one per distinct
// class in first-occurrence order.
func classes(rep *check.Report) []string {
	var out []string
	for _, cl := range rep.Classes() {
		if cl != "vacuous run" {
			out = append(out, cl)
		}
	}
	return out
}

// knownRun is the run as knownbug sees it: every violation. The memberlist
// report records no time for one (At is -1), so no PreFault row or consequence
// can match it, and FirstFault stays 0 ("from the start") whatever the fault
// plan drew.
func knownRun(rep *check.Report) knownbug.Run {
	var run knownbug.Run
	for _, v := range rep.Violations {
		run.Violations = append(run.Violations, knownbug.Violation{Class: v.Class(), Text: v.Text(), At: -1})
	}
	return run
}

// withKnown is the checker's summary with known=<ids> before its closing
// " end=" field (the sweep reads the verdict after "end=<t>: ", so the field
// must not sit inside it). No ids: the summary unchanged.
func withKnown(sum string, ids []string) string {
	if len(ids) == 0 {
		return sum
	}
	head, tail, _ := strings.Cut(sum, " end=")
	return head + " known=" + strings.Join(ids, ",") + " end=" + tail
}

// guestEvery reads the guest's -every flag from the run's extra args (the
// scenario appends them to every node's command line); 0 when the flag is
// absent or unusable, so the checker falls back to the guest's own default.
// The last occurrence wins, as with the flag package.
func guestEvery(args []string) time.Duration {
	var d time.Duration
	for i := 0; i < len(args); i++ {
		name, val, hasVal := strings.Cut(args[i], "=")
		if strings.TrimLeft(name, "-") != "every" {
			continue
		}
		if !hasVal {
			if i+1 >= len(args) {
				return 0
			}
			i, val = i+1, args[i+1]
		}
		p, err := time.ParseDuration(val)
		if err != nil {
			return 0 // the guest refuses it at startup: no CONFIG, a vacuous run
		}
		d = p
	}
	return d
}

// Artifacts stores the failing seed's trace, with the replay header the
// mlsim driver wrote (the -seed pair plus the run's sim.Args, the disk
// model), and its D2 fault plan (target "memberlist"); no faults.json when
// the plan cannot be drawn, as before.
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
