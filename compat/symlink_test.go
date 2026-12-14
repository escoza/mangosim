package compat_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"go.escoza.com/mangosim/compat"
)

// symlinkTree creates a directory on disk (real) and a symbolic link reaching
// it (link). With sub empty, link itself is the module directory; with sub
// non-empty (such as "mod"), the symlink is in the middle of the path
// (base/link/mod). It also sets a stale PWD (what every test process and every
// invocation from a subdirectory has), so the go commands inside compat must
// not rely on inheriting PWD=dir.
func symlinkTree(t *testing.T, sub string) (real, link string) {
	t.Helper()
	realBase := filepath.Join(t.TempDir(), "real")
	if err := os.MkdirAll(realBase, 0o755); err != nil {
		t.Fatal(err)
	}
	linkBase := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(realBase, linkBase); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	t.Setenv("PWD", t.TempDir())
	if sub == "" {
		return realBase, linkBase
	}
	real = filepath.Join(realBase, sub)
	if err := os.MkdirAll(real, 0o755); err != nil {
		t.Fatal(err)
	}
	return real, filepath.Join(linkBase, sub)
}

// assertOverlayKeyedAt verifies that overlayPath replaces rel under dir (the
// symlinked spelling the go command builds from) and not under real (the
// symlink-resolved path).
func assertOverlayKeyedAt(t *testing.T, overlayPath, dir, real, rel string) {
	t.Helper()
	b, err := os.ReadFile(overlayPath)
	if err != nil {
		t.Fatalf("read overlay %s: %v", overlayPath, err)
	}
	var ov struct {
		Replace map[string]string // go build -overlay JSON: original file path -> replacement file path
	}
	if err := json.Unmarshal(b, &ov); err != nil {
		t.Fatalf("parse overlay %s: %v", overlayPath, err)
	}
	wantKey := filepath.Join(dir, filepath.FromSlash(rel))
	if ov.Replace[wantKey] == "" {
		t.Errorf("overlay %s lacks key %q (got keys under real? %v)\n%s", overlayPath, wantKey, ov.Replace[filepath.Join(real, filepath.FromSlash(rel))] != "", b)
	}
	badKey := filepath.Join(real, filepath.FromSlash(rel))
	if badKey != wantKey && ov.Replace[badKey] != "" {
		t.Errorf("overlay %s has symlink-resolved key %q instead of %q", overlayPath, badKey, wantKey)
	}
}

// assertSnapshotUnchanged verifies that nothing in real changed on disk.
func assertSnapshotUnchanged(t *testing.T, real string, before map[string]string) {
	t.Helper()
	after := snapshot(t, real)
	if len(after) != len(before) {
		t.Errorf("files before %d, after %d: something was written into the module", len(before), len(after))
	}
	for k, v := range before {
		if after[k] != v {
			t.Errorf("%s changed on disk", k)
		}
	}
}

// TestMainOverlaySymlink covers the five compat tests that failed on macOS
// (where /var is a symlink to /private/var) when the module directory is
// reached through a symlink, both with the module dir itself as the symlink
// and with the symlink in the middle of the path (base/link/mod).
func TestMainOverlaySymlink(t *testing.T) {
	shapes := []struct {
		name string // subtest label describing the symlink placement
		sub  string // subdirectory under the symlink; "" = the module dir itself is the symlink
	}{
		{"module dir is symlink", ""},
		{"symlink in middle", "mod"},
	}
	for _, s := range shapes {
		t.Run("MainOverlayApplies/"+s.name, func(t *testing.T) {
			checkMainOverlayAppliesSymlink(t, s.sub)
		})
		t.Run("MainOverlayAddBesideReplace/"+s.name, func(t *testing.T) {
			checkMainOverlayAddBesideReplaceSymlink(t, s.sub)
		})
		t.Run("MainOverlayFork/replaced_dependency/"+s.name, func(t *testing.T) {
			checkMainOverlayForkSymlink(t, s.sub)
		})
		t.Run("VendorModeReadsGOFLAGS/"+s.name, func(t *testing.T) {
			checkVendorModeReadsGOFLAGSSymlink(t, s.sub)
		})
		t.Run("WorkspaceVendorTreeIsNotVendorMode/"+s.name, func(t *testing.T) {
			checkWorkspaceVendorTreeSymlink(t, s.sub)
		})
	}
}

