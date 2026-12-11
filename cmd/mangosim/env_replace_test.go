package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// xsysInCache skips unless every x/sys version of vers is in the module
// cache with what an offline go list -m needs (as xsysEnvVersion checks).
func xsysInCache(t *testing.T, vers ...string) {
	t.Helper()
	b, err := exec.Command("go", "env", "GOMODCACHE").Output()
	if err != nil {
		t.Fatal(err)
	}
	mc := strings.TrimSpace(string(b))
	for _, v := range vers {
		dl := filepath.Join(mc, "cache", "download", "golang.org", "x", "sys", "@v", v)
		_, e1 := os.Stat(dl + ".info")
		_, e2 := os.Stat(dl + ".mod")
		_, e3 := os.Stat(filepath.Join(mc, "golang.org", "x", "sys@"+v, "unix"))
		if e1 != nil || e2 != nil || e3 != nil {
			t.Skipf("golang.org/x/sys@%s is not fully in the module cache", v)
		}
	}
}

// Bug hunt 2026-11-03 (was TestBughuntKeyMissesReplacedDirGoMod): a replace
// to a local directory pulls that directory's go.mod requirements into the
// build list. Editing them changes which x/sys version is built, so the
// compat key must change with them: mangosim env makes a new compat directory
// that patches the new version, and mangosim exec, run in the shell of the
// first eval, says that env is stale, naming ../lib/go.mod.
func TestEnvKeyCoversReplacedDirGoMod(t *testing.T) {
	offlineEnv(t)
	xsysInCache(t, "v0.13.0", "v0.15.0")
	root := t.TempDir()
	lib := filepath.Join(root, "lib")
	m := filepath.Join(root, "m")
	os.MkdirAll(lib, 0o755)
	os.MkdirAll(m, 0o755)
	writeLib := func(ver string) {
		os.WriteFile(filepath.Join(lib, "go.mod"), []byte("module example.com/lib\n\ngo 1.24\n\nrequire golang.org/x/sys "+ver+"\n"), 0o644)
	}
	writeLib("v0.13.0")
	os.WriteFile(filepath.Join(lib, "lib.go"), []byte("package lib\n\nimport _ \"golang.org/x/sys/unix\"\n"), 0o644)
	os.WriteFile(filepath.Join(m, "go.mod"), []byte("module m\n\ngo 1.24\n\nrequire example.com/lib v0.0.0\n\nreplace example.com/lib => ../lib\n"), 0o644)
	os.WriteFile(filepath.Join(m, "m.go"), []byte("package m\n\nimport _ \"example.com/lib\"\n"), 0o644)

	source := func(cdir string) compatSource {
		t.Helper()
		var src compatSource
		b, err := os.ReadFile(filepath.Join(cdir, "source.json"))
		if err != nil || json.Unmarshal(b, &src) != nil {
			t.Fatalf("source.json in %s: %v", cdir, err)
		}
		return src
	}
	_, gf1, cdir1 := envCompat(t, m)
	src1 := source(cdir1)
	if a := strings.Join(src1.Applied, ","); a != "golang.org/x/sys@v0.13.0" {
		t.Fatalf("first env applied %q", a)
	}
	if len(src1.Replaced) != 1 || src1.Replaced[0].Path != "../lib" || src1.Replaced[0].Dir != lib || src1.Replaced[0].ModSHA256 == "" || src1.Replaced[0].SumSHA256 != "" {
		t.Errorf("source.json replaced %+v, want ../lib (%s) with a go.mod hash and no go.sum", src1.Replaced, lib)
	}
	// A binary built in the first env's shell, as its build info records it.
	bin1 := binWith("golang.org/x/sys@v0.13.0 => ./.mangosim/compat-" + src1.Key + "/mod/golang.org/x/sys@v0.13.0")
	env1 := func(k string) string {
		if k == "GOFLAGS" {
			return gf1
		}
		return ""
	}
	if x := execCompat(bin1, env1, ""); x.stale {
		t.Errorf("before the edit: mangosim exec says stale (%s)", x.changed)
	}

	writeLib("v0.15.0")
	if x := execCompat(bin1, env1, ""); !x.stale || x.changed != "../lib/go.mod" {
		t.Errorf("after editing ../lib/go.mod: mangosim exec stale %v (changed %q), want stale with ../lib/go.mod", x.stale, x.changed)
	}
	_, gf, cdir2 := envCompat(t, m)
	if cdir2 == cdir1 {
		t.Errorf("mangosim env reused %s after ../lib/go.mod changed", cdir1)
	}
	if a := strings.Join(source(cdir2).Applied, ","); a != "golang.org/x/sys@v0.15.0" {
		t.Errorf("second env applied %q, want golang.org/x/sys@v0.15.0", a)
	}
	c := exec.Command("go", "list", "-m", "-json", "golang.org/x/sys")
	c.Dir = m
	c.Env = append(os.Environ(), "GOFLAGS="+gf)
	out, err := c.CombinedOutput()
	if err != nil {
		t.Fatalf("go list: %v\n%s", err, out)
	}
	var lm struct {
		Version string
		Replace *struct{ Path string }
	}
	json.Unmarshal(out, &lm)
	if lm.Version != "v0.15.0" || lm.Replace == nil {
		t.Errorf("build list x/sys %s, replaced %v: want v0.15.0 replaced by the compat copy (GOFLAGS %s)", lm.Version, lm.Replace != nil, gf)
	}

	// A go.sum appearing in the replaced directory is an edit too.
	os.WriteFile(filepath.Join(lib, "go.sum"), []byte("x\n"), 0o644)
	if x := execCompat(bin1, env1, ""); x.changed != "../lib/go.mod and ../lib/go.sum" {
		t.Errorf("after ../lib/go.sum appeared: mangosim exec changed %q", x.changed)
	}
	if _, _, cdir3 := envCompat(t, m); cdir3 == cdir2 {
		t.Errorf("mangosim env reused %s after ../lib/go.sum appeared", cdir2)
	}
}

