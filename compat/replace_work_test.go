package compat_test

import (
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"go.escoza.com/mangosim/compat"
)

// The fixtures of this file: example.com/pinned at v1.0.0 (which a test
// entry overlays), v1.1.0 (which no entry does) and example.com/fork at
// v1.0.0, served by a file:// proxy with an empty module cache and no
// checksum database. Each version's unix package has a Linux file only, so
// unix.Marker is defined for wasip1 only by the entry's added file.
const (
	pinPath, pinEntry, pinOther = "example.com/pinned", "v1.0.0", "v1.1.0"
	forkPath                    = "example.com/fork"
)

// pinLinux is the upstream unix_linux.go of pinPath at ver (different bytes
// per version, so a pin checked against the wrong version's files fails).
func pinLinux(ver string) string {
	return "package unix\n\nconst Linux = \"" + ver + "\"\n"
}

// pinProxy serves the fixtures and registers, until the test ends, a pinned
// entry for pinPath at pinEntry that adds unix/mangosim_wasip1.go and pins
// unix/unix_linux.go.
func pinProxy(t *testing.T) {
	t.Helper()
	t.Setenv("GOMODCACHE", emptyModCache(t))
	t.Setenv("GOSUMDB", "off")
	t.Setenv("GOFLAGS", "-mod=mod")
	t.Setenv("GOWORK", "")
	proxy := t.TempDir()
	serve := func(path string, vers ...string) {
		v := filepath.Join(proxy, filepath.FromSlash(path), "@v")
		if err := os.MkdirAll(v, 0o755); err != nil {
			t.Fatal(err)
		}
		mod := "module " + path + "\n\ngo 1.24\n"
		for _, ver := range vers {
			zipModule(t, filepath.Join(v, ver+".zip"), path+"@"+ver, map[string]string{"go.mod": mod, "unix/unix_linux.go": pinLinux(ver)})
			writeFiles(t, v, map[string]string{ver + ".mod": mod, ver + ".info": `{"Version":"` + ver + `"}`})
		}
		writeFiles(t, v, map[string]string{"list": strings.Join(vers, "\n") + "\n"})
	}
	serve(pinPath, pinEntry, pinOther)
	serve(forkPath, pinEntry, pinOther)
	t.Setenv("GOPROXY", "file://"+filepath.ToSlash(proxy))
	compat.WithOverlayFiles(t, fstest.MapFS{
		"_overlay/" + pinPath + "@" + pinEntry + "/unix/mangosim_wasip1.go": {Data: []byte("//go:build wasip1\n\npackage unix\n\nconst Marker = \"mangosim\"\n")},
	})
	saved := compat.Modules
	t.Cleanup(func() { compat.Modules = saved })
	sum := sha256.Sum256([]byte(pinLinux(pinEntry)))
	compat.Modules = append(slices.Clone(saved), compat.Module{
		Path: pinPath, Version: pinEntry,
		Add:  []string{"unix/mangosim_wasip1.go"},
		Pin:  map[string]string{"unix/unix_linux.go": hex.EncodeToString(sum[:])},
		Kind: "stub", Note: "test entry", Census: []string{"example/pinned"},
	})
}

// pinModule writes, in a new directory, a module that requires pinPath at
// require, has the replace directive (if not ""), and uses unix.Marker.
func pinModule(t *testing.T, require, replace string) string {
	t.Helper()
	dir := t.TempDir()
	mod := "module pinprobe\n\ngo 1.24\n\nrequire " + pinPath + " " + require + "\n"
	if replace != "" {
		mod += "\nreplace " + replace + "\n"
	}
	writeFiles(t, dir, map[string]string{
		"go.mod":  mod,
		"main.go": "package main\n\nimport \"" + pinPath + "/unix\"\n\nvar M = unix.Marker\n\nfunc main() { println(M) }\n",
	})
	return dir
}

func hasWarn(p compat.Prep, want string) bool {
	return slices.ContainsFunc(p.Warn, func(w string) bool { return strings.Contains(w, want) })
}

