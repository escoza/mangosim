package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/raftguest/scenario"
	"go.escoza.com/mangosim/shrink"
	"go.escoza.com/mangosim/sim"
	"go.escoza.com/mangosim/targets"
)

// shrinkCmd is `mangosim shrink [-seed N | -plan faults.json] [-class C] [raft options]`:
// it shrinks a failing raft run (Q1) to a minimal fault plan that still shows
// the same violation class, within -budget runs, writes it to -o and prints
// it with the replay command. The last run of the budget re-runs the written
// file to prove it reproduces. Exit 0 with a plan, 1 if the shrunk plan does
// not replay, 2 on errors (including a start that lacks the class).
func shrinkCmd(args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 {
		for _, m := range shrinkModes {
			if args[0] != "-"+m.flag && args[0] != "--"+m.flag {
				continue
			}
			// The trace's header is checked here, before the mode prints
			// any of it (RR4, parseTraceChecked). A file that cannot be read or
			// has no header is left to the mode's own refusal.
			if len(args) > 1 {
				if raw, err := os.ReadFile(args[1]); err == nil {
					if _, _, err := parseTraceChecked(raw, host.TraceForRerun); errors.Is(err, errHeaderText) {
						fmt.Fprintf(stderr, "mangosim shrink: %s: %v\n", args[1], err)
						return 2
					}
				}
			}
			return m.run(args[1:], stdout, stderr)
		}
	}
	rc, _ := shrinkRun(args, stdout, stderr, shrinkLimits{})
	return rc
}

// shrinkModes are the modes of mangosim shrink that take a recorded trace as
// their first argument; a command line that starts with none of them shrinks a
// raft run. flag is the mode's flag name without dashes (-exec and --exec
// both select it), usage its usage line, target the header Target prefix of
// the traces it shrinks.
var shrinkModes = []struct {
	// flag is the flag name without dashes; never empty.
	flag string
	// usage is the mode's usage line, printed by -h and on a usage error.
	usage string
	// target is the header Target prefix of the traces the mode shrinks.
	target string
	// run runs the mode on the arguments after its flag and returns the exit
	// code.
	run func(args []string, stdout, stderr io.Writer) int
}{
	{"exec", shrinkExecUsage, "exec:", shrinkExecCmd},
	{"sim", shrinkSimUsage, "sim:", shrinkSimCmd},
}

// shrinkLimits bound a shrink's wall time. The zero value is unbounded (the
// command line); the nightly sets both.
type shrinkLimits struct {
	// Ctx stops the whole shrink when done (the night's deadline): every run
	// after that is stopped at once and counts as not reproduced.
	Ctx context.Context
	// PerRun is the wall-clock limit of each candidate run (and of the first
	// and the final replay-check run), enforced inside the host, so even a
	// guest spinning without yielding is stopped.
	PerRun time.Duration
}

// runCtx is the Ctx of one run under the limits, and its cancel.
func (l shrinkLimits) runCtx() (context.Context, context.CancelFunc) {
	ctx := l.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	if l.PerRun > 0 {
		return context.WithTimeout(ctx, l.PerRun)
	}
	return context.WithCancel(ctx)
}

// shrinkRun is shrinkCmd under limits. It also returns how many runs were
// stopped by a limit; the shrinker treats each candidate so stopped as "not
// reproduced".
func shrinkRun(args []string, stdout, stderr io.Writer, lim shrinkLimits) (rc int, timedOut int) {
	rc = shrinkRun1(args, stdout, stderr, lim, &timedOut)
	return rc, timedOut
}

// shrinkFlags are the mangosim shrink flags registerShrink put on a flag set.
type shrinkFlags struct {
	// wasmPath is -wasm (default the target's WASM); cacheDir is -cache.
	wasmPath, cacheDir *string
	// seed is -seed: the failing seed to shrink (its seeded faults are the
	// starting plan); read only without -plan, which replaces it.
	seed *uint64
	// budget is -budget: max runs, the original and the final replay check
	// included; the shrinker gets budget-1.
	budget *int
	// planPath is -plan (the start plan); class is -class; outPath is -o.
	planPath, class, outPath *string
	// quiet is -q; unrandomise is -unrandomise; merge is -merge.
	quiet, unrandomise, merge *bool
	// o is the target's scenario options (sim.Target.Flags), set by Parse.
	o *sim.RaftOptions
	// resolve finishes o after Parse (sim.Target.Flags); its error fails the
	// command.
	resolve func() error
	// lookupTarget resolves -target after Parse (targetFlag).
	lookupTarget func() (sim.Target, error)
}

