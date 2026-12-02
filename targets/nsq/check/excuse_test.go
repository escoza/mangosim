package check

// nsq's documented OS or IO subsystem caveat (README promises table, row 2),
// the undecided consume and the stalled nsqd. The fixtures are real sweep-row
// runs recorded by TestRecordFixtures in ../main_test.go: eio-putdrop (seed
// 1020), power-loss (1009), meta-eio (1023), kill-window-loss (1104),
// consume-undecided (1098) and clock-stall (1092). Each negative case edits a
// real trace in one place and has a positive control that the same edit
// elsewhere would excuse, so no negative passes vacuously.

import (
	"fmt"
	"strings"
	"testing"

	"go.escoza.com/mangosim/checker"
	"go.escoza.com/mangosim/trace"
)

const guidLine = "3.806911571 n0.0  | nsqd ERROR: TOPIC(t): failed to create guid - time has gone backwards"

// putDrop is nsqd's put-drop line for message id nid at time at on node n.
func putDrop(at, node, nid string) string {
	return at + " " + node + "  | nsqd ERROR: TOPIC(t) ERROR: failed to put msg(" + nid + ") to channel(ch) - write /data/t:ch.diskqueue.000000.dat: input/output error"
}

// putDropENOSPC is putDrop's full-disk form: the channel's disk queue refused
// the message with ENOSPC.
func putDropENOSPC(at, node, nid string) string {
	return strings.Replace(putDrop(at, node, nid), "input/output error", "no space left on device", 1)
}

// hostENOSPC is the host's own trace of an injected ENOSPC on a write
// (host/fs.go derr's disk.TraceENOSPC form): the line a full disk writes
// before the guest can log the error it names.
func hostENOSPC(at, node string) string {
	return at + " " + node + "  disk: ENOSPC write ino=421 off=0 len=74 landed=0"
}

func dropLines(ls []string, sub string) []string {
	return edit(ls, func(l string) []string {
		if strings.Contains(l, sub) {
			return nil
		}
		return keep(l)
	})
}

// replace swaps every line containing sub for the given lines.
func replace(ls []string, sub string, with ...string) []string {
	return edit(ls, func(l string) []string {
		if strings.Contains(l, sub) {
			return with
		}
		return keep(l)
	})
}

// after inserts lines right after the first line containing sub.
func after(ls []string, sub string, lines ...string) []string {
	done := false
	return edit(ls, func(l string) []string {
		if !done && strings.Contains(l, sub) {
			done = true
			return append([]string{l}, lines...)
		}
		return keep(l)
	})
}

// field is the first line containing sub, cut to its first space-separated
// field (the timestamp) or, with key, the value of key=.
func field(t *testing.T, ls []string, sub, key string) string {
	t.Helper()
	for _, l := range ls {
		if !strings.Contains(l, sub) {
			continue
		}
		if key == "" {
			return strings.Fields(l)[0]
		}
		_, v, _ := strings.Cut(l, key+"=")
		return strings.Fields(v)[0]
	}
	t.Fatalf("no line with %q", sub)
	return ""
}

func excusedWith(r *Report, why string) int {
	n := 0
	for _, e := range r.Excused {
		if strings.Contains(e, why) {
			n++
		}
	}
	return n
}

// A loss that nsqd itself logged as a failed channel put with an input/output
// error, in the consume window, is excused and listed in Report.Excused.
func TestPutDropLossIsExcused(t *testing.T) {
	ls := load(t, "eio-putdrop")
	r := Check(join(ls), Config{Servers: 1})
	if !r.OK() || len(r.Excused) != 1 || excusedWith(r, "input/output error dropping") != 1 {
		t.Fatalf("real run with one put drop: want ok and one excused loss; got %s / %v / %v", r.Summary(), r.Violations, r.Excused)
	}
	// Negative: the same run without nsqd's put-drop line is a real loss.
	r = Check(join(dropLines(ls, "failed to put msg")), Config{Servers: 1})
	want(t, r, "ack-without-effect")
	if len(r.Excused) != 0 {
		t.Fatalf("no put-drop line, but %d excused", len(r.Excused))
	}
}

// The put-drop excuse is bound by place, time and message (review 922, B1).
// On seed 1104's kill-window loss, one added put-drop line excuses the loss
// only when it is on the server, inside [CLIENT dump start, CLIENT dump
// <state>], and names a message the consumer never received.
func TestPutDropExcuseIsPlaceAndTimeBound(t *testing.T) {
	// Round 3: without the skip line the bounded power-loss chain does not
	// apply, so only the put-drop rule can excuse the loss.
	ls := dropLines(load(t, "kill-window-loss"), "skipping to new file")
	start := field(t, ls, "CLIENT dump start", "")
	decided := field(t, ls, "CLIENT dump drained", "")
	delivered := field(t, ls, " EV recv ", "nid")
	in := putDrop(start, "n0.2", "1714a60951401fff")
	cases := []struct {
		name    string
		ls      []string
		excused int
	}{
		{"control: server line in the window, undelivered id", after(ls, "CLIENT dump start", in), 1},
		{"at the decision line (window end)", after(ls, "CLIENT dump start", putDrop(decided, "n0.2", "1714a60951401fff")), 1},
		{"P1: at 0.5 s, before any publish", after(ls, "CLIENT dump start", putDrop("0.500000000", "n0.0", "1714a60951401fff")), 0},
		{"P2: on the client node", after(ls, "CLIENT dump start", putDrop(start, "n1.0", "1714a60951401fff")), 0},
		{"P4: after CLIENT DONE", append(append([]string(nil), ls...), putDrop("19.900000000", "n0.2", "1714a60951401fff")), 0},
		{"a message the consumer received", after(ls, "CLIENT dump start", putDrop(start, "n0.2", delivered)), 0},
		{"no CLIENT dump start line", dropLines(after(ls, "CLIENT dump start", in), "CLIENT dump start"), 0},
		{"no decision line", dropLines(after(ls, "CLIENT dump start", in), "CLIENT dump drained"), 0},
		{"not an IO error", after(ls, "CLIENT dump start", strings.Replace(in, "input/output error", "no space left on device", 1)), 0},
	}
	for _, c := range cases {
		r := Check(join(c.ls), Config{Servers: 1})
		if len(r.Excused) != c.excused || violations(r, "ack-without-effect") != 1-c.excused {
			t.Errorf("%s: want %d excused; got %d excused, %v", c.name, c.excused, len(r.Excused), r.Violations)
		}
	}
}

