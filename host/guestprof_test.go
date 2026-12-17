package host

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/tetratelabs/wazero/api"
)

func burn(d time.Duration) int {
	end, x := time.Now().Add(d), 0
	for time.Now().Before(end) {
		x++
	}
	return x
}

// burnCPU spins until the process has used d of CPU time, or 20 s of wall
// time pass. It returns the CPU used. Under load a wall-clock burn of d gets
// a fraction of d in CPU time, and the profiler ticks on CPU time (that
// fraction is the load flake of TestGuestProfTicksOnGuestCPU).
func burnCPU(d time.Duration) time.Duration {
	c0, end := processCPU(), time.Now().Add(20*time.Second)
	for time.Now().Before(end) {
		if used := processCPU() - c0; used >= d {
			return used
		}
	}
	return processCPU() - c0
}

// waitPolls waits until the poller has run n polls, or 10 s pass, and
// reports whether it got there. Waits are counted in polls, not wall time:
// under load the poller lags, so a window warmed over n polls spans more
// wall time on a loaded box, which is what the warm-up below needs.
func waitPolls(gp *GuestProf, n int64) bool {
	for end := time.Now().Add(10 * time.Second); gp.polls.Load() < n && time.Now().Before(end); {
		time.Sleep(time.Millisecond)
	}
	return gp.polls.Load() >= n
}

// warmGuest marks the guest active and spins the process for warmPolls
// polls of the poller's window, the state a guest burn measures, to warm
// the window before measuring. The window credits guest wall time at
// winC/winW, the process CPU over guest wall time in a decayed window of
// ~200 polls. Cold (winW near 0) that ratio is 1 for the first polls, so
// one lump of CPU is credited again and again until winW catches up: 3.5x
// the lump (TestTickCreditLumpCredit; CI run 1322: 97 ticks for 56 ms of
// CPU). A warm window credits CPU about once; after 600 polls only 5% of a
// burn is left in the window (0.995^600).
//
// The wait is in polls, the window's own unit: under load the poller lags
// and the window spans more wall time. A poller that cannot reach warmPolls
// in 10 s leaves the window cold, which is the old flake condition rather
// than a profiler bug, so skip instead of failing on box load (R25: no test
// depends on load); the skip line carries the polls reached so the skip
// cannot hide.
func warmGuest(t *testing.T, g *GuestProf, warmPolls int64) {
	g.setActive(1)
	warm := g.polls.Load()
	spins := 0
	for end := time.Now().Add(10 * time.Second); g.polls.Load() < warm+warmPolls; {
		if time.Now().After(end) {
			t.Skipf("poller reached %d of %d polls in 10 s (%d burn spins): box too loaded to warm the window (R25 skip, not a fail)", g.polls.Load()-warm, warmPolls, spins)
		}
		// The burn exists to spend CPU; its spin count is only counted so the
		// compiler cannot drop the call (SA4017) and the skip names it.
		spins += burn(time.Millisecond)
	}
}

