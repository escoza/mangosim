package compat_test

import (
	"bytes"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"go.escoza.com/mangosim/compat"
)

// mainovPath is the module the main-overlay tests use as the module under
// test, example.com/mainov: a package with Unix files whose build constraint
// wrongly includes wasip1 (lock_unix.go, sub/size_unix.go), a Linux-only file
// an overlay file mirrors (lock_linux.go), a file an overlay file replaces
// (page.go), and a Unix test file (unix_test.go). Without the overlay nothing
// of it builds for wasip1: lockProbe, linuxPage and unixSize are Linux-only,
// and the test names linuxOnly.
const (
	mainovPath = "example.com/mainov"
	mainovUnix = "//go:build !windows"
	// mainovLine is the applied overlay of the pristine module, as Warn and
	// mangosim print it.
	mainovLine = "add extra/probe_wasip1.go, add lock_wasip1.go, add sub/size_wasip1.go, replace page.go, retag lock_unix.go, retag sub/size_unix.go, retag unix_test.go"
)

// mainovSources is the module example.com/mainov as upstream ships it.
func mainovSources() map[string]string {
	return map[string]string{
		"go.mod":            "module " + mainovPath + "\n\ngo 1.24\n",
		"lock.go":           "package mainov\n\nfunc Lock() int { return newLock() + lockProbe() + page() }\n",
		"lock_unix.go":      mainovUnix + "\n\npackage mainov\n\nfunc newLock() int { return 1 }\n",
		"lock_linux.go":     "//go:build linux\n\npackage mainov\n\nfunc lockProbe() int { return 2 }\n\nconst linuxOnly = 2\n",
		"page.go":           "package mainov\n\nfunc page() int { return linuxPage() }\n",
		"page_linux.go":     "//go:build linux\n\npackage mainov\n\nfunc linuxPage() int { return 4096 }\n",
		"unix_test.go":      mainovUnix + "\n\npackage mainov\n\nimport \"testing\"\n\nfunc TestUnix(t *testing.T) { _ = linuxOnly }\n",
		"lock_test.go":      "package mainov\n\nimport \"testing\"\n\nfunc TestLock(t *testing.T) { if Lock() < 4 { t.Fatal(\"lock\") } }\n",
		"sub/size.go":       "package sub\n\nfunc Size() int { return subSize() }\n",
		"sub/size_unix.go":  mainovUnix + "\n\npackage sub\n\nfunc subSize() int { return unixSize() }\n",
		"sub/size_linux.go": "//go:build linux\n\npackage sub\n\nfunc unixSize() int { return 4096 }\n",
		// extra is a package no file of the entry patches: what its Add file
		// checks is its directory and its declarations alone
		"extra/probe.go":       "package extra\n\nfunc Probe() int { return probeSize() }\n",
		"extra/probe_linux.go": "//go:build linux\n\npackage extra\n\nfunc probeSize() int { return 8 }\n",
	}
}

// mainovModule writes the pristine module in a new directory and returns it.
func mainovModule(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	writeFiles(t, dir, mainovSources())
	return dir
}

// mainovOverlay is the overlay files of the mainov entries, as the test's
// _overlay tree holds them: v1.0.0's, and v1.1.0's, which differs in what
// lockProbe returns.
var mainovOverlay = fstest.MapFS{
	"_overlay/" + mainovPath + "@v1.0.0/lock_wasip1.go":        {Data: []byte("//go:build wasip1\n\npackage mainov\n\n// newLock mirrors lock_unix.go, lockProbe lock_linux.go.\nfunc newLock() int { return 1 }\n\nfunc lockProbe() int { return 2 }\n")},
	"_overlay/" + mainovPath + "@v1.0.0/page.go":               {Data: []byte("package mainov\n\nfunc page() int { return 65536 }\n")},
	"_overlay/" + mainovPath + "@v1.0.0/sub/size_wasip1.go":    {Data: []byte("//go:build wasip1\n\npackage sub\n\n// subSize mirrors size_unix.go.\nfunc subSize() int { return 65536 }\n")},
	"_overlay/" + mainovPath + "@v1.0.0/extra/probe_wasip1.go": {Data: []byte("//go:build wasip1\n\npackage extra\n\n// probeSize mirrors probe_linux.go.\nfunc probeSize() int { return 8 }\n")},
	"_overlay/" + mainovPath + "@v1.1.0/lock_wasip1.go":        {Data: []byte("//go:build wasip1\n\npackage mainov\n\nfunc newLock() int { return 1 }\n\nfunc lockProbe() int { return 3 }\n")},
	"_overlay/" + mainovPath + "@v1.1.0/page.go":               {Data: []byte("package mainov\n\nfunc page() int { return 65536 }\n")},
	"_overlay/" + mainovPath + "@v1.1.0/sub/size_wasip1.go":    {Data: []byte("//go:build wasip1\n\npackage sub\n\nfunc subSize() int { return 65536 }\n")},
	"_overlay/" + mainovPath + "@v1.1.0/extra/probe_wasip1.go": {Data: []byte("//go:build wasip1\n\npackage extra\n\nfunc probeSize() int { return 8 }\n")},
	// the any-version entry's file, under its own directory
	"_overlay/" + mainovPath + "@any/sub/size_wasip1.go": {Data: []byte("//go:build wasip1\n\npackage sub\n\n// anySize is this overlay's own; subSize stays upstream's (size_unix.go).\nfunc anySize() int { return 65536 }\n")},
}

// mainovEntry is the entry for the pristine module: its pins are the module's
// bytes, so it applies as long as they are.
func mainovEntry() compat.Module {
	return pinnedEntry(mainovPath, "v1.0.0", "", mainovSources())
}

// pinnedEntry is an entry for the pristine module at path: Add, Replace and
// Retag as mainovSources needs them, the pins taken from files.
func pinnedEntry(path, version, share string, files map[string]string) compat.Module {
	sha := func(rel string) string { return sum256([]byte(files[rel])) }
	return compat.Module{
		Path: path, Version: version, Share: share,
		Add:     []string{"lock_wasip1.go", "extra/probe_wasip1.go", "sub/size_wasip1.go"},
		Replace: map[string]string{"page.go": sha("page.go")},
		Retag: map[string]compat.Retag{
			"lock_unix.go":     {SHA256: sha("lock_unix.go"), Line: mainovUnix},
			"sub/size_unix.go": {SHA256: sha("sub/size_unix.go"), Line: mainovUnix},
			"unix_test.go":     {SHA256: sha("unix_test.go"), Line: mainovUnix, Test: true},
		},
		Pin:  map[string]string{"lock_linux.go": sha("lock_linux.go")},
		Kind: "route", Note: "test entry", Census: []string{"example/mainov"},
	}
}

// addMainovEntries registers the overlay files and, until the test ends,
// entries for mainovPath in place of whatever Modules has for it: the entry
// for the pristine module followed by more. It returns their indexes (the
// last of more is the last of Modules).
func addMainovEntries(t *testing.T, more ...compat.Module) (first, last int) {
	t.Helper()
	compat.WithOverlayFiles(t, mainovOverlay)
	saved := compat.Modules
	t.Cleanup(func() { compat.Modules = saved })
	var ms []compat.Module
	for _, m := range saved {
		if m.Path != mainovPath {
			ms = append(ms, m)
		}
	}
	ms = append(ms, mainovEntry())
	ms = append(ms, more...)
	compat.Modules = ms
	return len(ms) - 1 - len(more), len(ms) - 1
}

// mainSkipped is p's Skipped entry for the module under test, or nil.
func mainSkipped(p compat.Prep) *compat.Skipped {
	for _, s := range p.Skipped {
		if s.Main {
			return &s
		}
	}
	return nil
}

// mainWarn is p's Warn line on the module under test, "" when there is none.
func mainWarn(p compat.Prep) string {
	var line string
	for _, w := range p.Warn {
		if strings.Contains(w, "main module") {
			if line != "" {
				return "several: " + strings.Join(p.Warn, " | ")
			}
			line = w
		}
	}
	return line
}

