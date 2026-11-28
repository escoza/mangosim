package stdoverlay

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"go.escoza.com/mangosim/internal/goenv"
)

// TestPins: for every set, every replaced file and dep of the running
// toolchain is one of its pinned versions, every replaced file has a source
// under _overlay/<set>/, every source has a pinned upstream file, and the
// sources call exactly the set's Imports.
func TestPins(t *testing.T) {
	goroot, err := goenv.GOROOT()
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, s := range Sets {
		if s.Name == "" || s.Desc == "" || len(s.Files) == 0 || names[s.Name] {
			t.Fatalf("set %+v: empty or duplicate name, desc or files", s)
		}
		names[s.Name] = true
		if err := Check(goroot, runtime.Version(), s); err != nil {
			t.Errorf("set %s: %v", s.Name, err)
		}
		var imports []string
		rels := map[string]bool{}
		for _, f := range s.Files {
			rels[f.Rel] = true
			src, err := Source(s, f.Rel)
			if err != nil {
				t.Errorf("set %s: %v", s.Name, err)
				continue
			}
			for _, line := range strings.Split(string(src), "\n") {
				if rest, ok := strings.CutPrefix(line, "//go:wasmimport "); ok && strings.HasPrefix(rest, "mangosim ") { // upstream's own wasi imports stay
					imports = append(imports, strings.Join(strings.Fields(rest), "."))
				}
			}
		}
		slices.Sort(imports)
		want := slices.Sorted(slices.Values(s.Imports))
		if !slices.Equal(imports, want) {
			t.Errorf("set %s: sources import %v, Imports says %v", s.Name, imports, want)
		}
		root := path.Join("_overlay", s.Name)
		err := fs.WalkDir(files, root, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			if rel := strings.TrimPrefix(p, root+"/"); !rels[rel] {
				t.Errorf("set %s: %s is not one of its Files", s.Name, rel)
			}
			return nil
		})
		if err != nil {
			t.Error(err)
		}
	}
	ents, err := files.ReadDir("_overlay")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		if !names[e.Name()] {
			t.Errorf("_overlay/%s: no set of that name", e.Name())
		}
	}
	for _, name := range []string{"fastpath", "net"} {
		if _, ok := Lookup(name); !ok {
			t.Errorf("Lookup(%q) failed", name)
		}
	}
	if _, ok := Lookup("nope"); ok {
		t.Errorf("Lookup(nope) succeeded")
	}
}

// STDOVERLAY_GOROOTS (a list of GOROOTs, separated by the OS list
// separator) checks every set's pins against other toolchains too, e.g. the
// go1.24.4 one the pins list besides the running go1.27.3. It also ties the
// releases on the pins to the GOROOTs: for each GOROOT's release (its VERSION
// file), each pinned file's pin with the file's hash names that release and
// no other pin of the file does.
func TestPinsGoroots(t *testing.T) {
	roots := filepath.SplitList(os.Getenv("STDOVERLAY_GOROOTS"))
	if len(roots) == 0 {
		t.Skip("STDOVERLAY_GOROOTS not set")
	}
	for _, r := range roots {
		b, err := os.ReadFile(filepath.Join(r, "VERSION"))
		if err != nil {
			t.Fatal(err)
		}
		v, _, _ := strings.Cut(string(b), "\n")
		for _, s := range Sets {
			if err := Check(r, v, s); err != nil {
				t.Errorf("set %s: %v", s.Name, err)
			}
			for _, f := range s.pinned() {
				up, err := os.ReadFile(filepath.Join(r, "src", filepath.FromSlash(f.Rel)))
				if err != nil {
					t.Fatal(err)
				}
				for _, p := range f.Pins {
					if names := slices.Contains(p.Go, v); names != (p.SHA256 == Sum(up)) {
						t.Errorf("set %s: %s pin %s names %s = %v, but %s's file has sha256 %s", s.Name, f.Rel, p.SHA256, v, names, v, Sum(up))
					}
				}
			}
		}
	}
}

