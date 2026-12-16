package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/internal/diskkeep"
	"go.escoza.com/mangosim/raftguest/scenario"
	"go.escoza.com/mangosim/sim"
	"go.escoza.com/mangosim/targets"
)

// bundleRefusedFlags is every flag of a trace replay that replay <bundle-dir>
// refuses (exit 2) rather than ignores, with the reason it prints. The -from
// flags are refused before, with or without a directory.
var bundleRefusedFlags = map[string]string{
	"wasm":           "it replays its own test binary",
	"no-build":       "a bundle replay takes no rebuild: it replays its own test binary",
	"cache":          "a bundle replay takes no compilation cache",
	"no-relax-check": "a bundle replay runs no relax check",
}

// replayCmd is `mangosim replay [-wasm raft.wasm] [-cache DIR] <trace>`: it
// replays a raft trace written by `mangosim sweep --shard` or `raftsim -trace`,
// from any build of mangosim. A host or Go toolchain that differs from the one
// that wrote the trace is a warning, not a refusal: most host changes leave
// the trace identical, and the report says whether it was (see
// host.ReplayHostIdentical and host.ReplayHostDiffers). -strict-host refuses
// instead. A different guest wasm is always refused. The seed and options come from the trace's header, so the only
// other input is the guest wasm, found next to the trace (raft.wasm up to
// three directories above it), in the working directory, or at /raft.wasm
// (the container image).
//
// A raft run that injected disk faults lists them after the verdict, each
// with the -faultpick that suppresses it (as raftsim and natsim list them),
// so a replaying user can reproduce the run without the fault.
//
// The trace's header names the target that wrote it (Header.Target; empty =
// a trace from before the writers set it, and raft): an unknown name is
// refused (exit 2), and so is a known non-raft target, naming it — mangosim
// replay replays the default target's scenario only, and another target's
// trace must not be judged with the raft checker.
//
// With -from the trace is resumed from a mid-run state, and with -from -branch
// its seed is forked from there; a fork trace replays from its header (see
// replay_fork.go and docs/concepts.md).
//
// Experimental: given a directory, mangosim replay replays the report bundle in
// it (RR2, replayBundle): a directory `mangosim report` wrote, or an export of
// one, run from a checkout of the bundle's commit. It runs the bundle's own
// trace.txt, test.wasm and time zone database (so -wasm, -cache and
// -no-relax-check are refused with a directory: bundleRefusedFlags;
// -strict-host is accepted and refuses an unverifiable host identity too),
// finds the package from the working directory or -dir, and prints and exits
// as for a mangosim exec trace. A refusal because the build differs
// (errBuildDiffers) adds how to install the recording toolchain (buildHint),
// and a bundle recorded on another OS or architecture says so (osNote). A
// directory with no run.json is refused (exit 2, "not a report bundle"), and
// so is a run.json given as the file.
//
// A "sim:<name>" trace (from sim.Run in a go test) is replayed by the go test
// command in its header, because the test binary is its host: mangosim runs it
// (without a shell) with MANGOSIM_REPLAY set to the trace and reads the outcome
// back through MANGOSIM_REPLAY_STATUS.
//
// Exit codes (sim.ReplayStatus):
//
//	0  reproduced byte for byte, and the run has no violations
//	1  reproduced byte for byte, and the run has violations: the expected
//	   outcome of replaying a failing seed (they are printed); or it is
//	   INCONCLUSIVE: a check could not decide (porcupine ran out of its
//	   checker.LinTimeout, an invariant-kit warning), which is not a pass
//	   either. Traces from a fault plan (-plan, Header.Plan) use the same codes.
//	2  refused, or could not run: no header, or the guest wasm differs from
//	   the one that wrote the trace (D1's check, which names the field); with
//	   -strict-host, also a different host or Go toolchain; a missing wasm, a
//	   build error; or, for a mangosim exec trace, an identical replay of an
//	   internal error of mangosim (the message says "internal error
//	   reproduced"; the refusals name a field or a file instead)
//	3  the trace DIFFERS: the run is not deterministic, or, when the host or
//	   Go toolchain also changed (a warning, and the line "NOT REPRODUCED"),
//	   mangosim itself may have changed behaviour; either way nothing was
//	   reproduced.
//	   (mangosim exec traces also use 3 for an identical replay of an unsupported
//	   or inconclusive run: "unsupported reproduced (not a failure)",
//	   "inconclusive reproduced (not a failure)".)
func replayCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("replay", flag.ContinueOnError)
	fs.SetOutput(stderr)
	wasmPath := fs.String("wasm", "", "guest module (default: raft.wasm near the trace, in the working directory, or /raft.wasm)")
	dirPath := fs.String("dir", "", "experimental: the package directory to mount (default: the recorded directory, then the module around the working directory or the trace)")
	noBuild := fs.Bool("no-build", false, "experimental: do not rebuild the test binary of an exec trace when no candidate has the trace's guest_sha256 (refuse as before the rebuild existed)")
	cacheDir := fs.String("cache", "", "persistent wazero compilation cache dir")
	var rf replayFromFlags
	fs.StringVar(&rf.from, "from", "", "experimental: resume the raft trace `FILE` from a mid-run state: run its seed to -at, snapshot, and check the resumed run reproduces the rest of the trace")
	fs.DurationVar(&rf.at, "at", 0, "experimental: with -from: the branch point, virtual time (the first scheduler point at or after it, once every node has booted, with no node in an fsync or spin wait; a wait moves it to the next such point, noted on stderr, and a move past 1s is refused with the point to ask for instead)")
	fs.StringVar(&rf.branch, "branch", "", "experimental: with -from: fork the seeds `A:B` from the branch point, each re-seeded, and write each as a fork trace (-out). Forks are not seeds")
	fs.StringVar(&rf.out, "out", "", "experimental: with -from -branch: the `DIR` for the fork traces")
	fs.BoolVar(&rf.rate, "rate", false, "experimental: with -from -branch: print the snapshot cost and the fork rate")
	fs.BoolVar(&rf.sched, "sched", false, "experimental: with -from: trace scheduler steps in the resumed part only (the comparison then ignores the run lines)")
	fs.DurationVar(&rf.stop, "stop", 0, "experimental: with -from: stop the resumed part at this virtual time (the comparison covers the trace before it)")
	fs.BoolVar(&rf.strictHost, "strict-host", false, "refuse (exit 2) a trace written by a different or unverifiable host build or Go toolchain, instead of replaying with a warning")
	noRelax := fs.Bool("no-relax-check", false, "experimental: do not replay a violating raft trace with the realistic torn rule (-tornprofile ordered in place of posix) to tag it survives, strict-only (likely model artefact; confirm with a causal A/B) or n/a")
	keepDir, keepMB := keepFlags(fs)
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: mangosim replay [-wasm raft.wasm] [-dir DIR] [-no-build] [-cache DIR] [-no-relax-check] [-strict-host] [-keep-disk DIR [-keep-disk-max-mb N]] <trace>")
		fmt.Fprintln(stderr, "       mangosim replay [-wasm raft.wasm] -from <trace> -at D [-sched] [-stop D]")
		fmt.Fprintln(stderr, "       mangosim replay [-wasm raft.wasm] -from <trace> -at D -branch A:B -out DIR [-rate]")
		fmt.Fprintln(stderr, "       mangosim replay [-strict-host] [-dir DIR] [-keep-disk DIR [-keep-disk-max-mb N]] <bundle-dir>   (experimental: a report bundle; without -dir, from a checkout of its commit)")
		fs.PrintDefaults()
	}
	var rest []string
	for len(args) > 0 {
		if err := fs.Parse(args); err != nil {
			return 2
		}
		if fs.NArg() == 0 {
			break
		}
		rest = append(rest, fs.Arg(0))
		args = fs.Args()[1:]
	}
	keep, err := keepFromFlags(*keepDir, *keepMB)
	if err == nil {
		err = keep.Check()
	}
	if err != nil {
		fmt.Fprintf(stderr, "mangosim replay: %v\n", err)
		return 2
	}
	if keep != nil && (rf.from != "" || rf.branch != "") {
		fmt.Fprintf(stderr, "mangosim replay: %s does not go with -from or -branch: a resumed or forked run is not captured\n", keep.Origin())
		return 2
	}
	if rf.from != "" {
		if len(rest) != 0 {
			fmt.Fprintln(stderr, "mangosim replay: -from takes the trace as its value, not as an argument")
			return 2
		}
		rf.waitMax = branchWaitMax // not a flag: the command's policy, so no caller can forget it
		return replayFrom(rf, *wasmPath, *cacheDir, stdout, stderr)
	}
	if rf.at != 0 || rf.branch != "" || rf.out != "" || rf.rate || rf.sched || rf.stop != 0 {
		fmt.Fprintln(stderr, "mangosim replay: -at, -branch, -out, -rate, -sched and -stop go with -from")
		return 2
	}
	if len(rest) != 1 {
		fs.Usage()
		return 2
	}
	if fi, err := os.Stat(rest[0]); err == nil && fi.IsDir() {
		// A bundle replay takes none of the trace flags: refuse each one
		// given rather than ignore it.
		bad := ""
		fs.Visit(func(f *flag.Flag) {
			if why, ok := bundleRefusedFlags[f.Name]; ok && bad == "" {
				bad = fmt.Sprintf("-%s does not go with a report bundle: %s", f.Name, why)
			}
		})
		if bad != "" {
			fmt.Fprintf(stderr, "mangosim replay: %s\n", bad)
			return 2
		}
		return replayBundle(rest[0], *dirPath, execHostPolicyOf(rf.strictHost), keep, stdout, stderr)
	}
	if filepath.Base(rest[0]) == bundleName(roleDoc) {
		fmt.Fprintf(stderr, "mangosim replay: %s is a report document, not a trace: give its directory\n", rest[0])
		return 2
	}
	rc, out := replayFileRelax(rest[0], *wasmPath, *dirPath, *cacheDir, !*noRelax, rf.strictHost, keep, stdout, stderr, !*noBuild)
	if out != nil {
		// The replayed run's injected disk faults, after the verdict, on
		// every exit code the run itself can give (the nightly's replayFile
		// and the MANGOSIM_REPLAY exec path print none, so their output is
		// unchanged; a fork trace reaches this print too: its replay is a
		// full run that returns its outcome). A run without disk faults
		// prints nothing here.
		for _, l := range host.DiskFaultLines(out.Result.DiskFaults, 20) {
			fmt.Fprintf(stdout, "  %s\n", l)
		}
	}
	return rc
}

