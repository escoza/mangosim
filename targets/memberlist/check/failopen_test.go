package check

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// --- fail-open regression tests (items 1-8) ---

// Item 1: a forward monotonic clock step on the dead node x alone must not
// excuse d's false death of x. In memberlist v0.7.0 x answers pings with no
// timer (net.go:565-596 handlePing) and refutes suspicions at once
// (state.go:1189-1192 suspectNode -> refute), while fireClock only brings x's
// own deadlines earlier (host/faults.go:128-150). A step on decider d still
// excuses d (from d's spawn through f.at), because it can fire d's probe or
// suspicion timer early.
func TestVictimClockStepNotExcused(t *testing.T) {
	t.Run("clock step on dead node", func(t *testing.T) {
		r := check(t, newTB().mark().sim("plan clock-step n2 at 15s mono+2s real+0s"))
		wantClass(t, r, "false-death")
	})
	t.Run("control: no step", func(t *testing.T) {
		r := check(t, newTB().mark())
		wantClass(t, r, "false-death")
	})
	t.Run("decider clock step at decision excuses", func(t *testing.T) {
		r := check(t, newTB().mark().sim("plan clock-step n0 at 20s mono+2s real+0s"))
		wantClean(t, r)
		if r.Stats.Excused != 1 {
			t.Fatalf("excused %d, want 1: %s", r.Stats.Excused, r.Summary())
		}
	})
	t.Run("decider clock step 1ns after decision does not excuse", func(t *testing.T) {
		r := check(t, newTB().mark().sim("plan clock-step n0 at 20000000001ns mono+2s real+0s"))
		wantClass(t, r, "false-death")
	})
	t.Run("decider clock step before decider process spawned does not excuse", func(t *testing.T) {
		b := newTB().sim("plan kill n0 at 9s restart 11s").
			host(9*time.Second, "n0.0", "exit 137").dropAt(59*time.Second, "n0.0").
			host(11*time.Second, "n0.1", "spawn").host(11*time.Second, "n0.1", "| "+cfgLine).
			host(59*time.Second, "n0.1", "| MEMBERS node0,node1,node2").
			sim("plan clock-step n0 at 10s mono+2s real+0s").
			host(30*time.Second, "n0.1", marking)
		wantClass(t, check(t, b), "false-death")
	})
}

// Item 2: an observer declaring the leaver dead at its final incarnation
// before LEAVE start still arms no-resurrection. In memberlist v0.7.0 the
// observer then holds node2 StateDead at inc=fin, ignores node2's later leave
// (state.go:1268-1271 deadNode: already DeadOrLeft), and refuses every alive
// at inc <= fin (state.go:1073). Because node2 left at inc=fin, it never
// refuted and never sent a newer incarnation.
func TestPreLeaveFinalDeadResurrection(t *testing.T) {
	preDead := func(deadAt time.Duration, leave string) *tb {
		return leaver().drop("n1.0  | EVENT leave node2 state=left").
			host(deadAt, "n1.0", "| "+leave).
			host(10300*time.Millisecond, "n1.0", "| EVENT join node2").
			host(30*time.Second, "n1.0", "| MEMBERS node0,node1,node2")
	}
	t.Run("dead at inc=fin 1s before LEAVE start", func(t *testing.T) {
		wantClass(t, check(t, preDead(9*time.Second, "EVENT leave node2 state=dead inc=2")), "resurrection")
	})
	t.Run("control: dead at inc=fin after LEAVE start", func(t *testing.T) {
		wantClass(t, check(t, preDead(10200*time.Millisecond, "EVENT leave node2 state=dead inc=2")), "resurrection")
	})
	t.Run("dead at older inc before LEAVE start is refutable", func(t *testing.T) {
		b := leaver().drop("n1.0  | EVENT leave node2 state=left").
			host(9*time.Second, "n1.0", "| EVENT leave node2 state=dead inc=1").
			host(9500*time.Millisecond, "n1.0", "| EVENT join node2").
			host(10500*time.Millisecond, "n1.0", "| EVENT leave node2 state=left inc=2")
		wantClean(t, check(t, b))
	})
	t.Run("re-admitted before LEAVE start within gossipToTheDeadTime", func(t *testing.T) {
		b := leaver().drop("n1.0  | EVENT leave node2 state=left").
			host(9*time.Second, "n1.0", "| EVENT leave node2 state=dead inc=2").
			host(9500*time.Millisecond, "n1.0", "| EVENT join node2")
		wantClass(t, check(t, b), "resurrection")
	})
	lateLeave := func(joinAt time.Duration, step string) *tb {
		b := newTB().drop("  | MEMBERS").
			host(time.Second, "n0.0", "| MEMBERS node0,node1,node2").
			host(time.Second, "n1.0", "| MEMBERS node0,node1,node2").
			host(time.Second, "n2.0", "| MEMBERS node0,node1,node2").
			host(5*time.Second, "n1.0", "| EVENT leave node2 state=dead inc=2").
			host(joinAt, "n1.0", "| EVENT join node2").
			host(45*time.Second, "n2.0", "| LEAVE start").
			host(45*time.Second, "n2.0", "| EVENT leave node2 state=left inc=2").
			host(45*time.Second, "n2.0", "| LEFT").
			host(45*time.Second, "n2.0", "| STAYOUT").
			host(45500*time.Millisecond, "n0.0", "| EVENT leave node2 state=left inc=2").
			host(45500*time.Millisecond, "n1.0", "| EVENT leave node2 state=left inc=2").
			host(89*time.Second, "n0.0", "| MEMBERS node0,node1").
			host(89*time.Second, "n1.0", "| MEMBERS node0,node1")
		if step != "" {
			b.sim(step)
		}
		return b
	}
	t.Run("reaped after gossipToTheDeadTime before late LEAVE start is clean", func(t *testing.T) {
		wantClean(t, Check(lateLeave(36*time.Second, "").bytesEnd(90*time.Second), Config{Servers: 3}))
	})
	// moveDeadNodes (util.go:116) keeps dead entries while
	// time.Since(StateChange) <= GossipToTheDeadTime (30s, config.go:324).
	t.Run("boundary: re-admitted at exactly 30s is resurrection", func(t *testing.T) {
		wantClass(t, Check(lateLeave(35*time.Second, "").bytesEnd(90*time.Second), Config{Servers: 3}), "resurrection")
	})
	t.Run("boundary: re-admitted at 30s+1ns is clean", func(t *testing.T) {
		wantClean(t, Check(lateLeave(35*time.Second+1, "").bytesEnd(90*time.Second), Config{Servers: 3}))
	})
	// Reaping uses time.Since(StateChange) (monotonic time on the observer,
	// util.go:116), so a forward monotonic clock step on n1 in (5s, joinAt]
	// advances the reap timer (host/faults.go:128-130).
	t.Run("reaped early via observer monotonic clock step (10s step, join at 26s)", func(t *testing.T) {
		wantClean(t, Check(lateLeave(26*time.Second, "plan clock-step n1 at 10s mono+10s real+0s").bytesEnd(90*time.Second), Config{Servers: 3}))
	})
	t.Run("boundary: observer monotonic clock step hits exactly 30s at 25s -> resurrection", func(t *testing.T) {
		wantClass(t, Check(lateLeave(25*time.Second, "plan clock-step n1 at 10s mono+10s real+0s").bytesEnd(90*time.Second), Config{Servers: 3}), "resurrection")
	})
	t.Run("boundary: observer monotonic clock step hits 30s+1ns at 25s+1ns -> clean", func(t *testing.T) {
		wantClean(t, Check(lateLeave(25*time.Second+1, "plan clock-step n1 at 10s mono+10s real+0s").bytesEnd(90*time.Second), Config{Servers: 3}))
	})
	t.Run("clock step at or before dead instant does not count toward reap", func(t *testing.T) {
		wantClass(t, Check(lateLeave(26*time.Second, "plan clock-step n1 at 5s mono+10s real+0s").bytesEnd(90*time.Second), Config{Servers: 3}), "resurrection")
	})
	t.Run("clock step at join instant counts toward reap", func(t *testing.T) {
		wantClean(t, Check(lateLeave(26*time.Second, "plan clock-step n1 at 26s mono+10s real+0s").bytesEnd(90*time.Second), Config{Servers: 3}))
	})
	t.Run("clock step after join instant does not count toward reap", func(t *testing.T) {
		wantClass(t, Check(lateLeave(26*time.Second, "plan clock-step n1 at 26000000001ns mono+10s real+0s").bytesEnd(90*time.Second), Config{Servers: 3}), "resurrection")
	})
	t.Run("clock step on another node does not count toward observer reap", func(t *testing.T) {
		wantClass(t, Check(lateLeave(26*time.Second, "plan clock-step n0 at 10s mono+10s real+0s").bytesEnd(90*time.Second), Config{Servers: 3}), "resurrection")
	})
}

