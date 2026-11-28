package host

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"math/rand/v2"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Config.ClockPhase: a per-seed
// realtime phase. exectest's clockphase mode prints wall0, a file's mtime,
// wall1 (after a 10ms sleep) and mono (the raw monotonic clock at wall1) in
// Unix ns.

// phaseResult parses node 0's "clockphase wall0=.. mtime=.. wall1=..
// mono=.. err=<nil>".
func phaseResult(t *testing.T, r *Result) (wall0, mtime, wall1, mono int64) {
	return phaseResultOf(t, r, "n0.0")
}

// phaseResultOf is phaseResult for node who's result line ("n1.0", ...).
func phaseResultOf(t *testing.T, r *Result, who string) (wall0, mtime, wall1, mono int64) {
	t.Helper()
	got := results(r, who)
	if len(got) != 1 || !strings.HasSuffix(got[0], " err=<nil>") {
		t.Fatalf("%s results %q\n%s", who, got, tail(r.Trace, 20))
	}
	var f [4]int64
	for i, kv := range strings.Fields(got[0])[1:5] {
		_, v, _ := strings.Cut(kv, "=")
		x, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			t.Fatalf("result %q: %v", got[0], err)
		}
		f[i] = x
	}
	return f[0], f[1], f[2], f[3]
}

// TestClockPhaseSameSeed: the phase depends on the seed only, and the Sim's
// init stores exactly drawClockPhase(Seed).
func TestClockPhaseSameSeed(t *testing.T) {
	for _, seed := range []uint64{1, 7, 109} {
		a := &Sim{cfg: Config{RunSpec: RunSpec{Seed: seed, ClockPhase: ClockPhaseSeed}}}
		b := &Sim{cfg: Config{RunSpec: RunSpec{Seed: seed, ClockPhase: ClockPhaseSeed}}}
		a.initClockPhase()
		b.initClockPhase()
		if a.clk.realPhase != b.clk.realPhase || a.clk.realPhase != drawClockPhase(seed) {
			t.Fatalf("seed %d: phases %d, %d, draw %d", seed, a.clk.realPhase, b.clk.realPhase, drawClockPhase(seed))
		}
		if a.realBase() != epoch+a.clk.realPhase {
			t.Fatalf("seed %d: realBase %d, want epoch+%d", seed, a.realBase(), a.clk.realPhase)
		}
	}
	// the draw order is part of the trace contract (R11): seconds, then ns
	r := rand.New(rand.NewPCG(7, clockPhaseStream))
	sec := r.Int64N(clockPhaseMaxSec)
	if want := sec*1e9 + r.Int64N(1e9); drawClockPhase(7) != want {
		t.Fatalf("drawClockPhase(7) = %d, want %d", drawClockPhase(7), want)
	}
}

// TestClockPhaseDiffersBySeed: seeds 1..50 give distinct whole seconds and
// distinct nanosecond parts, all in [0, 180 days).
func TestClockPhaseDiffersBySeed(t *testing.T) {
	secs, nss := map[int64]uint64{}, map[int64]uint64{}
	for seed := uint64(1); seed <= 50; seed++ {
		p := drawClockPhase(seed)
		if p < 0 || p >= clockPhaseMaxSec*1e9 {
			t.Fatalf("seed %d: phase %d outside [0, 180d)", seed, p)
		}
		if o, ok := secs[p/1e9]; ok {
			t.Fatalf("seeds %d and %d share whole seconds %d", o, seed, p/1e9)
		}
		if o, ok := nss[p%1e9]; ok {
			t.Fatalf("seeds %d and %d share the ns part %d", o, seed, p%1e9)
		}
		secs[p/1e9], nss[p%1e9] = seed, seed
	}
}

// TestClockPhaseOffIsIdentical: off (the default) draws nothing, registers
// no stream and leaves the realtime base at epoch; an unknown mode is
// refused before the run.
func TestClockPhaseOffIsIdentical(t *testing.T) {
	s := &Sim{cfg: Config{RunSpec: RunSpec{Seed: 7}}, pcg: map[*rand.Rand]*rand.PCG{}}
	s.initClockPhase()
	if s.clk.realPhase != 0 || s.realBase() != epoch || len(s.pcg) != 0 {
		t.Fatalf("off: realPhase %d, realBase %d, %d streams", s.clk.realPhase, s.realBase(), len(s.pcg))
	}
	c := procCfg(7, "clockphase")
	c.ClockPhase = ClockPhaseSeed + 1
	if _, err := Run(nil, c); err == nil || !strings.Contains(err.Error(), "ClockPhase") {
		t.Fatalf("bad mode: %v", err)
	}
	for _, m := range []ClockPhaseMode{ClockPhaseNone, ClockPhaseSeed} {
		var back ClockPhaseMode
		if b, _ := m.MarshalText(); back.UnmarshalText(b) != nil || back != m {
			t.Fatalf("%v does not round-trip as text", m)
		}
	}
	if _, err := ParseClockPhase("on"); err == nil {
		t.Fatal(`ParseClockPhase("on") accepted`)
	}
}

