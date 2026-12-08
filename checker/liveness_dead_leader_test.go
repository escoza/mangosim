package checker

import (
	"strings"
	"testing"
)

// item4Trace reproduces suspect 4 (verify-raft 2026-12-05): the core leader
// n0.0 is killed at 10 s (host lines only) and stays dead until the liveness
// phase at 14 s restarts it. When restartFirst is false, the client's first
// window line (a put to n2, outside the core) comes before n0.1's first guest
// line, so checkLiveness must already have cleared dead n0.0 from leaders via
// its host kill/exit lines; otherwise sawLeader latches and !putToCore turns
// "no core leader" into Inconclusive.
func item4Trace(restartFirst bool) []byte {
	ls := append([]string{}, base()[:7]...)
	ls = append(ls, hostLn(10, "n0.0", "KILL"), hostLn(10, "n0.0", "exit 137"), phaseLine)
	boot := line(14.004, "n0.1", "raft: [INFO] raft: initial configuration")
	if restartFirst {
		ls = append(ls, boot)
	}
	ls = append(ls, line(14.005, "n3.0", "H inv 90 9 put k0 0.9 n2"))
	if !restartFirst {
		ls = append(ls, strings.Replace(boot, "14.004", "14.010", 1))
	}
	ls = append(ls, line(14.6, "n3.0", "H info 90 0 timeout"), line(25, "n2.0", "raft: [DEBUG] raft: tick"))
	return []byte(strings.Join(ls, "\n") + "\n")
}

// Dead core leader killed before At must not count as leader at start when
// another node prints before the restarted incarnation's first guest line.
func TestLivenessDeadLeaderCountsAtStart(t *testing.T) {
	r := Check(item4Trace(false), 3)
	if v := liveViolations(r); len(v) != 1 || !strings.HasPrefix(v[0], "liveness: no core leader") {
		t.Fatalf("dead n0.0 counted as the core leader: violations %q, inconclusive %q", v, r.Liveness.Inconclusive)
	}
}

// Positive control: n0.1 prints before the client: no core leader.
func TestLivenessDeadLeaderControl(t *testing.T) {
	r := Check(item4Trace(true), 3)
	if v := liveViolations(r); len(v) != 1 || !strings.HasPrefix(v[0], "liveness: no core leader") {
		t.Fatalf("control: violations %q, inconclusive %q", v, r.Liveness.Inconclusive)
	}
}

