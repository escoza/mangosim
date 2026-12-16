package crashtest

import (
	"fmt"
	"strings"
	"testing"
)

// reopenQueue is smallQueue with n clean reopens and DurablePop on, as
// Reopens above 0 needs.
func reopenQueue(f *fakeQueue, n int) QueueWorkload {
	f.durablePop = true
	w := smallQueue(f)
	w.Reopens = n
	return w
}

// TestRunQueueGapsRefused: a Reopens outside its bounds, or one above 0
// without DurablePop, fails the queue workload before anything is opened.
func TestRunQueueGapsRefused(t *testing.T) {
	for _, tt := range []struct {
		reopens    int
		durablePop bool
		ops        int
		want       string
	}{
		{-1, false, 0, "QueueWorkload.Reopens -1: none may be negative"},
		{kvMaxReopens + 1, true, 0, fmt.Sprintf("QueueWorkload.Reopens %d is above %d, the most reopens", kvMaxReopens+1, kvMaxReopens)},
		{3, true, 2, "so a reopen would fall outside the workload"},
		{1, false, 0, "Reopens above 0 needs DurablePop: without it the store may deliver a popped message again after a reopen, and the pops' order check could not tell that from a bug"},
	} {
		f := &fakeQueue{k: -1, seed: 7}
		r := f.run(t, QueueWorkload{Open: f.open, Ops: tt.ops, Reopens: tt.reopens, DurablePop: tt.durablePop}, true)
		if v := verdict(r); v == "" || !strings.Contains(r.fatal[0], tt.want) {
			t.Errorf("reopens=%d durable-pop=%v ops=%d: verdict %q (%q), want a refusal naming %q", tt.reopens, tt.durablePop, tt.ops, v, r.fatal, tt.want)
		}
		if len(f.armed)+len(f.opens)+f.seeds != 0 {
			t.Errorf("reopens=%d: armed %d, opens %d, seeds %d; want nothing done: the refusal comes first", tt.reopens, len(f.armed), len(f.opens), f.seeds)
		}
	}
	// Maintain alone needs no DurablePop: the config is accepted.
	if _, err := queueConfigOf(queueInput{open: true, reopens: 0, durablePop: false}, func() uint64 { return 1 }); err != nil {
		t.Errorf("queueConfigOf with Maintain-bound pops and no DurablePop: %v, want nil", err)
	}
}

// TestRunQueueMaintain: the queue workload runs a store maintenance pass at
// its seeded points, and while it is on every Pop is judged as it returns,
// so a pass that loses a message is acked-survives even with no reopen.
func TestRunQueueMaintain(t *testing.T) {
	const wantPasses = max(2, 80/kvMaintainEvery) // smallQueue runs 80 operations
	t.Run("twin", func(t *testing.T) {
		f := &fakeQueue{bug: "maintain", k: -1, seed: 7}
		r := f.run(t, smallQueue(f), true)
		if v := verdict(r); v != "" {
			t.Fatalf("verdict %q (%q), want a pass", v, r.fatal)
		}
		if f.maintains != wantPasses {
			t.Errorf("%d maintain passes, want %d", f.maintains, wantPasses)
		}
	})
	t.Run("error ends the workload natively", func(t *testing.T) {
		f := &fakeQueue{bug: "maintain-fails", k: -1, seed: 7}
		r := f.run(t, smallQueue(f), true)
		if v := verdict(r); !strings.HasPrefix(v, "other:") || !strings.Contains(r.fatal[0], "maintain at op ") || !strings.Contains(r.fatal[0], errFake.Error()) {
			t.Errorf("verdict %q (%q), want the maintain error as the failure", v, r.fatal)
		}
	})
	t.Run("error under a fault only ends the workload", func(t *testing.T) {
		f := &fakeQueue{bug: "maintain-fails", k: -1, seed: 7}
		r := f.run(t, smallQueue(f), false)
		if v := verdict(r); v != "" {
			t.Fatalf("verdict %q, want a pass", r.fatal)
		}
		if !slicesContains(r.logs, "maintain at op ") {
			t.Errorf("logs %q lack the maintain error", r.logs)
		}
	})
	t.Run("a pass that drops the newest message", func(t *testing.T) {
		caught := 0
		for seed := uint64(1); seed <= 100 && caught < 5; seed++ {
			f := &fakeQueue{bug: "maintain-drops-last", durablePop: true, k: -1, seed: seed}
			r := f.run(t, smallQueue(f), true)
			if v := verdict(r); v != "" {
				caught++
				// A message dropped while later pushes follow it shows as a
				// wrong delivery (prefix-consistency); one dropped with no
				// push behind it shows as an empty pop with a message left
				// (acked-survives). Both are the pass breaking a rule.
				if v != RuleAckedSurvives && v != RulePrefixConsistency {
					t.Errorf("seed %d: verdict %q (%q), want %s or %s", seed, v, r.fatal, RuleAckedSurvives, RulePrefixConsistency)
				}
			}
		}
		if caught == 0 {
			t.Error("100 seeds, none caught the pass that drops the newest message")
		}
	})
}

