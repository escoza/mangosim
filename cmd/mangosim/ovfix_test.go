package main

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"go.escoza.com/mangosim/compat"
	"go.escoza.com/mangosim/stdoverlay"
)

// The tests of this file failed before the post-merge bug hunt of #2011 was
// fixed (report 2026-12-08): the module path of a go.mod read by hand, the
// module of an overlay-only env unknown to mangosim exec, a main module
// overlay claimed for a package built without it, and the -modfile flag of
// mangosim env dropped when compat wrote no modfile of its own.

// mangosim env's -modfile flag is the base modfile of the overlay; when
// compat writes no modfile of its own (the module under test alone) the flag
// stays in GOFLAGS, in place of the caller's own -modfile: the build reads
// the modfile the overlay was made for. Without it go test built go.mod's
// module (a fork) under the overlay of the module -modfile named.
func TestEnvGoflagsKeepsModfileFlag(t *testing.T) {
	const ours, alt = "/m/.mangosim/compat-k/overlay.json", "alt.mod"
	std := compat.Build{Overlay: ours}
	for _, c := range []struct {
		name, user, modfile, want string
		prep                      compat.Prep
	}{
		{"the flag, an overlay alone", "-mod=mod -modfile=go.mod", alt, "-mod=mod -modfile=" + alt + " -overlay=" + ours + " -trimpath", compat.Prep{Build: std}},
		{"the flag, nothing to patch", "-mod=mod", alt, "-mod=mod -modfile=" + alt + " -trimpath", compat.Prep{}},
		{"no flag, an overlay alone", "-mod=mod -modfile=go.mod", "", "-mod=mod -modfile=go.mod -overlay=" + ours + " -trimpath", compat.Prep{Build: std}},
		{"the flag, compat's modfile", "-mod=mod -modfile=go.mod", alt, "-mod=mod -modfile=/m/.mangosim/compat-k/mangosim.mod -overlay=" + ours + " -trimpath", compat.Prep{Build: compat.Build{Overlay: ours, Modfile: "/m/.mangosim/compat-k/mangosim.mod"}}},
	} {
		if got := envGoflags(c.user, stdoverlay.Build{}, c.prep, "", c.modfile); got != c.want {
			t.Errorf("%s: envGoflags = %q, want %q", c.name, got, c.want)
		}
	}
}

// TestEnvModfileFlagWithMainOverlay: the module under test is a fork in
// go.mod and the upstream module in alt.mod; with -modfile alt.mod the
// overlay is the upstream entry's, made for alt.mod, and GOFLAGS keep the
// flag, so that the shell's go list -m names the upstream module and go test
// -c builds it under the overlay. Before the fix GOFLAGS had no -modfile:
// the fork was built under the upstream's overlay.
func TestEnvModfileFlagWithMainOverlay(t *testing.T) {
	offlineEnv(t)
	dir := mainovFixture(t)
	os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/mainov-fork\n\ngo 1.24\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "alt.mod"), []byte("module "+mainovPath+"\n\ngo 1.24\n"), 0o644)
	rc, so, se := runEnv(t, dir, "-std", "none", "-modfile", "alt.mod")
	if rc != 0 {
		t.Fatalf("mangosim env: exit %d\n%s%s", rc, so, se)
	}
	if want := "# mangosim env: compat overlay on " + mainovApplied + "\n"; !strings.Contains(se, want) {
		t.Errorf("stderr:\n%s\nwant %q", se, want)
	}
	gf := envVars(t, so)["GOFLAGS"]
	if strings.Count(gf, "-modfile=") != 1 || !strings.Contains(gf, " -modfile=alt.mod ") {
		t.Errorf("GOFLAGS %q: want the flag's -modfile=alt.mod, once", gf)
	}
	for _, c := range []struct{ name, script, want string }{
		{"the module of the shell", "go list -m", mainovPath},
		{"the tests compile under the overlay", "go test -c -o " + filepath.Join(t.TempDir(), "t.wasm") + " .", ""},
	} {
		cmd := exec.Command("sh", "-c", so+"\n"+c.script+"\n")
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil || c.want != "" && strings.TrimSpace(string(out)) != c.want {
			t.Errorf("%s: %v\n%s\nwant %q", c.name, err, out, c.want)
		}
	}
}

