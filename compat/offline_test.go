package compat_test

// The second way of reading a build list, offline. A module cache that holds
// only what a build and its tests fetch has no go.mod for the modules that
// only the module graph names (a `go 1.17+` dependency's graph: the build
// reads none of its requirements that nothing imports, `go list -m all`
// reads all of them), so `go list -m all` fails with the proxy off, and
// resolve reads the build list from the packages the build needs instead.
// Everything here runs with the proxy off after the warm-up, as the machines
// this fixes run.

import (
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"go.escoza.com/mangosim/compat"
)

// The modules of the offline proxy besides golang.org/x/sys. The entry-bearing
// ones (anyver, natonly, wasmonly, testonly, orig) have the shape the anyver
// tests use: a unix/ whose only file is for every GOOS but wasip1 (a
// //go:build !wasip1 file, not a _linux.go one: the premise builds and tests
// natively, and on macOS a linux-only package has no file to build), so the
// guard holds and the overlay adds unix/mangosim_wasip1.go; the probe imports
// them blank, so the native build and the wasip1 build both compile without a
// symbol of them.
// newdep is the premise: an imported go 1.21 dependency whose go.mod requires
// un1, whose go.mod requires un2, and nothing imports either.
const (
	testPath     = "example.com/testonly"
	natPath      = "example.com/natonly"
	wasmPath     = "example.com/wasmonly"
	origPath     = "example.com/orig"
	skipAPath    = "example.com/skipa"
	skipBPath    = "example.com/skipb"
	mainSkipPath = "zzz.example.com/mainskip"
	newdepPath   = "example.com/newdep"
	un1Path      = "example.com/un1"
	un2Path      = "example.com/un2"
	unusedPath   = "example.com/unused"
)

// offmod is one module of the offline proxy: its go.mod and its other files.
type offmod struct {
	gomod string            // the go.mod text
	files map[string]string // the other files, relative to the module root
}

// unixMod is an entry-bearing proxy module: the anyver shape (its go.mod's
// module path is filled in by offlineProxy).
func unixMod() offmod {
	return offmod{
		gomod: "module example.com/x\n\ngo 1.21\n",
		files: map[string]string{"unix/unix_native.go": "//go:build !wasip1\n\npackage unix\n\nconst Native = true\n"},
	}
}

