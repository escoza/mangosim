package compat_test

import (
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/internal/goenv"
)

// xsysStubGuest calls the overlay's part D symbols (limits, uname, ioctls,
// and the host stubs) and prints one line per group. The stubs come last,
// one per line, so under StrictUnsupported the first of them ends the guest
// after every emulated line.
const xsysStubGuest = `package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"unsafe"

	"golang.org/x/sys/unix"
)

func res(err error) string {
	if err == nil {
		return "ok"
	}
	for _, e := range []struct {
		n string
		e unix.Errno
	}{{"EINVAL", unix.EINVAL}, {"EPERM", unix.EPERM}, {"ENOTTY", unix.ENOTTY}, {"EBADF", unix.EBADF},
		{"ENOSYS", unix.ENOSYS}, {"ENOMEM", unix.ENOMEM}} {
		if errors.Is(err, e.e) {
			return e.n
		}
	}
	return "other:" + err.Error()
}

func str(b []byte) string { return string(b[:bytes.IndexByte(b, 0)]) }

func main() {
	var l unix.Rlimit
	e := unix.Getrlimit(unix.RLIMIT_NOFILE, &l)
	fmt.Printf("G nofile=%s %d %d\n", res(e), l.Cur, l.Max)
	e = unix.Getrlimit(unix.RLIMIT_STACK, &l)
	fmt.Printf("G stack=%s %d inf=%v\n", res(e), l.Cur, l.Max == unix.RLIM_INFINITY)
	e = unix.Getrlimit(unix.RLIMIT_NPROC, &l)
	fmt.Printf("G nproc=%s inf=%v bad=%s neg=%s\n", res(e), l.Cur == unix.RLIM_INFINITY && l.Max == unix.RLIM_INFINITY,
		res(unix.Getrlimit(16, &l)), res(unix.Getrlimit(-1, &l)))

	set := unix.Setrlimit(unix.RLIMIT_NOFILE, &unix.Rlimit{Cur: 1024, Max: 1 << 20})
	unix.Getrlimit(unix.RLIMIT_NOFILE, &l)
	got := fmt.Sprintf("%d/%d", l.Cur, l.Max)
	inval := unix.Setrlimit(unix.RLIMIT_NOFILE, &unix.Rlimit{Cur: 10, Max: 5})
	lower := unix.Setrlimit(unix.RLIMIT_NOFILE, &unix.Rlimit{Cur: 1024, Max: 4096})
	raise := unix.Setrlimit(unix.RLIMIT_NOFILE, &unix.Rlimit{Cur: 1024, Max: 8192})
	unix.Getrlimit(unix.RLIMIT_NOFILE, &l)
	fmt.Printf("S set=%s got=%s inval=%s lower=%s raise=%s now=%d/%d\n", res(set), got, res(inval), res(lower), res(raise), l.Cur, l.Max)

	var u unix.Utsname
	e = unix.Uname(&u)
	fmt.Printf("U %s sys=%s node=%s rel=%s ver=%s mach=%s dom=%s\n", res(e), str(u.Sysname[:]), str(u.Nodename[:]),
		str(u.Release[:]), str(u.Version[:]), str(u.Machine[:]), str(u.Domainname[:]))

	f, err := os.Create("/f")
	if err != nil {
		panic(err)
	}
	fd := int(f.Fd())
	_, t1 := unix.IoctlGetTermios(1, unix.TCGETS)
	_, t2 := unix.IoctlGetWinsize(2, unix.TIOCGWINSZ)
	_, t3 := unix.IoctlGetTermios(fd, unix.TCGETS)
	t4 := unix.IoctlSetTermios(fd, unix.TCSETS, &unix.Termios{})
	t5 := unix.IoctlSetWinsize(fd, unix.TIOCSWINSZ, &unix.Winsize{})
	_, t6 := unix.IoctlGetInt(99, unix.TCGETS)
	t7 := unix.IoctlSetInt(fd, unix.TCSETS, 0)
	fmt.Printf("I stdout=%s stderr=%s file=%s set=%s winsz=%s badfd=%s setint=%s\n", res(t1), res(t2), res(t3), res(t4), res(t5), res(t6), res(t7))

	b, err := unix.Mmap(fd, 0, 8192, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_SHARED)
	if err != nil {
		panic(err)
	}
	fmt.Printf("M unaligned=%s aligned=%s whole=%s munmap=%s\n", res(unix.Msync(b[64:128], unix.MS_SYNC)),
		res(unix.Msync(b[4096:4200], unix.MS_SYNC)), res(unix.Msync(b, unix.MS_SYNC)), res(unix.Munmap(b)))
	// Linux checks the start's alignment before it looks for a mapping:
	// an unaligned range outside every mapping is EINVAL, an aligned one
	// ENOMEM.
	far := make([]byte, 3*4096)
	farAligned := far[(4096-int(uintptr(unsafe.Pointer(&far[0])))&4095)&4095:]
	fmt.Printf("N unaligned=%s aligned=%s\n", res(unix.Msync(farAligned[1:100], unix.MS_SYNC)), res(unix.Msync(farAligned[:100], unix.MS_SYNC)))
	// An empty b is EINVAL, as on Linux: x/sys passes &_zero for it, an
	// address off a page boundary, which the kernel rejects (EINVAL) before
	// its empty-range early return. Bad flags stay EINVAL first, empty or
	// not.
	fmt.Printf("O empty=%s emptybad=%s\n", res(unix.Msync(nil, unix.MS_SYNC)), res(unix.Msync(nil, unix.MS_ASYNC|unix.MS_SYNC)))
	fmt.Printf("R setbad=%s\n", res(unix.Setrlimit(16, &unix.Rlimit{Cur: 1, Max: 1})))
	fmt.Printf("L badtv=%s\n", res(unix.Lutimes("/f", nil)))
	// Utimes: nil ("now") and two values reach the host stub (below); one or
	// three values are EINVAL before it.
	fmt.Printf("V utimes1=%s utimes3=%s\n", res(unix.Utimes("/f", make([]unix.Timeval, 1))), res(unix.Utimes("/f", make([]unix.Timeval, 3))))

	fmt.Printf("X lutimes=%s\n", res(unix.Lutimes("/f", make([]unix.Timeval, 2))))
	fmt.Printf("X utimes=%s\n", res(unix.Utimes("/f", nil)))
	fmt.Printf("X utimes2=%s\n", res(unix.Utimes("/f", make([]unix.Timeval, 2))))
	var sf unix.Statfs_t
	fmt.Printf("X statfs=%s\n", res(unix.Statfs("/", &sf)))
	fmt.Printf("X kill=%s\n", res(unix.Kill(1, unix.SIGTERM)))
	pid, e := unix.Setsid()
	fmt.Printf("X setsid=%s %d\n", res(e), pid)
	_, e = unix.IoctlGetInt(fd, 0x541b)
	fmt.Printf("X fionread=%s\n", res(e))
	// Linkat with one AT_FDCWD and one real dirfd reaches the host's
	// xsys_linkat refusal (the names probe holds the ENOSYS and the
	// both-real-dirfds path; here the refusal's own trace line is counted).
	rdir, rderr := unix.Open("/", unix.O_RDONLY, 0)
	if rderr != nil {
		panic(rderr)
	}
	fmt.Printf("X linkat-mixed=%s\n", res(unix.Linkat(unix.AT_FDCWD, "/f", rdir, "f2", 0)))
	unix.Close(rdir)
	fmt.Println("DONE")
}
`

