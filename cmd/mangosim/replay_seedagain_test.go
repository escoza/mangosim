package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"go.escoza.com/mangosim/host"
)

// seedAgainDir is the fixture of TestReplaySeedAgainLine: a failing test
// whose failing subtest's name holds a space.
const seedAgainDir = "testdata/exec/seedagain"

// seedAgainToolEnv marks the -exec tool half of TestReplaySeedAgainLine: the
// `mangosim` shim on the pasted command's PATH runs this test binary, which
// turns into mangosim exec (execMain on the argv after `exec`), so the
// printed line is run as printed, not re-implemented.
const seedAgainToolEnv = "MANGOSIM_SEED_AGAIN_TOOL"

// TestReplaySeedAgainTool is the `mangosim exec` of the pasted line: go test
// -exec ran the shim `mangosim` with [exec, wasm, test flags...], the shim
// passed them after its own two test flags.
func TestReplaySeedAgainTool(t *testing.T) {
	if os.Getenv(seedAgainToolEnv) == "" {
		t.Skip("the go test -exec tool of TestReplaySeedAgainLine")
	}
	if len(os.Args) < 5 || os.Args[3] != "exec" {
		os.Exit(3)
	}
	os.Exit(execMain(os.Args[4:], os.Getenv, os.Stdout, os.Stderr))
}