// A full disk's put drop is the same documented caveat as an EIO's, but its
// arm is bound to the host's own trace of the injected error, which the EIO
// arm is not: the drop counts only when a `disk: ENOSPC <op>` line of that
// node and incarnation precedes it in the trace. Every negative keeps the
// loss, byte for byte as the EIO-only checker reported the same trace (the
// control row of TestPutDropExcuseIsPlaceAndTimeBound pins the EIO arm).
func TestPutDropENOSPCIsBoundToTheHostsTrace(t *testing.T) {
	ls := dropLines(load(t, "kill-window-loss"), "skipping to new file")
	start := field(t, ls, "CLIENT dump start", "")
	drop := putDropENOSPC(start, "n0.2", "1714a60951401fff")
	host := func(node string) string { return hostENOSPC(start, node) }
	eioHost := strings.Replace(host("n0.2"), "ENOSPC", "EIO", 1)
	base := Check(join(ls), Config{Servers: 1}) // the trace with no ENOSPC lines at all
	cases := []struct {
		name    string
		ls      []string
		excused int
	}{
		{"control: the host's ENOSPC before the drop, same node and incarnation", after(ls, "CLIENT dump start", host("n0.2"), drop), 1},
		{"no host ENOSPC line", after(ls, "CLIENT dump start", drop), 0},
		{"the host's ENOSPC on another node", after(ls, "CLIENT dump start", host("n1.0"), drop), 0},
		{"the host's ENOSPC on an earlier incarnation of the node", after(ls, "CLIENT dump start", host("n0.1"), drop), 0},
		{"the host's ENOSPC after the drop", after(ls, "CLIENT dump start", drop, host("n0.2")), 0},
		{"an EIO host line does not bind an ENOSPC drop", after(ls, "CLIENT dump start", eioHost, drop), 0},
	}
	for _, c := range cases {
		r := Check(join(c.ls), Config{Servers: 1})
		if len(r.Excused) != c.excused || violations(r, "ack-without-effect") != 1-c.excused {
			t.Errorf("%s: want %d excused; got %d excused, %v", c.name, c.excused, len(r.Excused), r.Violations)
		}
		if c.excused == 1 && excusedWith(r, "no space left on device (a full disk) dropping") != 1 {
			t.Errorf("%s: the excuse does not name the full disk: %v", c.name, r.Excused)
		}
	}
	// Byte for byte as today: with no host ENOSPC line the ENOSPC drop counts
	// for nothing, so the report is the one the trace without it gives.
	r := Check(join(after(ls, "CLIENT dump start", drop)), Config{Servers: 1})
	if fmt.Sprint(r.Violations, r.Excused) != fmt.Sprint(base.Violations, base.Excused) {
		t.Errorf("an unbound ENOSPC drop changed the report: %v / %v", r.Violations, r.Excused)
	}
}

// P3: the excuse counts distinct nsqd message ids. On the membuf run (463
// losses), the same line twice excuses one loss; two ids excuse two.
func TestPutDropExcuseCountsDistinctIDs(t *testing.T) {
	ls := load(t, "membuf-kill")
	start := field(t, ls, "CLIENT dump start", "")
	a, b := putDrop(start, "n0.3", "1714a60951401001"), putDrop(start, "n0.3", "1714a60951401002")
	for _, c := range []struct {
		name  string
		lines []string
		n     int
	}{{"one id twice", []string{a, a}, 1}, {"two ids", []string{a, b}, 2}} {
		r := Check(join(after(ls, "CLIENT dump start", c.lines...)), Config{Servers: 1})
		if len(r.Excused) != c.n || len(r.Violations) != 463-c.n {
			t.Errorf("%s: want %d excused and %d violations; got %d and %d", c.name, c.n, 463-c.n, len(r.Excused), len(r.Violations))
		}
	}
}

// The ENOSPC budget is spent one loss at a time: on the membuf run's 463
// losses, one ENOSPC drop bound to its host line excuses one loss, and the
// other 462 stay. A checker that never spends the drop (enospc -= 0) would
// excuse loss after loss off the one mark.
func TestPutDropENOSPCBudgetIsSpent(t *testing.T) {
	ls := load(t, "membuf-kill")
	start := field(t, ls, "CLIENT dump start", "")
	ls = after(ls, "CLIENT dump start", hostENOSPC(start, "n0.3"), putDropENOSPC(start, "n0.3", "1714a60951401001"))
	r := Check(join(ls), Config{Servers: 1})
	if len(r.Excused) != 1 || violations(r, "ack-without-effect") != 462 {
		t.Fatalf("one bound ENOSPC drop must excuse exactly one of the 463 losses; got %d excused, %d violations: %s", len(r.Excused), violations(r, "ack-without-effect"), r.Summary())
	}
	if excusedWith(r, "no space left on device (a full disk) dropping") != 1 {
		t.Fatalf("the excuse does not name the full disk: %v", r.Excused)
	}
}

// Only nsq-scope ack-without-effect losses are excused: with an in-window
// put-drop line, a harness-scope loss (the open dump-undecided ack) and a
// duplicate effect (at-most-once) stay violations; and a drained run whose
// acks do not add up (harness-incomplete) excuses nothing.
func TestPutDropDoesNotExcuseHarness(t *testing.T) {
	ff := load(t, "faultfree")
	in := putDrop(field(t, ff, "CLIENT dump start", ""), "n0.0", "1714a60951401fff")
	ls := dropLines(after(ff, "CLIENT dump start", in), "EV effect scope=harness id=dump-undecided")
	r := Check(join(ls), Config{Servers: 1})
	want(t, r, "ack-without-effect")
	if len(r.Excused) != 0 || !strings.Contains(strings.Join(checker.Texts(r.Violations), "\n"), undecidedAck) {
		t.Fatalf("a harness-scope loss was excused: %s / %v", r.Summary(), r.Excused)
	}
	dup := ""
	ls = edit(after(ff, "CLIENT dump start", in), func(l string) []string {
		if dup == "" && strings.Contains(l, " | EV effect scope=nsq ") {
			dup = l
			return []string{l, l}
		}
		return keep(l)
	})
	r = Check(join(ls), Config{Servers: 1})
	want(t, r, "at-most-once")
	if len(r.Excused) != 0 {
		t.Fatalf("a duplicate effect was excused: %s / %v", r.Summary(), r.Excused)
	}
	// eio-putdrop is excused (TestPutDropLossIsExcused); with one released ack
	// missing (a message that was delivered), the run is harness-incomplete and
	// its loss is not excused.
	gone := false
	ep := load(t, "eio-putdrop")
	lostID := ""
	r = Check(join(ep), Config{Servers: 1})
	if m := lossIDRE.FindStringSubmatch(r.Excused[0]); m != nil {
		lostID = m[1]
	}
	ls = edit(ep, func(l string) []string {
		if !gone && strings.Contains(l, "EV ack scope=nsq ") && !strings.HasSuffix(l, "id="+lostID) {
			gone = true
			return nil
		}
		return keep(l)
	})
	r = Check(join(ls), Config{Servers: 1})
	want(t, r, "harness-incomplete")
	if len(r.Excused) != 0 || violations(r, "ack-without-effect") != 1 {
		t.Fatalf("harness-incomplete run: want the loss kept; got %v / %v", r.Violations, r.Excused)
	}
}

// Review 922 B3: a loss whose first server kill after its pub.ok is a power
// loss is excused (an OS failure, outside nsq's promise). Seed 1009 loses one
// message acked before a power loss; the negatives edit the kills.
func TestPowerLossExcuse(t *testing.T) {
	// Seed 1009 also logged a put drop in the consume window; the power loss
	// rule runs first and names it. The negatives drop that line, so only the
	// power loss rule can excuse the loss.
	r := Check(join(load(t, "power-loss")), Config{Servers: 1})
	if !r.OK() || len(r.Excused) != 1 || excusedWith(r, "power loss of n0 at") != 1 {
		t.Fatalf("seed 1009: want one loss excused by the power loss; got %s / %v / %v", r.Summary(), r.Violations, r.Excused)
	}
	ls := dropLines(load(t, "power-loss"), "failed to put msg")
	r = Check(join(ls), Config{Servers: 1})
	if !r.OK() || len(r.Excused) != 1 || excusedWith(r, "power loss of n0 at") != 1 {
		t.Fatalf("seed 1009 without the put drop: want the power loss excuse; got %v / %v", r.Violations, r.Excused)
	}
	lost := lossIDRE.FindStringSubmatch(r.Excused[0])[1]
	if okAt := field(t, ls, "EV pub.ok id="+lost, ""); len(okAt) != len("5.685626121") { // under 10 s
		t.Fatalf("fixture changed: the lost id's pub.ok is at %s", okAt)
	}
	for _, c := range []struct {
		name string
		ls   []string
	}{
		{"plain kills instead", replace(ls, "KILL (power loss)", "10.128996263 n0.0  KILL")},
		{"the only power loss is before the pub.ok", replace(ls, "KILL (power loss)", "0.100000000 n0.0  KILL (power loss)")},
		{"the power loss is on the client node", replace(ls, "KILL (power loss)", "10.128996263 n1.0  KILL (power loss)")},
		// The lost id's pub.ok is at 5.69 s and the first power loss at 10.13 s.
		{"a plain kill comes first after the pub.ok", after(ls, "EV pub.ok id="+lost, "10.000000000 n0.0  KILL")},
		{"no pub.ok for the lost id", dropLines(ls, "EV pub.ok id="+lost)},
	} {
		r := Check(join(c.ls), Config{Servers: 1})
		if len(r.Excused) != 0 || violations(r, "ack-without-effect") != 1 {
			t.Errorf("%s: want the loss kept; got %v / %v", c.name, r.Violations, r.Excused)
		}
	}
}

