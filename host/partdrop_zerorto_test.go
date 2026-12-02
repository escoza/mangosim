package host

import (
	"bytes"
	"context"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestPartDropZeroRTONoHang: PartitionDrops with NetConfig.RTO 0 (npNet's)
// resends on Linux's floor tcpRTOMin (partDropRTO). Before, the first
// resend was due at its drop instant and the backoff (0 doubled) stayed
// there, so the chain re-fired at one virtual instant until the wall
// deadline: "run stopped ... (virtual 2.004077493s, 4 steps)". Rows: the
// server's "hello" into a one-way n0 -> n1 cut, and the client's write
// into a two-way cut. Each run is bounded by a 20 s wall deadline (both
// rows took 4.77 s together, wasm build included, job owh-fix1), and the
// first resend is due tcpRTOMin after its drop.
func TestPartDropZeroRTONoHang(t *testing.T) {
	for _, c := range []struct {
		what, scen string
		extra      []string
		part       Partition
	}{
		{"one-way cut, server write", "dial", []string{"-at", "2s"},
			Partition{From: time.Second, To: 4500 * time.Millisecond, Side: []int{0}, OneWay: true}},
		{"two-way cut, client write", "wr", []string{"-at", "2s"},
			Partition{From: time.Second, To: 4500 * time.Millisecond, Side: []int{1}}},
	} {
		nc := npNet(PowerLossSilent, 0)
		nc.PartitionDrops = true
		nc.Partitions = []Partition{c.part}
		if nc.RTO != 0 {
			t.Fatalf("%s: npNet RTO %v, the row needs 0", c.what, nc.RTO)
		}
		cf := npCfg(1, c.scen, nc, 200*time.Second, c.extra)
		netrealismWasm(t) // build before the deadline starts
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		cf.Ctx = ctx
		r, err := Run(netrealismWasm(t), cf)
		cancel()
		if err != nil {
			t.Errorf("%s: %v", c.what, err)
			continue
		}
		wantTrace(t, c.what, r, "(RTO backoff 1)", true)
		at, due, ok := firstResend(r.Trace)
		if !ok {
			t.Errorf("%s: no \"(RTO)\" resend line\n%s", c.what, tail(r.Trace, 30))
		} else if due-at != tcpRTOMin {
			t.Errorf("%s: first resend at %v due %v, %v after its drop, want tcpRTOMin %v\n%s", c.what, at, due, due-at, tcpRTOMin, tail(r.Trace, 30))
		}
	}
}

// firstResend parses the first "resend ... due <t> (RTO)" line: its
// virtual time and its due time.
func firstResend(tr []byte) (at, due time.Duration, ok bool) {
	for _, l := range bytes.Split(tr, []byte("\n")) {
		if !bytes.HasSuffix(l, []byte(" (RTO)")) || !bytes.Contains(l, []byte(" resend ")) {
			continue
		}
		f := strings.Fields(string(l))
		sec, err := strconv.ParseFloat(f[0], 64)
		if err != nil || len(f) < 3 {
			return 0, 0, false
		}
		d, err := time.ParseDuration(f[len(f)-2])
		if err != nil {
			return 0, 0, false
		}
		return time.Duration(sec*1e9 + 0.5), d, true
	}
	return 0, 0, false
}

// TestPartDropRTOBase (mutants: partDropRTO returns max(r, tcpRTOMin); its
// test is r > 1; the first resend in partDrop hard-coded to tcpRTOMin; the
// backoff in partDropTick on a base other than partDropRTO): both resend
// sites start from NetConfig.RTO when it is positive and from tcpRTOMin
// only at 0, so a run with RTO > 0 keeps the schedule it had before
// partDropRTO. A is dropped at 20 ms into a cut that outlasts the run;
// with base b the first resend is due at 20 ms + b and the backoffs 1 and
// 2 at 20 ms + 3b and 20 ms + 7b (b, then 2b, then 4b later). The rows sit
// at 0, below tcpRTOMin (1 ns, 50 ms) and above it (300 ms).
func TestPartDropRTOBase(t *testing.T) {
	for _, c := range []struct{ rto, base time.Duration }{
		{0, 200 * time.Millisecond},
		{time.Nanosecond, time.Nanosecond},
		{50 * time.Millisecond, 50 * time.Millisecond},
		{300 * time.Millisecond, 300 * time.Millisecond},
	} {
		s, a, _ := pfSim(Partition{From: 10 * time.Millisecond, To: 2000 * time.Second, Side: []int{1}})
		s.cfg.Net.PartitionDrops = true
		s.cfg.Net.RTO = c.rto
		t0 := 20 * time.Millisecond
		s.now = int64(t0)
		s.send(a, []byte("A"))
		pfLoop(s, int64(t0+8*c.base))
		tr := s.trace.String()
		if want := fmt.Sprintf("conn=1 resend 1B n0->n1 due %v (RTO)", t0+c.base); !strings.Contains(tr, want) {
			t.Errorf("RTO %v: no %q (first resend, partDrop)\n%s", c.rto, want, tr)
		}
		got := pdDues(s)
		if len(got) > 2 {
			got = got[:2]
		}
		if want := []time.Duration{t0 + 3*c.base, t0 + 7*c.base}; fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("RTO %v: backoff 1-2 dues %v, want %v (partDropTick)\n%s", c.rto, got, want, tr)
		}
	}
}
