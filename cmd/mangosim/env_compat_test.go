package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"

	"go.escoza.com/mangosim/compat"
	"go.escoza.com/mangosim/stdoverlay"
)

// xsysEnvVersions are the golang.org/x/sys versions the compat env tests can
// use: the first one fully in the module cache is taken. They predate
// v0.31.0, so unix has no file for wasip1 at all, and without the overlay go
// test ends [setup failed] (build constraints exclude all Go files), as for
// ristretto's TestDropUpdates; since v0.31.0 vgetrandom_unsupported.go builds
// for wasip1 and the failure is "undefined: unix.Flock" instead.
var xsysEnvVersions = []string{"v0.15.0", "v0.13.0", "v0.0.0-20220715151400-c0bba94af5f8", "v0.0.0-20191026070338-33540a1f6037"}

// xsysEnvVersion is an x/sys version in the module cache with what an
// offline go list -m needs (.info, .mod and the source), or skips.
func xsysEnvVersion(t *testing.T) string {
	t.Helper()
	b, err := exec.Command("go", "env", "GOMODCACHE").Output()
	if err != nil {
		t.Fatal(err)
	}
	mc := strings.TrimSpace(string(b))
	for _, v := range xsysEnvVersions {
		dl := filepath.Join(mc, "cache", "download", "golang.org", "x", "sys", "@v", v)
		_, e1 := os.Stat(dl + ".info")
		_, e2 := os.Stat(dl + ".mod")
		_, e3 := os.Stat(filepath.Join(mc, "golang.org", "x", "sys@"+v, "unix"))
		if e1 == nil && e2 == nil && e3 == nil {
			return v
		}
	}
	t.Skipf("no golang.org/x/sys of %v fully in the module cache", xsysEnvVersions)
	return ""
}

// offlineEnv makes the go command offline, with -mod=mod in GOFLAGS (the
// fixture has no go.sum), and gives the test its own user cache dir.
func offlineEnv(t *testing.T) string {
	t.Helper()
	cache := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cache)
	t.Setenv("GOPROXY", "off")
	t.Setenv("GOSUMDB", "off")
	t.Setenv("GOFLAGS", "-mod=mod")
	return cache
}

// xsysFixture copies testdata/xsysmod to parent/name, its go.mod requiring
// x/sys at ver.
func xsysFixture(t *testing.T, parent, name, ver string) string {
	t.Helper()
	src := filepath.Join(testWd, "testdata", "xsysmod")
	dst := filepath.Join(parent, name)
	err := filepath.WalkDir(src, func(p string, d os.DirEntry, err error) error {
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
		if rel == "go.mod" {
			b = bytes.Replace(b, []byte("golang.org/x/sys v0.15.0"), []byte("golang.org/x/sys "+ver), 1)
		}
		return os.WriteFile(filepath.Join(dst, rel), b, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
	return dst
}

// runEnv runs mangosim env in dir with args and returns its exit code, stdout
// and stderr.
func runEnv(t *testing.T, dir string, args ...string) (int, string, string) {
	t.Helper()
	t.Chdir(dir)
	var so, se bytes.Buffer
	rc := envCmd(args, &so, &se)
	return rc, so.String(), se.String()
}

// envVars is the KEY=VALUE pairs of mangosim env's export lines (comments
// skipped), unquoted by a shell.
func envVars(t *testing.T, out string) map[string]string {
	t.Helper()
	c := exec.Command("sh", "-c", out+"\nenv -0")
	c.Env = []string{"PATH=" + os.Getenv("PATH")}
	b, err := c.Output()
	if err != nil {
		t.Fatalf("sh: %v\n%s", err, out)
	}
	m := map[string]string{}
	for _, kv := range strings.Split(string(b), "\x00") {
		if k, v, ok := strings.Cut(kv, "="); ok {
			m[k] = v
		}
	}
	// MANGOSIM_ENV_GOMOD is set exactly when GOFLAGS has our -modfile: every
	// test that parses mangosim env's output through here holds it to that.
	if !gomodPaired(m["GOFLAGS"], m[envGomodVar]) {
		t.Fatalf("mangosim env's output does not pair %s with its -modfile: GOFLAGS=%q %s=%q\n%s", envGomodVar, m["GOFLAGS"], envGomodVar, m[envGomodVar], out)
	}
	return m
}

// buildMangosim builds the mangosim command into a temporary directory. The
// build is of this repository's module, so it runs without the test's
// GOFLAGS (offlineEnv's -mod=mod would let the go command rewrite
// go.mod; TestMain checks it does not).
func buildMangosim(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "mangosim")
	c := exec.Command("go", "build", "-o", bin, ".")
	c.Dir = testWd
	c.Env = append(os.Environ(), "GOFLAGS=")
	if b, err := c.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, b)
	}
	return bin
}

// evalGoTestCmd builds the command a user runs: envOut evaluated by the shell,
// then `go test -count=1 -exec "<bin> exec" args` in dir. env is appended to
// the test process's environment after MANGOSIM_BIN.
func evalGoTestCmd(dir, envOut, bin string, env []string, args ...string) *exec.Cmd {
	script := envOut + "\nexec go test -count=1 -exec \"$MANGOSIM_BIN exec\" \"$@\"\n"
	c := exec.Command("sh", append([]string{"-c", script, "sh"}, args...)...)
	c.Dir = dir
	c.Env = append(append(os.Environ(), "MANGOSIM_BIN="+bin), env...)
	return c
}

// evalGoTest runs `eval "$envOut"; go test -count=1 -exec "<bin> exec" args`
// in dir in a shell, as a user would, and returns the combined output and
// whether it succeeded.
func evalGoTest(t *testing.T, dir, envOut, bin, out string, args ...string) (string, bool) {
	t.Helper()
	b, err := evalGoTestCmd(dir, envOut, bin, []string{"MANGOSIM_OUT=" + out, "MANGOSIM_SEEDS=1:2", "MANGOSIM_J=2"}, args...).CombinedOutput()
	return string(b), err == nil
}

