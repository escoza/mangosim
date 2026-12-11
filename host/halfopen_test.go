package host

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"go.escoza.com/mangosim/trace"
)

var (
	halfOnce sync.Once
	halfWasm []byte
)

func halfopensrvWasm(t *testing.T) []byte {
	t.Helper()
	halfOnce.Do(func() { halfWasm = buildWasm(t, "./testdata/halfopensrv") })
	if halfWasm == nil {
		t.Fatal("halfopensrv guest did not build")
	}
	return halfWasm
}

// halfNet is a quiet network with a latency jitter (MaxLat > MinLat, so a
// stray netRng draw moves the trace), RTO 50 ms and keepalive ka.
func halfNet(ka time.Duration) NetConfig {
	return NetConfig{MinLat: time.Millisecond, MaxLat: 5 * time.Millisecond, RTO: 50 * time.Millisecond, KeepAlive: ka}
}

// halfCfg is a two-node run of halfopensrv until stop: n0 the server with
// flags srv, n1 the client with flags extra, under arm.
func halfCfg(seed uint64, stop time.Duration, arm *Arm, srv []string, extra ...string) Config {
	return Config{RunSpec: RunSpec{
		Seed: seed, Nodes: 2, StopAt: stop, Net: halfNet(0), Arm: arm,
		Args: func(id int) []string {
			if id == 0 {
				return append([]string{"-id", "0"}, srv...)
			}
			return append([]string{"-id", "1"}, extra...)
		},
	}}
}

// halfPlan is an Arm whose window opens at READY and closes at DONE and
// injects exactly the plan ops (nothing is drawn: HalfOpenProb is 0).
func halfPlan(ops ...FaultEvent) *Arm {
	return &Arm{On: "READY", Off: "DONE", Net: halfNet(0), Ops: append([]FaultEvent{}, ops...), OpsVersion: PlanVersion}
}

// halfCut is the plan event that makes n1's first armed data segment, op
// 0, half-open.
func halfCut() FaultEvent { return FaultEvent{Kind: FNetHalfOpen, Nodes: []int{1}, Op: 0} }

