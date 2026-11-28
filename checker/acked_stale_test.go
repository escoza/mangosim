package checker

import (
	"strings"
	"testing"
)

// Regression tests for the "acked write lost" false positive found by the bug
// hunt at 634f089, with a negative test that the true violation is still caught.

// ackedDumps is a 3-node final state after k0=0.1 was acked at index 5
// (term 3): n0 and n1 hold it and committed it, n2 is a deposed term-2 leader
// that still holds its own, never committed, entry at 5 with commit n2Commit.
func ackedDumps(n2Commit string) []string {
	h := CmdHash("k0", "0.1")
	return []string{
		line(1.0, "n3.0", "H inv 1 0 put k0 0.1 n0"),
		line(1.02, "n0.0", "APPLY 5 3 "+h),
		line(1.03, "n3.0", "H ok 1 5"),
		line(1.04, "n1.0", "APPLY 5 3 "+h),
		line(19, "n0.0", "DUMP first=4 last=5 commit=5 applied=5 snap=0 term=3 state=Leader"),
		line(19, "n0.0", "LOG 4 2 0 aaaa"),
		line(19, "n0.0", "LOG 5 3 0 "+h),
		line(19, "n0.0", "FSM x"),
		line(19, "n1.0", "DUMP first=4 last=5 commit=5 applied=5 snap=0 term=3 state=Follower"),
		line(19, "n1.0", "LOG 4 2 0 aaaa"),
		line(19, "n1.0", "LOG 5 3 0 "+h),
		line(19, "n1.0", "FSM x"),
		line(19, "n2.0", "DUMP first=4 last=5 commit="+n2Commit+" applied=4 snap=0 term=2 state=Leader"),
		line(19, "n2.0", "LOG 4 2 0 aaaa"),
		line(19, "n2.0", "LOG 5 2 0 dddd"),
		line(19, "n2.0", "FSM x"),
	}
}

func violsWith(r *Report, prefix string) []string {
	var out []string
	for _, v := range r.Violations {
		if strings.HasPrefix(v.Text(), prefix) {
			out = append(out, v.Text())
		}
	}
	return out
}

// A lagging node's stale entry past its commit index, at the index of an
// acked write, is legal Raft state (the leader has not overwritten it yet),
// not a lost acked write.
func TestAckedWriteStaleUncommittedEntry(t *testing.T) {
	r := check(t, ackedDumps("4")...)
	if !r.OK() {
		t.Fatalf("stale uncommitted entry flagged: %q", Texts(r.Violations))
	}
}

// An acked write missing from a node's committed prefix is still caught,
// including at the boundary (commit == the acked index).
func TestAckedWriteLostFromCommittedPrefix(t *testing.T) {
	for _, commit := range []string{"5", "6"} {
		r := check(t, ackedDumps(commit)...)
		got := violsWith(r, "acked write lost")
		if len(got) != 1 || got[0] != "acked write lost: k0=0.1 at index 5, final log of n2 has (t2,dddd)" {
			t.Errorf("commit=%s: want the acked write lost on n2, got %q", commit, Texts(r.Violations))
		}
	}
}
