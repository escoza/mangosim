package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/host"
)

const faultsDir = "testdata/exec/faults"

var faultsWasm string

// faultsFixture builds the fault fixtures' test binary once.
func faultsFixture(t *testing.T) string {
	t.Helper()
	if faultsWasm == "" {
		dir, err := os.MkdirTemp("", "mangosim-faults")
		if err != nil {
			t.Fatal(err)
		}
		out := filepath.Join(dir, "faults.test.wasm")
		cmd := exec.Command("go", "test", "-c", "-o", out, ".")
		cmd.Dir = filepath.Join(testWd, faultsDir)
		cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm")
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("go test -c: %v\n%s", err, b)
		}
		faultsWasm = out
	}
	return faultsWasm
}

func testByName(rep *execReport, name string) *execTest {
	for i := range rep.Tests {
		if rep.Tests[i].Name == name {
			return &rep.Tests[i]
		}
	}
	return nil
}

func firstSeed(t *execTest, class string) *execRecord {
	for i := range t.Seeds {
		if t.Seeds[i].Class == class {
			return &t.Seeds[i]
		}
	}
	return nil
}

// replayPlan runs MANGOSIM_PLAN=plan for one test and returns its record.
func replayPlan(t *testing.T, wasm, plan, test string) (int, *execRecord) {
	t.Helper()
	rc, out, rep := runExec(t, faultsDir, wasm, map[string]string{"MANGOSIM_PLAN": plan}, "-test.run=^"+test+"$")
	tt := testByName(rep, test)
	if tt == nil || len(tt.Seeds) != 1 {
		t.Fatalf("MANGOSIM_PLAN=%s: no single record for %s\n%s", plan, test, out)
	}
	return rc, &tt.Seeds[0]
}

