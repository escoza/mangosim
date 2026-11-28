package checker

import (
	"fmt"
	"reflect"
	"testing"
)

// Tests for "acked write lost" when no node applied the acked command, so the
// ack's term is not known from an APPLY (review 293 B1').

// neverApplied is the violation for k0=0.1 acked at index 5 with no APPLY.
const neverApplied = "acked write never applied: k0=0.1 acknowledged at index 5, but no node applied index 5"

// noApplyTrace: k0=0.1 is acked at index 5, but no node applies it. n1 and n2
// end with (t4,eeee) at index 5 and commit=4. withAppend adds n0's APPEND of
// the acked entry in term 3; withN0 adds n0's dump, which still holds it.
func noApplyTrace(withAppend, withN0 bool) []string {
	h := CmdHash("k0", "0.1")
	ls := []string{line(1.0, "n3.0", "H inv 1 0 put k0 0.1 n0")}
	if withAppend {
		ls = append(ls, line(1.01, "n0.0", "APPEND 5 3 0 "+h))
	}
	ls = append(ls, line(1.03, "n3.0", "H ok 1 5"))
	if withN0 {
		ls = append(ls,
			line(19, "n0.0", "DUMP first=4 last=5 commit=4 applied=4 snap=0 term=3 state=Follower"),
			line(19, "n0.0", "LOG 4 2 0 aaaa"),
			line(19, "n0.0", "LOG 5 3 0 "+h),
			line(19, "n0.0", "FSM x"))
	}
	for _, n := range []string{"n1.0", "n2.0"} {
		ls = append(ls,
			line(19, n, "DUMP first=4 last=5 commit=4 applied=4 snap=0 term=4 state=Follower"),
			line(19, n, "LOG 4 2 0 aaaa"),
			line(19, n, "LOG 5 4 0 eeee"),
			line(19, n, "FSM x"))
	}
	return ls
}

// Review 293 B1': an ack-before-commit bug acks (5,t3), which nobody applies,
// and a t4 leader overwrites index 5 on n1 and n2, which end at commit=4. It
// is flagged whether the acked entry is dated by an APPEND line, by n0's dump,
// by both, or by neither (never logged).
func TestAckedWriteNoApplyOverwritten(t *testing.T) {
	for _, withAppend := range []bool{true, false} {
		for _, withN0 := range []bool{true, false} {
			r := check(t, noApplyTrace(withAppend, withN0)...)
			how := ""
			if !withAppend && !withN0 {
				how = " was never logged"
			}
			want := []string{
				fmt.Sprintf("acked write lost: k0=0.1 at index 5%s, final log of n1 has (t4,eeee)", how),
				fmt.Sprintf("acked write lost: k0=0.1 at index 5%s, final log of n2 has (t4,eeee)", how),
			}
			if got := violsWith(r, "acked write lost"); !reflect.DeepEqual(got, want) {
				t.Errorf("append=%v n0=%v: want %q, got violations %q", withAppend, withN0, want, Texts(r.Violations))
			}
		}
	}
}

// No APPLY of the acked command, but it is logged elsewhere at term 3 (by an
// APPEND line, or by the dumps of n0 and n1). n2, a lagging node past its
// commit, still holds a stale t2 entry at index 5: legal, so silent. This is
// the original false positive of the bug hunt at 634f089, without APPLYs.
// The missing APPLY is itself flagged ("acked write never applied", review
// 301), but the stale entry must not add an "acked write lost".
func TestAckedWriteNoApplyStaleOlderTermEntry(t *testing.T) {
	h := CmdHash("k0", "0.1")
	for _, viaAppend := range []bool{true, false} {
		ls := []string{line(1.0, "n3.0", "H inv 1 0 put k0 0.1 n0")}
		if viaAppend {
			ls = append(ls, line(1.01, "n0.0", "APPEND 5 3 0 "+h), line(1.01, "n1.0", "APPEND 5 3 0 "+h))
		}
		ls = append(ls, line(1.03, "n3.0", "H ok 1 5"))
		if !viaAppend {
			for _, n := range []string{"n0.0", "n1.0"} {
				ls = append(ls,
					line(19, n, "DUMP first=4 last=5 commit=4 applied=4 snap=0 term=3 state=Follower"),
					line(19, n, "LOG 4 2 0 aaaa"),
					line(19, n, "LOG 5 3 0 "+h),
					line(19, n, "FSM x"))
			}
		}
		ls = append(ls,
			line(19, "n2.0", "DUMP first=4 last=5 commit=4 applied=4 snap=0 term=4 state=Follower"),
			line(19, "n2.0", "LOG 4 2 0 aaaa"),
			line(19, "n2.0", "LOG 5 2 0 dddd"),
			line(19, "n2.0", "FSM x"))
		r := check(t, ls...)
		if !reflect.DeepEqual(Texts(r.Violations), []string{neverApplied}) {
			t.Errorf("viaAppend=%v: want only %q, got %q", viaAppend, neverApplied, Texts(r.Violations))
		}
	}
}

// The acked command was logged at index 5 twice: as (t2,h) by a term-2
// leader that never committed it, and as (t4,h) by a term-4 leader that got
// the client's retry, committed it and acked it. n2, past its commit, still
// holds (t3,eeee) from a term-3 leader: legal, because the ack's term is the
// highest term of the acked command there (t4), not the lowest (t2). Only
// the missing APPLY is flagged.
func TestAckedWriteNoApplyRetriedAtLaterTerm(t *testing.T) {
	h := CmdHash("k0", "0.1")
	ls := []string{
		line(1.0, "n3.0", "H inv 1 0 put k0 0.1 n0"),
		line(1.01, "n0.0", "APPEND 5 2 0 "+h),
		line(1.02, "n2.0", "APPEND 5 3 0 eeee"),
		line(1.03, "n1.0", "APPEND 5 4 0 "+h),
		line(1.04, "n3.0", "H ok 1 5"),
		line(19, "n2.0", "DUMP first=4 last=5 commit=4 applied=4 snap=0 term=4 state=Follower"),
		line(19, "n2.0", "LOG 4 2 0 aaaa"),
		line(19, "n2.0", "LOG 5 3 0 eeee"),
		line(19, "n2.0", "FSM x"),
	}
	if r := check(t, ls...); !reflect.DeepEqual(Texts(r.Violations), []string{neverApplied}) {
		t.Fatalf("want only %q, got %q", neverApplied, Texts(r.Violations))
	}
}