// snapshot is the sha256 of every regular file under dir, by slash path.
func snapshot(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		out[filepath.ToSlash(rel)] = sum256(b)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// goTestCompile runs `go test -c` of pkg for wasip1 with flags (the tests of
// the module are compiled, not run).
func goTestCompile(t *testing.T, dir string, flags []string, pkg string) ([]byte, error) {
	t.Helper()
	args := append(append([]string{"test", "-c", "-o", os.DevNull}, flags...), pkg) // compiled, never run
	return goTry(dir, []string{"GOOS=wasip1", "GOARCH=wasm"}, args...)
}

func appendToFile(t *testing.T, dir, rel, s string) {
	t.Helper()
	f, err := os.OpenFile(filepath.Join(dir, filepath.FromSlash(rel)), os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(s); err != nil {
		t.Fatal(err)
	}
}

func fileSHA256Of(t *testing.T, dir, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatal(err)
	}
	return sum256(b)
}

// cachedModule is <module cache>/<path>@<ver>, or skips when it is not there.
func cachedModule(t *testing.T, p, ver string) string {
	t.Helper()
	b, err := exec.Command(goCmd, "env", "GOMODCACHE").Output()
	if err != nil {
		t.Fatal(err)
	}
	d := filepath.Join(strings.TrimSpace(string(b)), filepath.FromSlash(p+"@"+ver))
	if _, err := os.Stat(filepath.Join(d, "go.mod")); err != nil {
		t.Skipf("%s@%s is not in the module cache", p, ver)
	}
	return d
}

// TestMainOverlayApplies is the failing-on-old test of the main-module
// overlay: the module under test, whose path has an entry, gets that entry's
// overlay in place, from every Prepare, and nothing on disk changes. With
// the main module skipped as it used to be, Prepare applied nothing and the
// package did not build for wasip1.
func TestMainOverlayApplies(t *testing.T) {
	addMainovEntries(t)
	dir := mainovModule(t)
	if out, err := wasip1(dir, nil, "./..."); err == nil || !strings.Contains(string(out), "undefined: lockProbe") {
		t.Fatalf("builds for wasip1 without the overlay:\n%s", out)
	}
	if out, err := goTestCompile(t, dir, nil, "./..."); err == nil || !strings.Contains(string(out), "undefined: linuxOnly") {
		t.Fatalf("the tests compile for wasip1 without the overlay:\n%s", out)
	}
	before := snapshot(t, dir)
	pins := map[string]string{}
	for _, rel := range []string{"page.go", "lock_unix.go", "sub/size_unix.go", "unix_test.go", "lock_linux.go"} {
		pins[rel] = fileSHA256Of(t, dir, rel)
	}
	for name, prep := range map[string]func(string, string, string, string) compat.Prep{"Prepare": compat.Prepare, "PrepareGuest": compat.PrepareGuest} {
		p := prep(goCmd, dir, "", t.TempDir())
		if p.Note != "" || len(p.Skipped) != 0 || len(p.Applied) != 1 || p.MainOverlay == nil {
			t.Fatalf("%s: %+v", name, p)
		}
		mo := p.MainOverlay
		if mo.Path != mainovPath || mo.Matched != "v1.0.0" || compat.FormatOverlayFiles(mo.Files) != mainovLine {
			t.Errorf("%s: MainOverlay %+v, want files %q", name, mo, mainovLine)
		}
		if len(mo.Pins) != len(pins) {
			t.Errorf("%s: pins %v, want %d", name, mo.Pins, len(pins))
		}
		for rel, sha := range pins {
			if mo.Pins[rel] != sha {
				t.Errorf("%s: pins[%s] = %q, want %q", name, rel, mo.Pins[rel], sha)
			}
		}
		if w := mainWarn(p); w != "compat: overlay on main module "+mainovPath+" (matched v1.0.0; disk unchanged): "+mainovLine {
			t.Errorf("%s: Warn %q", name, p.Warn)
		}
		if a := p.Applied[0]; a.Path != mainovPath || a.Version != "v1.0.0" {
			t.Errorf("%s: applied %s@%s", name, a.Path, a.Version)
		}
		if e := p.Explain(mainovPath + "/sub"); e != "compat: the overlay for "+mainovPath+"@v1.0.0 is applied (route) and this package still fails" {
			t.Errorf("%s: Explain: %q", name, e)
		}
		if p.Build.Modfile != "" {
			t.Errorf("%s: a modfile %q was written for the module under test alone", name, p.Build.Modfile)
		}
		if b, err := os.ReadFile(p.Build.Overlay); err != nil || !bytes.Contains(b, []byte(`"`+filepath.Join(dir, "lock_unix.go")+`"`)) || bytes.Contains(b, []byte("-replace")) {
			t.Errorf("%s: overlay %s: %v\n%s", name, p.Build.Overlay, err, b)
		}
		if o, err := wasip1(dir, p.Flags(), "./..."); err != nil {
			t.Errorf("%s: does not build with the overlay: %v\n%s", name, err, o)
		}
		if name == "Prepare" {
			if o, err := goTestCompile(t, dir, p.Flags(), "./..."); err != nil { // the _test.go retag: go test compiles unix_test.go
				t.Errorf("the tests do not compile with the overlay: %v\n%s", err, o)
			}
		}
	}
	// PrepareAt, as mangosim env calls it: the flags name the final directory
	final := filepath.Join(t.TempDir(), "compat-1")
	p := compat.Scope{}.PrepareAt(goCmd, dir, "", compat.Place{Out: filepath.Join(t.TempDir(), "tmp"), Final: final})
	if p.Note != "" || p.MainOverlay == nil || compat.FormatOverlayFiles(p.MainOverlay.Files) != mainovLine || !strings.HasPrefix(p.Build.Overlay, final+string(filepath.Separator)) || p.Build.Modfile != "" {
		t.Errorf("PrepareAt: %+v", p)
	}
	// Resolve (the strict path) and Write find the main module too
	found, err := compat.Resolve(goCmd, dir, "")
	if err != nil || len(found) != 1 {
		t.Errorf("Resolve: %v, %d found", err, len(found))
	}
	bd, err := compat.Write(goCmd, dir, "", t.TempDir(), true)
	if err != nil || bd.Modfile != "" || bd.Overlay == "" {
		t.Errorf("Write: %+v %v", bd, err)
	}
	// Nothing of the module was written.
	after := snapshot(t, dir)
	if len(after) != len(before) {
		t.Errorf("files before %d, after %d: something was written into the module", len(before), len(after))
	}
	for k, v := range before {
		if after[k] != v {
			t.Errorf("%s changed on disk", k)
		}
	}
}

// TestMainOverlayAddBesideReplace: a file the entry replaces is out of the
// build, so the collision check of an Add file leaves it out: here the
// overlay moves page() from page.go (which it replaces by a file without
// it) into an added wasip1 file, both upstream and overlay naming page, and
// the entry applies and the module builds.
func TestMainOverlayAddBesideReplace(t *testing.T) {
	addMainovEntries(t)
	compat.WithOverlayFiles(t, fstest.MapFS{
		"_overlay/" + mainovPath + "@v1.0.0/page.go":        {Data: []byte("package mainov\n")},
		"_overlay/" + mainovPath + "@v1.0.0/page_wasip1.go": {Data: []byte("//go:build wasip1\n\npackage mainov\n\n// page mirrors the page.go it moved out of.\nfunc page() int { return 65536 }\n")},
	})
	moved := false
	for i := range compat.Modules {
		if m := &compat.Modules[i]; m.Path == mainovPath && m.Version == "v1.0.0" {
			m.Add = append([]string{"page_wasip1.go"}, m.Add...)
			moved = true
		}
	}
	if !moved {
		t.Fatal("no entry for " + mainovPath + "@v1.0.0")
	}
	dir := mainovModule(t)
	p := compat.Prepare(goCmd, dir, "", t.TempDir())
	if p.Note != "" || p.MainOverlay == nil || mainSkipped(p) != nil || compat.FormatOverlayFiles(p.MainOverlay.Files) != "add extra/probe_wasip1.go, add lock_wasip1.go, add page_wasip1.go, add sub/size_wasip1.go, replace page.go, retag lock_unix.go, retag sub/size_unix.go, retag unix_test.go" {
		t.Fatalf("Prepare: %+v", p)
	}
	if o, err := wasip1(dir, p.Flags(), "./..."); err != nil {
		t.Errorf("does not build with the overlay: %v\n%s", err, o)
	}
}

// addLocalDep makes the module in dir (under root) require example.com/dep
// and import it: the dependency is a directory beside the module (a replace
// directive), so nothing is fetched.
func addLocalDep(t *testing.T, root, dir string) {
	t.Helper()
	writeFiles(t, dir, map[string]string{
		"go.mod": "module " + mainovPath + "\n\ngo 1.24\n\nrequire example.com/dep v1.0.0\n\nreplace example.com/dep => ../dep\n",
		"dep.go": "package mainov\n\nimport \"example.com/dep\"\n\nvar _ = dep.C\n",
	})
	writeFiles(t, filepath.Join(root, "dep"), map[string]string{"go.mod": "module example.com/dep\n\ngo 1.24\n", "dep.go": "package dep\n\nconst C = 1\n"})
}

// TestMainOverlayVendor: a vendor tree gets the overlay for the module under
// test as any tree does (prepareVendor: go list -m names the module, and
// mainMatch runs on the module root), in place, with no modfile; the vendored
// dependency is not one compat knows and is left alone. A refusal is
// reported as elsewhere.
func TestMainOverlayVendor(t *testing.T) {
	addMainovEntries(t)
	root := t.TempDir()
	dir := filepath.Join(root, "m")
	writeFiles(t, dir, mainovSources())
	addLocalDep(t, root, dir)
	goRun(t, dir, "mod", "vendor")
	if _, err := os.Stat(filepath.Join(dir, "vendor", "modules.txt")); err != nil {
		t.Fatalf("go mod vendor wrote no vendor tree: %v", err)
	}
	if o, err := wasip1(dir, nil, "./..."); err == nil {
		t.Fatalf("builds for wasip1 without the overlay:\n%s", o)
	}
	before := snapshot(t, dir)
	p := compat.Prepare(goCmd, dir, "", t.TempDir())
	if p.Note != "" || p.MainOverlay == nil || compat.FormatOverlayFiles(p.MainOverlay.Files) != mainovLine || p.Build.Modfile != "" || len(p.Skipped) != 0 || len(p.Applied) != 1 || mainWarn(p) != "compat: overlay on main module "+mainovPath+" (matched v1.0.0; disk unchanged): "+mainovLine {
		t.Errorf("vendor tree: %+v", p)
	}
	if o, err := wasip1(dir, p.Flags(), "./..."); err != nil {
		t.Errorf("vendor tree: does not build with the overlay: %v\n%s", err, o)
	}
	if o, err := goTestCompile(t, dir, p.Flags(), "./..."); err != nil {
		t.Errorf("vendor tree: the tests do not compile with the overlay: %v\n%s", err, o)
	}
	after := snapshot(t, dir)
	if len(after) != len(before) {
		t.Errorf("files before %d, after %d: something was written into the module", len(before), len(after))
	}
	for k, v := range before {
		if after[k] != v {
			t.Errorf("%s changed on disk", k)
		}
	}
	appendToFile(t, dir, "lock_linux.go", "\n")
	p = compat.Prepare(goCmd, dir, "", t.TempDir())
	if s := mainSkipped(p); p.MainOverlay != nil || p.Flags() != nil || s == nil || !strings.Contains(s.Note, "pin lock_linux.go sha256 mismatch") {
		t.Errorf("vendor tree, a pin edited: %+v", p)
	}
}

// TestMainOverlayRefusedBesideEntry: the module under test is refused while
// a dependency has an entry that applies, from the module cache (copies
// layout, a modfile) and from a vendor tree (in place). The dependency's
// overlay is written, and the refusal of the module under test is said once
// in Warn (mainWarn is "several: ..." when the line repeats), with the build
// of the module as it is without its overlay.
func TestMainOverlayRefusedBesideEntry(t *testing.T) {
	for _, vendor := range []bool{false, true} {
		name := "copies"
		if vendor {
			name = "vendor"
		}
		t.Run(name, func(t *testing.T) {
			addMainovEntries(t)
			anyProxy(t, "v1.0.0") // example.com/anyver from a file proxy, an empty module cache, -mod=mod
			addAnyEntry(t, compat.NoWasip1Files("unix"))
			dir := filepath.Join(t.TempDir(), "m")
			writeFiles(t, dir, mainovSources())
			writeFiles(t, dir, map[string]string{
				"go.mod": "module " + mainovPath + "\n\ngo 1.24\n\nrequire example.com/anyver v1.0.0\n",
				"dep.go": "package mainov\n\nimport \"example.com/anyver/unix\"\n\nvar _ = unix.Linux\n",
			})
			goRun(t, dir, "mod", "tidy")
			if vendor {
				goRun(t, dir, "mod", "vendor")
				t.Setenv("GOFLAGS", "")
			}
			appendToFile(t, dir, "lock_linux.go", "\n")
			before := snapshot(t, dir)
			p := compat.Prepare(goCmd, dir, "", t.TempDir())
			if s := mainSkipped(p); p.Note != "" || p.MainOverlay != nil || (p.Build.Modfile != "") == vendor || len(p.Applied) != 1 || p.Applied[0].Path != anyPath || s == nil || !strings.Contains(s.Note, "pin lock_linux.go sha256 mismatch") {
				t.Fatalf("Prepare: %+v", p)
			}
			if w := mainWarn(p); !strings.HasPrefix(w, "compat: overlay skipped for main module "+mainovPath+" (supported: v1.0.0): v1.0.0: pin lock_linux.go sha256 mismatch") {
				t.Errorf("Warn %q: the refusal once", p.Warn)
			}
			if e := p.Explain(mainovPath + "/sub"); !strings.HasPrefix(e, "compat: "+mainovPath+" is the module being built; its overlay entries (v1.0.0) did not match: v1.0.0: pin lock_linux.go sha256 mismatch") {
				t.Errorf("Explain: %q", e)
			}
			if o, err := wasip1(dir, p.Flags(), "./..."); err == nil || !strings.Contains(string(o), "undefined: lockProbe") {
				t.Errorf("the module builds for wasip1 as if overlaid: %v\n%s", err, o)
			}
			after := snapshot(t, dir)
			for k, v := range before {
				if after[k] != v {
					t.Errorf("%s changed on disk", k)
				}
			}
			if len(after) != len(before) {
				t.Errorf("files before %d, after %d: something was written into the module", len(before), len(after))
			}
		})
	}
}

// Every way the module under test is not the one its entry was written for:
// the overlay is not applied, Prep says why (Skipped.Note, Warn, Explain),
// nothing is written, and the build is what it is without compat.
func TestMainOverlaySkips(t *testing.T) {
	edit := func(rel, add string) func(*testing.T, string, *compat.Module, *[]compat.Module) {
		return func(t *testing.T, d string, _ *compat.Module, _ *[]compat.Module) { appendToFile(t, d, rel, add) }
	}
	plant := func(files map[string]string) func(*testing.T, string, *compat.Module, *[]compat.Module) {
		return func(t *testing.T, d string, _ *compat.Module, _ *[]compat.Module) { writeFiles(t, d, files) }
	}
	cases := []struct {
		name string
		mut  func(t *testing.T, dir string, e *compat.Module, more *[]compat.Module)
		want string // in the reason
	}{
		{"pin file edited", edit("lock_linux.go", "\n"), "pin lock_linux.go sha256 mismatch"},
		{"replace file edited", edit("page.go", "// x\n"), "replace page.go sha256 mismatch"},
		{"retag file edited", edit("lock_unix.go", "\n"), "retag lock_unix.go sha256 mismatch"},
		{"retag test file edited", edit("unix_test.go", "\n"), "retag unix_test.go sha256 mismatch"},
		{"retag file no longer builds for wasip1", func(t *testing.T, d string, e *compat.Module, _ *[]compat.Module) {
			// the pin follows the file: only the build constraint refuses it
			const line = "//go:build !windows && !wasip1"
			writeFiles(t, d, map[string]string{"lock_unix.go": line + "\n\npackage mainov\n\nfunc newLock() int { return 1 }\n"})
			e.Retag["lock_unix.go"] = compat.Retag{SHA256: fileSHA256Of(t, d, "lock_unix.go"), Line: line}
		}, "retag lock_unix.go no longer builds for wasip1"},
		{"retag constraint line gone", func(t *testing.T, d string, e *compat.Module, _ *[]compat.Module) {
			writeFiles(t, d, map[string]string{"lock_unix.go": "package mainov\n\nfunc newLock() int { return 1 }\n"})
			e.Retag["lock_unix.go"] = compat.Retag{SHA256: fileSHA256Of(t, d, "lock_unix.go"), Line: mainovUnix}
		}, `retag lock_unix.go no longer has the constraint line "//go:build !windows"`},
		{"untagged retag file grew a constraint", func(t *testing.T, d string, e *compat.Module, _ *[]compat.Module) {
			// the pin follows the file: only the constraint it grew refuses it
			writeFiles(t, d, map[string]string{"lock_unix.go": "//go:build linux\n\npackage mainov\n\nfunc newLock() int { return 1 }\n"})
			e.Retag["lock_unix.go"] = compat.Retag{SHA256: fileSHA256Of(t, d, "lock_unix.go"), Line: ""}
		}, `retag lock_unix.go carries the build constraint "//go:build linux" now; the entry pins an untagged file`},
		{"add package directory gone", func(t *testing.T, d string, _ *compat.Module, _ *[]compat.Module) {
			if err := os.RemoveAll(filepath.Join(d, "extra")); err != nil {
				t.Fatal(err)
			}
		}, "add extra/probe_wasip1.go: the package directory extra is not in the module"},
		{"retagged package directory gone", func(t *testing.T, d string, _ *compat.Module, _ *[]compat.Module) {
			if err := os.RemoveAll(filepath.Join(d, "sub")); err != nil {
				t.Fatal(err)
			}
		}, "retag sub/size_unix.go is not a regular file of the module"},
		{"add file already upstream", plant(map[string]string{"lock_wasip1.go": "package mainov\n"}), "add lock_wasip1.go: upstream has this file now"},
		{"upstream added a wasip1 file declaring the symbol", plant(map[string]string{"other_wasip1.go": "//go:build wasip1\n\npackage mainov\n\nfunc lockProbe() int { return 2 }\n"}), "add lock_wasip1.go: upstream other_wasip1.go builds for wasip1 and declares lockProbe"},
		{"upstream added a wasip1 file declaring a method of the overlay", func(t *testing.T, d string, _ *compat.Module, _ *[]compat.Module) {
			// the overlay's Add file declares a type with a method (a pointer receiver); upstream's new file declares the same method on it
			compat.WithOverlayFiles(t, fstest.MapFS{"_overlay/" + mainovPath + "@v1.0.0/lock_wasip1.go": {Data: []byte("//go:build wasip1\n\npackage mainov\n\nfunc newLock() int { return 1 }\n\nfunc lockProbe() int { return 2 }\n\ntype lockT struct{}\n\nfunc (l *lockT) hold() int { return 1 }\n")}})
			writeFiles(t, d, map[string]string{"other_wasm.go": "//go:build wasm\n\npackage mainov\n\nfunc (l lockT) hold() int { return 1 }\n"})
		}, "add lock_wasip1.go: upstream other_wasm.go builds for wasip1 and declares lockT.hold"},
		{"upstream wasip1 file in another package", plant(map[string]string{"zz_wasip1.go": "//go:build wasip1\n\npackage other\n"}), "add lock_wasip1.go: upstream zz_wasip1.go builds for wasip1 in package other, not mainov"},
		{"no file of the add package declares the package", func(t *testing.T, d string, _ *compat.Module, _ *[]compat.Module) {
			// upstream renamed the package and left nothing that builds for wasip1: a file of ours would join a package that is not there
			os.Remove(filepath.Join(d, "extra", "probe.go"))
			writeFiles(t, d, map[string]string{"extra/probe_linux.go": "//go:build linux\n\npackage probepkg\n\nfunc probeSize() int { return 8 }\n"})
		}, "add extra/probe_wasip1.go: no file of package extra declares package extra"},
		{"add file whose package every wasip1 file left", plant(map[string]string{"lock.go": "//go:build linux\n\npackage mainov\n\nfunc Lock() int { return 0 }\n"}), ""},
		{"unparseable file in the add package", plant(map[string]string{"broken.go": "package mainov\n\nfunc (\n"}), "cannot parse upstream broken.go"},
		{"malformed build line in the add package", plant(map[string]string{"badbuild.go": "//go:build linux &&\n\npackage mainov\n"}), "cannot tell whether upstream badbuild.go builds for wasip1"},
		{"ambiguous: two entries with different overlays match", func(t *testing.T, _ string, _ *compat.Module, more *[]compat.Module) {
			*more = append(*more, pinnedEntry(mainovPath, "v1.1.0", "", mainovSources()))
		}, "ambiguous: entries v1.0.0 and v1.1.0 both match"},
		{"unguarded entry with no pin", func(t *testing.T, _ string, e *compat.Module, _ *[]compat.Module) {
			*e = compat.Module{Path: mainovPath, Version: "v1.0.0", Add: []string{"lock_wasip1.go"}, Kind: "stub"}
		}, "the entry pins no upstream file"},
		{"any-version entry whose guard fails", func(t *testing.T, d string, e *compat.Module, _ *[]compat.Module) {
			writeFiles(t, d, map[string]string{"sub/zz_wasip1.go": "//go:build wasip1\n\npackage sub\n"})
			*e = compat.Module{Path: mainovPath, AnyVersion: true, Guard: compat.NoWasip1Files("sub", "size.go", "size_unix.go"), Add: []string{"sub/size_wasip1.go"}, Kind: "stub"}
		}, "guard: upstream sub/zz_wasip1.go builds for wasip1"},
		{"any-version entry without a guard", func(t *testing.T, _ string, e *compat.Module, _ *[]compat.Module) {
			*e = compat.Module{Path: mainovPath, AnyVersion: true, Add: []string{"sub/size_wasip1.go"}, Kind: "stub"}
		}, "guard: the any-version entry has no guard"},
		{"pin file gone", func(t *testing.T, d string, _ *compat.Module, _ *[]compat.Module) {
			os.Remove(filepath.Join(d, "lock_linux.go"))
		}, "pin lock_linux.go is not a regular file of the module"},
		{"retag file gone", func(t *testing.T, d string, _ *compat.Module, _ *[]compat.Module) {
			os.Remove(filepath.Join(d, "unix_test.go"))
		}, "retag unix_test.go is not a regular file of the module"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			i, _ := addMainovEntries(t)
			more := []compat.Module{}
			dir := mainovModule(t)
			c.mut(t, dir, &compat.Modules[i], &more)
			compat.Modules = append(compat.Modules, more...)
			before := snapshot(t, dir)
			_, plainErr := wasip1(dir, nil, "./...")
			p := compat.Prepare(goCmd, dir, "", t.TempDir())
			if c.want == "" {
				// nothing the check reads changed: the overlay still applies
				if p.MainOverlay == nil || p.Note != "" || len(p.Skipped) != 0 || compat.FormatOverlayFiles(p.MainOverlay.Files) != mainovLine {
					t.Fatalf("a file of another platform's constraint is nothing the check reads: %+v", p)
				}
				return
			}
			if p.MainOverlay != nil || len(p.Applied) != 0 || p.Flags() != nil || p.Note != "" {
				t.Fatalf("Prepare applied something: %+v", p)
			}
			s := mainSkipped(p)
			if s == nil || s.Path != mainovPath || s.Supported == "" {
				t.Fatalf("Skipped %+v, want the main module", p.Skipped)
			}
			if !strings.Contains(s.Note, c.want) {
				t.Fatalf("Skipped %+v, want a note containing %q", p.Skipped, c.want)
			}
			if len(p.Skipped) != 1 {
				t.Errorf("Skipped %+v, want only the main module", p.Skipped)
			}
			if w := mainWarn(p); w != "compat: overlay skipped for main module "+mainovPath+" (supported: "+s.Supported+"): "+s.Note {
				t.Errorf("Warn %q", p.Warn)
			}
			if e := p.Explain(mainovPath + "/sub"); !strings.HasPrefix(e, "compat: "+mainovPath+" is the module being built; its overlay entries ("+s.Supported+") did not match: ") || !strings.Contains(e, c.want) {
				t.Errorf("Explain: %q", e)
			}
			// the build is what it is without compat, and the module is as it was
			if got, err := wasip1(dir, p.Flags(), "./..."); (err == nil) != (plainErr == nil) {
				t.Errorf("with p.Flags() the build's outcome %v differs from the plain build's %v:\n%s", err, plainErr, got)
			}
			if after := snapshot(t, dir); len(after) != len(before) {
				t.Errorf("files before %d, after %d: something was written into the module", len(before), len(after))
			}
		})
	}
}

