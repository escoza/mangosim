package compat_test

import (
	"archive/zip"
	"bytes"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"go.escoza.com/mangosim/compat"
)

// The x/sys versions in the module cache of the machines that run these tests,
// 2018-09 to v0.49.0. Versions missing from the cache are skipped. None has a
// wasip1 file in unix/, except vgetrandom_unsupported.go from v0.31.0 on.
var xsysVersions = []string{
	"v0.0.0-20180905080454-ebe1bf3edb33", "v0.0.0-20191026070338-33540a1f6037",
	"v0.0.0-20220715151400-c0bba94af5f8", "v0.13.0", "v0.31.0", "v0.44.0",
	"v0.45.0", "v0.47.0", "v0.48.0", "v0.49.0",
}

// cacheMiss skips t with the message, or fails it when MANGOSIM_GATE is "1"
// (a gate run: a missing module must not pass as a skip).
func cacheMiss(t testing.TB, format string, args ...any) {
	t.Helper()
	if os.Getenv("MANGOSIM_GATE") == "1" {
		t.Fatalf(format+"; MANGOSIM_GATE=1 makes a cache miss a failure", args...)
	}
	t.Skipf(format, args...)
}

// xsysDir is golang.org/x/sys@ver in the user's module cache, or skips (a
// gate run fails: see cacheMiss).
func xsysDir(t *testing.T, ver string) string {
	t.Helper()
	b, err := exec.Command(goCmd, "env", "GOMODCACHE").Output()
	if err != nil {
		t.Fatal(err)
	}
	d := filepath.Join(strings.TrimSpace(string(b)), "golang.org", "x", "sys@"+ver)
	if _, err := os.Stat(filepath.Join(d, "unix")); err != nil {
		cacheMiss(t, "golang.org/x/sys@%s is not in the module cache (go mod download golang.org/x/sys@%s)", ver, ver)
	}
	return d
}

// needModuleInfo skips unless x/sys@ver is fully in the module cache for an
// offline "go list -m all", which needs the version's .info file as well as
// its source (some versions were cached by a build, without it); a gate run
// fails instead.
func needModuleInfo(t *testing.T, ver string) {
	t.Helper()
	d := xsysDir(t, ver) // <modcache>/golang.org/x/sys@ver
	root := filepath.Dir(filepath.Dir(filepath.Dir(d)))
	info := filepath.Join(root, "cache", "download", "golang.org", "x", "sys", "@v", ver+".info")
	if _, err := os.Stat(info); err != nil {
		cacheMiss(t, "golang.org/x/sys@%s has no .info in the module cache, so go list -m cannot run offline", ver)
	}
}

// The guard passes on the real x/sys versions, quickly (a readdir and a
// header scan of every file of unix/).
func TestAnyVersionGuardRealXsys(t *testing.T) {
	g := realXsysGuard(t)
	for _, ver := range xsysVersions {
		d := xsysDir(t, ver)
		start := time.Now()
		if why := g(d, compat.Settings{}); why != "" {
			t.Errorf("x/sys@%s: guard failed: %s", ver, why)
		}
		n, _ := filepath.Glob(filepath.Join(d, "unix", "*.go"))
		t.Logf("x/sys@%s: %d files of unix/ in %v", ver, len(n), time.Since(start))
	}
}

