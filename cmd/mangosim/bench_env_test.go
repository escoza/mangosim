package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
)

// TestBenchInEnvShell checks that `mangosim bench` builds and runs both its
// native baseline and its wasm guest cleanly in a shell after
// `eval "$(mangosim env)"` (GOOS=wasip1, GOARCH=wasm, and mangosim env's
// GOFLAGS exported; setMangosimEnv holds it to carry the -overlay). goBuild
// strips them via hostTestEnv before applying its own build env: without that,
// the native build builds a wasip1 binary (exec format error when nativeCPU
// runs it) and the stock wasm build inherits mangosim env's -overlay (enabling
// fastpath imports even with fastpath=false).
func TestBenchInEnvShell(t *testing.T) {
	if testing.Short() {
		t.Skip("runs mangosim env and bench's native and wasm go builds")
	}
	root, err := filepath.Abs(filepath.Join(testWd, "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	setMangosimEnv(t)

	var so, se bytes.Buffer
	rc := benchCmd([]string{"-src", root, "-only", "cpu", "-reps", "1"}, &so, &se)
	if rc != 0 {
		t.Fatalf("mangosim bench in env shell: rc=%d, want 0\nstdout:\n%s\nstderr:\n%s", rc, so.String(), se.String())
	}
	out := so.String()
	if !strings.Contains(out, "fastpath=false (imports in kv guest: false,") {
		t.Errorf("mangosim bench leaked mangosim env overlay into stock wasm build:\n%s", out)
	}
	if !strings.Contains(out, "cpu-bound") || !strings.Contains(out, "sha256: 200 MiB") {
		t.Errorf("mangosim bench output missing cpu-bound table:\n%s", out)
	}
}
