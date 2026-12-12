package check

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/checker"
)

// --- false death, leaver and resurrection scenarios (synthetic and recorded) ---

// No false death: a decision with no fault between the pair in the window is
// flagged; each fault kind that cuts the pair, or stalls either side, inside
// the window excuses it; a fault that does not involve the pair, or one that
// ended before the window, does not.
func TestFalseDeath(t *testing.T) {
	for _, c := range []struct {
		name string
		plan func(b *tb)
		bad  bool
	}{
		{"no fault", func(b *tb) {}, true},
		{"partition isolating the dead node", func(b *tb) { b.sim("plan partition [2] 10s..12s") }, false},
		{"partition isolating the decider", func(b *tb) { b.sim("plan partition [0] 10s..12s") }, false},
		{"partition isolating a third node", func(b *tb) { b.sim("plan partition [1] 10s..12s") }, true},
		{"early partition, still inside the 27 s window", func(b *tb) { b.sim("plan partition [2] 1s..2s") }, false},
		{"one-way from the dead node", func(b *tb) { b.sim("plan one-way partition n2->* 10s..12s") }, false},
		{"one-way from the decider", func(b *tb) { b.sim("plan one-way partition n0->* 10s..12s") }, false},
		{"one-way from a third node", func(b *tb) { b.sim("plan one-way partition n1->* 10s..12s") }, true},
		{"pause of the dead node", func(b *tb) { b.sim("plan pause n2 at 10s for 2s") }, false},
		{"pause of the decider", func(b *tb) { b.sim("plan pause n0 at 10s for 2s") }, false},
		{"pause of a third node", func(b *tb) { b.sim("plan pause n1 at 10s for 2s") }, true},
		{"clock step on the decider", func(b *tb) { b.sim("plan clock-step n0 at 15s mono+2s real+0s") }, false},
		{"clock step on a third node", func(b *tb) { b.sim("plan clock-step n1 at 15s mono+2s real+0s") }, true},
		{"kill and restart of the dead node", func(b *tb) {
			b.sim("plan kill n2 at 15s restart 16s").host(15*time.Second, "n2.0", "exit 137").
				host(16*time.Second, "n2.1", "spawn").host(16*time.Second, "n2.1", "| "+cfgLine).
				host(59*time.Second, "n2.1", "| MEMBERS node0,node1,node2")
		}, false},
		{"slow disk only", func(b *tb) { b.sim("plan slow-disk n2 x10 at 10s for 2s") }, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := newTB().mark()
			c.plan(b)
			r := check(t, b)
			if c.bad {
				wantClass(t, r, "false-death")
				return
			}
			wantClean(t, r)
			if r.Stats.Excused != 1 {
				t.Fatalf("excused %d, want 1: %s", r.Stats.Excused, r.Summary())
			}
		})
	}
}

// The window is the suspicion bound: a partition of the dead node that ended
// 26 s before the decision (inside 24 s + 3 probe intervals) excuses it; one
// that ended 28 s before does not.
func TestFalseDeathWindowEdge(t *testing.T) {
	r := check(t, newTB().host(40*time.Second, "n0.0", strings.Replace(marking, "node2", "node2", 1)).sim("plan partition [2] 10s..14s"))
	wantClean(t, r)
	r = check(t, newTB().host(42*time.Second, "n0.0", marking).sim("plan partition [2] 10s..14s"))
	wantClass(t, r, "false-death")
}

