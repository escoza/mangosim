package host

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/internal/goenv"
	"go.escoza.com/mangosim/stdoverlay"
)

// X8: the stdoverlay "syscall" set (host/testdata/syscalltest): Flock is the
// X2 flock table behind a syscall.Flock; Statfs and UnixRights are stubs
// that the host sees.

var (
	sysOnce sync.Once
	sysW    []byte
	sysErr  error
)

// buildSets builds the wasip1 package pkg (a path relative to this
// directory) with -trimpath and the stdoverlay sets (none: a plain build).
func buildSets(pkg string, sets ...stdoverlay.Set) ([]byte, error) {
	return buildSetsEdit(pkg, nil, sets...)
}

// buildSetsEdit is buildSets with edit applied to every replaced file of the
// sets (a nil edit means no edit). It builds the wasip1 package pkg (a path
// relative to this directory) with -trimpath and the stdoverlay sets (none: a
// plain build).
func buildSetsEdit(pkg string, edit func(stdoverlay.Set, string, []byte) ([]byte, error), sets ...stdoverlay.Set) ([]byte, error) {
	dir, err := os.MkdirTemp("", "mangosim-syscalltest")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	gocmd, err := goenv.Tool()
	if err != nil {
		return nil, err
	}
	var b stdoverlay.Build
	b.Go = gocmd
	if len(sets) > 0 {
		if b, err = stdoverlay.Write(stdoverlay.Options{Go: gocmd, Edit: edit}, filepath.Join(dir, "ov"), sets...); err != nil {
			return nil, err
		}
	}
	out := filepath.Join(dir, "g.wasm")
	var flags []string
	if len(sets) > 0 {
		flags = b.Flags()
	}
	cmd := exec.Command(b.Go, append(append([]string{"build", "-trimpath", "-buildvcs=false", "-o", out}, flags...), pkg)...)
	cmd.Env = append(append(os.Environ(), b.Env...), "GOOS=wasip1", "GOARCH=wasm")
	if o, err := cmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("build %s: %v\n%s", pkg, err, o)
	}
	return os.ReadFile(out)
}

// syscallWasm builds host/testdata/syscalltest with the syscall set, once
// per process.
func syscallWasm(t *testing.T) []byte {
	t.Helper()
	sysOnce.Do(func() { sysW, sysErr = buildSets("./testdata/syscalltest", stdoverlay.Syscall) })
	if sysErr != nil {
		t.Fatal(sysErr)
	}
	return sysW
}

// syscallExecWasm builds host/testdata/syscalltest with the syscall and
// exec sets, once per process: os.Pipe is the exec set's syscall_pipe.
var (
	sysExecOnce sync.Once
	sysExecW    []byte
	sysExecErr  error
)

func syscallExecWasm(t *testing.T) []byte {
	t.Helper()
	sysExecOnce.Do(func() {
		sysExecW, sysExecErr = buildSets("./testdata/syscalltest", stdoverlay.Syscall, stdoverlay.Exec)
	})
	if sysExecErr != nil {
		t.Fatal(sysExecErr)
	}
	return sysExecW
}

func sysCfg(seed uint64, mode string) Config {
	return Config{
		RunSpec: RunSpec{
			Seed:   seed,
			Nodes:  1,
			StopAt: 30 * time.Second,
			Args:   func(int) []string { return []string{mode} },
		},
	}
}

