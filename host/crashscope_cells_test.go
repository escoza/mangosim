package host

import (
	"context"
	"fmt"
	"math/rand/v2"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/disk"
)

// Crash-scope tests of the review round 1 of the crash-helper PR 1: the
// scope's owner (one disk), its cells against kill, power loss and restart,
// the refusals, a second scope's pick, the graft's failure and durability,
// mapped stores and child processes, the torn disk model.

// tornExt4 is a disk whose crash draws (Mode.Torn) and keeps pulled,
// unsynced pages in flight (the ext4 profile).
var tornExt4 = disk.Mode{FS: disk.FSExt4, Torn: true}

// tornPlain is a torn disk with no profile: its crash draws, its other
// calls draw nothing (no profile writeback draws, no fault probabilities),
// so the scope's own calls leave its stream where CrashOff leaves it.
var tornPlain = disk.Mode{Torn: true}

// csMultiLine is a RESULT line of any node (guestLines reads node 0's).
var csMultiLine = regexp.MustCompile(`(?m)^\S+ n\d+\.\d+ +\| RESULT (.*)$`)

func withDisk(m disk.Mode) func(*Config) { return func(c *Config) { c.Disk = m } }

// TestCrashScopeTwoScopes: the second scope of a run draws over its own
// candidates alone: k2 is always one of them (never -1) and each occurs.
func TestCrashScopeTwoScopes(t *testing.T) {
	seen := map[int]bool{}
	for seed := uint64(1); seed <= 300; seed++ {
		m := csResult(t, csRun(t, "twouni", seed, CrashSeeded, nil))
		k1, first, k2 := csInt(t, m, "k1"), csInt(t, m, "first"), csInt(t, m, "k2")
		if k1 < 1 || k1 > 5 || first != 5 {
			t.Fatalf("seed %d: k1=%d first=%d, want 1..5 and 5", seed, k1, first)
		}
		if k2 <= first || k2 > first+10 {
			t.Fatalf("seed %d: k2=%d, want one of the second scope's candidates %d..%d", seed, k2, first+1, first+10)
		}
		seen[k2] = true
	}
	for k := 6; k <= 15; k++ {
		if !seen[k] {
			t.Errorf("k2=%d never chosen in 300 seeds", k)
		}
	}
}

// TestCrashArmRootDurable: crash_arm makes the scope root durable, so no
// crash can lose it: right after the arm, a crash of the disk keeps the
// directory the guest made and never synced.
func TestCrashArmRootDurable(t *testing.T) {
	fs := disk.New(disk.Mode{}, rand.New(rand.NewPCG(1, 2)))
	for _, d := range []string{"tmp", "tmp/s"} {
		if e := fs.Mkdir(fs.Root(), d); e != disk.OK {
			t.Fatal(e)
		}
	}
	n := &node{name: "n0.0", fs: fs}
	s := &Sim{byName: map[string]*node{n.name: n}, pcg: map[*rand.Rand]*rand.PCG{}}
	s.cfg.Crash = CrashSeeded
	mem := stubMem{b: make([]byte, 64)}
	copy(mem.b, "/tmp/s")
	st := []uint64{0, 6}
	s.crashArm(context.Background(), stubMod{name: n.name, mem: mem}, st)
	if st[0] != 0 {
		t.Fatalf("crash_arm errno %d", st[0])
	}
	img, _ := fs.Clone(rand.New(rand.NewPCG(3, 4)))
	img.Crash()
	if _, e := img.Lookup(img.Root(), "tmp/s"); e != disk.OK {
		t.Fatalf("a crash right after crash_arm lost the scope root: %v", e)
	}
}

// csNodeRun runs the multi mode on two nodes (each its own disk).
func csNodeRun(t *testing.T, seed uint64, m CrashMode, arm *Arm) (n0, n1 map[string]string, tr string) {
	t.Helper()
	r := csRunWith(t, "multi", seed, m, arm, func(c *Config) {
		c.Nodes = 2
		c.Args = func(i int) []string { return []string{"-mode", "multi", "-node", strconv.Itoa(i)} }
	})
	for _, l := range csMultiLine.FindAllStringSubmatch(string(r.Trace), -1) {
		kv := map[string]string{}
		for _, f := range strings.Fields(l[1]) {
			k, v, _ := strings.Cut(f, "=")
			kv[k] = v
		}
		if kv["node"] == "0" {
			n0 = kv
		} else {
			n1 = kv
		}
	}
	if n0 == nil || n1 == nil {
		t.Fatalf("seed %d: a node printed no RESULT\n%s", seed, r.Trace)
	}
	return n0, n1, string(r.Trace)
}

