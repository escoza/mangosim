package sim

import (
	"bytes"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/shrink"
)

// killCheck fires when the run planned a kill: one class ("kill planned")
// that needs the kill and no other fault, read off the host's plan lines.
func killCheck(r *Result) []string {
	for _, l := range strings.Split(string(r.Trace), "\n") {
		if f := strings.Fields(l); len(f) > 3 && f[1] == "sim" && f[2] == "plan" && f[3] == "kill" {
			return []string{"kill planned: " + strings.Join(f[4:], " ")}
		}
	}
	return nil
}

// alwaysCheck fires on every run, with or without a fault.
func alwaysCheck(*Result) []string { return []string{"always fires: every run"} }

// shrinkKV is the fixed kv scenario (no check of its own fires) with one
// random partition and one random kill, under the given checks.
func shrinkKV(name string, checks ...Check) Scenario {
	s := kv(true)
	s.Name, s.Check = name, checks
	return s
}

// recordSeed sweeps seed 1 of s and returns the output directory and the
// seed's trace (it must fail or be inconclusive, so the trace is kept).
func recordSeed(t *testing.T, s Scenario) (out, trace string) {
	t.Helper()
	out = env(t, "1:1")
	t.Setenv("MANGOSIM_PLAN", "")
	t.Setenv("MANGOSIM_SHRINK", "")
	Run(&recorder{name: "TestShrink"}, s)
	trace = filepath.Join(out, s.Name, "fail", "1", "trace.txt")
	if _, err := os.Stat(trace); err != nil {
		t.Fatalf("seed 1 of %s left no trace: %v", s.Name, err)
	}
	return out, trace
}

// shrinkFiles is a request for trace with its out and status paths.
func shrinkFiles(t *testing.T, trace string) shrinkRequest {
	d := t.TempDir()
	return shrinkRequest{Trace: trace, Out: filepath.Join(d, "shrunk.json"), Status: filepath.Join(d, "status.json")}
}

// writeReq writes req as a request file and returns its path.
func writeReq(t *testing.T, req any) string {
	t.Helper()
	f := filepath.Join(t.TempDir(), "req.json")
	if err := writeJSON(f, req); err != nil {
		t.Fatal(err)
	}
	return f
}

// readStatus reads a JSON status file into v; false if there is none.
func readStatus(t *testing.T, path string, v any) bool {
	t.Helper()
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return false
	}
	if err != nil || json.Unmarshal(b, v) != nil {
		t.Fatalf("status %s: %v %s", path, err, b)
	}
	return true
}

// shrinkThroughRun runs s's test with MANGOSIM_SHRINK on req, as mangosim
// shrink -sim's go test child does.
func shrinkThroughRun(t *testing.T, s Scenario, req shrinkRequest) (*recorder, shrinkStatus, bool) {
	t.Helper()
	t.Setenv("MANGOSIM_SHRINK", writeReq(t, req))
	defer os.Setenv("MANGOSIM_SHRINK", "")
	rec := &recorder{name: "TestShrink"}
	Run(rec, s)
	var st shrinkStatus
	ok := readStatus(t, req.Status, &st)
	return rec, st, ok
}

// listing is every file under dir with its size, to show a run wrote nothing.
func listing(t *testing.T, dir string) string {
	var b strings.Builder
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			info, _ := d.Info()
			b.WriteString(p + " " + info.ModTime().String() + "\n")
		}
		return nil
	})
	return b.String()
}

