package compat_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.escoza.com/mangosim/compat"
)

// A dependency that a replace directive swaps for a local directory (etcd's
// server module builds client/pkg/v3 from ../client/pkg) gets the overlay of
// the entry whose structural check passes on that directory, in place through
// -overlay: nothing is copied, fetched or written where the directory is. The
// fixtures are those of replace_work_test.go: example.com/pinned at v1.0.0,
// whose entry adds unix/mangosim_wasip1.go and pins unix/unix_linux.go.

// upstreamCopy writes upstream's files of pinPath at ver under dir/name (its
// go.mod and unix/unix_linux.go), files over them (a file mapped to "" is not
// written), and returns the directory.
func upstreamCopy(t *testing.T, dir, name, ver string, files map[string]string) string {
	t.Helper()
	d := filepath.Join(dir, filepath.FromSlash(name))
	fs := map[string]string{"go.mod": "module " + pinPath + "\n\ngo 1.24\n", "unix/unix_linux.go": pinLinux(ver)}
	for k, v := range files {
		if v == "" {
			delete(fs, k)
			continue
		}
		fs[k] = v
	}
	writeFiles(t, d, fs)
	return d
}

// The directory holds upstream at the entry's version: the entry applies to
// it in place, in both layouts, and the build uses it.
func TestDirReplaceApplies(t *testing.T) {
	pinProxy(t)
	dir := pinModule(t, pinEntry, pinPath+" => ./copy")
	cp := upstreamCopy(t, dir, "copy", pinEntry, nil)
	if out, err := wasip1(dir, nil, "."); err == nil || !strings.Contains(string(out), "build constraints exclude all Go files") {
		t.Fatalf("builds (or fails otherwise) without the overlay: %v\n%s", err, out)
	}
	gomod, _ := os.ReadFile(filepath.Join(dir, "go.mod"))
	sum := sha256.Sum256([]byte(pinLinux(pinEntry)))
	for name, prep := range map[string]func(string, string, string, string) compat.Prep{"copies": compat.Prepare, "virtual": compat.PrepareGuest} {
		p := prep(goCmd, dir, "", t.TempDir())
		if len(p.Applied) != 1 || p.Applied[0].Path != pinPath || p.Applied[0].Version != pinEntry || p.Note != "" || len(p.Skipped) != 0 || p.Env() != nil {
			t.Fatalf("%s: Prepare: %+v", name, p)
		}
		if len(p.DirOverlays) != 1 {
			t.Fatalf("%s: DirOverlays %+v", name, p.DirOverlays)
		}
		d := p.DirOverlays[0]
		if d.Path != pinPath || d.Target != "./copy" || d.Dir != cp || d.Matched != pinEntry || compat.FormatOverlayFiles(d.Files) != "add unix/mangosim_wasip1.go" || len(d.Pins) != 1 || d.Pins["unix/unix_linux.go"] != hex.EncodeToString(sum[:]) {
			t.Errorf("%s: DirOverlay %+v", name, d)
		}
		want := "compat: overlay on example.com/pinned, replaced by ./copy (matched v1.0.0; disk unchanged): add unix/mangosim_wasip1.go"
		if len(p.Warn) != 1 || p.Warn[0] != want {
			t.Errorf("%s: Warn %q, want [%q]", name, p.Warn, want)
		}
		switch name {
		case "copies": // nothing is replaced: no modfile, the -overlay alone
			if p.Build.Modfile != "" || len(p.Flags()) != 1 || !strings.HasPrefix(p.Flags()[0], "-overlay=") {
				t.Errorf("copies: Modfile %q, Flags %q", p.Build.Modfile, p.Flags())
			}
		case "virtual": // the guest layout maps the directory under VirtualRoot, as any dependency
			if p.Build.Modfile == "" {
				t.Errorf("virtual: no modfile for the overlay's own replace")
			}
		}
		if out, err := wasip1(dir, p.Flags(), "."); err != nil {
			t.Errorf("%s: does not build with the overlay: %v\n%s", name, err, out)
		}
	}
	if found, err := compat.Resolve(goCmd, dir, ""); err != nil || len(found) != 1 {
		t.Errorf("Resolve: %v, %d found", err, len(found))
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "go.mod")); string(b) != string(gomod) {
		t.Errorf("go.mod changed:\n%s", b)
	}
	// disk unchanged: the overlay's file was not written into the directory, and the pinned one is upstream's
	if _, err := os.Stat(filepath.Join(cp, "unix", "mangosim_wasip1.go")); err == nil {
		t.Error("the overlay's file was written into the replaced directory")
	}
	if b, err := os.ReadFile(filepath.Join(cp, "unix", "unix_linux.go")); err != nil || string(b) != pinLinux(pinEntry) {
		t.Errorf("the replaced directory's pinned file changed: %q, %v", b, err)
	}
	// the overlay names the directory's file, where the directory is
	p := compat.Prepare(goCmd, dir, "", t.TempDir())
	b, err := os.ReadFile(p.Build.Overlay)
	if err != nil {
		t.Fatal(err)
	}
	var o struct {
		Replace map[string]string // go build -overlay JSON: original file path -> replacement file path
	}
	if err := json.Unmarshal(b, &o); err != nil {
		t.Fatal(err)
	}
	if o.Replace[filepath.Join(cp, "unix", "mangosim_wasip1.go")] == "" {
		t.Errorf("the overlay does not name %s: %s", filepath.Join(cp, "unix", "mangosim_wasip1.go"), b)
	}
	noUpstream(t, pinPath)
}

