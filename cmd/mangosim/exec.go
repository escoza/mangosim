package main

// mangosim exec: the `go test -exec` runner (T1).
//
//	GOOS=wasip1 GOARCH=wasm go test -exec 'mangosim exec' ./...
//
// The go command builds each package's test binary and runs
// `mangosim exec <pkg.test> -test.* flags` in the package directory. mangosim exec
// lists the tests, runs every (test, seed) in a fresh guest instance under
// the deterministic host, classifies it, prints the seed-lo output plus a
// summary, writes a report, and exits honestly (exitHelp).

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/internal/gitignore"
)

// execRecord is one (test, seed) line of report.json.
type execRecord struct {
	Test        string `json:"test"`                   // the test's display name ("(whole binary)" under MANGOSIM_WHOLE)
	Seed        uint64 `json:"seed"`                   // the seed this record's run used
	Class       string `json:"class"`                  // the run's outcome (classify): pass, fail, fault-fail, timeout, ...
	Reason      string `json:"reason,omitempty"`       // why that outcome; "" for a pass
	Skipped     bool   `json:"skipped,omitempty"`      // the test called t.Skip (class inconclusive); false for every other outcome
	VirtualNS   int64  `json:"virtual_ns"`             // the run's virtual clock at exit, ns (host.Result.VirtEnd); 0 when the host stopped the run
	WallNS      int64  `json:"wall_ns"`                // the run's wall time, ns
	TraceSHA256 string `json:"trace_sha256,omitempty"` // sha256 of the run's trace body (host.Result.TraceHash); "" if no host result
	Trace       string `json:"trace,omitempty"`        // path of the run's recorded trace.txt; "" for a pass (only non-pass runs write one)
	Replay      string `json:"replay,omitempty"`       // the "mangosim replay <trace>" command; "" when none was written
	FaultPlan   string `json:"fault_plan,omitempty"`   // path of the run's faults.json; "" when the run has no plan
	// Under faults: how many op faults the run injected and of which kinds,
	// the faults-off baseline's class (failing seeds only), the
	// fault-surfaced tag, and the MANGOSIM_PLAN form of the replay.
	FaultsInjected int    `json:"faults_injected,omitempty"`
	Net            string `json:"net,omitempty"`         // the guest's net note: "simnet" or "in-guest fake, no faults"
	FaultRate      string `json:"fault_rate,omitempty"`  // the rate the run ran the profile at (seedTune): the seed's drawn one or the explicit MANGOSIM_FAULT_RATE, as the plan and the header record it; "" is 1, for ever
	FaultKinds     string `json:"fault_kinds,omitempty"` // the injected faults as "<count> <kind>, ..."; "" with faults off
	Baseline       string `json:"baseline,omitempty"`    // class of the faults-off re-run (attribute); "" when none was made
	Tag            string `json:"tag,omitempty"`         // tagFaultSurfaced when the injected fault surfaced in the guest's output; "" otherwise
	PlanReplay     string `json:"plan_replay,omitempty"` // the shell command that re-runs the seed under MANGOSIM_PLAN; "" when there is no plan
	// Knobs are the tunable values the run resolved, by knob name (knobsOf):
	// the values package knob drew or pinned, for every seed, pass or fail.
	// nil when the run resolved no knob (MANGOSIM_KNOBS unset or off, or no
	// knob call); encoding/json sorts map keys, so the bytes are deterministic.
	Knobs map[string]int `json:"knobs,omitempty"`
	// Pairs are the pairs the run reached, as "<operation>@<activity>"
	// (coverage.Analyze.Pairs): an operation that started while a background
	// activity ran. Sorted, each once. nil when the run reached none.
	Pairs []string `json:"pairs,omitempty"`
	// Emulated is the fixed tables this run's guest read (host.Result.Emulated):
	// "rlimit" for a getrlimit or setrlimit, "uname" for a uname. nil = none.
	Emulated []string `json:"emulated,omitempty"`
	// Setup is true when the run made a crashtest.Setup call (host
	// Result.SetupCalls > 0): the test's setup ran under it. A run that never
	// called Setup reads false.
	Setup bool `json:"setup,omitempty"`
	// SetupEnd is true when the run's faults, if a window ever opened, were
	// held off at its end (host Result.SetupHeld): a crashtest.Setup hold was
	// open (a run stopped inside the setup, a hold a leaked goroutine or a
	// child left open, or a TestMain that held m.Run), or the verdict dropped
	// a hold the run left open.
	SetupEnd bool `json:"setup_end,omitempty"`
	// SetupBreak is true when a Setup's function left by panic or
	// runtime.Goexit (t.Fatal, t.Skip: host Result.SetupBreak), so the run
	// ran past a setup that did not return.
	SetupBreak bool `json:"setup_break,omitempty"`
	// A record holds nothing else of its run: a *host.Result's Disks reach the run's Sim (the
	// disks' Clock), and with it the decoded wasm module, so records that
	// held one kept every run's host alive until the report (about 10 MB a
	// run for golang.org/x/time/rate; 20 seeds of its 37 tests were
	// OOM-killed). TestExecRunsReleased checks a record keeps no run's
	// *host.Result, the faults-off baseline re-run's included.
	out []string // the run's output as plain go test -v prints it (guestOut.plain), for the report
	// rawOut is the same output as written, for the go test -json print
	// (execPlan.json). Its lines sit behind a func, so fmt prints an
	// address and not the marker bytes (TestGuestOutNoMarkerBytes).
	rawOut guestOut
	// view is the "mangosim view <trace>" command for Trace, built beside
	// Replay from the same path; "" when Replay is. Not in report.json.
	view string
	// crash is the crash helper's power loss in this run as its trace line
	// says it ("power loss after disk op 17 of 212", crashNote), for the
	// terminal's seed line and the summary's "+ crash helper"; "" when the
	// run injected no crash-point. Not in report.json: the crash-point is in
	// FaultKinds and faults.json.
	crash string
	// unreached is what a MANGOSIM_PLAN run never reached of its plan: each
	// crash-point event of the plan that the run injected no crash-point at
	// (unreachedPoints), "plan event 1 (crash-point at disk op 17)" each, for
	// the summary's warning line (printUnreached); nil = none (no plan replay,
	// every crash-point reached, or no crash scope opened). Not in
	// report.json.
	unreached []string
	// pendWait is the run's pending clock wait at its end (host
	// Result.MaxPendWait, or StoppedError.MaxPendWait when the host stopped
	// the run): the largest remaining virtual wait of a poll_oneoff clock
	// subscription. It is one of the spin-stall hint's two stall evidences:
	// a wait still pending at the bound is one the frozen clock never
	// reached. It reads 0 for a stall whose guest runtime never entered
	// poll_oneoff (a runnable goroutine keeps the scheduler from idling into
	// it), which monoReads covers. Not in report.json.
	pendWait time.Duration
	// monoReads is the run's largest streak of monotonic clock reads
	// without one real block (host Result.MaxMonoReads, or
	// StoppedError.MaxMonoReads when the host stopped the run; host
	// node.monoReads). It is the spin-stall hint's second stall evidence: the
	// runtime's scheduling-latency tracking reads the monotonic clock on
	// every 8th goroutine switch out of _Grunning (gTrackingPeriod), so
	// spinStallReads such reads are goroutines that stayed runnable, whether
	// or not a timer is pending, and whether or not a clock subscription is
	// pending at the end. A single-goroutine loop of file writes, logging or
	// time.Now calls does not grow it (an allocation loop's GC workers can);
	// a long run of goroutine handoffs does, which is why the streak-only
	// hint also says to raise MANGOSIM_TIMEOUT.
	// Not in report.json.
	monoReads int64
	// capMonoReads is the run-ending incarnation's fresh monotonic-clock-read
	// count at the moment the guest memory cap refused it a grow (host
	// Result.CapMonoReads, or StoppedError.CapMonoReads when the host stopped
	// the run; host node.capMonoReads): the clock-read evidence when Go's
	// runtime parks in poll_oneoff after the refusal and resets monoReads
	// before it throws out of memory. Only reads after the last successful
	// grow that was not inside a clock-read run count, so a finite clock-read loop that
	// ended before the allocation work that reached the cap is no evidence,
	// and a child process's streak is never the run-ending node's. 0 = no
	// fresh reads at a cap refusal that ended the run. Not in report.json.
	capMonoReads int64
	// listMono is the listing run's peak monotonic-clock-read streak (host
	// Result.PeakMonoReads): the reads init and TestMain made before any test,
	// which the test run starts from. The peak, not the end-of-run streak, so
	// a TestMain teardown block after m.Run does not erase the setup reads a
	// test run stopped inside m.Run still carries (review pr77-gemini-r3
	// claim 2). It is subtracted from monoReads and capMonoReads so package
	// setup does not read as the test's own spin. 0 with MANGOSIM_WHOLE (no
	// listing run). Not in report.json.
	listMono int64
	// verdict is scanVerdict's verdict over the run's own output ("PASS",
	// "FAIL" or "SKIP"; "" = none, and for a run the host stopped, whose
	// output never reaches classify): a run that reached one already has its
	// own ending, so the spin-stall hint never fires on it. Not in
	// report.json.
	verdict string
	// failedEarly is scanVerdict's failed-early flag over the run's own
	// output: the test logged a failure before its end, so the spin-stall
	// hint never fires on it. false for a run the host stopped. Not in
	// report.json.
	failedEarly bool
	// faultCls and faultReason are the faulted run's own class and reason
	// before attribute overwrote them with the faults-off baseline's verdict
	// (exec_faults.go): the spin-stall hint reads them, because the
	// baseline's ending says nothing about how the faulted run itself ended.
	// "" when no baseline re-ran. Not in report.json.
	faultCls, faultReason string
	// virtBase is the virtual clock the run's test started from: the
	// listing run's exit clock (listVirt), which is the virtual time init
	// and TestMain consumed before the test. The spin-stall hint measures a
	// run's virtual position from it, so TestMain setup does not read as the
	// test's own progress. -1 = the run has no baseline (MANGOSIM_WHOLE, no
	// listing run): the hint then uses the pending wait alone. Not in
	// report.json.
	virtBase int64
	// stopVirt is the virtual clock at a stop the host made (StoppedError
	// VirtNow); 0 for a run that exited by itself, whose clock is VirtualNS.
	// It varies with the host's speed for a guest that mixes computing with
	// waiting, so it gates the hint and is never printed. Not in
	// report.json.
	stopVirt int64
	// pairsWant are the pairs the run declared (coverage.Wants), as
	// "<operation>@<activity>", sorted; nil when it declared none. Not in
	// report.json: rollTest folds them into the test's pairs and
	// pairs_missing, and the summary's declared count reads them.
	pairsWant []string
}