// Item 3: accuserExcuse must not assume k was unclamped from CONFIG n= alone.
// memberlist v0.7.0 clamps k to 0 when estNumNodes()-2 < k (state.go:1210-1218),
// starting the timer at min instead of max (suspicion.go:72-76). Both a
// restarted decider born after f.at - maxSusp and a cluster whose live/unreaped
// server count fell below SuspicionMult can clamp k to 0.
//
// The item 3 tests are one per fixture family (Code of code R16: a function
// fits on two screens), in the order the rows had, each with its builder as a
// package-level helper right above it. The postReap60 family has three tests
// so that each stays under R16's 80-line aim: PostReap, PostReapDeciderClockStep
// and PostReapOneConfirmation, all under TestAccuserExcuseKClamp. They were one
// test, TestAccuserExcuseKClampLiveNodes, until review #1933 r1 asked for the
// split; every subtest name and expected class is unchanged.

// end80 and end100 are the trace ends of the item 3 fixtures, whose pinned
// decisions sit at 44s and at 60s; cfg4 is the 4-server CONFIG line.
const (
	end80  = 80 * time.Second
	end100 = 100 * time.Second
)

var cfg4 = strings.Replace(cfgLine, "n=3", "n=4", 1)

// restartedDecider builds the fixture of TestAccuserExcuseKClampRestartedDecider:
// n0 dies at 25s and is reborn as n0.1 at 26s, n3 is dead (killN3) or alive,
// n1's suspect line at 40s sits after an optional pause at 9s (paused) and an
// optional older line at 10s (oldLine), and n0.1 decides at 44s.
func restartedDecider(killN3, paused, oldLine bool) *tb {
	b := tbN(4)
	if killN3 {
		b.sim("plan kill n3 at 5s restart 0s").host(5*time.Second, "n3.0", "exit 137").dropAt(59*time.Second, "n3.0")
	}
	b.sim("plan kill n0 at 25s restart 26s").host(25*time.Second, "n0.0", "exit 137").dropAt(59*time.Second, "n0.0").
		host(26*time.Second, "n0.1", "spawn").host(26*time.Second, "n0.1", "| "+cfg4)
	live := []int{0, 1, 2}
	if !killN3 {
		live = []int{0, 1, 2, 3}
	}
	// The newborn decider joined its live peers, never its own node.
	b.joinsAt(26500*time.Millisecond, "n0.1", live[1:]...)
	b.listAt(59*time.Second, "n0.1", live...).listAt(59*time.Second, "n1.0", live...).listAt(59*time.Second, "n2.0", live...)
	if !killN3 {
		b.listAt(59*time.Second, "n3.0", live...)
	}
	if paused {
		b.sim("plan pause n1 at 9s for 1s")
	}
	if oldLine {
		b.host(10*time.Second, "n1.0", accSuspect)
	}
	b.host(40*time.Second, "n1.0", accSuspect)
	for _, w := range []string{"n0.1", "n1.0", "n2.0"} {
		b.listAt(79*time.Second, w, live...)
	}
	if !killN3 {
		b.listAt(79*time.Second, "n3.0", live...)
	}
	return b.host(44*time.Second, "n0.1", "| ML INFO Marking node2 as failed, suspect timeout reached (0 peer confirmations)")
}

// TestAccuserExcuseKClampRestartedDecider holds the restarted-decider rows of
// item 3: born at 26s, after f.at-maxSusp, n0.1 is not excused, whether n3 is
// dead or alive, in a 5-node cluster, and in the two controls.
func TestAccuserExcuseKClampRestartedDecider(t *testing.T) {
	t.Run("restarted decider with n3 dead: old faulted + healthy 4s before", func(t *testing.T) {
		r := Check(restartedDecider(true, true, true).bytesEnd(end80), Config{Servers: 4})
		wantClass(t, r, "false-death")
	})
	t.Run("restarted decider born after f.at-maxSusp even with n3 alive", func(t *testing.T) {
		r := Check(restartedDecider(false, true, true).bytesEnd(end80), Config{Servers: 4})
		wantClass(t, r, "false-death")
	})
	t.Run("restarted decider born after f.at-maxSusp in 5-node cluster (4 peers alive)", func(t *testing.T) {
		cfg5 := strings.Replace(cfgLine, "n=3", "n=5", 1)
		b := tbN(5)
		b.sim("plan kill n0 at 25s restart 26s").host(25*time.Second, "n0.0", "exit 137").dropAt(59*time.Second, "n0.0").
			host(26*time.Second, "n0.1", "spawn").host(26*time.Second, "n0.1", "| "+cfg5)
		b.joinsAt(26500*time.Millisecond, "n0.1", 1, 2, 3, 4)
		b.sim("plan pause n1 at 18s for 1s").host(19*time.Second, "n1.0", accSuspect)
		for _, w := range []string{"n0.1", "n1.0", "n2.0", "n3.0", "n4.0"} {
			b.listAt(59*time.Second, w, 0, 1, 2, 3, 4).listAt(79*time.Second, w, 0, 1, 2, 3, 4)
		}
		b.host(44*time.Second, "n0.1", "| ML INFO Marking node2 as failed, suspect timeout reached (0 peer confirmations)")
		wantClass(t, Check(b.bytesEnd(end80), Config{Servers: 5}), "false-death")
	})
	for _, c := range []struct {
		name            string
		paused, oldLine bool
	}{{"control: no pause", false, true}, {"control: no old line", true, false}} {
		t.Run(c.name, func(t *testing.T) {
			r := Check(restartedDecider(true, c.paused, c.oldLine).bytesEnd(end80), Config{Servers: 4})
			wantClass(t, r, "false-death")
		})
	}
}

// unreaped44 builds the fixture of TestAccuserExcuseKClampSuspicionCreation:
// n3 killed at killAt and not yet reaped, n1's suspect line at 19s inside a
// pause at 18s, an optional healthy suspect line at 40s (addHealthy), and n0
// decides at 44s.
// memberlist evaluates m.estNumNodes() when creating the suspicion
// (state.go:1210-1218), and keeps dead entries in numNodes until
// time.Since(StateChange) > GossipToTheDeadTime (30s, state.go:565-585,
// util.go:107-126, config.go:324).
//
// For c=0, f.at=44s (maxSusp=24s), suspicion creation is s = 20s: n3 killed
// at 5s or 10s-1ns has only been dead 15s or 10s+1ns at s=20s (not yet
// reaped), so estNumNodes==4, k=2 was NOT clamped, and the decision at 44s
// is excused. (Round-1 subtests "post-reap 35s" and "post-reap 30s+1ns"
// wrongly evaluated maxEstNodes at f.at-minBase=40s instead of s=20s and
// are re-pinned as excused here.)
func unreaped44(killAt time.Duration, addHealthy bool) *tb {
	b := tbN(4)
	b.sim(fmt.Sprintf("plan kill n3 at %v restart 0s", killAt)).
		host(killAt, "n3.0", "exit 137").dropAt(59*time.Second, "n3.0")
	b.sim("plan pause n1 at 18s for 1s").host(19*time.Second, "n1.0", accSuspect)
	if addHealthy {
		b.host(40*time.Second, "n1.0", accSuspect)
	}
	for _, w := range []string{"n0.0", "n1.0", "n2.0"} {
		b.listAt(59*time.Second, w, 0, 1, 2).listAt(79*time.Second, w, 0, 1, 2)
	}
	return b.host(44*time.Second, "n0.0", "| ML INFO Marking node2 as failed, suspect timeout reached (0 peer confirmations)")
}

