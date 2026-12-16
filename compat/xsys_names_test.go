package compat_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"testing/fstest"

	"go.escoza.com/mangosim/compat"
)

// xsysNamesGuest calls the names the x/sys overlay gained (syscall coverage
// round 3). Lines starting "P " are what Linux answers too, and
// TestXsysNamesNative checks them against a native run; lines starting "S "
// are where the simulation differs on purpose (the disk holds no hard links
// and no FIFOs), and the test holds each platform to its own. Files go under
// $DIR (the simulation's root when unset).
const xsysNamesGuest = `package main

import (
	"errors"
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

func res(err error) string {
	if err == nil {
		return "ok"
	}
	for _, e := range []struct {
		n string
		e unix.Errno
	}{{"EINVAL", unix.EINVAL}, {"EACCES", unix.EACCES}, {"ENOENT", unix.ENOENT}, {"EEXIST", unix.EEXIST}, {"EXDEV", unix.EXDEV},
		{"ENOSYS", unix.ENOSYS}, {"EBADF", unix.EBADF}, {"ENOTTY", unix.ENOTTY}} {
		if errors.Is(err, e.e) {
			return e.n
		}
	}
	return "other:" + err.Error()
}

func main() {
	dir := os.Getenv("DIR")
	if dir == "" {
		dir = "/"
	}
	dir += "/"

	// O_NONBLOCK on a regular file: the open succeeds and the file reads and
	// writes as without the flag, on Linux and here.
	f, err := os.OpenFile(dir+"f", os.O_RDWR|os.O_CREATE|unix.O_NONBLOCK, 0o644)
	fmt.Printf("P nonblock open=%s\n", res(err))
	if err != nil {
		os.Exit(1)
	}
	mkdirErr := os.Mkdir(dir+"d", 0o755)
	fmt.Printf("P mkdir=%s\n", res(mkdirErr))
	if mkdirErr != nil {
		os.Exit(1)
	}
	fd := f.Fd()
	n, werr := f.Write([]byte("x"))
	b := make([]byte, 1)
	n2, rerr := f.ReadAt(b, 0)
	fmt.Printf("P nonblock write=%d(%v) readat=%d %q(%v)\n", n, werr, n2, b, rerr)
	// Linux keeps O_NONBLOCK in the F_GETFL flags of the open; the
	// simulation's F_GETFL shows the WASI fdflags, which the open never
	// sets: S, and each platform is held to its own.
	v, gerr := unix.FcntlInt(fd, unix.F_GETFL, 0)
	fmt.Printf("S nonblock getfl err=%s nonblock=%v\n", res(gerr), v&unix.O_NONBLOCK == unix.O_NONBLOCK)
	// TIOCGPGRP and TIOCSPGRP are terminal requests: ENOTTY on a regular
	// file, on Linux and here (IoctlSetPointerInt is the same ioctl path).
	// Both run while the descriptor is open.
	_, err = unix.IoctlGetInt(int(fd), unix.TIOCGPGRP)
	fmt.Printf("P tiocgpgrp=%s\n", res(err))
	fmt.Printf("P tiocspgrp=%s\n", res(unix.IoctlSetPointerInt(int(fd), unix.TIOCSPGRP, unix.Getpgrp())))
	f.Close()

	// Access: existence and owner bits, the answers Linux gives a 0644 file
	// and a 0755 directory the caller owns.
	acc := func(p string, mode uint32) string { return res(unix.Access(p, mode)) }
	fmt.Printf("P access f r=%s w=%s x=%s\n", acc(dir+"f", unix.R_OK), acc(dir+"f", unix.W_OK), acc(dir+"f", unix.X_OK))
	fmt.Printf("P access d r=%s x=%s\n", acc(dir+"d", unix.R_OK), acc(dir+"d", unix.X_OK))
	fmt.Printf("P access missing=%s badmode=%s\n", acc(dir+"nope", unix.F_OK), acc(dir+"f", 8))

	// Getpgrp is the caller's pid on both (a process that never changed its
	// group leads it).
	fmt.Printf("P getpgrp own=%v\n", unix.Getpgrp() == unix.Getpid())

	// SignalName and SignalNum are the syscall package's table: pure, the
	// same answer on both.
	fmt.Printf("P signals name=%s num=%v empty=%q none=%v\n", unix.SignalName(unix.SIGTERM),
		unix.SignalNum("SIGTERM") == unix.SIGTERM, unix.SignalName(0), unix.SignalNum("SIGNOPE") == 0)

	// Chmod is the wasip1 syscall's own answer: a stat, the mode not stored,
	// so it succeeds iff the stat does.
	fmt.Printf("P chmod f=%s missing=%s\n", res(unix.Chmod(dir+"f", 0o600)), res(unix.Chmod(dir+"nope", 0o600)))

	// Link and Linkat: Linux creates the hard link; the simulated disk holds
	// no hard links, so the host's path_link answers EXDEV, exactly what
	// os.Link answers there. Each platform is held to its own: the two calls
	// agree, and the target exists iff the calls said so.
	err = os.WriteFile(dir+"src", []byte("payload"), 0o644)
	if err != nil {
		panic(err)
	}
	_ = os.Remove(dir + "link")
	_ = os.Remove(dir + "linkat")
	lerr := unix.Link(dir+"src", dir+"link")
	laerr := unix.Linkat(unix.AT_FDCWD, dir+"src", unix.AT_FDCWD, dir+"linkat", 0)
	_, lst := os.Stat(dir + "link")
	_, last := os.Stat(dir + "linkat")
	fmt.Printf("S link link=%s linkat=%s agree=%v link-target=%v linkat-target=%v\n",
		res(lerr), res(laerr), (lerr == nil) == (laerr == nil), lst == nil, last == nil)
	// a flag Linux does not know is EINVAL on both
	fmt.Printf("P linkat badflag=%s\n", res(unix.Linkat(unix.AT_FDCWD, dir+"src", unix.AT_FDCWD, dir+"x", 0x40)))
	// Linux's checks first: a missing source, an existing target
	fmt.Printf("P linkat missing-src=%s\n", res(unix.Linkat(unix.AT_FDCWD, dir+"nope", unix.AT_FDCWD, dir+"x", 0)))
	fmt.Printf("P linkat existing-dst=%s\n", res(unix.Linkat(unix.AT_FDCWD, dir+"src", unix.AT_FDCWD, dir+"d", 0)))

	// One dirfd AT_FDCWD and one an opened directory: Linux links both ways
	// round (an absolute path ignores its dirfd, a relative one is resolved
	// against it). The simulation has no working directory to name beside a
	// descriptor, so the host refuses the call, ENOSYS, never EBADF, which
	// is Linux's answer for a descriptor that is not open and AT_FDCWD is
	// not. Two real dirfds go to the host's path_link, which answers EXDEV
	// like the both-AT_FDCWD calls above.
	rdir, rderr := unix.Open(dir, unix.O_RDONLY, 0)
	if rderr != nil {
		panic(rderr)
	}
	fmt.Printf("S linkat dirs cwd-dir=%s dir-cwd=%s dir-dir=%s\n",
		res(unix.Linkat(unix.AT_FDCWD, dir+"src", rdir, "dst", 0)),
		res(unix.Linkat(rdir, "src", unix.AT_FDCWD, dir+"dst2", 0)),
		res(unix.Linkat(rdir, "src", rdir, "dst3", 0)))
	unix.Close(rdir)

	// Mkfifo: Linux creates a FIFO; the simulated disk holds none, so the
	// host refuses the call and nothing is created. S, held per platform.
	merr := unix.Mkfifo(dir+"fifo", 0o644)
	_, mst := os.Stat(dir + "fifo")
	fmt.Printf("S mkfifo err=%s left=%v\n", res(merr), mst == nil)

	fmt.Println("DONE")
}
`