// A decision by a process after its own LEAVE start is not a death the
// cluster acts on (memberlist v0.7.0 leaves suspicion timers running after
// Shutdown); before its LEAVE it is judged as usual.
func TestDecisionAfterOwnLeave(t *testing.T) {
	b := newTB().host(10*time.Second, "n0.0", "| LEAVE start").host(10*time.Second, "n0.0", "| LEFT").mark()
	b.drop("n0.0  | MEMBERS node0,node1,node2").host(time.Second, "n0.0", "| MEMBERS node0,node1,node2")
	for _, w := range []string{"n1.0", "n2.0"} {
		b.drop(w+"  | MEMBERS").host(time.Second, w, "| MEMBERS node0,node1,node2").host(59*time.Second, w, "| MEMBERS node1,node2")
	}
	r := check(t, b)
	wantClean(t, r)
	if r.Stats.AfterLeave != 1 || r.Stats.Failed != 1 {
		t.Fatalf("afterleave %d failed %d: %s", r.Stats.AfterLeave, r.Stats.Failed, r.Summary())
	}
	b = newTB().mark().host(25*time.Second, "n0.0", "| LEAVE start")
	wantClass(t, check(t, b), "false-death")
	// during Leave (before Shutdown, LEFT) memberlist still gossips: judged
	b = newTB().host(19*time.Second, "n0.0", "| LEAVE start").mark().host(21*time.Second, "n0.0", "| LEFT")
	wantClass(t, check(t, b), "false-death")
}

// leaver is the base trace where node2 leaves gracefully at 10 s at
// memberlist incarnation 2 (its own state=left inc=2 line) and the others
// see it go.
func leaver() *tb {
	b := newTB().drop("n2.0  | MEMBERS node0,node1,node2 ").host(10*time.Second, "n2.0", "| LEAVE start").
		host(10*time.Second, "n2.0", "| EVENT leave node2 state=left inc=2").
		host(10*time.Second, "n2.0", "| LEFT").host(10*time.Second, "n2.0", "| STAYOUT")
	b.drop("  | MEMBERS")
	for _, w := range []string{"n0.0", "n1.0"} {
		b.host(time.Second, w, "| MEMBERS node0,node1,node2").host(10500*time.Millisecond, w, "| EVENT leave node2 state=left inc=2").
			host(59*time.Second, w, "| MEMBERS node0,node1")
	}
	return b.host(time.Second, "n2.0", "| MEMBERS node0,node1,node2")
}

// The node that leaves is a live member until its LEAVE start: a death of it
// before then is judged like any other; after its LEFT it is exempt. A
// restarted leaver stays out and never runs memberlist: always exempt.
func TestLeaverFalseDeath(t *testing.T) {
	// n0 marks node2 failed 2.5 s before node2's LEAVE start
	wantClass(t, check(t, leaver().host(7500*time.Millisecond, "n0.0", marking)), "false-death")
	// the same decision by another process, and at the start of the run
	wantClass(t, check(t, leaver().host(7500*time.Millisecond, "n1.0", marking)), "false-death")
	wantClass(t, check(t, leaver().host(2*time.Second, "n0.0", marking)), "false-death")
	// after node2's LEFT it is not a live member: excused, not flagged
	r := check(t, leaver().host(12*time.Second, "n0.0", marking))
	wantClean(t, r)
	if r.Stats.Excused != 1 {
		t.Fatalf("after LEFT: excused %d, want 1: %s", r.Stats.Excused, r.Summary())
	}
	// a partition that cuts node2 off before f.at - minSusp (7.5 s - 4 s = 3.5 s,
	// suspicion.go:72-76, 93-95) excuses the early decision
	wantClean(t, check(t, leaver().host(7500*time.Millisecond, "n0.0", marking).sim("plan partition [2] 2s..3s")))
	// node2 killed after its leave, restarted: the new process prints STAYOUT
	// and no CONFIG, so it never counts as running, however late the decision
	b := leaver().sim("plan kill n2 at 12s restart 13s").host(12*time.Second, "n2.0", "exit 137").
		host(13*time.Second, "n2.1", "spawn").host(13*time.Second, "n2.1", "| STAYOUT").
		host(59*time.Second, "n0.0", marking)
	r = check(t, b)
	wantClean(t, r)
	if r.Stats.Excused != 1 {
		t.Fatalf("restarted leaver: excused %d, want 1: %s", r.Stats.Excused, r.Summary())
	}
}