// The flag arithmetic of mangosim env's GOFLAGS.
func TestEnvGoflags(t *testing.T) {
	std := stdoverlay.Build{Overlay: "/c/std/overlay.json"}
	prep := compat.Prep{Build: compat.Build{Overlay: "/m/.mangosim/compat-k/overlay.json", Modfile: "/m/.mangosim/compat-k/mangosim.mod"}}
	vend := compat.Prep{Build: compat.Build{Overlay: "/m/.mangosim/compat-k/overlay.json"}}
	const merged = "/m/.mangosim/compat-k/merged-x.json"
	for _, c := range []struct {
		name, user string
		std        stdoverlay.Build
		prep       compat.Prep
		merged     string
		want       string
	}{
		{"none", "", stdoverlay.Build{}, compat.Prep{}, "", "-trimpath"},
		{"std only, as before", "-p=2", std, compat.Prep{}, "", "-p=2 -overlay=/c/std/overlay.json -trimpath"},
		{"std only keeps a user overlay", "-overlay=u.json", std, compat.Prep{}, "", "-overlay=u.json -overlay=/c/std/overlay.json -trimpath"},
		{"compat only", "", stdoverlay.Build{}, prep, "", "-modfile=/m/.mangosim/compat-k/mangosim.mod -overlay=/m/.mangosim/compat-k/overlay.json -mod=mod -trimpath"},
		{"compat and std", "-p=2", std, prep, merged, "-p=2 -modfile=/m/.mangosim/compat-k/mangosim.mod -overlay=" + merged + " -mod=mod -trimpath"},
		{"user modfile, overlay and mod", "-mod=readonly -modfile=alt.mod -overlay=u.json -tags=x", std, prep, merged, "-mod=readonly -tags=x -modfile=/m/.mangosim/compat-k/mangosim.mod -overlay=" + merged + " -trimpath"},
		{"double-dash spellings", "--modfile=alt.mod --overlay=u.json --mod=vendor", std, prep, merged, "--mod=vendor -modfile=/m/.mangosim/compat-k/mangosim.mod -overlay=" + merged + " -trimpath"},
		{"user trimpath=false kept", "-trimpath=false", std, prep, merged, "-trimpath=false -modfile=/m/.mangosim/compat-k/mangosim.mod -overlay=" + merged + " -mod=mod"},
		{"vendor tree: no modfile, user's kept", "-modfile=alt.mod", std, vend, merged, "-modfile=alt.mod -overlay=" + merged + " -trimpath"},
	} {
		if got := envGoflags(c.user, c.std, c.prep, c.merged, ""); got != c.want {
			t.Errorf("%s: envGoflags(%q) =\n %q, want\n %q", c.name, c.user, got, c.want)
		}
	}
}

func TestEnvDropHasFlag(t *testing.T) {
	for _, c := range []struct {
		in, name, drop string
		has            bool
	}{
		{"", "mod", "", false},
		{"-mod=mod", "mod", "", true},
		{"-modfile=x -mod=mod", "mod", "-modfile=x", true},
		{"-modfile=x -mod=mod", "modfile", "-mod=mod", true},
		{" -a  --overlay=o.json -b ", "overlay", "-a -b", true},
		{"-overlay=a -overlay=b", "overlay", "", true},
		{"-modcacherw", "mod", "-modcacherw", false},
		{"modfile=x", "modfile", "modfile=x", false},
	} {
		if got := dropFlag(c.in, c.name); got != c.drop {
			t.Errorf("dropFlag(%q, %s) = %q, want %q", c.in, c.name, got, c.drop)
		}
		if got := hasFlag(c.in, c.name); got != c.has {
			t.Errorf("hasFlag(%q, %s) = %v, want %v", c.in, c.name, got, c.has)
		}
	}
	if v, _ := flagValue("-overlay=a --overlay=b", "overlay"); v != "b" {
		t.Errorf("flagValue: %q, want the last, b", v)
	}
}