// Round 1 of #580: a power loss on a node whose process is already down
// ("KILL (power loss, process down)", host/sim.go kill's dead path: a
// machine fault crashes the disk whatever the process state) is a power
// loss for the excuses, exactly like the live-process line. killRE must
// match it, or the loss it dropped is reported as an nsq violation — a
// sim-injected fault, a tool artifact. Both excuse forms, one edit each on
// the fixtures of the two tests above (their unedited runs are the
// controls).
func TestPowerLossProcessDownExcuse(t *testing.T) {
	// Form 1 (seed 1009): the first server kill between the pub.ok and the
	// decision is the power loss at 10.13 s, respelled on the dead process.
	form1 := replace(dropLines(load(t, "power-loss"), "failed to put msg"),
		"10.128996263 n0.0  KILL (power loss)",
		"10.128996263 n0.0  KILL (power loss, process down)")
	if r := Check(join(form1), Config{Servers: 1}); !r.OK() || len(r.Excused) != 1 || excusedWith(r, "power loss of n0 at 10.128996263s") != 1 {
		t.Fatalf("seed 1009, process-down power loss: want the loss excused; got %s / %v / %v", r.Summary(), r.Violations, r.Excused)
	}
	// Form 2 (seed 1104): the plain kill at 8.29 s, the restart's skip line,
	// and the power loss at 11.39 s respelled on the dead process drop the
	// salvaged file's unsynced tail.
	form2 := replace(load(t, "kill-window-loss"),
		"11.389421926 n0.1  KILL (power loss)",
		"11.389421926 n0.1  KILL (power loss, process down)")
	if r := Check(join(form2), Config{Servers: 1}); !r.OK() || len(r.Excused) != 1 || excusedWith(r, "dropped the file's unsynced tail") != 1 {
		t.Fatalf("seed 1104, process-down power loss: want the chain's excuse; got %s / %v / %v", r.Summary(), r.Violations, r.Excused)
	}
}

// Round 2 of #580, review r2 item 2: the order the host emits when a fault
// plan kills a node and then power-losses it while it is still down — the
// plain KILL at 8.288 s and its exit 137, then the dead path's two lines
// ("KILL (power loss, process down)" and its "disk crash:", no exit line:
// host/sim.go kill's dead path, host/SPEC.md's trace-format bullet), then the
// spawn of the next incarnation at 9.338 s. Real runs of that order: the
// golden raft sweep seeds 2 and 4 (re-recorded for it, commit 955d66e7) and
// host's TestKillPowerLossDeadProcess "process down, power loss" row (kill at
// 500 ms, power loss at 800 ms while down, restart at 2 s). The plain kill
// kept the acked message's unsynced tail in the page cache, and the power loss
// dropped it, so the loss is excused. The live spelling at the same place, a
// spawn of the node between the two kills (the power loss then met the
// restarted process), another node's power loss, and a power loss after the
// decision are not.
func TestKillThenDeadPowerLossExcuse(t *testing.T) {
	deadKILL := "8.500000000 n0.0  KILL (power loss, process down)"
	deadCrash := "8.500000000 n0.0  disk crash: sectors kept 0/1, journal ops kept 1/1, files 4 profile=ordered fs=ext4"
	// The seed-1104 run with its live 11.389 s power loss (all three of its
	// lines) moved to 8.5 s, on the process the 8.288 s kill already took
	// down: the dead path's two lines replace the live path's three.
	ls0 := dropLines(load(t, "kill-window-loss"), "11.389421926 n0.1")
	ins := func(lines ...string) []string {
		return after(ls0, "8.288271180 n0.0  exit 137", lines...)
	}
	base := ins(deadKILL, deadCrash)
	r := Check(join(base), Config{Servers: 1})
	if !r.OK() || len(r.Excused) != 1 || excusedWith(r, "dropped the page cache the kill had kept") != 1 {
		t.Fatalf("plain kill then dead power loss before the restart: want the loss excused; got %s / %v / %v", r.Summary(), r.Violations, r.Excused)
	}
	for _, c := range []struct {
		name string
		ls   []string
	}{
		{"a spawn of the node between the two kills", ins("8.400000000 n0.0  spawn", deadKILL, deadCrash)},
		{"the dead power loss after the decision, 19.95 s", ins(strings.Replace(deadKILL, "8.5", "19.95", 1), strings.Replace(deadCrash, "8.5", "19.95", 1))},
	} {
		r := Check(join(c.ls), Config{Servers: 1})
		if len(r.Excused) != 0 || violations(r, "ack-without-effect") != 1 {
			t.Errorf("%s: want the loss kept; got %v / %v", c.name, r.Violations, r.Excused)
		}
	}
	// The same instant respelled live: the host prints that spelling only for
	// a process that was up, and nothing restarted this one, so the trace is
	// self-contradictory and the excuse refuses (fail closed).
	live := ins(strings.Replace(deadKILL, ", process down", "", 1), deadCrash)
	if r := Check(join(live), Config{Servers: 1}); len(r.Excused) != 0 || violations(r, "ack-without-effect") != 1 {
		t.Errorf("the live spelling after the plain kill: want the loss kept; got %v / %v", r.Violations, r.Excused)
	}
	// Another node's dead power loss must not excuse it. n1 is the client
	// node here, so lost() is called directly with two servers, as in
	// TestKillWindowChainNeedsOneNodeAndADecision; the unedited pair on the
	// killed node is the control that the n1 case is not vacuous.
	lostID := lossIDRE.FindStringSubmatch(Check(join(base), Config{Servers: 1}).Excused[0])[1]
	other := ins(strings.ReplaceAll(deadKILL, "n0.0", "n1.0"), strings.ReplaceAll(deadCrash, "n0.0", "n1.0"))
	if why := newCaveats(join(other), 2).lost(lostID); why != "" {
		t.Errorf("another node's dead power loss excused the loss: %s", why)
	}
	if newCaveats(join(base), 2).lost(lostID) == "" {
		t.Error("control: the same lines on the killed node should excuse it with two servers")
	}
}

