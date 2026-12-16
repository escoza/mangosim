package host

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"go.escoza.com/mangosim/internal/goenv"
	"go.escoza.com/mangosim/stdoverlay"
)

// Tests of the TempDir-cleanup hold (arm.go cleanupHold, cleanupRelease,
// holdsOpen, dropRunHolds' cleanup half); testdata/setuphold's clean* modes
// are the end-to-end guests. The hold is the stdoverlay cleanup set's half of
// the setup hold: it closes and reopens the fault window around the testing
// package's one removeAll(c.tempDir), and counts no Setup call. buildTestSets
// (sched_test.go) builds a test binary with the sets — a test binary is what
// links the testing package the set patches.

// chold is the cleanup_hold host function called directly, the way the wasm
// import reaches it (st[0] carries the id back). It returns the id.
func chold(t *testing.T, s *Sim) uint32 {
	t.Helper()
	st := []uint64{0}
	s.cleanupHold(context.Background(), nil, st)
	return uint32(st[0])
}

// crelease is the cleanup_release host function called directly.
func crelease(t *testing.T, s *Sim, id uint32) {
	t.Helper()
	s.cleanupRelease(context.Background(), nil, []uint64{uint64(id)})
}

// TestCleanupHoldStateTable is the state table for the cleanup hold against
// the setup hold's (rule 3): (runs open 0/1/2) x (cleanup holds 0/1/2) x the
// events that move a hold or the window, asserting the window after each
// event — and, where a verdict drops a leaked cleanup hold, that it marks no
// held flag (it is no Setup call) and leaves no open hold.
func TestCleanupHoldStateTable(t *testing.T) {
	on := "=== RUN   TestA"
	verdict := "--- PASS: TestA (0.00s)"
	onB := "=== RUN   TestB"
	verdictB := "--- PASS: TestB (0.00s)"
	for _, c := range []struct {
		name   string
		events []func(s *Sim)
		want   []bool // the window after each event, in order
		held   []bool // the sticky held flag after each event; nil = unchecked
		holds  []int  // the open cleanup holds after each event; nil = unchecked
	}{
		// An open window closes at the hold and reopens at its release.
		{"r1h0 hold closes, release reopens", []func(s *Sim){
			func(s *Sim) { fed(s, &node{name: "n0.0"}, on) },
			func(s *Sim) { chold(t, s) },
			func(s *Sim) { crelease(t, s, 1) },
		}, []bool{true, false, true}, nil, nil},
		// No run open: the hold is a hold only, and its release opens nothing.
		{"r0h0 hold and release", []func(s *Sim){
			func(s *Sim) { chold(t, s) },
			func(s *Sim) { crelease(t, s, 1) },
		}, []bool{false, false}, []bool{false, false}, []int{1, 0}},
		// An On line under a cleanup hold opens no window; the release does.
		{"r0h1 On opens nothing, release opens", []func(s *Sim){
			func(s *Sim) { chold(t, s) },
			func(s *Sim) { fed(s, &node{name: "n0.0"}, on) },
			func(s *Sim) { crelease(t, s, 1) },
		}, []bool{false, false, true}, []bool{false, false, false}, []int{1, 1, 0}},
		// Two cleanup holds: the first release keeps the window closed, the
		// last reopens it.
		{"r1h2 first release keeps it held", []func(s *Sim){
			func(s *Sim) { fed(s, &node{name: "n0.0"}, on) },
			func(s *Sim) { chold(t, s) },
			func(s *Sim) { chold(t, s) },
			func(s *Sim) { crelease(t, s, 1) },
			func(s *Sim) { crelease(t, s, 2) },
		}, []bool{true, false, false, false, true}, nil, []int{0, 1, 2, 1, 0}},
		// A cleanup hold while a crashtest.Setup hold is open: the window
		// stays closed through the cleanup hold's release, and the setup
		// hold's release reopens it (a clean-up while a Setup is open).
		{"cleanup hold under a setup hold", []func(s *Sim){
			func(s *Sim) { fed(s, &node{name: "n0.0"}, on) },
			func(s *Sim) { hold(t, s) },
			func(s *Sim) { chold(t, s) },
			func(s *Sim) { crelease(t, s, 1) },
			func(s *Sim) { release(t, s, 1, false) },
		}, []bool{true, false, false, false, true}, nil, nil},
		// The reverse release order: the setup hold releases first, and the
		// cleanup hold keeps the window closed until its own release.
		{"setup hold releases under a cleanup hold", []func(s *Sim){
			func(s *Sim) { fed(s, &node{name: "n0.0"}, on) },
			func(s *Sim) { hold(t, s) },
			func(s *Sim) { chold(t, s) },
			func(s *Sim) { release(t, s, 1, false) },
			func(s *Sim) { crelease(t, s, 1) },
		}, []bool{true, false, false, false, true}, nil, nil},
		// A crashtest.Setup under a cleanup hold: symmetric.
		{"setup hold under a cleanup hold", []func(s *Sim){
			func(s *Sim) { fed(s, &node{name: "n0.0"}, on) },
			func(s *Sim) { chold(t, s) },
			func(s *Sim) { hold(t, s) },
			func(s *Sim) { release(t, s, 1, false) },
			func(s *Sim) { crelease(t, s, 1) },
		}, []bool{true, false, false, false, true}, nil, nil},
		// B1: a cleanup hold left open at its test's verdict is dropped, so
		// the next test keeps its faults — and it marks no held flag, being
		// no Setup call (mutant: dropRunHolds marking cleanup holds held).
		{"leaked hold dropped, next run opens, no held", []func(s *Sim){
			func(s *Sim) { fed(s, &node{name: "n0.0"}, on) },
			func(s *Sim) { chold(t, s) },
			func(s *Sim) { fed(s, &node{name: "n0.0"}, verdict) },
			func(s *Sim) { fed(s, &node{name: "n0.0"}, onB) },
		}, []bool{true, false, false, true}, []bool{false, false, false, false}, []int{0, 1, 0, 0}},
		// A hold that began with no run open (a TestMain-shaped one) survives
		// the verdict and ends at its release.
		{"testmain-shaped hold survives the verdict", []func(s *Sim){
			func(s *Sim) { chold(t, s) },
			func(s *Sim) { fed(s, &node{name: "n0.0"}, on) },
			func(s *Sim) { fed(s, &node{name: "n0.0"}, verdict) },
			func(s *Sim) { crelease(t, s, 1) },
		}, []bool{false, false, false, false}, []bool{false, false, false, false}, []int{1, 1, 1, 0}},
		// A release of an unknown id does nothing; a double release's second
		// is unknown too.
		{"release of an unknown id does nothing", []func(s *Sim){
			func(s *Sim) { fed(s, &node{name: "n0.0"}, on) },
			func(s *Sim) { crelease(t, s, 999) },
		}, []bool{true, true}, []bool{false, false}, []int{0, 0}},
		{"double release of one hold", []func(s *Sim){
			func(s *Sim) { fed(s, &node{name: "n0.0"}, on) },
			func(s *Sim) { chold(t, s) },
			func(s *Sim) { crelease(t, s, 1) },
			func(s *Sim) { crelease(t, s, 1) },
		}, []bool{true, false, true, true}, []bool{false, false, false, false}, []int{0, 1, 0, 0}},
		// A setup release never releases a cleanup hold: the two id counters
		// are separate and each release searches its own list.
		{"a setup release never releases a cleanup hold", []func(s *Sim){
			func(s *Sim) { fed(s, &node{name: "n0.0"}, on) },
			func(s *Sim) { chold(t, s) },
			func(s *Sim) { release(t, s, 1, false) }, // an unknown setup id
			func(s *Sim) { crelease(t, s, 1) },
		}, []bool{true, false, false, true}, []bool{false, false, false, false}, []int{0, 1, 1, 0}},
		// Rule 3's parallel case: a cleanup hold opened while two runs are
		// open holds both, and its release reopens the window mid-run.
		{"parallel hold spans a new run", []func(s *Sim){
			func(s *Sim) { fed(s, &node{name: "n0.0"}, on) },
			func(s *Sim) { chold(t, s) },
			func(s *Sim) { fed(s, &node{name: "n0.0"}, onB) },
			func(s *Sim) { crelease(t, s, 1) },
			func(s *Sim) { fed(s, &node{name: "n0.0"}, verdict) },
			func(s *Sim) { fed(s, &node{name: "n0.0"}, verdictB) },
		}, []bool{true, false, false, true, true, false}, nil, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := holdSim()
			for i, ev := range c.events {
				ev(s)
				at := strconv.Itoa(i)
				wantHold(t, s, c.want[i], "after event "+at)
				if c.held != nil && s.setupHeld != c.held[i] {
					t.Fatalf("after event %s: held %v, want %v", at, s.setupHeld, c.held[i])
				}
				if c.holds != nil && len(s.cleanupHolds) != c.holds[i] {
					t.Fatalf("after event %s: %d open cleanup holds, want %d", at, len(s.cleanupHolds), c.holds[i])
				}
			}
		})
	}
}