// idlePhase measures one idle window on a profiler of its own: the ticks
// over 200 ms of idle guest time, the limit for them, and a line that
// describes both. The long idle time that warms this window would dilute
// the CPU-to-wall ratio of the burns, so the burns get another profiler.
func idlePhase(t *testing.T) (int64, int64, string) {
	t.Helper()
	g0 := NewGuestProf(time.Millisecond)
	defer g0.Stop()
	g0.setActive(1)
	// Warm the poller's window before measuring (waitPolls, warmGuest): a
	// cold window re-credits a lump of CPU, a warm one credits it about
	// once; a giving-up wait leaves the window cold, so skip, not fail (R25).
	if !waitPolls(g0, 1000) { // 5 windows: the cold-start transient is gone (0.995^1000 = 0.7%)
		t.Skipf("poller reached %d of 1000 polls in 10 s: box too loaded to warm the window (R25 skip, not a fail)", g0.polls.Load())
	}
	p1 := g0.polls.Load()
	cTail, wTail := processCPU(), time.Now()
	if !waitPolls(g0, p1+200) {
		t.Skipf("poller reached %d of %d polls in 10 s: box too loaded to warm the window (R25 skip, not a fail)", g0.polls.Load(), p1+200)
	}
	c0, idle0 := processCPU(), g0.ticks.Load()
	tailCPU, tailWall := c0-cTail, time.Since(wTail)
	w0 := time.Now()
	time.Sleep(200 * time.Millisecond)
	idle := g0.ticks.Load() - idle0
	idleWall := time.Since(w0)
	// Idle ticks are credited from whatever CPU the process burns meanwhile
	// (the poller, GC, goroutines left by earlier tests), so bound them by
	// that CPU, not by a constant: wall-time ticking gives ~200 either way.
	idleCPU := processCPU() - c0
	g0.setActive(-1)
	// The tail CPU counts only above the steady rate. A warm window credits
	// CPU about once, so where CPU arrives at a steady rate (a background
	// burner: the window carries about as much CPU in as it carries out) the
	// idle's own CPU replenishes the tail's stock, and counting the tail in
	// full would double the allowance: a 20 ms on / 20 ms off burner let the
	// c = dw mutant through with 196 ticks against 20+105+105 (review 781,
	// item 1). Only the tail's excess over the rate the idle itself sustains
	// (idleCPU per idleWall, held over the tail's wall time) can be credited
	// twice. A cold lump (an earlier test's burn: idleCPU small, all of
	// tailCPU excess) still counts in full, so the cold-window flake of CI
	// run 1322 stays covered.
	steady := time.Duration(float64(idleCPU) * float64(tailWall) / float64(idleWall))
	excess := max(0*time.Millisecond, tailCPU-steady)
	lim := 20 + int64((idleCPU+excess)/time.Millisecond)
	desc := fmt.Sprintf("%d ticks while idle for %v at a 1 ms period (limit %d for %v process CPU plus %v of tail CPU above the steady rate over %v, load %.1f)", idle, idleWall, lim, idleCPU, excess, tailWall, loadAvg1())
	return idle, lim, desc
}

// The profiler ticks on guest CPU time: no ticks while the process idles
// (a descheduled guest), none while it burns CPU outside guest code (host
// work), about one per period while a guest burns CPU.
func TestGuestProfTicksOnGuestCPU(t *testing.T) {
	// A CPU burst the window credits (GC, a goroutine an earlier test left)
	// can push one idle window over its limit: the batch gate of #729 on
	// 2026-11-14 saw 50 ticks against a limit of 37 at load 1.4. Ticking on
	// wall time gives about 200 ticks in every window, so fail only when
	// all 3 windows are over (R25: no test depends on load).
	var over []string
	for range 3 {
		idle, lim, desc := idlePhase(t)
		t.Log(desc)
		if idle <= lim {
			over = nil
			break
		}
		over = append(over, desc)
	}
	if over != nil {
		t.Fatalf("every idle window was over its limit: ticking on wall time?\n%s", strings.Join(over, "\n"))
	}

	g := NewGuestProf(time.Millisecond)
	defer g.Stop()
	// The burns are measured in process CPU time, not wall time: on a loaded
	// machine 50 ms of wall time can hold 10 ms of CPU, and so 10 ticks.
	hostCPU := burnCPU(50 * time.Millisecond)
	host := g.ticks.Load()
	// Warm g at the state the guest burn measures (warmGuest): the host burn
	// filled winC with winW at 0, so the guest phase starts cold, r = 1, and
	// could meet the lower bound below on artefact credit, not behaviour.
	warmGuest(t, g, 600)
	guest0, polls0 := g.ticks.Load(), g.polls.Load()
	guestCPU := burnCPU(50 * time.Millisecond)
	// The poller may lag the burn on a loaded machine; give it time to
	// credit the guest CPU (leaving guest code first: the credit still
	// covers the wall time spent inside).
	g.setActive(-1)
	// A poll fires at most one tick, so a starved poller (a loaded machine)
	// may not reach 25 in 50 ms of guest CPU; then it needs half its polls.
	want := func() int64 { return min(25, (g.polls.Load()-polls0)/2) }
	for end := time.Now().Add(2 * time.Second); (g.polls.Load() == polls0 || g.ticks.Load()-guest0 < want()) && time.Now().Before(end); {
		time.Sleep(time.Millisecond)
	}
	guest, polls := g.ticks.Load()-guest0, g.polls.Load()-polls0
	t.Logf("ticks: %d over %v of host CPU, %d over %v of guest CPU in %d polls (load %.1f)", host, hostCPU, guest, guestCPU, polls, loadAvg1())
	if host > 5 {
		t.Fatalf("%d ticks while no guest was in guest code", host)
	}
	// At least 25 per 50 ms of guest CPU (when the poller keeps up). The
	// per-poll CPU cap of P8 is not guarded here (burnCPU's getrusage calls
	// smooth the lumps it loses to); TestTickCreditArithmetic guards it.
	if polls == 0 || guest < want() {
		t.Fatalf("only %d ticks over %v of guest CPU", guest, guestCPU)
	}
}

