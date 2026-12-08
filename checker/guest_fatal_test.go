package checker

import (
	"bytes"
	"slices"
	"strings"
	"testing"
)

// guestFatalRules is guestFatalRulesWith with no amnesia tag (am nil), the
// form the rule tests call. It lives here because no main reaches it (B3).
func guestFatalRules(raw []byte, servers int) []Violation {
	return guestFatalRulesWith(raw, servers, nil)
}

// Item 5a (raft checker fail-open): on incarnation 0 no crash has happened on
// the node, so a lost fsync (disk/persist.go:98-104: returns OK, leaves page
// cache intact) cannot cause a FATAL or panic. guestFatalRules must use
// disk.IsErrorTrace (excluding lost fsync), matching vacuous.go and
// restartfail.go.
func guestFatalLostFsyncTrace(lost bool) []byte {
	var ls []string
	if lost {
		ls = append(ls, hostLine(0.05, "n0.0", "disk: fsync ino=5 LOST"))
	}
	ls = append(ls,
		line(0.1, "n0.0", "FATAL open store: invalid argument"),
		hostLine(0.1, "n0.0", "exit 1"),
	)
	return storeTrace(ls...)
}

// Bug test (item 5a): a lost fsync on incarnation 0 must not exempt its FATAL.
// Fails on origin/main.
func TestGuestFatalLostFsyncNoExemption(t *testing.T) {
	wantOne(t, guestFatalRules(guestFatalLostFsyncTrace(true), 3), "guest fatal: n0.0")
}

// Positive control (item 5a): the same trace without the lost fsync is flagged.
func TestGuestFatalLostFsyncControl(t *testing.T) {
	wantOne(t, guestFatalRules(guestFatalLostFsyncTrace(false), 3), "guest fatal: n0.0")
}

// Item 5b (raft checker fail-open): a server's first incarnation panics mid-run
// (after the first client op) with no disk error injected anywhere.
// hashicorp/raft panics on severe store/internal errors (raft.go:1333, 2167;
// fsm.go:164, 252) and etcd/raft panics on internal invariant failures
// (raft.go:681, 905, 920, 936; log.go:78, 306, 412).
func firstIncPanicTrace(word string, withStore bool) []string {
	var ls []string
	if withStore {
		ls = append(ls, line(0.01, "n2.0", "STORE kind=wal first=0 last=0"))
	}
	ls = append(ls, base()...)
	exit := "exit 2"
	if word == "FATAL" {
		exit = "exit 1"
	}
	return append(ls, line(5, "n2.0", word+" log not found"), hostLine(5, "n2.0", exit))
}

// Bug test (item 5b): a first-incarnation panic mid-run with no disk fault
// must be flagged as a violation naming the server. Fails on origin/main.
func TestGuestFatalFirstIncarnationPanicMidRun(t *testing.T) {
	r := check(t, firstIncPanicTrace("panic:", true)...)
	if !slices.Contains(r.Classes(), "guest fatal") {
		t.Fatalf("n2.0 panicked at 5 s with no disk fault: want guest fatal, got %q (vacuous %q, %s)",
			Texts(r.Violations), r.Vacuous, r.Summary())
	}
	for _, v := range r.Violations {
		if strings.Contains(v.Text(), "n2.0") && strings.Contains(v.Text(), "panic: log not found") {
			return
		}
	}
	t.Fatalf("guest fatal did not name n2.0 panic: %q", Texts(r.Violations))
}

// Positive control (item 5b): the same exit as FATAL (exit 1) is flagged as
// guest fatal.
func TestGuestFatalFirstIncarnationFatalControl(t *testing.T) {
	r := check(t, firstIncPanicTrace("FATAL", true)...)
	if !slices.Contains(r.Classes(), "guest fatal") {
		t.Fatalf("control: want guest fatal, got %q", Texts(r.Violations))
	}
}