// TestExecFaultsDisk: a test that writes, fsyncs and reads back a file,
// under MANGOSIM_FAULTS=disk until a seed fails; the failure is fault-fail
// (its faults-off baseline passes), fault-surfaced, and replays identically
// from the trace and from its plan. A test that ignores its write errors is
// fault-fail but not fault-surfaced. init's disk I/O is never faulted.
func TestExecFaultsDisk(t *testing.T) {
	wasm := faultsFixture(t)
	run := "-test.run=^Test(WriteFsyncRead|IgnoresWriteErrors|NoIO)$"
	rc, out, rep := runExec(t, faultsDir, wasm, map[string]string{"MANGOSIM_FAULTS": "disk", "MANGOSIM_SEEDS": "1:12", "MANGOSIM_J": "4"}, run)
	if rc != 1 {
		t.Fatalf("exit %d, want 1 (fault-fail)\n%s", rc, out)
	}
	wf := testByName(rep, "TestWriteFsyncRead")
	if wf == nil || wf.Rollup != rollFaultFail || wf.Tag != tagFaultSurfaced {
		t.Fatalf("TestWriteFsyncRead: %+v, want fault-fail (fault-surfaced)\n%s", wf, out)
	}
	rec := firstSeed(wf, clsFaultFail)
	if rec.Baseline != clsPass || rec.FaultsInjected == 0 || !strings.Contains(rec.FaultKinds, "disk-") || rec.Tag != tagFaultSurfaced {
		t.Errorf("seed %d: %+v", rec.Seed, rec)
	}
	if !strings.Contains(out, fmt.Sprintf("failing seeds [%d", rec.Seed)) || !strings.Contains(out, "plan replay: ") || !strings.Contains(out, rec.FaultPlan) {
		t.Errorf("summary does not name the seed, the plan and the replay:\n%s", out)
	}
	// The trace shows the window opening, then the fault, then the failure.
	tr, err := os.ReadFile(rec.Trace)
	if err != nil {
		t.Fatal(err)
	}
	ia, ie, iff := bytes.Index(tr, []byte("sim   faults armed")), bytes.Index(tr, []byte("disk: E")), bytes.Index(tr, []byte("--- FAIL: TestWriteFsyncRead"))
	if ia < 0 || ie < ia || iff < ie {
		t.Errorf("trace order: armed %d, fault %d, FAIL %d", ia, ie, iff)
	}
	if ir := bytes.Index(tr, []byte("=== RUN   TestWriteFsyncRead")); ir < 0 || ir > ia {
		t.Errorf("faults armed before the test's === RUN line (%d, %d)", ir, ia)
	}
	// Replay from the trace: identical, the failure reproduced.
	var so, se bytes.Buffer
	if rc, _ := replayFile(rec.Trace, "", "", &so, &se); rc != 1 || !strings.Contains(so.String(), "identical trace "+rec.TraceSHA256) {
		t.Errorf("mangosim replay %s: rc %d\n%s%s", rec.Trace, rc, so.String(), se.String())
	}
	// Replay from the plan: the same trace hash and class.
	if rc, pr := replayPlan(t, wasm, rec.FaultPlan, "TestWriteFsyncRead"); rc != 1 || pr.Seed != rec.Seed || pr.TraceSHA256 != rec.TraceSHA256 || pr.Class != clsFaultFail {
		t.Errorf("MANGOSIM_PLAN replay: rc %d, %+v; want seed %d trace %s fault-fail", rc, pr, rec.Seed, rec.TraceSHA256)
	}
	checkPlanPickOK(t, wasm, rec)
	ig := testByName(rep, "TestIgnoresWriteErrors")
	if ig == nil || ig.Rollup != rollFaultFail || ig.Tag != "" {
		t.Errorf("TestIgnoresWriteErrors: %+v, want fault-fail, untagged", ig)
	} else if r := firstSeed(ig, clsFaultFail); r.Tag != "" {
		t.Errorf("TestIgnoresWriteErrors seed %d tagged %q", r.Seed, r.Tag)
	}
	// init does 400 disk ops in every run: they are outside the window.
	if no := testByName(rep, "TestNoIO"); no == nil || no.Rollup != rollStablePass {
		t.Errorf("TestNoIO: %+v, want stable-pass", no)
	} else {
		for _, s := range no.Seeds {
			if s.FaultsInjected != 0 {
				t.Errorf("TestNoIO seed %d: %d faults injected", s.Seed, s.FaultsInjected)
			}
		}
	}
	// Faults off: every test passes at the same seeds, exit 0.
	rc, out, rep = runExec(t, faultsDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:12", "MANGOSIM_J": "4"}, run)
	if rc != 0 {
		t.Errorf("MANGOSIM_FAULTS unset: exit %d, want 0\n%s", rc, out)
	}
	for _, tt := range rep.Tests {
		if tt.Rollup != rollStablePass {
			t.Errorf("faults off: %s %s", tt.Name, tt.Rollup)
		}
	}
}

// checkPlanPickOK (review 583 B2): rec's fault-fail plan with a disk-pick
// =ok on every disk op of the run (counted from the disk's creation, so
// this covers the armed ops) replays as a pass with no fault injected: the
// picks win over the plan's op faults. Before, the plan replaced every
// armed op's outcome and the picks did nothing (fault-fail again).
func checkPlanPickOK(t *testing.T, wasm string, rec *execRecord) {
	t.Helper()
	b, err := os.ReadFile(rec.FaultPlan)
	if err != nil {
		t.Fatal(err)
	}
	p, _, err := host.ParsePlan(b)
	if err != nil {
		t.Fatal(err)
	}
	for op := 0; op < 3000; op++ {
		e := host.DiskPick{Node: 0, Op: op}.Event()
		e.ID = len(p.Faults) // the recorded faults' ids are 0..n-1
		p.Faults = append(p.Faults, e)
	}
	file := filepath.Join(t.TempDir(), "pickok.json")
	if err := os.WriteFile(file, p.Marshal(), 0o644); err != nil {
		t.Fatal(err)
	}
	if rc, pr := replayPlan(t, wasm, file, "TestWriteFsyncRead"); rc != 0 || pr.Class != clsPass || pr.FaultsInjected != 0 {
		t.Errorf("plan %s plus disk-pick=ok on every op: rc %d, %+v; want pass with no fault injected", rec.FaultPlan, rc, pr)
	}
}

// TestExecFaultsNet: a TCP client and server over host sockets under
// MANGOSIM_FAULTS=net: a reset or loss fails it, the error is the test's own
// report (fault-surfaced), and faults off it passes.
func TestExecFaultsNet(t *testing.T) {
	wasm := faultsFixture(t)
	rc, out, rep := runExec(t, faultsDir, wasm, map[string]string{"MANGOSIM_FAULTS": "net", "MANGOSIM_SEEDS": "1:6", "MANGOSIM_J": "3"}, "-test.run=^TestTCPEcho$")
	if rc != 1 {
		t.Fatalf("exit %d, want 1\n%s", rc, out)
	}
	tt := testByName(rep, "TestTCPEcho")
	if tt == nil || tt.Rollup != rollFaultFail || tt.Tag != tagFaultSurfaced {
		t.Fatalf("TestTCPEcho: %+v\n%s", tt, out)
	}
	rec := firstSeed(tt, clsFaultFail)
	if !strings.Contains(rec.FaultKinds, "net-reset") && !strings.Contains(rec.FaultKinds, "net-loss") {
		t.Errorf("seed %d: faults %q, want a reset or a loss", rec.Seed, rec.FaultKinds)
	}
	var so, se bytes.Buffer
	if rc, _ := replayFile(rec.Trace, "", "", &so, &se); rc != 1 {
		t.Errorf("mangosim replay: rc %d\n%s%s", rc, so.String(), se.String())
	}
	if rc, out, _ := runExec(t, faultsDir, wasm, map[string]string{"MANGOSIM_FAULTS": "none", "MANGOSIM_SEEDS": "1:6", "MANGOSIM_J": "3"}, "-test.run=^TestTCPEcho$"); rc != 0 {
		t.Errorf("MANGOSIM_FAULTS=none: exit %d\n%s", rc, out)
	}
}

// TestExecFaultsNetVirtualLatency (followup #1106 r1): MANGOSIM_FAULTS=none
// arms nothing, so a mangosim exec loopback hop costs zero virtual time,
// unlike the built-in targets, whose default network is host.DefaultNet at
// 1-10 ms (docs/concepts.md, "Standard net on loopback only"). TestTCPEcho,
// the faults guest's loopback dial-and-echo, pins both sides from the
// report's virtual_ns: under none the whole echo, dial to last reply,
// finishes with the guest's virtual clock still at 0; under net the same
// echo has crossed armed segments, so it costs at least the profile's 1 ms
// minimum latency, whatever else the faults did to it.
func TestExecFaultsNetVirtualLatency(t *testing.T) {
	wasm := faultsFixture(t)
	run := "-test.run=^TestTCPEcho$"
	rc, out, rep := runExec(t, faultsDir, wasm, map[string]string{"MANGOSIM_FAULTS": "none", "MANGOSIM_SEEDS": "1:2", "MANGOSIM_J": "2"}, run)
	if rc != 0 {
		t.Fatalf("MANGOSIM_FAULTS=none: exit %d\n%s", rc, out)
	}
	tt := testByName(rep, "TestTCPEcho")
	if tt == nil || tt.Rollup != rollStablePass {
		t.Fatalf("MANGOSIM_FAULTS=none: %+v\n%s", tt, out)
	}
	// the virtual_ns loop below is vacuous on an empty or short seed list,
	// so pin that the report holds every seed the run asked for
	// (MANGOSIM_SEEDS=1:2), like the net branch does.
	if len(tt.Seeds) != 2 {
		t.Fatalf("MANGOSIM_FAULTS=none: %d seed records, want the 2 seeds the run asked for: %+v\n%s", len(tt.Seeds), tt, out)
	}
	for _, rec := range tt.Seeds {
		if rec.VirtualNS != 0 {
			t.Errorf("MANGOSIM_FAULTS=none seed %d: virtual_ns %d, want 0 (none arms nothing)", rec.Seed, rec.VirtualNS)
		}
	}
	rc, out, rep = runExec(t, faultsDir, wasm, map[string]string{"MANGOSIM_FAULTS": "net", "MANGOSIM_SEEDS": "1:2", "MANGOSIM_J": "2"}, run)
	if rc != 0 && rc != 1 {
		t.Fatalf("MANGOSIM_FAULTS=net: exit %d, want 0 or 1 (a reset may fail a seed)\n%s", rc, out)
	}
	tt = testByName(rep, "TestTCPEcho")
	if tt == nil || len(tt.Seeds) != 2 {
		t.Fatalf("MANGOSIM_FAULTS=net: %+v\n%s", tt, out)
	}
	for _, rec := range tt.Seeds {
		if rec.VirtualNS < int64(time.Millisecond) {
			t.Errorf("MANGOSIM_FAULTS=net seed %d: virtual_ns %d, want at least 1 ms (the echo crossed an armed segment)", rec.Seed, rec.VirtualNS)
		}
	}
}

// TestExecFaultsShrink: mangosim shrink -exec minimises a fault-fail plan
// (net drops that only delay, plus the reset that fails it) and the shrunk
// plan replays to the same failure.
func TestExecFaultsShrink(t *testing.T) {
	wasm := faultsFixture(t)
	_, out, rep := runExec(t, faultsDir, wasm, map[string]string{"MANGOSIM_FAULTS": "net", "MANGOSIM_SEEDS": "1:6", "MANGOSIM_J": "3"}, "-test.run=^TestTCPEcho$")
	tt := testByName(rep, "TestTCPEcho")
	var rec *execRecord
	for i := range tt.Seeds {
		if s := &tt.Seeds[i]; s.Class == clsFaultFail && s.FaultsInjected >= 2 {
			rec = s
			break
		}
	}
	if rec == nil {
		t.Fatalf("no fault-fail seed with 2+ faults\n%s", out)
	}
	shrunk := filepath.Join(t.TempDir(), "shrunk.json")
	var so, se bytes.Buffer
	if rc := shrinkCmd([]string{"-exec", rec.Trace, "-o", shrunk, "-budget", "40", "-q"}, &so, &se); rc != 0 {
		t.Fatalf("mangosim shrink -exec: rc %d\n%s%s", rc, so.String(), se.String())
	}
	b, err := os.ReadFile(shrunk)
	if err != nil {
		t.Fatal(err)
	}
	p, _, err := host.ParsePlan(b)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Faults) >= rec.FaultsInjected || len(p.Faults) == 0 {
		t.Errorf("shrunk to %d faults from %d:\n%s", len(p.Faults), rec.FaultsInjected, so.String())
	}
	if rc, pr := replayPlan(t, wasm, shrunk, "TestTCPEcho"); rc != 1 || pr.Class != clsFaultFail {
		t.Errorf("shrunk plan replay: rc %d, %+v", rc, pr)
	}
}

