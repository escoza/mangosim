package checker

import (
	"fmt"
	"strings"
	"testing"
)

// hostLn formats a host line (no " | "), as the host writes "n0.0  disk: ...".
func hostLn(t float64, who, msg string) string {
	ns := int64(t * 1e9)
	return fmt.Sprintf("%d.%09d %-5s %s", ns/1e9, ns%1e9, who, msg)
}

const (
	lostFsync = "disk: fsync ino=3 LOST"
	crashLost = "disk crash: sectors kept 0/0, journal ops kept 0/3, files 0" // dropped every file
)

// amnesiaRun is the shape of seed 83807, cut down: n0 has the fault line at
// 0 s, applies index 5 in n0.0, loses power at 2 s (crash) and n0.1 boots at
// 2.1 s (the boot lines). Then n0.1 applies a different entry at index 5 at
// 3 s: a state machine safety violation between n0.0 (1.02 s) and n0.1 (3 s),
// which names n0 after the boot. The extra lines go before the violation.
func amnesiaRun(fault string, boot []string, extra ...string) []string {
	return amnesiaRunCrash(fault, crashLost, boot, extra...)
}

func amnesiaRunCrash(fault, crash string, boot []string, extra ...string) []string {
	ls := []string{hostLn(0, "n0.0", fault)}
	ls = append(ls, base()...)
	ls = append(ls, hostLn(2, "n0.0", "KILL (power loss)"), hostLn(2, "n0.0", crash))
	ls = append(ls, boot...)
	ls = append(ls, extra...)
	return append(ls, line(3, "n0.1", "APPLY 5 3 bb"))
}

var emptyBoot = []string{line(2.1, "n0.1", "APPEND 1 1 1 bd1e6aba"), line(2.1, "n0.1", "APPEND 2 1 1 bc1e6927")}

func smsViolations(r *Report) []string {
	var out []string
	for _, v := range r.Violations {
		if v.Class() == "state machine safety" {
			out = append(out, v.Text())
		}
	}
	return out
}

func tagged(v string) bool { return strings.Contains(v, " ["+amnesiaTag+": ") }

