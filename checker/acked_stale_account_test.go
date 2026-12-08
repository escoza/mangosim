package checker

import (
	"reflect"
	"testing"
)

// Item 1 of the raft fail-open verification (2026-12-05): an acked write at
// index 5 that every node lost (n0 and n1 came back empty), while n2, a
// term-1 leader cut off before the write, still holds its stale uncommitted
// (5, t1) entry. checkAckedDumps rightly excuses n2's entry (5 > commit 4,
// t1 < the ack's term 2: hashicorp/raft keeps it until a leader's
// conflicting AppendEntries deletes it), but accounts() used to count that
// excused entry as n2 holding the write, so "acked write lost everywhere"
// was silent with the write on no node and in no snapshot.

// staleTrace is base() with n2's earlier term-1 leadership and its final
// dump; n2's entry at 5 is the stale (5,t1,dddd) when n2at5 is "dddd", the
// acked command when it is the command's hash, and absent when it is "".
func staleTrace(n2at5 string) []string {
	ls := []string{line(0.2, "n2.0", "LEADER 1"), line(0.3, "n2.0", "APPEND 5 1 0 dddd")}
	ls = append(ls, base()...)
	ls = append(ls, emptyDump(19, "n0.0")...)
	ls = append(ls, emptyDump(19, "n1.0")...)
	switch n2at5 {
	case "":
		ls = append(ls, logDump(19, "n2.0", 4, 4, 4, 4, 0, true, "LOG 4 1 0 aaaa")...)
	default:
		ls = append(ls, logDump(19, "n2.0", 4, 5, 4, 4, 0, true, "LOG 4 1 0 aaaa", "LOG 5 1 0 "+n2at5)...)
	}
	return ls
}

// The bug: on origin/main bd9ac7641 the run passes (r.OK()).
func TestAckedEverywhereStaleEntryNoAccount(t *testing.T) {
	r := check(t, staleTrace("dddd")...)
	want := []string{eViol("k0", "0.1", 5, 3, "n0 "+eEmpty, "n1 "+eEmpty, "n2 last=5 snap=0")}
	if got := violsWith(r, eClass); !reflect.DeepEqual(got, want) {
		t.Fatalf("acked write at index 5 on no node (n2 holds only a stale (5,t1)): want %q, got %q (all: %q, %s)", want, got, Texts(r.Violations), r.Summary())
	}
	if len(r.Violations) != 1 {
		t.Fatalf("want only the %q violation (n2's stale entry is excused), got %q", eClass, Texts(r.Violations))
	}
}

// Positive control: the same trace, n2 without its stale entry: flagged.
func TestAckedEverywhereStaleEntryControl(t *testing.T) {
	r := check(t, staleTrace("")...)
	want := []string{eViol("k0", "0.1", 5, 3, "n0 "+eEmpty, "n1 "+eEmpty, "n2 last=4 snap=0")}
	if got := violsWith(r, eClass); !reflect.DeepEqual(got, want) {
		t.Fatalf("control: want %q, got %q (all: %q)", want, got, Texts(r.Violations))
	}
}

// Boundary: n2 holds the acked command itself at 5 (past its commit): that
// accounts for the write, so no "acked write lost everywhere".
func TestAckedEverywhereStaleEntryHoldsAcked(t *testing.T) {
	r := check(t, staleTrace(CmdHash("k0", "0.1"))...)
	if got := violsWith(r, eClass); len(got) != 0 {
		t.Fatalf("n2 holds the acked command at 5: want no %q, got %q", eClass, got)
	}
}