// The same on the recorded seed 28, where node4 leaves at 8.03 s: a false
// death of node4 at 5 s (no fault touches n2 or n4 then) is flagged, one at
// 9 s (after its LEFT at 8.4 s) is not.
func TestRealLeaverFalseDeath(t *testing.T) {
	// inject puts a node4 marking by n2 before the line that starts with
	// anchor (a timestamp), at that line's own time.
	inject := func(anchor string) []byte {
		tr := load(t, "afterleave-seed28-faults4.txt.gz")
		i := bytes.Index(tr, []byte(anchor))
		if i < 0 {
			t.Fatalf("anchor %q not in the trace", anchor)
		}
		line := anchor[:strings.Index(anchor, " ")] + " n2.0  | ML INFO Marking node4 as failed, suspect timeout reached (0 peer confirmations)\n"
		return append(append(append([]byte(nil), tr[:i]...), line...), tr[i:]...)
	}
	r := Check(load(t, "afterleave-seed28-faults4.txt.gz"), Config{Servers: 5})
	wantClean(t, r)
	wantClass(t, Check(inject("5.027439841 n4.0"), Config{Servers: 5}), "false-death")
	r = Check(inject("8.416546933 n2.0"), Config{Servers: 5})
	wantClean(t, r)
	if r.Stats.Excused != 1 {
		t.Fatalf("after LEFT: excused %d, want 1: %s", r.Stats.Excused, r.Summary())
	}
}

func TestResurrection(t *testing.T) {
	wantClean(t, check(t, leaver()))
	wantClass(t, check(t, leaver().host(30*time.Second, "n1.0", "| MEMBERS node0,node1,node2")), "resurrection")
	wantClass(t, check(t, leaver().host(30*time.Second, "n1.0", "| EVENT join node2")), "resurrection")
	// a death and refutation before the node's own leave is not a resurrection
	r := check(t, leaver().host(5*time.Second, "n1.0", "| EVENT leave node2 state=dead inc=1").host(6*time.Second, "n1.0", "| EVENT join node2"))
	wantClean(t, r)
	// n1 sees node2 go after node2's LEAVE start (10 s) only as leave, then a
	// re-join at 10.3 s and a listing at 30 s; node2 left at incarnation 2
	after := func(leave string) *tb {
		return leaver().drop("n1.0  | EVENT leave node2 state=left").
			host(10200*time.Millisecond, "n1.0", "| "+leave).
			host(10300*time.Millisecond, "n1.0", "| EVENT join node2").
			host(30*time.Second, "n1.0", "| MEMBERS node0,node1,node2")
	}
	for _, c := range []struct {
		leave string
		bad   bool
	}{
		// a failure at an older incarnation, refuted before the leave: clean
		{"EVENT leave node2 state=dead inc=1", false},
		{"EVENT leave node2 state=dead inc=0", false},
		// a failure at the final incarnation is as final as a left (the
		// observer refuses every alive at inc <= 2, state.go:1073)
		{"EVENT leave node2 state=dead inc=2", true},
		{"EVENT leave node2 state=dead inc=3", true},
		// a graceful leave: at any incarnation (only the leaver sends it)
		{"EVENT leave node2 state=left inc=2", true},
		{"EVENT leave node2 state=left inc=1", true},
	} {
		r := check(t, after(c.leave))
		if !c.bad {
			wantClean(t, r)
			continue
		}
		wantClass(t, r, "resurrection")
		if n := strings.Count(strings.Join(checker.Texts(r.Violations), ";"), "resurrection: n1.0 re-admitted node2 at 10.3s"); n != 1 {
			t.Fatalf("%s: %d re-admissions at 10.3s, want 1: %v", c.leave, n, r.Violations)
		}
	}
	// a failure delivered after node2's LEAVE start, then node2's refutation
	// and its own leave in one packet (seed 2795's shape): clean; a
	// re-admission after that left is one
	dead := func() *tb {
		return leaver().drop("n1.0  | EVENT leave node2 state=left").
			host(10200*time.Millisecond, "n1.0", "| EVENT leave node2 state=dead inc=1").
			host(10300*time.Millisecond, "n1.0", "| EVENT join node2").
			host(10300*time.Millisecond, "n1.0", "| EVENT leave node2 state=left inc=2")
	}
	wantClean(t, check(t, dead()))
	wantClass(t, check(t, dead().host(30*time.Second, "n1.0", "| EVENT join node2")), "resurrection")
	// the leaver printed no own state=left line (killed inside Leave): its
	// final incarnation is unknown, so a dead leave of it is not judged
	// (inconclusive), and a left still arms the rule
	nofin := func(leave string) *tb { return after(leave).drop("n2.0  | EVENT leave node2 state=left") }
	r = check(t, nofin("EVENT leave node2 state=dead inc=2"))
	if len(r.Violations) != 0 || !r.Inconclusive() || !strings.Contains(strings.Join(r.Warnings, ";"), "resurrection: node2 began its leave at 10s but printed no own EVENT leave node2 state=left") {
		t.Fatalf("no final incarnation: %s %v %v", r.Summary(), r.Violations, r.Warnings)
	}
	wantClass(t, check(t, nofin("EVENT leave node2 state=left inc=2")), "resurrection")
}