// A replace directive that swaps the module for itself at a version with an
// entry gets that entry, in both layouts, on top of the replacement (whose
// pin is checked), and the build uses it: the overlay's own replace names
// the version the build list selects, which outranks the directive. go.mod
// is not touched. This is cosmos-sdk's goleveldb (recensus-1105).
func TestReplacedByEntryVersionApplies(t *testing.T) {
	pinProxy(t)
	dir := pinModule(t, pinOther, pinPath+" => "+pinPath+" "+pinEntry)
	gomod, _ := os.ReadFile(filepath.Join(dir, "go.mod"))
	if out, err := wasip1(dir, nil, "."); err == nil || !strings.Contains(string(out), "build constraints exclude all Go files") {
		t.Fatalf("builds (or fails otherwise) without the overlay: %v\n%s", err, out)
	}
	for name, prep := range map[string]func(string, string, string, string) compat.Prep{"copies": compat.Prepare, "virtual": compat.PrepareGuest} {
		p := prep(goCmd, dir, "", t.TempDir())
		if len(p.Applied) != 1 || p.Applied[0].Path != pinPath || p.Applied[0].Version != pinEntry || p.Note != "" || len(p.Warn) != 0 || p.Env() != nil {
			t.Fatalf("%s: Prepare: %+v", name, p)
		}
		if out, err := wasip1(dir, p.Flags(), "."); err != nil {
			t.Fatalf("%s: does not build with the overlay: %v\n%s", name, err, out)
		}
	}
	if found, err := compat.Resolve(goCmd, dir, ""); err != nil || len(found) != 1 {
		t.Errorf("Resolve: %v, %d found", err, len(found))
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "go.mod")); string(b) != string(gomod) {
		t.Errorf("go.mod changed:\n%s", b)
	}
}

// A replace directive to a version without an entry keeps the entry of the
// version the build list selects from applying (the replacement's source
// is not what it pins), and the Prep warns with the module and both
// versions; so does a fork at the entry's version, and a directory, even
// with an any-version entry, which would match any version.
func TestReplacedWithoutEntryWarns(t *testing.T) {
	for _, c := range []struct {
		name, require, replace, target, why string
		anyVersion                          bool
	}{
		{"other version", pinEntry, pinPath + " => " + pinPath + " " + pinOther, pinPath + "@" + pinOther, "not for the replacement's " + pinOther, false},
		{"fork", pinEntry, pinPath + " => " + forkPath + " " + pinEntry, forkPath + "@" + pinEntry, "another module (a fork)", false},
		{"directory", pinEntry, pinPath + " => ./fork", "./fork", "a directory", false},
		{"directory any-version", pinEntry, pinPath + " => ./fork", "./fork", "a directory", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			pinProxy(t)
			if c.anyVersion {
				addAnyEntryFor(t, pinPath, func(string, compat.Settings) string { return "" })
			}
			dir := pinModule(t, c.require, c.replace)
			writeFiles(t, dir, map[string]string{"fork/go.mod": "module " + pinPath + "\n\ngo 1.24\n", "fork/unix/unix_linux.go": pinLinux("fork")})
			p := compat.Prepare(goCmd, dir, "", t.TempDir())
			if len(p.Applied) != 0 || p.Flags() != nil || len(p.Skipped) != 1 || p.Skipped[0].Target != c.target {
				t.Fatalf("Prepare: %+v", p)
			}
			want := pinPath + "@" + c.require + " is replaced by " + c.target + " in go.mod and its overlay is not applied"
			if len(p.Warn) != 1 || !hasWarn(p, want) || !hasWarn(p, c.why) {
				t.Errorf("Warn %q, want %q and %q", p.Warn, want, c.why)
			}
			if msg := p.Explain(pinPath + "/unix"); !strings.Contains(msg, "is replaced by "+c.target+" in go.mod; overlay not applied") {
				t.Errorf("Explain: %q", msg)
			}
		})
	}
}

