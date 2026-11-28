package check

// The late leg of the FAILSTOP excuse (check.go's incarnation.walStopCause,
// seed 2478's shape): pebble's async WAL writer surfaces a failed WAL write's
// error at the next commit, 68 ms after the fault, far outside failStopWindow.
// The stop is excused past the window only through the WAL tie: the FAILSTOP
// text and the guest's walerr line name the same file, and the walerr came
// within failStopWindow of the injected fault. Every broken tie keeps the
// restart failure. Mutants: B1 the path match dropped, B2 the walerr (WAL
// proof) dropped, B3 the walerr's own window dropped — each row here fails on
// its mutant, and the rows of window_test.go still hold with no walerr lines.

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

const (
	lateFault = "disk: EIO write ino=19 off=0 len=2093 landed=0"
	lateWal   = "PEBBLE walerr write /data/000015.log: write /data/000015.log: input/output error"
	lateStop  = "FAILSTOP io=eio fatal: pebble: fatal commit error: write /data/000015.log: input/output error"
)

// lateStopTr is failStoppedGap's shape plus the WAL tie: the walerr line sits
// faultToWal after the fault, the stop walToStop after the walerr. A ""
// walErr drops the walerr line.
func lateStopTr(fault, walErr, stop string, code int, faultToWal, walToStop time.Duration) []byte {
	tr := started(0)
	tr.raw("n0.0", fault)
	if walErr != "" {
		tr.t += faultToWal - time.Millisecond
		tr.say("n0.0", walErr)
	}
	tr.t += walToStop - time.Millisecond
	tr.say("n0.0", stop)
	if strings.HasPrefix(stop, "FAILSTOP io=") {
		tr.ev("n0.0", "ack", "scope", "harness", "id", "restart-failed-"+strings.Fields(stop)[1][3:])
	}
	tr.raw("n0.0", fmt.Sprintf("exit %d", code))
	tr.say("n0.1", "SERVER up nosync false")
	return tr.dumped("n0.1", ids...).bytes()
}

// The late stop is excused through the tie, on every site and both kinds.
func TestLateWALFailStopExcused(t *testing.T) {
	for name, c := range map[string]struct {
		fault, walErr, stop string
		code                int
	}{
		"fatal eio (seed 2478's shape)": {lateFault, lateWal, lateStop, 1},
		"panic site":                    {lateFault, lateWal, "FAILSTOP io=eio panic: write /data/000015.log: input/output error", 2},
		"open site":                     {lateFault, lateWal, "FAILSTOP io=eio open: open /data/000015.log: input/output error", 1},
		"fatal enospc": {"disk: ENOSPC write ino=19 off=0 len=2093 landed=0",
			"PEBBLE walerr write /data/000015.log: write /data/000015.log: no space left on device",
			"FAILSTOP io=enospc fatal: pebble: fatal commit error: write /data/000015.log: no space left on device", 1},
	} {
		r := check(t, lateStopTr(c.fault, c.walErr, c.stop, c.code, 0, 68*time.Millisecond))
		wantOK(t, name, r)
		if r.Stats.FailStops != 1 || len(r.Stats.StopGaps) != 1 || r.Stats.StopGaps[0] != 68*time.Millisecond {
			t.Fatalf("%s: stats %s", name, r.Summary())
		}
	}
}

