package host

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/fastpath"
	"go.escoza.com/mangosim/internal/goenv"
	"go.escoza.com/mangosim/stdoverlay"
)

// Config.SpinYield: a node that loops
// on non-blocking host calls blocks in a spin wait every spinYieldAfter
// calls. testdata/spinwrite is the guest; each run has a Config.Ctx wall
// deadline so a livelock fails fast.

var (
	swOnce sync.Once
	swWasm []byte
	swErr  error
)

// spinwriteWasm builds testdata/spinwrite with the stdoverlay exec set (for
// -mode child), once.
func spinwriteWasm(t testing.TB) []byte {
	t.Helper()
	swOnce.Do(func() {
		dir, err := os.MkdirTemp("", "mangosim-spinwrite")
		if err != nil {
			swErr = err
			return
		}
		defer os.RemoveAll(dir)
		gocmd, err := goenv.Tool()
		if err != nil {
			swErr = err
			return
		}
		b, err := stdoverlay.Write(stdoverlay.Options{Go: gocmd}, filepath.Join(dir, "ov"), stdoverlay.Exec)
		if err != nil {
			swErr = err
			return
		}
		out := filepath.Join(dir, "spinwrite.wasm")
		cmd := exec.Command(b.Go, append(append([]string{"build", "-trimpath", "-buildvcs=false", "-o", out}, b.Flags()...), "./testdata/spinwrite")...)
		cmd.Env = append(append(os.Environ(), b.Env...), "GOOS=wasip1", "GOARCH=wasm")
		if o, err := cmd.CombinedOutput(); err != nil {
			swErr = fmt.Errorf("build spinwrite: %v\n%s", err, o)
			return
		}
		swWasm, swErr = os.ReadFile(out)
	})
	if swErr != nil {
		t.Fatal(swErr)
	}
	return swWasm
}

// swCfg is a one-node spinwrite run with args, the knob at y, stopping at
// stop. It carries no wall deadline: each Run gets its own (swRun, swRunWasm,
// or wallCtx at the call site), so one config shared by several runs does not
// hand the later ones what the earlier ones left. It builds the guest wasm
// first: the deadline must not cover the once-only build.
func swCfg(t *testing.T, y, stop time.Duration, args ...string) Config {
	spinwriteWasm(t)
	return Config{
		RunSpec: RunSpec{
			Seed:      1,
			Nodes:     1,
			StopAt:    stop,
			Net:       DefaultNet(),
			SpinYield: y,
			Args:      func(int) []string { return args },
		},
		Harness: Harness{Fast: true},
	}
}