// TestExecFaultsDeterminism: the same seeds and profile give identical
// traces in separate mangosim processes.
func TestExecFaultsDeterminism(t *testing.T) {
	if testing.Short() {
		t.Skip("builds mangosim and runs it twice")
	}
	wasm := faultsFixture(t)
	bin := filepath.Join(t.TempDir(), "mangosim")
	if b, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, b)
	}
	hashes := func(profile string, run int) map[string]string {
		out := filepath.Join(t.TempDir(), fmt.Sprint("out", run))
		cmd := exec.Command(bin, "exec", wasm, "-test.run=^Test(WriteFsyncRead|TCPEcho)$")
		cmd.Dir = filepath.Join(testWd, faultsDir)
		cmd.Env = append(os.Environ(), "MANGOSIM_FAULTS="+profile, "MANGOSIM_SEEDS=1:6", "MANGOSIM_J=4", "MANGOSIM_OUT="+out)
		if b, err := cmd.CombinedOutput(); err != nil && cmd.ProcessState.ExitCode() != 1 {
			t.Fatalf("mangosim exec: %v\n%s", err, b)
		}
		var rep execReport
		rb, err := os.ReadFile(filepath.Join(execPkgOut(t, out, faultsDir), "report.json"))
		if err != nil {
			t.Fatal(err)
		}
		json.Unmarshal(rb, &rep)
		m := map[string]string{}
		for _, tt := range rep.Tests {
			for _, s := range tt.Seeds {
				m[fmt.Sprintf("%s/%d", tt.Name, s.Seed)] = s.Class + " " + s.FaultKinds + " " + s.TraceSHA256
			}
		}
		return m
	}
	for _, profile := range []string{"disk", "net", "all"} {
		a, b := hashes(profile, 1), hashes(profile, 2)
		if len(a) != 12 {
			t.Fatalf("%s: %d records, want 12", profile, len(a))
		}
		faulted := 0
		for k, v := range a {
			if b[k] != v {
				t.Errorf("%s %s: run 1 %q, run 2 %q", profile, k, v, b[k])
			}
			if strings.HasPrefix(v, clsFaultFail) {
				faulted++
			}
		}
		if faulted == 0 {
			t.Errorf("%s: no fault-fail at seeds 1:6", profile)
		}
	}
}