// The guest snapshots Members() and prints the MEMBERS line in two steps, and
// memberlist v0.7.0 sets a leaving node's state to StateLeft or StateDead under
// nodeLock before the leave event fires while Members() omits DeadOrLeft nodes,
// so a MEMBERS line printed at the same instant as the observer's own EVENT
// leave line can hold a list taken before the state change (real shape:
// triage-ml-1210340 lines 521-522, EVENT leave node4 and a MEMBERS line still
// listing node4, both at 5.450848933 on n0.0). That is not a resurrection for
// that leaver; a line strictly after the leave, a later line after a
// same-instant one, or another already-armed leaver on the same line is still
// judged. An EVENT join is not a snapshot: the same-instant exemption does not
// reach the re-admission branch.
func TestResurrectionSameInstant(t *testing.T) {
	// at the leave instant exactly: the snapshot predates the leave
	wantClean(t, check(t, leaver().host(10500*time.Millisecond, "n1.0", "| MEMBERS node0,node1,node2")))
	// 1 ns after the leave: the leaver is still listed
	r := check(t, leaver().host(10500*time.Millisecond+time.Nanosecond, "n1.0", "| MEMBERS node0,node1,node2"))
	wantClass(t, r, "resurrection")
	if n := strings.Count(strings.Join(checker.Texts(r.Violations), ";"), "resurrection: n1.0 lists node2 at 10.500000001s"); n != 1 {
		t.Fatalf("1 ns after the leave: %d listings at 10.500000001s, want 1: %v", n, r.Violations)
	}
	// a same-instant line, then 1 ns later: only the later line is judged,
	// so the same-instant one must not clear the armed leave
	r = check(t, leaver().host(10500*time.Millisecond, "n1.0", "| MEMBERS node0,node1,node2").
		host(10500*time.Millisecond+time.Nanosecond, "n1.0", "| MEMBERS node0,node1,node2"))
	wantClass(t, r, "resurrection")
	if n := strings.Count(strings.Join(checker.Texts(r.Violations), ";"), "resurrection: n1.0 lists node2 at 10.500000001s"); n != 1 {
		t.Fatalf("same instant then 1 ns later: %d violations, want 1 on the later line: %v", n, r.Violations)
	}
	// a join at the leave instant: still a re-admission
	wantClass(t, check(t, leaver().host(10500*time.Millisecond, "n1.0", "| EVENT join node2")), "resurrection")
}

