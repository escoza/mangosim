package main

// Regression tests for three bugs from the cmd/mangosim bug hunt (2026-11-03):
// BH12 (shrink -exec -budget), BH7 (a signal during mangosim build -o leaks
// its temp dirs) and BH13 (mangosim test after eval "$(mangosim env)").

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// BH12: mangosim shrink -exec -budget N counts every run, the original and the
// final replay check included. N < 2 is refused (as mangosim shrink without
// -exec does), where it used to be passed on as "default 50" runs.
func TestBughuntShrinkExecBudget(t *testing.T) {
	wasm := faultsFixture(t)
	_, out, rep := runExec(t, faultsDir, wasm, map[string]string{"MANGOSIM_FAULTS": "net", "MANGOSIM_SEEDS": "1:6", "MANGOSIM_J": "2"}, "-test.run=^TestTCPEcho$")
	tt := testByName(rep, "TestTCPEcho")
	var rec *execRecord
	for i := range tt.Seeds {
		if s := &tt.Seeds[i]; s.Class == clsFaultFail && s.FaultsInjected >= 2 {
			rec = s
			break
		}
	}
	if rec == nil {
		t.Fatalf("no fault-fail seed with 2+ faults\n%s", out)
	}
	// runs counts the guest runs themselves (execRuns), not the printed
	// count: running the original plan twice is invisible in the latter.
	shrink := func(budget int) (rc int, msg string, runs int64) {
		var so, se bytes.Buffer
		before := execRuns.Load()
		rc = shrinkCmd([]string{"-exec", rec.Trace, "-o", filepath.Join(t.TempDir(), "s.json"), "-budget", strconv.Itoa(budget), "-q"}, &so, &se)
		return rc, so.String() + se.String(), execRuns.Load() - before
	}
	for _, b := range []int{1, 0, -3} {
		if rc, msg, runs := shrink(b); rc != 2 || !strings.Contains(msg, "-budget must be at least 2") || runs != 0 {
			t.Errorf("-budget %d: exit %d after %d guest runs, want 2 with a refusal and no run:\n%s", b, rc, runs, msg)
		}
	}
	inRuns := regexp.MustCompile(` faults in (\d+) runs,`)
	for _, b := range []int{2, 3, 4} {
		rc, msg, runs := shrink(b)
		m := inRuns.FindStringSubmatch(msg)
		if rc != 0 || m == nil {
			t.Errorf("-budget %d: exit %d, want 0 with an 'in N runs' line:\n%s", b, rc, msg)
			continue
		}
		if runs > int64(b) {
			t.Errorf("-budget %d: the guest ran %d times:\n%s", b, runs, msg)
		}
		if n, _ := strconv.Atoi(m[1]); int64(n) != runs {
			t.Errorf("-budget %d: printed 'in %d runs', the guest ran %d times:\n%s", b, n, runs, msg)
		}
	}
}

// BH7 helper: the subprocess of TestBuildSignalCleansTempDirs runs mangosim
// build (with -o if MANGOSIM_TEST_BUILD_HELPER=o) in this test binary's process.
func TestBuildSignalHelper(t *testing.T) {
	mode := os.Getenv("MANGOSIM_TEST_BUILD_HELPER")
	if mode == "" {
		t.Skip("helper of TestBuildSignalCleansTempDirs")
	}
	var args []string
	if mode == "o" {
		args = []string{"-o", filepath.Join(os.Getenv("TMPDIR"), "out.wasm")}
	}
	os.Exit(buildCmd(append(args, "./diag/testdata/fixtures/clean"), os.Stdout, os.Stderr))
}

