package crashtest

import (
	"fmt"
	"strings"
	"testing"
)

// reopenLog is smallLog with n clean reopens.
func reopenLog(f *fakeLog, n int) LogWorkload { w := smallLog(f); w.Reopens = n; return w }

// TestRunLogReopensRefused: a Reopens outside its bounds fails the log
// workload before anything is opened, the way the other fields are refused.
func TestRunLogReopensRefused(t *testing.T) {
	for _, tt := range []struct {
		reopens, ops int
		want         string
	}{
		{-1, 0, "LogWorkload.Reopens -1: none may be negative"},
		{kvMaxReopens + 1, 0, fmt.Sprintf("LogWorkload.Reopens %d is above %d, the most reopens", kvMaxReopens+1, kvMaxReopens)},
		{3, 2, "so a reopen would fall outside the workload"},
	} {
		f := &fakeLog{k: -1, seed: 7}
		r := f.run(t, LogWorkload{Open: f.open, Ops: tt.ops, Reopens: tt.reopens}, true)
		if v := verdict(r); v == "" || !strings.Contains(r.fatal[0], tt.want) {
			t.Errorf("reopens=%d ops=%d: verdict %q (%q), want a refusal naming %q", tt.reopens, tt.ops, v, r.fatal, tt.want)
		}
		if len(f.armed)+len(f.opens)+f.seeds != 0 {
			t.Errorf("reopens=%d ops=%d: armed %d, opens %d, seeds %d; want nothing done: the refusal comes first", tt.reopens, tt.ops, len(f.armed), len(f.opens), f.seeds)
		}
	}
}

// TestRunLogMaintain: the log workload runs a store maintenance pass at its
// seeded points, about once every kvMaintainEvery operations and at least
// twice, and its error ends the workload for the verdict an Append's error
// gets.
func TestRunLogMaintain(t *testing.T) {
	const wantPasses = max(2, 80/kvMaintainEvery) // smallLog runs 80 operations
	t.Run("twin", func(t *testing.T) {
		f := &fakeLog{bug: "maintain", k: -1, seed: 7}
		r := f.run(t, smallLog(f), true)
		if v := verdict(r); v != "" {
			t.Fatalf("verdict %q (%q), want a pass", v, r.fatal)
		}
		if f.maintains != wantPasses {
			t.Errorf("%d maintain passes, want %d", f.maintains, wantPasses)
		}
	})
	t.Run("error ends the workload natively", func(t *testing.T) {
		f := &fakeLog{bug: "maintain-fails", k: -1, seed: 7}
		r := f.run(t, smallLog(f), true)
		if v := verdict(r); !strings.HasPrefix(v, "other:") || !strings.Contains(r.fatal[0], "maintain at op ") || !strings.Contains(r.fatal[0], errFake.Error()) {
			t.Errorf("verdict %q (%q), want the maintain error as the failure", v, r.fatal)
		}
	})
	t.Run("error under a fault only ends the workload", func(t *testing.T) {
		f := &fakeLog{bug: "maintain-fails", k: -1, seed: 7}
		r := f.run(t, smallLog(f), false)
		if v := verdict(r); v != "" {
			t.Fatalf("verdict %q, want a pass", r.fatal)
		}
		if !slicesContains(r.logs, "maintain at op ") {
			t.Errorf("logs %q lack the maintain error", r.logs)
		}
	})
	t.Run("a pass that drops the newest record", func(t *testing.T) {
		caught := 0
		for seed := uint64(1); seed <= 100 && caught < 5; seed++ {
			f := &fakeLog{bug: "maintain-drops-last", k: -1, seed: seed}
			r := f.run(t, smallLog(f), true)
			if v := verdict(r); v != "" {
				caught++
				// A record dropped from the middle of the disk is a hole, read
				// back as prefix-consistency; one dropped after the last
				// append that started is acked-survives. Both are the pass
				// breaking a rule.
				if v != RuleAckedSurvives && v != RulePrefixConsistency {
					t.Errorf("seed %d: verdict %q (%q), want %s or %s", seed, v, r.fatal, RuleAckedSurvives, RulePrefixConsistency)
				}
			}
		}
		if caught == 0 {
			t.Error("100 seeds, none caught the pass that drops the newest record")
		}
	})
}