type execTest struct {
	Name    string       `json:"name"`                    // display name of the test ("(whole binary)" for the whole-binary run)
	Rollup  string       `json:"rollup"`                  // the test's verdict over its seeds (rollup): stable-pass, flaky, ...
	Reason  string       `json:"reason,omitempty"`        // why that verdict; "" for a stable pass
	Tag     string       `json:"tag,omitempty"`           // set only on a fault-fail roll-up; then tagFaultSurfaced only if every failing seed is a surfaced fault-fail
	Failing []uint64     `json:"failing_seeds,omitempty"` // the seeds of its fail and fault-fail records, in seed order
	Replay  string       `json:"replay,omitempty"`        // a failing seed's replay command, else the first seed's that has one; "" when none
	Seeds   []execRecord `json:"seeds"`                   // one record per (test, seed), in seed order
	// Emulated is the fixed tables any of the seeds' guests read: the union
	// of the seeds' emulated, sorted, each once. nil = none.
	Emulated []string `json:"emulated,omitempty"`
	// Pairs are the pairs any seed reached: the union of the seeds' pairs,
	// sorted, each once. nil = none.
	Pairs []string `json:"pairs,omitempty"`
	// PairsMissing are the pairs some seed declared (coverage.Wants) that no
	// seed reached: declared in any seed, seen in none. Sorted, each once.
	// nil = none missing.
	PairsMissing []string `json:"pairs_missing,omitempty"`
	// SetupNote is the one crashtest.Setup line the test earned (setupNote),
	// printed after the result rows and written to report.md; "" = none. It
	// changes no verdict, class or exit code.
	SetupNote string `json:"setup_note,omitempty"`
	// Native is the ready-to-paste native go test command of the stable-fail
	// test (nativeCommand): a cd into the package directory and a
	// -count=300 -run of the test, with the reader's own GOFLAGS kept when
	// mangosim env recorded any. "" = no line: not a stable-fail of a plain
	// run (nativeEligible), the whole-binary row, or no package directory is
	// known. It changes no class, roll-up, exit code or trace.
	Native string `json:"native,omitempty"`
	// NativeFailed is how many of the native runs failed (MANGOSIM_NATIVE;
	// nativeRuns); 0 = none failed or no run was made. Feeds the printed
	// line, report.md and report.json alone.
	NativeFailed int `json:"native_failed,omitempty"`
	// NativeRuns is how many of the native runs finished (MANGOSIM_NATIVE);
	// 0 = none finished or none was made.
	NativeRuns int `json:"native_runs,omitempty"`
	// NativeNote is what else the native run has to say: nativeStoppedNote
	// when the wall limit stopped it with runs left, or a "not run: ..."
	// reason (a native build failure, no go tool, a limit spent before it);
	// "" = the N runs were made and finished.
	NativeNote string `json:"native_note,omitempty"`
	// pairsWant are the pairs any seed declared, the union, sorted, each
	// once; nil = none. Not in report.json: the summary line reads them for
	// its "m of k declared".
	pairsWant []string
	// View is the "mangosim view <trace>" command for Replay's trace, taken
	// from the same record that gave Replay; "" when Replay is. It is not
	// in report.json: that schema does not change.
	View string `json:"-"`
	// knobs are the tunable values of the same record that gave Replay, for
	// the summary's knobs line (printExecSummary). Not in report.json: the
	// per-seed records carry them (execRecord.Knobs).
	knobs map[string]int
}