// xsysNamesModule writes xsysNamesGuest as a module requiring x/sys v0.49.0
// from the module cache, and returns its directory.
func xsysNamesModule(t *testing.T) string {
	t.Helper()
	if testing.Short() {
		t.Skip("builds x/sys")
	}
	const ver = "v0.49.0"
	needModuleInfo(t, ver)
	t.Setenv("GOPROXY", "off")
	t.Setenv("GOSUMDB", "off")
	t.Setenv("GOFLAGS", "-mod=mod")
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"go.mod":  "module xsysnames\n\ngo 1.24\n\nrequire golang.org/x/sys " + ver + "\n",
		"main.go": xsysNamesGuest,
	})
	return dir
}

// TestXsysNamesUnderHost: the new names under the host, P and S lines as the
// simulation answers them, and the same seed giving the same trace (the
// calls draw nothing).
func TestXsysNamesUnderHost(t *testing.T) {
	dir := xsysNamesModule(t)
	p := compat.PrepareGuest(goCmd, dir, "", filepath.Join(t.TempDir(), "out"))
	if p.Note != "" || len(p.Applied) != 1 {
		t.Fatalf("PrepareGuest: %+v", p)
	}
	wasm := trimBuild(t, dir, p.Flags(), ".")
	r := xsysRun(t, wasm, 1)
	if got := xsysLines(r.Trace); strings.Join(got, "\n") != strings.Join(xsysNamesWant, "\n") {
		t.Fatalf("guest lines:\n%s\nwant:\n%s\ntrace:\n%s", strings.Join(got, "\n"), strings.Join(xsysNamesWant, "\n"), r.Trace)
	}
	if b := xsysRun(t, wasm, 1); b.TraceHash != r.TraceHash {
		t.Errorf("two runs of seed 1 differ: %s vs %s", r.TraceHash, b.TraceHash)
	}
}

