package sim

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"go.escoza.com/mangosim/checker"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/shrink"
)

// rerun is one way Run re-runs a recorded run instead of sweeping.
type rerun struct {
	env string                              // the variable that asks for it; its value is the file
	run func(t TB, s Scenario, file string) // the re-run of s with that file

	// kept is the re-run with MANGOSIM_KEEP_DISK applied (the surviving disk
	// files of the re-run go to DIR); nil when the re-run cannot capture, and
	// Run then refuses the setting instead of dropping it.
	kept func(t TB, s Scenario, file string, keep *keepRequest)
}

// reruns is every re-run mode of Run (A3: one table). rerunOf reads it.
var reruns = []rerun{
	{"MANGOSIM_REPLAY", replay, replayKept},
	{"MANGOSIM_PLAN", planRun, nil},
	{"MANGOSIM_SHRINK", shrinkRun, nil},
}

// rerunOf is the re-run getenv asks for and its file: nil when none of the
// variables is set, an error when more than one is (each names another run,
// and none wins silently).
func rerunOf(getenv func(string) string) (*rerun, string, error) {
	var got *rerun
	var file string
	var set []string
	for i := range reruns {
		if f := getenv(reruns[i].env); f != "" {
			set = append(set, reruns[i].env)
			if got == nil {
				got, file = &reruns[i], f
			}
		}
	}
	if len(set) > 1 {
		return nil, "", fmt.Errorf("%s are set together; each names another run, so set one", strings.Join(set, " and "))
	}
	return got, file, nil
}

// planStatus is what a MANGOSIM_PLAN run writes to MANGOSIM_PLAN_STATUS, for
// mangosim shrink -sim's check of the plan it wrote.
type planStatus struct {
	Outcome     string   `json:"outcome"`                // clean, violating, inconclusive or refused
	TraceSHA256 string   `json:"trace_sha256,omitempty"` // the run's trace hash; "" when refused
	Classes     []string `json:"classes,omitempty"`      // the run's violation classes, in first-seen order
	Error       string   `json:"error,omitempty"`        // with refused: why
}

// planRun runs the fault plan in file (MANGOSIM_PLAN) and reports it through
// t; with MANGOSIM_PLAN_STATUS=<path> it also writes the outcome there. A plan
// of another scenario is skipped (no status). Nothing else is written.
func planRun(t TB, s Scenario, file string) {
	t.Helper()
	st, ok := planOutcome(t, s, file)
	if !ok {
		return
	}
	if p := os.Getenv("MANGOSIM_PLAN_STATUS"); p != "" {
		if err := writeJSON(p, st); err != nil {
			t.Errorf("mangosim: MANGOSIM_PLAN_STATUS: %v", err)
		}
	}
}

func planOutcome(t TB, s Scenario, file string) (planStatus, bool) {
	t.Helper()
	file = resolveFile(file)
	refuse := func(err error) (planStatus, bool) {
		t.Errorf("mangosim: plan REFUSED: MANGOSIM_PLAN=%s: %v", file, err)
		return planStatus{Outcome: "refused", Error: err.Error()}, true
	}
	b, err := os.ReadFile(file)
	if err != nil {
		return refuse(err)
	}
	p, note, err := host.ParsePlan(b)
	if err != nil {
		return refuse(err)
	}
	if p.Target != "sim:"+s.name() {
		t.Logf("mangosim: skipping scenario %q: MANGOSIM_PLAN plan is for %q", s.name(), p.Target)
		return planStatus{}, false
	}
	if note != "" {
		t.Logf("mangosim: %s", note)
	}
	wasm, err := Build(s.Guest)
	if err != nil {
		return refuse(err)
	}
	r, viol, inc, err := s.runPlan(host.Load(wasm), p)
	if err != nil {
		return refuse(fmt.Errorf("the run of seed %d errored: %v", p.Seed, err))
	}
	st := planStatus{TraceSHA256: r.TraceHash, Classes: classesOf(viol)}
	switch {
	case len(viol) > 0:
		st.Outcome = "violating"
		t.Errorf("mangosim: the plan %s (seed %d, %d faults) violates (trace sha256 %s):\n  %s", file, p.Seed, len(p.Faults), r.TraceHash, strings.Join(checker.Texts(viol), "\n  "))
	case len(inc) > 0:
		st.Outcome = "inconclusive"
		t.Errorf("mangosim: the plan %s (seed %d, %d faults) is INCONCLUSIVE (a check could not decide; not a pass; trace sha256 %s):\n  %s", file, p.Seed, len(p.Faults), r.TraceHash, strings.Join(inc, "\n  "))
	default:
		st.Outcome = "clean"
		t.Logf("mangosim: no check fires on the plan %s (seed %d, %d faults; trace sha256 %s)", file, p.Seed, len(p.Faults), r.TraceHash)
	}
	return st, true
}