// workspace writes go.work (use ./app ./lib ./other) under a new directory:
// app requires pinPath at appVer and imports lib, which uses unix.Marker and
// requires pinPath at pinEntry; other, which app does not import, requires
// pinPath at otherVer. app's go.mod has appExtra appended (the replace of
// lib that GOWORK=off needs). It returns app's directory.
func workspace(t *testing.T, appVer, otherVer, appExtra string) string {
	t.Helper()
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"go.work":       "go 1.24\n\nuse (\n\t./app\n\t./lib\n\t./other\n)\n",
		"other/go.mod":  "module example.com/other\n\ngo 1.24\n\nrequire " + pinPath + " " + otherVer + "\n",
		"other/main.go": "package main\n\nfunc main() {}\n",
		"app/go.mod":    "module example.com/app\n\ngo 1.24\n\nrequire (\n\t" + pinPath + " " + appVer + "\n\texample.com/lib v0.0.0\n)\n" + appExtra,
		"app/main.go":   "package main\n\nimport \"example.com/lib\"\n\nfunc main() { println(lib.M) }\n",
		"lib/go.mod":    "module example.com/lib\n\ngo 1.24\n\nrequire " + pinPath + " " + pinEntry + "\n",
		"lib/lib.go":    "package lib\n\nimport \"" + pinPath + "/unix\"\n\nvar M = unix.Marker\n",
	})
	return filepath.Join(root, "app")
}

const libReplace = "\nreplace example.com/lib => ../lib\n"

// A module in a go.work workspace gets its overlays with GOWORK=off when
// its build list is the same without the workspace (etcd's server/,
// recensus-1105): Prepare applies the entry, Env sets the go.work aside,
// the Prep says so in one line, and the build succeeds, where in workspace
// mode it applied nothing and the build failed. A module that provides no
// package of the build may be at another version (etcd's BurntSushi/toml).
func TestWorkspaceSetAside(t *testing.T) {
	t.Run("same build list", func(t *testing.T) { testWorkspaceSetAside(t, false) })
	t.Run("unused module raised", func(t *testing.T) { testWorkspaceSetAside(t, true) })
}

func testWorkspaceSetAside(t *testing.T, raised bool) {
	pinProxy(t)
	app := workspace(t, pinEntry, pinEntry, libReplace)
	if raised { // the workspace selects fork v1.1.0, app alone v1.0.0; nothing imports it
		writeFiles(t, filepath.Dir(app), map[string]string{"other/go.mod": "module example.com/other\n\ngo 1.24\n\nrequire " + forkPath + " " + pinOther + "\n"})
		b, _ := os.ReadFile(filepath.Join(app, "go.mod"))
		writeFiles(t, app, map[string]string{"go.mod": string(b) + "\nrequire " + forkPath + " " + pinEntry + "\n"})
	}
	t.Setenv("GOWORK", "")  // the go command finds app/../go.work
	t.Setenv("GOFLAGS", "") // -mod=mod is refused in workspace mode
	if out, err := wasip1(app, nil, "."); err == nil || !strings.Contains(string(out), "build constraints exclude all Go files") {
		t.Fatalf("builds (or fails otherwise) without the overlay: %v\n%s", err, out)
	}
	for name, prep := range map[string]func(string, string, string, string) compat.Prep{"copies": compat.Prepare, "virtual": compat.PrepareGuest} {
		p := prep(goCmd, app, "", t.TempDir())
		if len(p.Applied) != 1 || p.Note != "" || p.Workspace != filepath.Join(filepath.Dir(app), "go.work") || !slices.Equal(p.Env(), []string{"GOWORK=off"}) {
			t.Fatalf("%s: Prepare: %+v", name, p)
		}
		if len(p.Warn) != 1 || !hasWarn(p, "go.work set aside (GOWORK=off)") {
			t.Errorf("%s: Warn %q", name, p.Warn)
		}
		if out, err := goTry(app, append([]string{"GOOS=wasip1", "GOARCH=wasm"}, p.Env()...), append(append([]string{"build", "-o", os.DevNull}, p.Flags()...), ".")...); err != nil {
			t.Fatalf("%s: does not build with the overlay: %v\n%s", name, err, out)
		}
		// the guest's runtime defaults are the workspace build's
		if ws, off := defaultGODEBUG(t, app, nil, nil), defaultGODEBUG(t, app, p.Env(), p.Flags()); ws != off {
			t.Errorf("%s: DefaultGODEBUG %q with the go.work, %q with the overlay", name, ws, off)
		}
	}
}

