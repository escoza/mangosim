package host

import (
	"bytes"
	"context"
	"fmt"
	"regexp"
	"testing"
	"time"

	"go.escoza.com/mangosim/disk"
)

// crashLine is the host's "disk crash:" trace text: one line per disk crash.
const crashLine = "disk crash:"

// checkDiskCrashes asserts Result.DiskCrashes three ways: it is want, it is
// the number of "disk crash:" lines in Trace, and it is the disks' own
// count of their crashes (disk.FS.Stats.Crashes, summed over the nodes).
// has and hasNot are lines the trace must and must not hold: the KILL line
// names the path that ran.
func checkDiskCrashes(t *testing.T, r *Result, want int, has, hasNot []string) {
	t.Helper()
	lines := bytes.Count(r.Trace, []byte(crashLine))
	disks := 0
	for _, d := range r.Disks {
		disks += d.Stats.Crashes
	}
	if r.DiskCrashes != want {
		t.Errorf("DiskCrashes = %d, want %d\n%s", r.DiskCrashes, want, r.Trace)
	}
	if r.DiskCrashes != lines {
		t.Errorf("DiskCrashes = %d, but the trace holds %d %q lines\n%s", r.DiskCrashes, lines, crashLine, r.Trace)
	}
	if r.DiskCrashes != disks {
		t.Errorf("DiskCrashes = %d, but the disks count %d crashes\n%s", r.DiskCrashes, disks, r.Trace)
	}
	for _, w := range has {
		if !bytes.Contains(r.Trace, []byte(w)) {
			t.Errorf("trace lacks %q:\n%s", w, r.Trace)
		}
	}
	for _, w := range hasNot {
		if bytes.Contains(r.Trace, []byte(w)) {
			t.Errorf("trace holds %q, want it absent:\n%s", w, r.Trace)
		}
	}
}

// TestResultDiskCrashes: Result.DiskCrashes counts what the trace records;
// every row checks it three ways (checkDiskCrashes). Sim.kill traces a
// crash from two places, and each has a row: a power loss of a live
// process (the crash runs after the teardown) and of a process that is
// already down (the disk crashes alone). The two-crash rows take both
// places in one run, and two nodes, so a counter that skips or doubles
// either place, or counts only the first crash, fails. One row crashes
// under a non-default disk mode, a torn crash with the ordered profile on
// ext4, whose crash line names both. The crash-less rows pin 0: no fault,
// a plain kill, which keeps the page cache, and a plain kill whose process
// is still down at the stop (a down process alone is no crash).
func TestResultDiskCrashes(t *testing.T) {
	wasm := buildWasm(t, "../mangosim/mmap/probeguest")
	live := func(power bool) Kill {
		return Kill{Node: 0, At: 500 * time.Millisecond, RestartAt: 600 * time.Millisecond, PowerLoss: power}
	}
	for _, tc := range []struct {
		name   string
		nodes  int
		mode   disk.Mode
		kills  []Kill
		stop   time.Duration
		want   int      // DiskCrashes: 0 = no power loss reached a disk
		has    []string // lines the trace must hold
		hasNot []string // text the trace must not hold
	}{
		{"no fault", 1, disk.Mode{}, nil, 900 * time.Millisecond,
			0, nil, []string{"KILL", "disk crash:"}},
		{"plain kill", 1, disk.Mode{}, []Kill{live(false)}, 900 * time.Millisecond,
			0, []string{" KILL\n"}, []string{"power loss", "disk crash:"}},
		{"plain kill, process down at the stop", 1, disk.Mode{}, []Kill{{Node: 0, At: 500 * time.Millisecond}}, 900 * time.Millisecond,
			0, []string{" KILL\n"}, []string{"power loss", "disk crash:"}},
		{"power loss, live process", 1, disk.Mode{}, []Kill{live(true)}, 900 * time.Millisecond,
			1, []string{"KILL (power loss)\n", "disk crash:"}, []string{"process down"}},
		{"power loss, process down", 1, disk.Mode{}, []Kill{
			{Node: 0, At: 500 * time.Millisecond, RestartAt: 2 * time.Second}, // the process dies
			{Node: 0, At: 800 * time.Millisecond, PowerLoss: true},            // lands while it is down
		}, 2500 * time.Millisecond,
			1, []string{"KILL (power loss, process down)\n", "disk crash:"}, []string{"KILL (power loss)\n"}},
		{"power loss, live then down", 1, disk.Mode{}, []Kill{
			live(true),
			// The restart reads the file back and exits at once, so this one
			// lands on a process that is already down.
			{Node: 0, At: 1000 * time.Millisecond, PowerLoss: true},
		}, 1100 * time.Millisecond,
			2, []string{"KILL (power loss)\n", "KILL (power loss, process down)\n"}, nil},
		{"power loss, two nodes", 2, disk.Mode{}, []Kill{
			{Node: 0, At: 500 * time.Millisecond, RestartAt: 600 * time.Millisecond, PowerLoss: true},
			{Node: 1, At: 700 * time.Millisecond, RestartAt: 800 * time.Millisecond, PowerLoss: true},
		}, 900 * time.Millisecond,
			2, []string{"n0.0  disk crash:", "n1.0  disk crash:"}, nil},
		{"torn crash, ordered profile on ext4", 1, disk.Mode{Torn: true, TornProfile: disk.TornOrdered, FS: disk.FSExt4, FsyncErr: disk.FsyncErrLinux},
			[]Kill{live(true)}, 900 * time.Millisecond,
			1, []string{"KILL (power loss)\n", " disk crash: sectors kept ", " profile=ordered fs=ext4\n"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, err := Run(wasm, Config{RunSpec: RunSpec{
				Seed:   7,
				Nodes:  tc.nodes,
				StopAt: tc.stop,
				Net:    DefaultNet(),
				Disk:   tc.mode,
				Kills:  tc.kills,
				Args:   func(int) []string { return []string{"-case", "durable"} },
			}})
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Contains(r.Trace, []byte("| FAIL")) || bytes.Contains(r.Trace, []byte("| ERR")) {
				t.Fatalf("guest failure:\n%s", r.Trace)
			}
			checkDiskCrashes(t, r, tc.want, tc.has, tc.hasNot)
		})
	}
}

