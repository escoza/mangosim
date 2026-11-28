package driver

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"go.escoza.com/mangosim/shard"
	"go.escoza.com/mangosim/sim"
)

// opsTarget is fakeTarget(true, true) with an Ops hook: seed s has 10*s
// client ops, except seed 7 (and seed 9: inconclusive, see its Check), which
// ran none. Seed 8 violates with 0 ops (a violation wins over the guard);
// seed 9 only warns, with 0 ops.
func opsTarget() Target[fakeReport] {
	tg := fakeTarget(true, true)
	tg.Check = func(tr []byte, s uint64, o sim.RaftOptions) (*fakeReport, error) {
		var r *fakeReport
		var err error
		switch s {
		case 8:
			r = &fakeReport{viol: []string{"other-class", "fake-class", "other-class"}}
		case 9:
			r = &fakeReport{warn: []string{"fake-warn"}}
		default:
			r, err = fakeCheck(tr, s, o)
		}
		if r != nil && s != 7 && s != 8 && s != 9 {
			r.ops = 10 * int(s)
		}
		return r, err
	}
	tg.Ops = func(r *fakeReport) int { return r.ops }
	return tg
}

// recVerdict is the verdict a record says, the inverse of record's mapping.
func recVerdict(r shard.Record) string {
	switch {
	case r.Error != "":
		return Errored
	case r.OK:
		return Clean
	case r.Violations > 0 && len(r.Known) > 0 && len(r.Inconclusive) > 0:
		return KnownWarn
	case r.Violations > 0 && len(r.Known) > 0:
		return Known
	case r.Violations > 0:
		return Violating
	case len(r.Inconclusive) > 0:
		return Inconclusive
	}
	return "?"
}

var stdoutSeedRE = regexp.MustCompile(`(?m)^(?:L(\d+) (\S+) |seed=(\d+) ERROR )`)

// -out D writes D/summary.jsonl: one record per seed, and the record's
// verdict is the stdout verdict, seed for seed (the run error and the
// guard's errored seed included); client_ops is the Ops count.
func TestMainRecordsMatchStdout(t *testing.T) {
	dir := t.TempDir()
	got, stderr, rc := sweepOut(t, opsTarget(), "-seeds", "1:9", "-j", "3", "-out", dir)
	if rc != 1 || stderr != "" {
		t.Fatalf("rc=%d stderr=%q\n%s", rc, stderr, got)
	}
	want := map[uint64]string{}
	for _, m := range stdoutSeedRE.FindAllStringSubmatch(got, -1) {
		if m[3] != "" {
			s, _ := strconv.ParseUint(m[3], 10, 64)
			want[s] = Errored
			continue
		}
		s, _ := strconv.ParseUint(m[1], 10, 64)
		want[s] = m[2]
	}
	if len(want) != 9 {
		t.Fatalf("stdout has %d seed lines, want 9:\n%s", len(want), got)
	}
	data, err := os.ReadFile(filepath.Join(dir, "summary.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	recs, err := shard.ReadSummary(data)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 9 || strings.Count(string(data), "\n") != 9 {
		t.Fatalf("%d records, want one line per seed:\n%s", len(recs), data)
	}
	seen := map[uint64]bool{}
	for _, r := range recs {
		if seen[r.Seed] {
			t.Errorf("seed %d twice", r.Seed)
		}
		seen[r.Seed] = true
		if v := recVerdict(r); v != want[r.Seed] {
			t.Errorf("seed %d: record says %s, stdout %s: %+v", r.Seed, v, want[r.Seed], r)
		}
		if r.Target != "raft" {
			t.Errorf("seed %d: target %q", r.Seed, r.Target)
		}
		wantOps := 10 * int(r.Seed)
		if r.Seed == 5 || r.Seed >= 7 {
			wantOps = 0
		}
		if r.ClientOps != wantOps {
			t.Errorf("seed %d: client_ops=%d, want %d", r.Seed, r.ClientOps, wantOps)
		}
	}
	// The stdout verdicts the guard and the records pin: 7 and 9 ran no
	// workload (errored), 8 violates with none (the violation wins).
	for s, v := range map[uint64]string{1: Known, 2: Inconclusive, 3: KnownWarn, 4: Clean, 5: Errored, 6: Violating, 7: Errored, 8: Violating, 9: Errored} {
		if want[s] != v {
			t.Errorf("stdout seed %d is %s, want %s", s, want[s], v)
		}
	}
	byseed := map[uint64]shard.Record{}
	for _, r := range recs {
		byseed[r.Seed] = r
	}
	if r := byseed[8]; !reflect.DeepEqual(r.Classes, []string{"fake-class", "other-class"}) || r.Violations != 2 {
		t.Errorf("seed 8: classes %q violations %d, want sorted distinct classes and their count", r.Classes, r.Violations)
	}
	if r := byseed[5]; r.Error != "fake\ncheck error" {
		t.Errorf("seed 5: error %q", r.Error)
	}
	if r := byseed[7]; r.Error != "vacuous: raft judged the run errored (client_ops=0)" {
		t.Errorf("seed 7: error %q", r.Error)
	}
	if r := byseed[3]; !reflect.DeepEqual(r.Inconclusive, []string{"fake-warn"}) || !reflect.DeepEqual(r.Known, []string{"drv-test-row"}) {
		t.Errorf("seed 3: %+v", r)
	}
}

// Without -out there is no records file; -out's records file is the only
// new file beside fail/ and known/.
func TestMainRecordsOnlyWithOut(t *testing.T) {
	dir := t.TempDir()
	h := filepath.Join(dir, "h")
	if _, _, rc := sweepOut(t, opsTarget(), "-seeds", "4:4", "-hashes", h); rc != 0 {
		t.Fatalf("rc=%d", rc)
	}
	ents, _ := os.ReadDir(dir)
	if len(ents) != 1 || ents[0].Name() != "h" {
		t.Fatalf("without -out the dir holds %v, want only the -hashes file", ents)
	}
}

// A records write error stops the sweep like an -out write error: exit 2,
// the error on stderr, no TOTAL. /dev/full fails every write (ENOSPC); a
// directory in the file's place fails the open, before any seed runs.
func TestMainRecordsWriteError(t *testing.T) {
	if _, err := os.Stat("/dev/full"); err != nil {
		t.Skip("no /dev/full")
	}
	dir := t.TempDir()
	if err := os.Symlink("/dev/full", filepath.Join(dir, "summary.jsonl")); err != nil {
		t.Fatal(err)
	}
	got, stderr, rc := sweepOut(t, opsTarget(), "-seeds", "4:6", "-out", dir)
	if rc != 2 || strings.Contains(got, "TOTAL") || !strings.HasPrefix(stderr, "fakesim: write ") || !strings.Contains(stderr, "no space left on device") {
		t.Fatalf("write error: rc=%d stderr=%q stdout:\n%s", rc, stderr, got)
	}
	dir2 := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir2, "summary.jsonl"), 0o755); err != nil {
		t.Fatal(err)
	}
	got, stderr, rc = sweepOut(t, opsTarget(), "-seeds", "4:4", "-out", dir2)
	if rc != 2 || got != "" || !strings.Contains(stderr, "summary.jsonl") {
		t.Fatalf("open error: rc=%d stderr=%q stdout:\n%s", rc, stderr, got)
	}
}

