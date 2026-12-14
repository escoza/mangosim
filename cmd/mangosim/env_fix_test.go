package main

import (
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"go.escoza.com/mangosim/compat"
	"go.escoza.com/mangosim/stdoverlay"
)

// hasFlag, dropFlag and withTrimpath read quoted GOFLAGS fields through
// internal/goflags without splitting inside quotes.
func TestGoflagsFieldsQuoted(t *testing.T) {
	for _, c := range []struct {
		goflags, name string
		ok            bool
	}{
		{"'-modfile=alt.mod'", "modfile", true}, // the field the go command reads as -modfile=alt.mod
		{`"--modfile=a b.mod"`, "modfile", true},
		{"'-tags=a b' -tags=c", "tags", true},
		{"-tags=c '-tags=a b'", "tags", true},
		{"-tags='a b'", "tags", true}, // as the go command splits it
		{"'' -x", "x", true},          // '' is not a flag
		{"'-tags=a", "tags", false},   // unterminated: not a flag
		{"'-trimpath'", "trimpath", true},
	} {
		if h := hasFlag(c.goflags, c.name); h != c.ok {
			t.Errorf("hasFlag(%q, %s) = %v, want %v", c.goflags, c.name, h, c.ok)
		}
	}
	for _, c := range []struct{ goflags, name, want string }{
		{"'-tags=a b' -mod=mod", "mod", "'-tags=a b'"},
		{"'-tags=a b' -mod=mod", "tags", "-mod=mod"},
		{`-x "-overlay=/a b.json" -y`, "overlay", "-x -y"},
		{"'-modfile=alt.mod' -v", "modfile", "-v"},
		{"'' -x", "x", "''"},
	} {
		if got := dropFlag(c.goflags, c.name); got != c.want {
			t.Errorf("dropFlag(%q, %s) = %q, want %q", c.goflags, c.name, got, c.want)
		}
	}
	for _, c := range []struct{ goflags, want string }{
		{"'-gcflags=all=-l -trimpath=/elsewhere'", "'-gcflags=all=-l -trimpath=/elsewhere' -trimpath"}, // the compiler flag is not the go command's -trimpath
		{"'-trimpath' -v", "'-trimpath' -v"},
		{`"-trimpath=false"`, `"-trimpath=false"`},
		{"-gcflags=all=-l", "-gcflags=all=-l -trimpath"},
	} {
		if got := withTrimpath(c.goflags); got != c.want {
			t.Errorf("withTrimpath(%q) = %q, want %q", c.goflags, got, c.want)
		}
	}
}

// mangosim env refuses GOFLAGS that the go command refuses to split, rather
// than adding its flags after an unterminated quote.
func TestEnvGoflagsUnterminated(t *testing.T) {
	dir := plainModule(t)
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	for _, g := range []string{"'-tags=a b", `-v "-tags=a`} {
		t.Setenv("GOFLAGS", g)
		rc, so, se := runEnv(t, dir, "-std", "none", "-compat", "none")
		if rc != 2 || !strings.Contains(se, "unterminated") || strings.Contains(so, "export") {
			t.Errorf("GOFLAGS=%s: rc %d, want 2 with unterminated and no export\nstdout %s\nstderr %s", g, rc, so, se)
		}
	}
}

