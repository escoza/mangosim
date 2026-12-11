package host

import (
	"bytes"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"
)

// With NetConfig.SYNReturn on, the handshake needs the path back (synLost): a SYN that reaches a server
// whose path back to the client is cut is not accepted, because the
// SYN-ACK (or, from a closed port, the RST) is lost. The client retransmits
// on synWait's schedule (sends at 0, 1, 2, 3, 4, 5, 7, 11, 19 s after the
// first) and connects at the first send that finds both directions open.
// Measured on Linux 6.18 with the SYN-ACK direction dropped for 2.5, 5.5 and
// 12 s: connect and accept both return 3, 7 and 19 s after the first SYN.
// n0 is the netrealism server, n1 the client that dials at 2 s; a one-way
// partition with Side [0] cuts n0 -> n1 only.

// retNet is the tests' network with NetConfig.SYNReturn set to on.
func retNet(on bool) NetConfig {
	nc := npNet(PowerLossSilent, 0)
	nc.SYNReturn = on
	return nc
}

// retCut is a one-way cut of n0 -> n1 (the SYN-ACK direction) over [from, to).
func retCut(from, to time.Duration) Partition {
	return Partition{From: from, To: to, Side: []int{0}, OneWay: true}
}

// lineTime is the virtual time of the first trace line holding sub, or -1.
func lineTime(tr []byte, sub string) int64 {
	for _, l := range bytes.Split(tr, []byte("\n")) {
		if !bytes.Contains(l, []byte(sub)) {
			continue
		}
		f := strings.Fields(string(l))
		if len(f) == 0 {
			return -1
		}
		sec, ns, ok := strings.Cut(f[0], ".")
		a, err1 := strconv.ParseInt(sec, 10, 64)
		b, err2 := strconv.ParseInt(ns, 10, 64)
		if !ok || err1 != nil || err2 != nil {
			return -1
		}
		return a*1e9 + b
	}
	return -1
}

// synAckLost is the trace text of send k's lost SYN-ACK.
func synAckLost(k int) string { return fmt.Sprintf("SYN-ACK lost to partition (send %d)", k) }

// TestSYNReturnCutCells: the spike's three cells, held and dropped
// partition modes alike. The first SYN arrives at about 2.003 s inside a
// return cut that heals 2.5, 5.5 or 12 s after 2 s; the server's accept
// queue stays empty (no "SYN arrived") until the retransmit 3, 7 or 19 s
// after the first arrival, which connects, and n1 reads "hello" then.
func TestSYNReturnCutCells(t *testing.T) {
	for _, c := range []struct {
		cut        time.Duration // the return cut lasts [1 s, 2 s + cut)
		after, mis int           // connect this many s after the first SYN; SYN-ACKs lost
	}{
		{2500 * time.Millisecond, 3, 3},
		{5500 * time.Millisecond, 7, 6},
		{12 * time.Second, 19, 8},
	} {
		for _, drops := range []bool{false, true} {
			what := fmt.Sprintf("return cut %v drops=%v", c.cut, drops)
			nc := retNet(true)
			nc.PartitionDrops = drops
			nc.Partitions = []Partition{retCut(time.Second, 2*time.Second+c.cut)}
			r := npRun(t, npBound(t, npCfg(1, "dial", nc, 60*time.Second, []string{"-at", "2s"})))
			wantFinalT(t, what, r, 1, "ok n=5", 2+c.after, 2+c.after)
			wantTrace(t, what, r, synAckLost(c.mis), true)
			wantTrace(t, what, r, synAckLost(c.mis+1), false)
			first, arr := lineTime(r.Trace, synAckLost(1)), lineTime(r.Trace, "SYN arrived at")
			if n := bytes.Count(r.Trace, []byte("SYN arrived at")); n != 1 || first < 0 || arr-first != int64(c.after)*1e9 {
				t.Errorf("%s: %d SYN arrived lines, first SYN at %v, connect at %v: want one connect %d s after the first SYN\n%s",
					what, n, time.Duration(first), time.Duration(arr), c.after, tail(r.Trace, 30))
			}
		}
	}
}

// TestSYNReturnCutDataWaits: n1 writes "x" right after its dial returns,
// while the SYN-ACK is lost. The byte waits behind the SYN (behindSYN) and
// reaches n0 only after the connect at 5 s, in order: no delivery before the
// SYN arrives, n0 reads "x", n1 reads "hello".
func TestSYNReturnCutDataWaits(t *testing.T) {
	for _, drops := range []bool{false, true} {
		what := fmt.Sprintf("dial+write drops=%v", drops)
		nc := retNet(true)
		nc.PartitionDrops = drops
		nc.Partitions = []Partition{retCut(time.Second, 4500*time.Millisecond)}
		r := npRun(t, npBound(t, npCfg(1, "dialw", nc, 60*time.Second, []string{"-at", "2s"})))
		wantFinalT(t, what, r, 1, "w=ok ok n=5", 5, 5)
		wantFinal(t, what, r, 0, `srv got="x" ok`)
		wantTrace(t, what, r, synAckLost(3), true)
		syn, dl := bytes.Index(r.Trace, []byte("SYN arrived at")), bytes.Index(r.Trace, []byte(" deliver "))
		if syn < 0 || dl < syn {
			t.Errorf("%s: first deliver at %d, SYN arrived at %d: want every delivery after the connect\n%s", what, dl, syn, tail(r.Trace, 30))
		}
	}
}

