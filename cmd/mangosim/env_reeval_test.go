package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"go.escoza.com/mangosim/stdoverlay"
)

// userGoflags recovers the caller's GOFLAGS from an eval'd shell's.
func TestEnvUserGoflags(t *testing.T) {
	cache := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cache)
	own := filepath.Join(cache, "mangosim")
	ours := "-mod=readonly -modfile=" + own + "/compat-k/mangosim.mod -overlay=" + own + "/compat-k/merged-1.json -trimpath"
	for _, c := range []struct {
		name, goflags, user, out, want string
	}{
		{"fresh shell", "-mod=mod -tags=a", "", "", "-mod=mod -tags=a"},
		{"eval'd shell", ours, "-mod=readonly -modfile=alt.mod -overlay=u.json", ours, "-mod=readonly -modfile=alt.mod -overlay=u.json"},
		{"eval'd, no user flags", "-trimpath", "", "-trimpath", ""},
		{"edited after eval", ours + " -tags=x", "-mod=readonly -modfile=alt.mod -overlay=u.json", ours, "-modfile=alt.mod -overlay=u.json -mod=readonly -tags=x"},
		{"user's own -trimpath", "-trimpath -overlay=" + own + "/std-1/overlay.json", "-trimpath", "-trimpath -overlay=" + own + "/std-1/overlay.json", "-trimpath"},
		{"older mangosim env, no markers", "-mod=mod -overlay=" + own + "/std-1/overlay.json -trimpath", "", "", "-mod=mod -trimpath"},
		{"cleared after eval", "", "-modfile=my.mod", "-modfile=" + own + "/compat-k/mangosim.mod -overlay=" + own + "/compat-k/merged-1.json -mod=mod -trimpath", ""},
		{"replaced after eval", "-v", "-overlay=u.json -tags=a", "-tags=a -overlay=" + own + "/compat-k/merged-1.json -trimpath", "-v"},
		{"appended after eval", "-tags=a -overlay=" + own + "/compat-k/merged-1.json -trimpath -v", "-overlay=u.json -tags=a", "-tags=a -overlay=" + own + "/compat-k/merged-1.json -trimpath", "-overlay=u.json -tags=a -v"},
		{"-tags appended after eval (the documented re-eval)", "-mod=mod -modfile=" + own + "/compat-k/mangosim.mod -overlay=" + own + "/compat-k/merged-1.json -trimpath -tags=sqlite3_dotlk", "-mod=mod", "-mod=mod -modfile=" + own + "/compat-k/mangosim.mod -overlay=" + own + "/compat-k/merged-1.json -trimpath", "-mod=mod -tags=sqlite3_dotlk"},
		{"mangosim modfile kept, overlay removed", "-mod=readonly -modfile=" + own + "/compat-k/mangosim.mod -trimpath", "-mod=readonly -modfile=alt.mod -overlay=u.json", ours, "-modfile=alt.mod -mod=readonly"},
		{"user overlay outside the cache kept", "-overlay=/elsewhere/mangosim/o.json", "", "", "-overlay=/elsewhere/mangosim/o.json"},
	} {
		env := map[string]string{"GOFLAGS": c.goflags, envUserGoflagsVar: c.user, envGoflagsVar: c.out}
		if got := userGoflags(func(k string) string { return env[k] }, ""); got != c.want {
			t.Errorf("%s: userGoflags = %q, want %q", c.name, got, c.want)
		}
	}
}

// evalInto sets, in the test's environment, what eval "$out" would export
// that mangosim env reads back: GOFLAGS and the two marker variables.
func evalInto(t *testing.T, out string) {
	t.Helper()
	vars := envVars(t, out)
	for _, k := range []string{"GOFLAGS", envUserGoflagsVar, envGoflagsVar} {
		v, ok := vars[k]
		if !ok {
			t.Fatalf("mangosim env exports no %s:\n%s", k, out)
		}
		t.Setenv(k, v)
	}
}

// xsysEnvTwoVersions is two x/sys versions fully in the module cache, or
// skips.
func xsysEnvTwoVersions(t *testing.T) (string, string) {
	t.Helper()
	b, err := exec.Command("go", "env", "GOMODCACHE").Output()
	if err != nil {
		t.Fatal(err)
	}
	mc := strings.TrimSpace(string(b))
	var have []string
	for _, v := range xsysEnvVersions {
		dl := filepath.Join(mc, "cache", "download", "golang.org", "x", "sys", "@v", v)
		_, e1 := os.Stat(dl + ".info")
		_, e2 := os.Stat(dl + ".mod")
		_, e3 := os.Stat(filepath.Join(mc, "golang.org", "x", "sys@"+v, "unix"))
		if e1 == nil && e2 == nil && e3 == nil {
			have = append(have, v)
		}
	}
	if len(have) < 2 {
		t.Skipf("fewer than two golang.org/x/sys of %v fully in the module cache: %v", xsysEnvVersions, have)
	}
	return have[0], have[1]
}

