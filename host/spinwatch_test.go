package host

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"go.escoza.com/mangosim/internal/goenv"
)

// nA, nB and nC are nodes for the unit rows; report reads only the name.
var (
	nA = &node{name: "nA"}
	nB = &node{name: "nB"}
	nC = &node{name: "nC"}
)

// TestSpinWatchReport pins the measured shape (virtFlat) and the most-run
// node over constructed windows: the most-run node is neither the window's
// first nor its last step's node (a first-only or last-only pick names a
// node with one step), the shape needs the full window and the per-step
// virtual bound (dropping the bound would call a progressing window's shape
// flat), a tie keeps the oldest node, and a short or empty window measures
// nothing.
func TestSpinWatchReport(t *testing.T) {
	three := func(k int) *node {
		switch {
		case k == 0:
			return nA
		case k == spinWinSteps-1:
			return nC
		}
		return nB
	}
	tie := func(k int) *node {
		if k < spinWinSteps/2 {
			return nA
		}
		return nB
	}
	for _, tc := range []struct {
		name       string
		wall, virt time.Duration
		node       func(k int) *node
		fill       int // steps to record; spinWinSteps = full
		virtFlat   bool
		steps      int
		wallWant   time.Duration
		virtWant   time.Duration
		most       string
	}{
		{"flat_most_run_middle", 10 * time.Microsecond, 0, three, spinWinSteps, true, spinWinSteps, 1023 * 10 * time.Microsecond, 0, "nB"},
		{"progress_2ms_a_step", 10 * time.Microsecond, 2 * time.Millisecond, three, spinWinSteps, false, spinWinSteps, 1023 * 10 * time.Microsecond, 1023 * 2 * time.Millisecond, ""},
		{"flat_at_the_bound", 10 * time.Microsecond, 250 * time.Microsecond, three, spinWinSteps, true, spinWinSteps, 1023 * 10 * time.Microsecond, 1023 * 250 * time.Microsecond, "nB"},
		{"flat_1ns_a_step", 10 * time.Microsecond, time.Nanosecond, three, spinWinSteps, true, spinWinSteps, 1023 * 10 * time.Microsecond, 1023 * time.Nanosecond, "nB"},
		{"tie_keeps_the_oldest", 10 * time.Microsecond, 0, tie, spinWinSteps, true, spinWinSteps, 1023 * 10 * time.Microsecond, 0, "nA"},
		{"short_window", 10 * time.Microsecond, 0, three, spinWinSteps - 1, false, spinWinSteps - 1, 1022 * 10 * time.Microsecond, 0, ""},
		{"zero_wall_span", 0, 0, three, spinWinSteps, false, spinWinSteps, 0, 0, ""},
		{"empty_window", 0, 0, three, 0, false, 0, 0, 0, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var w spinWin
			w.on = true
			for k := 0; k < tc.fill; k++ {
				w.record(int64(k+1), int64(tc.virt*time.Duration(k)), tc.node(k), int64(tc.wall*time.Duration(k)))
			}
			virtFlat, steps, wall, virt, most := w.report()
			if virtFlat != tc.virtFlat || steps != tc.steps || wall != tc.wallWant || virt != tc.virtWant || most != tc.most {
				t.Errorf("report = (%v, %d, %v, %v, %q), want (%v, %d, %v, %v, %q)",
					virtFlat, steps, wall, virt, most, tc.virtFlat, tc.steps, tc.wallWant, tc.virtWant, tc.most)
			}
		})
	}
}

var (
	spinyieldOnce sync.Once
	spinyieldWasm []byte
	spinyieldErr  error
)

// spinyieldGuest builds testdata/spinyield (a guest that spin-waits with
// short sleeps, or sleeps 2ms a turn, by -mode).
func spinyieldGuest(t testing.TB) []byte {
	t.Helper()
	spinyieldOnce.Do(func() {
		dir, err := os.MkdirTemp("", "mangosim-spinyield-")
		if err != nil {
			spinyieldErr = err
			return
		}
		defer os.RemoveAll(dir)
		out := filepath.Join(dir, "mangosim-spinyield-test.wasm")
		gocmd, err := goenv.Tool()
		if err != nil {
			spinyieldErr = err
			return
		}
		cmd := exec.Command(gocmd, "build", "-o", out, "./testdata/spinyield")
		cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm")
		if b, err := cmd.CombinedOutput(); err != nil {
			spinyieldErr = errors.New(err.Error() + "\n" + string(b))
			return
		}
		spinyieldWasm, spinyieldErr = os.ReadFile(out)
	})
	if spinyieldErr != nil {
		t.Fatalf("building testdata/spinyield: %v", spinyieldErr)
	}
	return spinyieldWasm
}

