package compat_test

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"go.escoza.com/mangosim/compat"
)

// The fixture of this file: example.com/pruned at v1.0.0, served by a
// file:// proxy, has two packages, unix and other. The app imports unix
// only, so `go mod vendor` leaves other/ out of the vendor tree, while the
// module cache has both.
const prunedPath, prunedVer = "example.com/pruned", "v1.0.0"

const (
	prunedUnix  = "package unix\n\nconst Linux = 1\n"                                  // upstream unix/unix_linux.go
	prunedOther = "//go:build linux\n\npackage other\n"                                // upstream other/other_linux.go
	prunedMark  = "//go:build wasip1\n\npackage unix\n\nconst Marker = \"mangosim\"\n" // the overlay's unix/mangosim_wasip1.go
)

func sha(s string) string {
	b := sha256.Sum256([]byte(s))
	return hex.EncodeToString(b[:])
}

// prunedItem is one file of a test entry: kind is "add", "pin", "replace"
// or "retag", and sum the pin (ignored for add).
type prunedItem struct {
	kind, rel, sum string
}

// prunedEntry is a test entry for example.com/pruned with items.
func prunedEntry(items ...prunedItem) compat.Module {
	m := compat.Module{Path: prunedPath, Version: prunedVer, Kind: "stub", Note: "test entry", Census: []string{"example/pruned"}}
	for _, it := range items {
		switch it.kind {
		case "add":
			m.Add = append(m.Add, it.rel)
		case "pin":
			if m.Pin == nil {
				m.Pin = map[string]string{}
			}
			m.Pin[it.rel] = it.sum
		case "replace":
			if m.Replace == nil {
				m.Replace = map[string]string{}
			}
			m.Replace[it.rel] = it.sum
		case "retag":
			if m.Retag == nil {
				m.Retag = map[string]compat.Retag{}
			}
			m.Retag[it.rel] = compat.Retag{SHA256: it.sum, Line: "//go:build linux"}
		}
	}
	return m
}

// The items in unix/ (vendored) that make the app build for wasip1, and one
// item of each kind in other/ (pruned from the vendor tree).
var (
	keptItems   = []prunedItem{{"add", "unix/mangosim_wasip1.go", ""}, {"pin", "unix/unix_linux.go", sha(prunedUnix)}}
	prunedItems = []prunedItem{
		{"add", "other/mangosim_wasip1.go", ""},
		{"pin", "other/other_linux.go", sha(prunedOther)},
		{"replace", "other/other_linux.go", sha(prunedOther)},
		{"retag", "other/other_linux.go", sha(prunedOther)},
	}
)

// prunedModule serves the fixture, registers entry until the test ends, and
// writes the app, vendored if vendor (and then built in vendor mode).
func prunedModule(t *testing.T, entry compat.Module, vendor bool) string {
	t.Helper()
	t.Setenv("GOMODCACHE", emptyModCache(t))
	t.Setenv("GOSUMDB", "off")
	t.Setenv("GOFLAGS", "-mod=mod")
	t.Setenv("GOWORK", "")
	proxy := t.TempDir()
	v := filepath.Join(proxy, filepath.FromSlash(prunedPath), "@v")
	if err := os.MkdirAll(v, 0o755); err != nil {
		t.Fatal(err)
	}
	mod := "module " + prunedPath + "\n\ngo 1.24\n"
	zipModule(t, filepath.Join(v, prunedVer+".zip"), prunedPath+"@"+prunedVer, map[string]string{"go.mod": mod, "unix/unix_linux.go": prunedUnix, "other/other_linux.go": prunedOther})
	writeFiles(t, v, map[string]string{prunedVer + ".mod": mod, prunedVer + ".info": `{"Version":"` + prunedVer + `"}`, "list": prunedVer + "\n"})
	t.Setenv("GOPROXY", "file://"+filepath.ToSlash(proxy))
	o := "_overlay/" + prunedPath + "@" + prunedVer + "/"
	compat.WithOverlayFiles(t, fstest.MapFS{
		o + "unix/mangosim_wasip1.go":  {Data: []byte(prunedMark)},
		o + "other/mangosim_wasip1.go": {Data: []byte("//go:build wasip1\n\npackage other\n")},
		o + "other/other_linux.go":     {Data: []byte("//go:build linux && !wasip1\n\npackage other\n")},
	})
	saved := compat.Modules
	t.Cleanup(func() { compat.Modules = saved })
	compat.Modules = append(slices.Clone(saved), entry)
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"go.mod":  "module prunedprobe\n\ngo 1.24\n\nrequire " + prunedPath + " " + prunedVer + "\n",
		"main.go": "package main\n\nimport \"" + prunedPath + "/unix\"\n\nvar M = unix.Marker\n\nfunc main() { println(M) }\n",
	})
	if out, err := goTry(dir, nil, "mod", "tidy"); err != nil {
		t.Fatalf("go mod tidy: %v\n%s", err, out)
	}
	if vendor {
		if out, err := goTry(dir, nil, "mod", "vendor"); err != nil {
			t.Fatalf("go mod vendor: %v\n%s", err, out)
		}
		if _, err := os.Stat(filepath.Join(dir, "vendor", filepath.FromSlash(prunedPath), "other")); !os.IsNotExist(err) {
			t.Fatalf("other/ is in the vendor tree: %v", err)
		}
		t.Setenv("GOFLAGS", "")
	}
	return dir
}

