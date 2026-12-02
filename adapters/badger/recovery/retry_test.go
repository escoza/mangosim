package recovery

// The guest's bounded retry of an EIO at start (tool classes A and B of
// the research notes) and the dump's window
// (class C), each driven by -faultpick picks on a real run of the guest.
//
// The op numbers are the guest's own disk-op counter on node n0 and are pinned
// to seed 1 and this guest build: they move when the guest's file operations
// change (then re-derive them from the trace's "disk: EIO" lines). On seed 1:
//   - n0:0 is mkdir of /data in badger.Open; n0:0..11 fail every attempt of it
//     (class B).
//   - n0:22 is the fsync of 000001.vlog, the guest's stand-in fsync after open;
//     n0:22..69 fail every attempt of it (class A).
//   - n0:16, n0:21 are the .mem and .vlog truncates inside badger.Open, n0:18
//     is the DISCARD open: known limits, not excused (the 851 shape).
//   - n0:2558 is open data/000001.sst at 16.08 s, in the dump's db.Close (class C).
//
// A full run is about 60 s wall on a loaded box (a recovered start needs the
// workload to run), so those deadlines are longer than the 30 s of a run whose
// server never comes up. Every run has a Config.Ctx, so a livelock fails fast.

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/checker"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/raftguest/scenario"

	"badgeradapter/check"
	"badgeradapter/internal/harness"
)

// pickRun runs seed with the given disk ops of n0 replaced by EIO, under a wall deadline.
func pickRun(t *testing.T, seed uint64, ops []int, stop, wall time.Duration) (*scenario.Outcome, *check.Report, string) {
	t.Helper()
	o := harness.Opts(t, 0, "")
	ctx, cancel := harness.Deadline(t, wall, o)
	defer cancel()
	o.Ctx, o.StopAt = ctx, stop
	for _, op := range ops {
		if err := host.PickFlag(&o.Picks)(fmt.Sprintf("n0:%d=eio", op)); err != nil {
			t.Fatal(err)
		}
	}
	out, r := harness.Run(t, seed, o)
	return out, r, string(out.Result.Trace)
}

func rng(lo, hi int) []int {
	var r []int
	for i := lo; i <= hi; i++ {
		r = append(r, i)
	}
	return r
}

// One EIO in badger.Open (class B) or on the stand-in fsync (class A) is
// retried and the run goes on: the server comes up, puts are acked, nothing is
// excused (there is nothing to excuse), and the only open question is the dump
// the short run did not reach.
func TestScenarioRecover(t *testing.T) {
	for _, tc := range []struct {
		name  string
		op    int
		retry string
	}{
		{"open (class B)", 0, "RETRY open try 1"},
		{"stand-in fsync (class A)", 22, "RETRY fsync 000001.vlog try 1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, r, trace := pickRun(t, 1, []int{tc.op}, 4*time.Second, 90*time.Second)
			if !strings.Contains(trace, tc.retry) {
				t.Errorf("no %q line: the pick did not hit the retried op", tc.retry)
			}
			if !strings.Contains(trace, "SERVER up") || strings.Contains(trace, "FATAL") || strings.Contains(trace, "restart-failed-open") {
				t.Errorf("the server did not recover (SERVER up / FATAL / restart-failed-open)")
			}
			if s := r.Stats; s.AckedSeen == 0 {
				t.Errorf("recovered run acked nothing: %s", r.Summary())
			}
			if len(r.Warnings) != 0 {
				t.Errorf("a recovered start must not warn: %v", r.Warnings)
			}
			// acked puts are in the trace (their effects come with the dump). The run is cut at 4 s, before the dump: the kit's one finding is the
			// open dump-undecided marker (stop_test.go), not a store violation.
			harness.WantUndecided(t, tc.name, out)
		})
	}
}