func swRun(t *testing.T, c Config) *Result {
	t.Helper()
	c.Ctx = wallCtx(t, 30*time.Second)
	r, err := Run(spinwriteWasm(t), c)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// spinLines counts the trace's "spinyield" lines.
func spinLines(tr []byte) int { return bytes.Count(tr, []byte(" spinyield ")) }

// TestSpinYieldOff: with the knob off a bounded spin runs in one step at
// virtual time 0 and the sleeping sibling never runs: the run is what it
// was before the knob (R2; hashcheck covers the rest).
func TestSpinYieldOff(t *testing.T) {
	r := swRun(t, swCfg(t, 0, time.Second, "-n", "5000"))
	if r.Steps != 1 || r.VirtEnd != 0 || spinLines(r.Trace) != 0 {
		t.Fatalf("off: steps=%d virt=%v spinyield=%d, want 1 0 0\n%s", r.Steps, r.VirtEnd, spinLines(r.Trace), tail(r.Trace, 5))
	}
	wantResults(t, r, "spun i=5000 bran=false")
	c := swCfg(t, -time.Nanosecond, time.Second)
	if _, err := Run(nil, c); err == nil || !strings.Contains(err.Error(), "SpinYield") {
		t.Fatalf("negative SpinYield: %v", err)
	}
	c.SpinYield = SpinYieldMax + 1
	if _, err := Run(nil, c); err == nil || !strings.Contains(err.Error(), "SpinYield") {
		t.Fatalf("SpinYield above max: %v", err)
	}
}

// TestSpinYieldAdvancesTime: an endless spin reaches StopAt with the knob
// on, one spin wait per spinYieldAfter calls (each loop iteration is one
// fd_write, one "| e" line). On the old code the run is stopped by Ctx.
func TestSpinYieldAdvancesTime(t *testing.T) {
	const y, stop = 10 * time.Millisecond, 200 * time.Millisecond
	spinwriteWasm(t)
	t0 := time.Now()
	r := swRun(t, swCfg(t, y, stop))
	el := time.Since(t0)
	writes := bytes.Count(r.Trace, []byte(" | e"))
	t.Logf("%d writes, %d spin waits in %v wall: %v per call (c_call)", writes, spinLines(r.Trace), el.Round(time.Millisecond), el/time.Duration(max(writes, 1)))
	if r.VirtEnd != stop {
		t.Fatalf("virt=%v, want StopAt %v\n%s", r.VirtEnd, stop, tail(r.Trace, 5))
	}
	if got, want := spinLines(r.Trace), int(stop/y); got < want-1 || got > want+1 {
		t.Fatalf("spinyield lines %d, want about %d", got, want)
	}
	// Between two spin waits: the write that waited, then spinYieldAfter-1.
	var gaps []int
	cnt := -1
	for _, ln := range strings.Split(string(r.Trace), "\n") {
		switch {
		case strings.Contains(ln, " spinyield "):
			if cnt >= 0 {
				gaps = append(gaps, cnt)
			}
			cnt = 0
		case cnt >= 0 && strings.Contains(ln, " | e"):
			cnt++
		}
	}
	// The Go runtime's own host calls (clock reads in a GC) count too, so a
	// gap can hold fewer writes, never more.
	if len(gaps) < 5 {
		t.Fatalf("only %d gaps", len(gaps))
	}
	full := 0
	for i, g := range gaps {
		if g > spinYieldAfter {
			t.Fatalf("gap %d: %d writes between spin waits, want at most %d", i, g, spinYieldAfter)
		}
		if g == spinYieldAfter {
			full++
		}
	}
	if full*2 < len(gaps) {
		t.Fatalf("%d of %d gaps hold %d writes: %v", full, len(gaps), spinYieldAfter, gaps)
	}
}

// TestSpinYieldSiblingStillStarved pins the plan's §2 limit: the host
// cannot make the spinner's own goroutines switch, so B (a 10ms sleep)
// never runs during the spin even though virtual time passes it.
func TestSpinYieldSiblingStillStarved(t *testing.T) {
	r := swRun(t, swCfg(t, time.Millisecond, time.Second, "-n", "20000"))
	wantResults(t, r, "spun i=20000 bran=false")
	if r.VirtEnd < 10*time.Millisecond {
		t.Fatalf("virt=%v: the spin waits did not pass B's 10ms", r.VirtEnd)
	}
}

// TestSpinYieldChild: a child process's spin waits advance time too
// (procNext scans the children's timed subs).
func TestSpinYieldChild(t *testing.T) {
	const stop = 200 * time.Millisecond
	c := swCfg(t, 10*time.Millisecond, stop, "-mode", "child")
	c.Argv0 = SelfExe
	r := swRun(t, c)
	if r.VirtEnd != stop || bytes.Contains(r.Trace, []byte("quiescent")) {
		t.Fatalf("virt=%v, want StopAt %v\n%s", r.VirtEnd, stop, tail(r.Trace, 5))
	}
	if !bytes.Contains(r.Trace, []byte("/p")) || spinLines(r.Trace) < 10 {
		t.Fatalf("no child spin waits (%d)\n%s", spinLines(r.Trace), tail(r.Trace, 5))
	}
}

// TestSpinYieldWakeStats: Config.Wakes classifies a spin-wait sub as timed
// (wakePoll's deadline and its negated fd test, wakeResume).
func TestSpinYieldWakeStats(t *testing.T) {
	s := &Sim{wk: newWakeRun()}
	s.now = 100
	n := &node{}
	ready := []sub{{tag: subSpin, deadline: 100}}
	s.wakePoll(n, ready, false)
	if s.wk.Immediate != 1 || s.wk.ImmClockOnly != 1 {
		t.Fatalf("non-blocking spin sub: immediate=%d clockonly=%d, want 1 1", s.wk.Immediate, s.wk.ImmClockOnly)
	}
	s.wakePoll(n, []sub{{tag: subSpin, deadline: 100 + int64(time.Millisecond)}}, true)
	if s.wk.ReqHist[nWakeBuckets-1] != 0 {
		t.Fatalf("blocking spin sub counted as no deadline: %v", s.wk.ReqHist)
	}
	s.wakeResume(n, ready)
	if s.wk.WokeTimer != 1 || s.wk.WokeFD != 0 {
		t.Fatalf("spin sub woke timer=%d fd=%d, want 1 0", s.wk.WokeTimer, s.wk.WokeFD)
	}
}

// TestSpinYieldClockStepImmune: a clock step shifts a node's (and its
// child's) clock subs, not a spin wait.
func TestSpinYieldClockStepImmune(t *testing.T) {
	const dl, mono = int64(100 * time.Millisecond), 30 * time.Millisecond
	n := &node{id: 0, name: "n0.0", subs: []sub{{tag: 0, deadline: dl}, {tag: subSpin, deadline: dl}}}
	k := &node{id: 0, state: stBlocked, subs: []sub{{tag: 0, deadline: dl}, {tag: subSpin, deadline: dl}}}
	s := &Sim{nodes: []*node{n}, procs: simProcs{procs: []*node{k}}, clk: simClock{monoOff: make([]int64, 1), realOff: make([]int64, 1)}}
	s.fireClock(ClockStep{Node: 0, Mono: mono})
	for _, x := range []*node{n, k} {
		if x.subs[0].deadline != dl-int64(mono) || x.subs[1].deadline != dl {
			t.Fatalf("after step: clock %d spin %d, want %d %d", x.subs[0].deadline, x.subs[1].deadline, dl-int64(mono), dl)
		}
	}
}

// TestSpinYieldKillDuringWait: a kill that lands in a spin wait unwinds the
// node like any kill (exit 137), it restarts, and the run reaches StopAt.
func TestSpinYieldKillDuringWait(t *testing.T) {
	const stop = 200 * time.Millisecond
	c := swCfg(t, 10*time.Millisecond, stop)
	c.Kills = []Kill{{Node: 0, At: 55 * time.Millisecond, RestartAt: 100 * time.Millisecond}}
	r := swRun(t, c)
	if r.VirtEnd != stop {
		t.Fatalf("virt=%v, want %v\n%s", r.VirtEnd, stop, tail(r.Trace, 5))
	}
	tr := string(r.Trace)
	for _, want := range []string{"0.055000000 n0.0  KILL", "n0.0  exit 137", "0.100000000 n0.1  spawn", "n0.1  spinyield"} {
		if !strings.Contains(tr, want) {
			t.Errorf("trace lacks %q", want)
		}
	}
	if t.Failed() {
		t.Log(grepTrace(tr, "n0.0  [A-Z]|exit|spawn"))
	}
}

// grepTrace returns the trace lines containing any of the |-separated words.
func grepTrace(tr, words string) string {
	var out []string
	for _, ln := range strings.Split(tr, "\n") {
		for _, w := range strings.Split(words, "|") {
			if strings.Contains(ln, w) {
				out = append(out, ln)
				break
			}
		}
	}
	return strings.Join(out, "\n")
}

// TestSpinYieldPeerDeath is the paxi B1 shape: n1 is killed at 500ms, n0's
// reader then spins on read error + fd_write. With the knob the run reaches
// StopAt and n1's restart and its timers happen at their virtual times;
// without it, Ctx stops the run.
func TestSpinYieldPeerDeath(t *testing.T) {
	const stop = 2 * time.Second
	c := swCfg(t, 50*time.Millisecond, stop, "-mode", "peer")
	c.Nodes = 2
	c.Args = func(id int) []string { return []string{"-mode", "peer", "-id", fmt.Sprint(id)} }
	c.Kills = []Kill{{Node: 1, At: 500 * time.Millisecond, RestartAt: time.Second}}
	r := swRun(t, c)
	if r.VirtEnd != stop {
		t.Fatalf("virt=%v, want %v\n%s", r.VirtEnd, stop, tail(r.Trace, 5))
	}
	tr := string(r.Trace)
	if !strings.Contains(tr, "n0.0  | read error") || spinLines(r.Trace) == 0 {
		t.Fatalf("n0 never spun\n%s", tail(r.Trace, 10))
	}
	for _, want := range []string{"1.000000000 n1.1  spawn", "1.100000000 n1.1  | RESULT tick 100", "1.900000000 n1.1  | RESULT tick 900"} {
		if !strings.Contains(tr, want) {
			t.Errorf("trace lacks %q\n%s", want, grepTrace(tr, "n1.|KILL"))
		}
	}
	// Knob off: n0 spins at 500ms forever and only the wall deadline ends it.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	c.SpinYield, c.Ctx = 0, ctx
	if r, err := Run(spinwriteWasm(t), c); r != nil || !errors.Is(err, ErrStopped) {
		t.Fatalf("knob off: want ErrStopped and no result, got %v %v", r != nil, err)
	}
}

// TestSnapshotRefusesHostWait: snapshot() itself, called with a node parked
// in a host wait (which branchDue never does), still refuses it with a bare
// *HostWaitError, the fail-closed guard; a fork that sets an out-of-range
// SpinYield is refused by its validation. A branch asked for inside a wait
// moves past it (branchwait_test.go).
func TestSnapshotRefusesHostWait(t *testing.T) {
	for _, tag := range []uint8{subSpin, subDisk} {
		s := bwSim(bwNode("n0.0", stBlocked, tag)) // one node: snapshot() would read a parked one's memory
		sn, err := s.snapshot()
		var hw *HostWaitError
		if sn != nil || !errors.As(err, &hw) || hw.Node != "n0.0" || hw.Tag != tag || hw.From != 0 || hw.End != 0 || errors.Is(err, ErrNoBranchPoint) {
			t.Fatalf("snapshot() with n0.0 in wait %d: %v %v", tag, sn != nil, err)
		}
	}
	// A branch while the guest sleeps (before its spin) is taken; a fork
	// that sets SpinYield 2s is refused.
	c := swCfg(t, 10*time.Millisecond, 200*time.Millisecond, "-at", "100ms")
	c.Branch = &Branch{At: 50 * time.Millisecond, Seed: 2}
	c.Ctx = wallCtx(t, 30*time.Second)
	sn, err := TakeSnapshot(spinwriteWasm(t), c)
	if err != nil {
		t.Fatalf("branch before the spin: %v", err)
	}
	if _, err := sn.ForkWith(3, nil, func(c *Config) { c.SpinYield = 2 * time.Second }); err == nil || !strings.Contains(err.Error(), "SpinYield") {
		t.Fatalf("fork with SpinYield 2s: %v", err)
	}
}

// TestSpinYieldResetOnBlock: a real block resets the count, so a guest that
// blocks (an fsync wait, a poll_oneoff sleep) every 100 calls never takes a
// spin wait.
func TestSpinYieldResetOnBlock(t *testing.T) {
	for _, m := range []string{"fsync", "sleep"} {
		t.Run(m, func(t *testing.T) {
			const stop = 200 * time.Millisecond
			c := swCfg(t, time.Millisecond, stop, "-mode", m)
			c.Disk = disk.Mode{FsyncLat: time.Millisecond}
			r := swRun(t, c)
			if r.VirtEnd != stop {
				t.Fatalf("virt=%v, want %v\n%s", r.VirtEnd, stop, tail(r.Trace, 5))
			}
			if got := spinLines(r.Trace); got != 0 {
				t.Fatalf("%d spinyield lines, want 0", got)
			}
		})
	}
}

// TestMonoReadStreak: Result.MaxMonoReads, the clock-read streak exec's
// spin-stall hint reads, counts the monotonic reads of a goroutine that
// yields with a timer pending, with the knob off; it does not count a loop
// of writes, which reads no clock (review 4472 item 1: a slow test is no
// stall); it keeps growing across spin waits with the knob on (a spin wait
// is part of the spin, hostWait subSpin); and it restarts at every real
// block (an fsync wait, a sleep; a wait for a child too, both as the
// poll_oneoff block that proc_waitfd gives os.Process.Wait and as the park
// of a direct syscall.Wait4, mangosim.proc_wait).
func TestMonoReadStreak(t *testing.T) {
	off := swRun(t, swCfg(t, 0, time.Second, "-mode", "gosched", "-n", "5000"))
	if off.MaxMonoReads < 5000 {
		t.Fatalf("knob off: MaxMonoReads=%d, want at least one read per each of the 5000 rounds", off.MaxMonoReads)
	}
	if w := swRun(t, swCfg(t, 0, time.Second, "-n", "5000")); w.MaxMonoReads >= spinYieldAfter {
		t.Fatalf("write loop: MaxMonoReads=%d, want below %d (fd_write reads no clock)", w.MaxMonoReads, spinYieldAfter)
	}
	on := swRun(t, swCfg(t, 10*time.Millisecond, 200*time.Millisecond, "-mode", "gosched"))
	if waits := spinLines(on.Trace); waits < 2 || on.MaxMonoReads < int64(waits-1)*spinYieldAfter {
		t.Fatalf("knob on: MaxMonoReads=%d over %d spin waits, want at least %d (the streak spans spin waits)", on.MaxMonoReads, waits, int64(waits-1)*spinYieldAfter)
	}
	// -blk child: os.Process.Wait blocks in poll_oneoff on the proc_waitfd
	// fd, and its syscall.Wait4 then finds the child done, so this row never
	// reaches procWait's park; the poll_oneoff block restarts the streak.
	ch := swCfg(t, 0, time.Second, "-mode", "gosched", "-n", "5000", "-blk", "child")
	ch.Argv0 = SelfExe
	if r := swRun(t, ch); r.MaxMonoReads >= spinYieldAfter || !bytes.Contains(r.Trace, []byte("RESULT child <nil>")) {
		t.Fatalf("child: MaxMonoReads=%d, want below %d after the child wait's poll_oneoff block (it restarts the streak), and the child run\n%s", r.MaxMonoReads, spinYieldAfter, tail(r.Trace, 5))
	}
	// -blk wait4: a direct syscall.Wait4 while the child sits in its -at 1s
	// virtual sleep (no virtual time passes while the parent runs) is
	// procWait's park (proc.go), the reset the child row cannot see dropped.
	w4 := swCfg(t, 0, time.Second, "-mode", "gosched", "-n", "5000", "-blk", "wait4")
	w4.Argv0 = SelfExe
	if r := swRun(t, w4); r.MaxMonoReads >= spinYieldAfter || !bytes.Contains(r.Trace, []byte("RESULT wait4 <nil>")) {
		t.Fatalf("wait4: MaxMonoReads=%d, want below %d after the proc_wait park (it restarts the streak), and the waited child\n%s", r.MaxMonoReads, spinYieldAfter, tail(r.Trace, 5))
	}
	for _, m := range []string{"fsync", "sleep"} {
		c := swCfg(t, time.Millisecond, 200*time.Millisecond, "-mode", "gosched", "-blk", m)
		c.Disk = disk.Mode{FsyncLat: time.Millisecond}
		if r := swRun(t, c); r.MaxMonoReads >= spinYieldAfter {
			t.Fatalf("%s: MaxMonoReads=%d, want below %d (a real block restarts the streak)", m, r.MaxMonoReads, spinYieldAfter)
		}
	}
}

// TestMonoReadCount: Result.MaxMonoReads counts each monotonic clock read
// once and a time.Now (a realtime read, then a monotonic one) not at all
// (review 4479 item 2). The reads guest blocks once, then makes its reads;
// the runtime's own reads around them are the same in every run, so the
// difference between runs is exact.
func TestMonoReadCount(t *testing.T) {
	reads := func(since, now int) int64 {
		return swRun(t, swCfg(t, 0, time.Second, "-mode", "reads", "-n", strconv.Itoa(since), "-now", strconv.Itoa(now))).MaxMonoReads
	}
	base := reads(2000, 0)
	if base < 2000 {
		t.Fatalf("2000 time.Since: MaxMonoReads=%d, want at least 2000", base)
	}
	if d := reads(2500, 0) - base; d != 500 {
		t.Fatalf("500 more time.Since: MaxMonoReads grew by %d, want exactly 500", d)
	}
	if d := reads(2001, 0) - base; d != 1 {
		t.Fatalf("1 more time.Since: MaxMonoReads grew by %d, want exactly 1", d)
	}
	if d := reads(2000, 500) - base; d != 0 {
		t.Fatalf("500 time.Now after the time.Since calls: MaxMonoReads grew by %d, want 0 (the pair is skipped)", d)
	}
}

// TestCapMonoReads: Result.CapMonoReads and StoppedError.CapMonoReads carry
// the fresh monoReads count of the run-ending incarnation when the guest
// memory cap refused it a grow, at the refusal itself (capMem.Reallocate), not
// at the end of the run after Go's runtime has parked and reset the streak.
// Only reads after the last successful grow that was not itself inside a
// clock-read run count (review pr77-gemini-r3 claim 1): a finite clock-read
// loop that ended before the allocation work that reached the cap is excluded
// once the allocation work continues without reads, even when one read during
// the allocation work follows it. The value is the
// run-ending incarnation's (the last cap refusal in exit order), and a child
// process's streak never stands in for the run-ending node's (claim 3).
func TestCapMonoReads(t *testing.T) {
	// A refused grow records the streak on the incarnation's node.
	n := &node{monoReads: 517632}
	a := &capAlloc{n: n, cap: 1 << 20}
	m := &capMem{a: a, buf: make([]byte, 0, 16)}
	if got := m.Reallocate(2 << 20); got != nil {
		t.Fatalf("Reallocate past the cap returned %d bytes, want nil", len(got))
	}
	if !n.memCapHit || n.capMonoReads != 517632 {
		t.Fatalf("refused grow: memCapHit=%v capMonoReads=%d, want true and 517632", n.memCapHit, n.capMonoReads)
	}
	// A later, lower streak does not lower the record.
	n.monoReads = 6
	if got := m.Reallocate(2 << 20); got != nil || n.capMonoReads != 517632 {
		t.Fatalf("second refused grow: capMonoReads=%d, want 517632 kept", n.capMonoReads)
	}
	// A grow under the cap records nothing.
	n2 := &node{monoReads: 3000}
	a2 := &capAlloc{n: n2, cap: 1 << 20}
	m2 := &capMem{a: a2, buf: make([]byte, 0, 16)}
	if got := m2.Reallocate(1 << 19); got == nil {
		t.Fatal("Reallocate under the cap returned nil")
	}
	if n2.memCapHit || n2.capMonoReads != 0 {
		t.Fatalf("grow under the cap: memCapHit=%v capMonoReads=%d, want false and 0", n2.memCapHit, n2.capMonoReads)
	}
	// A successful grow makes the current streak the baseline: a refusal
	// straight after it (no read since) records nothing.
	n3 := &node{monoReads: 3000}
	a3 := &capAlloc{n: n3, cap: 1 << 20}
	m3 := &capMem{a: a3, buf: make([]byte, 0, 16)}
	if got := m3.Reallocate(1 << 19); got == nil || n3.growMonoReads != 3000 {
		t.Fatalf("grow under the cap: got nil=%v growMonoReads=%d, want a grow and 3000", got == nil, n3.growMonoReads)
	}
	if got := m3.Reallocate(2 << 20); got != nil || n3.capMonoReads != 0 {
		t.Fatalf("refusal after the last grow: capMonoReads=%d, want 0 (a stale streak)", n3.capMonoReads)
	}
	// The first successful grow since the last block is the baseline, so one
	// read after it counts as one read, not the whole streak (round-3 claim 1).
	n3.monoReads++
	if got := m3.Reallocate(2 << 20); got != nil || n3.capMonoReads != 1 {
		t.Fatalf("refusal after one more read: capMonoReads=%d, want 1", n3.capMonoReads)
	}
	// Round-3 claim 1: a finished 2000-read loop, then the allocation work
	// with one read per grow. The first grow after the loop is the baseline,
	// so the loop's reads are not evidence and the refusal records only the
	// reads after it.
	n5 := &node{monoReads: 2000}
	a5 := &capAlloc{n: n5, cap: 1 << 20}
	m5 := &capMem{a: a5, buf: make([]byte, 0, 16)}
	if got := m5.Reallocate(1 << 19); got == nil || n5.growMonoReads != 2000 {
		t.Fatalf("stale loop then first grow: got nil=%v growMonoReads=%d, want a grow and 2000", got == nil, n5.growMonoReads)
	}
	n5.monoReads++
	if got := m5.Reallocate(2 << 20); got != nil || n5.capMonoReads != 1 {
		t.Fatalf("stale loop then refusal after one read: capMonoReads=%d, want 1 (not the loop's 2000)", n5.capMonoReads)
	}
	// A grow with reads since the previous grow is inside a clock-read run:
	// the reads stay in the evidence and the baseline does not move.
	n6 := &node{monoReads: 2000}
	a6 := &capAlloc{n: n6, cap: 1 << 20}
	m6 := &capMem{a: a6, buf: make([]byte, 0, 16)}
	if got := m6.Reallocate(1 << 19); got == nil || n6.monoBase != 2000 {
		t.Fatalf("first grow: got nil=%v monoBase=%d, want a grow and 2000", got == nil, n6.monoBase)
	}
	n6.monoReads += 100
	if got := m6.Reallocate(1 << 19); got == nil || n6.monoBase != 2000 {
		t.Fatalf("second grow: got nil=%v monoBase=%d, want the first grow's 2000 kept", got == nil, n6.monoBase)
	}
	n6.monoReads++
	if got := m6.Reallocate(2 << 20); got != nil || n6.capMonoReads != 101 {
		t.Fatalf("refusal after two grows: capMonoReads=%d, want 101 (reads since the first grow)", n6.capMonoReads)
	}
	// A grow with no read since the previous grow is not inside a clock-read
	// run: it resets the baseline, so a finished loop's reads are excluded.
	n7 := &node{}
	a7 := &capAlloc{n: n7, cap: 1 << 20}
	m7 := &capMem{a: a7, buf: make([]byte, 0, 16)}
	if got := m7.Reallocate(1 << 19); got == nil || n7.monoBase != 0 {
		t.Fatalf("silent first grow: got nil=%v monoBase=%d, want a grow and 0", got == nil, n7.monoBase)
	}
	n7.monoReads = 2000 // the finished loop
	if got := m7.Reallocate(1 << 19); got == nil || n7.monoBase != 0 {
		t.Fatalf("grow after the loop: got nil=%v monoBase=%d, want 0 kept (the loop is still inside the run)", got == nil, n7.monoBase)
	}
	if got := m7.Reallocate(1 << 19); got == nil || n7.monoBase != 2000 {
		t.Fatalf("silent grow after the loop: got nil=%v monoBase=%d, want 2000 (the loop excluded)", got == nil, n7.monoBase)
	}
	n7.monoReads += 100
	if got := m7.Reallocate(1 << 19); got == nil || n7.monoBase != 2000 {
		t.Fatalf("read grow: got nil=%v monoBase=%d, want 2000 kept", got == nil, n7.monoBase)
	}
	n7.monoReads++
	if got := m7.Reallocate(2 << 20); got != nil || n7.capMonoReads != 101 {
		t.Fatalf("refusal after the silent reset: capMonoReads=%d, want 101 (the loop excluded)", n7.capMonoReads)
	}
	// Round-4: a finished loop, then one grow (still inside the read run, so
	// the baseline stays before the loop), then a refusal with no read since
	// that grow. Nothing is read at the refusal, so nothing is recorded.
	n8 := &node{}
	a8 := &capAlloc{n: n8, cap: 1 << 20}
	m8 := &capMem{a: a8, buf: make([]byte, 0, 16)}
	if got := m8.Reallocate(1 << 19); got == nil || n8.monoBase != 0 {
		t.Fatalf("r4 silent first grow: got nil=%v monoBase=%d, want a grow and 0", got == nil, n8.monoBase)
	}
	n8.monoReads = 2000 // the finished loop
	if got := m8.Reallocate(1 << 19); got == nil || n8.monoBase != 0 || n8.growMonoReads != 2000 {
		t.Fatalf("r4 grow after the loop: got nil=%v monoBase=%d growMonoReads=%d, want 0 and 2000", got == nil, n8.monoBase, n8.growMonoReads)
	}
	if got := m8.Reallocate(2 << 20); got != nil || n8.capMonoReads != 0 {
		t.Fatalf("r4 refusal with no read since the last grow: capMonoReads=%d, want 0 (the finished loop is no evidence)", n8.capMonoReads)
	}
	// recordCapMonoReads is the one place the freshness rule lives: the
	// watched grow's refusal at exit (node.exited) calls it too, so its
	// stale/fresh split is the same.
	n4 := &node{monoReads: 2000, growMonoReads: 2000, monoBase: 2000, growMonoSeen: true}
	n4.recordCapMonoReads()
	if n4.capMonoReads != 0 {
		t.Fatalf("recordCapMonoReads on a stale streak: capMonoReads=%d, want 0", n4.capMonoReads)
	}
	n4.monoReads = 2001
	n4.recordCapMonoReads()
	if n4.capMonoReads != 1 {
		t.Fatalf("recordCapMonoReads after one read past the baseline: capMonoReads=%d, want 1", n4.capMonoReads)
	}
	// Stopped run: StoppedError.CapMonoReads carries maxCapMonoReads at the
	// stop (load-independent, through result()).
	root := &node{name: "n0.0", state: stDead, monoReads: 7, capMonoReads: 4321}
	stoppedSim := &Sim{
		stopped: true,
		ctx:     context.Background(),
		nodes:   []*node{root},
		byName:  map[string]*node{"n0.0": root},
		mem:     simMem{memCapHit: []string{"n0.0"}},
	}
	var se *StoppedError
	if _, err := stoppedSim.result(time.Now(), 0); !errors.As(err, &se) || se.CapMonoReads != 4321 || se.MaxMonoReads != 7 {
		t.Fatalf("stopped result(): err=%v se=%+v, want CapMonoReads=4321 MaxMonoReads=7", err, se)
	}
}

// TestSpinYieldDeterministic: two runs of a spin with a kill give the same
// trace, and Fast and the plain-instantiation path (Fast=false) agree.
func TestSpinYieldDeterministic(t *testing.T) {
	c := swCfg(t, 10*time.Millisecond, 200*time.Millisecond)
	c.Kills = []Kill{{Node: 0, At: 55 * time.Millisecond, RestartAt: 100 * time.Millisecond}}
	a := swRun(t, c)
	b := swRun(t, c)
	c.Fast = false
	f := swRun(t, c)
	if a.TraceHash != b.TraceHash || a.TraceHash != f.TraceHash {
		t.Fatalf("traces differ: %s %s fresh %s", a.TraceHash, b.TraceHash, f.TraceHash)
	}
	t.Logf("sha256=%s bytes=%d steps=%d spinyield=%d", a.TraceHash, len(a.Trace), a.Steps, spinLines(a.Trace))
}

// TestSpinYieldFastpathImports: every fastpath.Imports name is left out of
// the spin count, and the host exports exactly those names (fastpathFns), so
// a new pure import cannot be counted by mistake.
func TestSpinYieldFastpathImports(t *testing.T) {
	if len(fastpath.Imports) == 0 {
		t.Fatal("fastpath.Imports is empty")
	}
	var want, got []string
	for _, imp := range fastpath.Imports {
		name, ok := strings.CutPrefix(imp, "mangosim.")
		if !ok {
			t.Fatalf("fastpath import %q is not in module mangosim", imp)
		}
		if !noSpinCount[name] {
			t.Errorf("fastpath import %s counts toward SpinYield", imp)
		}
		want = append(want, name)
	}
	for _, f := range fastpathFns {
		got = append(got, f.name)
	}
	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("host exports fastpath imports %v, fastpath.Imports is %v", got, want)
	}
}