// Bug hunt 2026-11-03 (was TestBughuntEnvCacheDirSpace): with a space in
// the user cache dir, where -overlay and -modfile point, the GOFLAGS mangosim
// env would print name files that are not there. It fails instead, exit 2
// with no export line, and the message names the cache dir.
func TestEnvCacheDirSpace(t *testing.T) {
	offlineEnv(t)
	cache := filepath.Join(t.TempDir(), "my cache")
	t.Setenv("XDG_CACHE_HOME", cache)
	ver := xsysEnvVersion(t)
	dir := xsysFixture(t, t.TempDir(), "m", ver)
	for _, args := range [][]string{nil, {"-compat", "none"}} {
		rc, so, se := runEnv(t, dir, args...)
		if rc != 2 || strings.Contains(so, "export ") || !strings.Contains(se, `cache dir "`+cache+`"`) || !strings.Contains(se, "white space") {
			t.Errorf("mangosim env %v with cache dir %q: exit %d, want 2 with a message naming it\nstdout %s\nstderr %s", args, cache, rc, so, se)
		}
	}
}

// Negative test for goflagsPathError: a module directory with a space, or
// reached through a symlink, is not in GOFLAGS (mangosim env's files are in the
// cache dir), so mangosim env still works there, and the flags it prints build
// the fixture for wasip1.
func TestEnvModuleDirSpaceSymlink(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the fixture for wasip1")
	}
	offlineEnv(t)
	ver := xsysEnvVersion(t)
	parent := filepath.Join(t.TempDir(), "with space")
	os.MkdirAll(parent, 0o755)
	real := xsysFixture(t, parent, "m", ver)
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, dir string }{{"space", real}, {"symlink", link}} {
		_, gf, _ := envCompat(t, tc.dir)
		c := exec.Command("go", "test", "-c", "-o", os.DevNull, ".")
		c.Dir = tc.dir
		c.Env = append(os.Environ(), "GOFLAGS="+gf, "GOOS=wasip1", "GOARCH=wasm", "PWD="+tc.dir)
		if out, err := c.CombinedOutput(); err != nil {
			t.Errorf("%s: go test -c with mangosim env's flags: %v\n%s\nGOFLAGS=%s", tc.name, err, out, gf)
		}
	}
}

// goflagsPathError rejects only a path with white space that GOFLAGS holds.
func TestGoflagsPathError(t *testing.T) {
	cache := filepath.Join(t.TempDir(), "c d")
	t.Setenv("XDG_CACHE_HOME", cache)
	inCache := filepath.Join(cache, "mangosim", "std-x", "overlay.json")
	other := "/x y/overlay.json"
	ok := "/xy/overlay.json"
	for _, tc := range []struct {
		goflags string
		paths   []string
		want    string // in the error; "" for none
	}{
		{"-overlay=" + ok + " -trimpath", []string{ok}, ""},
		{"", nil, ""},
		{"-overlay=" + inCache + " -trimpath", []string{"", inCache}, `user cache dir "` + cache + `"`},
		{"-modfile=" + other + " -overlay=" + ok, []string{ok, other}, `"` + other + `"`},
		{"-overlay=" + ok, []string{other, ok}, ""}, // not in GOFLAGS (merged into ok)
		{"-overlay=/t\tb", []string{"/t\tb"}, "white space"},
		{"-overlay=/t\nb", []string{"/t\nb"}, "white space"},
		{"-overlay=/t\u00a0b", []string{"/t\u00a0b"}, "white space"}, // no-break space
		{"-overlay=/t\u2003b", []string{"/t\u2003b"}, "white space"}, // em space
		{"-overlay=/t\u0085b", []string{"/t\u0085b"}, "white space"}, // next line
	} {
		err := goflagsPathError(tc.goflags, tc.paths...)
		switch {
		case tc.want == "" && err != nil:
			t.Errorf("%q %q: %v, want nil", tc.goflags, tc.paths, err)
		case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
			t.Errorf("%q %q: %v, want an error with %q", tc.goflags, tc.paths, err, tc.want)
		}
	}
}
