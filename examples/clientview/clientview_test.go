// Package clientview_test measures what a client's net/http call sees when a
// fault hits the request in flight: the table "What a client call sees" in
// docs/concepts.md. Node 1 sends one POST at 500 ms of virtual time. The
// partition starts at 600 ms (the call is then awaiting its answer) and heals
// at 2.5 s; the kill lands at 700 ms, mid-request. Node 0 holds each answer
// 200 ms in the two Client.Timeout rows, so without a fault the call would
// return ok at about 0.71 s, ahead of the 300 ms deadline (the control test
// pins that, which is what makes the two timeout rows' deadline errors the
// fault's doing rather than the hold's), and 1 s in the no-timeout and kill
// rows, whose answer would reach the client around 1.51 s without a fault,
// at 2.5 s held, and at the first TCP resend due past the heal with
// PartitionDrops (the dropped no-timeout row).
//
// There is no planted bug and no seed range to sweep for one: the faults are
// explicit, and only the 1-10 ms per-segment delays vary, which is why a
// handful of seeds is enough and the exact rows below pin.
package clientview_test

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"go.escoza.com/mangosim/checker"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/sim"
)

const (
	partFrom = 600 * time.Millisecond // the partition starts after the request reached the server
	healAt   = 2500 * time.Millisecond

	// The server's -hold. shortHold (the two Client.Timeout rows) is under
	// the client's 300 ms timeout: without a fault the answer returns in
	// time (about 0.71 s, the control test below), and it still leaves the
	// server only after the partition has started, so it is the fault, not
	// the hold, that makes those calls time out. longHold keeps the
	// no-timeout and kill rows' answer due around 1.51 s.
	shortHold = 200 * time.Millisecond
	longHold  = time.Second
)

func scenario(name string, hold, timeout time.Duration, tune func(c *host.Config)) sim.Scenario {
	return sim.Scenario{
		Name:  name,
		Guest: "./guest",
		Nodes: 2,
		Args: func(id int) []string {
			a := []string{"-id", fmt.Sprint(id)}
			if id == 0 {
				a = append(a, "-hold", hold.String())
			} else {
				a = append(a, "-timeout", timeout.String())
			}
			return a
		},
		Stop: 4 * time.Second,
		Tune: tune,
	}
}

// measure sweeps seeds 1..5 and fails the test on any violation. want returns
// the observation (logged, so a -v run shows the numbers the docs quote) and
// the violations, if any, of the row being pinned.
func measure(t *testing.T, s sim.Scenario, want func(r *sim.Result) (string, []string)) {
	t.Helper()
	var mu sync.Mutex
	var obs []string
	s.Check = append(s.Check, func(r *sim.Result) []string {
		note, bad := want(r)
		mu.Lock()
		obs = append(obs, fmt.Sprintf("seed %d: %s", r.Seed, note))
		mu.Unlock()
		return bad
	})
	o, err := sim.EnvOptions()
	if err != nil {
		t.Fatal(err)
	}
	o.A, o.B = 1, 5
	o.Out = t.TempDir()
	rep, err := sim.Sweep(s, o)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range rep.Failures {
		t.Errorf("seed %d: %v", f.Seed, checker.Texts(f.Violations))
	}
	for _, f := range rep.Inconclusive {
		t.Errorf("seed %d: inconclusive: %v", f.Seed, checker.Texts(f.Violations))
	}
	if rep.Runs == 0 {
		t.Fatalf("no seeds ran")
	}
	t.Logf("%s: %d seeds: %s", s.Name, rep.Runs, strings.Join(obs, " | "))
}

// oneCall reads the client's SEND and RESULT lines. wantErr "" expects a
// successful call, otherwise the error must contain it; dt >= 0 pins the
// exact virtual time from SEND to RESULT; floor and ceil bound RESULT's own
// virtual time (-1: unbounded).
func oneCall(r *sim.Result, wantErr string, dt, floor, ceil time.Duration) (string, []string) {
	send, res := r.Lines("SEND"), r.Lines("RESULT ")
	if len(send) != 1 || len(res) != 1 || send[0].Node != 1 || res[0].Node != 1 {
		ls := strings.Split(strings.TrimRight(string(r.Trace), "\n"), "\n")
		tail := strings.Join(ls[max(0, len(ls)-20):], "\n")
		return fmt.Sprintf("%d SEND, %d RESULT lines", len(send), len(res)),
			[]string{fmt.Sprintf("want one SEND and one RESULT from node 1, got %d and %d; trace tail (last 20 of %d lines):\n%s", len(send), len(res), len(ls), tail)}
	}
	text := res[0].Text
	got := res[0].At - send[0].At
	note := fmt.Sprintf("send at %v, %q, %v later", send[0].At, text, got)
	var bad []string
	if wantErr == "" && !strings.HasPrefix(text, "RESULT ok=ok") {
		bad = append(bad, fmt.Sprintf("want a successful call, got %q", text))
	}
	if wantErr != "" && !strings.Contains(text, wantErr) {
		bad = append(bad, fmt.Sprintf("want an error containing %q, got %q", wantErr, text))
	}
	if dt >= 0 && got != dt {
		bad = append(bad, fmt.Sprintf("the call took %v, want exactly %v", got, dt))
	}
	if floor >= 0 && res[0].At < floor {
		bad = append(bad, fmt.Sprintf("the call returned at %v, want at or after %v", res[0].At, floor))
	}
	if ceil >= 0 && res[0].At >= ceil {
		bad = append(bad, fmt.Sprintf("the call returned at %v, want before %v", res[0].At, ceil))
	}
	return note, bad
}

