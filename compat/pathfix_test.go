package compat_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"go.escoza.com/mangosim/compat"
)

// trimBuild builds pkg in dir for wasip1 with -trimpath and flags, as mangosim
// build and the campaign scripts do, and returns the wasm.
func trimBuild(t *testing.T, dir string, flags []string, pkg string) []byte {
	t.Helper()
	out := filepath.Join(t.TempDir(), "g.wasm")
	args := append(append([]string{"build", "-trimpath", "-buildvcs=false", "-o", out}, flags...), pkg)
	cmd := exec.Command(goCmd, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go %v: %v\n%s", args, err, b)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// vetTest runs `go test -c` (vet on, as by default) of pkg in dir for
// wasip1 with flags.
func vetTest(t *testing.T, dir string, flags []string, pkg string) {
	t.Helper()
	args := append(append([]string{"test", "-c", "-o", filepath.Join(t.TempDir(), "p.test")}, flags...), pkg)
	cmd := exec.Command(goCmd, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm", "GOSUMDB=off")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go %v: %v\n%s", args, err, b)
	}
}

func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// The X2 guest is byte-identical when its guest overlay is written to two
// different directories, and its out directory is nowhere in the wasm: the
// go command records a directory replacement's path in the build info
// (-trimpath leaves it), so WriteGuest puts the replaced modules at fixed
// virtual paths under compat.VirtualRoot. Write's copies under out change
// the wasm (and the data addresses in a panic stack of its trace) with out.
func TestGuestSameBytesForAnyOverlayDir(t *testing.T) {
	if testing.Short() {
		t.Skip("builds third-party modules for wasip1")
	}
	outs := []string{filepath.Join(t.TempDir(), "a"), filepath.Join(t.TempDir(), "a-much-longer-overlay-directory", "x2")}
	var wasm, copies [][]byte
	for _, out := range outs {
		bd, err := compat.WriteGuest(goCmd, "..", "targets/raft/modfiles/raft-x2.mod", out, false)
		if err != nil {
			t.Fatal(err)
		}
		w := trimBuild(t, "..", []string{"-modfile=" + bd.Modfile, "-overlay=" + bd.Overlay, "-mod=mod", "-tags=mangosim_x2"}, "./raftguest")
		if bytes.Contains(w, []byte(out)) {
			t.Errorf("the wasm contains its overlay directory %s", out)
		}
		if !bytes.Contains(w, []byte(compat.VirtualRoot+"/mod/go.etcd.io/bbolt@v1.5.0")) {
			t.Errorf("the build info does not name bbolt's virtual directory")
		}
		if _, err := os.Stat(filepath.Join(out, "mod")); err == nil {
			t.Errorf("WriteGuest copied modules under %s", out)
		}
		wasm = append(wasm, w)
		cd := out + "-copies"
		if bd, err = compat.Write(goCmd, "..", "targets/raft/modfiles/raft-x2.mod", cd, false); err != nil {
			t.Fatal(err)
		}
		copies = append(copies, trimBuild(t, "..", []string{"-modfile=" + bd.Modfile, "-overlay=" + bd.Overlay, "-mod=mod", "-tags=mangosim_x2"}, "./raftguest"))
		if !bytes.Contains(copies[len(copies)-1], []byte(cd)) {
			t.Errorf("the build info of Write's wasm does not name %s (the go command changed?)", cd)
		}
	}
	if !bytes.Equal(wasm[0], wasm[1]) {
		t.Fatalf("the wasm differs between overlay directories %v (%s vs %s)", outs, sum256(wasm[0]), sum256(wasm[1]))
	}
	if bytes.Equal(copies[0], copies[1]) {
		t.Fatalf("Write's wasm is the same for both overlay directories: the test does not exercise the path")
	}
}

// A module that the build list replaces with a directory by absolute path
// gets a virtual directory too, so the guest does not depend on where the
// replaced tree or the module being built lives. The virtual tree is the
// tree as the go command sees it: a package directory that is a symbolic
// link (to a directory outside the replaced tree) builds, and a link cycle
// does not hang. Nested modules and VCS directories are left out of the
// overlay. Without PrepareGuest, the same two builds differ (the test would
// catch a regression). Prepare, for go test, leaves such a module alone: its
// build and `go test` (vet on) work as without compat.
func TestAbsoluteReplaceSameBytes(t *testing.T) {
	t.Setenv("GOMODCACHE", emptyModCache(t))
	t.Setenv("GOPROXY", "off")
	t.Setenv("GOFLAGS", "-mod=mod")
	const dep = "example.com/dep"
	layouts := [][2]string{
		{filepath.Join(t.TempDir(), "m"), filepath.Join(t.TempDir(), "dep")},
		{filepath.Join(t.TempDir(), "a", "longer", "checkout", "m"), filepath.Join(t.TempDir(), "elsewhere", "pinned-dep")},
	}
	var with, without [][]byte
	for _, l := range layouts {
		mainDir, depDir := l[0], l[1]
		writeFiles(t, depDir, map[string]string{
			"go.mod":             "module " + dep + "\n\ngo 1.24\n",
			"dep.go":             "package dep\n\nfunc Boom(n int) int {\n\tif n > 2 {\n\t\tpanic(\"boom\")\n\t}\n\treturn n\n}\n",
			"inner/inner.go":     "package inner\n\nconst X = 1\n",
			"nested/go.mod":      "module example.com/dep/nested\n\ngo 1.24\n",
			"nested/nested.go":   "package nested\n",
			".git/HEAD":          "ref: refs/heads/main\n",
			"testdata/input.txt": "data\n",
		})
		// sub is a link to a directory outside the replaced tree, and
		// inner/loop a link back to the root (a cycle)
		realsub := filepath.Join(filepath.Dir(depDir), "realsub")
		writeFiles(t, realsub, map[string]string{"sub.go": "package sub\n\nconst Y = 2\n"})
		for link, target := range map[string]string{"sub": "../realsub", "inner/loop": ".."} {
			if err := os.Symlink(target, filepath.Join(depDir, filepath.FromSlash(link))); err != nil {
				t.Fatal(err)
			}
		}
		writeFiles(t, mainDir, map[string]string{
			"go.mod":       "module pathprobe\n\ngo 1.24\n\nrequire " + dep + " v0.0.0\n\nreplace " + dep + " => " + depDir + "\n",
			"main.go":      "package main\n\nimport (\n\t\"os\"\n\n\t\"" + dep + "\"\n\t\"" + dep + "/inner\"\n\t\"" + dep + "/sub\"\n)\n\nfunc main() { dep.Boom(len(os.Args) + inner.X + sub.Y) }\n",
			"main_test.go": "package main\n\nimport \"testing\"\n\nfunc TestRun(t *testing.T) {}\n",
		})
		p := compat.PrepareGuest(goCmd, mainDir, "", t.TempDir())
		if p.Note != "" || p.Build.Overlay == "" {
			t.Fatalf("PrepareGuest: %+v", p)
		}
		js, err := os.ReadFile(p.Build.Overlay)
		if err != nil {
			t.Fatal(err)
		}
		var ov struct{ Replace map[string]string }
		if err := json.Unmarshal(js, &ov); err != nil {
			t.Fatal(err)
		}
		v := filepath.Join(filepath.FromSlash(compat.VirtualRoot), "replace", filepath.FromSlash(dep+"@v0.0.0"))
		for _, rel := range []string{"go.mod", "dep.go", "inner/inner.go", "testdata/input.txt", "sub/sub.go"} {
			if got, want := ov.Replace[filepath.Join(v, filepath.FromSlash(rel))], filepath.Join(depDir, filepath.FromSlash(rel)); got != want {
				t.Errorf("overlay maps %s to %q, want %q", rel, got, want)
			}
		}
		for k := range ov.Replace {
			if strings.Contains(k, "nested") || strings.Contains(k, ".git") {
				t.Errorf("overlay maps %s, which is not part of the module", k)
			}
			if strings.Contains(k, filepath.Join("inner", "loop")) {
				t.Errorf("overlay maps %s: the link cycle was followed", k)
			}
		}
		w := trimBuild(t, mainDir, p.Flags(), ".")
		for _, d := range l {
			if bytes.Contains(w, []byte(d)) {
				t.Errorf("the wasm contains %s", d)
			}
		}
		with = append(with, w)
		without = append(without, trimBuild(t, mainDir, nil, "."))

		c := compat.Prepare(goCmd, mainDir, "", t.TempDir())
		if c.Note != "" || c.Build.Overlay != "" {
			t.Fatalf("Prepare made an overlay for a project with no compat module: %+v", c)
		}
		vetTest(t, mainDir, c.Flags(), ".")
		// mkoverlay without -guest: nothing to patch, so the modfile is a copy
		bd, err := compat.Write(goCmd, mainDir, "", t.TempDir(), false)
		if err != nil {
			t.Fatalf("Write with no module to patch: %v", err)
		}
		vetTest(t, mainDir, []string{"-modfile=" + bd.Modfile, "-overlay=" + bd.Overlay, "-mod=mod"}, ".")
	}
	if !bytes.Equal(with[0], with[1]) {
		t.Fatalf("with PrepareGuest the wasm differs between layouts: %s vs %s", sum256(with[0]), sum256(with[1]))
	}
	if bytes.Equal(without[0], without[1]) {
		t.Fatalf("without PrepareGuest the wasm is the same for both layouts: the test does not exercise the path")
	}
	if !bytes.Contains(without[0], []byte(layouts[0][1])) {
		t.Errorf("without PrepareGuest the build info does not hold the replace path (the go command changed?)")
	}
}

// `go test` of the user's own package (vet on) works with the flags of
// Write (mkoverlay without -guest) and of Prepare (the campaign scripts'
// ctprep) when the package imports a compat module: go test vets every
// dependency in its directory, so those must be real directories on disk.
// The flags of WriteGuest cannot do that (see compat.VirtualRoot).
func TestGoTestVetsPackageImportingCompatModule(t *testing.T) {
	if testing.Short() {
		t.Skip("downloads and builds third-party modules for wasip1")
	}
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"go.mod":    "module bprobe\n\ngo 1.24\n\nrequire go.etcd.io/bbolt v1.5.0\n",
		"b.go":      "package bprobe\n\nimport bolt \"go.etcd.io/bbolt\"\n\nfunc Open(p string) (*bolt.DB, error) { return bolt.Open(p, 0o600, nil) }\n",
		"b_test.go": "package bprobe\n\nimport \"testing\"\n\nfunc TestOpen(t *testing.T) { _ = Open }\n",
	})
	goRun(t, dir, "mod", "tidy")
	bd, err := compat.Write(goCmd, dir, "", filepath.Join(t.TempDir(), "ov"), false)
	if err != nil {
		t.Fatal(err)
	}
	vetTest(t, dir, []string{"-modfile=" + bd.Modfile, "-overlay=" + bd.Overlay, "-mod=mod"}, ".")
	p := compat.Prepare(goCmd, dir, "", t.TempDir())
	if p.Note != "" || len(pinned(p.Applied)) != 1 {
		t.Fatalf("Prepare: %+v", p)
	}
	vetTest(t, dir, p.Flags(), ".")
}

func sum256(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }
