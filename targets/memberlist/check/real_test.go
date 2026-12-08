package check

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/checker"
)

// --- recorded traces (testdata/, MEMBERLIST_RECORD=1 in the adapter) ---

func TestRealClean(t *testing.T) {
	r := Check(load(t, "clean-seed1-faults0.txt.gz"), Config{Servers: 5})
	wantClean(t, r)
	if s := r.Stats; s.Ops() == 0 || s.Live != 4 || s.Leavers != 1 || s.Failed != 0 {
		t.Fatalf("stats: %s", r.Summary())
	}
	// planted: node1 still lists the leaver at the end
	tr := bytes.Replace(load(t, "clean-seed1-faults0.txt.gz"), []byte("59.821507817 n1.0  | MEMBERS node0,node1,node2,node3\n"),
		[]byte("59.821507817 n1.0  | MEMBERS node0,node1,node2,node3,node4\n"), 1)
	r = Check(tr, Config{Servers: 5})
	wantClass(t, r, "resurrection")
	wantClass(t, r, "convergence")
}

func TestRealNoSuspect(t *testing.T) {
	r := Check(load(t, "nosuspect-seed1-faults0.txt.gz"), Config{Servers: 5})
	wantClass(t, r, "false-death")
	if r.Stats.Faults != 0 {
		t.Fatalf("faults %d on a fault-free arm", r.Stats.Faults)
	}
}

// Seed 28: node4's suspicion of node3, started just before node4 left, fires
// 24 s after node4's Shutdown. Not a death the cluster saw.
func TestRealAfterLeave(t *testing.T) {
	r := Check(load(t, "afterleave-seed28-faults4.txt.gz"), Config{Servers: 5})
	wantClean(t, r)
	if r.Stats.AfterLeave != 1 || r.Stats.Failed != 1 {
		t.Fatalf("stats: %s", r.Summary())
	}
}

// Seed 41: node3 is partitioned while node4 leaves, so it keeps node4 until
// its own suspicion of node4 runs out (no confirmations: the others have
// node4 as left), ~31 s after the heal. Inside memberlist's repair bound
// (33 s), so clean; a 10 s settle window calls it a convergence failure.
func TestRealMissedLeave(t *testing.T) {
	tr := load(t, "missedleave-seed41-faults4.txt.gz")
	r := Check(tr, Config{Servers: 5})
	wantClean(t, r)
	if r.Stats.Excused != 2 {
		t.Fatalf("stats: %s", r.Summary())
	}
	wantClass(t, Check(tr, Config{Servers: 5, Settle: 10 * time.Second}), "convergence")
}

// Seed 101462 (sweep chunk 4, 1 violation in 3000): node4's leave falls inside
// n0's partition, so restarted n0.1 never hears it. The push/pull that would
// carry the leave is past every peer's GossipToTheDeadTime (30 s after the
// leave), and n0.1's synchronous probe loop is blocked several seconds per
// failing probe (awareness backs its interval off towards 8 s), so its
// suspicion of node4 is armed after the heal and fires at
// 46.850507839 s = 35.099 s after the heal (partition [3 4] ends at
// 11.751932206 s; the clock step at 10.850507839 s is instantaneous,
// host/faults.go:128-150): past the old n x probe + max
// suspicion model (33 s, a false convergence violation) but inside the
// blocked-slot bound. memberlist converged exactly per its own timers.
func TestRealMissedLeaveBlockedProbe(t *testing.T) {
	tr := load(t, "missedleave-seed101462-faults4.txt.gz")
	r := Check(tr, Config{Servers: 5})
	wantClean(t, r)
	// (5-1-1) x 1 s + 1 x max(8x1 s, 500 ms) + 24 s suspicion + 2 s + 1 s = 38 s;
	// LastHeal = 11.751932206 s (partition [3 4] end; clock step at 10.85 s heals at once).
	if r.Stats.Settle != 38*time.Second || r.Stats.After != 49751932206*time.Nanosecond {
		t.Fatalf("stats: %s", r.Summary())
	}
	// The last 5-member line is 35.099 s after the heal: still past the old
	// 33 s bound (so this trace was a violation before the blocked-slot
	// term), inside the new one.
	last := 46850507839*time.Nanosecond - r.Stats.LastHeal
	if last <= 33*time.Second || last >= r.Stats.Settle {
		t.Fatalf("last 5-member line %v after the heal: want inside (33 s, %v)", last, r.Stats.Settle)
	}
	// Positive control: node4 still listed at the very end, well past the new
	// bound, is still a convergence violation.
	tr = bytes.Replace(tr, []byte("59.850507839 n0.1  | MEMBERS node0,node1,node2,node3\n"),
		[]byte("59.850507839 n0.1  | MEMBERS node0,node1,node2,node3,node4\n"), 1)
	wantClass(t, Check(tr, Config{Servers: 5}), "convergence")
}

// The settle window's edge on the recorded trace: a MEMBERS line that
// disagrees with the live set one nanosecond before After is not judged; the
// same line at After exactly is a convergence violation. (Re-listing node4
// after 46.85 s would arm the resurrection rule — n0.1 declared it dead
// itself at its final incarnation — so the disagreement here is a missing
// live member, which only convergence judges.)
func TestRealMissedLeaveBoundary(t *testing.T) {
	tr := load(t, "missedleave-seed101462-faults4.txt.gz")
	for _, tc := range []struct {
		at  string
		bad bool
	}{
		{"49.751932205", false}, // 1 ns before After: not judged
		{"49.751932206", true},  // exactly After (heal + 38 s): judged
	} {
		line := []byte(tc.at + " n0.1  | MEMBERS node0,node1,node2\n")
		r := Check(bytes.Replace(tr, []byte("49.850507839 n0.1  | MEMBERS node0,node1,node2,node3\n"), line, 1), Config{Servers: 5})
		if tc.bad {
			wantClass(t, r, "convergence")
		} else {
			wantClean(t, r)
		}
	}
}

// Review 790's probe on seed 41: n3 was cut off during node4's leave (node4
// left at incarnation 1) and declares node4 failed at 40 s, at incarnation 1.
// A re-admission or listing after that is a resurrection (memberlist refuses
// every alive at inc <= 1), and is flagged; the same failure at an older
// incarnation (0, planted) could be refuted, and is not.
func TestRealResurrectionMissedLeave(t *testing.T) {
	tr := load(t, "missedleave-seed41-faults4.txt.gz")
	for _, l := range []string{"\n8.444780859 n4.0  | EVENT leave node4 state=left inc=1\n", "\n40.000000000 n3.0  | EVENT leave node4 state=dead inc=1\n"} {
		if !bytes.Contains(tr, []byte(l)) {
			t.Fatalf("recorded seed 41 has no %q", l)
		}
	}
	probe := insertLine(t, insertLine(t, tr, "41.000000000 n3.0  | EVENT join node4"), "41.500000000 n3.0  | MEMBERS node0,node1,node2,node3,node4")
	r := Check(probe, Config{Servers: 5})
	v := strings.Join(checker.Texts(r.Violations), ";")
	if !strings.Contains(v, "resurrection: n3.0 re-admitted node4 at 41s") || r.Stats.Excused != 2 {
		t.Fatalf("probe: %s %v", r.Summary(), r.Violations)
	}
	old := bytes.Replace(probe, []byte(" n3.0  | EVENT leave node4 state=dead inc=1\n"), []byte(" n3.0  | EVENT leave node4 state=dead inc=0\n"), 1)
	wantClean(t, Check(old, Config{Servers: 5}))
}
