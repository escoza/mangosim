package main

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"
	"time"

	"go.escoza.com/mangosim/guide"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/internal/raftcmd"
	"go.escoza.com/mangosim/nightly"
	"go.escoza.com/mangosim/raftguest/scenario"
	"go.escoza.com/mangosim/shard"
	"go.escoza.com/mangosim/sim"
	"go.escoza.com/mangosim/targets/memberlist"
	"go.escoza.com/mangosim/targets/nsq"
	"go.escoza.com/mangosim/targets/pebble"
	"go.escoza.com/mangosim/targets/raft"
	"go.escoza.com/mangosim/viewer"
)

// `mangosim view` reads every faults.json mangosim writes. Each writer is
// driven through its own code, never a hand-written file: the bytes it writes
// land beside a trace as a sweep stores them, and readRecorded must read
// them. A plan is marked as one and a no-plan note carries its reason; both
// say nothing about the verdict, whatever it was (the bytes do not depend on
// it). The writers that need no guest run here, under -short too; the ones
// that build a guest (the sim sweep's record for each verdict, raftsim's
// -faultsout) are TestViewRecordSweepWriters.
func TestViewRecordWriters(t *testing.T) {
	plan := planFor(t, 7)
	// PlanFor refuses a -branch, and a sweep target then writes the error in
	// the plan's place (targets/raft and the nightly cases' Artifacts).
	branched := sim.Defaults()
	branched.Branch = &host.Branch{At: time.Second}
	isPlan := viewer.Recorded{Source: recordFile, Plan: true}
	noPlan := viewer.Recorded{Source: recordFile, NoPlan: "fault plans do not support -branch"}
	type writer struct {
		name string
		run  func(t *testing.T, dir string) string // the writer, writing under dir; the directory holding its faults.json, "" when it wrote none
		want viewer.Recorded
	}
	for _, w := range []writer{
		{"guide saveFail", func(t *testing.T, dir string) string {
			if err := saveFail(dir, guide.Record{I: 3, Bad: true}, plan); err != nil {
				t.Fatal(err)
			}
			return filepath.Join(dir, "fail", "3")
		}, isPlan},
		{"exec writePlanFile", func(t *testing.T, dir string) string {
			if _, err := writePlanFile(dir, plan); err != nil {
				t.Fatal(err)
			}
			return dir
		}, isPlan},
		{"raft target Artifacts", artifacts(raft.New(sim.SeedSpec{O: sim.Defaults()}), 7), isPlan},
		{"raft target Artifacts, no plan", artifacts(raft.New(sim.SeedSpec{O: branched}), 7), noPlan},
		// The nightly cases are a shard whose seeds are case indexes: seed 0 is the one case.
		{"nightly cases Artifacts", artifacts(&caseTarget{cases: []*caseSpec{{Case: nightly.Case{Name: "c", Seed: 7}, opts: sim.Defaults(), seed: 7, target: "raft"}}}, 0), isPlan},
		{"nightly cases Artifacts, no plan", artifacts(&caseTarget{cases: []*caseSpec{{Case: nightly.Case{Name: "c", Seed: 7}, opts: branched, seed: 7, target: "raft"}}}, 0), noPlan},
		{"pebble target Artifacts", artifacts(pebble.New(sim.SeedSpec{O: sim.Defaults()}), 7), isPlan},
		{"nsq target Artifacts", artifacts(nsq.New(sim.SeedSpec{O: sim.Defaults()}), 7), isPlan},
		{"memberlist target Artifacts", artifacts(memberlist.New(sim.SeedSpec{O: sim.Defaults()}), 7), isPlan},
	} {
		dir := t.TempDir()
		at := w.run(t, dir)
		if at == "" {
			t.Errorf("%s: no faults.json written", w.name)
			continue
		}
		rec, err := readRecorded(at, nil)
		if err != nil {
			t.Errorf("%s: %v\n%s", w.name, err, faultsJSONAt(t, at))
			continue
		}
		if !reflect.DeepEqual(rec, w.want) {
			t.Errorf("%s: read %+v, want %+v", w.name, rec, w.want)
		}
	}
}