// shrinkRequest is the file MANGOSIM_SHRINK names (mangosim shrink -sim
// writes it): one shrink of one trace. Every path is absolute.
type shrinkRequest struct {
	Trace  string `json:"trace"`            // the recorded trace whose faults are shrunk
	Class  string `json:"class,omitempty"`  // the violation class to keep (checker.ClassIs); "" = the seed's first class
	Budget int    `json:"budget,omitempty"` // most runs, the start's included; 0 = shrink's default (50)
	Merge  bool   `json:"merge,omitempty"`  // the shrinker may merge and retime faults (a derived plan); false = subsets only
	Out    string `json:"out"`              // the file the shrunk plan is written to
	Status string `json:"status,omitempty"` // the file the outcome (shrinkStatus) is written to; "" = none
}

// shrinkStatus is the outcome of a MANGOSIM_SHRINK run, written to the
// request's Status.
type shrinkStatus struct {
	Outcome        string   `json:"outcome"`                // shrunk or refused
	Error          string   `json:"error,omitempty"`        // with refused: why
	Replay         string   `json:"replay,omitempty"`       // the seed replay's status word (ReplayStatus.String); "" = it did not run
	Seed           uint64   `json:"seed"`                   // the trace's seed; 0 when refused before the trace was read
	StartFaults    int      `json:"start_faults"`           // faults of the seed's lifted plan
	KeptFaults     int      `json:"kept_faults"`            // faults of the written plan
	ScenarioFaults int      `json:"scenario_faults"`        // explicit partitions and kills of the scenario's config (a Tune's); not in the plan, never shrunk
	Runs           int      `json:"runs"`                   // runs the shrinker made, the start's included
	Class          string   `json:"class,omitempty"`        // the class kept
	Classes        []string `json:"classes,omitempty"`      // every class of the written plan's run
	TraceSHA256    string   `json:"trace_sha256,omitempty"` // the written plan's run's trace hash
	Exhausted      bool     `json:"exhausted,omitempty"`    // the budget ran out before every step ended (shrink.Result.Exhausted)
	Derived        []string `json:"derived,omitempty"`      // the accepted merges and retimes; empty = a subset of the seed's faults
	Plan           string   `json:"plan,omitempty"`         // the written plan file
}

// shrinkDeps are the two parts of a shrink a test replaces.
type shrinkDeps struct {
	lift  func(host.Config) (*host.Plan, error) // the seed's faults as a plan: host.LiftPlan
	write func(path string, b []byte) error     // writes the shrunk plan's file
}

// realShrink is what MANGOSIM_SHRINK runs with.
var realShrink = shrinkDeps{lift: host.LiftPlan, write: func(p string, b []byte) error { return os.WriteFile(p, b, 0o644) }}

// shrinkRun shrinks the trace the request in file names (MANGOSIM_SHRINK).
func shrinkRun(t TB, s Scenario, file string) {
	t.Helper()
	shrinkWith(t, s, file, realShrink)
}

// shrinkWith is shrinkRun with its parts given: it reads the request, shrinks
// (shrinkTrace), reports the outcome through t and writes the status. A trace
// of another scenario is skipped (no status).
func shrinkWith(t TB, s Scenario, file string, d shrinkDeps) {
	t.Helper()
	req, err := readShrinkRequest(resolveFile(file))
	if err != nil {
		t.Errorf("mangosim: shrink REFUSED: MANGOSIM_SHRINK=%s: %v", file, err)
		return
	}
	st, ok := shrinkTrace(t, s, req, d)
	if !ok {
		return
	}
	if st.Outcome == "refused" {
		t.Errorf("%s", st.Error)
	} else {
		t.Logf("mangosim: shrink: sim:%s seed %d: %d -> %d faults in %d runs, keeps %q (trace %s); plan in %s%s",
			s.name(), st.Seed, st.StartFaults, st.KeptFaults, st.Runs, st.Class, short(st.TraceSHA256), st.Plan, shrinkNotes(st))
	}
	if req.Status != "" {
		if err := writeJSON(req.Status, st); err != nil {
			t.Errorf("mangosim: shrink: status %s: %v", req.Status, err)
		}
	}
}