// Each input class of the amnesia rule and its outcome: tagged (the violation
// ends with the tag and Report.Amnesia names the boot) or not. Only a lost
// fsync followed by a crash that dropped state is a cause; an honest disk
// error never is.
func TestAmnesiaClasses(t *testing.T) {
	const tag = " [node-amnesia: n0.1 at 2.1s]"
	for name, tc := range map[string]struct {
		lines  []string
		tagged bool
	}{
		"lost fsync, crash with files 0, then empty boot after an apply": {amnesiaRun(lostFsync, emptyBoot), true},
		"lost fsync, crash that dropped journal ops (files kept)": {amnesiaRunCrash(lostFsync,
			"disk crash: sectors kept 0/0, journal ops kept 1/3, files 2", emptyBoot), true},
		"raftguest shape: STORE, APPEND 1, BOOTSTRAP": {amnesiaRun(lostFsync, []string{
			line(2.1, "n0.1", "STORE records=0 bytes=0 discarded=0 first=0 last=0"),
			line(2.1, "n0.1", "APPEND 1 1 2 1c2b7f0a"), line(2.1, "n0.1", "BOOTSTRAP")}), true},
		// Honest errors are legal on Linux: the store must handle them (36690).
		"EIO on a dir fsync (36690): store must handle it": {amnesiaRun("disk: EIO fsync ino=3", emptyBoot), false},
		"ENOSPC on a write":                          {amnesiaRun("disk: ENOSPC write ino=4 off=0 len=9 landed=0", emptyBoot), false},
		"EROFS on a write":                           {amnesiaRun("disk: EROFS write ino=4 off=0 len=9 landed=0", emptyBoot), false},
		"pending-errseq fsync EIO":                   {amnesiaRun("disk: fsync ino=3 EIO (pending errseq)", emptyBoot), false},
		"no injected fault: a store bug, not tagged": {amnesiaRun("disk: other", emptyBoot), false},
		"lost fsync, but the crash kept everything": {amnesiaRunCrash(lostFsync,
			"disk crash: sectors kept 0/0, journal ops kept 3/3, files 2", emptyBoot), false},
		"lost fsync, crash line malformed": {amnesiaRunCrash(lostFsync, "disk crash: ???", emptyBoot), false},
		// A kill keeps the page cache: a lost fsync loses nothing without a crash.
		"lost fsync, then a kill without a disk crash": {amnesiaRunCrash(lostFsync, "exit 1", emptyBoot), false},
		// n0's lost fsync at 0 s is followed by a crash at 0.01 s that kept
		// everything; the crash at 2 s that dropped files had no lost fsync
		// since: no cause.
		"lost fsync before an earlier crash only": {append([]string{hostLn(0, "n0.0", lostFsync),
			hostLn(0.01, "n0.0", "disk crash: sectors kept 0/0, journal ops kept 0/0, files 2")},
			amnesiaRun("disk: other", emptyBoot)...), false},
		"restart that recovers": {amnesiaRun(lostFsync, []string{line(2.1, "n0.1", "RECOVER snap=0 last=5 term=2 commit=5")}), false},
		"recovers, then an APPEND at index 1": {amnesiaRun(lostFsync, append([]string{line(2.1, "n0.1", "RECOVER snap=0 last=5 term=2 commit=5")},
			emptyBoot...)), false},
		"lost fsync on another node":    {amnesiaRun("disk: other", append([]string{hostLn(0.5, "n1.0", lostFsync)}, emptyBoot...)), false},
		"lost fsync on the client node": {append([]string{hostLn(0, "n3.0", lostFsync)}, amnesiaRun("disk: other", emptyBoot)...), false},
	} {
		r := check(t, tc.lines...)
		v := smsViolations(r)
		if len(v) != 1 {
			t.Errorf("%s: want one state machine safety violation, got %q", name, Texts(r.Violations))
			continue
		}
		if got := strings.HasSuffix(v[0], tag); got != tc.tagged || (len(r.Amnesia) == 1) != tc.tagged {
			t.Errorf("%s: tagged=%v amnesia=%q, want tagged=%v: %q", name, got, r.Amnesia, tc.tagged, v[0])
		}
		if Class(v[0]) != "state machine safety" {
			t.Errorf("%s: the tag changed the class: %q", name, Class(v[0]))
		}
	}
	r := check(t, amnesiaRun(lostFsync, emptyBoot)...)
	want := "n0.1 booted empty at 2.1s after n0.0 applied index 5 (persisted state lost; injected fault n0 disk: fsync ino=3 LOST at 0s, " +
		"then disk crash: sectors kept 0/0, journal ops kept 0/3, files 0 at 2s)"
	if len(r.Amnesia) != 1 || r.Amnesia[0] != want {
		t.Fatalf("Amnesia = %q, want [%q]", r.Amnesia, want)
	}
}