// defaultGODEBUG is go list's DefaultGODEBUG of the package in dir, for
// wasip1, with env and flags.
func defaultGODEBUG(t *testing.T, dir string, env, flags []string) string {
	t.Helper()
	out, err := goTry(dir, append([]string{"GOOS=wasip1", "GOARCH=wasm"}, env...), append(append([]string{"list", "-f", "{{.DefaultGODEBUG}}"}, flags...), ".")...)
	if err != nil {
		t.Fatalf("go list: %v\n%s", err, out)
	}
	return strings.TrimSpace(string(out))
}

// GOWORK=off is refused when the build that the flags are for, and only
// that one, would compile another program without the workspace. Here the
// workspace raises pinPath to pinOther (other requires it) and the app
// alone selects pinEntry, but no package of ./... imports pinPath without
// -tags foo; so the default build may set the go.work aside, and each of
// these may not:
//   - -tags foo (the Scope's, or the user's GOFLAGS'), which imports it;
//   - a package pattern outside ./... that names it;
//   - a workspace module that the app imports but its go.mod does not
//     require, which without the workspace is not in the build list (and
//     -mod=mod would look for it upstream), also under the GOFLAGS' tags;
//   - a go.work godebug line, or a go.work go line above the go.mod's,
//     which change the guest's default GODEBUG settings;
//   - the pattern all, when a workspace module has a package that the app
//     does not import (a library, or a main package whose default GODEBUG
//     is not the app's): all matches it with the go.work only. With app
//     and lib alone in the go.work, and nothing else in lib, all may;
//   - patterns that match other packages in the two modes even when the
//     counts are equal (all with a directory pattern outside app's module,
//     which is an error entry without the go.work), or a directory pattern
//     that matches only without it.
func TestWorkspaceBuildScope(t *testing.T) {
	const raised = pinPath + " would be " + pinPath + "@" + pinEntry + " instead of " + pinPath + "@" + pinOther
	const appLib = "go 1.24\n\nuse (\n\t./app\n\t./lib\n)\n"
	const appLib2 = "go 1.24\n\nuse (\n\t./app\n\t./lib\n\t./lib2\n)\n"
	const appGoMod = "module example.com/app\n\ngo 1.24\n\nrequire (\n\t" + pinPath + " " + pinEntry + "\n\texample.com/lib v0.0.0\n)\n" + libReplace
	all := compat.Scope{Pkgs: []string{"all"}}
	for _, c := range []struct {
		name, goflags, goWork, why string
		noCounts                   bool   // the Note has no package counts
		work                       string // replaces the go.work
		scope                      compat.Scope
		files                      map[string]string // under the workspace root
	}{
		{name: "default build"},
		{name: "all", scope: all, work: appLib},
		{name: "all with a library", scope: all, work: appLib, why: "the patterns would match example.com/lib/extra only with the go.work (", files: map[string]string{
			"lib/extra/e.go": "package extra\n\nvar E = 1\n",
		}},
		{name: "all with a main package", scope: all, work: appLib, why: "the patterns would match example.com/lib/cmd/l only with the go.work (", files: map[string]string{
			// container/list (std, sorted before the module's package) is
			// only with the go.work too: the message must name the module's package.
			"lib/cmd/l/main.go": "package main\n\nimport \"container/list\"\n\nfunc main() { _ = list.New() }\n",
		}},
		// both listings have 4 packages, of different sets: lib2 only with
		// the go.work (app requires it, does not import it), ../lib/... only
		// without it (an error entry: it is outside app's module)
		{name: "same count of other packages", scope: compat.Scope{Pkgs: []string{"all", "../lib/..."}}, work: appLib2, noCounts: true, why: "the patterns would match example.com/lib2 only with the go.work", files: map[string]string{
			"app/go.mod":     appGoMod + "\nrequire example.com/lib2 v0.0.0\n\nreplace example.com/lib2 => ../lib2\n",
			"lib/extra/e.go": "package extra\n\nvar E = 1\n",
			"lib2/go.mod":    "module example.com/lib2\n\ngo 1.24\n",
			"lib2/l.go":      "package lib2\n\nvar L = 1\n",
		}},
		// a directory pattern that matches nothing in the workspace, an
		// error entry without the go.work
		{name: "pattern only without the go.work", scope: compat.Scope{Pkgs: []string{".", "../lib2/..."}}, work: appLib2, why: "the patterns would match ../lib2/... only without it (2 packages instead of 1)", files: map[string]string{
			"lib2/go.mod": "module example.com/lib2\n\ngo 1.24\n",
		}},
		{name: "all with other", scope: all, why: "example.com/other would be nothing (not in the build list) instead of directory "},
		{name: "scope tags", scope: compat.Scope{Tags: "foo"}, why: raised},
		{name: "GOFLAGS tags", goflags: "-tags=foo", why: raised},
		{name: "GOFLAGS -mod=mod", goflags: "-mod=mod"},
		{name: "scope package", scope: compat.Scope{Pkgs: []string{pinPath + "/unix"}}, why: raised},
		{name: "scope packages in ./...", scope: compat.Scope{Pkgs: []string{".", "example.com/lib"}}},
		{name: "unrequired workspace module", goWork: "use ./wsonly\n", why: "example.com/wsonly would be nothing (not in the build list) instead of directory ", files: map[string]string{
			"wsonly/go.mod": "module example.com/wsonly\n\ngo 1.24\n",
			"wsonly/w.go":   "package wsonly\n\nconst W = 1\n",
			"app/w.go":      "package main\n\nimport \"example.com/wsonly\"\n\nvar _ = wsonly.W\n",
		}},
		{name: "GOFLAGS tags and unrequired workspace module", goflags: "-tags=foo", goWork: "use ./wsonly\n", why: "example.com/wsonly would be nothing (not in the build list) instead of directory ", files: map[string]string{
			"wsonly/go.mod": "module example.com/wsonly\n\ngo 1.24\n",
			"wsonly/w.go":   "package wsonly\n\nconst W = 1\n",
			"app/foo.go":    "//go:build foo\n\npackage main\n\nimport \"example.com/wsonly\"\n\nvar _ = wsonly.W\n",
		}},
		{name: "go.work godebug", goWork: "godebug panicnil=1\n", why: `the default GODEBUG of example.com/app would be `},
		{name: "go.work go version", goWork: "go 1.26\n", why: `the default GODEBUG of example.com/app would be `},
	} {
		t.Run(c.name, func(t *testing.T) {
			pinProxy(t)
			app := workspace(t, pinEntry, pinOther, libReplace)
			root := filepath.Dir(app)
			files := map[string]string{
				"lib/go.mod": "module example.com/lib\n\ngo 1.24\n",
				"lib/lib.go": "package lib\n\nvar M = 1\n",
				"app/foo.go": "//go:build foo\n\npackage main\n\nimport \"" + pinPath + "/unix\"\n\nvar _ = unix.Marker\n",
			}
			maps.Copy(files, c.files)
			if c.work != "" {
				files["go.work"] = c.work
			}
			writeFiles(t, root, files)
			if c.goWork != "" {
				b, _ := os.ReadFile(filepath.Join(root, "go.work"))
				w := string(b) + c.goWork
				if strings.HasPrefix(c.goWork, "go ") { // replaces the go line
					w = strings.Replace(string(b), "go 1.24\n", c.goWork, 1)
				}
				writeFiles(t, root, map[string]string{"go.work": w})
			}
			t.Setenv("GOWORK", "")
			t.Setenv("GOFLAGS", c.goflags)
			for name, prep := range map[string]func(string, string, string, string) compat.Prep{"copies": c.scope.Prepare, "virtual": c.scope.PrepareGuest} {
				p := prep(goCmd, app, "", t.TempDir())
				if c.why == "" {
					if len(p.Applied) != 1 || p.Note != "" || !slices.Equal(p.Env(), []string{"GOWORK=off"}) {
						t.Fatalf("%s: not set aside: %+v", name, p)
					}
					continue
				}
				if len(p.Applied) != 0 || p.Flags() != nil || p.Env() != nil || p.Workspace != "" {
					t.Fatalf("%s: set aside: %+v", name, p)
				}
				if !strings.Contains(p.Note, "not set aside with GOWORK=off: "+c.why) || !hasWarn(p, "WARNING: overlays not applied: workspace mode (") {
					t.Errorf("%s: Note %q, Warn %q, want %q", name, p.Note, p.Warn, c.why)
				}
				if c.noCounts && strings.Contains(p.Note, "packages instead of") {
					t.Errorf("%s: Note %q has counts of equal size", name, p.Note)
				}
			}
		})
	}
}

