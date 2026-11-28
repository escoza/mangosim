package compat_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"go.escoza.com/mangosim/compat"
	"go.escoza.com/mangosim/host"
)

// xsysHostGuest is a guest that uses golang.org/x/sys/unix's real calls
// (part C of the plan document): Mmap, Munmap, Msync, Flock,
// Fallocate, Fsync and Access. At boot it prints one F line per group with
// the results; then every 100 ms of virtual time, steps 0-9, one STEP line:
//
//	fa=<Fallocate growing /steps by 4096> fk=<Fallocate an allocated range>
//	wa=<write into a range Fallocate allocated at boot, never written>
//	wh=<write into a hole a growing Ftruncate left at boot>
//	ms=<store into a writable mapping, Msync MS_SYNC> fs=<Fsync>
//	fl=<Flock LOCK_EX|LOCK_NB, LOCK_UN> ac=<Access W_OK>
const xsysHostGuest = `package main

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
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
	}{{"EINVAL", unix.EINVAL}, {"ENOENT", unix.ENOENT}, {"EACCES", unix.EACCES}, {"EAGAIN", unix.EAGAIN},
		{"ENOSPC", unix.ENOSPC}, {"EROFS", unix.EROFS}, {"EIO", unix.EIO}, {"EOPNOTSUPP", unix.EOPNOTSUPP}, {"ENOMEM", unix.ENOMEM}} {
		if errors.Is(err, e.e) {
			return e.n
		}
	}
	return "other:" + err.Error()
}

func must(err error) {
	if err != nil {
		fmt.Println("ERR", err)
		os.Exit(1)
	}
}

func open(p string) int {
	fd, err := unix.Open(p, unix.O_RDWR|unix.O_CREAT, 0o644)
	must(err)
	return fd
}

func size(fd int) int64 {
	var st unix.Stat_t
	must(unix.Fstat(fd, &st))
	return st.Size
}

const (
	pg      = 65536
	allocAt = pg      // [pg, 2pg) allocated by Fallocate at boot, never written
	holeAt  = 2 * pg  // [2pg, 3pg) a hole: Ftruncate grew the file over it
)

func main() {
	start := time.Now()

	// mmap flags, then fallocate
	fd := open("/m")
	_, e1 := unix.Mmap(fd, 0, pg, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_PRIVATE)
	_, e2 := unix.Mmap(fd, 0, pg, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_SHARED|unix.MAP_ANON)
	_, e3 := unix.Mmap(fd, 100, pg, unix.PROT_READ, unix.MAP_SHARED)
	fmt.Printf("F mmapflags private=%s anon=%s offset=%s\n", res(e1), res(e2), res(e3))
	e4 := unix.Fallocate(fd, 0, 0, pg)
	e5 := unix.Fallocate(fd, unix.FALLOC_FL_KEEP_SIZE, 0, 2*pg)
	fmt.Printf("F fallocate=%s size=%d keepsize=%s\n", res(e4), size(fd), res(e5))

	// a shared writable mapping, coherent with the file both ways
	b, err := unix.Mmap(fd, 0, pg, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_SHARED)
	must(err)
	_, err = unix.Pwrite(fd, []byte("pw"), 200)
	must(err)
	push := string(b[200:202])
	copy(b[100:], "hello")
	ms := unix.Msync(b[:128], unix.MS_SYNC)
	fd2 := open("/m")
	got := make([]byte, 5)
	_, err = unix.Pread(fd2, got, 100)
	must(err)
	// outside every mapping, and page-aligned (an unaligned start is EINVAL first)
	obuf := make([]byte, 3*4096)
	other := obuf[(4096-int(uintptr(unsafe.Pointer(&obuf[0])))&4095)&4095:][:8]
	fmt.Printf("F mmap push=%s msync=%s pread=%s async=%s outside=%s munmap=%s again=%s\n", push, res(ms), got,
		res(unix.Msync(b, unix.MS_ASYNC)), res(unix.Msync(other, unix.MS_SYNC)), res(unix.Munmap(b)), res(unix.Munmap(b)))

	// flock: two open file descriptions conflict; a blocking request waits
	// in virtual time until the holder releases
	must(unix.Flock(fd, unix.LOCK_EX))
	nb := unix.Flock(fd2, unix.LOCK_EX|unix.LOCK_NB)
	var order []string
	done := make(chan struct{})
	t0 := time.Now()
	go func() {
		must(unix.Flock(fd2, unix.LOCK_EX))
		order = append(order, fmt.Sprintf("acquired@%dms", time.Since(t0).Milliseconds()))
		close(done)
	}()
	time.Sleep(10 * time.Millisecond)
	order = append(order, "release")
	must(unix.Flock(fd, unix.LOCK_UN))
	<-done
	fmt.Printf("F flock nb=%s ewouldblock=%v order=%s sh=%s\n", res(nb), errors.Is(nb, unix.EWOULDBLOCK),
		strings.Join(order, ","), res(unix.Flock(fd, unix.LOCK_SH|unix.LOCK_NB)))
	must(unix.Flock(fd2, unix.LOCK_UN))

	// access through stat
	must(unix.Mkdir("/d", 0o755))
	fmt.Printf("F access missing=%s f=%s rw=%s x=%s dir=%s bad=%s\n", res(unix.Access("/nope", unix.F_OK)),
		res(unix.Access("/m", unix.F_OK)), res(unix.Access("/m", unix.R_OK|unix.W_OK)), res(unix.Access("/m", unix.X_OK)),
		res(unix.Access("/d", unix.R_OK|unix.W_OK|unix.X_OK)), res(unix.Access("/m", 8)))
	fmt.Printf("F fsync=%s fdatasync=%s\n", res(unix.Fsync(fd)), res(unix.Fdatasync(fd)))

	// the step file: [0, 2pg) allocated, [2pg, 3pg) a hole, mapped [0, pg)
	sf := open("/steps")
	must(unix.Fallocate(sf, 0, 0, 2*pg))
	must(unix.Ftruncate(sf, 3*pg))
	must(unix.Fsync(sf))
	d, err := os.Open("/")
	must(err)
	must(d.Sync())
	sm, err := unix.Mmap(sf, 0, pg, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_SHARED)
	must(err)
	fmt.Println("READY")
	end := int64(3 * pg) // the file's size: a stat fails on a shut down disk
	for i := 0; i < 10; i++ {
		time.Sleep(time.Until(start.Add(time.Duration(i) * 100 * time.Millisecond)))
		fa := unix.Fallocate(sf, 0, end, 4096)
		if fa == nil {
			end += 4096
		}
		fk := unix.Fallocate(sf, 0, 0, 4096)
		_, wa := unix.Pwrite(sf, []byte("wa"), int64(allocAt+i*4096))
		_, wh := unix.Pwrite(sf, []byte("wh"), int64(holeAt+i*4096))
		sm[i] = byte('a' + i)
		ms := unix.Msync(sm, unix.MS_SYNC)
		fs := unix.Fsync(sf)
		fl := unix.Flock(sf, unix.LOCK_EX|unix.LOCK_NB)
		if fl == nil {
			fl = unix.Flock(sf, unix.LOCK_UN)
		}
		ac := unix.Access("/steps", unix.W_OK)
		fmt.Printf("STEP %d fa=%s fk=%s wa=%s wh=%s ms=%s fs=%s fl=%s ac=%s\n", i, res(fa), res(fk), res(wa), res(wh), res(ms), res(fs), res(fl), res(ac))
	}
	fmt.Println("DONE")
}
`

