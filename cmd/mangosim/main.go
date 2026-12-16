// Command mangosim runs the 3-node kv guest (guest.wasm) under the deterministic
// host.
//
//	mangosim -wasm guest.wasm -seed 7 -trace t.txt     one run, write trace
//	mangosim -wasm guest.wasm -sweep 200               seeds 1..200, report divergences
//	mangosim -wasm guest.wasm -sweep 200 -fixed        same, with the bug fixed
//	                                                exit 0 when it ran (a divergence is reported, not judged), 2 when it could not run or the -mem cap ended a guest (-sweep: exit 0, those seeds listed as inconclusive)
//	mangosim bench [-j N] [-prof] [-guestprof 1ms] [-gogc-list 100,400,off]
//	                                                scenario benchmarks, slowdown vs native, guest profile
//	mangosim view [-o t.html] t.txt                    render a trace as one self-contained HTML file
//	mangosim sweep [-target raft] --shard <image-digest> --seeds a:b --out <dir|gs://...>   one shard of the -target target (default raft; -wasm raft.wasm)
//	mangosim build [-v] [-o out.wasm] [packages]  build for wasip1 (-o: with the sha256/crc32 host fast paths); on failure, list every failing package with its class and fix
//	mangosim check [-v] [packages]                 build pre-flight of the test binaries: exit 0 builds, 1 compile error, 3 mangosim limit, 2 could not tell
//	mangosim test [packages] [-seeds a:b] [-j N]  go test with sim.Run sweeps; writes mangosim-out/, prints replay commands
//	GOOS=wasip1 GOARCH=wasm go test -exec 'mangosim exec' ./...   existing tests under the host, per (test, seed) classes, report
//	mangosim env [-std fastpath,net,exec,syscall,cleanup]  print the GOFLAGS/GOOS/GOARCH lines for building with the stdlib overlays (net: loopback through simnet; exec: os/exec runs child guests; syscall: Flock and the Unix names wasip1 lacks; cleanup: a t.TempDir's RemoveAll holds the faults off)
//	mangosim replay <trace>                      replay a raft or sim.Run trace; exit 0 clean, 1 violates, 2 refused, 3 differs
//	mangosim nightly -config continuous/<target>.yaml [-j N]   one night of the continuous run (fetch, build, controls,
//	                                          regression plans, seed budget, replay-confirmed hits, dashboard)
//	mangosim hashes <dir>...                     merge shard summaries into sorted 'seed trace_sha256' lines
//	mangosim hashes -verdict <dir>...           ... or 'seed trace_sha256 verdict classes' lines (targethash.sh)
//	mangosim knownbug [-masks TARGET | -json]    the known-bug registry (knownbug/bugs.json) as a table, mask names or JSON
//	mangosim raftsim -wasm raft.wasm -seed 1 -trace t.txt   the raftsim command: one run, -sweep a:b or -replay t.txt
//	mangosim shrink [-target raft] -wasm raft.wasm -seed 1 [-class "log matching"]   shrink a failing raft seed (or -plan) to a minimal fault plan
//	mangosim version (or mangosim -version)        print one line: module version, vcs revision, go version, GOOS/GOARCH
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"runtime/pprof"
	"strings"
	"time"

	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/internal/raftcmd"
)

// command is a subcommand: `mangosim <name> [args]`.
type command struct {
	name, summary string                                            // the `mangosim <sub>` word and its one-line -h description
	run           func(args []string, stdout, stderr io.Writer) int // the subcommand body; its return value is the process exit code
	stable        bool                                              // in the 0.x promise (docs/compatibility.md; flags in stableFlags); false: listed as experimental
}

