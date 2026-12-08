package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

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
	script := "eval \"$MANGOSIM_ENV\"\nexec go test -count=1 -exec \"$MANGOSIM_BIN exec\" \"$@\"\n"
	c := exec.Command("sh", append([]string{"-c", script, "sh"}, args...)...)
	c.Dir = dir
	env := append(os.Environ(), "MANGOSIM_ENV="+envOut, "MANGOSIM_BIN="+bin, "MANGOSIM_OUT="+outDir)
	for k, v := range extraEnv {
		env = append(env, k+"="+v)
	}
	c.Env = env
	b, err := c.CombinedOutput()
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
	if p.Version != host.PlanVersion || planProfile(p) != "probe" {
		t.Errorf("plan version=%d profile=%q, want %d and \"probe\" (args=%v)", p.Version, planProfile(p), host.PlanVersion, p.Args)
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
	xr, err := loadExecRun(rec.Trace, h, "", &bytes.Buffer{})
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