// TestAccuserExcuseKClampSuspicionCreation holds the rows that evaluate k at
// the suspicion's creation, s=20s for f.at=44s, with n3 dead but not yet
// reaped: k is not clamped and the decision is excused.
func TestAccuserExcuseKClampSuspicionCreation(t *testing.T) {
	t.Run("k evaluated at suspicion creation s=20s (n3 dead 15s <= 30s): excused", func(t *testing.T) {
		for _, addHealthy := range []bool{false, true} {
			r := Check(unreaped44(5*time.Second, addHealthy).bytesEnd(end80), Config{Servers: 4})
			wantClean(t, r)
			if r.Stats.Excused != 1 {
				t.Fatalf("addHealthy=%v: excused %d, want 1: %s", addHealthy, r.Stats.Excused, r.Summary())
			}
		}
	})
	t.Run("k evaluated at suspicion creation s=20s (n3 dead 10s+1ns <= 30s): excused", func(t *testing.T) {
		r := Check(unreaped44(10*time.Second-1, false).bytesEnd(end80), Config{Servers: 4})
		wantClean(t, r)
		if r.Stats.Excused != 1 {
			t.Fatalf("excused %d, want 1: %s", r.Stats.Excused, r.Summary())
		}
	})
	t.Run("k evaluated at suspicion creation s=20s (n3 dead 10s <= 30s): excused", func(t *testing.T) {
		r := Check(unreaped44(10*time.Second, false).bytesEnd(end80), Config{Servers: 4})
		wantClean(t, r)
		if r.Stats.Excused != 1 {
			t.Fatalf("excused %d, want 1: %s", r.Stats.Excused, r.Summary())
		}
	})
}

// postReap60 builds the post-reap fixture (f.at=60s) shared by the three
// TestAccuserExcuseKClampPostReap tests below: n3 killed at killAt, the
// decider's EVENT leave for node3 at markAt (none when negative), n1's suspect
// line at 35s, an optional sim plan line (step), and n0 decides at 60s with
// conf confirmations.
// True post-reap without decider restart: f.at=60s (maxSusp=24s), so
// suspicion creation for c=0 is s = 36s (and for c=1 is [36s, 48.619s]).
// memberlist starts the 30 s GossipToTheDeadTime reap clock at
// StateChange, set when the decider itself marks the node dead or left in
// deadNode (state.go:1296-1306 -> EVENT leave nodeJ state=dead|left,
// guest/main.go:199, 206; moveDeadNodes util.go:111, 116). Without a
// decider EVENT leave line, node3 stays counted to avoid false positives.
func postReap60(killAt, markAt time.Duration, conf string, step string) *tb {
	b := tbN(4)
	b.sim(fmt.Sprintf("plan kill n3 at %v restart 0s", killAt)).
		host(killAt, "n3.0", "exit 137").dropAt(59*time.Second, "n3.0")
	if markAt >= 0 {
		b.host(markAt, "n0.0", "| EVENT leave node3 state=dead inc=0")
	}
	b.sim("plan pause n1 at 34s for 1s").host(35*time.Second, "n1.0", accSuspect)
	if step != "" {
		b.sim(step)
	}
	for _, w := range []string{"n0.0", "n1.0", "n2.0"} {
		b.listAt(59*time.Second, w, 0, 1, 2).listAt(99*time.Second, w, 0, 1, 2)
	}
	return b.host(60*time.Second, "n0.0", "| ML INFO Marking node2 as failed, suspect timeout reached ("+conf+" peer confirmations)")
}

// TestAccuserExcuseKClampPostReap holds the rows without a decider restart
// (f.at=60s, suspicion created at s=36s) that pin where n3's reap clock
// starts, the decider's own EVENT leave line, and the 30s boundary on either
// side of it.
func TestAccuserExcuseKClampPostReap(t *testing.T) {
	// Round-2 review probe (TestReviewProbeR2StateChange shape): n3 killed at
	// 5s, n0 marks node3 dead at 10s or 20s (with and without n0's own Marking
	// line). At s=36s, time.Since(StateChange) is 26s or 16s <= 30s, so node3
	// is still counted in n0's nodeMap, estNumNodes==4, k=2 is not clamped,
	// and memberlist decides at 60s -> excused in all 4 cases.
	t.Run("reap clock starts at decider dead-mark not process exit (probe r2): excused", func(t *testing.T) {
		for _, markAt := range []time.Duration{10 * time.Second, 20 * time.Second} {
			for _, withMarking := range []bool{false, true} {
				b := postReap60(5*time.Second, markAt, "0", "")
				wantExcused := 1
				if withMarking {
					b.host(markAt, "n0.0", "| ML INFO Marking node3 as failed, suspect timeout reached (2 peer confirmations)")
					wantExcused = 2
				}
				r := Check(b.bytesEnd(end100), Config{Servers: 4})
				wantClean(t, r)
				if r.Stats.Excused != wantExcused {
					t.Fatalf("markAt=%v withMarking=%v: excused %d, want %d: %s", markAt, withMarking, r.Stats.Excused, wantExcused, r.Summary())
				}
			}
		}
	})
	// If the decider never logged EVENT leave for node3 (even if another peer
	// did), node3 is not DeadOrLeft on the decider (util.go:111) and must stay
	// counted so we never report a false positive.
	t.Run("no decider dead-mark keeps n3 counted (even with peer dead-mark): excused", func(t *testing.T) {
		for _, peerMark := range []bool{false, true} {
			b := postReap60(5*time.Second, -1, "0", "")
			if peerMark {
				b.host(5*time.Second, "n1.0", "| EVENT leave node3 state=dead inc=0")
			}
			r := Check(b.bytesEnd(end100), Config{Servers: 4})
			wantClean(t, r)
			if r.Stats.Excused != 1 {
				t.Fatalf("peerMark=%v: excused %d, want 1: %s", peerMark, r.Stats.Excused, r.Summary())
			}
		}
	})

	t.Run("post-reap without restart at s=36s (n0 dead-mark 31s > 30s)", func(t *testing.T) {
		r := Check(postReap60(1*time.Second, 5*time.Second, "0", "").bytesEnd(end100), Config{Servers: 4})
		wantClass(t, r, "false-death")
	})
	t.Run("post-reap boundary at s=36s (n0 dead-mark at 6s-1ns -> 30s+1ns > 30s)", func(t *testing.T) {
		r := Check(postReap60(1*time.Second, 6*time.Second-1, "0", "").bytesEnd(end100), Config{Servers: 4})
		wantClass(t, r, "false-death")
	})
	t.Run("unreaped boundary at s=36s (n0 dead-mark at 6s -> 30s == GossipToTheDeadTime): excused", func(t *testing.T) {
		r := Check(postReap60(1*time.Second, 6*time.Second, "0", "").bytesEnd(end100), Config{Servers: 4})
		wantClean(t, r)
		if r.Stats.Excused != 1 {
			t.Fatalf("excused %d, want 1: %s", r.Stats.Excused, r.Summary())
		}
	})
	t.Run("unreaped boundary at s=36s (n0 dead-mark at 6s+1ns -> 30s-1ns < GossipToTheDeadTime): excused", func(t *testing.T) {
		r := Check(postReap60(1*time.Second, 6*time.Second+1, "0", "").bytesEnd(end100), Config{Servers: 4})
		wantClean(t, r)
		if r.Stats.Excused != 1 {
			t.Fatalf("excused %d, want 1: %s", r.Stats.Excused, r.Summary())
		}
	})
}

