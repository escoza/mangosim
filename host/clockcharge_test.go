package host

import (
	"bytes"
	"math/rand/v2"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Config.ClockCharge: guest time
// moves during compute. exectest's clockspin/clocktimer/clockfork modes read
// the clock in loops.

// spinResult parses "clockspin first=.. min=.. total=..".
func spinResult(t *testing.T, r *Result) (first, min, total int64) {
	t.Helper()
	got := results(r, "n0.0")
	if len(got) != 1 {
		t.Fatalf("results %q\n%s", got, tail(r.Trace, 20))
	}
	var f [3]int64
	for i, kv := range strings.Fields(got[0])[1:] {
		_, v, _ := strings.Cut(kv, "=")
		x, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			t.Fatalf("result %q: %v", got[0], err)
		}
		f[i] = x
	}
	return f[0], f[1], f[2]
}

// TestClockChargeOff: with the knob off a spinning guest sees no time pass
// (virtual time moves only when every node is blocked) and no stream is
// registered, so the run is what it was before the knob.
func TestClockChargeOff(t *testing.T) {
	c := procCfg(3, "clockspin")
	r := both(t, c)
	if _, min, total := spinResult(t, r); min != 0 || total != 0 {
		t.Fatalf("charge off: min=%d total=%d, want 0 0", min, total)
	}
	s := &Sim{cfg: c, pcg: map[*rand.Rand]*rand.PCG{}}
	s.initClockCharge()
	if s.clk.clockRng != nil || len(s.pcg) != 0 {
		t.Fatal("charge off registered a stream")
	}
	c.ClockCharge = -time.Nanosecond
	if _, err := Run(nil, c); err == nil || !strings.Contains(err.Error(), "ClockCharge") {
		t.Fatalf("negative charge: %v", err)
	}
}

// TestClockChargeMonotonic: every read is later than the one before, by about
// the charge on average, in both engines.
func TestClockChargeMonotonic(t *testing.T) {
	c := procCfg(3, "clockspin")
	c.ClockCharge = time.Microsecond
	r := both(t, c)
	first, min, total := spinResult(t, r)
	if first <= 0 || min <= 0 {
		t.Fatalf("first=%d min=%d: a read did not advance the clock", first, min)
	}
	// 1000 draws uniform in [1ns, 2us]: the total is 1000us +- ~20us, plus
	// whatever the runtime's own clock reads add
	if total < 900_000 {
		t.Fatalf("total %dns over 1000 reads at 1us", total)
	}
}

// TestClockChargeDeterministic: the same seed gives the same trace, another
// seed another one, another charge another one.
func TestClockChargeDeterministic(t *testing.T) {
	run := func(seed uint64, d time.Duration) *Result {
		c := procCfg(seed, "clockspin")
		c.ClockCharge = d
		return procRun(t, c)
	}
	a, b := run(5, time.Microsecond), run(5, time.Microsecond)
	if !bytes.Equal(a.Trace, b.Trace) || a.TraceHash != b.TraceHash {
		t.Fatal("same seed, different trace")
	}
	if run(6, time.Microsecond).TraceHash == a.TraceHash {
		t.Fatal("another seed, same trace")
	}
	if run(5, 2*time.Microsecond).TraceHash == a.TraceHash {
		t.Fatal("another charge, same trace")
	}
}

