package host

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
	"time"
)

// The G9 host bug hunt: D11 timer chains
// (nettime.go) against a host that restarted and lost power again, and
// against a partition. Same netrealism guest and helpers as netpower_test.go.

// npTwice is n0's power loss at 1 s, a restart at 3.2 s and a second power
// loss at 5 s with no restart: from 5 s on n0 is off again.
var npTwice = []Kill{
	{Node: 0, At: time.Second, RestartAt: 3200 * time.Millisecond, PowerLoss: true},
	{Node: 0, At: 5 * time.Second, PowerLoss: true},
}

// TestSilentReOffKeepAlive: n1 holds a connection to n0.0 across both power
// losses. Its first keepalive probe (16 s) reaches a host that is off again,
// so nothing answers it: the read times out at 151 s, as with one power
// loss. An RST "from restarted n0.0" at 16 s would come from a powered-off
// kernel.
func TestSilentReOffKeepAlive(t *testing.T) {
	for seed := uint64(1); seed <= 3; seed++ {
		r := npRun(t, npCfg(seed, "rd", npNet(PowerLossSilent, 0), 200*time.Second, nil, npTwice...))
		wantFinalT(t, fmt.Sprintf("seed %d re-off keepalive", seed), r, 1, "timedout n=0", 151, 151)
		wantTrace(t, "re-off keepalive", r, "answered by RST", false)
		wantTrace(t, "re-off keepalive", r, "keepalive timeout at n1.0", true)
	}
}

// TestSilentReOffWrite: with no keepalive, n1 writes at 20 s on the
// connection to n0.0 while n0 is off again. The segment is lost and the
// retransmit chain gives up 924.6 s later, not at once with an RST.
func TestSilentReOffWrite(t *testing.T) {
	r := npRun(t, npCfg(1, "wr", npNet(PowerLossSilent, -1), 1000*time.Second, []string{"-at", "20s"}, npTwice...))
	wantFinalT(t, "re-off write", r, 1, "timedout n=0 w1=ok", 944, 945)
	wantTrace(t, "re-off write", r, "data after close", false)
	wantTrace(t, "re-off write", r, "retransmit timeout at n1.0", true)
}

// TestSilentReOffSYN: n1 dials at 2 s while n0 is off. The SYN retransmit
// at about 3 s is lost (n0 restarts at 3.2 s); the one at about 4 s reaches
// n0 off again (the second power loss is at 3.5 s here) and must be lost
// too, not refused: the connect gives up 131 s after the first SYN.
func TestSilentReOffSYN(t *testing.T) {
	kills := []Kill{
		{Node: 0, At: time.Second, RestartAt: 3200 * time.Millisecond, PowerLoss: true},
		{Node: 0, At: 3500 * time.Millisecond, PowerLoss: true},
	}
	r := npRun(t, npBound(t, npCfg(1, "dial", npNet(PowerLossSilent, 0), 200*time.Second, []string{"-at", "2s"}, kills...)))
	wantFinalT(t, "re-off SYN", r, 1, "timedout n=0", 133, 133)
	wantTrace(t, "re-off SYN", r, "refused at arrival", false)
	wantTrace(t, "re-off SYN", r, "SYN timeout at n1.0", true)
}