// replayFile is the body of replayCmd for one trace file (wasmPath "" = look
// for raft.wasm). It returns the exit code and, for a raft trace that was run,
// the replay's outcome (the nightly confirms a hit by replaying it twice).
func replayFile(file, wasmPath, cacheDir string, stdout, stderr io.Writer) (int, *scenario.Outcome) {
	// No rebuild: the nightly and its replays run a binary they named (-wasm)
	// or one the trace's out directory still holds, never a build of their own.
	return replayFileRelax(file, wasmPath, "", cacheDir, false, false, nil, stdout, stderr, false)
}

// replayFileRelax is replayFile; with relax, a raft trace whose replay
// violates is also run once under the realistic models and tagged (a
// "relax-check:" line, scenario.RelaxCheck). The tag is output only: the exit
// code and the outcome are the replay's. With strict, a different host or Go
// toolchain is refused (-strict-host). dirPath is replay's -dir ("" = no
// flag): the package directory an exec trace mounts, alone when given. keep
// (nil = no capture) is the disk capture of replay -keep-disk: each kind opens
// it or keepGuard refuses the run, so a kind that drops the request is an
// error. allowBuild lets an exec trace's test binary be rebuilt when no
// candidate has the trace's guest_sha256 (execBuildWasm; -no-build turns
// that off).
func replayFileRelax(file, wasmPath, dirPath, cacheDir string, relax, strict bool, keep *diskkeep.Request, stdout, stderr io.Writer, allowBuild bool) (int, *scenario.Outcome) {
	rc, out := replayFileKept(file, wasmPath, dirPath, cacheDir, relax, strict, keep, stdout, stderr, allowBuild)
	return keepGuard(keep, rc, stderr), out
}

