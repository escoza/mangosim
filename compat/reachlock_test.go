package compat_test

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/compat"
	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/host"
)

// The reach fix B lock overlays run under the host, at their versions, as
// TestX7GoleveldbStorageTests runs goleveldb's: upstream's own lock test
// where it runs in one guest (prometheus tsdb/fileutil TestLocking), else
// guest tests over the module's public API (testdata/reachlock, copied into
// the probe module) where upstream's cannot. TestReachFixBEntries only
// builds and maps these files.

// reachProbe is a probe module (x7Module) for path@ver with the entry for it
// applied: Prepare applies exactly one entry for path, that version's.
func reachProbe(t *testing.T, path, ver, pkg string) (string, compat.Prep) {
	t.Helper()
	dir := x7Module(t, path, ver, pkg)
	p := compat.Prepare(goCmd, dir, "", t.TempDir())
	if ap := appliedOf(p, path); p.Note != "" || len(ap) != 1 || ap[0].Version != ver {
		t.Fatalf("Prepare: note %q, applied %d entries for %s, want %s alone", p.Note, len(ap), path, ver)
	}
	return dir, p
}

// reachTestBinary builds, for wasip1 with p's overlay, the test binary of
// pattern: a package of the probe module, or "." for the probe itself, with
// the guest tests guests (files of testdata/reachlock) written into it.
func reachTestBinary(t *testing.T, dir string, p compat.Prep, pattern string, guests ...string) []byte {
	t.Helper()
	return reachTestBinaryVet(t, dir, p, true, pattern, guests...)
}

// reachTestBinaryVet is reachTestBinary with go test's vet of the package on
// or off. Off is for a package with a retagged file: the retag rewrites the
// //go:build line and the file keeps its // +build one, which the go command
// ignores but vet's buildtags check reports as not matching.
func reachTestBinaryVet(t *testing.T, dir string, p compat.Prep, vet bool, pattern string, guests ...string) []byte {
	t.Helper()
	for _, g := range guests {
		b, err := os.ReadFile(filepath.Join("testdata", "reachlock", g))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, g), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	out := filepath.Join(t.TempDir(), "reach.test")
	goArgs := []string{"test", "-c", "-o", out}
	if !vet {
		goArgs = append(goArgs, "-vet=off")
	}
	args := append(append(goArgs, p.Flags()...), pattern)
	if b, err := goTry(dir, []string{"GOOS=wasip1", "GOARCH=wasm"}, args...); err != nil {
		t.Fatalf("go %v: %v\n%s", args, err, b)
	}
	wasm, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	return wasm
}

// passed fails unless tr shows each test of wants passing by name.
func passed(t *testing.T, tr []byte, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !bytes.Contains(tr, []byte("--- PASS: "+want+" ")) {
			t.Errorf("%s did not pass:\n%s", want, tail(tr, 30))
		}
	}
}

// Prometheus v0.309.1's own tsdb/fileutil flock test under the host: the
// overlay's newLock takes a lock a second opener of the file cannot take
// (the second Flock fails), Release gives it up, and the file locks again.
func TestReachFixBPrometheusFlock(t *testing.T) {
	const path, ver = "github.com/prometheus/prometheus", "v0.309.1"
	pkg := path + "/tsdb/fileutil"
	dir, p := reachProbe(t, path, ver, pkg)
	passed(t, runTests(t, reachTestBinary(t, dir, p, pkg), `^TestLocking$`), "TestLocking")
}

// Pebble v1.1.5's vfs lock: the guest test of testdata/reachlock (upstream's
// TestLock spawns a second process; see the file's comment).
func TestReachFixBPebbleLock(t *testing.T) {
	const path, ver = "github.com/cockroachdb/pebble", "v1.1.5"
	pkg := path + "/vfs"
	dir, p := reachProbe(t, path, ver, pkg)
	wasm := reachTestBinary(t, dir, p, ".", "reachlock_pebble_test.go")
	passed(t, runTests(t, wasm, `^TestReachPebbleLock$`), "TestReachPebbleLock")
}