var (
	xsysHostOnce sync.Once
	xsysHostWasm []byte
)

// xsysHostBuild builds xsysHostGuest through compat.PrepareGuest, the path
// mangosim build -o uses, against x/sys v0.49.0 from the module cache.
func xsysHostBuild(t *testing.T) []byte {
	t.Helper()
	return xsysGuestBuild(t, &xsysHostOnce, &xsysHostWasm, "xsyshost", xsysHostGuest)
}

// xsysGuestBuild is the Once-built form of that for one guest source: the
// first caller builds src as module mod into *dst, later callers reuse it.
func xsysGuestBuild(t *testing.T, once *sync.Once, dst *[]byte, mod, src string) []byte {
	t.Helper()
	if testing.Short() {
		t.Skip("builds x/sys for wasip1 and runs it under the host")
	}
	const ver = "v0.49.0"
	needModuleInfo(t, ver)
	once.Do(func() {
		t.Setenv("GOPROXY", "off")
		t.Setenv("GOSUMDB", "off")
		t.Setenv("GOFLAGS", "-mod=mod")
		dir := t.TempDir()
		writeFiles(t, dir, map[string]string{
			"go.mod":  "module " + mod + "\n\ngo 1.24\n\nrequire golang.org/x/sys " + ver + "\n",
			"main.go": src,
		})
		p := compat.PrepareGuest(goCmd, dir, "", filepath.Join(t.TempDir(), "out"))
		if p.Note != "" || len(p.Applied) != 1 {
			t.Fatalf("PrepareGuest: %+v", p)
		}
		*dst = trimBuild(t, dir, p.Flags(), ".")
	})
	if *dst == nil {
		t.Fatal("the guest did not build")
	}
	return *dst
}

