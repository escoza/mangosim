package host

import (
	"bytes"
	"fmt"
	"testing"
	"time"
)

// TestSYNReturnOff: the option-off rows of the handshake tests in
// syn_return_test.go. With NetConfig.SYNReturn off (the default) a return
// cut does not touch the handshake: no SYN-ACK is lost, the first SYN
// connects on arrival (past a forward cut, on its arrival after the heal),
// and a closed port is refused at dial.
func TestSYNReturnOff(t *testing.T) {
	type run struct {
		what, scen string
		extra      []string
		parts      []Partition
		drops      bool
		arrive     time.Duration // the SYN arrives in [arrive, arrive+100ms); -1 = never
	}
	var runs []run
	for _, cut := range []time.Duration{2500 * time.Millisecond, 5500 * time.Millisecond, 12 * time.Second} {
		for _, drops := range []bool{false, true} {
			runs = append(runs, run{fmt.Sprintf("cell %v drops=%v", cut, drops), "dial", []string{"-at", "2s"},
				[]Partition{retCut(time.Second, 2*time.Second+cut)}, drops, 2 * time.Second})
		}
	}
	runs = append(runs,
		run{"dial+write", "dialw", []string{"-at", "2s"}, []Partition{retCut(time.Second, 4500*time.Millisecond)}, false, 2 * time.Second},
		run{"past the budget", "dial", []string{"-at", "2s"}, []Partition{retCut(time.Second, 190*time.Second)}, false, 2 * time.Second},
		run{"client closes", "dialc", []string{"-at", "2s", "-linger", "10s"}, []Partition{retCut(time.Second, 4500*time.Millisecond)}, false, 2 * time.Second},
		run{"closed port", "dial", []string{"-at", "2s", "-ldelay", "100s"}, []Partition{retCut(time.Second, 4500*time.Millisecond)}, false, -1},
		run{"closed port drops=true", "dial", []string{"-at", "2s", "-ldelay", "100s"}, []Partition{retCut(time.Second, 4500*time.Millisecond)}, true, -1},
		run{"forward then return", "dial", []string{"-at", "2s"}, []Partition{
			{From: time.Second, To: 3 * time.Second, Side: []int{1}, OneWay: true},
			retCut(3*time.Second, 5500*time.Millisecond),
		}, false, 3 * time.Second},
		run{"forward then return drops=true", "dial", []string{"-at", "2s"}, []Partition{
			{From: time.Second, To: 3 * time.Second, Side: []int{1}, OneWay: true},
			retCut(3*time.Second, 5500*time.Millisecond),
		}, true, 3 * time.Second},
	)
	for _, c := range runs {
		t.Run(c.what, func(t *testing.T) { synOffRow(t, c.scen, c.extra, c.parts, c.drops, c.arrive) })
	}
}

// synOffRow runs one TestSYNReturnOff row with SYNReturn off.
func synOffRow(t *testing.T, scen string, extra []string, parts []Partition, drops bool, arrive time.Duration) {
	what := t.Name()
	nc := retNet(false)
	nc.PartitionDrops = drops
	nc.Partitions = parts
	r := npRun(t, npBound(t, npCfg(1, scen, nc, 200*time.Second, extra)))
	wantTrace(t, what, r, "SYN-ACK lost", false)
	wantTrace(t, what, r, "SYN timeout at", false)
	wantTrace(t, what, r, "SYN retransmit stopped", false)
	if arrive < 0 { // refused at dial: no SYN goes out
		wantTrace(t, what, r, "SYN arrived at", false)
		wantTrace(t, what, r, "refused at arrival", false)
		wantTrace(t, what, r, " refused", true)
		return
	}
	if arr := lineTime(r.Trace, "SYN arrived at"); arr < int64(arrive) || arr >= int64(arrive+100*time.Millisecond) {
		t.Errorf("%s: SYN arrived at %v, want in [%v, %v)\n%s", what, time.Duration(arr), arrive, arrive+100*time.Millisecond, tail(r.Trace, 30))
	}
}

// TestSYNReturnCutEdges: synLost for a SYN (the first send and a
// retransmit) that arrives exactly on an edge of the return cut [From, To),
// and 1 ns either side of each edge. The cut is read at s.now: it holds from
// From on and is healed at To. With SYNReturn off no row is lost.
func TestSYNReturnCutEdges(t *testing.T) {
	const s0 = 4 * time.Second
	for _, on := range []bool{true, false} {
		for _, idx := range []int{0, 1} {
			for _, c := range []struct {
				from, to time.Duration
				lost     bool
			}{
				{s0 + 1, 8 * time.Second, false}, // starts just after the SYN
				{s0, 8 * time.Second, true},      // starts at the SYN
				{s0 - 1, 8 * time.Second, true},
				{time.Second, s0 + 1, true}, // heals just after the SYN
				{time.Second, s0, false},    // heals at the SYN
				{time.Second, s0 - 1, false},
			} {
				s := liveSim(2, 2, []int{0, 1}, 5*time.Second)
				s.cfg.Net = NetConfig{MinLat: 2 * time.Millisecond, MaxLat: 2 * time.Millisecond, SYNReturn: on}
				s.parts = []Partition{retCut(c.from, c.to)}
				s.now = int64(s0)
				cl, srv := &endpoint{owner: s.nodes[1], conn: 7}, &endpoint{owner: s.nodes[0], conn: 7}
				cl.syn = int64(s0) // the client still waits for its SYN
				got := s.synLost(&event{kind: evSYN, a: cl, b: srv, idx: idx})
				want := on && c.lost
				queued := 0
				if want {
					queued = 1 // the next send
				}
				lost := bytes.Contains(s.trace.Bytes(), []byte(synAckLost(idx+1)))
				if got != want || lost != want || (cl.syn != 0) != want || s.evq.Len() != queued {
					t.Errorf("SYNReturn=%v send %d return cut [%v, %v) at %v: synLost %v, lost line %v, client syn %d, %d events queued; want lost=%v\n%s",
						on, idx+1, c.from, c.to, s0, got, lost, cl.syn, s.evq.Len(), want, s.trace.String())
				}
			}
		}
	}
}

