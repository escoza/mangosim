package main

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/host"
)

const probeFixtureDir = "testdata/exec/probe"

// goTestExecProbe runs `go test -count=1 -exec "$bin exec" ...` in
// probeFixtureDir under the mangosim env output envOut and returns the exit
// code, combined output, and parsed report.
func goTestExecProbe(t *testing.T, bin, envOut string, extraEnv map[string]string, args ...string) (int, string, *execReport) {
	t.Helper()
	dir := filepath.Join(testWd, probeFixtureDir)
	outDir := t.TempDir()
	env := []string{"MANGOSIM_OUT=" + outDir}
	for _, k := range slices.Sorted(maps.Keys(extraEnv)) {
		env = append(env, k+"="+extraEnv[k])
	}
	b, err := evalGoTestCmd(dir, envOut, bin, env, args...).CombinedOutput()
	rc := 0
	if ee, ok := err.(*exec.ExitError); ok {
		rc = ee.ExitCode()
	} else if err != nil {
		t.Fatalf("go test -exec: %v\n%s", err, b)
	}
	var rep execReport
	rb, rerr := os.ReadFile(filepath.Join(execPkgOut(t, outDir, probeFixtureDir), "report.json"))
	if rerr == nil {
		if jerr := json.Unmarshal(rb, &rep); jerr != nil {
			t.Fatalf("unmarshal report.json: %v", jerr)
		}
	}
	return rc, string(b), &rep
}

// TestExecProbeHang runs the probe fixture through the user's path
// (eval "$(mangosim env)" && go test -exec "mangosim exec"): under
// MANGOSIM_FAULTS=probe, the server without a read deadline is an untagged
// fault-fail while the server with a read deadline passes; under
// MANGOSIM_FAULTS=net, neither injects net-probe and both behave as on main.
func TestExecProbeHang(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a guest")
	}
	bin := buildMangosim(t)
	dir := filepath.Join(testWd, probeFixtureDir)
	rcEnv, envOut, se := runEnv(t, dir)
	if rcEnv != 0 {
		skipNoOverlayStderr(t, rcEnv, se)
	}

	const runPat = "^TestServerClose(NoDeadline|WithDeadline)$"
	rc, out, rep := goTestExecProbe(t, bin, envOut,
		map[string]string{"MANGOSIM_FAULTS": "probe", "MANGOSIM_SEEDS": "1:12", "MANGOSIM_J": "4"},
		"-run", runPat)
	if rc != 1 || rep.Faults != "probe" {
		t.Fatalf("probe: rc=%d faults=%q, want 1 and \"probe\"\n%s", rc, rep.Faults, out)
	}
	bad := testByName(rep, "TestServerCloseNoDeadline")
	if bad == nil || bad.Rollup != rollFaultFail || bad.Tag != "" {
		t.Fatalf("TestServerCloseNoDeadline = %+v, want untagged fault-fail\n%s", bad, out)
	}
	ff := firstSeed(bad, clsFaultFail)
	if ff == nil || ff.Baseline != clsPass || ff.FaultsInjected == 0 || !strings.Contains(ff.FaultKinds, host.FNetProbe) {
		t.Errorf("TestServerCloseNoDeadline fault-fail seed = %+v, want net-probe and pass baseline", ff)
	}
	good := testByName(rep, "TestServerCloseWithDeadline")
	if good == nil || good.Rollup != rollStablePass || len(good.Seeds) != 12 {
		t.Fatalf("TestServerCloseWithDeadline = %+v, want stable-pass across 12 seeds\n%s", good, out)
	}

	// Under MANGOSIM_FAULTS=net, no net-probe is injected and neither test hangs in Close.
	rcNet, outNet, repNet := goTestExecProbe(t, bin, envOut,
		map[string]string{"MANGOSIM_FAULTS": "net", "MANGOSIM_SEEDS": "1:5", "MANGOSIM_J": "4"},
		"-run", runPat)
	if repNet.Faults != "net" {
		t.Fatalf("net: rc=%d faults=%q, want \"net\"\n%s", rcNet, repNet.Faults, outNet)
	}
	for _, name := range []string{"TestServerCloseNoDeadline", "TestServerCloseWithDeadline"} {
		tt := testByName(repNet, name)
		if tt == nil || len(tt.Seeds) != 5 {
			t.Fatalf("net: %s = %+v, want 5 seeds\n%s", name, tt, outNet)
		}
		for _, s := range tt.Seeds {
			if strings.Contains(s.FaultKinds, host.FNetProbe) {
				t.Errorf("net: %s seed %d injected net-probe: %q", name, s.Seed, s.FaultKinds)
			}
		}
	}
	if strings.Contains(outNet, "server Close hung") {
		t.Errorf("net: Close hung without probe profile:\n%s", outNet)
	}
}

