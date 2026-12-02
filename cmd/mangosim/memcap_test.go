package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.escoza.com/mangosim/checker"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/internal/raftcmd"
	"go.escoza.com/mangosim/raftguest/scenario"
	"go.escoza.com/mangosim/shard"
	"go.escoza.com/mangosim/shard/shardtest"
	"go.escoza.com/mangosim/sim"
	"go.escoza.com/mangosim/targets/raft"
)

// raft.Outcome carries the -mem cap class of host.Result.MemCapHit (B2,
// shard.MemCapReasons, through shard.FromRun and the runner's seal) and
// keeps the trace of such a seed; a run the cap refused nothing has no
// reason and no kept trace.
func TestRaftOutcomeMemCap(t *testing.T) {
	for _, tc := range []struct {
		hit   []string
		want  string
		trace bool
	}{
		{nil, "[]", false},
		{[]string{"n2.0"}, "[memory cap: n2.0]", true}, // one hit, the common case, keeps its trace too
		{[]string{"n1.0", "n1.2"}, "[memory cap: n1.0 memory cap: n1.2]", true},
	} {
		out := &scenario.Outcome{Result: &host.Result{Trace: []byte("t\n"), MemCapHit: tc.hit}, Report: &checker.Report{}}
		r := raft.Outcome(out)
		if (r.Trace != nil) != tc.trace {
			t.Errorf("hit %q: trace kept %v, want %v", tc.hit, r.Trace != nil, tc.trace)
		}
		rec, _ := shardtest.Record(t, r)
		if got := fmt.Sprint(rec.Inconclusive); got != tc.want || rec.Violations > 0 || rec.OK == tc.trace {
			t.Errorf("hit %q: inconclusive %s violations %d ok %v, want %s, none, ok %v", tc.hit, got, rec.Violations, rec.OK, tc.want, !tc.trace)
		}
	}
}

// memCapRow is the one record in a one-seed sweep's summary.jsonl.
func memCapRow(t *testing.T, dir string) shard.Record {
	t.Helper()
	dirs := shardDirs(t, dir)
	if len(dirs) != 1 {
		t.Fatalf("shard dirs %v, want 1", dirs)
	}
	b, err := os.ReadFile(filepath.Join(dirs[0], "summary.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	recs, err := shard.ReadSummary(b)
	if err != nil || len(recs) != 1 {
		t.Fatalf("summary.jsonl: %d records, %v", len(recs), err)
	}
	return recs[0]
}

// A seed whose guests the -mem cap killed is never clean through the real
// sweep path (target.Run, then sweepCmd): at -mem 12 seed 415's guests die
// of the cap, and the record is not ok, carries a "memory cap: " reason and
// the sweep exits 2. Control: at -mem 16 the cap refuses nothing and the
// same seed violates (bad, exit 0 as for every bad seed).
func TestSweepMemCapNeverClean(t *testing.T) {
	wasmPath, wasm := buildRaft(t)
	o := sim.Defaults()
	o.MemMiB = 12
	out, err := raft.New(sim.SeedSpec{Wasm: wasm, O: o, NoRelax: true}).Run(415)
	if err != nil {
		t.Fatal(err)
	}
	if out.Bad || !shard.MemCapped(out.Inconclusive) || out.Trace == nil {
		t.Errorf("-mem 12 seed 415 target.Run: bad=%v inconclusive=%q trace kept %v, want a memory cap reason and the trace", out.Bad, out.Inconclusive, out.Trace != nil)
	}

	dir := t.TempDir()
	rc, so, se := sweep(t, wasmPath, dir, "415:415", nil, "-mem", "12", "-no-relax-check")
	r := memCapRow(t, dir)
	if rc != 2 || r.OK || !shard.MemCapped(r.Inconclusive) {
		t.Errorf("sweep -mem 12 seed 415: rc=%d ok=%v inconclusive=%q, want rc 2, not ok, a memory cap reason\nstdout: %s\nstderr: %s", rc, r.OK, r.Inconclusive, so, se)
	}

	dir = t.TempDir()
	rc, so, se = sweep(t, wasmPath, dir, "415:415", nil, "-mem", "16", "-no-relax-check")
	r = memCapRow(t, dir)
	if rc != 0 || r.OK || r.Violations == 0 || shard.MemCapped(r.Inconclusive) {
		t.Errorf("control sweep -mem 16 seed 415: rc=%d ok=%v violations=%d inconclusive=%q, want a bad seed with no memory cap reason\nstdout: %s\nstderr: %s", rc, r.OK, r.Violations, r.Inconclusive, so, se)
	}
}

// `mangosim raftsim -mem 12` judges a capped run as never clean, for one
// seed and for -sweep: the "memory cap: " reason is printed; one seed exits
// 2, and the sweep lists the seeds as inconclusive=3 (raftsim's -sweep exits
// 0 on inconclusive seeds by its own contract, raftcmd tally.suffix).
// Control: the same seed without -mem violates, exit 1.
func TestRaftsimMemCapExit(t *testing.T) {
	wasmPath, _ := buildRaft(t)
	for _, tc := range []struct {
		args   []string
		want   int
		reason bool
		line   string // a line stdout must hold; "" = none
	}{
		{[]string{"-seed", "415", "-mem", "12"}, 2, true, "this is not a pass, exit 2"},
		{[]string{"-sweep", "1:3", "-mem", "12", "-j", "2"}, 0, true, " inconclusive=3 [1 2 3]"},
		{[]string{"-seed", "415"}, 1, false, "VIOLATIONS="},
	} {
		var so, se bytes.Buffer
		rc := raftcmd.Main(append([]string{"-wasm", wasmPath}, tc.args...), &so, &se)
		all := so.String() + se.String()
		if rc != tc.want || strings.Contains(all, shard.MemCapPrefix) != tc.reason || !strings.Contains(so.String(), tc.line) {
			t.Errorf("raftsim %v: rc=%d, want %d; want reason printed %v\nstdout:\n%s\nstderr:\n%s", tc.args, rc, tc.want, tc.reason, so.String(), se.String())
		}
	}
}