// TestRunQueueReopens: the workload reopens the queue cleanly at its seeded
// points, and the Pops that follow are judged with the reopen's note.
func TestRunQueueReopens(t *testing.T) {
	t.Run("twin", func(t *testing.T) {
		f := &fakeQueue{k: -1, seed: 7}
		r := f.run(t, reopenQueue(f, 2), true)
		if v := verdict(r); v != "" {
			t.Fatalf("verdict %q (%q), want a pass", v, r.fatal)
		}
		if len(f.opens) != 4 { // write's, the two reopens', the recovery's
			t.Errorf("%d opens, want 4", len(f.opens))
		}
	})
	t.Run("a reopen that drops the last message", func(t *testing.T) {
		f := &fakeQueue{bug: "reopen-drops-last", k: -1, seed: 7}
		r := f.run(t, reopenQueue(f, 2), true)
		if v := verdict(r); v != RuleAckedSurvives {
			t.Fatalf("verdict %q (%q), want %s", v, r.fatal, RuleAckedSurvives)
		}
		if !strings.Contains(r.fatal[0], "(seed=7)") {
			t.Errorf("failure %q lacks the seed", r.fatal[0])
		}
	})
}

// TestRunQueueLivePops: while Reopens is on, every Pop the workload makes
// is judged at once against the model with no crash: an empty one with a
// message left is acked-survives, a message an earlier pop took is
// no-resurrection, a later message or foreign bytes are prefix-consistency,
// each named after the clean reopen the pop follows.
func TestRunQueueLivePops(t *testing.T) {
	for _, tt := range []struct {
		bug  string // the planted pop bug
		want string // the rule the judged pop breaks
		in   string // a piece of the violation's detail
	}{
		{"empty-early", RuleAckedSurvives, "is empty, want message"},
		{"pop-old", RuleNoResurrection, "returned message 1 again"},
		{"pop-late", RulePrefixConsistency, "returned message"},
		{"pop-foreign", RulePrefixConsistency, "returned bytes no push wrote"},
	} {
		t.Run(tt.bug, func(t *testing.T) {
			f := &fakeQueue{bug: tt.bug, k: -1, seed: 7}
			r := f.run(t, reopenQueue(f, 1), true)
			if v := verdict(r); v != tt.want {
				t.Fatalf("%s: verdict %q (%q), want %s", tt.bug, v, r.fatal, tt.want)
			}
			if !strings.Contains(r.fatal[0], "after clean reopen 1") || !strings.Contains(r.fatal[0], tt.in) {
				t.Errorf("%s: failure %q, want %q after clean reopen 1", tt.bug, r.fatal[0], tt.in)
			}
		})
	}
}

// TestRunQueueReopenErrors: each error path of the clean reopen — the Sync,
// the Close, the Open — fails natively with its own message and only ends
// the workload under a fault. The Sync fails at the call the reopen point
// lands on: with one reopen after op p of an 80-op list, where every
// operation is one store call, the reopen's Sync is call p+1.
func TestRunQueueReopenErrors(t *testing.T) {
	reopenCall := kvPoints(7, queueReopenStream, 1, 80)[0] + 1
	for _, tt := range []struct {
		name   string
		bug    string
		failAt int
		want   string
		in     string
	}{
		{"sync", "", reopenCall, "Sync before clean reopen 1 at op ", "Sync before clean reopen 1"},
		{"close", "close-error", 0, "Close before clean reopen 1 at op ", "Close before clean reopen 1"},
		{"open", "open-second-fails", 0, "Open after clean reopen 1 at op ", "Open after clean reopen 1"},
	} {
		t.Run(tt.name+" natively", func(t *testing.T) {
			f := &fakeQueue{sync: tt.name == "sync", durablePop: true, bug: tt.bug, failAt: tt.failAt, k: -1, seed: 7}
			w := smallQueue(f)
			w.Reopens = 1
			r := f.run(t, w, true)
			if v := verdict(r); !strings.HasPrefix(v, "other:") || !strings.Contains(r.fatal[0], tt.want) {
				t.Errorf("%s: verdict %q (%q), want the reopen error as the failure naming %q", tt.name, v, r.fatal, tt.want)
			}
		})
		t.Run(tt.name+" under a fault passes", func(t *testing.T) {
			f := &fakeQueue{sync: tt.name == "sync", durablePop: true, bug: tt.bug, failAt: tt.failAt, k: -1, seed: 7}
			w := smallQueue(f)
			w.Reopens = 1
			r := f.run(t, w, false)
			if v := verdict(r); v != "" {
				t.Fatalf("%s: verdict %q, want a pass: the error only ends the workload", tt.name, r.fatal)
			}
			if !slicesContains(r.logs, tt.in) {
				t.Errorf("%s: logs %q lack %q", tt.name, r.logs, tt.in)
			}
		})
	}
}