// An empty boot is amnesia only when an EARLIER incarnation had persisted
// state: n0.0 failed at t=0 before it applied anything, so n0.1 booting
// empty is legitimate; n0.2 booting empty after n0.1 applied (and a lost
// fsync and a crash that dropped files) is not.
func TestAmnesiaNeedsEarlierPersistedState(t *testing.T) {
	ls := []string{hostLn(0, "n0.0", lostFsync), hostLn(0, "n0.0", "exit 1"), hostLn(0, "n0.0", crashLost)}
	ls = append(ls, line(0.5, "n0.1", "APPEND 1 1 1 bd1e6aba"))
	ls = append(ls, base()...) // n0.0 lines of base() are ignored for n0 now: a dead incarnation
	ls = append(ls, line(1.5, "n0.1", "APPLY 6 2 cc"), line(3, "n1.0", "APPLY 6 3 dd"))
	r := check(t, ls...)
	if len(r.Amnesia) != 0 || strings.Contains(strings.Join(Texts(r.Violations), "\n"), amnesiaTag) {
		t.Fatalf("legitimate empty boot tagged: %q / %q", r.Amnesia, Texts(r.Violations))
	}
	// n0.2 boots empty after n0.1 applied index 6, a lost fsync and a lossy crash: amnesia.
	ls = append(ls, hostLn(3.5, "n0.1", lostFsync), hostLn(3.9, "n0.1", crashLost),
		line(4, "n0.2", "APPEND 1 1 1 bd1e6aba"), line(5, "n1.0", "APPLY 7 3 ee"), line(5.1, "n0.2", "APPLY 7 4 ff"))
	r = check(t, ls...)
	if len(r.Amnesia) != 1 || !strings.HasPrefix(r.Amnesia[0], "n0.2 booted empty at 4s after n0.1 applied index 6") {
		t.Fatalf("Amnesia = %q", r.Amnesia)
	}
	// Evidence from a RECOVER alone counts: n0.1 recovered state, n0.2 has none.
	ls2 := []string{hostLn(0.6, "n0.1", lostFsync), line(0.5, "n0.1", "RECOVER snap=0 last=3 term=1 commit=3"),
		hostLn(0.9, "n0.1", crashLost), line(1, "n0.2", "APPEND 1 1 1 bd1e6aba")}
	r = check(t, ls2...)
	if len(r.Amnesia) != 1 || !strings.Contains(r.Amnesia[0], "after n0.1 recovered snap=0 last=3 term=1 commit=3") {
		t.Fatalf("RECOVER evidence: Amnesia = %q", r.Amnesia)
	}
	// Evidence from the booting incarnation itself does not count (a malformed
	// order: n0.1 applies, then appends index 1; n0.0 had nothing).
	ls3 := []string{hostLn(0, "n0.0", lostFsync), hostLn(0.1, "n0.0", crashLost), line(0.2, "n0.0", "APPEND 1 1 1 bd1e6aba"),
		line(1, "n0.1", "APPLY 6 2 cc"), line(1.1, "n0.1", "APPEND 1 1 1 bd1e6aba")}
	if r = check(t, ls3...); len(r.Amnesia) != 0 {
		t.Fatalf("own-incarnation evidence: Amnesia = %q", r.Amnesia)
	}
	// One event per incarnation, however many index-1 appends it prints.
	r = check(t, amnesiaRun(lostFsync, append(emptyBoot, line(2.5, "n0.1", "APPEND 1 2 0 aaaaaaaa")))...)
	if len(r.Amnesia) != 1 {
		t.Fatalf("two index-1 appends in one incarnation: Amnesia = %q", r.Amnesia)
	}
}

// classOf returns the violations of class c.
func classOf(r *Report, c string) []string {
	var out []string
	for _, v := range r.Violations {
		if v.Class() == c {
			out = append(out, v.Text())
		}
	}
	return out
}

// Review 605 B1: true violations entirely on n0 and n1, raised before n2
// boots empty, are never tagged, whatever n2's fault (an honest EIO, or a
// lost fsync that does make n2's boot amnesiac). A stale read on n1 at 1.4 s
// (linearizability) and an acked write lost to n1.0 applying zz at index 7
// at 1.5 s; n2 applies, loses power at 19 s and boots empty at 20 s.
func TestAmnesiaUninvolvedViolationsUntagged(t *testing.T) {
	for _, fault := range []string{"disk: EIO read ino=9", lostFsync} {
		ls := append([]string{hostLn(0, "n2.0", fault)}, base()...)
		ls = append(ls,
			line(1.3, "n3.0", "H inv 3 1 get k0 barrier n1"), line(1.4, "n3.0", "H ok 3 0 -"), // stale read
			line(1.41, "n3.0", "H inv 4 0 put k1 0.3 n0"), line(1.45, "n3.0", "H ok 4 7"),
			line(1.5, "n1.0", "APPLY 7 2 feed"), // acked write lost
			line(1.6, "n2.0", "APPLY 5 2 "+CmdHash("k0", "0.1")),
			hostLn(19, "n2.0", "KILL (power loss)"), hostLn(19, "n2.0", crashLost),
			line(20, "n2.1", "APPEND 1 1 1 bd1e6aba"), line(20.5, "n2.1", "APPLY 1 1 aa"))
		r := check(t, ls...)
		if wantAm := fault == lostFsync; (len(r.Amnesia) == 1) != wantAm {
			t.Fatalf("%s: Amnesia = %q, want an event: %v", fault, r.Amnesia, wantAm)
		}
		lin, lost := classOf(r, "linearizability"), classOf(r, "acked write lost")
		if len(lin) != 1 || len(lost) != 1 {
			t.Fatalf("%s: want one linearizability and one acked write lost, got %q", fault, Texts(r.Violations))
		}
		for _, v := range r.Violations {
			if tagged(v.Text()) {
				t.Errorf("%s: violation on n0/n1 before n2's boot is tagged: %q", fault, v.Text())
			}
		}
		if s := r.Summary(); (fault == lostFsync) != strings.Contains(s, fmt.Sprintf(" amnesia_tagged=0 untagged=%d ", len(r.Violations))) {
			t.Errorf("%s: summary counts: %s", fault, s)
		}
	}
}