// replayFileKept is replayFileRelax before keepGuard.
func replayFileKept(file, wasmPath, dirPath, cacheDir string, relax, strict bool, keep *diskkeep.Request, stdout, stderr io.Writer, allowBuild bool) (int, *scenario.Outcome) {
	fail := func(a ...any) (int, *scenario.Outcome) { fmt.Fprintln(stderr, a...); return 2, nil }

	raw, err := os.ReadFile(file)
	if err != nil {
		return fail(err)
	}
	want, wantBody, err := parseTraceChecked(raw, host.TraceForRerun)
	if err != nil {
		return fail(err)
	}
	if strings.HasPrefix(want.Target, "sim:") {
		return replaySim(file, want, cacheDir, strict, keep, stdout, stderr), nil
	}
	if strings.HasPrefix(want.Target, "exec:") {
		return replayExec(file, want, wantBody, wasmPath, dirPath, execHostPolicyOf(strict), keep, stdout, stderr, allowBuild), nil
	}
	if _, err := replayTarget(want); err != nil {
		return fail(err)
	}
	ho, err := optionsFromHeader(want, stderr)
	if err != nil {
		return fail(err)
	}
	if keep != nil && (ho.branch >= 0 || want.Fork != nil) {
		return fail(fmt.Sprintf("mangosim replay: %s: a fork trace is not captured: its replay is not a seed's own run", keep.Origin()))
	}
	wasm, change, comp, rc := prepareRaft(file, want, ho.o.Model(), wasmPath, cacheDir, strict, stderr)
	if rc != 0 {
		return rc, nil
	}
	if want.Swarm != nil {
		// Metadata only: the header args already hold these as flags.
		j, _ := json.Marshal(want.Swarm)
		fmt.Fprintf(stdout, "swarm: %s\n", j)
	}
	ho.hostChange = change
	ho.o.Compiler = comp
	if ho.branch >= 0 || want.Fork != nil {
		return replayForkTrace(file, want, wantBody, wasm, ho, stdout, stderr)
	}
	var sink keepSink // a nil interface without a request: finishKeep reads nil as never opened
	if keep != nil {
		s, err := keep.Open(diskkeep.RunInfo{Target: want.Target, Seed: ho.seed})
		if err != nil {
			return fail(fmt.Sprintf("mangosim replay: %v", termSafeErr(err)))
		}
		sink = s
		ho.o.DiskTap = host.TapFor(s)
	}
	out, err := scenario.Run(wasm, ho.seed, *ho.o)
	if err != nil {
		finishKeep(keep, sink, "", false, 2, stdout, stderr)
		return fail(err)
	}
	rc = reportReplay(out, ho.seed, file, want.TraceSHA256, out.Result.Trace, wantBody, "trace identical to "+file, change, stdout)
	if relax && out.Bad() {
		printRelax(wasm, ho.seed, *ho.o, stdout)
	}
	rc = finishKeep(keep, sink, out.Result.TraceHash, bytes.Equal(out.Result.Trace, wantBody), rc, stdout, stderr)
	return rc, out
}

