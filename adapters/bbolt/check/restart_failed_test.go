package check

import (
	"fmt"
	"strings"
	"testing"

	"go.escoza.com/mangosim/checker"
	"go.escoza.com/mangosim/mangosim"
)

// A startup that failed on an injected EIO is named by the guest's harness ack
// "restart-failed-<op>" before it exits 1: the run is inconclusive (a warning, no
// violation), as the store was never read back. The cells below are the input
// classes of that rule; each excused cell has a twin that stays bad.
func TestRestartFailedUnderEIO(t *testing.T) {
	// eioDown is a run whose server restarts as n0.1 and exits at start after
	// the ack, so the dump fails and the client reports it (n0.0 already served
	// in started(), so the restart is incarnation 1).
	eioDown := func(op string, code int) *tb {
		tr := started()
		tr.line(0, 1, "spawn")
		tr.failAt(0, 1, op, code)
		failed(tr, 3)
		return tr.say(1, "CLIENT DONE puts 2 acked 2 gets 0").exit(1, 0)
	}
	joined := func(r *Report) string { return strings.Join(checker.Texts(r.Violations), "\n") }

	for _, op := range []string{"sync", "write", "open"} {
		r := Check(eioDown(op, 1).bytes(), Config{})
		if !r.OK() || len(r.Violations) != 0 {
			t.Errorf("restart-failed-%s: want no violation, got %v", op, r.Violations)
		}
		if !strings.Contains(strings.Join(r.Warnings, "\n"), "inconclusive") {
			t.Errorf("restart-failed-%s: want an inconclusive warning, got %v", op, r.Warnings)
		}
		if !r.Stats.DumpFailed || r.Stats.Dumped {
			t.Errorf("restart-failed-%s: stats %+v", op, r.Stats)
		}
	}

	// The same run without the ack (the server died for an unnamed reason) is bad.
	noAck := started()
	noAck.exit(0, 1)
	failed(noAck, 3)
	r := Check(noAck.say(1, "CLIENT DONE puts 2 acked 2 gets 0").exit(1, 0).bytes(), Config{})
	for _, c := range []string{"ack-without-effect", "harness-incomplete", "restart failure"} {
		if !hasClass(r, c) {
			t.Errorf("no restart-failed ack: want %s to stay, got %v", c, r.Violations)
		}
	}

	// The ack excuses exit 1 only: another status is still a restart failure.
	if r = Check(eioDown("sync", 2).bytes(), Config{}); !hasClass(r, "restart failure") {
		t.Errorf("restart-failed ack with exit 2: want restart failure, got %v", r.Violations)
	}
	// And a client exit is still a harness crash.
	crash := eioDown("sync", 1)
	crash.exit(1, 1)
	if r = Check(crash.bytes(), Config{}); !hasClass(r, "client crash") {
		t.Errorf("client exit 1: want client crash, got %v", r.Violations)
	}

	// A dump that ran and lost an acked put stays ack-without-effect even when an
	// earlier restart failed: the ack excuses a missing dump, not a missing put.
	lost := started()
	lost.line(0, 1, "spawn")
	lost.failAt(0, 1, "sync", 1)
	lost.ev(0, "effect", "scope", "bbolt", "id", "c1-0") // c0-0 is gone
	lost.say(1, "CLIENT dump journal=1").ackAll("c0-0", "c1-0").decided()
	lost.say(1, "CLIENT DONE puts 2 acked 2 gets 0").exit(1, 0)
	r = Check(lost.bytes(), Config{})
	if !hasClass(r, "ack-without-effect") || !strings.Contains(joined(r), "c0-0") {
		t.Errorf("dump ran, put lost: want ack-without-effect on c0-0, got %v", r.Violations)
	}
	// the failed incarnation's own exit is still explained by its ack, though a
	// later incarnation dumped: only the lost put is a violation
	if hasClass(r, "restart failure") || !strings.Contains(strings.Join(r.Warnings, "\n"), "n0.1 exited with status 1") {
		t.Errorf("dump ran after a restart-failed exit: want the exit as a warning only, got %v / %v", r.Violations, r.Warnings)
	}
	// an exit 1 of an incarnation without its own ack stays bad when the dump ran
	// (fail closed): the ack of n0.1 does not cover n0.2
	foreign := started()
	foreign.line(0, 1, "spawn")
	foreign.failAt(0, 1, "sync", 1)
	foreign.line(0, 2, "spawn").line(0, 2, "exit 1")
	foreign.say(1, "CLIENT dump journal=2").ackAll("c0-0", "c1-0").decided()
	foreign.ev(0, "effect", "scope", "bbolt", "id", "c0-0").ev(0, "effect", "scope", "bbolt", "id", "c1-0")
	foreign.say(1, "CLIENT DONE puts 2 acked 2 gets 0").exit(1, 0)
	r = Check(foreign.bytes(), Config{})
	if !strings.Contains(joined(r), "n0.2 exited with status 1") || strings.Contains(joined(r), "n0.1 exited") {
		t.Errorf("unacked n0.2 exit after a dump: want a violation for n0.2 only, got %v", r.Violations)
	}

	// A bbolt Tx.Check failure is not excused.
	chk := eioDown("sync", 1)
	chk.say(1, "CHECK FAIL page 5: invalid type")
	if r = Check(chk.bytes(), Config{}); !hasClass(r, "consistency-check") {
		t.Errorf("Tx.Check failure: want consistency-check, got %v", r.Violations)
	}

	// An ack with another harness id is not the restart-failed ack (fail closed).
	other := started()
	other.ev(0, "ack", "scope", "harness", "id", "restarted-fine").exit(0, 1)
	failed(other, 3)
	r = Check(other.say(1, "CLIENT DONE puts 2 acked 2 gets 0").exit(1, 0).bytes(), Config{})
	if !hasClass(r, "harness-incomplete") {
		t.Errorf("unrelated harness ack: want harness-incomplete, got %v", r.Violations)
	}
}