// GOWORK=off is refused, with the overlays not applied and a warning, when
// a module of the build list would come from elsewhere without the
// workspace: a workspace module with no replace in the module's go.mod
// (here an error: the proxy has no example.com/lib), a replace by another
// directory, or a version that the workspace raises (a workspace module that
// the module does not import requires it). The refusal is
// silent when the workspace has no module compat knows.
func TestWorkspaceNotSetAside(t *testing.T) {
	for _, c := range []struct {
		name, appVer, otherVer, extra, why string
		unknown                            bool
	}{
		{"no replace", pinEntry, pinEntry, "", "go list -m (", false},
		{"version raised", pinEntry, pinOther, libReplace, pinPath + " would be " + pinPath + "@" + pinEntry + " instead of " + pinPath + "@" + pinOther, false},
		{"directory differs", pinEntry, pinEntry, "\nreplace example.com/lib => ./lib\n", "example.com/lib would be directory ", false},
		{"unknown modules", pinEntry, pinOther, libReplace, pinPath + " would be ", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			pinProxy(t)
			app := workspace(t, c.appVer, c.otherVer, c.extra)
			writeFiles(t, app, map[string]string{"lib/go.mod": "module example.com/lib\n\ngo 1.24\n", "lib/lib.go": "package lib\n\nvar M = 1\n"})
			if c.unknown {
				saved := compat.Modules
				compat.Modules = nil
				t.Cleanup(func() { compat.Modules = saved })
			}
			p := compat.Prepare(goCmd, app, "", t.TempDir())
			if len(p.Applied) != 0 || p.Flags() != nil || p.Env() != nil || p.Workspace != "" {
				t.Fatalf("Prepare: %+v", p)
			}
			if !strings.Contains(p.Note, "workspace mode (") || !strings.Contains(p.Note, "not set aside with GOWORK=off: "+c.why) {
				t.Errorf("Note %q, want %q", p.Note, c.why)
			}
			if c.unknown != (len(p.Warn) == 0) || !c.unknown && !hasWarn(p, "WARNING: overlays not applied: workspace mode (") {
				t.Errorf("Warn %q (no module compat knows: %v)", p.Warn, c.unknown)
			}
		})
	}
}