// A fork of a known dependency is not overlaid while the module under test
// is; a fork of the module under test, under its own module path, is not one
// compat knows and gets nothing, as any unknown module.
func TestMainOverlayFork(t *testing.T) {
	t.Run("replaced dependency", func(t *testing.T) {
		addMainovEntries(t, compat.Module{Path: "example.com/dep", Version: "v1.0.0", Kind: "stub",
			Retag: map[string]compat.Retag{"dep.go": {SHA256: strings.Repeat("0", 64), Line: "//go:build linux"}}})
		root := t.TempDir()
		dir := filepath.Join(root, "m")
		writeFiles(t, dir, mainovSources())
		writeFiles(t, dir, map[string]string{
			"go.mod": "module " + mainovPath + "\n\ngo 1.24\n\nrequire example.com/dep v1.0.0\n\nreplace example.com/dep => ../dep-fork\n",
			"dep.go": "package mainov\n\nimport _ \"example.com/dep\"\n",
		})
		writeFiles(t, filepath.Join(root, "dep-fork"), map[string]string{"go.mod": "module example.com/dep-fork\n\ngo 1.24\n", "dep.go": "package dep\n"})
		p := compat.Prepare(goCmd, dir, "", t.TempDir())
		if p.MainOverlay == nil || compat.FormatOverlayFiles(p.MainOverlay.Files) != mainovLine || len(p.Applied) != 1 || p.Applied[0].Path != mainovPath || p.Note != "" {
			t.Fatalf("Prepare: %+v", p)
		}
		if len(p.Skipped) != 1 || p.Skipped[0].Path != "example.com/dep" || p.Skipped[0].Target == "" {
			t.Errorf("the fork: %+v", p.Skipped)
		}
		if o, err := wasip1(dir, p.Flags(), "./..."); err != nil {
			t.Errorf("does not build with the overlay: %v\n%s", err, o)
		}
	})
	t.Run("fork of the module under test", func(t *testing.T) {
		addMainovEntries(t)
		dir := mainovModule(t)
		writeFiles(t, dir, map[string]string{"go.mod": "module example.com/mainov-fork\n\ngo 1.24\n"})
		p := compat.Prepare(goCmd, dir, "", t.TempDir())
		if p.MainOverlay != nil || len(p.Applied) != 0 || len(p.Skipped) != 0 || len(p.Warn) != 0 || p.Flags() != nil {
			t.Errorf("a fork under its own module path: %+v", p)
		}
	})
}