// The tick arithmetic, on synthetic polls (load independent). Lumpy CPU
// (all of it in one poll in four, as getrusage reports) must still credit
// the guest in full (the per-poll cap of P8 lost 3/4 of it); CPU-free guest
// wall time must credit nothing; half the CPU must credit half.
func TestTickCreditArithmetic(t *testing.T) {
	const period, dw = time.Millisecond, 250e3
	run := func(dw float64, dc func(i int) float64) (ticks int, credited float64) {
		var c tickCredit
		for i := 0; i < 1600; i++ { // 400 ms of 250 us polls
			cr, tick := c.poll(dw, dc(i), period)
			credited += cr
			if tick {
				ticks++
			}
		}
		return
	}
	lumps := func(every int) func(int) float64 {
		return func(i int) float64 {
			if i%every == every-1 {
				return float64(every) * dw
			}
			return 0
		}
	}
	if ticks, _ := run(dw, lumps(4)); ticks < 380 || ticks > 405 { // 400 ms of guest CPU: 400 ticks
		t.Errorf("lumpy full CPU: %d ticks, want ~400 (per-poll cap?)", ticks)
	}
	if ticks, _ := run(dw, func(int) float64 { return 0 }); ticks != 0 {
		t.Errorf("no CPU: %d ticks, want 0 (ticking on wall time?)", ticks)
	}
	if ticks, _ := run(dw, func(i int) float64 { return lumps(8)(i) / 2 }); ticks < 170 || ticks > 230 { // half the CPU: 200 ticks
		t.Errorf("half CPU: %d ticks, want ~200", ticks)
	}
	if ticks, cr := run(0, func(int) float64 { return 1e6 }); ticks != 0 || cr != 0 {
		t.Errorf("host CPU outside guest code: %d ticks, %v ns credited, want 0", ticks, cr)
	}
}

// Why TestGuestProfTicksOnGuestCPU warms the window first: one lump of CPU
// (4 ms, in a guest that is otherwise CPU-free) is credited more than once by
// a cold window, and about once by a warm one. Deterministic: synthetic polls.
func TestTickCreditLumpCredit(t *testing.T) {
	const period, dw, lump = time.Millisecond, 250e3, 4e6
	credited := func(warmPolls int) float64 {
		var c tickCredit
		for i := 0; i < warmPolls; i++ {
			c.poll(dw, 0, period)
		}
		total, dc := 0.0, float64(lump)
		for i := 0; i < 1600; i++ { // 400 ms
			cr, _ := c.poll(dw, dc, period)
			total += cr
			dc = 0
		}
		return total / lump
	}
	cold, warm := credited(0), credited(1000)
	t.Logf("a %v ns lump is credited %.2fx by a cold window, %.2fx by a warm one", float64(lump), cold, warm)
	if cold < 1.5 {
		t.Errorf("cold window credits the lump %.2fx: the warm-up in TestGuestProfTicksOnGuestCPU is no longer needed", cold)
	}
	if warm < 0.8 || warm > 1.2 {
		t.Errorf("warm window credits the lump %.2fx, want ~1", warm)
	}
}

