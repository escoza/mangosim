package checker

import (
	"strings"
	"testing"
)

// TestDumpFailedStateAtTheAck is the state matrix of serverNotDown: n0's
// incarnations (never started, spawned, ready, stopped, restarted and ready,
// restarted and only spawned) against the dump-failed ack's instant
// (19.900000000, n1.0: before, at, after; and 1 ns on each side for the
// ready line). The state at the ack is the latest incarnation up (its
// "SERVER up" line at or before the ack) or exited (strictly before it); a
// spawned incarnation with no ready line does not replace an earlier
// incarnation's exit, and nothing after the ack counts. That holds for a
// node with a ready line on some line; a node with none falls back to its
// last incarnation (the "no ready line" rows, and TestDumpFailedNsqNoReadyLine).
// Each row edits the real nutsdb-454042 fixture, whose n0.0 exits 1 backed at
// 0 s in its open, before any ready line.
func TestDumpFailedStateAtTheAck(t *testing.T) {
	const (
		ready = "| SERVER up sync true seg 65536" // nutsdb's ready line
		ack   = "19.900000000"                    // the dump-failed ack's instant
	)
	n0 := fxDisk + fxFatal + fxExit // n0.0's backed exit 1 at 0 s
	line := func(at, who, text string) string { return at + " " + who + "  " + text + "\n" }
	kill := func(who, at string) string { return line(at, who, "KILL") + line(at, who, "exit 137") }
	backed := func(who, at string) string {
		return line(at, who, "disk: EIO fsync ino=16") + line(at, who, "| FATAL open: input/output error") + line(at, who, "exit 1")
	}
	// before puts lines just before the client's dump FAILED line (at or
	// before the ack's instant); after appends them past the client's exit.
	before := func(lines ...string) func(string) string {
		return replace1(t, fxDump, strings.Join(lines, "")+fxDump)
	}
	after := func(lines ...string) func(string) string {
		return func(s string) string { return s + strings.Join(lines, "") }
	}
	// first replaces n0.0's backed exit, so n0 has no earlier stop
	first := func(lines ...string) func(string) string { return replace1(t, n0, strings.Join(lines, "")) }
	both := func(f, g func(string) string) func(string) string { return func(s string) string { return g(f(s)) } }
	// upKilled replaces n0.0's backed exit with a ready line at 0 s and a
	// host kill at 1 s, so n0 has a ready line; pebUpKilled is the same with
	// pebble's real lines before its ready line
	upKilled := first(line("0.000000000", "n0.0", ready), kill("n0.0", "1.000000000"))
	const (
		pebErrtext = `| SERVER errtext eio="input/output error" enospc="no space left on device"`
		pebReady   = "| SERVER up nosync false"
	)
	pebUpKilled := first(line("0.000000000", "n0.0", "spawn"), line("0.000000000", "n0.0", pebErrtext), line("0.000000000", "n0.0", "| SERVER open begin"), line("0.000000000", "n0.0", "| SERVER open done"), line("0.000000000", "n0.0", pebReady), kill("n0.0", "1.000000000"))
	for _, c := range []struct {
		name    string
		edit    func(string) string
		excused bool
	}{
		// never started: no line of n0 by the ack
		{"never started: no line at all", first(), false},
		{"never started: first line, ready, after the ack", both(first(), after(line("19.950000000", "n0.0", ready))), false},
		// spawned: n0.0 has lines but no ready line by the ack
		{"spawned before the ack, never ready", first(line("0.000000000", "n0.0", "spawn")), false},
		{"spawned before, ready at the ack", first(line("0.000000000", "n0.0", "spawn"), line(ack, "n0.0", ready)), false},
		{"spawned before, ready after the ack", both(first(line("0.000000000", "n0.0", "spawn")), after(line("19.950000000", "n0.0", ready))), false},
		{"spawned before, killed at the ack", first(line("0.000000000", "n0.0", "spawn"), kill("n0.0", ack)), false},
		{"spawned before, killed 1 ns before the ack", first(line("0.000000000", "n0.0", "spawn"), kill("n0.0", "19.899999999")), true},
		// ready: n0.0 up with no earlier incarnation
		{"ready before the ack, no exit (a hang)", first(line("0.000000000", "n0.0", ready)), false},
		{"ready at the ack", first(line(ack, "n0.0", ready)), false},
		{"ready, killed after the ack", both(first(line("0.000000000", "n0.0", ready)), after(kill("n0.0", "19.950000000"))), false},
		// stopped: n0.0 alone
		{"stopped before the ack (the fixture)", func(s string) string { return s }, true},
		{"stopped at the ack", first(kill("n0.0", ack)), false},
		{"stopped 1 ns after the ack", first(kill("n0.0", "19.900000001")), false},
		// restarted and ready: n0.0 stopped, n0.1 prints its ready line
		{"restarted, ready 5 s before the ack (positive control)", before(line("5.000000000", "n0.1", "spawn"), line("5.000000000", "n0.1", ready)), false},
		{"restarted, ready 1 ns before the ack (positive control)", before(line("5.000000000", "n0.1", "spawn"), line("19.899999999", "n0.1", ready)), false},
		{"restarted, ready at the ack (a tie is up)", before(line("5.000000000", "n0.1", "spawn"), line(ack, "n0.1", ready)), false},
		{"restarted, ready 1 ns after the ack", both(before(line("5.000000000", "n0.1", "spawn")), after(line("19.900000001", "n0.1", ready))), true},
		{"restarted, ready, killed before the ack", before(line("5.000000000", "n0.1", ready), kill("n0.1", "10.000000000")), true},
		{"restarted, ready, exit 0 before the ack", before(line("5.000000000", "n0.1", ready), line("10.000000000", "n0.1", "exit 0")), false},
		{"restarted after the ack, ready, then killed", after(line("19.950000000", "n0.1", "spawn"), line("19.960000000", "n0.1", ready), kill("n0.1", "20.000000000")), true},
		{"restarted after the ack, ready, then backed exit 1", after(line("19.950000000", "n0.1", ready), backed("n0.1", "20.000000000")), true},
		{"restarted after the ack, ready, stays up", after(line("19.950000000", "n0.1", "spawn"), line("19.960000000", "n0.1", ready)), true},
		{"restarted after the ack twice, the last stays up", after(line("19.950000000", "n0.1", ready), kill("n0.1", "20.000000000"), line("21.000000000", "n0.2", ready)), true},
		// ready lines of the other kit guests (pebble and bbolt)
		{"restarted, pebble's ready line before the ack", before(line("5.000000000", "n0.1", "| SERVER up nosync true")), false},
		// restarted and only spawned: n0.1 has no ready line by the ack, and
		// n0.0 was up (ready at 0 s) until its kill at 1 s, so n0 is a node
		// with a ready line and its state at the ack is n0.0's kill
		{"restarted, spawned before the ack, no other line", both(upKilled, before(line("5.000000000", "n0.1", "spawn"))), true},
		{"restarted, spawned before, killed after the ack", both(upKilled, both(before(line("5.000000000", "n0.1", "spawn")), after(kill("n0.1", "19.950000000")))), true},
		{"restarted, spawned before, killed at the ack", both(upKilled, before(line("5.000000000", "n0.1", "spawn"), kill("n0.1", ack))), true},
		{"restarted, spawned before, killed before the ack", both(upKilled, before(line("5.000000000", "n0.1", "spawn"), kill("n0.1", "10.000000000"))), true},
		{"restarted, spawned before, exit 0 before the ack", both(upKilled, before(line("5.000000000", "n0.1", "spawn"), line("10.000000000", "n0.1", "exit 0"))), false},
		{"restarted, a guest line but no ready line before the ack", both(upKilled, before(line("5.000000000", "n0.1", "spawn"), line("5.000000000", "n0.1", "| opening /data"))), true},
		{"restarted, spawned at the ack", both(upKilled, before(line(ack, "n0.1", "spawn"))), true},
		{"restarted, spawned after the ack", both(upKilled, after(line("19.950000000", "n0.1", "spawn"))), true},
		{"restarted, ready 1 ns after the ack, n0.0 up before", both(upKilled, both(before(line("5.000000000", "n0.1", "spawn")), after(line("19.900000001", "n0.1", ready)))), true},
		// pebble's SERVER lines before its ready line (real
		// clean-faults0-seed1: errtext, open begin, open done, then up) are
		// not up: a restart still in its open keeps n0.0's kill
		{"pebble restart, errtext before the ack", both(pebUpKilled, before(line("5.000000000", "n0.1", "spawn"), line("5.000000000", "n0.1", pebErrtext))), true},
		{"pebble restart, open begin before the ack", both(pebUpKilled, before(line("5.000000000", "n0.1", "spawn"), line("5.000000000", "n0.1", pebErrtext), line("5.000000000", "n0.1", "| SERVER open begin"))), true},
		{"pebble restart, open done before the ack", both(pebUpKilled, before(line("5.000000000", "n0.1", "spawn"), line("5.000000000", "n0.1", pebErrtext), line("5.000000000", "n0.1", "| SERVER open begin"), line("5.000000000", "n0.1", "| SERVER open done"))), true},
		{"pebble restart, up before the ack (positive control)", both(pebUpKilled, before(line("5.000000000", "n0.1", "spawn"), line("5.000000000", "n0.1", pebErrtext), line("5.000000000", "n0.1", "| SERVER open begin"), line("5.000000000", "n0.1", "| SERVER open done"), line("5.000000000", "n0.1", pebReady))), false},
		// the spawned-only incarnation keeps the earlier stop's verdict: an
		// exit 0 before it is not down
		{"exit 0, restarted, spawned before the ack", first(line("0.000000000", "n0.0", ready), line("0.500000000", "n0.0", "exit 0"), line("5.000000000", "n0.1", "spawn")), false},
		// no ready line on any n0 line (the fixture's n0.0 dies in its
		// open): n0 falls back to the last incarnation, which a restart
		// that never printed one leaves up (fail closed, nsq's shape)
		{"no ready line, restarted, spawned before the ack", before(line("5.000000000", "n0.1", "spawn")), false},
		{"no ready line, restarted, a guest line before the ack", before(line("5.000000000", "n0.1", "spawn"), line("5.000000000", "n0.1", "| opening /data")), false},
		{"no ready line, restarted after the ack", after(line("19.950000000", "n0.1", "spawn")), false},
		{"no ready line, restarted, spawned before, killed at the ack", before(line("5.000000000", "n0.1", "spawn"), kill("n0.1", ack)), false},
		{"no ready line, restarted, killed 1 ns before the ack", before(line("5.000000000", "n0.1", "spawn"), kill("n0.1", "19.899999999")), true},
		// per node: n2's ready line does not make n0, which has none, judged at the ack
		{"no ready line on n0, n2 ready then killed, n0 restarted", before(line("5.000000000", "n0.1", "spawn"), line("6.000000000", "n2.0", ready), kill("n2.0", "17.000000000")), false},
		// every server: n2 stopped and restarted after the ack, or up
		{"n2 killed, restarted after the ack and up", both(before(kill("n2.0", "17.000000000")), after(line("19.950000000", "n2.1", ready))), true},
		{"n0 restarted and spawned, n2 up (positive control)", both(upKilled, before(line("5.000000000", "n0.1", "spawn"), line("17.000000000", "n2.0", ready))), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := fixtureEdit(t, c.edit)
			if c.excused {
				wantViol(t, r)
				wantWarn(t, r, `inconclusive: "dump-failed" (scope "harness") by n1.0@19.9s: the final dump never ran`)
				return
			}
			wantDumpViolations(t, r)
		})
	}
}