// TestCrashScopeOwner: the scope is its disk's. Node 1's crash_end while
// node 0's scope is open returns -1 and leaves it open; node 1's crash_arm
// gets EBUSY; node 1's disk calls are not node 0's candidates; node 0's
// scope ends with its own crash; node 1 arms once it is closed. Under
// CrashPlan a crash-point is matched by node as well as op.
func TestCrashScopeOwner(t *testing.T) {
	for seed := uint64(1); seed <= 20; seed++ {
		n0, n1, tr := csNodeRun(t, seed, CrashSeeded, nil)
		if k, n := csInt(t, n0, "k"), csInt(t, n0, "n"); n != 3 || k < 1 || k > 3 {
			t.Errorf("seed %d: node 0 k=%d n=%d, want n=3 (create, write, fsync: none of node 1's) and k in 1..3", seed, k, n)
		}
		if n1["end"] != "-1" || n1["busy"] != strconv.Itoa(errnoBUSY) {
			t.Errorf("seed %d: node 1 end=%s busy=%s, want -1 and EBUSY", seed, n1["end"], n1["busy"])
		}
		if k, first, n := csInt(t, n1, "k"), csInt(t, n1, "first"), csInt(t, n1, "n"); first != 3 || n != 5 || k <= first || k > n {
			t.Errorf("seed %d: node 1 first=%d k=%d n=%d, want 3, 4..5, 5", seed, first, k, n)
		}
		if !strings.Contains(tr, "crash scope: end refused: the open scope is on n0.0's disk") {
			t.Errorf("seed %d: no end-refused line", seed)
		}
	}
	plan := &Arm{On: "never-printed", OpsVersion: maxPlanVersion, Ops: []FaultEvent{
		{ID: 0, Kind: FCrashPoint, Nodes: []int{1}, Op: 2}, {ID: 1, Kind: FCrashPoint, Nodes: []int{1}, Op: 5}}}
	n0, n1, _ := csNodeRun(t, 1, CrashPlan, plan)
	if n0["k"] != "0" || n1["k"] != "5" {
		t.Errorf("CrashPlan with node 1's crash-points at 2 and 5: node 0 k=%s, node 1 k=%s, want 0 and 5", n0["k"], n1["k"])
	}
}

// TestCrashScopeKillCloses: a kill or power loss of the owner, and its exit
// with the scope open (then a restart), close the scope with no crash: the
// next incarnation arms again (0, not EBUSY) and gets a crash of its own.
func TestCrashScopeKillCloses(t *testing.T) {
	cases := []struct {
		name, mode, why string
		f               func(*Config)
	}{
		{"kill", "again", "kill", func(c *Config) { c.Kills = []Kill{{Node: 0, At: time.Second, RestartAt: 2 * time.Second}} }},
		{"power loss", "again", "power loss", func(c *Config) {
			c.Kills = []Kill{{Node: 0, At: time.Second, RestartAt: 2 * time.Second, PowerLoss: true}}
		}},
		{"exit and restart", "leave", "exit", func(c *Config) {
			c.Supervisor = &SupervisorSpec{Delay: Dur(time.Second), Max: 1}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for seed := uint64(1); seed <= 10; seed++ {
				r := csRunWith(t, tc.mode, seed, CrashSeeded, nil, tc.f)
				m := csResult(t, r)
				k, first, n := csInt(t, m, "k"), csInt(t, m, "first"), csInt(t, m, "n")
				if m["arm2"] != "0" || k <= first || k > n {
					t.Errorf("seed %d: arm2=%s first=%d k=%d n=%d, want 0 and k in first+1..n", seed, m["arm2"], first, k, n)
				}
				if want := "crash scope: closed dir=/tmp/s with no crash: " + tc.why; !strings.Contains(string(r.Trace), want) {
					t.Errorf("seed %d: no %q line", seed, want)
				}
				if r.DiskCrashes != map[bool]int{true: 2, false: 1}[tc.why == "power loss"] {
					t.Errorf("seed %d: DiskCrashes=%d (the closed scope must not crash)", seed, r.DiskCrashes)
				}
			}
		})
	}
}