// commands lists every subcommand; main dispatches on it and -h prints it, so
// the two cannot disagree.
var commands = []command{
	{"test", "run your go tests as seed sweeps (sim.Run): summary, fault coverage, replay commands", testCmd, true},
	{"exec", "go test -exec runner: GOOS=wasip1 GOARCH=wasm go test -exec 'mangosim exec' ./... (seeds, classes, report; mangosim exec -h)", execCmd, true},
	{"env", "print the shell lines that make the stock go command build with mangosim's stdlib overlays: eval \"$(mangosim env)\" && go test -exec 'mangosim exec' ./...", envCmd, true},
	{"replay", "replay a failing trace (raft or sim.Run) byte for byte; exit 0 clean, 1 violates, 2 refused, 3 differs", replayCmd, true},
	{"view", "render a trace as one self-contained HTML file", viewCmd, true},
	{"build", "build a guest for wasip1; on failure list each failing package with its class and fix", buildCmd, true},
	{"check", "build pre-flight: build the test binaries for wasip1 and, only if that fails, natively; exit 3 for a mangosim limit, 1 for a compile error", checkCmd, false},
	{"report", "write a report bundle (document, scrubbed trace, test binary) for a failing mangosim exec trace that reproduces", reportCmd, false},
	{"serve", "serve a report bundle on a loopback address as a web page, or -export it as a static site", serveCmd, false},
	{"shrink", "shrink a failing raft seed (or -plan) to a minimal fault plan", shrinkCmd, false},
	{"sweep", "run one shard of the raft target (--shard <image> --seeds a:b --out <dir>)", sweepCmd, false},
	{"raftsim", "run one raft seed (-seed), a seed sweep (-sweep a:b) or a -replay and check each run", raftcmd.Main, false},
	{"nightly", "one night of the continuous run: -config continuous/<target>.yaml (controls, regression plans, seed budget, confirmed hits, dashboard)", nightlyCmd, false},
	{"guide", "coverage-guided search over raft fault plans, or a random sweep at equal cost (-mode random)", guideCmd, false},
	{"hashes", "merge shard summaries into sorted 'seed trace_sha256' lines (-verdict: the targethash.sh four-column form)", hashesCmd, false},
	{"knownbug", "print the known-bug registry: -masks TARGET (mask names, one per line) or -json", knownbugCmd, false},
	{"init", "write a crash test for your store into a package (crash_test.go), with the store calls left as blanks", initCmd, false},
	{"targets", "print the target registry: one name per line or -json", targetsCmd, false},
	{"bench", "scenario benchmarks, slowdown vs native, guest profile", benchCmd, false},
	{"version", "print the version: module version, vcs revision, go version, platform (also: mangosim -version)", versionCmd, true},
}

// usage is the top-level help text. Short (all false: `mangosim -h`,
// `mangosim help` and an unknown command), it is the stable subcommands and
// where the rest is. With all (`mangosim help -all`) it goes on with the
// experimental subcommands and the default mode (no command: running the
// 3-node kv guest), whose flags the caller prints after it (PrintDefaults).
func usage(w io.Writer, all bool) {
	fmt.Fprintln(w, "usage: mangosim <command> [args]    (mangosim <command> -h for a command's flags)")
	usageGroup(w, "commands:", true)
	if !all {
		fmt.Fprintln(w, "\nmore: mangosim help -all   (experimental commands and the no-command kv mode)")
		fmt.Fprintln(w, "docs: https://github.com/escoza/mangosim/blob/main/docs/README.md")
		return
	}
	usageGroup(w, "experimental commands (may change or be removed in any 0.x release):", false)
	fmt.Fprintln(w, "\nWithout a command, mangosim runs the 3-node kv spike guest under the host (experimental):")
	fmt.Fprintln(w, "  mangosim -wasm guest.wasm -seed 7 -trace t.txt      one run, write the trace")
	fmt.Fprintln(w, "  mangosim -wasm guest.wasm -sweep 200 [-fixed]       seeds 1..200, report divergences")
	fmt.Fprintln(w, "  exit 0 when it ran (a divergence is reported, not judged), 2 when it could not run or the -mem cap ended a guest (-sweep: exit 0, those seeds listed as inconclusive)")
	fmt.Fprintln(w, "\nflags of that mode:")
}

// usageGroup prints a heading and, under it, every command whose
// command.stable is stable, in table order.
func usageGroup(w io.Writer, header string, stable bool) {
	fmt.Fprintln(w, "\n"+header)
	for _, c := range commands {
		if c.stable == stable {
			fmt.Fprintf(w, "  %-8s %s\n", c.name, c.summary)
		}
	}
}