// TestSilentProbeAcrossPartition: n0 loses power at 1 s and restarts at
// 3 s, but a partition cuts it off from n1 from 2 s. A keepalive probe or a
// data retransmit sent across the cut is lost like a SYN retransmit
// (TestSYNRetransmitPartitioned): the restarted kernel never sees it, so it
// cannot answer RST. Keepalive: every probe is cut, ETIMEDOUT at 151 s.
// Retransmit (n1 writes at 2 s, the partition from 2.5 s to 40 s): the
// first tick after the heal, at about 53 s, is answered by RST.
func TestSilentProbeAcrossPartition(t *testing.T) {
	for _, drops := range []bool{false, true} {
		nc := npNet(PowerLossSilent, 0)
		nc.PartitionDrops = drops
		nc.Partitions = []Partition{{From: 2 * time.Second, To: 300 * time.Second, Side: []int{0}}}
		what := fmt.Sprintf("keepalive across partition drops=%v", drops)
		r := npRun(t, npCfg(1, "rd", nc, 200*time.Second, nil, npRestart3))
		wantFinalT(t, what, r, 1, "timedout n=0", 151, 151)
		wantTrace(t, what, r, "keepalive lost to partition", true)
		wantTrace(t, what, r, "answered by RST", false)

		nc.KeepAlive = -1
		nc.Partitions = []Partition{{From: 2500 * time.Millisecond, To: 40 * time.Second, Side: []int{0}}}
		what = fmt.Sprintf("retransmit across partition drops=%v", drops)
		r = npRun(t, npCfg(1, "wr", nc, 200*time.Second, []string{"-at", "2s"}, npRestart3))
		wantFinalT(t, what, r, 1, "reset n=0 w1=ok", 52, 54)
		wantTrace(t, what, r, "retransmit lost to partition", true)
		wantTrace(t, what, r, "retransmit answered by RST from restarted n0.0", true)
	}
}

// TestSilentProbeAcrossOneWayPartition: the probe of the test above needs
// its way out and its answer back, so a partition that cuts only one
// direction between n1 and n0 loses it too (cutEither is cut(a,b) ||
// cut(b,a)). Side 0 cuts n0->n1 (the answer), Side 1 cuts n1->n0 (the
// probe). A cutEither that tests one direction only lets the other case
// through: the first probe is answered by RST at 16 s instead of every probe
// being lost until ETIMEDOUT at 151 s.
func TestSilentProbeAcrossOneWayPartition(t *testing.T) {
	for _, side := range []int{0, 1} {
		nc := npNet(PowerLossSilent, 0)
		nc.Partitions = []Partition{{From: 2 * time.Second, To: 300 * time.Second, Side: []int{side}, OneWay: true}}
		what := fmt.Sprintf("keepalive across one-way partition, side %d", side)
		r := npRun(t, npCfg(1, "rd", nc, 200*time.Second, nil, npRestart3))
		wantFinalT(t, what, r, 1, "timedout n=0", 151, 151)
		wantTrace(t, what, r, "keepalive lost to partition", true)
		wantTrace(t, what, r, "answered by RST", false)
	}
}

// A crash at 1 s (kill -9: no power loss), a restart at 2 s and a silent
// power loss at 3 s: from 3 s the host is off, and its first incarnation
// (n0.0) never lost power itself. The segments for n0.0's socket must be
// lost like those for any powered-off host.
var npCrashRestartOff = []Kill{
	{Node: 0, At: time.Second, RestartAt: 2 * time.Second},
	{Node: 0, At: 3 * time.Second, PowerLoss: true},
}

// TestSilentCrashThenOffWrite: under CloseLinux n1 gets n0.0's FIN at 1 s,
// then writes at 4 s into the connection while n0 is off. The segment
// reaches the socket of n0.0 (silentDeliver), whose own poweredOff is
// false: it was crashed, not powered off. n0 is off now, so nothing answers
// and the retransmit chain starts; an RST "data after close" at 4 s would
// come from a powered-off kernel.
func TestSilentCrashThenOffWrite(t *testing.T) {
	nc := npNet(PowerLossSilent, -1)
	nc.Close = CloseLinux
	r := npRun(t, npCfg(1, "wr", nc, 1000*time.Second, []string{"-at", "4s", "-linger", "1000s"}, npCrashRestartOff...))
	wantTrace(t, "crash then off write", r, "data after close", false)
	wantTrace(t, "crash then off write", r, "retransmit timeout at n1.0", true)
}