// GOWORK=off is refused when it would change the toolchain (a go.work
// toolchain line the module's go.mod does not have): the build lists match,
// so a go command that says another GOVERSION without the workspace stands
// in for the second toolchain a test cannot install.
func TestWorkspaceToolchainDiffers(t *testing.T) {
	pinProxy(t)
	app := workspace(t, pinEntry, pinEntry, libReplace)
	t.Setenv("GOFLAGS", "")
	fake := filepath.Join(t.TempDir(), "go")
	writeFiles(t, filepath.Dir(fake), map[string]string{"go": "#!/bin/sh\nif [ \"$GOWORK\" = off ] && [ \"$1 $2\" = \"env GOVERSION\" ]; then echo go1.99.0; exit 0; fi\nexec " + goCmd + " \"$@\"\n"})
	if err := os.Chmod(fake, 0o755); err != nil {
		t.Fatal(err)
	}
	p := compat.Prepare(fake, app, "", t.TempDir())
	if len(p.Applied) != 0 || p.Env() != nil || !strings.Contains(p.Note, "not set aside with GOWORK=off: the toolchain would be go1.99.0 instead of go1.") || !hasWarn(p, "WARNING: overlays not applied") {
		t.Fatalf("Prepare: %+v", p)
	}
}

// A vendor tree holds a replaced module's replacement under the module's
// path, and vendor/modules.txt names both: the same rule applies as with
// a modfile (the entry of the replacement's version, on its vendored
// bytes; a warning for a version without one).
func TestVendorReplaced(t *testing.T) {
	for _, c := range []struct {
		name, require, to string
		applies           bool
	}{
		{"entry version", pinOther, pinEntry, true},
		{"other version", pinEntry, pinOther, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			pinProxy(t)
			dir := pinModule(t, c.require, pinPath+" => "+pinPath+" "+c.to)
			for _, cmd := range []string{"tidy", "vendor"} {
				if out, err := goTry(dir, nil, "mod", cmd); err != nil {
					t.Fatalf("go mod %s: %v\n%s", cmd, err, out)
				}
			}
			t.Setenv("GOFLAGS", "")
			p := compat.Prepare(goCmd, dir, "", t.TempDir())
			if c.applies != (len(p.Applied) == 1) || c.applies == (len(p.Warn) == 1) || p.Build.Modfile != "" {
				t.Fatalf("Prepare: %+v", p)
			}
			if !c.applies && !hasWarn(p, pinPath+"@"+c.require+" is replaced by "+pinPath+"@"+c.to) {
				t.Errorf("Warn %q", p.Warn)
			}
			out, err := wasip1(dir, p.Flags(), ".")
			if c.applies != (err == nil) {
				t.Fatalf("build with the overlay (applied: %v): %v\n%s", c.applies, err, out)
			}
		})
	}
}