// helpCmd is `mangosim help [-all]`: the short usage, or with -all the whole
// of it, the flags of the no-command mode included. It prints to stdout and
// returns 0, also for -h. A flag it does not know gets 2, and both the flag
// package's error and the short usage go to stderr.
func helpCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("help", flag.ContinueOnError)
	fs.SetOutput(stderr)
	all := fs.Bool("all", false, "also the experimental commands and the flags of the no-command kv mode")
	fs.Usage = func() {} // helpCmd prints the usage itself, on the stream each case calls for
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			usage(stdout, false) // -h: the short usage, where mangosim help prints it
			return 0
		}
		usage(stderr, false) // a flag error: after the flag package's message, the usage on stderr too
		return 2
	}
	usage(stdout, *all)
	if *all {
		kv := flag.NewFlagSet("mangosim", flag.ContinueOnError)
		kv.SetOutput(stdout)
		kvFlags(kv)
		kv.PrintDefaults()
	}
	return 0
}

func main() {
	if len(os.Args) > 1 {
		for _, c := range commands {
			if os.Args[1] == c.name {
				os.Exit(c.run(os.Args[2:], os.Stdout, os.Stderr))
			}
		}
		if os.Args[1] == "help" {
			os.Exit(helpCmd(os.Args[2:], os.Stdout, os.Stderr))
		}
		if os.Args[1] == "-version" || os.Args[1] == "--version" { // the flag package's two spellings of one flag
			os.Exit(versionCmd(os.Args[2:], os.Stdout, os.Stderr))
		}
		if os.Args[1] == execCopyName { // the rebuild's go test -exec capture tool (exec_rebuild.go): not in the commands table, so no -h
			os.Exit(execCopyCmd(os.Args[2:], os.Stdout, os.Stderr))
		}
		if !strings.HasPrefix(os.Args[1], "-") {
			fmt.Fprintf(os.Stderr, "mangosim: unknown command %q\n\n", os.Args[1])
			usage(os.Stderr, false)
			os.Exit(2)
		}
	}
	os.Exit(kvMain())
}

// kvOpts holds the values of the flags of the no-command mode, as kvFlags
// sets them. Each field's comment names its unit and what its zero value
// does; the flag defaults are in kvFlags.
type kvOpts struct {
	wasmPath    string              // -wasm: the guest module; a file path; "" = no module (ReadFile fails: exit 2)
	seed        uint64              // -seed: the master seed of the one run's random streams; 0 = seed 0, valid as any other (-sweep ignores it)
	sweep       int                 // -sweep: seeds 1..N; count of seeds; 0 = one run (-seed)
	fixed       bool                // -fixed: pass -fixed to the guests; false = the guests run the planted bug (last arrival wins)
	faults      bool                // -faults: one random partition and one follower kill/restart; false = neither
	kill        string              // -kill: node@at[@restart], the times in virtual time; "" = no scheduled kill
	stop        time.Duration       // -stop: virtual time the run stops at; 0 = stops at virtual time 0, once every guest first blocks
	tracePath   string              // -trace: where the one run's trace is written; a file path; "" = no trace file
	sched       bool                // -sched: trace every scheduler step; false = no scheduler-step lines
	schedMode   string              // -schedmode: guest run-queue order; "" = the guest's own (random for a guest with the sched set)
	yieldPct    uint32              // -yield, or MANGOSIM_YIELD (envYield); percent 0-100; 0 = off
	mode        string              // -mode: what the guests do (kv | bench | cpu; raw: no guest args); "" = the kv workload, no FINAL lines
	bench       int                 // -bench: requests the bench-mode driver sends; count; 0 = none (unused in the other modes)
	clockCharge time.Duration       // -clockcharge: virtual time charged per clock read; 0 = off
	clockPhase  host.ClockPhaseMode // -clockphase: realtime clock start; ClockPhaseNone (0) = none: epoch in every run
	spinYield   time.Duration       // -spinyield: virtual time a node blocks after 1024 host calls; 0 = off
	leak        bool                // -wallclock: leak real time into the guest clock; false = the guest clock is virtual only
	interp      bool                // -interp: use the wazero interpreter; false = the wazero compiler
	nodes       int                 // -nodes: number of instances; count; 0 = host.Run's default, 3
	extra       string              // -args: extra guest args; "" = none
	jobs        int                 // -j: parallel runs in a sweep; count of workers; 0 = one worker
	prof        bool                // -prof: print a wall-time breakdown; false = none
	cpuprofile  string              // -cpuprofile: where the host pprof CPU profile is written; a file path; "" = not written
	hashes      string              // -hashes: where a sweep writes 'seed trace_sha256' lines; a file path; "" = not written
	fast        bool                // -fast: fast instantiation; false = the slow reference path
	gogc        string              // -gogc: guest GOGC; "" = no GOGC in the guest environ
	memMiB      int                 // -mem: cap of each guest's linear memory; MiB; 0 = wazero's default, 4 GiB
	guestprof   time.Duration       // -guestprof: guest CPU time per stack sample; wall, not virtual; 0 = off
	cacheDir    string              // -cache: persistent wazero compilation cache dir; a directory path; "" = no cache (the default compiler)
}

