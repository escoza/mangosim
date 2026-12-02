package main

import (
	"bytes"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestExecRefusesNonWasm: a test binary that is not a wasm module (a native
// one, because the user forgot GOOS=wasip1 GOARCH=wasm) is refused with the
// fix, before the -trimpath warning, which would otherwise be the first thing
// the user read about a binary that cannot run at all (hunt-fix I1). The
// check is the first 4 bytes: rows sit on each side of that length and on each
// byte of the magic. A refusal is printed alone, with a plan note and a cache
// warning waiting to print too (#1736 r4, F1).
func TestExecRefusesNonWasm(t *testing.T) {
	const refusal = `mangosim exec: not a wasm module; build with GOOS=wasip1 GOARCH=wasm, for example eval "$(mangosim env)"`
	dir := filepath.Join(testWd, classifyDir)
	// run is mangosim exec of path in dir with a whole environment of its
	// four settings plus extra: no HOME, so the default cache dir cannot be
	// resolved and compilerForEnv's warning is held through the refusal.
	run := func(t *testing.T, path string, extra map[string]string) (int, string) {
		t.Helper()
		t.Chdir(dir)
		env := map[string]string{"MANGOSIM_SEEDS": "1:1", "MANGOSIM_TIMEOUT": "10s", "MANGOSIM_OUT": t.TempDir()}
		maps.Copy(env, extra)
		var so, se bytes.Buffer
		rc := execMain([]string{path, "-test.run=^$"}, func(k string) string { return env[k] }, &so, &se)
		return rc, se.String()
	}
	write := func(t *testing.T, content []byte) string {
		t.Helper()
		p := filepath.Join(t.TempDir(), "pkg.test")
		if err := os.WriteFile(p, content, 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}

	for _, c := range []struct {
		name    string
		content []byte
	}{
		{"elf", append([]byte("\x7fELF\x02\x01\x01\x00"), make([]byte, 64)...)},
		{"text-2-bytes", []byte("hi")},
		{"empty", nil},
		{"magic-3-bytes", []byte("\x00as")},
		{"magic-last-byte-off", []byte("\x00asn\x01\x00\x00\x00")},
		{"magic-first-byte-off", []byte("\x01asm\x01\x00\x00\x00")},
		{"magic-shifted", []byte(" \x00asm\x01\x00\x00\x00")},
	} {
		t.Run(c.name, func(t *testing.T) {
			rc, se := run(t, write(t, c.content), nil)
			if rc != 2 || strings.TrimSpace(se) != refusal {
				t.Errorf("exit %d, stderr %q; want exit 2 and exactly %q (no warning)", rc, se, refusal)
			}
			if strings.Contains(se, "-trimpath") {
				t.Errorf("a refused binary still prints the -trimpath warning:\n%s", se)
			}
		})
	}

	// Magic plus anything is not refused here: it reaches the old path (the
	// 4-byte file the shortest one), and whatever that says is not the
	// non-wasm refusal.
	for _, c := range []struct {
		name    string
		content []byte
	}{
		{"magic-only", []byte("\x00asm")},
		{"magic-plus-garbage", append([]byte("\x00asm"), "this is not a module"...)},
	} {
		t.Run(c.name, func(t *testing.T) {
			rc, se := run(t, write(t, c.content), nil)
			if rc == 0 || strings.Contains(se, refusal) {
				t.Errorf("exit %d, stderr %q; want a failure that is not the non-wasm refusal", rc, se)
			}
		})
	}

	// A file that cannot be read keeps its own error, not the refusal.
	t.Run("missing", func(t *testing.T) {
		rc, se := run(t, filepath.Join(t.TempDir(), "absent.test"), nil)
		if rc != 2 || !strings.Contains(se, "absent.test") || !strings.Contains(se, "no such file") || strings.Contains(se, refusal) {
			t.Errorf("exit %d, stderr %q; want exit 2 and the read error", rc, se)
		}
	})
	t.Run("directory", func(t *testing.T) {
		rc, se := run(t, t.TempDir(), nil)
		if rc != 2 || !strings.Contains(se, "is a directory") || strings.Contains(se, refusal) {
			t.Errorf("exit %d, stderr %q; want exit 2 and the read error", rc, se)
		}
	})

	// #1736 r4, F1: with a plan note waiting (MANGOSIM_PLAN of version 1,
	// which execOptions notes) and the cache warning held, a refused binary
	// still prints its refusal alone, whichever refusal it is: not a wasm
	// module (readWasm), or the mangosim env of another module
	// (execEnvModule). Both warnings wait for a binary that is accepted.
	plan := filepath.Join(testWd, "testdata", "layout1", "faults-v1.json")
	t.Run("plan-note-not-wasm", func(t *testing.T) {
		rc, se := run(t, write(t, append([]byte("\x7fELF\x02\x01\x01\x00"), make([]byte, 64)...)), map[string]string{"MANGOSIM_PLAN": plan})
		if rc != 2 || strings.TrimSpace(se) != refusal {
			t.Errorf("exit %d, stderr %q; want exit 2 and exactly %q (no cache warning, no plan note)", rc, se, refusal)
		}
	})
	t.Run("plan-note-other-module-env", func(t *testing.T) {
		const gomod = "/elsewhere/go.mod"
		modRoot, _, _ := execPackage(dir)
		want := "mangosim exec: " + envModuleRefusal + gomod + ", not for " + filepath.Join(modRoot, "go.mod") + ": " + envEvalAdvice
		rc, se := run(t, write(t, []byte("\x00asm")), map[string]string{"MANGOSIM_PLAN": plan, envGomodVar: gomod})
		if rc != 2 || strings.TrimSpace(se) != want {
			t.Errorf("exit %d, stderr %q; want exit 2 and exactly %q (no cache warning, no plan note)", rc, se, want)
		}
	})

	// A real wasm binary proceeds, and the warning is still printed for one
	// built without -trimpath (the control for the rows above: they are
	// refused before it, not because it is gone).
	t.Run("valid-wasm", func(t *testing.T) {
		rc, se := run(t, buildTestWasm(t, classifyDir), nil)
		if rc != 0 || !strings.Contains(se, execNoTrimpathWarning) {
			t.Errorf("exit %d, stderr %q; want exit 0 and the -trimpath warning", rc, se)
		}
	})
}