var reXsysLine = regexp.MustCompile(`(?m)^\S+ n0\.\d+ +\| (.*)$`)

func xsysLines(tr []byte) []string {
	var out []string
	for _, m := range reXsysLine.FindAllSubmatch(tr, -1) {
		out = append(out, string(m[1]))
	}
	return out
}

func xsysRun(t *testing.T, wasm []byte, seed uint64, faults ...host.FaultEvent) *host.Result {
	t.Helper()
	cfg := host.Config{RunSpec: host.RunSpec{Seed: seed, Nodes: 1, StopAt: 1500 * time.Millisecond, Net: host.DefaultNet()}}
	if len(faults) > 0 {
		for i := range faults {
			faults[i].ID = i
		}
		cfg.Plan = &host.Plan{Format: host.PlanFormat, Version: host.PlanVersion, Seed: seed, Faults: faults}
	}
	r, err := host.Run(wasm, cfg)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

const xsysStepOK = "fa=ok fk=ok wa=ok wh=ok ms=ok fs=ok fl=ok ac=ok"

// TestXsysMmapFlockUnderHost: the boot checks of the guest, under the
// host, without faults.
func TestXsysMmapFlockUnderHost(t *testing.T) {
	r := xsysRun(t, xsysHostBuild(t), 1)
	lines := xsysLines(r.Trace)
	want := []string{
		"F mmapflags private=EINVAL anon=EINVAL offset=EINVAL",
		"F fallocate=ok size=65536 keepsize=EOPNOTSUPP",
		"F mmap push=pw msync=ok pread=hello async=ok outside=ENOMEM munmap=ok again=EINVAL",
		"F flock nb=EAGAIN ewouldblock=true order=release,acquired@10ms sh=EAGAIN",
		"F access missing=ENOENT f=ok rw=ok x=EACCES dir=ok bad=EINVAL",
		"F fsync=ok fdatasync=ok",
		"READY",
	}
	for i := 0; i < 10; i++ {
		want = append(want, "STEP "+string(rune('0'+i))+" "+xsysStepOK)
	}
	want = append(want, "DONE")
	if strings.Join(lines, "\n") != strings.Join(want, "\n") {
		t.Fatalf("guest lines:\n%s\nwant:\n%s\ntrace:\n%s", strings.Join(lines, "\n"), strings.Join(want, "\n"), r.Trace)
	}
}

// The persistent disk states (D8) reach the calls as they reach their
// syscall counterparts (host TestDiskStatesGuest): a full disk fails the
// growing Fallocate and the write into a hole, not the write into the range
// Fallocate allocated, nor msync and fsync; a read-only filesystem fails
// every mutating call, msync included, with EROFS; a shut down one every call
// but flock (a lock table, not the disk) with EIO. The window [350 ms,
// 650 ms) holds steps 4-6.
func TestXsysDiskStates(t *testing.T) {
	wasm := xsysHostBuild(t)
	for _, tc := range []struct{ kind, want string }{
		{host.FDiskFull, "fa=ENOSPC fk=ok wa=ok wh=ENOSPC ms=ok fs=ok fl=ok ac=ok"},
		{host.FFSReadonly, "fa=EROFS fk=EROFS wa=EROFS wh=EROFS ms=EROFS fs=EROFS fl=ok ac=ok"},
		{host.FFSShutdown, "fa=EIO fk=EIO wa=EIO wh=EIO ms=EIO fs=EIO fl=ok ac=EIO"},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			r := xsysRun(t, wasm, 5, host.FaultEvent{At: host.Dur(350 * time.Millisecond), Kind: tc.kind, Nodes: []int{0}, Dur: host.Dur(300 * time.Millisecond)})
			n := 0
			for _, l := range xsysLines(r.Trace) {
				rest, ok := strings.CutPrefix(l, "STEP ")
				if !ok {
					continue
				}
				i := int(rest[0] - '0')
				want := xsysStepOK
				if i >= 4 && i <= 6 {
					want = tc.want
				}
				if got := rest[2:]; got != want {
					t.Errorf("step %d: %q, want %q", i, got, want)
				}
				n++
			}
			if n != 10 {
				t.Fatalf("%d steps\n%s", n, r.Trace)
			}
		})
	}
}

