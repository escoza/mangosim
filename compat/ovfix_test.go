package compat_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"go.escoza.com/mangosim/compat"
)

// The tests of this file are the ones that failed before the post-merge bug
// hunt of #2011 was fixed (report 2026-12-08): the vendor layout taken where
// the go command reads none, a go.work's modules mistaken for the module in
// the directory, the fingerprint short of what the check reads, -tags
// unread, test files out of the collision check, and an overlay whose import
// of another entry's module was applied without it.

// vendoredMainov is the mainov module, vendored, requiring example.com/anyver
// (overlaid by an any-version entry) and importing its unix package.
func vendoredMainov(t *testing.T) string {
	t.Helper()
	addMainovEntries(t)
	anyProxy(t, "v1.0.0") // example.com/anyver from a file proxy, an empty module cache, -mod=mod
	addAnyEntry(t, compat.NoWasip1Files("unix"))
	dir := filepath.Join(t.TempDir(), "m")
	writeFiles(t, dir, mainovSources())
	writeFiles(t, dir, map[string]string{
		"go.mod": "module " + mainovPath + "\n\ngo 1.24\n\nrequire example.com/anyver v1.0.0\n",
		"dep.go": "package mainov\n\nimport \"example.com/anyver/unix\"\n\nvar _ = unix.Marker\n",
	})
	for _, cmd := range []string{"tidy", "vendor"} {
		if out, err := goTry(dir, nil, "mod", cmd); err != nil {
			t.Fatalf("go mod %s: %v\n%s", cmd, err, out)
		}
	}
	return dir
}

