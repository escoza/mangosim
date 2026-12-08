// Package raftcmd runs the hashicorp/raft guest under the deterministic host
// and checks each run (linearizability + raft invariants).
//
// Main is the body of mangosim raftsim, a row of cmd/mangosim's command table (the
// old same-name wrapper command went in refactor step 16's PR-4; see
// the plan document). The examples name the command
// raftsim; mangosim raftsim takes the same arguments.
//
//	GOOS=wasip1 GOARCH=wasm go build -trimpath -buildvcs=false -o raft.wasm ./raftguest
//	raftsim -wasm raft.wasm -seed 7 -trace t.txt           one run, write trace
//	raftsim -wasm raft.wasm -sweep 1:1000 -j 6             seed sweep in parallel
//	raftsim -wasm raft.wasm -sweep 1:200 -bug nosync       calibration
//	raftsim -wasm raft.wasm -replay t.txt                  replay a trace; exit 2 if the guest differs, warn if the host/Go differ (-strict-host: exit 2)
package raftcmd

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"runtime/pprof"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.escoza.com/mangosim/checker"
	"go.escoza.com/mangosim/coverage"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/raftguest/scenario"
	"go.escoza.com/mangosim/shard"
	"go.escoza.com/mangosim/sim"
	"go.escoza.com/mangosim/targets/raft"
)

// loadPlan reads and parses a fault plan file. The note is host.ParsePlan's
// (host.PlanNote): host.PlanNoteV1 for a version 1 plan (0.1.x), "" for this host's version (host.PlanVersion) and for every other version it reads; the callers
// print it when it is not.
func loadPlan(path string) (*host.Plan, host.PlanNote, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, "", err
	}
	return host.ParsePlan(b)
}

// recordPlan is the plan a record of the run writes, the -faultsout file and
// the trace header's: p at host.RecordVersion, so the record of a version 1
// plan is a version 2 plan, which replays the run and prints no 0.1.x note on
// that replay (TestRaftsimPlanV1Record). nil (no plan ran) stays nil.
func recordPlan(p *host.Plan) *host.Plan {
	if p == nil {
		return nil
	}
	q := p.Clone()
	q.Version = host.RecordVersion(p.Version)
	return q
}

// parseSweep reads the -sweep flag: strict "a:b", no order check; an
// inverted range sweeps no seed, as before.
func parseSweep(s string) (uint64, uint64, error) {
	r, err := shard.ParseSeedRange(s)
	if err != nil {
		return 0, 0, fmt.Errorf("bad -sweep: %w", err)
	}
	return r.First, r.Last, nil
}

