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
	"go.escoza.com/mangosim/internal/goflags"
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
	if v, _ := goflags.Value("-overlay=a --overlay=b", "overlay"); v != "b" {
		t.Errorf("goflags.Value: %q, want the last, b", v)
	}
}

// The compat key covers every input of compat.Prepare and no absolute path.
func TestEnvCompatKey(t *testing.T) {
	base := compatKey("go1.27.3", "go.mod", []byte("module m\n"), []byte("sum\n"), compat.Settings{}, nil, nil, "", nil, nil)
	if len(base) != 16 {
		t.Fatalf("key %q", base)
	}
	if again := compatKey("go1.27.3", "go.mod", []byte("module m\n"), []byte("sum\n"), compat.Settings{}, nil, nil, "", nil, nil); again != base {
		t.Errorf("key not stable: %s %s", base, again)
	}
	if emptyWS := compatKey("go1.27.3", "go.mod", []byte("module m\n"), []byte("sum\n"), compat.Settings{}, nil, nil, "", []workspaceFile{}, nil); emptyWS != base {
		t.Errorf("empty workspace slice changed key: %s vs %s", emptyWS, base)
	}
	// the second way's modules, as compatEnvKey passes them
	wayMods := []compat.PkgMod{{Path: "example.com/a", Version: "v1.0.0"}}
	for name, k := range map[string]string{
		"go.mod":       compatKey("go1.27.3", "go.mod", []byte("module m\n// x\n"), []byte("sum\n"), compat.Settings{}, nil, nil, "", nil, nil),
		"go.sum":       compatKey("go1.27.3", "go.mod", []byte("module m\n"), []byte("sum2\n"), compat.Settings{}, nil, nil, "", nil, nil),
		"no go.sum":    compatKey("go1.27.3", "go.mod", []byte("module m\n"), nil, compat.Settings{}, nil, nil, "", nil, nil),
		"go version":   compatKey("go1.27.4", "go.mod", []byte("module m\n"), []byte("sum\n"), compat.Settings{}, nil, nil, "", nil, nil),
		"modfile path": compatKey("go1.27.3", "alt.mod", []byte("module m\n"), []byte("sum\n"), compat.Settings{}, nil, nil, "", nil, nil),
		"-mod":         compatKey("go1.27.3", "go.mod", []byte("module m\n"), []byte("sum\n"), compat.Settings{Mod: "readonly"}, nil, nil, "", nil, nil),
		"-tags":        compatKey("go1.27.3", "go.mod", []byte("module m\n"), []byte("sum\n"), compat.Settings{Tags: "gccgo"}, nil, nil, "", nil, nil),
		"vendor":       compatKey("go1.27.3", "go.mod", []byte("module m\n"), []byte("sum\n"), compat.Settings{}, []byte("# x v1\n"), nil, "", nil, nil),
		"bytes moved":  compatKey("go1.27.3", "go.mod", []byte("module m\nsum"), []byte("\n"), compat.Settings{}, nil, nil, "", nil, nil),
		"main files":   compatKey("go1.27.3", "go.mod", []byte("module m\n"), []byte("sum\n"), compat.Settings{}, nil, nil, "abc", nil, nil),
		"packages way": compatKey("go1.27.3", "go.mod", []byte("module m\n"), []byte("sum\n"), compat.Settings{}, nil, nil, "", nil, wayMods),
	} {
		if k == base {
			t.Errorf("key does not change with %s", name)
		}
	}

	// The second way's modules: what its listings found, keyed by path,
	// version and replacement. nil is the first way's key, so no module of
	// the way is hashed and an empty wayMods would be another build's key
	// only through the way line. There is no directory to keep out: PkgMod
	// has none, the module cache path being absolute (the same build list
	// names the same key on every machine).
	wayKey := func(mods ...compat.PkgMod) string {
		return compatKey("go1.27.3", "go.mod", []byte("module m\n"), []byte("sum\n"), compat.Settings{}, nil, nil, "", nil, mods)
	}
	a := wayMods[0]
	if wayKey() != base {
		t.Error("an empty second way is not the first way's key")
	}
	for name, k := range map[string]string{
		"another module":  wayKey(a, compat.PkgMod{Path: "example.com/b", Version: "v1.0.0"}),
		"module version":  wayKey(compat.PkgMod{Path: "example.com/a", Version: "v1.1.0"}),
		"replace version": wayKey(compat.PkgMod{Path: "example.com/a", Version: "v1.0.0", ReplacePath: "example.com/fork", ReplaceVersion: "v1.2.0"}),
		"replace path":    wayKey(compat.PkgMod{Path: "example.com/a", Version: "v1.0.0", ReplacePath: "example.com/other"}),
	} {
		if k == wayKey(wayMods...) {
			t.Errorf("the second way's key does not change with %s", name)
		}
		if k == base {
			t.Errorf("the second way's key with %s is the first way's", name)
		}
	}
	// the fields are delimited: moving bytes between them changes the key
	if wayKey(compat.PkgMod{Path: "a", Version: "bc"}) == wayKey(compat.PkgMod{Path: "ab", Version: "c"}) {
		t.Error("key: module path and version not delimited")
	}
	if wayKey(compat.PkgMod{Path: "a", ReplacePath: "b", ReplaceVersion: "c"}) == wayKey(compat.PkgMod{Path: "a", ReplacePath: "bc"}) {
		t.Error("key: replacement path and version not delimited")
	}

	// The go.mod and go.sum of each directory a replace directive names; its
	// absolute directory (Dir) is not in the key, its Path as written is.
	key := func(r ...replacedDir) string {
		return compatKey("go1.27.3", "go.mod", []byte("module m\n"), []byte("sum\n"), compat.Settings{}, nil, r, "", nil, nil)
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

	// Workspace files: relative Path and SHA256 are in the key; absolute File
	// is not, so the key stays independent of the checkout location.
	wsKey := func(ws ...workspaceFile) string {
		return compatKey("go1.27.3", "go.mod", []byte("module m\n"), []byte("sum\n"), compat.Settings{}, nil, nil, "", ws, nil)
	}
	gw := workspaceFile{Path: "../go.work", File: "/a/go.work", SHA256: "w1"}
	modB := workspaceFile{Path: "../b/go.mod", File: "/a/b/go.mod", SHA256: "b1"}
	withWS := wsKey(gw)
	if withWS == base {
		t.Error("key does not change with a workspace file")
	}
	movedWS := gw
	movedWS.File = "/elsewhere/go.work"
	if wsKey(movedWS) != withWS {
		t.Error("key changes with the workspace file's absolute path")
	}
	if wsKey(workspaceFile{Path: "../go.work", SHA256: "w2"}) == withWS || wsKey(workspaceFile{Path: "../other.work", SHA256: "w1"}) == withWS {
		t.Error("key does not change with workspace file path or hash")
	}
	if wsKey(gw, modB) == withWS || wsKey(gw, modB) == wsKey(modB) {
		t.Error("key does not cover every workspace file")
	}
	if wsKey(workspaceFile{Path: "a", SHA256: "bc"}) == wsKey(workspaceFile{Path: "ab", SHA256: "c"}) {
		t.Error("key: workspace path and hash not delimited")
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
		return compatKeyOf(b, nil) // the way does not read GOFLAGS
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
// against the module root, not against the -modfile's directory, each with
// the module path its directive swaps; module replaces are not listed, and a
// missing go.sum hashes as "".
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
		{Path: "../lib", Module: "example.com/lib", Dir: filepath.Join(root, "lib"), ModSHA256: sha256Hex([]byte("module example.com/lib\n")), SumSHA256: sha256Hex([]byte("s\n"))},
		{Path: "../zed", Module: "example.com/zed", Dir: filepath.Join(root, "zed"), ModSHA256: sha256Hex([]byte("module example.com/zed\n"))},
		{Path: filepath.ToSlash(abs), Module: "example.com/abs", Dir: abs},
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

// xsysWorkspace writes xsysFixture under ws/m and runs `go mod tidy` with
// GOWORK=off so m/go.sum is present for workspace mode (which refuses -mod=mod).
func xsysWorkspace(t *testing.T, ws, ver string) string {
	t.Helper()
	m := xsysFixture(t, ws, "m", ver)
	c := exec.Command("go", "mod", "tidy")
	c.Dir = m
	c.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=")
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("go mod tidy in %s: %v\n%s", m, err, out)
	}
	return m
}

// In workspace mode when the module builds the same without go.work, mangosim
// env sets the go.work aside with GOWORK=off, applies the compat overlay, and
// prints the set-aside note on stderr (including on a cache hit).
func TestEnvCompatWorkspaceSetAside(t *testing.T) {
	offlineEnv(t)
	t.Setenv("GOWORK", "")
	ver := xsysEnvVersion(t)
	ws := t.TempDir()
	m := xsysWorkspace(t, ws, ver)
	gw := filepath.Join(ws, "go.work")
	if err := os.WriteFile(gw, []byte("go 1.24\n\nuse ./m\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	wantNote := "# mangosim env: compat: " + gw + " set aside (GOWORK=off) to apply the overlays: this module's build list is the same without it\n"
	rc, so, se := runEnv(t, m, "-std", "none")
	if rc != 0 {
		t.Fatalf("workspace: exit %d\n%s\nstderr %s", rc, so, se)
	}
	if !strings.Contains(so, "-modfile=") {
		t.Errorf("stdout lacks -modfile:\n%s", so)
	}
	if !strings.Contains("\n"+so, "\nexport GOWORK=off\n") {
		t.Errorf("stdout lacks export GOWORK=off:\n%s", so)
	}
	if !strings.Contains("\n"+so, "\nexport "+envUserGoworkVar+"=''\n") {
		t.Errorf("stdout lacks export %s='':\n%s", envUserGoworkVar, so)
	}
	if se != wantNote {
		t.Errorf("stderr =\n%q\nwant\n%q", se, wantNote)
	}
	gf := envVars(t, so)["GOFLAGS"]
	mf := regexp.MustCompile(`-modfile=(\S+)`).FindStringSubmatch(gf)
	if mf == nil {
		t.Fatalf("GOFLAGS %q has no -modfile", gf)
	}
	var src compatSource
	b, err := os.ReadFile(filepath.Join(filepath.Dir(mf[1]), "source.json"))
	if err != nil || json.Unmarshal(b, &src) != nil {
		t.Fatalf("source.json: %v", err)
	}
	if src.Workspace != gw || len(src.WorkspaceFiles) < 2 {
		t.Errorf("source.json workspace=%q files=%+v, want %q and >=2 files", src.Workspace, src.WorkspaceFiles, gw)
	}
	// Cache hit still exports GOWORK=off and still prints the exact set-aside note.
	rc2, so2, se2 := runEnv(t, m, "-std", "none")
	if rc2 != 0 || so2 != so || se2 != wantNote {
		t.Errorf("cache hit: exit %d\nstdout match=%v\nstderr=%q\nwant=%q", rc2, so2 == so, se2, wantNote)
	}
}

// When the workspace adds a module the build needs under -tags foo (the wsonly
// half of TestBuildCompatWorkspace), mangosim env refuses the set-aside,
// reports the whole "not set aside" note on stderr, and prints neither
// GOWORK=off nor -modfile.
func TestEnvCompatWorkspaceRefused(t *testing.T) {
	offlineEnv(t)
	t.Setenv("GOWORK", "")
	ver := xsysEnvVersion(t)
	ws := t.TempDir()
	m := xsysWorkspace(t, ws, ver)
	gw := filepath.Join(ws, "go.work")
	wsonly := filepath.Join(ws, "wsonly")
	for p, body := range map[string]string{
		gw:                              "go 1.24\n\nuse (\n\t./m\n\t./wsonly\n)\n",
		filepath.Join(wsonly, "go.mod"): "module example.com/wsonly\n\ngo 1.24\n",
		filepath.Join(wsonly, "w.go"):   "package wsonly\n",
		filepath.Join(m, "foo.go"):      "//go:build foo\n\npackage xsysmod\n\nimport _ \"example.com/wsonly\"\n",
	} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("GOFLAGS", "-mod=mod -tags=foo")
	rc, so, se := runEnv(t, m, "-std", "none")
	wantRefused := "# mangosim env: compat overlay not applied: workspace mode (" + gw + "), which -modfile cannot be combined with; not set aside with GOWORK=off: example.com/wsonly would be nothing (not in the build list) instead of directory " + wsonly + "\n"
	if rc != 0 {
		t.Fatalf("refused workspace: exit %d\n%s\nstderr %s", rc, so, se)
	}
	if strings.Contains(so, "GOWORK=off") || strings.Contains(so, "-modfile") || strings.Contains(so, envUserGoworkVar) {
		t.Errorf("refused workspace exported GOWORK=off, -modfile, or %s:\n%s", envUserGoworkVar, so)
	}
	if se != wantRefused {
		t.Errorf("stderr =\n%q\nwant\n%q", se, wantRefused)
	}
	// Control without -tags=foo: wsonly is not compiled, so set-aside succeeds.
	t.Setenv("GOFLAGS", "-mod=mod")
	rc2, so2, se2 := runEnv(t, m, "-std", "none")
	wantAside := "# mangosim env: compat: " + gw + " set aside (GOWORK=off) to apply the overlays: this module's build list is the same without it\n"
	if rc2 != 0 || !strings.Contains(so2, "-modfile=") || !strings.Contains("\n"+so2, "\nexport GOWORK=off\n") || se2 != wantAside {
		t.Errorf("control without -tags=foo: exit %d\nstdout:\n%s\nstderr:\n%q", rc2, so2, se2)
	}
	// Caller-supplied settings.Tags (as mangosim check passes -tags outside
	// GOFLAGS) must also reach CheckWorkspace and refuse.
	ceTags, err := compatEnv("go", m, "", "-mod=mod", stdoverlay.Build{}, compat.Settings{Tags: "foo"})
	if err != nil || ceTags.workspace != "" || ceTags.prep.Build.Overlay != "" || len(ceTags.notes) != 1 || !strings.Contains(ceTags.notes[0], "not set aside with GOWORK=off: example.com/wsonly") {
		t.Errorf("settings.Tags=foo: err=%v workspace=%q overlay=%q notes=%q", err, ceTags.workspace, ceTags.prep.Build.Overlay, ceTags.notes)
	}
}

// The compat directory of a workspace changes when go.work or a used module's
// go.mod changes; a source file change re-runs the workspace proof and reuses
// the directory only when the proof still agrees; editing go.work or a used
// module's go.mod also marks the earlier env stale in mangosim exec.
func TestEnvCompatWorkspaceKey(t *testing.T) {
	offlineEnv(t)
	t.Setenv("GOWORK", "")
	ver := xsysEnvVersion(t)
	ws := t.TempDir()
	m := xsysWorkspace(t, ws, ver)
	gw := filepath.Join(ws, "go.work")
	other := filepath.Join(ws, "other")
	for p, body := range map[string]string{
		gw:                               "go 1.24\n\nuse (\n\t./m\n\t./other\n)\n",
		filepath.Join(other, "go.mod"):   "module example.com/other\n\ngo 1.24\n",
		filepath.Join(other, "other.go"): "package other\n\nvar X = 1\n",
	} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	_, gf1, cdir1 := envCompat(t, m, "-std", "none")
	var src1 compatSource
	if b, err := os.ReadFile(filepath.Join(cdir1, "source.json")); err != nil || json.Unmarshal(b, &src1) != nil {
		t.Fatalf("source.json: %v", err)
	}
	bin1 := binWith("golang.org/x/sys@" + ver + " => ./.mangosim/compat-" + src1.Key + "/mod/golang.org/x/sys@" + ver)
	env1 := func(k string) string {
		if k == "GOFLAGS" {
			return gf1
		}
		return ""
	}
	if x := execCompat(bin1, env1, ""); x.stale {
		t.Errorf("before edits: mangosim exec says stale (%s)", x.changed)
	}

	// 1. Adding a comment line to go.work gives another compat directory.
	if err := os.WriteFile(gw, []byte("go 1.24\n// comment\n\nuse (\n\t./m\n\t./other\n)\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if x := execCompat(bin1, env1, ""); !x.stale || x.changed != "../go.work" {
		t.Errorf("after editing go.work: stale=%v changed=%q, want stale with ../go.work", x.stale, x.changed)
	}
	_, _, cdir2 := envCompat(t, m, "-std", "none")
	if cdir2 == cdir1 {
		t.Errorf("adding a comment to go.work reused %s", cdir1)
	}

	// 2. Changing the go line of a used module's go.mod gives another directory.
	if err := os.WriteFile(filepath.Join(other, "go.mod"), []byte("module example.com/other\n\ngo 1.23\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if x := execCompat(bin1, env1, ""); !x.stale || x.changed != "../go.work and ../other/go.mod" {
		t.Errorf("after editing other/go.mod: stale=%v changed=%q, want ../go.work and ../other/go.mod", x.stale, x.changed)
	}
	_, _, cdir3 := envCompat(t, m, "-std", "none")
	if cdir3 == cdir2 || cdir3 == cdir1 {
		t.Errorf("changing other/go.mod reused %s (cdir1=%s cdir2=%s)", cdir3, cdir1, cdir2)
	}

	// 3. A source file change re-runs the proof, and the directory is reused
	// only when the proof still agrees.
	st3, err := os.Stat(filepath.Join(cdir3, "overlay.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(other, "other.go"), []byte("package other\n\nvar X = 2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	extra := filepath.Join(m, "extra.go")
	if err := os.WriteFile(extra, []byte("package xsysmod\n\nvar Y = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, _, cdir4 := envCompat(t, m, "-std", "none")
	if cdir4 != cdir3 {
		t.Errorf("source change keeping proof valid moved compat dir from %s to %s", cdir3, cdir4)
	}
	if st4, err := os.Stat(filepath.Join(cdir4, "overlay.json")); err != nil || !st3.ModTime().Equal(st4.ModTime()) {
		t.Errorf("source change keeping proof valid rewrote overlay.json (%v)", err)
	}
	// Now make extra.go import the other workspace module without touching
	// go.work or any go.mod: the proof must re-run and refuse, not reuse cdir3.
	if err := os.WriteFile(extra, []byte("package xsysmod\n\nimport _ \"example.com/other\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rcRef, soRef, seRef := runEnv(t, m, "-std", "none")
	wantRef := "not set aside with GOWORK=off: example.com/other would be nothing (not in the build list) instead of directory " + other
	if rcRef != 0 || strings.Contains(soRef, "GOWORK=off") || strings.Contains(soRef, "-modfile") || !strings.Contains(seRef, wantRef) {
		t.Errorf("source change breaking proof: exit %d\nstdout:\n%s\nstderr:\n%q\nwant stderr containing %q", rcRef, soRef, seRef, wantRef)
	}
	// Reverting the import lets the proof agree again and reuses cdir3.
	if err := os.WriteFile(extra, []byte("package xsysmod\n\nvar Y = 2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, _, cdir5 := envCompat(t, m, "-std", "none")
	if cdir5 != cdir3 {
		t.Errorf("reverting source change moved compat dir from %s to %s", cdir3, cdir5)
	}
}

// B1: a cached workspace set-aside must never skip the proof. After eval1 sets
// go.work aside and populates the cache, an edit that changes what workOff
// resolves (an added source import or a go.work replace target's go.mod) must
// make eval2 on the same cache print the exact refusal of a fresh eval and no
// GOWORK=off.
func TestEnvCompatWorkspaceCacheReproves(t *testing.T) {
	writeTree := func(t *testing.T, files map[string]string) {
		t.Helper()
		for p, body := range files {
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	checkRefusesLikeFresh := func(t *testing.T, m, wantSub string) {
		t.Helper()
		rc2, so2, se2 := runEnv(t, m, "-std", "none")
		if rc2 != 0 {
			t.Fatalf("cached eval2: exit %d\nstdout:\n%s\nstderr:\n%s", rc2, so2, se2)
		}
		if strings.Contains(so2, "GOWORK=off") || strings.Contains(so2, "-modfile") || strings.Contains(so2, envUserGoworkVar) {
			t.Errorf("cached eval2 exported GOWORK=off, -modfile, or %s:\n%s", envUserGoworkVar, so2)
		}
		if !strings.Contains(se2, wantSub) {
			t.Errorf("cached eval2 stderr =\n%q\nwant substring %q", se2, wantSub)
		}
		t.Setenv("XDG_CACHE_HOME", t.TempDir())
		rcF, soF, seF := runEnv(t, m, "-std", "none")
		if rcF != 0 || so2 != soF || se2 != seF {
			t.Errorf("cached eval2 differed from fresh eval (rcF=%d):\ncached stdout:\n%s\nfresh stdout:\n%s\ncached stderr:\n%q\nfresh stderr:\n%q", rcF, so2, soF, se2, seF)
		}
	}

	ver := xsysEnvVersion(t)

	t.Run("import_of_replaced_workspace_module", func(t *testing.T) {
		offlineEnv(t)
		t.Setenv("GOWORK", "")
		ws := t.TempDir()
		m := xsysWorkspace(t, ws, ver)
		wsonly := filepath.Join(ws, "wsonly")
		wsold := filepath.Join(ws, "wsold")
		writeTree(t, map[string]string{
			filepath.Join(ws, "go.work"):    "go 1.24\n\nuse (\n\t./m\n\t./wsonly\n)\n",
			filepath.Join(wsonly, "go.mod"): "module example.com/wsonly\n\ngo 1.24\n",
			filepath.Join(wsonly, "w.go"):   "package wsonly\n",
			filepath.Join(wsold, "go.mod"):  "module example.com/wsonly\n\ngo 1.24\n",
			filepath.Join(wsold, "w.go"):    "package wsonly\n",
		})
		gm, err := os.ReadFile(filepath.Join(m, "go.mod"))
		if err != nil {
			t.Fatal(err)
		}
		gm = append(gm, []byte("\nrequire example.com/wsonly v0.0.0\n\nreplace example.com/wsonly => ../wsold\n")...)
		if err := os.WriteFile(filepath.Join(m, "go.mod"), gm, 0o644); err != nil {
			t.Fatal(err)
		}
		rc1, so1, se1 := runEnv(t, m, "-std", "none")
		if rc1 != 0 || !strings.Contains("\n"+so1, "\nexport GOWORK=off\n") || !strings.Contains(so1, "-modfile=") {
			t.Fatalf("eval1 did not set go.work aside: exit %d\nstdout:\n%s\nstderr:\n%s", rc1, so1, se1)
		}
		if err := os.WriteFile(filepath.Join(m, "use.go"), []byte("package xsysmod\n\nimport _ \"example.com/wsonly\"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		checkRefusesLikeFresh(t, m, "not set aside with GOWORK=off: example.com/wsonly would be directory "+wsold+" instead of directory "+wsonly)
	})

	t.Run("import_of_unrequired_workspace_module", func(t *testing.T) {
		offlineEnv(t)
		t.Setenv("GOWORK", "")
		ws := t.TempDir()
		m := xsysWorkspace(t, ws, ver)
		wsonly := filepath.Join(ws, "wsonly")
		writeTree(t, map[string]string{
			filepath.Join(ws, "go.work"):    "go 1.24\n\nuse (\n\t./m\n\t./wsonly\n)\n",
			filepath.Join(wsonly, "go.mod"): "module example.com/wsonly\n\ngo 1.24\n",
			filepath.Join(wsonly, "w.go"):   "package wsonly\n",
		})
		rc1, so1, se1 := runEnv(t, m, "-std", "none")
		if rc1 != 0 || !strings.Contains("\n"+so1, "\nexport GOWORK=off\n") || !strings.Contains(so1, "-modfile=") {
			t.Fatalf("eval1 did not set go.work aside: exit %d\nstdout:\n%s\nstderr:\n%s", rc1, so1, se1)
		}
		if err := os.WriteFile(filepath.Join(m, "use.go"), []byte("package xsysmod\n\nimport _ \"example.com/wsonly\"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		checkRefusesLikeFresh(t, m, "not set aside with GOWORK=off: example.com/wsonly would be nothing (not in the build list) instead of directory "+wsonly)
	})

	t.Run("gowork_replace_target_gomod_edit", func(t *testing.T) {
		offlineEnv(t)
		t.Setenv("GOWORK", "")
		ws := t.TempDir()
		lib1 := filepath.Join(ws, "lib1")
		lib2 := filepath.Join(ws, "lib2")
		depfork := filepath.Join(ws, "depfork")
		other := filepath.Join(ws, "other")
		writeTree(t, map[string]string{
			filepath.Join(lib1, "go.mod"):    "module example.com/lib\n\ngo 1.24\n",
			filepath.Join(lib1, "lib.go"):    "package lib\n",
			filepath.Join(lib2, "go.mod"):    "module example.com/lib\n\ngo 1.24\n",
			filepath.Join(lib2, "lib.go"):    "package lib\n",
			filepath.Join(depfork, "go.mod"): "module example.com/dep\n\ngo 1.24\n",
			filepath.Join(depfork, "dep.go"): "package dep\n",
			filepath.Join(other, "go.mod"):   "module example.com/other\n\ngo 1.24\n\nrequire example.com/dep v0.0.0\n",
			filepath.Join(other, "other.go"): "package other\n",
		})
		m := xsysFixture(t, ws, "m", ver)
		gm, err := os.ReadFile(filepath.Join(m, "go.mod"))
		if err != nil {
			t.Fatal(err)
		}
		gm = append(gm, []byte("\nrequire example.com/lib v0.1.0\n\nreplace example.com/lib v0.1.0 => ../lib1\n")...)
		writeTree(t, map[string]string{
			filepath.Join(m, "go.mod"):     string(gm),
			filepath.Join(m, "use_lib.go"): "package xsysmod\n\nimport _ \"example.com/lib\"\n",
		})
		c := exec.Command("go", "mod", "tidy")
		c.Dir = m
		c.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=")
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("go mod tidy in %s: %v\n%s", m, err, out)
		}
		writeTree(t, map[string]string{
			filepath.Join(ws, "go.work"): "go 1.24\n\nuse (\n\t./m\n\t./other\n)\n\nreplace (\n\texample.com/dep => ./depfork\n\texample.com/lib v0.1.0 => ./lib1\n\texample.com/lib v0.2.0 => ./lib2\n)\n",
		})
		rc1, so1, se1 := runEnv(t, m, "-std", "none")
		if rc1 != 0 || !strings.Contains("\n"+so1, "\nexport GOWORK=off\n") || !strings.Contains(so1, "-modfile=") {
			t.Fatalf("eval1 did not set go.work aside: exit %d\nstdout:\n%s\nstderr:\n%s", rc1, so1, se1)
		}
		// Edit only depfork/go.mod (go.work and every used module's go.mod are
		// untouched): workspace MVS now selects example.com/lib v0.2.0 => lib2,
		// while GOWORK=off still selects v0.1.0 => lib1.
		if err := os.WriteFile(filepath.Join(depfork, "go.mod"), []byte("module example.com/dep\n\ngo 1.24\n\nrequire example.com/lib v0.2.0\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		checkRefusesLikeFresh(t, m, "not set aside with GOWORK=off: example.com/lib would be directory "+lib1+" instead of directory "+lib2)
	})

	t.Run("import_behind_settings_tags", func(t *testing.T) {
		offlineEnv(t)
		t.Setenv("GOWORK", "")
		ws := t.TempDir()
		m := xsysWorkspace(t, ws, ver)
		wsonly := filepath.Join(ws, "wsonly")
		writeTree(t, map[string]string{
			filepath.Join(ws, "go.work"):    "go 1.24\n\nuse (\n\t./m\n\t./wsonly\n)\n",
			filepath.Join(wsonly, "go.mod"): "module example.com/wsonly\n\ngo 1.24\n",
			filepath.Join(wsonly, "w.go"):   "package wsonly\n",
		})
		// Populate the cache for settings.Tags="foo" (as mangosim check passes
		// -tags outside GOFLAGS) while wsonly is not yet imported.
		ce1, err := compatEnv("go", m, "", "-mod=mod", stdoverlay.Build{}, compat.Settings{Tags: "foo"})
		if err != nil || ce1.workspace == "" || ce1.prep.Build.Overlay == "" {
			t.Fatalf("eval1 with settings.Tags=foo did not set aside: err=%v ws=%q ov=%q notes=%q", err, ce1.workspace, ce1.prep.Build.Overlay, ce1.notes)
		}
		// Add a tagged file importing wsonly: cached eval2 must pass settings.Tags
		// to CheckWorkspace and refuse, not reuse the cached set-aside.
		if err := os.WriteFile(filepath.Join(m, "foo.go"), []byte("//go:build foo\n\npackage xsysmod\n\nimport _ \"example.com/wsonly\"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		ce2, err := compatEnv("go", m, "", "-mod=mod", stdoverlay.Build{}, compat.Settings{Tags: "foo"})
		if err != nil || ce2.workspace != "" || ce2.prep.Build.Overlay != "" || len(ce2.notes) != 1 || !strings.Contains(ce2.notes[0], "not set aside with GOWORK=off: example.com/wsonly") {
			t.Errorf("cached eval2 with settings.Tags=foo: err=%v ws=%q ov=%q notes=%q", err, ce2.workspace, ce2.prep.Build.Overlay, ce2.notes)
		}
	})
}

// B2: a vendored module with the caller's GOWORK=off gives the same vendor-mode
// output as outside workspace mode (origin/main's output), even when a go.work
// sits above the module.
func TestEnvCompatVendorGoworkOff(t *testing.T) {
	offlineEnv(t)
	ver := xsysEnvVersion(t)
	ws := t.TempDir()
	v := xsysFixture(t, ws, "v", ver)
	for _, args := range [][]string{{"mod", "tidy"}, {"mod", "vendor"}} {
		c := exec.Command("go", args...)
		c.Dir = v
		c.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=")
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("go %v: %v\n%s", args, err, out)
		}
	}
	t.Setenv("GOFLAGS", "")
	t.Setenv("GOWORK", "")
	rcBase, soBase, seBase := runEnv(t, v, "-std", "none")
	if rcBase != 0 || seBase != "" || strings.Contains(soBase, "-modfile") || !strings.Contains(soBase, "-overlay=") {
		t.Fatalf("baseline vendor: exit %d\nstdout:\n%s\nstderr:\n%q", rcBase, soBase, seBase)
	}
	mdirBase := moduleCopies(t, v)

	// Place a go.work above the vendored module, then run with caller GOWORK=off:
	// output must match the non-workspace baseline identically (same cache).
	if err := os.WriteFile(filepath.Join(ws, "go.work"), []byte("go 1.24\n\nuse ./v\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOWORK", "off")
	rcOff, soOff, seOff := runEnv(t, v, "-std", "none")
	if rcOff != 0 || seOff != "" || soOff != soBase {
		t.Errorf("vendored module with GOWORK=off (same cache): exit %d\nstdout:\n%s\nwant:\n%s\nstderr:\n%q", rcOff, soOff, soBase, seOff)
	}

	// Same check on a cold cache and without .mangosim: vendor mode is still
	// chosen, the same compat key is computed, .mangosim/compat-<key> is kept,
	// and no GOWORK or marker is exported.
	if err := os.RemoveAll(filepath.Join(v, compatSubdir)); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	rcCold, soCold, seCold := runEnv(t, v, "-std", "none")
	if rcCold != 0 || seCold != "" || strings.Contains(soCold, "GOWORK") || strings.Contains(soCold, envUserGoworkVar) || strings.Contains(soCold, "-modfile") || !strings.Contains(soCold, "-overlay=") {
		t.Fatalf("vendored module with GOWORK=off (cold cache): exit %d\nstdout:\n%s\nstderr:\n%q", rcCold, soCold, seCold)
	}
	if got := moduleCopies(t, v); got != mdirBase {
		t.Errorf("cold cache module copies = %s, want %s", got, mdirBase)
	}
	if !strings.Contains(soCold, "(module copies in "+mdirBase+")") {
		t.Errorf("cold cache stdout lacks vendor module copies comment for %s:\n%s", mdirBase, soCold)
	}
}

// go env -w GOFLAGS=-mod=mod inside a workspace degrades to the refusal note
// with rc 0 (as prepare does), instead of failing rc 2 in WorkspaceFiles.
func TestEnvCompatWorkspaceGoEnvModMod(t *testing.T) {
	offlineEnv(t)
	ver := xsysEnvVersion(t)
	ws := t.TempDir()
	m := xsysWorkspace(t, ws, ver)
	gw := filepath.Join(ws, "go.work")
	if err := os.WriteFile(gw, []byte("go 1.24\n\nuse ./m\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	goenv := filepath.Join(t.TempDir(), "go.env")
	if err := os.WriteFile(goenv, []byte("GOFLAGS=-mod=mod\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOENV", goenv)
	t.Setenv("GOWORK", "")
	t.Setenv("GOFLAGS", "")
	os.Unsetenv("GOFLAGS")
	rc, so, se := runEnv(t, m, "-std", "none")
	if rc != 0 {
		t.Fatalf("go env -w GOFLAGS=-mod=mod in workspace: exit %d, want 0\nstdout:\n%s\nstderr:\n%s", rc, so, se)
	}
	if strings.Contains(so, "GOWORK=off") || strings.Contains(so, "-modfile") || strings.Contains(so, envUserGoworkVar) {
		t.Errorf("exported GOWORK=off, -modfile, or %s:\n%s", envUserGoworkVar, so)
	}
	wantPrefix := "# mangosim env: compat overlay not applied: workspace mode (" + gw + "), which -modfile cannot be combined with; not set aside with GOWORK=off:"
	if !strings.Contains(se, wantPrefix) || !strings.Contains(se, "-mod may only be set to readonly or vendor when in workspace mode") {
		t.Errorf("stderr =\n%q\nwant prefix %q and workspace -mod refusal", se, wantPrefix)
	}
}

// TestEnvWorkspaceApplied (acceptance): a package in a go.work workspace module
// calling unix.Flock (beside a second workspace module not in its ./...) passes
// under eval "$(mangosim env)" && go test -exec 'mangosim exec', and ends
// [setup failed] with -compat none.
func TestEnvWorkspaceApplied(t *testing.T) {
	if testing.Short() {
		t.Skip("builds x/sys for wasip1 in a workspace and runs go test -exec")
	}
	offlineEnv(t)
	t.Setenv("GOWORK", "")
	ver := xsysEnvVersion(t)
	ws := t.TempDir()
	m := xsysWorkspace(t, ws, ver)
	other := filepath.Join(ws, "other")
	gw := filepath.Join(ws, "go.work")
	for p, body := range map[string]string{
		gw:                               "go 1.24\n\nuse (\n\t./m\n\t./other\n)\n",
		filepath.Join(other, "go.mod"):   "module example.com/other\n\ngo 1.24\n",
		filepath.Join(other, "other.go"): "package other\n\nvar X = 1\n",
	} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	bin := buildMangosim(t)
	so, _, _ := envCompat(t, m)
	if !strings.Contains("\n"+so, "\nexport GOWORK=off\n") {
		t.Fatalf("mangosim env did not export GOWORK=off:\n%s", so)
	}
	out, ok := evalGoTest(t, m, so, bin, t.TempDir(), "-v", "-run", "TestFlock|TestNoMangosimDir", ".")
	if !ok || !regexp.MustCompile(`(?m)^ok\s+xsysmod\b`).MatchString(out) || !strings.Contains(out, "--- PASS: TestNoMangosimDir") {
		t.Fatalf("workspace with compat: want ok and TestNoMangosimDir passed\n%s", out)
	}
	t.Logf("workspace with compat:\n%s", out)

	// Control: -compat none in workspace mode (no -mod=mod, which workspace mode refuses) fails [setup failed].
	t.Setenv("GOFLAGS", "")
	rc, none, se := runEnv(t, m, "-compat", "none")
	if rc != 0 || strings.Contains(none, "-modfile") || strings.Contains(none, "GOWORK=off") {
		t.Fatalf("-compat none: exit %d\n%s%s", rc, none, se)
	}
	out, ok = evalGoTest(t, m, none, bin, t.TempDir(), "-run", "TestFlock", ".")
	if ok || !strings.Contains(out, "[setup failed]") || !strings.Contains(out, "build constraints exclude all Go files") {
		t.Errorf("-compat none in workspace: want [setup failed] and build constraints exclude all Go files\n%s", out)
	}
	t.Logf("workspace -compat none:\n%s", out)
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