// printRelax prints the relax-check line of a violating raft replay. A failed
// check is reported, never an error: it is metadata.
func printRelax(wasm []byte, seed uint64, o sim.RaftOptions, stdout io.Writer) {
	o.DiskTap = nil // the captured run is the replay, never its relax re-run
	r, err := scenario.RelaxCheck(wasm, seed, o)
	if err != nil {
		fmt.Fprintf(stdout, "  relax-check: failed (%v)\n", err)
		return
	}
	fmt.Fprintf(stdout, "  relax-check: %s", r.Tag)
	if len(r.Beyond) > 0 {
		fmt.Fprintf(stdout, " (beyond-real models %s; relaxed run: %s)", strings.Join(r.Beyond, ", "), r.Summary)
	}
	fmt.Fprintln(stdout)
}

// prepareRaft finds and reads the guest wasm for a raft trace, refuses it
// (rc 2) if the guest differs from the one that wrote the trace, or the
// replay's disk model m (optionsFromHeader's) differs from a recorded one,
// and opens
// the compile cache. A host or Go toolchain that differs is refused only with
// strict; otherwise it is a warning on stderr and change describes it (for
// reportReplay, which says whether the trace still matched). rc is 0 when the
// replay can go on.
func prepareRaft(file string, want host.Header, m disk.Model, wasmPath, cacheDir string, strict bool, stderr io.Writer) (wasm []byte, change string, comp *host.Compiler, rc int) {
	path := wasmPath
	if path == "" {
		// Replay dispatches on the header's target through the registry
		// (replayTarget has refused every name but the default's): the
		// guest's file name is that entry's -wasm default.
		rt, err := traceTarget(want)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return nil, "", nil, 2
		}
		path = findWasm(file, rt.WASM)
	}
	wasm, err := os.ReadFile(path)
	if err != nil {
		fmt.Fprintln(stderr, err, "(pass -wasm)")
		return nil, "", nil, 2
	}
	got := host.NewHeader(wasm, want.Seed, want.Args, m)
	got.Fork = want.Fork // a fork trace is replayed as a fork
	hard, soft := want.DiffSplit(got)
	if strict {
		hard = append(hard, soft...)
	}
	if len(hard) > 0 {
		fmt.Fprintf(stderr, "refusing to replay %s (seed %d): the build differs from the one that wrote it\n  %s\n(replay with the mangosim of the same commit, or the container image that ran the sweep: podman run --entrypoint /mangosim <image> replay ...)\n",
			file, want.Seed, strings.Join(hard, "\n  "))
		return nil, "", nil, 2
	}
	if !strict {
		if change = want.HostChange(got); change != "" {
			fmt.Fprintln(stderr, host.ReplayHostWarning(file, change))
		}
	}
	comp, err = compilerFor(cacheDir)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return nil, "", nil, 2
	}
	return wasm, change, comp, 0
}