// The acceptance test: MANGOSIM_SHRINK on a failing seed's trace writes a
// plan with fewer faults than the seed's (the kill, not the partition), and a
// second sim.Run with MANGOSIM_PLAN on that file fails with the same class
// and the status's trace hash. Nothing is written under the output
// directory. On a sim.Run without the variables, a sweep ran instead.
func TestShrinkSimKeepsClass(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a wasm guest and shrinks")
	}
	s := shrinkKV("shr-kill", killCheck)
	out, trace := recordSeed(t, s)
	before := listing(t, out)
	req := shrinkFiles(t, trace)
	rec, st, ok := shrinkThroughRun(t, s, req)
	if !ok || st.Outcome != "shrunk" || len(rec.errs) != 0 {
		t.Fatalf("shrink: status %v %+v, errs %q, logs %q", ok, st, rec.errs, rec.logs)
	}
	if st.StartFaults != 2 || st.KeptFaults != 1 || st.Class != "kill planned" || st.Replay != "identical-violating" || st.Seed != 1 || st.ScenarioFaults != 0 || st.Plan != req.Out {
		t.Fatalf("status %+v; want 2 -> 1 faults keeping \"kill planned\"", st)
	}
	if after := listing(t, out); after != before {
		t.Fatalf("the shrink wrote under the output directory:\nbefore %s\nafter %s", before, after)
	}
	b, err := os.ReadFile(req.Out)
	if err != nil {
		t.Fatal(err)
	}
	p, _, err := host.ParsePlan(b)
	if err != nil || p.Target != "sim:shr-kill" || !p.Lifted || p.Seed != 1 || len(p.Faults) != 1 || p.Faults[0].Kind != host.FKill {
		t.Fatalf("shrunk plan: %v %s", err, b)
	}
	if j := strings.Join(rec.logs, "\n"); !strings.Contains(j, "mangosim: shrink: sim:shr-kill seed 1: 2 -> 1 faults in ") || !strings.Contains(j, `keeps "kill planned"`) {
		t.Fatalf("no summary line: %q", rec.logs)
	}
	// The plan, run the way a user runs it.
	status := filepath.Join(t.TempDir(), "plan-status.json")
	t.Setenv("MANGOSIM_PLAN_STATUS", status)
	t.Setenv("MANGOSIM_PLAN", req.Out)
	pr := &recorder{name: "TestShrink"}
	Run(pr, s)
	var ps planStatus
	if !readStatus(t, status, &ps) || ps.Outcome != "violating" || ps.TraceSHA256 != st.TraceSHA256 || len(ps.Classes) != 1 || ps.Classes[0] != "kill planned" ||
		len(pr.errs) != 1 || !strings.Contains(pr.errs[0], "kill planned") {
		t.Fatalf("plan run: status %+v (shrink trace %s), errs %q", ps, st.TraceSHA256, pr.errs)
	}
	if after := listing(t, out); after != before {
		t.Fatalf("the plan run wrote under the output directory")
	}
}

// The shrink keeps the class asked for, not any failure: with a check that
// always fires beside the kill check, keeping "kill planned" keeps the kill,
// and the default class (the seed's first, "always fires") needs no fault.
func TestShrinkSimKeepsTheClassNotAnyFailure(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a wasm guest and shrinks")
	}
	s := shrinkKV("shr-two", alwaysCheck, killCheck)
	_, trace := recordSeed(t, s)
	req := shrinkFiles(t, trace)
	req.Class = "kill planned"
	if rec, st, ok := shrinkThroughRun(t, s, req); !ok || st.Outcome != "shrunk" || st.Class != "kill planned" || st.KeptFaults != 1 {
		t.Fatalf("class kill planned: %+v, errs %q", st, rec.errs)
	}
	req = shrinkFiles(t, trace)
	if rec, st, ok := shrinkThroughRun(t, s, req); !ok || st.Outcome != "shrunk" || st.Class != "always fires" || st.KeptFaults != 0 ||
		!strings.Contains(strings.Join(rec.logs, "\n"), "the failure needs no planned fault") {
		t.Fatalf("default class: %+v, errs %q", st, rec.errs)
	}
	// A class the seed does not show is refused, with no plan.
	req = shrinkFiles(t, trace)
	req.Class = "no such class"
	if rec, st, _ := shrinkThroughRun(t, s, req); st.Outcome != "refused" || !strings.Contains(st.Error, `does not show "no such class"`) || len(rec.errs) != 1 || exists(req.Out) {
		t.Fatalf("absent class: %+v, errs %q", st, rec.errs)
	}
}