var (
	xsysStubOnce sync.Once
	xsysStubWasm []byte
)

// xsysStubBuild is xsysStubGuest, built once. Every skip check (-short, no
// x/sys in the module cache) is xsysGuestBuild's and runs before its Once:
// a skip inside the body would mark the Once done with no guest built, so
// the first test would skip and each later one fail with "the guest did not
// build" (TestXsysGuestsSkipBeforeOnce pins the order).
func xsysStubBuild(t *testing.T) []byte {
	t.Helper()
	return xsysGuestBuild(t, &xsysStubOnce, &xsysStubWasm, "xsysstub", xsysStubGuest)
}

func xsysStubRun(t *testing.T, strict bool) *host.Result {
	t.Helper()
	r, err := host.Run(xsysStubBuild(t), host.Config{RunSpec: host.RunSpec{Seed: 1, Nodes: 1, StopAt: time.Second, Net: host.DefaultNet(), StrictUnsupported: strict}})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// xsysStubEmulated are the guest's lines before its first stub call.
var xsysStubEmulated = []string{
	"G nofile=ok 1048576 1048576",
	"G stack=ok 8388608 inf=true",
	"G nproc=ok inf=true bad=EINVAL neg=EINVAL",
	"S set=ok got=1024/1048576 inval=EINVAL lower=ok raise=EPERM now=1024/4096",
	"U ok sys=Linux node=mangosim rel=6.8.0-mangosim ver=#1 SMP PREEMPT_DYNAMIC mangosim mach=x86_64 dom=(none)",
	"I stdout=ENOTTY stderr=ENOTTY file=ENOTTY set=ENOTTY winsz=ENOTTY badfd=EBADF setint=ENOTTY",
	"M unaligned=EINVAL aligned=ok whole=ok munmap=ok",
	"N unaligned=EINVAL aligned=ENOMEM",
	"O empty=EINVAL emptybad=EINVAL",
	"R setbad=EINVAL",
	"L badtv=EINVAL",
	"V utimes1=EINVAL utimes3=EINVAL",
}

// TestXsysStubsUnderHost: Getrlimit, Setrlimit, Uname and the terminal
// ioctls answer from the host's fixed tables (with a trace line each); an
// Msync that does not start on a page boundary of its mapping is EINVAL;
// Lutimes, Utimes, Statfs, Kill, Setsid and a non-terminal ioctl reach their
// host stubs, which (StrictUnsupported off) return ENOSYS from the host and
// trace "unsupported xsys: <name> returns ENOSYS". Utimes has no host import
// of its own: its two stub-reaching calls (a nil tv and two timevals) and
// Lutimes's all trace lutimes, so that line is there three times. The same
// seed gives the same trace.
func TestXsysStubsUnderHost(t *testing.T) {
	r := xsysStubRun(t, false)
	want := append(append([]string(nil), xsysStubEmulated...),
		"X lutimes=ENOSYS", "X utimes=ENOSYS", "X utimes2=ENOSYS",
		"X statfs=ENOSYS", "X kill=ENOSYS", "X setsid=ENOSYS -1", "X fionread=ENOSYS",
		"X linkat-mixed=ENOSYS", "DONE")
	if got := xsysLines(r.Trace); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("guest lines:\n%s\nwant:\n%s\ntrace:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"), r.Trace)
	}
	if n := strings.Count(string(r.Trace), " unsupported xsys: lutimes returns ENOSYS\n"); n != 3 {
		t.Errorf("%d lutimes trace lines, want 3 (Lutimes once, Utimes twice):\n%s", n, r.Trace)
	}
	for _, l := range []string{
		"xsys: getrlimit 7 = 1048576 1048576",
		"xsys: getrlimit 3 = 8388608 inf",
		"xsys: setrlimit 7 1024 1048576 = ok",
		"xsys: setrlimit 7 10 5 = EINVAL",
		"xsys: setrlimit 7 1024 8192 = EPERM",
		"xsys: getrlimit 16 = EINVAL",
		"xsys: getrlimit -1 = EINVAL",
		"xsys: setrlimit 16 = EINVAL",
		"xsys: uname",
		"xsys: ioctl 1 TCGETS = ENOTTY",
		"xsys: ioctl 2 TIOCGWINSZ = ENOTTY",
		"xsys: ioctl 99 TCGETS = EBADF",
		"unsupported xsys: lutimes returns ENOSYS",
		"unsupported xsys: statfs returns ENOSYS",
		"unsupported xsys: kill returns ENOSYS",
		"unsupported xsys: setsid returns ENOSYS",
		"unsupported xsys: ioctl 0x541b returns ENOSYS",
		"unsupported xsys: linkat returns ENOSYS",
	} {
		if !strings.Contains(string(r.Trace), " "+l+"\n") {
			t.Errorf("trace has no line %q", l)
		}
	}
	if r.Unsupported != nil {
		t.Errorf("Unsupported %+v without StrictUnsupported", r.Unsupported)
	}
	if want := []string{"rlimit", "uname"}; !slices.Equal(r.Emulated, want) {
		t.Errorf("Emulated %q, want %q (the guest read both tables)", r.Emulated, want)
	}
	if again := xsysStubRun(t, false); again.TraceHash != r.TraceHash || !slices.Equal(again.Emulated, r.Emulated) {
		t.Errorf("two runs of seed 1: %s, %s; Emulated %q, %q", r.TraceHash, again.TraceHash, r.Emulated, again.Emulated)
	}
}

