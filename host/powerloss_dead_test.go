package host

import (
	"bytes"
	"regexp"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/disk"
)

// A power loss is a machine fault, not a process fault: the machine's page
// cache is lost whether or not the process runs, so a power loss that lands
// on a node whose process is already down still crashes its disk. A plain
// kill is a process fault, so a dead node has nothing for it to do: it stays
// a no-op. The table pins all four rows: only the two power-loss rows crash
// the disk, and after the dead-node power loss the unsynced store made
// before the kill is gone at the next start (drop profile) while the synced
// one survives.
func TestKillPowerLossDeadProcess(t *testing.T) {
	wasm := buildWasm(t, "../mangosim/mmap/probeguest")
	live := func(power bool) []Kill {
		return []Kill{{Node: 0, At: 500 * time.Millisecond, RestartAt: 600 * time.Millisecond, PowerLoss: power}}
	}
	dead := func(power bool) []Kill {
		return []Kill{
			{Node: 0, At: 500 * time.Millisecond, RestartAt: 2 * time.Second}, // the process dies
			{Node: 0, At: 800 * time.Millisecond, PowerLoss: power},           // lands while it is down
		}
	}
	read := func(r *Result) string {
		m := reRead.FindSubmatch(r.Trace)
		if m == nil || !bytes.Contains(r.Trace, []byte("| STORED")) {
			t.Fatalf("no READ after STORED:\n%s", r.Trace)
		}
		return string(m[1])
	}
	for _, tc := range []struct {
		name  string
		kills []Kill
		stop  time.Duration
		// want: disk crashes, " KILL" trace lines, "disk crash:" lines,
		// the file at the next start, and lines the trace must hold or not hold.
		crashes, killLines, crashLines int
		read                           string
		has, hasNot                    []string
	}{
		{"live process, kill", live(false), 900 * time.Millisecond,
			0, 1, 0, "SYNCEDLOST", // the page cache survives the process
			[]string{" KILL\n"}, []string{"power loss", "disk crash:"}},
		{"live process, power loss", live(true), 900 * time.Millisecond,
			1, 1, 1, "SYNCED0000", // the crash drops the unsynced store
			[]string{"KILL (power loss)\n", "disk crash:"}, []string{"process down"}},
		{"process down, kill", dead(false), 2500 * time.Millisecond,
			0, 1, 0, "SYNCEDLOST", // the second kill is a no-op: no process
			[]string{" KILL\n"}, []string{"power loss", "disk crash:"}},
		{"process down, power loss", dead(true), 2500 * time.Millisecond,
			1, 2, 1, "SYNCED0000", // the machine still loses its page cache
			[]string{"n0.0  KILL (power loss, process down)\n", "disk crash:"}, []string{"KILL (power loss)\n"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := Config{
				RunSpec: RunSpec{
					Seed:   7,
					Nodes:  1,
					StopAt: tc.stop,
					Net:    DefaultNet(),
					Disk:   disk.Mode{},
					Kills:  tc.kills,
					Args:   func(int) []string { return []string{"-case", "durable"} },
				},
			}
			r, err := Run(wasm, c)
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Contains(r.Trace, []byte("| FAIL")) || bytes.Contains(r.Trace, []byte("| ERR")) {
				t.Fatalf("guest failure:\n%s", r.Trace)
			}
			if got := r.Disks[0].Stats.Crashes; got != tc.crashes {
				t.Errorf("disk crashes %d, want %d\n%s", got, tc.crashes, r.Trace)
			}
			if got := bytes.Count(r.Trace, []byte(" KILL")); got != tc.killLines {
				t.Errorf("KILL lines %d, want %d\n%s", got, tc.killLines, r.Trace)
			}
			if got := bytes.Count(r.Trace, []byte("disk crash:")); got != tc.crashLines {
				t.Errorf("disk crash lines %d, want %d\n%s", got, tc.crashLines, r.Trace)
			}
			if got := read(r); got != tc.read {
				t.Errorf("file at the next start %q, want %q\n%s", got, tc.read, r.Trace)
			}
			for _, w := range tc.has {
				if !bytes.Contains(r.Trace, []byte(w)) {
					t.Errorf("trace lacks %q\n%s", w, r.Trace)
				}
			}
			for _, w := range tc.hasNot {
				if bytes.Contains(r.Trace, []byte(w)) {
					t.Errorf("trace holds %q, want it absent\n%s", w, r.Trace)
				}
			}
			// FaultLines (plan.go) extracts every kill application, the
			// dead-node one included, so trace comparisons see it.
			if tc.name == "process down, power loss" {
				got := strings.Join(FaultLines(r.Trace), "\n")
				if !strings.Contains(got, "0.800000000 n0.0 KILL (power loss, process down)") {
					t.Errorf("fault lines lack the dead-node power loss:\n%s", got)
				}
			}
		})
	}
}