// The compat key covers every input of compat.Prepare and no absolute path.
func TestEnvCompatKey(t *testing.T) {
	base := compatKey("go1.27.3", "go.mod", []byte("module m\n"), []byte("sum\n"), compat.Settings{}, nil, nil, "")
	if len(base) != 16 {
		t.Fatalf("key %q", base)
	}
	if again := compatKey("go1.27.3", "go.mod", []byte("module m\n"), []byte("sum\n"), compat.Settings{}, nil, nil, ""); again != base {
		t.Errorf("key not stable: %s %s", base, again)
	}
	for name, k := range map[string]string{
		"go.mod":       compatKey("go1.27.3", "go.mod", []byte("module m\n// x\n"), []byte("sum\n"), compat.Settings{}, nil, nil, ""),
		"go.sum":       compatKey("go1.27.3", "go.mod", []byte("module m\n"), []byte("sum2\n"), compat.Settings{}, nil, nil, ""),
		"no go.sum":    compatKey("go1.27.3", "go.mod", []byte("module m\n"), nil, compat.Settings{}, nil, nil, ""),
		"go version":   compatKey("go1.27.4", "go.mod", []byte("module m\n"), []byte("sum\n"), compat.Settings{}, nil, nil, ""),
		"modfile path": compatKey("go1.27.3", "alt.mod", []byte("module m\n"), []byte("sum\n"), compat.Settings{}, nil, nil, ""),
		"-mod":         compatKey("go1.27.3", "go.mod", []byte("module m\n"), []byte("sum\n"), compat.Settings{Mod: "readonly"}, nil, nil, ""),
		"-tags":        compatKey("go1.27.3", "go.mod", []byte("module m\n"), []byte("sum\n"), compat.Settings{Tags: "gccgo"}, nil, nil, ""),
		"vendor":       compatKey("go1.27.3", "go.mod", []byte("module m\n"), []byte("sum\n"), compat.Settings{}, []byte("# x v1\n"), nil, ""),
		"bytes moved":  compatKey("go1.27.3", "go.mod", []byte("module m\nsum"), []byte("\n"), compat.Settings{}, nil, nil, ""),
		"main files":   compatKey("go1.27.3", "go.mod", []byte("module m\n"), []byte("sum\n"), compat.Settings{}, nil, nil, "abc"),
	} {
		if k == base {
			t.Errorf("key does not change with %s", name)
		}
	}

	// The go.mod and go.sum of each directory a replace directive names; its
	// absolute directory (Dir) is not in the key, its Path as written is.
	key := func(r ...replacedDir) string {
		return compatKey("go1.27.3", "go.mod", []byte("module m\n"), []byte("sum\n"), compat.Settings{}, nil, r, "")
	}
	lib := replacedDir{Path: "../lib", Dir: "/a/lib", ModSHA256: "m1", SumSHA256: "s1"}
	two := replacedDir{Path: "../two", Dir: "/a/two", ModSHA256: "m2"}
	withLib := key(lib)
	if withLib == base {
		t.Error("key does not change with a replaced directory")
	}
	moved := lib
	moved.Dir = "/elsewhere/lib"
	if key(moved) != withLib {
		t.Error("key changes with the replaced directory's absolute path")
	}
	for name, r := range map[string]replacedDir{
		"replaced go.mod":    {Path: "../lib", ModSHA256: "m1x", SumSHA256: "s1"},
		"replaced go.sum":    {Path: "../lib", ModSHA256: "m1", SumSHA256: "s1x"},
		"no replaced go.sum": {Path: "../lib", ModSHA256: "m1"},
		"no replaced go.mod": {Path: "../lib", SumSHA256: "s1"},
		"replaced path":      {Path: "../lib2", ModSHA256: "m1", SumSHA256: "s1"},
	} {
		if key(r) == withLib {
			t.Errorf("key does not change with %s", name)
		}
	}
	if key(lib, two) == withLib || key(lib, two) == key(two) {
		t.Error("key does not cover every replaced directory")
	}
	// Hash fields are delimited: moving bytes between them changes the key.
	if key(replacedDir{Path: "a", ModSHA256: "bc"}) == key(replacedDir{Path: "ab", ModSHA256: "c"}) {
		t.Error("key: replaced path and hash not delimited")
	}
}

// The compat key covers the build's -tags even when the module under test has
// no compat entry: an AnyVersion guard of a dependency reads them (mmap-go
// with GOFLAGS=-tags=gccgo applies only where the x/sys guard holds, which the
// tags change). Warm and cold runs with the same tags share the key; a
// different tag is a different compat directory.
func TestEnvCompatKeyReadsGOFLAGSTags(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/plain\n\ngo 1.24\n"), 0o644)
	t.Setenv("GOPROXY", "off")
	t.Setenv("GOSUMDB", "off")
	key := func(goflags string) string {
		t.Helper()
		t.Setenv("GOFLAGS", goflags)
		b, err := compatEnvBaseOf("go", dir, "", compat.Settings{})
		if err != nil {
			t.Fatalf("compatEnvBaseOf(GOFLAGS=%q): %v", goflags, err)
		}
		return b.key
	}
	none := key("")
	gccgo := key("-tags=gccgo")
	if gccgo == none {
		t.Fatalf("GOFLAGS -tags=gccgo and no tags share key %s: the tags are not in the key", gccgo)
	}
	// both GOFLAGS spellings of the same value read as the go command does
	if quoted := key("'-tags=gccgo'"); quoted != gccgo {
		t.Errorf("quoted and unquoted -tags: %s vs %s", quoted, gccgo)
	}
	// warm and cold runs with the same tags agree
	if again := key("-tags=gccgo"); again != gccgo {
		t.Errorf("warm and cold runs with the same tags: %s vs %s", gccgo, again)
	}
	// a different tag is a different directory
	if other := key("-tags=customlock"); other == gccgo || other == none {
		t.Errorf("-tags=customlock key %s: want another than -tags=gccgo %s and none %s", other, gccgo, none)
	}
}

// replacedDirs lists the directory replaces of the base modfile, sorted,
// once per directory, relative ones as written (cleaned) and resolved
// against the module root, not against the -modfile's directory; module
// replaces are not listed, and a missing go.sum hashes as "".
func TestEnvReplacedDirs(t *testing.T) {
	root := t.TempDir()
	m := filepath.Join(root, "m")
	for _, d := range []string{"m/alt", "lib", "zed", "abs"} {
		os.MkdirAll(filepath.Join(root, d), 0o755)
	}
	os.WriteFile(filepath.Join(root, "lib", "go.mod"), []byte("module example.com/lib\n"), 0o644)
	os.WriteFile(filepath.Join(root, "lib", "go.sum"), []byte("s\n"), 0o644)
	os.WriteFile(filepath.Join(root, "zed", "go.mod"), []byte("module example.com/zed\n"), 0o644)
	abs := filepath.Join(root, "abs")
	mf := "module m\n\ngo 1.24\n\nreplace (\n\texample.com/zed => ./../zed/\n\texample.com/lib v1.0.0 => ../lib\n\texample.com/lib v1.1.0 => ../lib\n\texample.com/abs => " + abs + "\n\texample.com/mod => example.com/fork v1.2.3\n)\n"
	alt := filepath.Join(m, "alt", "x.mod")
	os.WriteFile(alt, []byte(mf), 0o644)
	got, _, err := replacedDirs("go", m, alt)
	if err != nil {
		t.Fatalf("replacedDirs: %v", err)
	}
	want := []replacedDir{
		{Path: "../lib", Dir: filepath.Join(root, "lib"), ModSHA256: sha256Hex([]byte("module example.com/lib\n")), SumSHA256: sha256Hex([]byte("s\n"))},
		{Path: "../zed", Dir: filepath.Join(root, "zed"), ModSHA256: sha256Hex([]byte("module example.com/zed\n"))},
		{Path: filepath.ToSlash(abs), Dir: abs},
	}
	sort.Slice(want, func(i, j int) bool { return want[i].Path < want[j].Path })
	if !reflect.DeepEqual(got, want) {
		t.Errorf("replacedDirs:\n got %+v\nwant %+v", got, want)
	}
	os.WriteFile(alt, []byte("module m\n\nreplace (\n"), 0o644)
	// Fail closed: an unparsable modfile is an error, not an empty list.
	if got, _, err := replacedDirs("go", m, alt); err == nil || got != nil || !strings.Contains(err.Error(), "go mod edit") {
		t.Errorf("unparsable modfile: %v %v, want nil and a go mod edit error", got, err)
	}
	// So is a go command that does not run.
	if got, _, err := replacedDirs(filepath.Join(root, "no-such-go"), m, alt); err == nil || got != nil {
		t.Errorf("missing go command: %v %v, want nil and an error", got, err)
	}
}