// plainModule is a module with a plain test file and one behind the sim build
// tag, and alt.mod, a copy of its go.mod.
func plainModule(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	mod := "module example.com/m\n\ngo 1.21\n"
	for name, src := range map[string]string{
		"go.mod":      mod,
		"alt.mod":     mod,
		"a_test.go":   "package m\n\nimport \"testing\"\n\nfunc TestPlain(t *testing.T) {}\n",
		"sim_test.go": "//go:build sim\n\npackage m\n\nimport \"testing\"\n\nfunc TestSim(t *testing.T) {}\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// userGoflags takes the go env file's GOFLAGS while GOFLAGS is unset or empty.
func TestEnvUserGoflagsFile(t *testing.T) {
	cache := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cache)
	own := filepath.Join(cache, "mangosim")
	for _, c := range []struct {
		name, goflags, user, out, file, want string
	}{
		{"empty GOFLAGS: the file's", "", "", "", "-tags=sim", "-tags=sim"},
		{"GOFLAGS set: the file is ignored", "-v", "", "", "-tags=sim", "-v"},
		{"GOFLAGS one space: set, file ignored", " ", "", "", "-tags=sim", ""},
		{"cleared after eval: the file's", "", "-tags=a", "-tags=a -trimpath", "-tags=sim", "-tags=sim"},
		{"eval'd shell: the recorded flags", "-tags=sim -trimpath", "-tags=sim", "-tags=sim -trimpath", "-tags=sim", "-tags=sim"},
		{"file with mangosim's overlay: dropped", "", "", "", "-tags=sim -overlay=" + own + "/std-1/overlay.json", "-tags=sim"},
		{"no file flags", "", "", "", "", ""},
		{"quoted mangosim overlay: dropped", "'-overlay=" + own + "/std-1/overlay.json' -v", "", "", "", "-v"},
	} {
		env := map[string]string{"GOFLAGS": c.goflags, envUserGoflagsVar: c.user, envGoflagsVar: c.out}
		if got := userGoflags(func(k string) string { return env[k] }, c.file); got != c.want {
			t.Errorf("%s: userGoflags = %q, want %q", c.name, got, c.want)
		}
	}
}

// GOFLAGS set with go env -w are the caller's: mangosim env keeps them, so a
// test behind a -tags build tag still builds, and -modfile still names the
// modfile when no compat overlay applies.
func TestEnvGoflagsFromEnvFile(t *testing.T) {
	dir := plainModule(t)
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv(envGoflagsVar, "")
	t.Setenv(envUserGoflagsVar, "")
	for _, c := range []struct{ file, wantUser string }{
		{"-tags=sim", "-tags=sim"},
		{"-modfile=alt.mod", "-modfile=alt.mod"},
	} {
		for _, unset := range []bool{false, true} {
			goenv := filepath.Join(t.TempDir(), "env")
			if err := os.WriteFile(goenv, []byte("GOFLAGS="+c.file+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			t.Setenv("GOENV", goenv)
			t.Setenv("GOFLAGS", "")
			if unset {
				os.Unsetenv("GOFLAGS")
			}
			rc, so, se := runEnv(t, dir, "-std", "none")
			vars := envVars(t, so)
			if rc != 0 || vars[envUserGoflagsVar] != c.wantUser || vars["GOFLAGS"] != c.wantUser+" -trimpath" {
				t.Errorf("go env file GOFLAGS=%s (env unset %v): rc %d, %s=%q, GOFLAGS=%q; want %q first\n%s", c.file, unset, rc, envUserGoflagsVar, vars[envUserGoflagsVar], vars["GOFLAGS"], c.wantUser, se)
				continue
			}
			if c.file != "-tags=sim" {
				continue
			}
			l := exec.Command("go", "list", "-f", "{{.TestGoFiles}}", ".")
			l.Dir = dir
			l.Env = append(os.Environ(), "GOOS="+vars["GOOS"], "GOARCH="+vars["GOARCH"], "GOFLAGS="+vars["GOFLAGS"])
			out, err := l.CombinedOutput()
			if err != nil || !strings.Contains(string(out), "sim_test.go") {
				t.Errorf("go list after the eval: %v %s, want sim_test.go", err, out)
			}
		}
	}
}

// shadowUndo undoes each of an earlier eval's shadow settings only while it is
// still in place, and lines prints an empty one as unset.
func TestEnvShadowUndo(t *testing.T) {
	root := "/c/mangosim/std-1/goroot"
	bin := root + "/bin"
	for _, c := range []struct {
		name string
		env  map[string]string
		want []string
	}{
		{"no earlier shadow", map[string]string{"GOROOT": root, "GOTOOLCHAIN": "local", "PATH": bin + ":/usr/bin"}, nil},
		{"all in place", map[string]string{envGorootVar: root, envUserGotoolchainVar: "auto", "GOROOT": root, "GOTOOLCHAIN": "local", "PATH": bin + ":/usr/bin"},
			[]string{"GOROOT=", "GOTOOLCHAIN=auto", "PATH=/usr/bin"}},
		{"caller's GOROOT back", map[string]string{envGorootVar: root, envUserGorootVar: "/sdk/go", "GOROOT": root}, []string{"GOROOT=/sdk/go"}},
		{"GOROOT changed since: kept", map[string]string{envGorootVar: root, "GOROOT": "/sdk/go"}, nil},
		{"GOROOT a prefix of the shadow: kept", map[string]string{envGorootVar: root, "GOROOT": root + "x"}, nil},
		{"GOTOOLCHAIN changed since: kept", map[string]string{envGorootVar: root, "GOTOOLCHAIN": "go1.27.3"}, nil},
		{"GOTOOLCHAIN unset since: kept", map[string]string{envGorootVar: root}, nil},
		{"shadow bin in the middle", map[string]string{envGorootVar: root, "PATH": "/a:" + bin + ":/b"}, []string{"PATH=/a:/b"}},
		{"shadow bin last", map[string]string{envGorootVar: root, "PATH": "/a:" + bin}, []string{"PATH=/a"}},
		{"shadow bin twice: both removed", map[string]string{envGorootVar: root, "PATH": bin + ":" + bin + ":/a"}, []string{"PATH=/a"}},
		{"shadow bin twice, apart: both removed", map[string]string{envGorootVar: root, "PATH": "/x:" + bin + ":/a:" + bin}, []string{"PATH=/x:/a"}},
		{"another bin: kept", map[string]string{envGorootVar: root, "PATH": root + "x/bin:/a"}, nil},
	} {
		got := shadowUndo(func(k string) string { return c.env[k] })
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: shadowUndo = %q, want %q", c.name, got, c.want)
		}
	}
	e := guestEnv{kvs: []string{"GOROOT=", "GOROOT=/r", "GOTOOLCHAIN=", envGorootVar + "=", envUserGorootVar + "=", envUserGotoolchainVar + "=", envUserGoflagsFileVar + "=", envUserGoflagsVar + "=", envGomodVar + "=", "PATH="}}
	want := []string{"unset GOROOT", "export GOROOT=" + shellQuote("/r"), "unset GOTOOLCHAIN", "unset " + envGorootVar, "unset " + envUserGorootVar, "unset " + envUserGotoolchainVar, "unset " + envUserGoflagsFileVar, "export " + envUserGoflagsVar + "=" + shellQuote(""), "unset " + envGomodVar, "export PATH=" + shellQuote("")}
	if got := e.lines(); !slices.Equal(got, want) {
		t.Errorf("lines =\n %q, want\n %q", got, want)
	}
}

// evalIn is the environment after eval "$out" in a shell with env.
func evalIn(t *testing.T, env map[string]string, out string) map[string]string {
	t.Helper()
	c := exec.Command("sh", "-c", out+"\nenv -0")
	for k, v := range env {
		c.Env = append(c.Env, k+"="+v)
	}
	b, err := c.Output()
	if err != nil {
		t.Fatalf("sh: %v\n%s", err, out)
	}
	m := map[string]string{}
	for _, kv := range strings.Split(string(b), "\x00") {
		if k, v, ok := strings.Cut(kv, "="); ok && k != "PWD" && k != "OLDPWD" && k != "SHLVL" && k != "_" {
			m[k] = v
		}
	}
	return m
}

// A second eval in a shell whose first eval used a shadow GOROOT gives what a
// fresh shell gets: no shadow (GOROOT unset, the caller's GOTOOLCHAIN and PATH
// back) where none is needed, and a shadow of the caller's toolchain where one
// is. Each row is one cell of the re-eval matrix: the state the shell is in,
// then the directory of the second eval.
func TestEnvShadowReeval(t *testing.T) {
	dir := plainModule(t)
	t.Setenv("GOENV", "off")
	b, err := exec.Command("go", "env", "GOROOT").Output()
	if err != nil {
		t.Fatal(err)
	}
	root := strings.TrimSpace(string(b))
	keys := []string{"GOROOT", "GOTOOLCHAIN", "PATH", "GOFLAGS", envGoflagsVar, envUserGoflagsVar, envUserGoflagsFileVar, envGomodVar, envGorootVar, envUserGorootVar, envUserGotoolchainVar}
	shell := map[string]string{"PATH": os.Getenv("PATH"), "GOTOOLCHAIN": "path", "HOME": os.Getenv("HOME")}
	// A GOROOT under GOMODCACHE needs a shadow (A), and a second cache dir
	// gives a second shadow root of it (B). The none case has its own cache
	// dir, since the overlay's cache key does not cover GOMODCACHE.
	type where struct{ modcache, cache string }
	none := where{t.TempDir(), t.TempDir()}
	a := where{filepath.Dir(root), t.TempDir()}
	bb := where{a.modcache, t.TempDir()}
	setShell := func(env map[string]string, w where) {
		t.Helper()
		for _, k := range keys {
			t.Setenv(k, env[k])
			if _, ok := env[k]; !ok {
				os.Unsetenv(k)
			}
		}
		t.Setenv("GOMODCACHE", w.modcache)
		t.Setenv("XDG_CACHE_HOME", w.cache)
	}
	run := func(env map[string]string, w where) map[string]string {
		t.Helper()
		setShell(env, w)
		rc, so, se := runEnv(t, dir, "-std", "fastpath", "-compat", "none")
		if rc != 0 {
			t.Fatalf("mangosim env: rc %d\n%s%s", rc, so, se)
		}
		return evalIn(t, env, so)
	}
	freshNo, freshA, freshB := run(shell, none), run(shell, a), run(shell, bb)
	if _, ok := freshNo["GOROOT"]; ok {
		t.Fatalf("no shadow wanted, got GOROOT=%s", freshNo["GOROOT"])
	}
	for _, f := range []map[string]string{freshA, freshB} {
		if f["GOROOT"] == "" || f[envGorootVar] != f["GOROOT"] || f[envUserGotoolchainVar] != "path" {
			t.Fatalf("shadow wanted, got %v", f)
		}
	}
	if freshA["GOROOT"] == freshB["GOROOT"] {
		t.Fatalf("shadows A and B share the root %s", freshA["GOROOT"])
	}
	with := func(env map[string]string, kv ...string) map[string]string {
		m := maps.Clone(env)
		for _, x := range kv {
			k, v, _ := strings.Cut(x, "=")
			m[k] = v
			if v == "" {
				delete(m, k)
			}
		}
		return m
	}
	binA := filepath.Join(freshA["GOROOT"], "bin")
	for _, c := range []struct {
		name  string
		from  map[string]string
		to    where
		fresh map[string]string
	}{
		{"A, then none", freshA, none, freshNo},
		{"A, then A", freshA, a, freshA},
		{"A, then B", freshA, bb, freshB},
		{"A, then none, then B", run(freshA, none), bb, freshB},
		{"A, then B, then none", run(freshA, bb), none, freshNo},
		{"A with its bin twice on PATH, then none", with(freshA, "PATH="+binA+string(filepath.ListSeparator)+freshA["PATH"]), none, freshNo},
		{"A with its bin twice on PATH, then B", with(freshA, "PATH="+binA+string(filepath.ListSeparator)+freshA["PATH"]), bb, freshB},
		{"A's markers only (GOROOT, GOTOOLCHAIN, PATH put back by hand), then none", with(freshA, "GOROOT=", "GOTOOLCHAIN=path", "PATH="+shell["PATH"]), none, freshNo},
		{"A's markers only, then B", with(freshA, "GOROOT=", "GOTOOLCHAIN=path", "PATH="+shell["PATH"]), bb, freshB},
	} {
		if got := run(c.from, c.to); !maps.Equal(got, c.fresh) {
			t.Errorf("%s:\n got %v\nwant %v (a fresh shell)", c.name, got, c.fresh)
		}
	}
	// mangosim check runs e.goCmd: after the undo, the caller's go (not the
	// old shadow's, first on this process's PATH) where no shadow is needed,
	// and the new shadow's where one is.
	sets, _ := stdSets("fastpath")
	for _, c := range []struct {
		name string
		to   where
		want string // "": the caller's go, outside A's root
	}{
		{"A, then none", none, ""},
		{"A, then A", a, filepath.Join(binA, "go")},
		{"A, then B", bb, filepath.Join(freshB["GOROOT"], "bin", "go")},
	} {
		setShell(freshA, c.to)
		t.Chdir(dir)
		e, err := computeEnv(sets, "", false, "", compat.Settings{})
		switch {
		case err != nil:
			t.Errorf("computeEnv, %s: %v", c.name, err)
		case c.want == "" && (!filepath.IsAbs(e.goCmd) || strings.HasPrefix(e.goCmd, freshA["GOROOT"])):
			t.Errorf("computeEnv, %s: goCmd %q, want the caller's go, outside %s", c.name, e.goCmd, freshA["GOROOT"])
		case c.want != "" && e.goCmd != c.want:
			t.Errorf("computeEnv, %s: goCmd %q, want the shadow's %q", c.name, e.goCmd, c.want)
		}
		if os.Getenv("GOROOT") != freshA["GOROOT"] || os.Getenv("PATH") != freshA["PATH"] {
			t.Errorf("computeEnv, %s, left GOROOT=%q PATH=%q, want the shell's back", c.name, os.Getenv("GOROOT"), os.Getenv("PATH"))
		}
	}
}

// shadowPairs, with no shadow needed, clears an earlier shadow eval's markers
// whenever they are set, also when nothing is left to undo (the caller put
// GOROOT, GOTOOLCHAIN and PATH back by hand): a stale marker would rewrite a
// GOTOOLCHAIN=local the caller sets later.
func TestEnvShadowPairs(t *testing.T) {
	root := "/c/mangosim/std-1/goroot"
	clear := []string{envGorootVar + "=", envUserGorootVar + "=", envUserGotoolchainVar + "="}
	for _, c := range []struct {
		name string
		b    stdoverlay.Build
		undo []string
		env  map[string]string
		want []string
	}{
		{"shadow: the markers", stdoverlay.Build{Shadow: true, Go: root + "/bin/go"}, nil, map[string]string{"GOROOT": "/sdk/go", "GOTOOLCHAIN": "auto"},
			[]string{envGorootVar + "=" + root, envUserGorootVar + "=/sdk/go", envUserGotoolchainVar + "=auto"}},
		{"no shadow, no markers: none", stdoverlay.Build{}, nil, map[string]string{"GOROOT": "/sdk/go"}, nil},
		{"no shadow, markers, nothing in place: markers cleared", stdoverlay.Build{}, nil, map[string]string{envGorootVar: root}, clear},
		{"no shadow, markers, undo: undo and markers cleared", stdoverlay.Build{}, []string{"GOROOT="}, map[string]string{envGorootVar: root}, append([]string{"GOROOT="}, clear...)},
	} {
		if got := shadowPairs(c.b, c.undo, func(k string) string { return c.env[k] }); !slices.Equal(got, c.want) {
			t.Errorf("%s: shadowPairs = %q, want %q", c.name, got, c.want)
		}
	}
}

// goflagsFromFile: the caller's GOFLAGS are the go env file's while GOFLAGS is
// empty, or is what an eval exported from the file's; rows over each conjunct.
func TestEnvGoflagsFromFileMarker(t *testing.T) {
	for _, c := range []struct {
		cur, out, file string
		want           bool
	}{
		{"", "", "", true},
		{"", "-trimpath", "", true},
		{"", "-trimpath", "1", true},
		{"-trimpath", "-trimpath", "1", true},
		{"-trimpath", "-trimpath", "", false},
		{"-trimpath", "-v -trimpath", "1", false},
		{"-v -trimpath", "-trimpath", "1", false},
		{"-trimpath", "", "1", false},
		{"-trimpath", "", "", false},
	} {
		env := map[string]string{"GOFLAGS": c.cur, envGoflagsVar: c.out, envUserGoflagsFileVar: c.file}
		if got := goflagsFromFile(func(k string) string { return env[k] }); got != c.want {
			t.Errorf("GOFLAGS=%q out=%q file marker=%q: goflagsFromFile = %v, want %v", c.cur, c.out, c.file, got, c.want)
		}
		user := "-tags=recorded"
		env[envUserGoflagsVar] = user
		// From the file: the file's flags as they are now. Else the marker
		// changes nothing: the same as with no marker.
		want := "-tags=now"
		if !c.want {
			noMarker := map[string]string{"GOFLAGS": c.cur, envGoflagsVar: c.out, envUserGoflagsVar: user}
			want = userGoflags(func(k string) string { return noMarker[k] }, "-tags=now")
		}
		if got := userGoflags(func(k string) string { return env[k] }, "-tags=now"); got != want {
			t.Errorf("GOFLAGS=%q out=%q file marker=%q: userGoflags = %q, want %q", c.cur, c.out, c.file, got, want)
		}
	}
}

// A re-eval after go env -w changed GOFLAGS gives what a fresh shell gets: the
// file's flags as they are now, while the caller's came from the file. Flags
// from the environment still win over the file, as in the go command.
func TestEnvGoflagsFileReeval(t *testing.T) {
	dir := plainModule(t)
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	goenv := filepath.Join(t.TempDir(), "env")
	t.Setenv("GOENV", goenv)
	keys := []string{"GOFLAGS", envGoflagsVar, envUserGoflagsVar, envUserGoflagsFileVar, envGomodVar}
	eval := func(env map[string]string, file string) map[string]string {
		t.Helper()
		if err := os.WriteFile(goenv, []byte("GOFLAGS="+file+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		for _, k := range keys {
			t.Setenv(k, env[k])
			if _, ok := env[k]; !ok {
				os.Unsetenv(k)
			}
		}
		rc, so, se := runEnv(t, dir, "-std", "none")
		if rc != 0 {
			t.Fatalf("mangosim env: rc %d\n%s%s", rc, so, se)
		}
		got := map[string]string{}
		for k, v := range envVars(t, so) {
			if slices.Contains(keys, k) {
				got[k] = v
			}
		}
		return got
	}
	for _, c := range []struct {
		name         string
		shell        map[string]string
		first, later string
	}{
		{"file flags changed", nil, "-tags=sim", "-tags=other"},
		{"file flags added", nil, "", "-tags=sim"},
		{"file flags removed", nil, "-tags=sim", ""},
		{"file flags kept", nil, "-tags=sim", "-tags=sim"},
		{"environment flags: the file is ignored", map[string]string{"GOFLAGS": "-tags=env"}, "-tags=sim", "-tags=other"},
	} {
		once := eval(c.shell, c.first)
		got, fresh := eval(once, c.later), eval(c.shell, c.later)
		if !maps.Equal(got, fresh) {
			t.Errorf("%s: re-eval\n got %v\nwant %v (a fresh shell)", c.name, got, fresh)
		}
	}
}

// A -gcflags or -asmflags value with the compiler's own -trimpath= overrides
// the go command's -trimpath (the go command passes it last), so mangosim env
// says that test binaries keep the checkout's path.
func TestEnvCompilerTrimpath(t *testing.T) {
	for _, c := range []struct{ goflags, want string }{
		{"'-gcflags=all=-l -trimpath=/elsewhere' -trimpath", "-gcflags=all=-l -trimpath=/elsewhere"},
		{"-gcflags=-trimpath=/x", "-gcflags=-trimpath=/x"},
		{"-gcflags=all=-trimpath=/x", "-gcflags=all=-trimpath=/x"},
		{"\"-gcflags=all=-trimpath /x\"", "-gcflags=all=-trimpath /x"},
		{"-gcflags=all=--trimpath=/x", "-gcflags=all=--trimpath=/x"},
		{"--gcflags=-trimpath=/x", "--gcflags=-trimpath=/x"},
		{"-asmflags=all=-trimpath=/x", "-asmflags=all=-trimpath=/x"},
		{"-gcflags=-l -gcflags=-trimpath=/x", "-gcflags=-trimpath=/x"},
		{"-gcflags=-trimpath=/x\r\n", "-gcflags=-trimpath=/x"},
		{"-gcflags=-trimpath=/x ", "-gcflags=-trimpath=/x"},
		{"-gcflags=all=-l", ""},
		{"-gcflags=all=-l -trimpath", ""},
		{"-gcflags=-l # -trimpath=/x", ""},
		{"-ldflags=-trimpath=/x", ""},
		{"-gcflagsx=-trimpath=/x", ""},
		{"'-gcflags=all=-l -trimpathx=/x'", ""},
		{"-gcflags=", ""},
		{"-gcflags", ""},
		{"", ""},
		{"-trimpath=/x", ""},

		// The go command gives a package the flags of the latest -gcflags (or
		// -asmflags) field whose pattern it matches ("go help build"), so the
		// note follows a field no later one of the same flag, with the same
		// pattern or all, replaces.
		{"-gcflags=-trimpath=/x -gcflags=-l", ""},
		{"-gcflags=-trimpath=/x -gcflags=", ""},
		{"-gcflags=all=-trimpath=/x -gcflags=all=-l", ""},
		{"-gcflags=example.com/m/p=-trimpath=/x -gcflags=example.com/m/p=-l", ""},
		{"-gcflags=-trimpath=/x -gcflags=all=-l", ""},
		{"-gcflags=example.com/m/p=-trimpath=/x -gcflags=all=-l", ""},
		// Another pattern leaves the packages only this one matches.
		{"-gcflags=all=-trimpath=/x -gcflags=example.com/m/p=-l", "-gcflags=all=-trimpath=/x"},
		{"-gcflags=all=-trimpath=/x -gcflags=-l", "-gcflags=all=-trimpath=/x"},
		{"-gcflags=example.com/m/p=-trimpath=/x -gcflags=example.com/m/q=-l", "-gcflags=example.com/m/p=-trimpath=/x"},
		{"-gcflags=example.com/m/p=-trimpath=/x -gcflags=-l", "-gcflags=example.com/m/p=-trimpath=/x"},
		{"-gcflags=all=-trimpath=/x -v -gcflags=example.com/m/q=-l -gcflags=all=-l", ""},
		// Two that hold -trimpath: the last.
		{"-gcflags=all=-trimpath=/x -gcflags=all=-trimpath=/y", "-gcflags=all=-trimpath=/y"},
		{"-gcflags=example.com/m/p=-trimpath=/x -gcflags=example.com/m/q=-trimpath=/y", "-gcflags=example.com/m/q=-trimpath=/y"},
		{"-gcflags=example.com/m/p=-trimpath=/x -gcflags=all=-trimpath=/y -gcflags=example.com/m/q=-trimpath=/z", "-gcflags=example.com/m/q=-trimpath=/z"},
		{"-gcflags=example.com/m/p=-trimpath=/x -gcflags=all=-trimpath=/y -gcflags=all=-l", ""},
		// gcflags and asmflags never override each other.
		{"-gcflags=all=-trimpath=/x -asmflags=all=-l", "-gcflags=all=-trimpath=/x"},
		{"-asmflags=all=-trimpath=/x -gcflags=all=-l", "-asmflags=all=-trimpath=/x"},
		{"-asmflags=all=-trimpath=/x -asmflags=all=-l", ""},
		{"-gcflags=all=-trimpath=/x -asmflags=all=-l -gcflags=all=-l -asmflags=all=-trimpath=/y", "-asmflags=all=-trimpath=/y"},

		// A later field by flag name and by pattern: only the same flag (in
		// either spelling) with the same pattern or all overrides.
		{"-gcflags=example.com/m/p=-trimpath=/x -asmflags=example.com/m/p=-l", "-gcflags=example.com/m/p=-trimpath=/x"},
		{"-gcflags=example.com/m/p=-trimpath=/x -asmflags=example.com/m/q=-l", "-gcflags=example.com/m/p=-trimpath=/x"},
		{"-gcflags=example.com/m/p=-trimpath=/x -asmflags=all=-l", "-gcflags=example.com/m/p=-trimpath=/x"},
		{"-gcflags=example.com/m/p=-trimpath=/x -gcflagsx=example.com/m/p=-l", "-gcflags=example.com/m/p=-trimpath=/x"},
		{"-gcflags=example.com/m/p=-trimpath=/x -gcflagsx=example.com/m/q=-l", "-gcflags=example.com/m/p=-trimpath=/x"},
		{"-gcflags=example.com/m/p=-trimpath=/x -gcflagsx=all=-l", "-gcflags=example.com/m/p=-trimpath=/x"},
		{"-gcflags=example.com/m/p=-trimpath=/x --gcflags=example.com/m/p=-l", ""},
		{"-gcflags=example.com/m/p=-trimpath=/x -GCFLAGS=example.com/m/p=-l", "-gcflags=example.com/m/p=-trimpath=/x"},

		// A pattern is the same only spelled the same: all is the one pattern
		// read as every package.
		{"-gcflags=example.com/m/pk=-trimpath=/x -gcflags=example.com/m/p=-l", "-gcflags=example.com/m/pk=-trimpath=/x"},
		{"-gcflags=example.com/m/pk=-trimpath=/x -gcflags=example.com/m/pk=-l", ""},
		{"-gcflags=example.com/m/pk=-trimpath=/x -gcflags=example.com/m/pkx=-l", "-gcflags=example.com/m/pk=-trimpath=/x"},
		{"-gcflags=example.com/m/p=-trimpath=/x -gcflags=al=-l", "-gcflags=example.com/m/p=-trimpath=/x"},
		{"-gcflags=example.com/m/p=-trimpath=/x -gcflags=allx=-l", "-gcflags=example.com/m/p=-trimpath=/x"},
		{"-gcflags=example.com/m/p=-trimpath=/x -gcflags=std=-l", "-gcflags=example.com/m/p=-trimpath=/x"},

		// Quoted fields.
		{"'-gcflags=all=-l -trimpath=/x' -gcflags=all=-l", ""},
		{"-gcflags=all=-trimpath=/x '-gcflags=all=-l'", ""},
		{"'-gcflags=all=-l -trimpath=/x' '-gcflags=all=-N'", ""},
		{"'-gcflags=all=-l -trimpath=/x' \"-gcflags=all=-trimpath /y\"", "-gcflags=all=-trimpath /y"},
		{"'-gcflags=all=-l -trimpath=/x' '-asmflags=all=-l'", "-gcflags=all=-l -trimpath=/x"},
		{"'-gcflags=example.com/m/p=-l -trimpath=/x' '-gcflags=example.com/m/q=-N'", "-gcflags=example.com/m/p=-l -trimpath=/x"},

		// White space around the fields (a # is not a comment to the go
		// command), and in a value, which the go command trims.
		{"-gcflags=all=-trimpath=/x\r\n-gcflags=all=-l", ""},
		{"-gcflags=all=-trimpath=/x \t-gcflags=all=-l \t", ""},
		{"-gcflags=all=-trimpath=/x # -gcflags=all=-l", ""},
		{"-gcflags=all=-trimpath=/x\n\n-gcflags=all=-l", ""},
		{"-gcflags=all=-trimpath=/x -gcflags=all=-l -asmflags=all=-trimpath=/y", "-asmflags=all=-trimpath=/y"},
		{"'-gcflags= -trimpath=/x'", "-gcflags= -trimpath=/x"},
		{"'-gcflags=example.com/m/p =-trimpath=/x' -gcflags=example.com/m/p=-l", ""},
	} {
		if got := compilerTrimpath(c.goflags); got != c.want {
			t.Errorf("compilerTrimpath(%q) = %q, want %q", c.goflags, got, c.want)
		}
	}
	dir := plainModule(t)
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("GOENV", "off")
	t.Setenv(envGoflagsVar, "")
	for _, c := range []struct {
		goflags string
		note    bool
	}{
		{"'-gcflags=all=-l -trimpath=/elsewhere'", true},
		{"-gcflags=all=-l", false},
		{"'-gcflags=all=-l -trimpath=/elsewhere' -gcflags=all=-l", false},
		{"'-gcflags=all=-l -trimpath=/elsewhere' -gcflags=example.com/m/p=-l", true},
	} {
		t.Setenv("GOFLAGS", c.goflags)
		rc, so, se := runEnv(t, dir, "-std", "none")
		if got := strings.Contains(so, "# mangosim env: GOFLAGS -gcflags=all=-l -trimpath=/elsewhere sets the compiler's own -trimpath"); rc != 0 || got != c.note {
			t.Errorf("GOFLAGS=%s: rc %d, note %v, want %v\n%s%s", c.goflags, rc, got, c.note, so, se)
		}
	}
}