// kvFlags defines the flags of the no-command mode on fs and returns their
// values, bound to fs: read them after fs.Parse. kvMain runs the mode on
// them; `mangosim help -all` prints them (PrintDefaults) without a run.
func kvFlags(fs *flag.FlagSet) *kvOpts {
	o := new(kvOpts)
	fs.StringVar(&o.wasmPath, "wasm", "guest.wasm", "guest module")
	fs.Uint64Var(&o.seed, "seed", 1, "seed")
	fs.IntVar(&o.sweep, "sweep", 0, "run seeds 1..N")
	fs.BoolVar(&o.fixed, "fixed", false, "pass -fixed to guests")
	fs.BoolVar(&o.faults, "faults", false, "random partitions + kill/restart of a follower")
	fs.StringVar(&o.kill, "kill", "", "node@at[@restart], e.g. 2@1s@1500ms")
	fs.DurationVar(&o.stop, "stop", 10*time.Second, "virtual stop time")
	fs.StringVar(&o.tracePath, "trace", "", "write trace here")
	fs.BoolVar(&o.sched, "sched", false, "trace every scheduler step")
	fs.StringVar(&o.schedMode, "schedmode", "", "guest run-queue order: fifo, random, pct:<d> (d 0-16) or pct:<d>/<h> (h 1..1048575); default: the guest's own (random when it has the sched overlay)")
	fs.Func("yield", yieldUsage, func(v string) (err error) { o.yieldPct, err = host.ParseYield(v); return err })
	fs.StringVar(&o.mode, "mode", "kv", "kv | bench | cpu")
	fs.IntVar(&o.bench, "bench", 2000, "bench requests")
	fs.DurationVar(&o.clockCharge, "clockcharge", 0, "mean virtual time charged to a node per clock read, e.g. 1us (guest time moves during compute; 0 = off)")
	fs.TextVar(&o.clockPhase, "clockphase", o.clockPhase, fmt.Sprintf("realtime clock start: none (%s in every run) or seed (plus a per-seed phase in [0, %s); the monotonic clock is unchanged", host.DefaultEpoch().Format(time.RFC3339), clockPhaseBoundText()))
	fs.DurationVar(&o.spinYield, "spinyield", 0, "virtual time a node blocks after every 1024 host calls without a real block, e.g. 50ms (a syscall spin cannot freeze time; 0 = off, max 1s)")
	fs.BoolVar(&o.leak, "wallclock", false, "leak real time into the guest clock (benchmarks only; breaks determinism)")
	fs.BoolVar(&o.interp, "interp", false, "use the wazero interpreter")
	fs.IntVar(&o.nodes, "nodes", 3, "number of instances")
	fs.StringVar(&o.extra, "args", "", "extra guest args (space separated)")
	fs.IntVar(&o.jobs, "j", 1, "parallel runs in a sweep")
	fs.BoolVar(&o.prof, "prof", false, "print a wall-time breakdown by category")
	fs.StringVar(&o.cpuprofile, "cpuprofile", "", "write a host pprof CPU profile here")
	fs.StringVar(&o.hashes, "hashes", "", "sweep: write 'seed trace_sha256' lines (sorted by seed) here")
	fs.BoolVar(&o.fast, "fast", true, "fast instantiation: stripped data segments, cached memory image, pooled runtimes (-fast=false for the slow reference path)")
	fs.StringVar(&o.gogc, "gogc", "", "guest GOGC: 100, 400, 800, off (default: none set, an empty guest environ; any non-empty environ, even 100, can change raft traces)")
	fs.IntVar(&o.memMiB, "mem", 0, "cap each guest's linear memory, MiB (0 = wazero default 4 GiB)")
	fs.DurationVar(&o.guestprof, "guestprof", 0, "sample guest wasm stacks every PERIOD (e.g. 1ms) and print a top-20 table; slows the guest several times")
	fs.StringVar(&o.cacheDir, "cache", "", "persistent wazero compilation cache dir")
	return o
}

