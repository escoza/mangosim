package check

// The time leg of the FAILSTOP excuse (harness checklist item 10): the stop is
// excused only when an injected fault of its kind, in the same incarnation, is
// at most failStopWindow before the FAILSTOP line. Review 692 on #392 (B3):
// the fault moved from 3.27 s to 0 s was still excused. Mutant for every test
// here: the bound dropped (gap <= failStopWindow always true) -> the "outside"
// cases are excused and fail.
//
// Every stop here names no failed sync: a stop whose text names the failed
// fsync itself ("sync <path>: <errno>") is excused past the window by the late
// leg of latesync_test.go, so it cannot test the bound.

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// stopEIONoSync is a fatal eio stop whose text names a write, not a sync: the
// late sync leg never applies, only failStopWindow bounds it.
const stopEIONoSync = "FAILSTOP io=eio fatal: pebble: fatal commit error: write /data/000002.log: input/output error"

// failStoppedGap is failStopped with the fault line gap before the stop line.
// An optional farFault is placed before everything else on n0.0.
func failStoppedGap(fault, stop string, code int, gap time.Duration, farFault string) []byte {
	tr := started(0)
	if farFault != "" {
		tr.raw("n0.0", farFault)
		tr.t += time.Hour
	}
	tr.raw("n0.0", fault)
	tr.t += gap - time.Millisecond // raw adds the 1 ms of the next line
	tr.say("n0.0", stop)
	tr.ev("n0.0", "ack", "scope", "harness", "id", "restart-failed-"+strings.Fields(stop)[1][3:])
	tr.raw("n0.0", fmt.Sprintf("exit %d", code))
	tr.say("n0.1", "SERVER up nosync false")
	return tr.dumped("n0.1", ids...).bytes()
}

func TestFailStopWindow(t *testing.T) {
	type site struct {
		fault, stop string
		code        int
	}
	sites := map[string]site{
		"fatal eio":     {eioLine, stopEIONoSync, 1},
		"fatal enospc":  {enospcLine, "FAILSTOP io=enospc fatal: x", 1},
		"open eio":      {eioLine, "FAILSTOP io=eio open: open /data: input/output error", 1},
		"open enospc":   {enospcLine, "FAILSTOP io=enospc open: open /data: no space left on device", 1},
		"recovered eio": {eioLine, "FAILSTOP io=eio panic: write /data/000004.log: input/output error", 2},
	}
	for name, s := range sites {
		for gap, excused := range map[time.Duration]bool{
			time.Millisecond:             true,
			failStopWindow:               true,  // on the bound
			failStopWindow + 1:           false, // 1 ns outside
			time.Second:                  false,
			failStopWindow + time.Minute: false,
		} {
			r := check(t, failStoppedGap(s.fault, s.stop, s.code, gap, ""))
			if got := !hasClass(r, "restart failure"); got != excused {
				t.Errorf("%s, fault %v before the stop: excused=%v, want %v: %s %v", name, gap, got, excused, r.Summary(), r.Violations)
			}
			if excused && (r.Stats.FailStops != 1 || len(r.Stats.StopGaps) != 1 || r.Stats.StopGaps[0] != gap) {
				t.Errorf("%s, gap %v: stats %s", name, gap, r.Summary())
			}
		}
	}
}

// A stale fault does not excuse the stop, and does not hide a nearer one: the
// nearest fault of the kind decides.
func TestFailStopWindowNearestFault(t *testing.T) {
	near := check(t, failStoppedGap(eioLine, stopEIONoSync, 1, time.Millisecond, "disk: EIO fsync ino=2"))
	wantOK(t, "old fault then a near one", near)
	far := check(t, failStoppedGap(eioLine, stopEIONoSync, 1, failStopWindow+1, "disk: EIO fsync ino=2"))
	wantClass(t, "two stale faults", far, "restart failure")
	// A fault of the other kind inside the window is not the cause.
	tr := started(0).raw("n0.0", eioLine)
	tr.t += failStopWindow
	tr.raw("n0.0", enospcLine)
	tr.say("n0.0", stopEIONoSync).ev("n0.0", "ack", "scope", "harness", "id", "restart-failed-eio").raw("n0.0", "exit 1")
	tr.say("n0.1", "SERVER up nosync false")
	wantClass(t, "other kind inside, own kind outside", check(t, tr.dumped("n0.1", ids...).bytes()), "restart failure")
}

// Real seed 15, n0.0: the fatal commit error and its EIO share the trace time.
// The reviewer's probe moves the EIO line's time earlier; at 0 s it is 3.27 s
// before the stop and is not its cause.
func TestRealFailStopTimeWindow(t *testing.T) {
	base := load(t, "rotatewal-panic-eio-seed15.txt.gz")
	const fault = "n0.0  disk: EIO fsync ino=9"
	var stopAt int64
	for _, l := range strings.Split(string(base), "\n") {
		if strings.Contains(l, "n0.0  | FAILSTOP io=eio fatal") {
			stopAt = nsAt(at(l))
		}
	}
	if stopAt == 0 || !strings.Contains(string(base), fault) {
		t.Fatal("fixture lacks the n0.0 FAILSTOP or its fault")
	}
	// moved puts the fault line gap before the n0.0 FAILSTOP; it keeps its place
	// in the file.
	moved := func(gap time.Duration) []byte {
		ts := stopAt - int64(gap)
		return mutate(base, func(l string) []string {
			if strings.Contains(l, fault) {
				return []string{fmt.Sprintf("%d.%09d", ts/1e9, ts%1e9) + l[len(at(l)):]}
			}
			return []string{l}
		})
	}
	ctl := Check(base, Config{Servers: 1})
	if hasClass(ctl, "restart failure") || ctl.Stats.FailStops < 2 {
		t.Fatalf("control: %s %v", ctl.Summary(), ctl.Violations)
	}
	for _, g := range []time.Duration{0, failStopWindow} {
		r := Check(moved(g), Config{Servers: 1})
		if hasClass(r, "restart failure") || r.Stats.FailStops != ctl.Stats.FailStops {
			t.Errorf("fault %v before the stop: want excused: %s %v", g, r.Summary(), r.Violations)
		}
	}
	for name, g := range map[string]time.Duration{
		"1 ns outside":        failStopWindow + 1,
		"1 s":                 time.Second,
		"at 0 s (review 692)": time.Duration(stopAt),
	} {
		r := Check(moved(g), Config{Servers: 1})
		if !hasClass(r, "restart failure") || r.Stats.FailStops != ctl.Stats.FailStops-1 {
			t.Errorf("fault %s before the stop (%v): want a restart failure and one excuse fewer: %s %v", name, g, r.Summary(), r.Violations)
		}
	}
}
