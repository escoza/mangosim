package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// buildMod writes a module "bm" with no dependencies and the files given,
// and makes it the working directory.
func buildMod(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	files["go.mod"] = "module bm\n\ngo 1.22\n"
	for name, body := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(dir)
	return dir
}

// Run from a subdirectory of the module, `mangosim build` applies the compat
// overlay as from the module root, with every way of naming the package, a
// -modfile relative to the cwd and a vendored module; outside a module it
// refuses (exit 2) rather than building without the overlay.
func TestBuildFromModuleSubdir(t *testing.T) {
	x7Module(t, logrusPath, "v1.9.3", map[string]string{
		"sub/main.go": "package main\n\nimport _ \"" + logrusPath + "\"\n\nfunc main() {}\n",
	})
	root, _ := os.Getwd()
	for _, f := range []string{"go.mod", "go.sum"} { // a -modfile other than go.mod
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(strings.Replace(f, "go.", "alt.", 1), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir("sub")
	out := filepath.Join(t.TempDir(), "s.wasm")
	ok := func(name string, args ...string) {
		t.Helper()
		rc, so, se := runBuild(t, args...)
		if rc != 0 || strings.Contains(so+se, "no overlay was applied") {
			t.Errorf("%s: %v: rc=%d\n%s%s", name, args, rc, so, se)
		}
	}
	ok("dot", ".")
	ok("dots", "./...")
	ok("import path", "x7probe/sub")
	ok("dotdot", "..")
	ok("modfile relative to the cwd", "-modfile", "../alt.mod", ".")
	ok("-o", "-o", out, ".")
	vendor := exec.Command("go", "mod", "vendor")
	vendor.Dir = root
	if b, err := vendor.CombinedOutput(); err != nil {
		t.Fatalf("go mod vendor: %v\n%s", err, b)
	}
	ok("vendored", ".")
	ok("vendored -o", "-o", out, ".")

	t.Chdir(t.TempDir()) // under os.TempDir(): GOMOD is /dev/null
	if rc, so, se := runBuild(t, "."); rc != 2 || !strings.Contains(se, "mangosim build: no go.mod in ") || !strings.Contains(se, "-compat=false") {
		t.Errorf("outside a module: rc=%d, want 2 and the refusal\n%s%s", rc, so, se)
	}
	t.Chdir(root)
	t.Setenv("GO111MODULE", "off") // GOPATH mode: GOMOD is ""
	if rc, so, se := runBuild(t, "."); rc != 2 || !strings.Contains(se, `mangosim build: no go.mod in `+root+` or above (go env GOMOD="")`) {
		t.Errorf("GO111MODULE=off: rc=%d, want 2 and the refusal\n%s%s", rc, so, se)
	}
}

// The diagnosis's GOFLAGS carry compat's temporary paths quoted: under a
// TMPDIR with a space the module with a compat overlay still builds.
func TestBuildTMPDIRWithSpace(t *testing.T) {
	x7Module(t, logrusPath, "v1.9.3", nil)
	tmp := filepath.Join(t.TempDir(), "sp ace")
	if err := os.Mkdir(tmp, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", tmp)
	if rc, so, se := runBuild(t, "."); rc != 0 || strings.Contains(so+se, "no overlay was applied") {
		t.Errorf("rc=%d\n%s%s", rc, so, se)
	}
}

// With a shadow GOROOT (the toolchain under GOMODCACHE, as GOTOOLCHAIN
// downloads it) the diagnosis of a failed -o build uses the guest build's go
// and GOROOT: syscall.Flock, which the syscall set defines, is no finding;
// the real type error is the only one.
func TestBuildDiagnosisShadowGOROOT(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a guest with the -std sets on a shadow GOROOT")
	}
	b, err := exec.Command("go", "env", "GOROOT").Output()
	if err != nil {
		t.Fatal(err)
	}
	goroot := strings.TrimSpace(string(b))
	buildMod(t, map[string]string{
		"flk/main.go": "package main\n\nimport \"syscall\"\n\nfunc main() { _ = syscall.Flock(0, syscall.LOCK_EX); var x int = \"s\"; _ = x }\n",
		"ok/main.go":  "package main\n\nfunc main() { println(\"ok\") }\n",
	})
	t.Setenv("GOMODCACHE", filepath.Dir(goroot))
	out := filepath.Join(t.TempDir(), "o.wasm")
	if rc, so, se := runBuild(t, "-o", out, "./ok"); rc != 0 {
		t.Fatalf("control, ok package with the shadow: rc=%d\n%s%s", rc, so, se)
	}
	rc, so, se := runBuild(t, "-o", out, "./flk")
	if rc != 1 || !strings.Contains(so, "[other] bm/flk") || strings.Contains(so, "[flock]") {
		t.Errorf("rc=%d, want 1 and only the type error\n%s%s", rc, so, se)
	}
	// The go on PATH is not always the guest build's: after a GOTOOLCHAIN
	// switch it is an older release, which cannot run on the shadow GOROOT
	// (a GOROOT of another version). This PATH go stands for it: it refuses
	// a GOROOT other than its own, so only a diagnosis that runs the
	// guest build's own go passes.
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	fake := filepath.Join(bin, "go")
	script := "#!/bin/sh\ncase \"$GOROOT\" in \"\"|" + goroot + ") exec " + goBin + " \"$@\";; esac\necho 'go: PATH go run on the shadow GOROOT' >&2\nexit 1\n"
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	if got, err := exec.LookPath("go"); err != nil || got != fake {
		t.Fatalf("PATH go is %q (%v), want the stand-in %s", got, err, fake)
	}
	rc, so, se = runBuild(t, "-o", out, "./flk")
	if rc != 1 || !strings.Contains(so, "[other] bm/flk") || strings.Contains(so, "[flock]") {
		t.Errorf("PATH go not the guest build's: rc=%d, want 1 and only the type error\n%s%s", rc, so, se)
	}
}

// -o of a package that is not a main package writes a Go archive: exit 2,
// naming the package, not "built".
func TestBuildORefusesNonMain(t *testing.T) {
	buildMod(t, map[string]string{
		"lib/lib.go": "package lib\n\nfunc F() int { return 1 }\n",
		"ok/main.go": "package main\n\nfunc main() { println(\"ok\") }\n",
	})
	out := filepath.Join(t.TempDir(), "a.wasm")
	for _, std := range []string{defaultStd, "none"} {
		rc, so, se := runBuild(t, "-std", std, "-o", out, "./lib")
		if rc != 2 || !strings.Contains(se, "mangosim build: "+out+" is not wasm: ./lib is not a main package") || strings.Contains(so, "built") {
			t.Errorf("-std %s: rc=%d, want 2 and the refusal\n%s%s", std, rc, so, se)
		}
		if rc, so, se := runBuild(t, "-std", std, "-o", out, "./ok"); rc != 0 || !strings.Contains(so, "mangosim: built "+out) {
			t.Errorf("control, -std %s: rc=%d\n%s%s", std, rc, so, se)
		}
	}
}

// From a workspace root (a go.work, no go.mod in the cwd: GOMOD is
// /dev/null) the build goes on without the overlay, the diagnosis and -o,
// as the workspace note of compatEnv; with the go.work set aside
// (GOWORK=off) the same directory has no module, and the build is refused.
func TestBuildWorkspaceRoot(t *testing.T) {
	ws := buildMod(t, map[string]string{
		"go.work":        "go 1.22\n\nuse ./app\n",
		"app/go.mod":     "module app\n\ngo 1.22\n",
		"app/main.go":    "package main\n\nfunc main() { println(\"ok\") }\n",
		"app/bad/bad.go": "package bad\n\nvar X int = \"s\"\n",
	})
	if err := os.Remove(filepath.Join(ws, "go.mod")); err != nil { // buildMod's: the root is no module
		t.Fatal(err)
	}
	if rc, so, se := runBuild(t, "./app"); rc != 0 || !strings.Contains(so, "mangosim: [./app] builds for GOOS=wasip1 GOARCH=wasm") {
		t.Errorf("workspace root: rc=%d, want 0\n%s%s", rc, so, se)
	}
	// a failed build says why no overlay was applied: the workspace note
	note := "compat: no overlay was applied: workspace mode (" + filepath.Join(ws, "go.work") + ") with no module in " + ws + ": run it in one of the workspace's modules to apply the overlays"
	if rc, so, se := runBuild(t, "./app/bad"); rc != 1 || !strings.Contains(so, note) {
		t.Errorf("workspace root, a type error: rc=%d, want 1 and %q\n%s%s", rc, note, so, se)
	}
	out := filepath.Join(t.TempDir(), "ws.wasm")
	if rc, so, se := runBuild(t, "-o", out, "./app"); rc != 0 || !strings.Contains(so, "mangosim: built "+out+" ") {
		t.Errorf("workspace root -o: rc=%d, want 0\n%s%s", rc, so, se)
	}
	t.Setenv("GOWORK", "off")
	for _, args := range [][]string{{"./app"}, {"-o", out, "./app"}} {
		if rc, so, se := runBuild(t, args...); rc != 2 || !strings.Contains(se, `mangosim build: no go.mod in `+ws+` or above (go env GOMOD="/dev/null")`) {
			t.Errorf("GOWORK=off %v: rc=%d, want 2 and the refusal\n%s%s", args, rc, so, se)
		}
	}
}

// The -o forms go build takes beside a file: /dev/null is not read back (go
// writes nothing there to read); a directory, existing or named with a
// trailing slash, holds the command under go's name for it (bm/tool/v2 is
// "tool"), and that file is the one checked; a package that is not main
// into a directory is go's own error.
func TestBuildOForms(t *testing.T) {
	root := buildMod(t, map[string]string{
		"lib/lib.go":      "package lib\n\nfunc F() int { return 1 }\n",
		"ok/main.go":      "package main\n\nfunc main() { println(\"ok\") }\n",
		"tool/v2/main.go": "package main\n\nfunc main() { println(\"tool\") }\n",
		"v2mod/go.mod":    "module example.com/tool/v2\n\ngo 1.22\n",
		"v2mod/alt.mod":   "module example.com/other\n\ngo 1.22\n",
		"v2mod/main.go":   "package main\n\nimport \"strings\"\n\nfunc main() { println(strings.ToUpper(\"v2\")) }\n",
		"cl/a_wasip1.go":  "package main\n\nfunc main() { println(\"cl\") }\n",
		"gm/m_wasip1.go":  "package main\n\nfunc main() { println(\"gm\") }\n", // main only for GOOS=wasip1:
		"gm/l_linux.go":   "package gm\n",                                      // go list needs the build's env
	})
	t.Setenv("GOBIN", t.TempDir()) // go list has no install target under GOBIN for a cross build
	if rc, so, se := runBuild(t, "-o", os.DevNull, "./ok"); rc != 0 || !strings.Contains(so, "mangosim: built /dev/null (not a regular file: not read back)") {
		t.Errorf("-o /dev/null: rc=%d, want 0\n%s%s", rc, so, se)
	}
	dir := t.TempDir()
	for _, c := range []struct{ out, pkg, file string }{
		{dir, "./ok", "ok"},
		{filepath.Join(dir, "new") + "/", "./tool/v2", "new/tool"},
		{filepath.Join(dir, "cl") + "/", "./cl/a_wasip1.go", "cl/a_wasip1"}, // named after the file
		{filepath.Join(dir, "gm") + "/", "./gm", "gm/gm"},
	} {
		want := filepath.Join(dir, c.file)
		rc, so, se := runBuild(t, "-o", c.out, c.pkg)
		if rc != 0 || !strings.Contains(so, "mangosim: built "+want+" ") {
			t.Errorf("-o %s %s: rc=%d, want 0 and %s built\n%s%s", c.out, c.pkg, rc, want, so, se)
		}
		if b, err := os.ReadFile(want); err != nil || !strings.HasPrefix(string(b), "\x00asm") {
			t.Errorf("-o %s %s: %s: %v", c.out, c.pkg, want, err)
		}
	}
	if rc, so, se := runBuild(t, "-o", dir, "./lib"); rc != 2 || !strings.Contains(se, "no main packages to build") || strings.Contains(so, "built") {
		t.Errorf("-o dir of a package that is not main: rc=%d, want 2 and go's error\n%s%s", rc, so, se)
	}
	// go wrote one file per main package of "all" (ok and tool): there is no
	// one guest to read back
	if rc, so, se := runBuild(t, "-compat=false", "-o", filepath.Join(dir, "all")+"/", "all"); rc != 2 || !strings.Contains(se, "no single main package") || strings.Contains(so, "built") {
		t.Errorf("-o dir/ all: rc=%d, want 2 and no single main package\n%s%s", rc, so, se)
	}
	// a module whose path ends in /v2 is named after the element before it;
	// a -modfile naming another module path names the file after that path
	mod := filepath.Join(root, "v2mod")
	t.Chdir(mod)
	for _, c := range []struct {
		args []string
		file string
	}{
		{[]string{"-o", filepath.Join(dir, "v2") + "/", "."}, "v2/tool"},
		{[]string{"-compat=false", "-o", filepath.Join(dir, "v2nc") + "/", "."}, "v2nc/tool"},
		{[]string{"-compat=false", "-o", filepath.Join(dir, "v2all") + "/", "all"}, "v2all/tool"}, // one main package among std ones
		{[]string{"-modfile", "alt.mod", "-o", filepath.Join(dir, "alt") + "/", "."}, "alt/other"},
	} {
		want := filepath.Join(dir, c.file)
		if rc, so, se := runBuild(t, c.args...); rc != 0 || !strings.Contains(so, "mangosim: built "+want+" ") {
			t.Errorf("%q: rc=%d, want 0 and %s built\n%s%s", c.args, rc, want, so, se)
		}
	}
	// GOBIN written by go env -w: an empty GOBIN in the env reads it from the
	// go env file, and go list then has no install target for the guest
	t.Chdir(root)
	t.Setenv("GOENV", filepath.Join(t.TempDir(), "goenv"))
	if b, err := exec.Command("go", "env", "-w", "GOBIN="+t.TempDir()).CombinedOutput(); err != nil {
		t.Fatalf("go env -w GOBIN: %v\n%s", err, b)
	}
	t.Setenv("GOBIN", "")
	for _, compat := range []string{"-compat=false", "-compat=true"} {
		want := filepath.Join(dir, "goenv"+compat, "ok")
		if rc, so, se := runBuild(t, compat, "-o", filepath.Dir(want)+"/", "./ok"); rc != 0 || !strings.Contains(so, "mangosim: built "+want+" ") {
			t.Errorf("GOBIN in GOENV, %s -o dir/: rc=%d, want 0 and %s built\n%s%s", compat, rc, want, so, se)
		}
	}
}

// The -o success line's claims come from the wasm's imports, not from -std:
// a program that does not link os/exec gets no os/exec claim, one that does
// gets it; the syscall claim needs the set's marker import, so a build
// without the syscall set has none.
func TestBuildOSuccessLineFromImports(t *testing.T) {
	if testing.Short() {
		t.Skip("builds guests with the -std sets")
	}
	buildMod(t, map[string]string{
		"ok/main.go": "package main\n\nfunc main() { println(\"ok\") }\n",
		"ex/main.go": "package main\n\nimport \"os/exec\"\n\nfunc main() { _ = exec.Command(\"x\").Run() }\n",
	})
	const execClaim, sysClaim = "; os/exec runs child guests", "; syscall: Flock and the Unix names"
	out := filepath.Join(t.TempDir(), "o.wasm")
	for _, c := range []struct {
		std, pkg          string
		wantExec, wantSys int // 1 present, 0 absent, -1 not checked
	}{
		{defaultStd, "./ok", 0, 0}, // println links no syscall: no marker
		{defaultStd, "./ex", 1, 1},
		{"fastpath,net,syscall", "./ex", 0, 1},
		{"fastpath,net,exec", "./ex", 1, 0},
		{"none", "./ex", 0, 0},
	} {
		rc, so, se := runBuild(t, "-std", c.std, "-o", out, c.pkg)
		has := func(s string) int {
			if strings.Contains(so, s) {
				return 1
			}
			return 0
		}
		if rc != 0 || has(execClaim) != c.wantExec || c.wantSys >= 0 && has(sysClaim) != c.wantSys {
			t.Errorf("-std %s %s: rc=%d, want exec=%d syscall=%d\n%s%s", c.std, c.pkg, rc, c.wantExec, c.wantSys, so, se)
		}
	}
}