func checkMainOverlayAppliesSymlink(t *testing.T, sub string) {
	t.Helper()
	addMainovEntries(t)
	real, dir := symlinkTree(t, sub)
	writeFiles(t, real, mainovSources())
	before := snapshot(t, real)

	for name, prep := range map[string]func(string, string, string, string) compat.Prep{
		"Prepare":      compat.Prepare,
		"PrepareGuest": compat.PrepareGuest,
	} {
		p := prep(goCmd, dir, "", t.TempDir())
		if p.Note != "" || len(p.Skipped) != 0 || len(p.Applied) != 1 || p.MainOverlay == nil {
			t.Fatalf("%s: %+v", name, p)
		}
		if p.Build.Modfile != "" {
			t.Errorf("%s: unexpected modfile %q", name, p.Build.Modfile)
		}
		for _, rel := range []string{"page.go", "lock_unix.go", "lock_wasip1.go", "sub/size_unix.go", "sub/size_wasip1.go", "extra/probe_wasip1.go", "unix_test.go"} {
			assertOverlayKeyedAt(t, p.Build.Overlay, dir, real, rel)
		}
		if o, err := wasip1(dir, p.Flags(), "./..."); err != nil {
			t.Errorf("%s: does not build with the overlay: %v\n%s", name, err, o)
		}
		if name == "Prepare" {
			if o, err := goTestCompile(t, dir, p.Flags(), "./..."); err != nil {
				t.Errorf("tests do not compile with the overlay: %v\n%s", err, o)
			}
		}
	}

	// PrepareAt writes overlay keys under the symlinked dir too.
	out := filepath.Join(t.TempDir(), "tmp")
	final := filepath.Join(t.TempDir(), "compat-1")
	p := compat.Scope{}.PrepareAt(goCmd, dir, "", compat.Place{Out: out, Final: final})
	if p.Note != "" || p.MainOverlay == nil || p.Build.Modfile != "" {
		t.Fatalf("PrepareAt: %+v", p)
	}
	assertOverlayKeyedAt(t, filepath.Join(out, "overlay.json"), dir, real, "lock_unix.go")

	// Resolve and Write use the symlinked spelling too.
	found, err := compat.Resolve(goCmd, dir, "")
	if err != nil || len(found) != 1 {
		t.Fatalf("Resolve: %v, %d found", err, len(found))
	}
	for _, modDir := range found {
		if modDir != dir {
			t.Errorf("Resolve dir = %q, want %q (not real %q)", modDir, dir, real)
		}
	}
	bd, err := compat.Write(goCmd, dir, "", t.TempDir(), true)
	if err != nil || bd.Modfile != "" || bd.Overlay == "" {
		t.Fatalf("Write: %+v %v", bd, err)
	}
	assertOverlayKeyedAt(t, bd.Overlay, dir, real, "page.go")
	assertSnapshotUnchanged(t, real, before)
}