// readShrinkRequest reads and checks the request file: no unknown key, a
// trace and an out path, every path absolute, a budget of 0 or more.
func readShrinkRequest(file string) (shrinkRequest, error) {
	var req shrinkRequest
	b, err := os.ReadFile(file)
	if err != nil {
		return req, err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return req, fmt.Errorf("shrink request: %w", err)
	}
	switch {
	case req.Trace == "" || req.Out == "":
		return req, errors.New("shrink request: trace and out are required")
	case !filepath.IsAbs(req.Trace) || !filepath.IsAbs(req.Out) || (req.Status != "" && !filepath.IsAbs(req.Status)):
		return req, errors.New("shrink request: trace, out and status must be absolute paths (go test runs in the package directory)")
	case req.Budget < 0:
		return req, fmt.Errorf("shrink request: budget %d is negative", req.Budget)
	}
	return req, nil
}

// shrinkTrace is the shrink of req.Trace, a trace of s, in six steps: load
// and check the trace (loadTrace); replay the seed, which must be
// byte-identical and violating; lift its faults to a plan (d.lift), whose run
// through the plan's JSON form must be the trace byte for byte; shrink that
// plan (shrink.Shrink, every candidate a runPlan); write the best plan
// (d.write), read it back and run it, which must give the shrink's class and
// trace hash; and fill in the status. Each failed check is a refusal, with
// the reason in the status; false = a trace of another scenario (skipped).
func shrinkTrace(t TB, s Scenario, req shrinkRequest, d shrinkDeps) (shrinkStatus, bool) {
	t.Helper()
	st := shrinkStatus{}
	refuse := func(f string, a ...any) (shrinkStatus, bool) {
		st.Outcome, st.Error = "refused", "mangosim: shrink REFUSED: "+fmt.Sprintf(f, a...)
		return st, true
	}
	// 1. The trace, checked as a replay checks it.
	l, err := loadTrace(t, s, req.Trace, "shrink", "MANGOSIM_SHRINK")
	if err != nil {
		st.Outcome, st.Error = "refused", err.Error()
		return st, true
	}
	if l == nil {
		return st, false
	}
	seed := l.hdr.Seed
	st.Seed = seed
	// 2. The seed must reproduce the trace and violate.
	r, viol, inc, err := s.runOne(l.mod, seed)
	switch {
	case err != nil:
		st.Replay = ReplayRefused.String()
		return refuse("seed %d errored: %v", seed, err)
	case !bytes.Equal(r.Trace, l.body):
		st.Replay = ReplayDiffers.String()
		return refuse("the replay of seed %d differs from %s (trace sha256 %s, file says %s): the run is not deterministic", seed, l.file, r.TraceHash, l.hdr.TraceSHA256)
	case len(viol) == 0 && len(inc) > 0:
		st.Replay = ReplayInconclusive.String()
		return refuse("seed %d is inconclusive (a check could not decide), so there is no violation class to keep:\n  %s", seed, strings.Join(inc, "\n  "))
	case len(viol) == 0:
		st.Replay = ReplayClean.String()
		return refuse("no check fires on seed %d, so there is nothing to shrink", seed)
	}
	st.Replay = ReplayViolates.String()
	// 3. The seed's faults as a plan, whose run must be the trace.
	c := s.config(seed)
	st.ScenarioFaults = len(c.Net.Partitions) + len(c.Kills)
	p0, err := d.lift(c)
	if err != nil {
		return refuse("the faults of seed %d cannot be listed as a plan: %v", seed, err)
	}
	if !p0.Lifted {
		return refuse("the plan of seed %d does not list its random partitions and kills (not lifted), so a run of it would draw them again", seed)
	}
	p0.Target = "sim:" + s.name()
	var note host.PlanNote
	if p0, note, err = host.ParsePlan(p0.Marshal()); err != nil {
		return refuse("the plan of seed %d does not read back: %v", seed, err)
	}
	if note != "" {
		t.Logf("mangosim: %s", note)
	}
	r0, _, _, err := s.runPlan(l.mod, p0)
	if err != nil {
		return refuse("the run of seed %d's plan errored: %v", seed, err)
	}
	if !bytes.Equal(r0.Trace, l.body) {
		return refuse("the run of seed %d's faults as a plan differs from %s (trace sha256 %s, file says %s): the plan path does not reproduce the seed, so its shrink would not be this failure", seed, l.file, r0.TraceHash, l.hdr.TraceSHA256)
	}
	st.StartFaults = len(p0.Faults)
	// 4. Shrink; every candidate is a plan run.
	test := func(c shrink.Candidate) ([]string, string, error) {
		r, viol, _, err := s.runPlan(l.mod, c.Plan)
		if err != nil {
			return nil, "", err
		}
		return classesOf(viol), r.TraceHash, nil
	}
	res, err := shrink.Shrink(shrink.Candidate{Plan: p0}, test, shrinkOptions(req, tbLog{t}))
	if err != nil {
		return refuse("seed %d: %v", seed, err)
	}
	// 5. Write the best plan, read it back, run it: the shrink's class and trace.
	best := bestPlan(res)
	if err := d.write(req.Out, best.Marshal()); err != nil {
		os.Remove(req.Out) // a write that failed may have left part of the file
		return refuse("writing the plan: %v", err)
	}
	if err := checkWritten(t, s, l.mod, req.Out, res.Class, res.ID); err != nil {
		os.Remove(req.Out) // a plan that does not show the failure is not kept
		return refuse("%v", err)
	}
	// 6. The status.
	st.Outcome, st.Plan = "shrunk", req.Out
	st.KeptFaults, st.Runs, st.Class, st.Classes, st.TraceSHA256 = len(best.Faults), res.Runs, res.Class, res.Classes, res.ID
	st.Exhausted, st.Derived = res.Exhausted, res.Derived
	return st, true
}

