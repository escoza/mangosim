package stdoverlay

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.escoza.com/mangosim/internal/goenv"
)

// cleanupAll is every set at once, the cleanup set included: no other set
// replaces testing/testing.go, so the merge must be clean.
var cleanupAll = []Set{Fastpath, Net, Exec, Sched, Syscall, Yield, Leak, Cleanup}

// cleanupTestPkg is a package with one test that calls t.TempDir, so its
// test binary runs the patched TempDir cleanup.
const cleanupTestPkg = `package probe

import (
	"os"
	"path/filepath"
	"testing"
)

func TestTempDir(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "f"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
}
`

// cleanupAnchorHead is the closure's first line, which the replacement keeps.
const cleanupAnchorHead = "\t\t\tc.Cleanup(func() {\n"

// cleanupTestingIs reads the overlay's testing/testing.go written for root
// and checks it is upstream plus the hold block and nothing else, and that
// the hold wraps the removal with the error report after it: the hold opens
// before the removeAll, and upstream's Errorf line survives it, so a removal
// that fails for a reason no fault injected still fails the test. (The
// simulated disk enforces no directory permissions, so no fixture can stage
// such a failure; the source check is the test of that half.)
func cleanupTestingIs(t *testing.T, root, ov string) {
	t.Helper()
	up, err := os.ReadFile(filepath.Join(root, "src", "testing", "testing.go"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(ov, "files", "testing", "testing.go"))
	if err != nil {
		t.Fatal(err)
	}
	block, err := Source(Cleanup, "testing/testing.go")
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Replace(string(up), cleanupAnchor, string(block), 1)
	if d := firstLineDiff(string(got), want); d != "" {
		t.Errorf("%s: the overlay's testing/testing.go is not upstream plus the hold: %s", root, d)
	}
	at := func(s string) int { return strings.Index(string(got), s) }
	head := at(cleanupAnchorHead)
	hold := at("mangosimCleanupHold()")
	release := at("\t\t\t\tdefer mangosimCleanupRelease(mangosimCleanupID)\n")
	remove := at("\t\t\t\tif err := removeAll(c.tempDir); err != nil {\n")
	errf := at("\t\t\t\t\tc.Errorf(\"TempDir RemoveAll cleanup: %v\", err)\n")
	if head < 0 || hold < 0 || release < 0 || remove < 0 || errf < 0 ||
		!(head < hold && hold < release && release < remove && remove < errf) {
		t.Errorf("%s: the hold does not wrap the removal with the error report inside: head %d hold %d release %d remove %d errf %d",
			root, head, hold, release, remove, errf)
	}
}

// TestCleanupBuilds: for the running toolchain and every GOROOT in
// $STDOVERLAY_GOROOTS, the overlay's testing/testing.go is upstream plus the
// hold block, a test binary built with the set alone imports both of its
// functions, and one built with every set at once imports them too; and
// testing still builds for linux/amd64 under the whole merge, where the
// no-op half (mangosim_cleanup_other.go) is what the closure's calls resolve
// to.
func TestCleanupBuilds(t *testing.T) {
	for _, root := range leakRoots(t) {
		t.Run(filepath.Base(root), func(t *testing.T) {
			m := newLeakMod(t, root, []Set{Cleanup}, map[string]string{"probe.go": "package probe\n", "probe_test.go": cleanupTestPkg})
			m.run(t, root, "wasip1", "wasm", "test", "-c", "-o", "probe.test", ".")
			checkImports(t, root, m.wasm(t, "probe.test"), Cleanup.Imports)
			cleanupTestingIs(t, root, filepath.Join(m.dir, "ov"))
			m = newLeakMod(t, root, cleanupAll, map[string]string{"probe.go": "package probe\n", "probe_test.go": cleanupTestPkg})
			m.run(t, root, "wasip1", "wasm", "test", "-c", "-o", "probe.test", ".")
			checkImports(t, root, m.wasm(t, "probe.test"), Cleanup.Imports)
			m.run(t, root, "linux", "amd64", "build", "-o", os.DevNull, "testing")
		})
	}
}

// TestFixCleanupInserts: on the running toolchain's testing.go the fix
// returns upstream with the closure replaced by the block, and nothing else
// moved.
func TestFixCleanupInserts(t *testing.T) {
	goroot, err := goenv.GOROOT()
	if err != nil {
		t.Fatal(err)
	}
	up, err := os.ReadFile(filepath.Join(goroot, "src", "testing", "testing.go"))
	if err != nil {
		t.Fatal(err)
	}
	src, err := Source(Cleanup, "testing/testing.go")
	if err != nil {
		t.Fatal(err)
	}
	got, err := fixCleanup("testing/testing.go", up, src)
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Replace(string(up), cleanupAnchor, string(src), 1)
	if string(got) != want {
		t.Errorf("fixCleanup moved something besides the closure: %d bytes, want %d", len(got), len(want))
	}
}

// TestFixCleanupFailsClosed: a closure missing, doubled or reindented is
// refused with an error naming the set; so is a replacement that drops the
// error report (the real-failure path), loses the removal line, opens no
// hold, or does not end in a newline.
func TestFixCleanupFailsClosed(t *testing.T) {
	src, _ := Source(Cleanup, "testing/testing.go")
	up := "package testing\n\n" + cleanupAnchor
	for name, u := range map[string]string{
		"no closure":   "package testing\n\nfunc x() {}\n",
		"two closures": up + cleanupAnchor,
		"reindented":   "package testing\n\n" + strings.Replace(cleanupAnchor, "\t\t\tc.Cleanup", " \t\tc.Cleanup", 1),
	} {
		if _, err := fixCleanup("testing/testing.go", []byte(u), src); err == nil || !strings.Contains(err.Error(), "build without the cleanup overlay") {
			t.Errorf("%s: err %v, want a refusal naming the cleanup overlay", name, err)
		}
	}
	noErrorf := strings.Replace(string(src), "\t\t\t\t\tc.Errorf(\"TempDir RemoveAll cleanup: %v\", err)\n", "", 1)
	noRemove := strings.Replace(string(src), "\t\t\t\tif err := removeAll(c.tempDir); err != nil {\n", "\t\t\t\tif err := removeAll(c.other); err != nil {\n", 1)
	noHold := strings.Replace(string(src), "mangosimCleanupHold()", "idleHold()", 1)
	noRelease := strings.Replace(string(src), "\t\t\t\tdefer mangosimCleanupRelease(mangosimCleanupID)\n", "", 1)
	noNewline := strings.TrimSuffix(string(src), "\n")
	for name, s := range map[string]string{
		"error report dropped": noErrorf,
		"removal line moved":   noRemove,
		"opens no hold":        noHold,
		"releases never":       noRelease,
		"no final newline":     noNewline,
	} {
		if _, err := fixCleanup("testing/testing.go", []byte(up), []byte(s)); err == nil {
			t.Errorf("%s: the replacement was accepted", name)
		}
	}
	// A file the set does not patch passes through unchanged.
	if got, err := fixCleanup("testing/other.go", []byte(up), src); err != nil || string(got) != string(src) {
		t.Errorf("an unpatched file: err %v, changed %v", err, string(got) != string(src))
	}
	// Every non-added file of the set is testing/testing.go; every added one
	// is one of the mangosim_cleanup_* files.
	for _, f := range Cleanup.Files {
		if f.Added() != strings.HasPrefix(filepath.Base(f.Rel), "mangosim_cleanup_") {
			t.Errorf("%s: added %v", f.Rel, f.Added())
		}
	}
}
