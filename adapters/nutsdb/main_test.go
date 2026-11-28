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

var wasm []byte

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
// which would let a canary pass with the bug wired out).
func TestNosyncCanary(t *testing.T) {
	o := opts(t, 4, "power=3")
	o.Ext4 = true
	o.Bugs = "nosync"
	for seed := uint64(1); seed <= 6; seed++ {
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
	t.Fatal("-bug nosync was not caught on seeds 1-6")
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

// Candidate (strict model, not an upstream bug claim): on the fixed build a
// power loss under the posix disk model loses acked puts, and the same seeds
// are clean when file fsync also commits directory ops (-ext4). This shows the
// loss depends on the disk model; it does not identify which entry is lost, so
// the mechanism is unclassified.
func TestPowerLossNeedsDirFsyncAB(t *testing.T) {
	bad := 0
	for seed := uint64(1); seed <= 3; seed++ {
		o := opts(t, 4, "power=3")
		out, r := run(t, seed, o)
		if !r.OK() {
			bad++
			if r.Classes()[0] != "ack-without-effect" || !out.Bad() {
				t.Fatalf("seed %d: unexpected %v", seed, r.Violations)
			}
		}
		o.Ext4 = true
		if out, r := run(t, seed, o); !readsClean(out, r) {
			t.Fatalf("seed %d with -ext4 not clean: %s / %v", seed, r.Summary(), r.Violations)
		}
	}
	if bad == 0 {
		t.Fatal("no seed lost an acked put under posix power loss")
	}
}

// The server does not reopen after a power loss with a torn tail (F2b: seeds 27
// and 195 under arm E, "buildIndexes error: crc error" on every restart), so the
// dump never runs and durability is never observed. That must be one named
// outcome, a failed dump, not one ack-without-effect per acked put: the old
// harness reported 672 and 79, which was an artifact of the dump not running.
// The run is judged by the scenario's kit (out.Report, what a sweep uses), and
// the guest's harness events are what make it bad there: a guest that does not
// emit them leaves nothing for the kit to flag.
func TestDumpNeverRunsIsOneNamedViolation(t *testing.T) {
	for _, tc := range []struct {
		seed  uint64
		acked int
	}{{27, 672}, {195, 79}} {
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

// Plan-pinned causal A/B for the arm E residue under -ext4.
// Seed 17 draws four faults: power loss (id 3, 3.9 s), clock step (id 0), slow
// disk (id 2) and a second power loss (id 1, 10.9 s). The full plan violates kv
// linearizability: a get after a restart answers 404 for an acked key, because
// bucket.Meta is written with a bare Write and never fsynced, so a power loss
// leaves the bucket manager empty and the index build skips every entry
// (db.go:556). Dropping any one of the three events that make the run bad
// (ids 3, 2, 1) makes it clean; dropping the clock step (id 0) does not. The
// plan is replayed as recorded, so the only difference in the input is that
// one event (later scheduling may still shift).
func TestExt4ResidueDropOneAB(t *testing.T) {
	o := opts(t, 4, "kill=3,power=3,slowdisk=1,clock=1")
	o.Ext4, o.EIO = true, 0.0002
	plan, err := scenario.PlanFor(17, o, scenario.GuestOf(wasm))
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
	if len(plan.Faults) != 4 || kinds[3] != "power-loss" || kinds[1] != "power-loss" || kinds[2] != "slow-disk" || kinds[0] != "clock-step" {
		t.Fatalf("seed 17 no longer draws the pinned plan: %v", plan.Faults)
	}
	try := func(p *host.Plan) (*scenario.Outcome, *check.Report) {
		x := o
		x.Plan = p
		return run(t, 17, x)
	}
	if out, r := try(plan); !out.Bad() || r.OK() {
		t.Fatalf("full plan is clean, want the kv linearizability violation: %s", r.Summary())
	} else if cl := r.Classes(); len(cl) != 1 || cl[0] != "kv linearizability" {
		t.Fatalf("full plan classes %v, want [kv linearizability]: %v", cl, r.Violations)
	}
	for _, id := range []int{3, 2, 1} {
		if out, r := try(drop(id)); !readsClean(out, r) {
			t.Fatalf("dropping fault %d (%s) leaves the run not clean: %s / %v", id, kinds[id], r.Summary(), r.Violations)
		}
	}
	if out, r := try(drop(0)); !out.Bad() || r.OK() {
		t.Fatalf("dropping the clock step cleans the run; it should not matter: %s", r.Summary())
	}
}

// TestDedupAckIsDurable is an end-to-end regression check of the
// dedup-before-power-loss shape, with the options of the no-EIO ext4 sweep.
// Seed 2 is the lowest seed of a 2000-seed search on these options that
// retries a put into the dedup before a power loss: c0-140's put is invoked at
// 7.170 s, n0.1 is killed at 7.355 s during an fsync and the kill waits for
// it (7.375 s), the restarted server n0.2 takes the client's retry into the
// dedup at 7.574 s and syncs at 7.627 s, c0-140 is acked at 7.635 s, and the
// power loss at 9.902 s keeps it. (The seed's one violation is on another id.)
// This seed does not kill the dedup mutant (a dedup that answers without its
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
	out, r := run(t, 2, o)
	t.Logf("trace sha256 %x classes %v", sha256.Sum256(out.Result.Trace), r.Classes())
	for _, v := range r.Violations {
		if strings.Contains(v.Text(), `"c0-140"`) {
			t.Fatalf("the retried put is still lost: %v", v)
		}
	}
	// Not vacuous: the retry reached the dedup, and a power loss followed it.
	tr := string(out.Result.Trace)
	i := strings.Index(tr, "SERVER dedup c0-140\n")
	if i < 0 || !strings.Contains(tr[i:], "KILL (power loss)") {
		t.Fatalf("seed 2 no longer retries c0-140 into the dedup before a power loss (dedup at %d)", i)
	}
	// Order: no kv.ok for c0-140 after its dedup unless the dedup's sync
	// finished first, or a power loss came first (the dedup never answered:
	// the ack is the retry's, on the restarted server).
	rest := tr[i:]
	k := strings.Index(rest, mangosim.Format("kv.ok", "id", "c0-140")+"\n")
	syn, pl := strings.Index(rest, "SERVER dedup c0-140 synced\n"), strings.Index(rest, "KILL (power loss)")
	t.Logf("after the dedup: synced at %d, power loss at %d, kv.ok at %d", syn, pl, k)
	if k < 0 || !(syn >= 0 && syn < k || syn < 0 && pl >= 0 && pl < k) {
		t.Fatalf("c0-140's kv.ok at %d is neither after its dedup sync (%d) nor after a power loss (%d)", k, syn, pl)
	}
}