// TestSYNReturnCutTimesOut: a return cut longer than the SYN budget: every
// one of the 11 sends loses its SYN-ACK and the connect fails with
// ETIMEDOUT 131 s after the first SYN (virtual 133 s); n0 never accepts.
func TestSYNReturnCutTimesOut(t *testing.T) {
	nc := retNet(true)
	nc.Partitions = []Partition{retCut(time.Second, 190*time.Second)}
	r := npRun(t, npBound(t, npCfg(1, "dial", nc, 200*time.Second, []string{"-at", "2s"})))
	wantFinalT(t, "return cut past the budget", r, 1, "timedout n=0", 133, 133)
	wantTrace(t, "return cut past the budget", r, synAckLost(11), true)
	wantTrace(t, "return cut past the budget", r, synAckLost(12), false)
	wantTrace(t, "return cut past the budget", r, "SYN timeout at n1.0", true)
	wantTrace(t, "return cut past the budget", r, "SYN arrived at", false)
}

// TestSYNReturnCutClientCloses: n1 closes right after its dial returns. The
// first SYN-ACK is lost, the retransmit is never sent (the client closed in
// SYN_SENT), and n0 never sees the connection.
func TestSYNReturnCutClientCloses(t *testing.T) {
	nc := retNet(true)
	nc.Partitions = []Partition{retCut(time.Second, 4500*time.Millisecond)}
	r := npRun(t, npBound(t, npCfg(1, "dialc", nc, 20*time.Second, []string{"-at", "2s", "-linger", "10s"})))
	f, _ := finalsFor(t, r, 2)
	if got, ok := f[0]; ok {
		t.Errorf("n0 FINAL %q, want none (no accept)\n%s", got, tail(r.Trace, 30))
	}
	wantTrace(t, "close during a return cut", r, synAckLost(1), true)
	wantTrace(t, "close during a return cut", r, synAckLost(2), false)
	wantTrace(t, "close during a return cut", r, "SYN retransmit stopped: n1.0 closed", true)
	wantTrace(t, "close during a return cut", r, "SYN arrived at", false)
	wantTrace(t, "close during a return cut", r, " deliver ", false)
}

// TestSYNReturnCutClosedPort: n0 listens only at 100 s. A dial at 2 s across
// a return cut is not refused at once (dial needs the reply, and the reply
// is cut): the RST of each send is lost like a SYN-ACK, and the refusal
// comes at the first send after the heal, 3 s after the first.
func TestSYNReturnCutClosedPort(t *testing.T) {
	nc := retNet(true)
	nc.Partitions = []Partition{retCut(time.Second, 4500*time.Millisecond)}
	r := npRun(t, npBound(t, npCfg(1, "dial", nc, 50*time.Second, []string{"-at", "2s", "-ldelay", "100s"})))
	wantFinalT(t, "closed port, return cut", r, 1, "reset n=0", 5, 5)
	wantTrace(t, "closed port, return cut", r, synAckLost(3), true)
	wantTrace(t, "closed port, return cut", r, synAckLost(4), false)
	first, ref := lineTime(r.Trace, synAckLost(1)), lineTime(r.Trace, "refused at arrival")
	if first < 0 || ref-first != 3e9 {
		t.Errorf("first SYN at %v, refused at %v: want the refusal 3 s after the first SYN\n%s", time.Duration(first), time.Duration(ref), tail(r.Trace, 30))
	}
}

// TestSYNReturnCutAfterForwardCut: n1 -> n0 is cut until 3 s, so the
// first SYN is held to about 3 s; n0 -> n1 is then cut until 5.5 s. The
// held SYN and the retransmits at about 4 and 5 s lose their SYN-ACK;
// the one at about 6 s connects (FINAL t= rounds to whole seconds).
func TestSYNReturnCutAfterForwardCut(t *testing.T) {
	nc := retNet(true)
	nc.Partitions = []Partition{
		{From: time.Second, To: 3 * time.Second, Side: []int{1}, OneWay: true},
		retCut(3*time.Second, 5500*time.Millisecond),
	}
	r := npRun(t, npBound(t, npCfg(1, "dial", nc, 60*time.Second, []string{"-at", "2s"})))
	wantFinalT(t, "forward then return cut", r, 1, "ok n=5", 6, 6)
	wantTrace(t, "forward then return cut", r, synAckLost(3), true)
	wantTrace(t, "forward then return cut", r, synAckLost(4), false)
	first, arr := lineTime(r.Trace, synAckLost(1)), lineTime(r.Trace, "SYN arrived at")
	if first < int64(3*time.Second) || arr-first != 3e9 {
		t.Errorf("first SYN at %v, connect at %v: want the held SYN after 3 s and the connect 3 s later\n%s", time.Duration(first), time.Duration(arr), tail(r.Trace, 30))
	}
}