// TestAccuserExcuseKClampPostReapDeciderClockStep holds the four post-reap
// rows with a monotonic clock step on decider n0: it moves n3's reap window
// only when it lands strictly after n0's dead-mark.
func TestAccuserExcuseKClampPostReapDeciderClockStep(t *testing.T) {
	// Monotonic clock steps on decider n0 before f.at-w (33s) affect n3's reap
	// window only when they occur strictly after n0's dead-mark (10s).
	t.Run("decider clock step before dead-mark does not shrink n3 reap window", func(t *testing.T) {
		r := Check(postReap60(5*time.Second, 10*time.Second, "0", "plan clock-step n0 at 5s mono+10s real+0s").bytesEnd(end100), Config{Servers: 4})
		wantClean(t, r)
		if r.Stats.Excused != 1 {
			t.Fatalf("excused %d, want 1: %s", r.Stats.Excused, r.Summary())
		}
	})
	t.Run("decider clock step at dead-mark instant does not shrink n3 reap window", func(t *testing.T) {
		r := Check(postReap60(5*time.Second, 10*time.Second, "0", "plan clock-step n0 at 10s mono+10s real+0s").bytesEnd(end100), Config{Servers: 4})
		wantClean(t, r)
		if r.Stats.Excused != 1 {
			t.Fatalf("excused %d, want 1: %s", r.Stats.Excused, r.Summary())
		}
	})
	t.Run("decider clock step after dead-mark pushes elapsed over 30s (26s+5s > 30s)", func(t *testing.T) {
		r := Check(postReap60(5*time.Second, 10*time.Second, "0", "plan clock-step n0 at 15s mono+5s real+0s").bytesEnd(end100), Config{Servers: 4})
		wantClass(t, r, "false-death")
	})
	t.Run("decider clock step after dead-mark hits exactly 30s (26s+4s == 30s): excused", func(t *testing.T) {
		r := Check(postReap60(5*time.Second, 10*time.Second, "0", "plan clock-step n0 at 15s mono+4s real+0s").bytesEnd(end100), Config{Servers: 4})
		wantClean(t, r)
		if r.Stats.Excused != 1 {
			t.Fatalf("excused %d, want 1: %s", r.Stats.Excused, r.Summary())
		}
	})
}

// TestAccuserExcuseKClampPostReapOneConfirmation holds the two c=1 rows: with
// one confirmation the suspicion's creation lies in [36s, 48.619s], and n3
// counts while it is unreaped at that window's start.
func TestAccuserExcuseKClampPostReapOneConfirmation(t *testing.T) {
	// For c=1 at f.at=60s, suspicion creation lies in [start=36s, initTo=48.619s]:
	// n3 marked dead by n0 at 10s is still unreaped at start=36s (26s <= 30s)
	// even though it would be reaped by initTo=48.619s (38.619s > 30s), so c=1
	// is excused; marked dead by n0 at 5s is reaped before start (31s > 30s).
	t.Run("c=1 suspicion creation window [36s, 48.619s]: unreaped at start -> excused", func(t *testing.T) {
		r := Check(postReap60(5*time.Second, 10*time.Second, "1", "").bytesEnd(end100), Config{Servers: 4})
		wantClean(t, r)
		if r.Stats.Excused != 1 {
			t.Fatalf("excused %d, want 1: %s", r.Stats.Excused, r.Summary())
		}
	})
	t.Run("c=1 suspicion creation window [36s, 48.619s]: reaped before start -> false-death", func(t *testing.T) {
		r := Check(postReap60(1*time.Second, 5*time.Second, "1", "").bytesEnd(end100), Config{Servers: 4})
		wantClass(t, r, "false-death")
	})
}

// leaveReap60 builds the fixture of TestAccuserExcuseKClampGracefulLeave: n3
// leaves at 2s, the decider's EVENT leave node3 state=left at markAt (none
// when negative), n1's suspect line at 35s, and n0 decides at 60s.
// Graceful leave (state=left): moveDeadNodes reaps StateLeft entries after
// GossipToTheDeadTime from the decider's own EVENT leave ... state=left.
func leaveReap60(markAt time.Duration) *tb {
	b := tbN(4)
	b.host(2*time.Second, "n3.0", "| LEAVE start").
		host(2*time.Second, "n3.0", "| EVENT leave node3 state=left inc=1").
		host(2*time.Second, "n3.0", "| LEFT").
		host(2*time.Second, "n3.0", "| STAYOUT").
		dropAt(59*time.Second, "n3.0")
	if markAt >= 0 {
		b.host(markAt, "n0.0", "| EVENT leave node3 state=left inc=1")
	}
	b.sim("plan pause n1 at 34s for 1s").host(35*time.Second, "n1.0", accSuspect)
	for _, w := range []string{"n0.0", "n1.0", "n2.0"} {
		b.listAt(59*time.Second, w, 0, 1, 2).listAt(99*time.Second, w, 0, 1, 2)
	}
	return b.host(60*time.Second, "n0.0", "| ML INFO Marking node2 as failed, suspect timeout reached (0 peer confirmations)")
}

// TestAccuserExcuseKClampGracefulLeave holds the rows where node3 left
// gracefully (state=left): it is reaped 30s after the decider's own EVENT
// leave line, and stays counted while the decider logged none.
func TestAccuserExcuseKClampGracefulLeave(t *testing.T) {
	t.Run("graceful leave state=left reaped on decider (31s > 30s) -> false-death", func(t *testing.T) {
		wantClass(t, Check(leaveReap60(5*time.Second).bytesEnd(end100), Config{Servers: 4}), "false-death")
	})
	t.Run("graceful leave state=left unreaped on decider (26s <= 30s) -> excused", func(t *testing.T) {
		r := Check(leaveReap60(10*time.Second).bytesEnd(end100), Config{Servers: 4})
		wantClean(t, r)
		if r.Stats.Excused != 1 {
			t.Fatalf("excused %d, want 1: %s", r.Stats.Excused, r.Summary())
		}
	})
	t.Run("graceful leave with no decider EVENT leave stays counted -> excused", func(t *testing.T) {
		r := Check(leaveReap60(-1).bytesEnd(end100), Config{Servers: 4})
		wantClean(t, r)
		if r.Stats.Excused != 1 {
			t.Fatalf("excused %d, want 1: %s", r.Stats.Excused, r.Summary())
		}
	})
}

// rejoin60 builds the fixture of TestAccuserExcuseKClampRejoin: n3 dies at 1s and
// is reborn as n3.1 at restartAt, the decider marks node3 dead at 5s and logs
// EVENT join node3 at joinAt, n1's suspect line at 35s, and n0 decides at 60s.
// A later EVENT join on the decider at or before to clears an earlier EVENT
// leave (re-admitted before suspicion creation); an EVENT join after to does
// not.
func rejoin60(restartAt, joinAt time.Duration) *tb {
	b := tbN(4)
	b.sim(fmt.Sprintf("plan kill n3 at 1s restart %v", restartAt)).
		host(1*time.Second, "n3.0", "exit 137").dropAt(59*time.Second, "n3.0").
		host(restartAt, "n3.1", "spawn").host(restartAt, "n3.1", "| "+cfg4).
		host(5*time.Second, "n0.0", "| EVENT leave node3 state=dead inc=0").
		host(joinAt, "n0.0", "| EVENT join node3").
		sim("plan pause n1 at 34s for 1s").host(35*time.Second, "n1.0", accSuspect)
	for _, w := range []string{"n0.0", "n1.0", "n2.0", "n3.1"} {
		b.listAt(99*time.Second, w, 0, 1, 2, 3)
	}
	return b.host(60*time.Second, "n0.0", "| ML INFO Marking node2 as failed, suspect timeout reached (0 peer confirmations)")
}

// TestAccuserExcuseKClampRejoin holds the rows where a later EVENT join on the
// decider clears an earlier dead-mark at or before to, and not after it.
func TestAccuserExcuseKClampRejoin(t *testing.T) {
	t.Run("later EVENT join before to clears earlier decider dead-mark -> excused", func(t *testing.T) {
		r := Check(rejoin60(20*time.Second, 21*time.Second).bytesEnd(end100), Config{Servers: 4})
		wantClean(t, r)
		if r.Stats.Excused != 1 {
			t.Fatalf("excused %d, want 1: %s", r.Stats.Excused, r.Summary())
		}
	})
	t.Run("later EVENT join at exact to (36s) clears earlier decider dead-mark -> excused", func(t *testing.T) {
		r := Check(rejoin60(20*time.Second, 36*time.Second).bytesEnd(end100), Config{Servers: 4})
		wantClean(t, r)
		if r.Stats.Excused != 1 {
			t.Fatalf("excused %d, want 1: %s", r.Stats.Excused, r.Summary())
		}
	})
	t.Run("later EVENT join after to (36s+1ns) does not clear earlier dead-mark -> false-death", func(t *testing.T) {
		r := Check(rejoin60(36*time.Second+1, 36*time.Second+1).bytesEnd(end100), Config{Servers: 4})
		wantClass(t, r, "false-death")
	})
}

