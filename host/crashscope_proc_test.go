package host

import (
	"context"
	"math/rand/v2"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/stdoverlay"
)

// Crash-scope tests of the review of the crash-helper PR 1 (#1842): the
// end of the scope's owner by exit or signal, a child's own TMPDIR, and
// the image's clock on an ext4 disk.

var (
	csExecOnce sync.Once
	csExecW    []byte
	csExecErr  error
)

// crashscopeExecWasm is testdata/crashscope built with the stdoverlay exec
// set (exectest's build path), so its os/exec children run as child
// processes on the node's disk.
func crashscopeExecWasm(t *testing.T) []byte {
	t.Helper()
	csExecOnce.Do(func() { csExecW, csExecErr = buildSets("./testdata/crashscope", stdoverlay.Exec) })
	if csExecErr != nil {
		t.Fatal(csExecErr)
	}
	return csExecW
}

// csExecRun runs the exec build in mode with args under CrashSeeded, Argv0
// SelfExe (a child runs the same module), with a 30 s wall deadline.
func csExecRun(t *testing.T, seed uint64, args ...string) *Result {
	t.Helper()
	wasm := crashscopeExecWasm(t) // build before the deadline starts
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	c := csCfg("", seed, CrashSeeded, nil, func(c *Config) {
		c.Argv0 = SelfExe
		c.Args = func(int) []string { return args }
	})
	c.Fast, c.Ctx = true, ctx
	r, err := Run(wasm, c)
	if err != nil {
		t.Fatalf("%v seed %d: %v", args, seed, err)
	}
	return r
}

// TestCrashScopeChildTmpdir: a child's crash_arm is judged by the child's
// own TMPDIR (its request env), not Config.Env's: with TMPDIR=/data in the
// child's env and none in Config.Env, /data/s arms and /tmp/s is EACCES;
// a bare TMPDIR after it in the child's request is dropped (the child
// sees /data). In every case crash_arm agrees with the child's os.TempDir.
func TestCrashScopeChildTmpdir(t *testing.T) {
	cases := []struct {
		name, env, dir string
		want           uint64
		tmp            string
	}{
		{"own TMPDIR", "TMPDIR=/data", "/data/s", 0, "/data"},
		{"own TMPDIR, /tmp", "TMPDIR=/data", "/tmp/s", errnoACCES, "/data"},
		{"own bare TMPDIR dropped", "TMPDIR=/data,TMPDIR", "/data/s", 0, "/data"},
	}
	for _, tc := range cases {
		r := csExecRun(t, 1, "-mode", "child", "-dir", tc.dir, "-env", tc.env)
		m := csResult(t, r)
		if m["arm"] != strconv.FormatUint(tc.want, 10) || m["tmp"] != tc.tmp {
			t.Errorf("%s: child crash_arm(%s) = %s with os.TempDir %s, want %d and %s", tc.name, tc.dir, m["arm"], m["tmp"], tc.want, tc.tmp)
		}
		if below := belowTmp(strings.TrimPrefix(tc.dir, "/"), m["tmp"]); below != (m["arm"] == "0") {
			t.Errorf("%s: the child's TMPDIR is %s, %s below it %v, and crash_arm = %s", tc.name, m["tmp"], tc.dir, below, m["arm"])
		}
	}
}

// TestCrashScopeOwnerExit: an owner that exits without crash_end and is
// never restarted (no Supervisor) closes its scope ("exit"), so another
// node's crash_arm is 0, not EBUSY, and gets a crash of its own — on the
// exit-3 path and on the exit-0 one (a guest that returns from main after
// crash_arm, the commonest form). A run that ends with the scope open (the
// end of the run is not an exit) traces no closed line.
func TestCrashScopeOwnerExit(t *testing.T) {
	orphanArm := func(t *testing.T, seed, code int) {
		t.Helper()
		r := csRunWith(t, "orphan", uint64(seed), CrashSeeded, nil, func(c *Config) {
			c.Nodes = 2
			c.Args = func(i int) []string {
				return []string{"-mode", "orphan", "-exit", strconv.Itoa(code), "-node", strconv.Itoa(i)}
			}
		})
		var n1 string
		for _, l := range csMultiLine.FindAllStringSubmatch(string(r.Trace), -1) {
			if strings.HasPrefix(l[1], "node=1 ") {
				n1 = l[1]
			}
		}
		if n1 != "node=1 arm=0 k=3" && n1 != "node=1 arm=0 k=4" {
			t.Errorf("seed %d: node 1 %q, want arm=0 and its own crash at k 3..4 (after node 0's create and write: its create and write)", seed, n1)
		}
		if !strings.Contains(string(r.Trace), "crash scope: closed dir=/tmp/s with no crash: exit") {
			t.Errorf("seed %d: no closed line for node 0's exit", seed)
		}
	}
	t.Run("exit 3", func(t *testing.T) {
		for seed := 1; seed <= 5; seed++ {
			orphanArm(t, seed, 3)
		}
	})
	t.Run("exit 0", func(t *testing.T) {
		for seed := 1; seed <= 5; seed++ {
			orphanArm(t, seed, 0)
		}
	})
	r := csRunWith(t, "again", 1, CrashSeeded, nil, func(c *Config) { c.StopAt = 3 * time.Second })
	if strings.Contains(string(r.Trace), "crash scope: closed") {
		t.Errorf("the end of the run closed the open scope:\n%s", tail(r.Trace, 10))
	}
}

