package host

import (
	"bytes"
	"context"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"go.escoza.com/mangosim/disk"
)

// Tests of the crashtest.Setup hold (arm.go setupHold, setupRelease,
// dropRunHolds); testdata/setuphold is the end-to-end guest.

// shWasm is the setuphold guest, built once.
var (
	shOnce sync.Once
	shBin  []byte
)

func shGuest(t *testing.T) []byte {
	t.Helper()
	shOnce.Do(func() { shBin = buildWasm(t, "./testdata/setuphold") })
	return shBin
}

// diskEIO is the profile the setup-hold runs take: 5% EIO per eligible op,
// so a run of 150 files (a create, a write and a sync each) draws several.
func diskEIO() disk.Mode { return disk.Mode{EIOProb: 0.05} }

// shRun runs the guest in mode at seed under arm (nil = none), with a 30 s
// wall deadline (a livelock fails fast).
func shRun(t *testing.T, mode string, seed uint64, arm *Arm, f func(*Config)) *Result {
	t.Helper()
	wasm := shGuest(t) // build before the deadline starts
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	c := Config{RunSpec: RunSpec{Seed: seed, Nodes: 1, StopAt: 10 * time.Second, Net: DefaultNet(),
		Args: func(int) []string { return []string{"-mode", mode} }, Crash: CrashOff, Arm: arm}}
	if f != nil {
		f(&c)
	}
	c.Fast, c.Ctx = true, ctx
	r, err := Run(wasm, c)
	if err != nil {
		t.Fatalf("mode %s seed %d: %v", mode, seed, err)
	}
	return r
}

// holdSim is an armSim whose window moves are asserted with the hold's
// methods on the same Sim: hold/release call the host functions, fed lines
// are stdout lines.
func holdSim() *Sim {
	return armSim(verdictOf)
}

// hold is the setup_hold host function called directly, the way the wasm
// import reaches it (st[0] carries the id back). It returns the id.
func hold(t *testing.T, s *Sim) uint32 {
	t.Helper()
	st := []uint64{0}
	s.setupHold(context.Background(), nil, st)
	return uint32(st[0])
}

// release is the setup_release host function called directly.
func release(t *testing.T, s *Sim, id uint32, abnormal bool) {
	t.Helper()
	a := uint64(0)
	if abnormal {
		a = 1
	}
	s.setupRelease(context.Background(), nil, []uint64{uint64(id), a})
}

// wantHold fails unless the window is open exactly when want says.
func wantHold(t *testing.T, s *Sim, want bool, label string) {
	t.Helper()
	if s.arm.armed != want {
		t.Fatalf("%s: window open %v, want %v", label, s.arm.armed, want)
	}
}