// TestDeferredKillTakesEffectAtItsDeath: a plain kill that found the
// process in an fsync is traced "KILL (deferred: fsync in progress)" at its
// instant and dies at "KILL (after fsync)" (host/sim.go kill, dieKilled).
// The death line is the kill: TestKillThenDeadPowerLossExcuse's base with
// its plain kill respelled that way is excused the same; the deferred line
// alone is no kill (the process is still up), so the kill-then-power-loss
// excuse does not apply to it.
func TestDeferredKillTakesEffectAtItsDeath(t *testing.T) {
	deadKILL := "8.500000000 n0.0  KILL (power loss, process down)"
	deadCrash := "8.500000000 n0.0  disk crash: sectors kept 0/1, journal ops kept 1/1, files 4 profile=ordered fs=ext4"
	ls0 := dropLines(load(t, "kill-window-loss"), "11.389421926 n0.1")
	base := after(ls0, "8.288271180 n0.0  exit 137", deadKILL, deadCrash)
	for i := range trace.KillDeferred { // each spelling pair: an fsync wait's, a disk-op wait's
		dl, al := "8.270000000 n0.0  "+trace.KillDeferred[i], "8.288271180 n0.0  "+trace.KillAfter[i]
		deferred := replace(base, "8.288271180 n0.0  KILL", dl, al)
		if len(deferred) != len(base)+1 {
			t.Fatalf("%s: the plain kill line was not respelled (%d lines, base %d)", al, len(deferred), len(base))
		}
		r := Check(join(deferred), Config{Servers: 1})
		if !r.OK() || len(r.Excused) != 1 || excusedWith(r, "dropped the page cache the kill had kept") != 1 {
			t.Fatalf("%s: deferred kill then dead power loss: want the loss excused; got %s / %v / %v", al, r.Summary(), r.Violations, r.Excused)
		}
		only := replace(base, "8.288271180 n0.0  KILL", dl)
		if r := Check(join(only), Config{Servers: 1}); excusedWith(r, "dropped the page cache the kill had kept") != 0 {
			t.Errorf("%s: the deferred line alone counted as the kill: %v / %v", dl, r.Violations, r.Excused)
		}
	}
}

// skipLine is go-diskqueue's restart line for the queue q at time at on node n.
func skipLine(at, node, q string) string {
	return at + " " + node + "  | nsqd WARNING: DISKQUEUE(" + q + ") /data/t.diskqueue.000000.dat metadata writePos 9525 < file size of 9560, skipping to new file"
}

// Round 3, B1: a power loss excuses a loss only inside the window from the
// message's pub.ok to the consume decision. A power loss after the decision
// (the reviewer's 19.95 s case) cannot have caused a loss the consume saw. The
// kills here are inserted in trace order, as the sim writes them.
func TestPowerLossIsWindowBound(t *testing.T) {
	ls := dropLines(load(t, "power-loss"), "failed to put msg")
	decided := field(t, ls, "CLIENT dump drained", "")
	first, second := "10.128996263 n0.0  KILL (power loss)", "11.425979171 n0.1  KILL (power loss)"
	alone := dropLines(ls, second)
	for _, c := range []struct {
		name    string
		ls      []string
		excused int
	}{
		{"control: the power loss before the decision", replace(alone, first, "13.900000000 n0.0  KILL (power loss)"), 1},
		// The first kill in the window decides: a later plain kill does not undo it.
		{"a plain kill after the first power loss (kill walk, last-only)", replace(ls, second, "11.425979171 n0.1  KILL"), 1},
		// A kill before the pub.ok is not in the window, so the power loss is the first in it.
		{"a plain kill before the pub.ok", replace(ls, first, "0.100000000 n0.0  KILL", first), 1},
		{"the power loss at the decision line", replace(alone, first, decided+" n0.0  KILL (power loss)"), 0},
		{"the power loss after the decision, 19.95 s", replace(alone, first, "19.950000000 n0.0  KILL (power loss)"), 0},
		{"both power losses after the decision", replace(replace(ls, first, "19.950000000 n0.0  KILL (power loss)"), second, "19.960000000 n0.1  KILL (power loss)"), 0},
	} {
		r := Check(join(c.ls), Config{Servers: 1})
		if len(r.Excused) != c.excused || violations(r, "ack-without-effect") != 1-c.excused {
			t.Errorf("%s: want %d excused; got %d excused, %v", c.name, c.excused, len(r.Excused), r.Violations)
		}
	}
}

// Round 3, B1 on seed 1104. A plain kill (an nsqd crash, which the promise
// covers) loses nothing by itself: the restart's reader salvages the old file
// up to its size ("metadata writePos 9525 < file size of 9560, skipping to new
// file"). The later power loss at 11.389 s, between the ack and the decision,
// drops the unsynced tail of that old file, an OS failure, so the loss is
// excused. Every link of that chain is needed: the power loss after the plain
// kill, on the same node, while the topic's queue held the message; the skip
// line of the topic's queue between them.
func TestKillWindowLossIsExcusedByTheBoundedChain(t *testing.T) {
	ls := load(t, "kill-window-loss")
	r := Check(join(ls), Config{Servers: 1})
	if !r.OK() || len(r.Excused) != 1 || excusedWith(r, "dropped the file's unsynced tail") != 1 {
		t.Fatalf("seed 1104: want the one loss excused by the chain; got %s / %v / %v", r.Summary(), r.Violations, r.Excused)
	}
	skipAt := field(t, ls, "skipping to new file", "")
	created := field(t, ls, "new channel(ch)", "")
	decided := field(t, ls, "CLIENT dump drained", "")
	var real string
	for _, l := range ls {
		if strings.Contains(l, "skipping to new file") {
			real = l
		}
	}
	recreated := "13.000000000 n0.2  | nsqd INFO: TOPIC(t): new channel(ch)"
	powerOn := func(at, node string) []string {
		return replace(ls, "KILL (power loss)", at+" "+node+"  KILL (power loss)")
	}
	for _, c := range []struct {
		name    string
		ls      []string
		excused int
	}{
		// Positives: the skip walk and the kill walk look at every element.
		{"an earlier skip line (skip walk, last-only)", replace(ls, "skipping to new file", skipLine("1.000000000", "n0.1", "t"), real), 1},
		{"a later skip line (skip walk, first-only)", replace(ls, "skipping to new file", real, skipLine("13.000000000", "n0.6", "t")), 1},
		{"a later plain kill", after(ls, "KILL (power loss)", "13.000000000 n0.6  KILL"), 1},
		{"the power loss at the channel's creation", powerOn(created, "n0.1"), 1},
		// The creation walk takes the first server line, not a client node's
		// and not a later re-creation (kill-clean and membuf-kill log it twice).
		{"a creation line on the client node, early (creation walk, first-any)", after(ls, "TOPIC(t): created", "2.500000000 n1.0  | nsqd INFO: TOPIC(t): new channel(ch)"), 1},
		{"control: the power loss before the first creation, a re-creation at 13 s", after(powerOn("12.200000000", "n0.1"), "new channel(ch)", recreated), 1},
		// Negatives: one link removed each.
		{"no skip line", dropLines(ls, "skipping to new file"), 0},
		{"the skip line before the plain kill", replace(ls, "skipping to new file", skipLine("8.000000000", "n0.1", "t")), 0},
		{"the skip line after the power loss", replace(ls, "skipping to new file", skipLine("11.500000000", "n0.1", "t")), 0},
		{"the skip line of the channel's queue", replace(ls, "skipping to new file", skipLine(skipAt, "n0.1", "t:ch")), 0},
		{"the skip line of the client node", replace(ls, "skipping to new file", skipLine(skipAt, "n1.1", "t")), 0},
		{"a skip line whose writePos is not behind the size", replace(ls, "skipping to new file", strings.Replace(real, "9525 < file size of 9560", "9560 < file size of 9560", 1)), 0},
		{"the second kill is plain", powerOnPlain(ls), 0},
		{"the power loss is on the client node", powerOn("11.389421926", "n1.0"), 0},
		{"the power loss after the channel was created", powerOn("12.500000000", "n0.1"), 0},
		// Between the two creation lines the topic's queue no longer held the
		// message (creation walk, last-only): the first creation decides.
		{"a client-node creation line first, the power loss after the real one (creation walk, first-only)", after(powerOn("12.500000000", "n0.1"), "TOPIC(t): created", "2.500000000 n1.0  | nsqd INFO: TOPIC(t): new channel(ch)"), 0},
		{"the power loss between two creation lines", after(powerOn("12.400000000", "n0.1"), "new channel(ch)", recreated), 0},
		// plain, skip, plain, power: every kill between the first and the
		// power loss is a plain kill of n0, and the skip line falls before
		// n0's next kill, so the first restart salvaged the file and the chain
		// walks past the second kill (salvagedTail): go-diskqueue fsyncs only
		// its write file, and a plain kill fsyncs nothing, so the power loss
		// still drops the salvaged file's tail (TestChainSurvivesInterveningPlainKill).
		// plain, plain, skip, power: the skip line is after n0's next kill, so
		// the first restart did not salvage the file: nothing excuses the loss
		// (TestChainNeedsTheFirstRestartsSalvage).
		{"a second plain kill after the skip, before the power loss", after(ls, "skipping to new file", "10.000000000 n0.1  KILL"), 1},
		{"a second plain kill before the skip", after(ls, "8.288271180 n0.0  KILL", "8.500000000 n0.0  KILL"), 0},
		{"the power loss at the decision", powerOn(decided, "n0.1"), 0},
		{"the power loss after the decision, 19.95 s", powerOn("19.950000000", "n0.1"), 0},
	} {
		r := Check(join(c.ls), Config{Servers: 1})
		if len(r.Excused) != c.excused || violations(r, "ack-without-effect") != 1-c.excused {
			t.Errorf("%s: want %d excused; got %d excused, %v", c.name, c.excused, len(r.Excused), r.Violations)
		}
	}
}