// registerShrink registers every mangosim shrink flag on fs, the scenario flags
// with rt's defaults. shrinkRun1 and the -target pre-parse (targetPre) both
// call it, so the pre-parse reads args with the same flags as the real parse.
func registerShrink(fs *flag.FlagSet, rt sim.Target) shrinkFlags {
	var v shrinkFlags
	v.wasmPath = fs.String("wasm", rt.WASM, "guest module")
	v.seed = fs.Uint64("seed", 1, "failing seed to shrink (its seeded faults are the starting plan)")
	v.planPath = fs.String("plan", "", "start from this fault plan instead of -seed (its seed and options apply; a flag given here overrides the same flag in the plan's args, and a repeatable -faultpick adds to the plan's picks (the same op picked twice is an error))")
	v.class = fs.String("class", "", `violation class to keep, e.g. "log matching" (default: the first class of the original run)`)
	v.budget = fs.Int("budget", 50, "max runs, the original and the final replay check included")
	v.outPath = fs.String("o", "shrunk.json", "write the minimal plan here")
	v.cacheDir = fs.String("cache", "", "persistent wazero compilation cache dir")
	v.quiet = fs.Bool("q", false, "do not log every run")
	v.unrandomise = fs.Bool("unrandomise", true, "first reset each swarm knob (modes, rates; -servers, -mix, -faults once no fault is left) that differs from the default (-fsyncerr only under the default -fs: a run that names another -fs chose its disk model), keeping the resets that keep the class")
	v.merge = fs.Bool("merge", true, "when no single fault can go, try merging two same-kind faults and retiming the others (the result is then marked derived: not a subset of the original run)")
	v.o, v.resolve = rt.Flags(fs)
	v.lookupTarget = targetFlag(fs)
	return v
}