// headerOpts are the run options a raft trace's header encodes.
type headerOpts struct {
	// o is the scenario options the trace header's args (and a fault plan's)
	// parsed into, from the target's Flags.
	o      *sim.RaftOptions
	seed   uint64        // the run's seed (a fork's branch seed; a plan's seed)
	branch time.Duration // -branch AT, or -1
	base   uint64        // -base: the seed of a fork's shared prefix
	// target is the registry name of the target whose flags parsed the args
	// (the default target's): the Header.Target of traces written from it.
	target string
	// hostChange says how the replaying host differs from the recorded one
	// ("" = it does not); set by the caller from prepareRaft.
	hostChange string
}

// optionsFromHeader parses a raft trace header's args (raftsim flags, maybe
// with raftsim's own, which are accepted and ignored) into scenario options.
// Replay, -from and the fork replays all build their options here, so they
// cannot differ from each other. The disk model is seeded from the header
// (Header.DiskModel: absent = disk.Strict) before any args are parsed, so a
// model flag in the plan's or the trace's args wins over it (R4), and the
// model in force when the trace was written (disk.DefaultModel may have
// moved since) never leaks into a replay.
func optionsFromHeader(want host.Header, stderr io.Writer) (*headerOpts, error) {
	// The dispatch is refused here, through replayTarget, so no caller (mangosim
	// replay, -from, a fork replay, the model re-derivation) can reach the
	// raft scenario with a trace whose header names a known target with no
	// mangosim replay, or a name the registry does not know: the scenario flags
	// come from that entry, the same one sweep parses.
	rt, err := replayTarget(want)
	if err != nil {
		return nil, err
	}
	rfs := flag.NewFlagSet("trace args", flag.ContinueOnError)
	rfs.SetOutput(stderr)
	o, resolve := rt.Flags(rfs)
	seed := rfs.Uint64("seed", want.Seed, "")
	branch := rfs.Duration("branch", -1, "")
	base := rfs.Uint64("base", 0, "")
	rfs.BoolVar(&o.TraceSched, "sched", false, "")
	rfs.BoolVar(&o.Fast, "fast", true, "")
	for _, n := range []string{"wasm", "trace", "sweep", "hashes", "traces", "cache", "replay", "cpuprofile", "plan", "faultsout", "ndjson"} {
		rfs.String(n, "", "")
	}
	for _, n := range []string{"stop-first", "fork", "prof", "dropfaults"} {
		rfs.Bool(n, false, "")
	}
	rfs.Int("j", 0, "")
	rfs.Duration("guestprof", 0, "")
	m, err := want.DiskModel()
	if err != nil {
		return nil, err
	}
	scenario.ApplyModel(o, m)
	// A run from a fault plan (raftsim -plan): the plan's options first, then
	// the header's args on top, as raftsim applied them; the plan itself
	// comes from the header, so the plan file is not needed.
	if p := want.Plan; p != nil {
		if err := rfs.Parse(p.Args); err != nil {
			return nil, fmt.Errorf("cannot parse the fault plan's args: %w", err)
		}
	}
	if err := rfs.Parse(want.Args); err != nil {
		return nil, fmt.Errorf("cannot parse the trace header's args: %w", err)
	}
	if want.Plan != nil {
		o.Plan, *seed = want.Plan, want.Plan.Seed
	}
	if err := resolve(); err != nil {
		return nil, err
	}
	return &headerOpts{o: o, seed: *seed, branch: *branch, base: *base, target: rt.Name}, nil
}