// TestCleanupHoldChildShares: a child process's cleanup hold holds the run's
// window like the parent's (the holds are the run's, whatever process calls
// them).
func TestCleanupHoldChildShares(t *testing.T) {
	s := holdSim()
	parent := &node{name: "n0.0"}
	child := &node{name: "n0.0/p4", proc: &proc{}}
	fed(s, parent, "=== RUN   TestA")
	fed(s, child, "=== RUN   TestChild")
	chold(t, s)
	if len(s.cleanupHolds) != 1 || s.arm.armed {
		t.Fatalf("child's hold: holds %d window %v", len(s.cleanupHolds), s.arm.armed)
	}
	crelease(t, s, 1)
	if !s.arm.armed {
		t.Fatal("the release of the child's hold did not reopen the window")
	}
}

// TestCleanupHoldCounters: a cleanup hold counts no Setup call and touches no
// setup field (mutant: counted as a Setup call), while a setup hold still
// counts; a dropped leaked cleanup hold sets no held flag, a dropped leaked
// setup hold still does.
func TestCleanupHoldCounters(t *testing.T) {
	s := holdSim()
	fed(s, &node{name: "n0.0"}, "=== RUN   TestA")
	chold(t, s)
	crelease(t, s, 1)
	if s.setupCalls != 0 || s.setupHeld || s.setupBreak {
		t.Fatalf("a cleanup hold counted as a Setup: calls %d held %v break %v", s.setupCalls, s.setupHeld, s.setupBreak)
	}
	// The setup hold beside it still counts as before.
	id := hold(t, s)
	if s.setupCalls != 1 {
		t.Fatalf("setup calls %d, want 1", s.setupCalls)
	}
	release(t, s, id, false)
	if s.setupCalls != 1 || s.setupBreak {
		t.Fatalf("after the setup release: calls %d break %v", s.setupCalls, s.setupBreak)
	}
	// A leaked cleanup hold dropped at the verdict marks no held flag; a
	// leaked setup hold still does.
	s2 := holdSim()
	fed(s2, &node{name: "n0.0"}, "=== RUN   TestA")
	chold(t, s2)
	fed(s2, &node{name: "n0.0"}, "--- PASS: TestA (0.00s)")
	if len(s2.cleanupHolds) != 0 || s2.setupHeld || s2.setupCalls != 0 {
		t.Fatalf("dropped cleanup hold: holds %d held %v calls %d", len(s2.cleanupHolds), s2.setupHeld, s2.setupCalls)
	}
	s3 := holdSim()
	fed(s3, &node{name: "n0.0"}, "=== RUN   TestA")
	hold(t, s3)
	fed(s3, &node{name: "n0.0"}, "--- PASS: TestA (0.00s)")
	if !s3.setupHeld {
		t.Fatal("a dropped leaked setup hold set no held flag")
	}
}