// TestResurrectionSameInstantTwoLeavers: a same-instant exemption for one
// leaver on a MEMBERS line does not skip judging another already-armed leaver
// on the same line, in any member order, and does not disarm the same-instant
// leaver. When both leavers are strictly after their leaves on one line, both
// are judged.
func TestResurrectionSameInstantTwoLeavers(t *testing.T) {
	twoLeavers := func() *tb {
		b := newTB().drop("  | MEMBERS").
			host(5*time.Second, "n1.0", "| LEAVE start").
			host(5*time.Second, "n1.0", "| EVENT leave node1 state=left inc=2").
			host(5*time.Second, "n1.0", "| LEFT").
			host(5*time.Second, "n1.0", "| STAYOUT").
			host(10*time.Second, "n2.0", "| LEAVE start").
			host(10*time.Second, "n2.0", "| EVENT leave node2 state=left inc=2").
			host(10*time.Second, "n2.0", "| LEFT").
			host(10*time.Second, "n2.0", "| STAYOUT")
		for _, w := range []string{"n0.0", "n1.0", "n2.0"} {
			b.host(time.Second, w, "| MEMBERS node0,node1,node2")
		}
		return b.
			host(5500*time.Millisecond, "n0.0", "| EVENT leave node1 state=left inc=2").
			host(5500*time.Millisecond, "n2.0", "| EVENT leave node1 state=left inc=2").
			host(10500*time.Millisecond, "n0.0", "| EVENT leave node2 state=left inc=2").
			host(59*time.Second, "n0.0", "| MEMBERS node0")
	}
	wantClean(t, check(t, twoLeavers()))
	wantClean(t, check(t, twoLeavers().host(10500*time.Millisecond, "n0.0", "| MEMBERS node0,node2")))
	for _, list := range []string{"node0,node1,node2", "node2,node1,node0", "node2,node0,node1"} {
		r := check(t, twoLeavers().host(10500*time.Millisecond, "n0.0", "| MEMBERS "+list))
		wantClass(t, r, "resurrection")
		got := strings.Join(checker.Texts(r.Violations), ";")
		if len(r.Violations) != 1 || !strings.Contains(got, "resurrection: n0.0 lists node1 at 10.5s") {
			t.Fatalf("same-instant node2 with armed node1 (%s): got %v, want 1 violation on node1 at 10.5s", list, r.Violations)
		}
	}
	// same-instant line flagging node1, then 1 ns later listing node2: both are judged
	r := check(t, twoLeavers().
		host(10500*time.Millisecond, "n0.0", "| MEMBERS node2,node1,node0").
		host(10500*time.Millisecond+time.Nanosecond, "n0.0", "| MEMBERS node0,node2"))
	got := strings.Join(checker.Texts(r.Violations), ";")
	if len(r.Violations) != 2 || !strings.Contains(got, "resurrection: n0.0 lists node1 at 10.5s") || !strings.Contains(got, "resurrection: n0.0 lists node2 at 10.500000001s") {
		t.Fatalf("same-instant then 1 ns later: got %v, want node1 at 10.5s and node2 at 10.500000001s", r.Violations)
	}
	// both armed leavers strictly after their leaves on one line: both are judged
	for _, list := range []string{"node0,node1,node2", "node2,node1,node0"} {
		r := check(t, twoLeavers().host(10500*time.Millisecond+time.Nanosecond, "n0.0", "| MEMBERS "+list))
		got := strings.Join(checker.Texts(r.Violations), ";")
		if len(r.Violations) != 2 || !strings.Contains(got, "resurrection: n0.0 lists node1 at 10.500000001s") || !strings.Contains(got, "resurrection: n0.0 lists node2 at 10.500000001s") {
			t.Fatalf("both strictly after leave (%s): got %v, want both node1 and node2 at 10.500000001s", list, r.Violations)
		}
	}
}