// TestExecProbeReplayShrink verifies that a probed failure records
// MANGOSIM_FAULTS=probe in faults.json and the trace header, replays
// identically via both mangosim replay and MANGOSIM_PLAN, and shrinks to a
// single net-probe event.
func TestExecProbeReplayShrink(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a guest")
	}
	wasm := buildStdWasm(t, filepath.Join(testWd, probeFixtureDir), "net")
	rc, out, rep := runExec(t, probeFixtureDir, wasm,
		map[string]string{"MANGOSIM_FAULTS": "probe", "MANGOSIM_SEEDS": "1:16", "MANGOSIM_J": "4"},
		"-test.run=^TestTwoListenersSecondHangs$")
	if rc != 1 {
		t.Fatalf("probe run rc=%d, want 1\n%s", rc, out)
	}
	tt := testByName(rep, "TestTwoListenersSecondHangs")
	if tt == nil {
		t.Fatalf("TestTwoListenersSecondHangs missing from report\n%s", out)
	}
	var rec *execRecord
	for i := range tt.Seeds {
		if s := &tt.Seeds[i]; s.Class == clsFaultFail && s.FaultsInjected >= 2 {
			rec = s
			break
		}
	}
	if rec == nil {
		t.Fatalf("no fault-fail seed of TestTwoListenersSecondHangs with >= 2 faults\n%s", out)
	}

	pb, err := os.ReadFile(rec.FaultPlan)
	if err != nil {
		t.Fatal(err)
	}
	p, _, err := host.ParsePlan(pb)
	if err != nil {
		t.Fatal(err)
	}
	if p.Version != host.FSPlanVersion || planProfile(p) != "probe" { // every plan a run records is version 4, naming its profile
		t.Errorf("plan version=%d profile=%q, want %d and \"probe\" (args=%v)", p.Version, planProfile(p), host.FSPlanVersion, p.Args)
	}
	opts, err := execOptions(func(k string) string {
		return map[string]string{"MANGOSIM_PLAN": rec.FaultPlan}[k]
	})
	if err != nil || opts.faults != "probe" || opts.arm == nil || opts.arm.ProbeProb != 0.5 {
		t.Errorf("execOptions(MANGOSIM_PLAN): opts=%+v err=%v, want faults=\"probe\" and ProbeProb=0.5", opts, err)
	}

	rawTrace, err := os.ReadFile(rec.Trace)
	if err != nil {
		t.Fatal(err)
	}
	h, _, err := host.ReadTraceFile(rawTrace, host.TraceForRerun)
	if err != nil {
		t.Fatal(err)
	}
	xr, err := loadExecRun(rec.Trace, h, "", "", execHostWarn, false, &bytes.Buffer{})
	if err != nil {
		t.Fatalf("loadExecRun: %v", err)
	}
	reArm, _ := planArm(h.Plan, xr.prof, xr.tune)
	if xr.h.Exec["faults"] != "probe" || reArm.ProbeProb != 0.5 {
		t.Errorf("loadExecRun: faults=%q ProbeProb=%v, want \"probe\" and 0.5", xr.h.Exec["faults"], reArm.ProbeProb)
	}

	var so, se bytes.Buffer
	if rrc, _ := replayFile(rec.Trace, "", "", &so, &se); rrc != 1 || !strings.Contains(so.String(), "identical trace "+rec.TraceSHA256) {
		t.Errorf("mangosim replay: rc=%d\n%s%s", rrc, so.String(), se.String())
	}

	if prc, pr := replayExecProbePlan(t, wasm, rec.FaultPlan, "probe", "TestTwoListenersSecondHangs"); prc != 1 || pr.Seed != rec.Seed || pr.TraceSHA256 != rec.TraceSHA256 || pr.Class != clsFaultFail {
		t.Errorf("MANGOSIM_PLAN replay: rc=%d %+v; want seed %d trace %s fault-fail", prc, pr, rec.Seed, rec.TraceSHA256)
	}

	shrunk := filepath.Join(t.TempDir(), "shrunk.json")
	so.Reset()
	se.Reset()
	if src := shrinkCmd([]string{"-exec", rec.Trace, "-o", shrunk, "-budget", "20", "-q"}, &so, &se); src != 0 {
		t.Fatalf("mangosim shrink -exec: rc=%d\n%s%s", src, so.String(), se.String())
	}
	sb, err := os.ReadFile(shrunk)
	if err != nil {
		t.Fatal(err)
	}
	sp, _, err := host.ParsePlan(sb)
	if err != nil {
		t.Fatal(err)
	}
	if len(sp.Faults) != 1 || sp.Faults[0].Kind != host.FNetProbe || sp.Faults[0].Op != 1 || planProfile(sp) != "probe" {
		t.Errorf("shrunk plan = %+v (args=%v), want 1 net-probe op 1 under probe", sp.Faults, sp.Args)
	}
	if prc, pr := replayExecProbePlan(t, wasm, shrunk, "probe", "TestTwoListenersSecondHangs"); prc != 1 || pr.Class != clsFaultFail || pr.FaultsInjected != 1 || pr.FaultKinds != "1 net-probe" {
		t.Errorf("shrunk replay: rc=%d %+v, want fault-fail with 1 net-probe", prc, pr)
	}
}

