package rosedbadapter

// Run stops at time t (the nutsdb and bbolt pattern, review 505). The guest
// emits the harness ack "dump-undecided" when the client starts and closes it
// only after the dump has an outcome (every held ack released, or
// "dump-failed" named). So a run that stops before that outcome is bad in the
// judge (out.Report, what a sweep uses), however far the workload got; it is
// never ok with durability unobserved. One test per cell of the state matrix
// over the stop time t, on a fault-free seed: the workload and the dump timing
// are then fixed by the seed, and -stop does not change the run before t.

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/checker"
	"go.escoza.com/mangosim/raftguest/scenario"
)

// stopAt runs seed at -faults 0 with the run cut at stop. The wall deadline
// makes a livelock fail fast (the 10-minute test timeout is too late).
func stopAt(t *testing.T, seed uint64, stop time.Duration) *scenario.Outcome {
	t.Helper()
	o := opts(t, 0, "")
	o.StopAt = stop
	o.Ctx = deadline(t, o)
	return run(t, seed, o)
}

// wantUndecided asserts the verdict is bad and its one ack violation is the
// open dump-undecided marker.
func wantUndecided(t *testing.T, what string, out *scenario.Outcome) {
	t.Helper()
	if !out.Bad() {
		t.Fatalf("%s: verdict is ok though the dump never decided: %v", what, checker.Texts(out.Report.Violations))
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
		t.Fatalf("%s: %d ack-without-effect in the verdict, want 1 (dump-undecided): %v", what, n, checker.Texts(out.Report.Violations))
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

// Cell 1: t before the first ack (the client's workload starts at 2 s).
func TestStopBeforeFirstAck(t *testing.T) {
	out := stopAt(t, 1, 2*time.Second)
	wantUndecided(t, "-stop 2s", out)
	if n := strings.Count(string(out.Result.Trace), "EV ack scope=rosedb"); n != 0 {
		t.Fatalf("-stop 2s: %d acks before the workload started", n)
	}
}

// Cell 2: t mid-workload and before the dump, whatever was acked so far.
func TestStopMidWorkload(t *testing.T) {
	for _, stop := range []time.Duration{5 * time.Second, 9 * time.Second, 18 * time.Second} {
		out := stopAt(t, 1, stop)
		wantUndecided(t, fmt.Sprintf("-stop %v", stop), out)
		if s := statsOf(out.Result.Trace); s.Dumped {
			t.Fatalf("-stop %v: the dump ran: %+v", stop, s)
		}
	}
}

// Cell 3: t during the dump: the server has reopened and scanned the journal
// (its effect events are in the trace) but the marker is not closed yet. The
// cut is taken from the full run's own timing.
func TestStopDuringDump(t *testing.T) {
	full := stopAt(t, 1, 0)
	if full.Bad() {
		t.Fatalf("full run not clean: %v", full.Report.Violations)
	}
	eff := evAt(t, full.Result.Trace, "EV effect scope=rosedb ")
	closed := evAt(t, full.Result.Trace, "EV effect scope=harness id=dump-undecided")
	if closed <= eff {
		t.Fatalf("no gap between the journal read (%v) and the marker close (%v) to cut in", eff, closed)
	}
	stop := eff + (closed-eff)/2
	out := stopAt(t, 1, stop)
	if !strings.Contains(string(out.Result.Trace), "EV effect scope=rosedb ") {
		t.Fatalf("-stop %v: the cut is before the journal read", stop)
	}
	wantUndecided(t, fmt.Sprintf("-stop %v", stop), out)
}

// Cell 4: t after the dump. The marker is closed and every acked put is matched
// to its journal entry, so the verdict is clean; at the default stop too.
func TestStopAfterDump(t *testing.T) {
	for _, stop := range []time.Duration{0, 20 * time.Second} {
		out := stopAt(t, 1, stop)
		s := statsOf(out.Result.Trace)
		if out.Bad() || !s.Dumped || s.Acked == 0 {
			t.Fatalf("-stop %v not clean: %v %+v", stop, out.Report.Violations, s)
		}
	}
}