// TestSetupHoldStateTable is the state table (rule 3): (runs open 0/1/2) x
// (holds 0/1/2) x each event (On line, verdict line, setup_hold,
// setup_release, run end), asserting the window after each event — and,
// where the verdict drops a hold, the holds list and the sticky held flag.
func TestSetupHoldStateTable(t *testing.T) {
	on := "=== RUN   TestA"
	verdict := "--- PASS: TestA (0.00s)"
	onB := "=== RUN   TestB"
	verdictB := "--- PASS: TestB (0.00s)"
	// Each case: feed the events in order, then assert the window, the open
	// holds and the sticky held flag after each event.
	for _, c := range []struct {
		name   string
		events []func(s *Sim)
		want   []bool // the window after each event, in order
		held   []bool // the sticky held flag after each event; nil = unchecked
		holds  []int  // the open holds after each event; nil = unchecked
	}{
		// On lines: a run opens the window while no hold is open.
		{"r0h0 on opens", []func(s *Sim){func(s *Sim) { fed(s, &node{name: "n0.0"}, on) }}, []bool{true}, nil, nil},
		{"r1h0 on opens a second run", []func(s *Sim){
			func(s *Sim) { fed(s, &node{name: "n0.0"}, on) },
			func(s *Sim) { fed(s, &node{name: "n0.0"}, onB) },
		}, []bool{true, true}, nil, nil},
		{"r0h1 on opens nothing", []func(s *Sim){
			func(s *Sim) { hold(t, s) },
			func(s *Sim) { fed(s, &node{name: "n0.0"}, on) },
		}, []bool{false, false}, []bool{false, false}, []int{1, 1}},
		{"r1h1 on opens nothing", []func(s *Sim){
			func(s *Sim) { fed(s, &node{name: "n0.0"}, on) },
			func(s *Sim) { hold(t, s) },
			func(s *Sim) { fed(s, &node{name: "n0.0"}, onB) },
		}, []bool{true, false, false}, []bool{false, false, false}, []int{0, 1, 1}},
		// Verdict lines: the run closes, the window closes with the last one;
		// a hold that began with a run open is dropped there.
		{"r1h0 verdict closes", []func(s *Sim){
			func(s *Sim) { fed(s, &node{name: "n0.0"}, on) },
			func(s *Sim) { fed(s, &node{name: "n0.0"}, verdict) },
		}, []bool{true, false}, nil, nil},
		{"r2h0 verdict leaves the other open", []func(s *Sim){
			func(s *Sim) { fed(s, &node{name: "n0.0"}, on) },
			func(s *Sim) { fed(s, &node{name: "n0.0"}, onB) },
			func(s *Sim) { fed(s, &node{name: "n0.0"}, verdictB) },
		}, []bool{true, true, true}, nil, nil},
		{"r1h1 verdict drops the hold", []func(s *Sim){
			func(s *Sim) { fed(s, &node{name: "n0.0"}, on) },
			func(s *Sim) { hold(t, s) },
			func(s *Sim) { fed(s, &node{name: "n0.0"}, verdict) },
		}, []bool{true, false, false}, []bool{false, false, true}, []int{0, 1, 0}},
		{"r2h1 verdict of one run keeps it", []func(s *Sim){
			func(s *Sim) { fed(s, &node{name: "n0.0"}, on) },
			func(s *Sim) { fed(s, &node{name: "n0.0"}, onB) },
			func(s *Sim) { hold(t, s) },
			func(s *Sim) { fed(s, &node{name: "n0.0"}, verdictB) },
		}, []bool{true, true, false, false}, []bool{false, false, false, false}, []int{0, 0, 1, 1}},
		{"r2h1 verdict of the last run drops it", []func(s *Sim){
			func(s *Sim) { fed(s, &node{name: "n0.0"}, on) },
			func(s *Sim) { fed(s, &node{name: "n0.0"}, onB) },
			func(s *Sim) { hold(t, s) },
			func(s *Sim) { fed(s, &node{name: "n0.0"}, verdictB) },
			func(s *Sim) { fed(s, &node{name: "n0.0"}, verdict) },
		}, []bool{true, true, false, false, false}, []bool{false, false, false, false, true}, []int{0, 0, 1, 1, 0}},
		// setup_hold: an open window closes; a closed one stays closed.
		{"r1h0 hold closes", []func(s *Sim){
			func(s *Sim) { fed(s, &node{name: "n0.0"}, on) },
			func(s *Sim) { hold(t, s) },
		}, []bool{true, false}, nil, nil},
		{"r2h0 hold closes for both runs", []func(s *Sim){
			func(s *Sim) { fed(s, &node{name: "n0.0"}, on) },
			func(s *Sim) { fed(s, &node{name: "n0.0"}, onB) },
			func(s *Sim) { hold(t, s) },
		}, []bool{true, true, false}, nil, nil},
		{"r0h0 hold is a hold only", []func(s *Sim){
			func(s *Sim) { hold(t, s) },
		}, []bool{false}, []bool{false}, []int{1}},
		{"r0h2 hold twice still closed", []func(s *Sim){
			func(s *Sim) { hold(t, s) },
			func(s *Sim) { hold(t, s) },
		}, []bool{false, false}, nil, nil},
		{"r1h2 hold twice still closed", []func(s *Sim){
			func(s *Sim) { fed(s, &node{name: "n0.0"}, on) },
			func(s *Sim) { hold(t, s) },
			func(s *Sim) { hold(t, s) },
		}, []bool{true, false, false}, nil, nil},
		// setup_release: the last one reopens the window for the open runs,
		// never while a hold is left; without runs it opens nothing.
		{"r1h1 release reopens", []func(s *Sim){
			func(s *Sim) { fed(s, &node{name: "n0.0"}, on) },
			func(s *Sim) { hold(t, s) },
			func(s *Sim) { release(t, s, 1, false) },
		}, []bool{true, false, true}, nil, nil},
		{"r2h1 release reopens for both", []func(s *Sim){
			func(s *Sim) { fed(s, &node{name: "n0.0"}, on) },
			func(s *Sim) { fed(s, &node{name: "n0.0"}, onB) },
			func(s *Sim) { hold(t, s) },
			func(s *Sim) { release(t, s, 1, false) },
		}, []bool{true, true, false, true}, nil, nil},
		{"r0h1 release opens nothing", []func(s *Sim){
			func(s *Sim) { hold(t, s) },
			func(s *Sim) { release(t, s, 1, false) },
		}, []bool{false, false}, nil, nil},
		{"r1h2 first release keeps it held", []func(s *Sim){
			func(s *Sim) { fed(s, &node{name: "n0.0"}, on) },
			func(s *Sim) { hold(t, s) },
			func(s *Sim) { hold(t, s) },
			func(s *Sim) { release(t, s, 1, false) },
		}, []bool{true, false, false, false}, []bool{false, false, false, false}, []int{0, 1, 2, 1}},
		{"r0h2 last release opens nothing", []func(s *Sim){
			func(s *Sim) { hold(t, s) },
			func(s *Sim) { hold(t, s) },
			func(s *Sim) { release(t, s, 1, false) },
			func(s *Sim) { release(t, s, 2, false) },
		}, []bool{false, false, false, false}, nil, nil},
		{"r1h1 release then verdict", []func(s *Sim){
			func(s *Sim) { fed(s, &node{name: "n0.0"}, on) },
			func(s *Sim) { hold(t, s) },
			func(s *Sim) { release(t, s, 1, false) },
			func(s *Sim) { fed(s, &node{name: "n0.0"}, verdict) },
		}, []bool{true, false, true, false}, []bool{false, false, false, false}, []int{0, 1, 0, 0}},
		// B1: a hold left open at its test's verdict is dropped, so the next
		// test is not silently unfaulted; a dropped hold's late release does
		// nothing; a TestMain hold (no run open) survives the verdict.
		{"leaked hold dropped, next run opens", []func(s *Sim){
			func(s *Sim) { fed(s, &node{name: "n0.0"}, on) },
			func(s *Sim) { hold(t, s) },
			func(s *Sim) { fed(s, &node{name: "n0.0"}, verdict) },
			func(s *Sim) { fed(s, &node{name: "n0.0"}, onB) },
		}, []bool{true, false, false, true}, []bool{false, false, true, true}, []int{0, 1, 0, 0}},
		{"late release of a dropped hold does nothing", []func(s *Sim){
			func(s *Sim) { fed(s, &node{name: "n0.0"}, on) },
			func(s *Sim) { hold(t, s) },
			func(s *Sim) { fed(s, &node{name: "n0.0"}, verdict) },
			func(s *Sim) { fed(s, &node{name: "n0.0"}, onB) },
			func(s *Sim) { hold(t, s) },
			func(s *Sim) { release(t, s, 1, false) },
		}, []bool{true, false, false, true, false, false}, []bool{false, false, true, true, true, true}, []int{0, 1, 0, 0, 1, 1}},
		{"testmain hold survives the verdict", []func(s *Sim){
			func(s *Sim) { hold(t, s) },
			func(s *Sim) { fed(s, &node{name: "n0.0"}, on) },
			func(s *Sim) { fed(s, &node{name: "n0.0"}, verdict) },
			func(s *Sim) { release(t, s, 1, false) },
		}, []bool{false, false, false, false}, []bool{false, false, false, false}, []int{1, 1, 1, 0}},
		{"release of an unknown id does nothing", []func(s *Sim){
			func(s *Sim) { fed(s, &node{name: "n0.0"}, on) },
			func(s *Sim) { release(t, s, 999, false) },
		}, []bool{true, true}, []bool{false, false}, []int{0, 0}},
		// An unmatched release of a live hold's id twice: the second is
		// unknown (already released) and does nothing.
		{"double release of one hold", []func(s *Sim){
			func(s *Sim) { fed(s, &node{name: "n0.0"}, on) },
			func(s *Sim) { hold(t, s) },
			func(s *Sim) { release(t, s, 1, false) },
			func(s *Sim) { release(t, s, 1, false) },
		}, []bool{true, false, true, true}, []bool{false, false, false, false}, []int{0, 1, 0, 0}},
		// Rule 3's parallel case: a hold opened while two runs are open holds
		// both, and its release reopens the window mid-run.
		{"parallel hold spans a new run", []func(s *Sim){
			func(s *Sim) { fed(s, &node{name: "n0.0"}, on) },
			func(s *Sim) { hold(t, s) },
			func(s *Sim) { fed(s, &node{name: "n0.0"}, onB) },
			func(s *Sim) { release(t, s, 1, false) },
			func(s *Sim) { fed(s, &node{name: "n0.0"}, verdict) },
			func(s *Sim) { fed(s, &node{name: "n0.0"}, verdictB) },
		}, []bool{true, false, false, true, true, false}, []bool{false, false, false, false, false, false}, []int{0, 1, 1, 0, 0, 0}},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := holdSim()
			for i, ev := range c.events {
				ev(s)
				wantHold(t, s, c.want[i], "after event "+strconv.Itoa(i))
				if c.held != nil && s.setupHeld != c.held[i] {
					t.Fatalf("after event %d: held %v, want %v", i, s.setupHeld, c.held[i])
				}
				if c.holds != nil && len(s.setupHolds) != c.holds[i] {
					t.Fatalf("after event %d: %d open holds, want %d", i, len(s.setupHolds), c.holds[i])
				}
			}
		})
	}
}