// TestCrashScopeChildOwnerExit: a child that arms a scope and then exits by
// itself (exit 0, no crash_end) closes it ("exit"), so the parent's
// crash_arm is 0, not EBUSY (kidkill covers a signal to such a child).
func TestCrashScopeChildOwnerExit(t *testing.T) {
	for seed := uint64(1); seed <= 5; seed++ {
		r := csExecRun(t, seed, "-mode", "kidown")
		m := csResult(t, r)
		if m["arm"] != "0" || csInt(t, m, "k") < 1 {
			t.Errorf("seed %d: after the owner child's own exit the parent's arm=%s k=%s, want 0 and a crash", seed, m["arm"], m["k"])
		}
		if !strings.Contains(string(r.Trace), "crash scope: closed dir=/tmp/s with no crash: exit") {
			t.Errorf("seed %d: no closed line for the child's exit", seed)
		}
	}
}

// TestCrashScopeChildEnds: a child that exits while its parent's scope is
// open leaves the scope open (the parent's crash_end crashes: k > 0); a
// child that armed and is killed by a signal closes its scope ("kill"),
// so the parent's crash_arm is 0, not EBUSY.
func TestCrashScopeChildEnds(t *testing.T) {
	for seed := uint64(1); seed <= 5; seed++ {
		r := csExecRun(t, seed, "-mode", "kidexit")
		if k := csInt(t, csResult(t, r), "k"); k < 1 || strings.Contains(string(r.Trace), "crash scope: closed") {
			t.Errorf("seed %d: k=%d after a child's exit, want the parent's own crash and no closed line", seed, k)
		}
		r = csExecRun(t, seed, "-mode", "kidkill")
		m := csResult(t, r)
		if m["arm"] != "0" || csInt(t, m, "k") < 1 {
			t.Errorf("seed %d: after the owner child's kill the parent's arm=%s k=%s, want 0 and a crash", seed, m["arm"], m["k"])
		}
		if !strings.Contains(string(r.Trace), "crash scope: closed dir=/tmp/s with no crash: kill") {
			t.Errorf("seed %d: no closed line for the child's kill", seed)
		}
	}
}

// TestCrashScopeImageAged: on a torn ext4 disk F is written unsynced at
// 1 s and the scope's candidates run on to 41 s, then 50 s pass before
// crash_end. An image taken near F's writeback (35 s on) is judged at its
// candidate's time, so the writeback is in flight and F is torn to its
// first page on some seed. An image judged at time 0 (the clone's time
// lost) never has F in flight: F is never torn (seeds 1..120: 3 torn with
// the candidate's time, none at 0).
func TestCrashScopeImageAged(t *testing.T) {
	torn := 0
	for seed := uint64(1); seed <= 120; seed++ {
		m := csResult(t, csRunWith(t, "aged", seed, CrashSeeded, nil, func(c *Config) {
			c.Disk, c.StopAt = tornExt4, 200*time.Second
		}))
		if n := csInt(t, m, "n"); n != 42 {
			t.Fatalf("seed %d: n=%d, want 42 (F's create and write, 40 directories)", seed, n)
		}
		if m["f"] == "4096" {
			torn++
		}
	}
	if torn == 0 {
		t.Error("no image torn F: an image near F's writeback was not judged at its candidate's time")
	}
}

// TestCrashImageClockAtCandidate: the held image's clock reads the virtual
// time of the candidate it follows, and stays there while the live clock
// runs on to crash_end (its crash is judged at the power loss it stands
// for: disk.FS.CrashImage).
func TestCrashImageClockAtCandidate(t *testing.T) {
	s := &Sim{}
	fs := disk.New(tornExt4, rand.New(rand.NewPCG(1, 2)))
	fs.Clock = func() int64 { return s.now }
	n := &node{name: "n0.0", fs: fs}
	s.cfg.Crash = CrashSeeded
	s.pcg = map[*rand.Rand]*rand.PCG{}
	s.crash = &simCrash{open: true, node: n, fs: fs, pick: rand.New(rand.NewPCG(3, 4))}
	s.now = int64(7 * time.Second)
	s.crashCandidate(n) // the scope's first candidate: the reservoir always keeps it
	s.now = int64(60 * time.Second)
	if c := s.crash; c.img == nil || c.k != 1 {
		t.Fatalf("no image after the first candidate (k=%d)", c.k)
	}
	if got := s.crash.img.Clock(); got != int64(7*time.Second) {
		t.Errorf("the image's clock reads %v at crash_end, want the candidate's 7s", time.Duration(got))
	}
}

// TestCrashScopeImageStreamIsRunCandidate: the image taken at a scope's
// first candidate after earlier scopes counted 5 draws from
// crashImageAt(6), the candidate's number in the run, not its number in the
// scope (1), so the images of two scopes never share a stream.
func TestCrashScopeImageStreamIsRunCandidate(t *testing.T) {
	s := &Sim{}
	s.cfg.Seed, s.cfg.Crash = 11, CrashSeeded
	s.pcg = map[*rand.Rand]*rand.PCG{}
	fs := disk.New(tornExt4, rand.New(rand.NewPCG(1, 2)))
	n := &node{name: "n0.0", fs: fs}
	s.crash = &simCrash{open: true, node: n, fs: fs, ops: 5, first: 5, pick: rand.New(rand.NewPCG(3, 4))}
	s.crashCandidate(n) // the scope's first candidate: the reservoir always keeps it
	c := s.crash
	if c.img == nil || c.k != 6 {
		t.Fatalf("no image at the scope's first candidate, run candidate 6 (k=%d)", c.k)
	}
	got := c.img.Rng().Uint64()
	if want := rand.New(rand.NewPCG(11, crashImageAt(6))).Uint64(); got != want {
		t.Errorf("the image's first draw is %x, want crashImageAt(6)'s %x (crashImageAt(1)'s is %x)", got, want, rand.New(rand.NewPCG(11, crashImageAt(1))).Uint64())
	}
}
