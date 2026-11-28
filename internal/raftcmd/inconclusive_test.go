package raftcmd

import (
	"slices"
	"strings"
	"testing"
)

// No test here drives a real run to an inconclusive verdict through the
// binary, because no deterministic one exists: the host refuses a liveness
// core that is not a quorum before the run starts (host/liveness.go,
// "host: liveness core %v: want %d to %d of %d servers"), a healthy guest
// cannot produce an unreadable trace line (checker SPEC invariant 22), and
// a porcupine timeout is wall-clock, not a deterministic plan. So the
// decisions are taken out of main and tested directly: classify (the
// kind), seedVerdict (the single-seed exit code and line) and tally (the
// sweep's lists and its inconclusive= field). main only prints and exits
// on their results, the same glue as the vacuous path, which
// TestSweepVacuousExit2 drives end to end.

// classify buckets a finished run exactly as the sweep prints it: bad
// outranks everything, a vacuous run (which is also inconclusive:
// Report.Inconclusive lists Vacuous) is reported as vacuous, and an
// inconclusive run is never clean. The inputs are the three Report counts
// every caller passes (plain data at the scenario boundary, Code of Code
// B1).
func TestClassify(t *testing.T) {
	for _, tc := range []struct {
		name        string   // the row's name
		bad         bool     // the report has violations
		vac, inconc int      // the Vacuous and Inconclusive reason counts
		want        seedKind // the seed's class
	}{
		{"clean", false, 0, 0, kindClean},
		{"violations", true, 0, 0, kindBad},
		{"vacuous", false, 1, 0, kindVacuous},
		{"unreadable line", false, 0, 1, kindInconclusive},
		{"vacuous with violations is bad", true, 1, 0, kindBad},
		{"unreadable with violations is bad", true, 0, 1, kindBad},
		{"vacuous is ranked before inconclusive", false, 1, 1, kindVacuous},
	} {
		if got := classify(tc.bad, tc.vac, tc.inconc); got != tc.want {
			t.Errorf("%s: classify = %d, want %d", tc.name, got, tc.want)
		}
	}
}

// The single-seed verdict (review 1015 X1): an inconclusive run exits 2
// with a line that says INCONCLUSIVE and names the reason, a vacuous run
// exits 2 with the ERRORED line, violations exit 1 with no closing line
// (the report lists them), and a clean run exits 0 with no line.
func TestSeedVerdict(t *testing.T) {
	reason := "unreadable: H okk 9 7"
	code, msg := seedVerdict(kindInconclusive, []string{reason})
	if code != 2 || !strings.Contains(msg, "INCONCLUSIVE") || !strings.Contains(msg, reason) {
		t.Errorf("inconclusive: (%d, %q), want 2 and a line with INCONCLUSIVE and %q", code, msg, reason)
	}
	if code, msg := seedVerdict(kindVacuous, nil); code != 2 || !strings.Contains(msg, "ERRORED: the run is vacuous") {
		t.Errorf("vacuous: (%d, %q), want 2 and the ERRORED line", code, msg)
	}
	if code, msg := seedVerdict(kindBad, nil); code != 1 || msg != "" {
		t.Errorf("bad: (%d, %q), want (1, \"\")", code, msg)
	}
	if code, msg := seedVerdict(kindClean, nil); code != 0 || msg != "" {
		t.Errorf("clean: (%d, %q), want (0, \"\")", code, msg)
	}
}

// The sweep tally puts each seed in its kind's list only and returns that
// list's length, keeps a clean seed out of every list, and its suffix is
// the sweep line's last field: empty without inconclusive seeds, else
// " inconclusive=N [seeds]", in seed order after sort.
func TestTally(t *testing.T) {
	var tl tally
	if n := tl.add(4, kindInconclusive); n != 1 || !slices.Equal(tl.inconc, []uint64{4}) || tl.bad != nil || tl.vacuous != nil {
		t.Errorf("add(4, inconclusive) = %d, tally %+v; want 1 and inconc=[4] only", n, tl)
	}
	if got, want := tl.suffix(), " inconclusive=1 [4]"; got != want {
		t.Errorf("suffix = %q, want %q", got, want)
	}
	var clean tally
	if n := clean.add(5, kindClean); n != 0 || clean.bad != nil || clean.vacuous != nil || clean.inconc != nil {
		t.Errorf("add(5, clean) = %d, tally %+v; want 0 and every list empty", n, clean)
	}
	if got := clean.suffix(); got != "" {
		t.Errorf("suffix with no inconclusive seed = %q, want empty", got)
	}
	tl.add(9, kindBad)
	if n := tl.add(2, kindBad); n != 2 {
		t.Errorf("second add(_, bad) = %d, want 2", n)
	}
	if n := tl.add(7, kindVacuous); n != 1 {
		t.Errorf("add(7, vacuous) = %d, want 1", n)
	}
	if n := tl.add(1, kindInconclusive); n != 2 {
		t.Errorf("second add(_, inconclusive) = %d, want 2", n)
	}
	tl.sort()
	if !slices.Equal(tl.bad, []uint64{2, 9}) || !slices.Equal(tl.vacuous, []uint64{7}) || !slices.Equal(tl.inconc, []uint64{1, 4}) {
		t.Errorf("after sort: %+v, want bad=[2 9] vacuous=[7] inconc=[1 4]", tl)
	}
	if got, want := tl.suffix(), " inconclusive=2 [1 4]"; got != want {
		t.Errorf("suffix = %q, want %q", got, want)
	}
}
