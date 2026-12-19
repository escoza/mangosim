package host

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/disk"
)

// Config.ClockStep: a fixed advance per clock read. exectest's
// clockspin/clockphase/clockstep/clocktimer modes read the clock; clockphase
// also stats a file it wrote.

// TestClockStepOffByteIdentical: with the step off (the default, and the only
// value before the knob exists) the traces of the clock guests are the ones
// recorded on origin/main e9d80d78, before Config.ClockStep existed. The
// clockspin/clockphase/clockstep trio reaches the read site (wasi.go
// clockTimeGet) and clockphase the file-time site (fs.go writeFilestat), so a
// step that leaks while off, or a file-time change that leaks, moves a hash
// here.
//
// MANGOSIM_UPDATE_CLOCKSTEP_GOLDEN=1 rewrites the golden (run it on the
// baseline tree, not on a change under test).
func TestClockStepOffByteIdentical(t *testing.T) {
	const golden = "testdata/clockstep_off_hashes.txt"
	var b strings.Builder
	for _, mode := range []string{"clockphase", "clockspin", "clockstep"} {
		for _, seed := range []uint64{1, 2} {
			r := procRun(t, procCfg(seed, mode))
			fmt.Fprintf(&b, "%s %d %s\n", mode, seed, r.TraceHash)
		}
	}
	if os.Getenv("MANGOSIM_UPDATE_CLOCKSTEP_GOLDEN") == "1" {
		if err := os.WriteFile(golden, []byte(b.String()), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("golden:\n%s", b.String())
		return
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if got := b.String(); got != string(want) {
		t.Errorf("hashes with the step off moved:\n%s\nwant\n%s", got, want)
	}
}

// TestClockStepOff: with the knob off a spinning guest sees no time pass
// (virtual time moves only when every node is blocked), and a negative step
// is refused before the run.
func TestClockStepOff(t *testing.T) {
	c := procCfg(3, "clockspin")
	r := both(t, c)
	if _, min, total := spinResult(t, r); min != 0 || total != 0 {
		t.Fatalf("step off: min=%d total=%d, want 0 0", min, total)
	}
	c.ClockStep = -time.Nanosecond
	if _, err := Run(nil, c); err == nil || !strings.Contains(err.Error(), "ClockStep") {
		t.Fatalf("negative step: %v", err)
	}
}

// TestClockStepMonotonic: with the step on, every read is later than the one
// before, by whole steps, in both engines.
func TestClockStepMonotonic(t *testing.T) {
	const step = int64(time.Microsecond)
	c := procCfg(3, "clockspin")
	c.ClockStep = time.Microsecond
	r := both(t, c)
	first, min, total := spinResult(t, r)
	if first <= 0 || min < step {
		t.Fatalf("first=%d min=%d: a read did not advance the clock by the step %d", first, min, step)
	}
	if min%step != 0 {
		t.Fatalf("min %d not a whole number of steps %d", min, step)
	}
	if total < 999*step || total > 999*10*step {
		t.Fatalf("total %dns over 1000 reads at 1us: reads did not each add the step", total)
	}
}

// TestClockStepIds: with the step on, consecutive raw reads of each clock id
// are later than the one before, by whole steps (exectest's clockstep mode),
// and each id's total advance over the reads is two steps per read, so a
// step that reached only one of the two ids fails here. The minimum alone
// cannot tell the ids apart: both ids read the node's shared compSkew, so a
// step gated on one id still reaches the other through the interleaved
// sibling reads, and each id's smallest delta stays the step; the total
// advance per id (two steps per read) does not (199 steps, half). Before the
// guest's sleep, the file times and wall0 move by whole steps against the
// same seed off; after the sleep they are merely later, because the sleep's
// own deadline is read in guest time and so wakes a whole number of steps
// early. In both engines.
func TestClockStepIds(t *testing.T) {
	const (
		step  = int64(time.Millisecond)
		reads = 200 // exectest's clockstep mode
	)
	c := procCfg(7, "clockstep")
	c.ClockStep = time.Millisecond
	r := both(t, c)
	got := results(r, "n0.0")
	if len(got) != 1 {
		t.Fatalf("results %q\n%s", got, tail(r.Trace, 20))
	}
	var mins, tots [2]int64
	if _, err := fmt.Sscanf(got[0], "clockstep min0=%d min1=%d tot0=%d tot1=%d", &mins[0], &mins[1], &tots[0], &tots[1]); err != nil {
		t.Fatalf("result %q: %v", got[0], err)
	}
	for id, min := range mins {
		if min < step || min%step != 0 {
			t.Fatalf("clock id %d: smallest delta %d, want a positive multiple of the step %d", id, min, step)
		}
	}
	// each id rides the shared skew both its own and the sibling's reads
	// advance: 199 gaps of at least two steps per id, not one.
	for id, tot := range tots {
		if lo, hi := 2*(reads-1)*step, 2*reads*10*step; tot < lo || tot > hi {
			t.Fatalf("clock id %d: total advance %d over %d reads, want in [%d, %d] (two steps per read, ten reads' headroom)", id, tot, reads, lo, hi)
		}
	}

	// both knobs: the charge rides on top of the step (wasi.go adds the step
	// whatever clockRng is), so each id's total advance is still two steps per
	// read, far over the charge's own draws (at most 2us per read at 1us
	// charge: under a millisecond all told, against a 398ms bound)
	cb := procCfg(7, "clockstep")
	cb.ClockStep = time.Millisecond
	cb.ClockCharge = time.Microsecond
	r2 := both(t, cb)
	got2 := results(r2, "n0.0")
	if len(got2) != 1 {
		t.Fatalf("results %q\n%s", got2, tail(r2.Trace, 20))
	}
	var tots2 [2]int64
	if _, err := fmt.Sscanf(got2[0], "clockstep min0=%d min1=%d tot0=%d tot1=%d", new(int64), new(int64), &tots2[0], &tots2[1]); err != nil {
		t.Fatalf("result %q: %v", got2[0], err)
	}
	for id, tot := range tots2 {
		if tot < 2*(reads-1)*step {
			t.Fatalf("clock id %d with the charge on too: total advance %d over %d reads, want at least %d (the step rides on the charge)", id, tot, reads, 2*(reads-1)*step)
		}
	}

	// file times and the wall clock: the mtime of a file written after a
	// reading is never before the reading, and the skew the reading
	// accumulated moves it by whole steps until the sleep
	const big = int64(100 * time.Millisecond)
	off := procRun(t, procCfg(7, "clockphase"))
	cp := procCfg(7, "clockphase")
	cp.ClockStep = 100 * time.Millisecond
	on := both(t, cp)
	w0, mt, w1, mo := phaseResult(t, off)
	p0, pm, p1, pmo := phaseResult(t, on)
	for _, e := range [2]struct {
		name string
		d    int64
	}{{"wall0", p0 - w0}, {"mtime", pm - mt}} {
		if e.d <= 0 || e.d%big != 0 {
			t.Fatalf("%s moved %d with the step on: want a positive multiple of %d", e.name, e.d, big)
		}
	}
	if p1 <= w1 || pmo <= mo {
		t.Fatalf("after the sleep: wall1 %d -> %d, mono %d -> %d, want both later", w1, p1, mo, pmo)
	}
	if pm < p0 {
		t.Fatalf("mtime %d before the reading taken before the write, %d", pm, p0)
	}

	// the gate on file times (fs.go writeFilestat): the skew joins them only
	// with the step on, so a ClockCharge-only run stats exactly what the off
	// run stats at the same seed — a trace recorded with the charge before
	// the knob replays with its old stat times
	cc := procCfg(7, "clockphase")
	cc.ClockCharge = time.Millisecond
	_, cm, _, _ := phaseResult(t, procRun(t, cc))
	if cm != mt {
		t.Fatalf("ClockCharge-only mtime %d, off run's %d: the charge alone must not move file times (fs.go writeFilestat)", cm, mt)
	}

	// both knobs: the file time still carries the step's skew with the charge
	// on too — the gate is the step alone, not the charge being off. At least
	// one reading precedes the write (clockphase reads before it writes), so
	// the mtime is at least one step over the off run's at the same seed; the
	// charge's own draws ride on the same skew and stay under the bound. A
	// gate that also required the charge off would stat the bare clock here
	// (the stat precedes the run's first sleep, so s.now is the off run's),
	// and the file written after a reading could predate it.
	bc := procCfg(7, "clockphase")
	bc.ClockStep = 100 * time.Millisecond
	bc.ClockCharge = time.Millisecond
	_, bm, _, _ := phaseResult(t, procRun(t, bc))
	if bm-mt < big {
		t.Fatalf("mtime with the step and the charge on moved %d over the off run's, want at least the step %d (fs.go writeFilestat's gate is the step alone)", bm-mt, big)
	}
}

// TestClockStepTimer: a guest that only spins on the clock reaches its own
// 5ms timer (the deadline is read in guest time, the step included) and sees
// it fire after 5ms of its own time, no earlier and not by much later.
func TestClockStepTimer(t *testing.T) {
	c := procCfg(2, "clocktimer")
	c.ClockStep = 50 * time.Microsecond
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

// TestClockStepDeterministic: the same seed twice gives the same trace, and
// the knob moves it against the off run and against another step. The seed
// itself does not enter (no draw, no stream), so two seeds legitimately give
// the same trace here, unlike under ClockCharge.
func TestClockStepDeterministic(t *testing.T) {
	run := func(d time.Duration) *Result {
		c := procCfg(5, "clockspin")
		c.ClockStep = d
		return procRun(t, c)
	}
	a, b := run(time.Microsecond), run(time.Microsecond)
	if !bytes.Equal(a.Trace, b.Trace) || a.TraceHash != b.TraceHash {
		t.Fatal("same seed, different trace")
	}
	if run(2*time.Microsecond).TraceHash == a.TraceHash {
		t.Fatal("another step, same trace")
	}
	if run(0).TraceHash == a.TraceHash {
		t.Fatal("step off, same trace as on")
	}
}

// TestClockStepAbstime: a poll_oneoff abstime deadline is in guest time, so
// it subtracts the node's compute skew, whatever put it there — the step's
// advances included: the deadline for "now + 4ms" read after 3ms of step is
// 4ms after the sim clock, not 1ms.
func TestClockStepAbstime(t *testing.T) {
	s := &Sim{cfg: Config{RunSpec: RunSpec{Seed: 1}}, now: 7e6, clk: simClock{realEpoch: epoch, monoOff: []int64{1e6}, realOff: []int64{2e6}, compSkew: []int64{3 * int64(time.Millisecond)}}}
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

// TestClockStepFilestatSkew: writeFilestat's compute-skew term is the writing
// node's own skew (not node 0's), and it joins the stat times only with the
// step on (fs.go's gate): a ClockCharge-only skew stays out, so a trace
// recorded with the charge before the knob replays with its own stat times.
func TestClockStepFilestatSkew(t *testing.T) {
	stat := func(step time.Duration) uint64 {
		s := &Sim{cfg: Config{RunSpec: RunSpec{Seed: 1}}, now: 5,
			clk: simClock{compSkew: []int64{100, 200}}}
		s.cfg.ClockStep = step // not in the literal: ClockStep is RunSpec's, and -lang go1.26 refuses a promoted field there
		mem := stubMem{b: make([]byte, 64)}
		s.writeFilestat(stubMod{name: "n1.0", mem: mem}, 0, &node{id: 1}, &disk.Inode{Dir: true})
		return binary.LittleEndian.Uint64(mem.b[40:])
	}
	if got := stat(time.Nanosecond); got != 205 {
		t.Fatalf("node 1's mtime %d, want now 5 plus its own skew 200 (not node 0's 100)", got)
	}
	if got := stat(0); got != 5 {
		t.Fatalf("mtime %d with the step off, want the bare now 5: the ClockCharge-only skew 200 stays out (the gate)", got)
	}
}
