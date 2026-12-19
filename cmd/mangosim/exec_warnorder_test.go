package main

// What mangosim exec prints on stderr when a run does not get to a test: the
// order of the warnings against the error (the held compile-cache warning,
// heldWarn) and the one warning that waits for a module that loads (the
// not-fast warning, execNotFastWarning).

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/internal/goenv"
)

// noCacheLine is compilerForEnv's warning when the default cache dir cannot
// be resolved (no XDG_CACHE_HOME and no HOME: the whole environment of the
// rows below is the map they hand exec). It is the warning heldWarn holds.
const noCacheLine = "mangosim: warning: no compile cache (neither $XDG_CACHE_HOME nor $HOME are defined); compiling in memory (set MANGOSIM_CACHE=off to silence)\n"

// noEnvLine is planGuest's warning for a shell with no mangosim env at all
// (noMangosimEnv), which every row below runs in (their whole environment is
// the map they hand exec, and none of it is an eval's).
var noEnvLine = execNoEnvWarning + "\n"

// TestExecWarnOrder (#1736 r4, F2): every error exit of execPrepare past the
// binary's refusals prints the warnings earned so far and then the error: the
// held cache warning first, and nothing else, since these rows earn no other
// warning (a -trimpath, Fast binary, no plan note, a readable zoneinfo). Each
// row runs twice, with the cache off (no warning) and with the warning held;
// the second stderr must be the no-cache line followed by the first, byte for
// byte. The binary's own refusals print alone (TestExecRefusesNonWasm).
func TestExecWarnOrder(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a test binary")
	}
	wasm := buildTestWasm(t, classifyDir, "-trimpath")
	// The snapshot row's package directory: one sparse file just over
	// execMountMax, which snapshotDir refuses once it has read it.
	pkg := t.TempDir()
	f, err := os.Create(filepath.Join(pkg, "big"))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(execMountMax + 1); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name  string
		dir   string            // the package directory mangosim exec runs in (absolute, or relative to testWd)
		env   map[string]string // its whole environment; MANGOSIM_CACHE is set per leg
		args  []string          // the test flags after the binary
		warns string            // warnings earned before the refusal; "" = the error alone
	}{
		{"usage error", classifyDir, map[string]string{"MANGOSIM_SEEDS": "1:x", "MANGOSIM_OUT": t.TempDir()}, nil, ""},
		{"relative MANGOSIM_OUT", classifyDir, map[string]string{"MANGOSIM_OUT": "relative"}, nil, ""},
		{"ZONEINFO not a zip", classifyDir, map[string]string{"MANGOSIM_OUT": t.TempDir(), "ZONEINFO": wasm}, nil, ""},
		{"package directory over the snapshot limit", pkg, map[string]string{"MANGOSIM_OUT": t.TempDir()}, nil, ""},
		{"-test.run with | and /", classifyDir, map[string]string{"MANGOSIM_OUT": t.TempDir()}, []string{"-test.run=TestA|TestB/x"}, ""},
		{"-test.bench in the per-test mode", classifyDir, map[string]string{"MANGOSIM_OUT": t.TempDir()}, []string{"-test.bench=."}, ""},
		// The sched refusal is planGuest's, after its no-env warning (the
		// run-pattern and bench refusals above come before it).
		{"MANGOSIM_SCHED without the set", classifyDir, map[string]string{"MANGOSIM_OUT": t.TempDir(), "MANGOSIM_SCHED": "fifo"}, nil, noEnvLine},
	} {
		t.Run(c.name, func(t *testing.T) {
			run := func(cache string) (int, string) {
				t.Helper()
				env := map[string]string{"MANGOSIM_CACHE": cache}
				for k, v := range c.env {
					env[k] = v
				}
				dir := c.dir
				if !filepath.IsAbs(dir) {
					dir = filepath.Join(testWd, dir)
				}
				t.Chdir(dir)
				var so, se bytes.Buffer
				rc := execMain(append([]string{wasm, "-test.paniconexit0", "-test.timeout=10m0s"}, c.args...), func(k string) string { return env[k] }, &so, &se)
				return rc, se.String()
			}
			rc, off := run("off")
			wantLines := 1 + strings.Count(c.warns, "\n")
			if rc != 2 || !strings.HasPrefix(off, c.warns+"mangosim exec: ") || strings.Count(off, "\n") != wantLines {
				t.Fatalf("cache off: exit %d, stderr %q; want exit 2 and %d line(s), the warnings of the run first", rc, off, wantLines)
			}
			rc, held := run("")
			if rc != 2 || held != noCacheLine+off {
				t.Fatalf("cache warning held: exit %d, stderr %q; want exit 2 and the no-cache line before the error:\n%q", rc, held, noCacheLine+off)
			}
		})
	}
}