// The guard fails, naming the file, on a copy of real x/sys unix/ with a
// planted file that would build for wasip1: by its name, by a constraint line
// (either form) that admits wasip1 or wasm, or by a constraint that merely
// admits everything but linux; not on one that excludes wasip1; and on a
// module with no unix/ at all. The file that real x/sys has for wasip1,
// vgetrandom_unsupported.go, is allowed by name.
func TestAnyVersionGuardPlanted(t *testing.T) {
	src := filepath.Join(xsysDir(t, "v0.49.0"), "unix")
	g := compat.NoWasip1Files("unix", "vgetrandom_unsupported.go")
	for _, c := range []struct{ name, body, want string }{
		{"zz_wasip1.go", "package unix\n", "unix/zz_wasip1.go builds for wasip1"},
		{"syscall_wasm.go", "package unix\n", "unix/syscall_wasm.go builds for wasip1"},
		{"zz_other.go", "// Copyright\n\n//go:build linux || wasip1\n\npackage unix\n", "unix/zz_other.go builds for wasip1"},
		{"zz_old.go", "// +build linux wasip1\n\npackage unix\n", "unix/zz_old.go builds for wasip1"},
		{"zz_sneaky.go", "//go:build js || wasm\n\npackage unix\n", "unix/zz_sneaky.go builds for wasip1"},
		{"zz_notlinux.go", "//go:build !linux\n\npackage unix\n", "unix/zz_notlinux.go builds for wasip1"},
		{"zz_unix_test.go", "//go:build !linux\n\npackage unix\n", "unix/zz_unix_test.go builds for wasip1"},
	} {
		t.Run(c.name, func(t *testing.T) {
			mod := t.TempDir()
			copyDir(t, src, filepath.Join(mod, "unix"))
			if why := g(mod, compat.Settings{}); why != "" {
				t.Fatalf("the copy fails before planting: %s", why)
			}
			writeFiles(t, mod, map[string]string{"unix/" + c.name: c.body})
			if why := g(mod, compat.Settings{}); !strings.Contains(why, c.want) {
				t.Errorf("guard: %q, want it to contain %q", why, c.want)
			}
		})
	}
	// files that do not build for wasip1, whatever their text says, pass:
	// an exclusion, a constraint after the package clause, a name for
	// another GOOS or GOARCH, a file the go command ignores
	mod := t.TempDir()
	writeFiles(t, mod, map[string]string{
		"unix/a_linux.go":     "package unix\n\n//go:build wasip1\n",
		"unix/b.go":           "//go:build linux && !wasip1 && !wasm\n\npackage unix\n",
		"unix/c_amd64.go":     "package unix\n",
		"unix/d_wasm_test.go": "//go:build linux\n\npackage unix\n",
		"unix/_e.go":          "package unix\n",
		"unix/f.go":           "//go:build ignore\n\npackage unix\n",
		"unix/g.txt":          "package unix\n",
	})
	if why := g(mod, compat.Settings{}); why != "" {
		t.Errorf("guard: %s", why)
	}
	if why := g(t.TempDir(), compat.Settings{}); !strings.Contains(why, "no unix/ directory") {
		t.Errorf("no unix/: %q", why)
	}
}

// Real x/sys has exactly one file that builds for wasip1 (from v0.31.0
// until at least v0.49.0), and it is the one the allowlist names: without
// the allowlist the guard fails on it, with it the guard passes.
func TestAnyVersionGuardAllowlist(t *testing.T) {
	d := xsysDir(t, "v0.49.0")
	if why := compat.NoWasip1Files("unix")(d, compat.Settings{}); !strings.Contains(why, "unix/vgetrandom_unsupported.go builds for wasip1") {
		t.Errorf("no allowlist: %q", why)
	}
	if why := compat.NoWasip1Files("unix", "vgetrandom_unsupported.go")(d, compat.Settings{}); why != "" {
		t.Errorf("allowlisted: %q", why)
	}
	// another name is not allowed
	if why := compat.NoWasip1Files("unix", "other.go")(d, compat.Settings{}); why == "" {
		t.Error("the allowlist allows a file by another name")
	}
}

// A file go/build cannot read or parse fails the guard (closed), naming it.
func TestAnyVersionGuardFailsClosed(t *testing.T) {
	g := compat.NoWasip1Files("unix")
	mod := t.TempDir()
	writeFiles(t, mod, map[string]string{"unix/a_linux.go": "package unix\n"})
	if err := os.Symlink(filepath.Join(mod, "nowhere.go"), filepath.Join(mod, "unix", "dangling.go")); err != nil {
		t.Skip(err)
	}
	if why := g(mod, compat.Settings{}); !strings.Contains(why, "unix/dangling.go") || !strings.Contains(why, "cannot tell") {
		t.Errorf("unreadable file: %q", why)
	}
	mod = t.TempDir()
	writeFiles(t, mod, map[string]string{"unix/bad.go": "//go:build linux &&\n\npackage unix\n"})
	if why := g(mod, compat.Settings{}); !strings.Contains(why, "unix/bad.go") {
		t.Errorf("unparsable constraint: %q", why)
	}
}