// WorkspaceFiles lists the go.work, go.work.sum (when present), and each used
// module's go.mod and go.sum (when present), sorted and absolute; nil outside
// workspace mode; and fails closed when go.work cannot be loaded.
func TestWorkspaceFiles(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"go.work":      "go 1.24\n\nuse (\n\t./b\n\t./a\n)\n",
		"a/go.mod":     "module example.com/a\n\ngo 1.24\n",
		"a/sub/sub.go": "package sub\n",
		"b/go.mod":     "module example.com/b\n\ngo 1.24\n",
	})
	aDir := filepath.Join(root, "a")
	aSub := filepath.Join(aDir, "sub")
	bDir := filepath.Join(root, "b")

	// Outside workspace mode (GOWORK=off): nil, nil.
	t.Setenv("GOWORK", "off")
	t.Setenv("GOFLAGS", "-mod=mod")
	got, err := compat.WorkspaceFiles(goCmd, aDir)
	if err != nil || got != nil {
		t.Fatalf("GOWORK=off: got %v, %v; want nil, nil", got, err)
	}

	// Workspace active, even with GOFLAGS=-mod=mod (which workspace mode refuses):
	// returns sorted absolute paths from both module root and subdir.
	t.Setenv("GOWORK", "")
	want := []string{
		filepath.Join(aDir, "go.mod"),
		filepath.Join(bDir, "go.mod"),
		filepath.Join(root, "go.work"),
	}
	slices.Sort(want)
	for _, dir := range []string{aDir, aSub} {
		got, err := compat.WorkspaceFiles(goCmd, dir)
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("WorkspaceFiles(%s) = %v, %v; want %v", dir, got, err, want)
		}
	}

	// go.work.sum and a module's go.sum are included once present.
	writeFiles(t, root, map[string]string{
		"go.work.sum": "example.com/x v0.0.0 h1:abc=\n",
		"b/go.sum":    "example.com/y v0.0.0 h1:def=\n",
	})
	wantWithSum := append(slices.Clone(want), filepath.Join(bDir, "go.sum"), filepath.Join(root, "go.work.sum"))
	slices.Sort(wantWithSum)
	if got, err := compat.WorkspaceFiles(goCmd, aDir); err != nil || !slices.Equal(got, wantWithSum) {
		t.Errorf("with sums: got %v, %v; want %v", got, err, wantWithSum)
	}

	// go env -w GOFLAGS=-mod=mod (GOENV file with GOFLAGS unset in env):
	// WorkspaceFiles still succeeds because it passes GOFLAGS=-mod=readonly.
	goenv := filepath.Join(t.TempDir(), "go.env")
	if err := os.WriteFile(goenv, []byte("GOFLAGS=-mod=mod\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOENV", goenv)
	t.Setenv("GOFLAGS", "")
	os.Unsetenv("GOFLAGS")
	if got, err := compat.WorkspaceFiles(goCmd, aDir); err != nil || !slices.Equal(got, wantWithSum) {
		t.Errorf("with GOENV GOFLAGS=-mod=mod: got %v, %v; want %v", got, err, wantWithSum)
	}

	// Malformed go.work fails closed.
	bad := t.TempDir()
	writeFiles(t, bad, map[string]string{
		"go.work":  "go 1.24\n\nuse (\n",
		"a/go.mod": "module example.com/a\n\ngo 1.24\n",
	})
	if got, err := compat.WorkspaceFiles(goCmd, filepath.Join(bad, "a")); err == nil {
		t.Errorf("malformed go.work: got %v, nil; want error", got)
	}
}

