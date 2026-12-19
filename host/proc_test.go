package host

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"go.escoza.com/mangosim/internal/goenv"
	"go.escoza.com/mangosim/stdoverlay"
)

// X5: os/exec children as child guests of the same node
// (host/testdata/exectest, built with the stdoverlay "exec" set).

var procHashes = flag.String("proc.hashes", "", "TestProcSameSeedSameTrace: write the per-seed hashes to this file")

var (
	execOnce sync.Once
	execW    []byte
	execErr  error
)

// execWasm builds host/testdata/exectest with the exec set, once per process.
func execWasm(t *testing.T) []byte {
	t.Helper()
	execOnce.Do(func() {
		execW, execErr = buildSets("./testdata/exectest", stdoverlay.Exec)
	})
	if execErr != nil {
		t.Fatal(execErr)
	}
	return execW
}

func procCfg(seed uint64, mode string) Config {
	return Config{
		RunSpec: RunSpec{
			Seed:   seed,
			Nodes:  1,
			StopAt: 30 * time.Second,
			Argv0:  SelfExe,
			Args:   func(int) []string { return []string{mode} },
		},
	}
}

func procRun(t *testing.T, c Config) *Result {
	t.Helper()
	r, err := Run(execWasm(t), c)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// results are the guest's "RESULT ..." lines, in order, for the trace name who.
func results(r *Result, who string) []string {
	var out []string
	for _, ln := range strings.Split(string(r.Trace), "\n") {
		f := strings.Fields(ln)
		if len(f) < 3 || f[1] != who {
			continue
		}
		if _, rest, ok := strings.Cut(ln, " | RESULT "); ok {
			out = append(out, rest)
		}
	}
	return out
}

func wantResults(t *testing.T, r *Result, want ...string) {
	t.Helper()
	wantResultsOf(t, r, "n0.0", want...)
}

// wantResultsOf is wantResults for the guest process who, by trace name
// ("n0.0/p4" for a child, "n1.0" for another node).
func wantResultsOf(t *testing.T, r *Result, who string, want ...string) {
	t.Helper()
	got := results(r, who)
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("%s results:\n%s\nwant:\n%s\ntrace tail:\n%s", who, strings.Join(got, "\n"), strings.Join(want, "\n"), tail(r.Trace, 30))
	}
}

// both runs c in plain and Fast mode; the traces must be equal. Each run
// gets a wall deadline of its own: withWallLimit's ctx serves the first, and
// the second gets a fresh one of the same length, since under load it would
// otherwise get what the first left of a shared one.
func both(t *testing.T, c Config) *Result {
	t.Helper()
	d := time.Duration(0)
	if c.Ctx != nil {
		if dl, ok := c.Ctx.Deadline(); ok {
			d = time.Until(dl)
		}
	}
	a := procRun(t, c)
	c.Fast = true
	if d > 0 {
		c.Ctx = wallCtx(t, d)
	}
	b := procRun(t, c)
	if !bytes.Equal(a.Trace, b.Trace) {
		t.Fatalf("Fast changed the trace (%s vs %s)", a.TraceHash, b.TraceHash)
	}
	return a
}

func TestProcSelfExec(t *testing.T) {
	r := both(t, procCfg(1, "selfexec"))
	wantResults(t, r, `selfexec "hello from the child" <nil>`)
	for _, want := range []string{"n0.0/p4 spawn by n0.0: /mangosim/self.wasm echo hello from the child", "n0.0/p4 exit 0"} {
		if !bytes.Contains(r.Trace, []byte(want)) {
			t.Errorf("trace has no %q", want)
		}
	}
}

// TestDevFdSpawnTraced: a traced reopen passed as a child's stdio keeps
// traced (spawnProc's slot). The parent's reopen of /dev/fd/1 is a traced
// end; the child's stdout is that end, and its vio line must land in the
// child's own traced output (n0.0/<pid>), where the parent's RESULT rows
// land beside it. A slot without traced is the null device: the write
// answers its length and the line vanishes — the same class as a stdio
// reopen that lost traced, one level down the spawn.
func TestDevFdSpawnTraced(t *testing.T) {
	r := both(t, procCfg(1, "devfdstdio"))
	wantResults(t, r, `devfdstdio <nil>`)
	re := regexp.MustCompile(`(?m)^\S+ n0\.0/p\d+ +\| vio$`)
	if n := len(re.FindAllString(string(r.Trace), -1)); n != 1 {
		t.Errorf("the child's vio row appears %d times, want 1 (the child's own traced output):\n%s", n, tail(r.Trace, 30))
	}
}

// TestDevFdChildReopenTraced: a child reopens its own stdout through
// /dev/fd/1, once where that stdout is the parent's traced reopen (a
// traced slot, devfdstdio2) and once where it is the inherited stdio
// (devfdinherit). Linux prints both lines; each must land once in the
// child's traced output. A reopen of the traced slot that fell to the null
// device answers the write's length and drops the line.
func TestDevFdChildReopenTraced(t *testing.T) {
	for _, tc := range []struct{ mode, line string }{{"devfdstdio2", "vio2"}, {"devfdinherit", "vio5"}} {
		t.Run(tc.mode, func(t *testing.T) {
			r := both(t, procCfg(1, tc.mode))
			wantResults(t, r, tc.mode+` <nil>`)
			for _, l := range []string{tc.line, `vioreopen-wrote 5 <nil>`} {
				re := regexp.MustCompile(`(?m)^\S+ n0\.0/p\d+ +\| ` + l + `$`)
				if n := len(re.FindAllString(string(r.Trace), -1)); n != 1 {
					t.Errorf("the child's %q row appears %d times, want 1:\n%s", l, n, tail(r.Trace, 30))
				}
			}
		})
	}
}