// TestDumpFailedNsqNoReadyLine is the kit rule on nsq's lines. nsq's guest
// prints no ready line: the line it prints after nsqd.Main returns ("| SERVER
// stopped ...", runServer) comes once the listeners are closed, and
// runServer never calls nsqd.Exit, so none of targets/nsq/testdata's 21
// traces has a "| SERVER up" line and n0 falls back to its last incarnation.
//
// The nsqd start lines and the client's spawn are kill-clean.trace.gz's own
// (n0.0's at 0 s); n0.1's accept and "TOPIC(t): created" are its n0.1's
// (4.469673476 s and 4.555184239 s there), moved 2 s later. The client's
// dump lines ("CLIENT dump FAILED ...", the dump-failed and no-acked-put
// acks) follow the nsq guest's own format (adapters/nsq/guest/main.go,
// runClient), not kill-clean's, whose dump drained: here the consume gives
// up at 19.9 s with nothing acked.
func TestDumpFailedNsqNoReadyLine(t *testing.T) {
	start := func(at, who string) string {
		var b strings.Builder
		for _, text := range []string{
			"spawn",
			"| nsqd INFO: nsqd v1.3.0 (built w/go1.27.3)",
			"| nsqd INFO: ID: 1",
			"listen n0:4150 fd=5",
			"listen n0:4151 fd=6",
			"| nsqd INFO: TCP: listening on 0.0.0.0:4150",
			"| nsqd INFO: HTTP: listening on 0.0.0.0:4151",
		} {
			b.WriteString(at + " " + who + "  " + text + "\n")
		}
		return b.String()
	}
	const client = "0.000000000 n1.0  spawn\n" +
		"0.000000000 n1.0  | EV ack scope=harness id=dump-undecided\n"
	const kill0 = "5.000000000 n0.0  KILL\n5.000000000 n0.0  exit 137\n"
	const serve1 = "6.469673476 n0.1  accept conn=2 fd=7\n" +
		"6.555184239 n0.1  | nsqd INFO: TOPIC(t): created\n"
	const dump = "12.000000000 n1.0  | CLIENT dump start acked 0\n" +
		"19.900000000 n1.0  | CLIENT dump FAILED puts 0 acked 0\n" +
		"19.900000000 n1.0  | EV ack scope=harness id=dump-failed\n" +
		"19.900000000 n1.0  | EV effect scope=harness id=dump-undecided\n" +
		"19.900000000 n1.0  | EV ack scope=harness id=no-acked-put\n" +
		"19.900000000 n1.0  | CLIENT DONE puts 0 acked 0 recv 0 dups 0 other 0\n" +
		"19.900000000 n1.0  exit 0\n"
	line := func(at, who, text string) string { return at + " " + who + "  " + text + "\n" }
	n0 := start("0.000000000", "n0.0") + client + kill0
	// stopped is the nsq guest's line after nsqd.Main returns (runServer): the
	// listeners are closed by then, so it is a stop, not a ready line. oldUp is
	// what that line said before it was renamed: a ready line to serverUpLine.
	const (
		stopped = "| SERVER stopped (nsqd.Main returned) memqueue 0 syncevery 1"
		oldUp   = "| SERVER up memqueue 0 syncevery 1"
	)
	stopped0 := start("0.000000000", "n0.0") + client + line("5.000000000", "n0.0", stopped) + kill0
	serving := n0 + start("6.000000000", "n0.1") + serve1 // n0.0 killed at 5 s, n0.1 up from 6 s
	for _, c := range []struct {
		name    string
		trace   string
		excused bool
	}{
		// the review's failure: n0.1 serves through the dump and is still
		// up at the run's stop (the host's exit 137 with no KILL line)
		{"nsqd killed, restarted and serving, dump failed", n0 + start("6.000000000", "n0.1") + serve1 + dump + "20.000000000 n0.1  exit 137\n", false},
		{"nsqd killed, restarted after the ack", n0 + dump + start("19.950000000", "n0.1") + "20.000000000 n0.1  exit 137\n", false},
		{"nsqd killed, no restart (positive control: excused)", n0 + dump, true},
		{"nsqd killed, restarted, killed again before the ack", n0 + start("6.000000000", "n0.1") + serve1 + "10.000000000 n0.1  KILL\n10.000000000 n0.1  exit 137\n" + dump, true},
		// the reviewer's probes on the stopped line: not "| SERVER up ", so
		// n0 has no ready line and keeps the fallback, which flags n0.1, up
		// at the ack. With the old text each row would be excused by n0.0's
		// kill before the ack: a stopped nsqd read as ready.
		{"P1: n0.0 stopped line, killed, n0.1 serving, dump failed", stopped0 + start("6.000000000", "n0.1") + serve1 + dump + "20.000000000 n0.1  exit 137\n", false},
		{"P2: n0.1 stopped line 50 ms after the ack", serving + dump + line("19.950000000", "n0.1", stopped), false},
		// the rule did not change: the old text, printed by the serving
		// incarnation before the ack, is read as ready. n0.1 is killed before
		// the ack and n0 restarts after it, which tells the two readings
		// apart: read as ready, n0 is n0.1's kill at the ack (excused, as the
		// matrix's "restarted after the ack" rows); by the fallback it would
		// be n0.2, up at the ack, and the run would stay flagged.
		{"old ready line by the serving incarnation, killed before the ack, restarted after", serving + line("7.000000000", "n0.1", oldUp) + "10.000000000 n0.1  KILL\n10.000000000 n0.1  exit 137\n" + dump + start("19.950000000", "n0.2"), true},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := CheckKit([]byte(c.trace), KitConfig{})
			if c.excused {
				wantViol(t, r)
				wantWarn(t, r, `inconclusive: "dump-failed" (scope "harness") by n1.0@19.9s: the final dump never ran`)
				return
			}
			wantDumpViolations(t, r)
		})
	}
}