// A directory with no go.mod is refused as the go command refuses the
// replacement itself: there is no module path to check the directory by.
func TestDirReplaceNoGoModRefused(t *testing.T) {
	pinProxy(t)
	dir := pinModule(t, pinEntry, pinPath+" => ./copy")
	upstreamCopy(t, dir, "copy", pinEntry, map[string]string{"go.mod": ""})
	p := compat.Prepare(goCmd, dir, "", t.TempDir())
	// The go command itself refuses a directory replace with no go.mod at go list -m all; Prepare applies nothing and reports that error in Note.
	if len(p.Applied) != 0 || p.Flags() != nil || p.DirOverlays != nil || !strings.Contains(p.Note, "reading copy/go.mod") {
		t.Fatalf("Prepare: %+v", p)
	}
}

// An absolute path in the directive names the same directory: the entry
// applies to it the same way, and the guest layout maps it once (the
// entry's own mapping, not the one every absolute directory replace gets).
func TestDirReplaceAbsoluteApplies(t *testing.T) {
	pinProxy(t)
	dir := pinModule(t, pinEntry, "")
	cp := upstreamCopy(t, dir, "copy", pinEntry, nil)
	b, _ := os.ReadFile(filepath.Join(dir, "go.mod"))
	writeFiles(t, dir, map[string]string{"go.mod": string(b) + "\nreplace " + pinPath + " => " + filepath.ToSlash(cp) + "\n"})
	for name, prep := range map[string]func(string, string, string, string) compat.Prep{"copies": compat.Prepare, "virtual": compat.PrepareGuest} {
		p := prep(goCmd, dir, "", t.TempDir())
		if len(p.Applied) != 1 || len(p.Skipped) != 0 || p.Note != "" || len(p.DirOverlays) != 1 || p.DirOverlays[0].Target != filepath.ToSlash(cp) || p.DirOverlays[0].Dir != cp {
			t.Fatalf("%s: Prepare: %+v", name, p)
		}
		if out, err := wasip1(dir, p.Flags(), "."); err != nil {
			t.Errorf("%s: does not build with the overlay: %v\n%s", name, err, out)
		}
	}
}