// TestSetupHoldCounters: the counters the host result carries (SetupCalls,
// SetupHeld, SetupBreak as Sim.setupCalls, the held flag, setupBreak), that
// an abnormal release records itself, and that a dropped hold's run reads
// held at its end although the hold is gone (the sticky flag).
func TestSetupHoldCounters(t *testing.T) {
	s := holdSim()
	fed(s, &node{name: "n0.0"}, "=== RUN   TestA")
	id := hold(t, s)
	release(t, s, id, false)
	if s.setupCalls != 1 || len(s.setupHolds) != 0 || s.setupBreak || s.setupHeld {
		t.Fatalf("normal span: calls %d holds %d break %v held %v", s.setupCalls, len(s.setupHolds), s.setupBreak, s.setupHeld)
	}
	id = hold(t, s)
	release(t, s, id, true)
	if !s.setupBreak {
		t.Fatal("an abnormal release set no break")
	}
	if len(s.setupHolds) != 0 {
		t.Fatalf("%d holds after the last release", len(s.setupHolds))
	}
	// A run that ends (exit) with a hold open records held; the holds are the
	// Sim's, whatever process called them (a child's included).
	hold(t, s)
	if len(s.setupHolds) != 1 {
		t.Fatalf("%d holds, want 1 while held", len(s.setupHolds))
	}
	// A dropped hold sticks: the verdict drops it and held stays true after.
	s2 := holdSim()
	fed(s2, &node{name: "n0.0"}, "=== RUN   TestA")
	hold(t, s2)
	fed(s2, &node{name: "n0.0"}, "--- PASS: TestA (0.00s)")
	if len(s2.setupHolds) != 0 || !s2.setupHeld {
		t.Fatalf("dropped hold: holds %d held %v, want none and held", len(s2.setupHolds), s2.setupHeld)
	}
}

