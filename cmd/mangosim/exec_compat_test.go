package main

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"slices"
	"strings"
	"testing"

	"go.escoza.com/mangosim/compat"
	"go.escoza.com/mangosim/host"
)

// fakeWasm is bytes holding bi as the go command records build info.
func fakeWasm(bi *debug.BuildInfo) []byte {
	b := []byte("\x00asm\x01\x00\x00\x00junk")
	b = append(b, modInfoStart...)
	b = append(b, bi.String()...)
	b = append(b, modInfoEnd...)
	return append(b, "tail"...)
}

// binWith is a test binary of module m whose build info replaces each
// path@version of deps with the directory given (path@version => dir).
func binWith(deps ...string) []byte {
	bi := &debug.BuildInfo{Path: "m", Main: debug.Module{Path: "m", Version: "(devel)"}}
	for _, d := range deps {
		mv, dir, _ := strings.Cut(d, " => ")
		p, v, _ := strings.Cut(mv, "@")
		bi.Deps = append(bi.Deps, &debug.Module{Path: p, Version: v, Replace: &debug.Module{Path: dir, Version: "(devel)"}}) // as the go command records a directory
	}
	return fakeWasm(bi)
}

// execCompat reads the compat list from the test binary's own build info
// (the replace directives into compat copies), whatever the shell's
// GOFLAGS; it checks staleness against the shell's mangosim env source.json
// only when the binary's copies are that env's, and says "unknown" when the
// build info cannot be read.
func TestExecCompatState(t *testing.T) {
	mod := t.TempDir()
	gomod := filepath.Join(mod, "go.mod")
	modBytes := []byte("module m\n\ngo 1.24\n")
	os.WriteFile(gomod, modBytes, 0o644)
	cdir := filepath.Join(t.TempDir(), "mangosim", "compat-0abc-cache") // as mangosim env's cache fallback names it
	os.MkdirAll(cdir, 0o755)
	src := compatSource{Key: "k", Modfile: gomod, ModfileSHA256: sha256Hex(modBytes), Applied: []string{"example.com/y@v1.0.0", "golang.org/x/sys@v0.15.0"},
		Overlay: filepath.Join(cdir, "overlay.json"), MangosimMod: filepath.Join(cdir, "mangosim.mod")}
	js, _ := json.Marshal(src)
	os.WriteFile(filepath.Join(cdir, "source.json"), js, 0o644)
	vdir := t.TempDir() // a vendor tree's env: no -modfile
	vsrc := src
	vsrc.Overlay, vsrc.MangosimMod = filepath.Join(vdir, "overlay.json"), ""
	js, _ = json.Marshal(vsrc)
	os.WriteFile(filepath.Join(vdir, "source.json"), js, 0o644)
	env := func(goflags string) func(string) string {
		return func(k string) string {
			if k == "GOFLAGS" {
				return goflags
			}
			return ""
		}
	}
	ours := "-mod=mod -modfile=" + src.MangosimMod + " -overlay=" + filepath.Join(cdir, "merged-x.json") + " -trimpath"
	const list = "example.com/y@v1.0.0,golang.org/x/sys@v0.15.0"
	binK := binWith("golang.org/x/sys@v0.15.0 => ./.mangosim/compat-k/mod/golang.org/x/sys@v0.15.0", "example.com/y@v1.0.0 => ./.mangosim/compat-k/mod/example.com/y@v1.0.0")
	binB := binWith("golang.org/x/sys@v0.13.0 => ./.mangosim/compat-other/mod/golang.org/x/sys@v0.13.0")
	binCache := binWith("golang.org/x/sys@v0.15.0 => "+cdir+"/mod/golang.org/x/sys@v0.15.0", "example.com/y@v1.0.0 => "+cdir+"/mod/example.com/y@v1.0.0")
	binOtherCache := binWith("golang.org/x/sys@v0.15.0 => /c/mangosim/compat-0123-cache/mod/golang.org/x/sys@v0.15.0", "example.com/y@v1.0.0 => /c/mangosim/compat-0123-cache/mod/example.com/y@v1.0.0")
	binGuest := binWith("golang.org/x/sys@v0.15.0 => /mangosim-compat-virtual/mod/golang.org/x/sys@v0.15.0")
	binPlain := binWith("example.com/y@v1.0.0 => ../y", "example.com/z@v1.0.0 => ./mod/example.com/z@v1.0.0")
	check := func(name string, wasm []byte, goflags, applied string, stale bool, changed string) {
		t.Helper()
		x := execCompat(wasm, env(goflags), "")
		if x.applied != applied || x.stale != stale || x.changed != changed {
			t.Errorf("%s: got %+v, want applied %q stale %v changed %q", name, x, applied, stale, changed)
		}
	}
	check("no build info", []byte("\x00asm\x01\x00\x00\x00"), ours, "unknown", false, "")
	check("no build info, no env", []byte("\x00asm"), "", "unknown", false, "")
	check("no compat replace", binPlain, "", "none", false, "")
	check("built in the env, run with no GOFLAGS", binK, "", list, false, "")
	check("mangosim build guest", binGuest, "", "golang.org/x/sys@v0.15.0", false, "")
	check("fresh", binK, ours, list, false, "")
	check("cache fallback, fresh", binCache, ours, list, false, "")
	check("vendor tree's env, binary shows no compat", binPlain, "-overlay="+vsrc.Overlay, "unknown", false, "")
	check("the caller's own -modfile", binPlain, "-modfile="+filepath.Join(mod, "alt.mod"), "none", false, "")

	os.WriteFile(filepath.Join(mod, "go.sum"), []byte("x\n"), 0o644)
	check("go.sum appeared", binK, ours, list, true, "go.sum")
	check("go.sum appeared, cache fallback", binCache, ours, list, true, "go.sum")
	check("go.sum appeared, module B's binary", binB, ours, "golang.org/x/sys@v0.13.0", false, "")
	check("go.sum appeared, another cache dir", binOtherCache, ours, list, false, "")
	check("go.sum appeared, binary without compat", binPlain, ours, "none", false, "")
	check("go.sum appeared, binary with no GOFLAGS", binK, "", list, false, "")
	// The env patches the whole graph, a binary records what it links.
	binSub := binWith("example.com/y@v1.0.0 => ./.mangosim/compat-k/mod/example.com/y@v1.0.0")
	check("go.sum appeared, binary links a subset of the env's", binSub, ours, "example.com/y@v1.0.0", true, "go.sum")
	binExtra := binWith("example.com/w@v1.0.0 => ./.mangosim/compat-k/mod/example.com/w@v1.0.0", "example.com/y@v1.0.0 => ./.mangosim/compat-k/mod/example.com/y@v1.0.0")
	check("go.sum appeared, binary has a module the env did not patch", binExtra, ours, "example.com/w@v1.0.0,example.com/y@v1.0.0", false, "")
	os.Remove(filepath.Join(mod, "go.sum"))
	os.WriteFile(gomod, append(modBytes, "// x\n"...), 0o644)
	check("go.mod edited", binK, ours, list, true, "go.mod")
	os.Remove(gomod)
	check("go.mod removed", binK, ours, list, true, "go.mod")
}