// The dead-node power loss under a torn profile tears the unsynced store
// like a live one does (TestMmapDurability): the file at the next start is
// the synced state or the stored one, whole (one sector), and both outcomes
// occur over the seeds.
func TestKillPowerLossDeadProcessTorn(t *testing.T) {
	wasm := buildWasm(t, "../mangosim/mmap/probeguest")
	kills := []Kill{
		{Node: 0, At: 500 * time.Millisecond, RestartAt: 2 * time.Second},
		{Node: 0, At: 800 * time.Millisecond, PowerLoss: true},
	}
	seen := map[string]bool{}
	for seed := uint64(1); seed <= 12; seed++ {
		c := Config{
			RunSpec: RunSpec{
				Seed:   seed,
				Nodes:  1,
				StopAt: 2500 * time.Millisecond,
				Net:    DefaultNet(),
				Disk:   disk.Mode{Torn: true},
				Kills:  kills,
				Args:   func(int) []string { return []string{"-case", "durable"} },
			},
		}
		r, err := Run(wasm, c)
		if err != nil {
			t.Fatal(err)
		}
		m := reRead.FindSubmatch(r.Trace)
		if m == nil || !bytes.Contains(r.Trace, []byte("| STORED")) {
			t.Fatalf("seed %d: no READ after STORED:\n%s", seed, r.Trace)
		}
		got := string(m[1])
		if got != "SYNCED0000" && got != "SYNCEDLOST" {
			t.Fatalf("torn seed %d: file %q is neither the synced nor the stored state\n%s", seed, got, r.Trace)
		}
		seen[got] = true
	}
	if len(seen) != 2 {
		t.Fatalf("torn mode over 12 seeds gave only %v", seen)
	}
}

// The dead-node power loss remounts the filesystem (disk.Crash), so the
// read-only window it closes must not count as open any more: a later
// read-only window on the node still ends with "FS READ-ONLY cleared", and
// the incarnation that restarts after it sees a writable filesystem.
func TestKillPowerLossDeadProcessRemount(t *testing.T) {
	wasm := diskStateGuest(t)
	p := onePlan(
		FaultEvent{At: ms(150), Kind: FFSReadonly, Nodes: []int{0}},               // until the power loss remounts
		FaultEvent{At: ms(400), Kind: FKill, Nodes: []int{0}, Dur: ms(800)},       // the process is down 400ms..1.2s
		FaultEvent{At: ms(600), Kind: FPowerLoss, Nodes: []int{0}},                // lands while down: the disk crashes
		FaultEvent{At: ms(800), Kind: FFSReadonly, Nodes: []int{0}, Dur: ms(200)}, // ends at 1s
	)
	r, err := Run(wasm, diskStateCfg(disk.Mode{}, p))
	if err != nil {
		t.Fatal(err)
	}
	tr := string(r.Trace)
	for _, w := range []string{
		"FS READ-ONLY until the end",
		"n0.0  KILL (power loss, process down)",
		"disk crash:",
		"FS READ-ONLY until 1s",
		"FS READ-ONLY cleared",
	} {
		if !strings.Contains(tr, w) {
			t.Fatalf("trace lacks %q:\n%s", w, tr)
		}
	}
	st := steps(t, r.Trace, "1")
	if len(st) == 0 {
		t.Fatalf("no restarted incarnation:\n%s", tr)
	}
	for i, got := range st {
		if got != allOK {
			t.Fatalf("after the cleared window, step %d: %q, want %q\n%s", i, got, allOK, tr)
		}
	}
}

