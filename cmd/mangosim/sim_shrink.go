package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"go.escoza.com/mangosim/checker"
	"go.escoza.com/mangosim/host"
)

// shrinkSimUsage is the `mangosim shrink -sim` usage line without its
// "usage: " prefix.
const shrinkSimUsage = "mangosim shrink -sim <trace.txt> [-class C] [-budget N] [-o shrunk.json] [-q] [-merge]"

// simShrinkJob is one `mangosim shrink -sim`: the trace, the go test command
// its header names, and the flags. Every path is absolute: the go test child
// runs in the module's directory.
type simShrinkJob struct {
	trace  string // absolute path of the trace.txt to shrink
	out    string // absolute path of the shrunk plan to write (default shrunk.json beside the trace)
	class  string // -class: the violation class to keep; "" = the first class of the seed's run
	budget int    // -budget: the cap on runs; 0 = the sim package's default
	quiet  bool   // -q: do not log every run
	merge  bool   // -merge: try merging same-kind faults once no single fault can go
	target string // the header's Target, "sim:<name>"
	dir    string // the header's replay line: its cd directory; "" = none
	pkg    string // the header's replay line: the go test package
	test   string // the header's replay line: the -run pattern
}

// simShrinkStatus is the outcome file of the go test child (the module's sim
// package writes it, see sim's shrinkStatus); the keys are read strictly, so a
// module whose sim package speaks another form is refused, never half-read.
type simShrinkStatus struct {
	Outcome        string   `json:"outcome"`         // "shrunk" or "refused"
	Error          string   `json:"error"`           // why it was refused; "" when shrunk
	Replay         string   `json:"replay"`          // the replay command of the shrunk plan; "" = none
	Seed           uint64   `json:"seed"`            // the trace's seed
	StartFaults    int      `json:"start_faults"`    // faults in the plan the shrink began with
	KeptFaults     int      `json:"kept_faults"`     // faults the shrunk plan keeps
	ScenarioFaults int      `json:"scenario_faults"` // faults the scenario lists itself (a Tune list), counted as not shrunk
	Runs           int      `json:"runs"`            // scenario runs the shrink used
	Class          string   `json:"class"`           // the violation class the shrunk plan keeps
	Classes        []string `json:"classes"`         // every class the trace's run showed
	TraceSHA256    string   `json:"trace_sha256"`    // the written plan's run's trace hash
	Exhausted      bool     `json:"exhausted"`       // the budget ran out before every step had run
	Derived        []string `json:"derived"`         // the accepted merges and retimes; empty = a subset of the seed's faults
	Plan           string   `json:"plan"`            // absolute path of the plan written
}

// simPlanStatus is the outcome file of a MANGOSIM_PLAN run (sim's planStatus).
type simPlanStatus struct {
	Outcome     string   `json:"outcome"`      // "clean", "violating", "inconclusive" or "refused"
	TraceSHA256 string   `json:"trace_sha256"` // hash of the replayed run's trace
	Classes     []string `json:"classes"`      // the violation classes the run showed
	Error       string   `json:"error"`        // why it was refused; "" otherwise
}

// shrinkSimCmd is `mangosim shrink -sim <trace.txt> [-class C] [-budget N]
// [-o shrunk.json] [-q] [-merge]`: it shrinks a failing sim.Run seed to a
// minimal fault plan that still shows the same violation class, by running
// the scenario's own go test with MANGOSIM_SHRINK, then runs the written plan
// once more in a new process (MANGOSIM_PLAN) and prints it with its replay
// line. Exit 0 with a plan that reproduces, 1 if the shrunk plan does not
// replay as a violation, 2 on a refusal or an error, 3 if it violates
// differently from the shrink's last run (the run is not deterministic).
func shrinkSimCmd(args []string, stdout, stderr io.Writer) int {
	j, rc := parseSimShrink(args, stderr)
	if j == nil {
		return rc
	}
	st, rc := runSimShrink(j, stderr)
	if st == nil {
		return rc
	}
	reportSimShrink(j, st, stdout, stderr)
	return checkSimShrink(j, st, stdout)
}

