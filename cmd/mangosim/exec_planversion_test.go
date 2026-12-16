package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"go.escoza.com/mangosim/host"
)

// TestExecPlanV2KeepsSYNDrop: the plan version reaches the host through
// MANGOSIM_PLAN (planArm). A seed of TestTCPEcho under the net profile whose
// SYN the profile drops records a syn-drop (faults_injected counts it). The
// plan a host before syn-drop wrote for that seed is its plan without the
// syn-drop events, as a version 2 plan, and replays with the SYN dropped as
// the seed drew it: the same trace body and class as the seed's run. The same
// faults as a version 3 plan decide no SYN drop, and give another trace; the
// recorded version 3 plan replays the seed (replayIdentical). A run records
// the plan it replayed at host.RecordVersion (opPlan): the version 2 replay
// and the version 1 replay both write version 2 records, which replay
// identically (the version 1 record would print the 0.1.x note about a
// record this release wrote, and a version 3 record would decide the SYN
// drop), and shrink -exec of either writes a version 2 plan; the recorded
// plan's own replay writes the version a run with no plan writes (version 4,
// naming posix for this non-crash binary).
func TestExecPlanV2KeepsSYNDrop(t *testing.T) {
	wasm := faultsFixture(t)
	const test = "TestTCPEcho"
	args := []string{"MANGOSIM_FAULTS=net", "MANGOSIM_FAULT_RATE=10"}
	env := map[string]string{"MANGOSIM_FAULTS": "net", "MANGOSIM_FAULT_RATE": "10", "MANGOSIM_SEEDS": "1:12", "MANGOSIM_J": "3"}
	_, out, rep := runExec(t, faultsDir, wasm, env, "-test.run=^"+test+"$")
	tt := testByName(rep, test)
	var rec *execRecord
	for i := range tt.Seeds {
		if s := &tt.Seeds[i]; strings.Contains(s.FaultKinds, " syn-drop") && s.FaultPlan != "" { // "<count> <kind>, ..."
			rec = s
			break
		}
	}
	if rec == nil {
		t.Fatalf("no failing seed of 1:12 injects a syn-drop under the net profile at rate 10:\n%s", out)
	}
	replayIdentical(t, faultsDir, wasm, rec, test)
	recorded := recordVersion(t, rec, host.FSPlanVersion) // a run with no plan writes this host's version, naming its profile
	if !slices.Contains(recorded.Args, execFSEnv+"=posix") {
		t.Errorf("the recorded plan of seed %d does not name the posix profile it ran under: %v", rec.Seed, recorded.Args)
	}
	if !slices.ContainsFunc(recorded.Faults, func(e host.FaultEvent) bool { return e.Kind == host.FSYNDrop }) {
		t.Errorf("the recorded plan of seed %d holds no syn-drop: %+v", rec.Seed, recorded.Faults)
	}
	var data []host.FaultEvent // the recorded faults a version 2 plan can hold: no syn-drop or fin-drop
	for _, e := range recorded.Faults {
		if e.Kind != host.FSYNDrop && e.Kind != host.FFINDrop {
			data = append(data, e)
		}
	}
	plan := func(version int) string {
		p := &host.Plan{Format: host.PlanFormat, Version: version, Target: "exec:" + test, Seed: rec.Seed, Args: args, Faults: data}
		file := filepath.Join(t.TempDir(), fmt.Sprintf("v%d.json", version))
		if err := os.WriteFile(file, p.Marshal(), 0o644); err != nil {
			t.Fatal(err)
		}
		return file
	}
	_, v2 := replayPlan(t, faultsDir, wasm, plan(2), test)
	if v2.TraceSHA256 != rec.TraceSHA256 || v2.Class != rec.Class {
		t.Errorf("the recorded faults as a version 2 plan: trace %s class %s, %d faults; want the seed run's %s %s (the SYN drops as drawn)", v2.TraceSHA256, v2.Class, v2.FaultsInjected, rec.TraceSHA256, rec.Class)
	}
	// The version 2 replay's own record is a version 2 plan (faults.json and
	// the trace header's), so it replays that run, and so does a shrink of
	// it: a version 3 record would decide "no SYN drop".
	recordVersion(t, v2, 2)
	replayIdentical(t, faultsDir, wasm, v2, test)
	shrinkWritesVersion(t, v2, 2)
	// A version 1 plan the same way: the same run (the SYN drops as drawn),
	// and its record at host.RecordVersion, version 2, so it replays that
	// run with no 0.1.x note on its own replay (replayIdentical); a version 1
	// record replays the run too, but prints PlanNoteV1 about a record this
	// release wrote, and a version 3 record would decide the SYN drop.
	_, v1 := replayPlan(t, faultsDir, wasm, plan(1), test)
	if v1.TraceSHA256 != rec.TraceSHA256 || v1.Class != rec.Class {
		t.Errorf("the recorded faults as a version 1 plan: trace %s class %s, %d faults; want the seed run's %s %s (the SYN drops as drawn)", v1.TraceSHA256, v1.Class, v1.FaultsInjected, rec.TraceSHA256, rec.Class)
	}
	recordVersion(t, v1, 2)
	replayIdentical(t, faultsDir, wasm, v1, test)
	shrinkWritesVersion(t, v1, 2)
	// The recorded plan's replay writes the same version, naming the profile
	// again; the same faults as a version 3 plan (no profile: a release
	// before the ext4 default wrote it) run on posix too and decide no SYN
	// drop.
	_, r3 := replayPlan(t, faultsDir, wasm, rec.FaultPlan, test)
	recordVersion(t, r3, host.FSPlanVersion)
	_, v3 := replayPlan(t, faultsDir, wasm, plan(3), test)
	if v3.TraceSHA256 == rec.TraceSHA256 || v3.FaultsInjected != len(data) {
		t.Errorf("the same faults as a version 3 plan: trace %s, %d faults; want the SYN kept (another trace) and %d faults", v3.TraceSHA256, v3.FaultsInjected, len(data))
	}
}

