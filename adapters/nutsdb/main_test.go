// Package nutsdbadapter is the mangosim adapter for nutsdb, run unpatched,
// with tests of its checker over kills, power loss and early stops.
package nutsdbadapter

// Scenario tests: build the guest with the stock wasip1 toolchain and run it
// under the host (one nutsdb server, one client node, -servers 1).

import (
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/checker"
	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/mangosim"
	"go.escoza.com/mangosim/raftguest/scenario"
	"go.escoza.com/mangosim/sim"

	"nutsdbadapter/check"
)

var (
	wasm []byte
	// A get's invocation, and a kv.ok that carries no val: a put's ack or a
	// get answered not found (gets filter the second by id).
	getInvRE  = regexp.MustCompile(` \| EV kv\.inv id=(\S+) op=get `)
	noValOKRE = regexp.MustCompile(`(?m) \| EV kv\.ok id=(\S+)$`)
)

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "nutsdb")
	if err != nil {
		panic(err)
	}
	out := filepath.Join(dir, "nutsdb.wasm")
	//lint:ignore SA1019 internal/goenv is not importable from this module's path; since Go 1.19 the go running this test is on the test binary's PATH
	cmd := exec.Command(filepath.Join(runtime.GOROOT(), "bin", "go"), "build", "-trimpath", "-buildvcs=false", "-o", out, "./guest")
	cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm")
	if b, err := cmd.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "building nutsdb guest: %v\n%s", err, b)
		os.Exit(1)
	}
	if wasm, err = os.ReadFile(out); err != nil {
		panic(err)
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

func opts(t *testing.T, faults int, mix string) sim.RaftOptions {
	o := sim.Defaults()
	o.Servers, o.Faults = 1, faults
	// These tests were recorded under the strict disk model, the default
	// before the ext4+linux flip: pin it so their seeds keep their traces.
	o.FS, o.FsyncErr = disk.FSPosix, disk.FsyncErrPosix
	if mix != "" {
		if err := host.ParseMix(mix, &o.Mix); err != nil {
			t.Fatal(err)
		}
		o.MixSpec = mix
		o.Torn, o.TornProfile = true, disk.TornOrdered
	}
	return o
}

func run(t *testing.T, seed uint64, o sim.RaftOptions) (*scenario.Outcome, *check.Report) {
	t.Helper()
	out, err := scenario.Run(wasm, seed, o)
	if err != nil {
		t.Fatal(err)
	}
	return out, check.Check(out.Result.Trace, check.Config{Servers: 1})
}

// readsClean reads a run's two reports as a clean run: the kit's (out) names
// no violation and no inconclusive reason (checker.Report.Inconclusive: a host
// bound, an unreadable line, a vacuous run, a kit warning), and the adapter's
// (r) names no violation and carries no warning. A run inconclusive on either
// side was not fully checked, so it is not a pass; every test that wants a
// clean run reads it through here.
func readsClean(out *scenario.Outcome, r *check.Report) bool {
	return !out.Bad() && len(out.Report.Inconclusive()) == 0 && r.OK() && !r.Inconclusive()
}

// Fault-free: the workload really runs (puts acked, the dump reopen finds them
// all, the client reaches CLIENT DONE) and nothing is flagged.
func TestFaultFreeClean(t *testing.T) {
	out, r := run(t, 1, opts(t, 0, ""))
	if out.Bad() || !r.OK() || len(r.Warnings) != 0 {
		t.Fatalf("fault-free seed 1 not clean: %s / %v", r.Summary(), out.Report.Violations)
	}
	s := r.Stats
	if !s.Done || !s.Dumped || s.Acked == 0 || s.Puts == 0 || s.Effects < s.Acked {
		t.Fatalf("vacuous or incomplete run: %s", r.Summary())
	}
}

// Canary: with -bug nosync (SyncEnable off) power loss loses acked puts, and
// the durability checker says so. It runs under -ext4 so the unbugged build is
// clean on the same seed (the posix model loses acked puts for another reason,
// which would let a canary pass with the bug wired out). The seeds start at 2:
// at stream layout 2, seed 2 is the first that -bug nosync is caught on with
// ack-without-effect only, and seed 1 is caught as kv linearizability (job
// streams3f4-nut-a over seeds 1-60: 23 pass all the checks below).
func TestNosyncCanary(t *testing.T) {
	o := opts(t, 4, "power=3")
	o.Ext4 = true
	o.Bugs = "nosync"
	for seed := uint64(2); seed <= 7; seed++ {
		out, r := run(t, seed, o)
		if r.OK() {
			continue
		}
		clean := o
		clean.Bugs = ""
		if cout, cr := run(t, seed, clean); !readsClean(cout, cr) {
			t.Fatalf("seed %d: unbugged -ext4 run not clean: %s / %v", seed, cr.Summary(), cr.Violations)
		}
		if !out.Bad() {
			t.Fatalf("seed %d: adapter checker flags %v but the scenario does not", seed, r.Classes())
		}
		for _, c := range r.Classes() {
			if c != "ack-without-effect" {
				t.Fatalf("seed %d: unexpected class %q: %v", seed, c, r.Violations)
			}
		}
		return
	}
	t.Fatal("-bug nosync was not caught on seeds 2-7")
}

// TestNosyncCanaryKVLinearizability is the suite's positive control for the
// kit's kv linearizability check on a real nutsdb trace: every other scenario
// test reads clean on v1.2.0, so without it a guest that answers a lost key's
// 404 read as kv.info, or a kit that stops flagging it, passes the package
// and every sweep reads nutsdb as clean (review 4365 on #2002: once
// TestExt4ResidueDropOneAB read clean, that mutant survived the head). With
// -bug nosync under -ext4 with power losses (TestNosyncCanary's options),
// seed 3's power loss loses 658 of its 1041 acked puts and a later read of a
// lost key answers 404: the kit names the run ack-without-effect and kv
// linearizability (history of 1538 ops, k1). Of the 23 seeds of 1-60 that
// -bug nosync makes kv linearizability, seed 3 is the lowest of the eleven
// (3, 14, 17, 18, 23, 29, 31, 37, 39, 46, 53) where that read is the whole
// finding: with the 404 reads reported kv.info the kit names
// ack-without-effect only (job nutsrepin-r2-scan3). On the twelve others
// (7, 8, 12, 15, 22, 28, 33, 34, 40, 47, 52, 59) a stale value keeps it, and
// seed 1, which TestNosyncCanary's comment names at an older layout, is
// ack-without-effect only. Without the bug the same seed reads clean, so the
// violation is the bug's, not the plan's.
func TestNosyncCanaryKVLinearizability(t *testing.T) {
	o := opts(t, 4, "power=3")
	o.Ext4, o.Bugs = true, "nosync"
	const seed, acked, effects = 3, 1041, 383
	out, r := run(t, seed, o)
	if s := r.Stats; !s.Done || !s.Dumped || s.Acked != acked || s.Effects != effects {
		t.Fatalf("seed %d: stats %+v, want a complete run with %d acked puts and %d found after the reopen", seed, s, acked, effects)
	}
	// The shape: a get answers not found (kv.ok with no val).
	gets := map[string]bool{}
	for _, m := range getInvRE.FindAllSubmatch(out.Result.Trace, -1) {
		gets[string(m[1])] = true
	}
	notFound := 0
	for _, m := range noValOKRE.FindAllSubmatch(out.Result.Trace, -1) {
		if gets[string(m[1])] {
			notFound++
		}
	}
	lin := ""
	for _, v := range out.Report.Violations {
		if v.Class() == "kv linearizability" {
			lin = v.Text()
		}
	}
	t.Logf("seed %d: kit classes %v, adapter classes %v", seed, out.Report.Classes(), r.Classes())
	if !out.Bad() || lin == "" || !slices.Contains(out.Report.Classes(), "ack-without-effect") || !slices.Contains(r.Classes(), "ack-without-effect") {
		t.Fatalf("seed %d: kit classes %v, adapter classes %v, want ack-without-effect and kv linearizability: %v", seed, out.Report.Classes(), r.Classes(), out.Report.Violations)
	}
	if notFound == 0 {
		t.Fatalf("seed %d: %s, but no get answers not found in the trace", seed, lin)
	}
	clean := o
	clean.Bugs = ""
	if cout, cr := run(t, seed, clean); !readsClean(cout, cr) {
		t.Fatalf("seed %d: unbugged -ext4 run not clean: %s / %v", seed, cr.Summary(), cout.Report.Violations)
	}
}

// TestNosyncCanaryStaleValue is the suite's positive control for the kit's kv
// linearizability check on a stale value: with -bug nosync under -ext4 with
// power losses (TestNosyncCanary's options), seed 7's power loss leaves an
// acked put's old value readable, and the kit names the run kv linearizability.
// It kills the mutant that reports a found get's value as kv.info instead of
// kv.ok with val (guest get, code == 200): seed 3's finding is a 404 read, so
// only a stale value keeps the violation. Without the bug the same seed reads
// clean, so the violation is the bug's, not the plan's.
func TestNosyncCanaryStaleValue(t *testing.T) {
	o := opts(t, 4, "power=3")
	o.Ext4, o.Bugs = true, "nosync"
	const seed, acked, effects = 7, 908, 339
	out, r := run(t, seed, o)
	if s := r.Stats; !s.Done || !s.Dumped || s.Acked != acked || s.Effects != effects {
		t.Fatalf("seed %d: stats %+v, want a complete run with %d acked puts and %d found after the reopen", seed, s, acked, effects)
	}
	lin := ""
	for _, v := range out.Report.Violations {
		if v.Class() == "kv linearizability" {
			lin = v.Text()
		}
	}
	if !out.Bad() || lin == "" {
		t.Fatalf("seed %d: kit classes %v, want kv linearizability: %v", seed, out.Report.Classes(), out.Report.Violations)
	}
	clean := o
	clean.Bugs = ""
	if cout, cr := run(t, seed, clean); !readsClean(cout, cr) {
		t.Fatalf("seed %d: unbugged -ext4 run not clean: %s / %v", seed, cr.Summary(), cout.Report.Violations)
	}
}

// Kill-only faults (process restarts, no power loss) never lose an acked put on
// the fixed build: the page cache survives a process kill.
func TestKillOnlyClean(t *testing.T) {
	o := opts(t, 4, "kill=3")
	for seed := uint64(1); seed <= 3; seed++ {
		if out, r := run(t, seed, o); !readsClean(out, r) {
			t.Fatalf("seed %d: %s / %v", seed, r.Summary(), r.Violations)
		}
	}
}

// Same seed, same trace hash, with faults on.
func TestReplayDeterministic(t *testing.T) {
	o := opts(t, 4, "kill=3,power=3,slowdisk=1")
	a, _ := run(t, 2, o)
	b, _ := run(t, 2, o)
	if a.Result.TraceHash != b.Result.TraceHash {
		t.Fatalf("trace hashes differ: %s vs %s", a.Result.TraceHash, b.Result.TraceHash)
	}
}

// A power loss under the posix disk model keeps every acked put on seeds 1-3,
// with and without -ext4. On nutsdb a74d70d521f7 the posix run lost acked puts
// on at least one of the three seeds and the -ext4 run was clean (an
// unclassified candidate: the entry lost was never identified). Upstream #705
// (aa76443873a1) fsyncs the data directory when rotation or setActiveFile
// creates a data file, SyncEnable on, so a new file's name no longer depends on
// the disk model: with its a74d70d521f7 expectations the test passes on every
// commit through #704 and fails from #705 on (job nutsrepin-bisect-1207; on
// v1.2.0 "no seed lost an acked put under posix power loss", job
// nutsrepin-get-1207). The name stays: the e2e run's test list (`e2e-tests.txt`) names
// test. Each seed's plan is checked to hold a power loss, so a clean run is not
// a run without one.
func TestPowerLossNeedsDirFsyncAB(t *testing.T) {
	for seed := uint64(1); seed <= 3; seed++ {
		o := opts(t, 4, "power=3")
		plan, err := scenario.PlanFor(seed, o, scenario.GuestOf(wasm))
		if err != nil {
			t.Fatal(err)
		}
		losses := 0
		for _, f := range plan.Faults {
			if f.Kind == "power-loss" {
				losses++
			}
		}
		if losses == 0 {
			t.Fatalf("seed %d draws no power loss: %v", seed, plan.Faults)
		}
		if out, r := run(t, seed, o); !readsClean(out, r) {
			t.Fatalf("seed %d under posix power loss not clean: %s / %v", seed, r.Summary(), r.Violations)
		}
		o.Ext4 = true
		if out, r := run(t, seed, o); !readsClean(out, r) {
			t.Fatalf("seed %d with -ext4 not clean: %s / %v", seed, r.Summary(), r.Violations)
		}
	}
}

// The server does not reopen after a fault, so the dump never runs and
// durability is never observed. That must be one named outcome, a failed dump,
// not one ack-without-effect per acked put: the old harness reported one per
// acked put, an artifact of the dump not running. Seeds 107 and 149 previously
// failed their reopen on an injected EIO and now retry and dump cleanly
// (TestStartupEIORecovers). Here -bug failreopen injects a synthetic non-EIO
// open failure through the guest's fault seam once journal entries exist, so
// after a kill every reopen fails with no injected EIO and stays a violation
// both with and without supervisor restart, never emitting restart-failed-open.
// The run is judged by the scenario's kit (out.Report, what a sweep uses), and
// the guest's harness events are what make it bad there: a guest that does not
// emit them leaves nothing for the kit to flag.
func TestDumpNeverRunsIsOneNamedViolation(t *testing.T) {
	for _, restart := range []bool{false, true} {
		o := opts(t, 4, "kill=3")
		o.Bugs = "failreopen"
		if restart {
			o.RestartOnExit, o.RestartMax = true, 3
		}
		out, r := run(t, 1, o)
		if !out.Bad() {
			t.Fatalf("failreopen (restart=%v): scenario verdict is clean though the dump never ran: %v", restart, out.Report.Violations)
		}
		s := r.Stats
		if !s.DumpFailed || s.Dumped || s.Effects != 0 || s.Acked == 0 {
			t.Fatalf("failreopen (restart=%v): stats %+v, want a failed dump with >0 acked and no nutsdb effects", restart, s)
		}
		kitAcks := 0
		for _, v := range out.Report.Violations {
			if v.Class() == "ack-without-effect" {
				kitAcks++
				if !strings.Contains(v.Text(), "dump-failed") {
					t.Fatalf("failreopen (restart=%v): ack violation is not the dump-failed marker: %s", restart, v.Text())
				}
			}
		}
		if kitAcks != 1 {
			t.Fatalf("failreopen (restart=%v): %d ack-without-effect in the kit verdict, want exactly 1: %v", restart, kitAcks, out.Report.Violations)
		}
		if !slices.Contains(r.Classes(), "harness-incomplete") || !slices.Contains(r.Classes(), "restart failure") {
			t.Fatalf("failreopen (restart=%v): classes %v, want harness-incomplete and restart failure", restart, r.Classes())
		}
		if !slices.Contains(out.Report.Classes(), "store unreadable") || !slices.Contains(r.Classes(), "store unreadable") {
			t.Fatalf("failreopen (restart=%v): kit=%v check=%v, want store unreadable", restart, out.Report.Classes(), r.Classes())
		}
		tr := string(out.Result.Trace)
		if strings.Contains(tr, "id=restart-failed-open") {
			t.Fatalf("failreopen (restart=%v): failed open with no injected EIO emitted restart-failed-open", restart)
		}
		if restart && strings.Count(tr, "  exit 1\n") < 2 {
			t.Fatalf("failreopen (restart=true): expected multiple server exit 1 lines under supervisor restart")
		}
	}
}

// TestStartupEIORecovers pins that a single injected EIO during Open is
// retried inside the guest and recovers cleanly (seed 1 with n0:0=eio, plus
// seeds 107 and 149 whose reopen hit an injected EIO).
func TestStartupEIORecovers(t *testing.T) {
	o1 := opts(t, 0, "")
	if err := host.PickFlag(&o1.Picks)("n0:0=eio"); err != nil {
		t.Fatal(err)
	}
	out1, r1 := run(t, 1, o1)
	if !readsClean(out1, r1) {
		t.Fatalf("seed 1 n0:0=eio not clean: %s / %v / %v", r1.Summary(), r1.Violations, out1.Report.Violations)
	}
	tr1 := string(out1.Result.Trace)
	if !strings.Contains(tr1, "RETRY open try 1") || strings.Contains(tr1, "FATAL") || strings.Contains(tr1, "restart-failed-open") {
		t.Fatalf("seed 1 n0:0=eio did not retry cleanly")
	}

	for _, seed := range []uint64{107, 149} {
		o := opts(t, 4, "kill=3,power=3,slowdisk=1,clock=1")
		o.Ext4, o.EIO = true, 0.0002
		out, r := run(t, seed, o)
		if !readsClean(out, r) {
			t.Fatalf("seed %d not clean: %s / %v / %v", seed, r.Summary(), r.Violations, out.Report.Violations)
		}
		if !strings.Contains(string(out.Result.Trace), "RETRY open try 1") {
			t.Fatalf("seed %d did not hit the open EIO retry", seed)
		}
	}
}

// TestStartupEIOExhausted pins that exhausting openAttempts under injected EIO
// emits restart-failed-open and is judged inconclusive (never a violation and
// never clean), and that enabling host restart-on-exit recovers on n0.1.
func TestStartupEIOExhausted(t *testing.T) {
	pickAll := func(o *sim.RaftOptions) {
		for op := 0; op < 4; op++ {
			if err := host.PickFlag(&o.Picks)(fmt.Sprintf("n0:%d=eio", op)); err != nil {
				t.Fatal(err)
			}
		}
	}

	o := opts(t, 0, "")
	pickAll(&o)
	out, r := run(t, 1, o)
	tr := string(out.Result.Trace)
	if n := strings.Count(tr, "RETRY open try"); n != 3 {
		t.Errorf("%d RETRY lines, want 3 (4 attempts)", n)
	}
	if strings.Count(tr, "| FATAL ") != 1 || strings.Count(tr, "id=restart-failed-open") != 1 {
		t.Errorf("want one FATAL and one restart-failed-open ack")
	}
	if out.Bad() || !r.OK() || !r.Inconclusive() || readsClean(out, r) {
		t.Fatalf("exhausted startup EIO must be inconclusive, got %s / %v / %v", r.Summary(), r.Violations, out.Report.Violations)
	}
	if !strings.Contains(strings.Join(r.Warnings, "\n"), "restart failed under injected EIO: n0.0 exited with status 1") {
		t.Errorf("no inconclusive warning for n0.0: %v", r.Warnings)
	}
	if strings.Contains(tr, "id=no-acked-put") {
		t.Errorf("no-acked-put emitted though the dump never returned")
	}

	or := opts(t, 0, "")
	or.RestartOnExit, or.RestartMax = true, 3
	pickAll(&or)
	outr, rr := run(t, 1, or)
	if outr.Bad() || !rr.OK() || !rr.Inconclusive() {
		t.Fatalf("with host restart: want inconclusive pass (n0.0 warning, dump clean), got %s / %v / %v", rr.Summary(), rr.Violations, outr.Report.Violations)
	}
	if !rr.Stats.Dumped || rr.Stats.Acked == 0 || rr.Stats.Effects < rr.Stats.Acked {
		t.Fatalf("with host restart: store was not served and dumped: %+v", rr.Stats)
	}
}

// Seed 669 under -ext4 with EIO: the full plan and every drop-one plan read
// clean on nutsdb f1e1fe7adff8 (v1.2.0). On a74d70d521f7 its full plan violated
// kv linearizability. With those expectations the test passes on every commit
// through #704 and fails from upstream #705 (aa76443873a1, the data-directory
// fsync at rotation) on (job nutsrepin-bisect-1207), before #708 fsynced
// bucket.Meta itself; on v1.2.0 every plan reads clean, which the test now
// pins. The cause read at layout 1 is in the history below. The name stays:
// the e2e run's test list (`e2e-tests.txt`) names test.
//
// On a74d70d521f7, the plan-pinned causal A/B for the arm E residue under -ext4.
// Seed 669 draws four faults: two power losses (ids 2 and 3), a slow disk
// (id 0) and a clock step (id 1); its full plan violates kv linearizability on
// k1 (1593 ops). It is the lowest of 1-10000 that keeps the A/B (669, 5176,
// 5580, 7988; job f4-scan2) since a power loss cancels the dead host's pending
// dropped-segment retransmits (#1878): seed 539's n0 drops a reply at 11.90 s
// and loses power at 12.09 s, its reply no longer reaches n1 at 12.10 s, and
// the full plan is clean. Before that the seed was 539 (ids 0 and 1 the power
// losses, 2 the slow disk, 3 the clock step). The plans did not move at stream layout 3
// (they draw from their own streams), but the runs did once the network's
// drop coin left the net stream: none of the layout-2 candidates (2622, 2760,
// 3390, 8120, 9485, 9652) keeps the A/B (job streams4-c5a-scan-nut). Of the
// 5238 plans of 1-200000 with exactly these four kinds, 86 keep it with any
// ids (job streams4-c5a-scan-ab2), and 539 was the lowest. At stream layout 2
// the seed was 2622 (ids 0 and 2 the power losses, 1 the slow disk), at
// layout 1 seed 17, with other fault ids. At layout 2 the full plan violated kv
// linearizability on k0 (1311 ops). At layout 1 the cause was read from seed
// 17's trace (not re-read at layout 2): a get after a restart answers 404 for
// an acked key, because bucket.Meta is written with a bare Write and never
// fsynced, so a power loss leaves the bucket manager empty and the index
// build skips every entry (db.go:556). Dropping any one of the three events
// that make the run bad (the two power losses and the slow disk) makes it
// clean; dropping the clock step does not. The plan is replayed as recorded, so
// the only difference in the input is that one event (later scheduling may
// still shift).
func TestExt4ResidueDropOneAB(t *testing.T) {
	const seed = 669
	o := opts(t, 4, "kill=3,power=3,slowdisk=1,clock=1")
	o.Ext4, o.EIO = true, 0.0002
	plan, err := scenario.PlanFor(seed, o, scenario.GuestOf(wasm))
	if err != nil {
		t.Fatal(err)
	}
	drop := func(id int) *host.Plan {
		q := *plan
		q.Faults = nil
		for _, f := range plan.Faults {
			if f.ID != id {
				q.Faults = append(q.Faults, f)
			}
		}
		if id >= 0 && len(q.Faults) != len(plan.Faults)-1 {
			t.Fatalf("plan has no fault %d: %v", id, plan.Faults)
		}
		return &q
	}
	kinds := map[int]string{}
	for _, f := range plan.Faults {
		kinds[f.ID] = f.Kind
	}
	if len(plan.Faults) != 4 || kinds[2] != "power-loss" || kinds[3] != "power-loss" || kinds[0] != "slow-disk" || kinds[1] != "clock-step" {
		t.Fatalf("seed %d no longer draws the pinned plan: %v", seed, plan.Faults)
	}
	try := func(p *host.Plan) (*scenario.Outcome, *check.Report) {
		x := o
		x.Plan = p
		return run(t, seed, x)
	}
	if out, r := try(plan); !readsClean(out, r) {
		t.Fatalf("full plan not clean: %s / %v", r.Summary(), r.Violations)
	} else if s := r.Stats; !s.Dumped || s.Acked == 0 || s.Effects < s.Acked {
		t.Fatalf("full plan is clean but vacuous or incomplete: %s", r.Summary())
	}
	for _, id := range []int{2, 3, 0, 1} {
		if out, r := try(drop(id)); !readsClean(out, r) {
			t.Fatalf("dropping fault %d (%s) leaves the run not clean: %s / %v", id, kinds[id], r.Summary(), r.Violations)
		}
	}
}

// TestDedupAckIsDurable is an end-to-end regression check of the
// dedup-before-power-loss shape, with the options of the no-EIO ext4 sweep.
// On nutsdb v1.2.0 the seed is 2, with c1-167: the lowest seed of the same
// 2000-seed search on these options (job nutsrepin-scan-1207, 2026-12-07:
// 1566 seeds reach the dedup, 1228 have the shape). Seed 9 and c2-104, the
// pin on a74d70d521f7, moved with upstream #705 (aa76443873a1): from that
// commit on this test fails, on v1.2.0 with "seed 9 no longer retries c2-104
// into the dedup before a power loss" (jobs nutsrepin-bisect-1207 and
// nutsrepin-get-1207). The history of the seed on a74d70d521f7 follows.
// Seed 9 is the lowest seed of a 2000-seed search on these options at stream
// layout 3 with an fsync costing 1 ms of virtual time (job f2-scanA, the same
// search as streams4-c5a-scan-nut: a put retried into the dedup, a power loss
// after it, the put not lost, and its kv.ok after the dedup's sync or the
// power loss) that retries a put into the dedup before a power loss and keeps
// it: c2-104's retry reaches the dedup, which syncs, c2-104 is acked after the
// sync, and a later power loss keeps it. Before the cost the seed was 123,
// with c0-33 (job streams4-c5a-scan-nut). At stream layout 2 the seed was 9,
// with c0-33 (job streams3f4-nut-dedup), until the network's drop coin left
// the net stream; at stream layout 1 it was 2, with c0-140. This test's seed
// does not kill the dedup mutant (shown at layout 1
// on seed 2; not re-run at layout 2) (a dedup that answers without its
// fsync; the same search on that mutant also kept c0-140): kills are
// deferred while an fsync is in progress, so the first put's fsync has
// completed before the kill lands and the entry the dedup finds is already
// durable. No seed of that search, or of 2000-seed searches with disk EIOs
// added, separates the head from the mutant. The guest's
// TestDedupSyncsEveryDataFileBeforeAck kills that mutant and pins the order
// (sync, then answer); this test does not.
func TestDedupAckIsDurable(t *testing.T) {
	o := opts(t, 12, "kill=3,power=5,slowdisk=1,clock=1")
	o.FS, o.FsyncErr = disk.FSExt4, disk.FsyncErrLinux
	o.MemMiB, o.RestartOnExit, o.RestartMax = 512, true, 3
	const seed, id = 2, "c1-167" // the lowest seed with the shape on v1.2.0, and the put it retries into the dedup
	out, r := run(t, seed, o)
	t.Logf("trace sha256 %x classes %v", sha256.Sum256(out.Result.Trace), r.Classes())
	for _, v := range r.Violations {
		if strings.Contains(v.Text(), `"`+id+`"`) {
			t.Fatalf("the retried put is still lost: %v", v)
		}
	}
	// Not vacuous: the retry reached the dedup, and a power loss followed it.
	tr := string(out.Result.Trace)
	i := strings.Index(tr, "SERVER dedup "+id+"\n")
	if i < 0 || !strings.Contains(tr[i:], "KILL (power loss)") {
		t.Fatalf("seed %d no longer retries %s into the dedup before a power loss (dedup at %d)", seed, id, i)
	}
	// Order: no kv.ok for the retried put after its dedup unless the dedup's
	// sync finished first, or a power loss came first (the dedup never
	// answered: the ack is the retry's, on the restarted server).
	rest := tr[i:]
	k := strings.Index(rest, mangosim.Format("kv.ok", "id", id)+"\n")
	syn, pl := strings.Index(rest, "SERVER dedup "+id+" synced\n"), strings.Index(rest, "KILL (power loss)")
	t.Logf("after the dedup: synced at %d, power loss at %d, kv.ok at %d", syn, pl, k)
	if k < 0 || !(syn >= 0 && syn < k || syn < 0 && pl >= 0 && pl < k) {
		t.Fatalf("%s's kv.ok at %d is neither after its dedup sync (%d) nor after a power loss (%d)", id, k, syn, pl)
	}
}

// TestDumpReopenTransientEIOWindowRecovers pins Bug 1: /dump reopen calls
// openOnce once per request (no 500ms server-side sleeps under s.mu.Lock()),
// so a 700ms transient EIO window [18.90s, 19.60s] recovers inside the client's
// 900ms dumpWindow at both StopAt=20s and StopAt=21s, while a persistent EIO
// past dumpWindow stays a violation with no detached post-failure EV effects.
func TestDumpReopenTransientEIOWindowRecovers(t *testing.T) {
	for _, stopAt := range []time.Duration{20 * time.Second, 21 * time.Second} {
		t.Run(fmt.Sprintf("transient_stop_%v", stopAt), func(t *testing.T) {
			o := opts(t, 0, "")
			o.StopAt = stopAt
			plan, err := scenario.PlanFor(1, o, scenario.GuestOf(wasm))
			if err != nil {
				t.Fatal(err)
			}
			plan.Faults = []host.FaultEvent{{
				ID:    0,
				At:    host.Dur(18900 * time.Millisecond),
				Dur:   host.Dur(700 * time.Millisecond),
				Kind:  host.FFSShutdown,
				Nodes: []int{0},
			}}
			o.Plan = plan
			out, r := run(t, 1, o)
			if !readsClean(out, r) {
				t.Fatalf("transient /dump EIO (stop=%v) failed: kit=%v check=%s",
					stopAt, checker.Texts(out.Report.Violations), r.Summary())
			}
			if !r.Stats.Dumped || !r.Stats.Done || r.Stats.Acked == 0 || r.Stats.Effects < r.Stats.Acked {
				t.Fatalf("incomplete dump (stop=%v): %+v", stopAt, r.Stats)
			}
			if !strings.Contains(string(out.Result.Trace), "| DUMPERR open /data:") {
				t.Fatalf("precondition: expected at least one DUMPERR open /data: line in trace")
			}
		})
	}
	// Negative controls: persistent EIO (and EIO ending 50ms after dumpWindow
	// expires) must fail with no detached post-dump-failed EV effect scope=nutsdb lines.
	for _, tc := range []struct {
		name string        // subtest name
		dur  time.Duration // FFSShutdown duration; 0 = until run end
	}{
		{"persistent_dump_eio_fails", 0},
		{"late_recovery_after_dump_window_no_detached_effects", 1050 * time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := opts(t, 0, "")
			o.StopAt = 21 * time.Second
			plan, err := scenario.PlanFor(1, o, scenario.GuestOf(wasm))
			if err != nil {
				t.Fatal(err)
			}
			plan.Faults = []host.FaultEvent{{
				ID:    0,
				At:    host.Dur(18900 * time.Millisecond),
				Dur:   host.Dur(tc.dur),
				Kind:  host.FFSShutdown,
				Nodes: []int{0},
			}}
			o.Plan = plan
			out, r := run(t, 1, o)
			if !out.Bad() || r.OK() {
				t.Fatalf("%s: must fail: out.Bad=%v r=%s", tc.name, out.Bad(), r.Summary())
			}
			tr := string(out.Result.Trace)
			if idx := strings.Index(tr, "id=dump-failed"); idx < 0 || strings.Contains(tr[idx:], "EV effect scope=nutsdb") {
				t.Fatalf("%s: detached EV effect scope=nutsdb emitted after dump-failed (idx=%d)", tc.name, idx)
			}
		})
	}
}

