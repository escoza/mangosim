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
	"strings"
	"testing"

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
	if !out.Bad() || lin == "" || !slices.Contains(r.Classes(), "ack-without-effect") {
		t.Fatalf("seed %d: kit classes %v, want ack-without-effect and kv linearizability: %v", seed, r.Classes(), out.Report.Violations)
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

// On nutsdb v1.2.0 the two lowest seeds of 1-700 that pass these checks are
// 107 and 149 (job nutsrepin-scan-1207, 2026-12-07), both with the reopen
// failing on an injected EIO. Seeds 200 and 255, pinned before, reopen and
// dump on v1.2.0. A reopen that stopped on the crc error no longer exists
// since upstream #704 (fcd347e9100f) recovers a torn CRC tail in the active
// data file: with seed 200 pinned, this test fails from that commit on (job
// nutsrepin-bisect-1207). The history of the seeds on a74d70d521f7 follows.
//
// The server does not reopen after a power loss, so the dump never runs and
// durability is never observed. That must be one named outcome, a failed dump,
// not one ack-without-effect per acked put: the old harness reported one per
// acked put, an artifact of the dump not running. The finding was F2b (seeds 27
// and 195 under arm E at stream layout 1, a torn tail and "buildIndexes error:
// crc error" on every restart). At stream layout 2 the seeds were 74 and 230,
// whose reopen failed on an injected EIO (job streams3f4-nut-a). The network's
// drop coin left the net stream at stream layout 3, which moved the runs;
// seeds 114 and 200 are the two lowest of 1-700 that pass these checks (job
// streams4-c5a-scan-nut). Seed 114's reopen failed on an injected EIO until
// a power loss cancelled the dead host's pending dropped-segment retransmits
// (#1878: n0 drops a reply at 6.78 s and loses power at 6.89 s, its reply no
// longer reaches n1, and the run reopens and dumps). Seeds 200, 255, 290, 308
// and 323 of 1-700 now pass these checks (job f4-scan1): 200's reopen fails on
// the crc error (n0.3's "FATAL open /data: db.buildIndexes error: crc error"
// at 12.10 s), 255's on an injected EIO (n0.3's "FATAL open /data:
// db.buildIndexes error: read /data/0.dat: I/O error" at 13.88 s), so both
// reopen failures are covered.
// The run is judged by the scenario's kit (out.Report, what a sweep uses), and
// the guest's harness events are what make it bad there: a guest that does not
// emit them leaves nothing for the kit to flag.
func TestDumpNeverRunsIsOneNamedViolation(t *testing.T) {
	for _, tc := range []struct {
		seed  uint64
		acked int
	}{{107, 819}, {149, 714}} {
		o := opts(t, 4, "kill=3,power=3,slowdisk=1,clock=1")
		o.Ext4, o.EIO = true, 0.0002
		out, r := run(t, tc.seed, o)
		if !out.Bad() {
			t.Fatalf("seed %d: scenario verdict is clean though the dump never ran: %v", tc.seed, out.Report.Violations)
		}
		s := r.Stats
		if !s.DumpFailed || s.Dumped || s.Effects != 0 || s.Acked != tc.acked {
			t.Fatalf("seed %d: stats %+v, want a failed dump with %d acked and no nutsdb effects", tc.seed, s, tc.acked)
		}
		kitAcks := 0
		for _, v := range out.Report.Violations {
			if v.Class() == "ack-without-effect" {
				kitAcks++
				if !strings.Contains(v.Text(), "dump-failed") {
					t.Fatalf("seed %d: ack violation is not the dump-failed marker: %s", tc.seed, v.Text())
				}
			}
		}
		if kitAcks != 1 {
			t.Fatalf("seed %d: %d ack-without-effect in the kit verdict, want exactly 1: %v", tc.seed, kitAcks, out.Report.Violations)
		}
		if !slices.Contains(r.Classes(), "harness-incomplete") || !slices.Contains(r.Classes(), "restart failure") {
			t.Fatalf("seed %d: classes %v, want harness-incomplete and restart failure", tc.seed, r.Classes())
		}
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
