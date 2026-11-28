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
	// out is the run's output, kept for the report. A record holds nothing
	// else of its run: a *host.Result's Disks reach the run's Sim (the
	// disks' Clock), and with it the decoded wasm module, so records that
	// held one kept every run's host alive until the report (about 10 MB a
	// run for golang.org/x/time/rate; 20 seeds of its 37 tests were
	// OOM-killed). TestExecRunsReleased checks a record keeps no run's
	// *host.Result, the faults-off baseline re-run's included.
	out []string
}

type execTest struct {
	Name    string       `json:"name"`                    // display name of the test ("(whole binary)" for the whole-binary run)
	Rollup  string       `json:"rollup"`                  // the test's verdict over its seeds (rollup): stable-pass, flaky, ...
	Reason  string       `json:"reason,omitempty"`        // why that verdict; "" for a stable pass
	Tag     string       `json:"tag,omitempty"`           // set only on a fault-fail roll-up; then tagFaultSurfaced only if every failing seed is a surfaced fault-fail
	Failing []uint64     `json:"failing_seeds,omitempty"` // the seeds of its fail and fault-fail records, in seed order
	Replay  string       `json:"replay,omitempty"`        // a failing seed's replay command, else the first seed's that has one; "" when none
	Seeds   []execRecord `json:"seeds"`                   // one record per (test, seed), in seed order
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
	zoneSrc     string // the zoneinfo database's path on the host; "" when none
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
	Hint        string     `json:"hint,omitempty"`         // noExecHint when a failure looks like a missing exec set; "" otherwise
	Counts      [][2]any   `json:"counts"`                 // per roll-up class, how many tests, sorted by class
	Tests       []execTest `json:"tests"`                  // one entry per test, in test order
	Exit        int        `json:"exit"`                   // the package's exit code (execExit)
}

func execCmd(args []string, stdout, stderr io.Writer) int {
	return execMain(args, os.Getenv, stdout, stderr)
}

// execMain is mangosim exec (R18): execPrepare parses and plans, runTests runs
// every (test, seed), report rolls up, prints and writes the report.
func execMain(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	if len(args) > 0 && (args[0] == "-h" || args[0] == "-help" || args[0] == "--help") {
		fmt.Fprint(stdout, execHelp())
		return 0
	}
	if tr := getenv("MANGOSIM_REPLAY"); tr != "" {
		rc, _ := replayFile(tr, "", "", stdout, stderr)
		return rc
	}
	if len(args) == 0 {
		fmt.Fprint(stderr, execHelp())
		return 2
	}
	rc, err := execSteps(args, getenv, stdout, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "mangosim exec: %v\n", err)
		return 2
	}
	return rc
}

// execSteps runs the steps of execMain after the help and replay forms; an
// error is a runner error (exit 2).
func execSteps(args []string, getenv func(string) string, stdout, stderr io.Writer) (int, error) {
	x, err := execPrepare(args, getenv, stderr)
	if err != nil {
		return 0, err
	}
	if x.list != "" {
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
	tests, err := x.listTests(stderr)
	if err != nil {
		return 0, err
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
	name     string          // its path as given (args[0])
	trimmed  bool            // built with -trimpath (wasmTrimpath)
	guestDir string          // the package directory as the guest sees it
	zoneinfo string          // the time zone database's host path, "" if none
	env      []string        // the guest's environment
	fast     bool            // host.CanFast(wasm)
	imp      map[string]bool // the binary's import names (fastImportNames)
	argv0    string          // the guest's argv[0] (execSelf)
	files    []host.File     // the disk: the package snapshot, plus the binary for os/exec
	base     []string        // the test flags every run gets (execArgs)
	userRun  string          // -test.run, "" if none
	verbose  bool            // -test.v: print the output of passing tests too
	list     string          // -test.list, "" if none
	rep      *execReport     // the report, filled as the run goes
	wasmCopy string          // the copy of the binary in o.out that replays run; set before any test runs
}