// TestDevFdReopenOfReopenTraced: the main process reopens its reopen of
// /dev/fd/1 by number. Linux prints both lines; the second must land in
// the traced output as the first does.
func TestDevFdReopenOfReopenTraced(t *testing.T) {
	r := both(t, procCfg(1, "devfdreopen2"))
	wantResults(t, r, `devfdreopen2 first=5 second=5 <nil>`)
	for _, l := range []string{"vio4", "vio3"} {
		re := regexp.MustCompile(`(?m)^\S+ n0\.0 +\| ` + l + `$`)
		if n := len(re.FindAllString(string(r.Trace), -1)); n != 1 {
			t.Errorf("the %s row appears %d times, want 1:\n%s", l, n, tail(r.Trace, 30))
		}
	}
}

// TestDevFdTracedReopenChain walks the ways an fd that writes the traced
// output arises on a bare node — the reopen of the main process's fd 1 and
// fd 2, a child-style traced slot (spawnProc's copy), and a reopen of each
// of those, three levels deep — and asks each reopen in the write-only, the
// read-only and the read-write mode: every one is a traced end, as Linux's
// reopen writes where the reopened fd writes. The null device and a pipe's
// write end reopen as they did, untraced. A held traced reopen refuses the
// branch-point snapshot as a pipe does (SPEC item 9).
func TestDevFdTracedReopenChain(t *testing.T) {
	n := &node{name: "n0.0", fds: map[int32]*fdEntry{}, flags: map[int32]uint16{}, nextFD: preopenFD + 1}
	slot := n.alloc(&fdEntry{p: &pipeEnd{traced: true}}) // a child's traced stdio slot
	for _, mode := range []uint64{rightFdWrite, rightFdRead, rightFdRead | rightFdWrite} {
		for _, start := range []int32{1, 2, slot} {
			fd := start
			for depth := 1; depth <= 3; depth++ {
				got, e := n.devfdReopen(fd, mode, 0)
				if e != 0 {
					t.Fatalf("mode %#x, reopen %d of fd %d (from %d): errno %d", mode, depth, fd, start, e)
				}
				if p := n.fds[got].p; p == nil || !p.traced || p.p != nil {
					t.Fatalf("mode %#x, reopen %d of fd %d (from %d) is %+v, want a traced end", mode, depth, fd, start, n.fds[got])
				}
				fd = got
			}
		}
	}
	null := n.alloc(&fdEntry{p: &pipeEnd{}})
	if got, e := n.devfdReopen(null, rightFdWrite, 0); e != 0 || n.fds[got].p.traced || n.fds[got].p.p != nil {
		t.Errorf("the null device's reopen = %+v, errno %d; want the null device", n.fds[got], e)
	}
	pp := &pipe{readers: 1, writers: 1}
	w := n.alloc(&fdEntry{p: &pipeEnd{p: pp, write: true}})
	if got, e := n.devfdReopen(w, rightFdWrite, 0); e != 0 || n.fds[got].p.traced || n.fds[got].p.p != pp || !n.fds[got].p.write {
		t.Errorf("the pipe write end's reopen = %+v, errno %d; want a write end of the same pipe", n.fds[got], e)
	}
	held := &node{name: "n0.0", fds: map[int32]*fdEntry{}, flags: map[int32]uint16{}, nextFD: preopenFD + 1}
	held.devfdReopen(1, rightFdWrite, 0)
	s := &Sim{nodes: []*node{held}}
	if err := s.procSnapshotErr(); err == nil || !strings.Contains(err.Error(), "has a pipe open") {
		t.Errorf("procSnapshotErr with a held /dev/fd/1 reopen = %v, want the pipe refusal", err)
	}
}

func TestProcPipes(t *testing.T) {
	r := both(t, procCfg(2, "pipes"))
	got := results(r, "n0.0")
	if len(got) != 2 || !strings.HasPrefix(got[0], "pipes len=1048576 ") || !strings.HasSuffix(got[0], " err=<nil>") ||
		strings.TrimPrefix(strings.Fields(got[0])[2], "sha=") != strings.TrimPrefix(strings.Fields(got[1])[2], "sha=") {
		t.Fatalf("results %q", got)
	}
}

func TestProcStdinEOF(t *testing.T) {
	r := both(t, procCfg(3, "stdin"))
	wantResults(t, r, "stdin equal=true len=200000 err=<nil>", "stdin count=12345 err=<nil>")
}

func TestProcExitCodes(t *testing.T) {
	r := both(t, procCfg(4, "codes"))
	wantResults(t, r, "code 0 err=<nil>", "code 3 exit=3 exit status 3")
}

func TestProcKill(t *testing.T) {
	r := both(t, procCfg(5, "kill"))
	wantResults(t, r, "kill signal0=<nil>", "kill kill=<nil>",
		"kill wait=signal: killed exit=-1 signaled=true signal=9", "kill again=os: process already finished")
	for _, want := range []string{"n0.0/p4 KILL signal 9", "n0.0/p4 exit 137"} {
		if !bytes.Contains(r.Trace, []byte(want)) {
			t.Errorf("trace has no %q", want)
		}
	}
}