func replayExecProbePlan(t *testing.T, wasm, plan, faults, test string) (int, *execRecord) {
	t.Helper()
	rc, out, rep := runExec(t, probeFixtureDir, wasm,
		map[string]string{"MANGOSIM_PLAN": plan, "MANGOSIM_FAULTS": faults},
		"-test.run=^"+test+"$")
	tt := testByName(rep, test)
	if tt == nil || len(tt.Seeds) != 1 {
		t.Fatalf("MANGOSIM_PLAN=%s: no single record for %s\n%s", plan, test, out)
	}
	return rc, &tt.Seeds[0]
}

// TestScaledCoversEveryProb sets every *Prob float64 field on execProfile
// (including Disk and Net) to a distinct value via reflection, scales by 2,
// and asserts each equals twice its source, plus checks boundary rates across
// all nested *Prob fields and MANGOSIM_FAULT_RATE.
func TestScaledCoversEveryProb(t *testing.T) {
	var walkProbFields func(v reflect.Value, prefix string, fn func(path string, f reflect.Value))
	walkProbFields = func(v reflect.Value, prefix string, fn func(path string, f reflect.Value)) {
		for i := 0; i < v.NumField(); i++ {
			f := v.Field(i)
			sf := v.Type().Field(i)
			path := sf.Name
			if prefix != "" {
				path = prefix + "." + sf.Name
			}
			switch f.Kind() {
			case reflect.Struct:
				walkProbFields(f, path, fn)
			case reflect.Float64:
				if strings.HasSuffix(sf.Name, "Prob") {
					fn(path, f)
				}
			}
		}
	}

	var p execProfile
	want := map[string]float64{}
	idx := 0
	walkProbFields(reflect.ValueOf(&p).Elem(), "", func(path string, f reflect.Value) {
		val := 0.11 + 0.01*float64(idx)
		idx++
		f.SetFloat(val)
		want[path] = val
	})
	if len(want) < 10 {
		t.Fatalf("found %d *Prob fields on execProfile, want at least 10", len(want))
	}
	q := p.scaled(2)
	walkProbFields(reflect.ValueOf(&q).Elem(), "", func(path string, f reflect.Value) {
		if got, exp := f.Float(), want[path]*2; got != exp {
			t.Errorf("%s after scaled(2) = %v, want %v", path, got, exp)
		}
	})

	if !reflect.DeepEqual(p.scaled(1), p) {
		t.Errorf("scaled(1) modified profile")
	}
	z := p.scaled(0)
	walkProbFields(reflect.ValueOf(&z).Elem(), "", func(path string, f reflect.Value) {
		if got := f.Float(); got != 0 {
			t.Errorf("scaled(0) %s = %v, want 0", path, got)
		}
	})
	hi := p.scaled(10)
	walkProbFields(reflect.ValueOf(&hi).Elem(), "", func(path string, f reflect.Value) {
		if got := f.Float(); got != 1 {
			t.Errorf("scaled(10) %s = %v, want 1", path, got)
		}
	})

	opts, err := execOptions(func(k string) string {
		return map[string]string{"MANGOSIM_FAULTS": "probe", "MANGOSIM_FAULT_RATE": "0.5"}[k]
	})
	if err != nil || opts.arm == nil || opts.arm.ProbeProb != 0.25 {
		t.Errorf("execOptions(probe, rate 0.5): opts=%+v err=%v, want ProbeProb=0.25", opts, err)
	}
}