// Four mangosim envs making one compat overlay at once: one cache directory and
// one module directory, each whole, every writer succeeds, and no temporary
// directory is left. With nothing to write there is no directory.
func TestEnvCompatConcurrent(t *testing.T) {
	cp, mp := t.TempDir(), t.TempDir()
	d := compatDirs{cache: filepath.Join(cp, "compat-c"), mod: filepath.Join(mp, "compat-k")}
	write := func(tmp, final compatDirs) (bool, error) {
		// the same contents from every writer, as the key promises
		for j := 0; j < 50; j++ {
			if err := os.WriteFile(filepath.Join(tmp.mod, fmt.Sprintf("f%d", j)), []byte(final.mod), 0o644); err != nil {
				return false, err
			}
		}
		src, _ := json.Marshal(compatSource{Overlay: filepath.Join(final.cache, "overlay.json")})
		return true, os.WriteFile(filepath.Join(tmp.cache, "source.json"), src, 0o644)
	}
	var wg sync.WaitGroup
	oks := make([]bool, 4)
	errs := make([]error, 4)
	start := make(chan struct{})
	for i := range oks {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			oks[i], errs[i] = compatEnvDirs(d, write)
		}(i)
	}
	close(start)
	wg.Wait()
	for i := range oks {
		if errs[i] != nil || !oks[i] {
			t.Errorf("writer %d: %v, %v", i, oks[i], errs[i])
		}
	}
	for _, c := range []struct {
		parent, name string
		files        int
	}{{cp, "compat-c", 1}, {mp, "compat-k", 50}} {
		ents, _ := os.ReadDir(c.parent)
		if len(ents) != 1 || ents[0].Name() != c.name {
			t.Errorf("%s has %v, want only %s", c.parent, ents, c.name)
		}
		fs, _ := os.ReadDir(filepath.Join(c.parent, c.name))
		if len(fs) != c.files {
			t.Errorf("%s has %d files, want %d", c.name, len(fs), c.files)
		}
	}
	// A cache directory without its module copies is made again around
	// them (a git clean removed .mangosim).
	os.RemoveAll(d.mod)
	if ok, err := compatEnvDirs(d, write); !ok || err != nil {
		t.Errorf("remake: %v %v", ok, err)
	}
	if fs, _ := os.ReadDir(d.mod); len(fs) != 50 {
		t.Errorf("remade copies: %d files", len(fs))
	}
	// nothing to write: no directory, and the temporary ones are gone
	none := compatDirs{cache: filepath.Join(cp, "compat-n"), mod: filepath.Join(mp, "compat-n")}
	if ok, err := compatEnvDirs(none, func(tmp, final compatDirs) (bool, error) { return false, nil }); ok || err != nil {
		t.Errorf("nothing to write: %v %v", ok, err)
	}
	for _, p := range []string{cp, mp} {
		if ents, _ := os.ReadDir(p); len(ents) != 1 {
			t.Errorf("%s has %v after a build with nothing", p, ents)
		}
	}
}

// moduleCopies is the one compat directory of the module dir (its module
// copies), or fails.
func moduleCopies(t *testing.T, dir string) string {
	t.Helper()
	m, _ := filepath.Glob(filepath.Join(dir, compatSubdir, "compat-*"))
	if len(m) != 1 || strings.Contains(m[0], ".tmp-") {
		t.Fatalf("%s: compat dirs %v, want one", dir, m)
	}
	return m[0]
}

// Outside a module, with -compat none, and in a module with nothing to
// patch, mangosim env prints what it printed before compat, and leaves no
// .mangosim behind.
func TestEnvCompatNoOverlay(t *testing.T) {
	offlineEnv(t)
	want, err := stdEnvPairs(nil, "", "-mod=mod", os.Getenv("PATH"))
	if err != nil {
		t.Fatal(err)
	}
	var wantOut strings.Builder
	for _, kv := range append(want, envUserGoflagsVar+"=-mod=mod", envGoflagsVar+"=-mod=mod -trimpath") {
		wantOut.WriteString("export " + shellKV(kv) + "\n")
	}
	wantOut.WriteString("unset " + envUserGoflagsFileVar + "\n") // GOFLAGS came from the environment
	wantOut.WriteString("unset " + envGomodVar + "\n")           // no -modfile of ours: no module for mangosim exec to check
	outside := t.TempDir()
	plain := t.TempDir()
	os.WriteFile(filepath.Join(plain, "go.mod"), []byte("module plain\n\ngo 1.24\n"), 0o644)
	os.WriteFile(filepath.Join(plain, "p_test.go"), []byte("package plain\n"), 0o644)
	ver := xsysEnvVersion(t)
	xs := xsysFixture(t, t.TempDir(), "m", ver)
	for _, c := range []struct {
		name, dir string
		args      []string
	}{
		{"outside a module", outside, nil},
		{"nothing to patch", plain, nil},
		{"-compat none", xs, []string{"-compat", "none"}},
	} {
		rc, so, se := runEnv(t, c.dir, append([]string{"-std", "none"}, c.args...)...)
		if rc != 0 || so != wantOut.String() || se != "" {
			t.Errorf("%s: exit %d\n%s\nstderr %q\nwant\n%s", c.name, rc, so, se, wantOut.String())
		}
		if _, err := os.Stat(filepath.Join(c.dir, compatSubdir)); err == nil {
			t.Errorf("%s: %s left in the module", c.name, compatSubdir)
		}
	}
	if rc, _, se := runEnv(t, xs, "-compat", "some"); rc != 2 || !strings.Contains(se, "want all or none") {
		t.Errorf("-compat some: exit %d %q", rc, se)
	}
}