// TestSupervisedRestartCutoffMidRetryAtStopIsInconclusive pins Bug 2: under
// -restart-on-exit -restart-max 3 and persistent EIO starting at 14.9s, n0.1
// and n0.2 emit backed restart-failed-open and n0.3 is cut off mid-retryEIO at
// StopAt=20s (exit 137); n0.2 stays final and both kit and check.Check report
// inconclusive with 0 violations.
func TestSupervisedRestartCutoffMidRetryAtStopIsInconclusive(t *testing.T) {
	o := opts(t, 0, "")
	o.RestartOnExit, o.RestartMax = true, 3
	plan, err := scenario.PlanFor(1, o, scenario.GuestOf(wasm))
	if err != nil {
		t.Fatal(err)
	}
	plan.Faults = []host.FaultEvent{
		{
			ID:    0,
			At:    host.Dur(14500 * time.Millisecond),
			Dur:   host.Dur(500 * time.Millisecond),
			Kind:  host.FKill,
			Nodes: []int{0},
		},
		{
			ID:    1,
			At:    host.Dur(14900 * time.Millisecond),
			Dur:   0,
			Kind:  host.FFSShutdown,
			Nodes: []int{0},
		},
	}
	o.Plan = plan
	out, r := run(t, 1, o)
	tr := string(out.Result.Trace)
	if !strings.Contains(tr, "n0.3  | RETRY open try") || !strings.Contains(tr, "n0.3  exit 137") {
		t.Fatalf("precondition: expected n0.3 cut off mid-retryEIO at StopAt")
	}
	if out.Bad() || !r.OK() || !r.Inconclusive() {
		t.Fatalf("supervised cutoff must be inconclusive with 0 violations: kit=%v check=%v warn=%v",
			checker.Texts(out.Report.Violations), checker.Texts(r.Violations), r.Warnings)
	}
}