// TestSetupHoldBothSides: a hold restores both sides of the window — the net
// to the Config's own, and (end to end, heldall) each disk its own knobs
// with no hook — and the release re-arms both (mutants: the hold closing one
// side only).
func TestSetupHoldBothSides(t *testing.T) {
	base := Config{RunSpec: RunSpec{
		Arm: &Arm{On: "=== RUN ", Off: "--- ", OffMatch: verdictOf,
			Net: NetConfig{MinLat: time.Millisecond, MaxLat: 2 * time.Millisecond, DropProb: 0.5}},
		Net: DefaultNet()}}
	s := &Sim{cfg: base, arm: &armState{}}
	fed(s, &node{name: "n0.0"}, "=== RUN   TestA")
	if !s.arm.armed {
		t.Fatal("the window did not open")
	}
	if s.cfg.Net.DropProb != base.Arm.Net.DropProb {
		t.Fatalf("armed net DropProb %v, want the profile's", s.cfg.Net.DropProb)
	}
	hold(t, s)
	if s.cfg.Net.DropProb != base.Net.DropProb {
		t.Fatalf("held net DropProb %v, want the Config's own", s.cfg.Net.DropProb)
	}
	if s.arm.armed {
		t.Fatal("the hold left the window open")
	}
	release(t, s, 1, false)
	if s.cfg.Net.DropProb != base.Arm.Net.DropProb {
		t.Fatalf("released net DropProb %v, want the profile's again", s.cfg.Net.DropProb)
	}
}