func powerOnPlain(ls []string) []string {
	return replace(ls, "KILL (power loss)", "11.389421926 n0.1  KILL")
}

// The chain also needs the plain kill and the power loss on one node, and a
// consume decision at all; caveats.lost is called directly with two servers,
// since the client node cannot be a server in Check.
func TestKillWindowChainNeedsOneNodeAndADecision(t *testing.T) {
	ls := load(t, "kill-window-loss")
	r := Check(join(ls), Config{Servers: 1})
	lost := lossIDRE.FindStringSubmatch(r.Excused[0])[1]
	if newCaveats(join(ls), 1).lost(lost) == "" {
		t.Fatal("control: seed 1104 should be excused")
	}
	other := replace(ls, "KILL (power loss)", "11.389421926 n1.0  KILL (power loss)")
	if why := newCaveats(join(other), 2).lost(lost); why != "" {
		t.Errorf("a power loss of another node excused the loss: %s", why)
	}
	if why := newCaveats(join(dropLines(ls, "CLIENT dump drained")), 1).lost(lost); why != "" {
		t.Errorf("a trace without a decision line excused the loss: %s", why)
	}
	// The skip line must be on the kills' node (skip walk, node match).
	skipAt := field(t, ls, "skipping to new file", "")
	if why := newCaveats(join(replace(ls, "skipping to new file", skipLine(skipAt, "n1.1", "t"))), 2).lost(lost); why != "" {
		t.Errorf("a skip line of another node excused the loss: %s", why)
	}
}

// A decision line is part of the window: with a decision time set but no
// decision flag, nothing is inside it (the flag is checked on its own).
func TestWindowNeedsTheDecisionFlag(t *testing.T) {
	k := []kill{{at: 200, when: "w", node: 0, power: true}}
	m := []metaErr{{at: 200, when: "w", node: 0, queue: topicQueue}}
	p := &caveats{okAt: map[string]int64{"a": 100}, kills: k, meta: m, decide: 1000}
	if why := p.lost("a"); why != "" {
		t.Errorf("lost without a decision flag: %s", why)
	}
	if why := p.metaLost("a"); why != "" {
		t.Errorf("metaLost without a decision flag: %s", why)
	}
	p.hasDecide = true
	if p.lost("a") == "" || p.metaLost("a") == "" {
		t.Error("control: with the flag both should excuse")
	}
}

// holds needs the channel's creation for the channel's queue (it exists only
// after it), and takes the topic's queue as holding until then.
func TestHoldsNeedsTheCreation(t *testing.T) {
	p := &caveats{}
	if p.holds(chanQueue, 500) || !p.holds(topicQueue, 500) {
		t.Errorf("no creation: want t:ch false, t true; got %v, %v", p.holds(chanQueue, 500), p.holds(topicQueue, 500))
	}
	p = &caveats{created: 100, hasCreated: true}
	if !p.holds(chanQueue, 500) || p.holds(topicQueue, 500) || !p.holds(topicQueue, 100) || p.holds(chanQueue, 100) {
		t.Error("control: with the creation at 100, t:ch holds after it and t up to it")
	}
}

// Seed 1023: an EIO on reading the disk queue metadata after a power loss
// (go-diskqueue starts the queue empty) loses every message acked before it,
// 318 here: all excused as the IO subsystem caveat. Without the line, or with
// it on the client, before the acks, or not an IO error, they are not.
func TestMetaEIOExcuse(t *testing.T) {
	ls := load(t, "meta-eio")
	r := Check(join(ls), Config{Servers: 1})
	if !r.OK() || excusedWith(r, "could not read its disk queue t metadata") == 0 || len(r.Excused) != r.Stats.Acked {
		t.Fatalf("seed 1023: want every loss excused; got %s / %d excused", r.Summary(), len(r.Excused))
	}
	line := ""
	for _, l := range ls {
		if strings.Contains(l, "failed to retrieveMetaData") {
			line = l
		}
	}
	at := strings.Fields(line)[0]
	for _, c := range []struct {
		name string
		ls   []string
	}{
		{"no metadata line", dropLines(ls, "failed to retrieveMetaData")},
		{"on the client node", replace(ls, "failed to retrieveMetaData", strings.Replace(line, " n0.", " n1.", 1))},
		{"before every pub.ok", replace(ls, "failed to retrieveMetaData", strings.Replace(line, at, "0.100000000", 1))},
		{"not an IO error", replace(ls, "failed to retrieveMetaData", strings.Replace(line, "input/output error", "no such file or directory", 1))},
	} {
		r := Check(join(c.ls), Config{Servers: 1})
		if n := violations(r, "ack-without-effect"); n == 0 || excusedWith(r, "could not read its disk queue") != 0 {
			t.Errorf("%s: want losses kept; got %d losses, %d excused", c.name, n, len(r.Excused))
		}
	}
}