// The start of a shrink is checked byte for byte: a lift whose plan run is
// not the trace (a fault left out) is refused, and so is a plan that is not
// lifted (GeneratePlan: its run would draw the legacy faults again). No plan
// is written either way.
func TestShrinkSimRefusesWhenPlanRunDiffers(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a wasm guest and shrinks")
	}
	s := shrinkKV("shr-lift", killCheck)
	_, trace := recordSeed(t, s)
	for _, c := range []struct {
		name string
		lift func(host.Config) (*host.Plan, error)
		want string
	}{
		{"one fault left out", func(c host.Config) (*host.Plan, error) {
			p, err := host.LiftPlan(c)
			if err == nil {
				p.Faults = p.Faults[:len(p.Faults)-1]
			}
			return p, err
		}, "the plan path does not reproduce the seed"},
		{"not lifted", host.GeneratePlan, "not lifted"},
	} {
		req := shrinkFiles(t, trace)
		rec := &recorder{name: "TestShrink"}
		shrinkWith(rec, s, writeReq(t, req), shrinkDeps{lift: c.lift, write: realShrink.write})
		var st shrinkStatus
		if !readStatus(t, req.Status, &st) || st.Outcome != "refused" || !strings.Contains(st.Error, c.want) || len(rec.errs) != 1 || exists(req.Out) {
			t.Errorf("%s: status %+v, errs %q", c.name, st, rec.errs)
		}
	}
}

// The final check runs the plan as written: a writer that damages the file
// or writes another plan makes the shrink fail, and the file is removed.
func TestShrinkSimChecksTheWrittenPlan(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a wasm guest and shrinks")
	}
	s := shrinkKV("shr-write", killCheck)
	_, trace := recordSeed(t, s)
	for _, c := range []struct {
		name  string
		write func(string, []byte) error
		want  string
	}{
		{"truncated", func(p string, b []byte) error { return os.WriteFile(p, b[:len(b)/2], 0o644) }, "does not read back"},
		{"no faults", func(p string, b []byte) error {
			q, _, err := host.ParsePlan(b)
			if err != nil {
				return err
			}
			q.Faults = nil
			return os.WriteFile(p, q.Marshal(), 0o644)
		}, "does not reproduce the shrunk run"},
		{"retimed", func(p string, b []byte) error {
			q, _, err := host.ParsePlan(b)
			if err != nil || len(q.Faults) == 0 {
				return err
			}
			q.Faults[0].At += host.Dur(time.Millisecond) // the kill still fires: same class, another trace
			return os.WriteFile(p, q.Marshal(), 0o644)
		}, "does not reproduce the shrunk run"},
	} {
		req := shrinkFiles(t, trace)
		rec := &recorder{name: "TestShrink"}
		shrinkWith(rec, s, writeReq(t, req), shrinkDeps{lift: host.LiftPlan, write: c.write})
		var st shrinkStatus
		if !readStatus(t, req.Status, &st) || st.Outcome != "refused" || !strings.Contains(st.Error, c.want) || len(rec.errs) != 1 || exists(req.Out) {
			t.Errorf("%s: status %+v, errs %q", c.name, st, rec.errs)
		}
	}
}