// Two entries that both match with the same overlay (Share) are one, the
// first in Modules; when none matches, the one with the most checks passed
// names the reason, the first of equals.
func TestMainOverlaySeveralEntries(t *testing.T) {
	shared := pinnedEntry(mainovPath, "v1.0.1", "v1.0.0", mainovSources())
	other := pinnedEntry(mainovPath, "v1.1.0", "", mainovSources())
	t.Run("same overlay: the first entry", func(t *testing.T) {
		addMainovEntries(t, shared)
		p := compat.Prepare(goCmd, mainovModule(t), "", t.TempDir())
		if p.MainOverlay == nil || p.MainOverlay.Matched != "v1.0.0" || p.Note != "" || len(p.Skipped) != 0 || len(p.Applied) != 1 || p.Applied[0].Version != "v1.0.0" {
			t.Errorf("Prepare: %+v", p)
		}
	})
	t.Run("closest entry names the reason", func(t *testing.T) {
		_, last := addMainovEntries(t, shared, other)
		dir := mainovModule(t)
		appendToFile(t, dir, "page.go", "// x\n")
		compat.Modules[last].Retag["lock_unix.go"] = compat.Retag{SHA256: strings.Repeat("0", 64), Line: mainovUnix} // v1.1.0 fails one check more than the others
		p := compat.Prepare(goCmd, dir, "", t.TempDir())
		s := mainSkipped(p)
		if s == nil || s.Note != "v1.0.0: replace page.go sha256 mismatch (have "+fileSHA256Of(t, dir, "page.go")+", want "+sum256([]byte(mainovSources()["page.go"]))+")" || s.Supported != "v1.0.0, v1.0.1, v1.1.0" {
			t.Errorf("Skipped %+v", p.Skipped)
		}
		// an equal count names the first of Modules
		compat.Modules[last].Retag["lock_unix.go"] = mainovEntry().Retag["lock_unix.go"]
		if s := mainSkipped(compat.Prepare(goCmd, dir, "", t.TempDir())); s == nil || !strings.HasPrefix(s.Note, "v1.0.0: replace page.go sha256 mismatch") {
			t.Errorf("equal counts: %+v", s)
		}
	})
}