// Fail closed: when `go mod edit -json` fails on the modfile (here a go.mod
// that does not parse), mangosim env fails with a clear message and prints no
// export lines, instead of keying a compat directory without the replaced
// directories.
func TestEnvCompatFailsClosedOnBadModfile(t *testing.T) {
	offlineEnv(t)
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module m\n\nreplace (\n"), 0o644)
	rc, so, se := runEnv(t, dir, "-std", "none")
	if rc != 2 || so != "" || !strings.Contains(se, "mangosim env: go mod edit -json") {
		t.Errorf("bad go.mod: exit %d, stdout %q, stderr %q, want exit 2, no stdout and a go mod edit error", rc, so, se)
	}
}

// In workspace mode the compat overlay is not applied, and stderr says why;
// stdout is the standard library lines.
func TestEnvCompatWorkspaceNote(t *testing.T) {
	offlineEnv(t)
	ver := xsysEnvVersion(t)
	ws := t.TempDir()
	m := xsysFixture(t, ws, "m", ver)
	os.WriteFile(filepath.Join(ws, "go.work"), []byte("go 1.24\n\nuse ./m\n"), 0o644)
	rc, so, se := runEnv(t, m, "-std", "none")
	if rc != 0 || strings.Contains(so, "-modfile") || !strings.Contains(se, "# mangosim env: compat overlay not applied: workspace mode (") {
		t.Errorf("workspace: exit %d\n%s\nstderr %s", rc, so, se)
	}
}

// envCompat runs mangosim env (default sets) in the fixture dir and returns its
// output, its GOFLAGS and the compat directory, which must exist.
func envCompat(t *testing.T, dir string, args ...string) (string, string, string) {
	t.Helper()
	rc, so, se := runEnv(t, dir, args...)
	if rc != 0 {
		t.Fatalf("mangosim env: exit %d\n%s%s", rc, so, se)
	}
	gf := envVars(t, so)["GOFLAGS"]
	mf := regexp.MustCompile(`-modfile=(\S+)`).FindStringSubmatch(gf)
	if mf == nil {
		t.Fatalf("GOFLAGS %q has no -modfile\nstderr %s", gf, se)
	}
	return so, gf, filepath.Dir(mf[1])
}

// TestEnvAppliesCompatOverlay (acceptance): after eval "$(mangosim env)", go
// test -exec 'mangosim exec' of a package that calls unix.Flock passes; with
// -compat none it ends [setup failed], since x/sys/unix has no file for
// wasip1 (the ristretto TestDropUpdates deviation in miniature).
func TestEnvAppliesCompatOverlay(t *testing.T) {
	if testing.Short() {
		t.Skip("builds x/sys for wasip1 and runs go test -exec")
	}
	offlineEnv(t)
	ver := xsysEnvVersion(t)
	dir := xsysFixture(t, t.TempDir(), "m", ver)
	bin := buildMangosim(t)
	so, gf, cdir := envCompat(t, dir)
	mdir := moduleCopies(t, dir)
	if _, err := os.Stat(filepath.Join(mdir, "mod", "golang.org", "x", "sys@"+ver, "unix")); err != nil {
		t.Errorf("no copy of x/sys in the module: %v", err)
	}
	if strings.Count(gf, "-overlay=") != 1 || strings.Count(gf, "-mod=") != 1 || !strings.HasPrefix(gf, "-mod=mod ") || !strings.HasSuffix(gf, " -trimpath") {
		t.Errorf("GOFLAGS %q: want the caller's -mod=mod first, one -overlay, -trimpath last", gf)
	}
	if !strings.Contains(so, "# mangosim env: compat overlay for golang.org/x/sys@"+ver) || !strings.Contains(so, "# mangosim env: go get and go mod tidy in this shell edit the overlay's modfile") {
		t.Errorf("no compat comments:\n%s", so)
	}
	gm, _ := os.ReadFile(filepath.Join(cdir, "mangosim.mod"))
	if want := "=> ./" + compatSubdir + "/" + filepath.Base(mdir) + "/mod/golang.org/x/sys@" + ver; !strings.Contains(string(gm), want) {
		t.Errorf("mangosim.mod lacks the relative replace %q:\n%s", want, gm)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, compatSubdir, ".gitignore")); string(b) != "*\n" {
		t.Errorf(".mangosim/.gitignore = %q", b)
	}
	var src compatSource
	b, _ := os.ReadFile(filepath.Join(cdir, "source.json"))
	if err := json.Unmarshal(b, &src); err != nil || src.Modfile != filepath.Join(dir, "go.mod") || len(src.ModfileSHA256) != 64 || fmt.Sprint(src.Applied) != "[golang.org/x/sys@"+ver+"]" {
		t.Errorf("source.json %+v %v", src, err)
	}
	out, ok := evalGoTest(t, dir, so, bin, t.TempDir(), "-v", "-run", "TestFlock|TestNoMangosimDir", ".")
	if !ok || !regexp.MustCompile(`(?m)^ok\s+xsysmod\b`).MatchString(out) || !strings.Contains(out, "--- PASS: TestNoMangosimDir") {
		t.Fatalf("with compat: want ok, and TestNoMangosimDir passed (the guest does not see .mangosim)\n%s", out)
	}
	t.Logf("with compat:\n%s", out)

	// A second mangosim env reuses the directory and prints the same lines.
	st1, _ := os.Stat(filepath.Join(cdir, "overlay.json"))
	so2, _, _ := envCompat(t, dir)
	st2, _ := os.Stat(filepath.Join(cdir, "overlay.json"))
	if so2 != so || !st1.ModTime().Equal(st2.ModTime()) {
		t.Errorf("second mangosim env: same output %v, same overlay file %v", so2 == so, st1.ModTime().Equal(st2.ModTime()))
	}

	rc, none, se := runEnv(t, dir, "-compat", "none")
	if rc != 0 || strings.Contains(none, "-modfile") {
		t.Fatalf("-compat none: exit %d\n%s%s", rc, none, se)
	}
	out, ok = evalGoTest(t, dir, none, bin, t.TempDir(), "-run", "TestFlock", ".")
	if ok || !strings.Contains(out, "[setup failed]") || !strings.Contains(out, "build constraints exclude all Go files") {
		t.Errorf("-compat none: want [setup failed] and build constraints exclude all Go files\n%s", out)
	}
	t.Logf("-compat none:\n%s", out)
}