// xsysPathGuest runs the emulated x/sys/unix calls its first argument names
// (a scenario of xsysPathRows, and "fork" for TestXsysEmulatedFork) and
// prints one line per call, then DONE.
const xsysPathGuest = `package main

import (
	"errors"
	"fmt"
	"os"
	"time"

	"golang.org/x/sys/unix"
)

func res(err error) string {
	if err == nil {
		return "ok"
	}
	if errors.Is(err, unix.EINVAL) {
		return "EINVAL"
	}
	if errors.Is(err, unix.EPERM) {
		return "EPERM"
	}
	return "other:" + err.Error()
}

func main() {
	var l unix.Rlimit
	one := func(name string, err error) { fmt.Printf("%s=%s\n", name, res(err)) }
	switch os.Args[1] {
	case "get-range":
		one("get", unix.Getrlimit(16, &l))
	case "get":
		one("get", unix.Getrlimit(unix.RLIMIT_NOFILE, &l))
	case "set-range":
		one("set", unix.Setrlimit(16, &unix.Rlimit{Cur: 1, Max: 1}))
	case "set-cur-above-max":
		one("set", unix.Setrlimit(unix.RLIMIT_NOFILE, &unix.Rlimit{Cur: 10, Max: 5}))
	case "set-eperm":
		one("set", unix.Setrlimit(unix.RLIMIT_NOFILE, &unix.Rlimit{Cur: 1 << 21, Max: 1 << 21}))
	case "set":
		one("set", unix.Setrlimit(unix.RLIMIT_NOFILE, &unix.Rlimit{Cur: 1024, Max: 1 << 20}))
	case "uname":
		var u unix.Utsname
		one("uname", unix.Uname(&u))
	case "raise-nofile":
		// The common pattern: read NOFILE, then try to raise it past the hard limit.
		one("get", unix.Getrlimit(unix.RLIMIT_NOFILE, &l))
		l.Max++
		one("set", unix.Setrlimit(unix.RLIMIT_NOFILE, &l))
	case "read-set-cur-above-max":
		one("get", unix.Getrlimit(unix.RLIMIT_NOFILE, &l))
		one("set", unix.Setrlimit(unix.RLIMIT_NOFILE, &unix.Rlimit{Cur: 10, Max: 5}))
	case "read-set-range":
		one("get", unix.Getrlimit(unix.RLIMIT_NOFILE, &l))
		one("set", unix.Setrlimit(16, &unix.Rlimit{Cur: 1, Max: 1}))
	case "read-get-range":
		one("get", unix.Getrlimit(unix.RLIMIT_NOFILE, &l))
		one("get", unix.Getrlimit(16, &l))
	// The other table first, then one path of each table that reads it.
	case "both-get":
		var u unix.Utsname
		one("uname", unix.Uname(&u))
		one("get", unix.Getrlimit(unix.RLIMIT_NOFILE, &l))
	case "both-set":
		var u unix.Utsname
		one("uname", unix.Uname(&u))
		one("set", unix.Setrlimit(unix.RLIMIT_NOFILE, &unix.Rlimit{Cur: 1024, Max: 1 << 20}))
	case "both-uname":
		one("get", unix.Getrlimit(unix.RLIMIT_NOFILE, &l))
		var u unix.Utsname
		one("uname", unix.Uname(&u))
	case "fork":
		one("get", unix.Getrlimit(unix.RLIMIT_NOFILE, &l))
		time.Sleep(700 * time.Millisecond)
		var u unix.Utsname
		one("uname", unix.Uname(&u))
	}
	fmt.Println("DONE")
}
`