// TestExecCompatMainOverlay: the overlay the shell's mangosim env applied to
// the module under test is the report's whatever the binary's build info
// shows of the dependencies, since -overlay leaves nothing there: the env
// patches the whole graph and a binary of a package that links none of the
// overlaid dependencies records none, and still names the overlay of its own
// module (applied "none", or "unknown" for a vendor tree's env). A binary of
// another module takes no overlay from that env.
func TestExecCompatMainOverlay(t *testing.T) {
	mod := t.TempDir()
	gomod := filepath.Join(mod, "go.mod")
	modBytes := []byte("module m\n\ngo 1.24\n")
	os.WriteFile(gomod, modBytes, 0o644)
	os.WriteFile(filepath.Join(mod, "lock_unix.go"), []byte("//go:build !windows\n\npackage m\n"), 0o644)
	pin := fileSHA(t, filepath.Join(mod, "lock_unix.go"))
	mo := &compat.MainOverlay{Path: "m", Matched: "v1.0.0", Files: []compat.OverlayFile{{Action: "retag", Path: "lock_unix.go"}}, Pins: map[string]string{"lock_unix.go": pin}}
	cdir := filepath.Join(t.TempDir(), "mangosim", "compat-0abc-cache") // as mangosim env's cache fallback names it
	os.MkdirAll(cdir, 0o755)
	// an env that overlaid the module under test and copied a dependency
	src := compatSource{Key: "k", Modfile: gomod, ModfileSHA256: sha256Hex(modBytes), Applied: []string{"m@v1.0.0", "example.com/y@v1.0.0"},
		Overlay: filepath.Join(cdir, "overlay.json"), MangosimMod: filepath.Join(cdir, "mangosim.mod"), MainOverlay: mo}
	js, _ := json.Marshal(src)
	os.WriteFile(filepath.Join(cdir, "source.json"), js, 0o644)
	// a vendor tree's env: the module under test and a vendored dependency
	vdir := t.TempDir()
	vsrc := src
	vsrc.Overlay, vsrc.MangosimMod = filepath.Join(vdir, "overlay.json"), ""
	js, _ = json.Marshal(vsrc)
	os.WriteFile(filepath.Join(vdir, "source.json"), js, 0o644)
	// both overlays name the module's file as go test spelled the module there
	ov := func(root, module string) string {
		t.Helper()
		o := filepath.Join(root, "overlay.json")
		oj, _ := json.Marshal(struct{ Replace map[string]string }{map[string]string{filepath.Join(module, "lock_unix.go"): o}})
		os.WriteFile(o, oj, 0o644)
		return o
	}
	src.Overlay, vsrc.Overlay = ov(cdir, mod), ov(vdir, mod)
	for f, s := range map[string]compatSource{filepath.Join(cdir, "source.json"): src, filepath.Join(vdir, "source.json"): vsrc} {
		js, _ := json.Marshal(s)
		os.WriteFile(f, js, 0o644)
	}
	ours := "-mod=mod -modfile=" + src.MangosimMod + " -overlay=" + filepath.Join(cdir, "merged-x.json")
	env := func(goflags string) func(string) string {
		return func(k string) string {
			if k == "GOFLAGS" {
				return goflags
			}
			return ""
		}
	}
	depCopy := " => ./.mangosim/compat-k/mod/example.com/y@v1.0.0"
	binNone := binWith()                                // a package that links no overlaid dependency
	binDep := binWith("example.com/y@v1.0.0" + depCopy) // one that links the copied dependency
	binOther := binWith("example.com/y@v1.0.0" + depCopy)
	biOther, _ := wasmBuildInfo(binOther)
	biOther.Main.Path = "m2" // a package of another module
	binOther = fakeWasm(biOther)
	for _, c := range []struct {
		name, applied string
		bin           []byte
		goflags       string
		mainOverlay   bool
	}{
		{"copies, the binary links no overlaid dependency", "none", binNone, ours, true},
		{"copies, the binary links the dependency", "example.com/y@v1.0.0", binDep, ours, true},
		{"vendor tree's env, the binary shows no compat", "unknown", binNone, "-overlay=" + vsrc.Overlay, true},
		{"another module's binary", "example.com/y@v1.0.0", binOther, ours, false},
	} {
		x := execCompat(c.bin, env(c.goflags), mod)
		if x.applied != c.applied || (x.mainOverlay != nil) != c.mainOverlay || x.stale || (!c.mainOverlay && x.mainOverlayWhy != "") {
			t.Errorf("%s: got %+v, want applied %q, mainOverlay %v, not stale", c.name, x, c.applied, c.mainOverlay)
		}
		if c.mainOverlay && !sameOverlay(x.mainOverlay, mo) {
			t.Errorf("%s: mainOverlay %+v, want the env's %+v", c.name, x.mainOverlay, mo)
		}
	}
	// The module spelled as go test did when the overlay was made is the one
	// the claim is made for; under another spelling of the same directory (a
	// symlink at the eval, then cd "$(pwd -P)") the keys match nothing, so
	// the binary was built without the overlay: no claim, and the reason.
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(mod, link); err != nil {
		t.Skipf("symlink: %v", err)
	}
	for name, bin := range map[string][]byte{"the binary links none": binNone, "the binary links the dependency": binDep} {
		for _, envFlags := range []string{ours, "-overlay=" + vsrc.Overlay} {
			x := execCompat(bin, env(envFlags), link)
			if x.mainOverlay != nil || x.mainOverlayWhy == "" || !strings.Contains(x.mainOverlayWhy, "names the module's files under "+mod+", and go test built this package's from "+link) || x.stale {
				t.Errorf("another spelling, %s: got %+v, want no mainOverlay and the reason", name, x)
			}
		}
	}
	// A binary whose compat copies are another env's (another key, the
	// cache fallback of another directory, a mangosim build guest) was built
	// however that env said: this shell's main module overlay is not its.
	otherDir := filepath.Join(t.TempDir(), "mangosim", "compat-fedcba9876543210-cache") // an absolute fallback dir, as mangosim env's cache names one
	os.MkdirAll(otherDir, 0o755)
	os.WriteFile(filepath.Join(otherDir, "source.json"), []byte("{}"), 0o644)
	for name, bin := range map[string][]byte{
		"another key":              binWith("example.com/y@v1.0.0 => ./.mangosim/compat-other/mod/example.com/y@v1.0.0"),
		"another cache dir":        binWith("example.com/y@v1.0.0 => " + filepath.Join(otherDir, "mod", "example.com", "y@v1.0.0")),
		"not a module the env has": binWith("example.com/w@v1.0.0 => ./.mangosim/compat-k/mod/example.com/w@v1.0.0"),
		"a mangosim build guest":   binWith("example.com/y@v1.0.0 => " + compat.VirtualRoot + "/mod/example.com/y@v1.0.0"),
	} {
		x := execCompat(bin, env(ours), mod)
		if x.mainOverlay != nil || !strings.Contains(x.mainOverlayWhy, "compat copies that are not this env's") || x.stale {
			t.Errorf("%s: got %+v, want no mainOverlay and the other-env reason", name, x)
		}
	}
	// a pinned file of the module under test edited since the eval
	os.WriteFile(filepath.Join(mod, "lock_unix.go"), []byte("//go:build !windows\n\npackage m\n// x\n"), 0o644)
	for name, bin := range map[string][]byte{"the binary links none": binNone, "the binary links the dependency": binDep} {
		if x := execCompat(bin, env(ours), mod); !x.stale || x.changed != "lock_unix.go" || !sameOverlay(x.mainOverlay, mo) {
			t.Errorf("pinned file edited, %s: got %+v, want stale with lock_unix.go", name, x)
		}
	}
	if x := execCompat(binNone, env("-overlay="+vsrc.Overlay), mod); !x.stale || x.changed != "lock_unix.go" || x.applied != "unknown" || !sameOverlay(x.mainOverlay, mo) {
		t.Errorf("pinned file edited, vendor tree's env: got %+v, want stale with lock_unix.go", x)
	}
	// a pinned file that cannot be read counts as changed
	os.Remove(filepath.Join(mod, "lock_unix.go"))
	if x := execCompat(binNone, env(ours), mod); !x.stale || x.changed != "lock_unix.go" {
		t.Errorf("pinned file removed: got %+v, want stale with lock_unix.go", x)
	}
	// a pinned file that cannot be read for another reason (here: a directory
	// stands where it was) counts as changed too
	os.Mkdir(filepath.Join(mod, "lock_unix.go"), 0o755)
	if x := execCompat(binNone, env(ours), mod); !x.stale || x.changed != "lock_unix.go" {
		t.Errorf("pinned file replaced by a directory: got %+v, want stale with lock_unix.go", x)
	}
	// An overlay of the env that cannot be read is not a claim: the env says
	// it overlaid the module under test, but exec cannot check the keys, so it
	// must not claim the overlay was built in.
	os.Remove(src.Overlay)
	if x := execCompat(binNone, env(ours), mod); x.mainOverlay != nil || !strings.Contains(x.mainOverlayWhy, "cannot be read") {
		t.Errorf("unreadable env overlay: got %+v, want no mainOverlay and the reason", x)
	}
}

