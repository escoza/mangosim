package crashtest

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var updateKVPoints = flag.Bool("update-points", false, "rewrite testdata/kv-points.golden")

// runFault is run with crash_faulted's answer set to faulted: an exec run
// with a fault that can fail a call (true, the tests' exec default) or with
// none (false, a clean mangosim exec run).
func (f *fakeKV) runFault(t *testing.T, w KVWorkload, faulted bool) *recorder {
	t.Helper()
	r := &recorder{dir: t.TempDir()}
	done := make(chan struct{})
	go func() {
		defer close(done)
		runKV(r, w, f.hostFault(faulted))
	}()
	<-done
	if len(r.fatal) > 1 {
		t.Fatalf("%d failures, want at most 1: %q", len(r.fatal), r.fatal)
	}
	return r
}

// reopenKV is smallKV with two clean reopens.
func reopenKV(f *fakeKV) KVWorkload { w := smallKV(f); w.Reopens = 2; return w }

// TestKVPointsGolden: the maintain and reopen points of a few workloads are
// the golden file, so a changed stream, count or draw order is a visible
// diff (R28; regenerate with -update-points). The points come from streams
// of their own: the operation lists of TestKVGeneratorGolden do not move.
func TestKVPointsGolden(t *testing.T) {
	var b strings.Builder
	for _, c := range []struct {
		name   string
		seed   uint64
		stream uint64
		n, ops int
	}{
		{"maintain seed=1 ops=200", 1, kvMaintainStream, max(2, kvDefaultOps/kvMaintainEvery), kvDefaultOps},
		{"maintain seed=7 ops=80", 7, kvMaintainStream, max(2, 80/kvMaintainEvery), 80},
		{"reopen seed=1 ops=200 n=3", 1, kvReopenStream, 3, kvDefaultOps},
		{"reopen seed=7 ops=80 n=2", 7, kvReopenStream, 2, 80},
	} {
		fmt.Fprintf(&b, "%s:", c.name)
		for _, p := range kvPoints(c.seed, c.stream, c.n, c.ops) {
			fmt.Fprintf(&b, " %d", p)
		}
		b.WriteString("\n")
	}
	file := filepath.Join("testdata", "kv-points.golden")
	if *updateKVPoints {
		if err := os.WriteFile(file, []byte(b.String()), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if b.String() != string(want) {
		t.Errorf("points differ from %s:\n%s", file, b.String())
	}
}

// TestKVPointsDistinct: the points are distinct, inside the workload, and
// there are at least two of them when the workload is long enough.
func TestKVPointsDistinct(t *testing.T) {
	for _, ops := range []int{1, 2, 7, 80, 200, 1000} {
		for _, stream := range []uint64{kvMaintainStream, kvReopenStream} {
			pts := kvPoints(9, stream, max(2, ops/kvMaintainEvery), ops)
			seen := map[int]bool{}
			for _, p := range pts {
				if p < 1 || p > ops {
					t.Errorf("ops=%d stream=%d: point %d outside [1, %d]", ops, stream, p, ops)
				}
				if seen[p] {
					t.Errorf("ops=%d stream=%d: point %d twice", ops, stream, p)
				}
				seen[p] = true
			}
			if ops >= 2*int(kvMaintainEvery) && len(pts) != ops/kvMaintainEvery {
				t.Errorf("ops=%d: %d points, want %d", ops, len(pts), ops/kvMaintainEvery)
			}
		}
	}
	m := kvPoints(9, kvMaintainStream, max(2, 40/kvMaintainEvery), 40)
	if len(m) != 2 {
		t.Errorf("ops=40: %d maintain points, want the least two", len(m))
	}
}

// TestRunKVReopensRefused: a Reopens outside its bounds fails before
// anything is opened, the way the other fields are refused.
func TestRunKVReopensRefused(t *testing.T) {
	for _, tt := range []struct {
		reopens, ops int
		want         string
	}{
		{-1, 0, "Reopens -1: none may be negative"},
		{kvMaxReopens + 1, 0, fmt.Sprintf("is above %d, the most reopens", kvMaxReopens)},
		{3, 2, "so a reopen would fall outside the workload"},
	} {
		f := &fakeKV{k: -1, seed: 7}
		r := f.run(t, KVWorkload{Open: f.open, Ops: tt.ops, Reopens: tt.reopens}, true)
		if v := verdict(r); v == "" || !strings.Contains(r.fatal[0], tt.want) {
			t.Errorf("reopens=%d ops=%d: verdict %q (%q), want a refusal naming %q", tt.reopens, tt.ops, v, r.fatal, tt.want)
		}
		if len(f.opens) != 0 {
			t.Errorf("reopens=%d ops=%d: %d opens, want none: the refusal comes first", tt.reopens, tt.ops, len(f.opens))
		}
	}
}

// TestRunKVNoFaultErrorFails: under an exec run whose host answers
// crash_faulted with no — a clean run, no fault that can fail a disk or
// network call injected or configurable — a store call's error fails the
// test after the recovery check found nothing, as a native run's does at
// once; with yes it only ends the workload, as before.
func TestRunKVNoFaultErrorFails(t *testing.T) {
	t.Run("put error", func(t *testing.T) {
		f := &fakeKV{k: -1, seed: 7, failAt: 30}
		r := f.runFault(t, smallKV(f), false)
		if v := verdict(r); !strings.HasPrefix(v, "other:") || !strings.Contains(r.fatal[0], "crashtest: "+smallOp(false, 30)+" returned an error, so the workload ended there: input/output error (seed=7)") {
			t.Errorf("verdict %q (%q), want the store call's error as the failure", v, r.fatal)
		}
	})
	t.Run("put error under a fault passes", func(t *testing.T) {
		f := &fakeKV{k: -1, seed: 7, failAt: 30}
		r := f.runFault(t, smallKV(f), true)
		if v := verdict(r); v != "" {
			t.Fatalf("verdict %q, want a pass", r.fatal)
		}
		if !slicesContains(r.logs, "crashtest: "+smallOp(false, 30)+" returned an error") {
			t.Errorf("logs %q lack the error line", r.logs)
		}
	})
	t.Run("close error", func(t *testing.T) {
		f := &fakeKV{k: -1, seed: 7, bug: "close-error"}
		r := f.runFault(t, smallKV(f), false)
		if v := verdict(r); !strings.HasPrefix(v, "other:") || !strings.Contains(r.fatal[0], "crashtest: Close after the workload: input/output error (seed=7)") {
			t.Errorf("verdict %q (%q), want the Close error as the failure", v, r.fatal)
		}
	})
	t.Run("close error after the check", func(t *testing.T) {
		f := &fakeKV{k: -1, seed: 7, bug: "close-error-reopen"}
		r := f.runFault(t, smallKV(f), false)
		if v := verdict(r); !strings.HasPrefix(v, "other:") || !strings.Contains(r.fatal[0], "crashtest: Close after the check: input/output error (seed=7)") {
			t.Errorf("verdict %q (%q), want the recovery Close error as the failure", v, r.fatal)
		}
	})
}

// slicesContains is slices.Contains over strings, spelled out so this file
// needs no extra import alias.
func slicesContains(ss []string, want string) bool {
	for _, s := range ss {
		if strings.Contains(s, want) {
			return true
		}
	}
	return false
}

// TestRunKVMaintain: the workload runs a store maintenance pass at its
// seeded points, about once every kvMaintainEvery operations and at least
// twice, and its error ends the workload for the verdict a Put's error
// gets. The planted passes break what the checks see.
func TestRunKVMaintain(t *testing.T) {
	const wantPasses = max(2, 80/kvMaintainEvery) // smallKV runs 80 operations
	t.Run("twin", func(t *testing.T) {
		f := &fakeKV{bug: "maintain", k: -1, seed: 7}
		r := f.run(t, smallKV(f), false)
		if v := verdict(r); v != "" {
			t.Fatalf("verdict %q (%q), want a pass", v, r.fatal)
		}
		if f.maintains != wantPasses {
			t.Errorf("%d maintain passes, want %d", f.maintains, wantPasses)
		}
	})
	t.Run("error ends the workload natively", func(t *testing.T) {
		f := &fakeKV{bug: "maintain-fails", k: -1, seed: 7}
		r := f.run(t, smallKV(f), true)
		if v := verdict(r); !strings.HasPrefix(v, "other:") || !strings.Contains(r.fatal[0], "maintain at op ") || !strings.Contains(r.fatal[0], errFake.Error()) {
			t.Errorf("verdict %q (%q), want the maintain error as the failure", v, r.fatal)
		}
	})
	t.Run("error under exec with no fault", func(t *testing.T) {
		f := &fakeKV{bug: "maintain-fails", k: -1, seed: 7}
		r := f.runFault(t, smallKV(f), false)
		if v := verdict(r); !strings.HasPrefix(v, "other:") || !strings.Contains(r.fatal[0], "maintain at op ") {
			t.Errorf("verdict %q (%q), want the maintain error as the failure", v, r.fatal)
		}
	})
	t.Run("error under exec with a fault passes", func(t *testing.T) {
		f := &fakeKV{bug: "maintain-fails", k: -1, seed: 7}
		r := f.runFault(t, smallKV(f), true)
		if v := verdict(r); v != "" {
			t.Fatalf("verdict %q, want a pass", r.fatal)
		}
		if !slicesContains(r.logs, "maintain at op ") {
			t.Errorf("logs %q lack the maintain error", r.logs)
		}
	})
	t.Run("a pass that breaks puts, four clients, no fault", func(t *testing.T) {
		// Only part 4 sees this bug: under a fault profile the Put's error
		// only ends the workload, as an injected fault's may.
		f := &fakeKV{bug: "maintain-breaks-puts", k: -1, seed: 7}
		w := smallKV(f)
		w.Clients = 4
		r := f.runFault(t, w, false)
		if v := verdict(r); !strings.HasPrefix(v, "other:") || !strings.Contains(r.fatal[0], "returned an error") {
			t.Errorf("verdict %q (%q), want a client's Put error as the failure", v, r.fatal)
		}
	})
	t.Run("a pass that breaks puts, four clients, under a fault passes", func(t *testing.T) {
		f := &fakeKV{bug: "maintain-breaks-puts", k: -1, seed: 7}
		w := smallKV(f)
		w.Clients = 4
		r := f.runFault(t, w, true)
		if v := verdict(r); v != "" {
			t.Fatalf("verdict %q, want a pass", r.fatal)
		}
	})
	t.Run("a pass that drops the newest value", func(t *testing.T) {
		caught := 0
		for seed := uint64(1); seed <= 100; seed++ {
			f := &fakeKV{bug: "maintain-drop-newest", k: -1, seed: seed}
			r := f.run(t, smallKV(f), false)
			if v := verdict(r); v != "" {
				caught++
				// The dropped write may be a put or a delete: its loss breaks
				// acked-survives or no-resurrection, whichever fits the key.
				if v != RuleAckedSurvives && v != RuleNoResurrection {
					t.Errorf("seed %d: verdict %q (%q), want %s or %s", seed, v, r.fatal, RuleAckedSurvives, RuleNoResurrection)
				}
			}
		}
		if caught == 0 {
			t.Error("100 seeds, none caught the compaction that drops the newest value")
		}
	})
	t.Run("a pass that resurrects a deleted key", func(t *testing.T) {
		caught := 0
		for seed := uint64(1); seed <= 100; seed++ {
			f := &fakeKV{bug: "maintain-resurrect", k: -1, seed: seed}
			r := f.run(t, smallKV(f), false)
			if v := verdict(r); v != "" {
				caught++
				// The resurrected value breaks whichever rule fits the key's
				// later operations: no-resurrection when a delete is its last
				// acked call, acked-survives when a later put is.
				if v != RuleNoResurrection && v != RuleAckedSurvives {
					t.Errorf("seed %d: verdict %q (%q), want %s or %s", seed, v, r.fatal, RuleNoResurrection, RuleAckedSurvives)
				}
			}
		}
		if caught == 0 {
			t.Error("100 seeds, none caught the merge that brings a deleted key back")
		}
	})
	t.Run("a rename without fsync passes uncrashed", func(t *testing.T) {
		f := &fakeKV{bug: "maintain-late", k: -1, seed: 7}
		r := f.run(t, smallKV(f), false)
		if v := verdict(r); v != "" {
			t.Fatalf("verdict %q (%q), want a pass: Close lands the held write", v, r.fatal)
		}
	})
	t.Run("a rename without fsync fails at a crash", func(t *testing.T) {
		// The held rename is lost only when the crash cut lands between the
		// pass and the next call, so the seeds take turns.
		caught := 0
		for seed := uint64(1); seed <= 100; seed++ {
			f := &fakeKV{bug: "maintain-late", k: -1, seed: seed}
			if v := verdict(f.run(t, smallKV(f), false)); v != "" {
				t.Errorf("seed %d: uncrashed verdict %q, want a pass: Close lands the held write", seed, v)
			}
			for k := int64(1); k <= int64(len(f.disk)); k++ {
				g := &fakeKV{bug: "maintain-late", k: k, seed: seed}
				r := g.run(t, smallKV(g), false)
				if v := verdict(r); v != "" {
					caught++
					// The held rename may be a put or a delete: its loss breaks
					// acked-survives or no-resurrection, whichever fits the key.
					if v != RuleAckedSurvives && v != RuleNoResurrection {
						t.Errorf("seed %d k=%d: verdict %q (%q), want %s or %s", seed, k, v, r.fatal, RuleAckedSurvives, RuleNoResurrection)
					}
					break
				}
			}
		}
		if caught == 0 {
			t.Error("100 seeds, no crash cut lost the held rename")
		}
	})
}

// TestRunKVReopens: the workload reopens the store cleanly at its seeded
// points, reads every key back and checks it exactly, and an error from
// that Close or Open is part 4's kind of failure. The fake's crash cut is
// off here: a mid-run reopen must see the whole disk.
func TestRunKVReopens(t *testing.T) {
	t.Run("twin", func(t *testing.T) {
		f := &fakeKV{k: -1, seed: 7}
		r := f.run(t, reopenKV(f), false)
		if v := verdict(r); v != "" {
			t.Fatalf("verdict %q (%q), want a pass", v, r.fatal)
		}
		if len(f.opens) != 4 { // write's, the two reopens', the recovery's
			t.Errorf("%d opens, want 4", len(f.opens))
		}
	})
	t.Run("twin, four clients", func(t *testing.T) {
		f := &fakeKV{k: -1, seed: 7}
		w := reopenKV(f)
		w.Clients = 4
		r := f.run(t, w, false)
		if v := verdict(r); v != "" {
			t.Fatalf("verdict %q (%q), want a pass", v, r.fatal)
		}
	})
	t.Run("the reopen check catches a lost value", func(t *testing.T) {
		f := &fakeKV{k: -1, seed: 7, bug: "lose-puts"}
		r := f.run(t, reopenKV(f), false)
		if v := verdict(r); v != RuleAckedSurvives || !strings.Contains(r.fatal[0], "after clean reopen") {
			t.Errorf("verdict %q (%q), want %s after clean reopen", v, r.fatal, RuleAckedSurvives)
		}
	})
	t.Run("an Open that fails only on the second open, no fault", func(t *testing.T) {
		f := &fakeKV{k: -1, seed: 7, bug: "open-second-fails"}
		r := f.runFault(t, reopenKV(f), false)
		if v := verdict(r); !strings.HasPrefix(v, "other:") || !strings.Contains(r.fatal[0], "crashtest: Open after clean reopen 1 at op ") || !strings.Contains(r.fatal[0], "busy") {
			t.Errorf("verdict %q (%q), want the reopen Open error as the failure", v, r.fatal)
		}
	})
	t.Run("an Open that fails only on the second open, under a fault passes", func(t *testing.T) {
		f := &fakeKV{k: -1, seed: 7, bug: "open-second-fails"}
		r := f.runFault(t, reopenKV(f), true)
		if v := verdict(r); v != "" {
			t.Fatalf("verdict %q, want a pass", r.fatal)
		}
		if !slicesContains(r.logs, "Open after clean reopen 1") {
			t.Errorf("logs %q lack the reopen Open error", r.logs)
		}
	})
	t.Run("a clean Close that loses the last write", func(t *testing.T) {
		f := &fakeKV{k: -1, seed: 7, bug: "close-loses-last"}
		r := f.run(t, reopenKV(f), false)
		if v := verdict(r); v != RuleAckedSurvives || !strings.Contains(r.fatal[0], "after clean reopen") {
			t.Errorf("verdict %q (%q), want %s after clean reopen", v, r.fatal, RuleAckedSurvives)
		}
	})
}

// TestRunKVCloseDuringReads: with CloseDuringReads the workload reads
// while it closes, a wrong read is a violation of the rule it breaks, a
// read error is only logged, and a store that frees what a running Get
// uses crashes the test as any panic does.
func TestRunKVCloseDuringReads(t *testing.T) {
	t.Run("twin overlaps close", func(t *testing.T) {
		f := &fakeKV{bug: "close-slow", k: -1, seed: 7}
		w := smallKV(f)
		w.CloseDuringReads = true
		r := f.run(t, w, false)
		if v := verdict(r); v != "" {
			t.Fatalf("verdict %q (%q), want a pass", v, r.fatal)
		}
		if f.overlaps.Load() == 0 {
			t.Error("no Get ran while a Close did, want the readers to overlap it")
		}
	})
	t.Run("not found for a key that is there", func(t *testing.T) {
		caught := 0
		for seed := uint64(1); seed <= 100; seed++ {
			f := &fakeKV{bug: "close-unmaps close-slow", k: -1, seed: seed}
			w := smallKV(f)
			w.CloseDuringReads = true
			r := f.run(t, w, false)
			if v := verdict(r); v != "" {
				caught++
				if v != RuleAckedSurvives || !strings.Contains(r.fatal[0], kvWhileClosing) {
					t.Errorf("seed %d: verdict %q (%q), want %s %s", seed, v, r.fatal, RuleAckedSurvives, kvWhileClosing)
				}
			}
		}
		if caught == 0 {
			t.Error("100 seeds, none caught the close that unmaps what a running Get reads")
		}
	})
	t.Run("not found for a key that is there is none without the knob", func(t *testing.T) {
		f := &fakeKV{bug: "close-unmaps", k: -1, seed: 7}
		r := f.run(t, smallKV(f), false)
		if v := verdict(r); v != "" {
			t.Fatalf("verdict %q (%q), want a pass: without the knob no read runs while Close does", v, r.fatal)
		}
	})
	t.Run("a read error is only logged", func(t *testing.T) {
		f := &fakeKV{bug: "close-read-error close-slow", k: -1, seed: 7}
		w := smallKV(f)
		w.CloseDuringReads = true
		r := f.run(t, w, false)
		if v := verdict(r); v != "" {
			t.Fatalf("verdict %q, want a pass", r.fatal)
		}
		if !slicesContains(r.logs, "while Close ran returned") {
			t.Errorf("logs %q lack the read error", r.logs)
		}
	})
}

// TestRunKVCloseFrees is the parent of TestRunKVCloseFreesChild: a store
// whose Close frees what a running Get uses panics in the reader, and the
// panic crashes the test as any panic in the store does.
func TestRunKVCloseFrees(t *testing.T) {
	if testing.Short() {
		t.Skip("runs a child go test")
	}
	cmd := exec.Command(os.Args[0], "-test.run=TestRunKVCloseFreesChild", "-test.count=1")
	cmd.Env = append(os.Environ(), "CRASHTEST_KV_CLOSEFREES=1")
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("the child passed, want the reader's panic:\n%s", out)
	}
	if !strings.Contains(string(out), "panic: store: get on a freed page") {
		t.Fatalf("the child failed otherwise:\n%s", out)
	}
}

// TestRunKVCloseFreesChild runs RunKV with a store that frees what a
// running Get uses; only its parent runs it (TestRunKVCloseFrees).
func TestRunKVCloseFreesChild(t *testing.T) {
	if os.Getenv("CRASHTEST_KV_CLOSEFREES") == "" {
		t.Skip("run by TestRunKVCloseFrees")
	}
	f := &fakeKV{bug: "close-frees close-slow", k: -1, seed: 7}
	w := smallKV(f)
	w.CloseDuringReads = true
	RunKV(t, w)
}

// TestRunKVAllThree: a store with Maintain, two clean reopens and reads
// while it closes, four clients, passes on the correct twin, runs at least
// two maintain passes, and its readers overlap the closes.
func TestRunKVAllThree(t *testing.T) {
	f := &fakeKV{bug: "maintain close-slow", k: -1, seed: 7}
	w := KVWorkload{Open: f.open, Ops: 120, Keys: 12, MaxValue: 80, Clients: 4, Reopens: 2, CloseDuringReads: true}
	r := f.run(t, w, false)
	if v := verdict(r); v != "" {
		t.Fatalf("verdict %q (%q), want a pass", v, r.fatal)
	}
	if f.maintains < 2 {
		t.Errorf("%d maintain passes, want at least two", f.maintains)
	}
	if f.overlaps.Load() == 0 {
		t.Error("no Get ran while a Close did, want the readers to overlap the reopens' and the last close")
	}
	if len(f.opens) != 4 {
		t.Errorf("%d opens, want 4", len(f.opens))
	}
}

// TestRunKVMaintainMismatchRefused: a store whose Maintain differs between
// opens is refused.
func TestRunKVMaintainMismatchRefused(t *testing.T) {
	f := &fakeKV{bug: "maintain", k: -1, seed: 7, firstMaintain: true}
	r := f.run(t, reopenKV(f), false)
	if v := verdict(r); v == "" || !strings.Contains(r.fatal[0], "whose Maintain is") {
		t.Errorf("verdict %q (%q), want the Maintain refusal", v, r.fatal)
	}
}

// TestRunKVReopenRefusalsOffCaller: with Clients above 1 a reopen runs on
// the points goroutine, and a refusal it finds — a KVStore that misses a
// required func, one whose Maintain differs from the first Open's — must
// end the workload, not only that goroutine: the clients never go on with a
// closed store (no Put, Delete or Sync lands on one), and the caller's
// goroutine reports the refusal. With one client the same refusal fails
// through the same path.
func TestRunKVReopenRefusalsOffCaller(t *testing.T) {
	for _, clients := range []int{1, 4} {
		for _, tt := range []struct {
			bug  string // the planted refusal
			want string // a piece of the refusal message
		}{
			{"reopen-no-get", "the reopen returned a KVStore with no Get"},
			{"maintain", "whose Maintain is nil, the first Open's was set"},
		} {
			f := &fakeKV{bug: tt.bug, k: -1, seed: 7, firstMaintain: tt.bug == "maintain"}
			w := reopenKV(f)
			w.Clients = clients
			r := f.run(t, w, false)
			if v := verdict(r); !strings.HasPrefix(v, "other:") || !strings.Contains(r.fatal[0], tt.want) {
				t.Errorf("clients %d bug %s: verdict %q (%q), want the refusal naming %q", clients, tt.bug, v, r.fatal, tt.want)
			}
			for i, s := range f.stores {
				if n := s.afterClose.Load(); n != 0 {
					t.Errorf("clients %d bug %s: store %d took %d calls after its Close, want none: the workload stopped at the refusal", clients, tt.bug, i, n)
				}
			}
		}
	}
}

// TestRunKVReopenGetError: a read error at a clean reopen's check gets the
// verdict a store call's error gets: with no fault that can fail a call it
// fails after the recovery check found nothing, with one it only ends the
// workload. Both with one client and with four, where the reopen runs on
// the points goroutine.
func TestRunKVReopenGetError(t *testing.T) {
	for _, clients := range []int{1, 4} {
		t.Run(fmt.Sprintf("no fault fails, clients %d", clients), func(t *testing.T) {
			f := &fakeKV{k: -1, seed: 7, bug: "reopen-get-error"}
			w := reopenKV(f)
			w.Reopens = 1
			w.Clients = clients
			r := f.runFault(t, w, false)
			if v := verdict(r); !strings.HasPrefix(v, "other:") || !strings.Contains(r.fatal[0], "Get after clean reopen 1 at op ") || !strings.Contains(r.fatal[0], "bad block") {
				t.Errorf("clients %d: verdict %q (%q), want the reopen read error as the failure", clients, v, r.fatal)
			}
		})
		t.Run(fmt.Sprintf("under a fault passes, clients %d", clients), func(t *testing.T) {
			f := &fakeKV{k: -1, seed: 7, bug: "reopen-get-error"}
			w := reopenKV(f)
			w.Reopens = 1
			w.Clients = clients
			r := f.runFault(t, w, true)
			if v := verdict(r); v != "" {
				t.Fatalf("clients %d: verdict %q (%q), want a pass: the error only ends the workload", clients, v, r.fatal)
			}
			if !slicesContains(r.logs, "Get after clean reopen 1") {
				t.Errorf("clients %d: logs %q lack the reopen read error", clients, r.logs)
			}
		})
	}
}

// TestRunKVReadsBeginBeforeClose: with CloseDuringReads the kit holds each
// Close until both readers' first Get has returned, so a store is never
// closed with no read issued on it — and, once Close yields to another
// goroutine (close-slow), a read lands inside it. Without the hold the
// readers are only runnable once Close blocks, and a blocking Close has
// served no Get when it began.
func TestRunKVReadsBeginBeforeClose(t *testing.T) {
	f := &fakeKV{bug: "close-slow", k: -1, seed: 7}
	w := smallKV(f)
	w.CloseDuringReads = true
	r := f.run(t, w, false)
	if v := verdict(r); v != "" {
		t.Fatalf("verdict %q (%q), want a pass", v, r.fatal)
	}
	if n := f.stores[0].atClose.Load(); n < 2 {
		t.Errorf("the closing store had served %d Gets when Close began, want at least 2, one per reader", n)
	}
	if f.overlaps.Load() == 0 {
		t.Error("no Get ran while a Close did, want the readers to overlap it")
	}
	// The control: with the field unset the workload runs no read at the
	// close, so nothing is issued on the store before it closes.
	g := &fakeKV{k: -1, seed: 7}
	r = g.run(t, smallKV(g), false)
	if v := verdict(r); v != "" {
		t.Fatalf("control: verdict %q (%q), want a pass", v, r.fatal)
	}
	if n := g.stores[0].atClose.Load(); n != 0 {
		t.Errorf("control: the closing store had served %d Gets when Close began, want 0: no read runs without the field", n)
	}
}

// TestKVReadsWaitBegunWaits: waitBegun holds the closer until both readers'
// first Get has returned, and returns at once when the readers never
// started (off). A native run cannot catch the dropped Wait through a store
// fake — whether the readers run before an unheld Close is the scheduler's
// race — so the contract is pinned here on the handshake itself: two reads
// outstanding, waitBegun does not return; both returned, it does; off, it
// does at once.
func TestKVReadsWaitBegunWaits(t *testing.T) {
	rd := &kvReads{}
	rd.begun.Add(2) // two readers' first Get is still out
	returned := make(chan struct{})
	go func() {
		rd.waitBegun()
		close(returned)
	}()
	select {
	case <-returned:
		t.Fatal("waitBegun returned with two reads outstanding, want it held")
	case <-time.After(500 * time.Millisecond):
	}
	rd.begun.Done()
	rd.begun.Done()
	select {
	case <-returned:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("waitBegun did not return after both reads returned")
	}
	rd.off = true
	rd.begun.Add(2)
	off := make(chan struct{})
	go func() {
		rd.waitBegun()
		close(off)
	}()
	select {
	case <-off:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("waitBegun did not return at once for readers that never started")
	}
}

// TestRunKVUnsetFieldsUnchanged: with none of the new fields set the
// workload runs exactly the golden operation list, opens twice and makes
// the calls TestKVGeneratorGolden's file pins.
func TestRunKVUnsetFieldsUnchanged(t *testing.T) {
	f := &fakeKV{k: -1}
	r := f.runFault(t, KVWorkload{Open: f.open, Ops: 80, Keys: 8, MaxValue: 80, Reopens: 0}, false)
	if v := verdict(r); v != "" {
		t.Fatalf("verdict %q (%q), want a pass", v, r.fatal)
	}
	want := kvGenerate(kvConfig{seed: 1, ops: 80, keys: 8, maxValue: 80}, 0)
	got := 0
	for _, l := range f.trace {
		if strings.HasPrefix(l, "put ") || strings.HasPrefix(l, "delete ") || l == "sync" {
			got++
		}
	}
	if got != len(want) {
		t.Errorf("%d store calls, want %d, the golden list's length", got, len(want))
	}
	if len(f.opens) != 2 {
		t.Errorf("%d opens, want 2", len(f.opens))
	}
}