func sysRun(t *testing.T, c Config) *Result {
	t.Helper()
	r, err := Run(syscallWasm(t), c)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// flockOrder is the order in which the two contenders acquire the lock, for
// seeds 1 to 20: seed dependent (each draws its own start delay) and
// replayable.
var flockOrder = strings.Fields("BA AB AB AB AB AB BA AB AB BA AB AB BA AB BA BA BA AB AB AB")

// TestSyscallFlockTrace: criterion 2. Two goroutines of one guest contend on
// syscall.Flock(LOCK_EX); the waiter sleeps in virtual time while the holder
// runs; a LOCK_EX|LOCK_NB attempt against a held lock is EWOULDBLOCK
// (== EAGAIN), and closing the holder's description releases it. The same
// seed gives the same TraceHash, twice in this process (the fresh-process
// run is the caller's second `go test -count=1`).
func TestSyscallFlockTrace(t *testing.T) {
	orders := map[string]bool{}
	var lines bytes.Buffer
	for seed := uint64(1); seed <= 20; seed++ {
		r := sysRun(t, sysCfg(seed, "flock"))
		got := results(r, "n0.0")
		if len(got) != 6 ||
			(got[0] != "order [A B] waited=true" && got[0] != "order [B A] waited=true") ||
			got[1] != "nb err=resource temporarily unavailable ewouldblock=true eagain=true" ||
			got[2] != "sh-vs-ex err=resource temporarily unavailable" ||
			got[3] != "after close err=<nil>" ||
			got[4] != "bad fd err=bad file descriptor" {
			t.Fatalf("seed %d: results %q\n%s", seed, got, tail(r.Trace, 30))
		}
		orders[got[0]] = true
		if want := "order [" + string(flockOrder[seed-1][0]) + " " + string(flockOrder[seed-1][1]) + "] waited=true"; got[0] != want {
			t.Errorf("seed %d: %s, golden %s", seed, got[0], want)
		}
		again := sysRun(t, sysCfg(seed, "flock"))
		if again.TraceHash != r.TraceHash || !bytes.Equal(again.Trace, r.Trace) {
			t.Fatalf("seed %d: two runs, two traces (%s vs %s)", seed, r.TraceHash, again.TraceHash)
		}
		fmt.Fprintf(&lines, "%d %s %s\n", seed, strings.Fields(got[0])[1]+strings.Fields(got[0])[2], r.TraceHash)
	}
	if len(orders) != 2 {
		t.Errorf("acquisition orders over 20 seeds: %v, want both", orders)
	}
	if *procHashes != "" {
		if err := os.WriteFile(*procHashes+".syscall", lines.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// TestSyscallStubsLenient: criterion 4, without StrictUnsupported Statfs,
// UnixRights, SetsockoptLinger, Getrusage and Mkfifo tell the host (one
// trace line each) and fail soft: ENOSYS (UnixRights: nil).
func TestSyscallStubsLenient(t *testing.T) {
	for _, c := range []struct {
		mode    string
		results []string
		calls   []string
	}{
		{"stubs", []string{"statfs err=function not implemented enosys=true", "unixrights nil=true"}, []string{"statfs", "unixrights"}},
		{"stubs2", []string{"consts SOL_SOCKET=1 SO_LINGER=13 RUSAGE_SELF=0 sizeof(Linger)=8", "linger err=function not implemented enosys=true", "rusage err=function not implemented enosys=true"}, []string{"setsockopt_linger", "getrusage"}},
		{"mkfifo", []string{"mkfifo err=function not implemented enosys=true", "mkfifo left nothing=true"}, []string{"mkfifo"}},
	} {
		r := sysRun(t, sysCfg(1, c.mode))
		if got := results(r, "n0.0"); !slices.Equal(got, c.results) {
			t.Fatalf("%s: results %q, want %q\n%s", c.mode, got, c.results, tail(r.Trace, 20))
		}
		for _, name := range c.calls {
			want := "unsupported syscall: " + name + " returns ENOSYS"
			if n := bytes.Count(r.Trace, []byte(want)); n != 1 {
				t.Errorf("%s: %d trace lines %q, want 1\n%s", c.mode, n, want, tail(r.Trace, 20))
			}
		}
		if n := bytes.Count(r.Trace, []byte("unsupported ")); n != len(c.calls) {
			t.Errorf("%s: %d unsupported lines, want %d\n%s", c.mode, n, len(c.calls), tail(r.Trace, 20))
		}
		if r.Unsupported != nil {
			t.Errorf("%s: Unsupported %+v without StrictUnsupported", c.mode, r.Unsupported)
		}
	}
}

// TestSyscallRdev: syscall.Stat_t has Rdev, and it is 0 for a file and a
// directory through os.Stat, os.Lstat and File.Stat, and after a Stat into a
// struct whose Rdev the caller set (as Linux, which always writes st_rdev).
// The host's character devices, fd 1 (File.Stat, and syscall.Fstat into a
// struct whose Rdev the caller set) and an opened /dev/null, report Linux's
// /dev/null number 1:3 (0x103). The disk holds symlinks (fs-gaps PR 2):
// Symlink succeeds, and a Stat of the link follows it to the file while the
// Lstat reads the link itself; only an open of /dev/null is served, so a
// path stat of it is still no such file or directory.
func TestSyscallRdev(t *testing.T) {
	r := sysRun(t, sysCfg(1, "rdev"))
	want := []string{
		"rdev symlink err=<nil> enosys=false",
		"rdev /f stat=0x0 lstat=0x0",
		"rdev /d stat=0x0 lstat=0x0",
		"rdev /l stat=0x0 lstat=0x0",
		"rdev fstat=0x0",
		"rdev reused err=<nil> rdev=0x0",
		"rdev stdout chardev=true rdev=0x103",
		"rdev fstat1 err=<nil> rdev=0x103",
		"rdev devnull chardev=true rdev=0x103",
		// The disk holds no /dev/null: only path_open serves it (the null
		// device), so a path stat finds nothing, as before the set.
		"rdev devnull path stat=stat /dev/null: no such file or directory",
	}
	if got := results(r, "n0.0"); !slices.Equal(got, want) {
		t.Fatalf("results\n%q\nwant\n%q\n%s", got, want, tail(r.Trace, 20))
	}
}

// TestSyscallRdevPipe: a pipe's Stat_t.Rdev is 0. The guest is built with
// the syscall and exec sets: the syscall set's Rdev rule is under test, and
// os.Pipe needs the exec set (the syscall set alone has no pipe syscall).
// The cells are not in the rdev mode because that guest is built with the
// syscall set alone, where os.Pipe returns ENOSYS.
func TestSyscallRdevPipe(t *testing.T) {
	r, err := Run(syscallExecWasm(t), sysCfg(1, "rdevpipe"))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"rdevpipe pipe err=<nil>",
		"rdevpipe stat chardev=false rdev=0x0",
		"rdevpipe fstat err=<nil> rdev=0x0",
	}
	if got := results(r, "n0.0"); !slices.Equal(got, want) {
		t.Fatalf("results\n%q\nwant\n%q\n%s", got, want, tail(r.Trace, 20))
	}
}

// TestSyscallStubsStrict: criterion 4, under StrictUnsupported the stub ends
// the guest at the call, with the name the host fixed.
func TestSyscallStubsStrict(t *testing.T) {
	for _, c := range []struct{ mode, call string }{
		{"statfs", "syscall: statfs"},
		{"unixrights", "syscall: unixrights"},
		{"stubs", "syscall: statfs"}, // the first call ends the guest
		{"linger", "syscall: setsockopt_linger"},
		{"rusage", "syscall: getrusage"},
		{"mkfifo", "syscall: mkfifo"},
	} {
		cfg := sysCfg(1, c.mode)
		cfg.StrictUnsupported = true
		r := sysRun(t, cfg)
		if r.Unsupported == nil || r.Unsupported.Call != c.call || r.Unsupported.Node != "n0.0" {
			t.Fatalf("%s: Unsupported %+v\n%s", c.mode, r.Unsupported, tail(r.Trace, 10))
		}
		if !bytes.Contains(r.Trace, []byte(fmt.Sprintf("exit %d", UnsupportedExit))) || len(results(r, "n0.0")) != 0 {
			t.Errorf("%s: the guest was not ended at the call:\n%s", c.mode, tail(r.Trace, 10))
		}
	}
}

// namesWant are the portable RESULT lines of the syscalltest "names" mode:
// what Linux answers for O_NONBLOCK on a regular file, Access, and Getpgrp,
// and what the simulated node answers too.
var namesWant = []string{
	"names nonblock open err=<nil>",
	"names nonblock write=1(<nil>) readat=1 \"x\"(<nil>)",
	"names nonblock syscallopen fd>0=true err=<nil>",
	"names access f r=ok w=ok x=eacces",
	"names access d r=ok x=ok",
	"names access missing=enoent badmode=einval",
	"names getpgrp==getpid true",
}

// TestSyscallNames: O_NONBLOCK on a regular file opens the file as without
// it (Linux's open(2) ignores the flag there), Access checks existence and
// owner bits (the disk has one user, so X_OK passes only for a directory),
// a mode bit Linux does not know is EINVAL, and Getpgrp is the caller's pid.
func TestSyscallNames(t *testing.T) {
	r := sysRun(t, sysCfg(1, "names"))
	if got := results(r, "n0.0"); !slices.Equal(got, namesWant) {
		t.Fatalf("names: results %q, want %q\n%s", got, namesWant, tail(r.Trace, 20))
	}
	if bytes.Contains(r.Trace, []byte("unsupported")) {
		t.Errorf("names mode reached a stub:\n%s", tail(r.Trace, 20))
	}
}

// TestSyscallNamesNative: namesWant is Linux's behaviour, from the same
// fixture built natively (its syscall package has the same names; the probe
// files go to a directory it may write).
func TestSyscallNamesNative(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("namesWant is Linux's behaviour")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "syscalltest")
	gocmd, err := goenv.Tool()
	if err != nil {
		t.Fatal(err)
	}
	build := exec.Command(gocmd, "build", "-o", bin, "./testdata/syscalltest")
	build.Env = append(os.Environ(), "GOOS=", "GOARCH=", "CGO_ENABLED=0")
	if o, err := build.CombinedOutput(); err != nil {
		t.Fatalf("native build: %v\n%s", err, o)
	}
	cmd := exec.Command(bin, "names")
	// A process that leads its own process group is the state the simulation
	// models for every process (no setpgid is possible there), so the native
	// run is made a group leader and Getpgrp() is its pid on both platforms.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Env = append(os.Environ(), "NAMES_DIR="+dir)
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
	if !slices.Equal(got, namesWant) {
		t.Fatalf("native results:\n%s\nwant (namesWant):\n%s", strings.Join(got, "\n"), strings.Join(namesWant, "\n"))
	}
}

// TestSyscallOverlayMutants plants one wrong version of each in-guest
// behaviour the syscall set gained and shows the guest runs that
// TestSyscallNames and TestSyscallStubsLenient hold the honest overlay to
// failing on it: Access that reports a missing file found, and an Mkfifo
// that reports success without asking the host.
func TestSyscallOverlayMutants(t *testing.T) {
	for _, c := range []struct {
		name, old, new string
		mode           string
		wantRow        string // the RESULT line of the honest overlay
	}{
		{"access-nil-on-missing",
			"\tif err := Stat(path, &st); err != nil {\n\t\treturn err\n\t}",
			"\tif err := Stat(path, &st); err != nil {\n\t\treturn nil\n\t}",
			"names", "names access missing=enoent badmode=einval"},
		{"mkfifo-returns-nil",
			"\tif e := Errno(mangosimMkfifo()); e != 0 {\n\t\treturn e\n\t}\n\treturn ENOSYS",
			"\treturn nil",
			"mkfifo", "mkfifo err=function not implemented enosys=true"},
	} {
		t.Run(c.name, func(t *testing.T) {
			const rel = "syscall/mangosim_wasip1.go"
			w, err := buildSetsEdit("./testdata/syscalltest", func(s stdoverlay.Set, r string, src []byte) ([]byte, error) {
				if r != rel {
					return src, nil
				}
				if !bytes.Contains(src, []byte(c.old)) {
					return nil, fmt.Errorf("plant %s: no single %q in %s", c.name, c.old, rel)
				}
				return bytes.Replace(src, []byte(c.old), []byte(c.new), 1), nil
			}, stdoverlay.Syscall)
			if err != nil {
				t.Fatal(err)
			}
			r, err := Run(w, sysCfg(1, c.mode))
			if err != nil {
				t.Fatal(err)
			}
			if got := results(r, "n0.0"); slices.Contains(got, c.wantRow) {
				t.Fatalf("mutant %s survived: %q still holds: results %q", c.name, c.wantRow, got)
			}
		})
	}
}

// TestSyscallFlockUsesHostTable: Flock reaches the host's flock table, not
// a stub (no "unsupported" line).
func TestSyscallFlockUsesHostTable(t *testing.T) {
	r := sysRun(t, sysCfg(1, "flock"))
	if bytes.Contains(r.Trace, []byte("unsupported")) {
		t.Errorf("flock mode reached a stub:\n%s", tail(r.Trace, 20))
	}
}

// errnoForms maps every errno text of Go's wasip1 syscall/tables_wasip1.go
// and of the syscall set's replacement (Linux's text) to "<errno N>", for
// comparing a trace of the plain build with one of the set modulo errno
// text. Longer texts come first, so "no such device or address" is not
// rewritten as "<errno 43> or address".
func errnoForms(t *testing.T) *strings.Replacer {
	t.Helper()
	goroot, gerr := goenv.GOROOT()
	if gerr != nil {
		t.Fatal(gerr)
	}
	up, err := os.ReadFile(filepath.Join(goroot, "src", "syscall", "tables_wasip1.go"))
	if err != nil {
		t.Fatal(err)
	}
	ov, err := stdoverlay.Source(stdoverlay.Syscall, "syscall/tables_wasip1.go")
	if err != nil {
		t.Fatal(err)
	}
	type form struct{ text, name string }
	var forms []form
	for _, src := range [][]byte{up, ov} {
		_, table, ok := strings.Cut(string(src), "var errorstr = [...]string{\n")
		table, _, ok2 := strings.Cut(table, "\n}\n")
		if !ok || !ok2 {
			t.Fatal("no errorstr table")
		}
		for _, line := range strings.Split(table, "\n") {
			name, val, ok := strings.Cut(strings.TrimSpace(line), ":")
			val = strings.TrimSuffix(strings.TrimSpace(val), ",")
			if val == `"Not implemented on " + runtime.GOOS` {
				val = `"Not implemented on wasip1"`
			}
			text, err := strconv.Unquote(val)
			if !ok || err != nil {
				t.Fatalf("errorstr line %q", line)
			}
			forms = append(forms, form{text, "<errno " + name + ">"})
		}
	}
	if len(forms) != 2*77 {
		t.Fatalf("%d errno texts, want 2*77", len(forms))
	}
	sort.SliceStable(forms, func(i, j int) bool { return len(forms[i].text) > len(forms[j].text) })
	var old []string
	for _, f := range forms {
		old = append(old, f.text, f.name)
	}
	return strings.NewReplacer(old...)
}

// TestSyscallSameTraces: criterion 3 for a guest that never calls the three
// functions. The kv guest (net/http, three nodes, partitions and kills)
// built with the syscall set (alone, and with every set) has the same trace
// per seed as the plain build modulo errno text (the set gives Linux's
// text, so a trace that prints an error differs there and nowhere else),
// though its wasm bytes differ. hashcheck.sh is the full sweep against
// origin/main.
func TestSyscallSameTraces(t *testing.T) {
	if testing.Short() {
		t.Skip("builds guests and runs sweeps")
	}
	plain, err := buildSets("../guest")
	if err != nil {
		t.Fatal(err)
	}
	forms := errnoForms(t)
	textDiff := 0 // runs whose traces differ in errno text only
	defer func() {
		// The kv seeds print connection errors, so the comparison is not
		// vacuous: some traces must differ, in errno text only.
		if !t.Failed() && textDiff == 0 {
			t.Error("no trace differed in errno text: the set's errno table did not reach the guest")
		}
		t.Logf("%d of 8 runs differ from the plain build in errno text only", textDiff)
	}()
	for _, c := range []struct {
		name string
		sets []stdoverlay.Set
	}{
		{"syscall", []stdoverlay.Set{stdoverlay.Syscall}},
		{"all", []stdoverlay.Set{stdoverlay.Fastpath, stdoverlay.Net, stdoverlay.Exec, stdoverlay.Syscall}},
	} {
		with, err := buildSets("../guest", c.sets...)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Equal(plain, with) {
			t.Fatalf("%s: the overlay did not change the kv guest", c.name)
		}
		for seed := uint64(1); seed <= 4; seed++ {
			cf := cfg(seed, false, true)
			cf.Fast = true
			a, err := Run(plain, cf)
			if err != nil {
				t.Fatal(err)
			}
			b, err := Run(with, cf)
			if err != nil {
				t.Fatal(err)
			}
			if na, nb := forms.Replace(string(a.Trace)), forms.Replace(string(b.Trace)); na != nb {
				t.Errorf("%s: kv seed %d: trace %s plain, %s with the set, and not only in errno text", c.name, seed, a.TraceHash, b.TraceHash)
			} else if a.TraceHash != b.TraceHash {
				textDiff++
			}
		}
	}
}

// TestLinkNotSupported: the disk has no hard links, and path_link fails
// soft even under StrictUnsupported (Pebble's TestVFS ended there). A link
// that gets past Linux's checks fails with EXDEV, as across mounts: not a
// permission error (nor ErrUnsupported), so a Pebble-style LinkOrCopy falls
// back to a copy. The checks Linux makes first keep their errors (do_linkat
// order: source, target directory, existing target), and a directory
// source is EXDEV too (the mount check comes before vfs_link's EPERM).
// Nothing is created.
func TestLinkNotSupported(t *testing.T) {
	for _, strict := range []bool{false, true} {
		cfg := sysCfg(1, "link")
		cfg.StrictUnsupported = strict
		r := sysRun(t, cfg)
		const no = " unsupported=false perm=false exist=false notexist=false"
		want := []string{
			"link file: invalid cross-device link unsupported=false perm=false exist=false notexist=false",
			"link file left no target: true",
			"link into dir: invalid cross-device link unsupported=false perm=false exist=false notexist=false",
			"link missing src: no such file or directory unsupported=false perm=false exist=false notexist=true",
			"link existing dst: file exists unsupported=false perm=false exist=true notexist=false",
			"link missing dst dir: no such file or directory unsupported=false perm=false exist=false notexist=true",
			"link dst under file: not a directory" + no,
			"link dir: invalid cross-device link" + no,
			`linkorcopy err=<nil> copy="payload" readerr=<nil>`,
		}
		if got := results(r, "n0.0"); strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Fatalf("strict=%v: results\n%s\nwant\n%s\n%s", strict, strings.Join(got, "\n"), strings.Join(want, "\n"), tail(r.Trace, 20))
		}
		if r.Unsupported != nil || bytes.Contains(r.Trace, []byte("unsupported fs:")) {
			t.Errorf("strict=%v: path_link reached a stub (%+v)\n%s", strict, r.Unsupported, tail(r.Trace, 20))
		}
		if n := bytes.Count(r.Trace, []byte(": EXDEV (no hard links)")); n != 4 {
			t.Errorf("strict=%v: %d EXDEV link trace lines, want 4", strict, n)
		}
	}
}

// TestSyscallErrnoText: the syscall set gives a guest Linux's errno text
// (syscall/zerrors_linux_amd64.go), not wasip1's capitalised one, so a guest
// that matches error text (nats-server's isOutOfSpaceErr looks for "no space
// left on device") takes its Linux path. errors.Is is unchanged, and an
// ENOSPC from a full disk reaches os as an *os.PathError with the Linux text.
// An errno past the table (200) keeps upstream's "errno N" form, and
// ENOTCAPABLE (no Linux errno) its wasip1 text.
func TestSyscallErrnoText(t *testing.T) {
	cfg := sysCfg(1, "errno")
	cfg.Disk = disk.Mode{ENOSPCProb: 1}
	r := sysRun(t, cfg)
	want := []string{
		`errno 51 "no space left on device"`,
		`errno 29 "input/output error"`,
		`errno 6 "resource temporarily unavailable"`,
		`errno 52 "function not implemented"`,
		`errno 76 "Capabilities insufficient"`,
		`errno 200 "errno 200"`,
		"is enoent=true eexist=true enotempty=true eacces=true eperm=true enosys=true enospc-exist=false",
		"write err=open /full: no space left on device pathError=true op=open enospc=true",
	}
	if got := results(r, "n0.0"); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("results\n%s\nwant\n%s\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"), tail(r.Trace, 20))
	}
	if !bytes.Contains(r.Trace, []byte("disk: ENOSPC ")) {
		t.Errorf("the host injected no ENOSPC:\n%s", tail(r.Trace, 20))
	}
}

// TestSyscallPagesize: with the syscall set a guest sees Linux's 4096-byte
// page through both os.Getpagesize and syscall.Getpagesize (os calls
// syscall, which the runtime supplies), so bbolt and boltdb pick 4096-byte
// DB pages as on Linux (upstream gives wasm's 65536 to both). The runtime
// still grows linear memory by wasm's 64 KiB pages: a 32 MiB allocation
// after the read succeeds.
func TestSyscallPagesize(t *testing.T) {
	r := sysRun(t, sysCfg(1, "pagesize"))
	want := []string{"pagesize os=4096 syscall=4096", "grew 32 MiB"}
	if got := results(r, "n0.0"); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("results\n%s\nwant\n%s\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"), tail(r.Trace, 20))
	}
}