// TestStartupEIOOpLatAndSlowIOBacksRollback pins Bug 3: nutsdb's post-EIO
// BucketManager Truncate rollback advances virtual time between disk: EIO and
// exit 1 under -oplat > 0 or slow-io; both kit and check.Check must back
// n0.0's restart-failed-open so clean supervised recoveries on n0.1 are
// inconclusive (0 violations), not flagged as unbacked.
func TestStartupEIOOpLatAndSlowIOBacksRollback(t *testing.T) {
	// The 4 startup bucket.Meta write/fsync ops across openAttempts=4 on seed 1.
	picks := []int{7, 10, 12, 16}
	checkRun := func(t *testing.T, label string, o sim.RaftOptions) {
		t.Helper()
		out, r := run(t, 1, o)
		var lastEIO, exitTS string
		for _, ln := range strings.Split(string(out.Result.Trace), "\n") {
			if strings.Contains(ln, " n0.0  ") && strings.Contains(ln, "disk: EIO") {
				lastEIO = strings.Fields(ln)[0]
			}
			if strings.Contains(ln, " n0.0  exit 1") {
				exitTS = strings.Fields(ln)[0]
			}
		}
		if lastEIO == "" || exitTS == "" || lastEIO == exitTS {
			t.Fatalf("%s precondition: want n0.0 disk: EIO (%q) strictly before exit 1 (%q)", label, lastEIO, exitTS)
		}
		if out.Bad() || !r.OK() || !r.Inconclusive() {
			t.Fatalf("%s: want inconclusive pass (0 violations), got kit=%v check=%v warn=%v",
				label, checker.Texts(out.Report.Violations), checker.Texts(r.Violations), r.Warnings)
		}
		if !r.Stats.Dumped || r.Stats.Acked == 0 || r.Stats.Effects < r.Stats.Acked {
			t.Fatalf("%s: n0.1 did not serve and dump cleanly: %+v", label, r.Stats)
		}
	}

	t.Run("OpLat_1ms", func(t *testing.T) {
		o := opts(t, 0, "")
		o.OpLat = time.Millisecond
		o.RestartOnExit, o.RestartMax = true, 3
		for _, p := range picks {
			if err := host.PickFlag(&o.Picks)(fmt.Sprintf("n0:%d=eio", p)); err != nil {
				t.Fatal(err)
			}
		}
		checkRun(t, "OpLat=1ms", o)
	})
	for _, factor := range []int{4, 99} {
		t.Run(fmt.Sprintf("SlowIO_x%d", factor), func(t *testing.T) {
			o := opts(t, 0, "")
			o.RestartOnExit, o.RestartMax = true, 3
			plan, err := scenario.PlanFor(1, o, scenario.GuestOf(wasm))
			if err != nil {
				t.Fatal(err)
			}
			plan.Faults = []host.FaultEvent{{
				ID:     0,
				At:     0,
				Dur:    host.Dur(10 * time.Second),
				Kind:   host.FSlowIO,
				Nodes:  []int{0},
				Factor: factor,
			}}
			for i, p := range picks {
				ev := host.DiskPick{Node: 0, Op: p, Errno: disk.EIO}.Event()
				ev.ID = i + 1
				plan.Faults = append(plan.Faults, ev)
			}
			o.Plan = plan
			checkRun(t, fmt.Sprintf("slow-io x%d", factor), o)
		})
	}
}