func checkMainOverlayAddBesideReplaceSymlink(t *testing.T, sub string) {
	t.Helper()
	addMainovEntries(t)
	compat.WithOverlayFiles(t, fstest.MapFS{
		"_overlay/" + mainovPath + "@v1.0.0/page.go":        {Data: []byte("package mainov\n")},
		"_overlay/" + mainovPath + "@v1.0.0/page_wasip1.go": {Data: []byte("//go:build wasip1\n\npackage mainov\n\nfunc page() int { return 65536 }\n")},
	})
	for i := range compat.Modules {
		if m := &compat.Modules[i]; m.Path == mainovPath && m.Version == "v1.0.0" {
			m.Add = append([]string{"page_wasip1.go"}, m.Add...)
		}
	}
	real, dir := symlinkTree(t, sub)
	writeFiles(t, real, mainovSources())
	p := compat.Prepare(goCmd, dir, "", t.TempDir())
	wantFiles := "add extra/probe_wasip1.go, add lock_wasip1.go, add page_wasip1.go, add sub/size_wasip1.go, replace page.go, retag lock_unix.go, retag sub/size_unix.go, retag unix_test.go"
	if p.Note != "" || p.MainOverlay == nil || mainSkipped(p) != nil || compat.FormatOverlayFiles(p.MainOverlay.Files) != wantFiles {
		t.Fatalf("Prepare: %+v", p)
	}
	assertOverlayKeyedAt(t, p.Build.Overlay, dir, real, "page.go")
	assertOverlayKeyedAt(t, p.Build.Overlay, dir, real, "page_wasip1.go")
	if o, err := wasip1(dir, p.Flags(), "./..."); err != nil {
		t.Errorf("does not build with the overlay: %v\n%s", err, o)
	}
}

func checkMainOverlayForkSymlink(t *testing.T, sub string) {
	t.Helper()
	addMainovEntries(t, compat.Module{
		Path: "example.com/dep", Version: "v1.0.0", Kind: "stub",
		Retag: map[string]compat.Retag{"dep.go": {SHA256: strings.Repeat("0", 64), Line: "//go:build linux"}},
	})
	var real, dir, depParent string
	if sub == "" {
		// Module dir itself is the symlink, beside dep-fork in the symlink's parent.
		real = filepath.Join(t.TempDir(), "real")
		if err := os.MkdirAll(real, 0o755); err != nil {
			t.Fatal(err)
		}
		depParent = t.TempDir()
		dir = filepath.Join(depParent, "m")
		if err := os.Symlink(real, dir); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		t.Setenv("PWD", t.TempDir())
	} else {
		// Symlink is in the middle: base/link/m with sibling base/link/dep-fork.
		realBase, linkBase := symlinkTree(t, "")
		real = filepath.Join(realBase, sub)
		dir = filepath.Join(linkBase, sub)
		depParent = realBase
	}
	writeFiles(t, real, mainovSources())
	writeFiles(t, real, map[string]string{
		"go.mod": "module " + mainovPath + "\n\ngo 1.24\n\nrequire example.com/dep v1.0.0\n\nreplace example.com/dep => ../dep-fork\n",
		"dep.go": "package mainov\n\nimport _ \"example.com/dep\"\n",
	})
	writeFiles(t, filepath.Join(depParent, "dep-fork"), map[string]string{
		"go.mod": "module example.com/dep-fork\n\ngo 1.24\n",
		"dep.go": "package dep\n",
	})
	p := compat.Prepare(goCmd, dir, "", t.TempDir())
	if p.MainOverlay == nil || compat.FormatOverlayFiles(p.MainOverlay.Files) != mainovLine || len(p.Applied) != 1 || p.Applied[0].Path != mainovPath || p.Note != "" {
		t.Fatalf("Prepare: %+v", p)
	}
	if len(p.Skipped) != 1 || p.Skipped[0].Path != "example.com/dep" || p.Skipped[0].Target == "" {
		t.Errorf("the fork: %+v", p.Skipped)
	}
	assertOverlayKeyedAt(t, p.Build.Overlay, dir, real, "page.go")
	if o, err := wasip1(dir, p.Flags(), "./..."); err != nil {
		t.Errorf("does not build with the overlay: %v\n%s", err, o)
	}
}

