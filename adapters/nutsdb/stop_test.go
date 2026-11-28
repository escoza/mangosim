package nutsdbadapter

// Run stops at time t (review 505). The guest emits the harness ack
// "dump-undecided" when the client starts and closes it only after the dump has
// an outcome (every held ack released, or "dump-failed" named). So a run that
// stops before that outcome is bad in the kit (out.Report, what a sweep uses),
// however far the workload got; it is never ok with durability unobserved. One
// test per cell of the state matrix over the stop time t, on a fault-free seed
// (the workload and the dump timing are then fixed by the seed, and -stop does
// not change the run before t).

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/checker"
	"go.escoza.com/mangosim/raftguest/scenario"

	"nutsdbadapter/check"
)

// stopAt runs seed at -faults 0 with the run cut at stop.
func stopAt(t *testing.T, seed uint64, stop time.Duration) (*scenario.Outcome, *check.Report) {
	t.Helper()
	o := opts(t, 0, "")
	o.StopAt = stop
	return run(t, seed, o)
}

// wantUndecided asserts the kit verdict is bad and its one ack violation is the
// open dump-undecided marker.
func wantUndecided(t *testing.T, what string, out *scenario.Outcome) {
	t.Helper()
	if !out.Bad() {
		t.Fatalf("%s: kit verdict is ok though the dump never decided: %v", what, checker.Texts(out.Report.Violations))
	}
	n := 0
	for _, v := range out.Report.Violations {
		if v.Class() == "ack-without-effect" {
			n++
			if !strings.Contains(v.Text(), `"dump-undecided" (scope "harness")`) {
				t.Fatalf("%s: ack violation is not the dump-undecided marker: %s", what, v.Text())
			}
		}
	}
	if n != 1 {
		t.Fatalf("%s: %d ack-without-effect in the kit verdict, want 1 (dump-undecided): %v", what, n, checker.Texts(out.Report.Violations))
	}
}

// evAt is the virtual time of the first trace line containing s.
func evAt(t *testing.T, trace []byte, s string) time.Duration {
	t.Helper()
	for _, ln := range strings.Split(string(trace), "\n") {
		if strings.Contains(ln, s) {
			f, err := strconv.ParseFloat(strings.Fields(ln)[0], 64)
			if err != nil {
				t.Fatalf("bad time on %q: %v", ln, err)
			}
			return time.Duration(f * float64(time.Second))
		}
	}
	t.Fatalf("no trace line contains %q", s)
	return 0
}

// The repro of review 505: -stop 18s and -stop 5s on seeds 15 and 16 were
// ok:true. They are bad now, with the acked puts counted from the trace.
func TestStopBeforeDumpIsNeverOK(t *testing.T) {
	for _, stop := range []time.Duration{18 * time.Second, 5 * time.Second} {
		for _, seed := range []uint64{15, 16} {
			what := fmt.Sprintf("seed %d -stop %v", seed, stop)
			out, r := stopAt(t, seed, stop)
			wantUndecided(t, what, out)
			if r.OK() || !slices.Contains(r.Classes(), "harness-incomplete") || r.Stats.AckedSeen == 0 || r.Stats.Dumped {
				t.Fatalf("%s: want harness-incomplete with the trace's acks counted: %s %v", what, r.Summary(), r.Violations)
			}
		}
	}
}

// Cell 1: t before the first ack (the client's workload starts at 2 s).
func TestStopBeforeFirstAck(t *testing.T) {
	out, r := stopAt(t, 15, 2*time.Second)
	wantUndecided(t, "-stop 2s", out)
	if r.OK() || r.Stats.AckedSeen != 0 {
		t.Fatalf("-stop 2s: %s %v", r.Summary(), r.Violations)
	}
}

// Cell 2: t mid-workload.
func TestStopMidWorkload(t *testing.T) {
	out, r := stopAt(t, 15, 9*time.Second)
	wantUndecided(t, "-stop 9s", out)
	if r.OK() || r.Stats.AckedSeen == 0 || !slices.Contains(r.Classes(), "harness-incomplete") {
		t.Fatalf("-stop 9s: %s %v", r.Summary(), r.Violations)
	}
}

// Cell 3: t during the dump: the server has read the journal (its effect events
// are in the trace) but the marker is not closed yet. The cut is taken from the
// full run's own timing.
func TestStopDuringDump(t *testing.T) {
	full, fr := stopAt(t, 15, 20*time.Second)
	if !readsClean(full, fr) {
		t.Fatalf("full run not clean: %s", fr.Summary())
	}
	eff := evAt(t, full.Result.Trace, "EV effect scope=nutsdb ")
	closed := evAt(t, full.Result.Trace, "EV effect scope=harness id=dump-undecided")
	if closed <= eff {
		t.Fatalf("no gap between the journal read (%v) and the marker close (%v) to cut in", eff, closed)
	}
	stop := eff + (closed-eff)/2
	out, r := stopAt(t, 15, stop)
	if !strings.Contains(string(out.Result.Trace), "EV effect scope=nutsdb ") {
		t.Fatalf("-stop %v: the cut is before the journal read", stop)
	}
	wantUndecided(t, fmt.Sprintf("-stop %v", stop), out)
	if r.OK() {
		t.Fatalf("-stop %v: %s", stop, r.Summary())
	}
}

// Cell 4: t after the dump. The marker is closed and every acked put is matched
// to its journal entry, so the kit is clean; at the default stop the whole
// check is clean.
func TestStopAfterDump(t *testing.T) {
	out, r := stopAt(t, 15, 20*time.Second)
	if !readsClean(out, r) {
		t.Fatalf("-stop 20s not clean: %s %v %v", r.Summary(), r.Violations, out.Report.Violations)
	}
	if !r.Stats.Dumped || r.Stats.AckedSeen != r.Stats.Acked || r.Stats.Acked == 0 {
		t.Fatalf("-stop 20s: dump=%v, %d acked puts in the trace of %d", r.Stats.Dumped, r.Stats.AckedSeen, r.Stats.Acked)
	}
}