// TestMainOverlayAmbiguity verifies every component of overlayIdentity (src,
// Add, Replace, Retag keys and Retag constraint lines): two entries that both
// pass mainCheck on the same module are refused as ambiguous in either Modules
// order whenever any component differs, and applied (the first entry) when
// every component matches even if Pin differs.
func TestMainOverlayAmbiguity(t *testing.T) {
	ov := fstest.MapFS{}
	for k, v := range mainovOverlay {
		ov[k] = v
	}
	ov["_overlay/"+mainovPath+"@v1.0.0/lock.go"] = &fstest.MapFile{
		Data: []byte("package mainov\n\nfunc Lock() int { return newLock() + lockProbe() + page() }\n"),
	}
	cases := []struct {
		name          string
		pair          func(t *testing.T, dir string) (compat.Module, compat.Module)
		wantAmbiguous bool
	}{
		{
			name: "control: shared src and same overlay, different Pin",
			pair: func(t *testing.T, dir string) (compat.Module, compat.Module) {
				a := mainovEntry()
				b := pinnedEntry(mainovPath, "v1.0.1", "v1.0.0", mainovSources())
				b.Pin["lock.go"] = fileSHA256Of(t, dir, "lock.go")
				return a, b
			},
			wantAmbiguous: false,
		},
		{
			name: "different overlay dir (src)",
			pair: func(t *testing.T, _ string) (compat.Module, compat.Module) {
				return mainovEntry(), pinnedEntry(mainovPath, "v1.1.0", "", mainovSources())
			},
			wantAmbiguous: true,
		},
		{
			name: "shared src, different Add (last dropped)",
			pair: func(t *testing.T, _ string) (compat.Module, compat.Module) {
				a := mainovEntry()
				b := pinnedEntry(mainovPath, "v1.0.1", "v1.0.0", mainovSources())
				b.Add = []string{"lock_wasip1.go", "extra/probe_wasip1.go"}
				return a, b
			},
			wantAmbiguous: true,
		},
		{
			name: "shared src, different Add (first dropped)",
			pair: func(t *testing.T, _ string) (compat.Module, compat.Module) {
				a := mainovEntry()
				b := pinnedEntry(mainovPath, "v1.0.1", "v1.0.0", mainovSources())
				b.Add = []string{"extra/probe_wasip1.go", "sub/size_wasip1.go"}
				return a, b
			},
			wantAmbiguous: true,
		},
		{
			name: "shared src, different Replace (key dropped)",
			pair: func(t *testing.T, _ string) (compat.Module, compat.Module) {
				a := mainovEntry()
				b := pinnedEntry(mainovPath, "v1.0.1", "v1.0.0", mainovSources())
				b.Replace = nil
				return a, b
			},
			wantAmbiguous: true,
		},
		{
			name: "shared src, different Replace (same count, different key)",
			pair: func(t *testing.T, dir string) (compat.Module, compat.Module) {
				a := mainovEntry()
				b := pinnedEntry(mainovPath, "v1.0.1", "v1.0.0", mainovSources())
				b.Replace = map[string]string{"lock.go": fileSHA256Of(t, dir, "lock.go")}
				return a, b
			},
			wantAmbiguous: true,
		},
		{
			name: "shared src, different Retag (key dropped)",
			pair: func(t *testing.T, _ string) (compat.Module, compat.Module) {
				a := mainovEntry()
				b := pinnedEntry(mainovPath, "v1.0.1", "v1.0.0", mainovSources())
				delete(b.Retag, "unix_test.go")
				return a, b
			},
			wantAmbiguous: true,
		},
		{
			name: "shared src, different Retag (same keys, different Line)",
			pair: func(t *testing.T, dir string) (compat.Module, compat.Module) {
				const altLine = "// +build !windows"
				writeFiles(t, dir, map[string]string{
					"unix_test.go": mainovUnix + "\n" + altLine + "\n\npackage mainov\n\nimport \"testing\"\n\nfunc TestUnix(t *testing.T) { _ = linuxOnly }\n",
				})
				sha := fileSHA256Of(t, dir, "unix_test.go")
				a := mainovEntry()
				a.Retag["unix_test.go"] = compat.Retag{SHA256: sha, Line: mainovUnix, Test: true}
				b := pinnedEntry(mainovPath, "v1.0.1", "v1.0.0", mainovSources())
				b.Retag["unix_test.go"] = compat.Retag{SHA256: sha, Line: altLine, Test: true}
				return a, b
			},
			wantAmbiguous: true,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			compat.WithOverlayFiles(t, ov)
			saved := compat.Modules
			t.Cleanup(func() { compat.Modules = saved })
			var base []compat.Module
			for _, m := range saved {
				if m.Path != mainovPath {
					base = append(base, m)
				}
			}
			setModules := func(entries ...compat.Module) {
				compat.Modules = append(append([]compat.Module(nil), base...), entries...)
			}
			dir := mainovModule(t)
			a, b := c.pair(t, dir)
			// Each entry alone must match and apply, so the pair outcome tests
			// overlayIdentity rather than an accidental mainCheck failure.
			for _, one := range []compat.Module{a, b} {
				setModules(one)
				p := compat.Prepare(goCmd, dir, "", t.TempDir())
				if p.MainOverlay == nil || p.MainOverlay.Matched != one.Version || len(p.Skipped) != 0 {
					t.Fatalf("entry %s alone did not apply: %+v", one.Version, p)
				}
			}
			for _, ord := range [][2]compat.Module{{a, b}, {b, a}} {
				first, second := ord[0], ord[1]
				setModules(first, second)
				p := compat.Prepare(goCmd, dir, "", t.TempDir())
				if !c.wantAmbiguous {
					if p.MainOverlay == nil || p.MainOverlay.Matched != first.Version || len(p.Skipped) != 0 || len(p.Applied) != 1 || p.Applied[0].Version != first.Version {
						t.Errorf("order [%s, %s]: want %s applied, got %+v", first.Version, second.Version, first.Version, p)
					}
					continue
				}
				want := "ambiguous: entries " + first.Version + " and " + second.Version + " both match"
				s := mainSkipped(p)
				if p.MainOverlay != nil || len(p.Applied) != 0 || p.Flags() != nil || p.Note != "" || s == nil || s.Note != want {
					t.Errorf("order [%s, %s]: want %q, got %+v", first.Version, second.Version, want, p)
				}
				if s != nil {
					if w := mainWarn(p); w != "compat: overlay skipped for main module "+mainovPath+" (supported: "+s.Supported+"): "+want {
						t.Errorf("order [%s, %s]: Warn %q", first.Version, second.Version, p.Warn)
					}
				}
			}
		})
	}
}