// Two AnyVersion entries for one path are an error, from Resolve and from
// Prepare (which reports it in Note and applies nothing), not "the first wins".
func TestAnyVersionDuplicateEntries(t *testing.T) {
	ver := "v1.0.0"
	dir := anyProxy(t, ver)
	addAnyEntry(t, compat.NoWasip1Files("unix"))
	compat.Modules = append(compat.Modules, compat.Module{
		Path: anyPath, AnyVersion: true, Guard: compat.NoWasip1Files("unix"),
		Add: []string{"unix/mangosim_wasip1.go"}, Kind: "stub",
	})
	if _, err := compat.Resolve(goCmd, dir, ""); err == nil || !strings.Contains(err.Error(), "two any-version entries for "+anyPath) {
		t.Errorf("Resolve: %v", err)
	}
	p := compat.Prepare(goCmd, dir, "", t.TempDir())
	if !strings.Contains(p.Note, "two any-version entries") || len(p.Applied) != 0 {
		t.Errorf("Prepare: %+v", p)
	}
}

// realXsysGuard is the Guard of the golang.org/x/sys entry of compat.Modules.
func realXsysGuard(t *testing.T) compat.Guard {
	t.Helper()
	for _, m := range compat.Modules {
		if m.Path == "golang.org/x/sys" && m.AnyVersion {
			return m.Guard
		}
	}
	t.Fatal("compat.Modules has no any-version entry for golang.org/x/sys")
	return nil
}

func copyDir(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(dst, rel), 0o755)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dst, rel), b, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
}

// anyPath is the module the mechanism tests overlay: its unix package has a
// Linux file only, except at anyPlanted, which has a wasip1 file upstream
// (the day upstream adds wasip1 support).
const anyPath, anyPlanted = "example.com/anyver", "v1.1.0"

// anyProxy serves anyPath at v1.0.0, v1.1.0 and v1.2.0 from a file://
// proxy, with an empty module cache, the network off and no checksum
// database, and returns a module (in a new directory) that requires anyPath
// at ver and uses unix.Marker, which only a wasip1 file defines.
func anyProxy(t *testing.T, ver string) string {
	t.Helper()
	t.Setenv("GOMODCACHE", emptyModCache(t))
	t.Setenv("GOSUMDB", "off")
	t.Setenv("GOFLAGS", "-mod=mod")
	proxy := t.TempDir()
	v := filepath.Join(proxy, filepath.FromSlash(anyPath), "@v")
	if err := os.MkdirAll(v, 0o755); err != nil {
		t.Fatal(err)
	}
	mod := "module " + anyPath + "\n\ngo 1.24\n"
	vers := []string{"v1.0.0", anyPlanted, "v1.2.0"}
	for _, ver := range vers {
		files := map[string]string{"go.mod": mod, "unix/unix_linux.go": "package unix\n\nconst Linux = true\n"}
		if ver == anyPlanted {
			files["unix/syscall_wasip1.go"] = "//go:build wasip1\n\npackage unix\n\nconst Marker = \"upstream\"\n"
		}
		zipModule(t, filepath.Join(v, ver+".zip"), anyPath+"@"+ver, files)
		writeFiles(t, v, map[string]string{ver + ".mod": mod, ver + ".info": `{"Version":"` + ver + `"}`})
	}
	writeFiles(t, v, map[string]string{"list": strings.Join(vers, "\n") + "\n"})
	t.Setenv("GOPROXY", "file://"+filepath.ToSlash(proxy))
	return anyModule(t, t.TempDir(), ver)
}

func anyModule(t *testing.T, dir, ver string) string {
	t.Helper()
	writeFiles(t, dir, map[string]string{
		"go.mod":  "module anyprobe\n\ngo 1.24\n\nrequire " + anyPath + " " + ver + "\n",
		"main.go": "package main\n\nimport \"" + anyPath + "/unix\"\n\nvar M = unix.Marker\n\nfunc main() { println(M) }\n",
	})
	return dir
}