// Main runs the raftsim command with args (the arguments after the command
// name), writes the report to stdout and errors and usage to stderr, and
// returns the exit code: 0 clean (and -h); 1 a violation, or a -replay
// trace that differs on the same host; 2 an error, a refused replay, a flag
// error, or a run or sweep with no verdict; 3 a -replay trace that differs
// on a changed host or toolchain. The profile writers (-guestprof,
// -cpuprofile) are flushed on every return after they start.
func Main(args []string, stdout, stderr io.Writer) (code int) {
	fs := flag.NewFlagSet("raftsim", flag.ContinueOnError)
	fs.SetOutput(stderr)
	wasmPath := fs.String("wasm", "raft.wasm", "guest module")
	seed := fs.Uint64("seed", 1, "seed for a single run")
	sweep := fs.String("sweep", "", "seed range a:b (inclusive)")
	jobs := fs.Int("j", 4, "parallel runs in a sweep")
	tracePath := fs.String("trace", "", "write the trace of a single run here")
	ndjsonPath := fs.String("ndjson", "", "write the merged etcd/raft with_tla NDJSON trace of a single run here")
	stopFirst := fs.Bool("stop-first", false, "stop the sweep at the first violation")
	o := sim.Defaults()
	resolveOpts := sim.Register(fs, &o)
	fs.BoolVar(&o.TraceSched, "sched", false, "trace scheduler steps")
	prof := fs.Bool("prof", false, "print a wall-time breakdown by category")
	cpuprofile := fs.String("cpuprofile", "", "write a host pprof CPU profile here")
	hashes := fs.String("hashes", "", "sweep: write 'seed trace_sha256' lines (sorted by seed) here")
	traceDir := fs.String("traces", "", "sweep: write each seed's trace to DIR/<seed>.txt")
	branch := fs.Duration("branch", -1, "run -base until this virtual time, then re-seed with each seed (needs -fast, the default; 0 = right after boot)")
	base := fs.Uint64("base", 0, "seed of the shared prefix with -branch")
	fork := fs.Bool("fork", false, "with -branch in a sweep: run the prefix once and fork every seed from a snapshot")
	fast := fs.Bool("fast", true, "fast instantiation: stripped data segments, cached memory image, pooled runtimes (-fast=false for the slow reference path)")
	guestprof := fs.Duration("guestprof", 0, "sample guest wasm stacks every PERIOD (e.g. 1ms) and print a top-20 table; slows the guest several times")
	cacheDir := fs.String("cache", "", "persistent wazero compilation cache dir")
	replay := fs.String("replay", "", "replay a trace file written by -trace (args come from its header); exit 2 if the guest differs; a different host or Go toolchain only warns, and the result says whether the trace still matched (see -strict-host)")
	strictHost := fs.Bool("strict-host", false, "with -replay: exit 2 if the host or Go toolchain differs from the one that wrote the trace, instead of replaying with a warning")
	planPath := fs.String("plan", "", "run this fault plan (faults.json) instead of the seed's random faults; its seed and options apply; a flag given here overrides the same flag in the plan's args, and a repeatable -faultpick adds to the plan's picks (the same op picked twice is an error)")
	faultsOut := fs.String("faultsout", "", "write the run's fault plan (faults.json) here before it runs")
	dropFaults := fs.Bool("dropfaults", false, "run the seed's fault plan with its timed faults removed and its generator kept: the control for \"does this failure need a timed fault\" (-faults 0 is not: it also changes every message delay); the per-op faults (-eio, -enospc, -lostfsync, -drop, -faultpick) stay as set, because zeroing one stops its random draws and so changes the run: zero them by hand for a fault-free run, a different run; with -plan, empty that plan's faults; with -faultsout, write the emptied plan")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: mangosim raftsim [-wasm raft.wasm] [-seed N] [-trace FILE] [-prof] [raft options]")
		fmt.Fprintln(stderr, "       mangosim raftsim [-wasm raft.wasm] -sweep a:b [-j N] [-stop-first] [-hashes FILE] [-traces DIR]")
		fmt.Fprintln(stderr, "       mangosim raftsim [-wasm raft.wasm] -replay FILE [-strict-host]")
		fs.PrintDefaults()
	}
	// A -plan run applies the plan's args first and the command line on top,
	// and the command line is parsed once, after the plan's args: -plan is
	// found by a scan that changes nothing, so a repeatable flag
	// (-faultpick) given on the command line is not counted twice. (A
	// -replay run takes its plan from the trace header, below.)
	var planned *host.Plan
	if v, ok := scenario.ScanFlags(fs, args, "plan", "replay"); ok && v["plan"] != "" && v["replay"] == "" {
		var err error
		var note host.PlanNote
		if planned, note, err = loadPlan(v["plan"]); err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
		if note != "" {
			fmt.Fprintln(stderr, "warning:", note)
		}
		keep, keepTrace, keepOut := *wasmPath, *tracePath, *faultsOut
		if err := fs.Parse(planned.Args); err != nil {
			return parseExit(err)
		}
		*wasmPath, *tracePath, *faultsOut = keep, keepTrace, keepOut // a plan never sets these
	}
	if err := fs.Parse(args); err != nil {
		return parseExit(err)
	}
	if *replay == "" && (*planPath != "") != (planned != nil) {
		fmt.Fprintln(stderr, "raftsim: -plan was not found by the flag scan; this is a bug")
		return 2
	}
	// -dropfaults is one run of one emptied plan: the same refusals -plan
	// has, before any file is read or guest run (a -replay takes its plan
	// from the trace header, and a plan run does not re-draw -swarm's
	// configuration; write the plan with -faultsout and run it with -plan
	// for those).
	if *dropFaults {
		if *replay != "" {
			fmt.Fprintln(stderr, "-dropfaults does not combine with -replay: a replay runs the plan the trace header names")
			return 2
		}
		if *sweep != "" || *branch >= 0 {
			fmt.Fprintln(stderr, "-dropfaults runs one seed: it does not combine with -sweep or -branch")
			return 2
		}
		if o.Swarm {
			fmt.Fprintln(stderr, "-dropfaults does not combine with -swarm: write the plan with -faultsout, empty its faults, run it with -plan")
			return 2
		}
	}
	var want host.Header
	var wantBody []byte
	var hostChange string // how this host differs from the one that wrote the -replay trace
	if *replay != "" {
		raw, err := os.ReadFile(*replay)
		if err == nil {
			want, wantBody, err = host.ReadTraceFile(raw, host.TraceForRerun) // a replay runs the seed: a trace of another stream layout is refused
		}
		var wasm []byte
		if err == nil {
			wasm, err = os.ReadFile(*wasmPath)
		}
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
		// The disk model is the trace's: seeded from its header (absent =
		// disk.Strict) before the plan's and the trace's args, so a model
		// flag recorded in those args wins (R4). A -fs or -fsyncerr given
		// here, on the replay's own command line, does not: it is refused
		// below when it differs from the model the replay runs.
		cliModel, cliSet := o.Model(), map[string]bool{}
		fs.Visit(func(f *flag.Flag) { cliSet[f.Name] = true })
		m, err := want.DiskModel()
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
		scenario.ApplyModel(&o, m)
		// The trace's plan (embedded, or named by -plan in its args) goes
		// first and the trace's args on top, each parsed once.
		planned = want.Plan
		if v, ok := scenario.ScanFlags(fs, want.Args, "plan"); planned == nil && ok && v["plan"] != "" {
			var err error
			var note host.PlanNote
			if planned, note, err = loadPlan(v["plan"]); err != nil {
				fmt.Fprintln(stderr, err)
				return 2
			}
			if note != "" {
				fmt.Fprintln(stderr, "warning:", note)
			}
		}
		keep := *wasmPath
		if planned != nil {
			if err := fs.Parse(planned.Args); err != nil {
				return parseExit(err)
			}
		}
		if err := fs.Parse(want.Args); err != nil {
			return parseExit(err)
		}
		*wasmPath, *tracePath, *faultsOut, *sweep = keep, "", "", ""
		if run := o.Model(); (cliSet["fs"] && cliModel.FS != run.FS) || (cliSet["fsyncerr"] && cliModel.FsyncErr != run.FsyncErr) {
			fmt.Fprintf(stderr, "refusing to replay %s: -fs/-fsyncerr on the command line select disk model %s, but the trace replays under %s (its header and args); a replay runs the recorded model, so drop the flag, or run the seed without -replay\n", *replay, cliModel, run)
			return 2
		}
		got := host.NewHeader(wasm, want.Seed, want.Args, o.Model())
		got.Fork = want.Fork // a fork trace (mangosim replay -branch) replays like raftsim -branch
		hard, soft := want.DiffSplit(got)
		if *strictHost {
			hard = append(hard, soft...)
		}
		if len(hard) > 0 {
			fmt.Fprintf(stderr, "refusing to replay %s (seed %d): the build differs from the one that wrote it\n  %s\n", *replay, want.Seed, strings.Join(hard, "\n  "))
			return 2
		}
		if !*strictHost {
			if hostChange = want.HostChange(got); hostChange != "" {
				fmt.Fprintln(stderr, host.ReplayHostWarning(*replay, hostChange))
			}
		}
	}
	if planned != nil {
		if *sweep != "" || *branch >= 0 {
			fmt.Fprintln(stderr, "-plan runs one plan: it does not combine with -sweep or -branch")
			return 2
		}
		o.Plan, *seed = planned, planned.Seed
	}
	if *cacheDir != "" {
		c, err := host.NewCompiler(*cacheDir)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
		o.Compiler = c
	}
	o.Fast = *fast
	if *branch >= 0 {
		o.Branch = &host.Branch{At: *branch}
		o.BaseSeed = *base
	}
	// The profile flush runs on every return from here: the guest profile's
	// table, then the CPU profile, then, on a 0 return only, the -prof
	// report (the order of the deferred writers on a clean return before).
	// A violation prints the -prof report itself before its 1 (below), and
	// an error code skips it, as the old exit paths did.
	stopGuestProf, stopCPU := func() {}, func() {}
	defer func() {
		stopGuestProf()
		stopCPU()
		if code == 0 && o.Prof != nil {
			o.Prof.Report(stdout)
		}
	}()
	if *prof {
		o.Prof = &host.Prof{}
	}
	if *cpuprofile != "" {
		f, err := os.Create(*cpuprofile)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
		pprof.StartCPUProfile(f)
		stopCPU = pprof.StopCPUProfile
	}
	if *guestprof > 0 {
		gp := host.NewGuestProf(*guestprof)
		o.GuestProf = gp
		stopGuestProf = func() { gp.Stop(); gp.Report(stdout, 20, 0, 0) }
	}
	if err := resolveOpts(); err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	wasm, err := os.ReadFile(*wasmPath)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	guest := scenario.GuestOf(wasm) // a swarm sched draw is applied only on a guest with the sched set
	// -dropfaults is the timed-faults-off control, exactly the manual path: the
	// plan is generated as -faultsout generates it (below), its fault list
	// emptied, and it runs as -plan runs one (the refusals above are -plan's,
	// plus -swarm's). With -plan, the loaded plan is emptied instead. With
	// -faultsout, the block below writes o.Plan: the emptied plan.
	if *dropFaults {
		if planned == nil {
			if planned, err = scenario.PlanFor(*seed, o, guest); err != nil {
				fmt.Fprintln(stderr, err)
				return 2
			}
		}
		planned.DropFaults()
		o.Plan, *seed = planned, planned.Seed
	}
	if *sweep == "" {
		if *faultsOut != "" {
			p := o.Plan
			if p == nil {
				if p, err = scenario.PlanFor(*seed, o, guest); err != nil {
					fmt.Fprintln(stderr, err)
					return 2
				}
			}
			if err := os.WriteFile(*faultsOut, recordPlan(p).Marshal(), 0o644); err != nil {
				fmt.Fprintln(stderr, err)
				return 2
			}
		}
		out, err := scenario.Run(wasm, *seed, o)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
		if *tracePath != "" {
			// A -swarm run records the drawn flags, not -swarm (Q6), so the
			// trace replays on a host that has no swarm mode.
			hargs, choice, err := scenario.SwarmHeaderArgs(*seed, args, o, guest)
			if err != nil {
				fmt.Fprintln(stderr, err)
				return 2
			}
			h := host.NewHeader(wasm, *seed, hargs, out.Options.Model())
			h.Target = raft.Target.Name // the registry name of the target that ran, so mangosim replay dispatches on it
			h.Plan, h.Swarm = recordPlan(o.Plan), choice
			h.Liveness = host.ResolveLiveness(scenario.Config(*seed, out.Options))     // the drawn core (K5); nil without -liveness
			h.Supervisor = host.ResolveSupervisor(scenario.Config(*seed, out.Options)) // nil without -restart-on-exit
			os.WriteFile(*tracePath, h.Marshal(out.Result.Trace), 0o644)
		}
		if *ndjsonPath != "" {
			os.WriteFile(*ndjsonPath, checker.TLANDJSON(out.Result.Trace), 0o644)
		}
		r := out.Result
		fmt.Fprintf(stdout, "seed=%d trace_sha256=%s lines=%d steps=%d virt=%v wall=%v check=%v\n", *seed, r.TraceHash,
			strings.Count(string(r.Trace), "\n"), r.Steps, r.VirtEnd, r.Wall.Round(time.Millisecond), out.Report.CheckTime.Round(time.Millisecond))
		fmt.Fprintf(stdout, "  %s\n", out.Report.Summary())
		if out.Bad() {
			fmt.Fprintf(stdout, "  disk %s\n", out.ModelTags()) // D9: metadata, the verdict is the checker's
		}
		fmt.Fprintf(stdout, "  coverage %s\n", coverage.Analyze(r.Trace).Counts())
		for _, l := range host.DiskFaultLines(r.DiskFaults, 20) {
			fmt.Fprintf(stdout, "  %s\n", l)
		}
		line, err := swarmLine(*seed, o, guest)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
		if line != "" {
			fmt.Fprintf(stdout, "  %s\n", line)
		}
		differs := *replay != "" && !bytes.Equal(r.Trace, wantBody)
		for _, v := range out.Report.Violations {
			if differs && hostChange != "" {
				fmt.Fprintf(stdout, "  VIOLATION (in this run, not the recorded one) %s\n", v)
			} else {
				fmt.Fprintf(stdout, "  VIOLATION %s\n", v)
			}
		}
		for _, w := range out.Report.Warnings {
			fmt.Fprintf(stdout, "  warning %s\n", w)
		}
		if *replay != "" {
			if code := reportReplay(stdout, *replay, differs, hostChange, len(out.Report.Violations), r.TraceHash, want.TraceSHA256); code != 0 {
				return code
			}
		}
		// The single-seed verdict, in the sweep's classify order (one
		// decision function for both modes); seedVerdict holds the exit
		// code and the closing line, so Main only acts on them.
		k := classify(out.Bad(), len(out.Report.Vacuous), len(out.Report.Inconclusive()))
		if k == kindBad && o.Prof != nil {
			o.Prof.Report(stdout)
		}
		code, msg := seedVerdict(k, out.Report.Inconclusive())
		if msg != "" {
			fmt.Fprintln(stdout, msg)
		}
		return code // the vacuous branch is driven end to end by TestSweepVacuousExit2
	}
	a, b, err := parseSweep(*sweep)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	// Compile once before timing, so seeds/s measures runs only.
	// This sweep is deliberately unbounded: unlike mangosim sweep's
	// -seed-timeout (cmd/mangosim/bounds.go), raftsim is a debugging tool whose
	// runs a human watches, not a 12h chunk whose slots a runaway seed must
	// not hold; a stalled run is stopped by the operator.
	if err := host.Warm(wasm, o.Fast, o.Compiler); err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	t0 := time.Now()
	var snap *host.Snapshot
	if *fork {
		if snap, err = scenario.Snapshot(wasm, o); err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
		// The branch point waits for a host wait to end (host.Branch); said
		// once per sweep, with no bound: the sweep must equal the one without
		// -fork, which cannot refuse mid-run.
		if note := scenario.BranchWaitNote(snap); note != "" {
			fmt.Fprintf(stderr, "raftsim: -branch %v: %s\n", o.Branch.At, note)
		}
		fmt.Fprintf(stdout, "snapshot at %v (base seed %d): %d MiB guest memory, %v\n", snap.At, o.BaseSeed, snap.Bytes>>20, snap.Take.Round(time.Millisecond))
	}
	var mu sync.Mutex
	var timeouts, lvInconc, errored []uint64
	var tl tally // the bad, vacuous and inconclusive seeds
	hs := map[uint64]string{}
	var stop atomic.Bool
	done := atomic.Int64{}
	cover := coverage.Set{} // union of the seeds' coverage (Q2)
	shard.ForEachSeed(*jobs, shard.SeedRange{First: a, Last: b}, func(s uint64) bool {
		var out *scenario.Outcome
		var err error
		if snap != nil {
			out, err = scenario.RunFork(snap, s, o)
		} else {
			out, err = scenario.Run(wasm, s, o)
		}
		if err != nil {
			mu.Lock()
			fmt.Fprintln(stderr, "seed", s, err) // under mu: stderr may be any io.Writer
			errored = append(errored, s)
			mu.Unlock()
			return !stop.Load()
		}
		done.Add(1)
		if *traceDir != "" {
			os.WriteFile(fmt.Sprintf("%s/%d.txt", *traceDir, s), out.Result.Trace, 0o644)
		}
		cov := coverage.Analyze(out.Result.Trace)
		mu.Lock()
		hs[s] = out.Result.TraceHash
		cover.Add(cov)
		mu.Unlock()
		if fmt.Sprint(out.Report.Linearizable) == "Unknown" {
			mu.Lock()
			timeouts = append(timeouts, s) // porcupine gave up: linearizability unchecked for this seed
			mu.Unlock()
		}
		if lv := out.Report.Liveness; lv != nil && len(lv.Inconclusive) > 0 {
			mu.Lock()
			lvInconc = append(lvInconc, s) // the core could not be held to progress: no liveness verdict
			mu.Unlock()
		}
		k := classify(out.Bad(), len(out.Report.Vacuous), len(out.Report.Inconclusive()))
		mu.Lock()
		nk := tl.add(s, k)
		switch k {
		case kindBad:
			fmt.Fprintf(stdout, "BAD seed=%d sha=%s %s %s\n    replay: %s\n", s, out.Result.TraceHash[:16], out.ModelTags(), out.Report.Summary(), scenario.ReplayCommand(s, o, guest))
			if *stopFirst {
				stop.Store(true)
			}
		case kindVacuous:
			if nk <= maxVacuousLines {
				fmt.Fprintf(stdout, "ERRORED seed=%d %s\n    replay: %s\n", s, strings.Join(out.Report.Vacuous, "; "), scenario.ReplayCommand(s, o, guest))
			}
		case kindInconclusive:
			if nk <= maxVacuousLines {
				fmt.Fprintf(stdout, "%s seed=%d\n    replay: %s\n", checker.Summarize(checker.VerdictInconclusive, out.Report.Inconclusive(), nil), s, scenario.ReplayCommand(s, o, guest))
			}
		default:
			if len(out.Report.Warnings) > 0 && os.Getenv("RAFTSIM_WARN") != "" {
				fmt.Fprintf(stdout, "warn seed=%d %v\n", s, out.Report.Warnings)
			}
		}
		mu.Unlock()
		return !stop.Load()
	})
	el := time.Since(t0)
	n := done.Load()
	sort.Slice(timeouts, func(i, j int) bool { return timeouts[i] < timeouts[j] })
	sort.Slice(lvInconc, func(i, j int) bool { return lvInconc[i] < lvInconc[j] })
	sort.Slice(errored, func(i, j int) bool { return errored[i] < errored[j] })
	tl.sort()
	bad, vacuous := tl.bad, tl.vacuous
	nerr := len(errored) + len(vacuous)
	if w := shard.ErroredWarning(nerr, 0, int(n)+len(errored)); w != "" {
		fmt.Fprintln(stdout, w)
	}
	fmt.Fprintf(stdout, "sweep %d:%d runs=%d bad=%d %v wall=%v seeds/s=%.2f (j=%d) lin_timeouts=%d %v%s%s%s\n", a, b, n, len(bad), bad, el.Round(time.Millisecond), float64(n)/el.Seconds(), *jobs, len(timeouts), timeouts, livenessSummary(o.Liveness, lvInconc), erroredSummary(errored, vacuous), tl.suffix())
	fmt.Fprintf(stdout, "  coverage %s (distinct over the sweep)\n", cover.Counts())
	if *hashes != "" {
		writeHashes(*hashes, hs)
	}
	if nerr > 0 {
		return 2 // errored or vacuous seeds have no verdict: the sweep is not a pass
	}
	return 0
}