// TestMainOverlayDeclCollision verifies parseDecls and checkAddPackage across
// every top-level declaration kind (func, method with pointer/generic receiver,
// type, type alias, const, var, grouped specs, multi-name specs, cross-kind)
// and non-colliding controls (init, _, unrelated decls). On every colliding
// row, ./extra builds cleanly for wasip1 without compat, so Prepare must refuse
// and leave the build passing rather than applying the overlay and failing with
// "redeclared".
func TestMainOverlayDeclCollision(t *testing.T) {
	const overlayExtra = `//go:build wasip1

package extra

func init() {}
func _() {}

var _ = 0

const _ = 0

func probeFn() int { return 1 }

type flock struct{}
type flockAlias = int
type (
	grpTypeFirst int
	grpTypeLast  struct{}
)

func (r *recvT) hold() int       { return 1 }
func (g *gen1[T]) mark() int     { return 1 }
func (g *gen2[K, V]) mark2() int { return 1 }

const maxMapSize = 1
const (
	grpConstFirst = 1
	grpConstLast  = 2
)
const multiConstFirst, multiConstLast = 1, 2

var defaultOpts = 1
var (
	grpVarFirst = 1
	grpVarLast  = 2
)
var multiVarFirst, multiVarLast = 1, 2
`
	const probeGo = `package extra

type recvT struct{}
type gen1[T any] struct{}
type gen2[K comparable, V any] struct{}
`
	ov := fstest.MapFS{}
	for k, v := range mainovOverlay {
		ov[k] = v
	}
	ov["_overlay/"+mainovPath+"@v1.0.0/extra/probe_wasip1.go"] = &fstest.MapFile{Data: []byte(overlayExtra)}

	cases := []struct {
		name string
		src  string
		want string // colliding declaration name; "" = must apply
	}{
		{"control: init and blank", "func init() {}\nfunc _() {}\nvar _ = 1\nconst _ = 1\n", ""},
		{"control: unrelated decls", "type otherT int\nconst otherC = 1\nvar otherV = 1\nfunc otherF() {}\n", ""},
		{"func", "func probeFn() int { return 2 }\n", "probeFn"},
		{"method: value vs pointer recv", "func (r recvT) hold() int { return 2 }\n", "recvT.hold"},
		{"method: 1-param generic recv", "func (g gen1[T]) mark() int { return 2 }\n", "gen1.mark"},
		{"method: 2-param generic recv", "func (g gen2[K, V]) mark2() int { return 2 }\n", "gen2.mark2"},
		{"type", "type flock struct{}\n", "flock"},
		{"type alias", "type flockAlias = int\n", "flockAlias"},
		{"grouped type: first spec", "type (\n\tgrpTypeFirst int\n\tunusedT1 int\n)\n", "grpTypeFirst"},
		{"grouped type: last spec", "type (\n\tunusedT2 int\n\tgrpTypeLast struct{}\n)\n", "grpTypeLast"},
		{"const", "const maxMapSize = 2\n", "maxMapSize"},
		{"grouped const: first spec", "const (\n\tgrpConstFirst = 10\n\tunusedC1 = 20\n)\n", "grpConstFirst"},
		{"grouped const: last spec", "const (\n\tunusedC2 = 10\n\tgrpConstLast = 20\n)\n", "grpConstLast"},
		{"multi-name const: first", "const multiConstFirst, unusedC3 = 10, 20\n", "multiConstFirst"},
		{"multi-name const: last", "const unusedC4, multiConstLast = 10, 20\n", "multiConstLast"},
		{"var", "var defaultOpts = 2\n", "defaultOpts"},
		{"grouped var: first spec", "var (\n\tgrpVarFirst = 10\n\tunusedV1 = 20\n)\n", "grpVarFirst"},
		{"grouped var: last spec", "var (\n\tunusedV2 = 10\n\tgrpVarLast = 20\n)\n", "grpVarLast"},
		{"multi-name var: first", "var multiVarFirst, unusedV3 = 10, 20\n", "multiVarFirst"},
		{"multi-name var: last", "var unusedV4, multiVarLast = 10, 20\n", "multiVarLast"},
		{"cross-kind: var vs overlay const", "var maxMapSize = 2\n", "maxMapSize"},
		{"cross-kind: const vs overlay type", "const flock = 2\n", "flock"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			addMainovEntries(t)
			compat.WithOverlayFiles(t, ov)
			dir := mainovModule(t)
			writeFiles(t, dir, map[string]string{
				"extra/probe.go":           probeGo,
				"extra/upstream_wasip1.go": "//go:build wasip1\n\npackage extra\n\n" + c.src,
			})
			p := compat.Prepare(goCmd, dir, "", t.TempDir())
			if c.want == "" {
				if p.MainOverlay == nil || len(p.Skipped) != 0 || p.Note != "" {
					t.Fatalf("non-colliding upstream file refused: %+v", p)
				}
				if out, err := wasip1(dir, p.Flags(), "./extra"); err != nil {
					t.Errorf("./extra failed with overlay applied: %v\n%s", err, out)
				}
				return
			}
			want := "add extra/probe_wasip1.go: upstream extra/upstream_wasip1.go builds for wasip1 and declares " + c.want
			s := mainSkipped(p)
			if p.MainOverlay != nil || len(p.Applied) != 0 || p.Flags() != nil || p.Note != "" || s == nil || !strings.Contains(s.Note, want) {
				t.Fatalf("want refusal containing %q, got %+v", want, p)
			}
			if w := mainWarn(p); w != "compat: overlay skipped for main module "+mainovPath+" (supported: "+s.Supported+"): "+s.Note {
				t.Errorf("Warn %q", p.Warn)
			}
			// Without compat (and with the refusal), ./extra builds cleanly for wasip1;
			// applying the overlay would fail the build with "redeclared".
			if out, err := wasip1(dir, p.Flags(), "./extra"); err != nil {
				t.Errorf("./extra should build cleanly for wasip1 when overlay is refused: %v\n%s", err, out)
			}
		})
	}
}