// TestClockChargeTimer: a guest that only spins on the clock reaches its own
// 5ms timer (without the charge it would spin for ever) and sees it fire
// after 5ms of its own time, no earlier and not by much later.
func TestClockChargeTimer(t *testing.T) {
	c := procCfg(2, "clocktimer")
	c.ClockCharge = 50 * time.Microsecond
	r := both(t, withWallLimit(t, c, 30*time.Second))
	got := results(r, "n0.0")
	if len(got) != 1 {
		t.Fatalf("results %q\n%s", got, tail(r.Trace, 20))
	}
	el, err := strconv.ParseInt(strings.TrimPrefix(got[0], "clocktimer elapsed="), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	if d := time.Duration(el); d < 5*time.Millisecond || d > 5*time.Millisecond+time.Millisecond {
		t.Fatalf("timer fired after %v of guest time, want 5ms + a few reads", d)
	}
}

// TestClockChargeAbstime: a poll_oneoff abstime deadline is in guest time,
// so it subtracts the node's compute skew: the deadline for "now + 4ms" read
// after 3ms of charge is 4ms after the sim clock, not 1ms.
func TestClockChargeAbstime(t *testing.T) {
	s := &Sim{cfg: Config{RunSpec: RunSpec{Seed: 1}}, now: 7e6, clk: simClock{realEpoch: epoch, monoOff: []int64{1e6}, realOff: []int64{2e6}, compSkew: []int64{3e6}}}
	for _, id := range []uint32{0, 1} { // realtime, monotonic
		read := s.now + s.clk.compSkew[0]
		if id == 0 {
			read += s.clk.realOff[0] + epoch
		} else {
			read += s.clk.monoOff[0] + monoBase
		}
		if got, want := s.abstimeDeadline(0, id, read+4e6), s.now+4e6; got != want {
			t.Errorf("clock %d: deadline %d, want %d", id, got, want)
		}
	}
}

// TestClockChargeFork: a fork from a snapshot taken between two spins equals
// the direct run with the same branch seed, the post-branch skew draws come
// from the branch seed's stream, and the skew survives the clone.
func TestClockChargeFork(t *testing.T) {
	c := procCfg(9, "clockfork")
	c.Fast = true
	c.ClockCharge = time.Microsecond
	c.Branch = &Branch{At: 5 * time.Millisecond, Seed: 77}
	sn, err := TakeSnapshot(execWasm(t), c)
	if err != nil {
		t.Fatal(err)
	}
	f77, err := sn.Fork(77, nil)
	if err != nil {
		t.Fatal(err)
	}
	direct := procRun(t, c)
	if !bytes.Equal(f77.Trace, direct.Trace) {
		t.Fatalf("fork != direct run\nfork:\n%s\ndirect:\n%s", tail(f77.Trace, 8), tail(direct.Trace, 8))
	}
	f78, err := sn.Fork(78, nil)
	if err != nil {
		t.Fatal(err)
	}
	r77, r78 := results(f77, "n0.0"), results(f78, "n0.0")
	if len(r77) != 1 || len(r78) != 1 {
		t.Fatalf("results %q %q", r77, r78)
	}
	b77, a77, _ := strings.Cut(r77[0], " after=")
	b78, a78, _ := strings.Cut(r78[0], " after=")
	if b77 != b78 {
		t.Fatalf("pre-branch spin differs between forks: %q vs %q", b77, b78)
	}
	if a77 == a78 {
		t.Fatalf("post-branch spin identical for two branch seeds: %q", a77)
	}
	if sn.sim.clk.compSkew[0] <= 0 {
		t.Fatal("snapshot lost the compute skew")
	}
	if cl := sn.sim.clone(); cl.clk.clockRng == sn.sim.clk.clockRng || &cl.clk.compSkew[0] == &sn.sim.clk.compSkew[0] {
		t.Fatal("clone shares the skew or the stream")
	}
}

// TestClockChargeStream: the draws are PCG stream (Seed, 6) in read order;
// a branch re-seed restarts it at (branch seed, 6).
func TestClockChargeStream(t *testing.T) {
	s, _ := schedTestSim(7)
	s.cfg.ClockCharge = time.Millisecond
	s.initClockCharge()
	want := rand.New(rand.NewPCG(7, 6))
	for range 3 {
		if got, w := s.clk.clockRng.Int64N(2e6), want.Int64N(2e6); got != w {
			t.Fatalf("draw %d, want %d from stream (7, 6)", got, w)
		}
	}
	s.cfg.Branch = &Branch{Seed: 11}
	s.applyBranch(11)
	if got, w := s.clk.clockRng.Int64N(2e6), rand.New(rand.NewPCG(11, 6)).Int64N(2e6); got != w {
		t.Fatalf("after applyBranch: %d, want %d from stream (11, 6)", got, w)
	}
}