// BH7: SIGTERM (and SIGINT) during mangosim build -o used to kill mangosim with
// its deferred cleanups unrun, leaving mangosim-std-* and mangosim-compat-* in
// $TMPDIR. A -toolexec program (GOFLAGS) blocks the first real compile, in an
// empty GOCACHE, so the signal arrives while the temp dirs exist.
//
// Without -o the blocked compile is the diagnosis's go build, which the
// signal kills: its empty output was read as a clean build, and mangosim build
// printed "builds for GOOS=wasip1 GOARCH=wasm" and exited 0.
func TestBuildSignalCleansTempDirs(t *testing.T) {
	if testing.Short() {
		t.Skip("runs a go build in a subprocess")
	}
	for _, c := range []struct {
		mode string // MANGOSIM_TEST_BUILD_HELPER: "o" (mangosim build -o) or "diag" (no -o)
		dirs int    // mangosim-* temp dirs that exist while it builds
		sig  syscall.Signal
	}{
		{"o", 2, syscall.SIGTERM}, {"o", 2, syscall.SIGINT},
		{"diag", 1, syscall.SIGTERM}, {"diag", 1, syscall.SIGINT},
	} {
		sig := c.sig
		t.Run(c.mode+"/"+sig.String(), func(t *testing.T) {
			dir := t.TempDir()
			tmp := filepath.Join(dir, "tmp")
			cache := filepath.Join(dir, "cache")
			ready := filepath.Join(dir, "ready")
			for _, d := range []string{tmp, cache} {
				if err := os.Mkdir(d, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			// tool version queries (-V=full) run; the first real tool run blocks.
			toolexec := filepath.Join(dir, "toolexec.sh")
			script := "#!/bin/sh\n[ \"$2\" = -V=full ] && exec \"$@\"\n: > \"$MANGOSIM_TEST_READY\"\nexec sleep 120\n"
			if err := os.WriteFile(toolexec, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(os.Args[0], "-test.run=^TestBuildSignalHelper$", "-test.count=1")
			cmd.Dir = filepath.Join(testWd, "..", "..")
			cmd.Env = append(os.Environ(), "MANGOSIM_TEST_BUILD_HELPER="+c.mode, "TMPDIR="+tmp, "MANGOSIM_TEST_READY="+ready,
				"GOCACHE="+cache, "GOFLAGS=-toolexec="+toolexec)
			var buf bytes.Buffer
			cmd.Stdout, cmd.Stderr = &buf, &buf
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- cmd.Wait() }()
			defer cmd.Process.Kill()
			deadline := time.After(3 * time.Minute)
			for {
				if _, err := os.Stat(ready); err == nil {
					break
				}
				select {
				case err := <-done:
					t.Fatalf("mangosim build ended before its first compile started: %v\n%s", err, buf.String())
				case <-deadline:
					t.Fatalf("the first compile never started\n%s", buf.String())
				case <-time.After(20 * time.Millisecond):
				}
			}
			before, _ := filepath.Glob(filepath.Join(tmp, "mangosim-*"))
			if len(before) < c.dirs {
				t.Fatalf("want %d mangosim-* temp dirs while building, have %v", c.dirs, before)
			}
			if err := cmd.Process.Signal(sig); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-done:
				if ee, ok := err.(*exec.ExitError); !ok || ee.ExitCode() != 2 {
					t.Errorf("mangosim build after %v: %v, want exit 2 (interrupted)\n%s", sig, err, buf.String())
				}
			case <-time.After(time.Minute):
				t.Fatalf("mangosim build ignored %v\n%s", sig, buf.String())
			}
			if left, _ := filepath.Glob(filepath.Join(tmp, "mangosim-*")); len(left) > 0 {
				t.Errorf("temp dirs left in $TMPDIR after %v: %v", sig, left)
			}
			if !strings.Contains(buf.String(), "interrupted") {
				t.Errorf("no 'interrupted' message:\n%s", buf.String())
			}
			if strings.Contains(buf.String(), "builds for") {
				t.Errorf("an interrupted mangosim build reported success:\n%s", buf.String())
			}
		})
	}
}

// BH13: after eval "$(mangosim env)" the shell has GOOS=wasip1 GOARCH=wasm and
// mangosim's GOFLAGS. mangosim test ran its host-side go test with them: the test
// binary was built for wasip1, could not run, and go test's exit 1 ("tests
// failed") came back instead of a pass. A go shim that fails like that
// stands in for the toolchain and records the environment it was given.
func TestTestCmdHostEnvAfterMangosimEnv(t *testing.T) {
	shim := t.TempDir()
	dump := filepath.Join(shim, "env.txt")
	script := "#!/bin/sh\nenv | grep -E '^(GOOS|GOARCH|GOFLAGS)=' > \"$MANGOSIM_TEST_DUMP\"\n[ -z \"$GOOS\" ] || { echo 'fork/exec: exec format error' >&2; exit 1; }\n"
	if err := os.WriteFile(filepath.Join(shim, "go"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", shim+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("MANGOSIM_TEST_DUMP", dump)
	// what eval "$(mangosim env)" exports, over the caller's own -p=2
	t.Setenv("GOOS", "wasip1")
	t.Setenv("GOARCH", "wasm")
	t.Setenv("MANGOSIM_ENV_USER_GOFLAGS", "-p=2")
	t.Setenv("MANGOSIM_ENV_GOFLAGS", "-p=2 -trimpath -mod=mod")
	t.Setenv("GOFLAGS", "-p=2 -trimpath -mod=mod")

	var so, se bytes.Buffer
	rc := testCmd([]string{"-out", t.TempDir(), "."}, &so, &se)
	got, _ := os.ReadFile(dump)
	if rc != 0 {
		t.Errorf("mangosim test exit %d, want 0 (host-side go test must not inherit GOOS/GOARCH)\n%s%s", rc, se.String(), got)
	}
	if string(got) != "GOFLAGS=-p=2\n" {
		t.Errorf("go test saw %q, want only GOFLAGS=-p=2", got)
	}
}

func TestHostTestEnv(t *testing.T) {
	// mangosimFlags is what `mangosim env` puts in GOFLAGS in a shell with no
	// GOFLAGS of its own: its -modfile, -overlay and -mod=mod (envGoflags), then
	// -trimpath. It exports the same value as MANGOSIM_ENV_GOFLAGS, exports
	// MANGOSIM_ENV_USER_GOFLAGS empty, and exports MANGOSIM_ENV_GOMOD naming the
	// module the modfile is for. Without a user GOFLAGS nothing overrides a
	// leaked entry, so the output must carry none of it.
	const cacheDir = "/c/mangosim/compat-0be0a3a1f9c2"
	mangosimFlags := "-modfile=" + cacheDir + "/mangosim.mod -overlay=" + cacheDir + "/overlay.json -mod=mod -trimpath"
	for _, c := range []struct {
		name string
		in   []string
		want []string
	}{
		{"no env", []string{"A=1"}, []string{"A=1"}},
		{"target only", []string{"A=1", "GOOS=wasip1", "GOARCH=wasm"}, []string{"A=1"}},
		{"user flags kept", []string{"GOFLAGS=-count=1", "GOOS=linux"}, []string{"GOFLAGS=-count=1"}},
		{"mangosim flags dropped", []string{"GOFLAGS=-v -trimpath", "MANGOSIM_ENV_USER_GOFLAGS=-v", "MANGOSIM_ENV_GOFLAGS=-v -trimpath", "GOOS=wasip1"},
			[]string{"MANGOSIM_ENV_USER_GOFLAGS=-v", "MANGOSIM_ENV_GOFLAGS=-v -trimpath", "GOFLAGS=-v"}},
		{"mangosim flags only", []string{"GOFLAGS=-trimpath", "MANGOSIM_ENV_GOFLAGS=-trimpath"}, []string{"MANGOSIM_ENV_GOFLAGS=-trimpath"}},
		{"last GOFLAGS wins", []string{"GOFLAGS=-a", "GOFLAGS=-v"}, []string{"GOFLAGS=-v"}},
		{"mangosim env no user GOFLAGS", []string{"A=1", "GOOS=wasip1", "GOARCH=wasm", "MANGOSIM_ENV_USER_GOFLAGS=",
			"MANGOSIM_ENV_GOFLAGS=" + mangosimFlags, "MANGOSIM_ENV_GOMOD=/src/gosim2/go.mod", "GOFLAGS=" + mangosimFlags},
			[]string{"A=1", "MANGOSIM_ENV_USER_GOFLAGS=", "MANGOSIM_ENV_GOFLAGS=" + mangosimFlags, "MANGOSIM_ENV_GOMOD=/src/gosim2/go.mod"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := hostTestEnv(c.in); fmt.Sprint(got) != fmt.Sprint(c.want) {
				t.Errorf("hostTestEnv(%q) = %q, want %q", c.in, got, c.want)
			}
		})
	}
}