// parseSimShrink reads the flags and the trace's header; a nil job comes with
// the exit code (2) and the message already printed.
func parseSimShrink(args []string, stderr io.Writer) (*simShrinkJob, int) {
	fs := flag.NewFlagSet("shrink -sim", flag.ContinueOnError)
	fs.SetOutput(stderr)
	class := fs.String("class", "", `violation class to keep, e.g. "log matching" (default: the first class of the seed's run)`)
	budget := fs.Int("budget", 0, "max runs, the original and the final replay check included (0 = 50)")
	outPath := fs.String("o", "", "write the minimal plan here (default shrunk.json next to the trace)")
	quiet := fs.Bool("q", false, "do not log every run")
	merge := fs.Bool("merge", true, "when no single fault can go, try merging two same-kind faults and retiming the others (the result is then marked derived: not a subset of the seed's)")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: "+shrinkSimUsage)
		fs.PrintDefaults()
	}
	fail := func(f string, a ...any) (*simShrinkJob, int) {
		fmt.Fprintf(stderr, "mangosim shrink: "+f+"\n", a...)
		return nil, 2
	}
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: "+shrinkSimUsage)
		return nil, 2
	}
	trace := args[0]
	if err := fs.Parse(args[1:]); err != nil {
		return nil, 2
	}
	if fs.NArg() > 0 {
		return fail("unexpected argument %q after the trace", fs.Arg(0))
	}
	if *budget < 0 {
		return fail("-budget %d is negative", *budget)
	}
	raw, err := os.ReadFile(trace)
	if err != nil {
		return fail("%v", err)
	}
	h, _, err := parseTraceChecked(raw, host.TraceForRerun) // a shrink runs the seed: a trace of another stream layout is refused
	if err != nil {
		return fail("%s: %v", trace, err)
	}
	switch {
	case strings.HasPrefix(h.Target, "exec:"):
		return fail("%s is a mangosim exec trace (target %q); shrink it with mangosim shrink -exec %s", trace, h.Target, shellQuote(trace))
	case !strings.HasPrefix(h.Target, "sim:"):
		return fail("%s is not a sim.Run trace (target %q); mangosim shrink -sim shrinks the traces of sim.Run scenarios, and mangosim shrink without -sim shrinks raft runs", trace, h.Target)
	case h.Replay == "":
		return fail("%s has no replay command (it is a trace of a sim.Sweep, which is not run by a go test), so there is no test to shrink it in", trace)
	}
	dir, pkg, test, err := parseSimReplay(h.Replay)
	if err != nil {
		return fail("%s: the replay line is not a go test command mangosim can run (%v):\n  %s", trace, err, h.Replay)
	}
	absTrace, err := filepath.Abs(trace)
	if err != nil {
		return fail("%v", err)
	}
	out := *outPath
	if out == "" {
		out = filepath.Join(filepath.Dir(absTrace), "shrunk.json")
	}
	if out, err = filepath.Abs(out); err != nil {
		return fail("%v", err)
	}
	return &simShrinkJob{trace: absTrace, out: out, class: *class, budget: *budget, quiet: *quiet, merge: *merge, target: h.Target, dir: dir, pkg: pkg, test: test}, 0
}

// runSimShrink writes the request, runs the shrink in the scenario's go test
// and reads its status. A nil status comes with the exit code (2) and the
// reason printed; a refusal of the sim side is printed as it wrote it.
func runSimShrink(j *simShrinkJob, stderr io.Writer) (*simShrinkStatus, int) {
	tmp, err := os.MkdirTemp("", "mangosim-shrink-")
	if err != nil {
		fmt.Fprintln(stderr, "mangosim shrink:", err)
		return nil, 2
	}
	defer os.RemoveAll(tmp)
	statusFile := filepath.Join(tmp, "status.json")
	req := filepath.Join(tmp, "request.json")
	// The request's keys are sim's shrinkRequest; budget 0 is its default.
	b, _ := json.Marshal(map[string]any{"trace": j.trace, "class": j.class, "budget": j.budget, "merge": j.merge, "out": j.out, "status": statusFile})
	if err := os.WriteFile(req, b, 0o644); err != nil {
		fmt.Fprintln(stderr, "mangosim shrink:", err)
		return nil, 2
	}
	extra := []string{"-timeout", "0"} // a shrink runs the scenario up to -budget times: no go test deadline
	if !j.quiet {
		extra = append(extra, "-v") // the shrinker's log lines are t.Logf lines
	}
	cmd := simTestCmd(j.dir, j.pkg, j.test, extra, []string{"MANGOSIM_SHRINK=" + req})
	var out bytes.Buffer
	if j.quiet {
		cmd.Stdout, cmd.Stderr = &out, &out
	} else {
		cmd.Stdout, cmd.Stderr = stderr, stderr
	}
	runErr := cmd.Run()
	st, err := readSimStatus[simShrinkStatus](statusFile)
	switch {
	case err != nil && j.quiet:
		stderr.Write(out.Bytes())
		fallthrough
	case err != nil:
		fmt.Fprintf(stderr, "mangosim shrink: the go test run reported no shrink outcome (%v; %v): no test of scenario %q ran, it did not build, or the module's mangosim sim package predates mangosim shrink -sim\n", runErr, err, strings.TrimPrefix(j.target, "sim:"))
		return nil, 2
	case st.Outcome != "shrunk":
		if j.quiet {
			stderr.Write(out.Bytes())
		}
		fmt.Fprintf(stderr, "mangosim shrink: %s\n", strings.TrimPrefix(strings.TrimSpace(st.Error), "mangosim: shrink REFUSED: "))
		return nil, 2
	}
	return &st, 0
}