// TestProfileHelpListsEveryProfile checks that profileHelp lists every key in
// execProfiles exactly once and marks the probe profile experimental with no
// disk or segment faults armed.
func TestProfileHelpListsEveryProfile(t *testing.T) {
	help := profileHelp()
	re := regexp.MustCompile(`(?m)^ {28}(\S+)`)
	var got []string
	for _, m := range re.FindAllStringSubmatch(help, -1) {
		got = append(got, m[1])
	}
	var want []string
	for k := range execProfiles {
		want = append(want, k)
	}
	sort.Strings(got)
	sort.Strings(want)
	if !slices.Equal(got, want) {
		t.Fatalf("profileHelp keys = %v, execProfiles keys = %v\n%s", got, want, help)
	}
	p, ok := execProfiles["probe"]
	if !ok {
		t.Fatal("execProfiles lacks \"probe\"")
	}
	if p.Stable {
		t.Errorf("probe profile Stable = true, want false (experimental)")
	}
	arm, err := newArm(p, faultTune{}, nil)
	if err != nil {
		t.Fatalf("newArm(probe): %v", err)
	}
	if arm.ProbeProb != 0.5 || p.Disk != (disk.Mode{}) || !reflect.ValueOf(p.Net).IsZero() {
		t.Errorf("probe profile = %+v (arm.ProbeProb=%v), want ProbeProb=0.5 with zero Disk and Net", p, arm.ProbeProb)
	}
}

// TestExecProbeUntagged pins that net-probe failures are never tagged
// fault-surfaced (no injectedText entry) and MANGOSIM_FAULTS_MIN=1 does not
// force a prober (MinDisk/MinNet stay false).
func TestExecProbeUntagged(t *testing.T) {
	if strs, ok := injectedText[host.FNetProbe]; ok {
		t.Errorf("injectedText[%q] = %v, want no entry", host.FNetProbe, strs)
	}
	out := []string{
		"=== RUN   TestA",
		"    a_test.go:9: read: connection reset by peer",
		"--- FAIL: TestA (0.00s)",
	}
	if faultSurfaced("TestA", out, errBlocks{rule: rulePlain}, []host.FaultEvent{{Kind: host.FNetProbe}}) {
		t.Errorf("faultSurfaced tagged a net-probe failure as fault-surfaced")
	}
	opts, err := execOptions(func(k string) string {
		return map[string]string{"MANGOSIM_FAULTS": "probe", "MANGOSIM_FAULTS_MIN": "1"}[k]
	})
	if err != nil || opts.arm == nil {
		t.Fatalf("execOptions(probe, min=1): %v", err)
	}
	if opts.arm.MinDisk || opts.arm.MinNet || opts.arm.ProbeProb != 0.5 {
		t.Errorf("probe + MIN=1: MinDisk=%v MinNet=%v ProbeProb=%v, want false/false/0.5", opts.arm.MinDisk, opts.arm.MinNet, opts.arm.ProbeProb)
	}
}