// TestRunLogReopens: the workload reopens the log cleanly at its seeded
// points, reads Records and checks it exactly, and an error from that Sync,
// Close, Open or Records is part 4's kind of failure. The fake's crash cut
// is off here: a mid-run reopen must see the whole disk.
func TestRunLogReopens(t *testing.T) {
	t.Run("twin", func(t *testing.T) {
		f := &fakeLog{k: -1, seed: 7}
		r := f.run(t, reopenLog(f, 2), true)
		if v := verdict(r); v != "" {
			t.Fatalf("verdict %q (%q), want a pass", v, r.fatal)
		}
		if len(f.opens) != 5 { // write's, the two reopens', the recovery's, the step's
			t.Errorf("%d opens, want 5", len(f.opens))
		}
		if n := strings.Count(strings.Join(f.events, ","), "close"); n < 2 {
			t.Errorf("events %q hold %d closes, want at least the two reopens'", f.events, n)
		}
	})
	t.Run("a reopen that drops the last record", func(t *testing.T) {
		f := &fakeLog{bug: "reopen-drops-last", k: -1, seed: 7}
		r := f.run(t, reopenLog(f, 2), true)
		if v := verdict(r); v != RuleAckedSurvives || !strings.Contains(r.fatal[0], "after clean reopen 1") {
			t.Errorf("verdict %q (%q), want %s after clean reopen 1", v, r.fatal, RuleAckedSurvives)
		}
	})
	t.Run("an Open that fails only on the second open, no fault", func(t *testing.T) {
		f := &fakeLog{bug: "open-second-fails", k: -1, seed: 7}
		r := f.run(t, reopenLog(f, 1), true)
		if v := verdict(r); !strings.HasPrefix(v, "other:") || !strings.Contains(r.fatal[0], "crashtest: Open after clean reopen 1 at op ") || !strings.Contains(r.fatal[0], "busy") {
			t.Errorf("verdict %q (%q), want the reopen Open error as the failure", v, r.fatal)
		}
	})
	t.Run("an Open that fails only on the second open, under a fault passes", func(t *testing.T) {
		f := &fakeLog{bug: "open-second-fails", k: -1, seed: 7}
		r := f.run(t, reopenLog(f, 1), false)
		if v := verdict(r); v != "" {
			t.Fatalf("verdict %q, want a pass", r.fatal)
		}
		if !slicesContains(r.logs, "Open after clean reopen 1") {
			t.Errorf("logs %q lack the reopen Open error", r.logs)
		}
	})
}

// TestRunLogReopenErrors: each error path of the clean reopen — the Sync,
// the Close, the Open, the check's Records — fails natively with its own
// message and only ends the workload under a fault. The Sync fails at the
// call the reopen point lands on: with one reopen after op p of an 80-op
// list, where every operation is one store call, the reopen's Sync is call
// p+1.
func TestRunLogReopenErrors(t *testing.T) {
	reopenCall := kvPoints(7, logReopenStream, 1, 80)[0] + 1
	for _, tt := range []struct {
		name   string // subtest name
		bug    string // the planted bug
		failAt int    // the store call that returns errFake; 0 none
		want   string // a piece of the native failure
		in     string // a piece of the log line under a fault
	}{
		{"sync", "", reopenCall, "Sync before clean reopen 1 at op ", "Sync before clean reopen 1"},
		{"close", "close-error", 0, "Close before clean reopen 1 at op ", "Close before clean reopen 1"},
		{"records", "reopen-records-error", 0, "Records after clean reopen 1 at op ", "Records after clean reopen 1"},
	} {
		t.Run(tt.name+" natively", func(t *testing.T) {
			f := &fakeLog{sync: tt.name == "sync", bug: tt.bug, failAt: tt.failAt, k: -1, seed: 7}
			r := f.run(t, reopenLog(f, 1), true)
			if v := verdict(r); !strings.HasPrefix(v, "other:") || !strings.Contains(r.fatal[0], tt.want) {
				t.Errorf("%s: verdict %q (%q), want the reopen error as the failure naming %q", tt.name, v, r.fatal, tt.want)
			}
		})
		t.Run(tt.name+" under a fault passes", func(t *testing.T) {
			f := &fakeLog{sync: tt.name == "sync", bug: tt.bug, failAt: tt.failAt, k: -1, seed: 7}
			r := f.run(t, reopenLog(f, 1), false)
			if v := verdict(r); v != "" {
				t.Fatalf("%s: verdict %q, want a pass: the error only ends the workload", tt.name, r.fatal)
			}
			if !slicesContains(r.logs, tt.in) {
				t.Errorf("%s: logs %q lack %q", tt.name, r.logs, tt.in)
			}
		})
	}
}