// Every way a shrink cannot start is refused (status "refused" and one
// Errorf, no plan written), with the replay's status word where the seed
// replay ran; a trace of another scenario is skipped with no status.
func TestShrinkSimRefuses(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a wasm guest and shrinks")
	}
	s := shrinkKV("shr-ref", killCheck)
	_, trace := recordSeed(t, s)
	raw, _ := os.ReadFile(trace)
	h, body, _ := host.ReadTraceFile(raw, host.TraceForView)
	edit := func(h host.Header, body []byte) string {
		f := filepath.Join(t.TempDir(), "trace.txt")
		os.WriteFile(f, h.Marshal(body), 0o644)
		return f
	}
	hb := h
	hb.GuestSHA256 = strings.Repeat("0", 64)
	cut := filepath.Join(t.TempDir(), "trace.txt")
	os.WriteFile(cut, raw[:bytes.LastIndexByte(raw[:len(raw)-1], '\n')+1], 0o644)
	clean := s
	clean.Check = nil
	errored := s
	errored.Tune = func(c *host.Config) { c.RandKills = -1 }
	_, incTrace := recordSeed(t, evScenario("malformed", nil))
	for _, c := range []struct {
		name   string
		s      Scenario
		trace  string
		replay string // the status's replay word; "" = the replay did not run
		want   string
	}{
		{"clean seed", clean, trace, "identical", "no check fires on seed 1"},
		{"inconclusive seed", evScenario("malformed", nil), incTrace, "identical-inconclusive", "is inconclusive"},
		{"errored seed", errored, trace, "refused", "seed 1 errored"},
		{"edited body", s, edit(h, append([]byte("0.000000000 sim tampered\n"), body...)), "differs", "the run is not deterministic"},
		{"truncated body", s, cut, "", "trace body does not match its header"},
		{"another build", s, edit(hb, body), "", "refusing to shrink"},
		{"no such trace", s, filepath.Join(t.TempDir(), "nope.txt"), "", "no such file"},
	} {
		req := shrinkFiles(t, c.trace)
		rec, st, ok := shrinkThroughRun(t, c.s, req)
		if !ok || st.Outcome != "refused" || st.Replay != c.replay || !strings.Contains(st.Error, c.want) || len(rec.errs) != 1 || rec.errs[0] != st.Error || exists(req.Out) {
			t.Errorf("%s: status %v %+v, errs %q", c.name, ok, st, rec.errs)
		}
	}
	// Another scenario's trace: skipped, no status, no error.
	other := s
	other.Name = "shr-other"
	req := shrinkFiles(t, trace)
	if rec, _, ok := shrinkThroughRun(t, other, req); ok || len(rec.errs) != 0 || !strings.Contains(strings.Join(rec.logs, "\n"), `skipping scenario "shr-other": MANGOSIM_SHRINK trace is from "sim:shr-ref"`) {
		t.Errorf("another scenario: status %v, errs %q logs %q", ok, rec.errs, rec.logs)
	}
	// A request that is not one: refused before anything runs, no status.
	good := shrinkFiles(t, trace)
	for _, c := range []struct {
		name string
		req  any
		want string
	}{
		{"relative trace", shrinkRequest{Trace: "trace.txt", Out: good.Out, Status: good.Status}, "absolute"},
		{"relative out", shrinkRequest{Trace: trace, Out: "shrunk.json", Status: good.Status}, "absolute"},
		{"relative status", shrinkRequest{Trace: trace, Out: good.Out, Status: "s.json"}, "absolute"},
		{"no out", shrinkRequest{Trace: trace, Status: good.Status}, "required"},
		{"no trace", shrinkRequest{Out: good.Out, Status: good.Status}, "required"},
		{"negative budget", shrinkRequest{Trace: trace, Out: good.Out, Status: good.Status, Budget: -1}, "negative"},
		{"unknown key", map[string]any{"trace": trace, "out": good.Out, "status": good.Status, "budgets": 3}, "unknown field"},
	} {
		t.Setenv("MANGOSIM_SHRINK", writeReq(t, c.req))
		rec := &recorder{name: "TestShrink"}
		Run(rec, s)
		if len(rec.errs) != 1 || !strings.Contains(rec.errs[0], "shrink REFUSED: MANGOSIM_SHRINK=") || !strings.Contains(rec.errs[0], c.want) || exists(good.Status) || exists(good.Out) {
			t.Errorf("%s: errs %q", c.name, rec.errs)
		}
	}
	t.Setenv("MANGOSIM_SHRINK", "")
}