// parseExit is the exit code of a failed fs.Parse, the one flag.ExitOnError
// gave before (the FlagSet has printed the error and the usage to stderr):
// 0 for -h, 2 for any other error.
func parseExit(err error) int {
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	return 2
}

// maxVacuousLines caps the ERRORED lines a sweep prints for vacuous seeds;
// the sweep line counts and lists them all.
const maxVacuousLines = 10

// seedKind is the sweep's bucket for one finished run. The order is the
// precedence: bad outranks everything, a vacuous run is reported as vacuous
// (it is also inconclusive, Report.Inconclusive lists Vacuous), and an
// inconclusive run (the same Report.Inconclusive gate as mangosim's callers:
// sweep, nightly, replay, RelaxCheck) is never clean.
type seedKind int

const (
	kindBad seedKind = iota
	kindVacuous
	kindInconclusive
	kindClean
)

// classify is the verdict for one finished run, from the three Report
// counts every caller gates on (plain data at the scenario boundary, Code
// of Code B1).
func classify(bad bool, vacuous, inconclusive int) seedKind {
	switch {
	case bad:
		return kindBad
	case vacuous > 0:
		return kindVacuous
	case inconclusive > 0:
		return kindInconclusive
	}
	return kindClean
}

// seedVerdict is the single-seed exit code and closing line of a run of
// kind k (review 1015 X1); Main prints msg when it is not empty and exits
// with code when it is not 0. Violations exit 1 (the report above lists
// them, so there is no closing line). A run that is neither clean nor
// violating is not a pass and exits 2: a vacuous run, and an inconclusive
// one (an unreadable trace line, a porcupine timeout, a liveness
// precondition that did not hold: the same Report.Inconclusive gate as
// mangosim's callers, sweep, nightly, replay and scenario.RelaxCheck).
// inconclusive is Report.Inconclusive, the reasons the line names;
// Summarize is the one producer of the verdict text (checker/verdict.go).
func seedVerdict(k seedKind, inconclusive []string) (code int, msg string) {
	switch k {
	case kindBad:
		return 1, ""
	case kindVacuous:
		return 2, "  ERRORED: the run is vacuous (no workload ran, see the warnings above); this is not a pass (exit 2)"
	case kindInconclusive:
		return 2, fmt.Sprintf("  %s (a check could not decide this run; this is not a pass, exit 2)",
			checker.Summarize(checker.VerdictInconclusive, inconclusive, nil))
	}
	return 0, ""
}

