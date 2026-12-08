package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// setMangosimEnv sets t's environment to what `eval "$(mangosim env)"` leaves
// in a shell at the gosim2 root: each export line sets its variable (GOOS=wasip1,
// GOARCH=wasm, and mangosim env's GOFLAGS, which must carry its -overlay), each
// unset line unsets one. The host-side go children of the callers (bench,
// replay, shrink) must strip these via hostTestEnv. TestBenchInEnvShell,
// TestReplaySimInEnvShell and TestShrinkSimInEnvShell share it.
func setMangosimEnv(t *testing.T) {
	t.Helper()
	root, err := filepath.Abs(filepath.Join(testWd, "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	rc, envOut, envErr := runEnv(t, root)
	if rc != 0 {
		skipNoOverlayStderr(t, rc, envErr)
	}
	vars := envVars(t, envOut)
	if vars["GOOS"] != "wasip1" || vars["GOARCH"] != "wasm" || !strings.Contains(vars["GOFLAGS"], "-overlay=") {
		t.Fatalf("mangosim env printed unexpected env: GOOS=%q GOARCH=%q GOFLAGS=%q\n%s",
			vars["GOOS"], vars["GOARCH"], vars["GOFLAGS"], envOut)
	}
	for _, l := range strings.Split(envOut, "\n") {
		if kv, ok := strings.CutPrefix(l, "export "); ok {
			k, _, _ := strings.Cut(kv, "=")
			t.Setenv(k, vars[k])
		} else if k, ok := strings.CutPrefix(l, "unset "); ok {
			t.Setenv(k, "") // its cleanup restores the caller's value
			os.Unsetenv(k)
		}
	}
}

// TestReplaySimInEnvShell checks that `mangosim replay` of a sim.Run trace
// succeeds in a shell after `eval "$(mangosim env)"` (GOOS=wasip1, GOARCH=wasm,
// and mangosim env's GOFLAGS exported): simTestCmd strips them via hostTestEnv
// (matching mangosim test) so the host-side go test binary builds and runs
// natively and reproduces the recorded failing verdict (exit 1, identical
// trace).
func TestReplaySimInEnvShell(t *testing.T) {
	if testing.Short() {
		t.Skip("runs go test on examples/wal and the replay's go test")
	}
	t.Setenv("GOTMPDIR", filepath.Clean(t.TempDir()))
	trace := walSimTrace(t)
	setMangosimEnv(t)

	var so, se bytes.Buffer
	rc := replayCmd([]string{trace}, &so, &se)
	if rc != 1 {
		t.Fatalf("mangosim replay in env shell: rc=%d, want 1\nstdout:\n%s\nstderr:\n%s", rc, so.String(), se.String())
	}
	if !strings.Contains(so.String(), "mangosim replay: identical-violating (exit 1)") ||
		!strings.Contains(so.String(), "REPRODUCED the failure") {
		t.Fatalf("mangosim replay output missing identical-violating / REPRODUCED:\nstdout:\n%s\nstderr:\n%s", so.String(), se.String())
	}
}

// TestShrinkSimInEnvShell checks that `mangosim shrink -sim` of a sim.Run trace
// succeeds in a shell after `eval "$(mangosim env)"` (GOOS=wasip1, GOARCH=wasm,
// and mangosim env's GOFLAGS exported): simTestCmd strips them via hostTestEnv
// so both the shrink and check go test binaries build and run natively, write
// the shrunk plan, and report a reproducing shrink (exit 0).
func TestShrinkSimInEnvShell(t *testing.T) {
	if testing.Short() {
		t.Skip("runs go test on examples/wal and the shrink's go test")
	}
	t.Setenv("GOTMPDIR", filepath.Clean(t.TempDir()))
	trace := walSimTrace(t)
	setMangosimEnv(t)

	out := filepath.Join(t.TempDir(), "shrunk.json")
	rc, so, se := runShrinkCmd("-sim", trace, "-o", out, "-q")
	if rc != 0 {
		t.Fatalf("mangosim shrink -sim in env shell: rc=%d, want 0\nstdout:\n%s\nstderr:\n%s", rc, so, se)
	}
	if !strings.Contains(so, "mangosim shrink: sim:wal-buggy:") ||
		!strings.Contains(so, "mangosim shrink: replay:") ||
		!strings.Contains(so, "MANGOSIM_PLAN="+shellQuote(out)) {
		t.Fatalf("mangosim shrink -sim output missing summary or replay line:\nstdout:\n%s\nstderr:\n%s", so, se)
	}
	if _, err := os.Stat(out); err != nil {
		t.Fatalf("shrunk plan %s not written: %v", out, err)
	}
}