func TestUnder(t *testing.T) {
	for _, c := range []struct {
		p, dir string
		want   bool
	}{
		{"/a/b/c", "/a/b", true}, {"/a/b", "/a/b", true}, {"/a/bc", "/a/b", false}, {"/a", "/a/b", false}, {"/a/b", "", false},
	} {
		if got := under(c.p, c.dir); got != c.want {
			t.Errorf("under(%q, %q) = %v", c.p, c.dir, got)
		}
	}
}

// fakeGoroot copies every pinned file of sets from the running toolchain
// into a fresh GOROOT/src and returns the GOROOT.
func fakeGoroot(t *testing.T, sets ...Set) string {
	t.Helper()
	goroot, err := goenv.GOROOT()
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	for _, s := range sets {
		for _, f := range s.pinned() {
			b, err := os.ReadFile(filepath.Join(goroot, "src", filepath.FromSlash(f.Rel)))
			if err != nil {
				t.Fatal(err)
			}
			dst := filepath.Join(root, "src", filepath.FromSlash(f.Rel))
			if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(dst, b, 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	return root
}

// split is Fastpath as two sets, one per replaced file, so a merge of sets
// can be compared with the single set.
func split() (Set, Set) {
	a, b := Fastpath, Fastpath
	a.Files, a.Deps, a.Imports = Fastpath.Files[:1], Fastpath.Deps[:1], Fastpath.Imports[:1]
	b.Files, b.Deps, b.Imports = Fastpath.Files[1:], Fastpath.Deps[1:], Fastpath.Imports[1:]
	return a, b
}

// Writing several sets merges them: one overlay.json mapping every set's
// files, and a shadow GOROOT whose real directories lead to all of them. The
// result equals writing one set with the union of their files.
func TestWriteMerges(t *testing.T) {
	a, b := split()
	if !strings.HasPrefix(a.Files[0].Rel, "crypto/") || !strings.HasPrefix(b.Files[0].Rel, "hash/") {
		t.Fatalf("split: %v %v", a.Files, b.Files)
	}
	goroot := fakeGoroot(t, Fastpath)
	e := GoEnv{GOROOT: goroot, GOMODCACHE: "/nonexistent", GOVERSION: "fake"}
	for _, shadow := range []bool{false, true} {
		one, two := t.TempDir(), t.TempDir()
		b1, err := WriteFor(Options{Shadow: shadow}, e, one, Fastpath)
		if err != nil {
			t.Fatal(err)
		}
		b2, err := WriteFor(Options{Shadow: shadow}, e, two, a, b)
		if err != nil {
			t.Fatal(err)
		}
		j1, _ := os.ReadFile(b1.Overlay)
		j2, _ := os.ReadFile(b2.Overlay)
		if got, want := strings.ReplaceAll(string(j2), two, "OUT"), strings.ReplaceAll(string(j1), one, "OUT"); got != want {
			t.Errorf("shadow=%v: merged overlay\n%s\nwant\n%s", shadow, got, want)
		}
		if b2.Shadow != shadow || strings.Count(string(j2), "\": \"") != 2 {
			t.Errorf("shadow=%v: %+v\n%s", shadow, b2, j2)
		}
		if shadow {
			for _, rel := range []string{"src/crypto/internal/fips140/sha256", "src/hash/crc32"} {
				if fi, err := os.Lstat(filepath.Join(two, "goroot", rel)); err != nil || !fi.IsDir() {
					t.Errorf("%s: not a real directory (%v)", rel, err)
				}
			}
		}
	}
}

// Two sets replacing the same file, no sets at all, a file one set replaces
// and another pins as an unchanged Dep, an unpinned file of any one of
// several sets, a missing source and a failing Edit are refused, and nothing
// is written. The pin refusal names the set's Desc.
func TestWriteRefuses(t *testing.T) {
	a, b := split()
	b.Desc = "second half"
	// c replaces b's file and relies on a's replaced file being upstream's.
	c := Set{Name: "c", Desc: "c", Files: b.Files, Deps: a.Files}
	missing := a
	missing.Files = []File{a.Deps[0]} // pinned, but no source under _overlay
	missing.Deps = nil
	goroot := fakeGoroot(t, Fastpath)
	e := GoEnv{GOROOT: goroot, GOVERSION: "go9.99"}
	good := GoEnv{GOROOT: fakeGoroot(t, Fastpath), GOVERSION: "go9.99"}
	if err := os.WriteFile(filepath.Join(goroot, "src", "hash", "crc32", "crc32.go"), []byte("package crc32\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// The syscall set adds syscall/mangosim_wasip1.go; this GOROOT already has it.
	addedRoot := fakeGoroot(t, Syscall)
	if err := os.WriteFile(filepath.Join(addedRoot, "src", "syscall", "mangosim_wasip1.go"), []byte("package syscall\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	both := GoEnv{GOROOT: fakeGoroot(t, Exec, Syscall), GOVERSION: "go9.99"}
	// A set that pins as a Dep the file Exec replaces.
	pinsExec := Syscall
	pinsExec.Name = "pinsexec"
	pinsExec.Files = nil
	pinsExec.Deps = append([]File(nil), Syscall.Deps...)
	pinsExec.Deps = append(pinsExec.Deps, Exec.Files[0])
	editErr := Options{Edit: func(s Set, rel string, src []byte) ([]byte, error) {
		if strings.HasPrefix(rel, "hash/") {
			return nil, fmt.Errorf("edit refused %s", rel)
		}
		return src, nil
	}}
	const dep = "set fastpath replaces crypto/internal/fips140/sha256/sha256block_noasm.go, which set c relies on unchanged (a Dep)"
	for _, c := range []struct {
		name string
		o    Options
		e    GoEnv
		sets []Set
		want string
	}{
		{"none", Options{}, e, nil, "no sets"},
		{"dup", Options{}, e, []Set{Fastpath, Fastpath}, "sets fastpath and fastpath both replace crypto/internal/fips140/sha256/sha256block_noasm.go"},
		{"dep", Options{}, good, []Set{a, c}, dep},
		{"dep-order", Options{}, good, []Set{c, a}, dep},
		{"pin", Options{}, e, []Set{a, b}, "go9.99: GOROOT/src/hash/crc32/crc32.go has sha256 "},
		{"pin", Options{}, e, []Set{a, b}, "not a version mangosim's second half knows"},
		{"pin", Options{}, e, []Set{a, b}, "; build without the second half"},
		{"source", Options{}, good, []Set{missing}, "file does not exist"},
		{"added-exists", Options{}, GoEnv{GOROOT: addedRoot, GOVERSION: "go9.99"}, []Set{Syscall}, "go9.99: GOROOT/src/syscall/mangosim_wasip1.go exists, but mangosim's syscall overlay adds it; upstream now has this file, re-review the set; build without the syscall overlay"},
		{"added-dup", Options{}, both, []Set{Syscall, Syscall}, "sets syscall and syscall both replace syscall/mangosim_wasip1.go"},
		{"added-dep-conflict", Options{}, both, []Set{Exec, pinsExec}, "set exec replaces syscall/syscall_wasip1.go, which set pinsexec relies on unchanged (a Dep)"},
		{"edit", editErr, good, []Set{a, b}, "edit refused hash/crc32/crc32_otherarch.go"},
		{"edit-shadow", Options{Edit: editErr.Edit, Shadow: true}, good, []Set{a, b}, "edit refused hash/crc32/crc32_otherarch.go"},
	} {
		out := filepath.Join(t.TempDir(), "ov")
		bd, err := WriteFor(c.o, c.e, out, c.sets...)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", c.name, err, c.want)
		}
		if bd.Overlay != "" {
			t.Errorf("%s: overlay returned", c.name)
		}
		if _, err := os.Stat(out); err == nil {
			t.Errorf("%s: %s written", c.name, out)
		}
	}
	// Only the pin refusal wraps ErrUnknownToolchain (invariant 1): a caller
	// that falls back to building without the overlay skips a version no set
	// pins, and fails on the added-exists refusal (invariant 2, a set to
	// re-review) and on an error after the checks passed (a missing source).
	for _, c := range []struct {
		name     string
		e        GoEnv
		sets     []Set
		sentinel bool
	}{
		{"pin", e, []Set{a, b}, true},
		{"added-exists", GoEnv{GOROOT: addedRoot, GOVERSION: "go9.99"}, []Set{Syscall}, false},
		{"source", good, []Set{missing}, false},
	} {
		_, err := WriteFor(Options{}, c.e, filepath.Join(t.TempDir(), "ov"), c.sets...)
		if err == nil {
			t.Errorf("%s: no error", c.name)
		}
		if got := errors.Is(err, ErrUnknownToolchain); got != c.sentinel {
			t.Errorf("%s: errors.Is(err, ErrUnknownToolchain) = %v, want %v (%v)", c.name, got, c.sentinel, err)
		}
	}
	// A refused rewrite of an existing out leaves the old one alone.
	out := t.TempDir()
	if _, err := WriteFor(Options{}, good, out, Fastpath); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(filepath.Join(out, "overlay.json"))
	if _, err := WriteFor(editErr, good, out, Fastpath); err == nil {
		t.Fatal("edit error not returned")
	}
	if after, err := os.ReadFile(filepath.Join(out, "overlay.json")); err != nil || !bytes.Equal(before, after) {
		t.Errorf("refused rewrite changed %s (%v)", out, err)
	}
	for _, f := range Fastpath.Files {
		if _, err := os.Stat(filepath.Join(out, "files", filepath.FromSlash(f.Rel))); err != nil {
			t.Errorf("refused rewrite removed %s: %v", f.Rel, err)
		}
	}
	// Exec and Syscall together (both touch package syscall) do not conflict:
	// the added file and the replaced one are written side by side.
	for _, shadow := range []bool{false, true} {
		o := t.TempDir()
		bd, err := WriteFor(Options{Shadow: shadow}, both, o, Exec, Syscall)
		if err != nil {
			t.Fatalf("exec+syscall shadow=%v: %v", shadow, err)
		}
		js, _ := os.ReadFile(bd.Overlay)
		for _, rel := range []string{"syscall/syscall_wasip1.go", "syscall/mangosim_wasip1.go"} {
			if !strings.Contains(string(js), "/src/"+rel+`"`) {
				t.Errorf("shadow=%v: overlay does not map %s:\n%s", shadow, rel, js)
			}
			if _, err := os.Stat(filepath.Join(o, "files", filepath.FromSlash(rel))); err != nil {
				t.Errorf("shadow=%v: %v", shadow, err)
			}
		}
	}
	// the first set alone does not pin crc32.go
	if _, err := WriteFor(Options{}, e, t.TempDir(), a); err != nil {
		t.Errorf("set a alone: %v", err)
	}
	// a set that pins as a Dep a file it replaces itself is no conflict
	self := Fastpath
	self.Deps = append(append([]File(nil), Fastpath.Deps...), Fastpath.Files[0])
	if _, err := WriteFor(Options{}, good, t.TempDir(), self); err != nil {
		t.Errorf("self dep: %v", err)
	}
}

// Edit sees every replaced file of every set and its result is written.
func TestWriteEdit(t *testing.T) {
	goroot := fakeGoroot(t, Fastpath)
	var seen []string
	o := Options{Edit: func(s Set, rel string, src []byte) ([]byte, error) {
		seen = append(seen, s.Name+":"+rel)
		return append(src, "// edited\n"...), nil
	}}
	out := t.TempDir()
	if _, err := WriteFor(o, GoEnv{GOROOT: goroot}, out, Fastpath); err != nil {
		t.Fatal(err)
	}
	if len(seen) != len(Fastpath.Files) {
		t.Fatalf("Edit saw %v", seen)
	}
	for _, f := range Fastpath.Files {
		got, err := os.ReadFile(filepath.Join(out, "files", filepath.FromSlash(f.Rel)))
		if err != nil || !bytes.HasSuffix(got, []byte("// edited\n")) {
			t.Errorf("%s: edit not written (%v)", f.Rel, err)
		}
	}
}