func TestProcPipeOnly(t *testing.T) {
	r := both(t, procCfg(6, "pipeonly"))
	wantResults(t, r, "pipeonly len=300000 equal=true err=<nil>")
}

// TestProcNonWasm: a shell script is ENOEXEC, or under StrictUnsupported
// ends the guest with Result.Unsupported "exec: testdata/hello.sh".
func TestProcNonWasm(t *testing.T) {
	c := procCfg(7, "nonwasm")
	c.Files = []File{{Path: "testdata", Dir: true}, {Path: "testdata/hello.sh", Data: []byte("#!/bin/sh\necho hello\n")}}
	r := procRun(t, c)
	wantResults(t, r, "nonwasm fork/exec testdata/hello.sh: Exec format error")
	if r.Unsupported != nil {
		t.Fatalf("Unsupported %+v without StrictUnsupported", r.Unsupported)
	}
	c.StrictUnsupported = true
	r = procRun(t, c)
	if r.Unsupported == nil || r.Unsupported.Call != "exec: testdata/hello.sh" || r.Unsupported.Node != "n0.0" {
		t.Fatalf("Unsupported %+v\n%s", r.Unsupported, tail(r.Trace, 10))
	}
	if !bytes.Contains(r.Trace, []byte(fmt.Sprintf("n0.0  exit %d", UnsupportedExit))) {
		t.Fatalf("the guest did not exit %d:\n%s", UnsupportedExit, tail(r.Trace, 10))
	}
}

// TestProcMissing: a slash path that does not exist is the host's ENOENT;
// a bare name not on $PATH is the stock LookPath error. Neither is
// unsupported.
func TestProcMissing(t *testing.T) {
	c := procCfg(8, "missing")
	c.StrictUnsupported = true
	r := procRun(t, c)
	wantResults(t, r, "missing slash fork/exec /nope/tool.wasm: No such file or directory",
		`missing path exec: "git": executable file not found in $PATH`)
	if r.Unsupported != nil {
		t.Fatalf("Unsupported %+v", r.Unsupported)
	}
}

// sysProcAttrCells is every subset of {Setsid, Setpgid, Pgid != 0}, the
// three terms of StartProcess's first refusal check, plus one cell per later
// field (Foreground, Setctty, Ctty, Noctty, Pdeathsig, Credential) and one
// pairing a field of each half: a reading of the terms that takes one for
// all of them, or leaves a pair out, refuses the wrong cells here. The name
// is the exectest "sysprocattr" mode's: "+" joins the fields the cell sets.
var sysProcAttrCells = []struct {
	name   string // the exectest "sysprocattr" mode's name for the cell
	refuse bool   // StartProcess refuses the spawn: ENOSYS, and no child
}{
	{"zero", false},
	{"setsid", true},
	{"setpgid", true},
	{"setsid+setpgid", true},
	{"pgid", true},
	{"setsid+pgid", true},
	{"setpgid+pgid", true},
	{"setsid+setpgid+pgid", true},
	{"foreground", true},
	{"setctty", true},
	{"ctty", true},
	{"noctty", true},
	{"pdeathsig", true},
	{"credential", true},
	{"setsid+credential", true},
}

// sysProcFieldOrder is the exec set's overlay mask bit order, the struct's
// field order: the order the refusal names the fields in.
var sysProcFieldOrder = []string{"setsid", "setpgid", "pgid", "foreground", "setctty", "ctty", "noctty", "pdeathsig", "credential"}

// sysProcCall is the call name of a cell's refusal: "sysprocattr" and then
// the fields the cell sets, in sysProcFieldOrder.
func sysProcCall(name string) string {
	var kept []string
	for _, f := range sysProcFieldOrder {
		for _, part := range strings.Split(name, "+") {
			if part == f {
				kept = append(kept, f)
			}
		}
	}
	return "sysprocattr " + strings.Join(kept, " ")
}

// sysProcAttrResult is the exectest "sysprocattr" mode's RESULT line for
// name: the child's echo when it spawned, or the ENOSYS of a spawn
// StartProcess refused (no output).
func sysProcAttrResult(name string, refuse bool) string {
	if refuse {
		return fmt.Sprintf("sysprocattr %s out=\"\" err=fork/exec %s: Not implemented on wasip1 enosys=true", name, SelfExe)
	}
	return fmt.Sprintf("sysprocattr %s out=%q err=<nil> enosys=false", name, name)
}