// TestXsysNamesNative: the "P " lines are what Linux answers, from the same
// program built natively against the real x/sys, and Linux's own "S " answers
// (the hard links are created both ways round, the FIFO exists, F_GETFL shows
// O_NONBLOCK).
func TestXsysNamesNative(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("compares with Linux")
	}
	dir := xsysNamesModule(t)
	bin := filepath.Join(t.TempDir(), "native")
	cmd := exec.Command(goCmd, "build", "-o", bin, ".")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOOS=linux", "GOARCH="+runtime.GOARCH, "CGO_ENABLED=0")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("native build: %v\n%s", err, b)
	}
	run := exec.Command(bin)
	// A process that leads its own process group is the state the simulation
	// models for every process (no setpgid is possible there), so the native
	// run is made a group leader and Getpgrp() is its pid on both platforms.
	run.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	run.Env = append(os.Environ(), "DIR="+t.TempDir())
	out, err := run.CombinedOutput()
	if err != nil {
		t.Fatalf("native run: %v\n%s", err, out)
	}
	var gotP, wantP []string
	sawLink, sawFifo, sawNonblock, sawDirs := false, false, false, false
	for _, l := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(l, "P ") {
			gotP = append(gotP, l)
		}
		switch {
		case strings.HasPrefix(l, "S link "):
			if !strings.Contains(l, "link=ok linkat=ok agree=true link-target=true linkat-target=true") {
				t.Errorf("native link lines: %q", l)
			}
			sawLink = true
		case strings.HasPrefix(l, "S linkat dirs "):
			if !strings.Contains(l, "cwd-dir=ok dir-cwd=ok dir-dir=ok") {
				t.Errorf("native linkat dirfd lines: %q", l)
			}
			sawDirs = true
		case strings.HasPrefix(l, "S mkfifo "):
			if !strings.Contains(l, "err=ok left=true") {
				t.Errorf("native mkfifo line: %q", l)
			}
			sawFifo = true
		case strings.HasPrefix(l, "S nonblock "):
			if !strings.Contains(l, "err=ok nonblock=true") {
				t.Errorf("native nonblock F_GETFL line: %q", l)
			}
			sawNonblock = true
		}
	}
	if !sawLink || !sawFifo || !sawNonblock || !sawDirs {
		t.Errorf("native run missed S lines (link=%v fifo=%v nonblock=%v dirs=%v):\n%s", sawLink, sawFifo, sawNonblock, sawDirs, out)
	}
	for _, l := range xsysNamesWant {
		if strings.HasPrefix(l, "P ") {
			wantP = append(wantP, l)
		}
	}
	if strings.Join(gotP, "\n") != strings.Join(wantP, "\n") {
		t.Fatalf("native P lines:\n%s\nwant:\n%s\nfull output:\n%s", strings.Join(gotP, "\n"), strings.Join(wantP, "\n"), out)
	}
}