// An event line outside the guest's format is refused (malformed-event, a
// violation): an old guest's "EVENT leave <node>" without state= or inc=
// cannot tell a failure from a graceful leave, or an old failure from a final
// one, and an unknown state or kind is not what
// the guest prints.
func TestMalformedEvent(t *testing.T) {
	for _, l := range []string{
		"EVENT leave node2",            // a guest from before state=
		"EVENT leave node2 state=left", // a guest from before inc=
		"EVENT leave node2 state=dead", // a guest from before inc=
		"EVENT leave node2 inc=1 state=left",
		"EVENT leave node2 state=suspect inc=1",
		"EVENT leave node2 state= inc=1",
		"EVENT leave node2 state=left inc=",
		"EVENT leave node2 state=left inc=x",
		"EVENT leave node2 state=left inc=-1",
		"EVENT leave node2 state=left inc=4294967296", // over uint32
		"EVENT leave node2 state=left inc=1 extra",
		"EVENT join node2 state=alive",
		"EVENT join node2 inc=1",
		"EVENT gone node2",
		"EVENT leave",
	} {
		r := check(t, newTB().host(5*time.Second, "n1.0", "| "+l))
		wantClass(t, r, "malformed-event")
	}
	for _, l := range []string{"EVENT leave node2 state=dead inc=0", "EVENT leave node2 state=left inc=4294967295", "EVENT join node2", "EVENT update node2"} {
		r := check(t, newTB().host(5*time.Second, "n1.0", "| "+l))
		for _, v := range r.Violations {
			if v.Class() == "malformed-event" {
				t.Fatalf("%q refused: %v", l, v)
			}
		}
	}
}

// Seed 2795 of sweep-memberlist-1106 (5 servers, 4 faults, the sweep's mix):
// n3 marks node4 failed at 8.11 s, node4 refutes and begins its graceful
// leave, and n0 and n2 receive n3's dead message at 8.18 s, after node4's
// LEAVE start, then node4's alive (join) and its own leave in one packet.
// Recorded with the state= guest it is clean; the guest before state= is
// refused. oldguest-seed2795-cut.txt.gz is the sweep's own trace
// (chunks/9/out/fail/2795/trace.txt.gz on the VM, the guest before state=)
// cut to the recorder's lines (record_test.go) before 9 s, which hold the
// whole episode (6.0 s to 8.4 s).
func TestRealResurrection2795(t *testing.T) {
	tr := load(t, "deadleave-seed2795-faults4.txt.gz")
	r := Check(tr, Config{Servers: 5})
	wantClean(t, r)
	// node4 refuted to incarnation 2 and left at 2; the failure n0 and n2
	// receive after its LEAVE start is at 1
	for _, l := range []string{" n4.0  | EVENT leave node4 state=left inc=2\n", " n0.0  | EVENT leave node4 state=dead inc=1\n", " n2.0  | EVENT leave node4 state=dead inc=1\n", " n0.0  | EVENT leave node4 state=left inc=2\n"} {
		if !bytes.Contains(tr, []byte(l)) {
			t.Fatalf("recorded seed 2795 has no %q", l)
		}
	}
	// planted: the same trace, with n0's first leave of node4 a graceful one,
	// or a failure at node4's final incarnation: n0's join after it is one
	for _, to := range []string{" n0.0  | EVENT leave node4 state=left inc=1\n", " n0.0  | EVENT leave node4 state=dead inc=2\n"} {
		planted := bytes.Replace(tr, []byte(" n0.0  | EVENT leave node4 state=dead inc=1\n"), []byte(to), 1)
		r := Check(planted, Config{Servers: 5})
		wantClass(t, r, "resurrection")
		if !strings.Contains(strings.Join(checker.Texts(r.Violations), ";"), "resurrection: n0.0 re-admitted node4") {
			t.Fatalf("planted %q: %v", to, r.Violations)
		}
	}
	old := Check(load(t, "oldguest-seed2795-cut.txt.gz"), Config{Servers: 5})
	wantClass(t, old, "malformed-event")
	for _, v := range old.Violations {
		if v.Class() == "resurrection" {
			t.Fatalf("old-format trace judged, not refused: %v", v)
		}
	}
}