// TestCleanupHoldBothSides: a cleanup hold restores both sides of the window
// — the net to the Config's own, and each disk its own knobs with no hook —
// and its release re-arms both (mutants: the hold closing one side only).
func TestCleanupHoldBothSides(t *testing.T) {
	base := Config{RunSpec: RunSpec{
		Arm: &Arm{On: "=== RUN ", Off: "--- ", OffMatch: verdictOf,
			Net: NetConfig{MinLat: time.Millisecond, MaxLat: 2 * time.Millisecond, DropProb: 0.5}},
		Net: DefaultNet()}}
	s := &Sim{cfg: base, arm: &armState{}}
	fed(s, &node{name: "n0.0"}, "=== RUN   TestA")
	if !s.arm.armed || s.cfg.Net.DropProb != base.Arm.Net.DropProb {
		t.Fatalf("armed: window %v DropProb %v", s.arm.armed, s.cfg.Net.DropProb)
	}
	chold(t, s)
	if s.cfg.Net.DropProb != base.Net.DropProb {
		t.Fatalf("held net DropProb %v, want the Config's own", s.cfg.Net.DropProb)
	}
	if s.arm.armed {
		t.Fatal("the hold left the window open")
	}
	crelease(t, s, 1)
	if s.cfg.Net.DropProb != base.Arm.Net.DropProb {
		t.Fatalf("released net DropProb %v, want the profile's again", s.cfg.Net.DropProb)
	}
}