// mangosim env names the module its overlay is for in MANGOSIM_ENV_GOMOD
// also when GOFLAGS carry only its -overlay (the module under test alone, a
// vendor tree): mangosim exec then refuses, in another checkout of the same
// module, a binary that go test built without the overlay (its keys name the
// first checkout's files), where it reported the first checkout's overlay as
// applied to the second. Below the module's root, and in the checkout itself,
// the run passes.
func TestEnvMainOverlayRefusesOtherCheckout(t *testing.T) {
	offlineEnv(t)
	bin := buildMangosim(t)
	dir := mainovFixture(t)
	so, _, _ := envMainOverlay(t, dir)
	if vars := envVars(t, so); vars[envGomodVar] != filepath.Join(dir, "go.mod") {
		t.Fatalf("%s = %q, want the module's go.mod (GOFLAGS %q)", envGomodVar, vars[envGomodVar], vars["GOFLAGS"])
	}
	// a second checkout of the same module that builds without the overlay
	other := filepath.Join(t.TempDir(), "wt")
	if b, err := exec.Command("cp", "-a", dir, other).CombinedOutput(); err != nil {
		t.Fatalf("cp: %v %s", err, b)
	}
	for _, f := range []string{"lock_unix.go", "unix_test.go"} {
		if err := os.Remove(filepath.Join(other, f)); err != nil {
			t.Fatal(err)
		}
	}
	run := func(name, cwd string, wantRefused bool) {
		t.Helper()
		// -v: the --- PASS: TestLock line the !wantRefused branch wants is
		// verbose output (evalGoTest asserts it with -v too); without it a
		// passing package prints only "ok <module>"
		cmd := exec.Command("sh", "-c", so+"\nexec go test -count=1 -v -exec \"$MANGOSIM_BIN exec\" -run '^TestLock$' .\n")
		cmd.Dir = cwd
		cmd.Env = append(os.Environ(), "MANGOSIM_BIN="+bin, "MANGOSIM_OUT="+t.TempDir(), "MANGOSIM_SEEDS=1:1")
		out, err := cmd.CombinedOutput()
		rc := 0
		if err != nil {
			rc = cmd.ProcessState.ExitCode()
		}
		if !wantRefused {
			if rc != 0 || !strings.Contains(string(out), "--- PASS: TestLock") {
				t.Errorf("%s: exit %d\n%s", name, rc, out)
			}
			return
		}
		if want := "mangosim exec: " + envModuleRefusal + filepath.Join(dir, "go.mod") + ", not for " + filepath.Join(other, "go.mod"); rc == 0 || !strings.Contains(string(out), want) || strings.Contains(string(out), "main module overlay") {
			t.Errorf("%s: exit %d\n%s\nwant the refusal %q and no main module overlay", name, rc, out, want)
		}
	}
	run("the checkout", dir, false)
	run("the other checkout", other, true)
}

// The module path of the base modfile is read as the go command reads it
// (`module "x"//pinned`, a `module (` block): the structural check's
// fingerprint is then part of the cache key, and an edit of a pinned file is
// another key and a refusal, not a cached overlay. A reader that split the
// line at white space got another path, no fingerprint, and the cached
// overlay of the edited module.
func TestEnvMainOverlayModfileModuleForms(t *testing.T) {
	offlineEnv(t)
	for _, form := range []string{`module "example.com/mainov"//pinned`, "module (\n\texample.com/mainov\n)\n", "module example.com/mainov // the module\n"} {
		t.Run(strings.Join(strings.Fields(form), " "), func(t *testing.T) {
			dir := mainovFixture(t)
			os.WriteFile(filepath.Join(dir, "go.mod"), []byte(form+"\n\ngo 1.24\n"), 0o644)
			_, se, _ := envMainOverlay(t, dir)
			if want := "# mangosim env: compat overlay on " + mainovApplied + "\n"; !strings.Contains(se, want) {
				t.Fatalf("stderr:\n%s\nwant %q", se, want)
			}
			p := filepath.Join(dir, "lock_unix.go")
			orig, _ := os.ReadFile(p)
			appendToFile(t, p, "// x\n")
			_, se, overlay := envMainOverlay(t, dir)
			if overlay != "" || !strings.Contains(se, "# mangosim env: compat overlay skipped for main module "+mainovPath+" (supported: v1.0.0): v1.0.0: retag lock_unix.go sha256 mismatch") {
				t.Errorf("after the edit: overlay %q\n%s", overlay, se)
			}
			os.WriteFile(p, orig, 0o644)
			if _, se, overlay := envMainOverlay(t, dir); overlay == "" || !strings.Contains(se, "compat overlay on "+mainovApplied) {
				t.Errorf("restored: overlay %q\n%s", overlay, se)
			}
		})
	}
}