// goListXsys is `go list -m golang.org/x/sys` in dir with the GOFLAGS of
// mangosim env's output out.
func goListXsys(t *testing.T, dir, out string) string {
	t.Helper()
	c := exec.Command("sh", "-c", out+"\nexec go list -m golang.org/x/sys")
	c.Dir = dir
	b, err := c.CombinedOutput()
	if err != nil {
		t.Fatalf("go list -m: %v\n%s", err, b)
	}
	return strings.TrimSpace(string(b))
}

// B1 (review 228): eval "$(mangosim env)" in a shell that has one already
// recomputes from the caller's GOFLAGS: twice gives the same lines, a go.mod
// edit gives the new version's overlay, and copies another shell pruned are
// made again.
func TestEnvCompatReEval(t *testing.T) {
	if testing.Short() {
		t.Skip("copies x/sys twice and runs go test -exec")
	}
	offlineEnv(t)
	v1, v2 := xsysEnvTwoVersions(t)
	dir := xsysFixture(t, t.TempDir(), "m", v1)
	bin := buildMangosim(t)
	so1, gf1, _ := envCompat(t, dir)
	m1 := moduleCopies(t, dir)

	evalInto(t, so1)
	if so, _, _ := envCompat(t, dir); so != so1 {
		t.Errorf("second eval in the same shell:\n%s\nfirst:\n%s", so, so1)
	}

	gm, _ := os.ReadFile(filepath.Join(dir, "go.mod"))
	os.WriteFile(filepath.Join(dir, "go.mod"), []byte(strings.Replace(string(gm), "golang.org/x/sys "+v1, "golang.org/x/sys "+v2, 1)), 0o644)
	so2, gf2, cdir2 := envCompat(t, dir)
	m2 := moduleCopies(t, dir) // and m1 is pruned
	if m2 == m1 || gf2 == gf1 {
		t.Errorf("after the go.mod edit: same copies %v, same GOFLAGS %v", m2 == m1, gf2 == gf1)
	}
	if strings.Count(gf2, "-overlay=") != 1 || strings.Count(gf2, "-modfile=") != 1 || strings.Count(gf2, "-mod=") != 1 {
		t.Errorf("GOFLAGS %q: want one -overlay, one -modfile, one -mod", gf2)
	}
	if !strings.Contains(so2, "compat overlay for golang.org/x/sys@"+v2) {
		t.Errorf("no comment for %s:\n%s", v2, so2)
	}
	var src compatSource
	b, _ := os.ReadFile(filepath.Join(cdir2, "source.json"))
	if err := json.Unmarshal(b, &src); err != nil || src.Modfile != filepath.Join(dir, "go.mod") {
		t.Errorf("source.json: base modfile %q (%v), want go.mod", src.Modfile, err)
	}
	if got, want := goListXsys(t, dir, so2), "golang.org/x/sys "+v2+" => ./"+compatSubdir+"/"+filepath.Base(m2)+"/mod/golang.org/x/sys@"+v2; got != want {
		t.Errorf("go list -m after re-eval: %q, want %q", got, want)
	}

	// Another shell pruned this one's copies: re-eval makes them again.
	evalInto(t, so2)
	os.RemoveAll(m2)
	so3, _, _ := envCompat(t, dir)
	if so3 != so2 {
		t.Errorf("re-eval after the prune:\n%s\nbefore:\n%s", so3, so2)
	}
	if moduleCopies(t, dir) != m2 {
		t.Errorf("copies not made again at %s", m2)
	}
	out, ok := evalGoTest(t, dir, so3, bin, t.TempDir(), "-run", "TestFlock", ".")
	if !ok || !regexp.MustCompile(`(?m)^ok\s+xsysmod\b`).MatchString(out) {
		t.Fatalf("go test after re-eval: want ok\n%s", out)
	}
}