type execReport struct {
	Package     string `json:"package"`      // import path of the package under test
	Dir         string `json:"dir"`          // the package's directory on the host
	GuestSHA256 string `json:"guest_sha256"` // sha256 of the test binary; names its copy in the report dir
	MountSHA256 string `json:"mount_sha256"` // sha256 of the disk snapshot the guest ran on (snapshotDir)
	// GuestDir is where the guest sees the package directory when that is
	// not Dir (a -trimpath binary), else "".
	GuestDir    string `json:"guest_dir,omitempty"`
	ZoneinfoSHA string `json:"zoneinfo_sha256,omitempty"` // sha256 of the zoneinfo file copied into the snapshot; "" when none
	zoneSrc     string // the zoneinfo database's absolute path on the host (execZoneinfo); "" when none
	pkgRel      string // Package's directory relative to the module root, "." for the root
	zoneGuest   string // the zoneinfo database's path the guest sees; "" when none
	// mountScope is what the mount covered: execMountModule when the whole
	// module root was mounted (the trace header's mount key, "module"),
	// execMountPackage for the package directory alone (no mount key, so
	// headers recorded before the module mount replay as before). Not in
	// report.json: the header key is its record.
	mountScope  execMountScope
	Host        string `json:"host"`                  // host version the run ran on: the process's one evaluation of host.HostVersion (execPrepare), which every trace header's host is too
	Seeds       string `json:"seeds"`                 // the seed range as "lo:hi"
	Faults      string `json:"faults"`                // the faults label (faultsLabel): "none", a profile, or a profile plus its plan
	Timeout     string `json:"timeout"`               // the wall-clock limit per run, MANGOSIM_TIMEOUT
	Unsupported string `json:"unsupported,omitempty"` // why no test ran (packageUnsupported); "" when tests ran
	Net         string `json:"net"`                   // "simnet": the guest's stock net TCP goes through the host (built with the stdoverlay net set); else "in-guest fake, no faults"
	// StdSets names the stdlib overlay sets the test binary was built with
	// (from its imports; "none" for the stock library), and Hint says what
	// to do when a failure looks like a missing one (os/exec without the
	// exec set).
	StdSets string `json:"std_sets"`
	// Sched is the goroutine order of the test binary: "random" when it was
	// built with the sched set (host.SchedMode), "none" for Go's FIFO order.
	Sched string `json:"sched"`
	// Compat is the module compat overlay the test binary was built with,
	// from its own build info (execCompat): the patched modules'
	// path@version, comma-separated, "none", or "unknown" (no readable build
	// info, or a vendor tree's). CompatStale is set when the shell's mangosim
	// env built it and was evaluated before an edit of its base modfile or
	// .sum.
	Compat      string     `json:"compat"`
	CompatStale bool       `json:"compat_stale,omitempty"` // shell env older than its go.mod/.sum; false = fresh or unchecked
	Hint        string     `json:"hint,omitempty"`         // one-line hint for a known failure cause (missing exec set, cert notBefore past the simulated clock, runnable goroutines stalling virtual time, or go-sqlite3 built without file locking); "" otherwise
	Counts      [][2]any   `json:"counts"`                 // per roll-up class, how many tests, sorted by class
	Tests       []execTest `json:"tests"`                  // one entry per test, in test order
	Exit        int        `json:"exit"`                   // the package's exit code (execExit)
	// MainOverlay is the compat overlay the shell's mangosim env applied to
	// the module under test, when the binary's main module is that module
	// (execCompat: the env's source.json, as -overlay leaves nothing in the
	// build info). nil = none, or unknown (no mangosim env of ours).
	MainOverlay *execMainOverlay `json:"main_overlay,omitempty"`
}