// runHalf runs halfopensrv under a 30 s wall Config.Ctx: a chain that
// livelocks fails the run (ErrStopped) instead of the 10-minute timeout.
func runHalf(t *testing.T, c Config) *Result {
	t.Helper()
	wasm := halfopensrvWasm(t) // built before the deadline starts
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	c.Ctx = ctx
	r, err := Run(wasm, c)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// halfGuest returns the first guest line of node who that starts with
// prefix, or "".
func halfGuest(r *Result, who, prefix string) string {
	for _, l := range strings.Split(string(r.Trace), "\n") {
		if p := trace.Parse(l); p.Kind == trace.Guest && p.Pre.Who == who && strings.HasPrefix(p.Msg, prefix) {
			return p.Msg
		}
	}
	return ""
}

// wantGuest fails unless the first guest line of who starting with prefix
// is exactly want.
func wantGuest(t *testing.T, what string, r *Result, who, prefix, want string) {
	t.Helper()
	if got := halfGuest(r, who, prefix); got != want {
		t.Errorf("%s: %s guest %q = %q, want %q\n%s", what, who, prefix, got, want, tail(r.Trace, 40))
	}
}

// opKindsOf renders OpFaults in order as "<kind>#<op>@<node>".
func opKindsOf(fs []FaultEvent) []string {
	out := make([]string, len(fs))
	for i, f := range fs {
		out[i] = fmt.Sprintf("%s#%d@%s", f.Kind, f.Op, f.nodeStr())
	}
	return out
}

// wantHalfOpKinds fails unless r.OpFaults is exactly the kinds, ops and nodes
// of want, in order.
func wantHalfOpKinds(t *testing.T, what string, r *Result, want ...string) {
	t.Helper()
	if got := opKindsOf(r.OpFaults); !slices.Equal(got, want) {
		t.Errorf("%s: OpFaults = %v, want %v\n%s", what, got, want, tail(r.Trace, 40))
	}
}

// wantAt fails unless pfAt (the time of s's first trace line holding sub)
// equals want seconds.
func wantAt(t *testing.T, s *Sim, sub string, want float64) {
	t.Helper()
	if got := pfAt(s, sub); math.Abs(got-want) > 0.001 {
		t.Errorf("trace line %q at %v s, want %v s:\n%s", sub, got, want, tail(s.trace.Bytes(), 40))
	}
}

// wantSimTrace is wantTrace for a guestless Sim's trace.
func wantSimTrace(t *testing.T, what string, s *Sim, line string, present bool) {
	t.Helper()
	if strings.Contains(s.trace.String(), line) != present {
		t.Errorf("%s: trace has %q = %v, want %v\n%s", what, line, !present, present, tail(s.trace.Bytes(), 40))
	}
}

// TestHalfOpenTimersAndBlackhole: n1 writes on conn 1 inside the window and
// segment op 0 is cut by a net-halfopen plan event. The writer's write
// returned (n, nil) and so does its next write 100 ms later (traced as
// discarded once); its read then fails with ETIMEDOUT tcpRetransTimeout
// later (925 s), not with the RST the live peer node would answer a
// retransmit with. The server's handler, an idle reader, fails with
// ETIMEDOUT at Go's 150 s keepalive, and blocks past 1000 s with KeepAlive
// -1. Nothing is delivered after the cut, the window's Off heals nothing,
// the trace holds no FIN or RST for the connection, and a peer that closes
// sends no FIN across the cut.
func TestHalfOpenTimersAndBlackhole(t *testing.T) {
	r := runHalf(t, halfCfg(1, 1000*time.Second, halfPlan(halfCut()), []string{"-echo"}, "-w2", "100", "-off", "100"))
	wantTrace(t, "cut", r, "conn=1 HALF-OPEN 3B n1->n0 (op 0)", true)
	wantTrace(t, "cut", r, "conn=1 half-open discard (4B from n1.0)", true)
	if n := countSub(r.Trace, "HALF-OPEN") + countSub(r.Trace, "half-open discard") - 2; n != 0 {
		t.Errorf("half-open lines beyond the cut and the one discard: %d\n%s", n, tail(r.Trace, 40))
	}
	for _, want := range []string{"| W c1 ok\n", "| W2 c1 ok\n", "faults disarmed", "keepalive timeout at n0.0", "retransmit timeout at n1.0"} {
		wantTrace(t, "cut", r, want, true)
	}
	for _, line := range []string{"RST to", "FIN to", "answered by RST", "lost to partition", "data after close", "| WRITE 1 ", "| READ 1 ok", "keepalive timeout at n1.0", "retransmit timeout at n0.0"} {
		wantTrace(t, "cut", r, line, false)
	}
	wantGuest(t, "cut", r, "n1.0", "READ c1 ", "READ c1 timedout n=0 t=925")
	wantGuest(t, "cut", r, "n0.0", "READ 1 ", "READ 1 timedout n=0 t=150")
	wantHalfOpKinds(t, "cut", r, "net-halfopen#0@n1")

	// KeepAlive -1: the idle server handler never times out; the writer's
	// retransmit chain still does (no echo, no Off, so the writer's read
	// alone tells the two chains apart).
	c := halfCfg(1, 1000*time.Second, halfPlan(halfCut()), nil, "-w2", "100")
	c.Net.KeepAlive, c.Net.PowerLoss = -1, PowerLossSilent // KeepAlive < 0 needs Silent; no power loss happens
	r = runHalf(t, c)
	wantGuest(t, "keepalive off", r, "n1.0", "READ c1 ", "READ c1 timedout n=0 t=925")
	if got := halfGuest(r, "n0.0", "READ 1 "); got != "" {
		t.Errorf("keepalive off: the server handler's read ended at 1000 s: %q", got)
	}
	wantTrace(t, "keepalive off", r, "keepalive timeout", false)

	// A peer that closes its end right after the cut: no FIN or RST reaches
	// the other side, whose handler still meets the 150 s keepalive.
	r = runHalf(t, halfCfg(1, 600*time.Second, halfPlan(halfCut()), nil, "-close1"))
	wantTrace(t, "close", r, "| CLOSED c1\n", true)
	wantTrace(t, "close", r, "half-open discard", false)
	for _, line := range []string{"FIN to n0.0", "RST to n0.0", "retransmit timeout"} {
		wantTrace(t, "close", r, line, false)
	}
	wantGuest(t, "close", r, "n0.0", "READ 1 ", "READ 1 timedout n=0 t=150")
}

// TestHalfOpenCutNumbersAndDrawsNothing: after the cut a write is discarded
// without a segment number and a close sends a FIN without a FIN number or
// a latency draw. With the plan [net-halfopen op 0, net-drop op 1,
// fin-drop op 0], the retry connection's request is still segment op 1
// (dropped, redelivered after the RTO) and its FIN still op 0 (dropped and
// redelivered), and the three faults are recorded in that order.
func TestHalfOpenCutNumbersAndDrawsNothing(t *testing.T) {
	r := runHalf(t, halfCfg(1, 2*time.Second, halfPlan(halfCut(), FaultEvent{Kind: FNetDrop, Nodes: []int{1}, Op: 1}, FaultEvent{Kind: FFINDrop, Nodes: []int{1}, Op: 0}), []string{"-echo"}, "-retry", "-timeout", "20ms", "-w2", "10"))
	for _, want := range []string{"| W2 c1 ok\n", "| CLOSED c1\n", "| READ c1 deadline n=0 t=0\n", "| READ c2 ok n=3 t=0\n", "| CLOSED c2\n",
		"conn=1 half-open discard (4B from n1.0)", "drop seg n1->n0 (retransmit after 50ms)", "drop FIN n1->n0 (retransmit after 50ms)"} {
		wantTrace(t, "numbering", r, want, true)
	}
	if n := countSub(r.Trace, "drop seg n1->n0"); n != 1 {
		t.Errorf("segment drops = %d, want 1 (the retry's request, op 1)\n%s", n, tail(r.Trace, 40))
	}
	if n := countSub(r.Trace, "drop FIN n1->n0"); n != 1 {
		t.Errorf("FIN drops = %d, want 1 (the retry's FIN, op 0)\n%s", n, tail(r.Trace, 40))
	}
	wantHalfOpKinds(t, "numbering", r, "net-halfopen#0@n1", "net-drop#1@n1", "fin-drop#0@n1")
}

// TestHalfOpenCapAndReplayRemove: with HalfOpenProb 1 the draw cuts conn 1
// and, the per-run cap being 1, lets the retry connection through (the
// rqlite-shaped case: the client's read deadline fails, it closes and
// retries, and the retry is served); a recorded drawn run replays
// byte-for-byte from OpFaults; removing the net-halfopen event delivers the
// request and keeps every other op number.
func TestHalfOpenCapAndReplayRemove(t *testing.T) {
	drawn := &Arm{On: "READY", Off: "DONE", Net: halfNet(0), HalfOpenProb: 1}
	r := runHalf(t, halfCfg(1, 2*time.Second, drawn, []string{"-echo"}, "-retry", "-timeout", "200ms", "-w2", "10"))
	if n := countSub(r.Trace, "HALF-OPEN"); n != halfOpenRunCap {
		t.Errorf("drawn cuts = %d, want %d\n%s", n, halfOpenRunCap, tail(r.Trace, 40))
	}
	for _, want := range []string{"| READ c1 deadline n=0 t=0\n", "| CLOSED c1\n", "| READ c2 ok n=3 t=0\n", "| CLOSED c2\n", "| READ 2 eof n=0 t=0\n"} {
		wantTrace(t, "cap", r, want, true)
	}
	wantHalfOpKinds(t, "cap", r, "net-halfopen#0@n1")

	// A seed whose drawn run cut a connection and dropped a segment.
	rates := halfNet(0)
	rates.DropProb = 0.5
	var rec *Result
	var seed uint64
	for s := uint64(1); s <= 64 && rec == nil; s++ {
		a := &Arm{On: "READY", Off: "DONE", Net: rates, HalfOpenProb: 0.5}
		x := runHalf(t, halfCfg(s, 2*time.Second, a, []string{"-echo"}, "-retry", "-timeout", "200ms", "-w2", "10"))
		if len(probeFaultsOf(x.OpFaults, FNetHalfOpen)) > 0 && len(probeFaultsOf(x.OpFaults, FNetDrop)) > 0 {
			rec, seed = x, s
		}
	}
	if rec == nil {
		t.Fatal("no seed in 1..64 drew both net-halfopen and net-drop")
	}
	replayed := halfPlan(rec.OpFaults...)
	replayed.Net, replayed.HalfOpenProb = rates, 0.5
	rp := runHalf(t, halfCfg(seed, 2*time.Second, replayed, []string{"-echo"}, "-retry", "-timeout", "200ms", "-w2", "10"))
	if !bytes.Equal(rec.Trace, rp.Trace) || !sameOpFaults(rec.OpFaults, rp.OpFaults) {
		t.Fatalf("seed %d: replay differs from the recorded run", seed)
	}
	removed := halfPlan(withoutKind(rec.OpFaults, FNetHalfOpen)...)
	removed.Net, removed.HalfOpenProb = rates, 0.5
	rm := runHalf(t, halfCfg(seed, 2*time.Second, removed, []string{"-echo"}, "-retry", "-timeout", "200ms", "-w2", "10"))
	if countSub(rm.Trace, "HALF-OPEN") != 0 || len(probeFaultsOf(rm.OpFaults, FNetHalfOpen)) != 0 {
		t.Fatalf("seed %d: removed net-halfopen still fired:\n%s", seed, rm.Trace)
	}
	wantTrace(t, "removed", rm, "| READ 1 ok n=3 t=0\n", true)
	wantTrace(t, "removed", rm, "half-open discard", false)
	// The served request needs no retry, so a SYN or FIN drop of the recorded
	// run's retry need not be reached; the segment faults keep their ops.
	for _, k := range []string{FNetDrop, FNetReset} {
		a, b := probeFaultsOf(rec.OpFaults, k), probeFaultsOf(rm.OpFaults, k)
		if len(a) != len(b) {
			t.Errorf("seed %d: %s events %d -> %d after removing net-halfopen", seed, k, len(a), len(b))
			continue
		}
		for i := range a {
			if a[i].Op != b[i].Op {
				t.Errorf("seed %d: %s[%d] op %d -> %d after removing net-halfopen (op numbers shifted)", seed, k, i, a[i].Op, b[i].Op)
			}
		}
	}
}

// TestHalfOpenUnarmed: HalfOpenProb 1 cuts nothing before the window opens
// (never, or after the first connection's request), once it closed, or on
// a connection whose SYN the host still holds, and such a request is
// delivered; the first armed established segment is still op 0.
func TestHalfOpenUnarmed(t *testing.T) {
	drawn := &Arm{On: "NEVER", Net: halfNet(0), HalfOpenProb: 1}
	r := runHalf(t, halfCfg(1, 2*time.Second, drawn, []string{"-echo"}, "-retry", "-timeout", "5s"))
	wantTrace(t, "never armed", r, "HALF-OPEN", false)
	wantTrace(t, "never armed", r, "| READ 1 ok n=3 t=0\n", true)
	wantHalfOpKinds(t, "never armed", r)

	// READY at 100 ms: the first request (about 60 ms) is unarmed and
	// delivered; the second connection's, inside the window, is op 0.
	drawn = &Arm{On: "READY", Off: "DONE", Net: halfNet(0), HalfOpenProb: 1}
	r = runHalf(t, halfCfg(1, 2*time.Second, drawn, []string{"-ready", "100"}, "-dial2", "50", "-timeout", "100ms"))
	wantTrace(t, "late window", r, "| READ 1 ok n=3 t=0\n", true)
	wantTrace(t, "late window", r, "conn=2 HALF-OPEN 3B n1->n0 (op 0)\n", true)
	wantHalfOpKinds(t, "late window", r, "net-halfopen#0@n1")

	// -nowait: the request is written while the host still holds the SYN
	// (synWait): not an established connection, so it is delivered and the
	// planned cut is recorded as untaken (Result.PlanUntaken).
	plan0 := FaultEvent{ID: 7, Kind: FNetHalfOpen, Nodes: []int{1}, Op: 0}
	r = runHalf(t, halfCfg(1, 2*time.Second, halfPlan(plan0), []string{"-echo"}, "-nowait"))
	wantTrace(t, "before the handshake", r, "HALF-OPEN", false)
	wantTrace(t, "before the handshake", r, "| READ 1 ok n=3 t=0\n", true)
	wantHalfOpKinds(t, "before the handshake", r)
	if len(r.PlanUntaken) != 1 || r.PlanUntaken[0].ID != 7 || r.PlanUntaken[0].Kind != FNetHalfOpen || r.PlanUntaken[0].Op != 0 {
		t.Errorf("before the handshake: PlanUntaken = %+v, want [ID=7 net-halfopen op 0]", r.PlanUntaken)
	}

	// DONE at 40 ms (READY printed at 20, the first request written at 60):
	// the window is closed for good.
	r = runHalf(t, halfCfg(1, 2*time.Second, drawn, []string{"-echo"}, "-retry", "-timeout", "5s", "-off", "40"))
	wantTrace(t, "window off", r, "faults disarmed", true)
	wantTrace(t, "window off", r, "HALF-OPEN", false)
	wantTrace(t, "window off", r, "| READ 1 ok n=3 t=0\n", true)
	wantHalfOpKinds(t, "window off", r)
}

// TestHalfOpenOffIsByteIdentical: HalfOpenProb 1 with an empty plan draws
// the coin on netHalfOpenStream and changes nothing else: the trace equals
// HalfOpenProb 0's byte for byte (jitter on, so a netRng draw would move
// it), on halfopensrv and on tcponce, whose seed 1 trace is pinned to
// origin/main's sha256. Config.checkArm refuses HalfOpenProb outside [0, 1]
// and without Arm.On.
func TestHalfOpenOffIsByteIdentical(t *testing.T) {
	off := &Arm{On: "READY", Off: "DONE", Net: halfNet(0)}
	on := &Arm{On: "READY", Off: "DONE", Net: halfNet(0), HalfOpenProb: 1, Ops: []FaultEvent{}, OpsVersion: PlanVersion}
	a := runHalf(t, halfCfg(1, 2*time.Second, off, []string{"-echo"}, "-retry", "-timeout", "5s", "-w2", "10", "-dial2", "50"))
	b := runHalf(t, halfCfg(1, 2*time.Second, on, []string{"-echo"}, "-retry", "-timeout", "5s", "-w2", "10", "-dial2", "50"))
	if !bytes.Equal(a.Trace, b.Trace) {
		t.Fatalf("HalfOpenProb 1 with an empty plan differs from HalfOpenProb 0 (a draw leaked into another stream)")
	}
	if countSub(b.Trace, "HALF-OPEN") != 0 || len(b.OpFaults) != 0 {
		t.Fatalf("an empty plan cut a connection: %v", b.OpFaults)
	}
	base := runOnce(t, tcponceCfg(1, ctlNet(0), nil))
	empty := tcponceCfg(1, ctlNet(0), []FaultEvent{})
	empty.Arm.HalfOpenProb = 1
	if !bytes.Equal(base.Trace, runOnce(t, empty).Trace) {
		t.Fatalf("tcponce: HalfOpenProb 1 with empty Ops differs from HalfOpenProb 0")
	}
	sum := sha256.Sum256(base.Trace)
	if got := hex.EncodeToString(sum[:]); got != tcponceSeed1SHA {
		t.Errorf("tcponce seed 1 sha256 = %s, want %s (origin/main)", got, tcponceSeed1SHA)
	}
	for _, bad := range []struct {
		arm *Arm
		msg string
	}{
		{&Arm{On: "READY", HalfOpenProb: 1.5}, "HalfOpenProb 1.5, want 0 to 1"},
		{&Arm{On: "READY", HalfOpenProb: -1}, "HalfOpenProb -1, want 0 to 1"},
		{&Arm{On: "READY", HalfOpenProb: math.NaN()}, "HalfOpenProb NaN, want 0 to 1"},
		{&Arm{Net: halfNet(0), HalfOpenProb: 0.25}, "HalfOpenProb 0.25 needs Arm.On"},
	} {
		err := Config{RunSpec: RunSpec{Arm: bad.arm}}.checkArm()
		if err == nil || !strings.Contains(err.Error(), bad.msg) {
			t.Errorf("checkArm(%+v) = %v, want %q", bad.arm, err, bad.msg)
		}
	}
}

// TestHalfOpenNotOnProber: a silent prober's connection is never cut in a
// run where the plan offers it the cut. In the probe write-and-off run the
// plan has a net-probe at accept 0 and a net-halfopen at each of the first
// three segments. The client's "hi" is op 0 (written before its handshake
// arrived: not an established connection); the server's first write to the
// client's connection is op 1 and is cut; its first write to the prober is
// op 2 and is refused: it is discarded on arrival as today (probe discard
// once), conn 2 gets no HALF-OPEN line, and the window's Off closes the
// prober as usual. Both refused planned cuts (op 0 and op 2) are recorded in
// Result.PlanUntaken with their plan IDs.
func TestHalfOpenNotOnProber(t *testing.T) {
	arm := halfPlan(
		FaultEvent{ID: 10, Kind: FNetHalfOpen, Nodes: []int{0}, Op: 0},
		FaultEvent{ID: 11, Kind: FNetHalfOpen, Nodes: []int{0}, Op: 1},
		FaultEvent{ID: 12, Kind: FNetHalfOpen, Nodes: []int{0}, Op: 2},
		FaultEvent{ID: 13, Kind: FNetProbe, Nodes: []int{0}, Op: 0},
	)
	arm.Net, arm.ProbeProb = probeNet(ClosePosixSim), 1
	r := runProbe(t, probeCfg(1, 300*time.Millisecond, arm, "-writes", "2", "-off", "100"))
	wantTrace(t, "prober", r, "conn=1 HALF-OPEN 5B n0->n1 (op 1)\n", true)
	if n := countSub(r.Trace, "HALF-OPEN"); n != 1 {
		t.Errorf("HALF-OPEN lines = %d, want 1 (the client's connection alone):\n%s", n, tail(r.Trace, 40))
	}
	for _, want := range []string{"conn=2 probe discard 5B", "conn=2 probe close (window off)"} {
		wantTrace(t, "prober", r, want, true)
	}
	if n := countSub(r.Trace, "probe discard"); n != 1 {
		t.Errorf("probe discard lines = %d, want 1:\n%s", n, tail(r.Trace, 40))
	}
	// OpFaults is in injection order: the prober's fault is recorded when its
	// SYN reaches the listener (+MinLat after the accept), after the cut on
	// the client's connection at the accept's own instant.
	wantHalfOpKinds(t, "prober", r, "net-halfopen#1@n0", "net-probe#0@n0")
	if len(r.PlanUntaken) != 2 ||
		r.PlanUntaken[0].ID != 10 || r.PlanUntaken[0].Kind != FNetHalfOpen || r.PlanUntaken[0].Op != 0 ||
		r.PlanUntaken[1].ID != 12 || r.PlanUntaken[1].Kind != FNetHalfOpen || r.PlanUntaken[1].Op != 2 {
		t.Errorf("prober: PlanUntaken = %+v, want [ID=10 op 0, ID=12 op 2]", r.PlanUntaken)
	}
}

// TestHalfOpenPredicate: armHalfOpen itself, with the plan and the draw both
// set to cut, refuses a pre-SYN end, a prober's own end, the server end of a
// prober's connection and either end of a connection already cut (recording
// each refused planned op in armState.untaken with its plan ID, and nothing
// for unplanned ops, unarmed calls or drawn runs), and still cuts an
// ordinary established connection at its planned op (0) and not at an
// unplanned one (1).
func TestHalfOpenPredicate(t *testing.T) {
	s, _, srv, c := probeQueuedSim()
	s.arm.armed = true
	s.arm.plan = map[armKey]bool{armKey{1, 0, FNetHalfOpen}: true}
	s.arm.halfOpenRng = rand.New(rand.NewPCG(1, netHalfOpenStream))
	ev0 := FaultEvent{ID: 42, Kind: FNetHalfOpen, Nodes: []int{0}, Op: 0}
	s.cfg.Arm = &Arm{On: "READY", Ops: []FaultEvent{ev0}, OpsVersion: PlanVersion, HalfOpenProb: 1}
	pair := func() (*endpoint, *endpoint) {
		e := &endpoint{owner: s.nodes[0], peer: &endpoint{owner: s.nodes[1]}}
		e.peer.peer = e
		return e, e.peer
	}
	syn, _ := pair()
	syn.synWait = true
	cut, cutPeer := pair()
	cut.halfOpen, cutPeer.halfOpen = true, true
	ok, _ := pair()
	for _, e := range []struct {
		name    string
		ep      *endpoint
		op      int
		want    bool
		untaken bool
	}{
		{"synWait, planned op", syn, 0, false, true},
		{"synWait, unplanned op", syn, 1, false, false},
		{"prober's own end", c, 0, false, true},
		{"prober's server end", srv, 0, false, true},
		{"prober's server end, unplanned op", srv, 1, false, false},
		{"prober's server end, unarmed", srv, -1, false, false},
		{"cut sender", cut, 0, false, true},
		{"cut receiver", cutPeer, 0, false, true},
		{"ordinary connection, planned op", ok, 0, true, false},
		{"ordinary connection, unplanned op", ok, 1, false, false},
	} {
		s.arm.untaken = nil
		if got := s.armHalfOpen(e.ep, e.op); got != e.want {
			t.Errorf("armHalfOpen(%s, op %d) = %v, want %v", e.name, e.op, got, e.want)
		}
		if e.untaken {
			if len(s.arm.untaken) != 1 || s.arm.untaken[0].ID != 42 || s.arm.untaken[0].Kind != FNetHalfOpen || s.arm.untaken[0].Op != 0 {
				t.Errorf("%s: untaken = %+v, want [ID=42 net-halfopen op 0]", e.name, s.arm.untaken)
			}
		} else if len(s.arm.untaken) != 0 {
			t.Errorf("%s: untaken = %+v, want empty", e.name, s.arm.untaken)
		}
	}
	// Drawn run (no plan): an ineligible segment is never recorded in untaken.
	s.arm.plan = nil
	s.arm.untaken = nil
	for _, ep := range []*endpoint{syn, c, srv, cut, cutPeer} {
		if s.armHalfOpen(ep, 0) {
			t.Errorf("drawn run cut ineligible endpoint %+v", ep)
		}
	}
	if len(s.arm.untaken) != 0 {
		t.Errorf("drawn run: untaken = %+v, want empty", s.arm.untaken)
	}
}

// halfSim is pfSim with the fault window open under the plan ops (so a's
// next segment is cut by a planned FNetHalfOpen at op 0) and the clock at
// 1 s: a zero halfOpenAt cannot pass for a set one.
func halfSim(ops ...FaultEvent) (*Sim, *endpoint, *endpoint) {
	s, a, b := pfSim()
	s.cfg.Arm = &Arm{On: "READY", Ops: ops, OpsVersion: PlanVersion}
	if err := s.armInit(); err != nil {
		panic(err)
	}
	s.arm.armed = true
	s.now = int64(time.Second)
	return s, a, b
}

// TestHalfOpenStateMatrix is every cell of state {connection half-open}
// against what can happen to it next, each with a state or trace assertion
// on a guestless Sim (exact times): the two timer chains; segments, a FIN
// and an RST in flight at the cut; a write after it; a close, a FIN, an RST
// and a CloseLinux close with unread data; a partition across the chains;
// the window's Off; the peer's write; KeepAlive -1; and a branch re-seed,
// which Config.Arm refuses. Restart, kill and power loss are the guest
// cells of TestHalfOpenPeerNodeGone.
func TestHalfOpenStateMatrix(t *testing.T) {
	sec := func(f float64) int64 { return int64(f * float64(time.Second)) }
	cut := func(t *testing.T) (*Sim, *endpoint, *endpoint) {
		t.Helper()
		s, a, b := halfSim(halfCut())
		s.send(a, []byte("req"))
		if !a.halfOpen || !b.halfOpen || a.halfOpenAt != sec(1) || b.halfOpenAt != sec(1) {
			t.Fatalf("after the cut: a.halfOpen=%v b.halfOpen=%v a.halfOpenAt=%v b.halfOpenAt=%v", a.halfOpen, b.halfOpen, a.halfOpenAt, b.halfOpenAt)
		}
		return s, a, b
	}
	chains := func(t *testing.T, s *Sim, a, b *endpoint) {
		t.Helper()
		pfLoop(s, sec(2000))
		if !a.timedOut || !b.timedOut {
			t.Fatalf("after 2000 s: a.timedOut=%v b.timedOut=%v\n%s", a.timedOut, b.timedOut, tail(s.trace.Bytes(), 40))
		}
		wantAt(t, s, "conn=1 HALF-OPEN 3B n0->n1 (op 0)", 1)
		wantAt(t, s, "conn=1 keepalive timeout at n1.0", 151)
		wantAt(t, s, "conn=1 retransmit timeout at n0.0", 925.6)
		for _, line := range []string{"RST to", "FIN to", "answered by RST", "lost to partition", "deliver"} {
			wantSimTrace(t, "chains", s, line, false)
		}
	}
	alive := func(t *testing.T, what string, e *endpoint) {
		t.Helper()
		if e.closed || e.reset || e.eof || e.wrShut || e.timedOut || len(e.rbuf) != 0 {
			t.Errorf("%s: endpoint changed: closed=%v reset=%v eof=%v wrShut=%v timedOut=%v rbuf=%q", what, e.closed, e.reset, e.eof, e.wrShut, e.timedOut, e.rbuf)
		}
	}

	t.Run("timers", func(t *testing.T) {
		s, a, b := cut(t)
		alive(t, "silent", a)
		alive(t, "silent", b)
		chains(t, s, a, b)
	})
	t.Run("in flight dropped", func(t *testing.T) {
		s, a, b := halfSim(halfCut())
		s.arm.armed = false // b's segment (1.001 s), its FIN and an RST go on the wire unarmed
		s.send(b, []byte("hi"))
		s.sendFIN(b)
		s.push(s.now+sec(0.0005), &event{kind: evRST, a: b, b: a})
		s.push(s.now+sec(0.0005), &event{kind: evRST, b: a}) // a local reset with no sender
		s.arm.armed = true
		s.send(a, []byte("req"))
		pfLoop(s, sec(2))
		alive(t, "after the in-flight data, FIN and two RSTs were due", a)
		// b's data and FIN in flight stay unacknowledged: b retransmits
		// too (unackedGiveUp), it runs no keepalive.
		pfLoop(s, sec(2000))
		if !a.timedOut || !b.timedOut || a.reset || b.reset || len(a.rbuf) != 0 || a.eof {
			t.Fatalf("after 2000 s: a(timedOut=%v reset=%v rbuf=%q eof=%v) b(timedOut=%v reset=%v)", a.timedOut, a.reset, a.rbuf, a.eof, b.timedOut, b.reset)
		}
		wantAt(t, s, "conn=1 retransmit timeout at n0.0", 925.6)
		wantAt(t, s, "conn=1 retransmit timeout at n1.0", 925.6)
		for _, line := range []string{"keepalive", "RST to", "FIN to", "deliver"} {
			wantSimTrace(t, "in flight dropped", s, line, false)
		}
	})
	t.Run("write after cut", func(t *testing.T) {
		s, a, b := cut(t)
		n, segs := len(s.evq), s.arm.segs
		s.send(a, []byte("more"))
		s.send(a, []byte("again"))
		if len(s.evq) != n || s.arm.segs != segs {
			t.Errorf("two post-cut writes: events %d -> %d, segments %d -> %d", n, len(s.evq), segs, s.arm.segs)
		}
		if got := countSub(s.trace.Bytes(), "half-open discard"); got != 1 {
			t.Errorf("discard lines = %d, want 1", got)
		}
		wantSimTrace(t, "write after cut", s, "conn=1 half-open discard (4B from n0.0)", true)
		pfLoop(s, sec(2000))
		if len(b.rbuf) != 0 {
			t.Errorf("a post-cut write was delivered: %q", b.rbuf)
		}
	})
	t.Run("close after cut", func(t *testing.T) {
		s, a, b := cut(t)
		n := len(s.evq)
		s.sendFIN(a) // a write side's shutdown: local state only
		s.sendRST(b) // b's reset: local state only
		if len(s.evq) != n {
			t.Errorf("a FIN and an RST on half-open ends queued %d events, want 0", len(s.evq)-n)
		}
		if !a.wrShut || !b.closed || !b.rstSent {
			t.Errorf("local state not updated: a.wrShut=%v b.closed=%v b.rstSent=%v", a.wrShut, b.closed, b.rstSent)
		}
		pfLoop(s, sec(2000))
		if a.eof || a.reset || b.reset {
			t.Errorf("a FIN or RST crossed the cut: a.eof=%v a.reset=%v b.reset=%v", a.eof, a.reset, b.reset)
		}
		// a is only shut for writing, so its retransmit chain runs on; b is
		// closed, so its keepalive chain ends without a give-up.
		if !a.timedOut || b.timedOut {
			t.Errorf("after 2000 s: a.timedOut=%v (want true) b.timedOut=%v (want false)", a.timedOut, b.timedOut)
		}
		wantAt(t, s, "conn=1 retransmit timeout at n0.0", 925.6)
		wantSimTrace(t, "close after cut", s, "timeout at n1.0", false)
	})
	t.Run("close linux with unread data", func(t *testing.T) {
		s, a, b := cut(t)
		s.cfg.Net.Close = CloseLinux
		a.rbuf = []byte("abc")
		n := len(s.evq)
		s.closeLinux(a)
		if len(s.evq) != n || !a.closed || !a.rstSent {
			t.Errorf("CloseLinux close queued %d events (want 0): closed=%v rstSent=%v", len(s.evq)-n, a.closed, a.rstSent)
		}
		wantSimTrace(t, "close linux", s, "conn=1 close by n0.0: RST (unread 3B)", true)
		pfLoop(s, sec(2000))
		if b.reset {
			t.Errorf("the RST crossed the cut")
		}
		wantAt(t, s, "conn=1 keepalive timeout at n1.0", 151)
	})
	t.Run("partition", func(t *testing.T) {
		s, a, b := cut(t)
		s.parts = []Partition{{From: 2 * time.Second, To: 3000 * time.Second, Side: []int{1}}}
		chains(t, s, a, b)
	})
	t.Run("window off", func(t *testing.T) {
		s, a, b := cut(t)
		s.arm.armed = false // Off: no new cut can be drawn, and the socket stays half-open
		chains(t, s, a, b)
	})
	t.Run("peer writes", func(t *testing.T) {
		s, a, b := cut(t)
		pfLoop(s, sec(11))
		s.send(b, []byte("resp")) // its keepalive chain stands down for a retransmit chain
		pfLoop(s, sec(2000))
		if !a.timedOut || !b.timedOut {
			t.Fatalf("after 2000 s: a.timedOut=%v b.timedOut=%v", a.timedOut, b.timedOut)
		}
		wantAt(t, s, "conn=1 retransmit timeout at n0.0", 925.6)
		wantAt(t, s, "conn=1 retransmit timeout at n1.0", 935.6)
		wantSimTrace(t, "peer writes", s, "keepalive timeout at n1.0", false)
	})
	testHalfMatrixPeerAtCut(t)
	t.Run("keepalive off", func(t *testing.T) {
		s, a, b := halfSim(halfCut())
		s.cfg.Net.KeepAlive = -1
		s.send(a, []byte("req"))
		pfLoop(s, sec(3000))
		if !a.timedOut || b.timedOut {
			t.Errorf("KeepAlive -1 after 3000 s: a.timedOut=%v (want true) b.timedOut=%v (want false)", a.timedOut, b.timedOut)
		}
		wantSimTrace(t, "keepalive off", s, "keepalive", false)
	})
	t.Run("branch refused", func(t *testing.T) {
		s := &Sim{cfg: Config{RunSpec: RunSpec{Arm: halfPlan(halfCut()), Branch: &Branch{At: time.Second}}}}
		if err := s.armInit(); err == nil || !strings.Contains(err.Error(), "does not support a branch re-seed") {
			t.Errorf("armInit with a branch and HalfOpenProb: %v, want refused", err)
		}
	})
}

// testHalfMatrixPeerAtCut is the matrix cell "the peer's socket at the cut":
// what the cut itself queues. It always queues the sender's first retransmit
// tick, and the first keepalive tick only for an idle peer whose socket is
// active; a peer already closed, reset, retransmitting or dead gets none
// (fireTimer would drop that tick when it came due).
func testHalfMatrixPeerAtCut(t *testing.T) {
	t.Run("peer at the cut", func(t *testing.T) {
		for _, c := range []struct {
			name string
			set  func(s *Sim, b *endpoint)
			keep bool // the peer gets the first keepalive tick
		}{
			{"active", func(*Sim, *endpoint) {}, true},
			{"closed", func(_ *Sim, b *endpoint) { b.closed = true }, false},
			{"reset", func(_ *Sim, b *endpoint) { b.reset = true }, false},
			{"retransmitting", func(s *Sim, b *endpoint) { s.armRetrans(b) }, false},
			{"owner dead", func(_ *Sim, b *endpoint) { b.owner.state = stDead }, false},
		} {
			t.Run(c.name, func(t *testing.T) {
				s, a, b := halfSim(halfCut())
				c.set(s, b)
				n := len(s.evq)
				s.send(a, []byte("req"))
				if !a.halfOpen || !b.halfOpen {
					t.Fatalf("not cut: a.halfOpen=%v b.halfOpen=%v", a.halfOpen, b.halfOpen)
				}
				keep := 0
				for _, e := range s.evq[n:] {
					if e.kind == evTimer && e.idx == timerKeepAlive && e.b == b {
						keep++
					}
				}
				want := 1 // the sender's retransmit tick
				if c.keep {
					want = 2
				}
				if got := len(s.evq) - n; got != want || keep != want-1 {
					t.Errorf("the cut queued %d events (%d keepalive ticks for the peer), want %d (%d)", got, keep, want, want-1)
				}
			})
		}
	})
}

// TestHalfOpenPeerNodeGone: once the connection is half-open, the peer
// node's plain kill, its restart, a power loss and restart, and a silent
// power loss all send the surviving writer no FIN or RST (sendRST and
// silentClose cross no path): its read still fails with ETIMEDOUT at the
// 924.6 s retransmit give-up, never with the RST a live or restarted
// kernel would answer.
func TestHalfOpenPeerNodeGone(t *testing.T) {
	for _, c := range []struct {
		name  string
		kills []Kill
		pl    PowerLossMode
	}{
		{"kill", []Kill{{Node: 0, At: 2 * time.Second}}, PowerLossReset},
		{"kill and restart", []Kill{{Node: 0, At: 2 * time.Second, RestartAt: 3 * time.Second}}, PowerLossReset},
		{"power loss and restart", []Kill{{Node: 0, At: 2 * time.Second, RestartAt: 3 * time.Second, PowerLoss: true}}, PowerLossReset},
		{"silent power loss", []Kill{{Node: 0, At: 2 * time.Second, RestartAt: 3 * time.Second, PowerLoss: true}}, PowerLossSilent},
	} {
		cf := halfCfg(1, 1000*time.Second, halfPlan(halfCut()), nil)
		cf.Kills, cf.Net.PowerLoss = c.kills, c.pl
		r := runHalf(t, cf)
		wantGuest(t, c.name, r, "n1.0", "READ c1 ", "READ c1 timedout n=0 t=925")
		wantTrace(t, c.name, r, "retransmit timeout at n1.0", true)
		for _, line := range []string{"RST to n1.0", "FIN to n1.0", "answered by RST", "| READ c1 reset", "| READ c1 eof"} {
			wantTrace(t, c.name, r, line, false)
		}
	}
}

// TestHalfOpenInFlightReset: an evReset queued before the cut (from net-reset
// at segment arrival time, or from net-loss at now+RTO) is dropped when it
// fires on a half-open connection: neither end gets ECONNRESET, both run
// their timer chains to ETIMEDOUT (the net-loss end, whose lost segment
// stays unacknowledged, a retransmit chain), and a post-cut write or FIN on the
// net-loss sender still obeys half-open semantics (retransmit chain, local
// wrShut, no RST).
func TestHalfOpenInFlightReset(t *testing.T) {
	sec := func(f float64) int64 { return int64(f * float64(time.Second)) }
	t.Run("net-reset in flight", func(t *testing.T) {
		s, a, b := halfSim(
			FaultEvent{Kind: FNetReset, Nodes: []int{0}, Op: 0},
			FaultEvent{Kind: FNetHalfOpen, Nodes: []int{0}, Op: 1},
		)
		s.send(a, []byte("first")) // op 0: queues evReset at 1.001 s
		s.send(a, []byte("req"))   // op 1: cuts half-open at 1.0 s
		pfLoop(s, sec(2))
		if a.reset || b.reset {
			t.Fatalf("in-flight net-reset crossed the cut: a.reset=%v b.reset=%v\n%s", a.reset, b.reset, tail(s.trace.Bytes(), 40))
		}
		pfLoop(s, sec(2000))
		if !a.timedOut || !b.timedOut || a.reset || b.reset {
			t.Fatalf("after 2000 s: a(timedOut=%v reset=%v) b(timedOut=%v reset=%v)", a.timedOut, a.reset, b.timedOut, b.reset)
		}
		wantAt(t, s, "conn=1 HALF-OPEN 3B n0->n1 (op 1)", 1)
		wantAt(t, s, "conn=1 keepalive timeout at n1.0", 151)
		wantAt(t, s, "conn=1 retransmit timeout at n0.0", 925.6)
		wantSimTrace(t, "net-reset in flight", s, "RST to", false)
	})
	t.Run("net-loss pending reset", func(t *testing.T) {
		s, a, b := halfSim(
			FaultEvent{Kind: FNetLoss, Nodes: []int{1}, Op: 0},
			FaultEvent{Kind: FNetHalfOpen, Nodes: []int{0}, Op: 1},
		)
		s.send(b, []byte("x"))   // op 0: queues evReset at 1.2 s (RTO 200 ms)
		s.send(a, []byte("req")) // op 1: cuts half-open at 1.0 s
		pfLoop(s, sec(2))
		if a.reset || b.reset {
			t.Fatalf("pending net-loss reset fired after cut: a.reset=%v b.reset=%v\n%s", a.reset, b.reset, tail(s.trace.Bytes(), 40))
		}
		pfLoop(s, sec(2000))
		if !a.timedOut || !b.timedOut || a.reset || b.reset {
			t.Fatalf("after 2000 s: a(timedOut=%v reset=%v) b(timedOut=%v reset=%v)", a.timedOut, a.reset, b.timedOut, b.reset)
		}
		wantAt(t, s, "conn=1 retransmit timeout at n1.0", 925.6) // b's lost segment is unacknowledged
		wantAt(t, s, "conn=1 retransmit timeout at n0.0", 925.6)
		wantSimTrace(t, "net-loss pending reset", s, "RST to", false)
		wantSimTrace(t, "net-loss pending reset", s, "keepalive", false)
	})
	t.Run("net-loss peer writes after cut", func(t *testing.T) {
		s, a, b := halfSim(
			FaultEvent{Kind: FNetLoss, Nodes: []int{1}, Op: 0},
			FaultEvent{Kind: FNetHalfOpen, Nodes: []int{0}, Op: 1},
		)
		s.send(b, []byte("x"))   // op 0: sets b.lost, queues evReset at 1.2 s
		s.send(a, []byte("req")) // op 1: cuts half-open at 1.0 s
		pfLoop(s, sec(2))
		s.now = sec(2)
		s.send(b, []byte("more")) // post-cut write on b still runs halfOpenWrite
		wantSimTrace(t, "net-loss peer write", s, "conn=1 half-open discard (4B from n1.0)", true)
		n := len(s.evq)
		s.sendFIN(b)
		if !b.wrShut || len(s.evq) != n {
			t.Errorf("sendFIN on lost+halfOpen peer: wrShut=%v queued=%d", b.wrShut, len(s.evq)-n)
		}
		pfLoop(s, sec(2000))
		if !a.timedOut || !b.timedOut || a.reset || b.reset {
			t.Fatalf("after 2000 s: a(timedOut=%v reset=%v) b(timedOut=%v reset=%v)", a.timedOut, a.reset, b.timedOut, b.reset)
		}
		wantAt(t, s, "conn=1 retransmit timeout at n0.0", 925.6)
		wantAt(t, s, "conn=1 retransmit timeout at n1.0", 925.6) // from the cut: b's lost segment, not its 2 s write
		for _, line := range []string{"RST to", "FIN to", "keepalive timeout"} {
			wantSimTrace(t, "net-loss peer write", s, line, false)
		}
	})
	t.Run("non-halfopen evReset not held by partition", func(t *testing.T) {
		s, a, b := halfSim(FaultEvent{Kind: FNetReset, Nodes: []int{0}, Op: 0})
		s.parts = []Partition{{From: time.Second + 500*time.Microsecond, To: 10 * time.Second, Side: []int{1}}}
		s.send(a, []byte("x")) // unpartitioned at send: evReset queued at 1.001 s
		pfLoop(s, sec(2))
		if !a.reset || !b.reset {
			t.Fatalf("non-halfopen evReset was held by partition: a.reset=%v b.reset=%v", a.reset, b.reset)
		}
	})
}

// TestHalfOpenPartDrop: PartitionDrops (and other NetConfig axes: CloseLinux,
// PowerLossSilent) never bypass a half-open guard. A post-cut write across an
// active partition under PartitionDrops takes no op number, pushes no segment
// or partDrop resend, and traces the single discard; sendFIN/sendRST push
// nothing; an in-flight partDrop resend due after the cut is dropped silently;
// and timers still run to ETIMEDOUT with no RST or DROP.
func TestHalfOpenPartDrop(t *testing.T) {
	sec := func(f float64) int64 { return int64(f * float64(time.Second)) }
	t.Run("write and close under partition", func(t *testing.T) {
		s, a, b := halfSim(halfCut())
		s.cfg.Net.PartitionDrops = true
		s.send(a, []byte("req"))
		s.parts = []Partition{{From: time.Second, To: 3000 * time.Second, Side: []int{1}}}
		n, segs := len(s.evq), s.arm.segs
		s.send(a, []byte("more"))
		if len(s.evq) != n || s.arm.segs != segs {
			t.Fatalf("post-cut write under partdrop+partition: events %d->%d segs %d->%d", n, len(s.evq), segs, s.arm.segs)
		}
		wantSimTrace(t, "partdrop write", s, "conn=1 half-open discard (4B from n0.0)", true)
		wantSimTrace(t, "partdrop write", s, "DROP", false)
		s.sendFIN(a)
		s.sendRST(b)
		if len(s.evq) != n || !a.wrShut || !b.closed || !b.rstSent {
			t.Fatalf("sendFIN/sendRST under partdrop: events %d->%d wrShut=%v closed=%v rstSent=%v", n, len(s.evq), a.wrShut, b.closed, b.rstSent)
		}
		pfLoop(s, sec(2000))
		if !a.timedOut || a.reset || b.reset {
			t.Fatalf("after 2000 s: a(timedOut=%v reset=%v) b.reset=%v", a.timedOut, a.reset, b.reset)
		}
		wantAt(t, s, "conn=1 retransmit timeout at n0.0", 925.6)
		for _, line := range []string{"DROP", "RST to", "FIN to", "lost to partition"} {
			wantSimTrace(t, "partdrop close", s, line, false)
		}
	})
	t.Run("timers and in-flight resend", func(t *testing.T) {
		s, a, b := halfSim(halfCut())
		s.cfg.Net.PartitionDrops = true
		s.parts = []Partition{{From: 500 * time.Millisecond, To: 900 * time.Millisecond, Side: []int{1}}}
		s.now = sec(0.85)
		s.arm.armed = false
		s.send(b, []byte("hi")) // partDrop queues retx resend at 1.05 s
		s.now = sec(1)
		s.arm.armed = true
		s.send(a, []byte("req")) // cut at 1.0 s, after partition healed
		pfLoop(s, sec(2))
		if len(a.rbuf) != 0 || a.reset || b.reset {
			t.Fatalf("in-flight partdrop resend not dropped: a.rbuf=%q a.reset=%v b.reset=%v", a.rbuf, a.reset, b.reset)
		}
		pfLoop(s, sec(2000))
		if !a.timedOut || !b.timedOut {
			t.Fatalf("after 2000 s under partdrop: a.timedOut=%v b.timedOut=%v", a.timedOut, b.timedOut)
		}
		// b's resend chain (first drop 0.85 s) gives up at its first tick
		// past 0.85+924.6 s: the 925.6 s tick of the chain started at the cut.
		wantAt(t, s, "conn=1 retransmit timeout at n1.0", 925.6)
		wantAt(t, s, "conn=1 retransmit timeout at n0.0", 925.6)
		for _, line := range []string{"deliver", "RST to", "answered by RST", "keepalive"} {
			wantSimTrace(t, "partdrop timers", s, line, false)
		}
	})
	t.Run("write under CloseLinux and PowerLossSilent", func(t *testing.T) {
		s, a, _ := halfSim(halfCut())
		s.cfg.Net.Close = CloseLinux
		s.cfg.Net.PowerLoss = PowerLossSilent
		s.send(a, []byte("req"))
		n, segs := len(s.evq), s.arm.segs
		s.send(a, []byte("more"))
		if len(s.evq) != n || s.arm.segs != segs {
			t.Fatalf("post-cut write under CloseLinux+PowerLossSilent: events %d->%d segs %d->%d", n, len(s.evq), segs, s.arm.segs)
		}
		wantSimTrace(t, "close+pl write", s, "conn=1 half-open discard (4B from n0.0)", true)
	})
}

// TestHalfOpenUnackedPeer: an end the cut leaves with data or a FIN of its
// own unacknowledged runs the tcp_retries2 retransmit chain to ETIMEDOUT
// (Linux runs no keepalive while data is unacknowledged), with KeepAlive -1
// too, where an idle end stays parked: a pending net-loss reset, a
// PartitionDrops resend chain (its budget from its first drop), data, a FIN
// or a net-reset segment in flight. An RST in flight, a resend delivered at
// the cut's instant (its chain over), and the cutter's own
// data in flight towards the peer, leave the peer idle (keepalive).
func TestHalfOpenUnackedPeer(t *testing.T) {
	sec := func(f float64) int64 { return int64(f * float64(time.Second)) }
	unarmed := func(s *Sim, f func()) { s.arm.armed = false; f(); s.arm.armed = true }
	loss := []FaultEvent{{Kind: FNetLoss, Nodes: []int{1}, Op: 0}, {Kind: FNetHalfOpen, Nodes: []int{0}, Op: 1}}
	reset := []FaultEvent{{Kind: FNetReset, Nodes: []int{1}, Op: 0}, {Kind: FNetHalfOpen, Nodes: []int{0}, Op: 1}}
	giveUp := func(s *Sim) { s.cfg.Net.PartDropGiveUp = 1500 * time.Millisecond }
	for _, c := range []struct {
		name string
		ops  []FaultEvent
		ka   time.Duration
		pre  func(s *Sim, a, b *endpoint) // before a's cut segment at 1 s (or later, if pre ran the clock past it)
		aAt  float64                      // a's "retransmit timeout" time, s
		bAt  float64                      // b's "retransmit timeout" time, s; 0 = none
		keep bool                         // b's keepalive timeout 150 s after the cut
	}{
		{"net-loss, keepalive off", loss, -1, func(s *Sim, a, b *endpoint) { s.send(b, []byte("x")) }, 925.6, 925.6, false},
		{"partdrop resend, keepalive off", []FaultEvent{halfCut()}, -1, func(s *Sim, a, b *endpoint) { partDropBefore(s, b) }, 925.6, 925.6, false},
		{"partdrop budget from the first drop", []FaultEvent{halfCut()}, -1, func(s *Sim, a, b *endpoint) { giveUp(s); partDropBefore(s, b) }, 925.6, 2.4, false},
		{"cutter's own resend chain", []FaultEvent{halfCut()}, -1, func(s *Sim, a, b *endpoint) { giveUp(s); partDropBefore(s, a) }, 2.4, 0, false},
		{"data in flight, keepalive off", []FaultEvent{halfCut()}, -1, func(s *Sim, a, b *endpoint) { unarmed(s, func() { s.send(b, []byte("hi")) }) }, 925.6, 925.6, false},
		// Both ends' data in flight, in both send orders: the queue scan
		// finds b's segment whether it is first or last in s.evq.
		{"cutter's then peer's data in flight", []FaultEvent{halfCut()}, -1, func(s *Sim, a, b *endpoint) {
			unarmed(s, func() { s.send(a, []byte("hi")); s.send(b, []byte("hi")) })
		}, 925.6, 925.6, false},
		{"peer's then cutter's data in flight", []FaultEvent{halfCut()}, -1, func(s *Sim, a, b *endpoint) {
			unarmed(s, func() { s.send(b, []byte("hi")); s.send(a, []byte("hi")) })
		}, 925.6, 925.6, false},
		{"FIN in flight", []FaultEvent{halfCut()}, 0, func(s *Sim, a, b *endpoint) { unarmed(s, func() { s.sendFIN(b) }) }, 925.6, 925.6, false},
		{"net-reset segment in flight", reset, -1, func(s *Sim, a, b *endpoint) { s.send(b, []byte("x")) }, 925.6, 925.6, false},
		{"RST in flight is no data", []FaultEvent{halfCut()}, 0, func(s *Sim, a, b *endpoint) { s.push(s.now+sec(0.0005), &event{kind: evRST, a: b, b: a}) }, 925.6, 0, true},
		{"cutter's data in flight", []FaultEvent{halfCut()}, 0, func(s *Sim, a, b *endpoint) { unarmed(s, func() { s.send(a, []byte("hi")) }) }, 925.6, 0, true},
		{"idle, keepalive off", []FaultEvent{halfCut()}, -1, func(*Sim, *endpoint, *endpoint) {}, 925.6, 0, false},
		// b's resend was delivered at 1.05 s, the instant of the cut: its
		// chain is over (retxAt == now) and b is idle again (a read the data).
		{"resend delivered at the cut instant", []FaultEvent{halfCut()}, 0, func(s *Sim, a, b *endpoint) {
			giveUp(s)
			partDropBefore(s, b)
			pfLoop(s, int64(1050*time.Millisecond))
			if string(a.rbuf) != "hi" {
				panic(fmt.Sprintf("b's resend not delivered by 1.05 s: a.rbuf=%q", a.rbuf))
			}
			a.rbuf = nil
		}, 925.65, 0, true},
		// The resend is due at the cut's instant (retxAt == now) and still
		// queued: Sim.loop pops one event per step, so an earlier event of
		// 1.05 s can run the cutter first. The chain is live, so its budget
		// counts from the first drop at 0.85 s (2.35 s; tick at 2.45 s).
		{"peer's resend due at the cut, still queued", []FaultEvent{halfCut()}, -1, func(s *Sim, a, b *endpoint) {
			giveUp(s)
			partDropBefore(s, b)
			s.now = int64(1050 * time.Millisecond)
		}, 925.65, 2.45, false},
		{"cutter's resend due at the cut, still queued", []FaultEvent{halfCut()}, -1, func(s *Sim, a, b *endpoint) {
			giveUp(s)
			partDropBefore(s, a)
			s.now = int64(1050 * time.Millisecond)
		}, 2.45, 0, false},
		// b's chain backed off across a one-way cut to 2.35 s, where its
		// 1.5 s budget is spent; a cuts at 2.35 s before b's resend pops:
		// b gives up at its first tick, not 924.6 s later.
		{"peer's spent budget, resend due at the cut", []FaultEvent{halfCut()}, -1, func(s *Sim, a, b *endpoint) {
			giveUp(s)
			s.cfg.Net.PartitionDrops = true
			s.parts = []Partition{{From: 500 * time.Millisecond, To: 10 * time.Second, Side: []int{1}, OneWay: true}}
			s.now = int64(850 * time.Millisecond)
			unarmed(s, func() { s.send(b, []byte("hi")) })
			pfLoop(s, int64(2340*time.Millisecond))
			if b.retxAt != int64(2350*time.Millisecond) {
				panic(fmt.Sprintf("setup: b.retxAt=%v, want 2.35s", time.Duration(b.retxAt)))
			}
			s.now = int64(2350 * time.Millisecond)
		}, 926.95, 2.55, false},
		// b's segment lost to net-drop (e.dropped) is unacknowledged too.
		{"net-drop segment in flight", []FaultEvent{{Kind: FNetDrop, Nodes: []int{1}, Op: 0}, {Kind: FNetHalfOpen, Nodes: []int{0}, Op: 1}}, -1, func(s *Sim, a, b *endpoint) {
			s.send(b, []byte("x"))
			for _, e := range s.evq {
				if e.a == b && e.dropped {
					return
				}
			}
			panic("setup: no dropped segment of b queued")
		}, 925.6, 925.6, false},
		// Data in flight on another connection between the same nodes
		// leaves conn 1's b idle: the scan matches the endpoint, not its node.
		{"other connection's data in flight", []FaultEvent{halfCut()}, 0, func(s *Sim, a, b *endpoint) {
			c := &endpoint{owner: s.nodes[0], conn: 2}
			d := &endpoint{owner: s.nodes[1], conn: 2}
			c.peer, d.peer = d, c
			unarmed(s, func() { s.send(d, []byte("hi")) })
		}, 925.6, 0, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, a, b := halfSim(c.ops...)
			s.cfg.Net.KeepAlive = c.ka
			c.pre(s, a, b)
			s.now = max(s.now, sec(1))
			cutAt := float64(s.now) / float64(time.Second)
			s.send(a, []byte("req"))
			if !a.halfOpen || !b.halfOpen {
				t.Fatalf("not cut: a.halfOpen=%v b.halfOpen=%v\n%s", a.halfOpen, b.halfOpen, tail(s.trace.Bytes(), 20))
			}
			pfLoop(s, sec(3000))
			if a.reset || b.reset || len(a.rbuf) != 0 || len(b.rbuf) != 0 || a.eof || b.eof {
				t.Fatalf("something crossed the cut: a(reset=%v rbuf=%q eof=%v) b(reset=%v rbuf=%q eof=%v)", a.reset, a.rbuf, a.eof, b.reset, b.rbuf, b.eof)
			}
			wantAt(t, s, "conn=1 retransmit timeout at n0.0", c.aAt)
			if want := c.bAt != 0 || c.keep; b.timedOut != want {
				t.Fatalf("after 3000 s: b.timedOut=%v, want %v\n%s", b.timedOut, want, tail(s.trace.Bytes(), 20))
			}
			if c.bAt != 0 {
				wantAt(t, s, "conn=1 retransmit timeout at n1.0", c.bAt)
			} else {
				wantSimTrace(t, c.name, s, "retransmit timeout at n1.0", false)
			}
			if c.keep {
				wantAt(t, s, "conn=1 keepalive timeout at n1.0", cutAt+150)
			} else {
				wantSimTrace(t, c.name, s, "keepalive", false)
			}
		})
	}
}

