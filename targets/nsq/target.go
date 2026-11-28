// Package nsq is the nsqio/nsq target: the nsq guest (adapters/nsq/guest,
// its own module) as a sim.Target (the registry entry targets.All holds),
// judged per seed by the nsq checker (targets/nsq/check: ack-has-effect and
// at-most-once over the guest's queue, with the harness's own vacuity and
// consume rules). `mangosim sweep -target nsq` runs it. A violating seed is
// judged against the known-bug registry (knownbug.Judge, target "nsq"): a
// seed whose every violation a row explains carries the ids in Known and
// known=<ids> in its summary, and stays bad (a known seed is a bad seed), as
// the nsqsim driver judged before. See SPEC.md.
package nsq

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
	"go.escoza.com/mangosim/targets/nsq/check"
	"go.escoza.com/mangosim/targets/raft"
)

// Target is the nsq registry entry (targets.All).
var Target = sim.Target{
	Name:    "nsq",
	Summary: "nsqio/nsq nsqd message queue, one server, kill and power loss with torn writes (adapters/nsq/guest)",
	Guest:   "adapters/nsq/guest",
	Modfile: "adapters/nsq/go.mod",
	WASM:    "nsq.wasm",
	Flags:   flags,
	Seed:    New,
}

// defaults are the flags the target starts from, in order, over
// sim.Defaults(): one nsqd server and the sweep's fault arm
// (scripts/sweep_lib.sh, TARGET=nsq): process kills and power loss with
// torn writes; the disk model (ext4, fsyncerr linux) is sim.Defaults()'s,
// so no row here. -stop is nsqadapter.StopFloor (adapters/nsq/timing.go),
// the guest's dump deadline plus the consume window plus a margin: a
// shorter stop ends the run before the consume phase can decide, and every
// seed reads "consume undecided" as a tool artifact. The root module cannot
// import nsqadapter, so it is a literal here, and
// adapters/nsq/stop_test.go pins it at or above StopFloor. -eio is not a
// default: the sweep passes it (sweepEIO) and the pre-flight's faults-0 arm
// drops it, so a default would inject disk errors into a run that asks for
// none.
var defaults = [][2]string{
	{"servers", "1"}, {"faults", "4"}, {"mix", "kill=3,power=3,slowdisk=1,clock=1"},
	{"torn", "true"}, {"tornprofile", "ordered"}, {"stop", "47s"},
}

// sweepEIO is the per-I/O EIO rate the sweep row passes (sweep_lib.sh's
// GUEST_ARGS; TestDefaultsAreSweepRow).
const sweepEIO = 0.0002