// TestExecProbePushCloseBeforeSYN is the regression test for the MinLat=0
// one-way push server whose listener closes before the prober's SYN pops:
// under MANGOSIM_FAULTS=probe it must count 0 injected faults (not 1
// net-probe), under MANGOSIM_PLAN with net-probe at op 0 mangosim exec must
// exit 2 (untaken), and the wait-before-close twin must be fault-fail with 1
// net-probe under both MinLat=0 and MinLat=1ms.
func TestExecProbePushCloseBeforeSYN(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a guest")
	}
	wasm := buildStdWasm(t, filepath.Join(testWd, probeFixtureDir), "net")

	// 1. MANGOSIM_FAULTS=probe (MinLat=0): TestPushCloseBeforeSYN must inject 0
	// faults across all seeds, while TestPushCloseAfterSYN is fault-fail.
	rc, out, rep := runExec(t, probeFixtureDir, wasm,
		map[string]string{"MANGOSIM_FAULTS": "probe", "MANGOSIM_SEEDS": "1:12", "MANGOSIM_J": "4"},
		"-test.run=^TestPushClose(Before|After)SYN$")
	if rc != 1 {
		t.Fatalf("probe sweep rc=%d, want 1\n%s", rc, out)
	}
	before := testByName(rep, "TestPushCloseBeforeSYN")
	if before == nil || len(before.Seeds) != 12 {
		t.Fatalf("TestPushCloseBeforeSYN = %+v, want 12 seeds\n%s", before, out)
	}
	for _, s := range before.Seeds {
		if s.FaultsInjected != 0 || s.FaultKinds != "" {
			t.Errorf("TestPushCloseBeforeSYN seed %d: FaultsInjected=%d FaultKinds=%q, want 0/\"\" (SYN never delivered)", s.Seed, s.FaultsInjected, s.FaultKinds)
		}
	}
	if !strings.Contains(out, "faults: 1 of 2 tests had no fault injected at any seed") {
		t.Errorf("summary did not report TestPushCloseBeforeSYN as 0-fault:\n%s", out)
	}
	after := testByName(rep, "TestPushCloseAfterSYN")
	if after == nil || after.Rollup != rollFaultFail {
		t.Fatalf("TestPushCloseAfterSYN = %+v, want fault-fail\n%s", after, out)
	}
	ff := firstSeed(after, clsFaultFail)
	if ff == nil || ff.FaultsInjected != 1 || ff.FaultKinds != "1 net-probe" || ff.Baseline != clsPass {
		t.Fatalf("TestPushCloseAfterSYN fault-fail seed = %+v, want 1 net-probe and pass baseline", ff)
	}

	// 2. MANGOSIM_PLAN with net-probe at accept op 0:
	//    - TestPushCloseBeforeSYN -> exit 2 (plan event untaken).
	//    - TestPushCloseAfterSYN  -> exit 1 (fault-fail, 1 net-probe taken).
	plan := &host.Plan{
		Format:  host.PlanFormat,
		Version: host.PlanVersion,
		Seed:    ff.Seed,
		Args:    []string{"MANGOSIM_FAULTS=probe"},
		Faults:  []host.FaultEvent{{ID: 0, Kind: host.FNetProbe, Nodes: []int{0}, Op: 0}},
	}
	planFile := filepath.Join(t.TempDir(), "probe-op0.json")
	if err := os.WriteFile(planFile, plan.Marshal(), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(filepath.Join(testWd, probeFixtureDir))
	env := map[string]string{"MANGOSIM_PLAN": planFile, "MANGOSIM_OUT": t.TempDir()}
	var eo, ee bytes.Buffer
	prc := execMain([]string{wasm, "-test.paniconexit0", "-test.timeout=10m0s", "-test.run=^TestPushCloseBeforeSYN$"}, func(k string) string { return env[k] }, &eo, &ee)
	if prc != 2 || !strings.Contains(ee.String(), "plan event 0 (net-probe at accept op 0)") {
		t.Fatalf("MANGOSIM_PLAN on TestPushCloseBeforeSYN: rc=%d, want 2 and untaken net-probe error\nstdout:\n%s\nstderr:\n%s", prc, eo.String(), ee.String())
	}
	if prc2, pr2 := replayExecProbePlan(t, wasm, planFile, "probe", "TestPushCloseAfterSYN"); prc2 != 1 || pr2.Class != clsFaultFail || pr2.FaultsInjected != 1 || pr2.FaultKinds != "1 net-probe" {
		t.Fatalf("MANGOSIM_PLAN on TestPushCloseAfterSYN: rc=%d %+v, want 1 / fault-fail / 1 net-probe", prc2, pr2)
	}

	// 3. Direct host.Run matrix on the compiled guest: MinLat 0 vs 1ms x
	//    TestPushCloseBeforeSYN vs TestPushCloseAfterSYN x drawn vs planned.
	wb, err := os.ReadFile(wasm)
	if err != nil {
		t.Fatal(err)
	}
	for _, minLat := range []time.Duration{0, time.Millisecond} {
		for _, tc := range []struct {
			test      string // guest test name
			wantTaken bool   // true = prober SYN reaches listener
		}{
			{"TestPushCloseBeforeSYN", false},
			{"TestPushCloseAfterSYN", true},
		} {
			for _, planned := range []bool{false, true} {
				arm := &host.Arm{
					On:        "=== RUN ",
					Off:       "--- ",
					Net:       host.NetConfig{MinLat: minLat, MaxLat: minLat},
					ProbeProb: 1,
				}
				if planned {
					arm.Ops = []host.FaultEvent{{ID: 3, Kind: host.FNetProbe, Nodes: []int{0}, Op: 0}}
					arm.OpsVersion = host.PlanVersion
				}
				r, err := host.Run(wb, host.Config{
					RunSpec: host.RunSpec{
						Seed:   1,
						Nodes:  1,
						StopAt: 30 * time.Second,
						Arm:    arm,
						Args:   func(int) []string { return []string{"-test.v=true", "-test.run=^" + tc.test + "$"} },
					},
				})
				if err != nil {
					t.Fatalf("minLat=%v %s planned=%v: %v", minLat, tc.test, planned, err)
				}
				if tc.wantTaken {
					if len(r.OpFaults) != 1 || r.OpFaults[0].Kind != host.FNetProbe || len(r.PlanUntaken) != 0 {
						t.Errorf("minLat=%v %s planned=%v: OpFaults=%v PlanUntaken=%v, want 1 net-probe / 0 untaken", minLat, tc.test, planned, r.OpFaults, r.PlanUntaken)
					}
					if !bytes.Contains(r.Trace, []byte("probe open to ")) || !bytes.Contains(r.Trace, []byte("server Close hung waiting for handlers")) {
						t.Errorf("minLat=%v %s planned=%v: missing probe open or hang:\n%s", minLat, tc.test, planned, r.Trace)
					}
				} else {
					if len(r.OpFaults) != 0 || bytes.Contains(r.Trace, []byte("probe open")) {
						t.Errorf("minLat=%v %s planned=%v: OpFaults=%v or probe open traced (want none):\n%s", minLat, tc.test, planned, r.OpFaults, r.Trace)
					}
					if planned && (len(r.PlanUntaken) != 1 || r.PlanUntaken[0].ID != 3 || r.PlanUntaken[0].Kind != host.FNetProbe) {
						t.Errorf("minLat=%v %s planned=true: PlanUntaken=%+v, want [ID:3 net-probe]", minLat, tc.test, r.PlanUntaken)
					}
					if !planned && len(r.PlanUntaken) != 0 {
						t.Errorf("minLat=%v %s planned=false: PlanUntaken=%+v, want empty", minLat, tc.test, r.PlanUntaken)
					}
				}
			}
		}
	}
}