// recordVersion checks that a record's faults.json and its trace header's
// plan are version want, and returns the faults.json plan.
func recordVersion(t *testing.T, rec *execRecord, want int) *host.Plan {
	t.Helper()
	if rec.Trace == "" || rec.FaultPlan == "" {
		t.Fatalf("seed %d class %s: no trace/plan written: %+v", rec.Seed, rec.Class, rec)
	}
	b, err := os.ReadFile(rec.FaultPlan)
	if err != nil {
		t.Fatal(err)
	}
	p, _, err := host.ParsePlan(b)
	if err != nil || p.Version != want {
		t.Fatalf("%s: %v, version %d; want %d", rec.FaultPlan, err, p.Version, want)
	}
	h, _, err := host.ReadTraceFile(readTraceBytes(t, rec.Trace), host.TraceForView)
	if err != nil || h.Plan == nil || h.Plan.Version != want {
		t.Fatalf("%s: %v, header plan %+v; want version %d", rec.Trace, err, h.Plan, want)
	}
	return p
}

// shrinkWritesVersion runs mangosim shrink -exec on rec's trace and checks
// that the plan it writes is version want: the shrink starts from the
// record's header plan and keeps its version.
func shrinkWritesVersion(t *testing.T, rec *execRecord, want int) {
	t.Helper()
	shrunk := filepath.Join(t.TempDir(), "shrunk.json")
	var so, se bytes.Buffer
	if rc := shrinkCmd([]string{"-exec", rec.Trace, "-o", shrunk, "-budget", "8", "-q"}, &so, &se); rc != 0 {
		t.Fatalf("mangosim shrink -exec %s: rc %d\n%s%s", rec.Trace, rc, so.String(), se.String())
	}
	if b, err := os.ReadFile(shrunk); err != nil {
		t.Error(err)
	} else if p, _, err := host.ParsePlan(b); err != nil || p.Version != want {
		t.Errorf("shrink -exec of %s: %v, plan %+v; want version %d", rec.Trace, err, p, want)
	}
}