// TestSYNReturnCutPoweredOffFirst: n0 loses power at 1 s (silent) and n0 ->
// n1 is cut too. The powered-off test comes first, so a power-loss run's
// trace is as before the return-path check: every send is lost to the
// powered-off host, none to the cut.
func TestSYNReturnCutPoweredOffFirst(t *testing.T) {
	nc := retNet(true)
	nc.Partitions = []Partition{retCut(time.Second, 190*time.Second)}
	r := npRun(t, npBound(t, npCfg(1, "dial", nc, 200*time.Second, []string{"-at", "2s"}, npPower...)))
	nc.SYNReturn = false
	if off := npRun(t, npBound(t, npCfg(1, "dial", nc, 200*time.Second, []string{"-at", "2s"}, npPower...))); !bytes.Equal(off.Trace, r.Trace) {
		t.Errorf("powered off and return cut: the trace with SYNReturn on differs from the trace with it off")
	}
	wantFinalT(t, "powered off and return cut", r, 1, "timedout n=0", 133, 133)
	wantTrace(t, "powered off and return cut", r, "SYN to powered-off n0.0 lost (send 1)", true)
	wantTrace(t, "powered off and return cut", r, "SYN to powered-off n0.0 lost (send 11)", true)
	wantTrace(t, "powered off and return cut", r, "SYN-ACK lost", false)
}

// TestDialRefusalGuard: dial refuses at once only when the port is closed
// (no listener, or a dead one), neither direction is cut and the target has
// power; otherwise the SYN goes out and the outcome comes on arrival. The
// product of the four conjuncts, plus the return cut's time boundaries and
// a symmetric cut.
func TestDialRefusalGuard(t *testing.T) {
	const s0 = 4 * time.Second
	type row struct {
		lis      string // live, nil, dead
		fwd, ret bool
		off      bool
	}
	var rows []row
	for _, lis := range []string{"live", "nil", "dead"} {
		for _, fwd := range []bool{false, true} {
			for _, ret := range []bool{false, true} {
				for _, off := range []bool{false, true} {
					rows = append(rows, row{lis, fwd, ret, off})
				}
			}
		}
	}
	on := true // NetConfig.SYNReturn of the next dial
	dial := func(lis string, parts []Partition, off bool) uint32 {
		s := liveSim(2, 2, []int{0, 1}, 5*time.Second)
		s.cfg.Net = NetConfig{MinLat: 2 * time.Millisecond, MaxLat: 2 * time.Millisecond, SYNReturn: on}
		s.parts = parts
		s.nodes[1].fds, s.nodes[1].flags = map[int32]*fdEntry{}, map[int32]uint16{}
		s.lis = map[string]*listener{}
		if lis != "nil" {
			s.lis["n0:8080"] = &listener{key: "n0:8080", port: 8080, owner: s.nodes[0], dead: lis == "dead"}
		}
		s.nodes[0].poweredOff = off
		s.now = int64(s0)
		_, errno := s.dial(s.nodes[1], "n0:8080")
		return errno
	}
	// SYNReturn off: the return cut does not stop the refusal (the
	// forward-only guard of origin/main).
	for _, on = range []bool{true, false} {
		for _, r := range rows {
			var parts []Partition
			if r.fwd {
				parts = append(parts, Partition{From: 2 * time.Second, To: 8 * time.Second, Side: []int{1}, OneWay: true})
			}
			if r.ret {
				parts = append(parts, retCut(2*time.Second, 8*time.Second))
			}
			want := uint32(0)
			if r.lis != "live" && !r.fwd && !(r.ret && on) && !r.off {
				want = errnoCONNREFUSED
			}
			if got := dial(r.lis, parts, r.off); got != want {
				t.Errorf("%+v SYNReturn=%v: dial errno %d, want %d", r, on, got, want)
			}
		}
	}
	on = true
	// The return cut [From, To) at now - 1 ns, now and now + 1 ns of each end.
	for _, c := range []struct {
		from, to time.Duration
		refused  bool
	}{
		{s0 + 1, 8 * time.Second, true}, // starts just after now
		{s0, 8 * time.Second, false},    // starts at now
		{s0 - 1, 8 * time.Second, false},
		{time.Second, s0 + 1, false}, // heals just after now
		{time.Second, s0, true},      // heals at now
		{time.Second, s0 - 1, true},
	} {
		want := uint32(0)
		if c.refused {
			want = errnoCONNREFUSED
		}
		if got := dial("nil", []Partition{retCut(c.from, c.to)}, false); got != want {
			t.Errorf("return cut [%v, %v) at %v: dial errno %d, want %d", c.from, c.to, s0, got, want)
		}
	}
	// A symmetric cut holds the SYN (forward) as before: no refusal.
	if got := dial("nil", []Partition{{From: 2 * time.Second, To: 8 * time.Second, Side: []int{0}}}, false); got != 0 {
		t.Errorf("symmetric cut: dial errno %d, want 0", got)
	}
}