// TestRunQueueReopenRefused: a reopen that returns a QueueStore missing a
// required func, or whose Maintain differs from the first Open's, is
// refused, and the run stops with no call on the closed store.
func TestRunQueueReopenRefused(t *testing.T) {
	for _, tt := range []struct {
		name string
		bug  string
		want string
	}{
		{"no Pop", "reopen-no-pop", "the reopen returned a QueueStore with no Pop"},
		{"Maintain differs", "maintain", "the reopen returned a QueueStore whose Maintain is nil, the first Open's was set"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := &fakeQueue{bug: tt.bug, k: -1, seed: 7, firstMaintain: tt.bug == "maintain"}
			r := f.run(t, reopenQueue(f, 1), true)
			if v := verdict(r); !strings.HasPrefix(v, "other:") || !strings.Contains(r.fatal[0], tt.want) {
				t.Errorf("%s: verdict %q (%q), want the refusal naming %q", tt.name, v, r.fatal, tt.want)
			}
			if n := len(f.opens); n != 2 { // write's and the refusing reopen's: the refusal ends the write phase, so the recovery never opens
				t.Errorf("%s: %d opens, want 2: the run stopped at the refusal", tt.name, n)
			}
		})
	}
}

// TestRunQueueBoundaryOrder: around a clean reopen the calls go Sync (when
// the store has it), Close, Open — and nothing else, because a queue's only
// read removes what it reads; at a point that holds both a pass and a
// reopen, the pass runs first; and the reopen's own Sync is there, one more
// than the operation list draws.
func TestRunQueueBoundaryOrder(t *testing.T) {
	shared := 0
	for seed := uint64(1); seed <= 500 && shared == 0; seed++ {
		m := kvPoints(seed, queueMaintainStream, max(2, 80/kvMaintainEvery), 80)
		r := kvPoints(seed, queueReopenStream, 1, 80)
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
	f := &fakeQueue{sync: true, bug: "maintain", k: -1, seed: uint64(shared)}
	w := reopenQueue(f, 1)
	r := f.run(t, w, true)
	if v := verdict(r); v != "" {
		t.Fatalf("verdict %q (%q), want a pass", v, r.fatal)
	}
	// The pass, then the recorded Sync, the Close, the Open — and nothing
	// else: the reopen reads nothing.
	i := firstGapOpen(t, f.events)
	want := []string{"maintain", "sync", "close", "open"}
	if got := f.events[i+1-len(want) : i+1]; !equalStrings(got, want) {
		t.Errorf("events around the first clean reopen = %q, want %q (all events %q)", got, want, f.events)
	}
	syncs := 0
	for _, g := range queueGenerate(queueConfig{seed: uint64(shared), ops: 80, maxValue: 80, sync: true}) {
		if g.kind == opSync {
			syncs++
		}
	}
	if got := strings.Count(strings.Join(f.events, ","), "sync"); got != syncs+1 {
		t.Errorf("%d sync calls, want %d from the operation list plus the reopen's own", got, syncs+1)
	}
}

// TestRunQueueGaps200: a correct queue store with Maintain, four clean
// reopens, Sync and DurablePop never fails over 200 workload seeds,
// natively.
func TestRunQueueGaps200(t *testing.T) {
	for seed := uint64(1); seed <= 200; seed++ {
		f := &fakeQueue{sync: true, bug: "maintain", k: -1, seed: seed}
		r := f.run(t, reopenQueue(f, 4), true)
		if v := verdict(r); v != "" {
			t.Fatalf("seed %d: verdict %q (%q), want a pass", seed, v, r.fatal)
		}
	}
}