// TestExecNotFastSaidOnceLoaded (#1724 r3): the not-fast warning promises the
// same results several times slower, so it is said only for a module that
// loads. A file with the wasm magic that is no test binary (the header alone,
// which wazero compiles as an empty module; the magic alone) cannot take the
// fast path and gets no test run either: exec prints the -trimpath warning it
// earned (the file was not built with -trimpath) and then the error that
// stopped it, never a warning about the results it would have given. The
// control for the warning itself is TestExecGoTestStrippedIsFast's damaged
// function table, which loads and is warned about once; the fast-binary row
// here is the control from the other side, a module that takes the fast path
// going past the point where the warning is said and printing nothing.
func TestExecNotFastSaidOnceLoaded(t *testing.T) {
	for _, c := range []struct {
		name    string
		content []byte
	}{
		{"header-only", []byte("\x00asm\x01\x00\x00\x00")},
		{"magic-only", []byte("\x00asm")},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "pkg.test.wasm")
			if err := os.WriteFile(p, c.content, 0o755); err != nil {
				t.Fatal(err)
			}
			rc, _, se := runExecStderr(t, classifyDir, p, map[string]string{"MANGOSIM_SEEDS": "1:1", "MANGOSIM_CACHE": "off"})
			rest, ok := strings.CutPrefix(se, noEnvLine+execNoTrimpathWarning)
			if rc != 2 || !ok || strings.Count(rest, "\n") != 1 || !strings.HasPrefix(rest, "mangosim exec: ") {
				t.Fatalf("exit %d, stderr %q; want exit 2, the no-env and -trimpath warnings, then the error alone", rc, se)
			}
			if strings.Contains(se, "slower") || strings.Contains(se, "cannot take the fast path") {
				t.Errorf("a module that does not load is promised results:\n%s", se)
			}
		})
	}
	// Control: a binary that loads and takes the fast path (built with
	// -trimpath, the cache off: nothing else to print) goes through the point
	// where the warning is said, after its listing, and prints the no-env
	// warning alone (the shell of runExecStderr has none): the not-fast
	// warning is said of a module that earned it and of no other.
	t.Run("fast-binary-silent", func(t *testing.T) {
		if testing.Short() {
			t.Skip("builds a test binary")
		}
		wasm := buildTestWasm(t, classifyDir, "-trimpath")
		rc, _, se := runExecStderr(t, classifyDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:1", "MANGOSIM_CACHE": "off"}, "-test.run=^TestPass$")
		if rc != 0 || se != noEnvLine {
			t.Fatalf("exit %d, stderr %q; want exit 0 and the no-env warning alone", rc, se)
		}
	})
}