// spinyieldCfg is a stoppable run of the -mode guests, stopped by Ctx well
// before StopAt (an hour: a spin never reaches it, the 2ms sleeper would).
// In a two-node run node 0 runs -mode never (it sleeps 50ms, prints and
// exits, a few steps), so the window that follows is the spinner's alone:
// its milliseconds-scale waits would push a shared window's average advance
// past the bound and hide the spin.
func spinyieldCfg(mode string, nodes int, ctx context.Context) Config {
	return Config{
		RunSpec: RunSpec{
			Seed:   1,
			Nodes:  nodes,
			StopAt: time.Hour,
			Net:    DefaultNet(),
			Args: func(node int) []string {
				if node == 0 && nodes == 2 {
					return []string{"-mode", "never"}
				}
				return []string{"-mode", mode}
			},
		},
		Harness: Harness{Fast: true, Ctx: ctx},
	}
}

// spinCfgArgs is a stoppable run of testdata/spin (a guest that never
// yields), like preempt_test's, for the row that must fill no window.
func spinCfgArgs(ctx context.Context) Config {
	return Config{
		RunSpec: RunSpec{
			Seed:   1,
			Nodes:  1,
			StopAt: time.Hour,
			Net:    DefaultNet(),
			Args:   func(int) []string { return []string{"-at", "start"} },
		},
		Harness: Harness{Fast: true, Ctx: ctx},
	}
}