// reportReplay prints a raft replay's outcome and compares got (the replay's
// trace, or the part of it that is compared) to wantTrace. same says what a
// match means ("trace identical to FILE"). hostChange (see prepareRaft) is
// non-empty when the host differs from the recorded one: a match then says it
// held despite the change, and a difference says it may be mangosim's, and that
// nothing was reproduced. It returns the exit code.
func reportReplay(out *scenario.Outcome, seed uint64, file, wantSHA string, got, wantTrace []byte, same, hostChange string, stdout io.Writer) int {
	r := out.Result
	identical := bytes.Equal(got, wantTrace)
	vprefix := "VIOLATION"
	if !identical && hostChange != "" {
		vprefix = "VIOLATION (in this run, not the recorded one)"
	}
	fmt.Fprintf(stdout, "seed=%d trace_sha256=%s lines=%d steps=%d virt=%v wall=%v\n", seed, r.TraceHash,
		strings.Count(string(r.Trace), "\n"), r.Steps, r.VirtEnd, r.Wall.Round(time.Millisecond))
	fmt.Fprintf(stdout, "  %s\n", out.Report.Summary())
	for i, v := range out.Report.Violations {
		if i == 10 {
			fmt.Fprintf(stdout, "  ... and %d more violations\n", len(out.Report.Violations)-10)
			break
		}
		fmt.Fprintf(stdout, "  %s %s\n", vprefix, v)
	}
	if !identical && hostChange != "" {
		fmt.Fprintf(stdout, "  %s (hash %s vs %s)\n", host.ReplayHostDiffers(file, hostChange), r.TraceHash, wantSHA)
		return int(sim.ReplayDiffers)
	}
	if identical && hostChange != "" {
		same += host.ReplayHostIdentical(hostChange)
	}
	if !identical {
		fmt.Fprintf(stdout, "  replay: trace DIFFERS from %s (hash %s vs %s): the run is not deterministic\n", file, r.TraceHash, wantSHA)
		return int(sim.ReplayDiffers)
	}
	if len(out.Report.Violations) > 0 && hostChange != "" {
		// Not "reproduced" or "as recorded": the checks run in the host, which
		// changed, so the recording may never have had these violations.
		fmt.Fprintf(stdout, "  replay: %s (%s); the run violates (exit 1)\n", same, host.ReplayChecksNote)
		return int(sim.ReplayViolates)
	}
	if len(out.Report.Violations) > 0 {
		fmt.Fprintf(stdout, "  replay: %s, and the run violates, as recorded (exit 1: the failure is reproduced)\n", same)
		return int(sim.ReplayViolates)
	}
	if inc := out.Report.Inconclusive(); len(inc) > 0 {
		for _, w := range inc {
			fmt.Fprintf(stdout, "  INCONCLUSIVE %s\n", w)
		}
		fmt.Fprintf(stdout, "  replay: %s, and the run is INCONCLUSIVE: a check could not decide, so this is not a pass (exit 1)\n", same)
		return sim.ReplayInconclusive.ExitCode()
	}
	fmt.Fprintf(stdout, "  replay: %s, no violations\n", same)
	return int(sim.ReplayClean)
}

