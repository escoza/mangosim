package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"go.escoza.com/mangosim/compat"
)

// xsysStubGuestTest runs under mangosim exec. The emulated calls of the x/sys
// overlay's part D pass; each stub test calls one host stub, which ends the
// guest under mangosim exec's StrictUnsupported.
const xsysStubGuestTest = `package xsysstub

import (
	"os"
	"testing"

	"golang.org/x/sys/unix"
)

// TestRlimitUname passes: fixed host answers.
func TestRlimitUname(t *testing.T) {
	var l unix.Rlimit
	if err := unix.Getrlimit(unix.RLIMIT_NOFILE, &l); err != nil || l.Cur != 1<<20 || l.Max != 1<<20 {
		t.Fatalf("Getrlimit: %v %+v", err, l)
	}
	l.Cur = 4096
	if err := unix.Setrlimit(unix.RLIMIT_NOFILE, &l); err != nil {
		t.Fatal(err)
	}
	var u unix.Utsname
	if err := unix.Uname(&u); err != nil || string(u.Machine[:6]) != "x86_64" {
		t.Fatalf("Uname: %v %q", err, u.Machine[:])
	}
}

// TestNotATerminal passes: isatty's ioctl is ENOTTY, as under CI.
func TestNotATerminal(t *testing.T) {
	if _, err := unix.IoctlGetTermios(int(os.Stdout.Fd()), unix.TCGETS); err != unix.ENOTTY {
		t.Fatalf("IoctlGetTermios: %v, want ENOTTY", err)
	}
	if _, err := unix.IoctlGetWinsize(int(os.Stderr.Fd()), unix.TIOCGWINSZ); err != unix.ENOTTY {
		t.Fatalf("IoctlGetWinsize: %v, want ENOTTY", err)
	}
}

func TestKill(t *testing.T) {
	if err := unix.Kill(unix.Getpid(), 0); err != nil {
		t.Fatal(err)
	}
}

func TestStatfs(t *testing.T) {
	var st unix.Statfs_t
	if err := unix.Statfs("/", &st); err != nil {
		t.Fatal(err)
	}
}

func TestLutimes(t *testing.T) {
	p := t.TempDir()
	if err := unix.Lutimes(p, make([]unix.Timeval, 2)); err != nil {
		t.Fatal(err)
	}
}

// TestUtimes reaches the lutimes host stub, as dolthub/dolt's file.Touch
// does: a nil tv sets "now".
func TestUtimes(t *testing.T) {
	p := t.TempDir()
	if err := unix.Utimes(p, nil); err != nil {
		t.Fatal(err)
	}
}

func TestFionread(t *testing.T) {
	if _, err := unix.IoctlGetInt(int(os.Stdin.Fd()), 0x541b); err != nil {
		t.Fatal(err)
	}
}
`

// TestExecXsysStubs (xsys plan part D): under mangosim exec the emulated
// Getrlimit, Setrlimit, Uname and terminal ioctls pass, and a test that
// reaches a host stub (Kill, Statfs, Lutimes, Utimes, a non-terminal ioctl)
// is unsupported, with the reason naming the host's call, never a fail from
// an in-guest error. Utimes has no host import of its own and is named
// lutimes.
func TestExecXsysStubs(t *testing.T) {
	if testing.Short() {
		t.Skip("builds x/sys for wasip1")
	}
	const ver = "v0.49.0"
	out, err := exec.Command("go", "env", "GOMODCACHE").Output()
	if err != nil {
		t.Fatal(err)
	}
	info := filepath.Join(strings.TrimSpace(string(out)), "cache", "download", "golang.org", "x", "sys", "@v", ver+".info")
	if _, err := os.Stat(info); err != nil {
		t.Skipf("golang.org/x/sys@%s is not in the module cache", ver)
	}
	dir := t.TempDir()
	for name, body := range map[string]string{
		"go.mod":       "module xsysstub\n\ngo 1.24\n\nrequire golang.org/x/sys " + ver + "\n",
		"stub_test.go": xsysStubGuestTest,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("GOPROXY", "off")
	t.Setenv("GOSUMDB", "off")
	t.Setenv("GOFLAGS", "-mod=mod")
	p := compat.Prepare("go", dir, "", t.TempDir())
	if p.Note != "" || len(p.Applied) != 1 || p.Applied[0].Path != "golang.org/x/sys" {
		t.Fatalf("compat.Prepare: %+v", p)
	}
	wasm := filepath.Join(t.TempDir(), "pkg.test.wasm")
	args := append(append([]string{"test", "-c", "-trimpath", "-o", wasm}, p.Flags()...), ".")
	cmd := exec.Command("go", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go test -c: %v\n%s", err, b)
	}
	rc, so, rep := runExec(t, syscallStubDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:2", "MANGOSIM_J": "2"})
	got := classes(rep)
	for name, c := range map[string]string{
		"TestRlimitUname":  rollStablePass,
		"TestNotATerminal": rollStablePass,
		"TestKill":         rollUnsupported,
		"TestStatfs":       rollUnsupported,
		"TestLutimes":      rollUnsupported,
		"TestUtimes":       rollUnsupported,
		"TestFionread":     rollUnsupported,
	} {
		if got[name] != c {
			t.Errorf("%s: %q, want %q\n%s", name, got[name], c, so)
		}
	}
	for name, call := range map[string]string{
		"TestKill":     "xsys: kill",
		"TestStatfs":   "xsys: statfs",
		"TestLutimes":  "xsys: lutimes",
		"TestUtimes":   "xsys: lutimes",
		"TestFionread": "xsys: ioctl 0x541b",
	} {
		if tt := testByName(rep, name); tt == nil || !strings.Contains(tt.Reason, call+" is not implemented") {
			t.Errorf("%s: %+v, want a reason naming %q", name, tt, call)
		}
	}
	if rc != 3 {
		t.Errorf("exit %d, want 3 (unsupported tests)\n%s", rc, so)
	}
}