// TestSetupHoldNothingCountsWhileHeld: while held, no op is counted (armSeg,
// armDgram answer -1) and no forced minimum fault is armed (minOn false), so
// MANGOSIM_FAULTS_MIN=1's fault falls on the first eligible op after the
// release, never inside it (mutant: the minimum ignoring the hold).
func TestSetupHoldNothingCountsWhileHeld(t *testing.T) {
	for _, min := range []bool{false, true} {
		s := &Sim{cfg: Config{RunSpec: RunSpec{Arm: &Arm{On: "=== RUN ", Off: "--- ", OffMatch: verdictOf, MinDisk: min, MinNet: min}}}, arm: &armState{}}
		fed(s, &node{name: "n0.0"}, "=== RUN   TestA")
		hold(t, s)
		if got := s.armSeg(); got != -1 {
			t.Fatalf("min %v: a held run numbered a segment %d", min, got)
		}
		if got := s.armDgram(); got != -1 {
			t.Fatalf("min %v: a held run numbered a datagram %d", min, got)
		}
		if got := s.armCtl("SYN"); got != -1 {
			t.Fatalf("min %v: a held run numbered a SYN %d", min, got)
		}
		if s.minOn(0) || s.minOn(1) {
			t.Fatalf("min %v: the forced minimum is armed while held", min)
		}
		release(t, s, 1, false)
		if !s.arm.armed {
			t.Fatalf("min %v: the release did not reopen the window", min)
		}
		if got := s.armSeg(); got != 0 {
			t.Fatalf("min %v: the first segment after the release is op %d, want 0", min, got)
		}
	}
}