// TestDumpFinalTryAtDeadlineMatrix pins the dump retry loop's final try at its
// deadline. The loop's last sleep runs to the deadline (dumpAt+dumpWindow =
// 19.9 s), so on main a server that recovered in that final gap stayed
// dump-failed untried. On seed 1 the failing tries land at 19.092, 19.350,
// 19.613 and 19.876 s (one line per try in each row's log), so the untried gap
// on main is (19.876, 19.9]. The matrix moves the server's recovery time over
// an FFSShutdown window that opens at 18.9 s (disk shut: every /dump reopen
// fails with an injected EIO, one DUMPERR per try) and closes at the recovery
// time, with StopAt at 21 s so the run's stop never cuts the verdict:
//
//	recovery 19.6 s  before the last try (19.876 s): dumped, as on main
//	recovery 19.89 s between the last try and the deadline: dumped (dump-failed on main)
//	recovery 19.9 s  at the deadline: dumped, by the final try (dump-failed on main)
//	recovery 20.0 s  after the deadline: dump-failed, the window is spent
func TestDumpFinalTryAtDeadlineMatrix(t *testing.T) {
	for _, tc := range []struct {
		name     string
		dur      time.Duration // FFSShutdown duration from 18.9 s
		wantDump bool
	}{
		{"recover_before_last_try", 700 * time.Millisecond, true},
		{"recover_between_last_try_and_deadline", 990 * time.Millisecond, true},
		{"recover_at_deadline", 1000 * time.Millisecond, true},
		{"recover_after_deadline", 1100 * time.Millisecond, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := opts(t, 0, "")
			o.StopAt = 21 * time.Second
			plan, err := scenario.PlanFor(1, o, scenario.GuestOf(wasm))
			if err != nil {
				t.Fatal(err)
			}
			plan.Faults = []host.FaultEvent{{
				ID:    0,
				At:    host.Dur(18900 * time.Millisecond),
				Dur:   host.Dur(tc.dur),
				Kind:  host.FFSShutdown,
				Nodes: []int{0},
			}}
			o.Plan = plan
			out, r := run(t, 1, o)
			for _, ln := range strings.Split(string(out.Result.Trace), "\n") {
				if strings.Contains(ln, "CLIENT dump") {
					t.Log(ln) // the tries' timestamps: what the row's gap is measured against
				}
			}
			if tc.wantDump {
				if !readsClean(out, r) {
					t.Fatalf("%s: not clean: kit=%v check=%s", tc.name, checker.Texts(out.Report.Violations), r.Summary())
				}
				if !r.Stats.Dumped || r.Stats.DumpFailed || !r.Stats.Done || r.Stats.Acked == 0 || r.Stats.Effects < r.Stats.Acked {
					t.Fatalf("%s: stats %+v, want a complete dumped run", tc.name, r.Stats)
				}
				return
			}
			if !out.Bad() || r.OK() {
				t.Fatalf("%s: must fail: kit=%v check=%s", tc.name, checker.Texts(out.Report.Violations), r.Summary())
			}
			if !r.Stats.DumpFailed || r.Stats.Dumped {
				t.Fatalf("%s: stats %+v, want a failed dump and no dump", tc.name, r.Stats)
			}
			tr := string(out.Result.Trace)
			if idx := strings.Index(tr, "id=dump-failed"); idx < 0 || strings.Contains(tr[idx:], "EV effect scope=nutsdb") {
				t.Fatalf("%s: detached EV effect scope=nutsdb after dump-failed (idx=%d)", tc.name, idx)
			}
		})
	}
}