// offlineProxy serves mods from a file:// proxy into a fresh module cache
// seeded with the real golang.org/x/sys at xsvers, builds and tests mod (its
// go.mod and files) the way a user does, and one wasip1 build (which fails:
// the overlays are not applied yet, but it fetches what only wasip1 compiles).
// Then the proxy turns off: the cache holds only what those commands fetched,
// which is the state `go list -m all` cannot read a build list in. It returns
// the module directory and the proxy URL, for a test that compares the two
// ways where both work.
func offlineProxy(t *testing.T, gomod string, files map[string]string, mods map[string]offmod, xsvers []string, drop ...string) (string, string) {
	t.Helper()
	b, err := exec.Command(goCmd, "env", "GOMODCACHE").Output()
	if err != nil {
		t.Fatal(err)
	}
	realmc := strings.TrimSpace(string(b))
	fresh := emptyModCache(t)
	t.Setenv("GOMODCACHE", fresh)
	t.Setenv("GOSUMDB", "off")
	t.Setenv("GOFLAGS", "-mod=mod")
	proxy := t.TempDir()
	paths := make([]string, 0, len(mods))
	for pathAt := range mods {
		path, _, ok := strings.Cut(pathAt, "@")
		if !ok {
			t.Fatalf("bad proxy key %q", pathAt)
		}
		paths = append(paths, path)
	}
	slices.Sort(paths)
	for _, path := range paths {
		vers := []string{}
		for pathAt, m := range mods {
			p, ver, _ := strings.Cut(pathAt, "@")
			if p != path {
				continue
			}
			vers = append(vers, ver)
			v := filepath.Join(proxy, filepath.FromSlash(path), "@v")
			if err := os.MkdirAll(v, 0o755); err != nil {
				t.Fatal(err)
			}
			full := map[string]string{"go.mod": strings.ReplaceAll(m.gomod, "example.com/x", path)}
			for n, body := range m.files {
				full[n] = body
			}
			zipModule(t, filepath.Join(v, ver+".zip"), path+"@"+ver, full)
			writeFiles(t, v, map[string]string{
				ver + ".mod":  full["go.mod"],
				ver + ".info": `{"Version":"` + ver + `","Time":"2026-01-01T00:00:00Z"}`,
			})
		}
		slices.Sort(vers)
		writeFiles(t, filepath.Join(proxy, filepath.FromSlash(path), "@v"), map[string]string{"list": strings.Join(vers, "\n") + "\n"})
	}
	for _, ver := range xsvers {
		src := filepath.Join(realmc, "golang.org", "x", "sys@"+ver)
		if _, err := os.Stat(filepath.Join(src, "unix")); err != nil {
			cacheMiss(t, "golang.org/x/sys@%s is not in the module cache (go mod download golang.org/x/sys@%s)", ver, ver)
		}
		if err := os.MkdirAll(filepath.Join(fresh, "golang.org", "x"), 0o755); err != nil {
			t.Fatal(err)
		}
		if b, err := exec.Command("cp", "-r", src, filepath.Join(fresh, "golang.org", "x")).CombinedOutput(); err != nil {
			t.Fatalf("cp -r %s: %v\n%s", src, err, b)
		}
		dl := filepath.Join(fresh, "cache", "download", "golang.org", "x", "sys", "@v")
		if err := os.MkdirAll(dl, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, e := range []string{"zip", "mod", "info"} {
			b, err := os.ReadFile(filepath.Join(realmc, "cache", "download", "golang.org", "x", "sys", "@v", ver+"."+e))
			if err != nil {
				cacheMiss(t, "golang.org/x/sys@%s has no .%s in the module cache (go mod download golang.org/x/sys@%s)", ver, e, ver)
			}
			if err := os.WriteFile(filepath.Join(dl, ver+"."+e), b, 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"go.mod": gomod})
	writeFiles(t, dir, files)
	t.Setenv("GOPROXY", "file://"+filepath.ToSlash(proxy))
	goRun(t, dir, "build", "./...")
	goRun(t, dir, "test", "./...")
	// and the machine ran wasip1 go commands while it had the network: their
	// import resolution fetches what only wasip1 compiles, completely — a
	// build would abort at the first load error and leave a later module's
	// zip unfetched. The listing is that fetch: it reads the files of every
	// package it resolves, so what the listing sees is what the cache holds.
	goTry(dir, []string{"GOOS=wasip1", "GOARCH=wasm"}, "list", "-deps", "-test", "-e", "./...")
	// the overlaid build's -modfile wrote a complete go.sum, which fetched the
	// go.mod of every module the graph names: drop the ones the premise needs
	// missing, so the cache holds what a build and its tests need and the
	// graph's go.mods stay unread, which is the state this fixes
	mc := os.Getenv("GOMODCACHE")
	for _, path := range drop {
		dropModCacheDir(t, filepath.Join(mc, "cache", "download", filepath.FromSlash(path)))
	}
	t.Setenv("GOPROXY", "off")
	return dir, "file://" + filepath.ToSlash(proxy)
}

// offEntry registers, until the test ends, the any-version entry for one of
// the offline proxy's own modules: its overlay adds unix/mangosim_wasip1.go,
// guarded like golang.org/x/sys's.
func offEntry(t *testing.T, path string) {
	t.Helper()
	addAnyEntryFor(t, path, compat.NoWasip1Files("unix"))
}

// appliedFor is p's applied entry for path, or nil.
func appliedFor(p compat.Prep, path string) *compat.Module {
	for _, m := range p.Applied {
		if m.Path == path {
			return m
		}
	}
	return nil
}

// foundByPath is found as path@version -> directory, for a comparison of the
// two ways (an AnyVersion entry resolves to a fresh copy per call, so the
// maps cannot be compared by pointer).
func foundByPath(found map[*compat.Module]string) map[string]string {
	out := map[string]string{}
	for m, dir := range found {
		out[m.Path+"@"+m.Version] = dir
	}
	return out
}

// The headline case, offline: on a cache that holds only what the build, its
// tests and one wasip1 build fetched, `go list -m all` fails and compat used
// to apply nothing; now the overlay is applied, the note says so, and a test
// that calls unix.Flock builds for wasip1 and runs under the host.
func TestOfflineOverlayApplied(t *testing.T) {
	if testing.Short() {
		t.Skip("builds x/sys for wasip1")
	}
	dir, _ := offlineProxy(t,
		"module offprobe\n\ngo 1.24\n\nrequire (\n\t"+anyPath+" v1.0.0\n\t"+natPath+" v1.0.0\n\t"+testPath+" v1.0.0\n\t"+newdepPath+" v1.0.0\n\tgolang.org/x/sys v0.49.0\n)\n",
		map[string]string{
			"main.go":       "package main\n\nimport (\n\t_ \"" + anyPath + "/unix\"\n\t_ \"" + newdepPath + "\"\n\t_ \"golang.org/x/sys/unix\"\n)\n\nfunc main() {}\n",
			"native_tag.go": "//go:build !wasip1\n\npackage main\n\nimport _ \"" + natPath + "/unix\"\n",
			"ext_test.go":   "package main_test\n\nimport _ \"" + testPath + "/unix\"\n",
			"flock_test.go": "package main\n\nimport (\n\t\"os\"\n\t\"testing\"\n\n\t\"golang.org/x/sys/unix\"\n)\n\nfunc TestFlock(t *testing.T) {\n\tf, err := os.CreateTemp(t.TempDir(), \"flock\")\n\tif err != nil {\n\t\tt.Fatal(err)\n\t}\n\tif err := unix.Flock(int(f.Fd()), unix.LOCK_EX); err != nil {\n\t\tt.Fatalf(\"Flock: %v\", err)\n\t}\n\tif err := unix.Flock(int(f.Fd()), unix.LOCK_UN); err != nil {\n\t\tt.Fatalf(\"Unlock: %v\", err)\n\t}\n\tf.Close()\n}\n",
		},
		map[string]offmod{
			anyPath + "@v1.0.0":    unixMod(),
			testPath + "@v1.0.0":   unixMod(),
			natPath + "@v1.0.0":    unixMod(),
			newdepPath + "@v1.0.0": {gomod: "module example.com/x\n\ngo 1.21\n\nrequire " + un1Path + " v1.0.0\n", files: map[string]string{"m.go": "package newdep\n"}},
			un1Path + "@v1.0.0":    {gomod: "module example.com/x\n\ngo 1.21\n\nrequire " + un2Path + " v1.0.0\n"},
			un2Path + "@v1.0.0":    {gomod: "module example.com/x\n\ngo 1.21\n"},
		},
		[]string{"v0.49.0"},
		"example.com/un1", "example.com/un2")
	offEntry(t, anyPath)
	offEntry(t, natPath)
	offEntry(t, testPath)

	// the premise: the build never fetched the go.mod of a module only
	// newdep's graph names, so `go list -m all` cannot read offline
	if _, err := os.Stat(filepath.Join(os.Getenv("GOMODCACHE"), "cache", "download", "example.com", "un1", "@v", "v1.0.0.mod")); !os.IsNotExist(err) {
		t.Fatalf("the premise moved: the build fetched %s's go.mod (%v), so go list -m all reads offline and this test is not about the fallback any more", un1Path, err)
	}
	if out, err := goTry(dir, nil, "list", "-m", "all"); err == nil {
		t.Fatalf("go list -m all works offline (the premise moved):\n%s", out)
	}
	// and without the overlay the wasip1 build does not compile
	if out, err := wasip1(dir, nil, "."); err == nil {
		t.Fatalf("builds for wasip1 without the overlay:\n%s", out)
	}

	gomodBefore, _ := os.ReadFile(filepath.Join(dir, "go.mod"))
	gosumBefore, _ := os.ReadFile(filepath.Join(dir, "go.sum"))
	p := compat.Prepare(goCmd, dir, "", t.TempDir())
	if p.Note != "" {
		t.Fatalf("Prepare: %s", p.Note)
	}
	for _, path := range []string{anyPath, natPath, testPath, "golang.org/x/sys"} {
		if appliedFor(p, path) == nil {
			t.Errorf("the overlay for %s is not applied: %+v", path, p.Applied)
		}
	}
	if len(p.Skipped) != 0 {
		t.Errorf("skipped %+v", p.Skipped)
	}
	// the one note that says the second way was used, and why
	if !strings.Contains(p.List, "read the modules from the packages the build needs, because go list -m all failed") ||
		!strings.Contains(p.List, "module lookup disabled by GOPROXY=off") {
		t.Errorf("List = %q", p.List)
	}
	if !slices.Contains(p.Warn, "compat: "+p.List) {
		t.Errorf("Warn = %q, want the compat: line for %q", p.Warn, p.List)
	}
	if gomodAfter, _ := os.ReadFile(filepath.Join(dir, "go.mod")); string(gomodAfter) != string(gomodBefore) {
		t.Error("Prepare changed go.mod")
	}
	if gosumAfter, _ := os.ReadFile(filepath.Join(dir, "go.sum")); string(gosumAfter) != string(gosumBefore) {
		t.Error("Prepare changed go.sum")
	}
	// unix.Flock builds for wasip1 with the overlay and runs under the host
	wasm := fixtureTestBin(t, dir, p.Flags(), ".")
	runTests(t, wasm, "TestFlock|TestExt")
	// the strict caller reads the build list the same way
	found, err := compat.Resolve(goCmd, dir, "")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	got := foundByPath(found)
	for _, path := range []string{anyPath + "@v1.0.0", natPath + "@v1.0.0", testPath + "@v1.0.0", "golang.org/x/sys@v0.49.0"} {
		if _, ok := got[path]; !ok {
			t.Errorf("Resolve: %s is not found (%v)", path, got)
		}
	}
}

// skipEntry registers, until the test ends, a pinned entry for path at pin
// whose overlay adds nothing a build reads, so a build list that holds path at
// another version skips it both ways.
func skipEntry(t *testing.T, path, pin string) {
	t.Helper()
	compat.WithOverlayFiles(t, fstest.MapFS{
		"_overlay/" + path + "@" + pin + "/unix/mangosim_wasip1.go": {Data: []byte("//go:build wasip1\n\npackage unix\n\nconst Marker = \"skip\"\n")},
	})
	saved := compat.Modules
	t.Cleanup(func() { compat.Modules = saved })
	compat.Modules = append(slices.Clone(saved), compat.Module{
		Path: path, Version: pin, Add: []string{"unix/mangosim_wasip1.go"},
		Kind: "stub", Note: "pinned test entry", Census: []string{"example/skip"},
	})
}

// The two ways agree where both work: on three fixtures read with
// `go list -m all` (the proxy on, so the cache is complete) and forced through
// the package listing, every module with an overlay entry resolves to the same
// version and the same directory — plain, replaced by another version of the
// module, and replaced by a directory. A replaced module is matched as the
// replacement, the way the build list names it, never as the original.
func TestOfflineWaysAgree(t *testing.T) {
	offEntry(t, anyPath)
	offEntry(t, origPath)
	fixtures := map[string]struct {
		gomod string
		mods  map[string]offmod
		files map[string]string // extra files of the fixture, the copy of the dir replace among them
	}{
		"plain": {
			gomod: "module offagree\n\ngo 1.24\n\nrequire " + anyPath + " v1.0.0\n",
			mods:  map[string]offmod{anyPath + "@v1.0.0": unixMod()},
		},
		"version replace": {
			gomod: "module offagree\n\ngo 1.24\n\nrequire " + origPath + " v1.0.0\n\nreplace " + origPath + " v1.0.0 => " + origPath + " v1.1.0\n",
			mods: map[string]offmod{
				origPath + "@v1.0.0": unixMod(),
				origPath + "@v1.1.0": unixMod(),
			},
		},
		"dir replace": {
			gomod: "module offagree\n\ngo 1.24\n\nrequire " + anyPath + " v1.0.0\n\nreplace " + anyPath + " => ./copy\n",
			mods:  map[string]offmod{anyPath + "@v1.0.0": unixMod()},
			files: map[string]string{
				"copy/go.mod":              "module " + anyPath + "\n\ngo 1.21\n",
				"copy/unix/unix_native.go": "//go:build !wasip1\n\npackage unix\n\nconst Native = true\n",
			},
		},
	}
	// The Skipped entries come out in the same order both ways: the build
	// list's order is path order (the main module first), and the packages
	// listing is sorted into it.
	t.Run("skips in path order", func(t *testing.T) {
		offEntry(t, anyPath)
		skipEntry(t, skipAPath, "v1.0.0")
		skipEntry(t, skipBPath, "v1.0.0")
		dir, proxy := offlineProxy(t,
			"module offskip\n\ngo 1.24\n\nrequire (\n\t"+anyPath+" v1.0.0\n\t"+skipAPath+" v1.2.0\n\t"+skipBPath+" v1.2.0\n)\n",
			map[string]string{"main.go": "package main\n\nimport (\n\t_ \"" + anyPath + "/unix\"\n\t_ \"" + skipAPath + "/unix\"\n\t_ \"" + skipBPath + "/unix\"\n)\n\nfunc main() {}\n"},
			map[string]offmod{
				anyPath + "@v1.0.0":   unixMod(),
				skipAPath + "@v1.2.0": unixMod(),
				skipBPath + "@v1.2.0": unixMod(),
			}, nil)
		t.Setenv("GOPROXY", proxy)
		p1 := compat.Prepare(goCmd, dir, "", t.TempDir())
		if p1.Note != "" || p1.List != "" || len(p1.Skipped) != 2 {
			t.Fatalf("go list -m all way: %+v", p1)
		}
		compat.WithPkgsList(t)
		p2 := compat.Prepare(goCmd, dir, "", t.TempDir())
		if p2.Note != "" || p2.List != "" || len(p2.Skipped) != 2 {
			t.Fatalf("packages way: %+v", p2)
		}
		for _, p := range []compat.Prep{p1, p2} {
			got := make([]string, 0, len(p.Skipped))
			for _, s := range p.Skipped {
				got = append(got, s.Path+"@"+s.Version)
			}
			if want := []string{skipAPath + "@v1.2.0", skipBPath + "@v1.2.0"}; !slices.Equal(got, want) {
				t.Errorf("Skipped = %v, want %v", got, want)
			}
		}
	})
	// The module under test a refusal skips comes before the others in
	// Skipped, as in the build list's order (the main module first), in both
	// ways.
	t.Run("main skipped first", func(t *testing.T) {
		offEntry(t, mainSkipPath)
		skipEntry(t, skipAPath, "v1.0.0")
		dir, proxy := offlineProxy(t,
			"module "+mainSkipPath+"\n\ngo 1.24\n\nrequire "+skipAPath+" v1.2.0\n",
			map[string]string{
				"m.go":                   "package mainskip\n\nimport _ \"" + skipAPath + "/unix\"\n",
				"unix/syscall_wasip1.go": "//go:build wasip1\n\npackage unix\n\nconst Planted = true\n",
				"unix/unix_native.go":    "//go:build !wasip1\n\npackage unix\n",
			},
			map[string]offmod{skipAPath + "@v1.2.0": unixMod()}, nil)
		t.Setenv("GOPROXY", proxy)
		p1 := compat.Prepare(goCmd, dir, "", t.TempDir())
		if p1.Note != "" || len(p1.Skipped) != 2 {
			t.Fatalf("go list -m all way: %+v", p1)
		}
		compat.WithPkgsList(t)
		p2 := compat.Prepare(goCmd, dir, "", t.TempDir())
		if p2.Note != "" || len(p2.Skipped) != 2 {
			t.Fatalf("packages way: %+v", p2)
		}
		for _, p := range []compat.Prep{p1, p2} {
			if !p.Skipped[0].Main || p.Skipped[0].Path != mainSkipPath {
				t.Errorf("Skipped[0] = %+v, want the module under test first", p.Skipped[0])
			}
			if p.Skipped[1].Main || p.Skipped[1].Path != skipAPath {
				t.Errorf("Skipped[1] = %+v, want %s", p.Skipped[1], skipAPath)
			}
		}
	})
	for name, fx := range fixtures {
		t.Run(name, func(t *testing.T) {
			files := map[string]string{"main.go": "package main\n\nimport (\n\t_ \"" + anyPath + "/unix\"\n\t_ \"" + origPath + "/unix\"\n)\n\nfunc main() {}\n"}
			// the import of a module the go.mod does not name fails the build:
			// each fixture imports only what it requires
			if name == "plain" || name == "dir replace" {
				files["main.go"] = "package main\n\nimport _ \"" + anyPath + "/unix\"\n\nfunc main() {}\n"
			}
			if name == "version replace" {
				files["main.go"] = "package main\n\nimport _ \"" + origPath + "/unix\"\n\nfunc main() {}\n"
			}
			maps.Copy(files, fx.files)
			dir, proxy := offlineProxy(t, fx.gomod, files, fx.mods, nil)
			// way 1: the build list, with the network
			t.Setenv("GOPROXY", proxy)
			found, err := compat.Resolve(goCmd, dir, "")
			if err != nil {
				t.Fatalf("go list -m all way: %v", err)
			}
			p1 := compat.Prepare(goCmd, dir, "", t.TempDir())
			if p1.Note != "" || p1.List != "" {
				t.Fatalf("Prepare: %+v", p1)
			}
			// way 2: the packages the build needs, where `go list -m all` works too
			compat.WithPkgsList(t)
			pkgs, err := compat.Resolve(goCmd, dir, "")
			if err != nil {
				t.Fatalf("packages way: %v", err)
			}
			p2 := compat.Prepare(goCmd, dir, "", t.TempDir())
			if p2.Note != "" || p2.List != "" {
				t.Fatalf("Prepare: %+v", p2)
			}
			f1, f2 := foundByPath(found), foundByPath(pkgs)
			for k, d := range f1 {
				if f2[k] != d {
					t.Errorf("the packages way resolves %s to %q, the build list way to %q", k, f2[k], d)
				}
			}
			for k := range f2 {
				if _, ok := f1[k]; !ok {
					t.Errorf("the packages way resolves %s, the build list way does not", k)
				}
			}
			if len(f1) != len(f2) {
				t.Errorf("%d found the build list way, %d the packages way", len(f1), len(f2))
			}
			// the Prep says the same: the same entries applied, the same skips
			app1, app2 := appliedByPath(p1), appliedByPath(p2)
			for k, v := range app1 {
				if app2[k] != v {
					t.Errorf("the packages way applies %s as %s, the build list way as %s", k, app2[k], v)
				}
			}
			if len(app1) != len(app2) {
				t.Errorf("%d applied the build list way, %d the packages way (%v vs %v)", len(app1), len(app2), app1, app2)
			}
			if len(p1.Skipped) != len(p2.Skipped) {
				t.Errorf("%d skipped the build list way, %d the packages way", len(p1.Skipped), len(p2.Skipped))
			}
		})
	}
}

// appliedByPath is p's applied entries as path -> version, for a comparison.
func appliedByPath(p compat.Prep) map[string]string {
	out := map[string]string{}
	for _, m := range p.Applied {
		out[m.Path] = m.Version
	}
	return out
}

// A module of the build list that no package of the build comes from is
// overlaid the build-list way and not the packages way: it cannot matter to
// the build, and this difference is why the compat key names the way.
func TestOfflineUnusedEntry(t *testing.T) {
	offEntry(t, anyPath)
	offEntry(t, unusedPath)
	dir, proxy := offlineProxy(t,
		"module offunused\n\ngo 1.24\n\nrequire (\n\t"+anyPath+" v1.0.0\n\t"+unusedPath+" v1.0.0\n\t"+newdepPath+" v1.0.0\n)\n",
		map[string]string{"main.go": "package main\n\nimport (\n\t_ \"" + anyPath + "/unix\"\n\t_ \"" + newdepPath + "\"\n)\n\nfunc main() {}\n"},
		map[string]offmod{
			anyPath + "@v1.0.0":    unixMod(),
			unusedPath + "@v1.0.0": unixMod(),
			newdepPath + "@v1.0.0": {gomod: "module example.com/x\n\ngo 1.21\n\nrequire " + un1Path + " v1.0.0\n", files: map[string]string{"m.go": "package newdep\n"}},
			un1Path + "@v1.0.0":    {gomod: "module example.com/x\n\ngo 1.21\n\nrequire " + un2Path + " v1.0.0\n"},
			un2Path + "@v1.0.0":    {gomod: "module example.com/x\n\ngo 1.21\n"},
		},
		nil,
		"example.com/un1", "example.com/un2")
	// the premise: only the build list names the graph's go.mods, so an
	// offline prepare reads the second way
	if _, err := os.Stat(filepath.Join(os.Getenv("GOMODCACHE"), "cache", "download", "example.com", "un1", "@v", "v1.0.0.mod")); !os.IsNotExist(err) {
		t.Fatalf("the premise moved: the build fetched %s's go.mod (%v)", un1Path, err)
	}
	// offline: nothing imports unused, so the packages way does not see it,
	// and the build does not need it
	offline := compat.Prepare(goCmd, dir, "", t.TempDir())
	if offline.Note != "" || !strings.Contains(offline.List, "read the modules from the packages the build needs") {
		t.Fatalf("offline: %+v", offline)
	}
	if appliedFor(offline, unusedPath) != nil {
		t.Errorf("the packages way applied the entry for %s, which no package of the build comes from", unusedPath)
	}
	if appliedFor(offline, anyPath) == nil {
		t.Errorf("the overlay for %s is not applied: %+v", anyPath, offline.Applied)
	}
	if out, err := wasip1(dir, offline.Flags(), "."); err != nil {
		t.Fatalf("does not build with the overlay: %v\n%s", err, out)
	}
	// online: the build list has unused, so its entry applies
	t.Setenv("GOPROXY", proxy)
	online := compat.Prepare(goCmd, dir, "", t.TempDir())
	if online.Note != "" || online.List != "" || appliedFor(online, unusedPath) == nil || appliedFor(online, anyPath) == nil {
		t.Fatalf("online: %+v", online)
	}
}

// dropModCacheDir removes dir, a module cache tree the go command left
// read-only.
func dropModCacheDir(t *testing.T, dir string) {
	t.Helper()
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return os.Chmod(p, 0o755)
		}
		return os.Chmod(p, 0o644)
	})
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
}

