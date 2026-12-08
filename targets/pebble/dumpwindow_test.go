package pebble

// The dump window covers one supervisor restart of the store during the
// dump's reopen (adapters/pebble/timing.go DumpWindow), on the sweep seed
// that showed the gap: 703853. Its dump's reopen
// syncs the MANIFEST, an injected EIO ends the server (pebble's fail-stop,
// excused), the supervisor restarts it 500 ms later, and the client's retry
// that finds it up loses its SYN (one retransmit). The dump then lands on the
// restarted store with every acked write in the journal. With the old 900 ms
// window the client gave up 61 ms before the retransmitted dump arrived: the
// harness ack "dump-failed" and harness-incomplete, a tool artifact.

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/driver"
)

// keepTrace writes trace to PEBBLE_TRACES/<name>.trace when PEBBLE_TRACES is
// set (TestArm's convention), so a run's decisive lines can be read off the
// job; a clean seed's trace is not kept by the sweep.
func keepTrace(name string, trace []byte) {
	if dir := os.Getenv("PEBBLE_TRACES"); dir != "" {
		os.WriteFile(filepath.Join(dir, name+".trace"), trace, 0o644)
	}
}

// lineTime is the virtual time of the first field of a trace line.
func lineTime(t *testing.T, ln string) time.Duration {
	t.Helper()
	f, err := strconv.ParseFloat(strings.Fields(ln)[0], 64)
	if err != nil {
		t.Fatalf("bad time on %q: %v", ln, err)
	}
	return time.Duration(f * float64(time.Second))
}

// firstLine is the first trace line containing s.
func firstLine(t *testing.T, trace string, s string) string {
	t.Helper()
	for _, ln := range strings.Split(trace, "\n") {
		if strings.Contains(ln, s) {
			return ln
		}
	}
	t.Fatalf("no trace line contains %q", s)
	return ""
}

// firstLineAfter is the first trace line containing s at or after when.
func firstLineAfter(t *testing.T, trace, s string, when time.Duration) string {
	t.Helper()
	for _, ln := range strings.Split(trace, "\n") {
		if strings.Contains(ln, s) && lineTime(t, ln) >= when {
			return ln
		}
	}
	t.Fatalf("no trace line at or after %v contains %q", when, s)
	return ""
}

// wantFailStopAtDump asserts the server fail-stops inside the dump's reopen:
// the stop is the MANIFEST sync's, and the stopped incarnation's last "SERVER
// open begin" (its second: startup, then the dump) precedes it. It returns
// the dump's reopen time and the stop's.
func wantFailStopAtDump(t *testing.T, trace string) (reopen, atStop time.Duration) {
	t.Helper()
	stop := firstLine(t, trace, "| FAILSTOP io=")
	if !strings.Contains(stop, "fatal: MANIFEST sync failed") {
		t.Fatalf("the fail-stop is not the MANIFEST sync of the dump's reopen: %s", stop)
	}
	node := strings.Fields(stop)[1]
	var opens []string
	for _, ln := range strings.Split(trace, "\n") {
		if f := strings.Fields(ln); len(f) > 2 && f[1] == node && strings.Contains(ln, "| SERVER open begin") {
			opens = append(opens, ln)
		}
	}
	if len(opens) != 2 {
		t.Fatalf("incarnation %s opened %d times, want 2 (startup, the dump): %v", node, len(opens), opens)
	}
	if reopen, atStop = lineTime(t, opens[1]), lineTime(t, stop); reopen >= atStop {
		t.Fatalf("the dump's reopen (%v) is not before the fail-stop (%v)", reopen, atStop)
	}
	return reopen, atStop
}

