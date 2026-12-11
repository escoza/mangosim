package host

import (
	"container/heap"
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// A power loss takes the kernel's TCP retransmit queue with it (SPEC.md,
// NetConfig.PowerLoss): a segment latencyOp dropped ("drop ... (retransmit
// after") is never retransmitted once its sender lost power before the
// retransmit was due, and neither is what queued behind it. A plain kill
// keeps the queue (the kernel finishes the connection). Guest: tcponce,
// whose n1 sends one SYN, one data segment ("hello") and a FIN to n0 and
// whose n0 prints FINAL read=<verdict>. The runs drop exactly one segment
// with Arm.Ops (nothing else is dropped), 100 ms after "SERVER listening".

// retxNet is the armed network of every run below: ctlNet's latencies and
// an RTO of 200 ms, long enough to lose n1's power inside it.
func retxNet() NetConfig {
	return NetConfig{MinLat: time.Millisecond, MaxLat: 4 * time.Millisecond, RTO: 200 * time.Millisecond}
}

// retxRun runs tcponce under a 30 s wall-clock Config.Ctx: the runs park
// segments for their RTO, and a bug there could re-fire one forever.
func retxRun(t *testing.T, c Config) *Result {
	t.Helper()
	tcponceWasm(t) // build before the deadline starts (a once-only build)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	c.Ctx = ctx
	r, err := Run(tcponceWasm(t), c)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// retxCfg is a tcponce run with ops after "SERVER listening", stopped at
// 1 s, with kills.
func retxCfg(seed uint64, ops []FaultEvent, kills ...Kill) Config {
	c := tcponceCfg(seed, retxNet(), ops)
	c.Kills = kills
	return c
}

// countLine is how many times what appears in tr.
func countLine(tr []byte, what string) int {
	return strings.Count(string(tr), what)
}

// TestPowerLossCancelsRetransmit: one segment of n1->n0 (the data, the SYN
// with the data and the FIN queued behind it, or the FIN) is dropped for
// 200 ms and n1 loses power at 200 ms, before the retransmit is due: the
// dropped segment and what queued behind it never reach n0, which reads the
// power loss's RST instead. With the SYN dropped n0 never sees the
// connection either: the cancelled retransmit was what would have made its
// accept, so n0 has no FINAL line (its accept is still pending when the run
// ends). The same when n1 was plain-killed at 150 ms and loses power while
// its process is down (its kernel's queue dies with the machine). A plain
// kill alone delivers everything, as no fault does: the kernel outlives the
// process. The cancel is the same in either power-loss mode (SPEC.md): the
// Silent rows run it with Net.PowerLoss = PowerLossSilent, where the
// powered-off host sends no RST and n0's read blocks past StopAt.
func TestPowerLossCancelsRetransmit(t *testing.T) {
	dataDrop, synDrop, finDrop := []FaultEvent{ctlOp(FNetDrop, 0)}, []FaultEvent{ctlOp(FSYNDrop, 0)}, []FaultEvent{ctlOp(FFINDrop, 0)}
	power := Kill{Node: 1, At: 200 * time.Millisecond, PowerLoss: true}
	plain := Kill{Node: 1, At: 200 * time.Millisecond}
	plain150 := Kill{Node: 1, At: 150 * time.Millisecond}
	plain175 := Kill{Node: 1, At: 175 * time.Millisecond} // a plain kill of a node already down
	for seed := uint64(1); seed <= 3; seed++ {
		for _, tc := range []struct {
			name        string
			ops         []FaultEvent
			kills       []Kill
			silent      bool   // Net.PowerLoss = PowerLossSilent
			dropped     string // the drop line the run must show once
			killLine    string // a line the run must show ("" none)
			synArrived  bool   // n1's SYN reaches n0
			dataArrived bool   // "hello" reaches n0
			finArrived  bool   // n1's FIN reaches n0
			final       string // n0's FINAL line ("" none)
		}{
			{"data dropped, power loss", dataDrop, []Kill{power}, false, "drop seg n1->n0", "KILL (power loss)", true, false, false, "read=reset"},
			{"SYN dropped, power loss", synDrop, []Kill{power}, false, "drop SYN n1->n0", "KILL (power loss)", false, false, false, ""},
			{"FIN dropped, power loss", finDrop, []Kill{power}, false, "drop FIN n1->n0", "KILL (power loss)", true, true, false, "read=reset"},
			{"data dropped, plain kill", dataDrop, []Kill{plain}, false, "drop seg n1->n0", "KILL\n", true, true, true, "read=eof"},
			{"SYN dropped, plain kill", synDrop, []Kill{plain}, false, "drop SYN n1->n0", "KILL\n", true, true, true, "read=eof"},
			{"FIN dropped, plain kill", finDrop, []Kill{plain}, false, "drop FIN n1->n0", "KILL\n", true, true, true, "read=eof"},
			{"data dropped, no fault", dataDrop, nil, false, "drop seg n1->n0", "", true, true, true, "read=eof"},
			{"data dropped, plain kill while down", dataDrop, []Kill{plain150, plain175}, false, "drop seg n1->n0", "KILL\n", true, true, true, "read=eof"},
			{"data dropped, power loss while down", dataDrop, []Kill{plain150, power}, false, "drop seg n1->n0", "KILL (power loss, process down)", true, false, false, "read=reset"},
			// Silent: the powered-off host sends no RST, so in the live row
			// n0's read blocks past StopAt and no FINAL line prints; the cancel is
			// the same (SPEC.md: a power loss, in either mode, cancels).
			// The power loss at 200 ms meets n1 alive (the live path) in
			// the first row and its process down (plain150) in the second;
			// there the plain kill at 150 ms already sent its own RST (the
			// kernel outlived the process), so n0 reads reset even in Silent.
			{"data dropped, power loss, Silent", dataDrop, []Kill{power}, true, "drop seg n1->n0", "KILL (power loss)", true, false, false, ""},
			{"data dropped, power loss while down, Silent", dataDrop, []Kill{plain150, power}, true, "drop seg n1->n0", "KILL (power loss, process down)", true, false, false, "read=reset"},
		} {
			t.Run(fmt.Sprint(seed)+" "+tc.name, func(t *testing.T) {
				c := retxCfg(seed, tc.ops, tc.kills...)
				if tc.silent {
					c.Net.PowerLoss = PowerLossSilent
				}
				r := retxRun(t, c)
				if got := countLine(r.Trace, tc.dropped+" (retransmit after 200ms)"); got != 1 {
					t.Fatalf("%d %q lines, want 1:\n%s", got, tc.dropped, tail(r.Trace, 30))
				}
				if tc.killLine != "" && !strings.Contains(string(r.Trace), tc.killLine) {
					t.Fatalf("no %q line:\n%s", tc.killLine, tail(r.Trace, 30))
				}
				// n1's SYN, "hello" and n1's FIN each reach n0 once, except
				// those the power loss cancelled (n0's own FIN follows its
				// close and is never pending).
				for _, c := range []struct {
					line string
					want bool
				}{{"SYN arrived", tc.synArrived}, {"deliver 5B", tc.dataArrived}, {"FIN to n0", tc.finArrived}} {
					if got := countLine(r.Trace, c.line); (got == 1) != c.want {
						t.Errorf("%s: %d lines, want present=%v\n%s", c.line, got, c.want, tail(r.Trace, 30))
					}
				}
				f, _ := finalsFor(t, r, 2)
				if got := f[0]; got != tc.final {
					t.Errorf("n0 FINAL %q, want %q\n%s", got, tc.final, tail(r.Trace, 30))
				}
			})
		}
	}
}

// TestPowerLossNoDropUnchanged: a power loss with no dropped segment
// pending drops nothing: the empty plan drops no line and the run ends as
// the fault-free one does, both nodes reading eof. (The traces of runs
// without a pending drop are hashcheck's.)
func TestPowerLossNoDropUnchanged(t *testing.T) {
	r := retxRun(t, retxCfg(1, []FaultEvent{}, Kill{Node: 1, At: 200 * time.Millisecond, PowerLoss: true}))
	if countLine(r.Trace, "(retransmit after") != 0 || countLine(r.Trace, "KILL (power loss)") != 1 {
		t.Fatalf("want no drop and one power loss:\n%s", tail(r.Trace, 30))
	}
	for line, want := range map[string]int{"deliver 5B": 1, "FIN to n0": 1, "read=eof": 2} {
		if got := countLine(r.Trace, line); got != want {
			t.Errorf("%d %q lines, want %d\n%s", got, line, want, tail(r.Trace, 30))
		}
	}
}

// TestPowerLossKeepsSYNChainLine: a SYN the arm dropped (send 0, due one
// RTO later) that is lost again on arrival, to a host that lost power, goes
// on in the D11 chain (retrySYN): its retransmit is not the dropped send's,
// so n1's power loss at 500 ms leaves it in the queue to stop by its own
// rule at about 1.3 s, with its "SYN retransmit stopped" line.
func TestPowerLossKeepsSYNChainLine(t *testing.T) {
	c := retxCfg(1, []FaultEvent{ctlOp(FSYNDrop, 0)},
		Kill{Node: 0, At: 250 * time.Millisecond, RestartAt: 1500 * time.Millisecond, PowerLoss: true},
		Kill{Node: 1, At: 500 * time.Millisecond, PowerLoss: true})
	c.Net.PowerLoss = PowerLossSilent
	c.StopAt = 2 * time.Second
	r := retxRun(t, c)
	for line, present := range map[string]bool{
		"drop SYN n1->n0 (retransmit after 200ms)": true,
		"KILL (power loss)":                        true,
		"SYN retransmit stopped:":                  true,
		"SYN arrived at":                           false,
		"deliver 5B":                               false,
	} {
		wantTrace(t, "SYN chain", r, line, present)
	}
}

// TestDropPendingRetransmitsQueue pins dropPendingRetransmits on a built
// queue, by event: n0 (the sender of a and b) loses power. Cancelled: a's
// dropped segment, the FIN queued at its arrival time behind it, a's later
// dropped segment, a PartitionDrops resend queued behind the drop (the same
// hole), and b's dropped SYN with the data waiting behind it. Kept: a's
// earlier segment on the wire, one sent just before the drop that lands at
// the same instant (lower seq), an RST behind the drop (the power loss's
// own), a timer of a due before all of them, and n1's dropped segment. The
// queue is not a heap when the function gets it: every event is judged
// against the queue as it was (9 follows 3 although kept events have taken
// 3's slot by then), and the kept events are not a heap in slot order once
// the others are gone (10 sits past 2 and 8): heap.Init is what makes them
// pop in (at, seq) order.
func TestDropPendingRetransmitsQueue(t *testing.T) {
	s := planStreamsSim(Config{RunSpec: RunSpec{Seed: 1, Nodes: 2}})
	n0, n1 := &node{id: 0}, &node{id: 1}
	s.nodes = []*node{n0, n1}
	a, b := &endpoint{owner: n0}, &endpoint{owner: n0} // two connections n0 -> n1
	c := &endpoint{owner: n1}                          // n1 -> n0
	for _, tc := range []struct {
		node int
		want string // the events left, by cid, in (at, seq) pop order
	}{
		// 3, 4, 5, 6, 9 and 11 cancelled (7 is n1's: kept)
		{0, "10 1 2 7 8"},
		// 7 cancelled
		{1, "10 1 5 2 3 4 8 6 9 11"},
		// no such node: nothing
		{2, "10 1 5 2 3 4 7 8 6 9 11"},
	} {
		s.evq = evHeap{
			{kind: evDeliver, a: a, at: 100, seq: 1, cid: 1},
			{kind: evDeliver, a: a, at: 300, seq: 2, cid: 2},
			{kind: evDeliver, a: a, at: 300, seq: 3, cid: 3, dropped: true},
			{kind: evFIN, a: a, at: 300, seq: 4, cid: 4},
			{kind: evSYN, a: b, at: 250, seq: 5, cid: 5, dropped: true},
			{kind: evDeliver, a: b, at: 400, seq: 6, cid: 6},
			{kind: evDeliver, a: c, at: 300, seq: 7, cid: 7, dropped: true},
			{kind: evRST, a: a, at: 300, seq: 8, cid: 8},
			{kind: evDeliver, a: a, at: 500, seq: 9, cid: 9, retx: true},
			{kind: evTimer, b: a, at: 50, seq: 10, cid: 10},
			{kind: evDeliver, a: a, at: 600, seq: 11, cid: 11, dropped: true},
		}
		s.dropPendingRetransmits(tc.node)
		if tc.node == 2 {
			heap.Init(&s.evq) // nothing was cancelled, so the function left the slice as built
		}
		var got []string
		for s.evq.Len() > 0 {
			got = append(got, fmt.Sprint(heap.Pop(&s.evq).(*event).cid))
		}
		if want := strings.Fields(tc.want); !slices.Equal(got, want) {
			t.Errorf("power loss of n%d: left %v, want %v", tc.node, got, want)
		}
	}
}

// TestPowerLossCancelsHeldDrop: the segment is dropped while its path is
// cut, so latencyOp returns on the held branch (held: the arrival is the
// heal plus the latency, the RTO of a drop included): the drop mark must
// survive the hold, or the retransmit of a host that lost power inside the
// hold is delivered. This is a real-run shape (raft seed 57: "drop seg ...
// (retransmit after 200ms)" then "held seg ... by partition"). The
// partition [50ms, 500ms) one-way from n1 holds everything n1 sends at its
// dial (100 ms): the SYN, the data (the armed drop, op 0) and the FIN; n1
// loses power at 200 ms, inside the hold. The data's retransmit never fires
// and the FIN, queued behind it (lastAt FIFO), is cancelled with it, so n0
// reads reset. The held SYN carries no drop mark: it arrives after the power
// loss (the kernel's handshake is kept, SPEC).
func TestPowerLossCancelsHeldDrop(t *testing.T) {
	c := retxCfg(1, []FaultEvent{ctlOp(FNetDrop, 0)},
		Kill{Node: 1, At: 200 * time.Millisecond, PowerLoss: true})
	c.Net.Partitions = []Partition{{From: 50 * time.Millisecond, To: 500 * time.Millisecond, Side: []int{1}, OneWay: true}}
	r := retxRun(t, c)
	for line, want := range map[string]int{
		"drop seg n1->n0 (retransmit after 200ms)": 1, // the armed drop, at the send
		"held seg n1->n0 by partition":             1, // the dropped data, held
		"held FIN n1->n0 by partition":             1, // the FIN, held
		"KILL (power loss)":                        1,
		"deliver 5B":                               0, // the held drop's retransmit is cancelled
		"FIN to n0":                                0, // the FIN behind it is cancelled
		"SYN arrived":                              1, // the held SYN carries no drop mark: kept
	} {
		if got := countLine(r.Trace, line); got != want {
			t.Errorf("%d %q lines, want %d\n%s", got, line, want, tail(r.Trace, 40))
		}
	}
	f, _ := finalsFor(t, r, 2)
	if got := f[0]; got != "read=reset" {
		t.Errorf("n0 FINAL %q, want read=reset\n%s", got, tail(r.Trace, 40))
	}
}

// TestPowerLossCancelsHeldArrivalDrop: the same cancel when the hold is at
// arrival, not at send. The partition starts at 250 ms, after the dropped
// data left n1, so latencyOp held nothing: the drop's retransmit (one RTO
// after the send, about 303 ms) arrives inside the cut, and heldAtArrival's
// `case cut:` re-queues it to the heal ("held seg ... by partition (in
// flight)", repush keeps the drop mark). n1 loses power at 400 ms, inside
// that hold: the cancel must still find the mark on the held event, or the
// retransmit is delivered from the dead host once the path heals. Pins
// mutant held-arrival-unmarked (e.dropped = false before that repush). The
// SYN left before the cut and arrives; the FIN reaches n0's kernel but waits
// behind the missing data, so no "FIN to n0" line and n0 reads the power
// loss's RST.
func TestPowerLossCancelsHeldArrivalDrop(t *testing.T) {
	c := retxCfg(1, []FaultEvent{ctlOp(FNetDrop, 0)},
		Kill{Node: 1, At: 400 * time.Millisecond, PowerLoss: true})
	c.Net.Partitions = []Partition{{From: 250 * time.Millisecond, To: 600 * time.Millisecond, Side: []int{1}, OneWay: true}}
	r := retxRun(t, c)
	for line, want := range map[string]int{
		"drop seg n1->n0 (retransmit after 200ms)": 1, // the armed drop, at the send
		"held seg n1->n0 by partition (in flight)": 1, // the retransmit's arrival, held at arrival
		"KILL (power loss)":                        1,
		"deliver 5B":                               0, // the held-at-arrival retransmit is cancelled
		"FIN to n0":                                0, // the FIN waits behind the missing data
		"SYN arrived":                              1, // the SYN left before the cut
	} {
		if got := countLine(r.Trace, line); got != want {
			t.Errorf("%d %q lines, want %d\n%s", got, line, want, tail(r.Trace, 40))
		}
	}
	f, _ := finalsFor(t, r, 2)
	if got := f[0]; got != "read=reset" {
		t.Errorf("n0 FINAL %q, want read=reset\n%s", got, tail(r.Trace, 40))
	}
}

// TestDropPendingRetransmitsOrder pins behindDropped's order over one kept
// and one dropped segment of the same endpoint, at every (at, seq) order:
// a segment heldAtArrival re-queued across a cut keeps its seq (repush), so
// at order and seq order can disagree, and only (at, seq) — at first, seq
// at equal at — decides. With the dropped segment d at at 300 seq 5, the
// kept segment e is cancelled when d is strictly before it in at, or at it
// with the lower seq: rows (500, 1) and (500, 9) cancelled, (300, 1) kept,
// (300, 9) cancelled, (100, *) kept. A seq-only rule cancels (100, 9) and
// keeps (500, 1): both rows fail there.
func TestDropPendingRetransmitsOrder(t *testing.T) {
	for _, tc := range []struct {
		at   int64
		seq  uint64
		kept bool
	}{
		{100, 1, true},
		{100, 9, true},
		{300, 1, true},
		{300, 9, false},
		{500, 1, false},
		{500, 9, false},
	} {
		for _, order := range []string{"drop first", "kept first"} {
			name := fmt.Sprintf("e at %d seq %d, %s", tc.at, tc.seq, order)
			t.Run(name, func(t *testing.T) {
				s := planStreamsSim(Config{RunSpec: RunSpec{Seed: 1, Nodes: 2}})
				n0 := &node{id: 0}
				s.nodes = []*node{n0, {id: 1}}
				a := &endpoint{owner: n0} // one connection n0 -> n1
				d := &event{kind: evDeliver, a: a, at: 300, seq: 5, cid: 1, dropped: true}
				e := &event{kind: evDeliver, a: a, at: tc.at, seq: tc.seq, cid: 2}
				s.evq = evHeap{d, e}
				if order == "kept first" {
					s.evq = evHeap{e, d}
				}
				s.dropPendingRetransmits(0)
				var got []string
				for s.evq.Len() > 0 {
					got = append(got, fmt.Sprint(heap.Pop(&s.evq).(*event).cid))
				}
				want := []string{"2"}
				if !tc.kept {
					want = nil
				}
				if !slices.Equal(got, want) {
					t.Errorf("left %v, want %v", got, want)
				}
			})
		}
	}
}