// TestClockPhaseConsistent: with the phase on, the realtime clock and the
// file times move by exactly the phase against the same seed off (the guest
// reads no wall time into its control flow, so nothing else moves), in both
// engines; a realtime poll_oneoff deadline inverts the same base.
func TestClockPhaseConsistent(t *testing.T) {
	off := procRun(t, procCfg(7, "clockphase"))
	c := procCfg(7, "clockphase")
	c.ClockPhase = ClockPhaseSeed
	on := both(t, c)
	w0, mt, w1, mo := phaseResult(t, off)
	p0, pm, p1, pmo := phaseResult(t, on)
	ph := drawClockPhase(7)
	if p0-w0 != ph || pm-mt != ph || p1-w1 != ph {
		t.Fatalf("phase %d: wall0 moved %d, mtime %d, wall1 %d", ph, p0-w0, pm-mt, p1-w1)
	}
	// the monotonic clock does not move: the absolute reading is identical
	// with the phase on and off (control flow reads no wall time), and sits
	// at monoBase plus sim time, nowhere near the epoch+phase base
	if pmo != mo {
		t.Fatalf("monotonic moved with the phase: off %d, on %d (delta %d)", mo, pmo, pmo-mo)
	}
	if d := mo - monoBase; d < 0 || d >= int64(30*time.Second) {
		t.Fatalf("monotonic reading %d not in [monoBase, monoBase+StopAt)", mo)
	}
	if p0 < epoch+ph || p0 >= epoch+ph+int64(time.Second) {
		t.Fatalf("wall0 %d not in [epoch+phase, +1s)", p0)
	}
	if pm/1e9 != p0/1e9 {
		t.Fatalf("mtime second %d != time.Now second %d of the write", pm/1e9, p0/1e9)
	}
	// abstimeDeadline: "realtime now + 4ms" read under the phase is 4ms after s.now
	s := &Sim{cfg: Config{RunSpec: RunSpec{Seed: 7}}, now: 7e6, clk: simClock{realPhase: ph, monoOff: []int64{0}, realOff: []int64{2e6}, compSkew: []int64{3e6}}}
	read := s.now + s.clk.realOff[0] + s.clk.compSkew[0] + epoch + ph
	if got, want := s.abstimeDeadline(0, 0, read+4e6), s.now+4e6; got != want {
		t.Fatalf("realtime deadline %d, want %d", got, want)
	}
}

// TestClockPhasePerCluster: the phase is one draw for the whole cluster, not
// per node. Two nodes run the clockphase guest once with the phase off and
// once on (same seed: the guest reads no wall time into its control flow, so
// the two runs schedule identically). For every node, wall0, mtime and wall1
// move by exactly the phase and the monotonic reading does not move; and in
// the on run both nodes' wall0 and mtime are identical, because each node
// reads before its first blocking call, at the same simulated instant. Any
// per-node offset in the realtime base, whatever its size or sign, breaks
// one of the two exact checks: a phase-dependent offset breaks the off/on
// difference, and an offset folded into both runs cancels there but is left
// as a nonzero inter-node difference.
func TestClockPhasePerCluster(t *testing.T) {
	c := procCfg(7, "clockphase")
	c.Nodes = 2
	off := procRun(t, c)
	c.ClockPhase = ClockPhaseSeed
	on := both(t, c)
	ph := drawClockPhase(7)
	var o, p [2][4]int64
	for i := range o {
		w, m, w1, mo := phaseResultOf(t, off, fmt.Sprintf("n%d.0", i))
		o[i] = [4]int64{w, m, w1, mo}
		w, m, w1, mo = phaseResultOf(t, on, fmt.Sprintf("n%d.0", i))
		p[i] = [4]int64{w, m, w1, mo}
	}
	for i := range o {
		for f, name := range [3]string{"wall0", "mtime", "wall1"} {
			if got := p[i][f] - o[i][f]; got != ph {
				t.Errorf("node %d: %s moved by %dns, want exactly the phase %dns", i, name, got, ph)
			}
		}
		if p[i][3] != o[i][3] {
			t.Errorf("node %d: monotonic moved with the phase: off %d, on %d (delta %d)", i, o[i][3], p[i][3], p[i][3]-o[i][3])
		}
	}
	for i, d := range []int64{p[1][0] - p[0][0], p[1][1] - p[0][1]} {
		if d != 0 {
			t.Errorf("%s base differs per node by %dns (node0 %d, node1 %d): the phase is per cluster",
				[]string{"wall0", "mtime"}[i], d, p[0][i], p[1][i])
		}
	}
}