// TestSetupHoldHoldsBeforeFirstArm: a hold opened before the window's first
// On line behaves — the On line opens no window, the release opens it, and
// the base knobs are the Config's own read at that first open (armOn records
// baseNet/baseDisk only the first time).
func TestSetupHoldHoldsBeforeFirstArm(t *testing.T) {
	base := Config{RunSpec: RunSpec{Arm: &Arm{On: "=== RUN ", Off: "--- ", OffMatch: verdictOf,
		Net: NetConfig{MinLat: 3 * time.Millisecond}}, Net: DefaultNet()}}
	s := &Sim{cfg: base, arm: &armState{}}
	hold(t, s)
	fed(s, &node{name: "n0.0"}, "=== RUN   TestA")
	wantHold(t, s, false, "On line under a hold opened before the first arm")
	if s.arm.opened {
		t.Fatal("the window recorded an open it never had")
	}
	release(t, s, 1, false)
	wantHold(t, s, true, "release after a pre-arm hold")
	if !s.arm.opened {
		t.Fatal("the release did not open the window's first open")
	}
	if s.cfg.Net.MinLat != base.Arm.Net.MinLat {
		t.Fatalf("net MinLat %v at the first open, want the profile's", s.cfg.Net.MinLat)
	}
}

// TestSetupHoldChildSharesCounter: a child process's setup_hold holds the
// run's window like the parent's (supported: the holds are the run's) — the
// same Sim, a node with a proc. The child's stdout line never moves the
// window (TestArmCheckChildIgnored); its hold does.
func TestSetupHoldChildSharesCounter(t *testing.T) {
	s := holdSim()
	parent := &node{name: "n0.0"}
	child := &node{name: "n0.0/p4", proc: &proc{}}
	fed(s, parent, "=== RUN   TestA")
	fed(s, child, "=== RUN   TestChild")
	hold(t, s)
	if len(s.setupHolds) != 1 || s.arm.armed {
		t.Fatalf("child's hold: holds %d window %v", len(s.setupHolds), s.arm.armed)
	}
	release(t, s, 1, false)
	if !s.arm.armed {
		t.Fatal("the release of the child's hold did not reopen the window")
	}
}

// TestSetupHoldTraceLines: the trace shows the hold with today's two lines
// (rule 9: the disarm and the arm line read right): an empty hold mid-window
// prints "faults disarmed" then "faults armed", and a run without a hold
// prints them once each. A run under no fault profile traces none.
func TestSetupHoldTraceLines(t *testing.T) {
	count := func(trace []byte, what string) int { return bytes.Count(trace, []byte(what)) }
	s := holdSim()
	fed(s, &node{name: "n0.0"}, "=== RUN   TestA")
	hold(t, s)
	release(t, s, 1, false)
	fed(s, &node{name: "n0.0"}, "--- PASS: TestA (0.00s)")
	if got := count(s.trace.Bytes(), "faults armed"); got != 2 {
		t.Fatalf("%d \"faults armed\" lines, want 2 (the open and the release):\n%s", got, s.trace.String())
	}
	if got := count(s.trace.Bytes(), "faults disarmed"); got != 2 {
		t.Fatalf("%d \"faults disarmed\" lines, want 2 (the hold and the verdict):\n%s", got, s.trace.String())
	}
	// No window, no lines: a hold under no fault profile adds none.
	s2 := &Sim{arm: &armState{}}
	hold(t, s2)
	release(t, s2, 1, false)
	if strings.Contains(s2.trace.String(), "faults") {
		t.Fatalf("a hold with the window closed traced %q", s2.trace.String())
	}
	// A verdict that closes the last run while a hold has the window already
	// closed traces nothing: the window never opened for that run.
	s3 := holdSim()
	fed(s3, &node{name: "n0.0"}, "=== RUN   TestA")
	hold(t, s3)
	fed(s3, &node{name: "n0.0"}, "--- PASS: TestA (0.00s)")
	if got := count(s3.trace.Bytes(), "faults disarmed"); got != 1 {
		t.Fatalf("%d \"faults disarmed\" lines for a hold and a verdict over a held window, want 1:\n%s", got, s3.trace.String())
	}
}

