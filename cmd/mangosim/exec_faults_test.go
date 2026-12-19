package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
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

// replayPlan runs MANGOSIM_PLAN=plan for one test in the fixture package dir
// (the same one the plan was recorded in: the trace hash covers the exec
// context, so a plan recorded under diskeio replays only there) and returns
// its record.
func replayPlan(t *testing.T, dir, wasm, plan, test string) (int, *execRecord) {
	t.Helper()
	rc, out, rep := runExec(t, dir, wasm, map[string]string{"MANGOSIM_PLAN": plan}, "-test.run=^"+test+"$")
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
	// The summary folds the test into its one fault-surfaced line (it has no
	// row: TestExecFaultSurfacedCollapse reads the line); the untagged
	// TestIgnoresWriteErrors below keeps its row, with its plan and replay.
	if n := len(regexp.MustCompile(`(?m)^mangosim exec:   fault-surfaced: 1 tests failed only on an injected error their own check reported \([^)]*\); list: `).FindAllString(out, -1)); n != 1 || strings.Contains(out, "TestWriteFsyncRead failing seeds") {
		t.Errorf("summary does not fold TestWriteFsyncRead into one fault-surfaced line:\n%s", out)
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
	if rc, pr := replayPlan(t, faultsDir, wasm, rec.FaultPlan, "TestWriteFsyncRead"); rc != 1 || pr.Seed != rec.Seed || pr.TraceSHA256 != rec.TraceSHA256 || pr.Class != clsFaultFail {
		t.Errorf("MANGOSIM_PLAN replay: rc %d, %+v; want seed %d trace %s fault-fail", rc, pr, rec.Seed, rec.TraceSHA256)
	}
	checkPlanPickOK(t, wasm, rec)
	ig := testByName(rep, "TestIgnoresWriteErrors")
	if ig == nil || ig.Rollup != rollFaultFail || ig.Tag != "" {
		t.Errorf("TestIgnoresWriteErrors: %+v, want fault-fail, untagged", ig)
	} else if r := firstSeed(ig, clsFaultFail); r.Tag != "" {
		t.Errorf("TestIgnoresWriteErrors seed %d tagged %q", r.Seed, r.Tag)
	} else if !strings.Contains(out, "TestIgnoresWriteErrors failing seeds ["+fmt.Sprint(r.Seed)) || !strings.Contains(out, "plan replay: ") || !strings.Contains(out, "fault plan "+shellQuote(r.FaultPlan)) {
		t.Errorf("summary does not give the untagged test its row with the seed, the plan and the replay:\n%s", out)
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
	if rc, pr := replayPlan(t, faultsDir, wasm, file, "TestWriteFsyncRead"); rc != 0 || pr.Class != clsPass || pr.FaultsInjected != 0 {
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
// Both runs turn the disk-call latencies off (MANGOSIM_WRITE_LAT,
// MANGOSIM_OP_LAT): the defaults charge the fixture's init() (100 creates
// and 100 4 KiB writes came to 994049 ns at seed 2), which is not the hop
// this test pins, and on the net side they would meet the 1 ms floor
// without any armed segment.
func TestExecFaultsNetVirtualLatency(t *testing.T) {
	wasm := faultsFixture(t)
	run := "-test.run=^TestTCPEcho$"
	rc, out, rep := runExec(t, faultsDir, wasm, map[string]string{"MANGOSIM_FAULTS": "none", "MANGOSIM_SEEDS": "1:2", "MANGOSIM_J": "2",
		"MANGOSIM_WRITE_LAT": "0", "MANGOSIM_OP_LAT": "0"}, run)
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
	rc, out, rep = runExec(t, faultsDir, wasm, map[string]string{"MANGOSIM_FAULTS": "net", "MANGOSIM_SEEDS": "1:2", "MANGOSIM_J": "2",
		"MANGOSIM_WRITE_LAT": "0", "MANGOSIM_OP_LAT": "0"}, run)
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
	if rc, pr := replayPlan(t, faultsDir, wasm, shrunk, "TestTCPEcho"); rc != 1 || pr.Class != clsFaultFail {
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
	rc, pr := replayPlan(t, faultsDir, wasm, diskPlan, "TestWriteFsyncRead")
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
		// Every error block of the test must name an injected error, not only
		// the first or the last one printed: a block that failed on the test's
		// own data check leaves the seed untagged in either order.
		{[]string{"=== RUN   TestA", "    x_test.go:10: contents differ: got \"a\" want \"b\"", "    x_test.go:12: close: write /tmp/f: input/output error", "--- FAIL: TestA (0.00s)"}, false},
		{[]string{"=== RUN   TestA", "    x_test.go:12: close: write /tmp/f: input/output error", "    x_test.go:10: contents differ: got \"a\" want \"b\"", "--- FAIL: TestA (0.00s)"}, false},
		// Subtests are the test's error blocks too: a mismatch in one and an
		// injected error in another is untagged; injected errors in both are
		// tagged.
		{[]string{"=== RUN   TestA", "=== RUN   TestA/sub1", "    x_test.go:10: contents differ: got \"a\" want \"b\"", "--- FAIL: TestA/sub1 (0.00s)", "=== RUN   TestA/sub2", "    x_test.go:12: close: write /tmp/f: input/output error", "--- FAIL: TestA/sub2 (0.00s)", "--- FAIL: TestA (0.00s)"}, false},
		{[]string{"=== RUN   TestA", "=== RUN   TestA/sub1", "    x_test.go:12: close: write /tmp/f: input/output error", "--- FAIL: TestA/sub1 (0.00s)", "=== RUN   TestA/sub2", "    x_test.go:14: read /tmp/f: input/output error", "--- FAIL: TestA/sub2 (0.00s)", "--- FAIL: TestA (0.00s)"}, true},
		// The plain rule reads a ^V in front of a line as no indent: a
		// ^V-prefixed header is still a header, a ^V-prefixed unindented line
		// still none, and a ^V-prefixed 8-space line still a continuation.
		{[]string{"=== RUN   TestA", "\x16    x_test.go:12: close: input/output error", "--- FAIL: TestA (0.00s)"}, true},
		{[]string{"=== RUN   TestA", "\x16x_test.go:12: close: input/output error", "--- FAIL: TestA (0.00s)"}, false},
		{[]string{"=== RUN   TestA", "    x_test.go:10: contents differ", "\x16        store: flush: input/output error", "--- FAIL: TestA (0.00s)"}, true},
	} {
		if got := faultSurfaced("TestA", c.out, errBlocks{rule: rulePlain}, eio); got != c.want {
			t.Errorf("%q: %v, want %v", c.out, got, c.want)
		}
		if faultSurfaced("TestA", c.out, errBlocks{}, eio) {
			t.Errorf("%q: tagged under ruleUnread", c.out)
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

// TestExitFaultSurfacedBlocks runs the tag through the real path, classify
// (readErrBlocks) -> attribute (faultSurfaced) -> rollTest -> execExit, over
// the shapes an error block can take in a test's output, under both rules.
// Each row is the output as a guest whose testing marks errors writes it
// under -test.v=test2json (^V frames, ^O..^N around each t.Error and t.Fatal
// message); the plain rule's run is the same lines with the marks removed,
// as a Go 1.25 or 1.26 guest prints them under -test.v=true. The expected
// values come from one rule: a fault-fail seed is tagged iff the test's
// output has at least one error block, every block of every -test.count
// iteration names an injected error (EIO here), and every iteration that
// failed has a block, an iteration the run ended inside (own === RUN, no
// own verdict frame: log.Fatal, os.Exit) counting as a failed one with
// none, and then, with MANGOSIM_FAULT_SURFACED_OK set, it exits
// 0; an untagged one exits 1 with or without the excuse. Under ruleMarks a
// block is a marked span and nothing else; under rulePlain it is a header
// indented by four spaces or more and its deeper lines.
func TestExitFaultSurfacedBlocks(t *testing.T) {
	v := func(l string) string { return execVerdictMarker + l }              // a testing frame
	e := func(l string) string { return execErrorMarker + l + errEndMarker } // a one-line t.Error message
	run, fail, pass, skip := v("=== RUN   TestA"), v("--- FAIL: TestA (0.00s)"), v("--- PASS: TestA (0.00s)"), v("--- SKIP: TestA (0.00s)")
	logFatal := "2026/12/05 11:13:14 contents differ: got a want b" // std log.Fatal's line; the process exits with no frame
	mismatch := "    x_test.go:10: contents differ: got \"a\" want \"b\""
	eioLine := "    x_test.go:12: close: write /tmp/f: input/output error"
	guestEIO := "store: flush: input/output error"
	logEIO := "2026/12/05 10:00:00 wal.go:88: sync: input/output error" // std log, LstdFlags|Lshortfile
	joined := "progress 3/10" + e(mismatch)
	sub := func(n string) string { return v("=== RUN   TestA/" + n) }
	subFail := func(n string) string { return v("--- FAIL: TestA/" + n + " (0.00s)") }
	for _, c := range []struct {
		name  string
		raw   []string // the guest's lines as written; the run exits 1
		marks bool     // tagged under ruleMarks
		plain bool     // tagged under rulePlain (the same lines, marks removed)
	}{
		// plain blocks
		{"the injected error only", []string{run, e(eioLine), fail}, true, true},
		{"a data block only", []string{run, e(mismatch), fail}, false, false},
		{"data block, then the injected error", []string{run, e(mismatch), e(eioLine), fail}, false, false},
		{"the injected error, then a data block", []string{run, e(eioLine), e(mismatch), fail}, false, false},
		{"two injected errors", []string{run, e(eioLine), e("    x_test.go:14: read /tmp/f: input/output error"), fail}, true, true},
		// joined: guest output without a newline, then the test's error
		{"joined data block, then the injected error", []string{run, joined, e(eioLine), fail}, false, false},
		{"the injected error, then a joined data block", []string{run, e(eioLine), joined, fail}, false, false},
		{"a joined data block only", []string{run, joined, fail}, false, false},
		{"a joined injected error only", []string{run, "progress 3/10" + e("    x_test.go:12: close: input/output error"), fail}, true, true},
		{"guest text naming the error before a joined data block", []string{run, "flush: input/output error" + e("    x_test.go:10: contents differ"), fail}, false, false},
		{"a joined data block with a 4-space guest line after it", []string{run, joined, "    " + guestEIO, fail}, false, false},
		{"a joined data block, a testing continuation naming the error", []string{run, "progress 3/10" + execErrorMarker + mismatch, "        " + guestEIO + errEndMarker, fail}, true, true},
		// continuation lines
		{"data header, a tab-indented guest line naming the error", []string{run, e(mismatch), "\t" + guestEIO, fail}, false, false},
		{"data header, a guest line indented like the header", []string{run, e(mismatch), "    " + guestEIO, fail}, false, false},
		{"data header, a guest line at 5 spaces naming the error", []string{run, e(mismatch), "     " + guestEIO, fail}, false, false},
		{"data header, a guest line at 7 spaces naming the error", []string{run, e(mismatch), "       " + guestEIO, fail}, false, false},
		{"data header, an unindented guest line naming the error", []string{run, e(mismatch), guestEIO, fail}, false, false},
		{"the injected error, then an unindented guest line", []string{run, e(eioLine), guestEIO, fail}, true, true},
		{"a message's second line (8 spaces) names the error", []string{run, execErrorMarker + "    x_test.go:10: contents differ", "        " + guestEIO + errEndMarker, fail}, true, true},
		{"data header, then a deeper-indented header naming the error", []string{run, e(mismatch), e("        x_test.go:14: read /tmp/f: input/output error"), fail}, false, false},
		{"testify: the error on indented lines", []string{run, execErrorMarker + "    x_test.go:9: ", "        \tError:      \tReceived unexpected error:", "        \t            \tinput/output error", "        \tTest:       \tTestA" + errEndMarker, fail}, true, true},
		{"testify data block, then an unindented line naming the error", []string{run, execErrorMarker + "    x_test.go:9: ", "        \tError:      \tNot equal:" + errEndMarker, guestEIO, fail}, false, false},
		// no block
		{"no error block, output naming the error", []string{run, guestEIO, fail}, false, false},
		{"no error block at all", []string{run, fail}, false, false},
		{"no error block, a === line only", []string{run, v("=== PAUSE TestA"), fail}, false, false},
		// iterations (-test.count > 1): every one is read, none bounds the
		// others, and each failed one needs a block naming the error
		{"count=2: the injected error, then a data block in the next iteration", []string{run, e(eioLine), fail, run, e(mismatch), fail}, false, false},
		{"count=2: a data block, then the injected error in the next iteration", []string{run, e(mismatch), fail, run, e(eioLine), fail}, false, false},
		{"count=2: the injected error in both iterations", []string{run, e(eioLine), fail, run, e("    x_test.go:14: read /tmp/f: input/output error"), fail}, true, true},
		{"count=3: a data block in the middle iteration only", []string{run, e(eioLine), fail, run, e(mismatch), fail, run, e(eioLine), fail}, false, false},
		{"count=2: the injected error, then an iteration that failed with no block", []string{run, e(eioLine), fail, run, fail}, false, false},
		{"count=2: an iteration that failed with no block, then the injected error", []string{run, fail, run, e(eioLine), fail}, false, false},
		{"count=2: a passing iteration, then the injected error", []string{run, pass, run, e(eioLine), fail}, true, true},
		{"count=2: the injected error, then a passing iteration", []string{run, e(eioLine), fail, run, pass}, true, true},
		{"count=2: the injected error, then a data block cut short by the run's end", []string{run, e(eioLine), fail, run, e(mismatch)}, false, false},
		{"count=2: the injected error, then an injected error cut short by the run's end", []string{run, e(eioLine), fail, run, e("    x_test.go:14: read /tmp/f: input/output error")}, false, false},
		// an iteration the run ended inside (no own verdict frame) failed
		// with no block: untagged, whatever the earlier blocks named (r5)
		{"count=2: the injected error, then an iteration log.Fatal ended (no block, no frame)", []string{run, e(eioLine), fail, run, logFatal}, false, false},
		{"count=2: the injected error, then an iteration os.Exit ended (nothing printed)", []string{run, e(eioLine), fail, run}, false, false},
		{"count=1: the injected error, then log.Fatal (no frame)", []string{run, e(eioLine), logFatal}, false, false},
		{"count=1: the injected error, then os.Exit(1) (no frame)", []string{run, e(eioLine)}, false, false},
		{"count=2: the injected error, then a skipped iteration", []string{run, e(eioLine), fail, run, skip}, true, true},
		{"the own === RUN again before its verdict", []string{run, e(eioLine), run, e("    x_test.go:14: read /tmp/f: input/output error"), fail}, false, false},
		{"the own === RUN again before its verdict, then a whole iteration", []string{run, e(eioLine), run, e("    x_test.go:14: read /tmp/f: input/output error"), fail, run, e(eioLine), fail}, false, false},
		{"guest text joined to the own === RUN, the injected error, then os.Exit", []string{"init done" + run, e(eioLine)}, false, false},
		{"guest text joined to the own === RUN, the injected error, its verdict", []string{"init done" + run, e(eioLine), fail}, true, true},
		{"count=2: the injected error, then an indented own --- PASS (no verdict)", []string{run, e(eioLine), fail, run, v("    --- PASS: TestA (0.00s)")}, false, false},
		{"the injected error, then an own --- FAIL with no time (no verdict)", []string{run, e(eioLine), v("--- FAIL: TestA")}, false, false},
		{"a subtest's injected error and verdict, then log.Fatal in the test", []string{run, sub("sub"), e(eioLine), subFail("sub"), logFatal}, false, false},
		{"another test's verdict does not close the test's iteration", []string{run, e(eioLine), v("--- FAIL: TestAB (0.00s)")}, false, false},
		{"no frame at all (TestMain exits before the test runs), output naming the error", []string{guestEIO}, false, false},
		{"the injected error, its verdict, then a data block after the verdict", []string{run, e(eioLine), fail, e(mismatch)}, false, false},
		{"the injected error, its verdict, then a ^O opened after the verdict and never closed", []string{run, e(eioLine), fail, execErrorMarker + "    guest bytes"}, false, true},
		{"count=2: a subtest's injected error, then a data block in the next iteration's subtest", []string{run, sub("sub"), e(eioLine), subFail("sub"), fail, run, sub("sub"), e(mismatch), subFail("sub"), fail}, false, false},
		// subtests
		{"a mismatch in one subtest, the error in another", []string{run, sub("sub1"), e(mismatch), subFail("sub1"), sub("sub2"), e(eioLine), subFail("sub2"), fail}, false, false},
		{"the error in one subtest, a mismatch in another", []string{run, sub("sub1"), e(eioLine), subFail("sub1"), sub("sub2"), e(mismatch), subFail("sub2"), fail}, false, false},
		{"the error in both subtests", []string{run, sub("sub1"), e(eioLine), subFail("sub1"), sub("sub2"), e("        x_test.go:14: read /tmp/f: input/output error"), v("    --- FAIL: TestA/sub2 (0.00s)"), fail}, true, true},
		{"a subtest's testify block (indent 8, lines at 12)", []string{run, sub("sub"), execErrorMarker + "        x_test.go:9: ", "            \tError:      \tinput/output error" + errEndMarker, v("    --- FAIL: TestA/sub (0.00s)"), fail}, true, true},
		{"a subtest's data block with a 8-space guest line", []string{run, sub("sub"), e("        x_test.go:9: contents differ"), "        " + guestEIO, v("    --- FAIL: TestA/sub (0.00s)"), fail}, false, false},
		{"a mismatch in subtest TestA/sub, the error in the test", []string{run, e(eioLine), sub("sub"), e(mismatch), subFail("sub"), fail}, false, false},
		{"a joined header in a subtest (8 spaces), then an 8-space guest line naming the error", []string{run, sub("sub"), "progress" + e("        x_test.go:10: contents differ"), "        " + guestEIO, v("    --- FAIL: TestA/sub (0.00s)"), fail}, false, false},
		// headers and bounds the finder must not misread
		{"an unindented file.go:N: line (log.Lshortfile) naming the error, then a silent t.Fail", []string{run, "wal.go:88: sync: input/output error", fail}, false, false},
		{"a tab, then a 4-space file.go:N: line naming the error", []string{run, "\t    x_test.go:12: close: input/output error", fail}, false, false},
		{"an unindented data header, a 4-space line naming the error", []string{run, "x_test.go:10: contents differ", "    " + guestEIO, fail}, false, false},
		{"a deep === line naming the error is no continuation", []string{run, e(mismatch), "        === NOTE input/output error", fail}, false, false},
		{"a deep --- line naming the error is no continuation", []string{run, e(mismatch), "        --- FAIL: TestA/s/t (input/output error)", fail}, false, false},
		{"a tab after the spaces, then a --- line naming the error", []string{run, e(mismatch), "        \t--- FAIL: TestA/s (input/output error)", fail}, false, false},
		// a guest log line is never an error block (round 3, N1-N3)
		{"a std log line naming the error, then a gomega failure (no testing header)", []string{run, logEIO, "    Expected", "        <string>: a", "    to equal", "        <string>: b", fail}, false, false},
		{"a std log line naming the error, then log.Fatal's exit (no --- FAIL)", []string{run, logEIO}, false, false},
		{"a std log line naming the error, then a silent t.Fail", []string{run, logEIO, fail}, false, false},
		{"a 1-space file.go:N: line naming the error, then a silent t.Fail", []string{run, " wal.go:88: sync: input/output error", fail}, false, false},
		{"a std log line (LstdFlags only) naming the error, then a silent t.Fail", []string{run, "2026/12/05 10:00:00 sync: input/output error", fail}, false, false},
		// the plain rule's known limit: a guest line indented like testing
		{"data header, then an 8-space guest line naming the error", []string{run, e(mismatch), "        " + guestEIO, fail}, false, true},
		{"the injected error, then an 8-space guest line before a joined data header", []string{run, e(eioLine), "        progress" + e("    x_test.go:10: contents differ"), fail}, false, true},
		// marks that do not pair tag nothing (ruleUnread)
		{"a ^O with no ^N (output cut mid-message)", []string{run, execErrorMarker + eioLine}, false, false},
		{"a ^O inside an open span", []string{run, execErrorMarker + mismatch, "        " + execErrorMarker + "    x_test.go:12: close: input/output error" + errEndMarker, fail}, false, false},
		{"the own --- FAIL frame inside an open span", []string{run, e(eioLine), execErrorMarker + mismatch, "        " + fail}, false, false},
		{"the own --- FAIL frame inside a span that closes after it", []string{run, e(eioLine), execErrorMarker + "    x_test.go:14: read /tmp/f: input/output error", "        " + fail, "        more" + errEndMarker}, false, false},
		{"the injected error, then a message cut before its ^N", []string{run, e(eioLine), execErrorMarker + mismatch}, false, false},
		{"a ^N with no span open", []string{run, e(eioLine), "done" + errEndMarker, fail}, false, true},
		{"a ^O without testing's four spaces", []string{run, e("x_test.go:12: close: input/output error"), fail}, false, false},
		{"a ^O with three spaces (one short of testing's four)", []string{run, e("   x_test.go:12: close: input/output error"), fail}, false, false},
		{"a span line with seven spaces (one short of testing's eight)", []string{run, execErrorMarker + eioLine, "       " + guestEIO + errEndMarker, fail}, false, true},
		{"a span line without eight spaces (guest output inside a message)", []string{run, execErrorMarker + mismatch, "    " + guestEIO, "        more" + errEndMarker, fail}, false, false},
		{"a message holding an escaped ^N (the test's own byte)", []string{run, e(eioLine + "\x1b" + errEndMarker), fail}, true, true},
		{"an ESC that may hide a mark", []string{run, e(eioLine), "x\x1b" + execErrorMarker, fail}, false, true},
		{"a ^O..^N before the first frame is the guest's", []string{e(mismatch), run, e(eioLine), fail}, true, false},
		// a panic always untags
		{"the injected error, then a panic", []string{run, e(eioLine), "panic: boom", fail}, false, false},
	} {
		for _, r := range []struct {
			rule  string
			marks errMarks
			raw   []string
			want  bool
		}{
			{"ruleMarks", withErrMarks, c.raw, c.marks},
			{"rulePlain", noErrMarks, unmarked(c.raw), c.plain},
		} {
			judgeSurfaced(t, c.name+", "+r.rule, r.marks, "TestA", r.raw, r.want)
		}
	}
}

// judgeSurfaced runs one failing run's raw output (exit 1, one EIO
// injected) through classify -> attribute -> rollTest -> execExit and
// checks it is a fault-fail tagged iff want, exiting 0 under
// MANGOSIM_FAULT_SURFACED_OK only when tagged, and 1 without it.
func judgeSurfaced(t *testing.T, name string, marks errMarks, test string, raw []string, want bool) {
	t.Helper()
	eio := []host.FaultEvent{{Kind: host.FDiskEIO}}
	lines := []string{}
	for _, l := range raw {
		lines = append(lines, "| "+l)
	}
	oc := classify(marks, test, capTrace(nil, append(lines, "exit 1")...), nil, "60s", "0s")
	if oc.Class != clsFail {
		t.Fatalf("%s: class %s (%s), want fail", name, oc.Class, oc.Reason)
	}
	rec := execRecord{Test: test, Seed: 1, Class: oc.Class, FaultKinds: "1 disk-eio"}
	attribute(&rec, test, oc.Out.plain(), oc.Errs, eio, outcome{Class: clsPass})
	if got := rec.Tag == tagFaultSurfaced; rec.Class != clsFaultFail || got != want {
		t.Errorf("%s: %s tagged %v, want tagged %v", name, rec.Class, got, want)
	}
	rep := &execReport{Package: "p", Tests: []execTest{rollTest(test, []execRecord{rec})}}
	wantExit := 1
	if want {
		wantExit = 0
	}
	if got := execExit(rep, &execOpts{excused: exc(tagFaultSurfaced)}); got != wantExit {
		t.Errorf("%s: exit %d with the excuse, want %d", name, got, wantExit)
	}
	// The excuse never reaches a fault-fail by itself: without it every
	// shape exits 1.
	if got := execExit(rep, &execOpts{}); got != 1 {
		t.Errorf("%s: exit %d without the excuse, want 1", name, got)
	}
}

// TestAttributeHang: attribute decides a virtual-time timeout against its
// faults-off baseline as it decides a failure. A hang on a pass baseline is
// fault-fail (never fault-surfaced, even when its output holds an injected
// error block); a baseline that fails leaves the hang a timeout; any other
// baseline leaves it a timeout with the baseline named. The fail rows are the
// pre-hang strings, unchanged.
func TestAttributeHang(t *testing.T) {
	eio := []host.FaultEvent{{Kind: host.FDiskEIO}}
	// out is the faulted run's output with an error block that names the
	// injected EIO: a failure is tagged fault-surfaced, a hang never is.
	out := []string{"=== RUN   TestA", "    a_test.go:9: fsync: sync /tmp/x: I/O error", "--- FAIL: TestA (0.00s)"}
	eb := errBlocks{rule: rulePlain}
	const (
		hangReason = "-test.timeout fired in virtual time"
		failReason = "--- FAIL: TestA"
		baseFail   = "fails with faults off too: " + failReason
		baseOther  = "fails under faults (1 disk-eio injected); the faults-off baseline was %s (%s), so the failure is not attributed to the faults"
	)
	baselines := []outcome{
		{Class: clsPass},
		{Class: clsFail, Reason: failReason},
		{Class: clsTimeout, Reason: "virtual time reached MANGOSIM_VIRTUAL_LIMIT (1h0m0s) with the test still running"},
		{Class: clsWatchdog, Reason: "a busy loop, or one step that computes longer than MANGOSIM_WATCHDOG=5s without yielding"},
		{Class: clsInconclusive, Reason: "the guest neither exited nor reached the virtual limit"},
		{Class: clsInternal, Reason: "host: boom"},
	}
	for _, faulted := range []struct {
		name, class, reason string
	}{
		{"fail", clsFail, ""},
		{"virtual timeout", clsTimeout, hangReason},
	} {
		for _, base := range baselines {
			name := faulted.name + " / " + base.Class
			rec := execRecord{Test: "TestA", Seed: 1, Class: faulted.class, Reason: faulted.reason, FaultKinds: "1 disk-eio"}
			attribute(&rec, "TestA", out, eb, eio, base)
			var wantClass, wantReason, wantTag string
			switch {
			case faulted.class == clsTimeout && base.Class == clsPass:
				wantClass, wantReason = clsFaultFail, "hangs under faults (1 disk-eio injected): "+hangReason+"; passes with faults off at this seed"
			case faulted.class == clsFail && base.Class == clsPass:
				wantClass, wantReason, wantTag = clsFaultFail, "fails under faults (1 disk-eio injected), passes with faults off at this seed", tagFaultSurfaced
			case faulted.class == clsTimeout && base.Class == clsFail:
				wantClass, wantReason = clsTimeout, "times out under faults; fails with faults off too: "+base.Reason
			case faulted.class == clsFail && base.Class == clsFail:
				wantClass, wantReason = clsFail, baseFail
			default:
				wantClass = faulted.class
				wantReason = fmt.Sprintf(baseOther, base.Class, base.Reason)
			}
			if rec.Class != wantClass || rec.Reason != wantReason || rec.Tag != wantTag || rec.Baseline != base.Class {
				t.Errorf("%s: class %q reason %q tag %q baseline %q; want %q %q %q %q",
					name, rec.Class, rec.Reason, rec.Tag, rec.Baseline, wantClass, wantReason, wantTag, base.Class)
			}
		}
	}
}

// TestExitFaultSurfacedCountReal: a real go1.27.3 test binary's output
// under -test.v=test2json -test.count=2 (review 4168, job r4rv-2, its RAW
// lines verbatim): the first iteration reports the injected EIO, the second
// fails on the data the first left. It is untagged and exits 1 with the
// excuse, under both rules; the first iteration alone is tagged.
func TestExitFaultSurfacedCountReal(t *testing.T) {
	raw := []string{
		"\x16=== RUN   TestCount",
		"\x0f    g_test.go:14: close: write /tmp/f: input/output error\x0e",
		"\x16--- FAIL: TestCount (0.00s)",
		"\x16=== RUN   TestCount",
		"\x0f    g_test.go:16: contents differ: got a want b\x0e",
		"\x16--- FAIL: TestCount (0.00s)",
	}
	judgeSurfaced(t, "count=2, ruleMarks", withErrMarks, "TestCount", raw, false)
	judgeSurfaced(t, "count=2, rulePlain", noErrMarks, "TestCount", unmarked(raw), false)
	judgeSurfaced(t, "iteration 1 only, ruleMarks", withErrMarks, "TestCount", raw[:3], true)
	judgeSurfaced(t, "iteration 1 only, rulePlain", noErrMarks, "TestCount", unmarked(raw[:3]), true)
}

// TestExitFaultSurfacedCutReal: real go1.27.3 test binaries' output under
// -test.v=test2json (review 4176, job r5rv-p, its RAW lines verbatim) for
// a run that ends inside an iteration: TestCountFatal (-test.count=2)
// reports the injected EIO in iteration 1, and iteration 2 log.Fatals on
// the data it left; TestFatalAfter (-test.count=1) reports the EIO with
// t.Error, then log.Fatals. Neither prints a verdict frame for the last
// iteration, so neither is tagged, under both rules.
func TestExitFaultSurfacedCutReal(t *testing.T) {
	countFatal := []string{
		"\x16=== RUN   TestCountFatal",
		"\x0f    g_test.go:14: close: write /tmp/f: input/output error\x0e",
		"\x16--- FAIL: TestCountFatal (0.00s)",
		"\x16=== NAME  ",
		"\x16=== RUN   TestCountFatal",
		"2026/12/05 11:13:14 contents differ: got a want b",
	}
	fatalAfter := []string{
		"\x16=== RUN   TestFatalAfter",
		"\x0f    g_test.go:20: close: write /tmp/f: input/output error\x0e",
		"2026/12/05 11:13:14 contents differ: got a want b",
	}
	judgeSurfaced(t, "TestCountFatal, ruleMarks", withErrMarks, "TestCountFatal", countFatal, false)
	judgeSurfaced(t, "TestCountFatal, rulePlain", noErrMarks, "TestCountFatal", unmarked(countFatal), false)
	judgeSurfaced(t, "TestCountFatal iteration 1 only, ruleMarks", withErrMarks, "TestCountFatal", countFatal[:3], true)
	judgeSurfaced(t, "TestCountFatal iteration 1 only, rulePlain", noErrMarks, "TestCountFatal", unmarked(countFatal[:3]), true)
	judgeSurfaced(t, "TestFatalAfter, ruleMarks", withErrMarks, "TestFatalAfter", fatalAfter, false)
	judgeSurfaced(t, "TestFatalAfter, rulePlain", noErrMarks, "TestFatalAfter", unmarked(fatalAfter), false)
}

// TestExitFaultSurfacedWhole: under MANGOSIM_WHOLE (test "") every
// top-level test's frames are the run's own (iterFrames): a test the run
// ended inside, or a failed test with no block, untags the run; a subtest's
// frames are never own.
func TestExitFaultSurfacedWhole(t *testing.T) {
	v := func(l string) string { return execVerdictMarker + l }
	e := func(l string) string { return execErrorMarker + l + errEndMarker }
	eio := e("    x_test.go:12: close: write /tmp/f: input/output error")
	runA, failA := v("=== RUN   TestA"), v("--- FAIL: TestA (0.00s)")
	runB := v("=== RUN   TestB")
	for _, c := range []struct {
		name string
		raw  []string
		want bool
	}{
		{"TestA reports the error, TestB passes", []string{runA, eio, failA, runB, v("--- PASS: TestB (0.00s)")}, true},
		{"TestA reports the error, the run ends inside TestB (log.Fatal)", []string{runA, eio, failA, runB, "2026/12/05 11:13:14 contents differ"}, false},
		{"TestA reports the error, TestB fails with no block", []string{runA, eio, failA, runB, v("--- FAIL: TestB (0.00s)")}, false},
		{"TestA's subtest reports the error, then TestA fails", []string{runA, v("=== RUN   TestA/sub"), eio, v("--- FAIL: TestA/sub (0.00s)"), failA}, true},
	} {
		judgeSurfaced(t, c.name+", ruleMarks", withErrMarks, "", c.raw, c.want)
		judgeSurfaced(t, c.name+", rulePlain", noErrMarks, "", unmarked(c.raw), c.want)
	}
}

// unmarked is raw with every ^V, ^O and ^N removed: the lines a guest
// without error marks prints under -test.v=true.
func unmarked(raw []string) []string {
	var out []string
	for _, l := range raw {
		out = append(out, strings.NewReplacer(execVerdictMarker, "", execErrorMarker, "", errEndMarker, "").Replace(l))
	}
	return out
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
		_, pr := replayPlan(t, faultsDir, wasm, rec.FaultPlan, "TestTCPEcho")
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