// execMainOverlay is the compat overlay applied to the module under test, as
// the report records it (a compat.MainOverlay without its pins).
type execMainOverlay struct {
	Path    string   `json:"path"`    // module path of the module under test; "" = none
	Matched string   `json:"matched"` // version of the compat entry that matched, "any" for an any-version entry; "" = none
	Files   []string `json:"files"`   // "<action> <path>" per file built differently (add, replace, retag), slash paths relative to the module root, sorted by action then path; nil = none
}

// execCmd is mangosim exec at the process edge (main's commands table): the
// command line that reached it is the one the supervisor re-invokes as the
// worker (execEdge).
func execCmd(args []string, stdout, stderr io.Writer) int {
	exe, err := os.Executable()
	if err != nil {
		exe = "" // no path to re-invoke: newExecSup refuses, every run is checked
	}
	return execMainEdge(&execEdge{exe: exe, argv: os.Args, environ: os.Environ, stdin: os.Stdin}, args, os.Getenv, stdout, stderr)
}

// execEdge is what the process edge knows and the logic does not read from
// os (R8): the command line that reached mangosim exec and the environment a
// worker re-invoked from it inherits. A nil edge, or one whose argv does not
// end with exec's args, runs checked in one process (no worker).
type execEdge struct {
	exe     string          // os.Executable: the file the worker runs; "" = no worker. Never argv[0], a bare name when go test -exec found mangosim on PATH
	argv    []string        // os.Args: the worker's command line is argv, with args as its suffix
	environ func() []string // os.Environ: the worker's environment, MANGOSIM_EXEC_WORKER added
	stdin   io.Reader       // os.Stdin: inherited by the worker, as its stdout and stderr are
}