// A tick that fires inside a host import is dropped; one pending before the
// import is kept for the guest.
func TestGuestProfDropsHostTicks(t *testing.T) {
	g := &GuestProf{Period: time.Hour}
	p := g.hostEnter()
	g.tick.Store(true) // fires during the import
	g.hostExit(p)
	if g.tick.Load() || g.dropped.Load() != 1 {
		t.Fatalf("tick inside an import kept: tick=%v dropped=%d", g.tick.Load(), g.dropped.Load())
	}
	g.tick.Store(true) // fired in guest code before the import
	p = g.hostEnter()
	g.hostExit(p)
	if !g.tick.Load() || g.dropped.Load() != 1 {
		t.Fatalf("pending guest tick dropped: tick=%v dropped=%d", g.tick.Load(), g.dropped.Load())
	}
}

// Family splits the scheduler category by function family; mangled method
// names from the wasm name section are matched like Category's.
func TestGuestProfFamily(t *testing.T) {
	for fn, want := range map[string]string{
		"runtime.findRunnable":          "schedule/findRunnable/P handoff",
		"runtime.__timers_.siftDown":    "timers",
		"time.NewTimer":                 "timers",
		"runtime.nanotime1":             "clock (nanotime/walltime/time.Now)",
		"runtime.poll_oneoff":           "netpoll + poll_oneoff (guest side)",
		"runtime.selectgo":              "channels + select",
		"sync.__Mutex_.Lock":            "locks + sync + atomics",
		"runtime.gopark":                "park/ready/switch",
		"wasm_pc_f_loop":                "park/ready/switch",
		"runtime.mallocgc":              "",
		"github.com_hashicorp_raft.foo": "",
	} {
		if got := Family(fn); got != want {
			t.Errorf("Family(%q) = %q, want %q", fn, got, want)
		}
	}
}

// Dump lists every sampled or called function with its family.
func TestGuestProfDump(t *testing.T) {
	g := &GuestProf{cum: map[string]int{}, flat: map[string]int{"runtime.findRunnable": 3, "runtime.mallocgc": 1}}
	f := &fnProf{g: g, name: "runtime.findRunnable"}
	f.calls.Store(7)
	g.fns = append(g.fns, f)
	var b strings.Builder
	g.Dump(&b, 0, 0)
	want := "est%\traw%\tcalls\tcategory\tfamily\tfunction\n" +
		"75.000\t75.000\t7\tscheduler/timers/sync\tschedule/findRunnable/P handoff\truntime.findRunnable\n" +
		"25.000\t25.000\t0\talloc\t\truntime.mallocgc\n"
	if b.String() != want {
		t.Errorf("Dump:\n%s\nwant:\n%s", b.String(), want)
	}
	var r strings.Builder
	g.Report(&r, 5, 0, 0)
	if !strings.Contains(r.String(), " 75.0%  [ 75.0%]      0.00M  schedule/findRunnable/P handoff") {
		t.Errorf("Report has no family row:\n%s", r.String())
	}
	if !strings.Contains(r.String(), "scheduler families (") || strings.Contains(r.String(), "P8") {
		t.Errorf("Report's families header must say what the table is without the plan code P8:\n%s", r.String())
	}
}

// fakeDef is a FunctionDefinition with only the two methods fnName reads; any
// other method panics on the nil embedded interface.
type fakeDef struct {
	api.FunctionDefinition
	name, debug string
}

func (d fakeDef) Name() string      { return d.name }
func (d fakeDef) DebugName() string { return d.debug }

// TestFnName pins fnName: the name section's name when there is one, else
// DebugName as it is, the leading dot of the empty module name included (the
// profile then still names the function, by its index).
func TestFnName(t *testing.T) {
	for _, c := range []struct{ name, debug, want string }{
		{"runtime.schedule", ".runtime.schedule", "runtime.schedule"},
		{"", ".$42", ".$42"},
		{"", "", ""},
	} {
		if got := fnName(fakeDef{name: c.name, debug: c.debug}); got != c.want {
			t.Errorf("fnName(name %q, debug %q) = %q, want %q", c.name, c.debug, got, c.want)
		}
	}
}