// Every tie of the late excuse, broken in turn: the exit stays a restart
// failure (B1 the shared path, B2 the walerr proving the fault hit a WAL
// file, B3 the walerr inside failStopWindow of the fault).
func TestLateWALFailStopNotExcused(t *testing.T) {
	rows := map[string][]byte{
		"another file in the stop (B1)": lateStopTr(lateFault, lateWal,
			"FAILSTOP io=eio fatal: pebble: fatal commit error: write /data/000016.log: input/output error", 1, 0, 68*time.Millisecond),
		"no walerr at all (B2)": lateStopTr(lateFault, "", lateStop, 1, 0, 68*time.Millisecond),
		"walerr of the other kind (B2)": lateStopTr(lateFault,
			"PEBBLE walerr write /data/000015.log: write /data/000015.log: no space left on device",
			lateStop, 1, 0, 68*time.Millisecond),
		"the stop names no path": lateStopTr(lateFault, lateWal,
			"FAILSTOP io=eio fatal: pebble: fatal commit error: sync: input/output error", 1, 0, 68*time.Millisecond),
		"walerr 500ms after the fault (B3)": lateStopTr(lateFault, lateWal, lateStop, 1, 500*time.Millisecond, 68*time.Millisecond),
		// The walerr's time moved 50ms past the stop, its line kept in place:
		// the tie must not read a future line's time as the fault's own error.
		"walerr after the stop": walAfterStop(t, lateStopTr(lateFault, lateWal, lateStop, 1, 0, 68*time.Millisecond)),
		// The injected fault 5ms after the walerr (O3 drops the w.at >= f.at
		// leg): a fault later than the walerr is not the one whose error it
		// logged. The stop stays 68ms after the fault, past the window.
		"the fault after the walerr (O3)": lateStopTr(lateFault, lateWal, lateStop, 1, -5*time.Millisecond, 73*time.Millisecond),
		// The fatal path exits 1; exit 2 is another path's code (P6).
		"the fatal stop exiting 2 (P6)": lateStopTr(lateFault, lateWal, lateStop, 2, 0, 68*time.Millisecond),
		// An ENOSPC fault pairs the eio walerr inside its window while the eio
		// fault sits 96ms before it (and 164ms before the stop, past the
		// window, so the late leg decides): the walerr's window tie must only
		// pair a fault of its own kind (O5 drops f.kind != kind).
		"an enospc fault inside the walerr's window (O5)": enospcInWalWindowTr(),
	}
	for name, tr := range rows {
		wantClass(t, name, check(t, tr), "restart failure")
	}
}

// walAfterStop rewrites the walerr line's time to 50ms after the FAILSTOP's,
// keeping the line's place in the file.
func walAfterStop(t *testing.T, tr []byte) []byte {
	t.Helper()
	var stop int64
	for _, l := range strings.Split(string(tr), "\n") {
		if strings.Contains(l, " n0.0  | FAILSTOP io=eio") {
			stop = nsAt(at(l))
		}
	}
	if stop == 0 {
		t.Fatal("fixture lacks the n0.0 FAILSTOP line")
	}
	x := stop + 50_000_000
	return mutate(tr, func(l string) []string {
		if strings.Contains(l, " n0.0  | PEBBLE walerr write /data/000015.log") {
			return []string{fmt.Sprintf("%d.%09d", x/1e9, x%1e9) + l[len(at(l)):]}
		}
		return []string{l}
	})
}

// enospcInWalWindowTr: an EIO fault 164ms before the stop (past the window, so
// the late WAL leg decides it), an ENOSPC fault 1ms before the EIO walerr that
// names the stop's path. The walerr's window tie must pair it with a fault of
// its own kind: the ENOSPC fault is inside its window but of the other kind
// (mutant O5 drops the f.kind != kind leg).
func enospcInWalWindowTr() []byte {
	tr := started(0)
	tr.raw("n0.0", lateFault) // the eio fault, at T
	tr.t += 94 * time.Millisecond
	tr.raw("n0.0", "disk: ENOSPC write ino=19 off=0 len=2093 landed=0") // at T+95ms
	tr.say("n0.0", lateWal)                                             // the eio walerr, at T+96ms
	tr.t += 67 * time.Millisecond
	tr.say("n0.0", lateStop) // at T+164ms, 68ms after the walerr
	tr.ev("n0.0", "ack", "scope", "harness", "id", "restart-failed-eio")
	tr.raw("n0.0", "exit 1")
	tr.say("n0.1", "SERVER up nosync false")
	return tr.dumped("n0.1", ids...).bytes()
}
