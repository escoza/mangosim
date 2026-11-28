package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/checker"
	"go.escoza.com/mangosim/shard"
)

// sweepRecords is the summary.jsonl of the one shard a sweep wrote to dir.
func sweepRecords(t *testing.T, dir string) []shard.Record {
	t.Helper()
	sd := shardDirs(t, dir)
	if len(sd) != 1 {
		t.Fatalf("shard dirs under %s: %v, want 1", dir, sd)
	}
	b, err := os.ReadFile(filepath.Join(sd[0], "summary.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	recs, err := shard.ReadSummary(b)
	if err != nil {
		t.Fatal(err)
	}
	return recs
}

// A vacuous seed is errored in summary.jsonl and the sweep, never ok:
// the real raft guest given a flag it does not define (every node exits 2
// at boot, as the etcdraft guest did under -liveness), and a run that stops
// before the client starts (ops=0). The summary line starts with the
// WARNING and counts the errors; a run with a workload stays ok.
func TestSweepVacuousIsErrored(t *testing.T) {
	wasmPath, _ := buildRaft(t)
	cases := []struct {
		name   string
		opts   []string
		reason string // substring of every record's error; "" = the seed is ok
	}{
		{"guest rejects a flag", []string{"-faults", "0", "-stop", "6s", "-args", "-no-such-flag"}, "n0.0 exited 2 at 0s, before the first client op"},
		{"ops=0", []string{"-faults", "0", "-stop", "1s"}, checker.VacuousNoOps},
		{"control", []string{"-faults", "0", "-stop", "6s"}, ""},
	}
	for _, c := range cases {
		dir := t.TempDir()
		rc, so, se := sweep(t, wasmPath, dir, "1:2", c.opts)
		recs := sweepRecords(t, dir)
		if len(recs) != 2 {
			t.Fatalf("%s: %d records, want 2", c.name, len(recs))
		}
		if c.reason == "" {
			if rc != 0 || strings.Contains(so, "WARNING") || !strings.Contains(so, " errors=0 inconclusive=0 ") {
				t.Fatalf("%s: rc=%d, want 0 and no WARNING\nstdout: %s\nstderr: %s", c.name, rc, so, se)
			}
			for _, r := range recs {
				if !r.OK || r.Error != "" || !strings.Contains(r.Summary, "ops=") || strings.Contains(r.Summary, "ops=0 ") {
					t.Fatalf("%s: record %+v, want ok with ops", c.name, r)
				}
			}
			continue
		}
		if rc != 2 || !strings.HasPrefix(so, "WARNING: 2 of 2 seeds errored (100.0%") || !strings.Contains(so, " errors=2 ") {
			t.Fatalf("%s: rc=%d, want 2 with the WARNING first and errors=2\nstdout: %s\nstderr: %s", c.name, rc, so, se)
		}
		for _, r := range recs {
			if r.OK || !strings.Contains(r.Error, c.reason) {
				t.Fatalf("%s: seed %d ok=%v error=%q, want errored with %q", c.name, r.Seed, r.OK, r.Error, c.reason)
			}
		}
	}
}

// A vacuous seed that also has violations stays bad (the `!r.Bad` guard in
// the raft target's Run), never errored: the real raft guest given -storefault
// bogus prints FATAL and exits 2 at boot, so the run is vacuous and has
// guest-fatal violations. The vacuous reasons ride along in inconclusive,
// the seed is not in errors, and its trace and artifacts are kept.
func TestSweepVacuousAndBadStaysBad(t *testing.T) {
	wasmPath, _ := buildRaft(t)
	dir := t.TempDir()
	rc, so, se := sweep(t, wasmPath, dir, "1:2", []string{"-faults", "0", "-stop", "6s", "-args", "-storefault bogus", "-no-relax-check"})
	if rc != 0 || !strings.Contains(so, " bad=2 [1 2] errors=0 ") || strings.Contains(so, "WARNING") {
		t.Fatalf("rc=%d, want 0 with bad=2 [1 2] errors=0 and no WARNING\nstdout: %s\nstderr: %s", rc, so, se)
	}
	recs := sweepRecords(t, dir)
	if len(recs) != 2 {
		t.Fatalf("%d records, want 2", len(recs))
	}
	for _, r := range recs {
		if r.OK || r.Error != "" || r.Violations == 0 {
			t.Fatalf("seed %d: ok=%v error=%q violations=%d, want bad with violations and no error", r.Seed, r.OK, r.Error, r.Violations)
		}
		if !strings.Contains(strings.Join(r.Inconclusive, "|"), "exited 2 at 0s, before the first client op") {
			t.Fatalf("seed %d: inconclusive %q lacks the vacuous reason", r.Seed, r.Inconclusive)
		}
	}
}

// A non-vacuous inconclusive seed (porcupine Unknown, forced with a tiny
// LinTimeout) is not ok: ok:false with the reasons in inconclusive, its trace
// kept under fail/<seed>/, inconclusive=N on the shard line and exit 2.
// The recording is `r.Inconclusive = ...` in the raft target's Run.
func TestSweepInconclusiveNotOK(t *testing.T) {
	wasmPath, _ := buildRaft(t)
	defer func(d time.Duration) { checker.LinTimeout = d }(checker.LinTimeout)
	checker.LinTimeout = time.Nanosecond
	for try := 0; try < 5; try++ {
		dir := t.TempDir()
		rc, so, se := sweep(t, wasmPath, dir, "1:3", []string{"-faults", "0", "-stop", "6s"})
		recs := sweepRecords(t, dir)
		var n int
		for _, r := range recs {
			if len(r.Inconclusive) == 0 {
				if !r.OK {
					t.Fatalf("seed %d: not ok without a reason: %+v", r.Seed, r)
				}
				continue
			}
			n++
			_, terr := os.Stat(filepath.Join(shardDirs(t, dir)[0], "fail", fmt.Sprint(r.Seed), "trace.txt"))
			if r.OK || r.Error != "" || terr != nil || !strings.Contains(strings.Join(r.Inconclusive, "|"), "linearizability check timed out") {
				t.Fatalf("seed %d: ok=%v error=%q trace err=%v inconclusive=%q, want not ok, reasons, trace kept", r.Seed, r.OK, r.Error, terr, r.Inconclusive)
			}
		}
		if n == 0 {
			continue // porcupine finished inside 1ns on every seed; try again
		}
		if rc != 2 || !strings.Contains(so, fmt.Sprintf(" inconclusive=%d ", n)) {
			t.Fatalf("rc=%d, want 2 and inconclusive=%d on the shard line\nstdout: %s\nstderr: %s", rc, n, so, se)
		}
		return
	}
	t.Fatal("no seed recorded an inconclusive reason with LinTimeout=1ns (porcupine never timed out, or the sweep dropped the reason)")
}