// TestRunLogReopenRefused: a reopen that returns a LogStore missing a
// required func, or whose Maintain differs from the first Open's, is
// refused, and no call lands on the closed store.
func TestRunLogReopenRefused(t *testing.T) {
	for _, tt := range []struct {
		name string
		bug  string
		want string
	}{
		{"no Records", "reopen-no-records", "the reopen returned a LogStore with no Records"},
		{"Maintain differs", "maintain", "the reopen returned a LogStore whose Maintain is nil, the first Open's was set"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := &fakeLog{bug: tt.bug, k: -1, seed: 7, firstMaintain: tt.bug == "maintain"}
			r := f.run(t, reopenLog(f, 1), true)
			if v := verdict(r); !strings.HasPrefix(v, "other:") || !strings.Contains(r.fatal[0], tt.want) {
				t.Errorf("%s: verdict %q (%q), want the refusal naming %q", tt.name, v, r.fatal, tt.want)
			}
			if n := len(f.opens); n != 2 { // write's and the refusing reopen's: the refusal ends the write phase, so the recovery never opens
				t.Errorf("%s: %d opens, want 2: the run stopped at the refusal", tt.name, n)
			}
		})
	}
}

// TestRunLogBoundaryOrder: around a clean reopen the calls go Sync (when
// the store has it), Close, Open, then the check's Records; at a point that
// holds both a pass and a reopen, the pass runs first; and the reopen's own
// Sync is there, one more than the operation list draws.
func TestRunLogBoundaryOrder(t *testing.T) {
	// A seed whose maintain and reopen points share one op, so the order at
	// a shared point is pinned too.
	shared := 0
	for seed := uint64(1); seed <= 500 && shared == 0; seed++ {
		m := kvPoints(seed, logMaintainStream, max(2, 80/kvMaintainEvery), 80)
		r := kvPoints(seed, logReopenStream, 1, 80)
		for _, mp := range m {
			if mp == r[0] {
				shared = int(seed)
				break
			}
		}
	}
	if shared == 0 {
		t.Fatal("no seed of 1..500 puts a maintain point on the reopen point")
	}
	f := &fakeLog{sync: true, bug: "maintain", k: -1, seed: uint64(shared)}
	w := reopenLog(f, 1)
	r := f.run(t, w, true)
	if v := verdict(r); v != "" {
		t.Fatalf("verdict %q (%q), want a pass", v, r.fatal)
	}
	i := firstGapOpen(t, f.events)
	// The pass, then the recorded Sync, the Close, the Open, and the check's
	// read — the reopen runs nothing else.
	want := []string{"maintain", "sync", "close", "open", "records"}
	if got := f.events[i+2-len(want) : i+2]; !equalStrings(got, want) {
		t.Errorf("events around the first clean reopen = %q, want %q (all events %q)", got, want, f.events)
	}
	// The reopen Syncs before it closes: one Sync more than the operation
	// list draws (and the write-after-recovery step one more), and the
	// reopened store serves the check's Records.
	syncs := 0
	for _, g := range logGenerate(logConfig{seed: uint64(shared), ops: 80, maxValue: 80, sync: true}) {
		if g.kind == opSync {
			syncs++
		}
	}
	if got := strings.Count(strings.Join(f.events, ","), "sync"); got != syncs+2 {
		t.Errorf("%d sync calls, want %d from the operation list plus the reopen's own and the write-after-recovery step's", got, syncs+2)
	}
}

// equalStrings is slices.Equal over strings, spelled out so this file needs
// no import alias.
func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// TestRunLogGaps200: a correct log store with Maintain, four clean reopens
// and Sync never fails over 200 workload seeds, natively.
func TestRunLogGaps200(t *testing.T) {
	for seed := uint64(1); seed <= 200; seed++ {
		f := &fakeLog{sync: true, bug: "maintain", k: -1, seed: seed}
		r := f.run(t, reopenLog(f, 4), true)
		if v := verdict(r); v != "" {
			t.Fatalf("seed %d: verdict %q (%q), want a pass", seed, v, r.fatal)
		}
	}
}