// Boundary cases for item 5a and 5b in guestFatalRules.
func TestGuestFatalPanicBoundaries(t *testing.T) {
	// Works without a STORE kind= line too (default -store file, etcdraft).
	r := check(t, firstIncPanicTrace("panic:", false)...)
	if !slices.Contains(r.Classes(), "guest fatal") {
		t.Fatalf("without STORE kind=: want guest fatal, got %q", Texts(r.Violations))
	}

	// A lost fsync on incarnation 0 does not exempt a panic either.
	wantOne(t, guestFatalRules(storeTrace(
		hostLine(4.9, "n2.0", "disk: fsync ino=5 LOST"),
		line(5, "n2.0", "panic: log not found"),
		hostLine(5, "n2.0", "exit 2"),
	), 3), "guest fatal: n2.0")

	// A real disk error on the same node before the panic exempts it (fail-stop).
	for _, d := range []string{
		"disk: EIO write ino=5 off=0 len=8",
		"disk: ENOSPC write ino=5 off=0 len=8 landed=0",
		"disk: EROFS fd_write",
		"disk: fsync ino=5 EIO (pending errseq)",
	} {
		wantNone(t, guestFatalRules(storeTrace(
			hostLine(4.9, "n2.0", d),
			line(5, "n2.0", "panic: failed to save current term"),
			hostLine(5, "n2.0", "exit 2"),
		), 3))
	}

	// A disk error on another node does not exempt n2.0's panic.
	wantOne(t, guestFatalRules(storeTrace(
		hostLine(4.9, "n1.0", "disk: EIO write ino=5 off=0 len=8"),
		line(5, "n2.0", "panic: log not found"),
		hostLine(5, "n2.0", "exit 2"),
	), 3), "guest fatal: n2.0")

	// A disk error on another incarnation of the same node does not exempt n2.0.
	wantOne(t, guestFatalRules(storeTrace(
		hostLine(4.9, "n2.1", "disk: EIO write ino=5 off=0 len=8"),
		line(5, "n2.0", "panic: log not found"),
		hostLine(5, "n2.0", "exit 2"),
	), 3), "guest fatal: n2.0")

	// A disk error AFTER n2.0's panic does not exempt it.
	wantOne(t, guestFatalRules(storeTrace(
		line(5, "n2.0", "panic: log not found"),
		hostLine(5, "n2.0", "exit 2"),
		hostLine(5.1, "n2.0", "disk: EIO write ino=5 off=0 len=8"),
	), 3), "guest fatal: n2.0")

	// A restart's panic is storeRules' job, not guestFatalRules'.
	for _, who := range []string{"n2.1", "n2.2"} {
		wantNone(t, guestFatalRules(storeTrace(line(5, who, "panic: sealed segment"), hostLine(5, who, "exit 2")), 3))
	}

	// A client node's panic (index >= servers) and a line merely containing
	// "panic:" later in the message are ignored.
	wantNone(t, guestFatalRules(storeTrace(
		line(5, "n3.0", "panic: client crash"),
		line(5, "n2.0", "LOG panic: inside a message"),
	), 3))

	// Multiple panic:/FATAL lines on the same incarnation report once.
	wantOne(t, guestFatalRules(storeTrace(
		line(5, "n2.0", "panic: first"),
		line(5.001, "n2.0", "FATAL second"),
	), 3), "guest fatal: n2.0")

	// Near-miss guest tokens sharing a prefix with "panic:" or "FATAL" must
	// not be flagged (kills !strings.HasPrefix(f[3], "panic")).
	for _, msg := range []string{
		"panicked during compaction",
		"panic without colon",
		"panic:nospace",
		"FATAL: with colon",
	} {
		wantNone(t, guestFatalRules(storeTrace(line(5, "n2.0", msg)), 3))
	}

	// A malformed guest prefix is skipped (SPEC.md invariant 22).
	wantNone(t, guestFatalRules(storeTrace("5.000000000x n2.0  | panic: log not found"), 3))
}