func zipModule(t *testing.T, name, prefix string, files map[string]string) {
	t.Helper()
	zf, err := os.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(zf)
	for n, body := range files {
		w, err := zw.Create(prefix + "/" + n)
		if err != nil {
			t.Fatal(err)
		}
		w.Write([]byte(body))
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	zf.Close()
}

// addAnyEntry registers, until the test ends, an AnyVersion entry for
// anyPath whose overlay adds unix/mangosim_wasip1.go (defining unix.Marker),
// with guard, and returns its index in compat.Modules. More entries can be
// appended to compat.Modules after it; all are dropped at the end.
func addAnyEntry(t *testing.T, guard compat.Guard) int {
	return addAnyEntryFor(t, anyPath, guard)
}

// addAnyEntryFor is addAnyEntry for the module path, whose own entries, if
// Modules has any, are left out until the test ends.
func addAnyEntryFor(t *testing.T, path string, guard compat.Guard) int {
	t.Helper()
	compat.WithOverlayFiles(t, fstest.MapFS{
		"_overlay/" + path + "@any/unix/mangosim_wasip1.go": {Data: []byte("//go:build wasip1\n\npackage unix\n\nconst Marker = \"mangosim\"\n")},
	})
	saved := compat.Modules
	t.Cleanup(func() { compat.Modules = saved })
	var ms []compat.Module
	for _, m := range saved {
		if m.Path != path {
			ms = append(ms, m)
		}
	}
	compat.Modules = append(ms, compat.Module{
		Path: path, AnyVersion: true, Guard: guard,
		Add:  []string{"unix/mangosim_wasip1.go"},
		Kind: "stub", Note: "test entry", Census: []string{"example/anyver"},
	})
	return len(compat.Modules) - 1
}

// An AnyVersion entry for golang.org/x/sys applies to each real version the
// plan names, from the user's module cache with the network off, in both
// layouts: unix then builds for wasip1 with the overlay's file, and not
// without it.
func TestAnyVersionRealXsys(t *testing.T) {
	if testing.Short() {
		t.Skip("builds x/sys for wasip1")
	}
	const path = "golang.org/x/sys"
	for _, ver := range xsysVersions {
		t.Run(ver, func(t *testing.T) {
			needModuleInfo(t, ver)
			t.Setenv("GOPROXY", "off")
			t.Setenv("GOSUMDB", "off")
			t.Setenv("GOFLAGS", "-mod=mod")
			addAnyEntryFor(t, path, realXsysGuard(t))
			dir := t.TempDir()
			writeFiles(t, dir, map[string]string{
				"go.mod":  "module xsysprobe\n\ngo 1.24\n\nrequire " + path + " " + ver + "\n",
				"main.go": "package main\n\nimport \"" + path + "/unix\"\n\nvar M = unix.Marker\n\nfunc main() { println(M) }\n",
			})
			// Without the overlay, the version decides the failure: before
			// v0.31.0 unix has no file for wasip1 at all, since then only
			// vgetrandom_unsupported.go, and unix.Marker is undefined.
			out, err := wasip1(dir, nil, ".")
			if err == nil {
				t.Fatalf("builds for wasip1 without the overlay:\n%s", out)
			}
			if !strings.Contains(string(out), "build constraints exclude all Go files") && !strings.Contains(string(out), "undefined: unix.Marker") {
				t.Fatalf("fails for another reason without the overlay:\n%s", out)
			}
			for _, prep := range []func(string, string, string, string) compat.Prep{compat.Prepare, compat.PrepareGuest} {
				start := time.Now()
				p := prep(goCmd, dir, "", t.TempDir())
				took := time.Since(start)
				if p.Note != "" || len(p.Applied) != 1 || p.Applied[0].Version != ver || len(p.Skipped) != 0 {
					t.Fatalf("Prepare: %+v", p)
				}
				if out, err := wasip1(dir, p.Flags(), "."); err != nil {
					t.Fatalf("does not build with the overlay: %v\n%s", err, out)
				}
				t.Logf("x/sys@%s: prepared in %v", ver, took)
			}
		})
	}
}

// An AnyVersion entry applies to every version of the module that its guard
// accepts, at the build list's version, in both layouts (and to the strict
// Resolve); without it the package does not build for wasip1.
func TestAnyVersionMatches(t *testing.T) {
	for _, ver := range []string{"v1.0.0", "v1.2.0"} {
		t.Run(ver, func(t *testing.T) {
			dir := anyProxy(t, ver)
			addAnyEntry(t, compat.NoWasip1Files("unix"))
			if out, err := wasip1(dir, nil, "."); err == nil || !strings.Contains(string(out), "build constraints exclude all Go files") {
				t.Fatalf("builds for wasip1 without the overlay: %v\n%s", err, out)
			}
			goModBefore, _ := os.ReadFile(filepath.Join(dir, "go.mod"))
			p := compat.Prepare(goCmd, dir, "", t.TempDir())
			if p.Note != "" || len(p.Applied) != 1 || len(p.Skipped) != 0 {
				t.Fatalf("Prepare: %+v", p)
			}
			if a := p.Applied[0]; a.Path != anyPath || a.Version != ver || !a.AnyVersion {
				t.Errorf("applied %s@%s (any %v), want %s@%s", a.Path, a.Version, a.AnyVersion, anyPath, ver)
			}
			if out, err := wasip1(dir, p.Flags(), "."); err != nil {
				t.Fatalf("does not build with the overlay: %v\n%s", err, out)
			}
			if s := p.Explain(anyPath + "/unix"); !strings.Contains(s, anyPath+"@"+ver+" is applied") {
				t.Errorf("Explain: %q", s)
			}
			g := compat.PrepareGuest(goCmd, dir, "", t.TempDir())
			if g.Note != "" || len(g.Applied) != 1 {
				t.Fatalf("PrepareGuest: %+v", g)
			}
			w := trimBuild(t, dir, g.Flags(), ".")
			if !bytes.Contains(w, []byte(compat.VirtualRoot+"/mod/"+anyPath+"@"+ver)) {
				t.Errorf("the guest's build info does not name %s@%s's virtual directory", anyPath, ver)
			}
			if found, err := compat.Resolve(goCmd, dir, ""); err != nil || len(found) != 1 {
				t.Errorf("Resolve: %v, %d found", err, len(found))
			}
			if goModAfter, _ := os.ReadFile(filepath.Join(dir, "go.mod")); !bytes.Equal(goModBefore, goModAfter) {
				t.Error("Prepare changed go.mod")
			}
		})
	}
}

// Upstream ships a wasip1 file at anyPlanted: the guard refuses that
// version, Prepare applies nothing and reports it in Skipped with a note
// naming the file, Explain says the overlay was not applied and why, and
// the build goes on as without compat (here it builds, on upstream's file).
// Without the guard the overlay would break that build.
func TestAnyVersionGuardSkips(t *testing.T) {
	dir := anyProxy(t, anyPlanted)
	i := addAnyEntry(t, compat.NoWasip1Files("unix"))
	for _, p := range []compat.Prep{compat.Prepare(goCmd, dir, "", t.TempDir()), compat.PrepareGuest(goCmd, dir, "", t.TempDir())} {
		if len(p.Applied) != 0 || p.Flags() != nil || p.Note != "" {
			t.Fatalf("Prepare applied the entry over upstream's wasip1 file: %+v", p)
		}
		if len(p.Skipped) != 1 || p.Skipped[0].Version != anyPlanted || !strings.Contains(p.Skipped[0].Note, "unix/syscall_wasip1.go") {
			t.Fatalf("skipped %+v", p.Skipped)
		}
		s := p.Explain(anyPath + "/unix")
		for _, want := range []string{"overlay not applied", "unix/syscall_wasip1.go", anyPlanted} {
			if !strings.Contains(s, want) {
				t.Errorf("Explain: %q lacks %q", s, want)
			}
		}
		if out, err := wasip1(dir, p.Flags(), "."); err != nil {
			t.Fatalf("the build without the overlay fails: %v\n%s", err, out)
		}
	}
	if found, err := compat.Resolve(goCmd, dir, ""); err != nil || len(found) != 0 {
		t.Errorf("Resolve: %v, %d found", err, len(found))
	}
	// the guard is what keeps that build working
	compat.Modules[i].Guard = func(string, compat.Settings) string { return "" }
	p := compat.Prepare(goCmd, dir, "", t.TempDir())
	if len(p.Applied) != 1 {
		t.Fatalf("with a guard that always passes: %+v", p)
	}
	if out, err := wasip1(dir, p.Flags(), "."); err == nil || !strings.Contains(string(out), "Marker redeclared") {
		t.Errorf("the overlay over upstream's wasip1 file: %v\n%s", err, out)
	}
	// an AnyVersion entry without a guard is never applied
	compat.Modules[i].Guard = nil
	p = compat.Prepare(goCmd, dir, "", t.TempDir())
	if len(p.Applied) != 0 || len(p.Skipped) != 1 || !strings.Contains(p.Skipped[0].Note, "no guard") {
		t.Errorf("an entry without a guard: %+v", p)
	}
}

// A pinned entry for the version outranks the AnyVersion one; the other
// versions still get the AnyVersion one; Explain lists both.
func TestAnyVersionPinnedOutranks(t *testing.T) {
	for _, ver := range []string{"v1.0.0", "v1.2.0"} {
		t.Run(ver, func(t *testing.T) {
			dir := anyProxy(t, ver)
			addAnyEntry(t, compat.NoWasip1Files("unix"))
			compat.WithOverlayFiles(t, fstest.MapFS{
				"_overlay/" + anyPath + "@v1.0.0/unix/mangosim_wasip1.go": {Data: []byte("//go:build wasip1\n\npackage unix\n\nconst Marker = \"pinned\"\n")},
			})
			compat.Modules = append(compat.Modules, compat.Module{
				Path: anyPath, Version: "v1.0.0", Add: []string{"unix/mangosim_wasip1.go"},
				Kind: "stub", Note: "pinned test entry", Census: []string{"example/anyver"},
			})
			p := compat.Prepare(goCmd, dir, "", t.TempDir())
			if p.Note != "" || len(p.Applied) != 1 {
				t.Fatalf("Prepare: %+v", p)
			}
			if pinned := p.Applied[0] == &compat.Modules[len(compat.Modules)-1]; pinned != (ver == "v1.0.0") {
				t.Errorf("applied %+v", *p.Applied[0])
			}
			if out, err := wasip1(dir, p.Flags(), "."); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			s := compat.Prep{Note: "x"}.Explain(anyPath)
			if !strings.Contains(s, "any version, v1.0.0") {
				t.Errorf("Explain: %q", s)
			}
		})
	}
}

// A guest built through an AnyVersion entry is the same for any checkout
// path, output directory and module cache location.
func TestAnyVersionGuestSameBytes(t *testing.T) {
	first := anyProxy(t, "v1.0.0")
	addAnyEntry(t, compat.NoWasip1Files("unix"))
	dirs := []string{first, anyModule(t, filepath.Join(t.TempDir(), "a", "much-longer", "checkout2"), "v1.0.0")}
	var wasm [][]byte
	for i, dir := range dirs {
		mc := os.Getenv("GOMODCACHE")
		if i > 0 {
			mc = emptyModCache(t)
			t.Setenv("GOMODCACHE", mc)
		}
		out := filepath.Join(t.TempDir(), strings.Repeat("o", 1+20*i))
		p := compat.PrepareGuest(goCmd, dir, "", out)
		if p.Note != "" || len(p.Applied) != 1 {
			t.Fatalf("PrepareGuest: %+v", p)
		}
		w := trimBuild(t, dir, p.Flags(), ".")
		for _, d := range []string{dir, out, mc} {
			if bytes.Contains(w, []byte(d)) {
				t.Errorf("the wasm contains %s", d)
			}
		}
		wasm = append(wasm, w)
	}
	if !bytes.Equal(wasm[0], wasm[1]) {
		t.Fatalf("the wasm differs: %s vs %s", sum256(wasm[0]), sum256(wasm[1]))
	}
	t.Logf("guest sha256 %s for both", sum256(wasm[0]))
}

// A vendor tree: the AnyVersion entry edits the vendored module in place,
// and its guard runs on the vendored files.
func TestAnyVersionVendor(t *testing.T) {
	for _, ver := range []string{"v1.0.0", anyPlanted} {
		t.Run(ver, func(t *testing.T) {
			dir := anyProxy(t, ver)
			addAnyEntry(t, compat.NoWasip1Files("unix"))
			goRun(t, dir, "mod", "tidy")
			goRun(t, dir, "mod", "vendor")
			t.Setenv("GOFLAGS", "")
			p := compat.Prepare(goCmd, dir, "", t.TempDir())
			if ver == anyPlanted {
				if len(p.Applied) != 0 || p.Flags() != nil || len(p.Skipped) != 1 || !strings.Contains(p.Skipped[0].Note, "unix/syscall_wasip1.go") {
					t.Fatalf("Prepare: %+v", p)
				}
			} else if p.Note != "" || len(p.Applied) != 1 || p.Applied[0].Version != ver || p.Build.Modfile != "" {
				t.Fatalf("Prepare: %+v", p)
			}
			if out, err := wasip1(dir, p.Flags(), "."); err != nil {
				t.Fatalf("vendored build: %v\n%s", err, out)
			}
		})
	}
}
