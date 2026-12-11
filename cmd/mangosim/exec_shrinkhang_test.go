package main

// mangosim shrink -exec on a hang under an injected fault (decision 0046): a
// virtual-time timeout is a deterministic class to shrink, and a wall timeout
// is refused by name. exec records such a run fault-fail, attributed to the
// faults (attribute); shrink re-runs the recorded trace itself and classifies
// the hang again.

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"go.escoza.com/mangosim/host"
)

const hangfaultDir = "testdata/exec/hangfault"

// hangfaultRec is the first seed of hangfault's TestHangOnFault that hangs
// under its faults (exec records it fault-fail with attribute's hang reason)
// under a plan of exactly 3 faults, and hangfaultWasm is the test binary it
// recorded; both are built and run once per process, in a directory the tests
// do not remove (the trace outlives each -count iteration).
var hangfaultRec *execRecord
var hangfaultWasm string

func hangfaultSeed(t *testing.T) (*execRecord, string) {
	t.Helper()
	if hangfaultRec != nil {
		return hangfaultRec, hangfaultWasm
	}
	dir, err := os.MkdirTemp("", "mangosim-hangfault")
	if err != nil {
		t.Fatal(err)
	}
	wasm := buildTestWasm(t, filepath.Join(testWd, hangfaultDir))
	keep := filepath.Join(dir, "pkg.test.wasm")
	if b, err := os.ReadFile(wasm); err != nil || os.WriteFile(keep, b, 0o755) != nil {
		t.Fatalf("copy %s: %v", wasm, err)
	}
	_, out, rep := runExec(t, hangfaultDir, keep, map[string]string{
		"MANGOSIM_FAULTS": "disk", "MANGOSIM_FAULT_RATE": "50", "MANGOSIM_SEEDS": "1:64",
		"MANGOSIM_J": "4", "MANGOSIM_TIMEOUT": "30s", "MANGOSIM_OUT": filepath.Join(dir, "out"),
	}, "-test.run=^TestHangOnFault$")
	tt := testByName(rep, "TestHangOnFault")
	if tt == nil {
		t.Fatalf("no TestHangOnFault record\n%s", out)
	}
	for i := range tt.Seeds {
		s := &tt.Seeds[i]
		// A hang under the faults is the faults' too (attribute,
		// exec_faults.go): its record is fault-fail as a failure's is, so the
		// reason's prefix is what selects the hang.
		if s.Class != clsFaultFail || !strings.HasPrefix(s.Reason, "hangs under faults (") || s.FaultPlan == "" {
			continue
		}
		b, err := os.ReadFile(s.FaultPlan)
		if err != nil {
			t.Fatal(err)
		}
		p, _, err := host.ParsePlan(b)
		if err != nil {
			t.Fatal(err)
		}
		if len(p.Faults) != 3 {
			continue
		}
		hangfaultRec, hangfaultWasm = s, keep
		return s, keep
	}
	t.Fatalf("no seed in 1:64 is fault-fail with a hang reason under a 3-fault plan\n%s", out)
	return nil, ""
}

// TestShrinkExecHang: a fault makes hangfault block on a channel, so exec
// records its run fault-fail, a virtual-time timeout attributed to the
// faults. shrink -exec re-runs the recorded trace under its plan, where the
// run is that virtual-time timeout again, keeps that class (key "timeout
// (virtual time)"), drops the plan's 3 faults to 1, and the shrunk plan
// replays through mangosim exec as the same hang, fault-fail again with the
// whole hang reason.
func TestShrinkExecHang(t *testing.T) {
	rec, wasm := hangfaultSeed(t)
	plan := filepath.Join(t.TempDir(), "s.json")
	var so, se bytes.Buffer
	rc := shrinkCmd([]string{"-exec", rec.Trace, "-o", plan, "-budget", "30"}, &so, &se)
	if rc != 0 || !strings.Contains(so.String(), `keeps "`+keyVirtTimeout+`" (trace `) {
		t.Fatalf("seed %d (%d faults, %s): shrink rc %d, want 0 keeping %q\nstdout:\n%s\nstderr:\n%s",
			rec.Seed, rec.FaultsInjected, rec.Reason, rc, keyVirtTimeout, so.String(), se.String())
	}
	b, err := os.ReadFile(plan)
	if err != nil {
		t.Fatal(err)
	}
	p, _, err := host.ParsePlan(b)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Faults) != 1 {
		t.Errorf("shrunk to %d faults, want 1", len(p.Faults))
	}
	rc, out, rep := runExec(t, hangfaultDir, wasm, map[string]string{"MANGOSIM_PLAN": plan}, "-test.run=^TestHangOnFault$")
	tt := testByName(rep, "TestHangOnFault")
	if rc != 1 || tt == nil || len(tt.Seeds) != 1 {
		t.Fatalf("replay of the shrunk plan: rc %d, %+v, want exit 1 and one record\n%s", rc, tt, out)
	}
	// The replay's record is what attribute makes of the hang (exec_faults.go):
	// fault-fail, the whole reason "hangs under faults (<kinds> injected):
	// <the faulted run's timeout reason>; passes with faults off at this
	// seed". One row per form it can take: the kinds are the plan's single
	// fault's (the disk profile's EIO or ENOSPC, either on a mkdir), and the
	// timeout reason is classify's -test.timeout one, because runExec's
	// -test.timeout=10m0s fires before the 1h default MANGOSIM_VIRTUAL_LIMIT.
	want := []string{
		"hangs under faults (1 disk-eio injected): -test.timeout fired in virtual time; passes with faults off at this seed",
		"hangs under faults (1 disk-enospc injected): -test.timeout fired in virtual time; passes with faults off at this seed",
	}
	got := tt.Seeds[0]
	if got.Class != clsFaultFail || !slices.Contains(want, got.Reason) {
		t.Fatalf("replay of the shrunk plan: class %s reason %q baseline %q tag %q, want %s and one of %q\n%s", got.Class, got.Reason, got.Baseline, got.Tag, clsFaultFail, want, out)
	}
}

// TestShrinkExecWallTimeoutRefused: the same recorded trace, its header's wall
// limit lowered to 1ns, re-runs as a wall timeout (load, not virtual time,
// decided it), which shrink -exec refuses with the message that names the
// cause and the fix. The trace is a real recorded one; only its timeout knob
// is edited, as TestExecReplayTimeout edits the same knob.
func TestShrinkExecWallTimeoutRefused(t *testing.T) {
	rec, _ := hangfaultSeed(t)
	raw, err := os.ReadFile(rec.Trace)
	if err != nil {
		t.Fatal(err)
	}
	h, body, err := host.ReadTraceFile(raw, host.TraceForRerun)
	if err != nil {
		t.Fatal(err)
	}
	h.Exec["timeout"] = "1ns"
	dir := t.TempDir()
	trace := filepath.Join(dir, "trace.txt")
	if err := os.WriteFile(trace, h.Marshal(body), 0o644); err != nil {
		t.Fatal(err)
	}
	var so, se bytes.Buffer
	rc := shrinkCmd([]string{"-exec", trace, "-o", filepath.Join(dir, "s.json")}, &so, &se)
	want := "mangosim shrink: " + trace + ": the run under its plan hit the wall timeout (1ns); " +
		"only a virtual-time hang is deterministic enough to shrink: raise MANGOSIM_TIMEOUT and run shrink again\n"
	if rc != 2 || se.String() != want {
		t.Fatalf("rc %d, stderr:\n%s\nwant 2 and:\n%s", rc, se.String(), want)
	}
	if so.Len() != 0 {
		t.Errorf("stdout %q; want none: no plan, no replay line", so.String())
	}
}
