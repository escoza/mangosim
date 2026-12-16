package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"go.escoza.com/mangosim/compat"
)

// x7Module writes a throwaway module that requires dep at version and whose
// main package imports it (plus the files given), resolves it, and makes it
// the working directory.
func x7Module(t *testing.T, dep, version string, files map[string]string) {
	t.Helper()
	if testing.Short() {
		t.Skip("downloads and builds third-party modules for wasip1")
	}
	dir := t.TempDir()
	all := map[string]string{
		"go.mod":  fmt.Sprintf("module x7probe\n\ngo 1.24\n\nrequire %s %s\n", dep, version),
		"main.go": fmt.Sprintf("package main\n\nimport (\n\t\"crypto/sha256\"\n\t_ %q\n)\n\nfunc main() { sha256.Sum256(nil) }\n", dep),
	}
	for k, v := range files {
		all[k] = v
	}
	for name, body := range all {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("GOSUMDB", "off")
	tidy := exec.Command("go", "mod", "tidy")
	tidy.Dir = dir
	if out, err := tidy.CombinedOutput(); err != nil {
		t.Fatalf("go mod tidy: %v\n%s", err, out)
	}
	t.Chdir(dir)
}

const logrusPath = "github.com/sirupsen/logrus"

// A dependency version with a compat entry builds under `mangosim build`, and
// does not without the overlay (-compat=false), where the failing package is
// diagnosed and the entry named as not applied. go.mod and go.sum are left
// as they were.
func TestBuildAppliesCompatOverlay(t *testing.T) {
	x7Module(t, logrusPath, "v1.9.3", nil)
	mod, _ := os.ReadFile("go.mod")
	sum, _ := os.ReadFile("go.sum")
	if rc, so, se := runBuild(t, "./..."); rc != 0 || !strings.Contains(so, "builds for GOOS=wasip1") || strings.Contains(so, "no overlay was applied") {
		t.Fatalf("with the overlay: rc=%d\n%s%s", rc, so, se)
	}
	rc, so, _ := runBuild(t, "-compat=false", "./...")
	if rc != 1 || !strings.Contains(so, logrusPath) || !strings.Contains(so, "an overlay entry for "+logrusPath) || !strings.Contains(so, "was not applied") {
		t.Errorf("-compat=false: rc=%d\n%s", rc, so)
	}
	// stdout says once that no overlay was applied, and why
	if strings.Count(so, "\ncompat: no overlay was applied: -compat=false was given\n") != 1 {
		t.Errorf("-compat=false: no single no-overlay line on stdout:\n%s", so)
	}
	mod2, _ := os.ReadFile("go.mod")
	sum2, _ := os.ReadFile("go.sum")
	if !bytes.Equal(mod, mod2) || !bytes.Equal(sum, sum2) {
		t.Error("mangosim build changed go.mod or go.sum")
	}
	// -o: the compat overlay is merged with the fast-path one, and both apply.
	out := filepath.Join(t.TempDir(), "g.wasm")
	if rc, so, se := runBuild(t, "-o", out, "."); rc != 0 || !strings.Contains(so, "mangosim: built "+out) {
		t.Fatalf("-o: rc=%d\n%s%s", rc, so, se)
	}
	b, err := os.ReadFile(out)
	if err != nil || !bytes.Contains(b, []byte("sha256_block")) {
		t.Errorf("-o guest: err=%v, fast path imported: %v", err, bytes.Contains(b, []byte("sha256_block")))
	}
	// -o is a guest build (compat.PrepareGuest): the build info names the
	// module's fixed virtual directory, not the temporary overlay directory.
	if !bytes.Contains(b, []byte(compat.VirtualRoot+"/mod/"+logrusPath+"@v1.9.3")) || overlayDirIn(b) {
		t.Errorf("-o guest: virtual path in build info: %v, temporary overlay directory in it: %v",
			bytes.Contains(b, []byte(compat.VirtualRoot+"/mod/"+logrusPath)), overlayDirIn(b))
	}
}

// overlayDirIn reports whether b names the temporary overlay directory that
// `mangosim build` makes for the compat overlay (os.MkdirTemp("",
// "mangosim-compat-") in build.go): a leaked path is a separator, that literal
// prefix and an ASCII digit, because the MkdirTemp suffix is decimal digits.
// compat.VirtualRoot shares the prefix but continues with "virtual", so a
// correct build does not match. Every occurrence is examined, so the verdict
// does not depend on which of them comes first, and TMPDIR is never read, so
// no spelling of it (/x/../tmp, /tmp/) can hide a leaked path from the check.
func overlayDirIn(b []byte) bool {
	prefix := []byte(string(filepath.Separator) + "mangosim-compat-")
	for off := 0; off < len(b); {
		i := bytes.Index(b[off:], prefix)
		if i < 0 {
			return false
		}
		end := off + i + len(prefix)
		if end >= len(b) {
			return false
		}
		if '0' <= b[end] && b[end] <= '9' {
			return true
		}
		off += i + 1
	}
	return false
}

// TestOverlayDirIn pins the needle of overlayDirIn against the spellings of
// TMPDIR that hid a leaked overlay directory from the old
// filepath.Join(os.TempDir(), ...) needle (review #1863: Join cleaned
// /x/../tmp to /tmp, so the check passed whatever the build did), against the
// legit paths that share its prefix, and against every occurrence being
// examined. The helper ignores TMPDIR; the tmpdir field only names the
// spelling the row is about.
func TestOverlayDirIn(t *testing.T) {
	cases := []struct {
		name   string
		tmpdir string // set as TMPDIR when the row is about a spelling of it; empty leaves the environment alone
		in     string
		want   bool
		reason string
	}{
		{"leaked", "", "/tmp/mangosim-compat-123/go.mod", true, "a leaked path under a clean TMPDIR is a leak"},
		{"unclean TMPDIR spelling", "/x/../tmp", "/x/../tmp/mangosim-compat-123/go.mod", true, "the raw bytes of a leak under an unclean TMPDIR are a leak, though filepath.Join would clean them to /tmp"},
		{"trailing-slash TMPDIR spelling", "/tmp/", "/tmp//mangosim-compat-1", true, "the raw bytes of a leak under a trailing-slash TMPDIR are a leak, though filepath.Join would clean the double slash"},
		{"virtual root", "", compat.VirtualRoot + "/mod/x@v1.0.0", false, "the fixed virtual directory shares the prefix but continues with virtual, not with a digit"},
		{"no separator before the prefix", "", "xmangosim-compat-1", false, "without a separator there is no directory path"},
		{"empty guest", "", "", false, "an empty guest cannot name a directory"},
		{"decoy then leak", "", "/mangosim-compat-virtual/mod/x@v1 /tmp/mangosim-compat-123/go.mod", true, "a leak after the virtual root is a leak, so the scan must look past the first hit"},
		{"leak then decoy", "", "/tmp/mangosim-compat-123/go.mod /mangosim-compat-virtual/mod/x@v1", true, "a leak before the virtual root is a leak, so the verdict must not depend on the order"},
		{"two decoys then leak", "", compat.VirtualRoot + "/mod/x@v1 /mangosim-compat-virtual/mod/y@v1 /tmp/mangosim-compat-7/go.mod", true, "a leak after two virtual-root hits is still a leak"},
		{"digit zero suffix", "", "/tmp/mangosim-compat-0/go.mod", true, "the MkdirTemp suffix may start with the digit 0"},
		{"digit nine suffix", "", "/tmp/mangosim-compat-9/go.mod", true, "the MkdirTemp suffix may start with the digit 9"},
		{"ends at the prefix", "", "/tmp/mangosim-compat-", false, "a match with no byte after it is not a leak, and the scan must not index past the input"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.tmpdir != "" {
				t.Setenv("TMPDIR", tc.tmpdir)
			}
			if got := overlayDirIn([]byte(tc.in)); got != tc.want {
				t.Errorf("overlayDirIn(%q) = %v, want %v: %s", tc.in, got, tc.want, tc.reason)
			}
		})
	}
}