// xsysNamesWant is the simulation's own answer, line for line; the under-host
// test compares the whole trace against it, and the native test its P lines.
var xsysNamesWant = []string{
	"P nonblock open=ok",
	"P mkdir=ok",
	"P nonblock write=1(<nil>) readat=1 \"x\"(<nil>)",
	"S nonblock getfl err=ok nonblock=false",
	"P tiocgpgrp=ENOTTY",
	"P tiocspgrp=ENOTTY",
	"P access f r=ok w=ok x=EACCES",
	"P access d r=ok x=ok",
	"P access missing=ENOENT badmode=EINVAL",
	"P getpgrp own=true",
	"P signals name=SIGTERM num=true empty=\"\" none=true",
	"P chmod f=ok missing=ENOENT",
	"S link link=EXDEV linkat=EXDEV agree=true link-target=false linkat-target=false",
	"P linkat badflag=EINVAL",
	"P linkat missing-src=ENOENT",
	"P linkat existing-dst=EEXIST",
	"S linkat dirs cwd-dir=ENOSYS dir-cwd=ENOSYS dir-dir=EXDEV",
	"S mkfifo err=ENOSYS left=false",
	"DONE",
}

// TestXsysNamesMutants plants one wrong version of each x/sys behaviour the
// round adds and shows the same guest run that TestXsysNamesUnderHost holds
// the honest overlay to failing on it: an Mkfifo that reports success
// without asking the host, a Linkat that reports success without a link, a
// Linkat whose mixed-dirfd refusal fell through to path_link's -100 (EBADF,
// Linux's answer for a descriptor that is not open, which AT_FDCWD is not),
// and a Linkat that refuses every dirfd pair, real ones included.
func TestXsysNamesMutants(t *testing.T) {
	for _, c := range []struct {
		name, old, new, wantRow string // wantRow: the honest overlay's own line
	}{
		{"mkfifo-returns-nil",
			"func Mkfifo(path string, mode uint32) error {\n\treturn mangosimErr(mangosimXsysMkfifo())\n}",
			"func Mkfifo(path string, mode uint32) error {\n\treturn nil\n}",
			"S mkfifo err=ENOSYS left=false"},
		{"linkat-nil-without-a-link",
			"\tif cwdOld && cwdNew {\n\t\treturn syscall.Link(oldpath, newpath)\n\t}",
			"\tif cwdOld && cwdNew {\n\t\treturn nil\n\t}",
			"S link link=EXDEV linkat=EXDEV agree=true link-target=false linkat-target=false"},
		{"linkat-mixed-falls-through",
			"\tif cwdOld || cwdNew {\n\t\treturn mangosimErr(mangosimXsysLinkat())\n\t}\n",
			"",
			"S linkat dirs cwd-dir=ENOSYS dir-cwd=ENOSYS dir-dir=EXDEV"},
		{"linkat-refuses-every-pair",
			"\tif cwdOld || cwdNew {",
			"\tif true {",
			"S linkat dirs cwd-dir=ENOSYS dir-cwd=ENOSYS dir-dir=EXDEV"},
	} {
		t.Run(c.name, func(t *testing.T) {
			src, err := os.ReadFile(xsysOverlay)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(src), c.old) {
				t.Fatalf("plant %s: no single %q in %s", c.name, c.old, xsysOverlay)
			}
			compat.WithOverlayFiles(t, fstest.MapFS{
				xsysOverlay: &fstest.MapFile{Data: []byte(strings.Replace(string(src), c.old, c.new, 1))},
			})
			dir := xsysNamesModule(t)
			p := compat.PrepareGuest(goCmd, dir, "", filepath.Join(t.TempDir(), "out"))
			if p.Note != "" || len(p.Applied) != 1 {
				t.Fatalf("PrepareGuest: %+v", p)
			}
			r := xsysRun(t, trimBuild(t, dir, p.Flags(), "."), 1)
			got := xsysLines(r.Trace)
			if slices.Contains(got, c.wantRow) {
				t.Fatalf("mutant %s survived: %q still holds: lines %q", c.name, c.wantRow, got)
			}
		})
	}
}
