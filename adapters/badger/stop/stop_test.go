package stop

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
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/raftguest/scenario"

	"badgeradapter/check"
	"badgeradapter/internal/harness"
)

// stopAt runs seed at -faults 0 with the run cut at stop.
func stopAt(t *testing.T, seed uint64, stop time.Duration) (*scenario.Outcome, *check.Report) {
	t.Helper()
	o := harness.Opts(t, 0, "")
	o.StopAt = stop
	return harness.Run(t, seed, o)
}

// The repro of review 505: -stop 18s and -stop 5s on seeds 15 and 16 were
// ok:true. They are bad now, with the acked puts counted from the trace. The
// dump now starts at 16 s (it was 19 s), so the 18 s cut of the original repro
// falls inside the dump (cell 3 below); the last second before the dump, 15 s,
// takes its place.
func TestStopBeforeDumpIsNeverOK(t *testing.T) {
	for _, stop := range []time.Duration{15 * time.Second, 5 * time.Second} {
		for _, seed := range []uint64{15, 16} {
			what := fmt.Sprintf("seed %d -stop %v", seed, stop)
			out, r := stopAt(t, seed, stop)
			harness.WantUndecided(t, what, out)
			if r.OK() || !slices.Contains(r.Classes(), "harness-incomplete") || r.Stats.AckedSeen == 0 || r.Stats.Dumped {
				t.Fatalf("%s: want harness-incomplete with the trace's acks counted: %s %v", what, r.Summary(), r.Violations)
			}
		}
	}
}

// Cell 1: t before the first ack (the client's workload starts at 2 s).
func TestStopBeforeFirstAck(t *testing.T) {
	out, r := stopAt(t, 15, 2*time.Second)
	harness.WantUndecided(t, "-stop 2s", out)
	if r.OK() || r.Stats.AckedSeen != 0 {
		t.Fatalf("-stop 2s: %s %v", r.Summary(), r.Violations)
	}
}

// Cell 2: t mid-workload.
func TestStopMidWorkload(t *testing.T) {
	out, r := stopAt(t, 15, 9*time.Second)
	harness.WantUndecided(t, "-stop 9s", out)
	if r.OK() || r.Stats.AckedSeen == 0 || !slices.Contains(r.Classes(), "harness-incomplete") {
		t.Fatalf("-stop 9s: %s %v", r.Summary(), r.Violations)
	}
}

// Cell 3: t during the dump: the server has read the journal (its effect events
// are in the trace) but the marker is not closed yet. The cut is taken from the
// full run's own timing.
func TestStopDuringDump(t *testing.T) {
	full, fr := stopAt(t, 15, 20*time.Second)
	if !harness.Clean(full, fr) {
		t.Fatalf("full run not clean: %s", fr.Summary())
	}
	eff := harness.EvAt(t, full.Result.Trace, "EV effect scope=badger ")
	closed := harness.EvAt(t, full.Result.Trace, "EV effect scope=harness id=dump-undecided")
	if closed <= eff {
		t.Fatalf("no gap between the journal read (%v) and the marker close (%v) to cut in", eff, closed)
	}
	stop := eff + (closed-eff)/2
	out, r := stopAt(t, 15, stop)
	if !strings.Contains(string(out.Result.Trace), "EV effect scope=badger ") {
		t.Fatalf("-stop %v: the cut is before the journal read", stop)
	}
	harness.WantUndecided(t, fmt.Sprintf("-stop %v", stop), out)
	if r.OK() {
		t.Fatalf("-stop %v: %s", stop, r.Summary())
	}
}

// Cell 4: t after the dump. The marker is closed and every acked put is matched
// to its journal entry, so the kit is clean; at the default stop the whole
// check is clean.
func TestStopAfterDump(t *testing.T) {
	out, r := stopAt(t, 15, 20*time.Second)
	if !harness.Clean(out, r) {
		t.Fatalf("-stop 20s not clean: %s %v %v", r.Summary(), r.Violations, out.Report.Violations)
	}
	if !r.Stats.Dumped || r.Stats.AckedSeen != r.Stats.Acked || r.Stats.Acked == 0 {
		t.Fatalf("-stop 20s: dump=%v, %d acked puts in the trace of %d", r.Stats.Dumped, r.Stats.AckedSeen, r.Stats.Acked)
	}
}