// The dead-node power loss on a node other than 0: the crash lands on that
// node's disk (Disks[1], not Disks[0]) and the remount closes that node's
// read-only window, so its restarted incarnation sees a writable filesystem
// again while node 0 is untouched. Pins the dead path's node indexing on a
// multi-node run (every other test of the path is single-node).
func TestKillPowerLossDeadProcessOtherNode(t *testing.T) {
	wasm := diskStateGuest(t)
	p := onePlan(
		FaultEvent{At: ms(150), Kind: FFSReadonly, Nodes: []int{1}},               // until the power loss remounts
		FaultEvent{At: ms(400), Kind: FKill, Nodes: []int{1}, Dur: ms(800)},       // node 1's process is down 400ms..1.2s
		FaultEvent{At: ms(600), Kind: FPowerLoss, Nodes: []int{1}},                // lands while down: node 1's disk crashes
		FaultEvent{At: ms(800), Kind: FFSReadonly, Nodes: []int{1}, Dur: ms(200)}, // ends at 1s
	)
	c := Config{RunSpec: RunSpec{Seed: 5, Nodes: 2, StopAt: 1500 * time.Millisecond, Net: DefaultNet(), Disk: disk.Mode{}, Plan: p}}
	r, err := Run(wasm, c)
	if err != nil {
		t.Fatal(err)
	}
	tr := string(r.Trace)
	for _, w := range []string{
		"n1.0  KILL (power loss, process down)",
		"n1.0  disk crash:",
		"FS READ-ONLY cleared",
	} {
		if !strings.Contains(tr, w) {
			t.Fatalf("trace lacks %q:\n%s", w, tr)
		}
	}
	if !strings.Contains(tr, "n1.1  | STEP") {
		t.Fatalf("no restarted incarnation of node 1:\n%s", tr)
	}
	// The crash is node 1's, never node 0's, and the crash line names node 1.
	if r.Disks[1].Stats.Crashes != 1 || r.Disks[0].Stats.Crashes != 0 {
		t.Fatalf("disk crashes: node 0 = %d, node 1 = %d, want 0 and 1\n%s",
			r.Disks[0].Stats.Crashes, r.Disks[1].Stats.Crashes, tr)
	}
	if strings.Contains(tr, "n0.0  disk crash:") {
		t.Fatalf("node 0's disk crashed, want only node 1's:\n%s", tr)
	}
	// The stale read-only window is gone: every step of node 1's restarted
	// incarnation is ok, and so is every step of the untouched node 0.
	for _, m := range reRestartStep.FindAllStringSubmatch(tr, -1) {
		if m[1] != allOK {
			t.Fatalf("restarted incarnation step %q, want %q\n%s", m[1], allOK, tr)
		}
	}
	for _, m := range reNode0Step.FindAllStringSubmatch(tr, -1) {
		if m[1] != allOK {
			t.Fatalf("node 0 step %q, want %q\n%s", m[1], allOK, tr)
		}
	}
}

var (
	reRestartStep = regexp.MustCompile(`(?m)^\S+ n1\.1 +\| STEP \d+ (.*)$`)
	reNode0Step   = regexp.MustCompile(`(?m)^\S+ n0\.\d+ +\| STEP \d+ (.*)$`)
)
