package main

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"go.escoza.com/mangosim/host"
)

// faultCount sums FaultsInjected over one test's seeds.
func faultCount(tt *execTest) (n int) {
	for _, s := range tt.Seeds {
		n += s.FaultsInjected
	}
	return n
}

// replayIdentical replays a record from its trace (mangosim replay) and from
// its plan (MANGOSIM_PLAN) and checks both reproduce its trace hash. dir is
// the fixture package the record was recorded in: the plan replay runs in the
// same exec context (the trace hash covers the package it names, so a replay
// of a diskeio record through the faults fixture cannot reproduce it).
func replayIdentical(t *testing.T, dir, wasm string, rec *execRecord, test string) {
	t.Helper()
	if rec.Trace == "" || rec.FaultPlan == "" {
		t.Fatalf("seed %d class %s: no trace/plan to replay: %+v", rec.Seed, rec.Class, rec)
	}
	var so, se bytes.Buffer
	if rc, _ := replayFile(rec.Trace, "", "", &so, &se); rc == 3 || !strings.Contains(so.String(), "identical trace "+rec.TraceSHA256) {
		t.Errorf("mangosim replay %s: rc %d\n%s%s", rec.Trace, rc, so.String(), se.String())
	}
	if _, pr := replayPlan(t, dir, wasm, rec.FaultPlan, test); pr.Seed != rec.Seed || pr.TraceSHA256 != rec.TraceSHA256 || pr.Class != rec.Class {
		t.Errorf("MANGOSIM_PLAN replay of seed %d: %+v; want trace %s class %s", rec.Seed, pr, rec.TraceSHA256, rec.Class)
	}
}

// TestExecFaultRate: MANGOSIM_FAULT_RATE multiplies the profile's rates, so a
// test sees more faults; the rate is in the plan and the trace header, and
// both replays are identical. The baseline run is an explicit 1, not the
// unset default: unset now draws a rate per seed (TestExecFaultRateDraw*).
func TestExecFaultRate(t *testing.T) {
	wasm := faultsFixture(t)
	const run = "-test.run=^TestWriteFsyncRead$"
	env := func(rate string) map[string]string {
		e := map[string]string{"MANGOSIM_FAULTS": "disk", "MANGOSIM_SEEDS": "1:12", "MANGOSIM_J": "4"}
		if rate != "" {
			e["MANGOSIM_FAULT_RATE"] = rate
		} else {
			e["MANGOSIM_FAULT_RATE"] = "1"
		}
		return e
	}
	_, out, base := runExec(t, faultsDir, wasm, env(""), run)
	rc, out2, hi := runExec(t, faultsDir, wasm, env("10"), run)
	if rc != 1 {
		t.Fatalf("rate 10: exit %d\n%s", rc, out2)
	}
	b, h := testByName(base, "TestWriteFsyncRead"), testByName(hi, "TestWriteFsyncRead")
	if b == nil || h == nil {
		t.Fatalf("missing test\n%s\n%s", out, out2)
	}
	if fb, fh := faultCount(b), faultCount(h); fh <= fb || fh < 12 {
		t.Errorf("faults injected: rate 1 gave %d, rate 10 gave %d; want more", fb, fh)
	}
	// A rate of 0 injects nothing.
	_, _, zero := runExec(t, faultsDir, wasm, env("0"), run)
	if z := testByName(zero, "TestWriteFsyncRead"); z == nil || faultCount(z) != 0 || z.Rollup != rollStablePass {
		t.Errorf("rate 0: %+v", z)
	}
	rec := firstSeed(h, clsFaultFail)
	if rec == nil {
		t.Fatalf("rate 10: no fault-fail\n%s", out2)
	}
	// The multiplier is in the plan's args and the trace header.
	pb, err := os.ReadFile(rec.FaultPlan)
	if err != nil {
		t.Fatal(err)
	}
	plan, _, err := host.ParsePlan(pb)
	if err != nil {
		t.Fatal(err)
	}
	if got := planTune(plan); got.Rate != "10" || got.Min || planProfile(plan) != "disk" {
		t.Errorf("plan args %v: tune %+v", plan.Args, got)
	}
	tb, _ := os.ReadFile(rec.Trace)
	if !strings.Contains(string(tb), "fault_rate") || !strings.Contains(string(tb), `"10"`) {
		t.Errorf("trace header lacks fault_rate 10:\n%s", tb[:min(len(tb), 1500)])
	}
	replayIdentical(t, faultsDir, wasm, rec, "TestWriteFsyncRead")
	// Same rate, separate run: identical records.
	_, _, again := runExec(t, faultsDir, wasm, env("10"), run)
	for i, s := range h.Seeds {
		if a := testByName(again, "TestWriteFsyncRead").Seeds[i]; a.TraceSHA256 != s.TraceSHA256 {
			t.Errorf("seed %d: %s vs %s", s.Seed, a.TraceSHA256, s.TraceSHA256)
		}
	}
}