// A version of a module that has entries only for other versions is refused:
// the build fails as upstream does, and the output says which versions have an
// entry.
func TestBuildRefusesUnpinnedVersion(t *testing.T) {
	x7Module(t, logrusPath, "v1.7.0", nil)
	rc, so, _ := runBuild(t, "./...")
	if rc != 1 || !strings.Contains(so, "compat: "+logrusPath+" has an overlay entry for") || !strings.Contains(so, "v1.9.3") || !strings.Contains(so, "not for the v1.7.0") {
		t.Errorf("rc=%d\n%s", rc, so)
	}
	if rc, so, _ := runBuild(t, "-o", filepath.Join(t.TempDir(), "g.wasm"), "."); rc != 1 || !strings.Contains(so, "not for the v1.7.0") {
		t.Errorf("-o: rc=%d\n%s", rc, so)
	}
}

// With an overlay applied, a package with no entry that does not build is
// still diagnosed (its class, its package) and compat says nothing about it.
func TestBuildDiagnosesPackageWithoutEntry(t *testing.T) {
	x7Module(t, logrusPath, "v1.9.3", map[string]string{
		"mm/mm.go": "package mm\n\nimport (\n\t\"os\"\n\t\"syscall\"\n)\n\nfunc Map(f *os.File, n int) ([]byte, error) {\n\treturn syscall.Mmap(int(f.Fd()), 0, n, syscall.PROT_READ, syscall.MAP_SHARED)\n}\n",
	})
	rc, so, _ := runBuild(t, "./...")
	if rc != 1 || !strings.Contains(so, "[mmap] ") || !strings.Contains(so, "x7probe/mm") {
		t.Errorf("rc=%d\n%s", rc, so)
	}
	if strings.Contains(so, "compat:") {
		t.Errorf("compat commented on a package it has no entry for:\n%s", so)
	}
}

// badger v3.2011.0 is the 2021 release whose go.mod pins the ristretto
// pseudo-version whose z/simd assembly is untagged and DataDog/zstd v1.4.1,
// a cgo-only module. With the compat overlay it gets past ristretto (the
// x/sys entry's wasip1 files for z's mmap and flock, the v0.x simd entry's
// retags and pure-Go Search) and builds for wasip1: badger's own zstd import
// lives behind the cgo tag (y/zstd_cgo.go), and a cross-compile has cgo off,
// so the pure-Go y/zstd_nocgo.go path builds.
func TestBuildAppliesCompatOverlayOldBadger(t *testing.T) {
	x7Module(t, "github.com/dgraph-io/badger/v3", "v3.2011.0", nil)
	if rc, so, se := runBuild(t, "./..."); rc != 0 || !strings.Contains(so, "builds for GOOS=wasip1") {
		t.Fatalf("rc=%d\n%s%s", rc, so, se)
	}
}