// Round 3, B2: the metadata excuse is bound in time (strictly after the
// pub.ok, strictly before the consume decision) and by site (the queue that
// held the message then: the topic's "t" until the channel was created, the
// channel's "t:ch" after). Seed 1023 creates the channel at 13.039 s and
// decides at 13.692 s; its real line is DISKQUEUE(t) at the creation time.
func TestMetaEIOIsTimeAndSiteBound(t *testing.T) {
	ls := load(t, "meta-eio")
	var line string
	for _, l := range ls {
		if strings.Contains(l, "failed to retrieveMetaData") {
			line = l
		}
	}
	at0 := strings.Fields(line)[0]
	decided := field(t, ls, "CLIENT dump drained", "")
	metaAt := func(at, q string) string {
		return strings.Replace(strings.Replace(line, at0, at, 1), "DISKQUEUE(t)", "DISKQUEUE("+q+")", 1)
	}
	sub := "failed to retrieveMetaData"
	recreated := "13.500000000 n0.4  | nsqd INFO: TOPIC(t): new channel(ch)"
	for _, c := range []struct {
		name    string
		ls      []string
		excused bool
	}{
		{"control: the real line", ls, true},
		{"the channel's queue in the window after its creation", replace(ls, sub, metaAt("13.500000000", "t:ch")), true},
		// The walk takes any line that qualifies, not the first or the last one.
		{"a bad line, the real one, a bad line (meta walk)", replace(ls, sub, metaAt("5.000000000", "t:ch"), line, metaAt("14.000000000", "t")), true},
		{"the channel's queue after the decision (P7)", replace(ls, sub, metaAt("13.800000000", "t:ch")), false},
		{"the topic's queue after the decision", replace(ls, sub, metaAt("13.800000000", "t")), false},
		{"the channel's queue at the decision", replace(ls, sub, metaAt(decided, "t:ch")), false},
		{"the channel's queue at its creation (P6)", replace(ls, sub, metaAt(at0, "t:ch")), false},
		{"the channel's queue before its creation", replace(ls, sub, metaAt("9.000000000", "t:ch")), false},
		{"the topic's queue after the channel's creation", replace(ls, sub, metaAt("13.500000000", "t")), false},
		{"another queue name", replace(ls, sub, metaAt("13.000000000", "x")), false},
		// The creation walk takes the first server line (creation walk). The
		// topic's queue error between two creation lines is after the first.
		{"control: the topic's queue before the first creation, a re-creation after", after(replace(ls, sub, metaAt("13.000000000", "t")), "new channel(ch)", recreated), true},
		{"the topic's queue between two creation lines (creation walk, last-only)", after(replace(ls, sub, metaAt("13.300000000", "t")), "new channel(ch)", recreated), false},
		{"a creation line on the client node, early (creation walk, first-any)", after(ls, "TOPIC(t): created", "2.500000000 n1.0  | nsqd INFO: TOPIC(t): new channel(ch)"), true},
	} {
		r := Check(join(c.ls), Config{Servers: 1})
		n := violations(r, "ack-without-effect")
		if c.excused && (!r.OK() || len(r.Excused) != r.Stats.Acked || excusedWith(r, "could not read its disk queue") == 0) {
			t.Errorf("%s: want every loss excused; got %d losses, %d excused", c.name, n, len(r.Excused))
		}
		if !c.excused && (n == 0 || excusedWith(r, "could not read its disk queue") != 0) {
			t.Errorf("%s: want losses kept; got %d losses, %d excused", c.name, n, len(r.Excused))
		}
	}
}

// Review 922 B2: a consume that gave up (seed 1098: one acked message missing
// when the window closed) is inconclusive, not a violation. A real finding in
// the same run still wins, and a run that printed its end line without any
// dump outcome (malformed) stays harness-incomplete.
func TestUndecidedConsumeIsInconclusive(t *testing.T) {
	ls := load(t, "consume-undecided")
	r := Check(join(ls), Config{Servers: 1})
	if !r.OK() || !r.Stats.DumpFailed || len(r.Warnings) < 2 || !strings.HasPrefix(r.Warnings[0], consumeUndecided) {
		t.Fatalf("seed 1098: want inconclusive; got %s / %v / %v", r.Summary(), r.Violations, r.Warnings)
	}
	r = Check(append(join(ls), []byte("20.100000000 n0.5  exit 2\n")...), Config{Servers: 1})
	want(t, r, "restart failure")
	r = Check(join(dropLines(ls, "CLIENT dump FAILED")), Config{Servers: 1})
	want(t, r, "harness-incomplete")
}

// A stalled nsqd (topic guid generator on a backwards clock) is inconclusive:
// the workload did not run, so neither vacuity nor harness-incomplete fires.
func TestClockStallIsInconclusive(t *testing.T) {
	ls := load(t, "clock-stall")
	r := Check(join(ls), Config{Servers: 1})
	if !r.OK() || len(r.Warnings) == 0 || !strings.Contains(r.Warnings[len(r.Warnings)-1], "nsqd stalled") {
		t.Fatalf("stall: want ok with a stall warning; got %s / %v / %v", r.Summary(), r.Violations, r.Warnings)
	}
	// Negative: without the guid line the same trace is vacuous.
	r = Check(join(dropLines(ls, "failed to create guid")), Config{Servers: 1})
	want(t, r, "vacuous run")
	// A real fault next to the stall is still reported.
	r = Check(join(append(ls, "20.000000000 n0.3 exit 3")), Config{Servers: 1})
	want(t, r, "restart failure")
	// A run that finished is never a stall, whatever nsqd logged.
	r = Check(join(append(load(t, "faultfree"), guidLine)), Config{Servers: 1})
	if !r.OK() || len(r.Warnings) != 0 {
		t.Fatalf("a finished run with a guid line: %s / %v", r.Summary(), r.Warnings)
	}
}

// A stall does not hide a released loss (review 922, mutant G): seed 1104's
// trace cut before CLIENT DONE, with a guid line, keeps its nsq-scope loss.
func TestStallKeepsReleasedLoss(t *testing.T) {
	var cut []string
	for _, l := range dropLines(load(t, "kill-window-loss"), "skipping to new file") {
		if strings.Contains(l, "CLIENT DONE") {
			break
		}
		cut = append(cut, l)
	}
	r := Check(join(append(cut, guidLine)), Config{Servers: 1})
	if violations(r, "ack-without-effect") != 1 || !strings.Contains(r.Warnings[len(r.Warnings)-1], "nsqd stalled") {
		t.Fatalf("want the loss kept next to the stall: %v / %v", r.Violations, r.Warnings)
	}
}

// Fix 3 (two triaged sweep seeds): seed 1104's chain with another plain kill
// of n0 between the first kill and the power loss. Rule 2 walks past plain
// kills of the node to the first power loss, so the chain still completes;
// this fails on a rule 2 that takes only the second kill. Positives: a plain
// kill and restart between the skip line and the power loss (seed 17588's
// shape), and a plain kill just before a dead-process power loss with no
// restart between (seed 17393's shape: KILL 9.962 s, "KILL (power loss,
// process down)" 9.964 s, skip line at 5.354 s after the first kill at
// 4.343 s). Negatives: no skip line (3b, also for the dead-process shape,
// which rule 3 does not take either: its second kill is plain), the channel
// created before the power loss (3c, the shape of the held nsq channel-meta
// class re-finds: the message was already in the channel's queue), and an
// intervening power loss of n0 before the skip line (3d, decision point 2:
// the chain ends there). 3a, another node's kill, is in TestCaveatsChainEdges.
func TestChainSurvivesInterveningPlainKill(t *testing.T) {
	ls := load(t, "kill-window-loss")
	const why = "n0 was killed at 8.288271180s, its restart salvaged the old file past the metadata, and the power loss at 11.389421926s dropped the file's unsynced tail"
	chain := after(ls, "skipping to new file",
		"10.000000000 n0.1  KILL", "10.000000000 n0.1  exit 137", "10.100000000 n0.2  spawn")
	dead := dropLines(replace(ls, "11.389421926 n0.1  KILL (power loss)",
		"11.300000000 n0.1  KILL", "11.300000000 n0.1  exit 137", "11.389421926 n0.1  KILL (power loss, process down)"), "11.389421926 n0.1  exit 137")
	for _, c := range []struct {
		name string
		ls   []string
	}{
		{"plain, skip, plain, spawn, power (seed 17588's shape)", chain},
		{"plain, skip, plain, dead-process power, no spawn between (seed 17393's shape)", dead},
	} {
		r := Check(join(c.ls), Config{Servers: 1})
		if !r.OK() || len(r.Excused) != 1 || excusedWith(r, why) != 1 {
			t.Errorf("%s: want the chain's excuse; got %s / %v / %v", c.name, r.Summary(), r.Violations, r.Excused)
		}
	}
	for _, c := range []struct {
		name string
		ls   []string
	}{
		{"3b: no skip line", dropLines(chain, "skipping to new file")},
		{"3b: no skip line, dead-process shape", dropLines(dead, "skipping to new file")},
		{"3c: the channel created before the power loss", after(chain, "10.100000000 n0.2  spawn", "10.200000000 n0.2  | nsqd INFO: TOPIC(t): new channel(ch)")},
		{"3d: a power loss of n0 and a restart before the skip line", after(ls, "8.288271180 n0.0  exit 137",
			"8.600000000 n0.1  spawn", "8.800000000 n0.1  KILL (power loss)", "8.800000000 n0.1  exit 137")},
	} {
		r := Check(join(c.ls), Config{Servers: 1})
		if len(r.Excused) != 0 || violations(r, "ack-without-effect") != 1 {
			t.Errorf("%s: want the loss kept; got %v / %v", c.name, r.Violations, r.Excused)
		}
	}
}