// In a vendor tree, an entry's files in a package directory that go mod
// vendor left out are dropped, whatever their kind, and the rest of the
// entry applies; an entry left with none is skipped with a note, and Note
// stays empty.
func TestVendorPrunedPackage(t *testing.T) {
	for _, it := range prunedItems {
		t.Run("some pruned/"+it.kind, func(t *testing.T) {
			dir := prunedModule(t, prunedEntry(append(slices.Clone(keptItems), it)...), true)
			p := compat.Prepare(goCmd, dir, "", t.TempDir())
			if p.Note != "" || len(p.Applied) != 1 || p.Applied[0].Path != prunedPath || len(p.Skipped) != 0 || p.Build.Modfile != "" {
				t.Fatalf("Prepare: %+v", p)
			}
			a := p.Applied[0]
			if n := len(a.Add) + len(a.Pin) + len(a.Replace) + len(a.Retag); n != len(keptItems) {
				t.Errorf("applied entry has %d files, want %d: %+v", n, len(keptItems), a)
			}
			if e := compat.Modules[len(compat.Modules)-1]; len(e.Add)+len(e.Pin)+len(e.Replace)+len(e.Retag) != len(keptItems)+1 {
				t.Errorf("the registered entry was edited: %+v", e)
			}
			ov, err := os.ReadFile(p.Build.Overlay)
			if err != nil || !strings.Contains(string(ov), "mangosim_wasip1.go") || strings.Contains(string(ov), "other") {
				t.Errorf("overlay (%v):\n%s", err, ov)
			}
			if out, err := wasip1(dir, p.Flags(), "."); err != nil {
				t.Fatalf("vendored build with the overlay: %v\n%s", err, out)
			}
			if _, err := wasip1(dir, nil, "."); err == nil {
				t.Error("the vendored app builds without the overlay")
			}
		})
		t.Run("all pruned/"+it.kind, func(t *testing.T) {
			dir := prunedModule(t, prunedEntry(it), true)
			p := compat.Prepare(goCmd, dir, "", t.TempDir())
			if p.Note != "" || len(p.Applied) != 0 || p.Flags() != nil || len(p.Skipped) != 1 {
				t.Fatalf("Prepare: %+v", p)
			}
			if s := p.Skipped[0]; s.Path != prunedPath || s.Version != prunedVer || !strings.Contains(s.Note, prunedPath+"@"+prunedVer+" not vendored") {
				t.Errorf("Skipped: %+v", s)
			}
			if msg := p.Explain(prunedPath + "/unix"); !strings.Contains(msg, "overlay not applied") || !strings.Contains(msg, "not vendored") {
				t.Errorf("Explain: %q", msg)
			}
		})
	}
	// one file kept next to a pruned one is still an applied entry (the
	// boundary of vendoredPart's nil; TestVendoredPartCounts has the rest)
	for _, it := range prunedItems {
		t.Run("one kept/"+it.kind, func(t *testing.T) {
			dir := prunedModule(t, prunedEntry(keptItems[0], it), true)
			p := compat.Prepare(goCmd, dir, "", t.TempDir())
			if p.Note != "" || len(p.Applied) != 1 || len(p.Skipped) != 0 {
				t.Fatalf("Prepare: %+v", p)
			}
			if a := p.Applied[0]; len(a.Add) != 1 || len(a.Pin)+len(a.Replace)+len(a.Retag) != 0 {
				t.Errorf("applied entry: %+v", a)
			}
			if out, err := wasip1(dir, p.Flags(), "."); err != nil {
				t.Fatalf("vendored build with the overlay: %v\n%s", err, out)
			}
		})
	}
	t.Run("all pruned", func(t *testing.T) {
		dir := prunedModule(t, prunedEntry(prunedItems...), true)
		p := compat.Prepare(goCmd, dir, "", t.TempDir())
		if p.Note != "" || len(p.Applied) != 0 || len(p.Skipped) != 1 || !strings.Contains(p.Skipped[0].Note, "not vendored") {
			t.Fatalf("Prepare: %+v", p)
		}
	})
}