// sameOverlay reports whether a and b describe the same overlay (nil is nil).
func sameOverlay(a, b *compat.MainOverlay) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Path == b.Path && a.Matched == b.Matched && slices.Equal(a.Files, b.Files) && maps.Equal(a.Pins, b.Pins)
}

// TestExecCompatFromBinary: the compat list mangosim exec records is the test
// binary's own, not the shell's. A binary built with eval "$(mangosim env)"
// and go test -c, run by mangosim exec with no GOFLAGS, records x/sys, with
// or without A's shell. In a shell evaluated for module A whose go.mod was
// edited since, run from A (so the env-module check passes): A's own binary
// is called stale, module B's binary records B's list with no stale warning
// (its copies are another compat key's), and the binary of a module without
// compat records none. Run from B or from that module, A's shell is refused
// before the compat check (execEnvModule).
func TestExecCompatFromBinary(t *testing.T) {
	if testing.Short() {
		t.Skip("builds x/sys for wasip1 and runs mangosim exec")
	}
	offlineEnv(t)
	ver := xsysEnvVersion(t)
	parent := t.TempDir()
	a := xsysFixture(t, parent, "a", ver)
	b := xsysFixture(t, parent, "b", ver)
	f, _ := os.OpenFile(filepath.Join(b, "go.mod"), os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString("// module b\n") // another go.mod, so another compat key
	f.Close()
	p := filepath.Join(parent, "p")
	os.MkdirAll(p, 0o755)
	os.WriteFile(filepath.Join(p, "go.mod"), []byte("module p\n\ngo 1.24\n"), 0o644)
	os.WriteFile(filepath.Join(p, "p_test.go"), []byte("package p\n\nimport \"testing\"\n\nfunc TestP(t *testing.T) {}\n"), 0o644)
	bin := buildMangosim(t)
	soA, gfA, _ := envCompat(t, a, "-std", "none")
	soB, _, _ := envCompat(t, b, "-std", "none")
	rc, soP, se := runEnv(t, p, "-std", "none")
	if rc != 0 {
		t.Fatalf("mangosim env in p: exit %d %s", rc, se)
	}
	testC := func(dir, envOut string) string {
		t.Helper()
		w := filepath.Join(t.TempDir(), "t.wasm")
		c := exec.Command("sh", "-c", envOut+"\nexec go test -c -o \"$1\" .\n", "sh", w)
		c.Dir = dir
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("go test -c in %s: %v\n%s", dir, err, out)
		}
		return w
	}
	wA, wB, wP := testC(a, soA), testC(b, soB), testC(p, soP)
	wantX := "golang.org/x/sys@" + ver
	run := func(name, dir, goflags, wasm, want string, stale bool) {
		t.Helper()
		out := t.TempDir()
		c := exec.Command(bin, "exec", wasm, "-test.run=^TestNone$")
		c.Dir = dir
		c.Env = append(os.Environ(), "GOFLAGS="+goflags, "MANGOSIM_OUT="+out, "MANGOSIM_SEEDS=1:1")
		if goflags != "" { // A's shell: the variable its eval exports
			c.Env = append(c.Env, envGomodName+"="+filepath.Join(a, "go.mod"))
		}
		got, _ := c.CombinedOutput()
		if strings.Contains(string(got), "mangosim env is stale") != stale {
			t.Errorf("%s: stale warning %v, want %v\n%s", name, !stale, stale, got)
		}
		var r struct {
			Compat      string `json:"compat"`
			CompatStale bool   `json:"compat_stale"`
		}
		rb, err := os.ReadFile(filepath.Join(execPkgOut(t, out, dir), "report.json"))
		if err != nil || json.Unmarshal(rb, &r) != nil || r.Compat != want || r.CompatStale != stale {
			t.Errorf("%s: report %+v (%v), want compat %q stale %v\n%s", name, r, err, want, stale, got)
		}
	}
	run("A's binary, no GOFLAGS", a, "", wA, wantX, false)
	run("A's binary, A's shell", a, gfA, wA, wantX, false)
	run("p's binary, A's shell", a, gfA, wP, "none", false)

	f, _ = os.OpenFile(filepath.Join(a, "go.mod"), os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString("// x\n")
	f.Close()
	run("A's binary, A's stale shell", a, gfA, wA, wantX, true)
	run("B's binary, A's stale shell, from A", a, gfA, wB, wantX, false)
	run("p's binary, A's stale shell, from A", a, gfA, wP, "none", false)
	// In another module, A's shell is refused before the compat check
	// (execEnvModule).
	for _, c := range []struct{ name, dir, wasm string }{{"B's binary, A's stale shell", b, wB}, {"p's binary, A's stale shell", p, wP}} {
		x := exec.Command(bin, "exec", c.wasm, "-test.run=^TestNone$")
		x.Dir = c.dir
		x.Env = append(os.Environ(), "GOFLAGS="+gfA, envGomodName+"="+filepath.Join(a, "go.mod"), "MANGOSIM_OUT="+t.TempDir(), "MANGOSIM_SEEDS=1:1")
		got, _ := x.CombinedOutput()
		if x.ProcessState.ExitCode() != 2 || !strings.Contains(string(got), envModuleRefusal+filepath.Join(a, "go.mod")+", not for ") {
			t.Errorf("%s: exit %d, want 2 and the env-module refusal\n%s", c.name, x.ProcessState.ExitCode(), got)
		}
	}
	run("A's binary, no GOFLAGS, after the edit", a, "", wA, wantX, false)
}

// TestExecStaleSubsetOfEnv: mangosim env patches every module of the graph
// with a compat entry, but a test binary's build info lists only the
// modules it links. A logrus v1.9.3 module's env patches logrus and the
// x/sys logrus requires; its test binary links logrus only (the overlay's
// wasip1 terminal check needs no x/sys). After a go.mod edit, mangosim exec
// of that binary in the env's shell still warns and says compat_stale.
func TestExecStaleSubsetOfEnv(t *testing.T) {
	if testing.Short() {
		t.Skip("builds logrus for wasip1 and runs mangosim exec")
	}
	offlineEnv(t)
	dir := filepath.Join(t.TempDir(), "lr")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module lr\n\ngo 1.24\n\nrequire "+logrusPath+" v1.9.3\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "lr_test.go"), []byte("package lr\n\nimport (\n\t\"testing\"\n\n\t\""+logrusPath+"\"\n)\n\nfunc TestLog(t *testing.T) { logrus.New().Info(\"x\") }\n"), 0o644)
	if out, err := goIn(dir, "list", "-deps", "-test", "."); err != nil {
		t.Skipf("logrus v1.9.3's module graph is not in the module cache (offline): %v\n%s", err, out)
	}
	bin := buildMangosim(t)
	so, gf, cdir := envCompat(t, dir, "-std", "none")
	var src compatSource
	sb, _ := os.ReadFile(filepath.Join(cdir, "source.json"))
	if err := json.Unmarshal(sb, &src); err != nil {
		t.Fatalf("source.json: %v", err)
	}
	wantL := logrusPath + "@v1.9.3"
	hasX := false
	for _, a := range src.Applied {
		hasX = hasX || strings.HasPrefix(a, "golang.org/x/sys@")
	}
	if !hasX || !strings.Contains(strings.Join(src.Applied, ","), wantL) {
		t.Fatalf("source.json applied %v: want logrus and x/sys (the graph's)", src.Applied)
	}
	w := filepath.Join(t.TempDir(), "t.wasm")
	c := exec.Command("sh", "-c", so+"\nexec go test -c -o \"$1\" .\n", "sh", w)
	c.Dir = dir
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("go test -c: %v\n%s", err, out)
	}
	run := func(name string, stale bool) {
		t.Helper()
		out := t.TempDir()
		c := exec.Command(bin, "exec", w, "-test.run=^TestLog$")
		c.Dir = dir
		c.Env = append(os.Environ(), "GOFLAGS="+gf, envGomodName+"="+filepath.Join(dir, "go.mod"), "MANGOSIM_OUT="+out, "MANGOSIM_SEEDS=1:1")
		got, _ := c.CombinedOutput()
		if strings.Contains(string(got), "mangosim env is stale (go.mod changed since eval)") != stale {
			t.Errorf("%s: stale warning %v, want %v\n%s", name, !stale, stale, got)
		}
		var r struct {
			Compat      string `json:"compat"`
			CompatStale bool   `json:"compat_stale"`
		}
		rb, err := os.ReadFile(filepath.Join(execPkgOut(t, out, dir), "report.json"))
		if err != nil || json.Unmarshal(rb, &r) != nil || r.Compat != wantL || r.CompatStale != stale {
			t.Errorf("%s: report %+v (%v), want compat %q (logrus only) stale %v\n%s", name, r, err, wantL, stale, got)
		}
	}
	run("fresh", false)
	f, _ := os.OpenFile(filepath.Join(dir, "go.mod"), os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString("// x\n")
	f.Close()
	run("stale", true)
}