// TestStoppedSpinReport pins the spin report over real runs the Ctx stopped:
// the yield-spinner's window measures flat (a full window, a wall span, a
// virtual advance within the bound, node n0 most-run) on both host paths;
// the 2ms sleeper fills the window too and its shape is not flat (the
// progress check, its waits are milliseconds); a second node that spins
// after node 0 exited is the most-run node; the no-yield spinner
// (testdata/spin) fills no window at all - one stuck step, the watchdog's
// case, not the spin report's - and neither does CPU-bound work with no
// step source: one stuck step each, nothing claimed.
func TestStoppedSpinReport(t *testing.T) {
	// One compiler for the whole table, each guest compiled on each path the
	// rows use before any row's clock starts: the Ctx spans the compile
	// (SPEC.md, WallLimit), so a row that compiled its own guest spent its
	// window on that on a loaded box (spin_fast and spin_slow failed so, at 0
	// steps after 2.1s and 2.3s). The warm-up's Ctx can be cancelled, as the
	// rows' can: a stoppable run's guest is compiled apart from a run's that
	// nothing can stop.
	comp := privateCompiler(t)
	warmCtx, stopWarm := context.WithCancel(context.Background())
	defer stopWarm()
	for _, fast := range []bool{true, false} {
		c := spinyieldCfg("never", 1, warmCtx)
		c.Fast, c.Compiler = fast, comp
		if _, err := Run(spinyieldGuest(t), c); err != nil {
			t.Fatalf("compile warm-up, spinyield (fast=%v): %v", fast, err)
		}
	}
	spinWarm := spinCfgArgs(warmCtx)
	spinWarm.Args = func(int) []string { return []string{"-at", "never"} }
	spinWarm.Compiler = comp
	if _, err := Run(spinGuest(t), spinWarm); err != nil {
		t.Fatalf("compile warm-up, spin: %v", err)
	}
	for _, tc := range []struct {
		name      string
		wasm      func(testing.TB) []byte
		mode      string // spinyield's -mode; unused by spin
		nodes     int
		fast      bool
		ctx       time.Duration
		spinYield time.Duration // armed only by the busy rows: the forced wait is what makes CPU-bound work step at all
		virtFlat  bool
		node      string
		virtLimit time.Duration // flat rows only: the window's advance stays under it
	}{
		{"spin", spinyieldGuest, "spin", 1, true, 2 * time.Second, 0, true, "n0.0", spinMaxVirtPerStep * spinWinSteps},
		{"spin_slow", spinyieldGuest, "spin", 1, false, 2 * time.Second, 0, true, "n0.0", spinMaxVirtPerStep * spinWinSteps},
		{"sleep_progress", spinyieldGuest, "sleep", 1, true, 3 * time.Second, 0, false, "", 0},
		{"spin_node1", spinyieldGuest, "spin", 2, true, 2 * time.Second, 0, true, "n1.0", spinMaxVirtPerStep * spinWinSteps},
		// The counter-case (round 2, review item 1): CPU-bound work with
		// goroutine handoffs and no timers. With SpinYield armed it is
		// stoppable in many steps at a barely-moving clock - the same
		// measurement a spin-wait produces, and the one case that made the
		// old verdict word wrong: the shape fires (VirtFlat, the measured
		// fact), the exec reason names both hypotheses and never "spinning"
		// (exec_timeoutspin_test.go, TestExecWallTimeoutSpinReason/busy).
		// With SpinYield off it never yields, so there is no window and
		// nothing to claim.
		{"busy_spinyield", spinyieldGuest, "busy", 1, true, 10 * time.Second, 20 * time.Microsecond, true, "n0.0", spinMaxVirtPerStep * spinWinSteps},
		{"busy_noyield", spinyieldGuest, "busy", 1, true, 4 * time.Second, 0, false, "", 0},
		{"noyield", spinGuest, "", 1, true, 2 * time.Second, 0, false, "", 0},
	} {
		t.Run(tc.name+"_"+map[bool]string{true: "fast", false: "ref"}[tc.fast], func(t *testing.T) {
			if tc.mode == "busy" && testing.Short() {
				// The busy rows' window fills at real speed (a step is ~1024
				// host calls), so it needs an unloaded box: R25, skip in
				// -short like the other wall-bound rows' cousins.
				t.Skip("wall-bound window fill (-short skips it)")
			}
			stopAfter := func(limit time.Duration) (*StoppedError, error) {
				ctx, cancel := context.WithTimeout(context.Background(), limit)
				defer cancel()
				c := spinyieldCfg(tc.mode, tc.nodes, ctx)
				if tc.wasm != nil && tc.mode == "" { // the no-yield spinner row runs testdata/spin
					c = spinCfgArgs(ctx)
				}
				if tc.spinYield > 0 {
					c.SpinYield = tc.spinYield
				}
				c.Fast = tc.fast
				c.Compiler = comp
				_, err := Run(tc.wasm(t), c)
				var st *StoppedError
				if !errors.As(err, &st) || !errors.Is(err, ErrStopped) {
					t.Fatalf("want ErrStopped with a StoppedError, got %v", err)
				}
				return st, err
			}
			st, err := stopAfter(tc.ctx)
			// A row that needs a full window says nothing until it has one,
			// and a loaded box steps slowly (busy_spinyield took 690 of its
			// 1024 steps in 10s on a quarter of a CPU): such a row runs again
			// with twice the time, up to four times tc.ctx. A window that
			// never fills still fails the checks below.
			needFull := tc.virtFlat || tc.mode == "sleep"
			for limit := 2 * tc.ctx; needFull && st.SpinSteps < spinWinSteps && limit <= 4*tc.ctx; limit *= 2 {
				t.Logf("window has %d of %d steps; again with %v", st.SpinSteps, spinWinSteps, limit)
				st, err = stopAfter(limit)
			}
			if st.VirtFlat != tc.virtFlat || st.SpinNode != tc.node {
				t.Fatalf("virtFlat=%v node=%q (steps %d, wall %v, virt %v), want virtFlat=%v node=%q; run: %v",
					st.VirtFlat, st.SpinNode, st.SpinSteps, st.SpinWall, st.SpinVirt, tc.virtFlat, tc.node, err)
			}
			if tc.virtFlat {
				if st.SpinSteps != spinWinSteps || st.SpinWall <= 0 || st.SpinVirt < 0 || st.SpinVirt > tc.virtLimit {
					t.Errorf("window: steps %d wall %v virt %v, want %d steps, a wall span, 0 <= virt <= %v",
						st.SpinSteps, st.SpinWall, st.SpinVirt, spinWinSteps, tc.virtLimit)
				}
			}
			if tc.mode == "sleep" {
				// The control must fill the window: its row kills a mutant
				// that dropped the progress check only while the window is
				// full and its advance past the bound.
				if st.SpinSteps != spinWinSteps {
					t.Errorf("sleep control recorded %d steps, want a full window of %d", st.SpinSteps, spinWinSteps)
				}
				if st.SpinVirt <= spinMaxVirtPerStep*time.Duration(spinWinSteps) {
					t.Errorf("sleep control advanced %v over the window, want more than %d x %v",
						st.SpinVirt, spinWinSteps, spinMaxVirtPerStep)
				}
			}
			if tc.mode == "busy" && tc.spinYield > 0 {
				// The busy control must fill the window: this row is the
				// counter-case's proof the case is real (the report fires on
				// it), so a partial window would make the exec-level
				// assertion vacuous.
				if st.SpinSteps != spinWinSteps || st.SpinWall <= 0 {
					t.Errorf("busy control recorded steps %d wall %v, want a full window of %d with a wall span",
						st.SpinSteps, st.SpinWall, spinWinSteps)
				}
			}
		})
	}
}