// TestSYNReturnStates: the retry chain's states that the cells above skip,
// with SYNReturn on (review of #1633, round 1).
//   - restart: n0 loses power at 1 s and restarts at 3 s inside the return
//     cut [1 s, 6 s). Send 1 is lost to the powered-off host, sends 2-4
//     lose their SYN-ACK, and send 5 connects at about 6.004 s.
//   - client killed: n1 is killed at 3.5 s inside the cut. The retransmit
//     stops ("n1.0 dead"), n0 never accepts and the run ends.
//   - symmetric cut [1 s, 4.5 s): the SYN is held to the heal (forward), no
//     SYN-ACK is lost, and it connects at about 4.504 s.
//   - two return cuts back to back, [1 s, 4.5 s) and [4.5 s, 9 s): sends 1-6
//     are lost and send 7 connects at about 9.004 s.
func TestSYNReturnStates(t *testing.T) {
	arrives := func(t *testing.T, r *Result, at time.Duration) {
		t.Helper()
		if arr := lineTime(r.Trace, "SYN arrived at"); arr < int64(at) || arr >= int64(at+100*time.Millisecond) {
			t.Errorf("SYN arrived at %v, want in [%v, %v)\n%s", time.Duration(arr), at, at+100*time.Millisecond, tail(r.Trace, 30))
		}
		if n := bytes.Count(r.Trace, []byte("SYN arrived at")); n != 1 {
			t.Errorf("%d SYN arrived lines, want 1\n%s", n, tail(r.Trace, 30))
		}
	}
	t.Run("restart", func(t *testing.T) {
		nc := retNet(true)
		nc.Partitions = []Partition{retCut(time.Second, 6*time.Second)}
		r := npRun(t, npBound(t, npCfg(1, "dial", nc, 60*time.Second, []string{"-at", "2s"},
			Kill{Node: 0, At: time.Second, PowerLoss: true, RestartAt: 3 * time.Second})))
		wantFinalT(t, t.Name(), r, 1, "ok n=5", 6, 6)
		wantTrace(t, t.Name(), r, "SYN to powered-off n0.0 lost (send 1)", true)
		wantTrace(t, t.Name(), r, "SYN to powered-off n0.0 lost (send 2)", false)
		wantTrace(t, t.Name(), r, synAckLost(1), false)
		wantTrace(t, t.Name(), r, synAckLost(2), true)
		wantTrace(t, t.Name(), r, synAckLost(4), true)
		wantTrace(t, t.Name(), r, synAckLost(5), false)
		arrives(t, r, 6*time.Second)
	})
	t.Run("client killed", func(t *testing.T) {
		nc := retNet(true)
		nc.Partitions = []Partition{retCut(time.Second, 6*time.Second)}
		r := npRun(t, npBound(t, npCfg(1, "dial", nc, 20*time.Second, []string{"-at", "2s"},
			Kill{Node: 1, At: 3500 * time.Millisecond})))
		f, _ := finalsFor(t, r, 2)
		if got, ok := f[0]; ok {
			t.Errorf("n0 FINAL %q, want none (no accept)\n%s", got, tail(r.Trace, 30))
		}
		wantTrace(t, t.Name(), r, synAckLost(2), true)
		wantTrace(t, t.Name(), r, synAckLost(3), false)
		wantTrace(t, t.Name(), r, "SYN retransmit stopped: n1.0 dead", true)
		wantTrace(t, t.Name(), r, "SYN arrived at", false)
	})
	t.Run("symmetric cut", func(t *testing.T) {
		nc := retNet(true)
		nc.Partitions = []Partition{{From: time.Second, To: 4500 * time.Millisecond, Side: []int{0}}}
		r := npRun(t, npBound(t, npCfg(1, "dial", nc, 60*time.Second, []string{"-at", "2s"})))
		wantFinalT(t, t.Name(), r, 1, "ok n=5", 4, 5)
		wantTrace(t, t.Name(), r, "SYN-ACK lost", false)
		arrives(t, r, 4500*time.Millisecond)
	})
	t.Run("back to back", func(t *testing.T) {
		nc := retNet(true)
		nc.Partitions = []Partition{retCut(time.Second, 4500*time.Millisecond), retCut(4500*time.Millisecond, 9*time.Second)}
		r := npRun(t, npBound(t, npCfg(1, "dial", nc, 60*time.Second, []string{"-at", "2s"})))
		wantFinalT(t, t.Name(), r, 1, "ok n=5", 9, 9)
		wantTrace(t, t.Name(), r, synAckLost(6), true)
		wantTrace(t, t.Name(), r, synAckLost(7), false)
		arrives(t, r, 9*time.Second)
	})
}