// execMainEdge is mangosim exec (R18): execPrepare parses and plans, runTests
// runs every (test, seed), report rolls up, prints and writes the report. The
// process is one of three: a worker (MANGOSIM_EXEC_WORKER is set: the
// supervisor started it, and its runs are unchecked under its records); a
// supervisor (execSuper decides: Linux, a command line to re-invoke, the
// watchdog off and MANGOSIM_TIMEOUT_PREEMPT unset), which runs the package in
// a worker and either passes the worker's exit through or runs it again
// itself, checked; or checked from the start, as before the worker existed.
func execMainEdge(e *execEdge, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	if len(args) > 0 && (args[0] == "-h" || args[0] == "-help" || args[0] == "--help") {
		fmt.Fprint(stdout, execHelp())
		return 0
	}
	keep, err := keepFromEnv(getenv)
	if err == nil {
		err = keep.Check()
	}
	if err != nil {
		fmt.Fprintf(stderr, "mangosim exec: %v\n", err)
		return 2
	}
	if tr := getenv("MANGOSIM_REPLAY"); tr != "" {
		// No rebuild: this is a go test run replaying a trace of its own
		// binary, which go test built and the trace's out directory holds.
		rc, _ := replayFileRelax(tr, "", "", "", false, false, keep, stdout, stderr, false)
		return rc
	}
	if keep != nil {
		fmt.Fprintf(stderr, "mangosim exec: %v\n", errNoKeepEnv)
		return 2
	}
	if len(args) == 0 {
		fmt.Fprint(stderr, execHelp())
		return 2
	}
	if pipe := getenv(execWorkerEnv); pipe != "" {
		return execWorkerMain(e, pipe, args, getenv, stdout, stderr)
	}
	checked := func() int {
		// The ignored-setting warning (warnIgnoredEnv) leads this process's
		// stderr: it is about the environment alone, and it must stand ahead
		// of every run output, a refusal included.
		warnIgnoredEnv(e, stderr)
		rc, err := execSteps(nil, args, getenv, stdout, stderr)
		if err != nil {
			fmt.Fprintf(stderr, "mangosim exec: %v\n", err)
			return 2
		}
		return rc
	}
	if sup := newExecSup(e, args, getenv, stdout, stderr); sup != nil {
		return sup.run(checked)
	}
	return checked()
}