// TestDumpWindowStartsAtOverrun pins the deadline's window start: the dump
// window runs from the later of -dump and the moment the dump phase really
// begins (the clients overrun their -client-stop), badger's shape. With
// -dump 5s and -client-stop 18.5s the phase begins at 18.5 s, so the loop
// tries from there (deadline 19.4 s) and the fault-free dump lands; a
// deadline measured from -dump alone would be 5.9 s, before the phase began,
// and the loop would leave the window untried: dump-failed, no CLIENT dump
// line at all. Guest flags reach the guest through ExtraArgs.
func TestDumpWindowStartsAtOverrun(t *testing.T) {
	o := opts(t, 0, "")
	o.StopAt = 21 * time.Second
	o.ExtraArgs = []string{"-dump", "5s", "-client-stop", "18.5s"}
	out, r := run(t, 1, o)
	if !readsClean(out, r) {
		t.Fatalf("overrun run not clean: kit=%v check=%s", checker.Texts(out.Report.Violations), r.Summary())
	}
	if !r.Stats.Dumped || !r.Stats.Done || r.Stats.Acked == 0 {
		t.Fatalf("overrun run vacuous or not dumped: %+v", r.Stats)
	}
	if !strings.Contains(string(out.Result.Trace), "CLIENT dump journal=") {
		t.Fatalf("overrun run: no CLIENT dump line, the loop left the window untried")
	}
}