// lateSpawn60 builds the fixture of TestAccuserExcuseKClampLateSpawn: n3.0's only
// process spawns at spawnAt and joins 100ms later, n1's suspect line at 35s,
// and n0 decides at 60s.
// N6 filter: a server whose only process spawns strictly after to (36s)
// never ran memberlist by suspicion creation and cannot be counted; one
// spawning at exactly to (36s) can.
func lateSpawn60(spawnAt time.Duration) *tb {
	b := tbN(4).drop("n3.0  ")
	b.host(spawnAt, "n3.0", "spawn").host(spawnAt, "n3.0", "| "+cfg4).
		host(spawnAt+100*time.Millisecond, "n3.0", "| JOIN peers=3 ok=3 err=-").
		sim("plan pause n1 at 34s for 1s").host(35*time.Second, "n1.0", accSuspect)
	for _, w := range []string{"n0.0", "n1.0", "n2.0"} {
		b.listAt(time.Second, w, 0, 1, 2).listAt(59*time.Second, w, 0, 1, 2, 3).listAt(99*time.Second, w, 0, 1, 2, 3)
	}
	b.listAt(59*time.Second, "n3.0", 0, 1, 2, 3).listAt(99*time.Second, "n3.0", 0, 1, 2, 3)
	return b.host(60*time.Second, "n0.0", "| ML INFO Marking node2 as failed, suspect timeout reached (0 peer confirmations)")
}

// TestAccuserExcuseKClampLateSpawn holds the N6 rows: a server whose only
// process spawns strictly after to is not counted, and one spawning at exactly
// to is.
func TestAccuserExcuseKClampLateSpawn(t *testing.T) {
	t.Run("server spawning after to (36s+1ns) is not counted (kills N6) -> false-death", func(t *testing.T) {
		wantClass(t, Check(lateSpawn60(36*time.Second+1).bytesEnd(end100), Config{Servers: 4}), "false-death")
	})
	t.Run("server spawning at exact to (36s) is counted -> excused", func(t *testing.T) {
		r := Check(lateSpawn60(36*time.Second).bytesEnd(end100), Config{Servers: 4})
		wantClean(t, r)
		if r.Stats.Excused != 1 {
			t.Fatalf("excused %d, want 1: %s", r.Stats.Excused, r.Summary())
		}
	})
}

// deadBeforeDecider60 builds the fixture of TestAccuserExcuseKClampDeadBeforeDecider:
// n3 dies at n3End, n0 dies at 9s and is reborn as n0.1 at 10s, which joins
// nodes 1 and 2 (and, with joinN3, logs EVENT join node3), n1's suspect line
// at 35s, and n0.1 decides at 60s.
// N5 filter: a server that ended before the decider process spawned is not
// counted unless the decider explicitly logged EVENT join for it (a peer
// that has not yet marked it dead can push-pull it as StateAlive to a
// newborn decider, state.go:1314-1323, which always emits NotifyJoin).
//
// The join is read per node (check.go, maxEstNodes):
//
//	if q.start > to || (end < p.start && !joined[q.node]) {
//
// n0.1 push-pulled node1 and node2 at its JOIN (joinsAt), as a real newborn
// decider always does for its live peers, so its joined set is not empty
// when joinN3 is false: node3 is then skipped because n0.1 never joined
// node3, not because it joined nothing. Read as `len(joined) == 0`, the
// filter would count node3 too, leave k=2 unclamped (estNumNodes()==4) and
// excuse the late decision (review #1907 round 3, mutant X3).
func deadBeforeDecider60(n3End time.Duration, joinN3 bool) *tb {
	b := tbN(4)
	b.sim(fmt.Sprintf("plan kill n3 at %v restart 0s", n3End)).
		host(n3End, "n3.0", "exit 137").dropAt(59*time.Second, "n3.0").
		sim("plan kill n0 at 9s restart 10s").
		host(9*time.Second, "n0.0", "exit 137").dropAt(59*time.Second, "n0.0").
		host(10*time.Second, "n0.1", "spawn").host(10*time.Second, "n0.1", "| "+cfg4)
	b.joinsAt(10500*time.Millisecond, "n0.1", 1, 2)
	if joinN3 {
		b.host(10500*time.Millisecond, "n0.1", "| EVENT join node3")
	}
	b.sim("plan pause n1 at 34s for 1s").host(35*time.Second, "n1.0", accSuspect)
	for _, w := range []string{"n0.1", "n1.0", "n2.0"} {
		b.listAt(59*time.Second, w, 0, 1, 2).listAt(99*time.Second, w, 0, 1, 2)
	}
	return b.host(60*time.Second, "n0.1", "| ML INFO Marking node2 as failed, suspect timeout reached (0 peer confirmations)")
}

// TestAccuserExcuseKClampDeadBeforeDecider holds the 4-node N5 rows: the join
// is read per node, so a server that ended before the decider spawned counts
// only when the decider itself logged EVENT join for it.
func TestAccuserExcuseKClampDeadBeforeDecider(t *testing.T) {
	t.Run("server killed before decider born without EVENT join is not counted (kills N5) -> false-death", func(t *testing.T) {
		wantClass(t, Check(deadBeforeDecider60(5*time.Second, false).bytesEnd(end100), Config{Servers: 4}), "false-death")
	})
	t.Run("server killed before decider born WITH decider EVENT join (push-pull relay) -> excused", func(t *testing.T) {
		r := Check(deadBeforeDecider60(5*time.Second, true).bytesEnd(end100), Config{Servers: 4})
		wantClean(t, r)
		if r.Stats.Excused != 1 {
			t.Fatalf("excused %d, want 1: %s", r.Stats.Excused, r.Summary())
		}
	})
	t.Run("server exiting at exact decider spawn (10s) overlaps decider -> excused", func(t *testing.T) {
		r := Check(deadBeforeDecider60(10*time.Second, false).bytesEnd(end100), Config{Servers: 4})
		wantClean(t, r)
		if r.Stats.Excused != 1 {
			t.Fatalf("excused %d, want 1: %s", r.Stats.Excused, r.Summary())
		}
	})
	t.Run("server shut down (LEFT) before decider born without EVENT join is not counted -> false-death", func(t *testing.T) {
		b := tbN(4)
		b.host(4*time.Second, "n3.0", "| LEAVE start").
			host(4*time.Second, "n3.0", "| EVENT leave node3 state=left inc=1").
			host(5*time.Second, "n3.0", "| LEFT").
			host(5*time.Second, "n3.0", "| STAYOUT").dropAt(59*time.Second, "n3.0").
			sim("plan kill n0 at 9s restart 10s").
			host(9*time.Second, "n0.0", "exit 137").dropAt(59*time.Second, "n0.0").
			host(10*time.Second, "n0.1", "spawn").host(10*time.Second, "n0.1", "| "+cfg4).
			joinsAt(10500*time.Millisecond, "n0.1", 1, 2).
			sim("plan pause n1 at 34s for 1s").host(35*time.Second, "n1.0", accSuspect)
		for _, w := range []string{"n0.1", "n1.0", "n2.0"} {
			b.listAt(59*time.Second, w, 0, 1, 2).listAt(99*time.Second, w, 0, 1, 2)
		}
		b.host(60*time.Second, "n0.1", "| ML INFO Marking node2 as failed, suspect timeout reached (0 peer confirmations)")
		wantClass(t, Check(b.bytesEnd(end100), Config{Servers: 4}), "false-death")
	})
}