// execWorkerMain is the worker's process (execWorkerPipe): it opens the
// control pipe the supervisor named, before anything else so that a variable
// set by hand ends here (exit 2) and no run is made, then runs the steps with
// every run unchecked under a record (execPlan.sup). warnIgnoredEnv prints
// the worker's own ignored-setting warning: the worker is one mangosim exec
// process, so its lines stand ahead of its runs like the checked process's
// do. On the supervisor's fallback the package then runs twice, and the
// warning says itself twice, as every prepare warning on that path does.
func execWorkerMain(e *execEdge, pipe string, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	w, err := dialExecWorker(pipe, execWorkerDialWait, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "mangosim exec: %v\n", err)
		return 2
	}
	warnIgnoredEnv(e, stderr)
	rc, err := execSteps(w, args, getenv, stdout, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "mangosim exec: %v\n", err)
		return 2
	}
	return rc
}

// execWasmCopyName is the file name mangosim exec gives its copy of the test
// binary in the out dir: test-<the first 12 hex of guest_sha256>.wasm. The
// writer (execSteps) and a replay's candidate table (execWasmCandidates) take
// it from here, so the copy is still found beside a trace after the out dir
// moves (TestReplayMovedOutDir).
func execWasmCopyName(guestSHA256 string) string {
	return "test-" + short12(guestSHA256) + ".wasm"
}