// TestDumpWindowSpentAtOverrunPastLimit pins the final try's tries>0 guard:
// when the dump phase begins after the deadline (dumpLimit = 19.9 s caps it,
// here the clients stop at 20.5 s), the window is already spent and no final
// try re-opens it: the run is one named dump-failed, not a dump past the
// window (which would erase the lateness and read clean).
func TestDumpWindowSpentAtOverrunPastLimit(t *testing.T) {
	o := opts(t, 0, "")
	o.StopAt = 22 * time.Second
	o.ExtraArgs = []string{"-dump", "5s", "-client-stop", "20.5s"}
	out, r := run(t, 1, o)
	if !out.Bad() || r.OK() {
		t.Fatalf("spent-window run must fail: kit=%v check=%s", checker.Texts(out.Report.Violations), r.Summary())
	}
	if !r.Stats.DumpFailed || r.Stats.Dumped {
		t.Fatalf("spent-window run: stats %+v, want a failed dump and no dump", r.Stats)
	}
	if n := strings.Count(string(out.Result.Trace), "CLIENT dump retry"); n != 0 {
		t.Fatalf("spent-window run: %d dump retry lines, want 0 (no try re-opens a spent window)", n)
	}
}

// TestFailreopenReportsStoreUnreadable pins Bug 4: -bug failreopen (through
// openOnce's buckets fault seam) prefixes "open /data: " on FATAL so
// checker.storeUnreadable reports "store unreadable" alongside
// "ack-without-effect" in both kit and check.Check.
func TestFailreopenReportsStoreUnreadable(t *testing.T) {
	o := opts(t, 4, "kill=3")
	o.Bugs = "failreopen"
	o.RestartOnExit, o.RestartMax = true, 3
	out, r := run(t, 1, o)
	if !strings.Contains(string(out.Result.Trace), "| FATAL open /data: planted failreopen:") {
		t.Fatalf("missing '| FATAL open /data: planted failreopen:' in trace")
	}
	if !slices.Contains(out.Report.Classes(), "store unreadable") {
		t.Fatalf("kit classes %v missing 'store unreadable'", out.Report.Classes())
	}
	if !slices.Contains(r.Classes(), "store unreadable") {
		t.Fatalf("check classes %v missing 'store unreadable'", r.Classes())
	}
}