// TestExecFaultsOptions: bad fault options are runner errors (exit 2).
func TestExecFaultsOptions(t *testing.T) {
	wasm := faultsFixture(t)
	dir := t.TempDir()
	diskPlan := filepath.Join(dir, "disk.json")
	p := &host.Plan{Format: host.PlanFormat, Version: host.PlanVersion, Seed: 3, Args: []string{"MANGOSIM_FAULTS=disk"},
		Faults: []host.FaultEvent{{ID: 0, Kind: host.FDiskEIO, Nodes: []int{0}, Op: 1}}}
	os.WriteFile(diskPlan, p.Marshal(), 0o644)
	badKind := filepath.Join(dir, "bad.json")
	os.WriteFile(badKind, bytes.Replace(p.Marshal(), []byte(host.FDiskEIO), []byte("disk-bogus"), 1), 0o644)
	for _, c := range []struct {
		env  map[string]string
		want string
	}{
		{map[string]string{"MANGOSIM_FAULTS": "bogus"}, "MANGOSIM_PLAN"},
		{map[string]string{"MANGOSIM_PLAN": filepath.Join(dir, "missing.json")}, "missing.json"},
		{map[string]string{"MANGOSIM_PLAN": badKind}, "unknown kind"},
		{map[string]string{"MANGOSIM_PLAN": diskPlan, "MANGOSIM_FAULTS": "net"}, "recorded under disk"},
	} {
		_, err := execOptions(func(k string) string { return c.env[k] })
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%v: error %v, want %q", c.env, err, c.want)
		}
	}
	// A hand-written plan runs its seed only, with exactly its fault.
	rc, pr := replayPlan(t, wasm, diskPlan, "TestWriteFsyncRead")
	if pr.Seed != 3 || pr.FaultsInjected > 1 {
		t.Errorf("hand-written plan: rc %d %+v", rc, pr)
	}
}