// xsysWantSeed1 is the trace hash of the guest's fault-free run with seed 1
// (go1.27.3, x/sys v0.49.0). It pins every host call the overlay makes and
// its trace line; regenerate it only for an intended change of the overlay,
// the guest or the host, and say why in the commit.
const xsysWantSeed1 = "e02e6280c1a19f5c011ee09ccc3d46cac7bcd78398d7771fb7f6129e8765b2e1"

// The same seed gives the same trace, twice, and seed 1's is pinned.
func TestXsysSameSeedSameTrace(t *testing.T) {
	wasm := xsysHostBuild(t)
	for _, seed := range []uint64{1, 2} {
		a, b := xsysRun(t, wasm, seed), xsysRun(t, wasm, seed)
		if a.TraceHash != b.TraceHash || string(a.Trace) != string(b.Trace) {
			t.Fatalf("seed %d: two runs differ: %s vs %s", seed, a.TraceHash, b.TraceHash)
		}
		if seed == 1 && a.TraceHash != xsysWantSeed1 {
			p, perr := xsysKeepTrace(t, a.Trace)
			t.Errorf("seed 1 hash %s, want %s; trace kept in %q (%v)", a.TraceHash, xsysWantSeed1, p, perr)
		}
	}
}

// xsysKeepTrace writes trace to xsys-seed1.trace in a new directory under
// os.TempDir(), named after the test with a random suffix, and returns the
// path. The file stays after the run (a moved pin is regenerated from it),
// so it is never a fixed name there: parallel test shards share TMPDIR, and
// one shard's file was every shard's.
func xsysKeepTrace(t *testing.T, trace []byte) (string, error) {
	t.Helper()
	dir, err := os.MkdirTemp("", "mangosim-"+strings.ReplaceAll(t.Name(), "/", "_")+"-")
	if err != nil {
		return "", err
	}
	p := filepath.Join(dir, "xsys-seed1.trace")
	return p, os.WriteFile(p, trace, 0o644)
}

// TestXsysKeepTrace pins where a kept trace is: under os.TempDir(), in a
// directory named after the test (a subtest's slashes become underscores),
// another one on every call, holding the trace; and a TMPDIR that is not
// there is reported, not papered over.
func TestXsysKeepTrace(t *testing.T) {
	t.Run("sub/one", func(t *testing.T) {
		a, err := xsysKeepTrace(t, []byte("A"))
		if err != nil {
			t.Fatal(err)
		}
		b, err := xsysKeepTrace(t, []byte("B"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.RemoveAll(filepath.Dir(a)); os.RemoveAll(filepath.Dir(b)) })
		for p, want := range map[string]string{a: "A", b: "B"} {
			if !strings.HasPrefix(p, filepath.Join(os.TempDir(), "mangosim-TestXsysKeepTrace_sub_one-")) {
				t.Errorf("%q is not under os.TempDir(), in a directory named after the test", p)
			}
			if got, err := os.ReadFile(p); err != nil || string(got) != want {
				t.Errorf("%s holds %q, %v; want %q", p, got, err, want)
			}
		}
		if a == b {
			t.Errorf("two traces in one file: %q", a)
		}
	})
	t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "missing"))
	if p, err := xsysKeepTrace(t, nil); err == nil || p != "" {
		t.Errorf("a TMPDIR that is not there: %q, %v; want no path and the error", p, err)
	}
}