// MANGOSIM_PLAN runs the plan's own seed, and only for the plan's scenario:
// the run of a lifted plan of seed 3 is seed 3's run; a plan of another
// scenario, or one with no target, is skipped with no status; a file that is
// not a plan is refused.
func TestPlanRunSeedAndTarget(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a wasm guest")
	}
	s := shrinkKV("plan-seed", killCheck)
	env(t, "1:1")
	t.Setenv("MANGOSIM_SHRINK", "")
	wasm, err := Build(s.Guest)
	if err != nil {
		t.Fatal(err)
	}
	mod := host.Load(wasm)
	r3, _, _, err := s.runOne(mod, 3)
	if err != nil {
		t.Fatal(err)
	}
	r0, _, _, _ := s.runOne(mod, 0)
	if r0.TraceHash == r3.TraceHash {
		t.Fatal("seeds 0 and 3 run alike: the test cannot tell them apart")
	}
	planFile := func(target string, seed uint64) string {
		p, err := host.LiftPlan(s.config(seed))
		if err != nil {
			t.Fatal(err)
		}
		p.Target = target
		f := filepath.Join(t.TempDir(), "plan.json")
		os.WriteFile(f, p.Marshal(), 0o644)
		return f
	}
	status := filepath.Join(t.TempDir(), "status.json")
	t.Setenv("MANGOSIM_PLAN_STATUS", status)
	run := func(file string) (*recorder, planStatus, bool) {
		os.Remove(status)
		t.Setenv("MANGOSIM_PLAN", file)
		rec := &recorder{name: "TestPlan"}
		Run(rec, s)
		var ps planStatus
		ok := readStatus(t, status, &ps)
		return rec, ps, ok
	}
	if rec, ps, ok := run(planFile("sim:plan-seed", 3)); !ok || ps.Outcome != "violating" || ps.TraceSHA256 != r3.TraceHash || len(rec.errs) != 1 {
		t.Fatalf("plan of seed 3: %+v (seed 3's trace %s), errs %q", ps, r3.TraceHash, rec.errs)
	}
	// An extension and a prefix of the name are other scenarios too.
	for _, target := range []string{"sim:plan-other", "", "exec:TestX", "sim:plan-seed2", "sim:plan-see", "plan-seed"} {
		if rec, _, ok := run(planFile(target, 3)); ok || len(rec.errs) != 0 || !strings.Contains(strings.Join(rec.logs, "\n"), "skipping scenario") {
			t.Errorf("plan for %q: status %v, errs %q", target, ok, rec.errs)
		}
	}
	notPlan := filepath.Join(t.TempDir(), "x.json")
	os.WriteFile(notPlan, []byte(`{"format":"other"}`), 0o644)
	if rec, ps, ok := run(notPlan); !ok || ps.Outcome != "refused" || len(rec.errs) != 1 || !strings.Contains(rec.errs[0], "plan REFUSED: MANGOSIM_PLAN=") {
		t.Errorf("not a plan: %+v, errs %q", ps, rec.errs)
	}
	// With the kill check gone, the same plan runs clean: the test passes.
	clean := s
	clean.Check = nil
	os.Remove(status)
	t.Setenv("MANGOSIM_PLAN", planFile("sim:plan-seed", 3))
	rec := &recorder{name: "TestPlan"}
	Run(rec, clean)
	var ps planStatus
	if !readStatus(t, status, &ps) || ps.Outcome != "clean" || ps.TraceSHA256 != r3.TraceHash || len(rec.errs) != 0 {
		t.Errorf("clean plan run: %+v, errs %q", ps, rec.errs)
	}
	// A run that errors is refused; one whose events the kit cannot read is
	// inconclusive, never clean.
	errored := s
	errored.Tune = func(c *host.Config) { c.RandKills = -1 }
	if rec, ps, ok := run(planFile("sim:plan-seed", 3)); !ok || ps.Outcome != "violating" || len(rec.errs) != 1 {
		t.Fatalf("plan of seed 3 again: %+v, errs %q", ps, rec.errs)
	}
	os.Remove(status)
	rec = &recorder{name: "TestPlan"}
	Run(rec, errored)
	if !readStatus(t, status, &ps) || ps.Outcome != "refused" || !strings.Contains(ps.Error, "the run of seed 3 errored") || len(rec.errs) != 1 {
		t.Errorf("errored plan run: %+v, errs %q", ps, rec.errs)
	}
	ev := evScenario("malformed", nil)
	ep, err := host.LiftPlan(ev.config(1))
	if err != nil {
		t.Fatal(err)
	}
	ep.Target = "sim:ev-malformed"
	evFile := filepath.Join(t.TempDir(), "ev.json")
	os.WriteFile(evFile, ep.Marshal(), 0o644)
	os.Remove(status)
	t.Setenv("MANGOSIM_PLAN", evFile)
	rec = &recorder{name: "TestPlan"}
	Run(rec, ev)
	if ps = (planStatus{}); !readStatus(t, status, &ps) || ps.Outcome != "inconclusive" || len(ps.Classes) != 0 || len(rec.errs) != 1 || !strings.Contains(rec.errs[0], "INCONCLUSIVE") {
		t.Errorf("inconclusive plan run: %+v, errs %q", ps, rec.errs)
	}
	// A violation with an undecidable check beside it is violating.
	evBoth := ev
	evBoth.Check = []Check{alwaysCheck}
	os.Remove(status)
	rec = &recorder{name: "TestPlan"}
	Run(rec, evBoth)
	if ps = (planStatus{}); !readStatus(t, status, &ps) || ps.Outcome != "violating" || len(ps.Classes) != 1 || len(rec.errs) != 1 {
		t.Errorf("violating and inconclusive plan run: %+v, errs %q", ps, rec.errs)
	}
	t.Setenv("MANGOSIM_PLAN", "")
}