// TestReplaySeedAgainLine: a replay of an exec trace whose binary is gone
// (the report directory cleaned) refuses with exit 2 and ends with the
// command that runs the trace's one seed again under the code as it is now.
// The test records a failing trace with a profile, a drawn fault rate, a
// non-default filesystem and a subtest name with a space, then a trace of a
// run under MANGOSIM_PLAN, changes the fixture, refuses, and pastes each
// printed line into sh: it builds the changed code, runs the one seed, and
// its own trace header records the same settings.
func TestReplaySeedAgainLine(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go")
	}
	if testing.Short() {
		t.Skip("builds a wasm guest and runs go test and go test -exec")
	}
	// A private copy of the fixture: the test rewrites it below, the way a
	// user changes their code after a trace was recorded.
	base := t.TempDir()
	dir := filepath.Join(base, "work", seedAgainDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	testSrc, err := os.ReadFile(filepath.Join(testWd, seedAgainDir, "seedagain_test.go"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "go.mod"),
		[]byte("module seedagain\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "seedagain_test.go"), testSrc, 0o644); err != nil {
		t.Fatal(err)
	}
	w := pathBuild(t, dir, true)
	// The recorded run: profile disk, filesystem ext4, seed 2 (whose drawn
	// rate is 0.3), selecting the subtest whose name holds a space.
	out := t.TempDir()
	env := map[string]string{"MANGOSIM_SEEDS": "2:2", "MANGOSIM_FAULTS": "disk", "MANGOSIM_FS": "ext4", "MANGOSIM_OUT": out, "MANGOSIM_J": "1"}
	var so, se bytes.Buffer
	t.Chdir(dir)
	rc := execMain([]string{w, "-test.paniconexit0", "-test.timeout=10m0s", "-test.run=^TestWork/a b$"}, func(k string) string { return env[k] }, &so, &se)
	if rc == 0 {
		t.Fatalf("the fixture passed; a failing run is what records a trace:\n%s", so.String())
	}
	rb, err := os.ReadFile(filepath.Join(execPkgOut(t, out, dir), "report.json"))
	if err != nil {
		t.Fatalf("no report: %v\nstderr: %s", err, se.String())
	}
	var rep execReport
	if err := json.Unmarshal(rb, &rep); err != nil {
		t.Fatal(err)
	}
	tt := testByName(&rep, "TestWork")
	if tt == nil || len(tt.Seeds) != 1 {
		t.Fatalf("no TestWork with one seed in the report: %+v", rep.Tests)
	}
	trace := tt.Seeds[0].Trace
	raw, err := os.ReadFile(trace)
	if err != nil {
		t.Fatal(err)
	}
	h, body, err := host.ReadTraceFile(raw, host.TraceForView)
	if err != nil {
		t.Fatal(err)
	}
	if h.Exec["faults"] != "disk" || h.Exec["fault_rate"] != "0.3" || !strings.Contains(h.Disk, "ext4") ||
		h.Exec["test"] != "TestWork" || h.Exec["dir"] != dir {
		t.Fatalf("recorded header is not the run's settings: faults %q rate %q disk %q test %q dir %q",
			h.Exec["faults"], h.Exec["fault_rate"], h.Disk, h.Exec["test"], h.Exec["dir"])
	}
	// A second trace, of a run under MANGOSIM_PLAN: the plan the first run
	// drew (its faults.json beside the first trace) replays the same seed on
	// the unchanged fixture. h.Plan is not nil for the first run either — the
	// drawn arm — so the line's two kinds are told apart by the header's
	// crash mode, which only a plan run records as plan.
	out2 := t.TempDir()
	penv := map[string]string{"MANGOSIM_SEEDS": "2:2", "MANGOSIM_PLAN": tt.Seeds[0].FaultPlan, "MANGOSIM_OUT": out2, "MANGOSIM_J": "1"}
	var po, pe bytes.Buffer
	rcp := execMain([]string{w, "-test.paniconexit0", "-test.timeout=10m0s", "-test.run=^TestWork/a b$"}, func(k string) string { return penv[k] }, &po, &pe)
	if rcp == 0 {
		t.Fatalf("the plan run passed; a failing run is what records a trace:\n%s", po.String())
	}
	prb, err := os.ReadFile(filepath.Join(execPkgOut(t, out2, dir), "report.json"))
	if err != nil {
		t.Fatalf("no report of the plan run: %v\nstderr: %s", err, pe.String())
	}
	var prep execReport
	if err := json.Unmarshal(prb, &prep); err != nil {
		t.Fatal(err)
	}
	pt := testByName(&prep, "TestWork")
	if pt == nil || len(pt.Seeds) != 1 {
		t.Fatalf("no TestWork with one seed in the plan run's report: %+v", prep.Tests)
	}
	ptrace := pt.Seeds[0].Trace
	h2, _, err := host.ReadTraceFile(mustReadFile(t, ptrace), host.TraceForView)
	if err != nil {
		t.Fatal(err)
	}
	if m, merr := headerCrashMode(h2); merr != nil || m != host.CrashPlan || h2.Plan == nil || !reflect.DeepEqual(h2.Plan.Args, h.Plan.Args) || h2.Plan.Seed != h.Seed {
		t.Fatalf("the plan run's header is not the run under the plan: crash %v err %v, plan %+v vs %+v",
			h2.Exec["crash"], merr, h2.Plan, h.Plan)
	}
	// The user's next state: the code changed (the failure message with it),
	// and the report directory holding the recorded binary is gone.
	changed := strings.Replace(string(testSrc), "seedagain fixture: a b failed", "seedagain changed: a b failed anew", 1)
	if changed == string(testSrc) {
		t.Fatal("the fixture's failure message did not change")
	}
	if err := os.WriteFile(filepath.Join(dir, "seedagain_test.go"), []byte(changed), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, gone := range []string{h.Exec["wasm"], h2.Exec["wasm"]} {
		if err := os.Remove(gone); err != nil {
			t.Fatalf("remove the recorded binary %s: %v", gone, err)
		}
	}
	// A `mangosim` shim on PATH: go test -exec resolves the first word of
	// 'mangosim exec' there; the shim runs this test binary, which becomes
	// mangosim exec (TestReplaySeedAgainTool). The paste runs as printed,
	// from another directory, the way a user pastes it.
	bindir := filepath.Join(base, "bin")
	if err := os.MkdirAll(bindir, 0o755); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	shim := "#!/bin/sh\nexec \"$MANGOSIM_TEST_SELF\" -test.run='^TestReplaySeedAgainTool$' -test.count=1 \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bindir, "mangosim"), []byte(shim), 0o755); err != nil {
		t.Fatal(err)
	}
	rcEnv, envOut, envSe := runEnv(t, dir)
	if rcEnv != 0 {
		t.Fatalf("mangosim env in the fixture: rc %d\nstderr: %s", rcEnv, envSe)
	}
	pasteEnv := func(out string) []string {
		return append(os.Environ(),
			"MANGOSIM_TEST_SELF="+self, seedAgainToolEnv+"=1", "MANGOSIM_OUT="+out,
			"PATH="+bindir+string(os.PathListSeparator)+os.Getenv("PATH"),
		)
	}
	// The seeded trace's line: the recorded settings and the seed, no plan.
	rc2, so2, se2 := runReplay(trace)
	marker := "\nto run this seed again with the code as it is now: "
	i := strings.Index(se2, marker)
	if rc2 != 2 || so2 != "" || i < 0 || !strings.Contains(se2, "no test binary has the trace's guest_sha256") {
		t.Fatalf("refusal: rc=%d\nstdout=%q\nstderr=%q", rc2, so2, se2)
	}
	cmd := se2[i+len(marker):]
	if j := strings.IndexByte(cmd, '\n'); j >= 0 {
		cmd = cmd[:j]
	}
	if !strings.HasPrefix(cmd, "cd "+shellQuote(dir)+" && ") {
		t.Errorf("the printed command does not start by changing to the package directory %q, so it runs from wherever it is pasted:\n%s", dir, cmd)
	}
	for _, want := range []string{
		"MANGOSIM_FAULTS=disk",
		"MANGOSIM_FAULT_RATE=0.3",
		"MANGOSIM_FS=ext4",
		"MANGOSIM_SEEDS=2:2",
		"-exec 'mangosim exec'",
		"go test -count=1 ",
		"-run '^TestWork$'",
	} {
		if !strings.Contains(cmd, want) {
			t.Errorf("the printed command lacks %q:\n%s", want, cmd)
		}
	}
	if strings.Contains(cmd, "MANGOSIM_PLAN") {
		t.Errorf("the printed command of a seeded run names a plan; the seed draws the same faults again:\n%s", cmd)
	}
	if !strings.HasSuffix(cmd, " .") {
		t.Errorf("the printed command does not end with the package as ., the directory the cd named:\n%s", cmd)
	}
	newOut := t.TempDir()
	paste := exec.Command("sh", "-c", envOut+"\n"+cmd+"\n")
	paste.Dir = base
	paste.Env = pasteEnv(newOut)
	pout, perr := paste.CombinedOutput()
	if perr == nil {
		t.Fatalf("the pasted command passed; the changed fixture still fails:\ncommand:\n%s\noutput:\n%s", cmd, pout)
	}
	if !strings.Contains(string(pout), "seedagain changed: a b failed anew") {
		t.Errorf("the pasted command did not run the changed code:\ncommand:\n%s\noutput:\n%s", cmd, pout)
	}
	if !strings.Contains(string(pout), "seeds 2:2") {
		t.Errorf("the pasted command did not run the one seed:\n%s", pout)
	}
	// The settings the fresh run ran under are the recorded ones: its own
	// trace header says so.
	nb, err := os.ReadFile(filepath.Join(execPkgOut(t, newOut, dir), "report.json"))
	if err != nil {
		t.Fatalf("no report of the pasted run: %v\noutput:\n%s", err, pout)
	}
	var nrep execReport
	if err := json.Unmarshal(nb, &nrep); err != nil {
		t.Fatal(err)
	}
	nt := testByName(&nrep, "TestWork")
	if nt == nil || len(nt.Seeds) != 1 || nt.Seeds[0].Seed != 2 {
		t.Fatalf("the pasted run's report: %+v", nrep.Tests)
	}
	nh, _, err := host.ReadTraceFile(mustReadFile(t, nt.Seeds[0].Trace), host.TraceForView)
	if err != nil {
		t.Fatal(err)
	}
	if nh.Exec["faults"] != "disk" || nh.Exec["fault_rate"] != "0.3" || !strings.Contains(nh.Disk, "ext4") {
		t.Errorf("the pasted run ran under other settings: faults %q rate %q disk %q", nh.Exec["faults"], nh.Exec["fault_rate"], nh.Disk)
	}
	// The plan trace's line: the plan's copy beside the trace and no fault
	// tune of its own (the plan's args carry it, and setFaults refuses one
	// that differs), pasted the same way, recording the same plan again.
	rcp2, _, pe2 := runReplay(ptrace)
	pi := strings.Index(pe2, marker)
	if rcp2 != 2 || pi < 0 {
		t.Fatalf("plan refusal: rc=%d\nstderr=%q", rcp2, pe2)
	}
	pcmd := pe2[pi+len(marker):]
	if j := strings.IndexByte(pcmd, '\n'); j >= 0 {
		pcmd = pcmd[:j]
	}
	if !strings.HasPrefix(pcmd, "cd "+shellQuote(dir)+" && ") || !strings.HasSuffix(pcmd, " .") {
		t.Errorf("the plan line does not run from where it is pasted:\n%s", pcmd)
	}
	if !strings.Contains(pcmd, "MANGOSIM_PLAN="+shellQuote(filepath.Join(filepath.Dir(ptrace), "faults.json"))) {
		t.Errorf("the plan line does not name the plan copy beside the trace:\n%s", pcmd)
	}
	for _, banned := range []string{"MANGOSIM_FAULTS=", "MANGOSIM_FAULT_RATE", "MANGOSIM_FAULTS_MIN", "MANGOSIM_NETCLOSE", "MANGOSIM_SCHED"} {
		if strings.Contains(pcmd, banned) {
			t.Errorf("the plan line prints the tune setting %q beside MANGOSIM_PLAN; setFaults refuses a differing one:\n%s", banned, pcmd)
		}
	}
	if !strings.Contains(pcmd, "MANGOSIM_SEEDS=2:2") {
		t.Errorf("the plan line does not pin the one seed:\n%s", pcmd)
	}
	newOut2 := t.TempDir()
	ppaste := exec.Command("sh", "-c", envOut+"\n"+pcmd+"\n")
	ppaste.Dir = base
	ppaste.Env = pasteEnv(newOut2)
	ppout, pperr := ppaste.CombinedOutput()
	if pperr == nil || !strings.Contains(string(ppout), "seedagain changed: a b failed anew") {
		t.Fatalf("the pasted plan line: err=%v\ncommand:\n%s\noutput:\n%s", pperr, pcmd, ppout)
	}
	pnb, err := os.ReadFile(filepath.Join(execPkgOut(t, newOut2, dir), "report.json"))
	if err != nil {
		t.Fatalf("no report of the pasted plan run: %v\noutput:\n%s", err, ppout)
	}
	var pnrep execReport
	if err := json.Unmarshal(pnb, &pnrep); err != nil {
		t.Fatal(err)
	}
	pnt := testByName(&pnrep, "TestWork")
	if pnt == nil || len(pnt.Seeds) != 1 || pnt.Seeds[0].Seed != 2 {
		t.Fatalf("the pasted plan run's report: %+v", pnrep.Tests)
	}
	nh2, _, err := host.ReadTraceFile(mustReadFile(t, pnt.Seeds[0].Trace), host.TraceForView)
	if err != nil {
		t.Fatal(err)
	}
	if nh2.Plan == nil || !reflect.DeepEqual(nh2.Plan.Args, h2.Plan.Args) || nh2.Plan.Seed != h2.Plan.Seed {
		t.Errorf("the pasted plan run recorded another plan: %+v; want %+v", nh2.Plan, h2.Plan)
	}
	// The plan copy gone (a copied trace whose faults.json is removed), the
	// line is left out: the tune it would fall back to is that run's own
	// environment, not the plan's args, so there is nothing to print.
	copied := t.TempDir()
	for _, name := range []string{"trace.txt", "faults.json"} {
		src := ptrace
		if name == "faults.json" {
			src = filepath.Join(filepath.Dir(ptrace), "faults.json")
		}
		b := mustReadFile(t, src)
		if err := os.WriteFile(filepath.Join(copied, name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if rc3, _, se3 := runReplay(filepath.Join(copied, "trace.txt")); rc3 != 2 ||
		!strings.Contains(se3, "MANGOSIM_PLAN="+shellQuote(filepath.Join(copied, "faults.json"))) {
		t.Fatalf("the copied trace's refusal: rc=%d\nstderr=%q", rc3, se3)
	}
	// The trace named by a relative path: the line changes directory first, so
	// the plan's path in it is absolute.
	t.Chdir(filepath.Dir(copied))
	if rc5, _, se5 := runReplay(filepath.Join(filepath.Base(copied), "trace.txt")); rc5 != 2 ||
		!strings.Contains(se5, "MANGOSIM_PLAN="+shellQuote(filepath.Join(copied, "faults.json"))) {
		t.Fatalf("the refusal of a trace named by a relative path: rc=%d\nstderr=%q", rc5, se5)
	}
	if err := os.Remove(filepath.Join(copied, "faults.json")); err != nil {
		t.Fatal(err)
	}
	if rc4, _, se4 := runReplay(filepath.Join(copied, "trace.txt")); rc4 != 2 || strings.Contains(se4, "to run this seed again") {
		t.Fatalf("the copied trace with the plan file gone: rc=%d\nstderr=%q", rc4, se4)
	}
	// A header recorded without a rate beside a profile other than none
	// records a rate of 1 (a trace of 0.4.0 or earlier, or a seed that drew
	// 1): the line says 1, so today's default does not draw the seed a 0.3.
	// A profile of none with no rate prints none.
	t.Run("rate", func(t *testing.T) {
		noRate := func(hh *host.Header, _ *[]byte) {
			exec := map[string]string{}
			for k, v := range hh.Exec {
				exec[k] = v
			}
			delete(exec, "fault_rate")
			hh.Exec = exec
		}
		p := writeRewrittenTrace(t, h, body, noRate)
		rc, _, se := runReplay(p)
		if rc != 2 {
			t.Fatalf("rewritten trace: rc=%d\nstderr=%q", rc, se)
		}
		if !strings.Contains(se, "MANGOSIM_FAULT_RATE=1") || !strings.Contains(se, "MANGOSIM_FAULTS=disk") {
			t.Errorf("an absent rate beside the disk profile does not print 1:\nstderr=%q", se)
		}
		p = writeRewrittenTrace(t, h, body, func(hh *host.Header, bb *[]byte) {
			noRate(hh, bb)
			hh.Exec["faults"] = "none"
		})
		rc, _, se = runReplay(p)
		if rc != 2 || !strings.Contains(se, "MANGOSIM_FAULTS=none") || strings.Contains(se, "MANGOSIM_FAULT_RATE") {
			t.Errorf("a rate beside the none profile:\nstderr=%q", se)
		}
	})
	// A header that does not hold what the line needs prints none: no
	// package directory (a bundle's trace, hostPathKeys), or no test name (a
	// whole-binary run). The rewritten traces land elsewhere, and the binary
	// is gone from the first refusal above.
	for _, c := range []struct{ name, key string }{
		{"no package directory", "dir"},
		{"whole run", "test"},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := writeRewrittenTrace(t, h, body, func(hh *host.Header, _ *[]byte) {
				exec := map[string]string{}
				for k, v := range hh.Exec {
					exec[k] = v
				}
				exec[c.key] = ""
				hh.Exec = exec
			})
			rc, so, se := runReplay(p)
			if rc != 2 || so != "" || strings.Contains(se, "to run this seed again") || !strings.Contains(se, "no test binary has the trace's guest_sha256") {
				t.Fatalf("%s: rc=%d\nstdout=%q\nstderr=%q", c.name, rc, so, se)
			}
		})
	}
}