// TestSpinYieldFastpathSameTrace (fastpath/SPEC.md invariant 2 with the knob
// on): testdata/crcloop hashes in a pure-compute loop, more than
// spinYieldAfter fastpath calls per hash with no other host call. With
// SpinYield on, the build with the overlay gives the same trace as the one
// without it, and neither takes a spin wait (host/SPEC.md: no preemption of
// pure CPU spins).
func TestSpinYieldFastpathSameTrace(t *testing.T) {
	plain := buildFast(t, "./testdata/crcloop", false, 0, "")
	fast := buildFast(t, "./testdata/crcloop", true, 0, "")
	for _, y := range []time.Duration{0, 10 * time.Millisecond} {
		a := swRunWasm(t, plain, swCfg(t, y, time.Second))
		b := swRunWasm(t, fast, swCfg(t, y, time.Second))
		if a.FastCalls != 0 || b.FastCalls < 2*spinYieldAfter {
			t.Fatalf("SpinYield %v: %d fastpath calls without the overlay, %d with it; want 0 and >= %d", y, a.FastCalls, b.FastCalls, 2*spinYieldAfter)
		}
		if a.TraceHash != b.TraceHash || spinLines(b.Trace) != 0 || b.VirtEnd != a.VirtEnd {
			t.Fatalf("SpinYield %v: trace %s virt=%v without the overlay, %s virt=%v spinyield=%d with it\n%s", y, a.TraceHash, a.VirtEnd, b.TraceHash, b.VirtEnd, spinLines(b.Trace), tail(b.Trace, 5))
		}
		if got := results(b, "n0.0"); len(got) != 1 || !strings.HasPrefix(got[0], "crc=") {
			t.Fatalf("SpinYield %v: results %q", y, got)
		}
	}
}

