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
	VirtualNS   int64  `json:"virtual_ns"`             // the run's virtual clock at exit, ns; 0 if the run made no host result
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
	FaultKinds     string `json:"fault_kinds,omitempty"` // the injected faults as "<count> <kind>, ..."; "" with faults off
	Baseline       string `json:"baseline,omitempty"`    // class of the faults-off re-run (attribute); "" when none was made
	Tag            string `json:"tag,omitempty"`         // tagFaultSurfaced when the injected fault surfaced in the guest's output; "" otherwise
	PlanReplay     string `json:"plan_replay,omitempty"` // the shell command that re-runs the seed under MANGOSIM_PLAN; "" when there is no plan
	// Emulated is the fixed tables this run's guest read (host.Result.Emulated):
	// "rlimit" for a getrlimit or setrlimit, "uname" for a uname. nil = none.
	Emulated []string `json:"emulated,omitempty"`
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
	Host        string `json:"host"`                  // host version the run ran on (host.HostVersion)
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
	Hint        string     `json:"hint,omitempty"`         // one-line hint for a known failure cause (missing exec set, or cert notBefore past the simulated clock); "" otherwise
	Counts      [][2]any   `json:"counts"`                 // per roll-up class, how many tests, sorted by class
	Tests       []execTest `json:"tests"`                  // one entry per test, in test order
	Exit        int        `json:"exit"`                   // the package's exit code (execExit)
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
		rc, _ := replayFileRelax(tr, "", "", false, false, keep, stdout, stderr)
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
		return execWorkerMain(pipe, args, getenv, stdout, stderr)
	}
	checked := func() int {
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
// every run unchecked under a record (execPlan.sup).
func execWorkerMain(pipe string, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	w, err := dialExecWorker(pipe, execWorkerDialWait, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "mangosim exec: %v\n", err)
		return 2
	}
	rc, err := execSteps(w, args, getenv, stdout, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "mangosim exec: %v\n", err)
		return 2
	}
	return rc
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
	x.wasmCopy = filepath.Join(x.o.out, "test-"+x.rep.GuestSHA256[:12]+".wasm")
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
	rep      *execReport     // the report, filled as the run goes
	wasmCopy string          // the copy of the binary in o.out that replays run; set before any test runs
	sup      *execWorkerPipe // the supervisor's control pipe when this process is a worker: its runs are unchecked, bounded by the wall limit at host calls and reported to the supervisor; nil = every run is checked (bounded by its Ctx)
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