// Round 4, B1: the skip line must come from the first restart after the
// first kill. Seed 1104 with a restart between the first kill and the skip
// line that reopened the message's file as its write file (go-diskqueue's
// writeOne then fsyncs that file, c1-91 included, with sync-every 1), and a
// plain kill of that restart: the later restart's skip line and the power
// loss after it cannot have dropped c1-91, so the loss stays a violation. The
// second row drops the writeOne line: the rule reads only the skip line's
// place, so the restart between still ends the chain.
func TestChainNeedsTheFirstRestartsSalvage(t *testing.T) {
	ls := load(t, "kill-window-loss")
	probe := after(ls, "8.288271180 n0.0  exit 137",
		"8.600000000 n0.1  spawn",
		"8.650000000 n0.1  | nsqd INFO: DISKQUEUE(t): writeOne() opened /data/t.diskqueue.000000.dat",
		"8.700000000 n0.1  KILL",
		"8.700000000 n0.1  exit 137")
	for _, c := range []struct {
		name string
		ls   []string
	}{
		{"a restart that reopened the message's file, then a plain kill, before the skip line", probe},
		{"a restart and a plain kill before the skip line, no writeOne line", dropLines(probe, "8.650000000 n0.1  | nsqd INFO")},
	} {
		r := Check(join(c.ls), Config{Servers: 1})
		if r.OK() || len(r.Excused) != 0 || violations(r, "ack-without-effect") != 1 {
			t.Errorf("%s: want the loss kept; got %s / %v / %v", c.name, r.Summary(), r.Violations, r.Excused)
		}
	}
}

// Decision point 2 on a real trace (seed 1023, meta-eio): n0 is killed plain
// at 7.000813318 s, power-lost at 7.850022262 s, restarted at 9.804498729 s,
// logs its topic skip line at 9.853667484 s, and is power-lost again at
// 12.017959642 s. For the 128 messages acked between the 4.962551497 s restart
// and the plain kill, rule 2 must not chain the plain kill to the second
// power loss across the first: the skip line follows the restart after the
// intervening power loss, so it is that restart's salvage, not the plain
// kill's. The metadata error excuses them instead (TestMetaEIOExcuse). The
// control drops the intervening power loss's KILL line: the same messages
// are then the chain's, so only that line keeps them out of rule 2.
func TestChainEndsAtAnInterveningPowerLoss(t *testing.T) {
	ls := load(t, "meta-eio")
	for _, l := range []string{"7.000813318 n0.1  KILL", "7.850022262 n0.2  KILL (power loss)", "9.804498729 n0.3  spawn", "9.853667484 n0.3  | nsqd WARNING: DISKQUEUE(t)", "12.017959642 n0.3  KILL (power loss)"} {
		if !strings.Contains(string(join(ls)), l) {
			t.Fatalf("fixture changed: no line %q", l)
		}
	}
	const why = "n0 was killed at 7.000813318s, its restart salvaged the old file past the metadata, and the power loss at 12.017959642s dropped the file's unsynced tail"
	p := newCaveats(join(ls), 1)
	ctl := newCaveats(join(dropLines(ls, "7.850022262 n0.2  KILL (power loss)")), 1)
	lo, hi := secs([]byte("4.962551497")), secs([]byte("7.000813318"))
	n := 0
	for id, ok := range p.okAt {
		if ok <= lo || ok >= hi {
			continue
		}
		n++
		if got := p.lost(id); got != "" {
			t.Errorf("%s: an intervening power loss kept the chain: %s", id, got)
		}
		if got := ctl.lost(id); got != why {
			t.Errorf("control %s: without the intervening power loss want the chain, got %q", id, got)
		}
	}
	if n != 128 {
		t.Fatalf("fixture changed: %d messages acked between the restart and the plain kill, want 128", n)
	}
	r := Check(join(ls), Config{Servers: 1})
	if !r.OK() || len(r.Excused) != r.Stats.Acked || excusedWith(r, "dropped the file's unsynced tail") != 0 {
		t.Fatalf("seed 1023: want every loss excused, none by the chain; got %s, %d by the chain", r.Summary(), excusedWith(r, "dropped the file's unsynced tail"))
	}
}

// Spec fix 1 is not implemented (fail open): seed 1009's power loss excuses
// its loss under rule 1, but with a plain kill and restart of n0 before it
// (7.0 s, after the pub.ok at 5.69 s) the first kill in the window is plain,
// and rule 1 does not look past it. That is the shape of the held nsq
// channel-meta class (plain kills, the channel's creation, a later power
// loss): the trace cannot tell a power loss that dropped the message from a
// plain kill that already lost it, so the loss stays a violation. This test
// fails if rule 1 is widened to the first power loss after a plain kill.
func TestRule1StaysOrderedAfterPlainKill(t *testing.T) {
	ls := dropLines(load(t, "power-loss"), "failed to put msg")
	r := Check(join(ls), Config{Servers: 1})
	if !r.OK() || len(r.Excused) != 1 || excusedWith(r, "power loss of n0 at 10.128996263s") != 1 {
		t.Fatalf("control: seed 1009's power loss must excuse its loss; got %s / %v / %v", r.Summary(), r.Violations, r.Excused)
	}
	killed := after(ls, "6.914073838 net   conn=1 deliver 15B f80cdbb2", "7.000000000 n0.0  KILL", "7.000000000 n0.0  exit 137", "7.100000000 n0.1  spawn")
	r = Check(join(killed), Config{Servers: 1})
	if len(r.Excused) != 0 || violations(r, "ack-without-effect") != 1 {
		t.Fatalf("a plain kill before the power loss: want the loss kept; got %v / %v", r.Violations, r.Excused)
	}
}

// Seed 1009's power-loss trace edited into the B2 shape of plan
// nsq-excuse-gaps-1115 item 3 (seeds 15629, 16303, 16788, 17085). Its one
// lost message, c1-43, was acked at 5.685626121 s; the next publishes
// invoked at or after that pub.ok (c2-41, c0-46, c1-44) were acked at
// 5.699339010 s.
const (
	// fsyncB2In is the line after which fsyncB2 puts the failed sync, at its
	// time: after c1-43's pub.ok, before any later publish's.
	fsyncB2In = "5.690518650 net   conn=1 deliver 15B 80122ef8 to n0.0"
	// fsyncB2Eq is the last line at 5.699339010 s, the time of the later
	// publishes' pub.ok lines.
	fsyncB2Eq = "5.699339010 n1.0  | EV pub.inv id=c1-45"
	// fsyncB2Out is a line after those pub.ok lines.
	fsyncB2Out = "5.707376638 net   conn=1 deliver 15B d012ed57 to n0.0"
	// fsyncB2Late is the line round 1 put the failed sync after, 1.2 s after
	// c1-43's pub.ok.
	fsyncB2Late = "6.914073838 net   conn=1 deliver 15B f80cdbb2"
	f0B2, f1B2  = "/data/t.diskqueue.000000.dat", "/data/t.diskqueue.000001.dat"
)