// readSimStatus reads a status file the go test child wrote: strict JSON, a
// non-empty outcome, and a non-empty trace_sha256 for "shrunk" and "violating"
// outcomes. A file it did not write is an error (os.ErrNotExist).
func readSimStatus[T simShrinkStatus | simPlanStatus](file string) (T, error) {
	var st T
	b, err := os.ReadFile(file)
	if err != nil {
		return st, err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&st); err != nil {
		return st, fmt.Errorf("status %s: %w", file, err)
	}
	switch s := any(st).(type) {
	case simShrinkStatus:
		if s.Outcome == "" {
			return st, fmt.Errorf("status %s has no outcome", file)
		}
		if s.Outcome == "shrunk" && s.TraceSHA256 == "" {
			return st, fmt.Errorf("status %s has outcome %q with no trace_sha256", file, s.Outcome)
		}
	case simPlanStatus:
		if s.Outcome == "" {
			return st, fmt.Errorf("status %s has no outcome", file)
		}
		if s.Outcome == "violating" && s.TraceSHA256 == "" {
			return st, fmt.Errorf("status %s has outcome %q with no trace_sha256", file, s.Outcome)
		}
	}
	return st, nil
}

// simShrinkNotes are the caveats of the shrink, in the words of sim's own
// summary: faults the scenario sets that the plan does not hold, a result with
// no planned fault, a budget that ran out, a derived plan.
func simShrinkNotes(st *simShrinkStatus) string {
	var n []string
	if st.ScenarioFaults > 0 {
		n = append(n, fmt.Sprintf("%d faults set by the scenario are not shrunk", st.ScenarioFaults))
	}
	if st.KeptFaults == 0 {
		n = append(n, "the failure needs no planned fault, only the seed's schedule and its per-message faults")
	}
	if st.Exhausted {
		n = append(n, "the budget ran out, so the plan may not be minimal (raise -budget)")
	}
	if len(st.Derived) > 0 {
		n = append(n, "the plan is derived (merged or retimed faults), not a subset of the seed's")
	}
	if len(n) == 0 {
		return ""
	}
	return "; " + strings.Join(n, "; ")
}

// simPlanReplayLine is the line that runs the plan at plan under the
// scenario's go test, in the form of sim's own replay line.
func simPlanReplayLine(j *simShrinkJob, plan string) string {
	line := "MANGOSIM_PLAN=" + shellQuote(plan) + " go test " + shellQuote(j.pkg) + " -run " + shellQuote(j.test) + " -count=1"
	if j.dir != "" {
		line = "cd " + shellQuote(j.dir) + " && " + line
	}
	return line
}

// reportSimShrink prints the summary and the replay line, in the form of the
// exec shrink's report.
func reportSimShrink(j *simShrinkJob, st *simShrinkStatus, stdout, stderr io.Writer) {
	fmt.Fprintf(stdout, "mangosim shrink: %s: %d -> %d faults in %d runs, keeps %q (trace %s)%s\n", j.target, st.StartFaults, st.KeptFaults, st.Runs, st.Class, st.TraceSHA256[:min(12, len(st.TraceSHA256))], simShrinkNotes(st))
	fmt.Fprintf(stdout, "mangosim shrink: replay: %s\n", simPlanReplayLine(j, j.out))
}

// checkSimShrink runs the written plan in a new process, as the replay line
// does, and compares its status with the shrink's: the same trace hash, and
// the class kept among its classes. Exit 0 if it does, 1 if the plan does
// not violate or the run gave no outcome, 3 if it violates differently.
func checkSimShrink(j *simShrinkJob, st *simShrinkStatus, stdout io.Writer) int {
	tmp, err := os.MkdirTemp("", "mangosim-shrink-check-")
	if err != nil {
		fmt.Fprintln(stdout, "mangosim shrink:", err)
		return 2
	}
	defer os.RemoveAll(tmp)
	statusFile := filepath.Join(tmp, "status.json")
	cmd := simTestCmd(j.dir, j.pkg, j.test, nil, []string{"MANGOSIM_PLAN=" + j.out, "MANGOSIM_PLAN_STATUS=" + statusFile})
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	runErr := cmd.Run()
	ps, err := readSimStatus[simPlanStatus](statusFile)
	bad := func(f string, a ...any) int {
		fmt.Fprintf(stdout, "mangosim shrink: the shrunk plan %s %s\n", j.out, fmt.Sprintf(f, a...))
		return 1
	}
	switch {
	case err != nil:
		return bad("was run again by go test and it reported no outcome (%v; %v)", runErr, err)
	case ps.Outcome != "violating":
		detail := ""
		if ps.Error != "" {
			detail = "; " + ps.Error
		}
		return bad("does not replay: its run is %s%s (the shrink's last run violated)", ps.Outcome, detail)
	}
	// Both hashes are non-empty: readSimStatus refuses shrunk/violating without trace_sha256.
	if ps.TraceSHA256 != st.TraceSHA256 || !slices.ContainsFunc(ps.Classes, func(c string) bool { return checker.ClassIs(c, st.Class) }) {
		fmt.Fprintf(stdout, "mangosim shrink: the shrunk plan %s replays differently from the shrink's last run (trace sha256 %s, classes %q; the shrink had %s, %q): the run is not deterministic\n", j.out, ps.TraceSHA256, ps.Classes, st.TraceSHA256, st.Class)
		return 3
	}
	return 0
}
