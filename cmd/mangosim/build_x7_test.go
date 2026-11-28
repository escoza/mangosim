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
	if !bytes.Contains(b, []byte(compat.VirtualRoot+"/mod/"+logrusPath+"@v1.9.3")) || bytes.Contains(b, []byte(filepath.Join(os.TempDir(), "mangosim-compat-"))) {
		t.Errorf("-o guest: virtual path in build info: %v, temporary overlay directory in it: %v",
			bytes.Contains(b, []byte(compat.VirtualRoot+"/mod/"+logrusPath)), bytes.Contains(b, []byte(filepath.Join(os.TempDir(), "mangosim-compat-"))))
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