// TestCleanupHoldNothingCountsWhileHeld: while a cleanup hold is open — alone
// or with a setup hold — no op is counted (armSeg, armDgram, armCtl answer
// -1) and no forced minimum fault is armed (minOn false); after the last
// release the numbering continues at the first op after the hold (mutant: the
// minimum ignoring the hold).
func TestCleanupHoldNothingCountsWhileHeld(t *testing.T) {
	for _, min := range []bool{false, true} {
		s := &Sim{cfg: Config{RunSpec: RunSpec{Arm: &Arm{On: "=== RUN ", Off: "--- ", OffMatch: verdictOf, MinDisk: min, MinNet: min}}}, arm: &armState{}}
		fed(s, &node{name: "n0.0"}, "=== RUN   TestA")
		if got := s.armSeg(); got != 0 {
			t.Fatalf("min %v: the first segment is op %d, want 0", min, got)
		}
		chold(t, s)
		hold(t, s) // both kinds open at once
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
		// Releasing the cleanup hold under the setup hold keeps it held.
		crelease(t, s, 1)
		if s.arm.armed {
			t.Fatalf("min %v: the cleanup hold's release reopened the window under the setup hold", min)
		}
		if got := s.armSeg(); got != -1 {
			t.Fatalf("min %v: a run numbered a segment under the setup hold: %d", min, got)
		}
		release(t, s, 1, false)
		if !s.arm.armed {
			t.Fatalf("min %v: the setup hold's release did not reopen the window", min)
		}
		if got := s.armSeg(); got != 1 {
			t.Fatalf("min %v: the first segment after the releases is op %d, want 1 (the numbering continued)", min, got)
		}
	}
}

// TestCleanupHoldTraceLines: under a fault profile the hold shows with the
// window's two lines — the hold's disarm and its release's arm; under
// MANGOSIM_FAULTS=none it traces nothing (a hold with no window moves no
// line).
func TestCleanupHoldTraceLines(t *testing.T) {
	count := func(trace []byte, what string) int { return bytes.Count(trace, []byte(what)) }
	s := holdSim()
	fed(s, &node{name: "n0.0"}, "=== RUN   TestA")
	chold(t, s)
	crelease(t, s, 1)
	fed(s, &node{name: "n0.0"}, "--- PASS: TestA (0.00s)")
	if got := count(s.trace.Bytes(), "faults armed"); got != 2 {
		t.Fatalf("%d \"faults armed\" lines, want 2 (the open and the release):\n%s", got, s.trace.String())
	}
	if got := count(s.trace.Bytes(), "faults disarmed"); got != 2 {
		t.Fatalf("%d \"faults disarmed\" lines, want 2 (the hold and the verdict):\n%s", got, s.trace.String())
	}
	// No fault profile, no lines.
	s2 := &Sim{arm: &armState{}}
	chold(t, s2)
	crelease(t, s2, 1)
	if strings.Contains(s2.trace.String(), "faults") {
		t.Fatalf("a cleanup hold with no window traced %q", s2.trace.String())
	}
}