// replaySim replays a sim.Run trace by running the go test command in its
// header. The command is parsed, not given to a shell: it must have the shape
// sim.Run writes, `[cd DIR &&] MANGOSIM_REPLAY=FILE go test PKG -run PATTERN
// -count=1`, and FILE is replaced by the trace given (it may have been moved).
func replaySim(file string, h host.Header, cacheDir string, strict bool, keep *diskkeep.Request, stdout, stderr io.Writer) int {
	dir, pkg, run, err := parseSimReplay(h.Replay)
	if err != nil {
		fmt.Fprintf(stderr, "%s was written by a sim.Run scenario (%s), whose replay is its go test command; it cannot be run from here (%v):\n  %s\n", file, h.Target, err, h.Replay)
		return int(sim.ReplayRefused)
	}
	abs, err := filepath.Abs(file)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return int(sim.ReplayRefused)
	}
	sf, err := os.CreateTemp("", "mangosim-replay-status-")
	if err != nil {
		fmt.Fprintln(stderr, err)
		return int(sim.ReplayRefused)
	}
	sf.Close()
	defer os.Remove(sf.Name())
	cmd := simTestCmd(dir, pkg, run, nil, []string{"MANGOSIM_REPLAY=" + abs, "MANGOSIM_REPLAY_STATUS=" + sf.Name()})
	cmd.Stdout, cmd.Stderr = stdout, stderr
	if cacheDir != "" {
		cmd.Env = append(cmd.Env, "MANGOSIM_CACHE="+cacheDir)
	}
	if strict {
		cmd.Env = append(cmd.Env, host.StrictHostEnv+"=1")
	}
	if keep == nil {
		// Off: an inherited MANGOSIM_KEEP_DISK must not reach sim.Run, which
		// would capture behind this process's back (no manifest check).
		cmd.Env = append(cmd.Env, keepEnvName+"=", keepEnvBoundVar+"=")
	} else {
		// The test binary opens the request itself (sim.Run reads the same two
		// settings, and its Open applies the DIR rules again); both front ends
		// Checked it before any replay, and this process reads the manifest
		// after.
		keep.Delegate()
		cmd.Env = append(cmd.Env, keepEnvName+"="+keep.Dir(), keepEnvBoundVar+"="+strconv.FormatInt(keep.MaxMiB(), 10))
	}
	shown := dir
	if shown == "" {
		shown = "."
	}
	fmt.Fprintf(stderr, "mangosim: in %s: MANGOSIM_REPLAY=%s go test %s -run '%s' -count=1\n", shown, abs, pkg, run)
	runErr := cmd.Run()
	b, _ := os.ReadFile(sf.Name())
	var code int
	var word string
	if n, _ := fmt.Sscanf(string(b), "%d %s", &code, &word); n != 2 {
		fmt.Fprintf(stderr, "mangosim replay: the go test run reported no replay outcome (%v): no test of scenario %q ran, or it did not build\n", runErr, strings.TrimPrefix(h.Target, "sim:"))
		return int(sim.ReplayRefused)
	}
	fmt.Fprintf(stdout, "mangosim replay: %s (exit %d)\n", word, code)
	return keepSimEnd(keep, h, code, stdout, stderr)
}

// simTestCmd is the go test command that runs a sim.Run scenario's test, in
// dir ("" = the current directory): `go test PKG -run RUN -count=1 [extra]`
// with env added to hostTestEnv(os.Environ()) (stripping mangosim env's
// GOOS/GOARCH/GOFLAGS so the host-side test binary builds natively). The sim
// replay and the sim shrink both build their child here, so they run the test
// the header names the same way.
func simTestCmd(dir, pkg, run string, extra, env []string) *exec.Cmd {
	cmd := exec.Command("go", append([]string{"test", pkg, "-run", run, "-count=1"}, extra...)...)
	cmd.Dir = dir
	cmd.Env = append(hostTestEnv(os.Environ()), env...)
	return cmd
}

// keepSimEnd is the end of a sim: replay with a capture: the child test binary
// wrote the tree, so this reads the MANIFEST.json it wrote last and checks it
// is this trace's (target, seed, body hash). A replay that is identical or
// violating must have one, or the replay never captured what it claims: exit 2.
// A replay that differs has none by design: the note, and the exit code stays.
func keepSimEnd(keep *diskkeep.Request, h host.Header, code int, stdout, stderr io.Writer) int {
	if keep == nil || code == int(sim.ReplayRefused) {
		return code
	}
	if code == int(sim.ReplayDiffers) {
		fmt.Fprintf(stderr, "mangosim replay: %s: the replay differs from the recording, so the tree in %s has no MANIFEST.json\n", keep.Origin(), keep.Dir())
		return code
	}
	sum, err := keep.ReadSummary(diskkeep.RunInfo{Target: h.Target, Seed: h.Seed}, h.TraceSHA256)
	if errors.Is(err, fs.ErrNotExist) {
		fmt.Fprintf(stderr, "mangosim replay: %s: the go test run wrote no disk tree (no MANIFEST.json in %s; the module's mangosim sim package may predate %s)\n", keep.Origin(), keep.Dir(), keepEnvName)
		return int(sim.ReplayRefused)
	}
	if err != nil {
		fmt.Fprintf(stderr, "mangosim replay: %s: the test binary's capture is not usable: %v; the tree in %s is incomplete\n", keep.Origin(), termSafeErr(err), keep.Dir())
		return int(sim.ReplayRefused)
	}
	fmt.Fprintf(stdout, "mangosim replay: %s: kept %d captures (%d files, %d bytes) in %s\n", keep.Origin(), sum.Captures, sum.Files, sum.Bytes, keep.Dir())
	return code
}