// deadBeforeDecider60x5 builds the 5-node fixture of
// TestAccuserExcuseKClampJoinReadFiveNodes at suspicion_mult=mult: node3 dies
// at 5s and so does node4 (killN4), n0 is reborn as n0.1 at 10s and joins the
// given nodes, n1's suspect line sits 1s before the suspicion start, and n0.1
// decides at 60s.
// 5-node variants (review #1923 round 1, class A). The 4-node reads above
// are joined = {1,2} against {1,2,3}, so a decider-wide predicate on the
// set's size in place of the per-node read — `len(joined) == 0`,
// `len(joined) < n-1` or `len(joined) < 3` — passes both. The line pinned:
//
//	if q.start > to || (end < p.start && !joined[q.node]) {
//
// A newborn decider joins its three live peers node1, node2 and node4 and
// never dead node3: joined = {1,2,4}, size 3 with node3 still absent.
//   - suspicion_mult=5 (accuserExcuse refuses below maxEstNodes 5): node3
//     counted makes 5 and excuses the decision, not counted makes 4 and
//     reports it. Read as `len(joined) < 3`, size 3 counts node3.
//   - suspicion_mult=4 (refuses below 4): a second server dead before the
//     decider, node4, that the decider joined by push-pull relay must count
//     (4, excused) while node3, never joined, must not. Read as
//     `len(joined) < n-1` (3 < 4) both are skipped (3, false-death): no
//     predicate on the set's size alone skips node3 and counts node4 of
//     one and the same set.
//
// With no confirmation the decider's timer started at f.at - maxSuspicion
// (6 * suspicion_mult here: log10 5 < 1), so the accuser's suspect line
// sits 1 s before that start, its failed probe inside n1's pause.
func deadBeforeDecider60x5(mult int, killN4 bool, joins ...int) *tb {
	cfg := strings.Replace(cfgLine, "n=3", "n=5", 1)
	cfg = strings.Replace(cfg, "suspicion_mult=4", fmt.Sprintf("suspicion_mult=%d", mult), 1)
	start := 60*time.Second - time.Duration(6*mult)*time.Second
	b := tbN(5).drop("| CONFIG ")
	for _, w := range []string{"n0.0", "n1.0", "n2.0", "n3.0", "n4.0"} {
		b.host(0, w, "| "+cfg)
	}
	b.sim("plan kill n3 at 5s restart 0s").
		host(5*time.Second, "n3.0", "exit 137").dropAt(59*time.Second, "n3.0")
	if killN4 {
		b.sim("plan kill n4 at 5s restart 0s").
			host(5*time.Second, "n4.0", "exit 137").dropAt(59*time.Second, "n4.0")
	}
	b.sim("plan kill n0 at 9s restart 10s").
		host(9*time.Second, "n0.0", "exit 137").dropAt(59*time.Second, "n0.0").
		host(10*time.Second, "n0.1", "spawn").host(10*time.Second, "n0.1", "| "+cfg)
	b.joinsAt(10500*time.Millisecond, "n0.1", joins...)
	b.sim(fmt.Sprintf("plan pause n1 at %v for 1s", start-2*time.Second)).
		host(start-time.Second, "n1.0", accSuspect)
	live := []int{0, 1, 2}
	writers := []string{"n0.1", "n1.0", "n2.0"}
	if !killN4 {
		live = append(live, 4)
		writers = append(writers, "n4.0")
	}
	for _, w := range writers {
		b.listAt(59*time.Second, w, live...).listAt(99*time.Second, w, live...)
	}
	return b.host(60*time.Second, "n0.1", "| ML INFO Marking node2 as failed, suspect timeout reached (0 peer confirmations)")
}

// TestAccuserExcuseKClampJoinReadFiveNodes holds the 5-node rows of #1933
// (review #1923 round 1, class A) that pin the per-node join read against the
// predicates on the joined set's size.
func TestAccuserExcuseKClampJoinReadFiveNodes(t *testing.T) {
	t.Run("5 nodes, suspicion_mult=5: dead node3 not joined beside live 1, 2, 4 is not counted (4 < 5) -> false-death", func(t *testing.T) {
		wantClass(t, Check(deadBeforeDecider60x5(5, false, 1, 2, 4).bytesEnd(end100), Config{Servers: 5}), "false-death")
	})
	t.Run("5 nodes, suspicion_mult=5: dead node3 joined by the decider (push-pull relay) is counted (5) -> excused", func(t *testing.T) {
		r := Check(deadBeforeDecider60x5(5, false, 1, 2, 4, 3).bytesEnd(end100), Config{Servers: 5})
		wantClean(t, r)
		if r.Stats.Excused != 1 {
			t.Fatalf("excused %d, want 1: %s", r.Stats.Excused, r.Summary())
		}
	})
	t.Run("5 nodes, suspicion_mult=4: dead node4 joined by the decider is counted, unjoined dead node3 is not (4) -> excused", func(t *testing.T) {
		r := Check(deadBeforeDecider60x5(4, true, 1, 2, 4).bytesEnd(end100), Config{Servers: 5})
		wantClean(t, r)
		if r.Stats.Excused != 1 {
			t.Fatalf("excused %d, want 1: %s", r.Stats.Excused, r.Summary())
		}
	})
	t.Run("5 nodes, suspicion_mult=4: dead node3 and node4, neither joined, are not counted (3 < 4) -> false-death", func(t *testing.T) {
		wantClass(t, Check(deadBeforeDecider60x5(4, true, 1, 2).bytesEnd(end100), Config{Servers: 5}), "false-death")
	})
}

// Items 4a and 4b: a restarted accuser (4a) and a leaving accuser between
// LEAVE start and LEFT (4b) are running normal probes and must not be excused
// by !running(a, probe). A newly spawned process has awareness 0 and fresh
// sockets (awareness.go:36, state.go:311); Leave() keeps listeners and probing
// active until Shutdown (memberlist.go:639-641, state.go:254-260). A Suspect
// line logged at or after LEFT cannot be gossiped (memberlist.go:744) and is
// ignored (neither explains nor blocks).
func TestAccuserRestartAndLeaveNotExcused(t *testing.T) {
	leaveTrace := func(leaveAt time.Duration) *tb {
		b := accBase("0")
		b.lines = append(b.lines,
			accSus(leaveAt, "n1.0", "| LEAVE start"), accLine(accFirst, "n1.0"),
			accSus(leaveAt+500*time.Millisecond, "n1.0", "| LEFT"))
		return b.dropAt(59*time.Second, "n1.0").listAt(59*time.Second, "n0.0", 0, 2).listAt(59*time.Second, "n2.0", 0, 2)
	}
	t.Run("4b: accuser line during Leave", func(t *testing.T) {
		wantClass(t, check(t, leaveTrace(accFirst-200*time.Millisecond)), "false-death")
	})
	t.Run("4b: healthy line during Leave still blocks earlier explained line", func(t *testing.T) {
		b := leaveTrace(accFirst - 200*time.Millisecond)
		b.lines = append(b.lines, accLine(accLo, "n1.0"), accPause(1, accLo-time.Second, time.Second))
		wantClass(t, check(t, b), "false-death")
	})
	t.Run("4b control: leave after line", func(t *testing.T) {
		wantClass(t, check(t, leaveTrace(accFirst+500*time.Millisecond)), "false-death")
	})
	t.Run("4b boundary: suspect line after LEFT neither excuses nor blocks", func(t *testing.T) {
		// Alone, a post-LEFT Suspect line does not excuse.
		b := accBase("0")
		b.lines = append(b.lines,
			accSus(accFirst-500*time.Millisecond, "n1.0", "| LEAVE start"),
			accSus(accFirst-100*time.Millisecond, "n1.0", "| LEFT"),
			accLine(accFirst, "n1.0"))
		b.dropAt(59*time.Second, "n1.0").listAt(59*time.Second, "n0.0", 0, 2).listAt(59*time.Second, "n2.0", 0, 2)
		wantClass(t, check(t, b), "false-death")
		// Alongside an explained line from before LEFT, the post-LEFT line does not block.
		b.lines = append(b.lines, accLine(accLo, "n1.0"), accPause(1, accLo-time.Second, time.Second))
		r := check(t, b)
		wantClean(t, r)
		if r.Stats.Excused != 1 {
			t.Fatalf("excused %d, want 1: %s", r.Stats.Excused, r.Summary())
		}
	})

	restartTrace := func(restart time.Duration) *tb {
		b := accBase("0")
		b.lines = append(b.lines, accJoin([]tline{accLine(accFirst, "n1.1")}, accKill(accFirst-3*time.Second, restart))...)
		return b.dropAt(59*time.Second, "n1.0")
	}
	t.Run("4a: restarted accuser spawned 1s before line", func(t *testing.T) {
		wantClass(t, check(t, restartTrace(accFirst-time.Second)), "false-death")
	})
	t.Run("4a control: restarted accuser spawned 1.6s before line", func(t *testing.T) {
		wantClass(t, check(t, restartTrace(accFirst-1600*time.Millisecond)), "false-death")
	})
}