// The directory is not a version an entry covers, or is another module: no
// overlay is applied, and the refusal names the module, the replace line, the
// first failing check and the way around it; the build fails as it does
// without compat, and upstream is never fetched.
func TestDirReplaceRefused(t *testing.T) {
	for _, c := range []struct {
		name  string
		ver   string
		files map[string]string
		note  string // the Skipped Note: exact, or (ending in "…") what it starts with
	}{
		{"a pinned file edited", pinEntry, map[string]string{"unix/unix_linux.go": pinLinux("edited")}, "the replacement is a directory whose files are those of no covered version (v1.0.0: pin unix/unix_linux.go sha256 mismatch (have …"},
		{"another version's files", pinOther, nil, "the replacement is a directory whose files are those of no covered version (v1.0.0: pin unix/unix_linux.go sha256 mismatch (have …"},
		{"the overlay's file already there", pinEntry, map[string]string{"unix/mangosim_wasip1.go": "package unix\n"}, "the replacement is a directory whose files are those of no covered version (v1.0.0: …"},
		{"go.mod declares another module", pinEntry, map[string]string{"go.mod": "module example.com/other\n\ngo 1.24\n"}, "the replacement is a directory whose go.mod declares the module example.com/other, not example.com/pinned; an overlay applies to a directory only as the module the replace directive names"},
	} {
		t.Run(c.name, func(t *testing.T) {
			pinProxy(t)
			dir := pinModule(t, pinEntry, pinPath+" => ./copy")
			upstreamCopy(t, dir, "copy", c.ver, c.files)
			p := compat.Prepare(goCmd, dir, "", t.TempDir())
			if len(p.Applied) != 0 || p.Flags() != nil || p.DirOverlays != nil || len(p.Skipped) != 1 || p.Skipped[0].Target != "./copy" {
				t.Fatalf("Prepare: %+v", p)
			}
			note := p.Skipped[0].Note
			if exact, want := strings.TrimSuffix(c.note, "…"), c.note; note != want && !(strings.HasSuffix(c.note, "…") && strings.HasPrefix(note, exact)) {
				t.Fatalf("Note %q, want %q", note, c.note)
			}
			wantWarn := "compat: WARNING: example.com/pinned@v1.0.0 is replaced by ./copy in go.mod and its overlay is not applied: " + note
			if len(p.Warn) != 1 || p.Warn[0] != wantWarn {
				t.Errorf("Warn %q, want [%q]", p.Warn, wantWarn)
			}
			msg := p.Explain(pinPath + "/unix")
			if want := "compat: example.com/pinned is replaced by ./copy in go.mod; overlay not applied: " + note; msg != want {
				t.Errorf("Explain %q, want %q", msg, want)
			}
			if strings.Contains(note, "no covered version") { // names the replace line and the way around it
				for _, must := range []string{"(replace example.com/pinned => ./copy)", "remove the replace directive", "upstream example.com/pinned@v1.0.0", "covered version (v1.0.0)"} {
					if !strings.Contains(msg, must) {
						t.Errorf("Explain does not name %q: %q", must, msg)
					}
				}
			}
			// The strict Resolve applies nothing either (a test entry has a Kind, so
			// an X7 module's refusal is not its error, as for logrus in a raft build list).
			if found, err := compat.Resolve(goCmd, dir, ""); err != nil || len(found) != 0 {
				t.Errorf("Resolve: %d found, err %v", len(found), err)
			}
			if g := compat.PrepareGuest(goCmd, dir, "", t.TempDir()); len(g.Applied) != 0 || len(g.Skipped) != 1 || g.Flags() != nil {
				t.Errorf("PrepareGuest: %+v", g)
			}
			if out, err := wasip1(dir, p.Flags(), "."); err == nil {
				t.Errorf("builds without the overlay:\n%s", out)
			}
			noUpstream(t, pinPath)
		})
	}
}