// fsyncB2 edits base (seed 1009's trace, or an edit of it) into the B2
// shape: after the line at, the host's EIO fsync line and nsqd's failed sync
// of file sync, both at at's time; the plain kill at 7 s and its restart;
// and, after the restart's channel creation, the zero read of file zero, its
// jump and the tail depth (1) that bounds its drop to the one loss.
func fsyncB2(base []string, at, sync, zero string) []string {
	const chn = "12.699772118 n0.2  | nsqd INFO: TOPIC(t): new channel(ch)"
	ts := strings.Fields(at)[0]
	ls := after(base, at, ts+" n0.0  disk: EIO fsync ino=4",
		ts+" n0.0  | nsqd ERROR: DISKQUEUE(t) failed to sync - sync "+sync+": input/output error")
	ls = after(ls, fsyncB2Late, "7.000000000 n0.0  KILL", "7.000000000 n0.0  exit 137", "7.100000000 n0.1  spawn")
	return after(ls, chn, "12.699772118 n0.2  | nsqd ERROR: DISKQUEUE(t) reading at 4065 of "+zero+" - invalid message read size (0)",
		"12.699772118 n0.2  | nsqd WARNING: DISKQUEUE(t) jump to next file and saving bad file as "+zero+".bad",
		"12.699772118 n0.2  | nsqd ERROR: DISKQUEUE(t) positive depth at tail (1), data loss, resetting 0...")
}

// Seed 1009 with TestRule1StaysOrderedAfterPlainKill's plain kill keeps its
// loss (rule 1 does not look past the plain kill); with the fsync EIO after
// the loss's pub.ok and the zero read after the restart, the loss is the hole
// the power loss left, and readLost excuses it. The failed sync at or after a
// later publish's pub.ok keeps it: that publish was written after c1-43, so
// c1-43's own fsync ran first, with no error. Each other negative edits one
// companion of the same trace.
func TestZeroReadAfterFsyncEIOAndPowerLoss(t *testing.T) {
	ls := dropLines(load(t, "power-loss"), "failed to put msg")
	killed := after(ls, fsyncB2Late, "7.000000000 n0.0  KILL", "7.000000000 n0.0  exit 137", "7.100000000 n0.1  spawn")
	const why = "n0's fsync of /data/t.diskqueue.000000.dat failed at 5.690518650s (EIO), the power loss at 10.128996263s dropped its unflushed pages"
	if r := Check(join(killed), Config{Servers: 1}); len(r.Excused) != 0 || violations(r, "ack-without-effect") != 1 {
		t.Fatalf("control: the plain kill alone must keep the loss; got %v / %v", r.Violations, r.Excused)
	}
	r := Check(join(fsyncB2(ls, fsyncB2In, f0B2, f0B2)), Config{Servers: 1})
	if !r.OK() || len(r.Excused) != 1 || excusedWith(r, why) != 1 {
		t.Fatalf("B2: want the loss excused by the failed fsync; got %s / %v / %v", r.Summary(), r.Violations, r.Excused)
	}
	lost := lossIDRE.FindStringSubmatch(r.Excused[0])[1]
	if lost != "c1-43" {
		t.Fatalf("B2: the excused loss is %s, want c1-43", lost)
	}
	plain := replace(ls, "KILL (power loss)", "10.128996263 n0.0  KILL")
	noAck := edit(ls, func(l string) []string {
		if strings.HasSuffix(l, "| EV pub.ok id="+lost) {
			return nil
		}
		return keep(l)
	})
	lateAck := replace(noAck, "11.425979171 n0.1  KILL (power loss)", "11.425979171 n0.1  KILL", "10.500000000 n1.0  | EV pub.ok id="+lost)
	for _, c := range []struct {
		name string
		ls   []string
		want bool
	}{
		{"the failed sync at the later publishes' pub.ok time", fsyncB2(ls, fsyncB2Eq, f0B2, f0B2), true},
		{"the failed sync after the later publishes' pub.ok", fsyncB2(ls, fsyncB2Out, f0B2, f0B2), false},
		{"the failed sync 1.2 s after the pub.ok", fsyncB2(ls, fsyncB2Late, f0B2, f0B2), false},
		{"plain kills instead of the power losses", fsyncB2(plain, fsyncB2In, f0B2, f0B2), false},
		{"the zero read of another file", fsyncB2(ls, fsyncB2In, f0B2, f1B2), false},
		{"the failed sync of another file", fsyncB2(ls, fsyncB2In, f1B2, f0B2), false},
		{"the lost id acked after the power loss", fsyncB2(lateAck, fsyncB2In, f0B2, f0B2), false},
		{"no host EIO fsync line", dropLines(fsyncB2(ls, fsyncB2In, f0B2, f0B2), "disk: EIO fsync ino=4"), false},
	} {
		r := Check(join(c.ls), Config{Servers: 1})
		excused := len(r.Excused) == 1 && violations(r, "ack-without-effect") == 0
		kept := len(r.Excused) == 0 && violations(r, "ack-without-effect") == 1
		if (c.want && !excused) || (!c.want && !kept) {
			t.Errorf("%s: want excused %v; got %v / %v", c.name, c.want, r.Violations, r.Excused)
		}
	}
}

// Rule 6's three line shapes are anchored at both ends, as rule 5's are
// (TestReadEIOAnchors): on the B2 trace above, a host EIO fsync line, a
// failed-sync line or a zero-read line embedded in a longer guest line, or
// with text after its end, backs no excuse.
func TestFsyncEIOAnchors(t *testing.T) {
	ls := fsyncB2(dropLines(load(t, "power-loss"), "failed to put msg"), fsyncB2In, f0B2, f0B2)
	eioL := lineOf(ls, "disk: EIO fsync ino=4")
	syncL := lineOf(ls, "failed to sync - sync")
	zeroL := lineOf(ls, "invalid message read size (0)")
	// midLine rebuilds l as a guest INFO line that embeds the original after
	// its own text: the shape is all there, but not at the line's start.
	midLine := func(l string) string {
		f := strings.Fields(l)
		return f[0] + " " + f[1] + "  | nsqd INFO: something " + l
	}
	if r := Check(join(ls), Config{Servers: 1}); len(r.Excused) != 1 || excusedWith(r, "failed at 5.690518650s") != 1 {
		t.Fatalf("control: the B2 trace must excuse its loss; got %v / %v", r.Violations, r.Excused)
	}
	for _, c := range []struct {
		name string
		ls   []string
	}{
		{"eioFsyncRE without its ^: the EIO line embedded in a guest line", replace(ls, "disk: EIO fsync ino=4", midLine(eioL))},
		{"eioFsyncRE without its $: trailing text after the ino", replace(ls, "disk: EIO fsync ino=4", eioL+" again")},
		{"syncErrRE without its ^: the failed sync embedded in a guest line", replace(ls, "failed to sync - sync", midLine(syncL))},
		{"syncErrRE without its $: trailing text after the error", replace(ls, "failed to sync - sync", syncL+" twice")},
		{"readZeroRE without its ^: the zero read embedded in a guest line", replace(ls, "invalid message read size (0)", midLine(zeroL))},
		{"readZeroRE without its $: trailing text after the size", replace(ls, "invalid message read size (0)", zeroL+" now")},
	} {
		r := Check(join(c.ls), Config{Servers: 1})
		if len(r.Excused) != 0 || violations(r, "ack-without-effect") != 1 {
			t.Errorf("%s: want the loss kept; got %v / %v", c.name, r.Violations, r.Excused)
		}
	}
}