// TestHalfOpenUnackedPeerScan pins the two neighbours of unackedGiveUp's
// queue scan, each with a full run of both half-open chains:
//
//   - net-drop segment in flight: a segment a net-drop fault dropped (its
//     queued event is the retransmit's arrival, e.dropped true) is still
//     unacknowledged at the cut, so b runs the retransmit chain to
//     ETIMEDOUT. Mutant rv3-scan-skip-dropped (the queued case also
//     requires !e.dropped) leaves b idle: with KeepAlive -1 it never gives
//     up, and no "retransmit timeout at n1.0" is traced.
//   - other connection's data in flight: data in flight on conn 2 of b's
//     node must not make conn 1's idle b look unacknowledged; b runs the
//     keepalive chain only (timeout at 151 s). Mutant rv3-scan-same-node
//     (the scan's skip case keyed on the owner node instead of the
//     endpoint) starts b's retransmit chain from conn 2's segment.
func TestHalfOpenUnackedPeerScan(t *testing.T) {
	sec := func(f float64) int64 { return int64(f * float64(time.Second)) }
	// b's segment dropped by net-drop (e.dropped; its event is the RTO
	// retransmit's arrival) is unacknowledged at the cut.
	t.Run("net-drop segment in flight", func(t *testing.T) {
		s, a, b := halfSim(FaultEvent{Kind: FNetDrop, Nodes: []int{1}, Op: 0}, FaultEvent{Kind: FNetHalfOpen, Nodes: []int{0}, Op: 1})
		s.cfg.Net.KeepAlive = -1
		s.send(b, []byte("x"))
		found := false
		for _, e := range s.evq {
			if e.a == b && e.dropped {
				found = true
			}
		}
		if !found {
			t.Fatalf("setup: no dropped segment of b queued\n%s", tail(s.trace.Bytes(), 20))
		}
		s.send(a, []byte("req"))
		if !a.halfOpen {
			t.Fatalf("not cut\n%s", tail(s.trace.Bytes(), 20))
		}
		pfLoop(s, sec(3000))
		if !b.timedOut || b.reset || len(a.rbuf) != 0 {
			t.Fatalf("b(timedOut=%v reset=%v) a.rbuf=%q\n%s", b.timedOut, b.reset, a.rbuf, tail(s.trace.Bytes(), 20))
		}
		wantAt(t, s, "conn=1 retransmit timeout at n1.0", 925.6)
	})
	// b's node has data in flight on ANOTHER connection (conn 2); conn 1's
	// b is idle and must run the keepalive chain only.
	t.Run("other connection's data in flight", func(t *testing.T) {
		s, a, _ := halfSim(halfCut())
		c := &endpoint{owner: s.nodes[0], conn: 2}
		d := &endpoint{owner: s.nodes[1], conn: 2}
		c.peer, d.peer = d, c
		s.arm.armed = false
		s.send(d, []byte("hi"))
		s.arm.armed = true
		s.send(a, []byte("req"))
		if !a.halfOpen || c.halfOpen || d.halfOpen {
			t.Fatalf("cut: a=%v c=%v d=%v\n%s", a.halfOpen, c.halfOpen, d.halfOpen, tail(s.trace.Bytes(), 20))
		}
		pfLoop(s, sec(3000))
		wantSimTrace(t, "other conn", s, "conn=1 retransmit timeout at n1.0", false)
		wantAt(t, s, "conn=1 keepalive timeout at n1.0", 151)
	})
}

// TestHalfOpenFINAfterCut: an idle peer that shuts its write side
// (sock_shutdown SHUT_WR, sendFIN) after the cut leaves a FIN
// unacknowledged, so it runs the retransmit chain from that FIN, as at the
// cut (Linux's FIN_WAIT_1: tcp_retries2, no keepalive), with keepalive off
// or on. A second shutdown sends no FIN, so a peer whose FIN was delivered
// before the cut stays idle; and a close (closeFIN, closeLinux) arms no
// chain on the gone socket.
func TestHalfOpenFINAfterCut(t *testing.T) {
	sec := func(f float64) int64 { return int64(f * float64(time.Second)) }
	timers := func(s *Sim, x *endpoint) (n int) {
		for _, e := range s.evq {
			if e.kind == evTimer && e.b == x {
				n++
			}
		}
		return n
	}
	for _, c := range []struct {
		name  string
		ka    time.Duration
		pre   func(s *Sim, a, b *endpoint) // before a's cut segment at 1 s
		post  func(s *Sim, b *endpoint)    // at 2 s
		bAt   float64                      // b's "retransmit timeout" time, s; 0 = none
		keep  bool                         // b's keepalive timeout at 151 s
		quiet bool                         // no timer of b queued right after post
	}{
		{"shutdown, keepalive off", -1, nil, func(s *Sim, b *endpoint) { s.sendFIN(b) }, 926.6, false, false},
		{"shutdown, keepalive on", 0, nil, func(s *Sim, b *endpoint) { s.sendFIN(b) }, 926.6, false, false},
		{"second shutdown sends no FIN", 0, func(s *Sim, a, b *endpoint) {
			s.arm.armed = false
			s.sendFIN(b)
			pfLoop(s, sec(0.5))
			s.arm.armed = true
			if !a.eof {
				panic("setup: b's FIN not delivered before the cut")
			}
		}, func(s *Sim, b *endpoint) { s.sendFIN(b) }, 0, true, false},
		{"close", -1, nil, func(s *Sim, b *endpoint) { s.closeFIN(b) }, 0, false, true},
		{"close linux", -1, nil, func(s *Sim, b *endpoint) { s.closeLinux(b) }, 0, false, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, a, b := halfSim(halfCut())
			s.cfg.Net.KeepAlive = c.ka
			if c.pre != nil {
				s.now = 0
				c.pre(s, a, b)
				s.now = sec(1)
			}
			s.send(a, []byte("req"))
			if !b.halfOpen {
				t.Fatalf("not cut\n%s", tail(s.trace.Bytes(), 20))
			}
			pfLoop(s, sec(2))
			s.now = sec(2)
			c.post(s, b)
			if got := timers(s, b); c.quiet && got != 0 {
				t.Fatalf("a close queued %d timers for b, want 0", got)
			}
			pfLoop(s, sec(3000))
			if c.bAt != 0 {
				wantAt(t, s, "conn=1 retransmit timeout at n1.0", c.bAt)
			} else {
				wantSimTrace(t, c.name, s, "retransmit timeout at n1.0", false)
			}
			if c.keep {
				wantAt(t, s, "conn=1 keepalive timeout at n1.0", 151)
			} else {
				wantSimTrace(t, c.name, s, "keepalive", false)
			}
			if want := c.bAt != 0 || c.keep; b.timedOut != want {
				t.Fatalf("after 3000 s: b.timedOut=%v, want %v\n%s", b.timedOut, want, tail(s.trace.Bytes(), 20))
			}
		})
	}
}

// TestHalfOpenUnackedGiveUpScan feeds unackedGiveUp every order of a queue
// holding x's resend due now (retxAt == now), x's other segment, and the
// same two of another endpoint on x's node: x's resend wins wherever it
// sits, another endpoint's events never count, and x's segment alone counts
// tcpRetransTimeout from now.
func TestHalfOpenUnackedGiveUpScan(t *testing.T) {
	s, _, x := halfSim(halfCut())
	s.cfg.Net.PartDropGiveUp = 1500 * time.Millisecond
	o := &endpoint{owner: x.owner, conn: 2}
	x.retxAt, x.retxFrom = s.now, s.now-int64(time.Second)
	o.retxAt, o.retxFrom = s.now, s.now-int64(2*time.Second)
	budget := x.retxFrom + int64(1500*time.Millisecond)
	fresh := s.now + int64(tcpRetransTimeout)
	xr := &event{kind: evDeliver, a: x, retx: true}
	xd := &event{kind: evFIN, a: x}
	or := &event{kind: evDeliver, a: o, retx: true}
	od := &event{kind: evDeliver, a: o}
	for _, c := range []struct {
		name string
		evs  []*event
		want int64 // 0 = idle
	}{
		{"resend and segment", []*event{xr, xd, or, od}, budget},
		{"segment alone", []*event{xd, or, od}, fresh},
		{"other endpoint only", []*event{or, od}, 0},
	} {
		perms(c.evs, func(evs []*event) {
			s.evq = evs
			got, ok := s.unackedGiveUp(x)
			if !ok {
				got = 0
			}
			if got != c.want {
				t.Errorf("%s, order %v: giveUp=%d ok=%v, want %d", c.name, evKinds(evs, x), got, ok, c.want)
			}
		})
	}
}

