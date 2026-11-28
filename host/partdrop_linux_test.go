package host

import (
	"fmt"
	"math/bits"
	"strings"
	"testing"
	"time"
)

// Tests for PartitionDrops' Linux resend chain (partDrop, partDropTick):
// a segment dropped by a cut is resent on Linux's RTO backoff until the
// cut heals or the budget (tcp_retries2, or PartDropGiveUp) is spent. They
// drive pfSim, so the times are exact. docs/grounding.md N3 cites the
// kernel sources.

// linuxModelTimeout is the kernel's tcp_model_timeout (net/ipv4/
// tcp_timer.c, v6.18) for rto_base TCP_RTO_MIN (200 ms) and tcp_rto_max
// 120 s: the time from the first send at which the RTO after `boundary`
// retransmits expires. It is the oracle: written from the kernel's
// formula, not from partDropWait's doubling.
func linuxModelTimeout(boundary int) time.Duration {
	const rtoBase, rtoMax = 200 * time.Millisecond, 120 * time.Second
	thresh := bits.Len(uint(rtoMax/rtoBase)) - 1 // ilog2(600) = 9
	if boundary <= thresh {
		return time.Duration((2<<boundary)-1) * rtoBase
	}
	return time.Duration((2<<thresh)-1)*rtoBase + time.Duration(boundary-thresh)*rtoMax
}

// pdDues is every "still cut, next due <d>" time of conn 1 in s's trace, in order.
func pdDues(s *Sim) []time.Duration {
	var out []time.Duration
	for _, l := range strings.Split(s.trace.String(), "\n") {
		i := strings.Index(l, "still cut, next due ")
		if i < 0 || !strings.Contains(l, "conn=1 ") {
			continue
		}
		f := strings.Fields(l[i+len("still cut, next due "):])
		d, err := time.ParseDuration(f[0])
		if err != nil {
			panic(err)
		}
		out = append(out, d)
	}
	return out
}

// TestPartDropLinuxSchedule (mutants: give up at the first lost resend; no
// doubling; no tcpRTOMax cap; every chain segment ticks on its own): A is
// dropped at 20 ms into a cut that outlasts the budget and B joins its
// chain at 1 s. The resends are due at 20 ms + tcp_model_timeout(k) for
// k = 1..15, one chain for both, and the sender gives up at the 16th RTO,
// 20 ms + 924.6 s (tcp_retries2 = 15, "killing the connection at the
// (N+1)th RTO"), with no resend delivered.
func TestPartDropLinuxSchedule(t *testing.T) {
	s, a, b := pfSim(Partition{From: 10 * time.Millisecond, To: 2000 * time.Second, Side: []int{1}})
	s.cfg.Net.PartitionDrops = true
	t0 := 20 * time.Millisecond
	s.now = int64(t0)
	s.send(a, []byte("A"))
	pfLoop(s, int64(time.Second))
	s.send(a, []byte("B"))
	pfLoop(s, int64(1000*time.Second))
	tr := s.trace.String()
	var want []time.Duration
	for k := 1; k <= 15; k++ {
		want = append(want, t0+linuxModelTimeout(k))
	}
	if got := pdDues(s); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("resend dues\n got %v\nwant %v (Linux tcp_model_timeout)\n%s", got, want, tr)
	}
	if want := t0 + linuxModelTimeout(15); want != t0+tcpRetransTimeout || a.partAbort != int64(want) {
		t.Errorf("give-up at %v, want %v = 20ms + tcpRetransTimeout (16th RTO)", time.Duration(a.partAbort), want)
	}
	if !a.reset || b.reset || len(b.rbuf) != 0 {
		t.Errorf("sender reset %v, peer reset %v, peer read %q; want true, false, nothing", a.reset, b.reset, b.rbuf)
	}
	if !strings.Contains(tr, "conn=1 resend 1B n0->n1 due 1.42s (behind the resend chain)") {
		t.Errorf("B did not join A's chain (due 1.42s)\n%s", tr)
	}
	if !strings.Contains(tr, "conn=1 DROP seg n0->n1 (behind a retransmit given up)") {
		t.Errorf("B behind the given-up chain not dropped\n%s", tr)
	}
}