// guardOps: a count of 0 or less turns a clean or inconclusive seed
// Errored; a violating, known, known-warn or errored seed keeps its verdict;
// without Ops nothing changes. Counts -1, 0, 1 for every verdict.
func TestGuardOps(t *testing.T) {
	for _, v := range []string{Clean, Inconclusive, Violating, Known, KnownWarn, Errored} {
		for _, n := range []int{-1, 0, 1} {
			for _, hook := range []bool{true, false} {
				tg := fakeTarget(false, false)
				if hook {
					tg.Ops = func(*fakeReport) int { return n }
				}
				r := SeedResult[fakeReport]{Rep: &fakeReport{}, Verdict: v}
				guardOps(tg, &r)
				want, wantOps := v, 0
				if hook {
					wantOps = n
					if n <= 0 && (v == Clean || v == Inconclusive) {
						want = Errored
					}
				}
				if r.Verdict != want || r.Ops != wantOps {
					t.Errorf("%s ops=%d hook=%v: verdict %s ops %d, want %s %d", v, n, hook, r.Verdict, r.Ops, want, wantOps)
				}
			}
		}
	}
	// a run error: no report, the hook is not called
	tg := fakeTarget(false, false)
	tg.Ops = func(*fakeReport) int { panic("Ops called on a run error") }
	r := SeedResult[fakeReport]{Verdict: Errored, Err: fmt.Errorf("x")}
	guardOps(tg, &r)
}

// record of an unknown verdict is an error (never ok), and an inconclusive
// seed whose target names no warning class still says why.
func TestRecordFailsClosed(t *testing.T) {
	tg := fakeTarget(false, false)
	if r := record(tg, SeedResult[fakeReport]{Rep: &fakeReport{}, Verdict: "weird"}); r.OK || r.Error != `unknown verdict "weird"` {
		t.Errorf("unknown verdict: %+v", r)
	}
	if r := record(tg, SeedResult[fakeReport]{Rep: &fakeReport{}, Verdict: Inconclusive}); r.OK || !reflect.DeepEqual(r.Inconclusive, []string{Inconclusive}) {
		t.Errorf("inconclusive without classes: %+v", r)
	}
	if r := record(tg, SeedResult[fakeReport]{Rep: &fakeReport{}, Verdict: Violating}); r.OK || r.Violations != 1 || r.Classes != nil {
		t.Errorf("violating without classes: %+v", r)
	}
}
