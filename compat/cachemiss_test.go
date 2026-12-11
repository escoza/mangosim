package compat_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The four messages cacheMiss can print for x/sys@v0.49.0: the skip form
// (any MANGOSIM_GATE value but exactly "1") and the gate's failure form.
const (
	cacheMissXSysSkip = "golang.org/x/sys@v0.49.0 is not in the module cache (go mod download golang.org/x/sys@v0.49.0)"
	cacheMissXSysFail = cacheMissXSysSkip + "; MANGOSIM_GATE=1 makes a cache miss a failure"
	cacheMissInfoSkip = "golang.org/x/sys@v0.49.0 has no .info in the module cache, so go list -m cannot run offline"
	cacheMissInfoFail = cacheMissInfoSkip + "; MANGOSIM_GATE=1 makes a cache miss a failure"
)

// TestCacheMissChild is the probe TestCacheMissGate re-runs. It returns at
// once unless COMPAT_CACHEMISS_CHILD names a helper: then it calls that helper
// and fails if it returns, since both helpers must end the test (skip or fail).
func TestCacheMissChild(t *testing.T) {
	switch os.Getenv("COMPAT_CACHEMISS_CHILD") {
	case "xsys":
		xsysDir(t, "v0.49.0")
	case "info":
		needModuleInfo(t, "v0.49.0")
	default:
		return
	}
	t.Fatal("helper returned")
}

// TestCacheMissGate pins cacheMiss's switch: exactly MANGOSIM_GATE="1" makes a
// module-cache miss fail the test; every other value, and unset, keeps the
// skip. Each row runs the test binary again with a fresh GOMODCACHE (for info,
// with x/sys@v0.49.0/unix present so xsysDir passes and only the .info is
// missing) and a MANGOSIM_GATE of the row's own, never the parent's.
func TestCacheMissGate(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	gates := []struct {
		name string
		set  bool
		val  string
	}{
		{"unset", false, ""},
		{"empty", true, ""},
		{"zero", true, "0"},
		{"true", true, "true"},
		{"one", true, "1"},
		{"space-one", true, " 1"},
		{"one-space", true, "1 "},
		{"eleven", true, "11"},
	}
	for _, kind := range []string{"xsys", "info"} {
		for _, g := range gates {
			t.Run(kind+"/"+g.name, func(t *testing.T) {
				dir := t.TempDir()
				if kind == "info" {
					// xsysDir passes; only the .info is missing.
					if err := os.MkdirAll(filepath.Join(dir, "golang.org", "x", "sys@v0.49.0", "unix"), 0o755); err != nil {
						t.Fatal(err)
					}
				}
				env := make([]string, 0, len(os.Environ())+3)
				for _, e := range os.Environ() {
					if strings.HasPrefix(e, "MANGOSIM_GATE=") || strings.HasPrefix(e, "COMPAT_CACHEMISS_CHILD=") {
						continue
					}
					env = append(env, e)
				}
				env = append(env, "COMPAT_CACHEMISS_CHILD="+kind, "GOMODCACHE="+dir)
				if g.set {
					env = append(env, "MANGOSIM_GATE="+g.val)
				}
				ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
				defer cancel()
				cmd := exec.CommandContext(ctx, exe, "-test.run", "^TestCacheMissChild$",
					"-test.count=1", "-test.v", "-test.timeout=2m")
				cmd.Env = env
				out, err := cmd.CombinedOutput()
				if ctx.Err() != nil {
					t.Fatalf("the probe did not finish within 3m (killed):\n%s", out)
				}
				wantFail := g.set && g.val == "1"
				var wantMsg, wantMark string
				switch {
				case kind == "xsys" && wantFail:
					wantMsg = cacheMissXSysFail
				case kind == "xsys":
					wantMsg = cacheMissXSysSkip
				case wantFail:
					wantMsg = cacheMissInfoFail
				default:
					wantMsg = cacheMissInfoSkip
				}
				if wantFail {
					wantMark = "--- FAIL: TestCacheMissChild"
				} else {
					wantMark = "--- SKIP: TestCacheMissChild"
				}
				if wantFail {
					ee, ok := err.(*exec.ExitError)
					if !ok || ee.ExitCode() != 1 {
						t.Fatalf("%s/%s: err = %v, want exit 1 (MANGOSIM_GATE=%q):\n%s", kind, g.name, err, g.val, out)
					}
				} else if err != nil {
					t.Fatalf("%s/%s: exit %v, want 0 (MANGOSIM_GATE=%q):\n%s", kind, g.name, err, g.val, out)
				}
				if !strings.Contains(string(out), wantMark) {
					t.Fatalf("%s/%s: no %q line (MANGOSIM_GATE=%q):\n%s", kind, g.name, wantMark, g.val, out)
				}
				var msg string
				n := 0
				for _, l := range strings.Split(string(out), "\n") {
					if !strings.Contains(l, "module cache") {
						continue
					}
					n++
					if i := strings.Index(l, ": "); i >= 0 {
						l = l[i+2:]
					}
					msg = l
				}
				if n != 1 {
					t.Fatalf("%s/%s: %d lines name the module cache, want exactly 1:\n%s", kind, g.name, n, out)
				}
				if msg != wantMsg {
					t.Fatalf("%s/%s: message = %q, want %q:\n%s", kind, g.name, msg, wantMsg, out)
				}
			})
		}
	}
}