// TestExecFaultsMin: MANGOSIM_FAULTS_MIN=1 injects at least one fault at every
// seed of every disk fixture test that does disk ops in its window (and
// none in the one that does not), recorded in the plan, and replays
// identically. At the explicit rate 1: the test also pins that a run with
// the rate unset records no MANGOSIM_FAULT_RATE in its plan, and unset now
// draws a rate per seed (a seed that drew another rate records it).
func TestExecFaultsMin(t *testing.T) {
	wasm := faultsFixture(t)
	env := map[string]string{"MANGOSIM_FAULTS": "disk", "MANGOSIM_FAULTS_MIN": "1", "MANGOSIM_FAULT_RATE": "1", "MANGOSIM_SEEDS": "1:12", "MANGOSIM_J": "4"}
	rc, out, rep := runExec(t, faultsDir, wasm, env, "-test.run=^Test(WriteFsyncRead|IgnoresWriteErrors|NoIO)$")
	if rc != 1 {
		t.Fatalf("exit %d, want 1\n%s", rc, out)
	}
	kinds := map[string]bool{}
	for _, name := range []string{"TestWriteFsyncRead", "TestIgnoresWriteErrors"} {
		tt := testByName(rep, name)
		if tt == nil || len(tt.Seeds) != 12 {
			t.Fatalf("%s: %+v\n%s", name, tt, out)
		}
		for _, s := range tt.Seeds {
			if s.FaultsInjected < 1 {
				t.Errorf("%s seed %d: no fault injected: %+v", name, s.Seed, s)
			}
			for _, k := range strings.Split(s.FaultKinds, ", ") {
				kinds[strings.Fields(k + " x")[1]] = true
			}
		}
	}
	if !kinds["disk-eio"] || !kinds["disk-enospc"] {
		t.Errorf("the seed should pick both kinds over 12 seeds: %v", kinds)
	}
	if no := testByName(rep, "TestNoIO"); no == nil || faultCount(no) != 0 || no.Rollup != rollStablePass {
		t.Errorf("TestNoIO does no I/O in its window: %+v", no)
	}
	wf := testByName(rep, "TestWriteFsyncRead")
	rec := firstSeed(wf, clsFaultFail)
	if rec == nil {
		t.Fatalf("no fault-fail among %+v", wf.Seeds)
	}
	pb, err := os.ReadFile(rec.FaultPlan)
	if err != nil {
		t.Fatal(err)
	}
	plan, _, err := host.ParsePlan(pb)
	if got := planTune(plan); !got.Min || got.Rate != "1" {
		t.Errorf("plan args %v: tune %+v, want min with the run's explicit rate 1", plan.Args, got)
	}
	if tb, _ := os.ReadFile(rec.Trace); !strings.Contains(string(tb), "faults_min") {
		t.Errorf("trace header lacks faults_min")
	}
	replayIdentical(t, faultsDir, wasm, rec, "TestWriteFsyncRead")
	// Deterministic: a second run is record-for-record identical.
	_, _, again := runExec(t, faultsDir, wasm, env, "-test.run=^Test(WriteFsyncRead|IgnoresWriteErrors|NoIO)$")
	for _, tt := range rep.Tests {
		for i, s := range tt.Seeds {
			if a := testByName(again, tt.Name).Seeds[i]; a.TraceSHA256 != s.TraceSHA256 || a.FaultKinds != s.FaultKinds {
				t.Errorf("%s seed %d: %q %s vs %q %s", tt.Name, s.Seed, a.FaultKinds, a.TraceSHA256, s.FaultKinds, s.TraceSHA256)
			}
		}
	}
	// Both together.
	env["MANGOSIM_FAULT_RATE"] = "0"
	_, _, one := runExec(t, faultsDir, wasm, env, "-test.run=^TestWriteFsyncRead$")
	for _, s := range testByName(one, "TestWriteFsyncRead").Seeds {
		if s.FaultsInjected != 1 {
			t.Errorf("rate 0, min 1, seed %d: %d faults, want exactly 1", s.Seed, s.FaultsInjected)
		}
	}
}