// The vendor rule drops only files of absent directories: a missing file in
// a vendored directory, or a vendored file whose bytes are not its pin's,
// still refuses the overlay (Note set, nothing applied), with or without
// pruned files next to it.
func TestVendorPrunedKeepsFailClosed(t *testing.T) {
	for _, c := range []struct {
		name string
		bad  prunedItem
		want string
	}{
		{"missing pin", prunedItem{"pin", "unix/gone.go", sha(prunedUnix)}, "no such file"},
		{"missing replace", prunedItem{"replace", "unix/gone.go", sha(prunedUnix)}, "no such file"},
		{"missing retag", prunedItem{"retag", "unix/gone.go", sha(prunedUnix)}, "no such file"},
		{"other bytes pin", prunedItem{"pin", "unix/unix_linux.go", sha("other bytes")}, "upstream sha256"},
		{"other bytes replace", prunedItem{"replace", "unix/unix_linux.go", sha("other bytes")}, "upstream sha256"},
		{"other bytes retag", prunedItem{"retag", "unix/unix_linux.go", sha("other bytes")}, "upstream sha256"},
		// a file where a directory should be: not absent, so not dropped
		{"file as directory", prunedItem{"pin", "unix/unix_linux.go/sub/x.go", sha(prunedUnix)}, "not a directory"},
	} {
		for suffix, extra := range map[string][]prunedItem{"": nil, "+pruned": prunedItems} {
			t.Run(c.name+suffix, func(t *testing.T) {
				dir := prunedModule(t, prunedEntry(append([]prunedItem{keptItems[0], c.bad}, extra...)...), true)
				p := compat.Prepare(goCmd, dir, "", t.TempDir())
				if len(p.Applied) != 0 || p.Flags() != nil || !strings.Contains(p.Note, c.want) || !strings.Contains(p.Note, "unix") {
					t.Fatalf("Prepare: %+v", p)
				}
			})
		}
	}
}

// The module-cache layouts drop nothing: an entry's file in a directory the
// module does not have is an error there, as before.
func TestModCacheDropsNothing(t *testing.T) {
	gone := prunedItem{"pin", "gone/x.go", sha(prunedUnix)}
	for name, prep := range map[string]func(string, string, string, string) compat.Prep{"copies": compat.Prepare, "virtual": compat.PrepareGuest} {
		t.Run(name, func(t *testing.T) {
			dir := prunedModule(t, prunedEntry(append(slices.Clone(keptItems), gone)...), false)
			p := prep(goCmd, dir, "", t.TempDir())
			if len(p.Applied) != 0 || p.Flags() != nil || !strings.Contains(p.Note, "gone/x.go") || !strings.Contains(p.Note, "no such file") {
				t.Fatalf("Prepare: %+v", p)
			}
		})
	}
	// and without the bad file the same module applies, so the error above
	// is the missing directory's
	dir := prunedModule(t, prunedEntry(keptItems...), false)
	if p := compat.Prepare(goCmd, dir, "", t.TempDir()); p.Note != "" || len(p.Applied) != 1 {
		t.Fatalf("Prepare without the bad file: %+v", p)
	}
}

// The census case: a vendor tree holds go-kit/log v0.2.1 without term/
// (nothing imports it) and bbolt v1.5.0. The go-kit/log entry, whose files
// are all in term/, is skipped as not vendored, and bbolt's applies; before,
// the missing term/terminal_stub.go turned off every entry.
func TestVendorPrunedGoKitLog(t *testing.T) {
	if testing.Short() {
		t.Skip("downloads and builds third-party modules for wasip1")
	}
	const kit, bolt = "github.com/go-kit/log", "go.etcd.io/bbolt"
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"go.mod":  "module kitprobe\n\ngo 1.24\n\nrequire (\n\t" + kit + " v0.2.1\n\t" + bolt + " v1.5.0\n)\n",
		"main.go": "package main\n\nimport (\n\t_ \"" + kit + "\"\n\t_ \"" + bolt + "\"\n)\n\nfunc main() {}\n",
	})
	goRun(t, dir, "mod", "tidy")
	goRun(t, dir, "mod", "vendor")
	if _, err := os.Stat(filepath.Join(dir, "vendor", filepath.FromSlash(kit), "term")); !os.IsNotExist(err) {
		t.Fatalf("term/ is in the vendor tree: %v", err)
	}
	t.Setenv("GOFLAGS", "")
	p := compat.Prepare(goCmd, dir, "", t.TempDir())
	if got := pinned(p.Applied); p.Note != "" || len(got) != 1 || got[0].Path != bolt || got[0].Version != "v1.5.0" {
		t.Fatalf("Prepare: %+v", p)
	}
	i := slices.IndexFunc(p.Skipped, func(s compat.Skipped) bool { return s.Path == kit })
	if i < 0 || p.Skipped[i].Version != "v0.2.1" || !strings.Contains(p.Skipped[i].Note, kit+"@v0.2.1 not vendored") {
		t.Fatalf("Skipped: %+v", p.Skipped)
	}
	if out, err := wasip1(dir, p.Flags(), bolt); err != nil {
		t.Fatalf("vendored bbolt with the overlay: %v\n%s", err, out)
	}
}