// Review #1902 item 1: on the real etcdraft-s83807 amnesia trace (n0.1 booted
// empty at 9.731s after n0.0 lost fsync + power loss), an appended inc-0 peer
// panic ("conflict with committed entry") carries the node-amnesia tag so it
// adds no untagged violation. Positive controls: removing n0.0's LOST line (no
// amnesia) or placing the panic before n0.1's amnesiac boot keeps it untagged.
func TestGuestFatalRealTracePeerAmnesiaTagged(t *testing.T) {
	tr := realTrace(t, "etcdraft-s83807")
	const (
		lostLine   = "0.000000000 n0.0  disk: fsync ino=3 LOST\n"
		crashMark  = "9.549117040 n0.0  disk crash:"
		panicAfter = "24.980000000 n1.0  | panic: entry 5 conflict with committed entry [committed(7)]\n"
		panicEarly = "5.000000000 n1.0  | panic: entry 5 conflict with committed entry [committed(7)]\n"
		wantTag    = " [node-amnesia: n0.1 at 9.731s]"
	)
	if !bytes.Contains(tr, []byte(lostLine)) || !bytes.Contains(tr, []byte(crashMark)) {
		t.Fatalf("etcdraft-s83807 missing expected fixture markers")
	}

	// Amnesia present: n1.0 panic after n0.1's amnesiac boot is tagged,
	// adding 0 untagged violations (139 -> 139; total 334 -> 335).
	r := Check(append(slices.Clone(tr), panicAfter...), 3)
	if len(r.Violations) != 335 || r.AmnesiaTagged != 196 || r.AmnesiaUntagged != 139 {
		t.Fatalf("with amnesia: viol=%d tagged=%d untagged=%d, want 335/196/139 (%s)",
			len(r.Violations), r.AmnesiaTagged, r.AmnesiaUntagged, r.Summary())
	}
	gf := classOf(r, "guest fatal")
	if len(gf) != 1 || !strings.HasSuffix(gf[0], wantTag) {
		t.Fatalf("with amnesia: guest fatal = %q, want one ending in %q", gf, wantTag)
	}
	for _, v := range r.Violations {
		if v.Class() == "guest fatal" && Bucket(v) != "[amnesia]" {
			t.Fatalf("guest fatal bucket = %q, want [amnesia]", Bucket(v))
		}
	}

	// Positive control (no amnesia): removing n0.0's LOST line leaves the
	// same n1.0 panic flagged and untagged.
	noLost := bytes.Replace(tr, []byte(lostLine), nil, 1)
	rNoAm := Check(append(noLost, panicAfter...), 3)
	if len(rNoAm.Amnesia) != 0 || len(rNoAm.Violations) != 335 || rNoAm.AmnesiaTagged != 0 || rNoAm.AmnesiaUntagged != 335 {
		t.Fatalf("without LOST: amnesia=%d viol=%d tagged=%d untagged=%d, want 0/335/0/335",
			len(rNoAm.Amnesia), len(rNoAm.Violations), rNoAm.AmnesiaTagged, rNoAm.AmnesiaUntagged)
	}
	if gf := classOf(rNoAm, "guest fatal"); len(gf) != 1 || tagged(gf[0]) {
		t.Fatalf("without LOST: guest fatal = %q, want one untagged", gf)
	}

	// Positive control (pre-amnesia panic): a panic before n0.1's amnesiac
	// boot at 9.731s stays untagged (untagged 139 -> 140).
	withEarly := bytes.Replace(tr, []byte(crashMark), []byte(panicEarly+crashMark), 1)
	rEarly := Check(withEarly, 3)
	if len(rEarly.Violations) != 335 || rEarly.AmnesiaTagged != 195 || rEarly.AmnesiaUntagged != 140 {
		t.Fatalf("early panic: viol=%d tagged=%d untagged=%d, want 335/195/140",
			len(rEarly.Violations), rEarly.AmnesiaTagged, rEarly.AmnesiaUntagged)
	}
	if gf := classOf(rEarly, "guest fatal"); len(gf) != 1 || tagged(gf[0]) {
		t.Fatalf("early panic: guest fatal = %q, want one untagged", gf)
	}
}

// peerPanic is etcd/raft's raftLog.maybeAppend invariant panic, one of
// peerAmnesiaPanics, as a guest line's text.
const peerPanic = "panic: entry 5 conflict with committed entry [committed(7)]"