// failAt is a startup failure of incarnation inc of a node under an injected
// disk error: the harness ack "restart-failed-<op>", then the host's disk line,
// the guest's FATAL line and the exit, all three at one instant (the trace
// backing the kit asks for before it excuses the ack).
func (t *tb) failAt(node, inc int, op string, code int) *tb {
	fmt.Fprintf(&t.b, "%s n%d.%d  | %s\n", t.at(), node, inc, mangosim.Format("ack", "scope", "harness", "id", "restart-failed-"+op))
	ts := t.at()
	fmt.Fprintf(&t.b, "%s n%d.%d  disk: EIO fsync ino=16\n", ts, node, inc)
	fmt.Fprintf(&t.b, "%s n%d.%d  | FATAL %s: input/output error\n", ts, node, inc, op)
	fmt.Fprintf(&t.b, "%s n%d.%d  exit %d\n", ts, node, inc, code)
	return t
}

// line adds a guest or exit line of incarnation inc of a node: the tb helpers
// only write incarnation 0.
func (t *tb) line(node, inc int, s string) *tb {
	fmt.Fprintf(&t.b, "%s n%d.%d  %s\n", t.at(), node, inc, s)
	return t
}

// The ack covers the incarnation that emitted it. n0.1 hit the EIO, acked and
// exited 1; the host respawns any dead node (host/faults.go pushes every
// scheduled restart, host/sim.go respawns a stDead node), so a later kill or
// power restart spawns n0.2. If n0.2 fails for another reason (no ack, no EV
// line: bolt.Open said "invalid database"), that exit and the missing dump
// are real, and the run must not read as an EIO-inconclusive one.
func TestRestartFailedCoversOnlyItsIncarnation(t *testing.T) {
	later := func(ackLater bool) *tb {
		tr := started()
		tr.line(0, 1, "spawn")
		tr.failAt(0, 1, "sync", 1)
		tr.line(0, 2, "spawn")
		if ackLater {
			tr.failAt(0, 2, "open", 1)
		} else {
			tr.line(0, 2, "| FATAL open: invalid database")
			tr.line(0, 2, "exit 1")
		}
		failed(tr, 3)
		return tr.say(1, "CLIENT DONE puts 2 acked 2 gets 0").exit(1, 0)
	}

	// the later incarnation failed on its own: violations, not an EIO warning
	r := Check(later(false).bytes(), Config{})
	for _, c := range []string{"restart failure", "harness-incomplete", "ack-without-effect"} {
		if !hasClass(r, c) {
			t.Errorf("n0.2 failed for another reason: want %s, got %v", c, r.Violations)
		}
	}
	vs := strings.Join(checker.Texts(r.Violations), "\n")
	if !strings.Contains(vs, "n0.2 exited with status 1") {
		t.Errorf("want the violation to name n0.2, got %v", r.Violations)
	}
	// n0.1's own exit is still explained by its own ack
	if strings.Contains(vs, "n0.1 exited") {
		t.Errorf("n0.1 exit 1 is covered by its own ack, got %v", r.Violations)
	}
	if !strings.Contains(strings.Join(r.Warnings, "\n"), "n0.1 exited with status 1") {
		t.Errorf("want n0.1's exit as the inconclusive warning, got %v", r.Warnings)
	}

	// the twin: n0.2 hit the EIO too and acked, so it is the last incarnation
	// and the whole run is inconclusive, as before
	r = Check(later(true).bytes(), Config{})
	if !r.OK() || len(r.Warnings) == 0 {
		t.Errorf("both incarnations acked: want inconclusive and no violation, got %v / %v", r.Violations, r.Warnings)
	}
}