// TestPartDropHealSurvives (fails on the pre-backoff code, which gave up
// at 220 ms): a 3 s cut heals at 3.01 s. A (dropped at 20 ms) is resent at
// 220, 620, 1420 ms into the cut and delivered by the resend at 3.02 s; B,
// written into the cut at 1 s, and C, written after the heal at 3.015 s,
// follow it in order. Nobody is reset, as on Linux (no reset before
// 924.6 s).
func TestPartDropHealSurvives(t *testing.T) {
	s, a, b := pfSim(Partition{From: 10 * time.Millisecond, To: 3010 * time.Millisecond, Side: []int{1}})
	s.cfg.Net.PartitionDrops = true
	s.now = 20 * pfMs
	s.send(a, []byte("A"))
	pfLoop(s, 1000*pfMs)
	s.send(a, []byte("B"))
	pfLoop(s, 3015*pfMs)
	s.send(a, []byte("C"))
	pfLoop(s, 10000*pfMs)
	tr := s.trace.String()
	if string(b.rbuf) != "ABC" {
		t.Errorf("n1 read %q, want \"ABC\" (the connection survives the cut, FIFO)\n%s", b.rbuf, tr)
	}
	if at := pfAt(s, "conn=1 deliver 1B"); at != 3.02 {
		t.Errorf("first delivery at %v, want 3.02 (the 4th resend, after the heal)\n%s", at, tr)
	}
	if got, want := fmt.Sprint(pdDues(s)), "[620ms 1.42s 3.02s]"; got != want {
		t.Errorf("resend dues %s, want %s\n%s", got, want, tr)
	}
	if a.reset || b.reset || a.partAbort != 0 || strings.Contains(tr, "gives up") || strings.Contains(tr, "RST") {
		t.Errorf("reset: sender %v (partAbort %d), peer %v; want no reset after a 3 s cut\n%s", a.reset, a.partAbort, b.reset, tr)
	}
}

// TestPartDropSecondCut (mutant: a new chain keeps the last chain's lost
// resend count): Linux zeroes icsk_retransmits and icsk_backoff on the ACK
// that ends a chain, so a second cut on the same connection starts at the
// RTO again. A, dropped at 20 ms into the cut [10ms,1.01s), is resent at
// 220 and 620 ms and delivered by the resend at 1.42 s. B, written at
// 2.01 s into the cut [2s,5s), starts a new chain: it is resent at
// 2.01 s + tcp_model_timeout(k) for k = 0..3 (2.21, 2.61, 3.41, 5.01 s) and
// delivered by the last. The mutant resends at 3.81 and 7.01 s.
func TestPartDropSecondCut(t *testing.T) {
	s, a, b := pfSim(
		Partition{From: 10 * time.Millisecond, To: 1010 * time.Millisecond, Side: []int{1}},
		Partition{From: 2000 * time.Millisecond, To: 5000 * time.Millisecond, Side: []int{1}})
	s.cfg.Net.PartitionDrops = true
	t0, t1 := 20*time.Millisecond, 2010*time.Millisecond
	s.now = int64(t0)
	s.send(a, []byte("A"))
	pfLoop(s, int64(t1))
	s.send(a, []byte("B"))
	pfLoop(s, 10000*pfMs)
	tr := s.trace.String()
	// The "next due" of each lost resend: k = 1, 2 of A's chain, then
	// k = 1..3 of B's, each from its own chain's start.
	want := []time.Duration{t0 + linuxModelTimeout(1), t0 + linuxModelTimeout(2)}
	for k := 1; k <= 3; k++ {
		want = append(want, t1+linuxModelTimeout(k))
	}
	if got := pdDues(s); fmt.Sprint(got) != fmt.Sprint(want) || fmt.Sprint(want) != "[620ms 1.42s 2.61s 3.41s 5.01s]" {
		t.Errorf("resend dues\n got %v\nwant %v (Linux tcp_model_timeout from each chain's start)\n%s", got, want, tr)
	}
	if at := pfAt(s, "conn=1 resend 1B n0->n1 due 2.21s (RTO)"); at != 2.01 {
		t.Errorf("B's chain start traced at %v, want 2.01 (due 2.21s, one RTO)\n%s", at, tr)
	}
	if string(b.rbuf) != "AB" {
		t.Errorf("n1 read %q, want \"AB\"\n%s", b.rbuf, tr)
	}
	if at := pfAt(s, "conn=1 deliver 1B"); at != 1.42 {
		t.Errorf("A delivered at %v, want 1.42\n%s", at, tr)
	}
	if !strings.Contains(tr, "5.010000000 net   conn=1 deliver 1B") {
		t.Errorf("B not delivered by the resend at 5.01s\n%s", tr)
	}
	if !strings.Contains(tr, "2.210000000 net   conn=1 resend 1B n0->n1 still cut, next due 2.61s (RTO backoff 1)") {
		t.Errorf("B's first lost resend is not backoff 1 at 2.21s (the chain did not restart)\n%s", tr)
	}
	if a.reset || b.reset || a.partAbort != 0 {
		t.Errorf("reset: sender %v (partAbort %d), peer %v; want no reset\n%s", a.reset, a.partAbort, b.reset, tr)
	}
}