// tally is the sweep's record of the seeds that were not clean, one list
// per seedKind bucket. The workers add every finished run under the sweep
// mutex; the sweep line reads the lists after sort.
type tally struct {
	bad     []uint64 // seeds with violations
	vacuous []uint64 // seeds whose run was vacuous (errored)
	inconc  []uint64 // seeds a check could not decide
}

// add records seed s in k's list and returns that list's new length (the
// sweep prints the first maxVacuousLines of a bucket in full). A clean run
// is in no list, and add returns 0 for it.
func (t *tally) add(s uint64, k seedKind) int {
	switch k {
	case kindBad:
		t.bad = append(t.bad, s)
		return len(t.bad)
	case kindVacuous:
		t.vacuous = append(t.vacuous, s) // no workload ran: errored, never clean
		return len(t.vacuous)
	case kindInconclusive:
		t.inconc = append(t.inconc, s) // a check could not decide: neither clean nor violating
		return len(t.inconc)
	}
	return 0
}

// sort puts each list in seed order (the workers finish out of order).
func (t *tally) sort() {
	for _, l := range [][]uint64{t.bad, t.vacuous, t.inconc} {
		sort.Slice(l, func(i, j int) bool { return l[i] < l[j] })
	}
}

// suffix is the last part of the sweep line: " inconclusive=N [seeds]",
// the runs a check could not decide (neither clean nor violating: an
// unreadable trace line, a porcupine timeout, a liveness precondition that
// did not hold; a vacuous run is listed as vacuous instead). They stay in
// runs= but are not clean: clean = runs - bad - inconclusive - errored -
// vacuous. Empty when there were none, so the line of every other sweep is
// unchanged; the field is last, after erroredSummary, so readers of the
// fields before it (cloud/merge.sh) see no move. An inconclusive sweep
// still exits 0, as mangosim sweep does ("exit 0 when the shard completed"):
// the seeds are recorded, not failed.
func (t *tally) suffix() string {
	if len(t.inconc) == 0 {
		return ""
	}
	return fmt.Sprintf(" inconclusive=%d %v", len(t.inconc), t.inconc)
}

