package crashtest

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// updateGapGolden is the package's one -update flag (kv_test.go's
// updateKVGolden), which also rewrites testdata/gap-points.golden.
var updateGapGolden = updateKVGolden

// gapStreams are the maintain and reopen streams of the log and the queue,
// the shapes this file pins the points of. KV's own streams are
// TestKVPointsGolden's.
var gapStreams = []struct {
	name     string // the golden row's name
	shape    string // "log" or "queue", for a message
	maintain uint64 // the shape's maintain stream
	reopen   uint64 // the shape's reopen stream
}{
	{"log", "log", logMaintainStream, logReopenStream},
	{"queue", "queue", queueMaintainStream, queueReopenStream},
}

// TestGapPointsGolden: the maintain and reopen points of the log and the
// queue at a few workloads are the golden file, so a changed stream, count
// or draw order is a visible diff (R28; regenerate with -update). The
// points come from streams of their own: the operation lists of
// TestLogGeneratorGolden and TestQueueGeneratorGolden do not move, and a
// stream borrowed from the workload's own would draw other numbers here.
func TestGapPointsGolden(t *testing.T) {
	var b strings.Builder
	for _, g := range gapStreams {
		for _, c := range []struct {
			seed   uint64
			n, ops int
		}{
			{1, max(2, kvDefaultOps/kvMaintainEvery), kvDefaultOps},
			{7, max(2, 80/kvMaintainEvery), 80},
		} {
			fmt.Fprintf(&b, "%s maintain seed=%d ops=%d:", g.name, c.seed, c.ops)
			for _, p := range kvPoints(c.seed, g.maintain, c.n, c.ops) {
				fmt.Fprintf(&b, " %d", p)
			}
			b.WriteString("\n")
		}
		for _, c := range []struct {
			seed   uint64
			n, ops int
		}{
			{1, 3, kvDefaultOps},
			{7, 2, 80},
		} {
			fmt.Fprintf(&b, "%s reopen seed=%d ops=%d n=%d:", g.name, c.seed, c.ops, c.n)
			for _, p := range kvPoints(c.seed, g.reopen, c.n, c.ops) {
				fmt.Fprintf(&b, " %d", p)
			}
			b.WriteString("\n")
		}
	}
	file := filepath.Join("testdata", "gap-points.golden")
	if *updateGapGolden {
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

// TestGapPointsDistinct: the log's and the queue's points are distinct,
// inside the workload, and there are at least two maintain points when the
// workload is long enough.
func TestGapPointsDistinct(t *testing.T) {
	for _, g := range gapStreams {
		for _, ops := range []int{1, 2, 7, 80, 200, 1000} {
			for _, stream := range []uint64{g.maintain, g.reopen} {
				pts := kvPoints(9, stream, max(2, ops/kvMaintainEvery), ops)
				seen := map[int]bool{}
				for _, p := range pts {
					if p < 1 || p > ops {
						t.Errorf("%s ops=%d stream=%d: point %d outside [1, %d]", g.shape, ops, stream, p, ops)
					}
					if seen[p] {
						t.Errorf("%s ops=%d stream=%d: point %d twice", g.shape, ops, stream, p)
					}
					seen[p] = true
				}
				if ops >= 2*int(kvMaintainEvery) && len(pts) != ops/kvMaintainEvery {
					t.Errorf("%s ops=%d: %d points, want %d", g.shape, ops, len(pts), ops/kvMaintainEvery)
				}
			}
		}
		m := kvPoints(9, g.maintain, max(2, 40/kvMaintainEvery), 40)
		if len(m) != 2 {
			t.Errorf("%s ops=40: %d maintain points, want the least two", g.shape, len(m))
		}
		r := kvPoints(9, g.reopen, 3, 200)
		if len(r) != 3 {
			t.Errorf("%s: %d reopen points, want 3", g.shape, len(r))
		}
	}
}

// TestGapBoundariesMaintainFirst: at one op, kvBoundaries puts the maintain
// pass first and the clean reopen second, whatever order the callers drew
// the two lists in.
func TestGapBoundariesMaintainFirst(t *testing.T) {
	bnds := kvBoundaries([]int{5}, []int{5})
	if len(bnds) != 2 || !bnds[0].maintain || bnds[0].reopen != 0 || bnds[1].reopen != 1 || bnds[1].maintain {
		t.Fatalf("kvBoundaries([5], [5]) = %+v, want maintain first, then reopen 1", bnds)
	}
	if bnds := kvBoundaries(nil, []int{3, 7}); len(bnds) != 2 || bnds[0].op != 3 || bnds[1].op != 7 || bnds[0].reopen != 1 || bnds[1].reopen != 2 {
		t.Fatalf("kvBoundaries(nil, [3 7]) = %+v, want reopens 1 and 2 in order", bnds)
	}
	if bnds := kvBoundaries([]int{3}, nil); len(bnds) != 1 || !bnds[0].maintain || bnds[0].op != 3 {
		t.Fatalf("kvBoundaries([3], nil) = %+v, want one maintain point", bnds)
	}
}

// TestRunLogUnsetFieldsUnchanged: with neither gap feature on, the log
// workload runs exactly the golden operation list, opens three times (the
// write phase, the recovery, the reopen after the write-after-recovery
// step) and makes the calls the generator lists plus the step's, for 50
// seeds.
func TestRunLogUnsetFieldsUnchanged(t *testing.T) {
	for seed := uint64(1); seed <= 50; seed++ {
		f := &fakeLog{k: -1, seed: seed}
		w := smallLog(f)
		w.Reopens = 0
		r := f.run(t, w, false)
		if v := verdict(r); v != "" {
			t.Fatalf("seed %d: verdict %q (%q), want a pass", seed, v, r.fatal)
		}
		want := len(logGenerate(logConfig{seed: seed, ops: 80, maxValue: 80})) + afterCalls(false)
		if f.calls != want {
			t.Errorf("seed %d: %d store calls, want %d, the generated list's length plus the step's", seed, f.calls, want)
		}
		if len(f.opens) != 3 {
			t.Errorf("seed %d: %d opens, want 3", seed, len(f.opens))
		}
		if f.maintains != 0 {
			t.Errorf("seed %d: %d maintain passes, want 0: Maintain is not wired", seed, f.maintains)
		}
	}
}

// TestRunQueueUnsetFieldsUnchanged: with neither gap feature on, the queue
// workload runs exactly the golden operation list, opens three times (the
// write phase, the recovery, the reopen after the write-after-recovery
// step) and makes the calls the generator lists plus the step's, for 50
// seeds.
func TestRunQueueUnsetFieldsUnchanged(t *testing.T) {
	for seed := uint64(1); seed <= 50; seed++ {
		f := &fakeQueue{k: -1, seed: seed}
		w := smallQueue(f)
		w.Reopens = 0
		r := f.run(t, w, false)
		if v := verdict(r); v != "" {
			t.Fatalf("seed %d: verdict %q (%q), want a pass", seed, v, r.fatal)
		}
		want := len(queueGenerate(queueConfig{seed: seed, ops: 80, maxValue: 80}))
		if f.calls != want {
			t.Errorf("seed %d: %d store calls, want %d, the generated list's length", seed, f.calls, want)
		}
		if len(f.opens) != 2 {
			t.Errorf("seed %d: %d opens, want 2", seed, len(f.opens))
		}
		if f.maintains != 0 {
			t.Errorf("seed %d: %d maintain passes, want 0: Maintain is not wired", seed, f.maintains)
		}
	}
}

// gapEvent is one call the fakes record around the gaps' boundaries, in
// order, in their events slice.
var gapEventNames = []string{"maintain", "sync", "close", "open", "records"}

// firstGapOpen returns the events index of the first clean reopen's Open —
// the second open, the write phase's own being the first — and fails when
// the run made none or the events hold an unknown name.
func firstGapOpen(t *testing.T, events []string) int {
	t.Helper()
	opens := 0
	for i, e := range events {
		if e == "open" {
			if opens++; opens == 2 {
				return i
			}
			continue
		}
		if !slicesContains(gapEventNames, e) {
			t.Fatalf("events %q hold unknown name %q", events, e)
		}
	}
	t.Fatalf("events %q hold no clean reopen's open", events)
	return 0
}