// TestCrashScopeRefusals: crash_arm refuses a disk with disk picks
// (ENOTSUP) and a directory not strictly below the node's TMPDIR (EACCES:
// $TMPDIR, else /tmp; a relative TMPDIR admits nothing); each refusal opens
// no scope (crash_end -1). The TMPDIR crash_arm judges by is the one the
// guest sees (its os.TempDir): a bare TMPDIR in Config.Env after
// TMPDIR=/data sets it to "", so the guest's is /tmp and the scope's too.
func TestCrashScopeRefusals(t *testing.T) {
	cases := []struct {
		name, dir string
		env       []string
		picks     bool
		want      uint64
	}{
		{"below /tmp", "/tmp/s", nil, false, 0},
		{"disk picks", "/tmp/s", nil, true, errnoNOTSUP},
		{"outside /tmp", "/d/s", nil, false, errnoACCES},
		{"/tmp itself", "/tmp", nil, false, errnoACCES},
		{"a /tmp prefix", "/tmpx/s", nil, false, errnoACCES},
		{"TMPDIR set", "/data/s", []string{"TMPDIR=/data"}, false, 0},
		{"TMPDIR set, /tmp", "/tmp/s", []string{"TMPDIR=/data"}, false, errnoACCES},
		{"last TMPDIR wins", "/data/s", []string{"TMPDIR=/x", "TMPDIR=/data"}, false, 0},
		{"TMPDIR empty", "/tmp/s", []string{"TMPDIR="}, false, 0},
		{"TMPDIR relative", "/data/s", []string{"TMPDIR=data"}, false, errnoACCES},
		{"bare TMPDIR last, /data", "/data/s", []string{"TMPDIR=/data", "TMPDIR"}, false, errnoACCES},
		{"bare TMPDIR last, /tmp", "/tmp/s", []string{"TMPDIR=/data", "TMPDIR"}, false, 0},
	}
	for _, tc := range cases {
		r := csRunWith(t, "armdir", 1, CrashSeeded, nil, func(c *Config) {
			c.Args = func(int) []string { return []string{"-mode", "armdir", "-dir", tc.dir} }
			c.Env = tc.env
			if tc.picks {
				c.DiskPicks = []DiskPick{{Node: 0, Op: 1 << 30, Errno: disk.OK}}
			}
		})
		m := csResult(t, r)
		if m["arm"] != strconv.FormatUint(tc.want, 10) {
			t.Errorf("%s: crash_arm(%s) = %s, want %d", tc.name, tc.dir, m["arm"], tc.want)
		}
		if tc.want != 0 && m["k"] != "-1" {
			t.Errorf("%s: a refused arm opened a scope (crash_end %s)", tc.name, m["k"])
		}
		if below := belowTmp(strings.TrimPrefix(tc.dir, "/"), m["tmp"]); !tc.picks && below != (m["arm"] == "0") {
			t.Errorf("%s: the guest's TMPDIR is %s, %s below it %v, and crash_arm = %s", tc.name, m["tmp"], tc.dir, below, m["arm"])
		}
	}
}

// TestValidateCrashPoint: a crash-point needs exactly one node, a server,
// and an op from 1.
func TestValidateCrashPoint(t *testing.T) {
	cases := []struct {
		nodes []int
		op    int
		ok    bool
	}{
		{[]int{0}, 1, true}, {[]int{2}, 9, true}, {[]int{0}, 0, false}, {[]int{0}, -1, false},
		{nil, 1, false}, {[]int{}, 1, false}, {[]int{0, 1}, 1, false}, {[]int{3}, 1, false},
	}
	for _, c := range cases {
		p := &Plan{Format: PlanFormat, Version: PlanVersion, Faults: []FaultEvent{{Kind: FCrashPoint, Nodes: c.nodes, Op: c.op}}}
		if err := p.Validate(3); (err == nil) != c.ok {
			t.Errorf("crash-point nodes=%v op=%d: Validate = %v, want ok %v", c.nodes, c.op, err, c.ok)
		}
	}
}