// TestExecMainOverlayNotBuiltWithIt: the env of a shell that reached the
// module through a symlink (run in process at the link: the fixture's compat
// entry lives in this process, a built binary's table does not), the binary
// built there (the overlay's keys are the symlink's spelling), then mangosim
// exec run from the physical path (cd "$(pwd -P)"): a go test there misses
// every key and builds without the overlay, so the overlay's files are not
// "built differently" in that binary, and exec says so instead of claiming
// it. From the symlink the claim stands.
func TestExecMainOverlayNotBuiltWithIt(t *testing.T) {
	offlineEnv(t)
	bin := buildMangosim(t)
	dir := mainovFixture(t)
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Skipf("symlink: %v", err)
	}
	// the env in-process at the symlink (runEnv chdirs there): its overlay and
	// compat directory are the symlink's spelling, as a shell that cd'ed
	// through the link and ran mangosim env there would have them (PWD is the
	// spelling the go command and mangosim use). The env is this test's, not
	// the binary's: the fixture's compat entry lives in this process.
	so, se, overlay := envMainOverlay(t, link)
	if overlay == "" {
		t.Fatalf("mangosim env at the symlink applied no overlay:\n%s%s", so, se)
	}
	// the binary built there, by a shell that cd'ed through the link, and the
	// environment of that shell
	w := filepath.Join(t.TempDir(), "t.wasm")
	sh := exec.Command("sh", "-c", `cd "$1" && eval "$2" && go test -c -o "$3" . && env -0`, "sh", link, so, w)
	b, err := sh.Output()
	if err != nil {
		var ee *exec.ExitError
		se := ""
		if errors.As(err, &ee) {
			se = string(ee.Stderr)
		}
		t.Fatalf("through the symlink: %v\nstdout:\n%s\nstderr:\n%s", err, b, se)
	}
	env := []string{"PATH=" + os.Getenv("PATH")}
	for _, kv := range strings.Split(string(b), "\x00") {
		if strings.HasPrefix(kv, "GOFLAGS=") || strings.HasPrefix(kv, "MANGOSIM_ENV_") || strings.HasPrefix(kv, "GOOS=") || strings.HasPrefix(kv, "GOARCH=") {
			env = append(env, kv)
		}
	}
	if len(env) < 5 {
		t.Fatalf("the shell's environment: %q", env)
	}
	run := func(name, cwd string, wantClaim bool) {
		t.Helper()
		out := t.TempDir()
		c := exec.Command(bin, "exec", w, "-test.run=^TestLock$")
		c.Dir = cwd
		// PWD as a shell in that directory has it: the physical path after
		// cd "$(pwd -P)", the symlink after cd through it
		c.Env = append(append(append(append(os.Environ(), env...), "PWD="+cwd), "MANGOSIM_OUT="+out), "MANGOSIM_SEEDS=1:1")
		got, _ := c.CombinedOutput()
		var rep struct {
			MainOverlay *execMainOverlay `json:"main_overlay"`
		}
		rb, rerr := os.ReadFile(filepath.Join(execPkgOut(t, out, cwd), "report.json"))
		jerr := json.Unmarshal(rb, &rep)
		// the guest's per-test lines go to the report, exec's stdout has the
		// summary: both runs ran TestLock and it passed (the binary was built
		// with the overlay at the symlink; the physical run just misses it)
		if !strings.Contains(string(got), "stable-pass") {
			t.Errorf("%s: no stable-pass:\n%s", name, got)
			return
		}
		claimed := strings.Contains(string(got), "mangosim exec: main module overlay: "+mainovFiles)
		if wantClaim {
			// from the symlink: the overlay's keys are the build's spelling of
			// the module, the claim cannot be false, and there is no warning
			if !claimed || rerr != nil || jerr != nil || rep.MainOverlay == nil || strings.Contains(string(got), "was not built with it") {
				t.Errorf("%s: claimed %v, report %+v (%v, %v)\n%s", name, claimed, rep, rerr, jerr, got)
			}
			return
		}
		// from the physical path: go test there missed every overlay key and
		// built without it, so exec warns naming both spellings, and the
		// report names no overlay (a claim would be false)
		const warning = "mangosim exec: warning: the mangosim env of this shell overlays the module under test, but this test binary was not built with it (the overlay of this env names the module's files under "
		if !strings.Contains(string(got), warning+link+", and go test built this package's from "+dir+": another spelling of the directory") {
			t.Errorf("%s: no warning naming both spellings:\n%s", name, got)
		}
		if claimed || rerr != nil || jerr != nil || rep.MainOverlay != nil {
			t.Errorf("%s: claimed %v, report %+v (%v, %v)\n%s", name, claimed, rep, rerr, jerr, got)
		}
	}
	run("from the physical path, the symlink's env", dir, false)
	run("from the symlink", link, true)
}