// TestCleanupHoldFaultsContinue: an empty cleanup hold changes no draw, no op
// number and no fault of the run beside it. The cleanplain and cleanempty
// modes run the same shape — writes, a subdirectory's writes, two user
// removes, more writes — the second with an empty hold (cleanup_hold then
// cleanup_release, nothing between) after the removes. Equal: every injected
// fault (kind, op index, node, time), the removes being ordinary window ops
// in both; not equal: the trace text (the hold's two window lines), and
// nothing else about the run.
func TestCleanupHoldFaultsContinue(t *testing.T) {
	arm := func() *Arm {
		return &Arm{On: "=== RUN ", Off: "--- ", OffMatch: verdictOf, Disk: diskEIO()}
	}
	plain := shRun(t, "cleanplain", 91, arm(), nil)
	empty := shRun(t, "cleanempty", 91, arm(), nil)
	if len(plain.OpFaults) == 0 {
		t.Fatalf("the plain run injected no fault at seed 91; the profile must fire")
	}
	if len(plain.OpFaults) != len(empty.OpFaults) {
		t.Fatalf("plain injected %d faults, the empty-hold run %d: an op drew or numbered inside the hold", len(plain.OpFaults), len(empty.OpFaults))
	}
	for i, f := range plain.OpFaults {
		g := empty.OpFaults[i]
		if f.Kind != g.Kind || f.Op != g.Op || f.At != g.At || len(g.Nodes) != 1 || g.Nodes[0] != f.Nodes[0] {
			t.Fatalf("fault %d differs: %v vs %v: the hold moved a draw or an op number", i, f, g)
		}
	}
	if got, want := bytes.Count(empty.Trace, []byte("faults armed")), 2; got != want {
		t.Fatalf("the empty-hold run traces %d \"faults armed\" lines, want %d:\n%s", got, want, empty.Trace)
	}
	if got, want := bytes.Count(plain.Trace, []byte("faults armed")), 1; got != want {
		t.Fatalf("the plain run traces %d \"faults armed\" lines, want %d", got, want)
	}
	// A cleanup hold counts no Setup call in either run.
	for _, r := range []*Result{plain, empty} {
		if r.SetupCalls != 0 || r.SetupHeld || r.SetupBreak {
			t.Fatalf("a clean* run records calls %d held %v break %v", r.SetupCalls, r.SetupHeld, r.SetupBreak)
		}
	}
}

// TestCleanupHoldHeldRemoveAll: the hold around the guest's RemoveAll keeps
// its unlinks and rmdir unfaulted (the guest's "REMOVEALL ok" line, at a rate
// that would fail the removal on most seeds unheld), while every op outside
// the hold draws exactly what the run without the hold draws at the same
// seed — the same faults at the same op numbers, the numbering having
// continued past the held span (mutants: the span drawing, counting, or
// renumbering).
func TestCleanupHoldHeldRemoveAll(t *testing.T) {
	arm := func() *Arm {
		return &Arm{On: "=== RUN ", Off: "--- ", OffMatch: verdictOf, Disk: diskEIO()}
	}
	for _, seed := range []uint64{3, 11, 91} {
		plain := shRun(t, "cleanplain", seed, arm(), nil)
		mid := shRun(t, "cleanmid", seed, arm(), nil)
		if !strings.Contains(string(mid.Trace), "REMOVEALL ok") || strings.Contains(string(mid.Trace), "REMOVEALL err") {
			t.Fatalf("seed %d: the held RemoveAll did not always succeed:\n%s", seed, mid.Trace)
		}
		if !strings.Contains(string(plain.Trace), " n0.") {
			t.Fatalf("seed %d: the plain run traced no guest line:\n%s", seed, plain.Trace)
		}
		if len(plain.OpFaults) == 0 || len(mid.OpFaults) == 0 {
			t.Fatalf("seed %d: plain %d faults, held %d; the profile must fire on both", seed, len(plain.OpFaults), len(mid.OpFaults))
		}
		if len(plain.OpFaults) != len(mid.OpFaults) {
			t.Fatalf("seed %d: plain injected %d faults, the held run %d: the held span drew or numbered", seed, len(plain.OpFaults), len(mid.OpFaults))
		}
		for i, f := range plain.OpFaults {
			g := mid.OpFaults[i]
			if f.Kind != g.Kind || f.Op != g.Op || f.At != g.At || len(g.Nodes) != 1 || g.Nodes[0] != f.Nodes[0] {
				t.Fatalf("seed %d: fault %d differs: %v vs %v: the held span moved a draw or the numbering", seed, i, f, g)
			}
		}
	}
}