func shrinkRun1(args []string, stdout, stderr io.Writer, lim shrinkLimits, timedOut *int) int {
	fs := flag.NewFlagSet("shrink", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fail := func(a ...any) int { fmt.Fprintln(stderr, append([]any{"mangosim shrink:"}, a...)...); return 2 }
	// The named target's fields, read before the flags parse (targetPre):
	// the -wasm default and the scenario flags come from the registry entry,
	// not from literals here. The run path below (the shrinker, the checks
	// and the plan replay) is the default target's scenario, so a known
	// target other than it is refused naming it (defaultOnlyTarget).
	rt, err := targetPre("shrink", args, func(fs *flag.FlagSet, def sim.Target) func() (sim.Target, error) {
		return registerShrink(fs, def).lookupTarget
	})
	if err != nil {
		return fail(err)
	}
	if err := defaultOnlyTarget("shrink", "-target", rt); err != nil {
		return fail(err)
	}
	v := registerShrink(fs, rt)
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: mangosim shrink [-seed N] [-class C] [-budget N] [-o shrunk.json] [raft options]")
		fmt.Fprintln(stderr, "       mangosim shrink -plan faults.json [-class C] [-budget N] [-o shrunk.json] [raft options]")
		for _, m := range shrinkModes {
			fmt.Fprintln(stderr, "       "+m.usage)
		}
		fs.PrintDefaults()
	}
	wasmPath, seed, planPath := v.wasmPath, v.seed, v.planPath
	class, budget, outPath := v.class, v.budget, v.outPath
	cacheDir, quiet, unrandomise, merge := v.cacheDir, v.quiet, v.unrandomise, v.merge
	od, resolve := v.o, v.resolve
	var start *host.Plan
	var startNote host.PlanNote // the start plan's caveat (host.ParsePlan), already printed on stderr
	// A -plan start applies the plan's args first and the command line on top,
	// the command line parsed once (so a repeatable -faultpick is not counted
	// twice): -plan is found by a scan that changes nothing.
	if sv, ok := scenario.ScanFlags(fs, args, "plan"); ok && sv["plan"] != "" {
		b, err := os.ReadFile(sv["plan"])
		if err == nil {
			start, startNote, err = host.ParsePlan(b)
		}
		if err != nil {
			return fail(err)
		}
		if startNote != "" {
			fmt.Fprintln(stderr, "mangosim shrink: warning:", startNote)
		}
		if fs.Parse(start.Args) != nil {
			return 2
		}
	}
	if err := fs.Parse(args); err != nil {
		return 2
	}
	// Go's flag parser stops at the first non-flag word, so a -target behind
	// one (`-torn true -target pebble`) was never read, and the shrink would
	// run the default target's scenario on a guest meant for a registry
	// target. Refuse the words instead of silently ignoring them
	// (noLeftoverArgs); the parsed-target check below still holds for the
	// -plan path, whose args are parsed into this FlagSet before the command
	// line.
	if err := noLeftoverArgs("shrink", fs); err != nil {
		return fail(err)
	}
	if (*planPath != "") != (start != nil) {
		return fail("-plan was not found by the flag scan; this is a bug")
	}
	tgt, err := v.lookupTarget()
	if err != nil {
		return fail(err)
	}
	if tgt.Name != rt.Name {
		return fail(fmt.Sprintf("-target %s parsed, but the flags were registered for %s (targetPre read the command line differently)", tgt.Name, rt.Name))
	}
	// A -plan start names the target that ran it (host.Plan.Target, set by
	// the writers): empty only in a plan written before they did, or a
	// hand-built one. A plan of another target is refused naming it, in the
	// form of defaultOnlyTarget: the shrinker and the checks below judge the
	// default target's scenario, never another target's.
	if start != nil && start.Target != "" && start.Target != rt.Name {
		pt, err := targets.Lookup(start.Target)
		if err != nil {
			return fail("the plan's target:", err)
		}
		if err := defaultOnlyTarget("shrink", "the plan's target", pt); err != nil {
			return fail(err)
		}
	}
	if err := resolve(); err != nil {
		return fail(err)
	}
	// o is the parsed value (rt.Flags returns its own defaults pointer).
	o := *od
	if o.Swarm && *planPath != "" {
		return fail("-swarm does not combine with -plan: a plan's args already hold the drawn configuration")
	}
	if *budget < 2 {
		return fail("-budget must be at least 2")
	}
	comp, err := compilerFor(*cacheDir)
	if err != nil {
		return fail(err)
	}
	o.Compiler = comp
	wasm, err := os.ReadFile(*wasmPath)
	if err != nil {
		return fail(err)
	}
	guest := scenario.GuestOf(wasm) // a swarm sched draw is applied only on a guest with the sched set
	if o.Swarm {
		// A swarm seed shrinks as an ordinary plan: take the drawn flags
		// now, so the start plan, every candidate and the written plan hold
		// them explicitly (Q6); the un-randomise step then resets the ones
		// the class does not need (scenario.NonDefaultKnobs).
		ro, _, err := scenario.Resolve(*seed, o, guest)
		if err != nil {
			return fail(err)
		}
		o = ro
	}
	if start == nil {
		if start, err = scenario.PlanFor(*seed, o, guest); err != nil {
			return fail(err)
		}
	}
	// The workload knobs already in the options (a plan shrunk before) are
	// the starting point, not extra args to append to.
	var w0 shrink.Workload
	o.ExtraArgs, w0, err = splitWorkload(o.ExtraArgs)
	if err != nil {
		return fail(err)
	}
	withWorkload := func(w shrink.Workload) sim.RaftOptions {
		o2 := o
		o2.ExtraArgs = append([]string(nil), o.ExtraArgs...)
		if w.Clients > 0 {
			o2.ExtraArgs = append(o2.ExtraArgs, "-clients", fmt.Sprint(w.Clients))
		}
		if w.ClientStop > 0 {
			o2.ExtraArgs = append(o2.ExtraArgs, "-client-stop", w.ClientStop.String())
		}
		return o2
	}
	// The knobs to un-randomise: every swarm knob not at its default, in
	// the order of scenario's knob list, less -fsyncerr when the run names a
	// -fs other than the default (scenario.NonDefaultKnobs): such a run chose
	// its disk model, e.g. the strict -fs posix -fsyncerr posix, and a reset
	// of -fsyncerr alone would write a mixed model no run chose. A run typed
	// with default options has none and shrinks as before.
	var knobs []shrink.Knob
	if *unrandomise {
		for _, k := range scenario.NonDefaultKnobs(o) {
			knobs = append(knobs, shrink.Knob{Flag: k.Flag, Value: k.Value, Default: k.Default, Draw: k.Draw})
		}
	}
	// materialise is the options and plan a candidate runs with: its
	// workload, its knobs at default reset (scenario.ResetKnobs), and, if a
	// draw knob was reset, the plan's generator redrawn for the reset
	// options, so the plan consumes the random streams a seeded run of those
	// options would. The test and the written plan both come from it.
	materialise := func(c shrink.Candidate) (sim.RaftOptions, *host.Plan, error) {
		o2, p := withWorkload(c.Workload), c.Plan
		var reset []string
		draw := false
		for _, k := range c.Knobs {
			if k.AtDefault() {
				reset, draw = append(reset, k.Flag), draw || k.Draw
			}
		}
		o2 = scenario.ResetKnobs(o2, reset...)
		if draw {
			g, err := scenario.DrawOf(p.Seed, o2)
			if err != nil {
				return o2, nil, err
			}
			p = p.Clone()
			p.Gen = g
		}
		return o2, p, nil
	}
	test := func(c shrink.Candidate) ([]string, string, error) {
		o2, p, err := materialise(c)
		if err != nil {
			return nil, "", err
		}
		o2.Plan = p
		ctx, cancel := lim.runCtx()
		defer cancel()
		o2.Ctx = ctx
		out, err := scenario.Run(wasm, p.Seed, o2)
		if err != nil {
			if errors.Is(err, host.ErrStopped) {
				*timedOut++
				err = fmt.Errorf("timeout: stopped after %v of wall time, counted as not reproduced: %w", lim.PerRun, err)
			}
			return nil, "", err
		}
		return out.Report.Classes(), out.Result.TraceHash, nil
	}
	so := shrink.Options{Class: *class, Budget: *budget - 1, Clients: 3, ClientStart: 2 * time.Second, ClientStop: 16 * time.Second, NoMerge: !*merge}
	if w0.Clients > 0 {
		so.Clients = w0.Clients
	}
	if w0.ClientStop > 0 {
		so.ClientStop = w0.ClientStop
	}
	if !*quiet {
		so.Log = stdout
	}
	t0 := time.Now()
	res, err := shrink.Shrink(shrink.Candidate{Plan: start, Workload: w0, Knobs: knobs}, test, so)
	if err != nil {
		return fail(err)
	}
	fo, fp, err := materialise(res.Best)
	if err != nil {
		return fail(err)
	}
	final := fp.Clone()
	final.Target, final.Args = rt.Name, sim.Args(fo)
	if start.Derived || len(res.Derived) > 0 {
		final.Derived = true
	}
	var notes []string
	if start.Note != "" {
		notes = append(notes, start.Note)
	}
	if len(res.Steps) > 0 {
		notes = append(notes, fmt.Sprintf("shrunk from seed %d's %d faults; accepted steps: %s", start.Seed, res.Start, strings.Join(res.Steps, "; ")))
	}
	final.Note = strings.Join(notes, " | ")
	file := final.Marshal()
	if err := os.WriteFile(*outPath, file, 0o644); err != nil {
		return fail(err)
	}

	// Replay check: the written file, parsed back with its own args exactly
	// as `raftsim -plan` does, gives the trace the shrinker accepted. The
	// shrinker keeps its start's version, so a start of an older plan writes
	// one: skip a note already printed for the start plan so shrink prints it
	// once.
	p, note, err := host.ParsePlan(file)
	if err != nil {
		return fail(err)
	}
	if note != "" && note != startNote {
		fmt.Fprintln(stderr, "mangosim shrink: warning:", note)
	}
	rfs := flag.NewFlagSet("replay", flag.ContinueOnError)
	rfs.SetOutput(io.Discard)
	rop, rres := rt.Flags(rfs)
	if err := rfs.Parse(p.Args); err != nil {
		return fail("plan args:", err)
	}
	if err := rres(); err != nil {
		return fail(err)
	}
	ro := *rop
	ro.Fast, ro.Plan, ro.Compiler = o.Fast, p, o.Compiler
	rctx, rcancel := lim.runCtx()
	defer rcancel()
	ro.Ctx = rctx
	out, err := scenario.Run(wasm, p.Seed, ro)
	if err != nil {
		if errors.Is(err, host.ErrStopped) {
			*timedOut++
		}
		return fail(err)
	}
	runs := res.Runs + 1
	fmt.Fprintf(stdout, "\nshrunk %d -> %d fault(s) in %d runs (%d shrinking + 1 replay check), wall %v, keeping %q%s\n",
		res.Start, len(final.Faults), runs, res.Runs, time.Since(t0).Round(time.Millisecond), res.Class, budgetNote(res))
	if w := res.Best.Workload; w != (shrink.Workload{}) {
		fmt.Fprintf(stdout, "workload: clients=%d client-stop=%v (0 = guest default)\n", w.Clients, w.ClientStop)
	}
	if len(knobs) > 0 {
		fmt.Fprintf(stdout, "%s\nargs: %s\n", unrandomisedLine(knobs, res), strings.Join(final.Args, " "))
	}
	if final.Derived {
		fmt.Fprintf(stdout, "NOT A SUBSET of the original run (merged or moved faults, or a reset knob that shapes the seeded draw: %s); -merge=false keeps to subsets\n", strings.Join(append([]string{}, res.Derived...), "; "))
	}
	fmt.Fprint(stdout, final.Describe())
	fmt.Fprintf(stdout, "classes: %v\n", res.Classes)
	for _, v := range out.Report.Violations {
		fmt.Fprintf(stdout, "  VIOLATION %s\n", v)
	}
	fmt.Fprintf(stdout, "trace_sha256=%s\nwrote %s\nreplay: go run ./cmd/mangosim raftsim -wasm %s -plan %s -trace t.txt\n", out.Result.TraceHash, *outPath, *wasmPath, *outPath)
	if out.Result.TraceHash != res.ID {
		fmt.Fprintf(stderr, "mangosim shrink: the written plan does not replay: trace %s, the shrinker accepted %s\n", out.Result.TraceHash, res.ID)
		return 1
	}
	return 0
}