// TestExecFaultsMinNet: MIN=1 on the net profile faults the first segment
// of a TCP test at every seed.
func TestExecFaultsMinNet(t *testing.T) {
	wasm := faultsFixture(t)
	_, out, rep := runExec(t, faultsDir, wasm, map[string]string{"MANGOSIM_FAULTS": "net", "MANGOSIM_FAULTS_MIN": "1", "MANGOSIM_SEEDS": "1:9", "MANGOSIM_J": "3"}, "-test.run=^TestTCPEcho$")
	tt := testByName(rep, "TestTCPEcho")
	if tt == nil || len(tt.Seeds) != 9 {
		t.Fatalf("%+v\n%s", tt, out)
	}
	for _, s := range tt.Seeds {
		if s.FaultsInjected < 1 || !strings.Contains(s.FaultKinds, "net-") {
			t.Errorf("seed %d: %+v", s.Seed, s)
		}
		if s.Class != clsPass {
			replayIdentical(t, faultsDir, wasm, &s, "TestTCPEcho")
		}
	}
}

// TestFaultRateScaling: the multiplier scales every probability, clamps to
// 1, and leaves latencies; invalid options are runner errors.
func TestFaultRateScaling(t *testing.T) {
	p := execProfiles["all"]
	if !reflect.DeepEqual(p.scaled(1), p) {
		t.Errorf("rate 1 changed the profile")
	}
	q := p.scaled(30)
	if q.Disk.EIOProb != 0.3 || q.Disk.ENOSPCProb != 0.15 || q.Net.DropProb != 1 || q.Net.SlowProb != 1 || q.Net.ResetProb != 0.15 || q.Net.LossProb != 0.06 {
		t.Errorf("rate 30: %+v", q)
	}
	if q.Disk.FsyncLat != p.Disk.FsyncLat || q.Net.RTO != p.Net.RTO || q.Net.SlowLat != p.Net.SlowLat || q.Net.MaxLat != p.Net.MaxLat {
		t.Errorf("rate 30 changed a latency: %+v", q)
	}
	if z := p.scaled(0); z.Disk.EIOProb != 0 || z.Net.DropProb != 0 {
		t.Errorf("rate 0: %+v", z)
	}
	dir := t.TempDir()
	plan := filepath.Join(dir, "p.json")
	pl := &host.Plan{Format: host.PlanFormat, Version: host.PlanVersion, Seed: 3, Args: []string{"MANGOSIM_FAULTS=disk", "MANGOSIM_FAULT_RATE=4"},
		Faults: []host.FaultEvent{{ID: 0, Kind: host.FDiskEIO, Nodes: []int{0}, Op: 1}}}
	os.WriteFile(plan, pl.Marshal(), 0o644)
	for _, c := range []struct {
		env  map[string]string
		want string
	}{
		{map[string]string{"MANGOSIM_FAULTS": "disk", "MANGOSIM_FAULT_RATE": "-1"}, "want a number >= 0"},
		{map[string]string{"MANGOSIM_FAULTS": "disk", "MANGOSIM_FAULT_RATE": "NaN"}, "want a number >= 0"},
		{map[string]string{"MANGOSIM_FAULTS": "disk", "MANGOSIM_FAULT_RATE": "x"}, "want a number >= 0"},
		{map[string]string{"MANGOSIM_FAULTS": "disk", "MANGOSIM_FAULTS_MIN": "2"}, "MANGOSIM_FAULTS_MIN"},
		{map[string]string{"MANGOSIM_FAULT_RATE": "3"}, "need a MANGOSIM_FAULTS profile"},
		{map[string]string{"MANGOSIM_PLAN": plan, "MANGOSIM_FAULT_RATE": "5"}, "differ from the plan"},
		{map[string]string{"MANGOSIM_PLAN": plan, "MANGOSIM_FAULTS_MIN": "1"}, "differ from the plan"},
	} {
		_, err := execOptions(func(k string) string { return c.env[k] })
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%v: error %v, want %q", c.env, err, c.want)
		}
	}
	// The plan's rate is used, and may be repeated.
	for _, e := range []map[string]string{{"MANGOSIM_PLAN": plan}, {"MANGOSIM_PLAN": plan, "MANGOSIM_FAULT_RATE": "4.0"}} {
		o, err := execOptions(func(k string) string { return e[k] })
		if err != nil || o.tune.Rate != "4" || o.arm.Disk.EIOProb != 0.04 {
			t.Errorf("%v: %+v, %v", e, o, err)
		}
	}
	if o, err := execOptions(func(k string) string {
		return map[string]string{"MANGOSIM_FAULTS": "net", "MANGOSIM_FAULTS_MIN": "1"}[k]
	}); err != nil || !o.arm.MinNet || o.arm.MinDisk {
		t.Errorf("net min: %+v, %v", o, err)
	}
}
