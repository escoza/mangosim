package checker

import (
	"reflect"
	"testing"
)

// Tests for "acked write never applied" (review 301 on #198): both SUTs reply
// ok to a put only after their FSM printed APPLY at the acked index, so an
// acked write with no APPLY there is a violation by itself.

// overwriteEverywhereTrace: k0=0.1 is acked at index 5 by a term-4 leader
// (dated by n0's APPEND when logged), but an older term-3 entry (t3,eeee)
// overwrites index 5 on every node, and the dump comes before anything past
// index 4 commits. With apply, n0 applies the acked entry first.
func overwriteEverywhereTrace(logged, apply bool) []string {
	h := CmdHash("k0", "0.1")
	ls := []string{line(1.0, "n3.0", "H inv 1 0 put k0 0.1 n0")}
	if logged {
		ls = append(ls, line(1.01, "n0.0", "APPEND 5 4 0 "+h))
	}
	if apply {
		ls = append(ls, line(1.02, "n0.0", "APPLY 5 4 "+h))
	}
	ls = append(ls, line(1.03, "n3.0", "H ok 1 5"))
	for _, n := range []string{"n0.0", "n1.0", "n2.0"} {
		ls = append(ls,
			line(19, n, "DUMP first=4 last=5 commit=4 applied=4 snap=0 term=4 state=Follower"),
			line(19, n, "LOG 4 2 0 aaaa"),
			line(19, n, "LOG 5 3 0 eeee"),
			line(19, n, "FSM x"))
	}
	return ls
}

// The reviewer's probe TestRR198cOlderTermOverwriteEverywhere: the stale-entry
// rule of #198 keeps every dump silent (t3 < the ack's t4, past commit=4), so
// only the missing APPLY catches it. Never logged, it is also "lost".
// Logged, it is also "acked write lost everywhere" (verify-raft 2026-12-05
// item 1): every node's entry at 5 is the excused stale (t3,eeee), which is
// not the write, so no final log holds it. This case pinned the old
// lenient count, where an excused stale entry accounted for the write.
func TestAckedWriteOlderTermOverwriteEverywhere(t *testing.T) {
	r := check(t, overwriteEverywhereTrace(true, false)...)
	everywhere := eViol("k0", "0.1", 5, 3, "n0 last=5 snap=0", "n1 last=5 snap=0", "n2 last=5 snap=0")
	if want := []string{neverApplied, everywhere}; !reflect.DeepEqual(Texts(r.Violations), want) {
		t.Errorf("logged: want %q, got %q", want, Texts(r.Violations))
	}
	r = check(t, overwriteEverywhereTrace(false, false)...)
	if got := violsWith(r, "acked write never applied"); !reflect.DeepEqual(got, []string{neverApplied}) {
		t.Errorf("never logged: want %q, got %q", neverApplied, Texts(r.Violations))
	}
	if got := violsWith(r, "acked write lost"); len(got) != 3 {
		t.Errorf("never logged: want 3 lost, got %q", Texts(r.Violations))
	}
}

// With an APPLY of the acked command at its index, the new rule is silent; a
// differing entry of an older term past a dump's commit stays silent too.
func TestAckedWriteAppliedNotNeverApplied(t *testing.T) {
	r := check(t, overwriteEverywhereTrace(true, true)...)
	if got := violsWith(r, "acked write never applied"); got != nil {
		t.Errorf("applied write flagged: %q", got)
	}
}

// A normal acked write: appended, applied and committed on every node.
func TestAckedWriteAppliedClean(t *testing.T) {
	h := CmdHash("k0", "0.1")
	ls := []string{line(1.0, "n3.0", "H inv 1 0 put k0 0.1 n0")}
	for _, n := range []string{"n0.0", "n1.0", "n2.0"} {
		ls = append(ls, line(1.01, n, "APPEND 5 4 0 "+h), line(1.02, n, "APPLY 5 4 "+h))
	}
	ls = append(ls, line(1.03, "n3.0", "H ok 1 5"))
	for _, n := range []string{"n0.0", "n1.0", "n2.0"} {
		ls = append(ls,
			line(19, n, "DUMP first=4 last=5 commit=5 applied=5 snap=0 term=4 state=Follower"),
			line(19, n, "LOG 4 2 0 aaaa"),
			line(19, n, "LOG 5 4 0 "+h),
			line(19, n, "FSM x"))
	}
	if r := check(t, ls...); !r.OK() || r.OKWrites != 1 {
		t.Fatalf("clean acked write: ok writes %d, violations %q", r.OKWrites, Texts(r.Violations))
	}
}

// An APPLY of a different command at the acked index is "acked write lost",
// not "never applied": the rules don't overlap.
func TestAckedWriteAppliedOtherNotNeverApplied(t *testing.T) {
	ls := []string{
		line(1.0, "n3.0", "H inv 1 0 put k0 0.1 n0"),
		line(1.02, "n0.0", "APPLY 5 4 eeee"),
		line(1.03, "n3.0", "H ok 1 5"),
	}
	r := check(t, ls...)
	want := []string{"acked write lost: k0=0.1 acknowledged at index 5, but n0.0 applied eeee there"}
	if !reflect.DeepEqual(Texts(r.Violations), want) {
		t.Errorf("want %q, got %q", want, Texts(r.Violations))
	}
}