// mangosim env below the module root gives the same lines as at the root.
func TestEnvCompatCwdSubdir(t *testing.T) {
	if testing.Short() {
		t.Skip("copies x/sys")
	}
	offlineEnv(t)
	ver := xsysEnvVersion(t)
	dir := xsysFixture(t, t.TempDir(), "m", ver)
	root, _, _ := envCompat(t, dir, "-std", "none")
	sub, _, _ := envCompat(t, filepath.Join(dir, "sub"), "-std", "none")
	if root != sub {
		t.Errorf("from sub:\n%s\nfrom the root:\n%s", sub, root)
	}
}

// The caller's -modfile is the base modfile and its -overlay is merged:
// GOFLAGS then has one of each, and -mod=readonly stays.
func TestEnvCompatRespectsUserFlags(t *testing.T) {
	if testing.Short() {
		t.Skip("copies x/sys")
	}
	offlineEnv(t)
	ver := xsysEnvVersion(t)
	dir := xsysFixture(t, t.TempDir(), "m", ver)
	gm, _ := os.ReadFile(filepath.Join(dir, "go.mod"))
	os.WriteFile(filepath.Join(dir, "alt.mod"), append(gm, []byte("// alt\n")...), 0o644)
	user := map[string]string{filepath.Join(dir, "extra.go"): filepath.Join(dir, "extra_src.go")}
	uj, _ := json.Marshal(struct{ Replace map[string]string }{user})
	os.WriteFile(filepath.Join(dir, "u.json"), uj, 0o644)
	t.Setenv("GOFLAGS", "-mod=readonly -modfile=alt.mod -overlay=u.json")
	_, gf, cdir := envCompat(t, dir)
	if strings.Count(gf, "-modfile=") != 1 || strings.Count(gf, "-overlay=") != 1 || strings.Count(gf, "-mod=") != 1 || !strings.HasPrefix(gf, "-mod=readonly ") {
		t.Errorf("GOFLAGS %q: want one -modfile, one -overlay, -mod=readonly kept", gf)
	}
	var src compatSource
	b, _ := os.ReadFile(filepath.Join(cdir, "source.json"))
	if json.Unmarshal(b, &src); src.Modfile != filepath.Join(dir, "alt.mod") {
		t.Errorf("base modfile %q, want alt.mod", src.Modfile)
	}
	if b, _ := os.ReadFile(filepath.Join(cdir, "mangosim.mod")); !strings.Contains(string(b), "// alt") {
		t.Errorf("mangosim.mod is not alt.mod's:\n%s", b)
	}
	ov := regexp.MustCompile(`-overlay=(\S+)`).FindStringSubmatch(gf)[1]
	if !strings.HasPrefix(filepath.Base(ov), "merged-") {
		t.Errorf("overlay %s is not the merged one", ov)
	}
	var js struct{ Replace map[string]string }
	mb, _ := os.ReadFile(ov)
	json.Unmarshal(mb, &js)
	for k, v := range user {
		if js.Replace[k] != v {
			t.Errorf("merged overlay lacks the caller's %s => %s", k, v)
		}
	}
	unix := false
	for k := range js.Replace {
		unix = unix || strings.HasSuffix(filepath.ToSlash(k), "/unix/mangosim_wasip1.go")
	}
	if !unix {
		t.Errorf("merged overlay lacks compat's x/sys file")
	}
}