// TestExecProbeSecondInFlightUntaken verifies that under an explicit
// MANGOSIM_PLAN with two net-probe events where prober 0 is delivered and
// prober 1 is still in flight when its listener/test ends, mangosim exec exits
// 2 (never 0) and names plan event 1.
func TestExecProbeSecondInFlightUntaken(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a guest")
	}
	wasm := buildStdWasm(t, filepath.Join(testWd, probeFixtureDir), "net")
	plan := &host.Plan{
		Format:  host.PlanFormat,
		Version: host.PlanVersion,
		Seed:    5,
		Args:    []string{"MANGOSIM_FAULTS=probe"},
		Faults: []host.FaultEvent{
			{ID: 0, Kind: host.FNetProbe, Nodes: []int{0}, Op: 0},
			{ID: 1, Kind: host.FNetProbe, Nodes: []int{0}, Op: 1},
		},
	}
	planFile := filepath.Join(t.TempDir(), "probe-op0-op1.json")
	if err := os.WriteFile(planFile, plan.Marshal(), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(filepath.Join(testWd, probeFixtureDir))
	env := map[string]string{"MANGOSIM_PLAN": planFile, "MANGOSIM_OUT": t.TempDir()}
	var eo, ee bytes.Buffer
	rc := execMain([]string{wasm, "-test.paniconexit0", "-test.timeout=10m0s", "-test.run=^TestTwoListenersSecondPushBeforeSYN$"}, func(k string) string { return env[k] }, &eo, &ee)
	if rc != 2 || !strings.Contains(ee.String(), "plan event 1 (net-probe at accept op 1)") {
		t.Fatalf("MANGOSIM_PLAN with 2nd prober untaken: rc=%d, want 2 naming plan event 1\nstdout:\n%s\nstderr:\n%s", rc, eo.String(), ee.String())
	}
}

// TestExecProbeUntakenReplay verifies Bug 2040-1 path 1 (mangosim replay): when
// an earlier prober is untaken (listener closed, subtest window-off, or
// stable-fail assertion), the recorded trace has no orphan prober lines and
// replays byte-identically under both mangosim replay (rc=1) and MANGOSIM_PLAN.
func TestExecProbeUntakenReplay(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a guest")
	}
	wasm := buildStdWasm(t, filepath.Join(testWd, probeFixtureDir), "net")
	for _, tc := range []struct {
		name      string // fixture test name
		seeds     string // MANGOSIM_SEEDS range
		wantClass string // expected failing seed class
	}{
		// Seeds 5..6 draw net-probe on both op 0 (untaken) and op 1 (taken).
		{"TestPushThenHang", "5:6", clsFaultFail},
		{"TestSubtestPushThenHang", "5:6", clsFaultFail},
		{"TestPushThenAssertionFail", "5:5", clsFail},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rc, out, rep := runExec(t, probeFixtureDir, wasm,
				map[string]string{"MANGOSIM_FAULTS": "probe", "MANGOSIM_SEEDS": tc.seeds, "MANGOSIM_J": "4"},
				"-test.run=^"+tc.name+"$")
			if rc != 1 {
				t.Fatalf("%s sweep rc=%d, want 1\n%s", tc.name, rc, out)
			}
			tt := testByName(rep, tc.name)
			if tt == nil {
				t.Fatalf("%s missing from report\n%s", tc.name, out)
			}
			checked := 0
			for i := range tt.Seeds {
				s := &tt.Seeds[i]
				if s.Class != tc.wantClass || s.Trace == "" {
					continue
				}
				checked++
				raw, err := os.ReadFile(s.Trace)
				if err != nil {
					t.Fatal(err)
				}
				if bytes.Contains(raw, []byte("refused at arrival")) {
					t.Errorf("%s seed %d: untaken prober left orphan 'refused at arrival' in trace", tc.name, s.Seed)
				}
				var so, se bytes.Buffer
				rrc, _ := replayFile(s.Trace, "", "", &so, &se)
				if rrc != 1 || !strings.Contains(so.String(), "identical trace "+s.TraceSHA256) {
					t.Fatalf("%s seed %d: mangosim replay rc=%d, want 1 + identical trace %s\nstdout: %s\nstderr: %s",
						tc.name, s.Seed, rrc, s.TraceSHA256, so.String(), se.String())
				}
				if s.FaultPlan != "" {
					prc, pr := replayExecProbePlan(t, wasm, s.FaultPlan, "probe", tc.name)
					if prc != 1 || pr.TraceSHA256 != s.TraceSHA256 {
						t.Fatalf("%s seed %d: MANGOSIM_PLAN replay rc=%d sha=%s, want 1 / %s",
							tc.name, s.Seed, prc, pr.TraceSHA256, s.TraceSHA256)
					}
				}
			}
			if checked == 0 {
				t.Fatalf("%s: no %s seed found\n%s", tc.name, tc.wantClass, out)
			}
		})
	}
}