func checkVendorModeReadsGOFLAGSSymlink(t *testing.T, sub string) {
	t.Helper()
	cases := []struct {
		name    string // subtest label
		goflags string // GOFLAGS passed to Prepare and go build
		vendor  bool   // true when go builds from vendor/
	}{
		{"no -mod", "", true},
		{"-mod=vendor", "-mod=vendor", true},
		{"--mod=vendor", "--mod=vendor", true},
		{"--mod=mod", "--mod=mod", false},
		{"'-mod=mod'", "'-mod=mod'", false},
		{"-mod=readonly", "-mod=readonly", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			addMainovEntries(t)
			anyProxy(t, "v1.0.0")
			addAnyEntry(t, compat.NoWasip1Files("unix"))
			real, dir := symlinkTree(t, sub)
			writeFiles(t, real, mainovSources())
			writeFiles(t, real, map[string]string{
				"go.mod": "module " + mainovPath + "\n\ngo 1.24\n\nrequire example.com/anyver v1.0.0\n",
				"dep.go": "package mainov\n\nimport \"example.com/anyver/unix\"\n\nvar _ = unix.Marker\n",
			})
			for _, cmd := range []string{"tidy", "vendor"} {
				if out, err := goTry(dir, nil, "mod", cmd); err != nil {
					t.Fatalf("go mod %s: %v\n%s", cmd, err, out)
				}
			}
			t.Setenv("GOFLAGS", c.goflags)
			p := compat.Prepare(goCmd, dir, "", t.TempDir())
			if (p.Build.Modfile == "") != c.vendor || p.Note != "" || p.MainOverlay == nil || len(p.Skipped) != 0 || len(p.Applied) != 2 {
				t.Fatalf("Prepare: %+v", p)
			}
			assertOverlayKeyedAt(t, p.Build.Overlay, dir, real, "page.go")
			if c.vendor {
				assertOverlayKeyedAt(t, p.Build.Overlay, dir, real, "vendor/example.com/anyver/unix/mangosim_wasip1.go")
			}
			before := snapshot(t, real)
			if out, err := wasip1(dir, p.Flags(), "./..."); err != nil {
				t.Errorf("does not build with the overlay: %v\n%s", err, out)
			}
			assertSnapshotUnchanged(t, real, before)
		})
	}
}

func checkWorkspaceVendorTreeSymlink(t *testing.T, sub string) {
	t.Helper()
	addMainovEntries(t)
	var real, dir, wsRoot, writeRoot string
	if sub == "" {
		// Module dir itself is a symlink inside a workspace in a separate tree.
		real = filepath.Join(t.TempDir(), "real")
		if err := os.MkdirAll(real, 0o755); err != nil {
			t.Fatal(err)
		}
		wsRoot = t.TempDir()
		writeRoot = wsRoot
		dir = filepath.Join(wsRoot, "m")
		if err := os.Symlink(real, dir); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		t.Setenv("PWD", t.TempDir())
	} else {
		// Symlink is in the middle: base/link/go.work and base/link/mod.
		realBase, linkBase := symlinkTree(t, "")
		writeRoot = realBase
		wsRoot = linkBase
		real = filepath.Join(realBase, sub)
		dir = filepath.Join(linkBase, sub)
	}
	modBase := filepath.Base(dir)
	writeFiles(t, real, mainovSources())
	addLocalDep(t, writeRoot, real)
	goRun(t, dir, "mod", "vendor")
	writeFiles(t, writeRoot, map[string]string{
		"go.work":    "go 1.24\n\nuse (\n\t./" + modBase + "\n\t./sub\n)\n",
		"sub/go.mod": "module example.com/sub\n\ngo 1.24\n",
		"sub/sub.go": "package sub\n",
	})
	t.Setenv("GOWORK", "")
	t.Setenv("GOFLAGS", "")
	p := compat.Prepare(goCmd, dir, "", t.TempDir())
	if p.Note != "" || p.MainOverlay == nil || mainSkipped(p) != nil || compat.FormatOverlayFiles(p.MainOverlay.Files) != mainovLine || len(p.Applied) != 1 || p.Workspace != filepath.Join(wsRoot, "go.work") {
		t.Fatalf("Prepare: %+v", p)
	}
	assertOverlayKeyedAt(t, p.Build.Overlay, dir, real, "page.go")
	if out, err := goTry(dir, append([]string{"GOOS=wasip1", "GOARCH=wasm"}, p.Env()...), append(append([]string{"build", "-o", os.DevNull}, p.Flags()...), "./...")...); err != nil {
		t.Errorf("does not build with the overlay: %v\n%s", err, out)
	}
}