// The any-version entry applies to the module under test with Matched "any"
// when its guard holds; its files are its Add, and it pins nothing.
func TestMainOverlayAnyVersion(t *testing.T) {
	i, _ := addMainovEntries(t)
	compat.Modules[i] = compat.Module{Path: mainovPath, AnyVersion: true, Guard: compat.NoWasip1Files("sub", "size.go", "size_unix.go"),
		Add: []string{"sub/size_wasip1.go"}, Kind: "stub", Note: "test entry"}
	p := compat.Prepare(goCmd, mainovModule(t), "", t.TempDir())
	if p.MainOverlay == nil || p.MainOverlay.Matched != "any" || compat.FormatOverlayFiles(p.MainOverlay.Files) != "add sub/size_wasip1.go" || len(p.MainOverlay.Pins) != 0 || len(p.Skipped) != 0 || p.Note != "" || p.Build.Modfile != "" {
		t.Fatalf("Prepare: %+v", p)
	}
	if a := p.Applied[0]; a.Version != "any" || !a.AnyVersion {
		t.Errorf("applied %+v", *a)
	}
	if w := mainWarn(p); w != "compat: overlay on main module "+mainovPath+" (matched any; disk unchanged): add sub/size_wasip1.go" {
		t.Errorf("Warn %q", p.Warn)
	}
	if b, err := os.ReadFile(p.Build.Overlay); err != nil || !bytes.Contains(b, []byte("size_wasip1.go")) {
		t.Errorf("overlay %s: %v\n%s", p.Build.Overlay, err, b)
	}
}

