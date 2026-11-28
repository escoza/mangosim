package compat_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"go.escoza.com/mangosim/compat"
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

	fmt.Printf("X lutimes=%s\n", res(unix.Lutimes("/f", make([]unix.Timeval, 2))))
	var sf unix.Statfs_t
	fmt.Printf("X statfs=%s\n", res(unix.Statfs("/", &sf)))
	fmt.Printf("X kill=%s\n", res(unix.Kill(1, unix.SIGTERM)))
	pid, e := unix.Setsid()
	fmt.Printf("X setsid=%s %d\n", res(e), pid)
	_, e = unix.IoctlGetInt(fd, 0x541b)
	fmt.Printf("X fionread=%s\n", res(e))
	fmt.Println("DONE")
}
`

var (
	xsysStubOnce sync.Once
	xsysStubWasm []byte
)

func xsysStubBuild(t *testing.T) []byte {
	t.Helper()
	if testing.Short() {
		t.Skip("builds x/sys for wasip1 and runs it under the host")
	}
	const ver = "v0.49.0"
	needModuleInfo(t, ver)
	xsysStubOnce.Do(func() {
		t.Setenv("GOPROXY", "off")
		t.Setenv("GOSUMDB", "off")
		t.Setenv("GOFLAGS", "-mod=mod")
		dir := t.TempDir()
		writeFiles(t, dir, map[string]string{
			"go.mod":  "module xsysstub\n\ngo 1.24\n\nrequire golang.org/x/sys " + ver + "\n",
			"main.go": xsysStubGuest,
		})
		p := compat.PrepareGuest(goCmd, dir, "", filepath.Join(t.TempDir(), "out"))
		if p.Note != "" || len(p.Applied) != 1 {
			t.Fatalf("PrepareGuest: %+v", p)
		}
		xsysStubWasm = trimBuild(t, dir, p.Flags(), ".")
	})
	if xsysStubWasm == nil {
		t.Fatal("the guest did not build")
	}
	return xsysStubWasm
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
}

// TestXsysStubsUnderHost: Getrlimit, Setrlimit, Uname and the terminal
// ioctls answer from the host's fixed tables (with a trace line each); an
// Msync that does not start on a page boundary of its mapping is EINVAL;
// Lutimes, Statfs, Kill, Setsid and a non-terminal ioctl reach their host
// stubs, which (StrictUnsupported off) return ENOSYS from the host and trace
// "unsupported xsys: <name> returns ENOSYS". The same seed gives the same
// trace.
func TestXsysStubsUnderHost(t *testing.T) {
	r := xsysStubRun(t, false)
	want := append(append([]string(nil), xsysStubEmulated...),
		"X lutimes=ENOSYS", "X statfs=ENOSYS", "X kill=ENOSYS", "X setsid=ENOSYS -1", "X fionread=ENOSYS", "DONE")
	if got := xsysLines(r.Trace); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("guest lines:\n%s\nwant:\n%s\ntrace:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"), r.Trace)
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
	} {
		if !strings.Contains(string(r.Trace), " "+l+"\n") {
			t.Errorf("trace has no line %q", l)
		}
	}
	if r.Unsupported != nil {
		t.Errorf("Unsupported %+v without StrictUnsupported", r.Unsupported)
	}
	if again := xsysStubRun(t, false); again.TraceHash != r.TraceHash {
		t.Errorf("two runs of seed 1: %s, %s", r.TraceHash, again.TraceHash)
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