// TestExecWarnOrderAccepted (#1782 r1, the order class): a run the binary is
// accepted into (readWasm and execEnvModule passed) earns its warnings
// through held (heldWarn.Write), so with the compile-cache warning held each
// of them prints after it, in the order it is earned. One row per warning
// execPrepare prints (the plan note, the ZONEINFO fallback, a symlink the
// snapshot skips, the -trimpath warning) and per warning planGuest prints
// before the run (the no-env warning of a shell with no mangosim env at all,
// noMangosimEnv, and the stale-env warning), with that warning the first one
// earned: an earlier warning brings the held one out ahead of it whoever
// writes the later ones, so a row where it is not first cannot tell a write
// past held from one through it. One more row earns every warning before
// planGuest at once, in its order. Every row runs one test and pins the whole
// stderr: the no-cache line, then the warnings, and nothing else (the
// in-memory Compiler of a held warning has no first-compile fallback line;
// the not-fast warning of a loaded module is said after all of these,
// TestExecNotFastSaidOnceLoaded).
func TestExecWarnOrderAccepted(t *testing.T) {
	if testing.Short() {
		t.Skip("builds test binaries")
	}
	trimmed := buildTestWasm(t, classifyDir, "-trimpath")
	plain := buildTestWasm(t, classifyDir) // not -trimpath: execNoTrimpathWarning
	// The package directory of the symlink rows: what TestPass reads, and a
	// symlink that leads outside it, which the snapshot skips with a warning.
	link := t.TempDir()
	hello, err := os.ReadFile(filepath.Join(classifyDir, "testdata", "hello.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(link, "testdata"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(link, "testdata", "hello.txt"), hello, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(plain, filepath.Join(link, "elsewhere")); err != nil {
		t.Fatal(err)
	}
	// The link directory has no go.mod above it: the run is module-less and
	// takes the package scope (moduleAt's no), so both the trimmed and the
	// plain row mount the package directory at its own path and word the
	// skip "package directory".
	skipLine := fmt.Sprintf("mangosim exec: warning: skipped symlink elsewhere -> %s: it leads outside the package directory, so it is not on the simulated disk\n", plain)
	plan := filepath.Join(copyLayout1(t), "faults-v1.json")
	noteLine := "mangosim exec: warning: " + string(host.PlanNoteV1) + "\n"
	goroot, err := goenv.GOROOT()
	if err != nil {
		t.Fatal(err)
	}
	if !regularFile(filepath.Join(goroot, "lib", "time", "zoneinfo.zip")) {
		t.Skipf("no %s for ZONEINFO to fall back to", filepath.Join(goroot, "lib", "time", "zoneinfo.zip"))
	}
	zoneLine := fmt.Sprintf("mangosim exec: warning: ZONEINFO=%q does not name a readable file from the package directory (go test runs mangosim exec there, so a relative path resolves against it); using $GOROOT/lib/time/zoneinfo.zip (%s), as time.LoadLocation does natively\n", "missing.zip", filepath.Join(goroot, "lib", "time", "zoneinfo.zip"))
	for _, c := range []struct {
		name string
		dir  string            // the package directory mangosim exec runs in (absolute, or relative to testWd)
		wasm string            // the test binary
		env  map[string]string // its environment besides MANGOSIM_SEEDS and MANGOSIM_OUT; no HOME, so the cache warning is held
		want string            // the whole stderr after the no-cache line
	}{
		{"plan note", classifyDir, trimmed, map[string]string{"MANGOSIM_PLAN": plan}, noteLine + noEnvLine},
		{"ZONEINFO not readable", classifyDir, trimmed, map[string]string{"GOROOT": goroot, "ZONEINFO": "missing.zip"}, zoneLine + noEnvLine},
		{"skipped symlink", link, trimmed, nil, skipLine + noEnvLine},
		{"no mangosim env", classifyDir, trimmed, nil, noEnvLine},
		{"not built with -trimpath", classifyDir, plain, nil, noEnvLine + execNoTrimpathWarning},
		{"every warning before planGuest", link, plain, map[string]string{"GOROOT": goroot, "ZONEINFO": "missing.zip", "MANGOSIM_PLAN": plan}, noteLine + zoneLine + skipLine + noEnvLine + execNoTrimpathWarning},
	} {
		t.Run(c.name, func(t *testing.T) {
			env := map[string]string{"MANGOSIM_SEEDS": "1:1", "MANGOSIM_OUT": t.TempDir()}
			for k, v := range c.env {
				env[k] = v
			}
			dir := c.dir
			if !filepath.IsAbs(dir) {
				dir = filepath.Join(testWd, dir)
			}
			t.Chdir(dir)
			var so, se bytes.Buffer
			rc := execMain([]string{c.wasm, "-test.paniconexit0", "-test.timeout=10m0s", "-test.run=^TestPass$"}, func(k string) string { return env[k] }, &so, &se)
			if rc != 0 || se.String() != noCacheLine+c.want {
				t.Fatalf("exit %d, stderr:\n%s\nwant exit 0 and the no-cache line, then:\n%s", rc, se.String(), c.want)
			}
		})
	}
	// The stale mangosim env (execStaleWarning, planGuest) needs a binary
	// built under eval "$(mangosim env)" in a module whose go.mod changed
	// since: the compat fixture of TestExecCompatFromBinary, run in-process
	// with the shell's GOFLAGS and MANGOSIM_ENV_GOMOD. That env is also why
	// the no-env warning does not come before it (noMangosimEnv is false):
	// the negative control for the rows above, which run with none. mangosim
	// env builds with -trimpath, so the -trimpath warning does not come
	// before it either.
	t.Run("stale mangosim env", func(t *testing.T) {
		offlineEnv(t)
		ver := xsysEnvVersion(t)
		a := xsysFixture(t, t.TempDir(), "a", ver)
		soA, gfA, _ := envCompat(t, a, "-std", "none")
		wasm := filepath.Join(t.TempDir(), "a.test.wasm")
		c := exec.Command("sh", "-c", soA+"\nexec go test -c -o \"$1\" .\n", "sh", wasm)
		c.Dir = a
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("go test -c in %s: %v\n%s", a, err, out)
		}
		// The eval saw no go.sum (the fixture has none): whatever the build
		// wrote is removed, so go.mod is the one change the warning names.
		_ = os.Remove(filepath.Join(a, "go.sum"))
		f, err := os.OpenFile(filepath.Join(a, "go.mod"), os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteString("// x\n"); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		env := map[string]string{"GOFLAGS": gfA, envGomodName: filepath.Join(a, "go.mod"), "MANGOSIM_SEEDS": "1:1", "MANGOSIM_OUT": t.TempDir()}
		t.Chdir(a)
		var so, se bytes.Buffer
		rc := execMain([]string{wasm, "-test.paniconexit0", "-test.timeout=10m0s", "-test.run=^TestFlock$"}, func(k string) string { return env[k] }, &so, &se)
		want := noCacheLine + fmt.Sprintf(execStaleWarning+"\n", "go.mod")
		if rc != 0 || se.String() != want {
			t.Fatalf("exit %d, stderr:\n%s\nwant exit 0 and:\n%s", rc, se.String(), want)
		}
	})
}