// A plan run applies the plan's faults and nothing else: with the seed's
// partition dropped from its lifted plan, the trace has exactly one plan line
// (the kill), not the legacy draw's two on top.
func TestPlanRunHasNoLegacyDraw(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a wasm guest")
	}
	s := shrinkKV("plan-legacy", killCheck)
	wasm, err := Build(s.Guest)
	if err != nil {
		t.Fatal(err)
	}
	p, err := host.LiftPlan(s.config(3))
	if err != nil || len(p.Faults) != 2 {
		t.Fatalf("lift: %v %+v", err, p)
	}
	var kept []host.FaultEvent
	for _, f := range p.Faults {
		if f.Kind == host.FKill {
			kept = append(kept, f)
		}
	}
	p.Faults = kept
	r, viol, _, err := s.runPlan(host.Load(wasm), p)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, l := range strings.Split(string(r.Trace), "\n") {
		if f := strings.Fields(l); len(f) > 2 && f[1] == "sim" && f[2] == "plan" {
			n++
		}
	}
	if n != len(p.Faults) || len(viol) != 1 {
		t.Fatalf("%d plan lines, want %d; violations %v", n, len(p.Faults), viol)
	}
}

// The faults a Tune writes into the config's explicit lists are not in the
// plan: the shrink counts them and says so, and shrinks the seeded ones.
func TestShrinkSimCountsScenarioFaults(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a wasm guest and shrinks")
	}
	s := shrinkKV("shr-tune", killCheck)
	s.Tune = func(c *host.Config) {
		c.Net.Partitions = append(c.Net.Partitions, host.Partition{From: time.Second, To: 2 * time.Second, Side: []int{2}})
	}
	_, trace := recordSeed(t, s)
	rec, st, ok := shrinkThroughRun(t, s, shrinkFiles(t, trace))
	if !ok || st.Outcome != "shrunk" || st.ScenarioFaults != 1 || st.StartFaults != 2 || st.KeptFaults != 1 ||
		!strings.Contains(strings.Join(rec.logs, "\n"), "1 faults set by the scenario are not shrunk") {
		t.Fatalf("status %+v, errs %q, logs %q", st, rec.errs, rec.logs)
	}
}

// The request reaches the shrinker as asked: class, budget, and merges only
// with merge set; a derived result is written as a derived plan with its
// steps as the note, and any other is not.
func TestShrinkOptionsAndBestPlan(t *testing.T) {
	o := shrinkOptions(shrinkRequest{Class: "c", Budget: 7}, nil)
	if o.Class != "c" || o.Budget != 7 || !o.NoMerge {
		t.Errorf("no merge: %+v", o)
	}
	if o := shrinkOptions(shrinkRequest{Merge: true}, nil); o.NoMerge {
		t.Errorf("merge: %+v", o)
	}
	p := &host.Plan{Format: host.PlanFormat, Version: host.PlanVersion, Lifted: true, Faults: []host.FaultEvent{{ID: 0, Kind: host.FKill, Nodes: []int{1}}}}
	res := &shrink.Result{Best: shrink.Candidate{Plan: p}}
	if b := bestPlan(res); b.Derived || b.Note != "" || !b.Lifted || len(b.Faults) != 1 || b == p {
		t.Errorf("subset: %+v", b)
	}
	res.Derived = []string{"merge 0+1", "retime 2"}
	if b := bestPlan(res); !b.Derived || b.Note != "shrunk with merges or retimes: merge 0+1; retime 2" || p.Derived {
		t.Errorf("derived: %+v (the result's plan %+v)", b, p)
	}
}

// refuseSites is every refusal of shrinkTrace, by its format string, and the
// row of TestShrinkSimRefusalSites that reaches it. TestShrinkSimRefusalSites
// scans shrink.go so a new refusal without a row fails.
var refuseSites = []string{
	"seed %d errored: %v",
	"the replay of seed %d differs from %s (trace sha256 %s, file says %s): the run is not deterministic",
	"seed %d is inconclusive (a check could not decide), so there is no violation class to keep:\n  %s",
	"no check fires on seed %d, so there is nothing to shrink",
	"the faults of seed %d cannot be listed as a plan: %v",
	"the plan of seed %d does not list its random partitions and kills (not lifted), so a run of it would draw them again",
	"the plan of seed %d does not read back: %v",
	"the run of seed %d's plan errored: %v",
	"the run of seed %d's faults as a plan differs from %s (trace sha256 %s, file says %s): the plan path does not reproduce the seed, so its shrink would not be this failure",
	"seed %d: %v",
	"writing the plan: %v",
	"%v",
}