// TestSpinYieldMixedLoop: a loop that interleaves one counted host call
// (fd_write) with one fastpath call and one non-blocking poll_oneoff per
// iteration still takes a spin wait every spinYieldAfter iterations, with and
// without the fastpath overlay. Neither of the other two calls resets the
// count: a fastpath call is not counted and not a block (noSpinCount), and a
// poll_oneoff that is already ready is not a block (wasi.go resets only when
// the node really blocks). Guards mutants that reset n.spin on a fastpath call
// (prof.go) or on a ready poll_oneoff (wasi.go); a pure fastpath loop
// (TestSpinYieldFastpathSameTrace) or a pure counted loop cannot see them.
func TestSpinYieldMixedLoop(t *testing.T) {
	const iters = 5000
	for _, fast := range []bool{false, true} {
		t.Run(fmt.Sprintf("overlay=%v", fast), func(t *testing.T) {
			wasm := buildFast(t, "./testdata/spinmix", fast, 0, "")
			r := swRunWasm(t, wasm, swCfg(t, time.Millisecond, time.Second, "-n", fmt.Sprint(iters)))
			want := fmt.Sprintf("mix n=%d bad=0 ", iters)
			if got := results(r, "n0.0"); len(got) != 1 || !strings.HasPrefix(got[0], want) {
				t.Fatalf("results %q, want prefix %q\n%s", got, want, tail(r.Trace, 5))
			}
			if fast != (r.FastCalls >= iters) || (!fast && r.FastCalls != 0) {
				t.Fatalf("overlay=%v: %d fastpath calls for %d iterations", fast, r.FastCalls, iters)
			}
			if got, min := spinLines(r.Trace), iters/spinYieldAfter; got < min {
				t.Fatalf("%d spinyield lines for %d iterations, want >= %d", got, iters, min)
			}
		})
	}
}

// swRunWasm is swRun for a guest other than spinwrite.
func swRunWasm(t *testing.T, wasm []byte, c Config) *Result {
	t.Helper()
	c.Ctx = wallCtx(t, 30*time.Second)
	r, err := Run(wasm, c)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// BenchmarkClockReads is the clock_time_get path that counts
// node.monoReads (review 4472 item 3): the spinwrite guest yields 20000
// times with a timer pending, one monotonic clock read per scheduling
// round, with SpinYield off. Each op is one run; ns/read is per round.
func BenchmarkClockReads(b *testing.B) {
	const rounds = 20000
	c := Config{
		RunSpec: RunSpec{
			Seed:   1,
			Nodes:  1,
			StopAt: time.Second,
			Net:    DefaultNet(),
			Args:   func(int) []string { return []string{"-mode", "gosched", "-n", strconv.Itoa(rounds)} },
		},
		Harness: Harness{Fast: true},
	}
	wasm := spinwriteWasm(b)
	if _, err := Run(wasm, c); err != nil { // compile outside the timer
		b.Fatal(err)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := Run(wasm, c); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N*rounds), "ns/read")
}