// TestCleanupHoldUserRemoveFaults: the user's own removes stay faultable
// beside the hold. The cleanfirst mode makes a file before its On line and
// removes it as the window's first op: with MANGOSIM_FAULTS_MIN=1 the forced
// fault falls on that remove and the guest reports it. The same remove under
// a cleanup hold (cleanheldfirst) takes no fault and reports success — the
// hold is why.
func TestCleanupHoldUserRemoveFaults(t *testing.T) {
	min := func() *Arm {
		return &Arm{On: "=== RUN ", Off: "--- ", OffMatch: verdictOf, MinDisk: true}
	}
	r := shRun(t, "cleanfirst", 5, min(), nil)
	if !strings.Contains(string(r.Trace), "REMOVERES err") || strings.Contains(string(r.Trace), "REMOVERES ok") {
		t.Fatalf("the forced fault did not fall on the user's own remove:\n%s", r.Trace)
	}
	if n := len(r.OpFaults); n != 1 {
		t.Fatalf("cleanfirst injected %d faults, want the one forced fault", n)
	}
	held := shRun(t, "cleanheldfirst", 5, min(), nil)
	if !strings.Contains(string(held.Trace), "REMOVERES ok") || strings.Contains(string(held.Trace), "REMOVERES err") {
		t.Fatalf("the held remove took a fault:\n%s", held.Trace)
	}
	if n := len(held.OpFaults); n != 0 {
		t.Fatalf("cleanheldfirst injected %d faults, want 0 (the hold kept them off)", n)
	}
}

// buildTestPlain is buildTestSets without the overlay: the plain test binary
// of the wasip1 package pkg, what a build without any set gives.
func buildTestPlain(pkg string) ([]byte, error) {
	dir, err := os.MkdirTemp("", "mangosim-cleanplain")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	gocmd, err := goenv.Tool()
	if err != nil {
		return nil, err
	}
	out := filepath.Join(dir, "g.wasm")
	cmd := exec.Command(gocmd, "test", "-c", "-trimpath", "-o", out, pkg)
	cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm")
	if o, err := cmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("build %s: %v\n%s", pkg, err, o)
	}
	return os.ReadFile(out)
}

// cleantestGuests builds host/testdata/cleantest, a test package whose one
// test calls t.TempDir, without and with the cleanup set, once per process.
var (
	cleanOnce     sync.Once
	cleanPlainAll []byte
	cleanOnAll    []byte
	cleanBuildErr error
)

func cleantestGuests(t *testing.T) (plain, on []byte) {
	t.Helper()
	cleanOnce.Do(func() {
		if cleanPlainAll, cleanBuildErr = buildTestPlain("./testdata/cleantest"); cleanBuildErr != nil {
			return
		}
		cleanOnAll, cleanBuildErr = buildTestSets("./testdata/cleantest", stdoverlay.Cleanup)
	})
	if cleanBuildErr != nil {
		t.Fatal(cleanBuildErr)
	}
	return cleanPlainAll, cleanOnAll
}

// TestCleanupHoldSpinYieldIdentity: with the host answering the cleanup
// hold's two calls and MANGOSIM_FAULTS off, a test binary built with the
// cleanup set gives the run the binary without it gives — the same trace,
// steps and virtual end — SpinYield included (mutant: the two imports
// counted, which moves the yield points and the trace).
func TestCleanupHoldSpinYieldIdentity(t *testing.T) {
	if testing.Short() {
		t.Skip("builds guests")
	}
	plain, on := cleantestGuests(t)
	if importsFunc(plain, ImportModule, "cleanup_hold") || !importsFunc(on, ImportModule, "cleanup_hold") || !importsFunc(on, ImportModule, "cleanup_release") || !importsFunc(on, ImportModule, "cleanup_set") {
		t.Fatalf("cleanup_hold in the plain build %v; the set's imports in the build with it: hold %v release %v marker %v",
			importsFunc(plain, ImportModule, "cleanup_hold"), importsFunc(on, ImportModule, "cleanup_hold"), importsFunc(on, ImportModule, "cleanup_release"), importsFunc(on, ImportModule, "cleanup_set"))
	}
	for _, seed := range []uint64{1, 2, 3} {
		cfg := func() Config {
			return Config{RunSpec: RunSpec{Seed: seed, Nodes: 1, StopAt: 10 * time.Second, SpinYield: time.Millisecond}}
		}
		a, b := runLeak(t, plain, cfg()), runLeak(t, on, cfg())
		if !bytes.Equal(a.Trace, b.Trace) || a.Steps != b.Steps || a.VirtEnd != b.VirtEnd {
			t.Fatalf("seed %d: the build with the set traced %d steps to %v, the plain build %d steps to %v",
				seed, b.Steps, b.VirtEnd, a.Steps, a.VirtEnd)
		}
	}
}