// TestClockSkewAddsToPhase: a clock-skew fault of +5s on top of the phase
// moves realtime by the phase plus 5s: the two compose.
func TestClockSkewAddsToPhase(t *testing.T) {
	c := procCfg(7, "clockphase")
	c.ClockPhase = ClockPhaseSeed
	base := procRun(t, c)
	c.ClockSteps = []ClockStep{{Node: 0, At: 5 * time.Millisecond, Real: 5 * time.Second}} // during the sleep
	skew := procRun(t, c)
	b0, _, b1, _ := phaseResult(t, base)
	s0, _, s1, _ := phaseResult(t, skew)
	if s0 != b0 || s1-b1 != int64(5*time.Second) {
		t.Fatalf("skew moved wall0 by %d (want 0) and wall1 by %d (want 5s)", s0-b0, s1-b1)
	}
	if b0 < epoch+drawClockPhase(7) {
		t.Fatalf("wall0 %d below epoch+phase", b0)
	}
}

// TestClockPhaseSurvivesSnapshot: a fork from a snapshot taken during the
// guest's sleep equals the direct run, keeps the drawn phase (not 0, not a
// redraw from the branch seed) and realtime advances by the sleep only.
func TestClockPhaseSurvivesSnapshot(t *testing.T) {
	c := procCfg(9, "clockphase")
	c.Fast = true
	c.ClockPhase = ClockPhaseSeed
	c.Branch = &Branch{At: 5 * time.Millisecond, Seed: 77}
	sn, err := TakeSnapshot(execWasm(t), c)
	if err != nil {
		t.Fatal(err)
	}
	if sn.sim.clk.realPhase != drawClockPhase(9) {
		t.Fatalf("snapshot phase %d, want %d", sn.sim.clk.realPhase, drawClockPhase(9))
	}
	f, err := sn.Fork(77, nil)
	if err != nil {
		t.Fatal(err)
	}
	direct := procRun(t, c)
	if string(f.Trace) != string(direct.Trace) {
		t.Fatalf("fork != direct run\nfork:\n%s\ndirect:\n%s", tail(f.Trace, 8), tail(direct.Trace, 8))
	}
	w0, _, w1, _ := phaseResult(t, f)
	if d := w1 - w0; d < int64(10*time.Millisecond) || d >= int64(time.Second) {
		t.Fatalf("fork: realtime moved %d across the 10ms sleep", d)
	}
	if w0 < epoch+drawClockPhase(9) {
		t.Fatalf("fork: wall0 %d below epoch+phase", w0)
	}
}

// TestEpochOnlyInRealBase: in the package's non-test code the identifier
// epoch appears only in its own declaration and inside realBase, so every
// sim-to-wall conversion goes through the phase. Allowlist: any other use,
// in any file or func, fails.
func TestEpochOnlyInRealBase(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	inBase := 0
	for _, fn := range files {
		if strings.HasSuffix(fn, "_test.go") {
			continue
		}
		af, err := parser.ParseFile(fset, fn, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range af.Decls {
			fd, isFunc := d.(*ast.FuncDecl)
			ok := isFunc && fd.Name.Name == "realBase" && fd.Recv != nil
			ast.Inspect(d, func(n ast.Node) bool {
				id, isID := n.(*ast.Ident)
				if !isID || id.Name != "epoch" {
					return true
				}
				switch {
				case ok:
					inBase++
				case !isFunc && fn == "wasi.go" && id.Obj != nil && id.Obj.Decl != nil && declNames(id.Obj.Decl, id):
				default:
					t.Errorf("%s: epoch used outside realBase", fset.Position(id.Pos()))
				}
				return true
			})
		}
	}
	if inBase != 1 {
		t.Fatalf("realBase reads epoch %d times, want 1: the scan is not matching", inBase)
	}
}

// declNames reports whether id is the name in its own const declaration.
func declNames(decl any, id *ast.Ident) bool {
	vs, ok := decl.(*ast.ValueSpec)
	if !ok {
		return false
	}
	for _, n := range vs.Names {
		if n == id {
			return true
		}
	}
	return false
}