// TestFailreopenAfterStartupEIOIsBad: -bug failreopen fails n0.1's open for a
// non-EIO reason 87 ms after an injected startup EIO the open got past (the
// FS shutdown at 2.52 s). The restart backing window must not excuse it: the
// FATAL names no injected errno (checker legs.errnoAt), so the sweep verdict
// (Outcome.Bad) keeps the dump-failed violation and the store unreadable line.
func TestFailreopenAfterStartupEIOIsBad(t *testing.T) {
	o := opts(t, 0, "")
	o.Bugs = "failreopen"
	o.FsyncLat = 40 * time.Millisecond
	o.OpLat = 4 * time.Millisecond
	o.RestartOnExit = false
	plan, err := scenario.PlanFor(1, o, scenario.GuestOf(wasm))
	if err != nil {
		t.Fatal(err)
	}
	plan.Faults = []host.FaultEvent{
		{ID: 0, At: host.Dur(2020 * time.Millisecond), Dur: host.Dur(500 * time.Millisecond), Kind: host.FKill, Nodes: []int{0}},
		{ID: 1, At: host.Dur(2520 * time.Millisecond), Dur: host.Dur(1 * time.Millisecond), Kind: host.FFSShutdown, Nodes: []int{0}},
	}
	o.Plan = plan
	out, _ := run(t, 1, o)
	tr := string(out.Result.Trace)
	// vacuity guard: the planted non-EIO failure fired after an injected EIO
	// of the same incarnation, and the guest did not name it restart-failed
	var eioAt, fatalAt string
	for _, ln := range strings.Split(tr, "\n") {
		if strings.Contains(ln, " n0.1  disk: EIO") && eioAt == "" {
			eioAt = strings.Fields(ln)[0]
		}
		if strings.Contains(ln, " n0.1  | FATAL open /data: planted failreopen:") {
			fatalAt = strings.Fields(ln)[0]
		}
	}
	if eioAt == "" || fatalAt == "" || eioAt >= fatalAt || strings.Contains(tr, "id=restart-failed-open") {
		t.Fatalf("precondition: not the failreopen-after-EIO shape (n0.1 EIO at %q, FATAL at %q)", eioAt, fatalAt)
	}
	got := checker.Texts(out.Report.Violations)
	hasPre := func(p string) bool {
		return slices.ContainsFunc(got, func(s string) bool { return strings.HasPrefix(s, p) })
	}
	if !out.Bad() || !hasPre(`ack-without-effect: "dump-failed"`) || !hasPre("store unreadable: n0.1 ") {
		t.Fatalf("want Bad with the dump-failed violation and store unreadable for n0.1, got bad=%v viol=%q warn=%q", out.Bad(), got, out.Report.Warnings)
	}
}

// TestDumpWindowNotCappedBelowItsStart pins the deadline cap's floor: the cap
// (dumpLimit = 19.9 s) exists for the overrun case, where the window starts at
// the clients' late stop, and never cuts a window that -dump itself schedules
// past it — the phase cannot begin before -dump, so capping below
// dumpAt+dumpWindow would end the window before it begins: tries == 0, and a
// fault-free run is named dump-failed. Rows:
//   - late_dump_past_cap: -dump 25s with the clients stopping at 24 s (the run
//     runs to 30 s). The phase starts at 25 s and the window runs to 25.9 s,
//     so the fault-free dump lands; a 19.9 s deadline would be spent before
//     the phase began (dump-failed, no try at all).
//   - late_dump_between_19s_and_cap: -dump 19.5s with the fs down
//     19.4-19.95 s. The window must run to 20.4 s so the tries reach past the
//     fs's return; the 19.9 s cap would shrink it below dumpWindow and the
//     final try at 19.9 s would land while the fs is still down.
func TestDumpWindowNotCappedBelowItsStart(t *testing.T) {
	for _, tc := range []struct {
		name      string
		extra     []string
		stopAt    time.Duration
		fsDownAt  time.Duration // FFSShutdown on n0 from here; 0 = fault-free
		fsDownDur time.Duration
	}{
		{"late_dump_past_cap", []string{"-dump", "25s", "-client-stop", "24s"}, 30 * time.Second, 0, 0},
		{"late_dump_between_19s_and_cap", []string{"-dump", "19.5s"}, 21 * time.Second, 19400 * time.Millisecond, 550 * time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := opts(t, 0, "")
			o.StopAt = tc.stopAt
			o.ExtraArgs = tc.extra
			plan, err := scenario.PlanFor(1, o, scenario.GuestOf(wasm))
			if err != nil {
				t.Fatal(err)
			}
			if tc.fsDownAt != 0 {
				plan.Faults = []host.FaultEvent{{
					ID: 0, At: host.Dur(tc.fsDownAt), Dur: host.Dur(tc.fsDownDur),
					Kind: host.FFSShutdown, Nodes: []int{0},
				}}
			}
			o.Plan = plan
			out, r := run(t, 1, o)
			if !readsClean(out, r) {
				t.Fatalf("%s: not clean: kit=%v check=%s", tc.name, checker.Texts(out.Report.Violations), r.Summary())
			}
			if !r.Stats.Dumped || r.Stats.DumpFailed || !r.Stats.Done || r.Stats.Acked == 0 || r.Stats.Effects < r.Stats.Acked {
				t.Fatalf("%s: stats %+v, want a complete dumped run", tc.name, r.Stats)
			}
		})
	}
}

