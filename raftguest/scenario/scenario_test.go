package scenario

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"go.escoza.com/mangosim/checker"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/internal/goenv"
	"go.escoza.com/mangosim/sim"
)

var wasm []byte

// trimArgs keep a test guest's bytes independent of the checkout path, as
// every sweep and gate build does: a seed's trace can depend on the guest's
// layout (its GC, and so where it yields, moves with it), and an untrimmed
// build embeds the source path, so seeds passed or failed by checkout path
// length (reviews 550 and 3125).
var trimArgs = []string{"-trimpath", "-buildvcs=false"}

// TestMain builds ../ (the raft guest) for wasip1 with the module's go.mod
// (hashicorp/raft v1.8.0), -trimpath -buildvcs=false (trimArgs).
// RAFT_MODFILE=targets/raft/modfiles/raft-4c8f61a.mod picks another pin
// (repo-root relative, as -modfile resolves it).
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "raftguest")
	if err != nil {
		panic(err)
	}
	out := filepath.Join(dir, "raft.wasm")
	args := append([]string{"build", "-o", out}, trimArgs...)
	if mf := os.Getenv("RAFT_MODFILE"); mf != "" {
		args = append(args, "-modfile", mf)
	}
	gocmd, err := goenv.Tool()
	if err != nil {
		fmt.Fprintf(os.Stderr, "finding go: %v\n", err)
		os.Exit(1)
	}
	cmd := exec.Command(gocmd, append(args, "./raftguest")...)
	cmd.Dir = "../.."
	cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm")
	if b, err := cmd.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "building raft guest: %v\n%s", err, b)
		os.Exit(1)
	}
	if wasm, err = os.ReadFile(out); err != nil {
		panic(err)
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

func run(t *testing.T, seed uint64, o sim.RaftOptions) *Outcome {
	t.Helper()
	out, err := Run(wasm, seed, o)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func sweep(t *testing.T, seeds []uint64, o sim.RaftOptions) map[uint64]*Outcome {
	return sweepWasm(t, wasm, seeds, o)
}

// sweepWasm is sweep for the guest w.
func sweepWasm(t *testing.T, w []byte, seeds []uint64, o sim.RaftOptions) map[uint64]*Outcome {
	var mu sync.Mutex
	res := map[uint64]*Outcome{}
	var wg sync.WaitGroup
	sem := make(chan struct{}, runtime.NumCPU())
	for _, s := range seeds {
		wg.Add(1)
		go func(s uint64) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			out, err := Run(w, s, o)
			if err != nil {
				t.Errorf("seed %d: %v", s, err)
				return
			}
			mu.Lock()
			res[s] = out
			mu.Unlock()
		}(s)
	}
	wg.Wait()
	if len(res) != len(seeds) {
		t.FailNow()
	}
	return res
}

// The workload makes progress and every check runs: a run with no faults
// is clean, commits hundreds of entries, and all servers dump their logs.
func TestNoFaultsClean(t *testing.T) {
	o := sim.Defaults()
	o.Faults = 0
	out := run(t, 1, o)
	r := out.Report
	t.Logf("%s", r.Summary())
	if !out.Report.OK() || r.OKWrites < 100 || r.OKReads < 100 || r.Dumps != 3 || len(r.Leaders) < 1 {
		t.Fatalf("no-fault run: %s %v %v", r.Summary(), checker.Texts(r.Violations), r.Warnings)
	}
}

// Same seed, same trace, with every fault kind enabled (partitions, one-way,
// leader isolation, kill -9, power loss with torn writes, pauses, clock steps).
func TestSameSeedSameTrace(t *testing.T) {
	o := sim.Defaults()
	o.Faults = 8
	a, b := run(t, 7, o), run(t, 7, o)
	if !bytes.Equal(a.Result.Trace, b.Result.Trace) {
		t.Fatalf("seed 7: traces differ %s vs %s", a.Result.TraceHash, b.Result.TraceHash)
	}
	for _, want := range []string{"plan ", "| LEADER ", "| APPLY ", "| DUMP "} {
		if !bytes.Contains(a.Result.Trace, []byte(want)) {
			t.Fatalf("trace lacks %q", want)
		}
	}
	t.Logf("seed 7 sha256=%s lines=%d %s", a.Result.TraceHash, bytes.Count(a.Result.Trace, []byte("\n")), a.Report.Summary())
}

// x1 turns on every X1 fault at rates a raft cluster can mostly live with.
func x1(o sim.RaftOptions) sim.RaftOptions {
	o.EIO, o.ENOSPC = 0.001, 0.001
	o.FsyncLat = 2 * time.Millisecond
	o.Drop = 0.002
	o.PartDrops = true
	return o
}

// Same seed, same trace, with the X1 faults on too: EIO and ENOSPC on the
// disk, fsync latency, a slow-disk fault, hard packet drops and partitions
// that drop instead of holding. Run on 5 servers. The faults must all show
// up in the trace, or the test would prove nothing. A server whose store
// fail-stops on an injected disk error leaves the run, so it has no dump.
func TestSameSeedSameTraceX1(t *testing.T) {
	o := x1(sim.Defaults())
	o.Servers = 5
	o.Faults = 8
	o.Mix = host.FaultMix{Partition: 3, OneWay: 2, IsolateLeader: 3, Kill: 2, PowerLoss: 3, Pause: 2, ClockStep: 1, SlowDisk: 3}
	o.MixSpec = "partition=3,oneway=2,leader=3,kill=2,power=3,pause=2,clock=1,slowdisk=3"
	var tr []byte
	// Seeds 4, 82 and 95 (9, 16 and 27 before stream layout 3; 2, 7 and 50
	// before stream layout 2): the loop below requires their traces together to
	// carry every fault marker, ENOSPC included, so the test proves
	// something. The guest is built -trimpath -buildvcs=false (trimArgs),
	// so its traces do not depend on the checkout path; an untrimmed build
	// moved seed 2's trace, and its ENOSPC, with the path length (review
	// 3125). The seeds were picked by a scan of seeds 1-80 at the trimmed
	// build of refactor step 18 P1, at checkout path lengths 55, 84 and
	// 185: every seed had one hash at all three; 50 is the first whose
	// trace carries all five markers alone, and 2 and 7 add two more
	// traces with every server dumped or fail-stopped. Stream layout 2
	// moved every plan; a scan of 1-80 (job streams3r3-s1) gave 9 and 27,
	// each with all five markers alone, and 16 (ENOSPC, LOST, partition),
	// every server dumped or fail-stopped in all three. Stream layout 3
	// moved every default-network run: of 1-80 only seeds 4 and 19 carry
	// all five markers, and only 4 has every server dumped or fail-stopped
	// (search job streams4-c1-search2). Of 81-400, 16 seeds have both, the
	// lowest 82 and 95 (job streams4-f1-x1, with this loop's predicate), so
	// 4, 82 and 95 each carry all five markers alone, with every server
	// dumped or fail-stopped.
	for _, seed := range []uint64{4, 82, 95} {
		a, b := run(t, seed, o), run(t, seed, o)
		if !bytes.Equal(a.Result.Trace, b.Result.Trace) {
			t.Fatalf("seed %d: traces differ %s vs %s", seed, a.Result.TraceHash, b.Result.TraceHash)
		}
		// Every server dumps its log, unless its store failed and stopped
		// (store.ErrFailStop): raft then panics on its next term update.
		for n := 0; n < 5; n++ {
			who := []byte(fmt.Sprintf(" n%d.", n))
			var dumped, stopped bool
			for _, l := range bytes.Split(a.Result.Trace, []byte("\n")) {
				if bytes.Contains(l, who) {
					dumped = dumped || bytes.Contains(l, []byte("| DUMP first="))
					stopped = stopped || bytes.Contains(l, []byte("| store: fail-stop after "))
				}
			}
			if !dumped && !stopped {
				t.Fatalf("seed %d: n%d neither dumped nor fail-stopped (%d dumps)", seed, n, a.Report.Dumps)
			}
		}
		tr = append(tr, a.Result.Trace...)
		t.Logf("seed %d sha256=%s lines=%d %s", seed, a.Result.TraceHash, bytes.Count(a.Result.Trace, []byte("\n")), a.Report.Summary())
	}
	for _, want := range []string{"disk: EIO ", "disk: ENOSPC ", "SLOW DISK x", " LOST ", "(partition)"} {
		if !bytes.Contains(tr, []byte(want)) {
			t.Fatalf("seeds 4, 82 and 95 never produced %q", want)
		}
	}
}

// 5 servers: a fault-free run commits hundreds of entries and all five
// servers dump their logs.
func TestFiveNodesClean(t *testing.T) {
	o := sim.Defaults()
	o.Servers = 5
	o.Faults = 0
	out := run(t, 1, o)
	r := out.Report
	t.Logf("%s", r.Summary())
	if !r.OK() || r.OKWrites < 100 || r.OKReads < 100 || r.Dumps != 5 {
		t.Fatalf("5-node no-fault run: %s %v %v", r.Summary(), checker.Texts(r.Violations), r.Warnings)
	}
}

// Calibration with the X1 faults on: the planted nosync bug is still found
// and the control (same faults, no bug) stays clean.
func TestCalibrationNoSyncX1(t *testing.T) {
	o := x1(sim.Defaults())
	o.Faults = 3
	o.Mix = host.FaultMix{PowerLossAll: 1}
	o.MixSpec = "powerall=1"
	o.ExtraArgs = []string{"-precheck"}
	seeds := []uint64{1, 2, 3, 4}
	bug := o
	bug.Bugs = "nosync"
	found := sweep(t, seeds, bug)
	var bad []uint64
	for _, s := range seeds {
		if found[s].Bad() {
			bad = append(bad, s)
		}
	}
	if len(bad) == 0 {
		t.Fatal("planted nosync bug not found with the X1 faults on")
	}
	t.Logf("nosync+X1: %d/%d seeds bad %v; seed %d: %s", len(bad), len(seeds), bad, bad[0], found[bad[0]].Report.Summary())
	ctl := sweep(t, seeds, o)
	for _, s := range seeds {
		if ctl[s].Bad() {
			t.Fatalf("control seed %d (X1 faults, no planted bug) flagged: %v", s, checker.Texts(ctl[s].Report.Violations))
		}
	}
}

// Calibration: a planted "ack before fsync" bug (store skips fsync on log
// appends) is found by a short sweep with whole-cluster power losses, and the
// failing seed replays byte-identically. Control: the same sweep without
// the planted bug reports no violation.
func TestCalibrationNoSync(t *testing.T) {
	o := sim.Defaults()
	o.Faults = 3
	o.Mix = host.FaultMix{PowerLossAll: 1}
	o.MixSpec = "powerall=1"
	o.ExtraArgs = []string{"-precheck"}
	seeds := []uint64{1, 2, 3, 4}
	bug := o
	bug.Bugs = "nosync"
	found := sweep(t, seeds, bug)
	var bad []uint64
	for _, s := range seeds {
		if found[s].Bad() {
			bad = append(bad, s)
		}
	}
	if len(bad) == 0 {
		t.Fatal("planted nosync bug not found")
	}
	t.Logf("nosync: %d/%d seeds bad %v; seed %d: %s", len(bad), len(seeds), bad, bad[0], found[bad[0]].Report.Summary())
	re := run(t, bad[0], bug)
	if !bytes.Equal(re.Result.Trace, found[bad[0]].Result.Trace) || !re.Bad() {
		t.Fatalf("seed %d did not replay byte-identically", bad[0])
	}
	t.Logf("replay: %s (sha256 %s)", ReplayCommand(bad[0], bug, GuestOf(wasm)), re.Result.TraceHash)
	ctl := sweep(t, seeds, o)
	for _, s := range seeds {
		if ctl[s].Bad() {
			t.Fatalf("control seed %d (no planted bug) flagged: %v", s, checker.Texts(ctl[s].Report.Violations))
		}
	}
}

// The known upstream bug (hashicorp/raft #695, async heartbeat bumps the
// term under a running leader loop): seed 1 with the default fault mix makes
// a paused term-3 leader create entries stamped with term 4 that collide
// with the real term-4 leader's entries at the same indexes. With the
// in-flight partition host the collision is at (69, t4) (before it (62-63,
// t4)); seed 1 was layout-sensitive with this host under the strict disk
// model (a -trimpath guest gave another trace, also (69, t4)); under the
// ext4+linux default its plain and -trimpath -buildvcs=false builds hash
// the same (docs/internal/record.md, "Determinism"), so this checks the
// class at term 4, not the index, which has moved with the host. The pre-X1
// client's (131-133, t4) shape (-getput) is clean with
// this host; TestKnownGetPutSeeds keeps the GetPut client under test.
// Stream layout 2 (the fault plan draws from its own streams) moved every
// run that draws a plan: seed 1 no longer violates, and seed 36 was the
// lowest of 1-60 with the class, at term 6 (search job streams3r3-s1).
// Stream layout 3 (the per-operation network coins on their own streams)
// moved every default-network run again: seed 64 is the only seed of 1-80
// with the class, at (207, t5) (search job streams4-c1-search2).
// The 1 ms fsync cost under ext4 and xfs (disk fsProfile.syncCost) moved
// every default run again: no seed of 1-200 shows the class; of 201-1200,
// 415, 421, 422, 1086 and 1183 do (search jobs fsb-search2, fsb-search3).
// Seed 415 has it at (274-275, t6): the paused term-5 leader n2.1 resumes
// after n1.1 has won term 6 and stores its own entries at term 6.
func TestKnown695Seed415(t *testing.T) {
	o := sim.Defaults()
	a := run(t, 415, o)
	b := run(t, 415, o)
	if !bytes.Equal(a.Result.Trace, b.Result.Trace) {
		t.Fatal("seed 415 not deterministic")
	}
	ok := false
	for _, v := range a.Report.Violations {
		ok = ok || (v.Class() == "log matching (stored entries)" && strings.Contains(v.Text(), ", term 6) stored as"))
	}
	if !ok {
		t.Fatalf("seed 415: expected the #695 log-matching violation at term 6, got %s", a.Report.Summary())
	}
	t.Logf("seed 415 sha256=%s\n%s", a.Result.TraceHash, strings.Join(checker.Texts(a.Report.Violations), "\n"))
}

// The pre-X1 client (-getput, puts sent as GET) is a different workload from
// the default one, and nothing else in this package runs it. Seeds 142 and 144
// violate log matching with it (checked at the in-flight partition host with
// the store that fsyncs every directory on open: seed 142 at (167, t5), seed
// 144 at (234-235, t3)). Seed 142 is clean without it, the only such seed of
// 1-300; seed 144 without it hits #695 elsewhere (296-298, t5). So a run that
// ignored GetPut would lose 142's violation and move 144's. The index is not
// pinned, since it moves with the guest's layout. Stream layout 2 moved
// both runs; seeds 135 and 75 now hold the two roles (search of 1-160, job
// streams3r3-s1): 135 violates with -getput and is clean without it, 75
// violates both ways with a different first violation. Stream layout 3
// moved both again: of seeds 1-200 only 152 and 185 violate log matching
// with -getput, and both are clean without it (search job
// streams4-c1-search2). No seed holds the second role now, so both rows
// check the first one. The 1 ms fsync cost (0.2.0) moved 152: with -getput,
// seeds 1-1000 violate log matching on 34, 185, 313, 484 and 566 (5/1000;
// 8/1000 at cost 0: 152, 185, 369, 386, 424, 513, 566, 572), and 34 and
// 185 are the two of 1-200, both clean without it (job fsb3-a). A power loss
// now cancels the dead host's pending dropped-segment retransmits (#1878):
// seed 34's n0 drops a reply to n1 at 7.256 s and loses power at 7.352 s, so
// its two 79B replies no longer reach n1 at 7.464 s and the run no longer
// violates; 185 is unchanged, and of 1-400 only 185 and 313 violate log
// matching with -getput, both clean without it (job f4-scan1).
func TestKnownGetPutSeeds(t *testing.T) {
	for _, seed := range []uint64{185, 313} {
		g := sim.Defaults()
		g.GetPut = true
		a := run(t, seed, g)
		if len(a.Report.Violations) == 0 || !strings.HasPrefix(a.Report.Violations[0].Text(), "log matching: entry (index ") {
			t.Errorf("seed %d with -getput: expected a log-matching violation, got %s", seed, a.Report.Summary())
		}
		p := run(t, seed, sim.Defaults())
		if p.Bad() {
			t.Errorf("seed %d without -getput: expected a clean run, got %s", seed, p.Report.Summary())
		}
		if p.Result.TraceHash == a.Result.TraceHash || (len(p.Report.Violations) > 0 && len(a.Report.Violations) > 0 && p.Report.Violations[0] == a.Report.Violations[0]) {
			t.Errorf("seed %d: the run without -getput gave the -getput run's trace or first violation: %s", seed, p.Report.Summary())
		}
		// The trace header carries sim.Args; replaying from them must
		// restore the GET client (an sim.Args that dropped -getput would
		// replay the clean POST run).
		if re := run(t, seed, parseOpts(t, sim.Args(g))); re.Result.TraceHash != a.Result.TraceHash {
			t.Errorf("seed %d: replay from sim.Args %v gave %s, the -getput run %s", seed, sim.Args(g), re.Result.TraceHash, a.Result.TraceHash)
		}
		t.Logf("seed %d -getput sha256=%s %s", seed, a.Result.TraceHash, a.Report.Summary())
	}
}