// wmResult is wmRun returning the Result.
func wmResult(t *testing.T, c Config) *Result {
	t.Helper()
	r, err := Run(walMarkerWasm(t), c)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(r.Trace, []byte("| ERR ")) {
		t.Fatalf("guest error\n%s", r.Trace)
	}
	return r
}

// lossAt and killAt are the plan's power-loss and plain-kill events on node
// 0 at at, the node back d later (0: it stays down).
func lossAt(at, d time.Duration) FaultEvent {
	return FaultEvent{At: Dur(at), Kind: FPowerLoss, Nodes: []int{0}, Dur: Dur(d)}
}

func killAt(at, d time.Duration) FaultEvent {
	return FaultEvent{At: Dur(at), Kind: FKill, Nodes: []int{0}, Dur: Dur(d)}
}

// pickApplied is a crash that applied a cross-file pick: the "CROSS-FILE
// ...: keep" line is the line before the node's "disk crash:" line.
var pickApplied = regexp.MustCompile(`CROSS-FILE "data/a","data/marker-[0-9]+": keep [0-9]+->[0-9]+, b data [a-z ]+\n[^\n]* n0\.0 +disk crash:`)

// TestResultDiskCrashesCrossFile: a crash that applies a cross-file pick
// counts like any other, on both paths. The pick is armed by an FCrossFile
// plan event (with unsynced data to resolve) and applied by the power loss
// that follows, as in TestCrossFileDeadNodePowerLoss: the walmarker guest
// under torn crashes, seed 3.
func TestResultDiskCrashesCrossFile(t *testing.T) {
	walMarkerWasm(t) // build before the deadline starts (a once-only build)
	pick := FaultEvent{At: Dur(1200 * time.Millisecond), Kind: FCrossFile, Nodes: []int{0}}
	loss := lossAt(1500*time.Millisecond, 300*time.Millisecond)
	for _, tc := range []struct {
		name   string
		plan   *Plan
		has    []string // the KILL line of the path that ran
		hasNot []string // text of the path that must not have run
	}{
		{"live process", wmPlan(pick, loss), []string{"KILL (power loss)\n"}, []string{"process down"}},
		{"process down", wmPlan(pick, killAt(1300*time.Millisecond, 0), loss),
			[]string{"KILL (power loss, process down)\n"}, []string{"KILL (power loss)\n"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			c, _ := wmConfig(ctx, 3, "", tc.plan)
			c.StopAt = 3 * time.Second
			r := wmResult(t, c)
			if !pickApplied.Match(r.Trace) {
				t.Errorf("no applied cross-file line right before the crash line\n%s", r.Trace)
			}
			checkDiskCrashes(t, r, 1, tc.has, tc.hasNot)
		})
	}
}