// wantRestartInsideWindow is wantFailStopAtDump plus the restart: the
// supervisor restarts the stopped server, the restarted one listens, and the
// dump lands after that. It returns the dump's reopen time and the landing's.
func wantRestartInsideWindow(t *testing.T, trace string) (reopen, landed time.Duration) {
	t.Helper()
	reopen, atStop := wantFailStopAtDump(t, trace)
	restart := lineTime(t, firstLine(t, trace, "SUPERVISOR restart n0 "))
	// The restarted server's listen: the first "SERVER up" after the restart
	// (incarnation 0's is the startup's, long before).
	up := lineTime(t, firstLineAfter(t, trace, "| SERVER up nosync ", restart))
	if !(atStop <= restart && restart < up) {
		t.Fatalf("the supervisor restart (%v) and the restarted server's listen (%v) do not follow the stop (%v)", restart, up, atStop)
	}
	if landed = lineTime(t, firstLine(t, trace, "| CLIENT dump journal=")); landed <= up {
		t.Fatalf("the dump landed at %v, before the restarted server listened (%v)", landed, up)
	}
	return reopen, landed
}

// Sweep seed 703853 with the sweep row: the store restarts once inside the
// dump window and the dump lands, so the seed is ok (every acked write read
// back), where the 900 ms window made it bad (harness-incomplete over the
// harness ack dump-failed).
func TestDumpWindowCoversRestart(t *testing.T) {
	out, r := run(t, 703853, parsed(t, sweepRow))
	if !r.OK() || len(r.Warnings) != 0 {
		t.Fatalf("seed 703853: %s / violations %v / warnings %v", r.Summary(), r.Violations, r.Warnings)
	}
	if !r.Stats.Dumped || !r.Stats.Done || r.Stats.FailStops != 1 || r.Stats.Acked == 0 || r.Stats.Acked != r.Stats.AckedSeen || r.Stats.Effects != r.Stats.Acked {
		t.Fatalf("seed 703853: %s, want dumped=true done=true failstops=1 and every acked write in the journal", r.Summary())
	}
	keepTrace("dumpwindow-703853-sweep", out.Result.Trace)
	tr := string(out.Result.Trace)
	if strings.Contains(tr, "id=dump-failed") {
		t.Fatalf("seed 703853: the client named a failed dump though the dump landed")
	}
	reopen, landed := wantRestartInsideWindow(t, tr)
	t.Logf("seed 703853: dump reopen %v, landed %v (%v after the reopen)", reopen, landed, landed-reopen)
}

// The window only waits for a store that comes back. Without the supervisor
// (the ext4 arm: the same seed, the same EIO at the dump's reopen) the server
// stays down, the client's tries are refused to the deadline, and the outcome
// is the named "dump-failed": never ok (the run is inconclusive).
func TestDumpWindowFailsClosed(t *testing.T) {
	out, r := run(t, 703853, arm(t, "ext4"))
	keepTrace("dumpwindow-703853-ext4", out.Result.Trace)
	tr := string(out.Result.Trace)
	wantFailStopAtDump(t, tr)
	if strings.Contains(tr, "SUPERVISOR restart") {
		t.Fatalf("the ext4 arm has no supervisor, but the trace restarts the server")
	}
	if strings.Contains(tr, "| CLIENT dump journal=") || !strings.Contains(tr, "EV ack scope=harness id=dump-failed") || !r.Stats.DumpFailed || r.Stats.Dumped {
		t.Fatalf("seed 703853 without the supervisor: the dump did not end in dump-failed: %s", r.Summary())
	}
	if v, cs := judged(t, r); v != driver.Inconclusive || len(cs) != 0 {
		t.Fatalf("seed 703853 without the supervisor: verdict %s %v, want %s: %s %v", v, cs, driver.Inconclusive, r.Summary(), r.Warnings)
	}
	// The window is a deadline, not a give-up-early bound: the ext4 arm's
	// tries are refused to the last one and every wait is clamped to the
	// deadline, so the FAILED line is at DumpAt + DumpWindow exactly (19.2 s;
	// adapters/pebble/timing.go, pinned there by timing_test.go — this module
	// does not import pebbleadapter). A guest window of DumpWindow -
	// Retransmit names the failure 200 ms early, at 19.0 s (the mutant
	// win-minus-retransmit-guest).
	const (
		dumpAt     = 18 * time.Second
		dumpWindow = 1200 * time.Millisecond
	)
	if got, want := lineTime(t, firstLine(t, tr, "CLIENT dump FAILED")), dumpAt+dumpWindow; got != want {
		t.Fatalf("CLIENT dump FAILED at %v, want exactly %v (DumpAt + DumpWindow)", got, want)
	}
}