// flags registers the scenario flags (sim.Register) on fs with the nsq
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
			bad = fmt.Errorf("nsq default -%s: no such flag", kv[0])
			break
		}
		if err := f.Value.Set(kv[1]); err != nil {
			bad = fmt.Errorf("nsq default -%s %s: %w", kv[0], kv[1], err)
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

// New builds the per-seed nsq runner (Target.Seed). A registry that fails
// to load errors every seed (Run returns regErr; fail closed), never a
// silent "not judged".
func New(s sim.SeedSpec) shard.Target {
	reg, err := registry()
	return newTarget(s, reg, err)
}

// newTarget is New with the registry (and its load error) injected, as the
// driver's loader was in the nsqsim tests.
func newTarget(s sim.SeedSpec, reg knownbug.Registry, regErr error) shard.Target {
	return &target{wasm: s.Wasm, o: s.O, args: sim.Args(s.O), bounds: s.Bounds, reg: reg, regErr: regErr}
}

// target adapts the nsq scenario to shard.Target.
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

func (t *target) Name() string { return "nsq" }

// Options is the run id (sim.RunID), as raft's.
func (t *target) Options() json.RawMessage { return sim.RunID(t.o) }

// Run runs the seed once under the bounds (raft.RunBounded: the same error
// prefixes), judges its trace with the nsq checker under the run's own
// network config (checkConfig), and maps the report (Outcome). A registry
// that failed to load fails the seed before it runs.
func (t *target) Run(seed uint64) (*shard.Outcome, error) {
	if t.regErr != nil {
		return nil, t.regErr
	}
	out, err := raft.RunBounded(t.bounds, context.Background(), t.wasm, seed, t.o)
	if err != nil {
		return nil, err
	}
	return t.Outcome(out, check.Check(out.Result.Trace, checkConfig(seed, out.Options)))
}

// checkConfig is the checker's config for seed run under o (the run's
// resolved options): its server count and network config, as nsqsim's
// target.Check passed them.
func checkConfig(seed uint64, o sim.RaftOptions) check.Config {
	return check.Config{Servers: o.Servers, Net: scenario.Config(seed, o).Net}
}

// The verdicts of one nsq seed (verdict), the nsqsim driver's names.
const (
	clean        = "clean"
	violating    = "violating"
	errored      = "errored"
	inconclusive = "inconclusive"
)

// Outcome is the shard record of one nsq seed judged by rep, the verdict
// mapping of the nsqsim driver it replaces (verdict): an errored seed is
// an error ("vacuous: " and the checker's summary, never ok); a violating
// seed is bad, with one violation per distinct class (classes) and its
// trace kept, judged against the registry (judge) so a seed whose every violation a row explains carries the ids (Known,
// still bad); an inconclusive seed has its warning classes as Inconclusive
// with the trace kept; else ok. The summary is the nsqsim seed line's middle
// (seedSummary): the checker's counters, known=<ids>, end=<virtual end>
// and the verdict text.
func (t *target) Outcome(out *scenario.Outcome, rep *check.Report) (*shard.Outcome, error) {
	vd := verdict(rep)
	if vd == errored {
		return nil, fmt.Errorf("vacuous: %s", rep.Summary())
	}
	// FromRun carries the -mem cap to the runner: a capped seed is never clean.
	r := shard.FromRun(out.Result)
	r.ClientOps = rep.Stats.Ops           // the record's client_ops (the sweep readers' ops guard)
	shard.FillFaults(r, out.Result.Trace) // kinds= counts the nsq target too
	switch vd {
	case violating:
		r.Bad = true
		for _, c := range classes(rep.Violations) {
			i := slices.IndexFunc(rep.Violations, func(v checker.Violation) bool { return v.Class() == c })
			r.Violations = append(r.Violations, rep.Violations[i])
		}
		r.Trace = out.Result.Trace
		r.Known = t.judge(rep)
	case inconclusive:
		r.Inconclusive = warningClasses(rep.Warnings)
		if len(r.Inconclusive) == 0 {
			r.Inconclusive = rep.Warnings // only vacuous-run warnings: still never ok (as pebble)
		}
		r.Trace = out.Result.Trace
	}
	r.Summary = seedSummary(rep.Summary(), r.Known, out.Result.VirtEnd)
	return r, nil
}

// judge is driver.Judge (driver/driver.go:254-266) for this target: on a
// violating report, the ids that explain every violation; nil otherwise.
// nsq has no known-warn rule (nsqsim's KnownRule.Warn was nil). The one
// knownbug.Judge call of this package (TestJudgesCallKnownbug).
func (t *target) judge(rep *check.Report) []string {
	ids, ok := knownbug.Judge(t.reg, Target.Name, knownRun(rep))
	if !ok {
		return nil
	}
	return ids
}

// seedSummary is the nsqsim seed line's middle: the checker's counters
// (sum before its first ": "), " known=<ids>" when ids is not empty, then
// " end=<end>: " and the verdict text (sum after it). The nsq checker's
// summary has no end= of its own, so the sweep's reader finds the verdict
// after "end=<t>: " as it did on the nsqsim line.
func seedSummary(sum string, ids []string, end time.Duration) string {
	counters, v, _ := strings.Cut(sum, ": ")
	known := ""
	if len(ids) > 0 {
		known = " known=" + strings.Join(ids, ",")
	}
	return fmt.Sprintf("%s%s end=%v: %s", counters, known, end, v)
}

// verdict classifies a checked trace, as nsqsim did. A real violation wins
// over everything, including the vacuity a cut run shows next to it. A run
// whose only violation is "vacuous run", or that invoked no op, is errored;
// a run with warnings only is inconclusive; anything else is clean.
//
// A run that invoked no op acked nothing, so nothing durable can be lost in
// it: the harness's open dump-undecided ack (ack-without-effect) and
// harness-incomplete then only say the consume phase did not run, which is
// the run's vacuity, not a finding. A restart failure, a client crash or a
// phantom delivery is a finding with or without ops.
func verdict(rep *check.Report) string {
	real := false
	for _, v := range rep.Violations {
		c := v.Class()
		if c == "vacuous run" || (rep.Stats.Ops == 0 && (c == "ack-without-effect" || c == "harness-incomplete")) {
			continue
		}
		real = true
	}
	switch {
	case real:
		return violating
	case len(rep.Violations) > 0, rep.Stats.Ops == 0:
		return errored
	case len(rep.Warnings) > 0:
		return inconclusive
	}
	return clean
}

// classes are the distinct classes of vs (each fixed where it was made),
// without "vacuous run" (a run that did nothing is no bug class).
func classes(vs []checker.Violation) []string {
	var out []string
	for _, v := range vs {
		if c := v.Class(); c != "vacuous run" && !slices.Contains(out, c) {
			out = append(out, c)
		}
	}
	return out
}

// warningClasses are the distinct classes of warning lines (checker.Class of
// each text), without "vacuous run".
func warningClasses(ws []string) []string {
	var out []string
	for _, w := range ws {
		if c := checker.Class(w); c != "vacuous run" && !slices.Contains(out, c) {
			out = append(out, c)
		}
	}
	return out
}

// knownRun is the run as knownbug sees it: every violation, with no time.
// nsq records no violation time (At -1), so a PreFault row can never match
// (knownbug.go preFault needs at >= 0) and FirstFault is 0 whatever the
// fault plan drew; TestPreFaultRowNeverKnown pins it.
func knownRun(rep *check.Report) knownbug.Run {
	run := knownbug.Run{FirstFault: 0}
	for _, v := range rep.Violations {
		run.Violations = append(run.Violations, knownbug.Violation{Class: v.Class(), Text: v.Text(), At: -1})
	}
	return run
}

// Artifacts stores the failing seed's trace, with the replay header the
// nsqsim driver wrote (the -seed pair plus the run's sim.Args, the disk
// model), and its D2 fault plan (target "nsq"); no faults.json when the plan
// cannot be drawn, as before. Under -swarm the args and model are the
// seed's drawn ones (the driver wrote the run's resolved options), else the
// sweep's own.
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