// The tag needs the amnesiac node in the evidence, at or after its boot.
// Election safety, the acked write, the final dumps: each tagged only when
// the side naming n0 is n0.1 (after 2.1 s), never for n0.0's evidence or a
// violation between n1 and n2. The store, guest-fatal and liveness rules
// never carry the tag; linearizability never does (it names no node).
func TestAmnesiaTagNeedsInvolvement(t *testing.T) {
	cases := []struct {
		name  string
		extra []string
		cls   string // the violation class the case expects
		want  bool
	}{
		{"election: n0.0 and n0.1 win term 2", []string{line(2.5, "n0.1", "LEADER 2")}, "election safety", true},
		{"election: n0.0 and n1.0 win term 2 after the boot", []string{line(2.5, "n1.0", "LEADER 2")}, "election safety", false},
		{"election: n1.0 and n2.0 win term 4", []string{line(2.4, "n1.0", "LEADER 4"), line(2.5, "n2.0", "LEADER 4")}, "election safety", false},
		{"log matching: n0.1 stores (5,2) differently", []string{line(2.5, "n0.1", "APPEND 5 2 0 cc")}, "log matching (stored entries)", true},
		{"log matching: n2.0 stores (5,2) differently", []string{line(2.5, "n2.0", "APPEND 5 2 0 cc")}, "log matching (stored entries)", false},
		{"acked write lost: acked by n0 after the boot", []string{line(3.5, "n3.0", "H inv 9 2 put k1 0.3 n0"), line(3.6, "n3.0", "H ok 9 5")}, "acked write lost", true},
		{"acked write lost: acked by n1, applied by n0.0", []string{line(3.5, "n3.0", "H inv 9 2 put k1 0.3 n1"), line(3.6, "n3.0", "H ok 9 5")}, "acked write lost", false},
		{"committed entry lost: n0.1's dump", amDump(4, "n0.1", "LOG 5 3 0 bb"), "committed entry lost", true},
		{"committed entry lost: n1.0's dump", amDump(4, "n1.0", "LOG 5 3 0 bb"), "committed entry lost", false},
		{"stale read on n0 after the boot", []string{line(3.5, "n3.0", "H inv 9 2 get k0 barrier n0"), line(3.6, "n3.0", "H ok 9 0 -")}, "linearizability", false},
	}
	for _, tc := range cases {
		r := check(t, amnesiaRun(lostFsync, emptyBoot, tc.extra...)...)
		vs := classOf(r, tc.cls)
		if len(vs) == 0 {
			t.Errorf("%s: no %s violation: %q", tc.name, tc.cls, Texts(r.Violations))
			continue
		}
		for _, v := range vs {
			if tagged(v) != tc.want {
				t.Errorf("%s: tagged=%v, want %v: %q", tc.name, tagged(v), tc.want, v)
			}
		}
	}
	// The final dumps of two nodes disagreeing below their agreed top: tagged
	// only when one of them is n0's dump after the boot.
	for _, tc := range []struct {
		who  string
		want bool
	}{{"n0.1", true}, {"n2.0", false}} {
		ls := append(amnesiaRun(lostFsync, emptyBoot), amDump(4, tc.who, "LOG 4 2 0 e1", "LOG 5 2 0 e2")...)
		ls = append(ls, amDump(4.1, "n1.0", "LOG 4 2 0 b1", "LOG 5 2 0 e2")...)
		vs := classOf(check(t, ls...), "log matching (final logs)")
		if len(vs) != 1 || tagged(vs[0]) != tc.want {
			t.Errorf("final log matching with %s: want one, tagged=%v: %q", tc.who, tc.want, vs)
		}
	}
	// The guest-fatal rule after an amnesiac boot: no tag (n2.0 FATAL, no disk fault on n2).
	r := check(t, append(amnesiaRun(lostFsync, emptyBoot), line(4, "n2.0", "FATAL open: bad"))...)
	if g := classOf(r, "guest fatal"); len(g) == 0 || tagged(g[0]) {
		t.Fatalf("guest fatal missing or tagged: %q", Texts(r.Violations))
	}
}

