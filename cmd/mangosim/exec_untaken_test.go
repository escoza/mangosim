package main

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/shrink"
)

// The plan document's code step 9: a run of an
// unedited MANGOSIM_PLAN whose disk-enospc event was untaken is refused with
// a message naming the plan event, its op and the -fs profile; a run with
// none (or no result) is not.
func TestPlanUntakenErr(t *testing.T) {
	if err := planUntakenErr(nil); err != nil {
		t.Fatalf("nil result: %v", err)
	}
	d := disk.New(disk.Mode{FS: disk.FSExt4}, rand.New(rand.NewPCG(1, 2)))
	r := &host.Result{Disks: []*disk.FS{d}, OpFaults: []host.FaultEvent{{ID: 1, Kind: host.FDiskEIO, Op: 3, Nodes: []int{0}}}}
	if err := planUntakenErr(r); err != nil {
		t.Fatalf("no untaken event: %v", err)
	}
	r.PlanUntaken = []host.FaultEvent{{ID: 7, Kind: host.FDiskENOSPC, Op: 12, Nodes: []int{0}}, {ID: 9, Kind: host.FDiskENOSPC, Op: 20, Nodes: []int{0}}}
	err := planUntakenErr(r)
	want := "plan event 7 (disk-enospc at disk op 12) cannot be taken by that op under -fs ext4: the plan predates the per-profile ENOSPC rule; re-record it"
	if err == nil || err.Error() != want {
		t.Fatalf("got %v\nwant %s", err, want)
	}
	r.PlanUntaken[0].Nodes = []int{5}
	if err := planUntakenErr(r); err == nil || !strings.Contains(err.Error(), "-fs ?") {
		t.Fatalf("node without a disk: %v", err)
	}
	// A negative node (malformed input) names no profile, never panics.
	r.PlanUntaken[0].Nodes = []int{-1}
	if err := planUntakenErr(r); err == nil || !strings.Contains(err.Error(), "-fs ?") {
		t.Fatalf("negative node: %v", err)
	}
	r.PlanUntaken = []host.FaultEvent{{ID: 3, Kind: host.FNetProbe, Op: 0, Nodes: []int{0}}}
	err = planUntakenErr(r)
	wantProbe := "plan event 3 (net-probe at accept op 0) was not delivered to the listener (cancelled or closed before SYN arrived); re-record the plan"
	if err == nil || err.Error() != wantProbe {
		t.Fatalf("net-probe: got %v\nwant %s", err, wantProbe)
	}
	// Unknown and empty kinds must fail closed (untakenOtherErr's
	// kind-neutral text).
	r.PlanUntaken = []host.FaultEvent{{ID: 5, Kind: host.FDiskEIO, Op: 4, Nodes: []int{0}}}
	err = planUntakenErr(r)
	wantOther := "plan event 5 (disk-eio at op 4) cannot be taken by that op; re-record the plan"
	if err == nil || err.Error() != wantOther {
		t.Fatalf("unknown kind: got %v\nwant %s", err, wantOther)
	}
	r.PlanUntaken = []host.FaultEvent{{ID: 6, Kind: "", Op: 1}}
	if err := planUntakenErr(r); err == nil {
		t.Fatalf("empty kind: got nil, want error")
	}
}

// untakenPlan is a MANGOSIM_FAULTS=disk plan at seed with one disk-enospc
// event, on TestWriteFsyncRead's disk op 4. Under exec's posix profile
// that op cannot take ENOSPC (it allocates no block), while its ops 0-3
// can: a probe of one-event plans on ops 0-29 at seed 3 gave rc 2 (the
// event untaken) on op 4 and rc 1 (fault-fail, the event taken) on 0-3.
func untakenPlan(seed uint64) *host.Plan {
	return &host.Plan{Format: host.PlanFormat, Version: host.PlanVersion, Seed: seed, Args: []string{"MANGOSIM_FAULTS=disk"},
		Faults: []host.FaultEvent{{ID: 0, Kind: host.FDiskENOSPC, Nodes: []int{0}, Op: 4}}}
}

// The plan document's code step 9, end to end: mangosim
// exec refuses a MANGOSIM_PLAN run whose disk-enospc event was untaken (runOne
// returns planUntakenErr: exit 2, the message names the plan event), and
// mangosim shrink -exec refuses a trace whose recorded plan has one on its
// first, unedited run (exit 2, "mangosim shrink: <trace>: plan event ...").
func TestPlanUntakenExecShrink(t *testing.T) {
	wasm := faultsFixture(t)
	const test = "TestWriteFsyncRead"
	planFile := filepath.Join(t.TempDir(), "untaken.json")
	if err := os.WriteFile(planFile, untakenPlan(3).Marshal(), 0o644); err != nil {
		t.Fatal(err)
	}
	// runExec's call, kept here for its stderr (where the refusal goes).
	env := map[string]string{"MANGOSIM_PLAN": planFile, "MANGOSIM_OUT": t.TempDir()}
	t.Chdir(filepath.Join(testWd, faultsDir))
	var eo, ee bytes.Buffer
	rc := execMain([]string{wasm, "-test.paniconexit0", "-test.timeout=10m0s", "-test.run=^" + test + "$"}, func(k string) string { return env[k] }, &eo, &ee)
	if rc != 2 || !strings.Contains(ee.String(), "mangosim exec: ") || !strings.Contains(ee.String(), "plan event 0 (disk-enospc at disk op 4) cannot be taken by that op under -fs posix") {
		t.Fatalf("mangosim exec MANGOSIM_PLAN=%s: rc %d, want 2 and the untaken-event refusal\n%s%s", planFile, rc, eo.String(), ee.String())
	}

	// shrink -exec: a recorded fault-fail trace of the same test, its
	// header's plan swapped for the untaken one through the host's own
	// header marshal (the seed kept, so only the plan differs).
	_, out, rep := runExec(t, faultsDir, wasm, map[string]string{"MANGOSIM_FAULTS": "disk", "MANGOSIM_SEEDS": "1:12", "MANGOSIM_J": "4"}, "-test.run=^"+test+"$")
	tt := testByName(rep, test)
	if tt == nil || firstSeed(tt, clsFaultFail) == nil {
		t.Fatalf("no fault-fail seed of %s\n%s", test, out)
	}
	rec := firstSeed(tt, clsFaultFail)
	h, body, err := host.ReadTraceFile(readTraceBytes(t, rec.Trace), host.TraceForView)
	if err != nil {
		t.Fatal(err)
	}
	if h.Plan == nil {
		t.Fatalf("%s: no plan in the header", rec.Trace)
	}
	p := untakenPlan(h.Plan.Seed)
	// Copy the recorded plan's arguments and version together: a version 4
	// plan carries MANGOSIM_FS and a version 1 to 3 plan must not
	// (host.checkPlanFS), so a hand-built plan that takes the arguments takes
	// the version too.
	p.Version, p.Args = h.Plan.Version, h.Plan.Args
	h.Plan = p
	trace := filepath.Join(t.TempDir(), "trace.txt")
	if err := os.WriteFile(trace, h.Marshal(body), 0o644); err != nil {
		t.Fatal(err)
	}
	var so, se bytes.Buffer
	shrunk := filepath.Join(t.TempDir(), "shrunk.json")
	rc = shrinkCmd([]string{"-exec", trace, "-o", shrunk, "-budget", "10", "-q"}, &so, &se)
	want := "mangosim shrink: " + trace + ": plan event "
	if rc != 2 || !strings.Contains(se.String(), want) || !strings.Contains(se.String(), "cannot be taken by that op") {
		t.Fatalf("mangosim shrink -exec: rc %d, want 2 and %q\n%s%s", rc, want, so.String(), se.String())
	}
	if _, err := os.Stat(shrunk); err == nil {
		t.Errorf("refused shrink wrote %s", shrunk)
	}
}

// #894 r1 item 5, end to end: a shrink whose -budget runs out on a kept
// candidate with an untaken disk-enospc event writes a plan without it,
// and the replay of that plan is accepted by mangosim exec. The plan is three
// events on TestIgnoresWriteErrors's first round (ops 0-1 its t.TempDir
// mkdirs, op 2 the create, ops 3-5 its first three 1000-byte writes):
// C, ENOSPC on write 1 (it lands nothing, so write 2 starts at offset 0
// and needs a block); B, ENOSPC on write 2 (taken in the original run); A,
// EIO on write 3 (the test ignores write errors, so A alone fails it on
// the contents). ddmin's first candidate drops C: write 1 lands, write 2
// stays in its allocated block and cannot take ENOSPC, so B goes untaken
// while A still fails the run. -budget 3 (the original, that candidate,
// the final check) stops there with B in the best candidate.
func TestShrinkDropsUntaken(t *testing.T) {
	wasm := faultsFixture(t)
	const test = "TestIgnoresWriteErrors"
	_, out, rep := runExec(t, faultsDir, wasm, map[string]string{"MANGOSIM_FAULTS": "disk", "MANGOSIM_SEEDS": "1:12", "MANGOSIM_J": "4"}, "-test.run=^"+test+"$")
	tt := testByName(rep, test)
	if tt == nil || firstSeed(tt, clsFaultFail) == nil {
		t.Fatalf("no fault-fail seed of %s\n%s", test, out)
	}
	rec := firstSeed(tt, clsFaultFail)
	h, body, err := host.ReadTraceFile(readTraceBytes(t, rec.Trace), host.TraceForView)
	if err != nil || h.Plan == nil {
		t.Fatalf("%s: %v, plan %v", rec.Trace, err, h.Plan)
	}
	// The plan keeps the recorded plan's version with its arguments: a
	// version 4 plan carries MANGOSIM_FS, and versions 1 to 3 must not
	// (host.checkPlanFS).
	h.Plan = &host.Plan{Format: host.PlanFormat, Version: h.Plan.Version, Seed: h.Plan.Seed, Args: h.Plan.Args,
		Faults: []host.FaultEvent{
			{ID: 0, Kind: host.FDiskENOSPC, Nodes: []int{0}, Op: 3},
			{ID: 1, Kind: host.FDiskENOSPC, Nodes: []int{0}, Op: 4},
			{ID: 2, Kind: host.FDiskEIO, Nodes: []int{0}, Op: 5},
		}}
	trace := filepath.Join(t.TempDir(), "trace.txt")
	if err := os.WriteFile(trace, h.Marshal(body), 0o644); err != nil {
		t.Fatal(err)
	}
	var so, se bytes.Buffer
	shrunk := filepath.Join(t.TempDir(), "shrunk.json")
	rc := shrinkCmd([]string{"-exec", trace, "-o", shrunk, "-budget", "3", "-merge=false"}, &so, &se)
	msg := so.String() + se.String()
	// The precondition: the kept candidate's run left B untaken.
	if !strings.Contains(se.String(), "candidate: plan event 1 (disk-enospc at disk op 4) cannot be taken by that op under -fs posix") {
		t.Fatalf("the candidate without C did not leave B untaken (the fixture's op layout moved?): rc %d\n%s", rc, msg)
	}
	if rc != 0 || !strings.Contains(so.String(), ": 3 -> 1 faults in 3 runs") || !strings.Contains(so.String(), "mangosim shrink: replay: ") {
		t.Fatalf("mangosim shrink -exec -budget 3: rc %d, want 0, 3 -> 1 faults and a replay line\n%s", rc, msg)
	}
	b, err := os.ReadFile(shrunk)
	if err != nil {
		t.Fatal(err)
	}
	p, _, err := host.ParsePlan(b)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Faults) != 1 || p.Faults[0].Kind != host.FDiskEIO || p.Faults[0].Op != 5 || !strings.Contains(p.Note, "1 untaken event dropped") {
		t.Fatalf("written plan: %+v (note %q), want only A (disk-eio at op 5), B dropped", p.Faults, p.Note)
	}
	// The replay line's plan through mangosim exec: accepted, the same
	// fault-fail (not exit 2, re-record it).
	if rc, pr := replayPlan(t, faultsDir, wasm, shrunk, test); rc != 1 || pr.Class != clsFaultFail {
		t.Fatalf("replay of the shrunk plan: rc %d, %+v, want 1 (fault-fail)", rc, pr)
	}
}

// The shrink's final check fails closed (#894 r1 item 5): a run of the
// written plan that misses the key (by case too: the match is byte for byte),
// has no result, or holds an untaken disk-enospc event (which the replay
// line's mangosim exec refuses) fails it.
func TestShrinkFinalErr(t *testing.T) {
	ok := &host.Result{}
	untaken := &host.Result{PlanUntaken: []host.FaultEvent{{ID: 4, Kind: host.FDiskENOSPC, Op: 9}}}
	for _, c := range []struct {
		r         *host.Result
		got, want string
		frag      string // "" = passes
	}{
		{ok, "fail (x_test.go:3)", "fail (x_test.go:3)", ""},
		{ok, "pass", "fail (x_test.go:3)", `did NOT reproduce "fail (x_test.go:3)" on its final check (got "pass")`},
		// A key that differs only in case (its class, its file, its panic
		// text) is another failure, both ways.
		{ok, "FAIL (x_test.go:3)", "fail (x_test.go:3)", `did NOT reproduce "fail (x_test.go:3)" on its final check (got "FAIL (x_test.go:3)")`},
		{ok, "fail (x_test.go:3)", "FAIL (x_test.go:3)", `did NOT reproduce "FAIL (x_test.go:3)" on its final check (got "fail (x_test.go:3)")`},
		{ok, "fail (X_test.go:3)", "fail (x_test.go:3)", `did NOT reproduce "fail (x_test.go:3)" on its final check (got "fail (X_test.go:3)")`},
		{ok, "fail (x_test.go:3)", "fail (X_test.go:3)", `did NOT reproduce "fail (X_test.go:3)" on its final check (got "fail (x_test.go:3)")`},
		{ok, "fail (x_test.go:3; panic: EOF)", "fail (x_test.go:3; panic: eof)", `did NOT reproduce "fail (x_test.go:3; panic: eof)" on its final check (got "fail (x_test.go:3; panic: EOF)")`},
		{ok, "fail (x_test.go:3; panic: eof)", "fail (x_test.go:3; panic: EOF)", `did NOT reproduce "fail (x_test.go:3; panic: EOF)" on its final check (got "fail (x_test.go:3; panic: eof)")`},
		{nil, "fail (x_test.go:3)", "fail (x_test.go:3)", "did NOT reproduce"},
		{untaken, "fail (x_test.go:3)", "fail (x_test.go:3)", "did NOT pass its final check: plan event 4 (disk-enospc at disk op 9) cannot be taken"},
		{&host.Result{PlanUntaken: []host.FaultEvent{{ID: 2, Kind: host.FNetProbe, Op: 0}}}, "fail (x_test.go:3)", "fail (x_test.go:3)", "did NOT pass its final check: plan event 2 (net-probe at accept op 0) was not delivered"},
	} {
		got := shrinkFinalErr(c.r, c.got, c.want)
		if (c.frag == "") != (got == "") || !strings.Contains(got, c.frag) {
			t.Errorf("shrinkFinalErr(%v, %q, %q) = %q, want %q", c.r != nil, c.got, c.want, got, c.frag)
		}
	}
}

// dropUntaken removes exactly the disk-enospc events at the untaken ops:
// not another kind at the same op, not an enospc at another op.
func TestDropUntaken(t *testing.T) {
	p := &host.Plan{Faults: []host.FaultEvent{
		{ID: 0, Kind: host.FDiskENOSPC, Op: 3},
		{ID: 1, Kind: host.FDiskEIO, Op: 4},
		{ID: 2, Kind: host.FDiskENOSPC, Op: 4},
		{ID: 3, Kind: host.FDiskENOSPC, Op: 7},
		{ID: 4, Kind: host.FDiskENOSPC, Op: 9},
	}}
	if n := dropUntaken(p, nil); n != 0 || len(p.Faults) != 5 {
		t.Fatalf("no untaken events: dropped %d, left %d", n, len(p.Faults))
	}
	n := dropUntaken(p, []host.FaultEvent{{ID: 2, Kind: host.FDiskENOSPC, Op: 4}, {ID: -1, Kind: host.FDiskENOSPC, Op: 9}})
	var ids []int
	for _, f := range p.Faults {
		ids = append(ids, f.ID)
	}
	if n != 2 || fmt.Sprint(ids) != "[0 1 3]" {
		t.Fatalf("dropped %d, left %v, want 2 and [0 1 3]", n, ids)
	}
	// Kind isolation: untaken net-probe at op 0 drops net-probe op 0 only,
	// never disk-enospc at op 0 or net-probe at op 1.
	p2 := &host.Plan{Faults: []host.FaultEvent{
		{ID: 0, Kind: host.FDiskENOSPC, Op: 0},
		{ID: 1, Kind: host.FNetProbe, Op: 0},
		{ID: 2, Kind: host.FNetProbe, Op: 1},
	}}
	n2 := dropUntaken(p2, []host.FaultEvent{{ID: 1, Kind: host.FNetProbe, Op: 0}})
	var ids2 []int
	for _, f := range p2.Faults {
		ids2 = append(ids2, f.ID)
	}
	if n2 != 1 || fmt.Sprint(ids2) != "[0 2]" {
		t.Fatalf("net-probe dropUntaken: dropped %d, left %v, want 1 and [0 2]", n2, ids2)
	}
}

// writeShrunkPlan writes the best plan with its note (the trace, faults
// kept of the start's, runs; dropped untaken events; derived steps) and
// reads back the file it wrote. Each row's note is written out.
//
// The untaken map is read by the best plan's Marshal, byte for byte: a key
// that differs from it only in letter case (one letter, or every letter)
// is another plan's, and its events are not dropped. The plan's args (every
// recorded plan has them) are what give its Marshal an upper-case letter.
func TestWriteShrunkPlan(t *testing.T) {
	two := &host.Plan{Format: host.PlanFormat, Version: host.PlanVersion, Seed: 1, Args: []string{"MANGOSIM_FAULTS=disk"}, Faults: []host.FaultEvent{
		{ID: 0, Kind: host.FDiskEIO, Op: 4},
		{ID: 1, Kind: host.FDiskENOSPC, Op: 7},
	}}
	exact := string(two.Marshal())
	// oneLetter: exact with the case of its first letter changed, the least
	// difference there is that is letter case only.
	oneLetter := []byte(exact)
	for i, c := range oneLetter {
		if c >= 'a' && c <= 'z' {
			oneLetter[i] = c - 'a' + 'A'
			break
		}
	}
	upper, lower := strings.ToUpper(exact), strings.ToLower(exact)
	if string(oneLetter) == exact || upper == exact || lower == exact {
		t.Fatalf("the plan's Marshal has no letter to change case, so no key that differs only in case:\n%s", exact)
	}
	for _, r := range []struct {
		name    string
		key     string // the untaken map's key; "" = exact, the best plan's own Marshal
		derived []string
		untaken []host.FaultEvent
		faults  int
		note    string
	}{
		{"plain", "", nil, nil, 2, "shrunk from tr.txt: 2 of 5 faults, 9 runs"},
		{"untaken", "", nil, []host.FaultEvent{{Kind: host.FDiskENOSPC, Op: 7}}, 1, "shrunk from tr.txt: 1 of 5 faults, 9 runs; 1 untaken event dropped"},
		{"mixed untaken", "", nil, []host.FaultEvent{{Kind: host.FDiskEIO, Op: 4}, {Kind: host.FDiskENOSPC, Op: 7}}, 0, "shrunk from tr.txt: 0 of 5 faults, 9 runs; 2 untaken events dropped"},
		{"derived", "", []string{"merge 0+2"}, nil, 2, "shrunk from tr.txt: 2 of 5 faults, 9 runs; derived: merge 0+2"},
		// The untaken row's event, under a key that is exact but for letter
		// case: not the best plan's, so fault 1 stays and the note says none.
		{"case one letter", string(oneLetter), nil, []host.FaultEvent{{Kind: host.FDiskENOSPC, Op: 7}}, 2, "shrunk from tr.txt: 2 of 5 faults, 9 runs"},
		{"case upper", upper, nil, []host.FaultEvent{{Kind: host.FDiskENOSPC, Op: 7}}, 2, "shrunk from tr.txt: 2 of 5 faults, 9 runs"},
		{"case lower", lower, nil, []host.FaultEvent{{Kind: host.FDiskENOSPC, Op: 7}}, 2, "shrunk from tr.txt: 2 of 5 faults, 9 runs"},
	} {
		out := filepath.Join(t.TempDir(), "shrunk.json")
		res := &shrink.Result{Best: shrink.Candidate{Plan: two.Clone()}, Start: 5, Runs: 9, Derived: r.derived}
		key := r.key
		if key == "" {
			key = exact
		}
		untaken := map[string][]host.FaultEvent{key: r.untaken}
		best, back, note, err := writeShrunkPlan("tr.txt", out, res, untaken)
		if err != nil {
			t.Fatalf("%s: %v", r.name, err)
		}
		if best.Note != r.note || len(best.Faults) != r.faults || best.Derived != (r.derived != nil) {
			t.Errorf("%s: note %q, %d faults, derived %v; want %q, %d, %v", r.name, best.Note, len(best.Faults), best.Derived, r.note, r.faults, r.derived != nil)
		}
		if note != "" {
			t.Errorf("%s: a plan this host wrote reads back with the note %q", r.name, note)
		}
		if disk, _ := os.ReadFile(out); string(disk) != string(best.Marshal()) || string(back.Marshal()) != string(best.Marshal()) {
			t.Errorf("%s: file or read-back differs from the plan written", r.name)
		}
		if len(res.Best.Plan.Faults) != 2 {
			t.Fatalf("%s: the best candidate's plan was edited", r.name)
		}
	}
	if _, _, _, err := writeShrunkPlan("tr.txt", t.TempDir(), &shrink.Result{Best: shrink.Candidate{Plan: two.Clone()}}, nil); err == nil {
		t.Error("a directory as -o: no error")
	}
}

// writeShrunkOne runs writeShrunkPlan for a start of one fault whose best
// plan keeps none: the plan it would write has seed 1 and no fault.
func writeShrunkOne(out string) (best, back *host.Plan, err error) {
	res := &shrink.Result{Best: shrink.Candidate{Plan: &host.Plan{Format: host.PlanFormat, Version: host.PlanVersion, Seed: 1}}, Start: 1}
	best, back, _, err = writeShrunkPlan("tr.txt", out, res, nil)
	return best, back, err
}

// TestWriteShrunkPlanMode: the plan file written gets 0o644 less the umask, as
// os.WriteFile gives (ref, made beside it with 0o777, is the umask's answer),
// never a mode only its writer can read. The umask is read from ref, never
// set: it is process-wide (TestExportDirMode).
func TestWriteShrunkPlanMode(t *testing.T) {
	dir := t.TempDir()
	ref := filepath.Join(dir, "ref")
	if err := os.WriteFile(ref, nil, 0o777); err != nil {
		t.Fatal(err)
	}
	perm := func(p string) os.FileMode {
		t.Helper()
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		return fi.Mode().Perm()
	}
	want, bug := perm(ref)&0o644, perm(ref)&0o600
	if want == bug {
		t.Skipf("umask leaves 0o644 at %v, the mode of a 0o600 plan: no case tells them apart", want)
	}
	out := filepath.Join(dir, "shrunk.json")
	if _, _, err := writeShrunkOne(out); err != nil {
		t.Fatal(err)
	}
	if got := perm(out); got != want {
		t.Errorf("the written plan: mode %v, want %v (0o644 less the umask)", got, want)
	}
}

// TestWriteShrunkPlanWriteErr: -o names an old valid plan this process cannot
// write. writeShrunkPlan is an error: with none, its read-back hands the final
// run the old plan, and the replay line names a file that was never shrunk.
// The old plan is 0o444, so root skips the row: root writes a 0o444 file.
func TestWriteShrunkPlanWriteErr(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes a 0o444 file: no case")
	}
	out := filepath.Join(t.TempDir(), "shrunk.json")
	old := &host.Plan{Format: host.PlanFormat, Version: host.PlanVersion, Seed: 7}
	if err := os.WriteFile(out, old.Marshal(), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(out, 0o444); err != nil {
		t.Fatal(err)
	}
	// The case itself, checked where it is used: the write fails, and the
	// old plan still reads back whole and valid.
	if err := os.WriteFile(out, []byte("x"), 0o644); err == nil {
		t.Skipf("euid %d writes a 0o444 file: no case", os.Geteuid())
	}
	b, err := os.ReadFile(out)
	if p, _, perr := host.ParsePlan(b); err != nil || perr != nil || p.Seed != old.Seed {
		t.Fatalf("the old plan at %s no longer reads back whole and valid (read %v, parse %v): no case", out, err, perr)
	}
	_, back, err := writeShrunkOne(out)
	if err == nil {
		t.Fatalf("no error, though the write to %s failed: the final run would replay the old plan (read back is the old plan: %v)", out, back != nil && back.Seed == old.Seed)
	}
}

// TestWriteShrunkPlanOutUnderFile: -o is a path under a regular file
// (<file>/x), which no user can write, root included (the 0o444 file above
// skips for root). writeShrunkPlan returns the write's error and no plan
// (best and back nil: the final run has nothing to replay), and writes
// nothing: the file is as it was, and the directory holds it alone.
func TestWriteShrunkPlanOutUnderFile(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	before := []byte("a regular file\n")
	if err := os.WriteFile(file, before, 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(file, "shrunk.json")
	best, back, err := writeShrunkOne(out)
	if err == nil || !strings.Contains(err.Error(), "open "+out+": not a directory") {
		t.Fatalf("writeShrunkPlan to %s: err %v (best nil %v, back nil %v), want the write's error", out, err, best == nil, back == nil)
	}
	if best != nil || back != nil {
		t.Errorf("with the error: best nil %v, back nil %v; want true, true: no plan for the final run", best == nil, back == nil)
	}
	// Nothing was written: the directory holds the file alone, as it was.
	entries, err := os.ReadDir(dir)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if err != nil || len(entries) != 1 || entries[0].Name() != "file" {
		t.Fatalf("%s after the failed write: %v, %v; want the file alone", dir, names, err)
	}
	if b, err := os.ReadFile(file); err != nil || string(b) != string(before) {
		t.Errorf("%s after the failed write: %q, %v; want it as it was, %q", file, b, err, before)
	}
}

// TestShrinkExecOutUnwritable: shrink -exec with -o inside a directory this
// process cannot write to (TestWriteShrunkPlanWriteErr is the same refusal at
// writeShrunkPlan, on a 0o444 file). The shrunk plan's write fails, and the
// command exits 2 with that error alone, which names the path: no plan and no
// replay line, so no final run replays a stale plan or a missing file.
// TestShrinkExecBareFailKey is the control: the same fixture and command with
// a writable -o exits 0. Root writes into a 0o555 directory: the permission
// check does not apply, and the row skips.
func TestShrinkExecOutUnwritable(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes into a 0o555 directory: the permission check does not apply, no case")
	}
	rec := shrinkkeySeed(t)
	locked := filepath.Join(t.TempDir(), "locked")
	if err := os.Mkdir(locked, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(locked, 0o755) }) // last registered, so it runs before TempDir's removal
	out := filepath.Join(locked, "shrunk.json")
	// The case, checked where it is used: a user with CAP_DAC_OVERRIDE writes too.
	if err := os.WriteFile(out, nil, 0o644); err == nil {
		t.Skipf("euid %d writes into a 0o555 directory: the permission check does not apply, no case", os.Geteuid())
	}
	// -budget 2 runs the original only (TestShrinkExecBudgetNote's cut case).
	var so, se bytes.Buffer
	rc := shrinkCmd([]string{"-exec", rec.Trace, "-o", out, "-budget", "2", "-q"}, &so, &se)
	if want := "mangosim shrink: open " + out + ": permission denied\n"; rc != 2 || se.String() != want {
		t.Errorf("rc %d, stderr %q; want 2 and the write's error alone:\n%s", rc, se.String(), want)
	}
	if so.Len() != 0 {
		t.Errorf("stdout %q; want none: no plan, no replay line", so.String())
	}
	if _, err := os.Stat(out); err == nil {
		t.Errorf("a plan was written to %s", out)
	}
}