// TestCrashPointPlanRoundTrip: a crash-point written in a plan file parses,
// validates, is an op fault (so mangosim exec's split sends it to Arm.Ops)
// and is honoured under CrashPlan.
func TestCrashPointPlanRoundTrip(t *testing.T) {
	p := &Plan{Format: PlanFormat, Version: PlanVersion, Faults: []FaultEvent{{Kind: FCrashPoint, Nodes: []int{0}, Op: 7}}}
	q, _, err := ParsePlan(p.Marshal())
	if err != nil {
		t.Fatal(err)
	}
	if err := q.Validate(1); err != nil {
		t.Fatal(err)
	}
	var ops []FaultEvent
	for _, e := range q.Faults {
		if IsOpFault(e.Kind) {
			ops = append(ops, e)
		}
	}
	r := csRun(t, "uniform", 1, CrashPlan, &Arm{On: "never-printed", OpsVersion: q.Version, Ops: ops})
	if k := csInt(t, csResult(t, r), "k"); k != 7 {
		t.Errorf("k=%d, want the plan file's 7 (ops %+v)", k, ops)
	}
}

// TestCrashScopeGraftFailed: the guest removed the scope's directory, so the
// graft fails: crash_end returns crashErr(ENOENT), below -1, and traces it.
func TestCrashScopeGraftFailed(t *testing.T) {
	for seed := uint64(1); seed <= 5; seed++ {
		r := csRun(t, "gone", seed, CrashSeeded, nil)
		if k := csInt(t, csResult(t, r), "k"); k != int(crashErr(uint64(disk.ENOENT))) {
			t.Errorf("seed %d: k=%d, want %d (crashErr(ENOENT))", seed, k, crashErr(uint64(disk.ENOENT)))
		}
		if !strings.Contains(string(r.Trace), "crash scope: graft of /tmp/s failed: errno 44") {
			t.Errorf("seed %d: no graft-failed line", seed)
		}
	}
}

// TestCrashScopeGraftSurvivesPowerLoss: the graft is durable at crash_end,
// not only at the next crash_arm: a power loss of the live disk after the
// run leaves the scope's files as the guest read them after crash_end
// (an image that lost A, while A was durable on the live disk, must not
// get A back).
func TestCrashScopeGraftSurvivesPowerLoss(t *testing.T) {
	gotBack := 0
	for seed := uint64(1); seed <= 60; seed++ {
		r := csRun(t, "lose", seed, CrashSeeded, nil)
		m := csResult(t, r)
		d := r.Disks[0]
		d.Crash()
		for _, f := range []string{"A", "B"} {
			got := "-"
			if in, e := d.Lookup(d.Root(), "tmp/s/"+f); e == disk.OK {
				got = fmt.Sprintf("%q", d.Peek(in))
			}
			if got != m[f] {
				t.Errorf("seed %d: after crash_end the guest read %s=%s, after a power loss it is %s", seed, f, m[f], got)
			}
		}
		if m["A"] == "-" {
			gotBack++
		}
	}
	if gotBack == 0 {
		t.Error("no seed's image lost A: the case the test is for did not occur")
	}
}

// TestCrashScopeMmap: bytes stored through a shared mapping and never
// msynced are in the page cache the image tears (pullInto after the
// clone): on a torn disk (each dirty sector survives or not), with the
// image taken after the store (k = n),
// they survive on some seeds and are lost on others.
func TestCrashScopeMmap(t *testing.T) {
	kept, lost := 0, 0
	for seed := uint64(1); seed <= 200; seed++ {
		m := csResult(t, csRunWith(t, "mmap", seed, CrashSeeded, nil, withDisk(tornPlain)))
		if csInt(t, m, "k") != csInt(t, m, "n") {
			continue
		}
		switch m["m"] {
		case `"M"`:
			kept++
		case `"\x00"`:
			lost++
		default:
			t.Fatalf("seed %d: m=%s", seed, m["m"])
		}
	}
	if kept == 0 || lost == 0 {
		t.Errorf("image after the store: the mapped byte kept %d times, lost %d, want both", kept, lost)
	}
}