// forkPoint is a branch point of TestResultDiskCrashesFork: the time asked
// of it and the disk crashes the snapshot's trace holds. The point is the
// first scheduler step at or after at with no node booting (Branch.At), and
// the guest sleeps a second between its rounds, so an at between two faults
// lands on the next fault's or restart's own step, which follows the crash
// line of a power loss at that time. Each at is 0 (the first step after the
// guest blocks: before any fault) or sits after the crash it inherits and
// before the next fault, and never on a fault's time.
type forkPoint struct {
	at        time.Duration // Branch.At
	inherited int           // "disk crash:" lines the snapshot's trace holds
}

// TestResultDiskCrashesFork: a fork's DiskCrashes counts the crashes of
// the run it forked from as well as its own. Each row runs two power
// losses, the first on one path and the second on the other (the third
// row's first one applies a cross-file pick), and forks a snapshot taken
// before both, between them and after both: the fork's count is 2, its
// trace's lines and its disks' count; the snapshot's trace holds just the
// inherited lines; and the fork's trace equals the straight run's.
func TestResultDiskCrashesFork(t *testing.T) {
	wasm := walMarkerWasm(t) // build before the deadline starts (a once-only build)
	ms := time.Millisecond
	for _, tc := range []struct {
		name  string
		plan  *Plan
		stop  time.Duration
		pick  bool // the first crash applies a cross-file pick
		forks []forkPoint
	}{
		{"live crash, then dead-path crash", wmPlan(lossAt(500*ms, 100*ms), killAt(800*ms, 1200*ms), lossAt(1000*ms, 0)),
			2500 * ms, false, []forkPoint{{0, 0}, {700 * ms, 1}, {1500 * ms, 2}}},
		{"dead-path crash, then live crash", wmPlan(killAt(500*ms, 1000*ms), lossAt(800*ms, 0), lossAt(2000*ms, 100*ms)),
			2600 * ms, false, []forkPoint{{0, 0}, {1200 * ms, 1}, {2100 * ms, 2}}},
		{"cross-file crash, then dead-path crash", wmPlan(
			FaultEvent{At: Dur(1200 * ms), Kind: FCrossFile, Nodes: []int{0}}, lossAt(1500*ms, 300*ms), killAt(2000*ms, 500*ms), lossAt(2200*ms, 0)),
			2600 * ms, true, []forkPoint{{0, 0}, {1700 * ms, 1}, {2300 * ms, 2}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := func() Config { // one per run, each with its own 30s deadline
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				t.Cleanup(cancel)
				c, _ := wmConfig(ctx, 3, "", tc.plan)
				c.StopAt = tc.stop
				return c
			}
			both := []string{"KILL (power loss)\n", "KILL (power loss, process down)\n"}
			straight := wmResult(t, cfg())
			checkDiskCrashes(t, straight, 2, both, nil)
			if tc.pick && !pickApplied.Match(straight.Trace) {
				t.Errorf("the straight run applied no pick\n%s", straight.Trace)
			}
			for _, fp := range tc.forks {
				c := cfg()
				c.Branch = &Branch{At: fp.at, Keep: true}
				sn, err := TakeSnapshot(wasm, c)
				if err != nil {
					t.Fatalf("snapshot at %v: %v", fp.at, err)
				}
				f, err := sn.Fork(0, nil)
				if err != nil {
					t.Fatalf("fork at %v: %v", fp.at, err)
				}
				traceDiff(t, fmt.Sprintf("fork at %v vs straight", fp.at), straight.Trace, f.Trace)
				checkDiskCrashes(t, f, 2, both, nil)
				if tc.pick && !pickApplied.Match(f.Trace) {
					t.Errorf("fork at %v applied no pick\n%s", fp.at, f.Trace)
				}
				if got := bytes.Count(sn.sim.trace.Bytes(), []byte(crashLine)); got != fp.inherited {
					t.Errorf("snapshot at %v holds %d %q lines, want %d\n%s", fp.at, got, crashLine, fp.inherited, sn.sim.trace.Bytes())
				}
			}
		})
	}
}