// parseSimReplay splits a sim.Run replay line into its parts (see
// replaySim). dir is "" when the line has no cd.
func parseSimReplay(line string) (dir, pkg, run string, err error) {
	w, err := shellWords(line)
	if err != nil {
		return "", "", "", err
	}
	if len(w) >= 3 && w[0] == "cd" && w[2] == "&&" {
		dir, w = w[1], w[3:]
	}
	if len(w) != 7 || !strings.HasPrefix(w[0], "MANGOSIM_REPLAY=") || w[1] != "go" || w[2] != "test" || strings.HasPrefix(w[3], "-") || w[4] != "-run" || w[6] != "-count=1" {
		return "", "", "", fmt.Errorf("not of the form [cd DIR &&] MANGOSIM_REPLAY=FILE go test PKG -run PATTERN -count=1")
	}
	return dir, w[3], w[5], nil
}

// shellWords splits s at spaces, honouring single quotes (and the quote,
// backslash-escaped, that ends and reopens them), which is all the quoting
// sim.Run writes.
func shellWords(s string) ([]string, error) {
	var out []string
	var cur strings.Builder
	in, inQ := false, false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case inQ && c == '\'':
			inQ = false
		case inQ:
			cur.WriteByte(c)
		case c == '\'':
			inQ, in = true, true
		case c == '\\' && i+1 < len(s):
			i++
			cur.WriteByte(s[i])
			in = true
		case c == ' ' || c == '\t':
			if in {
				out = append(out, cur.String())
				cur.Reset()
				in = false
			}
		case strings.IndexByte("\"$`;|<>(){}*?[]~#\n", c) >= 0:
			return nil, fmt.Errorf("unsupported shell syntax %q", c)
		default:
			cur.WriteByte(c)
			in = true
		}
	}
	if inQ {
		return nil, fmt.Errorf("unterminated quote")
	}
	if in {
		out = append(out, cur.String())
	}
	return out, nil
}

// findWasm looks for the guest file name (the target's WASM, raft.wasm) next
// to the trace and up to three directories above it (mangosim-out layouts), then
// in the working directory, then at the root (/raft.wasm).
func findWasm(trace, name string) string {
	dir, err := filepath.Abs(filepath.Dir(trace))
	if err == nil {
		for i := 0; i < 4; i++ {
			if p := filepath.Join(dir, name); exists(p) {
				return p
			}
			dir = filepath.Dir(dir)
		}
	}
	if exists(name) {
		return name
	}
	return "/" + name
}

// traceTarget resolves the registry target a trace's header names: its
// Header.Target, or the default target when that is empty (a trace written
// before the writers set the field ran the default target's scenario, so it
// still replays byte-identically). An unknown name is targets.Lookup's
// error, which the callers refuse (exit 2).
func traceTarget(want host.Header) (sim.Target, error) {
	name := want.Target
	if name == "" {
		name = defaultTargetName
	}
	return targets.Lookup(name)
}

// replayTarget is the registry entry a non-sim, non-exec trace replays
// through: traceTarget's resolution minus the targets whose replay path
// mangosim replay does not have. The replay below is the default target's
// scenario (its Flags parse the header args, its WASM is the guest
// findWasm looks for, scenario.Run replays it and the raft checks judge
// it). The raft runner's family targets (the entries whose Family is the
// default target's name: badger, rosedb) share that scenario, those flags and those checks, so their traces
// replay through their own entry: the name is kept (a fork trace written
// from one carries it) and the guest looked for is the family's wasm. Any
// other known target is refused naming it, so its traces are never judged
// with another target's checker.
func replayTarget(want host.Header) (sim.Target, error) {
	rt, err := traceTarget(want)
	if err != nil {
		return sim.Target{}, err
	}
	if rt.Name != defaultTargetName && rt.Family != defaultTargetName {
		return sim.Target{}, fmt.Errorf("the trace's target %q is known but has no mangosim replay yet: mangosim replay replays the %s scenario (an empty target or %q)", rt.Name, defaultTargetName, defaultTargetName)
	}
	return rt, nil
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }
