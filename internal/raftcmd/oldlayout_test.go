package raftcmd

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.escoza.com/mangosim/host"
)

// raftsim -replay of a mangosim 0.1.x trace (stream layout 1, no streams
// key; cmd/mangosim/testdata/layout1/raft.txt, a committed recording) exits
// 2 with the layout message, before it reads the guest: the -wasm given does
// not exist, so a run that started would fail on it with another message.
func TestRaftsimRefusesOldLayout(t *testing.T) {
	trace := filepath.Join("..", "..", "cmd", "mangosim", "testdata", "layout1", "raft.txt")
	var so, se bytes.Buffer
	rc := Main([]string{"-wasm", filepath.Join(t.TempDir(), "none.wasm"), "-replay", trace}, &so, &se)
	const want = "recorded with random-stream layout 1 (mangosim 0.1.x)"
	if rc != 2 || !strings.Contains(se.String(), want) || so.Len() != 0 {
		t.Fatalf("rc=%d, want 2 with %q on stderr and nothing on stdout\nstdout:\n%s\nstderr:\n%s", rc, want, so.String(), se.String())
	}
}

// raftsim -plan prints host.PlanNoteV1 for a version 1 plan and no note for
// a version 2 one. The note comes before the guest is read; the run here
// stops at the missing guest. The sentence is pinned word for word as the
// user reads it: it names the plan's version, says what the run does, and
// says to replay the run from a record of it, not from the version 1 file
// (host.TestPlanNote holds the same sentence).
func TestRaftsimPlanV1Note(t *testing.T) {
	const note = "fault plan version 1 (mangosim 0.1.x): its faults apply as written with this release's message delays, so the run is not the 0.1.x one; to replay this run, replay a record of it (faults.json, the trace header), not this file"
	if host.PlanNoteV1 != note {
		t.Errorf("host.PlanNoteV1 = %q\n  want the sentence raftsim prints, pinned: %q", host.PlanNoteV1, note)
	}
	dir := t.TempDir()
	for _, v := range []string{"1", "2"} {
		p := filepath.Join(dir, "plan-v"+v+".json")
		if err := os.WriteFile(p, []byte(`{"format":"mangosim-fault-plan","version":`+v+`,"seed":1,"faults":[]}`), 0o644); err != nil {
			t.Fatal(err)
		}
		var so, se bytes.Buffer
		Main([]string{"-wasm", filepath.Join(dir, "none.wasm"), "-plan", p}, &so, &se)
		got := strings.Contains(se.String(), "warning: "+note)
		if got != (v == "1") {
			t.Fatalf("plan version %s: note printed %v, want %v\nstderr:\n%s", v, got, v == "1", se.String())
		}
	}
}

// raftsim -plan of a version 1 plan records the run as a version 2 plan, in
// -faultsout and in the trace header (recordPlan, host.RecordVersion): the
// run is this release's, so the record replays it to the same trace body and
// prints no 0.1.x note on that replay, where a version 1 record replays it
// too but prints PlanNoteV1 about a record this release wrote. The version 1
// file itself prints the note (TestRaftsimPlanV1Note), as it did. A run
// with no plan writes a host.PlanVersion file and a header with no plan:
// the writer's nil path.
func TestRaftsimPlanV1Record(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the raft guest")
	}
	dir := t.TempDir()
	wasm := goBuild(t, dir, "raft.wasm", "./raftguest", true)
	run := func(args ...string) (int, string, string) {
		var so, se bytes.Buffer
		rc := Main(append([]string{"-wasm", wasm}, args...), &so, &se)
		return rc, so.String(), se.String()
	}
	// hash is the trace_sha256 a run's stdout line names.
	hash := func(t *testing.T, out string) string {
		t.Helper()
		for _, f := range strings.Fields(out) {
			if h, ok := strings.CutPrefix(f, "trace_sha256="); ok {
				return h
			}
		}
		t.Fatalf("no trace_sha256 in the run's output:\n%s", out)
		return ""
	}
	plan := filepath.Join(dir, "v1.json")
	if err := os.WriteFile(plan, []byte(`{"format":"mangosim-fault-plan","version":1,"seed":1,"faults":[{"id":0,"at":"1.5s","kind":"kill","nodes":[1],"dur":"200ms"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	fo, tr := filepath.Join(dir, "faults.json"), filepath.Join(dir, "trace.txt")
	rc0, out, se := run("-plan", plan, "-faultsout", fo, "-trace", tr)
	if (rc0 != 0 && rc0 != 1) || !strings.Contains(se, "warning: "+string(host.PlanNoteV1)) {
		t.Fatalf("-plan of the version 1 file: rc %d\nstdout:\n%sstderr:\n%s", rc0, out, se)
	}
	want := hash(t, out)
	// The record is a version 2 plan, in the file and in the header.
	b, err := os.ReadFile(fo)
	if err != nil {
		t.Fatal(err)
	}
	if p, _, err := host.ParsePlan(b); err != nil {
		t.Fatalf("-faultsout of the version 1 plan run: %v\n%s", err, b)
	} else if p.Version != 2 || len(p.Faults) != 1 {
		t.Errorf("-faultsout of the version 1 plan run: version %d, %d faults; want version 2 (this release's record), the kill kept\n%s", p.Version, len(p.Faults), b)
	}
	tb, err := os.ReadFile(tr)
	if err != nil {
		t.Fatal(err)
	}
	if h, _, err := host.ReadTraceFile(tb, host.TraceForView); err != nil {
		t.Fatalf("%s: %v", tr, err)
	} else if h.Plan == nil || h.Plan.Version != 2 || len(h.Plan.Faults) != 1 {
		t.Errorf("%s: header plan %+v; want version 2 with the kill kept", tr, h.Plan)
	}
	// The record replays the run: from the trace, and from the plan file,
	// with the run's own exit code (0 clean, 1 a reproduced violation) and
	// no note either time.
	if rc, out, se := run("-replay", tr); rc != rc0 || !strings.Contains(out, "replay: trace identical to "+tr) || strings.Contains(se, "warning:") {
		t.Errorf("-replay of the record: rc %d, want %d\nstdout:\n%sstderr:\n%s", rc, rc0, out, se)
	}
	tr2 := filepath.Join(dir, "trace2.txt")
	rc2, out2, se2 := run("-plan", fo, "-trace", tr2)
	if (rc2 != 0 && rc2 != 1) || hash(t, out2) != want || strings.Contains(se2, "warning:") {
		t.Errorf("-plan of the record: rc %d\nstdout:\n%sstderr:\n%s\nwant trace %s and no note", rc2, out2, se2, want)
	}
	// A run with no plan goes through the same writer with nil (the header)
	// and with the fresh plan (-faultsout): the header carries no plan, the
	// file is host.PlanVersion. This is the nil guard's row: without it every
	// plain -trace run dereferences nil at the header.
	fo3, tr3 := filepath.Join(dir, "fresh.json"), filepath.Join(dir, "fresh.txt")
	if rc, out, se := run("-seed", "1", "-faultsout", fo3, "-trace", tr3); (rc != 0 && rc != 1) || strings.Contains(se, "warning:") {
		t.Fatalf("-faultsout of a run with no plan: rc %d\nstdout:\n%sstderr:\n%s", rc, out, se)
	} else if b, err := os.ReadFile(fo3); err != nil {
		t.Fatal(err)
	} else if p, _, err := host.ParsePlan(b); err != nil {
		t.Fatalf("%s: %v\n%s", fo3, err, b)
	} else if p.Version != host.PlanVersion {
		t.Errorf("-faultsout of a run with no plan: version %d; want %d", p.Version, host.PlanVersion)
	}
	if tb, err := os.ReadFile(tr3); err != nil {
		t.Fatal(err)
	} else if h, _, err := host.ReadTraceFile(tb, host.TraceForView); err != nil || h.Plan != nil {
		t.Errorf("%s: %v, header plan %+v; want none (no plan ran)", tr3, err, h.Plan)
	}
}