// CheckWorkspace returns "" outside workspace mode and when workOff agrees,
// returns Prepare's refusal note when workOff disagrees, and fails closed when
// the go command cannot run.
func TestCheckWorkspace(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"go.work":  "go 1.24\n\nuse (\n\t./a\n\t./b\n)\n",
		"a/go.mod": "module example.com/a\n\ngo 1.24\n",
		"a/a.go":   "package a\n",
		"b/go.mod": "module example.com/b\n\ngo 1.24\n",
		"b/b.go":   "package b\n",
	})
	aDir := filepath.Join(root, "a")
	bDir := filepath.Join(root, "b")
	sc := compat.Scope{Pkgs: []string{"./..."}}

	// Outside workspace mode: "".
	t.Setenv("GOWORK", "off")
	t.Setenv("GOFLAGS", "")
	if note := sc.CheckWorkspace(goCmd, aDir, ""); note != "" {
		t.Errorf("GOWORK=off: CheckWorkspace = %q, want empty", note)
	}

	// Workspace mode where a does not import b: agrees ("").
	t.Setenv("GOWORK", "")
	if note := sc.CheckWorkspace(goCmd, aDir, ""); note != "" {
		t.Errorf("agreeing workspace: CheckWorkspace = %q, want empty", note)
	}

	// Adding an import of b makes CheckWorkspace refuse with Prepare's exact Note.
	writeFiles(t, root, map[string]string{
		"a/use.go": "package a\n\nimport _ \"example.com/b\"\n",
	})
	note := sc.CheckWorkspace(goCmd, aDir, "")
	p := sc.Prepare(goCmd, aDir, "", t.TempDir())
	if note == "" || note != p.Note || !strings.Contains(note, "example.com/b would be nothing (not in the build list) instead of directory "+bDir) {
		t.Errorf("refusing workspace: CheckWorkspace = %q, Prepare.Note = %q", note, p.Note)
	}

	// With GOWORK=off and an explicit alt.mod that replaces example.com/b
	// (while a/go.mod does not), CheckWorkspace must still return "" instead of
	// running workOff against "off" and reporting a mismatch.
	writeFiles(t, root, map[string]string{
		"a/alt.mod": "module example.com/a\n\ngo 1.24\n\nrequire example.com/b v0.0.0\n\nreplace example.com/b => ../b\n",
	})
	t.Setenv("GOWORK", "off")
	if note := sc.CheckWorkspace(goCmd, aDir, filepath.Join(aDir, "alt.mod")); note != "" {
		t.Errorf("GOWORK=off with alt.mod: CheckWorkspace = %q, want empty", note)
	}

	// Missing go command fails closed (non-empty note).
	t.Setenv("GOWORK", "")
	if note := sc.CheckWorkspace(filepath.Join(root, "no-such-go"), aDir, ""); note == "" {
		t.Errorf("missing go command: CheckWorkspace returned empty, want error note")
	}
}