// sysProcAttrStrict runs the exectest "sysprocattr" mode with name, then
// "zero", under StrictUnsupported (plain and Fast). A refused cell ends the
// guest at its spawn, so the zero spawn behind it never runs; a cell that
// may spawn runs, and so does the zero spawn.
func sysProcAttrStrict(t *testing.T, name string, refuse bool) {
	t.Helper()
	c := procCfg(12, "sysprocattr")
	c.StrictUnsupported = true
	c.Args = func(int) []string { return []string{"sysprocattr", name, "zero"} }
	r := both(t, c)
	if !refuse {
		wantResults(t, r, sysProcAttrResult(name, false), sysProcAttrResult("zero", false))
		if r.Unsupported != nil || bytes.Contains(r.Trace, []byte("sysprocattr is not implemented")) {
			t.Fatalf("%s SysProcAttr under StrictUnsupported: Unsupported %+v\n%s", name, r.Unsupported, tail(r.Trace, 10))
		}
		return
	}
	strict := "unsupported exec: " + sysProcCall(name) + " is not implemented: the host ends the guest"
	if r.Unsupported == nil || *r.Unsupported != (Unsupported{Node: "n0.0", Call: "exec: " + sysProcCall(name)}) {
		t.Fatalf("%s: Unsupported %+v\n%s", name, r.Unsupported, tail(r.Trace, 10))
	}
	if got := results(r, "n0.0"); len(got) != 0 {
		t.Errorf("%s: results %q after the guest ended", name, got)
	}
	if !bytes.Contains(r.Trace, []byte("n0.0  "+strict)) || bytes.Contains(r.Trace, []byte(" spawn by ")) {
		t.Errorf("%s: want %q and no spawn:\n%s", name, strict, tail(r.Trace, 10))
	}
	if !bytes.Contains(r.Trace, []byte(fmt.Sprintf("n0.0  exit %d", UnsupportedExit))) {
		t.Errorf("%s: the guest did not exit %d:\n%s", name, UnsupportedExit, tail(r.Trace, 10))
	}
}

// TestProcSysProcAttr: a spawn whose SysProcAttr sets any Linux field is
// refused before anything is spawned, for every cell of sysProcAttrCells:
// ENOSYS and one "unsupported exec: sysprocattr <fields> returns ENOSYS"
// trace line each, naming the fields the cell sets in the mask's order, or
// under StrictUnsupported the end of the guest with Result.Unsupported
// "exec: sysprocattr <fields>". Only the empty SysProcAttr spawns, as a nil
// one does, in both modes. The lenient half is its own "lenient" subtest, so
// every strict cell reports by name even when the lenient half fails.
// exectest builds without the exec set too (its sysProcAttr), so the plain
// build runs first: a run of this test alone fails the same way guestsAB's
// tests do if a fixture change breaks it.
func TestProcSysProcAttr(t *testing.T) {
	guestWasmFor(t, "./testdata/exectest")
	c := procCfg(12, "sysprocattr")

	t.Run("lenient", func(t *testing.T) {
		// Lenient mode: every cell, then a nil SysProcAttr, in one guest.
		var names, want []string
		spawns := 1 // the nil SysProcAttr spawns once
		for _, cell := range sysProcAttrCells {
			names = append(names, cell.name)
			want = append(want, sysProcAttrResult(cell.name, cell.refuse))
			if !cell.refuse {
				spawns++
			}
		}
		names = append(names, "nil")
		c.Args = func(int) []string { return append([]string{"sysprocattr"}, names...) }
		r := both(t, c)
		wantResults(t, r, append(want, sysProcAttrResult("nil", false))...)
		if r.Unsupported != nil {
			t.Fatalf("Unsupported %+v without StrictUnsupported", r.Unsupported)
		}
		for _, cell := range sysProcAttrCells {
			if !cell.refuse {
				continue
			}
			line := "n0.0  unsupported exec: " + sysProcCall(cell.name) + " returns ENOSYS"
			if n := bytes.Count(r.Trace, []byte(line)); n != 1 {
				t.Errorf("%d trace lines %q, want 1\n%s", n, line, tail(r.Trace, 30))
			}
		}
		if n := bytes.Count(r.Trace, []byte(" spawn by n0.0: ")); n != spawns {
			t.Errorf("%d spawns, want %d\n%s", n, spawns, tail(r.Trace, 30))
		}
	})

	// Strict mode: every cell again, then nil.
	for _, cell := range sysProcAttrCells {
		t.Run(cell.name, func(t *testing.T) { sysProcAttrStrict(t, cell.name, cell.refuse) })
	}
	t.Run("nil", func(t *testing.T) { sysProcAttrStrict(t, "nil", false) })
}

// TestSysProcAttrMaskMutant plants the mask checking the wrong Credential
// field (the obvious mutant of a field being ignored: NoSetGroups instead of
// the pointer itself) and shows the refusal the honest overlay gives for the
// credential cell going away: the spawn the honest overlay refuses happens.
func TestSysProcAttrMaskMutant(t *testing.T) {
	const rel = "syscall/syscall_wasip1.go"
	const old = "\tif sys.Credential != nil {\n\t\tm |= sysProcCredential\n\t}"
	w, err := buildSetsEdit("./testdata/exectest", func(s stdoverlay.Set, r string, src []byte) ([]byte, error) {
		if r != rel {
			return src, nil
		}
		if !bytes.Contains(src, []byte(old)) {
			return nil, fmt.Errorf("plant: no single mask check in %s", rel)
		}
		return bytes.Replace(src, []byte(old), []byte("\tif sys.Credential != nil && sys.Credential.NoSetGroups {\n\t\tm |= sysProcCredential\n\t}"), 1), nil
	}, stdoverlay.Exec)
	if err != nil {
		t.Fatal(err)
	}
	c := procCfg(12, "sysprocattr")
	c.Args = func(int) []string { return []string{"sysprocattr", "credential"} }
	r, err := Run(w, c)
	if err != nil {
		t.Fatal(err)
	}
	got := results(r, "n0.0")
	if len(got) != 1 {
		t.Fatalf("results %q, want one line\n%s", got, tail(r.Trace, 10))
	}
	if !strings.Contains(got[0], `out="credential" err=<nil>`) {
		t.Fatalf("the mutant still refuses the spawn: result %q\n%s", got[0], tail(r.Trace, 10))
	}
}

// TestProcDiskWasm: a wasm file on the simulated disk, found through $PATH,
// compiled from the disk (plain and Fast).
func TestProcDiskWasm(t *testing.T) {
	c := procCfg(9, "diskwasm")
	c.Env = []string{"PATH=/bin"}
	c.Files = []File{{Path: "bin", Dir: true}, {Path: "bin/tool.wasm", Data: execWasm(t)}}
	r := both(t, c)
	wantResults(t, r, "diskwasm lookpath /bin/tool.wasm <nil>", `diskwasm "from disk" <nil>`)
}

// TestProcKillNode: killing a node kills its child (exit 137, fds
// released), and the restarted incarnation starts with no children.
func TestProcKillNode(t *testing.T) {
	c := procCfg(10, "longchild")
	c.Kills = []Kill{{Node: 0, At: time.Second, RestartAt: 2 * time.Second}}
	c.StopAt = 3 * time.Second
	r := both(t, c)
	tr := string(r.Trace)
	order := []string{"n0.0/p4 spawn", "n0.0  KILL", "n0.0/p4 KILL signal 9", "n0.0/p4 exit 137", "n0.0  exit 137", "n0.1  spawn", "n0.1/p4 spawn"}
	at := 0
	for _, w := range order {
		i := strings.Index(tr[at:], w)
		if i < 0 {
			t.Fatalf("trace has no %q after offset %d:\n%s", w, at, tr)
		}
		at += i + len(w)
	}
	if strings.Count(tr, "n0.0/p4 exit") != 1 {
		t.Fatalf("the old child exited more than once:\n%s", tr)
	}
	if strings.Contains(tr, "n0.0  | RESULT longchild wait") {
		t.Fatalf("the killed parent saw its child's wait return:\n%s", tr)
	}
}

// TestProcSnapshotRefused: no snapshot while a child process lives.
func TestProcSnapshotRefused(t *testing.T) {
	c := procCfg(11, "longchild")
	c.Fast = true
	c.Branch = &Branch{At: 0, Seed: 2} // the first point after the parent blocks: its child exists (the child sleeps past StopAt)
	_, err := TakeSnapshot(execWasm(t), c)
	if err == nil || !strings.Contains(err.Error(), "child processes") {
		t.Fatalf("TakeSnapshot: %v", err)
	}
}