// The caller's own -modfile and -overlay, set before the first eval, are
// still the base modfile and merged in after a second one, and a flag added
// to GOFLAGS between the two is kept.
func TestEnvCompatReEvalKeepsUserFlags(t *testing.T) {
	if testing.Short() {
		t.Skip("copies x/sys")
	}
	offlineEnv(t)
	ver := xsysEnvVersion(t)
	dir := xsysFixture(t, t.TempDir(), "m", ver)
	gm, _ := os.ReadFile(filepath.Join(dir, "go.mod"))
	os.WriteFile(filepath.Join(dir, "alt.mod"), append(gm, []byte("// alt\n")...), 0o644)
	user := filepath.Join(dir, "extra.go")
	uj, _ := json.Marshal(struct{ Replace map[string]string }{map[string]string{user: filepath.Join(dir, "extra_src.go")}})
	os.WriteFile(filepath.Join(dir, "u.json"), uj, 0o644)
	t.Setenv("GOFLAGS", "-mod=mod -modfile=alt.mod -overlay=u.json")
	so1, gf1, _ := envCompat(t, dir)

	evalInto(t, so1)
	if so, _, _ := envCompat(t, dir); so != so1 {
		t.Errorf("second eval:\n%s\nfirst:\n%s", so, so1)
	}
	if v := envVars(t, so1)[envUserGoflagsVar]; v != "-mod=mod -modfile=alt.mod -overlay=u.json" {
		t.Errorf("%s = %q", envUserGoflagsVar, v)
	}

	t.Setenv("GOFLAGS", gf1+" -tags=extra")
	_, gf, cdir := envCompat(t, dir)
	if !strings.Contains(gf, "-tags=extra") || strings.Count(gf, "-modfile=") != 1 || strings.Count(gf, "-overlay=") != 1 {
		t.Errorf("GOFLAGS %q: want -tags=extra kept, one -modfile, one -overlay", gf)
	}
	var src compatSource
	b, _ := os.ReadFile(filepath.Join(cdir, "source.json"))
	if json.Unmarshal(b, &src); src.Modfile != filepath.Join(dir, "alt.mod") {
		t.Errorf("base modfile %q, want alt.mod", src.Modfile)
	}
	ov := regexp.MustCompile(`-overlay=(\S+)`).FindStringSubmatch(gf)[1]
	var js struct{ Replace map[string]string }
	mb, _ := os.ReadFile(ov)
	if json.Unmarshal(mb, &js); js.Replace[user] == "" {
		t.Errorf("merged overlay %s lacks the caller's %s", ov, user)
	}
}

// Concurrent mangosim env runs on a fresh cache all succeed and agree (the
// standard-library directory is written under a lock).
func TestEnvStdConcurrent(t *testing.T) {
	if testing.Short() {
		t.Skip("writes the standard library overlay")
	}
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	sets, err := stdSets(defaultStd)
	if err != nil {
		t.Fatal(err)
	}
	const n = 6
	var wg sync.WaitGroup
	bs := make([]stdoverlay.Build, n)
	errs := make([]error, n)
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			bs[i], errs[i] = stdEnvBuild(sets, "")
		}(i)
	}
	close(start)
	wg.Wait()
	for i := 0; i < n; i++ {
		if errs[i] != nil {
			t.Errorf("run %d: %v", i, errs[i])
		} else if fmt.Sprint(bs[i]) != fmt.Sprint(bs[0]) {
			t.Errorf("run %d: %+v, run 0: %+v", i, bs[i], bs[0])
		}
	}
	if t.Failed() {
		return
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(bs[0].Overlay), "complete")); err != nil {
		t.Errorf("no stamp: %v", err)
	}
	var ov struct{ Replace map[string]string }
	b, _ := os.ReadFile(bs[0].Overlay)
	if err := json.Unmarshal(b, &ov); err != nil || len(ov.Replace) == 0 {
		t.Fatalf("overlay %s: %v, %d entries", bs[0].Overlay, err, len(ov.Replace))
	}
	for _, f := range ov.Replace {
		if _, err := os.Stat(f); err != nil {
			t.Errorf("overlay file: %v", err)
		}
	}
}

// B2 (review 228): the guest's disk does not have .mangosim, and what is in it
// does not change mount_sha256.
func TestSnapshotSkipsMangosimDir(t *testing.T) {
	dir := t.TempDir()
	write := func(rel, s string) {
		p := filepath.Join(dir, rel)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module m\n")
	write(compatSubdir+"/compat-1/mod/x.go", "package x\n")
	m1, err := snapshotDir(dir, dir, "", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range m1.files {
		if strings.Contains(f.Path, "/"+compatSubdir) {
			t.Errorf("guest sees %s", f.Path)
		}
	}
	write(compatSubdir+"/compat-1/mod/x.go", "package x // edited\n")
	write(compatSubdir+"/compat-2.tmp-9/y.go", "package y\n")
	m2, err := snapshotDir(dir, dir, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if m2.sha != m1.sha {
		t.Errorf("mount sha256 changed with .mangosim's contents: %s vs %s", m1.sha, m2.sha)
	}
	write("sub/"+compatSubdir+"x", "not ours\n") // only the name .mangosim is skipped
	if m3, _ := snapshotDir(dir, dir, "", ""); m3.sha == m1.sha {
		t.Errorf("mount sha256 did not change with the package's own files")
	}
}