// budgetNote is the shrink summary line's suffix for a shrink the budget
// cut short (Result.Exhausted), whose plan may not be minimal; "" for one
// that finished.
func budgetNote(res *shrink.Result) string {
	if res.Exhausted {
		return " (budget reached: may not be minimal; raise -budget)"
	}
	return ""
}

// unrandomisedLine says which knobs went back to their default and which
// the class needed: "un-randomised: -eio 0.00131 -> default, -servers 5 ->
// 3; needed: -enospc 0.002; not tried: ...". Not tried are the knobs whose
// reset judged nothing (res.Untried): out of budget, a knob that shapes the
// seeded draw while the plan still needs a fault, or a reset whose run
// errored (a per-run timeout).
func unrandomisedLine(start []shrink.Knob, res *shrink.Result) string {
	untried := map[string]bool{}
	for _, f := range res.Untried {
		untried[f] = true
	}
	var reset, needed, notTried []string
	for i, k := range res.Best.Knobs {
		switch {
		case k.AtDefault():
			reset = append(reset, fmt.Sprintf("%s %s -> %s", k.Flag, start[i].Value, shrink.ShowDefault(k.Default)))
		case untried[k.Flag]:
			notTried = append(notTried, k.Flag+" "+k.Value)
		default:
			needed = append(needed, k.Flag+" "+k.Value)
		}
	}
	line := "un-randomised: none"
	if len(reset) > 0 {
		line = "un-randomised: " + strings.Join(reset, ", ")
	}
	if len(needed) > 0 {
		line += "; needed: " + strings.Join(needed, ", ")
	}
	if len(notTried) > 0 {
		line += "; not tried: " + strings.Join(notTried, ", ")
	}
	return line
}

// splitWorkload takes the guest's -clients and -client-stop flags (the last
// of each wins, as in the guest) out of extra guest args.
func splitWorkload(extra []string) ([]string, shrink.Workload, error) {
	var w shrink.Workload
	var rest []string
	for i := 0; i < len(extra); i++ {
		a := strings.TrimPrefix(extra[i], "-")
		a = strings.TrimPrefix(a, "-")
		name, val, hasVal := strings.Cut(a, "=")
		if name != "clients" && name != "client-stop" || !strings.HasPrefix(extra[i], "-") {
			rest = append(rest, extra[i])
			continue
		}
		if !hasVal {
			if i+1 >= len(extra) {
				return nil, w, fmt.Errorf("guest arg %s needs a value", extra[i])
			}
			i++
			val = extra[i]
		}
		if name == "clients" {
			n, err := strconv.Atoi(val)
			if err != nil || n < 1 {
				return nil, w, fmt.Errorf("bad guest -clients %q", val)
			}
			w.Clients = n
		} else {
			d, err := time.ParseDuration(val)
			if err != nil || d <= 0 {
				return nil, w, fmt.Errorf("bad guest -client-stop %q", val)
			}
			w.ClientStop = d
		}
	}
	return rest, w, nil
}