// TestShrinkExecOutUnderFile: shrink -exec with -o under a regular file
// (<file>/x), a path no user can write, root included (the 0o555 directory
// above skips for root). As there, the command exits 2 with the write's
// error alone, which names the path: no plan and no replay line, and the
// file is as it was. TestShrinkExecBareFailKey is the control.
func TestShrinkExecOutUnderFile(t *testing.T) {
	rec := shrinkkeySeed(t)
	file := filepath.Join(t.TempDir(), "file")
	before := []byte("a regular file\n")
	if err := os.WriteFile(file, before, 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(file, "shrunk.json")
	// -budget 2 runs the original only (TestShrinkExecBudgetNote's cut case).
	var so, se bytes.Buffer
	rc := shrinkCmd([]string{"-exec", rec.Trace, "-o", out, "-budget", "2", "-q"}, &so, &se)
	if want := "mangosim shrink: open " + out + ": not a directory\n"; rc != 2 || se.String() != want {
		t.Errorf("rc %d, stderr %q; want 2 and the write's error alone:\n%s", rc, se.String(), want)
	}
	if so.Len() != 0 {
		t.Errorf("stdout %q; want none: no plan, no replay line", so.String())
	}
	if b, err := os.ReadFile(file); err != nil || string(b) != string(before) {
		t.Errorf("%s after the refused shrink: %q, %v; want it as it was, %q", file, b, err, before)
	}
}

// An untaken net-halfopen event (host Result.PlanUntaken: a planned cut on a
// pre-SYN or prober's segment) is refused by mangosim exec with its own kind
// and reason, never the disk-enospc text (no disk op, no -fs, no ENOSPC
// rule); a kind with no rule gets the kind-neutral text; the shrink's final
// check fails on it; and dropUntaken drops it by kind and op: not a
// disk-enospc at the same op number (another count), not a net-halfopen at
// another op, not another kind at that op.
func TestPlanUntakenHalfOpen(t *testing.T) {
	r := &host.Result{PlanUntaken: []host.FaultEvent{{ID: 3, Kind: host.FNetHalfOpen, Op: 0, Nodes: []int{0}}}}
	want := "plan event 3 (net-halfopen at segment op 0) cannot be taken by that op: the segment is not on an established guest connection (sent before its SYN arrived, or a prober's); re-record the plan"
	if err := planUntakenErr(r); err == nil || err.Error() != want {
		t.Fatalf("net-halfopen untaken: got %v\nwant %s", err, want)
	}
	r.PlanUntaken[0].Kind = "net-other"
	want = "plan event 3 (net-other at op 0) cannot be taken by that op; re-record the plan"
	if err := planUntakenErr(r); err == nil || err.Error() != want {
		t.Fatalf("other kind untaken: got %v\nwant %s", err, want)
	}
	r.PlanUntaken[0].Kind = host.FNetHalfOpen
	if got := shrinkFinalErr(r, "fail (x_test.go:3)", "fail (x_test.go:3)"); !strings.HasPrefix(got, "did NOT pass its final check: plan event 3 (net-halfopen at segment op 0)") {
		t.Fatalf("shrinkFinalErr with an untaken net-halfopen: %q", got)
	}
	plan := func() *host.Plan {
		return &host.Plan{Faults: []host.FaultEvent{
			{ID: 0, Kind: host.FNetHalfOpen, Op: 0},
			{ID: 1, Kind: host.FDiskENOSPC, Op: 0},
			{ID: 2, Kind: host.FNetHalfOpen, Op: 2},
			{ID: 3, Kind: host.FNetDrop, Op: 0},
			{ID: 4, Kind: host.FDiskENOSPC, Op: 2},
		}}
	}
	for _, c := range []struct {
		ev   []host.FaultEvent
		n    int
		left string
	}{
		{[]host.FaultEvent{{Kind: host.FNetHalfOpen, Op: 0}}, 1, "[1 2 3 4]"},
		{[]host.FaultEvent{{Kind: host.FNetHalfOpen, Op: 2}}, 1, "[0 1 3 4]"},
		{[]host.FaultEvent{{Kind: host.FDiskENOSPC, Op: 0}, {Kind: host.FNetHalfOpen, Op: 2}}, 2, "[0 3 4]"},
		{[]host.FaultEvent{{Kind: host.FNetHalfOpen, Op: 0}, {Kind: host.FNetHalfOpen, Op: 2}}, 2, "[1 3 4]"},
	} {
		p := plan()
		n := dropUntaken(p, c.ev)
		var ids []int
		for _, f := range p.Faults {
			ids = append(ids, f.ID)
		}
		if n != c.n || fmt.Sprint(ids) != c.left {
			t.Errorf("dropUntaken(%v): dropped %d, left %v; want %d, %s", c.ev, n, ids, c.n, c.left)
		}
	}
}