// execSteps runs the steps of execMainEdge after the help and replay forms; an
// error is a runner error (exit 2). w is the worker's control pipe when this
// process is one: the plan holds it (execPlan.sup), and only then are its
// runs unchecked; nil on the checked path, in a supervisor and in a process
// that embeds the runner. The process's Compiler comes from
// MANGOSIM_CACHE (compilerForEnv, the sim.Run rule), and the guest's first
// compile is made before the first run of either path (execFirstCompile).
// compilerForEnv's warning is held (heldWarn) through execPrepare, which
// drops it on a refused test binary (heldWarn.refuse), so that one prints
// its refusal alone (TestExecRefusesNonWasm); on every other exit of
// execPrepare, error or not, heldWarn.flush prints it first.
func execSteps(w *execWorkerPipe, args []string, getenv func(string) string, stdout, stderr io.Writer) (int, error) {
	held := &heldWarn{w: stderr}
	comp, err := compilerForEnv(getenv, &held.buf)
	if err != nil {
		return 0, err
	}
	x, err := execPrepare(args, getenv, held, comp)
	held.flush()
	if err != nil {
		return 0, err
	}
	x.sup = w // the one place a plan becomes unchecked: with the worker's pipe, and nowhere else
	if x.list != "" {
		if err := x.firstCompile(stderr); err != nil {
			return 0, err
		}
		return x.userList(stdout)
	}
	// Every refusal is above (R22): only a run that goes ahead writes the
	// report directory and the test binary copy. The report directory (under the
	// module's mangosim-out/exec by default) gets a .gitignore when it has none,
	// so git status leaves the run alone.
	if err := os.MkdirAll(x.o.out, 0o755); err != nil {
		return 0, err
	}
	if err := gitignore.Write(x.o.out); err != nil {
		return 0, err
	}
	x.wasmCopy = filepath.Join(x.o.out, execWasmCopyName(x.rep.GuestSHA256))
	if err := writeWasmCopy(x.wasmCopy, x.wasm); err != nil {
		return 0, err
	}
	if why := packageUnsupported(x.wasm); why != "" {
		return x.unsupported(why, stdout)
	}
	if err := x.firstCompile(stderr); err != nil {
		return 0, err
	}
	tests, err := x.listTests(stderr)
	if err != nil {
		return 0, err
	}
	// The module has loaded: compiled (firstCompile), and in the per-test
	// mode run once to list its tests. Only now is "the same results,
	// several times slower" true of what is left, so the not-fast warning
	// (planGuest) is said here and nowhere earlier: a file with the wasm
	// magic that is no test binary compiles or not, and fails before this
	// point with its own error alone (TestExecNotFastSaidOnceLoaded).
	if x.notFast != "" {
		fmt.Fprintf(stderr, execNotFastWarning, x.notFast)
	}
	recs, err := x.runTests(tests)
	if err != nil {
		return 0, err
	}
	return x.report(tests, recs, stdout)
}