// bbolt v1.4.0 and v1.3.12: the guest tests of testdata/reachlock. The lock
// test runs for both, a read-write open each of whose later opens, the
// read-write and the read-only one, is refused with ErrTimeout while the
// first holds the lock; the alloc test only for v1.3.12, where bolt_wasm.go's
// maxAllocSize bounds the slice over a page's value: v1.4.0's uses it only
// to size the chunks of a page write (2 GiB, past maxMapSize, so never
// reached), and upstream's internal/common caps a page's slice at its own
// pageMaxAllocSize (256 MiB), which no entry replaces. The two run in a
// guest each: in one, their memory would add up (a wasm memory never
// shrinks), as in TestBboltUnitTests.
func TestReachFixBBoltLock(t *testing.T) {
	const path = "go.etcd.io/bbolt"
	for _, ver := range []string{"v1.4.0", "v1.3.12"} {
		t.Run(ver, func(t *testing.T) {
			dir, p := reachProbe(t, path, ver, path)
			wasm := reachTestBinary(t, dir, p, ".", "reachlock_bbolt_test.go")
			passed(t, runTests(t, wasm, `^TestReachBboltLock$`), "TestReachBboltLock")
			if ver == "v1.3.12" {
				passed(t, runTests(t, wasm, `^TestReachBboltAllocSize$`), "TestReachBboltAllocSize")
			}
			debug.FreeOSMemory() // the guest is done; give its memory back before the next
		})
	}
}

// bbolt v1.4.0 and v1.3.12: the read-only open shares the lock. The guest
// test of testdata/reachlock, in a guest each, as TestReachFixBBoltLock runs
// the others: two read-only opens of one database hold the lock at once, a
// read-write open with a timeout is refused with ErrTimeout while a reader
// holds it, and one succeeds once the readers close. An overlay whose
// read-only open took the exclusive lock times out at the second open.
func TestReachFixBBoltReadOnlyLock(t *testing.T) {
	const path = "go.etcd.io/bbolt"
	for _, ver := range []string{"v1.4.0", "v1.3.12"} {
		t.Run(ver, func(t *testing.T) {
			dir, p := reachProbe(t, path, ver, path)
			wasm := reachTestBinary(t, dir, p, ".", "reachlock_bbolt_test.go")
			passed(t, runTests(t, wasm, `^TestReachBboltReadOnlyLock$`), "TestReachBboltReadOnlyLock")
			debug.FreeOSMemory() // the guest is done; give its memory back before the next
		})
	}
}

// bbolt v1.4.0 and v1.3.12: a read-only open with a Timeout while a
// read-write database is open is refused with ErrTimeout, and succeeds once
// the writer has closed. The guest test of testdata/reachlock, in a guest
// each, as TestReachFixBBoltReadOnlyLock runs its own: the shared lock of a
// read-only open conflicts with the writer's exclusive one. A host flock
// that granted a shared lock beside an exclusive one would let the read-only
// Open through; TestReachBboltReadOnlyLock does not see it, since its
// read-write Opens are the only ones it expects to time out.
func TestReachFixBBoltReadOnlyVersusWriter(t *testing.T) {
	const path = "go.etcd.io/bbolt"
	for _, ver := range []string{"v1.4.0", "v1.3.12"} {
		t.Run(ver, func(t *testing.T) {
			dir, p := reachProbe(t, path, ver, path)
			wasm := reachTestBinary(t, dir, p, ".", "reachlock_bbolt_test.go")
			passed(t, runTests(t, wasm, `^TestReachBboltReadOnlyVersusWriter$`), "TestReachBboltReadOnlyVersusWriter")
			debug.FreeOSMemory() // the guest is done; give its memory back before the next
		})
	}
}

// The reach fix C overlays: the lock and mmap ones run upstream's own tests
// under the host at their versions, the stubs guest tests over their API.

// etcd client/pkg/v3 v3.5.27's own fileutil lock test under the host: the
// entry's lock_flock.go (the v3.6.4 file) lets LockFile take a new file,
// makes a second TryLockFile answer ErrLocked while the first holds it,
// releases it on Close, and lets a blocked LockFile through once the holder
// is gone.
func TestReachFixCEtcdLock(t *testing.T) {
	const path, ver = "go.etcd.io/etcd/client/pkg/v3", "v3.5.27"
	pkg := path + "/fileutil"
	dir, p := reachProbe(t, path, ver, pkg)
	passed(t, runTests(t, reachTestBinary(t, dir, p, pkg), `^TestLockAndUnlock$`), "TestLockAndUnlock")
}

// goleveldb at the release crossplane pins (v1.0.1-0.20220721030215-126854af5e6d):
// the storage tests of TestX7GoleveldbStorageTests, which run v1.0.0's.
func TestReachFixCGoleveldbStorageTests(t *testing.T) {
	goleveldbStorageTests(t, "v1.0.1-0.20220721030215-126854af5e6d")
}