// shrinkRefuseLiterals is the format string of every refuse call in
// shrinkTrace (shrink.go), in source order; a call whose format is not a
// string literal is an error.
func shrinkRefuseLiterals(t *testing.T) []string {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), "shrink.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var lits []string
	for _, d := range f.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok || fd.Name.Name != "shrinkTrace" {
			continue
		}
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			c, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if id, isID := c.Fun.(*ast.Ident); !isID || id.Name != "refuse" {
				return true
			}
			if len(c.Args) == 0 {
				t.Error("a refuse call in shrinkTrace with no format")
				return true
			}
			bl, ok := c.Args[0].(*ast.BasicLit)
			if !ok || bl.Kind != token.STRING {
				t.Errorf("a refuse call in shrinkTrace whose format is not a string literal: %T", c.Args[0])
				return true
			}
			s, err := strconv.Unquote(bl.Value)
			if err != nil {
				t.Fatal(err)
			}
			lits = append(lits, s)
			return true
		})
	}
	if len(lits) == 0 {
		t.Fatal("no refuse call found in shrinkTrace")
	}
	return lits
}

// Every refusal of shrinkTrace has a row that reaches it through the
// shrinkDeps seam or a recorded trace: status "refused", one Errorf, no plan
// file, and the error is the site's own. A seed that both violates and has
// an undecidable check is shrunk, not refused. The source scan ties the rows
// to the refuse calls, both ways.
func TestShrinkSimRefusalSites(t *testing.T) {
	lits := shrinkRefuseLiterals(t)
	want := map[string]bool{}
	for _, s := range refuseSites {
		want[s] = true
	}
	seen := map[string]bool{}
	for _, l := range lits {
		if !want[l] {
			t.Errorf("refuse(%q) in shrinkTrace has no row in refuseSites", l)
		}
		if seen[l] {
			t.Errorf("refuse(%q) occurs twice; give each site its own text", l)
		}
		seen[l] = true
	}
	for _, s := range refuseSites {
		if !seen[s] {
			t.Errorf("refuseSites row %q has no refuse call in shrinkTrace", s)
		}
	}
	if testing.Short() {
		t.Skip("builds a wasm guest and shrinks")
	}
	s := shrinkKV("shr-site", killCheck)
	_, trace := recordSeed(t, s)
	_, evTrace := recordSeed(t, evScenario("malformed", nil))
	raw, _ := os.ReadFile(trace)
	h, body, _ := host.ReadTraceFile(raw, host.TraceForView)
	tampered := filepath.Join(t.TempDir(), "trace.txt")
	os.WriteFile(tampered, h.Marshal(append([]byte("0.000000000 sim tampered\n"), body...)), 0o644)
	clean := s
	clean.Check = nil
	errored := s
	errored.Tune = func(c *host.Config) { c.RandKills = -1 }
	evBoth := evScenario("malformed", nil)
	evBoth.Check = []Check{alwaysCheck}
	liftWith := func(edit func(p *host.Plan)) func(host.Config) (*host.Plan, error) {
		return func(c host.Config) (*host.Plan, error) {
			p, err := host.LiftPlan(c)
			if err == nil {
				edit(p)
			}
			return p, err
		}
	}
	std := realShrink
	type row struct {
		site  string // the refuseSites entry the row reaches; "" = no refusal (shrunk)
		s     Scenario
		trace string
		class string
		deps  shrinkDeps
		want  string // in the status error
	}
	rows := []row{
		{refuseSites[0], errored, trace, "", std, "seed 1 errored"},
		{refuseSites[1], s, tampered, "", std, "the run is not deterministic"},
		{refuseSites[2], evScenario("malformed", nil), evTrace, "", std, "is inconclusive"},
		{refuseSites[3], clean, trace, "", std, "no check fires on seed 1"},
		{refuseSites[4], s, trace, "", shrinkDeps{lift: func(host.Config) (*host.Plan, error) { return nil, errors.New("lift broke") }, write: std.write}, "cannot be listed as a plan: lift broke"},
		{refuseSites[5], s, trace, "", shrinkDeps{lift: host.GeneratePlan, write: std.write}, "not lifted"},
		{refuseSites[6], s, trace, "", shrinkDeps{lift: liftWith(func(p *host.Plan) { p.Version = 99 }), write: std.write}, "does not read back"},
		{refuseSites[7], s, trace, "", shrinkDeps{lift: liftWith(func(p *host.Plan) { p.Faults[0].Nodes = []int{99} }), write: std.write}, "plan errored"},
		{refuseSites[8], s, trace, "", shrinkDeps{lift: liftWith(func(p *host.Plan) { p.Faults = p.Faults[:1] }), write: std.write}, "the plan path does not reproduce the seed"},
		{refuseSites[9], s, trace, "no such class", std, `does not show "no such class"`},
		{refuseSites[10], s, trace, "", shrinkDeps{lift: host.LiftPlan, write: func(p string, b []byte) error {
			os.WriteFile(p, b, 0o644)
			return errors.New("disk full")
		}}, "writing the plan: disk full"},
		{refuseSites[11], s, trace, "", shrinkDeps{lift: host.LiftPlan, write: func(p string, b []byte) error { return os.WriteFile(p, b[:len(b)/2], 0o644) }}, "does not read back"},
		{"", evBoth, evTrace, "", std, ""},
	}
	covered := map[string]bool{}
	for _, c := range rows {
		req := shrinkFiles(t, c.trace)
		req.Class = c.class
		rec := &recorder{name: "TestShrink"}
		shrinkWith(rec, c.s, writeReq(t, req), c.deps)
		var st shrinkStatus
		ok := readStatus(t, req.Status, &st)
		if c.site == "" {
			if !ok || st.Outcome != "shrunk" || st.Replay != "identical-violating" || st.Class != "always fires" || len(rec.errs) != 0 {
				t.Errorf("violating and inconclusive: status %v %+v, errs %q", ok, st, rec.errs)
			}
			continue
		}
		covered[c.site] = true
		if !ok || st.Outcome != "refused" || !strings.Contains(st.Error, c.want) || len(rec.errs) != 1 || rec.errs[0] != st.Error || exists(req.Out) {
			t.Errorf("site %q: status %v %+v, errs %q", c.site, ok, st, rec.errs)
		}
	}
	for _, s := range refuseSites {
		if !covered[s] {
			t.Errorf("refuseSites %q has no row", s)
		}
	}
}