// Host death, spawn and higher-term APPEND step-down boundaries in
// checkLiveness: with puts only to the server outside the core, a cleared
// leader yields "liveness: no core leader" while a live leader yields
// Inconclusive.
func TestLivenessHostDeathAndBoundaries(t *testing.T) {
	const phaseLastCore = "14.000000000 sim   LIVENESS core=n1,n2 client=n3 at 14s bound 6s"
	build := func(phase, putTarget, clientWho string, before, extra []string, putAt float64) []byte {
		if phase == "" {
			phase = phaseLine
		}
		if putTarget == "" {
			putTarget = "n2"
		}
		if clientWho == "" {
			clientWho = "n3.0"
		}
		ls := append([]string{}, base()[:7]...)
		ls = append(ls, before...)
		ls = append(ls, phase)
		ls = append(ls, extra...)
		ls = append(ls,
			line(putAt, clientWho, "H inv 90 9 put k0 0.9 "+putTarget),
			line(putAt+0.6, clientWho, "H info 90 0 timeout"),
			line(25, putTarget+".0", "raft: [DEBUG] raft: tick"),
		)
		return []byte(strings.Join(ls, "\n") + "\n")
	}
	cases := []struct {
		name      string   // subtest description
		phase     string   // LIVENESS phase line; "" = phaseLine (core=n0,n1)
		putTarget string   // non-core server targeted by the window put; "" = "n2"
		clientWho string   // client node.inc sending the window put; "" = "n3.0"
		before    []string // lines before phase
		extra     []string // lines after phase, before the put
		putAt     float64  // virtual s of the put to putTarget
		wantLive  bool     // true = expect "liveness: no core leader"; false = expect Inconclusive (leader alive)
	}{
		{name: "kill only before start", before: []string{hostLn(10, "n0.0", "KILL")}, putAt: 14.005, wantLive: true},
		{name: "power loss before start", before: []string{hostLn(10, "n0.0", "KILL (power loss)")}, putAt: 14.005, wantLive: true},
		{name: "kill after fsync before start", before: []string{hostLn(10, "n0.0", "KILL (after fsync)")}, putAt: 14.005, wantLive: true},
		{name: "power loss process down before start", before: []string{hostLn(10, "n0.0", "KILL (power loss, process down)")}, putAt: 14.005, wantLive: true},
		{name: "exit only before start (panic)", before: []string{hostLn(10, "n0.0", "exit 2")}, putAt: 14.005, wantLive: true},
		{name: "spawn newer inc at start", extra: []string{hostLn(14, "n0.1", "spawn")}, putAt: 14.005, wantLive: true},
		{name: "kill at exact start", before: []string{hostLn(14, "n0.0", "KILL")}, putAt: 14.005, wantLive: true},
		{name: "kill strictly after start keeps leader at start", extra: []string{hostLn(14.001, "n0.0", "KILL")}, putAt: 14.005, wantLive: false},
		{name: "deferred kill before start leaves leader alive", before: []string{hostLn(13.9, "n0.0", "KILL (deferred: fsync in progress)")}, putAt: 14.005, wantLive: false},
		{name: "non-core kill leaves core leader alive", before: []string{hostLn(10, "n2.0", "KILL"), hostLn(10, "n2.0", "exit 137")}, putAt: 14.005, wantLive: false},
		{name: "last server core leader killed before start", phase: phaseLastCore, putTarget: "n0", before: []string{line(2, "n2.0", "LEADER 3"), hostLn(10, "n2.0", "KILL"), hostLn(10, "n2.0", "exit 137")}, putAt: 14.005, wantLive: true},
		{name: "client kill and spawn before start change nothing", clientWho: "n3.1", before: []string{hostLn(10, "n3.0", "KILL"), hostLn(10, "n3.0", "exit 137"), hostLn(10, "n3.1", "spawn")}, putAt: 14.005, wantLive: false},
		{name: "client kill after start does not latch before newer inc", clientWho: "n3.1", extra: []string{hostLn(14.001, "n3.0", "KILL"), hostLn(14.001, "n3.0", "exit 137"), hostLn(14.001, "n3.1", "spawn"), line(14.002, "n0.1", "raft: [INFO] raft: initial configuration")}, putAt: 14.005, wantLive: true},
		{name: "etcdraft higher-term append before start clears leader", before: []string{line(5, "n0.0", "APPEND 10 3 0 aabbccdd")}, putAt: 14.005, wantLive: true},
		{name: "etcdraft same-term append keeps leader", before: []string{line(5, "n0.0", "APPEND 10 2 0 aabbccdd")}, putAt: 14.005, wantLive: false},
		{name: "etcdraft re-elected in higher term stays leader", before: []string{line(5, "n0.0", "APPEND 10 3 0 aabbccdd"), line(5, "n0.0", "LEADER 3")}, putAt: 14.005, wantLive: false},
		{name: "exit between At and clear shifts start", extra: []string{clearLine(16.65), hostLn(15, "n0.0", "exit 2")}, putAt: 16.7, wantLive: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := Check(build(tc.phase, tc.putTarget, tc.clientWho, tc.before, tc.extra, tc.putAt), 3)
			v := liveViolations(r)
			if tc.wantLive {
				if len(v) != 1 || !strings.HasPrefix(v[0], "liveness: no core leader") || len(r.Liveness.Inconclusive) != 0 {
					t.Fatalf("want no core leader, got violations %q, inconclusive %q", v, r.Liveness.Inconclusive)
				}
				return
			}
			if len(v) != 0 || !strings.Contains(strings.Join(r.Liveness.Inconclusive, "|"), "outside the core") {
				t.Fatalf("want outside-the-core inconclusive (leader alive), got violations %q, inconclusive %q", v, r.Liveness.Inconclusive)
			}
		})
	}
}