// mmap-go v1.2.0's own tests under the host, with mmap_wasm.go replaced by
// mmap_unix.go for wasip1: a read-only mapping unmaps; a shared read-write
// mapping shows the file's bytes and, after Flush, the file shows the
// mapping's store; a read-write mapping of a read-only descriptor is refused;
// a mapping at a page-size offset works and an unaligned offset is an error.
// Without the entry the package builds too (upstreamBuilds) and the same
// TestUnmap fails with upstream's ENOTSUP. Not run: TestFlags (MAP_PRIVATE)
// and TestAnonymousMapping (MAP_ANON), which the host's mapping registry
// refuses with EINVAL.
func TestReachFixCMmapGo(t *testing.T) {
	const path, ver = "github.com/blevesearch/mmap-go", "v1.2.0"
	dir, p := reachProbe(t, path, ver, path)
	passed(t, runTests(t, reachTestBinary(t, dir, p, path), `^(TestUnmap|TestReadWrite|TestProtFlagsAndErr|TestNonZeroOffset)$`), "TestUnmap", "TestReadWrite", "TestProtFlagsAndErr", "TestNonZeroOffset")
	if tr := runGuest(t, reachTestBinary(t, dir, compat.Prep{}, path), `^TestUnmap$`); !bytes.Contains(tr, []byte("--- FAIL: TestUnmap")) || !bytes.Contains(tr, []byte("Not supported")) {
		t.Fatalf("without the entry: want TestUnmap to fail with ENOTSUP:\n%s", tail(tr, 30))
	}
}

// The reach fix C stubs under the host: guest tests of testdata/reachlock
// over each package's API.
func TestReachFixCStubs(t *testing.T) {
	for _, tc := range []struct{ name, path, ver, pkg, guest, test string }{
		{"pb", "github.com/cheggaaa/pb/v3", "v3.0.8", "github.com/cheggaaa/pb/v3/termutil", "reachlock_pb_test.go", "TestReachPbTerm"},
		{"moby/sys/user", "github.com/moby/sys/user", "v0.4.0", "github.com/moby/sys/user", "reachlock_mobyuser_test.go", "TestReachMobyUserLookup"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, p := reachProbe(t, tc.path, tc.ver, tc.pkg)
			passed(t, runTests(t, reachTestBinary(t, dir, p, ".", tc.guest), `^`+tc.test+`$`), tc.test)
		})
	}
}