// noDrop turns off the default network's per-segment drop coin and its 5%
// slow coin (80 ms extra), so a row that pins a time to the hold is not
// moved by a retransmit or a slow segment. At stream layout 3 seed 3's
// answer after the heal drew the slow coin (2.581 s against the 2.55 s
// ceiling with only the drop coin off, job streams4-c2-t1).
func noDrop(c *host.Config) { c.Net.DropProb, c.Net.SlowProb = 0, 0 }

func cutNode0(c *host.Config) {
	c.Net.Partitions = append(c.Net.Partitions, host.Partition{From: partFrom, To: healAt, Side: []int{0}})
}

// No fault, the 200 ms hold and the 300 ms timeout: the control for the two
// timeout rows below. The call succeeds at about 0.71 s, before the deadline
// would fire at 0.8 s, so the deadline errors those rows pin are the fault's
// doing, not the hold's.
func TestNoFaultCallBeatsDeadline(t *testing.T) {
	s := scenario("clientview-nofault-control", shortHold, 300*time.Millisecond, nil)
	measure(t, s, func(r *sim.Result) (string, []string) {
		return oneCall(r, "", -1, 700*time.Millisecond, 800*time.Millisecond)
	})
}

// A held partition (the default) and a 300 ms Client.Timeout: the call errors
// with context deadline exceeded at exactly send+300 ms, long before the
// heal. The answer had left the server in time to beat the deadline (the
// control above returns ok by then with no fault), but it is held at the
// cut, so the client never learns its answer was on its way.
func TestHeldPartitionClientTimeout(t *testing.T) {
	s := scenario("clientview-held-timeout", shortHold, 300*time.Millisecond, cutNode0)
	measure(t, s, func(r *sim.Result) (string, []string) {
		return oneCall(r, "context deadline exceeded", 300*time.Millisecond, -1, healAt)
	})
}

// A held partition and no timeout: nothing is lost. The held answer is
// delivered when the partition heals, so the call returns successfully at
// the heal, not at the 1.51 s it would have taken unpartitioned. The
// default network's 1% drop and 5% slow coins are off (noDrop): a dropped or
// slow answer after the heal comes back one RTO or 80 ms later, which is
// not the hold's doing.
func TestHeldPartitionNoTimeout(t *testing.T) {
	s := scenario("clientview-held-notimeout", longHold, 0, func(c *host.Config) {
		cutNode0(c)
		noDrop(c)
	})
	measure(t, s, func(r *sim.Result) (string, []string) {
		return oneCall(r, "", -1, healAt, healAt+50*time.Millisecond)
	})
}

// A dropping partition (Net.PartitionDrops) and the same 300 ms timeout: the
// client sees exactly what the held partition showed it, the deadline error
// at send+300 ms — although with no fault this same call returns ok in time
// (the control test). Whether the answer was held or dropped only matters to
// a caller that is still listening after the heal.
func TestDroppedPartitionClientTimeout(t *testing.T) {
	s := scenario("clientview-dropped-timeout", shortHold, 300*time.Millisecond, func(c *host.Config) {
		cutNode0(c)
		c.Net.PartitionDrops = true
	})
	measure(t, s, func(r *sim.Result) (string, []string) {
		return oneCall(r, "context deadline exceeded", 300*time.Millisecond, -1, healAt)
	})
}

// A dropping partition (Net.PartitionDrops) and no timeout: the answer is
// not lost either, but it no longer arrives at the heal. The answer, due at
// the server around 1.51 s, is dropped at the cut and resent on TCP's RTO
// backoff (200 ms doubling): resends due at about 1.71 s, 2.11 s and 2.91 s,
// each still inside the cut dropped again, and the first one due after the
// 2.5 s heal is delivered, so the call returns ok about 0.4 s after the heal
// — later than the held row's 2.5 s, earlier than a give-up.
func TestDroppedPartitionNoTimeout(t *testing.T) {
	s := scenario("clientview-dropped-notimeout", longHold, 0, func(c *host.Config) {
		cutNode0(c)
		c.Net.PartitionDrops = true
	})
	measure(t, s, func(r *sim.Result) (string, []string) {
		return oneCall(r, "", -1, 2850*time.Millisecond, 2950*time.Millisecond)
	})
}

// A held partition that starts before the call: the client's SYN is held
// with the segments (nothing is sent across the cut), delivered at the
// heal, and the handshake, the request and the 1 s hold run after it. The
// client sees no error at all: the call returns ok at the heal plus what an
// unpartitioned call takes after its dial, about 3.5 s here. The seeds pin
// RESULT at 3.510016559-3.515188214 s (identical across runs: only the
// 1-10 ms per-segment delays vary; the drop and slow coins are off as in the row
// above), so the window is 0.1 s around that.
func TestHeldPartitionBeforeCallSYN(t *testing.T) {
	s := scenario("clientview-held-syn", longHold, 0, func(c *host.Config) {
		c.Net.Partitions = append(c.Net.Partitions, host.Partition{From: 300 * time.Millisecond, To: healAt, Side: []int{0}})
		noDrop(c)
	})
	measure(t, s, func(r *sim.Result) (string, []string) {
		return oneCall(r, "", -1, 3460*time.Millisecond, 3560*time.Millisecond)
	})
}

// The server is killed mid-request, its handler mid-sleep about 0.8 s from
// answering: its sockets send an RST, so the client's call fails at once with
// a connection reset, at the kill, not at its own 5 s timeout.
func TestServerKilledMidRequest(t *testing.T) {
	s := scenario("clientview-kill", longHold, 5*time.Second, func(c *host.Config) {
		c.Kills = append(c.Kills, host.Kill{Node: 0, At: 700 * time.Millisecond})
	})
	measure(t, s, func(r *sim.Result) (string, []string) {
		return oneCall(r, "Connection reset by peer", -1, 700*time.Millisecond, 800*time.Millisecond)
	})
}
