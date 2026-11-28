package compat_test

import (
	"archive/zip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.escoza.com/mangosim/compat"
)

// replacedModule writes a module that requires path@ver, replaces it with a
// local fork (same path, no dependencies, one constant upstream does not
// have) and uses the constant. The build cache is empty and the network off,
// so upstream cannot be built by accident: it cannot even be fetched.
func replacedModule(t *testing.T, path, ver string) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("GOMODCACHE", emptyModCache(t))
	t.Setenv("GOPROXY", "off")
	t.Setenv("GOFLAGS", "-mod=mod")
	files := map[string]string{
		"go.mod":       "module replprobe\n\ngo 1.24\n\nrequire " + path + " " + ver + "\n\nreplace " + path + " => ./fork\n",
		"main.go":      "package main\n\nimport f " + `"` + path + `"` + "\n\nconst _ = f.ForkMarker\n\nfunc main() {}\n",
		"fork/go.mod":  "module " + path + "\n\ngo 1.24\n",
		"fork/fork.go": "package fork\n\nconst ForkMarker = 1\n",
	}
	for name, body := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func noUpstream(t *testing.T, path string) {
	t.Helper()
	mc := os.Getenv("GOMODCACHE")
	for _, d := range []string{filepath.Join(mc, filepath.FromSlash(path)+"@"), filepath.Join(mc, "cache", "download", filepath.FromSlash(path))} {
		if m, _ := filepath.Glob(d + "*"); len(m) != 0 {
			t.Errorf("upstream %s was fetched into the module cache: %v", path, m)
		}
	}
}

// A module the user replaces (with a fork, here a local path) is not
// overlaid: Prepare applies nothing, never fetches upstream, says so, and the
// build uses the fork. Before, a replacement missing from the cache made
// compat download upstream and replace the fork with it.
func TestX7ReplacedModuleNotOverlaid(t *testing.T) {
	const path, ver = "github.com/sirupsen/logrus", "v1.9.3"
	dir := replacedModule(t, path, ver)
	p := compat.Prepare(goCmd, dir, "", t.TempDir())
	if len(p.Applied) != 0 || p.Flags() != nil || p.Note != "" {
		t.Fatalf("Prepare applied %d entries to a replaced module: %+v", len(p.Applied), p)
	}
	if len(p.Skipped) != 1 || p.Skipped[0].Target != "./fork" {
		t.Fatalf("skipped %+v", p.Skipped)
	}
	want := "compat: " + path + " is replaced by ./fork in go.mod; overlay not applied"
	if msg := p.Explain(path + "/hooks/test"); !strings.Contains(msg, want) {
		t.Errorf("Explain: %q, want %q", msg, want)
	}
	noUpstream(t, path)
	if out, err := wasip1(dir, p.Flags(), "."); err != nil {
		t.Fatalf("the fork does not build: %v\n%s", err, out)
	}
	noUpstream(t, path)
	// The strict Resolve of X2 does not overlay it either.
	if found, err := compat.Resolve(goCmd, dir, ""); err != nil || len(found) != 0 {
		t.Errorf("Resolve: %v, %d found", err, len(found))
	}
	noUpstream(t, path)
}

// A replaced X2 module (bbolt, which the raft campaign cannot build without
// the overlay) is an error of the strict Resolve, not a silent upstream build.
func TestX7ReplacedX2ModuleRefused(t *testing.T) {
	const path, ver = "go.etcd.io/bbolt", "v1.5.0"
	dir := replacedModule(t, path, ver)
	found, err := compat.Resolve(goCmd, dir, "")
	if err == nil || len(found) != 0 || !strings.Contains(err.Error(), "is replaced by ./fork in go.mod; overlay not applied") {
		t.Fatalf("Resolve: %d found, err %v", len(found), err)
	}
	noUpstream(t, path)
}

// The fork is a module version served by a file:// proxy, replacing upstream
// at a version: the case where compat once downloaded upstream at the
// replacement's version (absent from the cache) and added its own replace for
// it, which outranks the fork's. The module cache is empty.
func TestX7ForkVersionNotOverlaid(t *testing.T) {
	const path, ver, fork = "github.com/sirupsen/logrus", "v1.9.3", "example.com/fork"
	dir := replacedModule(t, path, ver)
	proxy := t.TempDir()
	v := filepath.Join(proxy, filepath.FromSlash(fork), "@v")
	if err := os.MkdirAll(v, 0o755); err != nil {
		t.Fatal(err)
	}
	mod := "module " + fork + "\n\ngo 1.24\n"
	zf, err := os.Create(filepath.Join(v, ver+".zip"))
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(zf)
	for name, body := range map[string]string{"go.mod": mod, "fork.go": "package fork\n\nconst ForkMarker = 1\n"} {
		w, err := zw.Create(fork + "@" + ver + "/" + name)
		if err != nil {
			t.Fatal(err)
		}
		w.Write([]byte(body))
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	zf.Close()
	for name, body := range map[string]string{ver + ".mod": mod, ver + ".info": `{"Version":"` + ver + `"}`, "list": ver + "\n"} {
		if err := os.WriteFile(filepath.Join(v, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("GOPROXY", "file://"+filepath.ToSlash(proxy))
	t.Setenv("GOSUMDB", "off")
	// the module's replace goes to the fork version, not to the directory
	b, _ := os.ReadFile(filepath.Join(dir, "go.mod"))
	b = []byte(strings.Replace(string(b), "=> ./fork", "=> "+fork+" "+ver, 1))
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	p := compat.Prepare(goCmd, dir, "", t.TempDir())
	if len(p.Applied) != 0 || p.Flags() != nil || p.Note != "" || len(p.Skipped) != 1 || p.Skipped[0].Target != fork+"@"+ver {
		t.Fatalf("Prepare: %+v", p)
	}
	if msg := p.Explain(path); !strings.Contains(msg, "is replaced by "+fork+"@"+ver+" in go.mod; overlay not applied") {
		t.Errorf("Explain: %q", msg)
	}
	noUpstream(t, path)
	if out, err := wasip1(dir, p.Flags(), "."); err != nil {
		t.Fatalf("the fork does not build: %v\n%s", err, out)
	}
	noUpstream(t, path)
}

// emptyModCache is a new empty module cache, removed with the test (the go
// command makes the cache read-only, which TempDir cannot remove).
func emptyModCache(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("", "x7modcache")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		filepath.Walk(d, func(p string, fi os.FileInfo, err error) error {
			if err == nil && fi.IsDir() {
				os.Chmod(p, 0o755)
			}
			return nil
		})
		os.RemoveAll(d)
	})
	return d
}