// etcd client/pkg v3.5.27's sockopt stub under the host: the guest test of
// testdata/reachlock in package transport, written into the transport
// directory of the probe's module copy (mod/<module>@<version>), so the test
// binary is the package's own with it: setReusePort and setReuseAddress fail
// "not supported on WASM", each alone and as the SocketOpts that asks for it.
// Built with vet off, for the retagged sockopt_unix.go (reachTestBinaryVet).
func TestReachFixCEtcdSockopt(t *testing.T) {
	const path, ver = "go.etcd.io/etcd/client/pkg/v3", "v3.5.27"
	pkg := path + "/transport"
	dir := x7Module(t, path, ver, pkg)
	out := t.TempDir() // kept: the guest test goes into the copy
	p := compat.Prepare(goCmd, dir, "", out)
	if ap := appliedOf(p, path); p.Note != "" || len(ap) != 1 || ap[0].Version != ver {
		t.Fatalf("Prepare: note %q, applied %d entries for %s, want %s alone", p.Note, len(ap), path, ver)
	}
	guest, err := os.ReadFile(filepath.Join("testdata", "reachlock", "reachlock_etcdsockopt_test.go"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(out, "mod", path+"@"+ver, "transport", "reachlock_etcdsockopt_test.go"), guest, 0o644); err != nil {
		t.Fatal(err)
	}
	passed(t, runTests(t, reachTestBinaryVet(t, dir, p, false, pkg), `^TestReachEtcdSockopt$`), "TestReachEtcdSockopt")
}

// reachMmapRun runs one guest test of the mmap-go probe module (wasm) in a
// node for 3 s and returns the run. The disk is drop mode, named so no test
// below runs under another by default: zero Torn (a power loss drops every
// unsynced sector), zero FS (no writeback commits an unflushed store before
// the crash) and zero LostFsyncProb.
func reachMmapRun(t *testing.T, wasm []byte, test string, picks []host.DiskPick, kills ...host.Kill) *host.Result {
	t.Helper()
	r, err := host.Run(wasm, host.Config{RunSpec: host.RunSpec{
		Seed: 1, Nodes: 1, StopAt: 3 * time.Second, Net: host.DefaultNet(), Env: []string{"TMPDIR=/"},
		Disk: disk.Mode{}, DiskPicks: picks,
		Args:  func(int) []string { return []string{"-test.run", "^" + test + "$", "-test.v"} },
		Kills: kills,
	}})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// reachMmapLines are the guest's REACH lines of the run.
func reachMmapLines(r *host.Result) []string {
	var got []string
	for _, l := range xsysLines(r.Trace) {
		if strings.HasPrefix(l, "REACH ") {
			got = append(got, l)
		}
	}
	return got
}

// mmap-go v1.2.0's Flush under a power loss: the guest tests of
// testdata/reachlock, in a node each. The first incarnation maps a file it has
// synced, stores through the mapping and, in the flushed test, calls Flush,
// then waits; the node loses power at 500 ms and restarts at 600 ms, and the
// second incarnation reads the file through os (host/MMAP.md: a store reaches
// the page cache at the next pull, the node's death here, as a dirty sector,
// and is durable only through fsync or msync). In drop mode the unflushed
// store is lost and the flushed one is there; a kill without power loss keeps
// the page cache, so there the unflushed store is too. Without the Msync in
// flush() the flushed case reads as the unflushed one.
func TestReachFixCMmapGoFlush(t *testing.T) {
	const path, ver = "github.com/blevesearch/mmap-go", "v1.2.0"
	dir, p := reachProbe(t, path, ver, path)
	wasm := reachTestBinary(t, dir, p, ".", "reachlock_mmap_test.go")
	for _, tc := range []struct {
		name, test, want string
		power            bool
	}{
		{"flushed-power-loss", "TestReachMmapFlushed", "REACH READY\nREACH GOT 131072 bytes store=true", true},
		{"unflushed-power-loss", "TestReachMmapUnflushed", "REACH READY\nREACH GOT 131072 bytes store=false", true},
		{"unflushed-kill", "TestReachMmapUnflushed", "REACH READY\nREACH GOT 131072 bytes store=true", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := reachMmapRun(t, wasm, tc.test, nil, host.Kill{Node: 0, At: 500 * time.Millisecond, RestartAt: 600 * time.Millisecond, PowerLoss: tc.power})
			if m := r.Disks[0].Mode(); m != (disk.Mode{SectorSize: 512}) {
				t.Fatalf("disk mode %v, want drop mode (zero, with disk.New's 512-byte sector default)", m)
			}
			if s := strings.Join(reachMmapLines(r), "\n"); s != tc.want {
				t.Fatalf("guest lines:\n%s\nwant:\n%s\ntrace:\n%s", s, tc.want, tail(r.Trace, 40))
			}
		})
	}
}

// mmap-go v1.2.0's Flush when the write-back fails (host/SPEC-mmap.md,
// invariant 3: an injected EIO applies to msync as to fd_sync): the guest
// test maps a synced file, stores through the mapping and calls Flush, and a
// DiskPick fails the fsync of that msync with EIO, the node's 4th
// fault-eligible op (create, write, fd_sync, msync). flush() must return the
// error; Result.DiskFaults names the fault, so a shift in that op order fails here.
func TestReachFixCMmapGoFlushErr(t *testing.T) {
	const path, ver = "github.com/blevesearch/mmap-go", "v1.2.0"
	dir, p := reachProbe(t, path, ver, path)
	wasm := reachTestBinary(t, dir, p, ".", "reachlock_mmap_test.go")
	r := reachMmapRun(t, wasm, "TestReachMmapFlushErr", []host.DiskPick{{Node: 0, Op: 3, Errno: disk.EIO}})
	if got := strings.Join(reachMmapLines(r), "\n"); got != "REACH FLUSH nil=false errno=29" { // 29: WASI EIO
		t.Fatalf("guest lines:\n%s\nwant Flush to return the EIO\ntrace:\n%s", got, tail(r.Trace, 40))
	}
	if len(r.DiskFaults) != 1 || r.DiskFaults[0].Errno != disk.EIO || !strings.HasPrefix(r.DiskFaults[0].What, "fsync ino=") {
		t.Fatalf("DiskFaults %v: want the pick to fail one fsync with EIO", r.DiskFaults)
	}
}

// mmap-go v1.2.0's Unmap over map/unmap cycles of one file (the guest test:
// 200 cycles of 1 MiB): each Unmap releases the mapping, so the host's
// registry drops it (a store through the unmapped slice does not reach the
// file, which keeps the last cycle's byte) and the x/sys overlay's table lets
// go of the slice, so guest memory stays bounded (PeakMemPages).
func TestReachFixCMmapGoCycle(t *testing.T) {
	const path, ver = "github.com/blevesearch/mmap-go", "v1.2.0"
	dir, p := reachProbe(t, path, ver, path)
	wasm := reachTestBinary(t, dir, p, ".", "reachlock_mmap_test.go")
	r := reachMmapRun(t, wasm, "TestReachMmapCycle", nil)
	if got := strings.Join(reachMmapLines(r), "\n"); got != "REACH CYCLE first=199" {
		t.Errorf("guest lines:\n%s\nwant the store through the unmapped slice not to reach the file\ntrace:\n%s", got, tail(r.Trace, 40))
	}
	if r.PeakMemPages >= 1600 { // 100 MiB: the head reaches 200 pages, the kept slices 3200 at least
		t.Errorf("peak %d pages: the unmapped slices are not released", r.PeakMemPages)
	}
	t.Logf("peak %d pages of guest memory", r.PeakMemPages)
}