// The writers that build a guest: the sim sweep's own record (sim.faultsJSON)
// for a clean, a violating and an inconclusive seed, read by readRecorded and
// by `mangosim view` on the trace it was written beside; and raftsim's
// -faultsout.
func TestViewRecordSweepWriters(t *testing.T) {
	if testing.Short() {
		t.Skip("builds wasm guests and sweeps")
	}
	for _, c := range []struct {
		mode string // the evguest's mode
		seed uint64
		file bool   // the sweep stored the seed's faults.json
		hit  bool   // the record holds a violation
		inc  bool   // the record holds an inconclusive note
		page string // the page's run record state
	}{
		{"ok", 1, false, false, false, ""},
		// dup prints the malformed line too: the record holds the hit and the note, and the hit wins.
		{"dup", 3, true, true, true, "failed"},
		{"malformed", 2, true, false, true, "inconclusive"},
	} {
		scen := evSweep(t, c.mode, c.seed)
		fail := filepath.Join(scen, "fail", strconv.FormatUint(c.seed, 10))
		_, statErr := os.Stat(filepath.Join(fail, recordFile))
		switch {
		case !c.file && !errors.Is(statErr, fs.ErrNotExist):
			t.Errorf("%s seed %d: a clean seed stored a faults.json (stat: %v), want none", c.mode, c.seed, statErr)
			continue
		case c.file && statErr != nil:
			t.Errorf("%s seed %d: faults.json: %v", c.mode, c.seed, statErr)
			continue
		case !c.file:
			continue // nothing beside a clean seed's trace: no file view could refuse
		}
		rec, err := readRecorded(fail, nil)
		if err != nil {
			t.Errorf("%s seed %d: %v\n%s", c.mode, c.seed, err, faultsJSONAt(t, fail))
			continue
		}
		if rec.Source != recordFile || rec.Plan || rec.NoPlan != "" || !rec.HasSeed || rec.Seed != c.seed || (len(rec.Hits) > 0) != c.hit || (len(rec.Inconclusive) > 0) != c.inc {
			t.Errorf("%s seed %d: read %+v, want a seed-%d record with hit=%v inconclusive=%v", c.mode, c.seed, rec, c.seed, c.hit, c.inc)
		}
		var so, se bytes.Buffer
		out := filepath.Join(t.TempDir(), "seed.html")
		if rc := viewCmd([]string{"-o", out, filepath.Join(fail, "trace.txt")}, &so, &se); rc != 0 {
			t.Errorf("%s seed %d: mangosim view: rc=%d\n%s", c.mode, c.seed, rc, se.String())
			continue
		}
		b, err := os.ReadFile(out)
		if err != nil {
			t.Fatal(err)
		}
		if m := pageModel(t, string(b)); m.Run.State != c.page || m.Run.Seed != c.seed || !m.Run.SeedChecked {
			t.Errorf("%s seed %d: page run record %+v, want state %q and the seed checked", c.mode, c.seed, m.Run, c.page)
		}
	}

	// raftsim -faultsout writes the run's plan where it is told, before the
	// run. A fault-free 6 s run keeps it quick and not vacuous (a shorter one
	// runs no op and exits 2); the plan is the same shape.
	wasmPath, _ := buildRaft(t)
	dir := t.TempDir()
	var so, se bytes.Buffer
	if rc := raftcmd.Main([]string{"-wasm", wasmPath, "-seed", "7", "-faults", "0", "-stop", "6s", "-faultsout", filepath.Join(dir, recordFile)}, &so, &se); rc != 0 && rc != 1 {
		t.Fatalf("raftsim -faultsout: rc=%d\n%s%s", rc, so.String(), se.String())
	}
	rec, err := readRecorded(dir, nil)
	if err != nil {
		t.Fatalf("raftsim -faultsout: %v\n%s", err, faultsJSONAt(t, dir))
	}
	if want := (viewer.Recorded{Source: recordFile, Plan: true}); !reflect.DeepEqual(rec, want) {
		t.Errorf("raftsim -faultsout: read %+v, want %+v", rec, want)
	}
}

// artifacts runs a shard target's Artifacts for seed (for the nightly cases,
// the case's index) and the zero outcome, and stores what it returns under
// dir/fail/<seed> as a sweep does.
func artifacts(tg shard.Target, seed uint64) func(t *testing.T, dir string) string {
	return func(t *testing.T, dir string) string {
		files := tg.Artifacts(seed, &shard.Outcome{})
		d := filepath.Join(dir, "fail", strconv.FormatUint(seed, 10))
		if _, ok := files[recordFile]; !ok {
			return ""
		}
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		for name, b := range files {
			if err := os.WriteFile(filepath.Join(d, name), b, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return d
	}
}

// planFor is a fault plan as the sweep targets generate one for a seed under
// the default options (no guest needed: without -swarm the draw resolves
// alone).
func planFor(t *testing.T, seed uint64) *host.Plan {
	t.Helper()
	p, err := scenario.PlanFor(seed, sim.Defaults(), scenario.GuestOf(nil))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// evSweep sweeps the evguest (sim/testdata/evguest) in mode over seed only,
// through the real sweep (sim.Sweep), and returns the scenario directory:
// fail/<seed>/{trace.txt,faults.json,report.txt} under it when the seed was
// not clean. Must run from the package directory (the guest path is relative
// to it) and before any t.Chdir.
func evSweep(t *testing.T, mode string, seed uint64) string {
	t.Helper()
	if testing.Short() {
		t.Skip("builds a wasm guest and sweeps")
	}
	t.Setenv("MANGOSIM_CACHE", "off")
	t.Setenv("GOTMPDIR", filepath.Clean(t.TempDir())) // a clean work dir, see TestMangosimTestEndToEnd
	s := sim.Scenario{Name: "ev-" + mode, Guest: filepath.Join("..", "..", "sim", "testdata", "evguest"), Nodes: 1, Stop: time.Second,
		Args: func(int) []string { return []string{"-mode", mode} }}
	out := t.TempDir()
	if _, err := sim.Sweep(s, sim.Options{A: seed, B: seed, Jobs: 1, Out: out}); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(out, s.Name)
}

// faultsJSONAt returns the faults.json in dir for a failure message.
func faultsJSONAt(t *testing.T, dir string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, recordFile))
	if err != nil {
		return err.Error()
	}
	return string(b)
}