// TestSetupHoldFaultsContinue draws the RNG rule end to end (testdata/setuphold):
// the same seed with and without an empty Setup at the very start of the
// test: the faults after it are the ones the ops after it would draw. Equal:
// every injected fault (kind, op index, node) and so every draw the run's
// streams make; not equal: the trace text (two more window lines) and its
// hash, and nothing else about the run.
func TestSetupHoldFaultsContinue(t *testing.T) {
	arm := func() *Arm {
		return &Arm{On: "=== RUN ", Off: "--- ", OffMatch: verdictOf, Disk: diskEIO()}
	}
	plain := shRun(t, "plain", 91, arm(), nil)
	held := shRun(t, "held0", 91, arm(), nil)
	if len(plain.OpFaults) == 0 {
		t.Fatalf("the plain run injected no fault at seed 91; the profile must fire")
	}
	if len(plain.OpFaults) != len(held.OpFaults) {
		t.Fatalf("plain injected %d faults, the held run %d", len(plain.OpFaults), len(held.OpFaults))
	}
	for i, f := range plain.OpFaults {
		g := held.OpFaults[i]
		if f.Kind != g.Kind || f.Op != g.Op || f.At != g.At {
			t.Fatalf("fault %d differs: %v vs %v", i, f, g)
		}
	}
	if got, want := bytes.Count(held.Trace, []byte("faults armed")), 2; got != want {
		t.Fatalf("the held run traces %d \"faults armed\" lines, want %d", got, want)
	}
	if got, want := bytes.Count(plain.Trace, []byte("faults armed")), 1; got != want {
		t.Fatalf("the plain run traces %d \"faults armed\" lines, want %d", got, want)
	}
	if held.SetupCalls != 1 || held.SetupHeld || held.SetupBreak {
		t.Fatalf("held run records calls %d held %v break %v", held.SetupCalls, held.SetupHeld, held.SetupBreak)
	}
	if plain.SetupCalls != 0 || plain.SetupHeld || plain.SetupBreak {
		t.Fatalf("plain run records calls %d held %v break %v", plain.SetupCalls, plain.SetupHeld, plain.SetupBreak)
	}
}

// TestSetupHoldMidSpansDrawPrefix: the ops inside a hold take no fault, draw
// nothing, and are counted by no stream, and the ops after the release
// continue the numbering (heldmid writes a third, holds a third, writes the
// rest). At the same seed the two runs draw one coin per eligible op in op
// order, so every fault of the held run at an op the plain run also ran is
// exactly the plain run's fault there — and an op-numbering reset at the
// reopen, or a hold whose ops drew after all, moves them.
func TestSetupHoldMidSpansDrawPrefix(t *testing.T) {
	arm := func() *Arm {
		return &Arm{On: "=== RUN ", Off: "--- ", OffMatch: verdictOf, Disk: diskEIO()}
	}
	plain := shRun(t, "plain", 11, arm(), nil)
	mid := shRun(t, "heldmid", 11, arm(), nil)
	if mid.SetupCalls != 1 || mid.SetupHeld || mid.SetupBreak {
		t.Fatalf("heldmid records calls %d held %v break %v", mid.SetupCalls, mid.SetupHeld, mid.SetupBreak)
	}
	if len(plain.OpFaults) == 0 {
		t.Fatalf("the plain run injected no fault at seed 11; the profile must fire")
	}
	maxOp := plain.OpFaults[len(plain.OpFaults)-1].Op
	prefix := mid.OpFaults[:0]
	for _, f := range mid.OpFaults {
		if f.Op <= maxOp {
			prefix = append(prefix, f)
		}
	}
	if len(prefix) != len(plain.OpFaults) {
		t.Fatalf("the held run drew %d faults at the plain run's ops, want %d: the held ops drew after all", len(prefix), len(plain.OpFaults))
	}
	for i, f := range plain.OpFaults {
		g := prefix[i]
		if f.Kind != g.Kind || f.Op != g.Op || f.At != g.At || len(g.Nodes) != 1 || g.Nodes[0] != f.Nodes[0] {
			t.Fatalf("fault %d differs: %v vs %v: the numbering restarted at the reopen", i, f, g)
		}
	}
}