// TestCrashScopeCrossPick: a cross-file pick armed during the scope stays
// the live disk's: the image's crash applies none (one CROSS-FILE line: the
// plan's arming), and a later power loss of the live disk still has it.
func TestCrashScopeCrossPick(t *testing.T) {
	late := 0
	for seed := uint64(1); seed <= 30; seed++ {
		r := csRunWith(t, "crossf", seed, CrashSeeded, nil, func(c *Config) {
			c.Disk = tornExt4
			c.Plan = &Plan{Format: PlanFormat, Version: PlanVersion, Faults: []FaultEvent{
				{Kind: FCrossFile, At: Dur(500 * time.Millisecond), Nodes: []int{0}, Path: "tmp/s/B", Path2: "tmp/s/A"}}}
		})
		m := csResult(t, r)
		if got := strings.Count(string(r.Trace), "CROSS-FILE"); got != 1 {
			t.Errorf("seed %d (k=%s): %d CROSS-FILE lines, want 1 (the arming)", seed, m["k"], got)
		}
		if m["k"] == m["n"] {
			late++
		}
		if rep := r.Disks[0].Crash(); rep.CrossFile == "" {
			t.Errorf("seed %d: the live disk lost its pick", seed)
		}
	}
	if late == 0 {
		t.Error("no image was taken after the pick was armed")
	}
}

// TestCrashScopeTorn: on a torn disk (whose crash draws) the scope
// still draws nothing from the live disk's stream, and the acceptance
// properties of TestCrashScopeLosesUnsynced hold.
func TestCrashScopeTorn(t *testing.T) {
	lost := false
	for seed := uint64(1); seed <= 60; seed++ {
		on := csRunWith(t, "lose", seed, CrashSeeded, nil, withDisk(tornPlain))
		off := csRunWith(t, "lose", seed, CrashOff, nil, withDisk(tornPlain))
		if x, y := on.Disks[0].Rng().Uint64(), off.Disks[0].Rng().Uint64(); x != y {
			t.Fatalf("seed %d: the live disk's next draw is %x with the scope, %x without", seed, x, y)
		}
		m := csResult(t, on)
		k, sync, n := csInt(t, m, "k"), csInt(t, m, "sync"), csInt(t, m, "n")
		if k >= sync && m["A"] != `"aaaa"` {
			t.Errorf("seed %d: k=%d past the syncs and A=%s", seed, k, m["A"])
		}
		lost = lost || (k == n && m["B"] == "-")
	}
	if !lost {
		t.Error("no image taken after B's write lost B")
	}
}

// TestCrashScopeOtherKill: a kill or power loss of another node (another
// disk) leaves the open scope as it is: node 0's scope still ends with a
// crash of its own after node 1 is killed at 1.5 s.
func TestCrashScopeOtherKill(t *testing.T) {
	for _, pl := range []bool{false, true} {
		for seed := uint64(1); seed <= 5; seed++ {
			r := csRunWith(t, "multi", seed, CrashSeeded, nil, func(c *Config) {
				c.Nodes = 2
				c.Args = func(i int) []string { return []string{"-mode", "multi", "-node", strconv.Itoa(i)} }
				c.Kills = []Kill{{Node: 1, At: 1500 * time.Millisecond, PowerLoss: pl}}
			})
			var n0 string
			for _, l := range csMultiLine.FindAllStringSubmatch(string(r.Trace), -1) {
				if strings.HasPrefix(l[1], "node=0 ") {
					n0 = l[1]
				}
			}
			if !strings.Contains(n0, " n=3 ") || strings.Contains(n0, "k=-1 ") || strings.Contains(string(r.Trace), "closed dir=") {
				t.Errorf("power loss %v, seed %d: node 0 %q after node 1's kill, want its own crash (k in 1..3, n=3) and no closed line", pl, seed, n0)
			}
		}
	}
}
