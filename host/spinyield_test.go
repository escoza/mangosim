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
// stop, with a 30 s wall deadline. It builds the guest wasm first: the wall
// deadline must not cover the once-only build (it is cached after that).
func swCfg(t *testing.T, y, stop time.Duration, args ...string) Config {
	spinwriteWasm(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	return Config{
		RunSpec: RunSpec{
			Seed:      1,
			Nodes:     1,
			StopAt:    stop,
			Net:       DefaultNet(),
			SpinYield: y,
			Args:      func(int) []string { return args },
		},
		Harness: Harness{
			Fast: true,
			Ctx:  ctx,
		},
	}
}

func swRun(t *testing.T, c Config) *Result {
	t.Helper()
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

// TestSnapshotRefusesHostWait: a branch inside the spin storm finds the
// spinner in a spin wait and is refused with a *HostWaitError; a fork that
// sets an out-of-range SpinYield is refused by its validation.
func TestSnapshotRefusesHostWait(t *testing.T) {
	c := swCfg(t, 10*time.Millisecond, 200*time.Millisecond)
	c.Branch = &Branch{At: 50 * time.Millisecond, Seed: 2}
	_, err := TakeSnapshot(spinwriteWasm(t), c)
	var hw *HostWaitError
	if !errors.As(err, &hw) || hw.Node != "n0.0" || hw.Tag != subSpin || !strings.Contains(err.Error(), "spinyield") {
		t.Fatalf("branch in a spin wait: %v", err)
	}
	if fs := (&HostWaitError{Node: "n1.0", Tag: subDisk}).Error(); !strings.Contains(fs, "fsync") {
		t.Fatalf("fsync refusal: %q", fs)
	}
	// A branch while the guest sleeps (before its spin) is taken; a fork
	// that sets SpinYield 2s is refused.
	c = swCfg(t, 10*time.Millisecond, 200*time.Millisecond, "-at", "100ms")
	c.Branch = &Branch{At: 50 * time.Millisecond, Seed: 2}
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
	r, err := Run(wasm, c)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// TestSnapshotRefusesFsyncWait: a branch while spinwrite is parked in a real
// fd_sync (FsyncLat 400ms, so the first fsync lasts at least 200ms; the
// branch is at 50ms) is refused with a *HostWaitError{Tag: subDisk} and the
// fsync message, with the knob off and on.
func TestSnapshotRefusesFsyncWait(t *testing.T) {
	for _, y := range []time.Duration{0, 10 * time.Millisecond} {
		c := swCfg(t, y, time.Second, "-mode", "fsync", "-every", "1000000000")
		c.Disk = disk.Mode{FsyncLat: 400 * time.Millisecond}
		c.Branch = &Branch{At: 50 * time.Millisecond, Seed: 2}
		_, err := TakeSnapshot(spinwriteWasm(t), c)
		var hw *HostWaitError
		if !errors.As(err, &hw) || hw.Node != "n0.0" || hw.Tag != subDisk || err.Error() != "snapshot: n0.0 is waiting on an fsync" {
			t.Fatalf("SpinYield %v: branch in an fsync wait: %v", y, err)
		}
	}
}