// kvMain is the mode with no command: it runs the 3-node kv guest once
// (-seed) or as a sweep (-sweep N) and returns the exit code: 2 when the
// run could not be done, else kvTally.exit's (kv.go). It returns rather
// than exits so that the -prof, -guestprof and -cpuprofile reports run.
func kvMain() int {
	flag.Usage = func() { usage(flag.CommandLine.Output(), false) } // -h: the short usage; the flags are in `mangosim help -all`
	o := kvFlags(flag.CommandLine)
	flag.Parse()
	comp, err := compilerFor(o.cacheDir)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	var hp *host.Prof
	if o.prof {
		hp = &host.Prof{}
		defer hp.Report(os.Stdout)
	}
	var gp *host.GuestProf
	if o.guestprof > 0 {
		gp = host.NewGuestProf(o.guestprof)
		defer func() { gp.Stop(); gp.Report(os.Stdout, 20, 0, 0) }()
	}
	if o.cpuprofile != "" {
		f, err := os.Create(o.cpuprofile)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		pprof.StartCPUProfile(f)
		defer pprof.StopCPUProfile()
	}

	wasm, err := os.ReadFile(o.wasmPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	if err := checkSchedMode(o.schedMode, wasm); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	if err := envYield(flag.CommandLine, os.Getenv, &o.yieldPct); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	if err := checkYield(o.yieldPct, wasm); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	mk := func(seed uint64) host.Config {
		cfg := host.Config{
			RunSpec: host.RunSpec{
				Crash:       host.CrashOff,
				Seed:        seed,
				Nodes:       o.nodes,
				StopAt:      o.stop,
				Net:         host.DefaultNet(),
				TraceSched:  o.sched,
				Sched:       o.schedMode,
				Yield:       o.yieldPct,
				ClockCharge: o.clockCharge,
				ClockPhase:  o.clockPhase,
				SpinYield:   o.spinYield,
				Env:         host.GOGCEnv(o.gogc),
				MemPages:    host.MiBToPages(o.memMiB),
				Args: func(id int) []string {
					a := []string{"-id", fmt.Sprint(id), "-mode", o.mode, "-bench", fmt.Sprint(o.bench)}
					if o.mode == "raw" {
						a = nil
					}
					if o.fixed {
						a = append(a, "-fixed")
					}
					if o.extra != "" {
						a = append(a, strings.Fields(strings.ReplaceAll(o.extra, "{id}", fmt.Sprint(id)))...)
					}
					return a
				},
			},
			Harness: host.Harness{
				WallClockLeak: o.leak,
				Interpreter:   o.interp,
				Prof:          hp,
				Fast:          o.fast,
				Compiler:      comp,
				GuestProf:     gp,
			},
		}
		if o.faults {
			cfg.Net.RandPartitions = 1
			cfg.RandKills = 1
		}
		if o.kill != "" {
			p := strings.Split(o.kill, "@")
			var k host.Kill
			fmt.Sscan(p[0], &k.Node)
			k.At, _ = time.ParseDuration(p[1])
			if len(p) > 2 {
				k.RestartAt, _ = time.ParseDuration(p[2])
			}
			cfg.Kills = append(cfg.Kills, k)
		}
		return cfg
	}

	if o.sweep == 0 {
		t, err := kvOne(os.Stdout, wasm, mk(o.seed), o.tracePath, o.mode == "kv")
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		return t.exit(os.Stderr, o.memMiB, false)
	}
	t, el, err := kvSweep(wasm, mk, o.sweep, o.jobs, o.hashes)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	fmt.Printf("sweep seeds=1..%d fixed=%v faults=%v diverged=%d %v wall=%v seeds/s=%.2f (j=%d)\n", o.sweep, o.fixed, o.faults, len(t.diverged), t.sortedDiverged(), el.Round(time.Millisecond), float64(o.sweep)/el.Seconds(), o.jobs)
	return t.exit(os.Stderr, o.memMiB, true)
}