// MainFingerprint is stable, empty for a module compat has no entry for, and
// changes with what the structural check reads; a file it does not read
// leaves it alone.
func TestMainFingerprint(t *testing.T) {
	addMainovEntries(t)
	dir := mainovModule(t)
	if !compat.Known(mainovPath) || compat.Known("example.com/unknown") {
		t.Fatal("Known")
	}
	if compat.MainFingerprint(dir, "example.com/unknown", compat.Settings{}) != "" {
		t.Error("a fingerprint for a module without an entry")
	}
	base := compat.MainFingerprint(dir, mainovPath, compat.Settings{})
	if base == "" || base != compat.MainFingerprint(dir, mainovPath, compat.Settings{}) || base != compat.MainFingerprint(mainovModule(t), mainovPath, compat.Settings{}) {
		t.Fatalf("not stable, or not the same for the same module elsewhere: %q", base)
	}
	for name, mut := range map[string]func(t *testing.T, dir string){
		"pin file edited":        func(t *testing.T, d string) { appendToFile(t, d, "lock_linux.go", " ") },
		"replace file edited":    func(t *testing.T, d string) { appendToFile(t, d, "page.go", " ") },
		"retag file edited":      func(t *testing.T, d string) { appendToFile(t, d, "lock_unix.go", " ") },
		"retag test file edited": func(t *testing.T, d string) { appendToFile(t, d, "unix_test.go", " ") },
		"wasip1 file added": func(t *testing.T, d string) {
			writeFiles(t, d, map[string]string{"sub/zz_wasm.go": "//go:build wasm\n\npackage sub\n"})
		},
		"wasip1 file edited": func(t *testing.T, d string) { appendToFile(t, d, "lock.go", " ") },
		"add file now there": func(t *testing.T, d string) {
			writeFiles(t, d, map[string]string{"lock_wasip1.go": "package mainov\n"})
		},
		"add file now there, not for wasip1": func(t *testing.T, d string) {
			writeFiles(t, d, map[string]string{"lock_wasip1.go": "//go:build linux\n\npackage mainov\n"})
		},
		"package directory gone": func(t *testing.T, d string) { os.RemoveAll(filepath.Join(d, "sub")) },
		"pin file gone":          func(t *testing.T, d string) { os.Remove(filepath.Join(d, "lock_linux.go")) },
		// what the check reads beyond the wasip1 files of an Add package: it
		// parses every file of the package (an unparseable one refuses the
		// entry), and the internal test files go test compiles with it
		"unparseable file in an add package": func(t *testing.T, d string) {
			writeFiles(t, d, map[string]string{"extra/zz_linux.go": "//go:build linux\n\npackage extra\n\nfunc (\n"})
		},
		"internal test file in an add package": func(t *testing.T, d string) {
			writeFiles(t, d, map[string]string{"extra/zz_wasip1_test.go": "//go:build wasip1\n\npackage extra\n\nfunc probeSize() int { return 8 }\n"})
		},
		"internal test file edited": func(t *testing.T, d string) {
			writeFiles(t, d, map[string]string{"extra/zz_wasip1_test.go": "//go:build wasip1\n\npackage extra\n\nvar zz = 1\n"})
			appendToFile(t, d, "extra/zz_wasip1_test.go", "// x\n")
		},
	} {
		d := mainovModule(t)
		mut(t, d)
		if got := compat.MainFingerprint(d, mainovPath, compat.Settings{}); got == base {
			t.Errorf("%s: the fingerprint did not change", name)
		}
	}
	for name, mut := range map[string]func(t *testing.T, dir string){
		"linux-only file added": func(t *testing.T, d string) {
			writeFiles(t, d, map[string]string{"zz_linux.go": "//go:build linux\n\npackage mainov\n"})
		},
		"external test file of another name": func(t *testing.T, d string) {
			writeFiles(t, d, map[string]string{"zz_test.go": "package mainov_test\n\nimport \"testing\"\n\nfunc TestZZ(t *testing.T) {}\n"})
		},
		"file the go command ignores": func(t *testing.T, d string) { writeFiles(t, d, map[string]string{"_ignored.go": "package mainov\n"}) },
		"non-go file":                 func(t *testing.T, d string) { writeFiles(t, d, map[string]string{"zz.txt": "x"}) },
		"linux-only test file in an add package": func(t *testing.T, d string) {
			writeFiles(t, d, map[string]string{"extra/zz_linux_test.go": "//go:build linux\n\npackage extra\n\nfunc (\n"})
		},
	} {
		d := mainovModule(t)
		mut(t, d)
		if got := compat.MainFingerprint(d, mainovPath, compat.Settings{}); got != base {
			t.Errorf("%s: the fingerprint changed: %s, was %s", name, got, base)
		}
	}
	// The tags of the build are the check's: a file behind //go:build
	// customlock is nothing without the tag and read with it.
	d := mainovModule(t)
	writeFiles(t, d, map[string]string{"extra/zz_custom.go": "//go:build customlock\n\npackage extra\n\nfunc probeSize() int { return 8 }\n"})
	if compat.MainFingerprint(d, mainovPath, compat.Settings{}) != base || compat.MainFingerprint(d, mainovPath, compat.Settings{Tags: "customlock"}) == base {
		t.Errorf("a file behind a tag: the fingerprint without the tag %s (want %s), with it %s (want another)", compat.MainFingerprint(d, mainovPath, compat.Settings{}), base, compat.MainFingerprint(d, mainovPath, compat.Settings{Tags: "customlock"}))
	}
	// An any-version entry's guard reads what it reads (every .go file of
	// its directory, tests included): its verdict is the check's, so it is
	// the fingerprint's. A wasip1 test file in unix/ made the guard refuse
	// while the cached overlay, keyed without it, was still served.
	d = mainovModule(t)
	saved := compat.Modules
	t.Cleanup(func() { compat.Modules = saved })
	compat.WithOverlayFiles(t, fstest.MapFS{
		"_overlay/example.com/anyov@any/sub/size_wasip1.go": {Data: []byte("//go:build wasip1\n\npackage sub\n\n// anySize mirrors size_unix.go.\nfunc anySize() int { return 65536 }\n")},
	})
	compat.Modules = append(slices.Clone(saved), compat.Module{Path: "example.com/anyov", AnyVersion: true, Guard: compat.NoWasip1Files("sub", "size.go", "size_unix.go", "size_linux.go"), Add: []string{"sub/size_wasip1.go"}, Kind: "stub"})
	b := compat.MainFingerprint(d, "example.com/anyov", compat.Settings{})
	if b == "" {
		t.Fatal("no fingerprint for the any-version entry")
	}
	writeFiles(t, d, map[string]string{"sub/zz_wasip1_test.go": "//go:build wasip1\n\npackage sub_test\n\nimport \"testing\"\n\nfunc TestZZ(t *testing.T) {}\n"})
	if got := compat.MainFingerprint(d, "example.com/anyov", compat.Settings{}); got == b {
		t.Errorf("a wasip1 test file the guard refuses: the fingerprint did not change")
	}
	mid := compat.MainFingerprint(d, "example.com/anyov", compat.Settings{})
	os.Remove(filepath.Join(d, "sub", "zz_wasip1_test.go"))
	appendToFile(t, d, "sub/size.go", "// x\n")
	if got := compat.MainFingerprint(d, "example.com/anyov", compat.Settings{}); got == b || got == mid {
		t.Errorf("a file of the guarded directory edited: the fingerprint %s, was %s and %s", got, b, mid)
	}
}

// FormatOverlayFiles sorts by action, then path, and leaves its input alone.
func TestFormatOverlayFiles(t *testing.T) {
	files := []compat.OverlayFile{{Action: "retag", Path: "b.go"}, {Action: "add", Path: "z/b.go"}, {Action: "replace", Path: "a.go"}, {Action: "add", Path: "a.go"}}
	if got := compat.FormatOverlayFiles(files); got != "add a.go, add z/b.go, replace a.go, retag b.go" {
		t.Errorf("%q", got)
	}
	if files[0].Action != "retag" {
		t.Error("the input was reordered")
	}
}

// TestMainOverlayRealModules: the two modules the census blocks in their own
// code that PR 1 covers, copied from the module cache as the module under
// test, get their entry's overlay in place (Prepare), build for wasip1 with
// it and not without it, bbolt's own tests compile, and no file of the copy
// changes.
func TestMainOverlayRealModules(t *testing.T) {
	if testing.Short() {
		t.Skip("builds third-party modules for wasip1")
	}
	for _, c := range []struct{ path, ver, line, pkg string }{
		{"go.etcd.io/bbolt", "v1.5.0", "add bolt_wasip1.go, add internal/common/bolt_wasm.go, retag bolt_unix.go, retag mlock_unix.go, retag unix_test.go", "./..."},
		{"github.com/syndtr/goleveldb", "v1.0.1-0.20220721030215-126854af5e6d", "add leveldb/storage/file_storage_wasip1.go", "./leveldb/storage"},
	} {
		t.Run(c.path, func(t *testing.T) {
			src := cachedModule(t, c.path, c.ver)
			dir := t.TempDir()
			copyDir(t, src, dir)
			if out, err := wasip1(dir, nil, c.pkg); err == nil {
				t.Skipf("builds for wasip1 without the overlay:\n%s", out)
			}
			before := snapshot(t, dir)
			p := compat.Prepare(goCmd, dir, "", t.TempDir())
			if p.Note != "" || p.MainOverlay == nil || p.MainOverlay.Path != c.path || p.MainOverlay.Matched != c.ver || compat.FormatOverlayFiles(p.MainOverlay.Files) != c.line {
				t.Fatalf("Prepare: %+v", p)
			}
			if s := mainSkipped(p); s != nil {
				t.Errorf("Skipped %+v", s)
			}
			if o, err := wasip1(dir, p.Flags(), c.pkg); err != nil {
				t.Fatalf("does not build with the overlay: %v\n%s", err, o)
			}
			if c.path == "go.etcd.io/bbolt" {
				if o, err := goTestCompile(t, dir, p.Flags(), "."); err != nil {
					t.Errorf("bbolt's own tests do not compile with the overlay: %v\n%s", err, o)
				}
			}
			after := snapshot(t, dir)
			if len(after) != len(before) {
				t.Errorf("files before %d, after %d: something was written into the module", len(before), len(after))
			}
			for k, v := range before {
				if after[k] != v {
					t.Errorf("%s changed on disk", k)
				}
			}
			t.Logf("applied: %s (also applied: %d dependency entries)", mainWarn(p), len(p.Applied)-1)
			if c.path != "go.etcd.io/bbolt" {
				return
			}
			// A pin edited: the module under test is refused while its
			// dependencies keep their overlays, and Warn says the refusal
			// once (mainWarn is "several: ..." when a line repeats).
			appendToFile(t, dir, "mlock_unix.go", "\n")
			p = compat.Prepare(goCmd, dir, "", t.TempDir())
			if s := mainSkipped(p); p.MainOverlay != nil || p.Note != "" || s == nil || !strings.Contains(s.Note, "mlock_unix.go sha256 mismatch") {
				t.Errorf("a pin edited: %+v", p)
			}
			if w := mainWarn(p); !strings.HasPrefix(w, "compat: overlay skipped for main module go.etcd.io/bbolt (") || len(p.Applied) != 1 {
				t.Errorf("a pin edited: Warn %q, %d dependencies applied (want 1, so the refusal is said beside another overlay)", p.Warn, len(p.Applied))
			}
		})
	}
}