// goIn runs the go command in dir.
func goIn(dir string, args ...string) ([]byte, error) {
	c := exec.Command("go", args...)
	c.Dir = dir
	return c.CombinedOutput()
}

// TestExecWarnsStaleEnv: go test -exec 'mangosim exec' in a shell whose mangosim
// env predates a go.mod edit warns on stderr and in the report, and the
// trace header says compat_stale; the header's compat names x/sys, and the
// trace still replays. A later mangosim env prunes the old copies, so that
// shell's go test then fails before mangosim exec; mangosim env's note says so,
// in the go command's words.
func TestExecWarnsStaleEnv(t *testing.T) {
	if testing.Short() {
		t.Skip("builds x/sys for wasip1 and runs go test -exec")
	}
	offlineEnv(t)
	ver := xsysEnvVersion(t)
	dir := xsysFixture(t, t.TempDir(), "m", ver)
	os.WriteFile(filepath.Join(dir, "fail_test.go"), []byte("package xsysmod\n\nimport \"testing\"\n\nfunc TestCompatFail(t *testing.T) { t.Fatal(\"boom\") }\n"), 0o644)
	bin := buildMangosim(t)
	so, _, _ := envCompat(t, dir, "-std", "none")
	wantCompat := "golang.org/x/sys@" + ver

	type report struct {
		Compat      string `json:"compat"`
		CompatStale bool   `json:"compat_stale"`
	}
	run := func(name string, stale bool) string {
		t.Helper()
		out := t.TempDir()
		got, ok := evalGoTest(t, dir, so, bin, out, "-v", "-run", "TestCompatFail", ".")
		if ok || !strings.Contains(got, "--- FAIL: TestCompatFail") {
			t.Fatalf("%s: want TestCompatFail to fail\n%s", name, got)
		}
		if w := `mangosim exec: warning: mangosim env is stale (go.mod changed since eval); rerun eval "$(mangosim env)"`; strings.Contains(got, w) != stale {
			t.Errorf("%s: stderr has the stale warning: %v, want %v\n%s", name, !stale, stale, got)
		}
		var r report
		b, err := os.ReadFile(filepath.Join(execPkgOut(t, out, dir), "report.json"))
		if err != nil || json.Unmarshal(b, &r) != nil || r.Compat != wantCompat || r.CompatStale != stale {
			t.Errorf("%s: report %+v (%v), want compat %q stale %v", name, r, err, wantCompat, stale)
		}
		md, _ := os.ReadFile(filepath.Join(execPkgOut(t, out, dir), "report.md"))
		if !strings.Contains(string(md), "compat overlay: "+wantCompat+"\n") || strings.Contains(string(md), "mangosim env that built this test binary is stale") != stale {
			t.Errorf("%s: report.md:\n%s", name, md)
		}
		tr := filepath.Join(execPkgOut(t, out, dir), "TestCompatFail", "1", "trace.txt")
		tb, err := os.ReadFile(tr)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		h, _, err := host.ReadTraceFile(tb, host.TraceForView)
		if err != nil || h.Exec["compat"] != wantCompat || (h.Exec["compat_stale"] == "true") != stale {
			t.Errorf("%s: header exec %v (%v), want compat %q, compat_stale %v", name, h.Exec, err, wantCompat, stale)
		}
		return tr
	}
	run("fresh env", false)
	f, _ := os.OpenFile(filepath.Join(dir, "go.mod"), os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString("// x\n")
	f.Close()
	tr := run("stale env", true)

	// The header fields survive replay: the trace replays identically.
	c := exec.Command(bin, "replay", tr)
	c.Dir = dir
	b, err := c.CombinedOutput()
	if code := c.ProcessState.ExitCode(); code != 1 || !bytes.Contains(b, []byte("identical trace")) {
		t.Errorf("mangosim replay of the stale trace: exit %d (%v), want 1 (reproduced)\n%s", code, err, b)
	}

	// A fresh mangosim env (another shell) prunes the copies the stale shell's
	// GOFLAGS name; it says how that shell's go test fails, and the fix.
	rc, _, se := runEnv(t, dir, "-std", "none")
	if rc != 0 || !strings.Contains(se, "removed the compat overlay of an earlier go.mod") || !strings.Contains(se, `rerun eval "$(mangosim env)" there`) {
		t.Errorf("mangosim env after the edit: exit %d, stderr %q: want the pruned note", rc, se)
	}
	got, ok := evalGoTest(t, dir, so, bin, t.TempDir(), "-run", "TestCompatFail", ".")
	quoted := regexp.MustCompile(`\("(.*)\.\.\.(.*)"\)`).FindStringSubmatch(envPrunedNote)
	if ok || quoted == nil || !regexp.MustCompile(`(?m)`+regexp.QuoteMeta(strings.TrimSpace(quoted[1]))+`.*`+regexp.QuoteMeta(strings.TrimSpace(quoted[2]))+`$`).MatchString(got) {
		t.Errorf("stale shell after the prune: want a failure that the note quotes (%q)\n%s", quoted, got)
	}
}

// In a module with nothing for compat to patch, the caller's GOFLAGS
// -overlay is merged with the standard library overlay into the one
// -overlay of GOFLAGS (the go command reads only the last one, which was
// std's), a second eval gives the same lines, and an entry both replace
// differently is an error.
func TestEnvStdMergesUserOverlay(t *testing.T) {
	offlineEnv(t)
	plain := t.TempDir()
	os.WriteFile(filepath.Join(plain, "go.mod"), []byte("module plain\n\ngo 1.24\n"), 0o644)
	os.WriteFile(filepath.Join(plain, "p_test.go"), []byte("package plain\n"), 0o644)
	user := map[string]string{filepath.Join(plain, "extra.go"): filepath.Join(plain, "extra_src.go")}
	uj, _ := json.Marshal(struct{ Replace map[string]string }{user})
	os.WriteFile(filepath.Join(plain, "u.json"), uj, 0o644)
	t.Setenv("GOFLAGS", "-mod=mod -overlay=u.json")
	rc, so, se := runEnv(t, plain)
	if rc != 0 {
		t.Fatalf("mangosim env: exit %d\n%s%s", rc, so, se)
	}
	vars := envVars(t, so)
	gf := vars["GOFLAGS"]
	if strings.Count(gf, "-overlay=") != 1 || strings.Contains(gf, "-modfile") || !strings.HasPrefix(gf, "-mod=mod ") {
		t.Fatalf("GOFLAGS %q: want one -overlay and no -modfile", gf)
	}
	ov := regexp.MustCompile(`-overlay=(\S+)`).FindStringSubmatch(gf)[1]
	var js struct{ Replace map[string]string }
	mb, _ := os.ReadFile(ov)
	if err := json.Unmarshal(mb, &js); err != nil {
		t.Fatalf("overlay %s: %v", ov, err)
	}
	for k, v := range user {
		if js.Replace[k] != v {
			t.Errorf("overlay %s lacks the caller's %s => %s", ov, k, v)
		}
	}
	stdKey := ""
	for k := range js.Replace {
		if strings.Contains(filepath.ToSlash(k), "/src/net/") {
			stdKey = k
		}
	}
	if stdKey == "" {
		t.Errorf("overlay %s lacks the standard library's net files", ov)
	}

	// A second eval in that shell starts from the caller's flags again.
	for _, k := range []string{"GOFLAGS", envUserGoflagsVar, envGoflagsVar} {
		t.Setenv(k, vars[k])
	}
	if rc, so2, se := runEnv(t, plain); rc != 0 || so2 != so {
		t.Errorf("second eval: exit %d %s\n%s\nwant\n%s", rc, se, so2, so)
	}

	// An entry the caller replaces differently from std: refused.
	user[stdKey] = filepath.Join(plain, "mine.go")
	uj, _ = json.Marshal(struct{ Replace map[string]string }{user})
	os.WriteFile(filepath.Join(plain, "u.json"), uj, 0o644)
	t.Setenv("GOFLAGS", "-mod=mod -overlay=u.json")
	t.Setenv(envUserGoflagsVar, "")
	t.Setenv(envGoflagsVar, "")
	if rc, so, se := runEnv(t, plain); rc != 2 || !strings.Contains(se, "overlay conflict on "+stdKey) {
		t.Errorf("conflicting -overlay: exit %d, stderr %q\n%s", rc, se, so)
	}

	// Without std overlay the caller's -overlay is GOFLAGS' as it was.
	t.Setenv("GOFLAGS", "-mod=mod -overlay=u.json")
	if rc, so, _ := runEnv(t, plain, "-std", "none"); rc != 0 || envVars(t, so)["GOFLAGS"] != "-mod=mod -overlay=u.json -trimpath" {
		t.Errorf("-std none: exit %d\n%s", rc, so)
	}
}