// Item 5: without a clock step on decider d, every memberlist suspicion timer
// has a floor of minSusp (suspicion.go:72-76, 93-95; 4s under cfgLine), and
// host faults are half-open [From, To) (host/tcp.go:40, host/sim.go:588). A
// non-clock fault starting at or after f.at - minSusp cannot have started the
// suspicion. A graceful leave of x before f.at remains exempt.
func TestLateFaultNotExcused(t *testing.T) {
	for _, c := range []struct {
		name    string
		plan    func(b *tb)
		excused bool
	}{
		{"partition of node2 from 19.5s", func(b *tb) { b.sim("plan partition [2] 19500ms..21s") }, false},
		{"pause of node2 at decision", func(b *tb) { b.sim("plan pause n2 at 20s for 1s") }, false},
		{"control: no fault", func(b *tb) {}, false},
		{"control: pause 1ms after decision", func(b *tb) { b.sim("plan pause n2 at 20001ms for 1s") }, false},
		{"zero-length partition inside start window", func(b *tb) { b.sim("plan partition [2] 10s..10s") }, false},
		{"zero-length pause of node2 inside start window", func(b *tb) { b.sim("plan pause n2 at 10s for 0s") }, false},
		{"zero-length pause of decider inside start window", func(b *tb) { b.sim("plan pause n0 at 10s for 0s") }, false},
		{"partition starting at f.at-minSusp (16s)", func(b *tb) { b.sim("plan partition [2] 16s..18s") }, false},
		{"partition starting 1ns before f.at-minSusp", func(b *tb) { b.sim("plan partition [2] 15999999999ns..18s") }, true},
		{"pause of node2 starting at f.at-minSusp (16s)", func(b *tb) { b.sim("plan pause n2 at 16s for 1s") }, false},
		{"pause of node2 starting 1ns before f.at-minSusp", func(b *tb) { b.sim("plan pause n2 at 15999999999ns for 1s") }, true},
		{"pause of decider starting at f.at-minSusp (16s)", func(b *tb) { b.sim("plan pause n0 at 16s for 1s") }, false},
		{"pause of decider starting 1ns before f.at-minSusp", func(b *tb) { b.sim("plan pause n0 at 15999999999ns for 1s") }, true},
		{"kill of node2 starting at f.at-minSusp (16s)", func(b *tb) {
			b.sim("plan kill n2 at 16s restart 17s").host(16*time.Second, "n2.0", "exit 137").
				host(17*time.Second, "n2.1", "spawn").host(17*time.Second, "n2.1", "| "+cfgLine).
				host(59*time.Second, "n2.1", "| MEMBERS node0,node1,node2")
		}, false},
		{"kill of node2 starting 1ns before f.at-minSusp", func(b *tb) {
			b.sim("plan kill n2 at 15999999999ns restart 17s").host(15999999999*time.Nanosecond, "n2.0", "exit 137").
				host(17*time.Second, "n2.1", "spawn").host(17*time.Second, "n2.1", "| "+cfgLine).
				host(59*time.Second, "n2.1", "| MEMBERS node0,node1,node2")
		}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := newTB().mark()
			c.plan(b)
			r := check(t, b)
			if c.excused {
				wantClean(t, r)
				if r.Stats.Excused != 1 {
					t.Fatalf("excused %d, want 1: %s", r.Stats.Excused, r.Summary())
				}
				return
			}
			wantClass(t, r, "false-death")
		})
	}
	// With suspicion_mult=0 (nosuspect), minSusp=0 so hi=f.at: a half-open
	// fault starting at f.at still does not excuse, while 1ns before does.
	noSusp := func(plan string) *tb {
		b := newTB().mark().sim(plan)
		zero := strings.Replace(cfgLine, "suspicion_mult=4 suspicion_max_mult=6", "suspicion_mult=0 suspicion_max_mult=1", 1)
		for i := range b.lines {
			b.lines[i].text = strings.Replace(b.lines[i].text, cfgLine, zero, 1)
		}
		return b
	}
	t.Run("minSusp=0 pause at f.at does not excuse", func(t *testing.T) {
		wantClass(t, check(t, noSusp("plan pause n2 at 20s for 1s")), "false-death")
	})
	t.Run("minSusp=0 pause 1ns before f.at excuses", func(t *testing.T) {
		r := check(t, noSusp("plan pause n2 at 19999999999ns for 1s"))
		wantClean(t, r)
		if r.Stats.Excused != 1 {
			t.Fatalf("excused %d, want 1: %s", r.Stats.Excused, r.Summary())
		}
	})
	// Leave boundary: LEAVE start strictly before f.at excuses; at f.at does not.
	t.Run("LEAVE start at f.at does not excuse", func(t *testing.T) {
		wantClass(t, check(t, leaver().host(10*time.Second, "n0.0", marking)), "false-death")
	})
	t.Run("LEAVE start 1ns before f.at excuses", func(t *testing.T) {
		r := check(t, leaver().host(10*time.Second+1, "n0.0", marking))
		wantClean(t, r)
		if r.Stats.Excused != 1 {
			t.Fatalf("excused %d, want 1: %s", r.Stats.Excused, r.Summary())
		}
	})
	// Point down (power-loss ALL) boundaries on startWin = [13s, 36s) for a
	// decision at 40s (w=27s, minSusp=4s): at lo (13s) excuses, 1ns before lo
	// and at hi (36s) do not.
	powerAll := func(at time.Duration, end time.Duration) *tb {
		b := newTB().sim(fmt.Sprintf("plan power-loss ALL at %v", at))
		for id := 0; id < 3; id++ {
			old := fmt.Sprintf("n%d.0", id)
			next := fmt.Sprintf("n%d.1", id)
			b.host(at, old, "exit 137").dropAt(59*time.Second, old).
				host(at, next, "spawn").host(at, next, "| "+cfgLine).
				host(end-time.Second, next, "| MEMBERS node0,node1,node2")
		}
		return b.host(40*time.Second, "n0.1", marking)
	}
	t.Run("power-loss ALL at startWin lo (13s) excuses", func(t *testing.T) {
		r := Check(powerAll(13*time.Second, 60*time.Second).bytesEnd(60*time.Second), Config{Servers: 3})
		wantClean(t, r)
		if r.Stats.Excused != 1 {
			t.Fatalf("excused %d, want 1: %s", r.Stats.Excused, r.Summary())
		}
	})
	t.Run("power-loss ALL 1ns before startWin lo (13s-1ns) does not excuse", func(t *testing.T) {
		r := Check(powerAll(13*time.Second-1, 60*time.Second).bytesEnd(60*time.Second), Config{Servers: 3})
		wantClass(t, r, "false-death")
	})
	t.Run("power-loss ALL at startWin hi (36s) does not excuse", func(t *testing.T) {
		r := Check(powerAll(36*time.Second, 80*time.Second).bytesEnd(80*time.Second), Config{Servers: 3})
		wantClass(t, r, "false-death")
	})
}