// GOFLAGS is read as the go command reads it: both dash spellings, a quoted
// field, the other white space of the go command's split, and the last flag
// of a name winning.
func TestGOFLAGSFields(t *testing.T) {
	for _, c := range []struct {
		goflags, mod string
		ok           bool // the flag is there (also as "-mod", without a value)
	}{
		{"-mod=mod", "mod", true},
		{"--mod=mod", "mod", true},
		{"'-mod=mod'", "mod", true},
		{`"-mod=vendor"`, "vendor", true},
		{"-mod=readonly\t-trimpath", "readonly", true},
		{"-tags=a -modfile=x.mod\n-mod=mod\r\n-trimpath", "mod", true},
		{"-mod=vendor -mod=mod", "mod", true},
		{"-mod=mod -mod=readonly", "readonly", true},
		{"-mod", "", true},
		{"-modfile=cache/compat-k/mangosim.mod", "", false},
		{"-modx=mod", "", false},
		{"-trimpath", "", false},
		{"", "", false},
	} {
		if got, ok := compat.GOFlagValue(c.goflags, "mod"); got != c.mod || ok != c.ok {
			t.Errorf("GOFlagValue(%q, \"mod\") = %q, %v; want %q, %v", c.goflags, got, ok, c.mod, c.ok)
		}
	}
	if f := compat.GOFlagsFields("-mod=mod '-overlay=a b.json'\t-trimpath\n"); strings.Join(f, "|") != "-mod=mod|'-overlay=a b.json'|-trimpath" {
		t.Errorf("GOFlagsFields: %q", f)
	}
	// The quote boundary: an empty quoted field is two bytes (+2), and an
	// unterminated quote (IndexByte -1, +2 = 1) is the rest as one field.
	for _, c := range []struct{ in, want string }{
		{"'' -x", "''|-x"},
		{`"" -x`, `""|-x`},
		{"'a b' -x", "'a b'|-x"},
		{"'abc", "'abc"},
		{"'a b", "'a b"},
		{"a'b c", "a'b|c"},
	} {
		if got := strings.Join(compat.GOFlagsFields(c.in), "|"); got != c.want {
			t.Errorf("GOFlagsFields(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// buildTags reads the -tags value as the go command's tagsFlag does: a value
// with a space or a single quote is space-separated (quoted fields, commas
// kept inside a field), any other is comma-separated.
func TestBuildTags(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"", ""},
		{"a,b", "a|b"},
		{"a,,b,", "a|b"},
		{"customlock other", "customlock|other"},
		// the quotes are part of the value here (a shell strips them before
		// the flag is set): quoted.Split groups a quoted field, so it is one
		// name with a space, as the go command reads it
		{"'customlock other'", "customlock other"},
		{`"customlock other"`, "customlock other"},
		{"customlock other,third", "customlock|other,third"},
		{"'a,b' c", "a,b|c"},
		{"a b", "a|b"},
	} {
		if got := strings.Join(compat.BuildTags(c.in), "|"); got != c.want {
			t.Errorf("BuildTags(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// markOverlayImports marks a module an overlay imports as used when it is in
// either build list (an any/all: a module only the workspace has still changes
// what the overlay's import compiles), and not when it is in neither.
func TestMarkOverlayImportsAnyList(t *testing.T) {
	// the mainov entry's overlay imports its own module; an Add file makes it
	// import a module compat has an entry for (golang.org/x/sys)
	addMainovEntries(t)
	compat.WithOverlayFiles(t, fstest.MapFS{
		"_overlay/" + mainovPath + "@v1.0.0/sub/import_wasip1.go": {Data: []byte("//go:build wasip1\n\npackage sub\n\nimport _ \"golang.org/x/sys/unix\"\n")},
	})
	for i := range compat.Modules {
		if m := &compat.Modules[i]; m.Path == mainovPath && m.Version == "v1.0.0" {
			m.Add = append(m.Add, "sub/import_wasip1.go")
		}
	}
	const xs = "golang.org/x/sys"
	cases := []struct {
		name    string
		ws, off bool // the module is in that build list
		want    bool // viaOverlay[need]
	}{
		{"only the workspace has it", true, false, true},
		{"only the overlay-less build has it", false, true, true},
		{"both have it", true, true, true},
		{"neither has it", false, false, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			used := map[string]bool{mainovPath: true}
			ws := map[string]bool{mainovPath: true}
			off := map[string]bool{mainovPath: true}
			if c.ws {
				ws[xs] = true
			}
			if c.off {
				off[xs] = true
			}
			via, err := compat.MarkOverlayImports(used, ws, off)
			if err != nil {
				t.Fatal(err)
			}
			if via[xs] != c.want || used[xs] != c.want {
				t.Errorf("viaOverlay %v, used %v; want %v", via[xs], used[xs], c.want)
			}
		})
	}
}

// A vendor tree is overlaid in place only where the go command reads it: a
// -mod that builds from the module graph (--mod=mod, '-mod=mod', -mod=readonly,
// as the go command reads GOFLAGS) makes compat copy the modules and write a
// modfile, and the build with those flags succeeds where the in-place overlay
// of a vendor tree the go command ignores changed nothing.
func TestVendorModeReadsGOFLAGS(t *testing.T) {
	for _, c := range []struct {
		name, goflags string
		vendor        bool // the go command builds from vendor/
	}{
		{"no -mod", "", true},
		{"-mod=vendor", "-mod=vendor", true},
		{"--mod=vendor", "--mod=vendor", true},
		{"--mod=mod", "--mod=mod", false},
		{"'-mod=mod'", "'-mod=mod'", false},
		{"-mod=readonly", "-mod=readonly", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := vendoredMainov(t)
			t.Setenv("GOFLAGS", c.goflags)
			p := compat.Prepare(goCmd, dir, "", t.TempDir())
			if (p.Build.Modfile == "") != c.vendor || p.Note != "" || p.MainOverlay == nil || len(p.Skipped) != 0 || len(p.Applied) != 2 {
				t.Fatalf("Prepare: %+v", p)
			}
			before := snapshot(t, dir)
			if out, err := wasip1(dir, p.Flags(), "./..."); err != nil {
				t.Errorf("does not build with the overlay: %v\n%s", err, out)
			}
			after := snapshot(t, dir)
			for k, v := range before {
				if after[k] != v {
					t.Errorf("%s changed on disk", k)
				}
			}
			if len(after) != len(before) {
				t.Errorf("files before %d, after %d", len(before), len(after))
			}
		})
	}
}

// A module of a go.work that also has a vendor directory: the go command
// reads no vendor directory in workspace mode, and `go list -m` there names
// the workspace's modules, not the one in the directory. The overlay of the
// module under test is applied (the workspace set aside, as for any module of
// a go.work whose build list is the same without it), where prepareVendor
// read the other module's path and said nothing: no overlay, no Skipped.
func TestWorkspaceVendorTreeIsNotVendorMode(t *testing.T) {
	t.Run("fixture", func(t *testing.T) {
		addMainovEntries(t)
		root := t.TempDir()
		dir := filepath.Join(root, "m")
		writeFiles(t, dir, mainovSources())
		addLocalDep(t, root, dir)
		goRun(t, dir, "mod", "vendor")
		writeFiles(t, root, map[string]string{
			"go.work":    "go 1.24\n\nuse (\n\t./m\n\t./sub\n)\n",
			"sub/go.mod": "module example.com/sub\n\ngo 1.24\n",
			"sub/sub.go": "package sub\n",
		})
		t.Setenv("GOWORK", "") // the go command finds root/go.work
		t.Setenv("GOFLAGS", "")
		p := compat.Prepare(goCmd, dir, "", t.TempDir())
		if p.Note != "" || p.MainOverlay == nil || mainSkipped(p) != nil || compat.FormatOverlayFiles(p.MainOverlay.Files) != mainovLine || len(p.Applied) != 1 || p.Workspace != filepath.Join(root, "go.work") {
			t.Fatalf("Prepare: %+v", p)
		}
		if out, err := goTry(dir, append([]string{"GOOS=wasip1", "GOARCH=wasm"}, p.Env()...), append(append([]string{"build", "-o", os.DevNull}, p.Flags()...), "./...")...); err != nil {
			t.Errorf("does not build with the overlay: %v\n%s", err, out)
		}
	})
	t.Run("ristretto with a go.work", func(t *testing.T) {
		if testing.Short() {
			t.Skip("copies ristretto and runs go mod vendor")
		}
		addMainovEntries(t)
		src := cachedModule(t, "github.com/dgraph-io/ristretto/v2", "v2.2.0")
		root := t.TempDir()
		dir := filepath.Join(root, "rist")
		copyDir(t, src, dir)
		t.Setenv("GOWORK", "off") // the vendor tree is made without the workspace, as the report's was
		goRun(t, dir, "mod", "vendor")
		writeFiles(t, root, map[string]string{
			// the go line of the go.work is the go.mod's (1.23.0): a workspace
			// whose default GODEBUG differs from the module's is not set aside
			"go.work":    "go 1.23.0\n\nuse (\n\t./rist\n\t./sub\n)\n",
			"sub/go.mod": "module example.com/sub\n\ngo 1.23.0\n",
			"sub/sub.go": "package sub\n",
		})
		t.Setenv("GOWORK", "")
		t.Setenv("GOFLAGS", "")
		p := compat.Prepare(goCmd, dir, "", t.TempDir())
		if p.Note != "" || p.MainOverlay == nil || p.MainOverlay.Path != "github.com/dgraph-io/ristretto/v2" || mainSkipped(p) != nil {
			t.Fatalf("Prepare: %+v", p)
		}
		if w := mainWarn(p); !strings.HasPrefix(w, "compat: overlay on main module github.com/dgraph-io/ristretto/v2 (matched v2.2.0; disk unchanged)") {
			t.Errorf("Warn %q", p.Warn)
		}
		if out, err := goTry(dir, append([]string{"GOOS=wasip1", "GOARCH=wasm"}, p.Env()...), append(append([]string{"build", "-o", os.DevNull}, p.Flags()...), "./z")...); err != nil {
			t.Errorf("does not build with the overlay: %v\n%s", err, out)
		}
	})
}

// A fork beside a go.work (its directory not one of the workspace's modules)
// gets no overlay: `go list -m` there names the workspace's module, whose
// entry's structural check passed on the fork's files, and the fork was
// overlaid with the upstream module's overlay. In workspace mode the go
// command builds nothing of the fork at all; compat applies nothing and says
// why, with the warning, and the module is left as it was.
func TestForkBesideGoWorkIsNotOverlaid(t *testing.T) {
	addMainovEntries(t)
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"go.work":     "go 1.24\n\nuse ./stub\n",
		"stub/go.mod": "module " + mainovPath + "\n\ngo 1.24\n",
		"stub/s.go":   "package mainov\n",
	})
	fork := filepath.Join(root, "fork")
	writeFiles(t, fork, mainovSources())
	writeFiles(t, fork, map[string]string{
		"go.mod":             "module example.com/mainov-fork\n\ngo 1.24\n",
		"vendor/modules.txt": "", // a vendor tree of the fork's, which the go command reads not in workspace mode
	})
	t.Setenv("GOWORK", "")
	t.Setenv("GOFLAGS", "")
	before := snapshot(t, fork)
	p := compat.Prepare(goCmd, fork, "", t.TempDir())
	if p.MainOverlay != nil || p.Flags() != nil || p.Env() != nil || len(p.Applied) != 0 || len(p.Skipped) != 0 || !strings.Contains(p.Note, "workspace mode (") || !strings.Contains(p.Note, "not set aside with GOWORK=off: example.com/mainov-fork would be directory ") {
		t.Fatalf("Prepare: %+v", p)
	}
	if !hasWarn(p, "compat: WARNING: overlays not applied: workspace mode (") {
		t.Errorf("Warn %q", p.Warn)
	}
	after := snapshot(t, fork)
	for k, v := range before {
		if after[k] != v {
			t.Errorf("%s changed on disk", k)
		}
	}
	// Without the go.work the fork is a module compat has no entry for: nothing.
	if err := os.Remove(filepath.Join(root, "go.work")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOWORK", "off")
	if p := compat.Prepare(goCmd, fork, "", t.TempDir()); p.MainOverlay != nil || len(p.Applied) != 0 || len(p.Warn) != 0 {
		t.Errorf("the fork alone: %+v", p)
	}
}

// The structural check reads the build's -tags as the go command does: a
// file behind //go:build customlock builds with -tags customlock, and its
// declarations are the overlay's then. Without the tags in the check the
// overlay was applied and a build that works with them failed on the
// redeclaration; with them the entry is refused and the build is as without
// compat. The tags come from the Scope (mangosim build -tags) and from the
// caller's GOFLAGS (mangosim env, which has no -tags of its own); the Scope's
// win, as the command line's do. An any-version guard reads them too.
func TestMainOverlayReadsTags(t *testing.T) {
	// what the package lacks on wasip1 without the overlay (the Linux files'
	// lockProbe and linuxPage), so that the plain build with the tag works
	const custom = "//go:build customlock\n\npackage mainov\n\nfunc lockProbe() int { return 2 }\n\nfunc linuxPage() int { return 4096 }\n"
	prepare := func(t *testing.T, dir string, tags string) compat.Prep {
		t.Helper()
		if out, err := goTry(dir, []string{"GOOS=wasip1", "GOARCH=wasm", "GOFLAGS=-tags=customlock"}, "build", "-o", os.DevNull, "."); err != nil {
			t.Fatalf("the plain build with -tags customlock does not work:\n%s", out)
		}
		return compat.Scope{Tags: tags, Pkgs: []string{"."}}.Prepare(goCmd, dir, "", t.TempDir())
	}
	t.Run("Scope tags", func(t *testing.T) {
		addMainovEntries(t)
		dir := mainovModule(t)
		writeFiles(t, dir, map[string]string{"custom.go": custom})
		p := prepare(t, dir, "customlock")
		if s := mainSkipped(p); p.MainOverlay != nil || p.Flags() != nil || len(p.Applied) != 0 || p.Note != "" || s == nil || !strings.Contains(s.Note, "add lock_wasip1.go: upstream custom.go builds for wasip1 and declares lockProbe") {
			t.Fatalf("Prepare: %+v", p)
		}
		if out, err := wasip1(dir, []string{"-tags=customlock"}, "."); err != nil {
			t.Errorf("without the overlay the build with the tag works: %v\n%s", err, out)
		}
		// without the tag the file is not of the build: the overlay applies
		if p := compat.Prepare(goCmd, dir, "", t.TempDir()); p.MainOverlay == nil || mainSkipped(p) != nil {
			t.Errorf("no tags: %+v", p)
		}
	})
	t.Run("GOFLAGS tags", func(t *testing.T) {
		addMainovEntries(t)
		dir := mainovModule(t)
		writeFiles(t, dir, map[string]string{"custom.go": custom})
		t.Setenv("GOFLAGS", "-tags=customlock")
		p := prepare(t, dir, "")
		if s := mainSkipped(p); p.MainOverlay != nil || s == nil || !strings.Contains(s.Note, "upstream custom.go builds for wasip1 and declares lockProbe") {
			t.Fatalf("Prepare: %+v", p)
		}
		t.Setenv("GOFLAGS", "'-tags=customlock' -trimpath")
		if p := compat.Prepare(goCmd, dir, "", t.TempDir()); p.MainOverlay != nil {
			t.Errorf("a quoted -tags: %+v", p)
		}
	})
	t.Run("space-separated tags", func(t *testing.T) {
		// the go command's tagsFlag splits a value with a space (or a single
		// quote) as quoted.Split does, not at commas: "-tags 'customlock
		// other'", and the quoted GOFLAGS `"-tags=customlock other"`.
		addMainovEntries(t)
		dir := mainovModule(t)
		writeFiles(t, dir, map[string]string{"custom.go": custom})
		if out, err := goTry(dir, []string{"GOOS=wasip1", "GOARCH=wasm"}, "build", "-o", os.DevNull, "-tags", "customlock other", "."); err != nil {
			t.Fatalf("the plain build with -tags 'customlock other' does not work:\n%s", out)
		}
		for _, c := range []struct {
			name    string
			scope   compat.Scope
			goflags string
		}{
			{"Scope -tags 'customlock other'", compat.Scope{Tags: "customlock other", Pkgs: []string{"."}}, ""},
			{"GOFLAGS \"-tags=customlock other\"", compat.Scope{Pkgs: []string{"."}}, `"-tags=customlock other"`},
			{"GOFLAGS '-tags=customlock other'", compat.Scope{Pkgs: []string{"."}}, "'-tags=customlock other'"},
		} {
			t.Setenv("GOFLAGS", c.goflags)
			p := c.scope.Prepare(goCmd, dir, "", t.TempDir())
			if s := mainSkipped(p); p.MainOverlay != nil || s == nil || !strings.Contains(s.Note, "upstream custom.go builds for wasip1 and declares lockProbe") {
				t.Errorf("%s: %+v", c.name, p)
			}
		}
	})
	t.Run("Scope tags win over GOFLAGS", func(t *testing.T) {
		addMainovEntries(t)
		dir := mainovModule(t)
		writeFiles(t, dir, map[string]string{"custom.go": strings.Replace(custom, "customlock", "other", 1)})
		t.Setenv("GOFLAGS", "-tags=other") // the caller's; the command line's -tags other2 replaces it
		p := compat.Scope{Tags: "other2", Pkgs: []string{"."}}.Prepare(goCmd, dir, "", t.TempDir())
		if p.MainOverlay == nil || mainSkipped(p) != nil {
			t.Errorf("with the Scope's tags the file is not of the build: %+v", p)
		}
		if p := (compat.Scope{Tags: "other", Pkgs: []string{"."}}).Prepare(goCmd, dir, "", t.TempDir()); p.MainOverlay != nil {
			t.Errorf("with the Scope's tags the file is of the build: %+v", p)
		}
	})
	t.Run("any-version guard", func(t *testing.T) {
		addMainovEntries(t)
		dir := mainovModule(t)
		writeFiles(t, dir, map[string]string{"sub/zz_custom.go": "//go:build customlock\n\npackage sub\n"})
		for i := range compat.Modules {
			if m := &compat.Modules[i]; m.Path == mainovPath {
				*m = compat.Module{Path: mainovPath, AnyVersion: true, Guard: compat.NoWasip1Files("sub", "size.go", "size_unix.go", "size_linux.go"),
					Add: []string{"sub/size_wasip1.go"}, Kind: "stub", Note: "test entry"}
			}
		}
		if p := compat.Prepare(goCmd, dir, "", t.TempDir()); p.MainOverlay == nil || mainSkipped(p) != nil {
			t.Fatalf("no tags: %+v", p)
		}
		p := compat.Scope{Tags: "customlock"}.Prepare(goCmd, dir, "", t.TempDir())
		if s := mainSkipped(p); p.MainOverlay != nil || s == nil || !strings.Contains(s.Note, "guard: upstream sub/zz_custom.go builds for wasip1") {
			t.Errorf("-tags customlock: %+v", p)
		}
	})
}

// go test compiles a package's files and its internal test files together, so
// an internal test file that builds for wasip1 and declares what the overlay
// file declares fails the build with the overlay and not without it; the
// check reads those files too, and a test overlay file reads the non-test
// files of its package. An external test file (package <pkg>_test) is another
// package, and a test file the go command leaves out is nothing.
func TestMainOverlayTestFileCollisions(t *testing.T) {
	// the wasip1 test shim the package needs to compile its tests without the
	// overlay: lockProbe, linuxPage and the tests' linuxOnly, all Linux files upstream
	const shim = "//go:build wasip1\n\npackage mainov\n\nfunc lockProbe() int { return 2 }\n\nconst linuxOnly = 2\n\nfunc linuxPage() int { return 4096 }\n"
	cases := []struct {
		name string
		mut  func(t *testing.T, dir string, e *compat.Module, more *[]compat.Module)
		want string // "" = the overlay applies
	}{
		{name: "control: no test file", mut: func(*testing.T, string, *compat.Module, *[]compat.Module) {}},
		{name: "control: an external test file", mut: func(t *testing.T, dir string, _ *compat.Module, _ *[]compat.Module) {
			writeFiles(t, dir, map[string]string{"shim_test.go": strings.Replace(shim, "package mainov\n", "package mainov_test\n", 1)})
		}},
		{name: "control: a test file the go command leaves out", mut: func(t *testing.T, dir string, _ *compat.Module, _ *[]compat.Module) {
			writeFiles(t, dir, map[string]string{"shim_test.go": "//go:build linux\n\npackage mainov\n\nfunc newLock() int { return 1 }\n"})
		}},
		{name: "internal test file declaring what the overlay adds", want: "add lock_wasip1.go: upstream shim_test.go builds for wasip1 and declares lockProbe", mut: func(t *testing.T, dir string, _ *compat.Module, _ *[]compat.Module) {
			writeFiles(t, dir, map[string]string{"shim_test.go": shim})
		}},
		{name: "test overlay file declaring what a non-test file declares", want: "add zz_test.go: upstream lock.go builds for wasip1 and declares Lock", mut: func(t *testing.T, dir string, e *compat.Module, _ *[]compat.Module) {
			compat.WithOverlayFiles(t, fstest.MapFS{"_overlay/" + mainovPath + "@v1.0.0/zz_test.go": {Data: []byte("package mainov\n\nimport \"testing\"\n\nfunc TestZZ(t *testing.T) {}\n\nfunc Lock() int { return 1 }\n")}})
			e.Add = append([]string{"zz_test.go"}, e.Add...)
			writeFiles(t, dir, map[string]string{"shim_test.go": shim}) // so that the tests compile without compat
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			i, _ := addMainovEntries(t)
			more := []compat.Module{}
			dir := mainovModule(t)
			c.mut(t, dir, &compat.Modules[i], &more)
			compat.Modules = append(compat.Modules, more...)
			plain, plainErr := goTestCompile(t, dir, []string{"-tags="}, ".")
			p := compat.Prepare(goCmd, dir, "", t.TempDir())
			if c.want == "" {
				if p.MainOverlay == nil || mainSkipped(p) != nil || p.Note != "" {
					t.Fatalf("the overlay does not apply: %+v", p)
				}
				if c.name == "control: no test file" { // the module needs the overlay: it fails without it
					return
				}
				// the tests compile with the overlay as without it
				if out, err := goTestCompile(t, dir, p.Flags(), "."); err != nil {
					t.Errorf("the tests do not compile with the overlay: %v\n%s", err, out)
				}
				return
			}
			if s := mainSkipped(p); p.MainOverlay != nil || p.Flags() != nil || p.Note != "" || s == nil || !strings.Contains(s.Note, c.want) {
				t.Fatalf("Prepare: %+v, want a refusal with %q", p, c.want)
			}
			if plainErr != nil {
				t.Fatalf("the premise: the tests do not compile without compat:\n%s", plain)
			}
			if got, err := goTestCompile(t, dir, p.Flags(), "."); err != nil || string(got) != string(plain) {
				t.Errorf("with p.Flags() the tests' compile differs from the plain one's: %v\n%s", err, got)
			}
		})
	}
}

// needpProxy serves, next to pinProxy's modules, example.com/needp at v1.0.0:
// its unix package has a Linux file only, and the test entry for it adds a
// wasip1 file that imports example.com/pinned/unix (as mmap-go's overlay
// imports golang.org/x/sys/unix, which upstream's mmap_wasm.go does not). It
// returns a module (a new directory) that requires both and uses needp's
// unix.Need, which only the overlay defines.
func needpProxy(t *testing.T) string {
	t.Helper()
	pinProxy(t)
	v := filepath.Join(filepath.FromSlash(strings.TrimPrefix(os.Getenv("GOPROXY"), "file://")), "example.com", "needp", "@v")
	os.MkdirAll(v, 0o755)
	mod := "module example.com/needp\n\ngo 1.24\n"
	const linux = "package unix\n\nconst Linux = \"needp\"\n"
	zipModule(t, filepath.Join(v, "v1.0.0.zip"), "example.com/needp@v1.0.0", map[string]string{"go.mod": mod, "unix/unix_linux.go": linux})
	writeFiles(t, v, map[string]string{"v1.0.0.mod": mod, "v1.0.0.info": `{"Version":"v1.0.0"}`, "list": "v1.0.0\n"})
	compat.WithOverlayFiles(t, fstest.MapFS{
		"_overlay/example.com/needp@v1.0.0/unix/needp_wasip1.go": {Data: []byte("//go:build wasip1\n\npackage unix\n\nimport \"" + pinPath + "/unix\"\n\nconst Need = unix.Marker\n")},
	})
	compat.Modules = append(compat.Modules, compat.Module{
		Path: "example.com/needp", Version: "v1.0.0",
		Add:  []string{"unix/needp_wasip1.go"},
		Pin:  map[string]string{"unix/unix_linux.go": sum256([]byte(linux))},
		Kind: "route", Note: "test entry", Census: []string{"example/needp"},
	})
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"go.mod":  "module needprobe\n\ngo 1.24\n\nrequire (\n\texample.com/needp v1.0.0\n\t" + pinPath + " v1.0.0\n)\n",
		"main.go": "package main\n\nimport \"example.com/needp/unix\"\n\nvar N = unix.Need\n\nfunc main() { println(N) }\n",
	})
	for _, cmd := range []string{"tidy"} {
		if out, err := goTry(dir, nil, "mod", cmd); err != nil {
			t.Fatalf("go mod %s: %v\n%s", cmd, err, out)
		}
	}
	// tidy drops the require on pinned (nothing imports it upstream): the
	// build list has it back, untidied, as the tests' replaces, overlays and
	// vendor trees address it by version
	b, _ := os.ReadFile(filepath.Join(dir, "go.mod"))
	if !strings.Contains(string(b), pinPath) {
		writeFiles(t, dir, map[string]string{"go.mod": strings.Replace(string(b), "example.com/needp v1.0.0", "example.com/needp v1.0.0\n\nrequire "+pinPath+" v1.0.0", 1)})
	}
	return dir
}

// An overlay that imports a package of a module compat has an entry for is
// applied only with that module's overlay: with pinned replaced by a
// directory, at a version without an entry, or absent from the vendor tree,
// needp's overlay is not applied either (the import would compile
// pinned/unix without the overlay it was written against, and fail a build
// that works without compat), Skipped says why, and strict Resolve is an
// error.
func TestOverlayImportsNeedTheirOverlay(t *testing.T) {
	t.Run("the premise: it builds only with the overlays", func(t *testing.T) {
		if out, err := wasip1(needpProxy(t), nil, "."); err == nil {
			t.Fatalf("builds without the overlays:\n%s", out)
		}
	})
	t.Run("both applied", func(t *testing.T) {
		dir := needpProxy(t)
		p := compat.Prepare(goCmd, dir, "", t.TempDir())
		if p.Note != "" || len(p.Applied) != 2 || len(p.Skipped) != 0 || len(p.Warn) != 0 {
			t.Fatalf("Prepare: %+v", p)
		}
		if out, err := wasip1(dir, p.Flags(), "."); err != nil {
			t.Errorf("does not build with the overlays: %v\n%s", err, out)
		}
		if found, err := compat.Resolve(goCmd, dir, ""); err != nil || len(found) != 2 {
			t.Errorf("Resolve: %v, %d found", err, len(found))
		}
	})
	t.Run("pinned replaced by a directory", func(t *testing.T) {
		dir := needpProxy(t)
		writeFiles(t, dir, map[string]string{
			"go.mod":            "module needprobe\n\ngo 1.24\n\nrequire (\n\texample.com/needp v1.0.0\n\t" + pinPath + " v1.0.0\n)\n\nreplace " + pinPath + " => ./fork\n",
			"fork/go.mod":       "module " + pinPath + "\n\ngo 1.24\n",
			"fork/unix/none.go": "//go:build linux\n\npackage unix\n\nconst Marker = \"fork\"\n",
		})
		p := compat.Prepare(goCmd, dir, "", t.TempDir())
		if p.MainOverlay != nil || p.Flags() != nil || p.Note != "" || len(p.Applied) != 0 || len(p.Skipped) != 2 {
			t.Fatalf("Prepare: %+v", p)
		}
		var needp *compat.Skipped
		for i := range p.Skipped {
			if p.Skipped[i].Path == "example.com/needp" {
				needp = &p.Skipped[i]
			}
		}
		if needp == nil || needp.Version != "v1.0.0" || !strings.Contains(needp.Note, "its overlay imports "+pinPath+" ("+pinPath+"@"+pinEntry+" is replaced by ./fork in the build list: the replacement is a directory") {
			t.Fatalf("Skipped %+v", p.Skipped)
		}
		if msg := p.Explain("example.com/needp/unix"); !strings.Contains(msg, "the overlay for example.com/needp does not apply") || !strings.Contains(msg, "imports "+pinPath) {
			t.Errorf("Explain: %q", msg)
		}
		if got, err := wasip1(dir, p.Flags(), "."); err == nil {
			t.Errorf("builds without the overlays:\n%s", got)
		}
		if _, err := compat.Resolve(goCmd, dir, ""); err == nil || !strings.Contains(err.Error(), "the overlay for example.com/needp@v1.0.0 imports "+pinPath) {
			t.Errorf("Resolve: %v, want the imports error", err)
		}
	})
	t.Run("pinned at a version without an entry", func(t *testing.T) {
		dir := needpProxy(t)
		b, _ := os.ReadFile(filepath.Join(dir, "go.mod"))
		writeFiles(t, dir, map[string]string{"go.mod": strings.Replace(string(b), pinPath+" v1.0.0", pinPath+" "+pinOther, 1)})
		p := compat.Prepare(goCmd, dir, "", t.TempDir())
		if len(p.Applied) != 0 || len(p.Skipped) != 2 {
			t.Fatalf("Prepare: %+v", p)
		}
		for _, s := range p.Skipped {
			if s.Path == "example.com/needp" && !strings.Contains(s.Note, "("+pinPath+" at "+pinOther+", which has no entry; supported: "+pinEntry+")") {
				t.Errorf("Skipped %+v", p.Skipped)
			}
		}
	})
	t.Run("pinned not in the vendor tree", func(t *testing.T) {
		dir := needpProxy(t)
		for _, cmd := range []string{"vendor"} {
			if out, err := goTry(dir, nil, "mod", cmd); err != nil {
				t.Fatalf("go mod %s: %v\n%s", cmd, err, out)
			}
		}
		t.Setenv("GOFLAGS", "")
		if _, err := os.Stat(filepath.Join(dir, "vendor", filepath.FromSlash(pinPath))); err == nil {
			t.Fatal("the premise: go mod vendor vendored pinned, which nothing imports upstream")
		}
		p := compat.Prepare(goCmd, dir, "", t.TempDir())
		if len(p.Applied) != 0 || p.Build.Modfile != "" || len(p.Skipped) != 2 {
			t.Fatalf("Prepare: %+v", p)
		}
		for _, s := range p.Skipped {
			if s.Path == "example.com/needp" && !strings.Contains(s.Note, "imports "+pinPath+" ("+pinPath+"@"+pinEntry+" not vendored: the vendor tree has no directory") {
				t.Errorf("Skipped %+v", p.Skipped)
			}
		}
		if got, err := wasip1(dir, p.Flags(), "."); err == nil {
			t.Errorf("builds without the overlay:\n%s", got)
		}
	})
	t.Run("a go.work that replaces pinned is not set aside", func(t *testing.T) {
		dir := needpProxy(t)
		root := filepath.Dir(dir)
		writeFiles(t, root, map[string]string{
			"go.work":       "go 1.24\n\nuse ./" + filepath.Base(dir) + "\n\nreplace " + pinPath + " => ./pfork\n",
			"pfork/go.mod":  "module " + pinPath + "\n\ngo 1.24\n",
			"pfork/none.go": "//go:build linux\n\npackage unix\n\nconst Marker = \"fork\"\n",
		})
		t.Setenv("GOWORK", "")
		t.Setenv("GOFLAGS", "")
		p := compat.Prepare(goCmd, dir, "", t.TempDir())
		if len(p.Applied) != 0 || p.Flags() != nil || p.Env() != nil || p.Workspace != "" || !strings.Contains(p.Note, "not set aside with GOWORK=off: "+pinPath+" would be "+pinPath+"@"+pinEntry+" instead of directory ") || !strings.Contains(p.Note, "(an overlay file imports it)") {
			t.Fatalf("Prepare: %+v", p)
		}
		if !hasWarn(p, "WARNING: overlays not applied: workspace mode (") {
			t.Errorf("Warn %q", p.Warn)
		}
		// without needp in the build nothing imports pinned: set aside again
		b, _ := os.ReadFile(filepath.Join(dir, "go.mod"))
		writeFiles(t, dir, map[string]string{
			"go.mod":  strings.Replace(strings.Replace(string(b), "\texample.com/needp v1.0.0\n", "", 1), pinPath+" v1.0.0", pinPath+" "+pinOther, 1),
			"main.go": "package main\n\nfunc main() {}\n",
		})
		if out, err := goTry(dir, nil, "mod", "tidy"); err != nil {
			t.Fatalf("go mod tidy: %v\n%s", err, out)
		}
		// nothing applies (needprobe has no entry): the go.work is set aside
		// all the same (Workspace, no refusal), with no go-command flags or
		// env of its own (Flags and Env are nil without an applied overlay)
		if p := compat.Prepare(goCmd, dir, "", t.TempDir()); p.Note != "" || p.Workspace == "" || p.Env() != nil || p.Flags() != nil {
			t.Errorf("without needp the go.work is set aside: %+v", p)
		}
	})
	t.Run("mmap-go as the module under test, x/sys replaced by a directory", func(t *testing.T) {
		if testing.Short() {
			t.Skip("copies mmap-go")
		}
		src := cachedModule(t, "github.com/blevesearch/mmap-go", "v1.2.0")
		b, err := os.ReadFile(filepath.Join(src, "go.mod"))
		if err != nil {
			t.Fatal(err)
		}
		xv := xsysVersionFor(t, src, b)
		cachedModule(t, "golang.org/x/sys", xv)
		root := t.TempDir()
		dir := filepath.Join(root, "mmap")
		copyDir(t, src, dir)
		writeFiles(t, root, map[string]string{
			"xsys_fork/go.mod":       "module golang.org/x/sys\n\ngo 1.24\n",
			"xsys_fork/unix/u.go":    "//go:build wasip1\n\npackage unix\n",
			"xsys_fork/unix/none.go": "//go:build linux\n\npackage unix\n\nconst X = 1\n",
		})
		f, err := os.OpenFile(filepath.Join(dir, "go.mod"), os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		f.WriteString("\nreplace golang.org/x/sys => ../xsys_fork\n")
		f.Close()
		t.Setenv("GOWORK", "off")
		t.Setenv("GOFLAGS", "")
		if out, err := wasip1(dir, nil, "."); err != nil {
			t.Skipf("mmap-go does not build for wasip1 without the overlay here:\n%s", out)
		}
		p := compat.Prepare(goCmd, dir, "", t.TempDir())
		// The note format is the one the sibling "pinned replaced by a
		// directory" subtest asserts ("its overlay imports X (<why>), whose
		// overlay is not applied in this build"); this subtest never ran on
		// origin/main (it skipped on the empty version), so the literal here
		// had drifted to an older format.
		if s := mainSkipped(p); p.MainOverlay != nil || p.Flags() != nil || p.Note != "" || s == nil || !strings.Contains(s.Note, "its overlay imports golang.org/x/sys (golang.org/x/sys@"+xv+" is replaced by ../xsys_fork in the build list: the replacement is a directory") {
			t.Fatalf("Prepare: %+v", p)
		}
		if got, err := wasip1(dir, p.Flags(), "."); err != nil {
			t.Errorf("the build that worked without compat fails with it: %v\n%s", err, got)
		}
	})
}

// requireVersion returns the version of path as required by the go.mod
// contents in gomod: a one-line "require path vX" or a "path vX" line inside
// a require ( ... ) block, ignoring a trailing // comment. It returns ""
// when gomod does not require path, and the whole path must match, so a
// longer path or a replace, exclude or retract line is not a match.
func requireVersion(gomod []byte, path string) string {
	block := ""
	for _, l := range strings.Split(string(gomod), "\n") {
		if i := strings.Index(l, "//"); i >= 0 {
			l = l[:i] // a trailing comment carries no require
		}
		f := strings.Fields(l)
		switch {
		case len(f) == 2 && f[1] == "(":
			block = f[0] // require (, exclude (, replace (, retract (
		case len(f) == 1 && f[0] == ")":
			block = ""
		case block == "require" && len(f) == 2 && f[0] == path:
			return f[1]
		case block == "" && len(f) == 3 && f[0] == "require" && f[1] == path:
			return f[2]
		}
	}
	return ""
}

// xsysVersionFor is the mmap-go subtest's resolution of the x/sys version it
// pins, from the go.mod contents of the cached module at src. A pinned
// fixture whose go.mod does not require golang.org/x/sys is broken, and
// failing is the point: the old fall-through handed "" to cachedModule,
// which skipped the subtest ("golang.org/x/sys@ is not in the module
// cache") and the check it exists for never ran.
func xsysVersionFor(t testing.TB, src string, gomod []byte) string {
	t.Helper()
	if v := requireVersion(gomod, "golang.org/x/sys"); v != "" {
		return v
	}
	t.Fatalf("go.mod of %s lists no golang.org/x/sys require line: broken fixture, not a module-cache miss", src)
	return ""
}

// recordTB is a testing.TB whose Fatalf records the message instead of
// failing: a test cannot un-fail a *testing.T, so this is the way a test
// asserts that a helper fails, short of a subprocess.
type recordTB struct {
	testing.TB // the other TB methods, on the wrapping test

	// fatal is the last Fatalf message, "" while none happened.
	fatal string
}

var _ testing.TB = (*recordTB)(nil)

func (tb *recordTB) Fatalf(format string, args ...any) {
	tb.fatal = fmt.Sprintf(format, args...)
}

// TestRequireVersion rows one go.mod form each: the block and one-line
// require forms, with and without a trailing // indirect, runs of spaces and
// tabs between the fields, and the shapes that are no require of the path at
// all (a longer path, replace, exclude, retract, absent). Each row compares
// the whole returned version.
func TestRequireVersion(t *testing.T) {
	for _, tc := range []struct {
		name  string
		gomod string
		want  string
	}{
		{"empty", "", ""},
		{"only a newline", "\n", ""},
		{"an empty require block", "module m\n\nrequire (\n)\n", ""},
		{"a block line", "module m\n\nrequire (\n\tgolang.org/x/sys v0.1.0\n)\n", "v0.1.0"},
		{"a one-line require", "module m\n\nrequire golang.org/x/sys v0.1.0\n", "v0.1.0"},
		{"a block line with indirect", "module m\n\nrequire (\n\tgolang.org/x/sys v0.1.0 // indirect\n)\n", "v0.1.0"},
		{"a one-line require with indirect", "module m\n\nrequire golang.org/x/sys v0.1.0 // indirect\n", "v0.1.0"},
		{"runs of spaces and tabs between fields", "module m\n\nrequire\t golang.org/x/sys\t  v0.1.0\n", "v0.1.0"},
		{"a longer path is not the path", "module m\n\nrequire golang.org/x/sysx v1.0.0\n\nrequire (\n\tgolang.org/x/sysx v1.1.0\n)\n", ""},
		{"a replace line is not a require", "module m\n\nreplace golang.org/x/sys => ../x\n", ""},
		{"a replace block is not a require", "module m\n\nreplace (\n\tgolang.org/x/sys => ../x\n)\n\nrequire golang.org/x/sys v0.1.0\n", "v0.1.0"},
		{"an exclude line is not a require", "module m\n\nexclude golang.org/x/sys v0.0.1\n\nrequire golang.org/x/sys v0.1.0\n", "v0.1.0"},
		{"an exclude block is not a require", "module m\n\nexclude (\n\tgolang.org/x/sys v0.0.1\n)\n\nrequire golang.org/x/sys v0.1.0\n", "v0.1.0"},
		{"a retract block is not a require", "module m\n\nretract (\n\tv0.0.1\n)\n\nrequire golang.org/x/sys v0.1.0\n", "v0.1.0"},
		{"path absent", "module m\n\ngo 1.13\n", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := requireVersion([]byte(tc.gomod), "golang.org/x/sys"); got != tc.want {
				t.Fatalf("requireVersion: %q, want %q", got, tc.want)
			}
		})
	}
}

// TestXsysVersionForFailsOnAMissingRequire pins the guard of the mmap-go
// subtest: a pinned go.mod without the x/sys require line fails the test
// instead of falling through to the cache-miss skip. Under the fall-through
// mutant (the Fatalf dropped) nothing is recorded and the middle Fatalf
// below fires.
func TestXsysVersionForFailsOnAMissingRequire(t *testing.T) {
	tb := &recordTB{TB: t}
	if v := xsysVersionFor(tb, "src", []byte("module m\n\nrequire golang.org/x/sys v0.1.0\n")); v != "v0.1.0" || tb.fatal != "" {
		t.Fatalf("on a go.mod with the require: %q, fatal %q", v, tb.fatal)
	}
	xsysVersionFor(tb, "/modcache/github.com/blevesearch/mmap-go@v1.2.0", []byte("module github.com/blevesearch/mmap-go\n\ngo 1.13\n"))
	if tb.fatal == "" {
		t.Fatalf("xsysVersionFor did not fail a go.mod that lists no golang.org/x/sys require line")
	}
	if !strings.Contains(tb.fatal, "no golang.org/x/sys require line") {
		t.Errorf("the failure names the missing require: %q", tb.fatal)
	}
}

// A vendored module under test whose overlay imports one of its own packages
// is overlaid: the module's own entry is applied in the same build, so the
// self-import is always met (mainVendor adds the entry to found before it
// checks the entry's imports). bbolt v1.5.0's bolt_wasip1.go imports
// go.etcd.io/bbolt/errors and go.etcd.io/bbolt/internal/common, both of which
// knownModule maps to bbolt itself; on the head before this fix the vendored
// build was refused where origin/main's built.
func TestMainOverlayVendorSelfImport(t *testing.T) {
	addMainovEntries(t)
	compat.WithOverlayFiles(t, fstest.MapFS{
		"_overlay/" + mainovPath + "@v1.0.0/self/use_wasip1.go": {Data: []byte("//go:build wasip1\n\npackage self\n\nimport _ \"example.com/mainov/sub\"\n")},
	})
	for i := range compat.Modules {
		if m := &compat.Modules[i]; m.Path == mainovPath && m.Version == "v1.0.0" {
			m.Add = append(m.Add, "self/use_wasip1.go")
		}
	}
	root := t.TempDir()
	dir := filepath.Join(root, "m")
	writeFiles(t, dir, mainovSources())
	writeFiles(t, dir, map[string]string{"self/self.go": "package self\n"})
	addLocalDep(t, root, dir)
	goRun(t, dir, "mod", "vendor")
	if _, err := os.Stat(filepath.Join(dir, "vendor", "modules.txt")); err != nil {
		t.Fatalf("go mod vendor wrote no vendor tree: %v", err)
	}
	p := compat.Prepare(goCmd, dir, "", t.TempDir())
	if p.MainOverlay == nil || mainSkipped(p) != nil || p.Note != "" {
		t.Fatalf("a vendored module whose overlay imports its own package: %+v", p)
	}
	if files := compat.FormatOverlayFiles(p.MainOverlay.Files); !strings.Contains(files, "add self/use_wasip1.go") {
		t.Errorf("overlay files %q", files)
	}
	if out, err := wasip1(dir, p.Flags(), "./..."); err != nil {
		t.Errorf("does not build with the overlay: %v\n%s", err, out)
	}
}

// An internal test file that cannot be parsed fails the check closed: it is
// read as an internal test file (internalTest returns true on a parse error),
// so its declarations are looked for, and the unparseable file is a failure.
// Read as an external test file instead, it would be ignored and the overlay
// applied to a package go test cannot compile.
func TestMainOverlayUnparseableTestFile(t *testing.T) {
	addMainovEntries(t)
	dir := mainovModule(t)
	writeFiles(t, dir, map[string]string{"bad_test.go": "package\n"})
	p := compat.Prepare(goCmd, dir, "", t.TempDir())
	s := mainSkipped(p)
	if p.MainOverlay != nil || s == nil || !strings.Contains(s.Note, "cannot parse upstream bad_test.go") {
		t.Fatalf("an unparseable internal test file: %+v", p)
	}
}

// withoutUnmet is a fixpoint: dropping an entry whose overlay imports a
// module without an overlay leaves another entry without the module its own
// overlay imports, and that one must go too, until none is left. The chain
// a -> b -> c -> (x/sys, absent) drops all three; a single pass would keep a
// and b.
func TestWithoutUnmetFixpoint(t *testing.T) {
	const a, b, c = "example.com/chaina", "example.com/chainb", "example.com/chainc"
	overlay := fstest.MapFS{}
	for _, m := range []struct{ path, imp string }{{a, b}, {b, c}, {c, "golang.org/x/sys"}} {
		overlay["_overlay/"+m.path+"@v1.0.0/x_wasip1.go"] = &fstest.MapFile{Data: []byte("//go:build wasip1\n\npackage x\n\nimport _ \"" + m.imp + "/pkg\"\n")}
	}
	compat.WithOverlayFiles(t, overlay)
	saved := compat.Modules
	t.Cleanup(func() { compat.Modules = saved })
	compat.Modules = append(append([]compat.Module{}, saved...),
		compat.Module{Path: a, Version: "v1.0.0", Add: []string{"x_wasip1.go"}},
		compat.Module{Path: b, Version: "v1.0.0", Add: []string{"x_wasip1.go"}},
		compat.Module{Path: c, Version: "v1.0.0", Add: []string{"x_wasip1.go"}},
	)
	skipped, left, err := compat.WithoutUnmetForTest([]string{a, b, c}, false)
	if err != nil || len(skipped) != 3 || len(left) != 0 {
		t.Fatalf("skipped %d, left %v, err %v; want all three dropped by the fixpoint", len(skipped), left, err)
	}
	for _, s := range skipped {
		if !strings.Contains(s.Note, "whose overlay is not applied in this build") {
			t.Errorf("Skipped %+v", s)
		}
	}
}