// shrinkOptions is the shrinker's options for req: its class and budget, and
// merges only when it asks for them. No knob and no workload: a sim plan has
// neither.
func shrinkOptions(req shrinkRequest, log io.Writer) shrink.Options {
	return shrink.Options{Class: req.Class, Budget: req.Budget, NoMerge: !req.Merge, Log: log}
}

// bestPlan is the plan to write for res: its best candidate's plan, marked
// derived, with the accepted merges and retimes as its note, when it is not a
// subset of the seed's faults.
func bestPlan(res *shrink.Result) *host.Plan {
	best := res.Best.Plan.Clone()
	if len(res.Derived) > 0 {
		best.Derived, best.Note = true, "shrunk with merges or retimes: "+strings.Join(res.Derived, "; ")
	}
	return best
}

// checkWritten runs the plan file at path, read back from its bytes: its run
// must show class (checker.ClassIs) with trace hash id, the shrink's best run.
// The plan's note, if any, is logged through t.
func checkWritten(t TB, s Scenario, m *host.Module, path, class, id string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("reading the written plan back: %v", err)
	}
	p, note, err := host.ParsePlan(b)
	if err != nil {
		return fmt.Errorf("the written plan %s does not read back: %v", path, err)
	}
	if note != "" {
		t.Logf("mangosim: %s", note)
	}
	r, viol, _, err := s.runPlan(m, p)
	if err != nil {
		return fmt.Errorf("the run of the written plan %s errored: %v", path, err)
	}
	cls := classesOf(viol)
	shows := false
	for _, c := range cls {
		shows = shows || checker.ClassIs(c, class)
	}
	if !shows || r.TraceHash != id {
		return fmt.Errorf("the written plan %s does not reproduce the shrunk run (trace sha256 %s, want %s; classes %q, want %q)", path, r.TraceHash, id, cls, class)
	}
	return nil
}

// shrinkNotes is the shrink summary's notes: the faults the scenario sets
// that the plan does not hold, a result with no planned fault, a budget that
// ran out, a derived plan.
func shrinkNotes(st shrinkStatus) string {
	var n []string
	if st.ScenarioFaults > 0 {
		n = append(n, fmt.Sprintf("%d faults set by the scenario are not shrunk", st.ScenarioFaults))
	}
	if st.KeptFaults == 0 {
		n = append(n, "the failure needs no planned fault, only the seed's schedule and its per-message faults")
	}
	if st.Exhausted {
		n = append(n, "the budget ran out, so the plan may not be minimal")
	}
	if len(st.Derived) > 0 {
		n = append(n, "the plan is derived (merged or retimed faults), not a subset of the seed's")
	}
	if len(n) == 0 {
		return ""
	}
	return "; " + strings.Join(n, "; ")
}

// classesOf is the distinct classes of viol, in first-seen order.
func classesOf(viol []checker.Violation) []string {
	var out []string
	for _, v := range viol {
		if c := v.Class(); !slices.Contains(out, c) {
			out = append(out, c)
		}
	}
	return out
}

// short is the first 12 hex digits of a trace hash.
func short(h string) string { return h[:min(12, len(h))] }

// writeJSON writes v to path as indented JSON.
func writeJSON(path string, v any) error {
	j, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(j, '\n'), 0o644)
}

// tbLog writes the shrinker's log lines through t.Logf.
type tbLog struct {
	t TB // the test the lines go to
}

func (w tbLog) Write(b []byte) (int, error) {
	w.t.Logf("mangosim: shrink: %s", strings.TrimRight(string(b), "\n"))
	return len(b), nil
}