// Unit boundaries for amnesia-tagging an incarnation-0 peer panic: an
// amnesia-only seed stays untagged=0, the tag window starts at the boot
// instant itself (tagged on it and 1 ns after it, untagged 1 ns before it), a
// panic before the boot stays untagged, FATAL stays untagged, and a non-empty
// RECOVER restart without amnesia keeps the panic untagged.
func TestGuestFatalPeerAmnesiaBoundaries(t *testing.T) {
	const wantTag = " [node-amnesia: n0.1 at 2.1s]"

	// Amnesia-only seed (its only other violation is tagged): peer inc-0
	// panic after the amnesiac boot keeps untagged=0.
	r := check(t, append(amnesiaRun(lostFsync, emptyBoot),
		line(3.5, "n2.0", peerPanic))...)
	if len(r.Violations) != 2 || r.AmnesiaTagged != 2 || r.AmnesiaUntagged != 0 {
		t.Fatalf("amnesia-only seed: viol=%d tagged=%d untagged=%d, want 2/2/0 (%s)",
			len(r.Violations), r.AmnesiaTagged, r.AmnesiaUntagged, r.Summary())
	}
	if gf := classOf(r, "guest fatal"); len(gf) != 1 || !strings.HasSuffix(gf[0], wantTag) {
		t.Fatalf("amnesia-only seed: guest fatal = %q, want suffix %q", gf, wantTag)
	}
	if !strings.Contains(r.Summary(), " amnesia_tagged=2 untagged=0 ") {
		t.Fatalf("summary = %s, want amnesia_tagged=2 untagged=0", r.Summary())
	}

	// The tag window starts at the boot instant itself (b.t = 2.1s): one row
	// 1 ns either side of it and one on it. 1 ns before stays untagged (kills
	// a window that starts earlier, by 1 ns or by 99 ms; the 2.0s row below is
	// 100 ms away and sees neither); on the instant and 1 ns after it are
	// tagged (kill t > b.t, and a start moved later than the boot).
	//
	// at: the timestamp the panic line must carry; want: untagged violations,
	// 0 when the panic is tagged.
	for _, c := range []struct {
		name string
		at   string
		t    float64
		want int
	}{
		{"1 ns before boot", "2.099999999", 2.1 - 1e-9, 1},
		{"at boot instant", "2.100000000", 2.1, 0},
		{"1 ns after boot", "2.100000001", 2.1 + 1e-9, 0},
	} {
		l := line(c.t, "n2.0", peerPanic)
		if !strings.HasPrefix(l, c.at+" n2.0 ") {
			t.Fatalf("%s: panic line = %q, want it at %s (the row is not at the instant it names)", c.name, l, c.at)
		}
		r := check(t, append(amnesiaRun(lostFsync, emptyBoot), l)...)
		wantTagged := c.want == 0
		if gf := classOf(r, "guest fatal"); len(gf) != 1 || tagged(gf[0]) != wantTagged || r.AmnesiaUntagged != c.want {
			t.Fatalf("%s: guest fatal = %q, untagged=%d, want tagged=%t untagged=%d (%s)",
				c.name, gf, r.AmnesiaUntagged, wantTagged, c.want, r.Summary())
		}
		if gf := classOf(r, "guest fatal"); wantTagged && !strings.HasSuffix(gf[0], wantTag) {
			t.Fatalf("%s: guest fatal = %q, want suffix %q", c.name, gf, wantTag)
		}
	}

	// Before the amnesiac boot (t < b.t, 2.0s) stays untagged (kills if true).
	rBefore := check(t, append(amnesiaRun(lostFsync, emptyBoot),
		line(2.0, "n2.0", peerPanic))...)
	if gf := classOf(rBefore, "guest fatal"); len(gf) != 1 || tagged(gf[0]) || rBefore.AmnesiaUntagged != 1 {
		t.Fatalf("before boot: guest fatal = %q, untagged=%d, want 1 untagged", gf, rBefore.AmnesiaUntagged)
	}

	// FATAL after the amnesiac boot stays untagged, even with a listed panic
	// text (kills tagging FATAL too).
	rFatal := check(t, append(amnesiaRun(lostFsync, emptyBoot),
		line(3.5, "n2.0", "FATAL "+strings.TrimPrefix(peerPanic, "panic: ")))...)
	if gf := classOf(rFatal, "guest fatal"); len(gf) != 1 || tagged(gf[0]) || rFatal.AmnesiaUntagged != 1 {
		t.Fatalf("FATAL after boot: guest fatal = %q, untagged=%d, want 1 untagged", gf, rFatal.AmnesiaUntagged)
	}

	// LOST + disk crash followed by RECOVER (no amnesiac boot): peer panic
	// stays untagged.
	rRec := check(t, append(amnesiaRun(lostFsync, []string{line(2.1, "n0.1", "RECOVER snap=0 last=5 term=2 commit=5")}),
		line(3.5, "n2.0", peerPanic))...)
	if len(rRec.Amnesia) != 0 {
		t.Fatalf("RECOVER produced amnesia: %q", rRec.Amnesia)
	}
	if gf := classOf(rRec, "guest fatal"); len(gf) != 1 || tagged(gf[0]) {
		t.Fatalf("after RECOVER: guest fatal = %q, want 1 untagged", gf)
	}
}