// TestWorkspaceSymlinkGuards exercises workOff's PWD and canonical directory
// comparison: a go.work reached only through a symlinked module directory is
// still inspected (and refused when its godebug differs), a replace targeting
// the same directory via a symlink matches the workspace module, and a symlink
// to another or missing directory is refused.
func TestWorkspaceSymlinkGuards(t *testing.T) {
	t.Run("godebug refused through symlink dir", func(t *testing.T) {
		addMainovEntries(t)
		real := filepath.Join(t.TempDir(), "real")
		if err := os.MkdirAll(real, 0o755); err != nil {
			t.Fatal(err)
		}
		wsRoot := t.TempDir()
		dir := filepath.Join(wsRoot, "m")
		if err := os.Symlink(real, dir); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		t.Setenv("PWD", t.TempDir())
		writeFiles(t, real, mainovSources())
		writeFiles(t, real, map[string]string{
			// DefaultGODEBUG is populated on package main.
			"cmd/p/main.go": "package main\n\nfunc main() {}\n",
		})
		writeFiles(t, wsRoot, map[string]string{
			"go.work":    "go 1.24\n\ngodebug panicnil=1\n\nuse (\n\t./m\n\t./sub\n)\n",
			"sub/go.mod": "module example.com/sub\n\ngo 1.24\n",
			"sub/sub.go": "package sub\n",
		})
		t.Setenv("GOWORK", "")
		t.Setenv("GOFLAGS", "")
		p := compat.Prepare(goCmd, dir, "", t.TempDir())
		if len(p.Applied) != 0 || p.Workspace != "" || p.MainOverlay != nil {
			t.Fatalf("go.work with godebug was wrongly set aside through symlink dir: %+v", p)
		}
		if !strings.Contains(p.Note, "default GODEBUG") {
			t.Errorf("Note %q, want default GODEBUG refusal", p.Note)
		}
	})

	for _, c := range []struct {
		name   string // subtest label
		target string // directory link_lib points to ("real_lib", "other_lib", or "missing_lib")
		ok     bool   // true when go.work should be set aside
		want   string // substring expected in p.Note when ok is false
	}{
		{"same dir via symlink", "real_lib", true, ""},
		{"different dir via symlink", "other_lib", false, "example.com/lib would be directory "},
		{"dangling symlink", "missing_lib", false, "not set aside with GOWORK=off:"},
	} {
		t.Run(c.name, func(t *testing.T) {
			addMainovEntries(t)
			wsRoot := t.TempDir()
			modDir := filepath.Join(wsRoot, "m")
			writeFiles(t, modDir, mainovSources())
			writeFiles(t, modDir, map[string]string{
				"go.mod": "module " + mainovPath + "\n\ngo 1.24\n\nrequire example.com/lib v0.0.0\n\nreplace example.com/lib => ../link_lib\n",
				"lib.go": "package mainov\n\nimport \"example.com/lib\"\n\nvar _ = lib.V\n",
			})
			writeFiles(t, filepath.Join(wsRoot, "real_lib"), map[string]string{
				"go.mod": "module example.com/lib\n\ngo 1.24\n",
				"lib.go": "package lib\n\nconst V = 1\n",
			})
			writeFiles(t, filepath.Join(wsRoot, "other_lib"), map[string]string{
				"go.mod": "module example.com/lib\n\ngo 1.24\n",
				"lib.go": "package lib\n\nconst V = 2\n",
			})
			if err := os.Symlink(filepath.Join(wsRoot, c.target), filepath.Join(wsRoot, "link_lib")); err != nil {
				t.Skipf("symlinks unavailable: %v", err)
			}
			writeFiles(t, wsRoot, map[string]string{
				"go.work": "go 1.24\n\nuse (\n\t./m\n\t./real_lib\n)\n",
			})
			t.Setenv("PWD", t.TempDir())
			t.Setenv("GOWORK", "")
			t.Setenv("GOFLAGS", "")
			sc := compat.Scope{Pkgs: []string{"./..."}}
			note := sc.CheckWorkspace(goCmd, modDir, "")
			p := compat.Prepare(goCmd, modDir, "", t.TempDir())
			if c.ok {
				if note != "" {
					t.Errorf("CheckWorkspace = %q, want empty", note)
				}
				if p.Note != "" || p.MainOverlay == nil || p.Workspace != filepath.Join(wsRoot, "go.work") {
					t.Fatalf("Prepare: %+v", p)
				}
				if out, err := goTry(modDir, append([]string{"GOOS=wasip1", "GOARCH=wasm"}, p.Env()...), append(append([]string{"build", "-o", os.DevNull}, p.Flags()...), "./...")...); err != nil {
					t.Errorf("does not build with the overlay: %v\n%s", err, out)
				}
				return
			}
			if note == "" || !strings.Contains(note, c.want) {
				t.Errorf("CheckWorkspace = %q, want refusal containing %q", note, c.want)
			}
			if len(p.Applied) != 0 || p.Workspace != "" || !strings.Contains(p.Note, c.want) {
				t.Fatalf("Prepare: %+v (want refusal containing %q)", p, c.want)
			}
		})
	}
}