// TestDumpFinalTryAfterSingleInLoopTry pins the final try's tries>0 guard at
// its one-try boundary: a single in-loop try earns the final try. With
// -dump 5s and -client-stop 19.7s the dump phase begins when the workload's
// last call drains (19.862 s on seed 1), the fs of n0 is down 19.0-19.88 s,
// so the loop's one try fails and its last sleep runs to the 19.9 s deadline;
// the final try there (19.915 s) lands after the fs is back and dumps. A
// guard of tries>1 would skip it and name a dump-failed on a server that
// answered.
func TestDumpFinalTryAfterSingleInLoopTry(t *testing.T) {
	o := opts(t, 0, "")
	o.StopAt = 21 * time.Second
	o.ExtraArgs = []string{"-dump", "5s", "-client-stop", "19.7s"}
	plan, err := scenario.PlanFor(1, o, scenario.GuestOf(wasm))
	if err != nil {
		t.Fatal(err)
	}
	plan.Faults = []host.FaultEvent{{
		ID: 0, At: host.Dur(19 * time.Second), Dur: host.Dur(880 * time.Millisecond),
		Kind: host.FFSShutdown, Nodes: []int{0},
	}}
	o.Plan = plan
	out, r := run(t, 1, o)
	for _, ln := range strings.Split(string(out.Result.Trace), "\n") {
		if strings.Contains(ln, "CLIENT dump") {
			t.Log(ln) // the tries' timestamps: what the row's gap is measured against
		}
	}
	if !readsClean(out, r) {
		t.Fatalf("not clean: kit=%v check=%s", checker.Texts(out.Report.Violations), r.Summary())
	}
	if !r.Stats.Dumped || r.Stats.DumpFailed || !r.Stats.Done || r.Stats.Acked == 0 {
		t.Fatalf("stats %+v, want a complete dumped run", r.Stats)
	}
	tr := string(out.Result.Trace)
	if n := strings.Count(tr, "CLIENT dump retry"); n != 1 {
		t.Fatalf("%d in-loop dump tries, want exactly 1 (one try earns the final try)", n)
	}
	if !strings.Contains(tr, "CLIENT dump journal=") {
		t.Fatalf("no CLIENT dump line: the final try did not land")
	}
}

// TestDumpFinalTryBudgetBoundsTheOutcome pins the final try's budget: it is
// dumpFinalTry (100 ms), not opTimeout, so a final try that hangs still names
// the outcome inside the run. With n0 paused 18.9-20.9 s the dump window (to
// the 19.9 s deadline) spends its one in-loop try hanging, and the final try
// hangs too: with the 100 ms budget it fails at 20.0 s and the run is one
// named dump-failed; with opTimeout it would hang to ~21.4 s, past the 20.5 s
// stop, and the verdict would stay an open dump-undecided.
func TestDumpFinalTryBudgetBoundsTheOutcome(t *testing.T) {
	o := opts(t, 0, "")
	o.StopAt = 20500 * time.Millisecond
	plan, err := scenario.PlanFor(1, o, scenario.GuestOf(wasm))
	if err != nil {
		t.Fatal(err)
	}
	plan.Faults = []host.FaultEvent{{
		ID: 0, At: host.Dur(18900 * time.Millisecond), Dur: host.Dur(2 * time.Second),
		Kind: host.FPause, Nodes: []int{0},
	}}
	o.Plan = plan
	out, r := run(t, 1, o)
	if !out.Bad() || r.OK() {
		t.Fatalf("hung dump must fail: kit=%v check=%s", checker.Texts(out.Report.Violations), r.Summary())
	}
	if !r.Stats.DumpFailed || r.Stats.Dumped {
		t.Fatalf("stats %+v, want a failed dump and no dump", r.Stats)
	}
}

// TestDumpWindowSpentAtCapBoundary pins the cap's value at its boundary: with
// -client-stop 19.7s the dump phase begins at the overrun (~19.86 s, inside
// the 19.9 s cap) and the fs of n0 comes back at 19.95 s — inside
// (cap, cap+100ms], the band the cap exists to keep the outcome out of: a
// deadline of 19.9 s spends its tries before 19.95 s and names dump-failed
// inside the run's default 20 s stop (the FAILED line's virtual time is
// pinned below to [19.7, 20.0)); a cap of 20 s puts the deadline past the
// fs's return, the loop's next try or the final try lands the dump there, and
// the outcome moves past the boundary.
func TestDumpWindowSpentAtCapBoundary(t *testing.T) {
	o := opts(t, 0, "")
	o.StopAt = 20500 * time.Millisecond // room past the 20 s stop; the pin below holds the outcome to <20 s
	o.ExtraArgs = []string{"-dump", "5s", "-client-stop", "19.7s"}
	plan, err := scenario.PlanFor(1, o, scenario.GuestOf(wasm))
	if err != nil {
		t.Fatal(err)
	}
	plan.Faults = []host.FaultEvent{{
		ID: 0, At: host.Dur(19 * time.Second), Dur: host.Dur(950 * time.Millisecond),
		Kind: host.FFSShutdown, Nodes: []int{0},
	}}
	o.Plan = plan
	out, r := run(t, 1, o)
	for _, ln := range strings.Split(string(out.Result.Trace), "\n") {
		if strings.Contains(ln, "CLIENT dump") {
			t.Log(ln) // the tries' timestamps: what the row's boundary is measured against
		}
	}
	if !out.Bad() || r.OK() {
		t.Fatalf("spent window must fail: kit=%v check=%s", checker.Texts(out.Report.Violations), r.Summary())
	}
	if !r.Stats.DumpFailed || r.Stats.Dumped {
		t.Fatalf("stats %+v, want a failed dump and no dump", r.Stats)
	}
	var failedAt float64
	for _, ln := range strings.Split(string(out.Result.Trace), "\n") {
		if !strings.Contains(ln, "CLIENT dump FAILED") {
			continue
		}
		f, err := strconv.ParseFloat(strings.Fields(ln)[0], 64)
		if err != nil {
			t.Fatalf("CLIENT dump FAILED line %q: %v", ln, err)
		}
		failedAt = f
	}
	if failedAt < 19.7 || failedAt >= 20.0 {
		t.Fatalf("dump FAILED at %.3f s, want the outcome named in [19.7, 20.0): after the overrun began the phase and inside the run's default 20 s stop", failedAt)
	}
}