func TestFaultSurfaced(t *testing.T) {
	eio := []host.FaultEvent{{Kind: host.FDiskEIO}}
	for _, c := range []struct {
		out  []string
		want bool
	}{
		{[]string{"=== RUN   TestA", "    a_test.go:9: fsync: sync /tmp/x: I/O error", "--- FAIL: TestA (0.00s)"}, true},
		{[]string{"=== RUN   TestA", "    a_test.go:9: fsync: I/O error", "    a_test.go:12: contents differ", "--- FAIL: TestA (0.00s)"}, false},
		{[]string{"=== RUN   TestA", "    a_test.go:9: I/O error", "panic: boom", "--- FAIL: TestA (0.00s)"}, false},
		{[]string{"=== RUN   TestA", "    a_test.go:9: write: No space left on device", "--- FAIL: TestA (0.00s)"}, false}, // ENOSPC was not injected
		// testify: the error is on indented continuation lines of the header.
		{[]string{"=== RUN   TestA", "    a_test.go:9: ", "        \tError Trace:\ta_test.go:9", "        \tError:      \tReceived unexpected error:", "        \t            \tinput/output error", "        \tTest:       \tTestA", "--- FAIL: TestA (0.00s)"}, true},
		{[]string{"=== RUN   TestA", "    a_test.go:9: ", "                Error Trace:    a_test.go:9", "                Error:          Received unexpected error:", "                                write term postings: write x.lidx: I/O error", "--- FAIL: TestA (0.00s)"}, true},
		// negatives: unrelated error text, a kind not injected, a panic, a later header, another test's output
		{[]string{"=== RUN   TestA", "    a_test.go:9: ", "        \tError:      \tReceived unexpected error:", "        \t            \tparse error: bad magic", "--- FAIL: TestA (0.00s)"}, false},
		{[]string{"=== RUN   TestA", "    a_test.go:9: ", "        \tError:      \tReceived unexpected error:", "        \t            \tno space left on device", "--- FAIL: TestA (0.00s)"}, false}, // ENOSPC was not injected
		{[]string{"=== RUN   TestA", "    a_test.go:9: ", "        \tError:      \tReceived unexpected error:", "        \t            \tinput/output error", "panic: boom", "--- FAIL: TestA (0.00s)"}, false},
		{[]string{"=== RUN   TestA", "    a_test.go:9: ", "        \tError:      \tReceived unexpected error:", "        \t            \tinput/output error", "    a_test.go:12: contents differ", "--- FAIL: TestA (0.00s)"}, false},
		{[]string{"=== RUN   TestA", "    a_test.go:9: ", "        \tError:      \tReceived unexpected error:", "        \t            \tparse error", "--- FAIL: TestA (0.00s)", "=== RUN   TestB", "        \t            \tinput/output error"}, false},
	} {
		if got := faultSurfaced("TestA", c.out, eio); got != c.want {
			t.Errorf("%q: %v, want %v", c.out, got, c.want)
		}
	}
	rs := func(cls ...string) []execRecord {
		var r []execRecord
		for i, c := range cls {
			r = append(r, execRecord{Seed: uint64(i + 1), Class: c})
		}
		return r
	}
	for _, c := range []struct {
		cls  []string
		want string
	}{
		{[]string{clsPass, clsFaultFail}, rollFaultFail},
		{[]string{clsFaultFail, clsFail}, rollFaultFail},
		{[]string{clsFaultFail, clsTimeout}, rollFaultFail},
		{[]string{clsFail, clsFail}, rollStableFail},
	} {
		if got, _ := rollup(rs(c.cls...)); got != c.want {
			t.Errorf("rollup(%v) = %s, want %s", c.cls, got, c.want)
		}
	}
}