// TestExecProbeUntakenPlanPort verifies Bug 2040-1 path 2 (MANGOSIM_PLAN on
// port-sensitive guests): an untaken prober must not increment armState.probes
// or shift probePort for subsequent delivered probers.
func TestExecProbeUntakenPlanPort(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a guest")
	}
	wasm := buildStdWasm(t, filepath.Join(testWd, probeFixtureDir), "net")

	// Even-port bug on listener 2 after untaken listener 1: without port shift,
	// listener 2's prober gets port 65535 (odd) and passes consistently; no seed
	// may fail in sweep while passing under MANGOSIM_PLAN (fail-open).
	rc, out, rep := runExec(t, probeFixtureDir, wasm,
		map[string]string{"MANGOSIM_FAULTS": "probe", "MANGOSIM_SEEDS": "5:8", "MANGOSIM_J": "4"},
		"-test.run=^TestPushThenPortShardedHang$")
	if tt := testByName(rep, "TestPushThenPortShardedHang"); tt != nil {
		for i := range tt.Seeds {
			s := &tt.Seeds[i]
			if s.Class == clsFaultFail && s.FaultPlan != "" {
				prc, pr := replayExecProbePlan(t, wasm, s.FaultPlan, "probe", "TestPushThenPortShardedHang")
				if prc != 1 || pr.Class != clsFaultFail {
					t.Fatalf("TestPushThenPortShardedHang seed %d: MANGOSIM_PLAN fail-open rc=%d class=%s (sweep was fault-fail)", s.Seed, prc, pr.Class)
				}
			}
		}
	}
	if rc != 0 {
		t.Fatalf("TestPushThenPortShardedHang: untaken prober shifted L2 remote port to even (rc=%d, want 0)\n%s", rc, out)
	}

	// Odd-port bug on listener 2 after untaken listener 1 (seed 5 draws both op 0
	// and op 1): sweep must fail with port 65535, and MANGOSIM_PLAN + mangosim
	// replay must reproduce identically.
	rcOdd, outOdd, repOdd := runExec(t, probeFixtureDir, wasm,
		map[string]string{"MANGOSIM_FAULTS": "probe", "MANGOSIM_SEEDS": "5:5", "MANGOSIM_J": "4"},
		"-test.run=^TestPushThenOddPortHang$")
	if rcOdd != 1 {
		t.Fatalf("TestPushThenOddPortHang sweep rc=%d, want 1\n%s", rcOdd, outOdd)
	}
	odd := firstSeed(testByName(repOdd, "TestPushThenOddPortHang"), clsFaultFail)
	if odd == nil {
		t.Fatalf("TestPushThenOddPortHang: no fault-fail seed\n%s", outOdd)
	}
	if prc, pr := replayExecProbePlan(t, wasm, odd.FaultPlan, "probe", "TestPushThenOddPortHang"); prc != 1 || pr.Class != clsFaultFail || pr.TraceSHA256 != odd.TraceSHA256 {
		t.Fatalf("TestPushThenOddPortHang MANGOSIM_PLAN: rc=%d %+v, want 1 / fault-fail / sha %s", prc, pr, odd.TraceSHA256)
	}
	var so, se bytes.Buffer
	if rrc, _ := replayFile(odd.Trace, "", "", &so, &se); rrc != 1 || !strings.Contains(so.String(), "identical trace "+odd.TraceSHA256) {
		t.Fatalf("TestPushThenOddPortHang replay: rc=%d\n%s%s", rrc, so.String(), se.String())
	}
}