// TestSetupHoldNumberingContinues: op numbers continue on reopening (unit):
// a segment numbered before the hold, and one after the release, are 0 and 1
// (armOn does not reset the counters), and nothing is numbered while held.
func TestSetupHoldNumberingContinues(t *testing.T) {
	s := holdSim()
	fed(s, &node{name: "n0.0"}, "=== RUN   TestA")
	if got := s.armSeg(); got != 0 {
		t.Fatalf("the first segment after the On line is op %d, want 0", got)
	}
	hold(t, s)
	if got := s.armSeg(); got != -1 {
		t.Fatalf("a segment while held is op %d, want -1", got)
	}
	release(t, s, 1, false)
	if got := s.armSeg(); got != 1 {
		t.Fatalf("the first segment after the release is op %d, want 1 (the numbering continued)", got)
	}
}

// TestSetupHoldMinAfterSetup: MANGOSIM_FAULTS_MIN's forced disk fault falls
// after the hold, never inside it (rule 5): the heldall mode writes inside
// the hold and releases just before the verdict, so no eligible op runs
// inside the window and the run injects nothing (mutant: the minimum
// ignoring the hold, which would fault the first held op).
func TestSetupHoldMinAfterSetup(t *testing.T) {
	arm := func() *Arm {
		return &Arm{On: "=== RUN ", Off: "--- ", OffMatch: verdictOf, MinDisk: true}
	}
	r := shRun(t, "heldall", 5, arm(), nil)
	if n := len(r.OpFaults); n != 0 {
		t.Fatalf("a held run under MinDisk injected %d faults, want 0 (the forced fault fell inside the hold)", n)
	}
	if r.SetupCalls != 1 || r.SetupHeld {
		t.Fatalf("heldall records calls %d held %v", r.SetupCalls, r.SetupHeld)
	}
	// The same run without the hold takes the forced fault at its first op,
	// the only fault a zero-rate profile injects.
	plain := shRun(t, "plain", 5, arm(), nil)
	if n := len(plain.OpFaults); n != 1 {
		t.Fatalf("the unheld run injected %d faults under MinDisk, want the one forced fault", n)
	}
	if plain.OpFaults[0].Op != 0 {
		t.Fatalf("the unheld run's forced fault is op %d, want 0", plain.OpFaults[0].Op)
	}
}

// TestSetupHoldEndOpen: a run that ends with a hold open records it
// (Result.SetupHeld), and the window it held injected nothing. A leaked hold
// whose run was already dropped (heldend's hold begins in a run) reads held
// by the sticky flag; a hold that began with no run open (heldmain) survives
// the verdict and still reads held at the end, with the run's verdict
// line-covered window closed either way.
func TestSetupHoldEndOpen(t *testing.T) {
	arm := func() *Arm {
		return &Arm{On: "=== RUN ", Off: "--- ", OffMatch: verdictOf, Disk: diskEIO()}
	}
	r := shRun(t, "heldend", 3, arm(), nil)
	if !r.SetupHeld || r.SetupCalls != 1 || r.SetupBreak {
		t.Fatalf("heldend records calls %d held %v break %v", r.SetupCalls, r.SetupHeld, r.SetupBreak)
	}
	if n := len(r.OpFaults); n != 0 {
		t.Fatalf("a run held to its end injected %d faults, want 0", n)
	}
	// heldmain: the hold opens before the On line, the verdict keeps it, and
	// the run ends with it open: held, no faults, and a sticky held even
	// though the release never came.
	m := shRun(t, "heldmain", 3, arm(), nil)
	if !m.SetupHeld || m.SetupCalls != 1 || m.SetupBreak {
		t.Fatalf("heldmain records calls %d held %v break %v", m.SetupCalls, m.SetupHeld, m.SetupBreak)
	}
	if n := len(m.OpFaults); n != 0 {
		t.Fatalf("a run held from before its On line injected %d faults, want 0", n)
	}
}