// withProfile registers a test-only MANGOSIM_FAULTS profile.
func withProfile(t *testing.T, name string, p execProfile) {
	t.Helper()
	execProfiles[name] = p
	t.Cleanup(func() { delete(execProfiles, name) })
}

// planKinds returns the op faults of a faults.json as "kind@op" strings.
func planKinds(t *testing.T, file string) map[string]bool {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	p, _, err := host.ParsePlan(b)
	if err != nil {
		t.Fatal(err)
	}
	m := map[string]bool{}
	for _, f := range p.Faults {
		m[fmt.Sprintf("%s@%d", f.Kind, f.Op)] = true
	}
	return m
}

// TestExecFaultsPlanReplayCollision: one segment can draw a drop and a
// reset. Every recorded fault must replay: a plan keyed by op alone lost
// one of the two and the replay diverged. TestTCPEcho at raised drop and
// reset rates over seeds 1-10: each failing seed's MANGOSIM_PLAN replay gives
// the identical trace, and at least one seed has a drop and a reset on the
// same segment.
func TestExecFaultsPlanReplayCollision(t *testing.T) {
	wasm := faultsFixture(t)
	withProfile(t, "test-heavy-net", execProfile{Net: host.NetConfig{MinLat: time.Millisecond, MaxLat: 10 * time.Millisecond,
		DropProb: 0.5, RTO: 200 * time.Millisecond, ResetProb: 0.3}})
	_, out, rep := runExec(t, faultsDir, wasm, map[string]string{"MANGOSIM_FAULTS": "test-heavy-net", "MANGOSIM_SEEDS": "1:10", "MANGOSIM_J": "3"}, "-test.run=^TestTCPEcho$")
	tt := testByName(rep, "TestTCPEcho")
	if tt == nil || len(tt.Seeds) != 10 {
		t.Fatalf("no 10 records\n%s", out)
	}
	collided, replayed := 0, 0
	for _, rec := range tt.Seeds {
		if rec.FaultPlan == "" {
			continue
		}
		ops := planKinds(t, rec.FaultPlan)
		for k := range ops {
			kind, op, _ := strings.Cut(k, "@")
			if kind == host.FNetDrop && ops[host.FNetReset+"@"+op] {
				collided++
				break
			}
		}
		_, pr := replayPlan(t, wasm, rec.FaultPlan, "TestTCPEcho")
		replayed++
		if pr.TraceSHA256 != rec.TraceSHA256 || pr.FaultKinds != rec.FaultKinds {
			t.Errorf("seed %d: plan replay trace %s (%s), recorded %s (%s)", rec.Seed, pr.TraceSHA256, pr.FaultKinds, rec.TraceSHA256, rec.FaultKinds)
		}
	}
	if replayed == 0 || collided == 0 {
		t.Errorf("%d plans replayed, %d with a drop and a reset on one segment; want both > 0", replayed, collided)
	}
}

// TestExecFaultsWindowCloses: the fault window ends at the test's --- line,
// so TestMain's disk I/O after m.Run sees no injected error, even at an
// always-ENOSPC rate; and the window is real: inside it the same profile
// fails a test that writes.
func TestExecFaultsWindowCloses(t *testing.T) {
	wasm := faultsFixture(t)
	withProfile(t, "test-enospc", execProfile{Disk: disk.Mode{ENOSPCProb: 1}})
	rc, out, _ := runExec(t, faultsDir, wasm, map[string]string{"MANGOSIM_FAULTS": "test-enospc", "MANGOSIM_SEEDS": "1:3"}, "-test.run=^TestNoIO$")
	if rc != 0 {
		t.Errorf("exit %d, want 0 (teardown after the window)\n%s", rc, out)
	}
	rc, out, rep := runExec(t, faultsDir, wasm, map[string]string{"MANGOSIM_FAULTS": "test-enospc", "MANGOSIM_SEEDS": "1:2"}, "-test.run=^TestWriteFsyncRead$")
	if tt := testByName(rep, "TestWriteFsyncRead"); rc != 1 || tt == nil || tt.Rollup != rollFaultFail {
		t.Errorf("TestWriteFsyncRead: exit %d, %+v\n%s", rc, tt, out)
	}
}
