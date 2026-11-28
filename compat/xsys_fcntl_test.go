package compat_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"go.escoza.com/mangosim/compat"
)

// xsysFcntlGuest calls unix.FcntlInt (X8 blocker 1, minio internal/disk's
// DisableDirectIO). Lines starting "P " are Linux's answers too, and
// TestXsysFcntlNative checks them against a native run; lines starting "S "
// are where the simulation differs from Linux on purpose (the access mode,
// which the host's rights do not carry, and the F_SETFL changes it refuses).
// Files go under $DIR (the simulation's root when unset).
const xsysFcntlGuest = `package main

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"golang.org/x/sys/unix"
)

const oDirect = 0x4000 // Linux's O_DIRECT (amd64 and arm64)

func res(err error) string {
	if err == nil {
		return "ok"
	}
	for _, e := range []struct {
		n string
		e unix.Errno
	}{{"EINVAL", unix.EINVAL}, {"EBADF", unix.EBADF}} {
		if errors.Is(err, e.e) {
			return e.n
		}
	}
	return "other:" + err.Error()
}

// flags names the status flags of v, without the access mode.
func flags(v int) string {
	var s []string
	for _, f := range []struct {
		n string
		b int
	}{{"append", unix.O_APPEND}, {"nonblock", unix.O_NONBLOCK}, {"sync", unix.O_SYNC}, {"direct", oDirect}} {
		if v&f.b == f.b {
			s = append(s, f.n)
		}
	}
	return "[" + strings.Join(s, ",") + "]"
}

func acc(v int) string {
	switch v & unix.O_ACCMODE {
	case unix.O_RDONLY:
		return "rdonly"
	case unix.O_WRONLY:
		return "wronly"
	}
	return "rdwr"
}

func getfl(fd uintptr) int {
	v, err := unix.FcntlInt(fd, unix.F_GETFL, 0)
	if err != nil {
		fmt.Println("ERR getfl", err)
		os.Exit(1)
	}
	return v
}

func setfl(fd uintptr, v int) string {
	_, err := unix.FcntlInt(fd, unix.F_SETFL, v)
	return res(err)
}

// open returns the descriptor of a new open file. Fd is called once: on
// wasip1 every call of os.File.Fd clears O_NONBLOCK again (the file is
// pollable there, so Fd puts it in blocking mode), which Linux's regular
// files are not.
func open(name string, flag int) uintptr {
	f, err := os.OpenFile(dir+name, flag, 0o644)
	if err != nil {
		fmt.Println("ERR open", err)
		os.Exit(1)
	}
	files = append(files, f)
	return f.Fd()
}

var files []*os.File

var dir = "/"

func main() {
	if d := os.Getenv("DIR"); d != "" {
		dir = d + "/"
	}
	rw := open("rw", os.O_RDWR|os.O_CREATE)
	ap := open("ap", os.O_WRONLY|os.O_APPEND|os.O_CREATE)
	sy := open("sy", os.O_RDWR|os.O_SYNC|os.O_CREATE)
	ro := open("rw", os.O_RDONLY)
	fmt.Printf("P getfl rw=%s ap=%s sy=%s ro=%s\n", flags(getfl(rw)), flags(getfl(ap)), flags(getfl(sy)), flags(getfl(ro)))

	// minio internal/disk DisableDirectIO: F_GETFL, clear O_DIRECT, F_SETFL
	v := getfl(rw)
	fmt.Printf("P disabledirectio=%s after=%s\n", setfl(rw, v&^oDirect), flags(getfl(rw)))

	// O_NONBLOCK on and off; the append bit kept as it is
	on := setfl(rw, getfl(rw)|unix.O_NONBLOCK)
	got := flags(getfl(rw))
	off := setfl(rw, getfl(rw)&^unix.O_NONBLOCK)
	fmt.Printf("P nonblock on=%s %s off=%s %s keepappend=%s %s\n", on, got, off, flags(getfl(rw)), setfl(ap, getfl(ap)), flags(getfl(ap)))

	_, bad := unix.FcntlInt(1<<20, unix.F_GETFL, 0)
	_, unk := unix.FcntlInt(rw, 1000, 0)
	fmt.Printf("P badfd=%s unknowncmd=%s\n", res(bad), res(unk))
	unix.Close(int(ap))
	_, closed := unix.FcntlInt(ap, unix.F_GETFL, 0)
	fmt.Printf("P closed=%s\n", res(closed))

	fmt.Printf("S acc rw=%s sy=%s ro=%s\n", acc(getfl(rw)), acc(getfl(sy)), acc(getfl(ro)))
	fmt.Printf("S setfl appendon=%s appendoff=%s direct=%s async=%s noatime=%s after=%s\n",
		setfl(rw, getfl(rw)|unix.O_APPEND), setfl(open("ap", os.O_WRONLY|os.O_APPEND), 0),
		setfl(rw, getfl(rw)|oDirect), setfl(rw, getfl(rw)|0x2000), setfl(rw, getfl(rw)|0x40000), flags(getfl(rw)))
	fmt.Println("DONE")
}
`

var xsysFcntlWant = []string{
	"P getfl rw=[] ap=[append] sy=[sync] ro=[]",
	"P disabledirectio=ok after=[]",
	"P nonblock on=ok [nonblock] off=ok [] keepappend=ok [append]",
	"P badfd=EBADF unknowncmd=EINVAL",
	"P closed=EBADF",
	"S acc rw=rdwr sy=rdwr ro=rdonly",
	"S setfl appendon=EINVAL appendoff=EINVAL direct=EINVAL async=EINVAL noatime=EINVAL after=[]",
	"DONE",
}

// xsysFcntlModule writes xsysFcntlGuest as a module requiring x/sys v0.49.0
// from the module cache, and returns its directory.
func xsysFcntlModule(t *testing.T) string {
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
		"go.mod":  "module xsysfcntl\n\ngo 1.24\n\nrequire golang.org/x/sys " + ver + "\n",
		"main.go": xsysFcntlGuest,
	})
	return dir
}

// TestXsysFcntlUnderHost: FcntlInt's F_GETFL and F_SETFL under the host, and
// the same seed gives the same trace (the calls draw nothing).
func TestXsysFcntlUnderHost(t *testing.T) {
	dir := xsysFcntlModule(t)
	p := compat.PrepareGuest(goCmd, dir, "", filepath.Join(t.TempDir(), "out"))
	if p.Note != "" || len(p.Applied) != 1 {
		t.Fatalf("PrepareGuest: %+v", p)
	}
	wasm := trimBuild(t, dir, p.Flags(), ".")
	r := xsysRun(t, wasm, 1)
	if got := xsysLines(r.Trace); strings.Join(got, "\n") != strings.Join(xsysFcntlWant, "\n") {
		t.Fatalf("guest lines:\n%s\nwant:\n%s\ntrace:\n%s", strings.Join(got, "\n"), strings.Join(xsysFcntlWant, "\n"), r.Trace)
	}
	if b := xsysRun(t, wasm, 1); b.TraceHash != r.TraceHash {
		t.Errorf("two runs of seed 1 differ: %s vs %s", r.TraceHash, b.TraceHash)
	}
}

// TestXsysFcntlNative: the "P " lines are what Linux answers, from the same
// program built natively against the real x/sys.
func TestXsysFcntlNative(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("compares with Linux")
	}
	dir := xsysFcntlModule(t)
	bin := filepath.Join(t.TempDir(), "native")
	cmd := exec.Command(goCmd, "build", "-o", bin, ".")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOOS=linux", "GOARCH="+runtime.GOARCH, "CGO_ENABLED=0")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("native build: %v\n%s", err, b)
	}
	run := exec.Command(bin)
	run.Env = append(os.Environ(), "DIR="+t.TempDir())
	out, err := run.CombinedOutput()
	if err != nil {
		t.Fatalf("native run: %v\n%s", err, out)
	}
	var got, want []string
	for _, l := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(l, "P ") {
			got = append(got, l)
		}
	}
	for _, l := range xsysFcntlWant {
		if strings.HasPrefix(l, "P ") {
			want = append(want, l)
		}
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("native P lines:\n%s\nwant:\n%s\nfull output:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"), out)
	}
}