// rerunOf picks the one re-run asked for, and refuses two at once whichever
// two they are; none set is a sweep.
func TestRerunOf(t *testing.T) {
	envs := []string{"MANGOSIM_REPLAY", "MANGOSIM_PLAN", "MANGOSIM_SHRINK"}
	if len(envs) != len(reruns) {
		t.Fatalf("reruns has %d rows, the test %d", len(reruns), len(envs))
	}
	get := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	if re, _, err := rerunOf(get(nil)); re != nil || err != nil {
		t.Fatalf("none set: %v %v", re, err)
	}
	for i, e := range envs {
		re, f, err := rerunOf(get(map[string]string{e: "f" + e}))
		if err != nil || re == nil || re.env != e || f != "f"+e || reruns[i].env != e {
			t.Errorf("%s alone: %v %q %v", e, re, f, err)
		}
	}
	// Every subset of two or more is refused, naming each member in order.
	for mask := 1; mask < 1<<len(envs); mask++ {
		m, names := map[string]string{}, []string(nil)
		for i, e := range envs {
			if mask&(1<<i) != 0 {
				m[e], names = "f", append(names, e)
			}
		}
		if len(names) < 2 {
			continue
		}
		if re, _, err := rerunOf(get(m)); re != nil || err == nil || !strings.Contains(err.Error(), strings.Join(names, " and ")+" are set together") {
			t.Errorf("%v set: %v %v", names, re, err)
		}
	}
	// Through Run: refused before anything is built.
	t.Setenv("MANGOSIM_REPLAY", "x")
	t.Setenv("MANGOSIM_PLAN", "y")
	rec := &recorder{name: "TestRerun"}
	Run(rec, Scenario{Name: "rerun", Guest: "./does-not-exist", Timeout: time.Second})
	if len(rec.errs) != 1 || !strings.Contains(rec.errs[0], "MANGOSIM_REPLAY and MANGOSIM_PLAN are set together") {
		t.Fatalf("errs %q", rec.errs)
	}
}
