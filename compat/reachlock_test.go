package compat_test

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime/debug"
	"testing"

	"go.escoza.com/mangosim/compat"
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
	args := append(append([]string{"test", "-c", "-o", out}, p.Flags()...), pattern)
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
// test runs for both; the alloc test only for v1.3.12, where bolt_wasm.go's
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