// amDump is a DUMP block of who at t with the given LOG lines (commit = 5).
func amDump(t float64, who string, logs ...string) []string {
	ls := []string{line(t, who, "DUMP first=1 last=5 commit=5 applied=5 snap=0 term=3")}
	for _, l := range logs {
		ls = append(ls, line(t, who, l))
	}
	return append(ls, line(t, who, "FSM x"))
}

// A true violation with no amnesia anywhere stays untagged: the base run, a
// kill (RECOVER restart) and a fault, then a conflicting apply.
func TestAmnesiaAbsentStaysUntagged(t *testing.T) {
	ls := append([]string{hostLn(0.2, "n0.0", lostFsync)}, base()...)
	ls = append(ls, hostLn(2, "n0.0", "KILL"), hostLn(2, "n0.0", crashLost), line(2.1, "n0.1", "RECOVER snap=0 last=5 term=2 commit=5"),
		line(3, "n1.0", "LEADER 2"), line(3.1, "n0.1", "APPLY 5 3 bb"))
	r := check(t, ls...)
	if len(r.Violations) < 2 || len(r.Amnesia) != 0 {
		t.Fatalf("want violations and no amnesia, got %q / %q", Texts(r.Violations), r.Amnesia)
	}
	for _, v := range r.Violations {
		if strings.Contains(v.Text(), amnesiaTag) {
			t.Errorf("tagged without amnesia: %q", v.Text())
		}
	}
	if strings.Contains(r.Summary(), "amnesia_tagged=") {
		t.Errorf("summary has amnesia counts without amnesia: %s", r.Summary())
	}
}

// A malformed trace where a dead incarnation prints after its successor
// started: the stale n0.0 "APPEND 1" is not n0.1 booting empty (n0.1
// recovers its state right after).
func TestAmnesiaIgnoresDeadIncarnation(t *testing.T) {
	ls := append([]string{hostLn(0, "n0.0", lostFsync)}, base()...)
	ls = append(ls, hostLn(2, "n0.0", "KILL"), hostLn(2, "n0.0", crashLost), line(2.1, "n0.1", "raft: tick"),
		line(2.2, "n0.0", "APPEND 1 1 1 bd1e6aba"), line(2.3, "n0.1", "RECOVER snap=0 last=5 term=2 commit=5"))
	if r := check(t, ls...); len(r.Amnesia) != 0 {
		t.Fatalf("a dead incarnation's line made amnesia: %q", r.Amnesia)
	}
}

// A liveness violation never carries the amnesia tag (it has its own damage
// tag): n2, outside the core, boots empty after a lost fsync, an apply and a
// lossy crash, then the core n0,n1 gets the client's put and never acks it.
func TestAmnesiaLivenessUntagged(t *testing.T) {
	before := []string{hostLn(1.05, "n2.0", lostFsync), line(1.05, "n2.0", "APPLY 5 2 "+CmdHash("k0", "0.1")),
		hostLn(5, "n2.0", "KILL (power loss)"), hostLn(5, "n2.0", crashLost), line(5.1, "n2.1", "APPEND 1 1 1 bd1e6aba")}
	r := Check(lvTrace("", before, line(15, "n0.0", "APPLY 6 2 aa")), 3)
	if len(r.Amnesia) != 1 || !strings.HasPrefix(r.Amnesia[0], "n2.1 booted empty at 5.1s after n2.0 applied index 5") {
		t.Fatalf("Amnesia = %q", r.Amnesia)
	}
	v := liveViolations(r)
	if len(v) != 1 || !strings.HasPrefix(v[0], "liveness: client stuck") {
		t.Fatalf("want client stuck, got %q", Texts(r.Violations))
	}
	if strings.Contains(v[0], amnesiaTag) {
		t.Fatalf("liveness violation carries the amnesia tag: %q", v[0])
	}
	if !strings.Contains(r.Summary(), " amnesia_tagged=0 untagged=1 ") {
		t.Fatalf("summary counts: %s", r.Summary())
	}
}