// TestPartDropGiveUpBudget (mutant: no clamp to the budget's end): with
// PartDropGiveUp 1 s, as a TCP_USER_TIMEOUT, a 3 s cut resets the sender.
// A dropped at 20 ms is resent at 220 and 620 ms, the next RTO (800 ms) is
// clamped to the budget's end, and the sender gives up there, at 1.02 s.
func TestPartDropGiveUpBudget(t *testing.T) {
	s, a, b := pfSim(Partition{From: 10 * time.Millisecond, To: 3010 * time.Millisecond, Side: []int{1}})
	s.cfg.Net.PartitionDrops = true
	s.cfg.Net.PartDropGiveUp = time.Second
	s.now = 20 * pfMs
	s.send(a, []byte("A"))
	pfLoop(s, 10000*pfMs)
	tr := s.trace.String()
	if a.partAbort != 1020*pfMs || !a.reset || len(b.rbuf) != 0 {
		t.Errorf("give-up at %v, sender reset %v, peer read %q; want 1.02s, true, nothing\n%s", time.Duration(a.partAbort), a.reset, b.rbuf, tr)
	}
	if got, want := fmt.Sprint(pdDues(s)), "[620ms 1.02s]"; got != want {
		t.Errorf("resend dues %s, want %s\n%s", got, want, tr)
	}
}

// TestPartDropBudgetBeforeResend (mutant: the budget is checked after the
// path): the budget is checked before a resend is sent, as in
// tcp_retransmit_timer, so a sender whose budget is spent gives up even if
// the cut healed since its last resend. The cut heals at 1.01 s; with a 1 s
// budget the resend due at 1.02 s is never sent; with Linux's budget it is
// delivered at 1.42 s.
func TestPartDropBudgetBeforeResend(t *testing.T) {
	for _, c := range []struct {
		giveUp    time.Duration
		abort     int64  // want partAbort; 0 = delivered
		delivered string // want peer's read
	}{
		{time.Second, 1020 * pfMs, ""},
		{0, 0, "A"},
	} {
		s, a, b := pfSim(Partition{From: 10 * time.Millisecond, To: 1010 * time.Millisecond, Side: []int{1}})
		s.cfg.Net.PartitionDrops = true
		s.cfg.Net.PartDropGiveUp = c.giveUp
		s.now = 20 * pfMs
		s.send(a, []byte("A"))
		pfLoop(s, 10000*pfMs)
		if a.partAbort != c.abort || string(b.rbuf) != c.delivered {
			t.Errorf("giveUp %v: partAbort %v, peer read %q; want %v, %q\n%s", c.giveUp, time.Duration(a.partAbort), b.rbuf, time.Duration(c.abort), c.delivered, s.trace.String())
		}
	}
}

// TestPartDropChainFIFO (fails on the pre-chain code, which read "BA"): A
// is in flight when the cut starts and is dropped at its arrival (10.5 ms),
// after B, written at 10 ms into the cut, started the chain (due 210 ms). A
// joins B's chain and keeps its older seq, so it is resent first: n1 reads
// AB, the order they were written in.
func TestPartDropChainFIFO(t *testing.T) {
	s, a, b := pfSim(Partition{From: 10 * time.Millisecond, To: 100 * time.Millisecond, Side: []int{1}})
	s.cfg.Net.PartitionDrops = true
	s.now = 9*pfMs + pfMs/2
	s.send(a, []byte("A"))
	s.now = 10 * pfMs
	s.send(a, []byte("B"))
	pfLoop(s, 1000*pfMs)
	if string(b.rbuf) != "AB" {
		t.Errorf("n1 read %q, want \"AB\" (per-direction FIFO through the resend chain)\n%s", b.rbuf, s.trace.String())
	}
	if at := pfAt(s, "conn=1 resend 1B n0->n1 due 210ms (behind the resend chain)"); at != 0.0105 {
		t.Errorf("A's join traced at %v, want 0.0105\n%s", at, s.trace.String())
	}
}

// TestPartDropWait pins partDropWait against the kernel's model: the RTO
// after k lost resends is tcp_model_timeout(k) - tcp_model_timeout(k-1),
// and it stays at tcpRTOMax for a budget far past tcp_retries2.
func TestPartDropWait(t *testing.T) {
	for k := 1; k <= 40; k++ {
		want := linuxModelTimeout(k) - linuxModelTimeout(k-1)
		if got := partDropWait(200*time.Millisecond, k); got != want {
			t.Errorf("partDropWait(200ms, %d) = %v, want %v", k, got, want)
		}
	}
	if got := partDropWait(200*time.Millisecond, 0); got != 200*time.Millisecond {
		t.Errorf("partDropWait(200ms, 0) = %v, want the RTO", got)
	}
}