// An any-version entry has no version to match: it applies to the replaced
// directory when its guard passes there, as it does to a module the build
// list selects, and is refused when the guard names a file of the directory.
func TestDirReplaceAnyVersion(t *testing.T) {
	for _, c := range []struct {
		name, why string
		applies   bool
	}{
		{"the guard passes", "", true},
		{"the guard refuses", "a wasip1 file", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			pinProxy(t)
			addAnyEntryFor(t, pinPath, func(string, compat.Settings) string { return c.why })
			dir := pinModule(t, pinEntry, pinPath+" => ./fork")
			cp := upstreamCopy(t, dir, "fork", "fork", nil)
			p := compat.Prepare(goCmd, dir, "", t.TempDir())
			if !c.applies {
				want := "the replacement is a directory whose files are those of no covered version (any version: a wasip1 file); remove the replace directive (replace example.com/pinned => ./fork)"
				if len(p.Applied) != 0 || p.Flags() != nil || p.DirOverlays != nil || len(p.Skipped) != 1 || !strings.HasPrefix(p.Skipped[0].Note, want) {
					t.Fatalf("Prepare: %+v", p)
				}
				return
			}
			if len(p.Applied) != 1 || p.Applied[0].Version != pinEntry || len(p.Skipped) != 0 || len(p.DirOverlays) != 1 || p.DirOverlays[0].Matched != "any" || p.DirOverlays[0].Dir != cp || len(p.DirOverlays[0].Pins) != 0 {
				t.Fatalf("Prepare: %+v", p)
			}
			if out, err := wasip1(dir, p.Flags(), "."); err != nil {
				t.Errorf("does not build with the overlay: %v\n%s", err, out)
			}
		})
	}
}

// A vendor tree holds the replaced directory's files under the module's path,
// and vendor/modules.txt names the directory: the entry whose structural
// check passes on the vendored files applies there, in place, and one that
// does not is refused as it is for a modfile.
func TestVendorDirReplace(t *testing.T) {
	for _, c := range []struct {
		name, ver string
		applies   bool
	}{
		{"the entry's version", pinEntry, true},
		{"another version", pinOther, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			pinProxy(t)
			dir := pinModule(t, pinEntry, pinPath+" => ./copy")
			upstreamCopy(t, dir, "copy", c.ver, nil)
			for _, cmd := range []string{"tidy", "vendor"} {
				if out, err := goTry(dir, nil, "mod", cmd); err != nil {
					t.Fatalf("go mod %s: %v\n%s", cmd, err, out)
				}
			}
			if b, err := os.ReadFile(filepath.Join(dir, "vendor", "modules.txt")); err != nil || !strings.Contains(string(b), "# example.com/pinned v1.0.0 => ./copy\n") {
				t.Fatalf("vendor/modules.txt does not name the directory replacement:\n%s (%v)", b, err)
			}
			t.Setenv("GOFLAGS", "")
			p := compat.Prepare(goCmd, dir, "", t.TempDir())
			out, err := wasip1(dir, p.Flags(), ".")
			if c.applies {
				if len(p.Applied) != 1 || len(p.Skipped) != 0 || len(p.Warn) != 0 || p.Build.Modfile != "" || p.DirOverlays != nil || err != nil {
					t.Fatalf("Prepare: %+v; build: %v\n%s", p, err, out)
				}
				if _, err := os.Stat(filepath.Join(dir, "vendor", pinPath, "unix", "mangosim_wasip1.go")); err == nil {
					t.Error("the overlay's file was written into the vendor tree")
				}
				return
			}
			if len(p.Applied) != 0 || p.Flags() != nil || len(p.Skipped) != 1 || p.Skipped[0].Target != "./copy" || !hasWarn(p, "example.com/pinned@v1.0.0 is replaced by ./copy in go.mod and its overlay is not applied: the replacement is a directory whose files are those of no covered version (v1.0.0: pin unix/unix_linux.go sha256 mismatch") || err == nil {
				t.Fatalf("Prepare: %+v; build: %v\n%s", p, err, out)
			}
		})
	}
}