func perms(evs []*event, f func([]*event)) {
	if len(evs) <= 1 {
		f(append([]*event(nil), evs...))
		return
	}
	for i := range evs {
		rest := append(append([]*event(nil), evs[:i]...), evs[i+1:]...)
		perms(rest, func(p []*event) { f(append([]*event{evs[i]}, p...)) })
	}
}

func evKinds(evs []*event, x *endpoint) []string {
	var out []string
	for _, e := range evs {
		out = append(out, fmt.Sprintf("own=%v retx=%v", e.a == x, e.retx))
	}
	return out
}

// partDropBefore starts x's PartitionDrops resend chain before the cut at
// 1 s: x's segment, sent unarmed at 0.85 s across a partition that heals at
// 0.9 s, is dropped and due again at 1.05 s (RTO 200 ms), so the chain
// (first drop 0.85 s) is live at the cut and its resend is in flight.
func partDropBefore(s *Sim, x *endpoint) {
	s.cfg.Net.PartitionDrops = true
	s.parts = []Partition{{From: 500 * time.Millisecond, To: 900 * time.Millisecond, Side: []int{1}}}
	s.now = int64(850 * time.Millisecond)
	s.arm.armed = false
	s.send(x, []byte("hi"))
	s.arm.armed = true
}

// TestHalfOpenPlanEventFallback: planEvent names the untaken plan event by
// kind and op, preferring the one planned on the refusing node, else the
// first of that kind and op in plan order (not a later one), else a
// synthetic ID -1 event on the refusing node.
func TestHalfOpenPlanEventFallback(t *testing.T) {
	s := &Sim{cfg: Config{RunSpec: RunSpec{Arm: &Arm{Ops: []FaultEvent{
		{ID: 0, Kind: FNetHalfOpen, Op: 2, Nodes: []int{1}},
		{ID: 1, Kind: FNetHalfOpen, Op: 2, Nodes: []int{2}},
		{ID: 2, Kind: FNetHalfOpen, Op: 2, Nodes: []int{0}},
		{ID: 3, Kind: FDiskENOSPC, Op: 5, Nodes: []int{1}},
		{ID: 4, Kind: FNetHalfOpen, Op: 5, Nodes: []int{1}},
		{ID: 5, Kind: FNetHalfOpen, Op: 5, Nodes: []int{2}},
	}}}}}
	for _, c := range []struct {
		op, node int
		want     int
	}{
		{2, 0, 2},  // the refusing node's own event, though not the first
		{2, 3, 0},  // no event on node 3: the first of kind and op
		{5, 0, 4},  // the first net-halfopen at op 5, not the disk-enospc before it
		{7, 0, -1}, // none at op 7
	} {
		if got := s.planEvent(c.op, FNetHalfOpen, c.node); got.ID != c.want || got.Kind != FNetHalfOpen || got.Op != c.op {
			t.Errorf("planEvent(%d, net-halfopen, %d) = %+v, want ID %d", c.op, c.node, got, c.want)
		}
	}
	if got := s.planEvent(7, FNetHalfOpen, 3); fmt.Sprint(got.Nodes) != "[3]" {
		t.Errorf("synthetic event nodes = %v, want [3]", got.Nodes)
	}
}
