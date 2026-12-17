package main

// The offline env: the module cache holds only what a build and its tests
// fetch, and `go list -m all` fails on the go.mod of a module that only the
// module graph names (an imported `go 1.17+` dependency's own requires: the
// build reads none of them, `go list -m all` reads all). mangosim env still
// applies the overlay, says on stderr that it read the build list from the
// packages the build needs, and keys the compat directory by the way, so a
// directory one way wrote never stands in for the other's and both survive.

import (
	"archive/zip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// offSeed is one fabricated module of the env tests' module cache and proxy.
type offSeed struct {
	gomod string            // the go.mod text
	files map[string]string // the other files; nil = the module has none
	full  bool              // the source is in the cache (zip and directory), not only the go.mod
}

// seedModule writes mod into the module cache cache (its download entries,
// and its source when full) and into the file proxy at proxy.
func seedModule(t *testing.T, cache, proxy, pathAt string, m offSeed) {
	t.Helper()
	path, ver, ok := strings.Cut(pathAt, "@")
	if !ok {
		t.Fatalf("bad seed %q", pathAt)
	}
	files := map[string]string{"go.mod": m.gomod}
	for n, b := range m.files {
		files[n] = b
	}
	// an empty cache seeds the file proxy only: the premise modules are what
	// the cache does not hold
	if cache != "" {
		dl := filepath.Join(cache, "cache", "download", filepath.FromSlash(path), "@v")
		if err := os.MkdirAll(dl, 0o755); err != nil {
			t.Fatal(err)
		}
		write := func(name, body string) {
			if err := os.WriteFile(filepath.Join(dl, name), []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		write(ver+".mod", m.gomod)
		write(ver+".info", `{"Version":"`+ver+`","Time":"2026-01-01T00:00:00Z"}`)
		if !m.full {
			return
		}
		// the source, extracted (what a download leaves) and zipped (what the
		// download cache keeps)
		dst := filepath.Join(cache, filepath.FromSlash(path)+"@"+ver)
		for n, b := range files {
			p := filepath.Join(dst, filepath.FromSlash(n))
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(b), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		zf, err := os.Create(filepath.Join(dl, ver+".zip"))
		if err != nil {
			t.Fatal(err)
		}
		zw := zip.NewWriter(zf)
		for n, b := range files {
			w, err := zw.Create(path + "@" + ver + "/" + n)
			if err != nil {
				t.Fatal(err)
			}
			w.Write([]byte(b))
		}
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		if err := zf.Close(); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dl, "list"), []byte(ver+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// the file proxy, for the eval where the cache is complete
	pv := filepath.Join(proxy, filepath.FromSlash(path), "@v")
	if err := os.MkdirAll(pv, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pv, ver+".mod"), []byte(m.gomod), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pv, ver+".info"), []byte(`{"Version":"`+ver+`","Time":"2026-01-01T00:00:00Z"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pv, "list"), []byte(ver+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if m.full {
		zf, err := os.Create(filepath.Join(pv, ver+".zip"))
		if err != nil {
			t.Fatal(err)
		}
		zw := zip.NewWriter(zf)
		for n, b := range files {
			w, err := zw.Create(path + "@" + ver + "/" + n)
			if err != nil {
				t.Fatal(err)
			}
			w.Write([]byte(b))
		}
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		if err := zf.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

// seedXsys copies the real golang.org/x/sys@ver out of the module cache into
// cache, with its download entries.
func seedXsys(t *testing.T, cache, ver string) {
	t.Helper()
	realmc, err := exec.Command("go", "env", "GOMODCACHE").Output()
	if err != nil {
		t.Fatal(err)
	}
	rc := strings.TrimSpace(string(realmc))
	src := filepath.Join(rc, "golang.org", "x", "sys@"+ver)
	if _, err := os.Stat(filepath.Join(src, "unix")); err != nil {
		t.Skipf("golang.org/x/sys@%s is not in the module cache", ver)
	}
	// not cp -r: the module cache is read-only, and so would the copy be,
	// which t.TempDir's cleanup cannot remove unless it runs as root
	if err := os.CopyFS(filepath.Join(cache, "golang.org", "x", "sys@"+ver), os.DirFS(src)); err != nil {
		t.Fatalf("copy %s: %v", src, err)
	}
	dl := filepath.Join(cache, "cache", "download", "golang.org", "x", "sys", "@v")
	if err := os.MkdirAll(dl, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, e := range []string{"zip", "mod", "info"} {
		b, err := os.ReadFile(filepath.Join(rc, "cache", "download", "golang.org", "x", "sys", "@v", ver+"."+e))
		if err != nil {
			t.Skipf("golang.org/x/sys@%s has no .%s in the module cache", ver, e)
		}
		if err := os.WriteFile(filepath.Join(dl, ver+"."+e), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// The premise's dependency: imported, go 1.21, and its go.mod requires un1,
// whose go.mod requires un2; nothing imports either, so the build fetches
// none of their go.mods and an offline `go list -m all` fails on them.
const (
	envNewdep = "example.com/envnewdep"
	envUn1    = "example.com/envun1"
	envUn2    = "example.com/envun2"
)

// TestEnvOfflineCompatOverlay (acceptance): with a cache that holds only what
// the build and its tests fetch, eval "$(mangosim env)" still applies the
// overlay, says it read the build list from the packages the build needs, go
// test -exec 'mangosim exec' of the unix.Flock test passes, an eval with the
// full cache writes another compat directory (the key names the way) and
// keeps both, and a second offline eval reuses the first's.
func TestEnvOfflineCompatOverlay(t *testing.T) {
	if testing.Short() {
		t.Skip("builds x/sys for wasip1 and runs go test -exec")
	}
	ver := xsysEnvVersion(t)
	cache := t.TempDir()
	proxy := t.TempDir()
	seedXsys(t, cache, ver)
	seedModule(t, cache, proxy, envNewdep+"@v1.0.0", offSeed{
		gomod: "module " + envNewdep + "\n\ngo 1.21\n\nrequire " + envUn1 + " v1.0.0\n",
		files: map[string]string{"m.go": "package envnewdep\n"},
		full:  true,
	})
	seedModule(t, "", proxy, envUn1+"@v1.0.0", offSeed{
		gomod: "module " + envUn1 + "\n\ngo 1.21\n\nrequire " + envUn2 + " v1.0.0\n",
	})
	seedModule(t, "", proxy, envUn2+"@v1.0.0", offSeed{
		gomod: "module " + envUn2 + "\n\ngo 1.21\n",
	})
	// the mangosim binary builds from the repository's own module and cache:
	// build it before this test's env takes over
	bin := buildMangosim(t)
	t.Setenv("GOMODCACHE", cache)
	offlineEnv(t)
	dir := t.TempDir()
	files := map[string]string{
		"go.mod":        "module offenvmod\n\ngo 1.24\n\nrequire (\n\tgolang.org/x/sys " + ver + "\n\t" + envNewdep + " v1.0.0\n)\n",
		"m.go":          "package offenvmod\n\nimport (\n\t_ \"golang.org/x/sys/unix\"\n\t_ \"" + envNewdep + "\"\n)\n",
		"flock_test.go": "package offenvmod\n\nimport (\n\t\"os\"\n\t\"path/filepath\"\n\t\"testing\"\n\n\t\"golang.org/x/sys/unix\"\n)\n\nfunc TestFlock(t *testing.T) {\n\tf, err := os.Create(filepath.Join(t.TempDir(), \"lock\"))\n\tif err != nil {\n\t\tt.Fatal(err)\n\t}\n\tdefer f.Close()\n\tfd := int(f.Fd())\n\tif err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {\n\t\tt.Fatalf(\"Flock(LOCK_EX|LOCK_NB): %v\", err)\n\t}\n\tif err := unix.Flock(fd, unix.LOCK_UN); err != nil {\n\t\tt.Fatalf(\"Unlock: %v\", err)\n\t}\n}\n",
	}
	for n, b := range files {
		if err := os.WriteFile(filepath.Join(dir, n), []byte(b), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// the premise: the build never fetched the go.mod of a module that only
	// envnewdep's graph names, so go list -m all cannot read offline
	if _, err := os.Stat(filepath.Join(cache, "cache", "download", "example.com", "envun1", "@v", "v1.0.0.mod")); !os.IsNotExist(err) {
		t.Fatalf("the premise moved: the build fetched %s's go.mod (%v)", envUn1, err)
	}
	rc, so, se := runEnv(t, dir)
	if rc != 0 {
		t.Fatalf("mangosim env: exit %d\n%s%s", rc, so, se)
	}
	gf := envVars(t, so)["GOFLAGS"]
	if !strings.Contains(so, "# mangosim env: compat overlay for golang.org/x/sys@"+ver) {
		t.Errorf("no compat comment:\n%s", so)
	}
	// the one note that says the second way was used, on stderr
	note := "# mangosim env: compat read the modules from the packages the build needs, because go list -m all failed:"
	if !strings.Contains(se, note) || !strings.Contains(se, "module lookup disabled by GOPROXY=off") {
		t.Errorf("stderr without the note:\n%s", se)
	}
	if !strings.Contains(gf, "-modfile=") || !strings.Contains(gf, "-overlay=") {
		t.Errorf("GOFLAGS %q lacks the overlay flags", gf)
	}
	cdir := compatDirOf(t, gf)
	out, ok := evalGoTest(t, dir, so, bin, t.TempDir(), "-v", "-run", "TestFlock", ".")
	if !ok || !strings.Contains(out, "--- PASS: TestFlock") {
		t.Fatalf("with compat offline: want TestFlock to pass\n%s", out)
	}
	// the way is in the key: with the cache complete another compat
	// directory is written, and the offline one is pruned — the online eval
	// keys the second way by the modules an offline listing finds, which it
	// cannot know, so it keeps only its own and says the offline directory
	// went
	mdir := moduleCopies(t, dir) // exactly one so far
	t.Setenv("GOPROXY", "file://"+filepath.ToSlash(proxy))
	soOn, seOn := runEnvOnce(t, dir)
	if strings.Contains(seOn, "packages the build needs") || strings.Contains(soOn, "packages the build needs") {
		t.Errorf("the online eval says the second way was used:\n%s\n%s", soOn, seOn)
	}
	dirs, err := filepath.Glob(filepath.Join(dir, compatSubdir, "compat-*"))
	if err != nil || len(dirs) != 1 || dirs[0] == mdir {
		t.Fatalf("after the online eval: compat dirs %v (had %s) (%v), want one, this eval's", dirs, mdir, err)
	}
	if _, err := os.Stat(mdir); !os.IsNotExist(err) {
		t.Errorf("the offline directory survived the online eval: %v", err)
	}
	if !strings.Contains(seOn, "removed the compat overlay of an earlier go.mod") {
		t.Errorf("the online eval pruned the offline directory without the note:\n%s", seOn)
	}
	if cdirOn := compatDirOf(t, envVars(t, soOn)["GOFLAGS"]); cdirOn == cdir {
		t.Errorf("the online eval reused the offline cache directory %s", cdir)
	}
	// the online eval's -mod=mod sum completion fetched the graph's go.mods
	// into the cache; drop them, so the third eval reads offline again
	for _, name := range []string{"envun1", "envun2"} {
		d := filepath.Join(cache, "cache", "download", "example.com", name)
		if err := filepath.WalkDir(d, func(p string, de os.DirEntry, err error) error {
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
		if err := os.RemoveAll(d); err != nil {
			t.Fatal(err)
		}
	}
	// a second offline eval reuses the offline directory and says the note
	// again; it keeps the online directory beside its own, whose key covers
	// no module list, so an offline eval knows it
	t.Setenv("GOPROXY", "off")
	rc2, so2, se2 := runEnv(t, dir)
	if rc2 != 0 {
		t.Fatalf("mangosim env: exit %d\n%s%s", rc2, so2, se2)
	}
	if cdir2 := compatDirOf(t, envVars(t, so2)["GOFLAGS"]); cdir2 != cdir {
		t.Errorf("the second offline eval made %s, want %s", cdir2, cdir)
	}
	if !strings.Contains(so2, "compat overlay for golang.org/x/sys@"+ver) {
		t.Errorf("the cached eval lost its comment:\n%s", so2)
	}
	if !strings.Contains(se2, note) {
		t.Errorf("the cached eval lost the note:\n%s", se2)
	}
	dirs, err = filepath.Glob(filepath.Join(dir, compatSubdir, "compat-*"))
	if err != nil || len(dirs) != 2 || !slices.Contains(dirs, mdir) {
		t.Errorf("after the offline eval: compat dirs %v (had %s) (%v), want two, this and the online one", dirs, mdir, err)
	}
}

// With nothing to patch the env applies no overlay and still says the build
// list was read from the packages the build needs: the note is not a sign
// that an overlay was.
func TestEnvOfflineNoOverlay(t *testing.T) {
	if testing.Short() {
		t.Skip("runs go list over a seeded module cache")
	}
	ver := xsysEnvVersion(t)
	cache := t.TempDir()
	proxy := t.TempDir()
	seedXsys(t, cache, ver)
	seedModule(t, cache, proxy, envNewdep+"@v1.0.0", offSeed{
		gomod: "module " + envNewdep + "\n\ngo 1.21\n\nrequire " + envUn1 + " v1.0.0\n",
		files: map[string]string{"m.go": "package envnewdep\n"},
		full:  true,
	})
	seedModule(t, "", proxy, envUn1+"@v1.0.0", offSeed{gomod: "module " + envUn1 + "\n\ngo 1.21\n"})
	// the mangosim binary builds from the repository's own module and cache:
	// build it before this test's env takes over
	t.Setenv("GOMODCACHE", cache)
	offlineEnv(t)
	dir := t.TempDir()
	for n, b := range map[string]string{
		"go.mod": "module offnone\n\ngo 1.24\n\nrequire " + envNewdep + " v1.0.0\n",
		"m.go":   "package offnone\n\nimport _ \"" + envNewdep + "\"\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte(b), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	rc, so, se := runEnv(t, dir)
	if rc != 0 {
		t.Fatalf("mangosim env: exit %d\n%s%s", rc, so, se)
	}
	if strings.Contains(so, "-modfile=") || strings.Contains(so, "compat overlay for") {
		t.Errorf("an overlay was applied with nothing to patch:\n%s", so)
	}
	if !strings.Contains(se, "compat read the modules from the packages the build needs, because go list -m all failed") {
		t.Errorf("stderr without the note:\n%s", se)
	}
	if _, err := os.Stat(filepath.Join(dir, compatSubdir)); !os.IsNotExist(err) {
		t.Errorf(".mangosim left behind: %v", err)
	}
}

// When neither way reads the build list (a module the build needs is not in
// the cache) the eval says so and goes on without the overlay: the shell still
// gets its other settings, as it did when `go list -m all` alone was tried.
func TestEnvOfflineModuleMissing(t *testing.T) {
	if testing.Short() {
		t.Skip("runs go list over a seeded module cache")
	}
	ver := xsysEnvVersion(t)
	t.Setenv("GOMODCACHE", t.TempDir()) // x/sys is not in it
	offlineEnv(t)
	dir := t.TempDir()
	for n, b := range map[string]string{
		"go.mod": "module offmissing\n\ngo 1.24\n\nrequire golang.org/x/sys " + ver + "\n",
		"m.go":   "package offmissing\n\nimport _ \"golang.org/x/sys/unix\"\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte(b), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	so, se := runEnvOnce(t, dir)
	if gf := envVars(t, so)["GOFLAGS"]; strings.Contains(gf, "-modfile=") {
		t.Errorf("GOFLAGS %q names an overlay no build list was read for", gf)
	}
	for _, want := range []string{
		"# mangosim env: compat overlay not applied: go list -m all",
		"the packages the build needs do not read either",
		"golang.org/x/sys/unix",
		"run go mod download (or go mod vendor) once where there is a network and eval again",
	} {
		if !strings.Contains(se, want) {
			t.Errorf("stderr without %q:\n%s", want, se)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, compatSubdir)); !os.IsNotExist(err) {
		t.Errorf(".mangosim left behind: %v", err)
	}
}

// A vendored module on a machine with no network and an empty module cache:
// neither way can read a build list there, and neither is asked to, because
// the modules come from vendor/modules.txt. The overlay applies, with no note.
func TestEnvOfflineVendored(t *testing.T) {
	if testing.Short() {
		t.Skip("vendors golang.org/x/sys")
	}
	ver := xsysEnvVersion(t)
	offlineEnv(t)
	dir := xsysFixture(t, t.TempDir(), "v", ver)
	for _, args := range [][]string{{"mod", "tidy"}, {"mod", "vendor"}} {
		c := exec.Command("go", args...)
		c.Dir = dir
		c.Env = append(os.Environ(), "GOFLAGS=")
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("go %v: %v\n%s", args, err, out)
		}
	}
	t.Setenv("GOFLAGS", "")
	t.Setenv("GOMODCACHE", t.TempDir())
	so, se := runEnvOnce(t, dir)
	if se != "" {
		t.Errorf("stderr of a vendored eval:\n%s", se)
	}
	if !strings.Contains(so, "compat overlay for golang.org/x/sys@"+ver) || !strings.Contains(envVars(t, so)["GOFLAGS"], "-overlay=") {
		t.Errorf("the vendored module got no overlay:\n%s", so)
	}
}

// runEnvOnce is runEnv with its exit code checked.
func runEnvOnce(t *testing.T, dir string) (string, string) {
	t.Helper()
	rc, so, se := runEnv(t, dir)
	if rc != 0 {
		t.Fatalf("mangosim env: exit %d\n%s%s", rc, so, se)
	}
	return so, se
}

// compatDirOf is the compat cache directory the env output's -modfile names.
func compatDirOf(t *testing.T, gf string) string {
	t.Helper()
	re := regexp.MustCompile(`-modfile=(\S+)`)
	mf := re.FindStringSubmatch(gf)
	if mf == nil {
		t.Fatalf("GOFLAGS %q has no -modfile", gf)
	}
	return filepath.Dir(mf[1])
}

// envB is the module the second eval's import names: required by go.mod from
// the start, its source in the cache, imported by no file of the first eval.
const envB = "example.com/envb"

// The second way's key covers the modules its listings found: offline, go.mod
// requires a and b and the code imports a, and the eval applies the overlay;
// then the code imports b and go.mod is unchanged, and the next eval is
// another compat directory. A cache hit of the first would leave b out of the
// build the overlay is written for.
func TestEnvOfflineImportChangesKey(t *testing.T) {
	if testing.Short() {
		t.Skip("runs go list over a seeded module cache")
	}
	ver := xsysEnvVersion(t)
	cache := t.TempDir()
	proxy := t.TempDir()
	seedXsys(t, cache, ver)
	seedModule(t, cache, proxy, envNewdep+"@v1.0.0", offSeed{
		gomod: "module " + envNewdep + "\n\ngo 1.21\n\nrequire " + envUn1 + " v1.0.0\n",
		files: map[string]string{"m.go": "package envnewdep\n"},
		full:  true,
	})
	seedModule(t, cache, proxy, envB+"@v1.0.0", offSeed{
		gomod: "module " + envB + "\n\ngo 1.21\n",
		files: map[string]string{"m.go": "package envb\n"},
		full:  true,
	})
	seedModule(t, "", proxy, envUn1+"@v1.0.0", offSeed{
		gomod: "module " + envUn1 + "\n\ngo 1.21\n\nrequire " + envUn2 + " v1.0.0\n",
	})
	seedModule(t, "", proxy, envUn2+"@v1.0.0", offSeed{
		gomod: "module " + envUn2 + "\n\ngo 1.21\n",
	})
	// the mangosim binary builds from the repository's own module and cache:
	// build it before this test's env takes over
	t.Setenv("GOMODCACHE", cache)
	offlineEnv(t)
	dir := t.TempDir()
	files := map[string]string{
		"go.mod": "module offimpkey\n\ngo 1.24\n\nrequire (\n\tgolang.org/x/sys " + ver + "\n\t" + envNewdep + " v1.0.0\n\t" + envB + " v1.0.0\n)\n",
		"m.go":   "package offimpkey\n\nimport (\n\t_ \"golang.org/x/sys/unix\"\n\t_ \"" + envNewdep + "\"\n)\n",
	}
	for n, b := range files {
		if err := os.WriteFile(filepath.Join(dir, n), []byte(b), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	rc, so, se := runEnv(t, dir)
	if rc != 0 {
		t.Fatalf("mangosim env: exit %d\n%s%s", rc, so, se)
	}
	gf := envVars(t, so)["GOFLAGS"]
	if !strings.Contains(so, "compat overlay for golang.org/x/sys@"+ver) {
		t.Errorf("no compat comment:\n%s", so)
	}
	if !strings.Contains(se, "# mangosim env: compat read the modules from the packages the build needs, because go list -m all failed:") {
		t.Errorf("stderr without the note:\n%s", se)
	}
	cdir := compatDirOf(t, gf)
	mdir := moduleCopies(t, dir)
	// the import, not go.mod: the same go.mod, one more import
	files["m.go"] = "package offimpkey\n\nimport (\n\t_ \"golang.org/x/sys/unix\"\n\t_ \"" + envNewdep + "\"\n\t_ \"" + envB + "\"\n)\n"
	if err := os.WriteFile(filepath.Join(dir, "m.go"), []byte(files["m.go"]), 0o644); err != nil {
		t.Fatal(err)
	}
	rc2, so2, se2 := runEnv(t, dir)
	if rc2 != 0 {
		t.Fatalf("mangosim env: exit %d\n%s%s", rc2, so2, se2)
	}
	if !strings.Contains(se2, "# mangosim env: compat read the modules from the packages the build needs, because go list -m all failed:") {
		t.Errorf("the second eval ran the first way:\n%s", se2)
	}
	if cdir2 := compatDirOf(t, envVars(t, so2)["GOFLAGS"]); cdir2 == cdir {
		t.Errorf("the second eval reused the first's cache directory %s: the import is not in the key", cdir)
	}
	if !strings.Contains(so2, "compat overlay for golang.org/x/sys@"+ver) {
		t.Errorf("the second eval lost its comment:\n%s", so2)
	}
	// its own module copies stand where the new key names them, and the
	// first's are gone (the second eval keeps the online key of this build,
	// which was never written, and its own)
	dirs, err := filepath.Glob(filepath.Join(dir, compatSubdir, "compat-*"))
	if err != nil || len(dirs) != 1 || dirs[0] == mdir {
		t.Errorf("after the second eval: compat dirs %v (had %s) (%v), want the new key's only", dirs, mdir, err)
	}
}