// execPlan is one mangosim exec run, planned: its options, the test binary,
// the guest's disk and environment, and the report it fills.
type execPlan struct {
	o        *execOpts       // the options (MANGOSIM_*), o.out resolved by execOutDir
	wasm     []byte          // the test binary
	mod      *host.Module    // wasm loaded once (host.Load): its sum for the report, and what every run and the first compile take; never hashed again
	name     string          // its path as given (args[0])
	trimmed  bool            // built with -trimpath (wasmTrimpath)
	guestDir string          // the package directory as the guest sees it
	zoneinfo string          // the time zone database's host path, "" if none
	env      []string        // the guest's environment
	comp     *host.Compiler  // the Compiler of every run and of the first compile (compilerForEnv: MANGOSIM_CACHE; never nil, execHostConfig refuses nil)
	fast     bool            // comp.CanFast(wasm)
	notFast  string          // why the binary cannot take the fast path (Compiler.FastErr, planGuest); "" when fast. execSteps says it (execNotFastWarning) once the module has loaded
	marks    errMarks        // guestErrMarks(wasm): its testing marks a t.Error line with ^O under -test.v=test2json; false = the plain rule (any test log line before the memory cap is a fail)
	imp      map[string]bool // the binary's import names (fastImportNames)
	argv0    string          // the guest's argv[0] (execSelf)
	files    []host.File     // the disk: the package snapshot, plus the binary for os/exec
	base     []string        // the test flags every run gets (execArgs)
	userRun  string          // -test.run, "" if none
	verbose  bool            // -test.v: print the output of passing tests too
	json     bool            // go test -json asked for -test.v=test2json: print the guest's framed lines as written, which its test2json reads; false = print them plain
	list     string          // -test.list, "" if none
	listVirt int64           // the listing run's exit clock, ns (host.Result.VirtEnd): the virtual time init and TestMain consumed before any test; 0 with MANGOSIM_WHOLE (no listing run)
	listMono int64           // the listing run's end-of-run clock-read streak (host.Result.MaxMonoReads): the reads init and TestMain made before any test with no block after them (execRecord.listMono); 0 with MANGOSIM_WHOLE (no listing run)
	rep      *execReport     // the report, filled as the run goes
	wasmCopy string          // the copy of the binary in o.out that replays run; set before any test runs
	sup      *execWorkerPipe // the supervisor's control pipe when this process is a worker: its runs are unchecked, bounded by the wall limit at host calls and reported to the supervisor; nil = every run is checked (bounded by its Ctx)
	// sqliteLockless is guestSQLiteLockless(wasm): the binary's go-sqlite3 was
	// built without file locking, so its file databases fail with the disk I/O
	// error (sqliteLockHint). false for a dotlk build, no driver, or no
	// readable function table.
	sqliteLockless bool
	// userGOFLAGS is the GOFLAGS the reader's shell had before mangosim env,
	// as mangosim env recorded it (MANGOSIM_ENV_USER_GOFLAGS); "" = none was
	// recorded. The native command keeps it (a -tags survives), and the
	// native build builds with it.
	userGOFLAGS string
	// nativeUndo is what a native build in this shell must undo of the
	// shell's mangosim env (nativeUndoEnv): the shadow GOROOT's and
	// GOWORK=off's KEY=VALUE pairs while an earlier eval still has them in
	// force, nil when the shell's env builds natively as it stands. The
	// native build env appends it and the printed command spells it.
	nativeUndo []string
}

// heldWarn is the stderr of execPrepare (execSteps): it writes to w, but
// first prints what buf holds, a warning (compilerForEnv's) that must not
// reach stderr on its own.
type heldWarn struct {
	w   io.Writer    // the process's stderr
	buf bytes.Buffer // the held warning, empty once flushed or dropped
}

// flush prints the held warning. It is the one place a held warning reaches
// stderr, and it holds the rule of every exit of execPrepare: the warnings
// earned so far print in the order they were earned, the held one first, and
// then the error, if any (execMain prints it). The one exception is a
// refusal of the binary itself (refuse), which drops the held warning so the
// refusal prints alone (TestExecWarnOrder, TestExecRefusesNonWasm).
func (h *heldWarn) flush() {
	if h.buf.Len() > 0 {
		_, _ = h.w.Write(h.buf.Bytes())
		h.buf.Reset()
	}
}

// refuse is err, with the held warning dropped: execPrepare's refusals of the
// test binary (readWasm, execEnvModule) return through it, so a binary that
// cannot run prints its refusal alone and no warning of the run it never was.
func (h *heldWarn) refuse(err error) error {
	h.buf.Reset()
	return err
}

// Write prints the held warning, then p: the first warning printed after the
// binary is accepted brings the held one out ahead of it.
func (h *heldWarn) Write(p []byte) (int, error) {
	h.flush()
	return h.w.Write(p)
}