var (
	xsysPathOnce sync.Once
	xsysPathWasm []byte
)

// xsysPathBuild is xsysPathGuest, built once, as xsysStubBuild is (skip
// checks before the Once).
func xsysPathBuild(t *testing.T) []byte {
	t.Helper()
	return xsysGuestBuild(t, &xsysPathOnce, &xsysPathWasm, "xsyspath", xsysPathGuest)
}

// xsysPathConfig is the config that runs one scenario of xsysPathGuest as
// the stub guest runs (seed 1, one node, one second).
func xsysPathConfig(scenario string) host.Config {
	return host.Config{RunSpec: host.RunSpec{Seed: 1, Nodes: 1, StopAt: time.Second, Net: host.DefaultNet(),
		Argv0: "xsyspath", Args: func(int) []string { return []string{scenario} }}}
}

func xsysPathRun(t *testing.T, scenario string) *host.Result {
	t.Helper()
	r, err := host.Run(xsysPathBuild(t), xsysPathConfig(scenario))
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// xsysBoth is Result.Emulated after the guest read both tables.
var xsysBoth = []string{"rlimit", "uname"}

// xsysPathRows: each return path of the emulated xsys host functions that a
// guest can ask x/sys/unix for (a scenario of xsysPathGuest), the lines the
// guest prints, and the tables the run then lists (host.Result.Emulated);
// nil = none.
var xsysPathRows = []struct {
	scenario string
	lines    string   // the guest's lines before DONE, joined with newlines
	emulated []string // Result.Emulated
}{
	{"get-range", "get=EINVAL", nil},
	{"get", "get=ok", []string{"rlimit"}},
	{"set-range", "set=EINVAL", nil},
	{"set-cur-above-max", "set=EINVAL", nil},
	{"set-eperm", "set=EPERM", []string{"rlimit"}},
	{"set", "set=ok", []string{"rlimit"}},
	{"uname", "uname=ok", []string{"uname"}},
	// A read, then a call that fails: the read's table stays listed.
	{"raise-nofile", "get=ok\nset=EPERM", []string{"rlimit"}},
	{"read-set-cur-above-max", "get=ok\nset=EINVAL", []string{"rlimit"}},
	{"read-set-range", "get=ok\nset=EINVAL", []string{"rlimit"}},
	{"read-get-range", "get=ok\nget=EINVAL", []string{"rlimit"}},
	// The other table first, then one path of each table that reads it: a
	// path sets its own flag and leaves the other's.
	{"both-get", "uname=ok\nget=ok", xsysBoth},
	{"both-set", "uname=ok\nset=ok", xsysBoth},
	{"both-uname", "get=ok\nuname=ok", xsysBoth},
}

// TestXsysEmulatedGuestPaths: through the overlay (a real x/sys/unix guest),
// each return path of the emulated calls leaves Result.Emulated as the host
// functions' own test pins it (TestXsysEmulatedPaths in host): a path that
// reads a table lists it, one that reads none lists nothing, and a failing
// call after a read leaves the read's table listed; after a read of the
// other table, a path that reads its own leaves both. The guest's lines pin
// that each path was taken. EFAULT has no row: x/sys/unix always passes a
// pointer into the guest's memory.
func TestXsysEmulatedGuestPaths(t *testing.T) {
	for _, r := range xsysPathRows {
		res := xsysPathRun(t, r.scenario)
		if got := strings.Join(xsysLines(res.Trace), "\n"); got != r.lines+"\nDONE" {
			t.Errorf("%s: guest lines\n%s\nwant\n%s\ntrace:\n%s", r.scenario, got, r.lines+"\nDONE", res.Trace)
			continue
		}
		if !slices.Equal(res.Emulated, r.emulated) {
			t.Errorf("%s: Emulated %q, want %q", r.scenario, res.Emulated, r.emulated)
		}
	}
}

// TestXsysEmulatedFork: the tables a guest read before a branch point are
// still listed by the run forked from the snapshot there, with the ones it
// reads after it: Snapshot.Fork copies Sim.emul with the rest of the Sim.
func TestXsysEmulatedFork(t *testing.T) {
	// The guest reads rlimit at once and uname after 700 ms; the branch
	// point (500 ms) falls in its sleep. A snapshot needs the fast path.
	c := xsysPathConfig("fork")
	c.Fast, c.Branch, c.RunSpec.StopAt = true, &host.Branch{At: 500 * time.Millisecond}, 2*time.Second
	sn, err := host.TakeSnapshot(xsysPathBuild(t), c)
	if err != nil {
		t.Fatal(err)
	}
	r, err := sn.Fork(1, nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := "get=ok\nuname=ok\nDONE"; strings.Join(xsysLines(r.Trace), "\n") != want {
		t.Errorf("fork: guest lines\n%s\nwant\n%s\ntrace:\n%s", strings.Join(xsysLines(r.Trace), "\n"), want, r.Trace)
	}
	if want := []string{"rlimit", "uname"}; !slices.Equal(r.Emulated, want) {
		t.Errorf("fork: Emulated %q, want %q (rlimit was read before the branch point)", r.Emulated, want)
	}
}

// TestXsysStubsStrict: under StrictUnsupported (what mangosim exec runs) the
// emulated calls still answer, and the first stub ends the guest; the host
// names it in Result.Unsupported.
func TestXsysStubsStrict(t *testing.T) {
	r := xsysStubRun(t, true)
	if got := xsysLines(r.Trace); strings.Join(got, "\n") != strings.Join(xsysStubEmulated, "\n") {
		t.Fatalf("guest lines:\n%s\nwant:\n%s\ntrace:\n%s", strings.Join(got, "\n"), strings.Join(xsysStubEmulated, "\n"), r.Trace)
	}
	if r.Unsupported == nil || r.Unsupported.Call != "xsys: lutimes" {
		t.Fatalf("Unsupported %+v, want the call xsys: lutimes", r.Unsupported)
	}
	if want := []string{"rlimit", "uname"}; !slices.Equal(r.Emulated, want) {
		t.Errorf("Emulated %q, want %q (the guest read both tables before the stub)", r.Emulated, want)
	}
	if !strings.Contains(string(r.Trace), "unsupported xsys: lutimes is not implemented: the host ends the guest") {
		t.Errorf("no strict trace line:\n%s", r.Trace)
	}
}

// TestXsysOverlayGo116: the overlay file compiles at the oldest language
// version it can land in. x/sys versions before go.mod (2018) count as go
// 1.16, the 2022 ones say go 1.17, and the file is compiled at the x/sys
// module's version, so min, max, clear, generics (1.18+), unsafe.SliceData
// (1.20) or unsafe.Slice (1.17) in it break those users. The same build
// with a min call added fails, so the check bites.
func TestXsysOverlayGo116(t *testing.T) {
	if testing.Short() {
		t.Skip("builds for wasip1")
	}
	src, err := os.ReadFile(xsysOverlay)
	if err != nil {
		t.Fatal(err)
	}
	build := func(body string) (string, error) {
		dir := t.TempDir()
		writeFiles(t, dir, map[string]string{
			"go.mod":                  "module xsyslang\n\ngo 1.16\n",
			"unix/mangosim_wasip1.go": body,
		})
		cmd := exec.Command(goCmd, "build", "./unix/")
		cmd.Dir = dir
		goroot, gerr := goenv.GOROOT()
		if gerr != nil {
			return "", gerr
		}
		cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm", "GOFLAGS=-mod=mod", "GOTOOLCHAIN=local", "GOROOT="+goroot)
		b, err := cmd.CombinedOutput()
		return string(b), err
	}
	if out, err := build(string(src)); err != nil {
		t.Fatalf("overlay at go 1.16: %v\n%s", err, out)
	}
	out, err := build(string(src) + "\nvar _ = min(1, 2)\n")
	if err == nil || !strings.Contains(out, "go1.21") {
		t.Fatalf("overlay plus min at go 1.16: err %v, want a go1.21 language error\n%s", err, out)
	}
}