// Every attempt fails (class A: the stand-in fsync, class B: badger.Open): the
// guest names restart-failed-open after its last try, the trace backs it, and
// the verdict is inconclusive, not a vacuous run. Three RETRY lines, then the
// FATAL on the fourth attempt.
func TestScenarioExhausted(t *testing.T) {
	for _, tc := range []struct {
		name  string
		ops   []int
		retry string
	}{
		{"open (class B)", rng(0, 11), "RETRY open try"},
		{"stand-in fsync (class A)", rng(22, 69), "RETRY fsync 000001.vlog try"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, r, trace := pickRun(t, 1, tc.ops, 0, 30*time.Second)
			if n := strings.Count(trace, tc.retry); n != 3 {
				t.Errorf("%d %q lines, want 3 (4 attempts)", n, tc.retry)
			}
			if strings.Count(trace, "| FATAL ") != 1 || strings.Count(trace, "id=restart-failed-open") != 1 {
				t.Errorf("want one FATAL and one restart-failed-open ack")
			}
			if out.Bad() || !r.OK() {
				t.Fatalf("exhausted retries under injected EIO must be inconclusive, got %s / %v / %v", r.Summary(), r.Violations, out.Report.Violations)
			}
			// The run is inconclusive (OK() with a warning): it must not read clean.
			if !r.Inconclusive() || harness.Clean(out, r) {
				t.Fatalf("exhausted retries under injected EIO must read inconclusive, never clean: inconclusive=%v, adapter %s", r.Inconclusive(), r.Summary())
			}
			if !strings.Contains(strings.Join(r.Warnings, "\n"), "restart failed under injected EIO: n0.0 exited with status 1") {
				t.Errorf("no inconclusive warning for n0.0: %v", r.Warnings)
			}
			s := r.Stats
			if s.Acked != 0 || s.AckedSeen != 0 || s.Dumped || !s.DumpFailed || !s.Done {
				t.Errorf("not the never-up shape: %+v", s)
			}
			// the dump never ran, so the client must not name "no-acked-put": that
			// ack would never get an effect (mutant: always emit it).
			if strings.Contains(trace, "id=no-acked-put") {
				t.Errorf("no-acked-put emitted though the dump never returned")
			}
		})
	}
}

// The excuse is narrow: an EIO the retry cannot meet (the .mem or .vlog
// truncate inside badger.Open leaves a half-created file, the 851 shape; the
// DISCARD open exits 1 with no FATAL line) is not an EIO-named FATAL after the
// last try. The guest names no restart-failed-open, so the server's exit and
// the vacuous run stay violations.
func TestScenarioNotExcused(t *testing.T) {
	for _, tc := range []struct {
		name string
		op   int
	}{
		{".mem truncate", 16},
		{".vlog truncate", 21},
		{"DISCARD open", 18},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, r, trace := pickRun(t, 1, []int{tc.op}, 0, 30*time.Second)
			if strings.Contains(trace, "id=restart-failed-open") {
				t.Errorf("restart-failed-open named for %s", tc.name)
			}
			if !out.Bad() || r.OK() || len(r.Warnings) != 0 {
				t.Fatalf("%s must stay a violation: %s / %v / warn %v", tc.name, r.Summary(), r.Violations, r.Warnings)
			}
			all := strings.Join(checker.Texts(r.Violations), "\n")
			for _, want := range []string{"restart failure: n0.0 exited with status 1", "vacuous run"} {
				if !strings.Contains(all, want) {
					t.Errorf("want %q among %v", want, r.Violations)
				}
			}
		})
	}
}

// Class C: an EIO inside the dump's db.Close (open data/000001.sst at 16.08 s).
// Badger retries the failed flush every 1 s, so the dump answers about 1 s late,
// past the old 900 ms window and inside the 3 s one. The run is clean and the
// dump reads back every acked put. The pick is that open's op number at stream
// layout 3 (job streams4-c5a-scan-dw: a forced EIO at each op from the 2414
// ops before 16.07 s hits "open data/000001.sst" at 16.08 s at op 2414, the
// first op of the dump's close). It was 2558 before the network's drop coin
// left the net stream, which changed the puts before the dump (1193 now).
func TestScenarioDumpWindow(t *testing.T) {
	out, r, trace := pickRun(t, 1, []int{2414}, 0, 180*time.Second)
	if !strings.Contains(trace, "disk: EIO open data/000001.sst") {
		t.Fatalf("the pick did not hit open data/000001.sst: op numbers moved")
	}
	if out.Bad() || !r.OK() || len(r.Warnings) != 0 {
		t.Fatalf("class C not clean: %s / %v / %v / %v", r.Summary(), r.Violations, r.Warnings, out.Report.Violations)
	}
	if s := r.Stats; !s.Dumped || s.DumpFailed || s.Acked == 0 {
		t.Fatalf("dump did not read back the acked puts: %+v", s)
	}
	late := harness.EvAt(t, out.Result.Trace, "CLIENT dump journal") - harness.EvAt(t, out.Result.Trace, "disk: EIO open data/000001.sst")
	if late < time.Second || late > 3*time.Second {
		t.Errorf("dump answered %v after the EIO, want in [1s, 3s] (retry every 1 s, window 3 s)", late)
	}
}
