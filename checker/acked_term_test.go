package checker

import (
	"fmt"
	"reflect"
	"testing"
)

// Tests for the term rule of "acked write lost": past a dump's commit index,
// a differing entry at the acked index is flagged when its term is >= the
// ack's term (impossible in correct Raft), and silent when it is older.

// overwriteTrace: k0=0.1 is acked at index 5 in term 3 and n0 applies it.
// n1 and n2 then hold (t<term>,eeee) at index 5 with commit=4. withN0 adds
// n0's dump, which still holds the acked entry with commit=5.
func overwriteTrace(term int, withN0 bool) []string {
	h := CmdHash("k0", "0.1")
	ls := []string{
		line(1.0, "n3.0", "H inv 1 0 put k0 0.1 n0"),
		line(1.02, "n0.0", "APPLY 5 3 "+h),
		line(1.03, "n3.0", "H ok 1 5"),
	}
	if withN0 {
		ls = append(ls,
			line(19, "n0.0", "DUMP first=4 last=5 commit=5 applied=5 snap=0 term=3 state=Follower"),
			line(19, "n0.0", "LOG 4 2 0 aaaa"),
			line(19, "n0.0", "LOG 5 3 0 "+h),
			line(19, "n0.0", "FSM x"))
	}
	for _, n := range []string{"n1.0", "n2.0"} {
		ls = append(ls,
			line(19, n, "DUMP first=4 last=5 commit=4 applied=4 snap=0 term=4 state=Follower"),
			line(19, n, "LOG 4 2 0 aaaa"),
			line(19, n, fmt.Sprintf("LOG 5 %d 0 eeee", term)),
			line(19, n, "FSM x"))
	}
	return ls
}

// Review 283 B1: a later-term leader overwrote the acked entry on n1 and n2,
// which have not committed index 5 yet. It is flagged, with and without n0's
// dump. The same-term case (t3) is flagged too.
func TestAckedWriteOverwrittenPastCommit(t *testing.T) {
	for _, term := range []int{3, 4} {
		for _, withN0 := range []bool{true, false} {
			r := check(t, overwriteTrace(term, withN0)...)
			want := []string{
				fmt.Sprintf("acked write lost: k0=0.1 at index 5, final log of n1 has (t%d,eeee)", term),
				fmt.Sprintf("acked write lost: k0=0.1 at index 5, final log of n2 has (t%d,eeee)", term),
			}
			if got := violsWith(r, "acked write lost"); !reflect.DeepEqual(got, want) {
				t.Errorf("term=%d withN0=%v: want %q, got violations %q", term, withN0, want, Texts(r.Violations))
			}
		}
	}
}

// A lagging node that has seen a later term (dump term=4) but still holds an
// older-term entry (t2) past its commit is legal: the rule uses the entry's
// term, not the node's current term.
func TestAckedWriteStaleOlderTermEntry(t *testing.T) {
	ls := ackedDumps("4")
	replaced := 0
	for i, l := range ls {
		if l == line(19, "n2.0", "DUMP first=4 last=5 commit=4 applied=4 snap=0 term=2 state=Leader") {
			ls[i] = line(19, "n2.0", "DUMP first=4 last=5 commit=4 applied=4 snap=0 term=4 state=Follower")
			replaced++
		}
	}
	if replaced != 1 {
		t.Fatalf("fixture: replaced %d DUMP lines, want 1", replaced)
	}
	r := check(t, ls...)
	if !r.OK() {
		t.Fatalf("older-term stale entry flagged: %q", Texts(r.Violations))
	}
}