// TestSilentCrashThenOffSYN: n1 dials at 1.5 s across a partition (0.5 s to
// 5 s) that holds the SYN while n0.0 is dead; the SYN's server endpoint
// belongs to n0.0, which was crashed, not powered off. It arrives at 5 s
// when n0 (restarted at 2 s) is off since 3 s: it must be lost (synToPoweredOff
// looked at n0.0's own poweredOff and refused it), and the connect gives up
// 131 s after the SYN arrives.
func TestSilentCrashThenOffSYN(t *testing.T) {
	nc := npNet(PowerLossSilent, 0)
	nc.Close = CloseLinux
	nc.Partitions = []Partition{{From: 500 * time.Millisecond, To: 5 * time.Second, Side: []int{0}}}
	r := npRun(t, npBound(t, npCfg(1, "dial", nc, 300*time.Second, []string{"-at", "1500ms"}, npCrashRestartOff...)))
	wantTrace(t, "crash then off SYN", r, "refused at arrival", false)
	wantTrace(t, "crash then off SYN", r, "SYN timeout at n1.0", true)
	wantFinalT(t, "crash then off SYN", r, 1, "timedout n=0", 136, 136)
}

// TestSnapshotRefusesLiveness: Run refuses the liveness phase with any
// Branch (checkLiveness), because the phase state (Sim.live) is a pointer a
// fork would share with its snapshot: the first fork's fireLiveness sets
// live.fired, and every later fork starts with the phase already on.
// TakeSnapshot must refuse it the same way. Before the fix it took the
// snapshot; the forks below then compare against the straight run (in this
// config they happened to match: the refusal is the confirmed bug, the
// divergence is the risk it guards).
func TestSnapshotRefusesLiveness(t *testing.T) {
	c := cfg(2, false, true)
	c.Fast = true
	c.Liveness = &LivenessSpec{At: Dur(2 * time.Second), Bound: Dur(2 * time.Second)}
	want := run(t, c)
	c.Branch = &Branch{At: time.Second, Keep: true}
	const refusal = "does not combine with a branch re-seed"
	if _, err := Run(guestWasm, c); err == nil || !strings.Contains(err.Error(), refusal) {
		t.Fatalf("Run with liveness and a branch: error %v, want the checkLiveness refusal (%q)", err, refusal)
	}
	sn, err := TakeSnapshot(guestWasm, c)
	if err != nil {
		if !strings.Contains(err.Error(), refusal) {
			t.Errorf("TakeSnapshot with liveness and a branch: error %v, want the checkLiveness refusal (%q)", err, refusal)
		}
		return // refused, as Run is
	}
	t.Errorf("TakeSnapshot with liveness and a branch: no error, want the checkLiveness refusal")
	for i := 0; i < 2; i++ {
		got, err := sn.Fork(0, nil)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got.Trace, want.Trace) {
			t.Errorf("fork %d differs from the straight run (shared liveness state)", i)
		}
	}
}

// TestKillRSTHeldByPartition (finding D1 of the plan document,
// fixed by a later plan): n0 is cut off from 0.5 s
// to 5 s and killed at 1 s. Under CloseLinux its FIN is held by the
// partition (sendFIN goes through latency); under the default ClosePosixSim
// its RST (sendRST) was sent after MinLat and crossed the cut; it is now held
// at arrival (heldAtArrival) like every other segment.
func TestKillRSTHeldByPartition(t *testing.T) {
	for _, c := range []struct {
		close CloseMode
		line  string
	}{{CloseLinux, "FIN to n1.0"}, {ClosePosixSim, "RST to n1.0"}} {
		nc := npNet(PowerLossReset, 0)
		nc.Close = c.close
		nc.Partitions = []Partition{{From: 500 * time.Millisecond, To: 5 * time.Second, Side: []int{0}}}
		r := npRun(t, npCfg(1, "kill", nc, 10*time.Second, nil, Kill{Node: 0, At: time.Second}))
		at := -1.0
		for _, l := range bytes.Split(r.Trace, []byte("\n")) {
			if bytes.Contains(l, []byte(c.line)) {
				fmt.Sscanf(string(l), "%f", &at)
				break
			}
		}
		if at < 5 {
			t.Errorf("close=%v: %q at %v s, want >= 5 s (the heal)\n%s", c.close, c.line, at, tail(r.Trace, 20))
		}
	}
}