// TestExecProbeUntakenShrink verifies Bug 2040-1 path 3 (mangosim shrink -exec):
// both when a sweep had an untaken prober before a port-sensitive failure and
// when shrinking makes an earlier prober untaken (TestCrashAndTwoProbersPanicAddr),
// shrink -exec exits 0 and its shrunk plan passes final verification.
func TestExecProbeUntakenShrink(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a guest")
	}
	wasm := buildStdWasm(t, filepath.Join(testWd, probeFixtureDir), "net")

	t.Run("untaken_before_port_panic", func(t *testing.T) {
		rc, out, rep := runExec(t, probeFixtureDir, wasm,
			map[string]string{"MANGOSIM_FAULTS": "probe", "MANGOSIM_SEEDS": "5:5", "MANGOSIM_J": "4"},
			"-test.run=^TestPushThenPortPeerHang$")
		if rc != 1 {
			t.Fatalf("sweep rc=%d, want 1\n%s", rc, out)
		}
		ff := firstSeed(testByName(rep, "TestPushThenPortPeerHang"), clsFaultFail)
		if ff == nil {
			t.Fatalf("no fault-fail seed\n%s", out)
		}
		shrunk := filepath.Join(t.TempDir(), "shrunk.json")
		var so, se bytes.Buffer
		if src := shrinkCmd([]string{"-exec", ff.Trace, "-o", shrunk, "-budget", "20", "-q"}, &so, &se); src != 0 {
			t.Fatalf("mangosim shrink -exec rc=%d, want 0\nstdout:\n%s\nstderr:\n%s", src, so.String(), se.String())
		}
		if prc, pr := replayExecProbePlan(t, wasm, shrunk, "probe", "TestPushThenPortPeerHang"); prc != 1 || pr.Class != clsFaultFail {
			t.Fatalf("shrunk replay rc=%d %+v, want 1 / fault-fail", prc, pr)
		}
	})

	t.Run("shrink_makes_prober_untaken", func(t *testing.T) {
		const crashDir = "testdata/exec/probe_crash"
		crashWasm := buildStdWasm(t, filepath.Join(testWd, crashDir), "net")
		rc, out, rep := runExec(t, crashDir, crashWasm,
			map[string]string{"MANGOSIM_FAULTS": "probe", "MANGOSIM_SEEDS": "1:30", "MANGOSIM_J": "4"},
			"-test.run=^TestCrashAndTwoProbersPanicAddr$")
		if rc != 1 {
			t.Fatalf("sweep rc=%d, want 1\n%s", rc, out)
		}
		tt := testByName(rep, "TestCrashAndTwoProbersPanicAddr")
		if tt == nil {
			t.Fatalf("missing test in report\n%s", out)
		}
		var rec *execRecord
		for i := range tt.Seeds {
			s := &tt.Seeds[i]
			if s.Class == clsFaultFail && strings.Contains(s.FaultKinds, "2 net-probe") && strings.Contains(s.FaultKinds, "crash-point") {
				rec = s
				break
			}
		}
		if rec == nil {
			t.Fatalf("no fault-fail seed with crash-point and 2 net-probe\n%s", out)
		}
		var so, se bytes.Buffer
		if rrc, _ := replayFile(rec.Trace, "", "", &so, &se); rrc != 1 || !strings.Contains(so.String(), "identical trace "+rec.TraceSHA256) {
			t.Fatalf("replay rc=%d, want 1 + identical trace\n%s%s", rrc, so.String(), se.String())
		}
		shrunk := filepath.Join(t.TempDir(), "shrunk.json")
		so.Reset()
		se.Reset()
		if src := shrinkCmd([]string{"-exec", rec.Trace, "-o", shrunk, "-budget", "20", "-q"}, &so, &se); src != 0 {
			t.Fatalf("mangosim shrink -exec rc=%d, want 0\nstdout:\n%s\nstderr:\n%s", src, so.String(), se.String())
		}
		prc, pout, prep := runExec(t, crashDir, crashWasm,
			map[string]string{"MANGOSIM_PLAN": shrunk, "MANGOSIM_FAULTS": "probe"},
			"-test.run=^TestCrashAndTwoProbersPanicAddr$")
		ptt := testByName(prep, "TestCrashAndTwoProbersPanicAddr")
		if prc != 1 || ptt == nil || len(ptt.Seeds) != 1 || ptt.Seeds[0].Class != clsFaultFail {
			t.Fatalf("shrunk replay rc=%d tt=%+v, want 1 / fault-fail\n%s", prc, ptt, pout)
		}
	})
}