// TestWorkspaceFilesAndCheckSymlink verifies that main's WorkspaceFiles and
// Scope.CheckWorkspace keep the symlinked path spelling (both when the module
// directory itself is a symlink into another tree and when a symlink is in the
// middle of the path), never dropping workspace sibling modules or mixing
// symlinked and resolved paths.
func TestWorkspaceFilesAndCheckSymlink(t *testing.T) {
	for _, shape := range []struct {
		name      string // subtest label
		modIsLink bool   // true = module dir itself is a symlink; false = symlink in middle
	}{
		{"module dir is symlink", true},
		{"symlink in middle", false},
	} {
		t.Run(shape.name, func(t *testing.T) {
			var realA, aDir, wsRoot, writeRoot string
			if shape.modIsLink {
				realA = filepath.Join(t.TempDir(), "real_a")
				if err := os.MkdirAll(realA, 0o755); err != nil {
					t.Fatal(err)
				}
				wsRoot = t.TempDir()
				writeRoot = wsRoot
				aDir = filepath.Join(wsRoot, "a")
				if err := os.Symlink(realA, aDir); err != nil {
					t.Skipf("symlinks unavailable: %v", err)
				}
				t.Setenv("PWD", t.TempDir())
			} else {
				realBase, linkBase := symlinkTree(t, "")
				writeRoot = realBase
				wsRoot = linkBase
				realA = filepath.Join(realBase, "a")
				aDir = filepath.Join(linkBase, "a")
			}
			writeFiles(t, realA, map[string]string{
				"go.mod":     "module example.com/a\n\ngo 1.24\n",
				"a.go":       "package a\n",
				"sub/sub.go": "package sub\n",
			})
			writeFiles(t, writeRoot, map[string]string{
				"go.work":     "go 1.24\n\nuse (\n\t./b\n\t./a\n)\n",
				"go.work.sum": "example.com/x v0.0.0 h1:abc=\n",
				"b/go.mod":    "module example.com/b\n\ngo 1.24\n",
				"b/go.sum":    "example.com/y v0.0.0 h1:def=\n",
				"b/b.go":      "package b\n",
			})
			bDir := filepath.Join(wsRoot, "b")
			want := []string{
				filepath.Join(aDir, "go.mod"),
				filepath.Join(bDir, "go.mod"),
				filepath.Join(bDir, "go.sum"),
				filepath.Join(wsRoot, "go.work"),
				filepath.Join(wsRoot, "go.work.sum"),
			}
			slices.Sort(want)

			t.Setenv("GOWORK", "")
			t.Setenv("GOFLAGS", "-mod=mod")
			for _, d := range []string{aDir, filepath.Join(aDir, "sub")} {
				got, err := compat.WorkspaceFiles(goCmd, d)
				if err != nil || !slices.Equal(got, want) {
					t.Errorf("WorkspaceFiles(%s) = %v, %v; want %v", d, got, err, want)
				}
			}

			t.Setenv("GOFLAGS", "")
			sc := compat.Scope{Pkgs: []string{"./..."}}
			if note := sc.CheckWorkspace(goCmd, aDir, ""); note != "" {
				t.Errorf("agreeing workspace: CheckWorkspace = %q, want empty", note)
			}
			writeFiles(t, realA, map[string]string{
				"use.go": "package a\n\nimport _ \"example.com/b\"\n",
			})
			note := sc.CheckWorkspace(goCmd, aDir, "")
			p := sc.Prepare(goCmd, aDir, "", t.TempDir())
			if note == "" || note != p.Note || !strings.Contains(note, "example.com/b would be nothing (not in the build list) instead of directory "+bDir) {
				t.Errorf("refusing workspace: CheckWorkspace = %q, Prepare.Note = %q (want %s)", note, p.Note, bDir)
			}
		})
	}
}

// TestMainOverlayBrokenModuleRoot pins what a module directory that does not
// resolve does at the entry point: a dangling symlink and a two-link loop both
// make Resolve report an error (the go command cannot list there; the text is
// the go command's or the OS's, so only err != nil is asserted), Prepare fails
// closed with a note and no overlay flags, and the real module tree the broken
// links sit beside is left untouched. Every broken root runs under two PWD
// values: a stale one, as every caller has, and the intact tree beside it.
func TestMainOverlayBrokenModuleRoot(t *testing.T) {
	for _, c := range []struct {
		name  string            // subtest label
		links map[string]string // symlinks created beside real: link -> target, both under the same parent
		dir   string            // the broken module directory handed to Resolve, one of links' names
	}{
		{"dangling symlink", map[string]string{"m": "missing"}, "m"},
		{"symlink loop", map[string]string{"loopA": "loopB", "loopB": "loopA"}, "loopA"},
	} {
		t.Run(c.name, func(t *testing.T) {
			real := filepath.Join(t.TempDir(), "real")
			writeFiles(t, real, mainovSources())
			base := filepath.Dir(real)
			for link, target := range c.links {
				if err := os.Symlink(filepath.Join(base, target), filepath.Join(base, link)); err != nil {
					t.Skipf("symlinks unavailable: %v", err)
				}
			}
			before := snapshot(t, real)
			broken := filepath.Join(base, c.dir)
			for _, pwd := range []struct {
				name string // subtest label
				val  string // the PWD the entry point sees
			}{
				{"stale pwd", t.TempDir()},
				{"real pwd", real},
			} {
				t.Run(pwd.name, func(t *testing.T) {
					t.Setenv("PWD", pwd.val)
					if _, err := compat.Resolve(goCmd, broken, ""); err == nil {
						t.Errorf("Resolve in %s with PWD %s: nil error, want failure", broken, pwd.val)
					}
					p := compat.Prepare(goCmd, broken, "", t.TempDir())
					if len(p.Flags()) != 0 || p.Note == "" {
						t.Errorf("Prepare in %s with PWD %s: Flags = %v, Note = %q, want no overlay flags and a note", broken, pwd.val, p.Flags(), p.Note)
					}
					assertSnapshotUnchanged(t, real, before)
				})
			}
		})
	}
}