// Item 6: a confirmed decision (c >= 1) still requires at least one explained
// initiating accuser line at or before f.at - confirmTimeout(c, k, min, max)
// (suspicion.go:89-95). A late faulted confirmer alone does not explain how
// the suspicion began.
func TestConfirmedDeathNeedsInitiator(t *testing.T) {
	v6 := func(lines ...tline) *tb {
		b := accBase("1")
		b.lines = append(b.lines, lines...)
		return b
	}
	t.Run("only a late faulted confirmer (29.8s > 27s)", func(t *testing.T) {
		wantClass(t, check(t, v6(accLine(accDecide-200*time.Millisecond, "n1.0"), accPause(1, accDecide-2*time.Second, time.Second))), "false-death")
	})
	t.Run("control: no accuser line", func(t *testing.T) {
		wantClass(t, check(t, v6()), "false-death")
	})
	t.Run("control: late healthy line", func(t *testing.T) {
		wantClass(t, check(t, v6(accLine(accDecide-200*time.Millisecond, "n1.0"))), "false-death")
	})
	// accCfg: mult=3, maxMult=2, k=1, min=3s, max=6s -> c=1 initTo = 27s.
	t.Run("k=1 c=1 boundary: initiator at 27s excuses", func(t *testing.T) {
		r := check(t, v6(accLine(27*time.Second, "n1.0"), accPause(1, 25500*time.Millisecond, time.Second)))
		wantClean(t, r)
		if r.Stats.Excused != 1 {
			t.Fatalf("excused %d, want 1: %s", r.Stats.Excused, r.Summary())
		}
	})
	t.Run("k=1 c=1 boundary: initiator at 27s+1ns does not excuse", func(t *testing.T) {
		wantClass(t, check(t, v6(accLine(27*time.Second+1, "n1.0"), accPause(1, 25500*time.Millisecond, time.Second))), "false-death")
	})
	// DefaultLANConfig (n=4, mult=4, maxMult=6, k=2, min=4s, max=24s):
	// remainingSuspicionTime(1, 2, 0, 4s, 24s) = 11381ms (suspicion.go:89-95).
	// For decision at 40s, initTo = 40s - 11.381s = 28.619s.
	lanC1 := func(accAt time.Duration) *tb {
		b := accTune(tbN(4), 4, 4, 6)
		b.host(40*time.Second, "n0.0", "| ML INFO Marking node2 as failed, suspect timeout reached (1 peer confirmations)")
		b.lines = append(b.lines, accLine(accAt, "n1.0"), accPause(1, accAt-time.Second, time.Second))
		return b
	}
	const lanInitTo = 40*time.Second - 11381*time.Millisecond
	t.Run("k=2 c=1 boundary: initiator at f.at-11.381s excuses", func(t *testing.T) {
		b := lanC1(lanInitTo)
		for id := 0; id < 4; id++ {
			b.host(89*time.Second, fmt.Sprintf("n%d.0", id), "| MEMBERS node0,node1,node2,node3")
		}
		r := Check(b.bytesEnd(90*time.Second), Config{Servers: 4})
		wantClean(t, r)
		if r.Stats.Excused != 1 {
			t.Fatalf("excused %d, want 1: %s", r.Stats.Excused, r.Summary())
		}
	})
	t.Run("k=2 c=1 boundary: initiator at f.at-11.381s+1ns does not excuse", func(t *testing.T) {
		b := lanC1(lanInitTo + 1)
		for id := 0; id < 4; id++ {
			b.host(89*time.Second, fmt.Sprintf("n%d.0", id), "| MEMBERS node0,node1,node2,node3")
		}
		wantClass(t, Check(b.bytesEnd(90*time.Second), Config{Servers: 4}), "false-death")
	})
}

// Item 7: fireClock (host/faults.go:128-150) is instantaneous at A; it must
// not inflate LastHeal by mono (A + mono) and push After past a wrong MEMBERS
// line.
func TestClockStepHealInstantaneous(t *testing.T) {
	v7 := func(mono string) *tb {
		return newTB().sim("plan clock-step n1 at 20s mono+"+mono+" real+0s").
			host(55*time.Second, "n0.0", "| MEMBERS node0,node1")
	}
	t.Run("mono+4s heals at 20s (After=53s) and catches 55s", func(t *testing.T) {
		r := check(t, v7("4s"))
		wantClass(t, r, "convergence")
		if r.Stats.LastHeal != 20*time.Second || r.Stats.After != 53*time.Second {
			t.Fatalf("heal=%v after=%v, want 20s and 53s: %s", r.Stats.LastHeal, r.Stats.After, r.Summary())
		}
	})
	t.Run("control: mono+0s", func(t *testing.T) {
		wantClass(t, check(t, v7("0s")), "convergence")
	})
}

// Item 8: a planned pause that fires while the node is dead (stDead) is a
// silent no-op (host/faults.go:117-121 firePause), and spawn creates a fresh
// node with paused=0 (host/node.go:17-27). Neither a dead-time pause nor a
// pause on an earlier killed incarnation may excuse the restarted incarnation.
func TestPhantomPauseWhileDeadNotExcused(t *testing.T) {
	v8 := func(plan string) *tb {
		b := newTB().sim("plan kill n1 at 9s restart 11s").host(9*time.Second, "n1.0", "exit 137").dropAt(59*time.Second, "n1.0").
			host(11*time.Second, "n1.1", "spawn").host(11*time.Second, "n1.1", "| "+cfgLine).
			host(59*time.Second, "n1.1", "| MEMBERS node0,node1,node2").
			host(30*time.Second, "n1.1", marking)
		if plan != "" {
			b.sim(plan)
		}
		return b
	}
	t.Run("pause planned while n1 was dead (10s)", func(t *testing.T) {
		wantClass(t, check(t, v8("plan pause n1 at 10s for 2s")), "false-death")
	})
	t.Run("control: no pause", func(t *testing.T) {
		wantClass(t, check(t, v8("")), "false-death")
	})
	t.Run("boundary: pause at n1.0 exit instant (9s) is no-op", func(t *testing.T) {
		wantClass(t, check(t, v8("plan pause n1 at 9s for 2s")), "false-death")
		// Also on n1.0 itself: a pause at n1.0's exit instant must not create a
		// zero-length stall that excuses a Suspect line logged at that instant.
		b := accBase("0")
		b.lines = append(b.lines,
			accLine(accFirst, "n1.0"),
			accSim(fmt.Sprintf("plan kill n1 at %v restart %v", accFirst, accFirst+2*time.Second)),
			tline{accFirst, "n1.0  exit 137"},
			tline{accFirst + 2*time.Second, "n1.1  spawn"},
			tline{accFirst + 2*time.Second, "n1.1  | " + accCfg},
			tline{59 * time.Second, "n1.1  | MEMBERS node0,node1,node2"},
			accPause(1, accFirst, 2*time.Second))
		b.dropAt(59*time.Second, "n1.0")
		wantClass(t, check(t, b), "false-death")
	})
	t.Run("pause on killed n1.0 (8s for 4s) does not carry to n1.1", func(t *testing.T) {
		wantClass(t, check(t, v8("plan pause n1 at 8s for 4s")), "false-death")
	})
	t.Run("pause on killed victim n2.0 (8s for 10s) truncated at exit (9s), does not excuse n2.1 or raise LastHeal", func(t *testing.T) {
		b := newTB().sim("plan kill n2 at 9s restart 11s").
			sim("plan pause n2 at 8s for 10s").
			host(9*time.Second, "n2.0", "exit 137").dropAt(59*time.Second, "n2.0").
			host(11*time.Second, "n2.1", "spawn").host(11*time.Second, "n2.1", "| "+cfgLine).
			host(59*time.Second, "n2.1", "| MEMBERS node0,node1,node2").
			host(40*time.Second, "n0.0", marking)
		r := check(t, b)
		wantClass(t, r, "false-death")
		if r.Stats.LastHeal != 11*time.Second {
			t.Fatalf("LastHeal=%v, want 11s (pause on n2.0 must truncate at exit 9s): %s", r.Stats.LastHeal, r.Summary())
		}
	})
	t.Run("boundary: pause at n1.1 spawn (11s) excuses n1.1", func(t *testing.T) {
		r := check(t, v8("plan pause n1 at 11s for 2s"))
		wantClean(t, r)
		if r.Stats.Excused != 1 {
			t.Fatalf("excused %d, want 1: %s", r.Stats.Excused, r.Summary())
		}
	})
}