// A go.mod edit gives a new compat directory, and the old one is pruned.
func TestEnvCompatKeyCoversModfile(t *testing.T) {
	if testing.Short() {
		t.Skip("copies x/sys")
	}
	offlineEnv(t)
	ver := xsysEnvVersion(t)
	dir := xsysFixture(t, t.TempDir(), "m", ver)
	_, _, c1 := envCompat(t, dir, "-std", "none")
	m1 := moduleCopies(t, dir)
	f, _ := os.OpenFile(filepath.Join(dir, "go.mod"), os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString("// x\n")
	f.Close()
	_, _, c2 := envCompat(t, dir, "-std", "none")
	m2 := moduleCopies(t, dir) // m1 pruned: one left
	if m1 == m2 || c1 == c2 {
		t.Fatalf("same compat dirs %s %s after a go.mod edit", m2, c2)
	}
	if ents, _ := os.ReadDir(filepath.Join(dir, compatSubdir)); len(ents) != 2 { // .gitignore and the new one
		t.Errorf(".mangosim has %v", ents)
	}
	if _, err := os.Stat(filepath.Join(c1, "source.json")); err != nil {
		t.Errorf("old cache dir %s: %v (a shell evaluated before the edit still names it)", c1, err)
	}
	// A checkout copied with its .mangosim reuses the copies, and gets a cache
	// directory of its own paths.
	cp := filepath.Join(t.TempDir(), "copy")
	if b, err := exec.Command("cp", "-a", dir, cp).CombinedOutput(); err != nil {
		t.Fatalf("cp: %v %s", err, b)
	}
	_, _, c3 := envCompat(t, cp, "-std", "none")
	var src compatSource
	b, _ := os.ReadFile(filepath.Join(c3, "source.json"))
	json.Unmarshal(b, &src)
	if c3 == c2 || filepath.Base(moduleCopies(t, cp)) != filepath.Base(m2) || !strings.HasPrefix(src.Overlay, c3+string(filepath.Separator)) || src.Modfile != filepath.Join(cp, "go.mod") {
		t.Errorf("copied checkout: cache dir %s, source %+v; want its own cache dir and the copy's go.mod", c3, src)
	}
}

// When the module root is not writable, the compat directory goes to the
// user cache dir with absolute replaces, and stderr says so.
func TestEnvCompatReadOnlyModule(t *testing.T) {
	if testing.Short() {
		t.Skip("copies x/sys")
	}
	if os.Getuid() == 0 {
		t.Skip("root writes a read-only directory")
	}
	cache := offlineEnv(t)
	ver := xsysEnvVersion(t)
	dir := xsysFixture(t, t.TempDir(), "m", ver)
	os.Chmod(dir, 0o555)
	t.Cleanup(func() { os.Chmod(dir, 0o755) })
	rc, so, se := runEnv(t, dir, "-std", "none")
	gf := envVars(t, so)["GOFLAGS"]
	if rc != 0 || !strings.Contains(gf, "-modfile="+filepath.Join(cache, "mangosim", "compat-")) || !strings.Contains(se, "test binaries then depend on that path") {
		t.Errorf("read-only module: exit %d GOFLAGS %q\nstderr %s", rc, gf, se)
	}
}

// fileSHA is the sha256 of a file, hex.
func fileSHA(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// The amendment's premise: the paths of an overlay's replacement files do
// not enter a -trimpath binary. The same checkout built with the same
// overlay keys but the replacement files at another (longer) path gives the
// same bytes, which hold neither path.
func TestEnvCompatOverlayFilePathsNotInBinary(t *testing.T) {
	if testing.Short() {
		t.Skip("builds x/sys for wasip1 twice")
	}
	offlineEnv(t)
	ver := xsysEnvVersion(t)
	dir := xsysFixture(t, t.TempDir(), "m", ver)
	_, gf, cdir := envCompat(t, dir, "-std", "none")
	ov := filepath.Join(cdir, "overlay.json")
	var js struct{ Replace map[string]string }
	b, _ := os.ReadFile(ov)
	if err := json.Unmarshal(b, &js); err != nil || len(js.Replace) == 0 {
		t.Fatalf("overlay %s: %v %d", ov, err, len(js.Replace))
	}
	elsewhere := filepath.Join(t.TempDir(), "a", "much", "longer", "place", "for", "the", "files")
	moved := map[string]string{}
	i := 0
	for k, v := range js.Replace {
		nv := filepath.Join(elsewhere, fmt.Sprint(i), filepath.Base(v))
		i++
		os.MkdirAll(filepath.Dir(nv), 0o755)
		fb, err := os.ReadFile(v)
		if err != nil {
			t.Fatal(err)
		}
		os.WriteFile(nv, fb, 0o644)
		moved[k] = nv
	}
	ov2 := filepath.Join(elsewhere, "overlay.json")
	mb, _ := json.Marshal(struct{ Replace map[string]string }{moved})
	os.WriteFile(ov2, mb, 0o644)
	build := func(overlay string) string {
		w := filepath.Join(t.TempDir(), "x.test.wasm")
		flags := regexp.MustCompile(`-overlay=\S+`).ReplaceAllString(gf, "-overlay="+overlay)
		c := exec.Command("go", "test", "-c", "-o", w, ".")
		c.Dir = dir
		c.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm", "GOFLAGS="+flags)
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("go test -c (%s): %v\n%s", flags, err, out)
		}
		return w
	}
	w1, w2 := build(ov), build(ov2)
	if s1, s2 := fileSHA(t, w1), fileSHA(t, w2); s1 != s2 {
		t.Errorf("wasm differs with the replacement files elsewhere: %s vs %s", s1, s2)
	}
	wb, _ := os.ReadFile(w1)
	for _, p := range []string{filepath.Join(cdir, "files"), elsewhere, dir} {
		if bytes.Contains(wb, []byte(p)) {
			t.Errorf("wasm holds the path %s", p)
		}
	}
}

// TestEnvCompatTraceIndependentOfDir: the fixture in two checkouts at paths
// of different lengths, each with its own user cache dir, gives the same
// test binary (guest_sha256), the same mount hash and the same traces under
// eval "$(mangosim env)": the copies are in each checkout, replaced by the same
// relative path.
func TestEnvCompatTraceIndependentOfDir(t *testing.T) {
	if testing.Short() {
		t.Skip("builds x/sys for wasip1 twice and runs go test -exec")
	}
	offlineEnv(t)
	ver := xsysEnvVersion(t)
	bin := buildMangosim(t)
	base := t.TempDir()
	type run struct {
		rep  execReport
		gm   string
		dir  string
		mdir string
	}
	do := func(name string) run {
		dir := xsysFixture(t, base, name, ver)
		t.Setenv("XDG_CACHE_HOME", filepath.Join(base, "cache-"+filepath.Base(name)))
		so, _, cdir := envCompat(t, dir)
		if !strings.HasPrefix(cdir, filepath.Join(base, "cache-")) {
			t.Errorf("cache dir %s is not the test's", cdir)
		}
		out := t.TempDir()
		res, ok := evalGoTest(t, dir, so, bin, out, "-run", "TestFlock", ".")
		if !ok {
			t.Fatalf("%s: go test -exec failed\n%s", name, res)
		}
		var r run
		b, err := os.ReadFile(filepath.Join(execPkgOut(t, out, dir), "report.json"))
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(b, &r.rep); err != nil {
			t.Fatal(err)
		}
		gm, _ := os.ReadFile(filepath.Join(cdir, "mangosim.mod"))
		r.gm, r.dir, r.mdir = string(gm), dir, moduleCopies(t, dir)
		return r
	}
	a, b := do("a"), do("a/much/longer/checkout/path/b")
	if filepath.Base(a.mdir) != filepath.Base(b.mdir) {
		t.Errorf("compat keys differ: %s vs %s", a.mdir, b.mdir)
	}
	if a.gm != b.gm {
		t.Errorf("mangosim.mod differs:\n%s\nvs\n%s", a.gm, b.gm)
	}
	if a.rep.GuestSHA256 == "" || a.rep.GuestSHA256 != b.rep.GuestSHA256 {
		t.Errorf("guest_sha256 differs across checkouts: %s vs %s", a.rep.GuestSHA256, b.rep.GuestSHA256)
	}
	if a.rep.MountSHA256 == "" || a.rep.MountSHA256 != b.rep.MountSHA256 {
		t.Errorf("mount_sha256 differs across checkouts: %s vs %s", a.rep.MountSHA256, b.rep.MountSHA256)
	}
	traces := func(r run) map[string]string {
		m := map[string]string{}
		for _, tt := range r.rep.Tests {
			for _, s := range tt.Seeds {
				m[fmt.Sprintf("%s/%d", tt.Name, s.Seed)] = s.Class + " " + s.TraceSHA256
			}
		}
		return m
	}
	ta, tb := traces(a), traces(b)
	if len(ta) != 2 || ta["TestFlock/1"] == "" {
		t.Fatalf("traces %v, want TestFlock seeds 1 and 2", ta)
	}
	for k, v := range ta {
		if tb[k] != v {
			t.Errorf("%s: %s vs %s", k, v, tb[k])
		}
	}
	t.Logf("guest_sha256 %s, mount_sha256 %s, traces %v", a.rep.GuestSHA256, a.rep.MountSHA256, ta)
}

// overlayEdits is the files an overlay replaces with one of ours, as
// "compat:<module>@<version>/<file>" and "std:<GOROOT/src-relative file>";
// a file mapped to an unchanged upstream one (PrepareGuest's virtual
// modules) is left out, as are names of neither kind (reported in other).
func overlayEdits(t *testing.T, overlay string, ours ...string) (edits map[string]bool, other []string) {
	t.Helper()
	b, err := os.ReadFile(overlay)
	if err != nil {
		t.Fatal(err)
	}
	var js struct{ Replace map[string]string }
	if err := json.Unmarshal(b, &js); err != nil {
		t.Fatal(err)
	}
	edits = map[string]bool{}
	for k, v := range js.Replace {
		k = filepath.ToSlash(k)
		if i := strings.LastIndex(k, "/mod/"); i >= 0 && strings.Contains(k[i:], "@") {
			mine := false
			for _, o := range ours {
				mine = mine || strings.HasPrefix(v, o+string(filepath.Separator))
			}
			if mine {
				edits["compat:"+k[i+len("/mod/"):]] = true
			}
			continue
		}
		if i := strings.LastIndex(k, "/src/"); i >= 0 {
			edits["std:"+k[i+len("/src/"):]] = true
			continue
		}
		other = append(other, k)
	}
	return edits, other
}

// TestEnvAndBuildAgreeOnOverlays: mangosim env's one overlay edits the same
// files as the overlays mangosim build -o assembles for the fixture
// (compat.PrepareGuest merged with stdoverlay.Write of the default sets),
// so a std set or compat entry that reaches one and not the other fails.
func TestEnvAndBuildAgreeOnOverlays(t *testing.T) {
	if testing.Short() {
		t.Skip("writes the standard library overlay")
	}
	offlineEnv(t)
	ver := xsysEnvVersion(t)
	dir := xsysFixture(t, t.TempDir(), "m", ver)
	_, gf, cdir := envCompat(t, dir)
	ov := regexp.MustCompile(`-overlay=(\S+)`).FindStringSubmatch(gf)[1]
	envEdits, other := overlayEdits(t, ov, filepath.Join(cdir, "files"))
	if len(other) > 0 {
		t.Errorf("env overlay has files of neither kind: %v", other)
	}

	sets, err := stdSets(defaultStd)
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	std, err := stdoverlay.Write(stdoverlay.Options{}, filepath.Join(tmp, "ov"), sets...)
	if err != nil {
		skipNoOverlay(t, err)
	}
	guest := compat.PrepareGuest("go", dir, "", filepath.Join(tmp, "guest"))
	if guest.Build.Overlay == "" {
		t.Fatalf("PrepareGuest: %+v", guest)
	}
	merged := filepath.Join(tmp, "merged.json")
	if err := compat.MergeOverlays(merged, guest.Build.Overlay, std.Overlay); err != nil {
		t.Fatal(err)
	}
	buildEdits, _ := overlayEdits(t, merged, filepath.Join(tmp, "guest", "files"))
	if len(envEdits) == 0 || fmt.Sprint(envEdits) != fmt.Sprint(buildEdits) {
		t.Errorf("env edits\n %v\nbuild -o edits\n %v", envEdits, buildEdits)
	}
	n := 0
	for k := range envEdits {
		if strings.HasPrefix(k, "compat:golang.org/x/sys@"+ver+"/") {
			n++
		}
	}
	if n == 0 {
		t.Errorf("no x/sys edit in %v", envEdits)
	}
}