// erroredSummary is the last part of the sweep line: " errored=N [seeds]
// vacuous=M [seeds]", the seeds whose run failed (not counted in runs=) and
// the ones that ran no workload (checker.Report.Vacuous; counted in runs=).
// Neither has a verdict. Empty when both are empty, so the line of every
// other sweep is unchanged (cloud/merge.sh reads the fields before it).
func erroredSummary(errored, vacuous []uint64) string {
	if len(errored) == 0 && len(vacuous) == 0 {
		return ""
	}
	return fmt.Sprintf(" errored=%d %v vacuous=%d %v", len(errored), errored, len(vacuous), vacuous)
}

// livenessSummary is the tail of the sweep line for the K5 liveness phase:
// " liveness_inconclusive=N [seeds]", the runs whose precondition did not
// hold (no verdict: neither a pass nor a violation, so they must show
// without RAFTSIM_WARN). It is empty for a sweep without -liveness that had
// none, so the line of every other sweep is unchanged. The field is last:
// cloud/merge.sh reads the fields before it.
func livenessSummary(on bool, seeds []uint64) string {
	if !on && len(seeds) == 0 {
		return ""
	}
	return fmt.Sprintf(" liveness_inconclusive=%d %v", len(seeds), seeds)
}

// reportReplay prints the outcome of a single -replay run to w. differs says
// the run's trace is not the recorded one; hostChange (see host.Header.HostChange)
// is non-empty when the host or Go toolchain differs from the recording's;
// nViol is the number of violations of this run. It returns 0 to carry on
// (the caller then exits 1 if the run is bad), or the exit code to stop with.
func reportReplay(w io.Writer, file string, differs bool, hostChange string, nViol int, gotHash, wantHash string) int {
	if differs && hostChange != "" {
		// Nothing was reproduced and mangosim itself may be the cause:
		// exit 3, not the 1 of a reproduced violation.
		fmt.Fprintf(w, "  %s (hash %s vs %s)\n", host.ReplayHostDiffers(file, hostChange), gotHash, wantHash)
		return 3
	}
	if differs {
		fmt.Fprintf(w, "  replay: trace DIFFERS from %s (hash %s vs %s)\n", file, gotHash, wantHash)
		return 1
	}
	fmt.Fprintf(w, "  replay: trace identical to %s", file)
	if hostChange != "" {
		fmt.Fprint(w, host.ReplayHostIdentical(hostChange))
		if nViol > 0 {
			// The checks run in the host, which changed: these violations are
			// this mangosim's, not known to be the recorded ones (as mangosim replay says).
			fmt.Fprintf(w, "; %s", host.ReplayChecksNote)
		}
	}
	fmt.Fprintln(w)
	return 0
}

// swarmLine is the "swarm: FLAGS" line of a -swarm run (the flags the seed's
// draw resolved to), or "" without -swarm. It fails if the draw cannot be
// resolved, for instance on the zero Guest.
func swarmLine(seed uint64, o sim.RaftOptions, g scenario.Guest) (string, error) {
	if !o.Swarm {
		return "", nil
	}
	ro, _, err := scenario.Resolve(seed, o, g)
	if err != nil {
		return "", fmt.Errorf("raftsim: resolve swarm draw for seed %d: %w", seed, err)
	}
	return "swarm: " + strings.Join(sim.Args(ro), " "), nil
}

func writeHashes(path string, hs map[uint64]string) {
	var seeds []uint64
	for s := range hs {
		seeds = append(seeds, s)
	}
	sort.Slice(seeds, func(i, j int) bool { return seeds[i] < seeds[j] })
	var b strings.Builder
	for _, s := range seeds {
		fmt.Fprintf(&b, "%d %s\n", s, hs[s])
	}
	os.WriteFile(path, []byte(b.String()), 0o644)
}