// fixtureTestBin builds pkg in dir for wasip1 with flags as a test binary and
// returns its bytes. build runs in the repository root, for its own targets;
// a fixture's module is elsewhere.
func fixtureTestBin(t *testing.T, dir string, flags []string, pkg string) []byte {
	t.Helper()
	out := filepath.Join(t.TempDir(), "p.test")
	args := append(append([]string{"test", "-c", "-o", out}, flags...), pkg)
	if b, err := goTry(dir, []string{"GOOS=wasip1", "GOARCH=wasm", "GOSUMDB=off"}, args...); err != nil {
		t.Fatalf("go %v: %v\n%s", args, err, b)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// A module imported only by a wasip1 file: the plain wasip1 build of a
// machine that had the network fetches it (the build fails without the
// overlays, but its import resolution downloads), and the offline wasip1
// listing sees it, so its entry applies. The overlaid wasip1 build would
// not fetch it: the overlay's modfile replaces entry-bearing modules with
// local copies.
func TestOfflineWasip1OnlyImport(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a fixture for wasip1")
	}
	offEntry(t, wasmPath)
	dir, proxy := offlineProxy(t,
		"module offwasm\n\ngo 1.24\n\nrequire (\n\t"+wasmPath+" v1.0.0\n\t"+newdepPath+" v1.0.0\n\tgolang.org/x/sys v0.49.0\n)\n",
		map[string]string{
			"main.go":       "package main\n\nimport (\n\t_ \"" + newdepPath + "\"\n\t_ \"golang.org/x/sys/unix\"\n)\n\nfunc main() {}\n",
			"wasip1_tag.go": "//go:build wasip1\n\npackage main\n\nimport _ \"" + wasmPath + "/unix\"\n",
		},
		map[string]offmod{
			wasmPath + "@v1.0.0":   unixMod(),
			newdepPath + "@v1.0.0": {gomod: "module example.com/x\n\ngo 1.21\n\nrequire " + un1Path + " v1.0.0\n", files: map[string]string{"m.go": "package newdep\n"}},
			un1Path + "@v1.0.0":    {gomod: "module example.com/x\n\ngo 1.21\n\nrequire " + un2Path + " v1.0.0\n"},
			un2Path + "@v1.0.0":    {gomod: "module example.com/x\n\ngo 1.21\n"},
		},
		[]string{"v0.49.0"},
		"example.com/un1", "example.com/un2")
	// the machine fetched wasmonly's source once (a wasip1 go command's
	// import resolution downloads it); the warm-up's download ordering does
	// not reproduce that deterministically, so the fixture seeds it
	mc := os.Getenv("GOMODCACHE")
	v := filepath.Join(mc, "example.com", "wasmonly@v1.0.0")
	// the seeded zip is the proxy's own bytes, so the go.sum the warm-up
	// listing wrote still verifies it
	// the warm-up's download left the extracted module read-only
	if err := filepath.WalkDir(v, func(p string, de os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if de.IsDir() {
			return os.Chmod(p, 0o755)
		}
		return os.Chmod(p, 0o644)
	}); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	writeFiles(t, v, map[string]string{
		"go.mod":              "module " + wasmPath + "\n\ngo 1.21\n",
		"unix/unix_native.go": "//go:build !wasip1\n\npackage unix\n\nconst Native = true\n",
	})
	dl := filepath.Join(mc, "cache", "download", "example.com", "wasmonly", "@v")
	if err := os.MkdirAll(dl, 0o755); err != nil {
		t.Fatal(err)
	}
	proxyDir := strings.TrimPrefix(proxy, "file://")
	for _, f := range []string{"v1.0.0.zip", "v1.0.0.mod", "v1.0.0.info", "list"} {
		b, err := os.ReadFile(filepath.Join(proxyDir, "example.com", "wasmonly", "@v", f))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dl, f), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// the plain wasip1 build of that machine fails without the overlays: its
	// wasip1 files name no unix package content
	if out, err := wasip1(dir, nil, "."); err == nil {
		t.Fatalf("the wasip1 build works without the overlays:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(os.Getenv("GOMODCACHE"), "cache", "download", "example.com", "un1", "@v", "v1.0.0.mod")); !os.IsNotExist(err) {
		t.Fatalf("the premise moved: the build fetched %s's go.mod (%v)", un1Path, err)
	}
	p := compat.Prepare(goCmd, dir, "", t.TempDir())
	if p.Note != "" || !strings.Contains(p.List, "read the modules from the packages the build needs") {
		t.Fatalf("Prepare: %+v", p)
	}
	if appliedFor(p, wasmPath) == nil {
		t.Errorf("the overlay for %s is not applied: %+v", wasmPath, p.Applied)
	}
	if out, err := wasip1(dir, p.Flags(), "."); err != nil {
		t.Fatalf("does not build with the overlay: %v\n%s", err, out)
	}
}

// A module the build needs and the cache lacks: neither way reads the build
// list, the note says both errors (the first line of each) and the way out,
// no overlay is applied, nothing panics, and the strict caller gets the same
// error.
func TestOfflineModuleMissing(t *testing.T) {
	if testing.Short() {
		t.Skip("builds x/sys for wasip1")
	}
	dir, _ := offlineProxy(t,
		"module offmiss\n\ngo 1.24\n\nrequire (\n\t"+newdepPath+" v1.0.0\n\tgolang.org/x/sys v0.49.0\n)\n",
		map[string]string{"main.go": "package main\n\nimport (\n\t_ \"" + newdepPath + "\"\n\t_ \"golang.org/x/sys/unix\"\n)\n\nfunc main() {}\n"},
		map[string]offmod{
			newdepPath + "@v1.0.0": {gomod: "module example.com/x\n\ngo 1.21\n\nrequire " + un1Path + " v1.0.0\n", files: map[string]string{"m.go": "package newdep\n"}},
			un1Path + "@v1.0.0":    {gomod: "module example.com/x\n\ngo 1.21\n\nrequire " + un2Path + " v1.0.0\n"},
			un2Path + "@v1.0.0":    {gomod: "module example.com/x\n\ngo 1.21\n"},
		},
		[]string{"v0.49.0"},
		"example.com/un1", "example.com/un2")
	mc := os.Getenv("GOMODCACHE")
	dropModCacheDir(t, filepath.Join(mc, "golang.org", "x", "sys@v0.49.0"))
	dropModCacheDir(t, filepath.Join(mc, "cache", "download", "golang.org", "x", "sys"))
	p := compat.Prepare(goCmd, dir, "", t.TempDir())
	if p.Flags() != nil || p.Build.Overlay != "" || p.List != "" {
		t.Fatalf("Prepare applied something: %+v", p)
	}
	if strings.Contains(p.Note, "\n") {
		t.Errorf("Note = %q, want the first line of each failure on one line", p.Note)
	}
	for _, want := range []string{
		"go list -m all",
		"module lookup disabled by GOPROXY=off",
		"the packages the build needs do not read either",
		"golang.org/x/sys/unix",
		"go mod download (or go mod vendor)",
	} {
		if !strings.Contains(p.Note, want) {
			t.Errorf("Note = %q, want it to contain %q", p.Note, want)
		}
	}
	_, err := compat.Resolve(goCmd, dir, "")
	if err == nil || err.Error() != p.Note {
		t.Errorf("Resolve: %v, want the Note's error", err)
	}
}

// A module imported only by a native-only file, whose source the cache lacks:
// the wasip1 listing must not see the package at all (its file is not in the
// wasip1 build), so the missing module costs the wasip1 build nothing and the
// way still writes the overlay the wasip1 build needs. A listing that ran for
// the wrong platform would see the package in its fatal half and refuse the
// whole way.
func TestOfflineNativeOnlyMissingModule(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a fixture for wasip1")
	}
	offEntry(t, anyPath)
	dir, _ := offlineProxy(t,
		"module offnatmiss\n\ngo 1.24\n\nrequire (\n\t"+anyPath+" v1.0.0\n\t"+natPath+" v1.0.0\n\t"+newdepPath+" v1.0.0\n)\n",
		map[string]string{
			"main.go":       "package main\n\nimport (\n\t_ \"" + anyPath + "/unix\"\n\t_ \"" + newdepPath + "\"\n)\n\nfunc main() {}\n",
			"native_tag.go": "//go:build !wasip1\n\npackage main\n\nimport _ \"" + natPath + "/unix\"\n",
		},
		map[string]offmod{
			anyPath + "@v1.0.0":    unixMod(),
			natPath + "@v1.0.0":    unixMod(),
			newdepPath + "@v1.0.0": {gomod: "module example.com/x\n\ngo 1.21\n\nrequire " + un1Path + " v1.0.0\n", files: map[string]string{"m.go": "package newdep\n"}},
			un1Path + "@v1.0.0":    {gomod: "module example.com/x\n\ngo 1.21\n\nrequire " + un2Path + " v1.0.0\n"},
			un2Path + "@v1.0.0":    {gomod: "module example.com/x\n\ngo 1.21\n"},
		},
		nil,
		"example.com/un1", "example.com/un2")
	// the source of natonly is gone: only its go.mod remains (a graph walk
	// cached the .mod, nothing holds the zip)
	mc := os.Getenv("GOMODCACHE")
	dropModCacheDir(t, filepath.Join(mc, "example.com", "natonly@v1.0.0"))
	for _, f := range []string{"v1.0.0.zip", "v1.0.0.ziphash"} {
		if err := os.Remove(filepath.Join(mc, "cache", "download", "example.com", "natonly", "@v", f)); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(filepath.Join(mc, "cache", "download", "example.com", "natonly", "@v", "v1.0.0.mod")); err != nil {
		t.Fatalf("the premise moved: %s's go.mod is not in the cache (%v)", natPath, err)
	}
	p := compat.Prepare(goCmd, dir, "", t.TempDir())
	if p.Note != "" || !strings.Contains(p.List, "read the modules from the packages the build needs") {
		t.Fatalf("Prepare: %+v", p)
	}
	if appliedFor(p, anyPath) == nil {
		t.Errorf("the overlay for %s is not applied: %+v", anyPath, p.Applied)
	}
	if appliedFor(p, natPath) != nil {
		t.Errorf("the overlay for %s is applied, whose source the cache lacks", natPath)
	}
	if out, err := wasip1(dir, p.Flags(), "."); err != nil {
		t.Fatalf("does not build with the overlay: %v\n%s", err, out)
	}
}

// The module's go.mod is in the cache and its source is not (a graph walk
// cached the .mod, nothing downloaded the zip): `go list -m all` fails on the
// premise's graph, and the listing knows the module — by name, with no
// directory — so the second way refuses rather than write an overlay the
// build cannot keep.
func TestOfflineModuleMissingSource(t *testing.T) {
	if testing.Short() {
		t.Skip("builds x/sys for wasip1")
	}
	dir, _ := offlineProxy(t,
		"module offmissrc\n\ngo 1.24\n\nrequire (\n\t"+newdepPath+" v1.0.0\n\tgolang.org/x/sys v0.49.0\n)\n",
		map[string]string{"main.go": "package main\n\nimport (\n\t_ \"" + newdepPath + "\"\n\t_ \"golang.org/x/sys/unix\"\n)\n\nfunc main() {}\n"},
		map[string]offmod{
			newdepPath + "@v1.0.0": {gomod: "module example.com/x\n\ngo 1.21\n\nrequire " + un1Path + " v1.0.0\n", files: map[string]string{"m.go": "package newdep\n"}},
			un1Path + "@v1.0.0":    {gomod: "module example.com/x\n\ngo 1.21\n\nrequire " + un2Path + " v1.0.0\n"},
			un2Path + "@v1.0.0":    {gomod: "module example.com/x\n\ngo 1.21\n"},
		},
		[]string{"v0.49.0"},
		"example.com/un1", "example.com/un2")
	mc := os.Getenv("GOMODCACHE")
	dropModCacheDir(t, filepath.Join(mc, "golang.org", "x", "sys@v0.49.0"))
	for _, f := range []string{"v0.49.0.zip", "v0.49.0.ziphash"} {
		if err := os.Remove(filepath.Join(mc, "cache", "download", "golang.org", "x", "sys", "@v", f)); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(filepath.Join(mc, "cache", "download", "golang.org", "x", "sys", "@v", "v0.49.0.mod")); err != nil {
		t.Fatalf("the premise moved: x/sys's go.mod is not in the cache (%v)", err)
	}
	p := compat.Prepare(goCmd, dir, "", t.TempDir())
	if p.Flags() != nil || p.Build.Overlay != "" || p.List != "" || strings.Contains(p.Note, "\n") {
		t.Fatalf("Prepare applied something: %+v", p)
	}
	for _, want := range []string{
		"go list -m all",
		"the packages the build needs do not read either",
		"golang.org/x/sys/unix",
		"go mod download (or go mod vendor)",
	} {
		if !strings.Contains(p.Note, want) {
			t.Errorf("Note = %q, want it to contain %q", p.Note, want)
		}
	}
}

// Where the cache is complete the first way works, and the second way is not
// used: no note says otherwise.
func TestOfflineWaysNotUsed(t *testing.T) {
	offEntry(t, anyPath)
	dir, proxy := offlineProxy(t,
		"module offused\n\ngo 1.24\n\nrequire "+anyPath+" v1.0.0\n",
		map[string]string{"main.go": "package main\n\nimport _ \"" + anyPath + "/unix\"\n\nfunc main() {}\n"},
		map[string]offmod{anyPath + "@v1.0.0": unixMod()}, nil)
	t.Setenv("GOPROXY", proxy) // the cache is complete, so `go list -m all` reads
	p := compat.Prepare(goCmd, dir, "", t.TempDir())
	if p.Note != "" || p.List != "" || appliedFor(p, anyPath) == nil {
		t.Fatalf("Prepare: %+v", p)
	}
	for _, w := range p.Warn {
		if strings.Contains(w, "packages the build needs") {
			t.Errorf("Warn = %q", p.Warn)
		}
	}
}

// A vendored tree is read from vendor/modules.txt, never from a build list,
// so the offline state changes nothing there.
func TestOfflineVendorUnchanged(t *testing.T) {
	if testing.Short() {
		t.Skip("builds x/sys for wasip1")
	}
	dir, _ := offlineProxy(t,
		"module offvendor\n\ngo 1.24\n\nrequire golang.org/x/sys v0.49.0\n",
		map[string]string{"main.go": "package main\n\nimport _ \"golang.org/x/sys/unix\"\n\nfunc main() {}\n"},
		nil,
		[]string{"v0.49.0"})
	goRun(t, dir, "mod", "vendor")
	t.Setenv("GOFLAGS", "") // the vendor tree is the build, -mod unset
	p := compat.Prepare(goCmd, dir, "", t.TempDir())
	if p.Note != "" || p.List != "" || p.Build.Modfile != "" || len(p.Applied) != 1 || p.Applied[0].Path != "golang.org/x/sys" {
		t.Fatalf("Prepare: %+v", p)
	}
	if out, err := wasip1(dir, p.Flags(), "."); err != nil {
		t.Fatalf("vendored build: %v\n%s", err, out)
	}
}

// A go.work is refused offline as online: workOff lists both build lists with
// `go list -m`, which the offline state cannot read, so nothing is set aside
// and no overlay is applied.
func TestOfflineWorkspaceUnchanged(t *testing.T) {
	offEntry(t, anyPath)
	dir, _ := offlineProxy(t,
		"module offwork\n\ngo 1.24\n\nrequire (\n\t"+anyPath+" v1.0.0\n\t"+newdepPath+" v1.0.0\n)\n",
		map[string]string{"main.go": "package main\n\nimport (\n\t_ \"" + anyPath + "/unix\"\n\t_ \"" + newdepPath + "\"\n)\n\nfunc main() {}\n"},
		map[string]offmod{
			anyPath + "@v1.0.0":    unixMod(),
			newdepPath + "@v1.0.0": {gomod: "module example.com/x\n\ngo 1.21\n\nrequire " + un1Path + " v1.0.0\n", files: map[string]string{"m.go": "package newdep\n"}},
			un1Path + "@v1.0.0":    {gomod: "module example.com/x\n\ngo 1.21\n\nrequire " + un2Path + " v1.0.0\n"},
			un2Path + "@v1.0.0":    {gomod: "module example.com/x\n\ngo 1.21\n"},
		},
		nil,
		"example.com/un1", "example.com/un2")
	writeFiles(t, dir, map[string]string{"go.work": "go 1.24\n\nuse ./\n"})
	p := compat.Prepare(goCmd, dir, "", t.TempDir())
	if p.Flags() != nil || p.List != "" || !strings.Contains(p.Note, "workspace mode") || !strings.Contains(p.Note, "not set aside") {
		t.Fatalf("Prepare: %+v", p)
	}
}