// TestProcSameSeedSameTrace: seeds 1-20 of the racing-children guest, twice
// in this process (plain, then Fast) with identical traces; -proc.hashes
// writes "seed hash" lines so that two processes can be cmp'ed.
func TestProcSameSeedSameTrace(t *testing.T) {
	var lines bytes.Buffer
	for seed := uint64(1); seed <= 20; seed++ {
		r := both(t, procCfg(seed, "race"))
		if got := results(r, "n0.0"); len(got) != 1 || got[0] != "race a=<nil> b=<nil>" {
			t.Fatalf("seed %d: results %q", seed, got)
		}
		fmt.Fprintf(&lines, "%d %s\n", seed, r.TraceHash)
	}
	if *procHashes != "" {
		if err := os.WriteFile(*procHashes, lines.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// TestProcSeedsDiffer: the racing children interleave differently across
// seeds.
func TestProcSeedsDiffer(t *testing.T) {
	seen := map[string]bool{}
	orders := map[string]bool{}
	for seed := uint64(1); seed <= 20; seed++ {
		r := procRun(t, procCfg(seed, "race"))
		seen[r.TraceHash] = true
		var o []string
		for _, ln := range strings.Split(string(r.Trace), "\n") {
			if i := strings.Index(ln, "| chatter "); i >= 0 {
				o = append(o, ln[i+10:i+11])
			}
		}
		if len(o) != 16 {
			t.Fatalf("seed %d: %d chatter lines, want 16", seed, len(o))
		}
		orders[strings.Join(o, "")] = true
	}
	if len(seen) < 2 || len(orders) < 2 {
		t.Fatalf("%d distinct hashes, %d distinct interleavings over 20 seeds", len(seen), len(orders))
	}
}

// TestProcNoChildNoChange: the kv guest (no exec set) never reaches the new
// code: no proc trace lines, and Argv0 left unset keeps argv[0] "guest".
func TestProcNoChildNoChange(t *testing.T) {
	r := run(t, cfg(42, false, true))
	for _, bad := range []string{"/p", " pipe fd=", "spawn by"} {
		if bytes.Contains(r.Trace, []byte(bad)) {
			t.Fatalf("kv trace contains %q", bad)
		}
	}
	if (Config{}).argv0() != DefaultArgv0 {
		t.Fatal("argv0 does not default to DefaultArgv0")
	}
}

// TestProcExecutable: os.Executable in a guest built with the exec set
// (stdoverlay/_overlay/exec/os/executable_wasm.go) answers host.SelfExe's
// value for both argv[0] values mangosim gives a guest — Config.Argv0 set to
// SelfExe, and the DefaultArgv0 default, which a binary that never spawns
// keeps — and keeps the stock wasip1 error for any other argv[0].
func TestProcExecutable(t *testing.T) {
	for _, c := range []struct {
		name  string
		argv0 string
		want  string
	}{
		{"selfexe", SelfExe, "exe " + SelfExe + ` "` + SelfExe + `" <nil>`},
		{"default", "", "exe " + DefaultArgv0 + ` "` + SelfExe + `" <nil>`},
		{"other", "other.wasm", `exe other.wasm "" Executable not implemented for wasip1`},
	} {
		t.Run(c.name, func(t *testing.T) {
			cfg := procCfg(1, "exe")
			cfg.Argv0 = c.argv0
			r, err := Run(execWasm(t), cfg)
			if err != nil {
				t.Fatal(err)
			}
			wantResults(t, r, c.want)
		})
	}
}

// exitAt is the virtual time of who's "exit" trace line ("" if none).
func exitAt(r *Result, who string) string {
	for _, ln := range strings.Split(string(r.Trace), "\n") {
		if f := strings.Fields(ln); len(f) >= 3 && f[1] == who && f[2] == "exit" {
			return f[0]
		}
	}
	return ""
}

// withWallLimit makes c stop after d of wall time, so a host that stops
// advancing virtual time fails the test instead of hanging it. It builds
// the exec guest first (once per process), so the deadline it starts is
// never spent on that build (the same rule as warmSpin).
func withWallLimit(t *testing.T, c Config, d time.Duration) Config {
	execWasm(t)
	c.Ctx = wallCtx(t, d)
	return c
}

// TestProcPauseNoHang (review 134): a paused node's sleeping children
// are frozen, so their deadlines must not be the scheduler's next time:
// the clock would reach one, nothing could run, and time would stop.
func TestProcPauseNoHang(t *testing.T) {
	c := procCfg(1, "race")
	c.Pauses = []Pause{{Node: 0, At: time.Millisecond, Dur: time.Second}}
	r, err := Run(execWasm(t), withWallLimit(t, c, 15*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if got := results(r, "n0.0"); len(got) != 1 || got[0] != "race a=<nil> b=<nil>" {
		t.Fatalf("results %q\n%s", got, tail(r.Trace, 30))
	}
}

// TestProcPauseResume: a child whose deadline falls inside its node's
// pause wakes when the pause ends, exactly as the node's own timers do; a
// pause that ends before the deadline does not move it.
func TestProcPauseResume(t *testing.T) {
	for _, tc := range []struct {
		name  string
		pause []Pause
		want  string
	}{
		{"none", nil, "0.005000000"},
		{"over", []Pause{{Node: 0, At: time.Millisecond, Dur: time.Second}}, "1.001000000"},
		{"before", []Pause{{Node: 0, At: time.Millisecond, Dur: 2 * time.Millisecond}}, "0.005000000"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := procCfg(2, "sleepchild")
			c.Pauses = tc.pause
			r := both(t, withWallLimit(t, c, 30*time.Second))
			wantResults(t, r, "sleepchild <nil>")
			if got := exitAt(r, "n0.0/p4"); got != tc.want {
				t.Fatalf("child exit at %q, want %s\n%s", got, tc.want, tail(r.Trace, 20))
			}
		})
	}
}

// TestProcPauseKill: a kill (or power loss) of a paused node takes its
// frozen child with it; the restarted incarnation is not paused and its
// own child sleeps from its start.
func TestProcPauseKill(t *testing.T) {
	for _, power := range []bool{false, true} {
		t.Run(fmt.Sprint("power=", power), func(t *testing.T) {
			c := procCfg(3, "sleepchild")
			c.Pauses = []Pause{{Node: 0, At: time.Millisecond, Dur: time.Second}}
			c.Kills = []Kill{{Node: 0, At: 500 * time.Millisecond, RestartAt: 600 * time.Millisecond, PowerLoss: power}}
			c.StopAt = 3 * time.Second
			r := both(t, withWallLimit(t, c, 30*time.Second))
			if got := exitAt(r, "n0.0/p4"); got != "0.500000000" {
				t.Fatalf("old child exit at %q\n%s", got, tail(r.Trace, 30))
			}
			if got := exitAt(r, "n0.1/p4"); got != "0.605000000" {
				t.Fatalf("new child exit at %q\n%s", got, tail(r.Trace, 30))
			}
		})
	}
}

// TestProcManySpawns: the process limit counts live processes, not
// spawns: 120 children one after another all run (pids 4..123).
func TestProcManySpawns(t *testing.T) {
	r := procRun(t, withWallLimit(t, procCfg(5, "manykids"), 60*time.Second))
	wantResults(t, r, "manykids ok=120 last=<nil>")
	if exitAt(r, "n0.0/p123") == "" {
		t.Fatalf("no p123 exit\n%s", tail(r.Trace, 10))
	}
	if childStream(1, 2, 3) != 1<<48|1<<32|2<<20|3 || childStream(0, 0, maxPid) == childStream(0, 1, firstPid) {
		t.Fatal("childStream layout")
	}
}

// TestProcClockStep: a child shares its node's clocks, so a monotonic
// step brings its sleep deadline forward as it does the node's.
func TestProcClockStep(t *testing.T) {
	c := procCfg(4, "sleepchild")
	c.ClockSteps = []ClockStep{{Node: 0, At: 2 * time.Millisecond, Mono: 3 * time.Millisecond}}
	r := both(t, withWallLimit(t, c, 30*time.Second))
	wantResults(t, r, "sleepchild <nil>")
	if got := exitAt(r, "n0.0/p4"); got != "0.002000000" {
		t.Fatalf("child exit at %q, want 0.002000000\n%s", got, tail(r.Trace, 20))
	}
}

var (
	execNetOnce sync.Once
	execNetW    []byte
	execNetErr  error
)

// execNetWasm builds host/testdata/exectest with the exec and net sets,
// once per process: the net set gives the stock net package the host's
// sockets, so a dial reaches another node.
func execNetWasm(t *testing.T) []byte {
	t.Helper()
	execNetOnce.Do(func() { execNetW, execNetErr = buildSets("./testdata/exectest", stdoverlay.Net, stdoverlay.Exec) })
	if execNetErr != nil {
		t.Fatal(execNetErr)
	}
	return execNetW
}

// execNetPart is the partition of TestProcPartitionCutsChildSockets: n2,
// the exec parent's node, is cut off from n0 and n1 from 300ms to 1300ms.
var execNetPart = Partition{From: 300 * time.Millisecond, To: 1300 * time.Millisecond, Side: []int{2}}

// execNetCfg is a three-node run of execNetWasm: n1 runs netServe on port
// 7777 and n2 runs mode (netparent or netchild) against it, dialling n1 by
// its address (nodeIP). The client is on n2 on purpose: a child whose node
// id fell back to 0 or to 1 (a fixed id) is then not on its parent's node.
// n0 runs an unused netServe. A segment takes a fixed 1ms
// and nothing else faults the network; with cut, the partition is added.
func execNetCfg(mode string, cut bool) Config {
	ip := nodeIP(1)
	c := Config{
		RunSpec: RunSpec{
			Seed:   1,
			Nodes:  3,
			StopAt: 3 * time.Second,
			Argv0:  SelfExe,
			Net:    NetConfig{MinLat: time.Millisecond, MaxLat: time.Millisecond},
			Args: func(id int) []string {
				if id != 2 {
					return []string{"netserve", ":7777"}
				}
				return []string{mode, fmt.Sprintf("%d.%d.%d.%d:7777", ip[0], ip[1], ip[2], ip[3])}
			},
		},
	}
	if cut {
		c.Net.Partitions = []Partition{execNetPart}
	}
	return c
}

// execNetOpen and execNetCut are the client's RESULT lines (exectest
// netRound) without and with the partition: at= is the virtual ms since
// the run started, when it wrote the ping or read the answer.
var execNetOpen = []string{
	`net sent=1 err=<nil> at=100`,
	`net reply="ping 1" at=102`,
	`net sent=2 err=<nil> at=300`,
	`net reply="ping 2" at=302`,
	`net sent=3 err=<nil> at=500`,
	`net reply="ping 3" at=502`,
	`net sent=4 err=<nil> at=1300`,
	`net reply="ping 4" at=1302`,
	`net sent=5 err=<nil> at=2000`,
	`net reply="ping 5" at=2002`,
}

// The partition holds the pings written at 300ms (its start) and at
// 500ms: both answers come 2ms after the heal at 1300ms. The ping written
// at 1300ms (the heal) and the one at 2000ms are answered as without it.
var execNetCut = []string{
	`net sent=1 err=<nil> at=100`,
	`net reply="ping 1" at=102`,
	`net sent=2 err=<nil> at=300`,
	`net sent=3 err=<nil> at=500`,
	`net sent=4 err=<nil> at=1300`,
	`net reply="ping 2" at=1302`,
	`net reply="ping 3" at=1302`,
	`net reply="ping 4" at=1302`,
	`net sent=5 err=<nil> at=2000`,
	`net reply="ping 5" at=2002`,
}

// execNetSrvOpen and execNetSrvCut are netServe's lines (n1.0) for the
// same runs: at= is when n1 read each ping.
var execNetSrvOpen = []string{
	`netserve accepted=1 at=101`,
	`netserve got="ping 1" at=101`,
	`netserve got="ping 2" at=301`,
	`netserve got="ping 3" at=501`,
	`netserve got="ping 4" at=1301`,
	`netserve got="ping 5" at=2001`,
}

var execNetSrvCut = []string{
	`netserve accepted=1 at=101`,
	`netserve got="ping 1" at=101`,
	`netserve got="ping 2" at=1301`,
	`netserve got="ping 3" at=1301`,
	`netserve got="ping 4" at=1301`,
	`netserve got="ping 5" at=2001`,
}

// TestProcPartitionCutsChildSockets: an os/exec child is a guest of its
// parent's node, so a partition of that node cuts the child's sockets as it
// cuts the parent's own (docs/compatibility.md, Processes). n1 answers
// pings (netServe). On n2 the client is the node's guest itself (rows
// "parent", the control) or the child an exec of it starts (rows "child",
// whose lines are traced as n2.0/p4): it dials at 100ms and writes a ping
// at 100, 300, 500, 1300 and 2000ms. Without a partition (open) every ping
// is answered 2ms later. With n2 cut off from 300ms to 1300ms (cut) the
// pings written inside the cut are held until it heals, and what is
// written at the heal and after it is answered as in the open rows. Each
// row expects the same lines from the parent and from the child, the
// trace must show the hold (2 held segments under the cut, none without)
// and the client's dial under the row's own name.
func TestProcPartitionCutsChildSockets(t *testing.T) {
	wasm := execNetWasm(t)
	for _, tc := range []struct {
		name string // <client>/open or <client>/cut
		mode string // n2's guest mode
		who  string // the client's trace name
		cut  bool   // n2 is cut off from n1, 300ms to 1300ms
	}{
		{"parent/open", "netparent", "n2.0", false},
		{"parent/cut", "netparent", "n2.0", true},
		{"child/open", "netchild", "n2.0/p4", false},
		{"child/cut", "netchild", "n2.0/p4", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, server, held := execNetOpen, execNetSrvOpen, 0
			if tc.cut {
				client, server, held = execNetCut, execNetSrvCut, 2
			}
			r, err := Run(wasm, withWallLimit(t, execNetCfg(tc.mode, tc.cut), 30*time.Second))
			if err != nil {
				t.Fatal(err)
			}
			wantResultsOf(t, r, tc.who, client...)
			wantResultsOf(t, r, "n1.0", server...)
			if tc.mode == "netchild" {
				wantResultsOf(t, r, "n2.0", "netchild start=<nil>", "netchild wait=<nil>")
			}
			tr := string(r.Trace)
			if !strings.Contains(tr, fmt.Sprintf("%-5s dial n1:7777 conn=", tc.who)) {
				t.Errorf("no dial of n1:7777 by %s:\n%s", tc.who, tail(r.Trace, 40))
			}
			if n := strings.Count(tr, "held seg n2->n1 by partition until 1.3s"); n != held {
				t.Errorf("%d pings held by the partition, want %d:\n%s", n, held, tail(r.Trace, 40))
			}
		})
	}
}

// flockWant is the "flock" mode's results (host/testdata/exectest/flock.go)
// as Linux gives them: TestProcFlockNative checks them against a native
// run, and TestProcFlock requires mangosim to give the same.
var flockWant = []string{
	"flock parent ex: ok",
	"flock child ex vs parent ex: EAGAIN exit=<nil>",
	"flock child sh vs parent ex: EAGAIN exit=<nil>",
	"flock parent un: ok",
	"flock child ex, free: ok exit=<nil>",
	"flock parent ex after child exit: ok",
	"flock parent sh: ok",
	"flock child sh vs parent sh: ok exit=<nil>",
	"flock child ex vs parent sh: EAGAIN exit=<nil>",
	"flock child says: held ok",
	"flock parent ex vs child ex: EAGAIN",
	"flock child wait: signal: killed",
	"flock parent ex after child kill: ok",
	// an inherited fd is the parent's open file description: one lock,
	// held until the description's last fd closes
	"flock inherited child ex vs parent ex: ok exit=<nil>",
	"flock child ex after inherited exit: EAGAIN exit=<nil>",
	"flock inherited child sh converts: ok exit=<nil>",
	"flock child sh vs converted sh: ok exit=<nil>",
	"flock child ex vs converted sh: EAGAIN exit=<nil>",
	"flock inherited child un: ok exit=<nil>",
	"flock child ex after inherited un: ok exit=<nil>",
	"flock parent ex again: ok",
	"flock inherited holder says: held ok",
	"flock parent close: <nil>",
	"flock child ex after parent close: EAGAIN exit=<nil>",
	"flock inherited holder wait: signal: killed",
	"flock child ex after last close: ok exit=<nil>",
}

// TestProcFlock: flock(2) across processes of one node follows Linux. A
// lock belongs to the open file description, and the node incarnation has
// one lock table, so a child that opens the locked file itself conflicts
// with its parent's lock (EX vs EX, SH vs EX, EX vs SH), shares a SH lock,
// and releases what it holds when it exits or is killed. (Pebble's
// TestLock: a child acquired a lock its parent held.) A child whose stdin
// is the parent's file shares the parent's description: its EX on fd 0
// succeeds while the parent holds EX, it converts and releases the same
// lock, and the lock outlives either side's close until the last one.
func TestProcFlock(t *testing.T) {
	r := both(t, procCfg(5, "flock"))
	wantResults(t, r, flockWant...)
}

// TestProcFlockNative runs the "flock" mode natively on Linux (real
// flock(2), real child processes) and requires flockWant: the expectations
// TestProcFlock holds mangosim to are Linux's, not mangosim's own.
func TestProcFlockNative(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("flockWant is Linux's behaviour")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "exectest")
	gocmd, err := goenv.Tool()
	if err != nil {
		t.Fatal(err)
	}
	build := exec.Command(gocmd, "build", "-o", bin, "./testdata/exectest")
	build.Env = append(os.Environ(), "GOOS=", "GOARCH=", "CGO_ENABLED=0")
	if o, err := build.CombinedOutput(); err != nil {
		t.Fatalf("native build: %v\n%s", err, o)
	}
	cmd := exec.Command(bin, "flock")
	cmd.Env = append(os.Environ(), "FLOCK_DIR="+dir, "GO_WANT_HELPER_PROCESS=")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("native run: %v\n%s", err, out)
	}
	var got []string
	for _, ln := range strings.Split(string(out), "\n") {
		if rest, ok := strings.CutPrefix(ln, "RESULT "); ok {
			got = append(got, rest)
		}
	}
	if strings.Join(got, "\n") != strings.Join(flockWant, "\n") {
		t.Fatalf("native results:\n%s\nwant (flockWant):\n%s", strings.Join(got, "\n"), strings.Join(flockWant, "\n"))
	}
}
