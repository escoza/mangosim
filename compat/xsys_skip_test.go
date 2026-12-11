package compat_test

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// xsysOnceTests are the tests of the guests xsys_stub_test.go builds through
// xsysGuestBuild (xsysStubBuild, xsysPathBuild).
var xsysOnceTests = []string{
	"TestXsysStubsUnderHost", "TestXsysStubsStrict", "TestXsysEmulatedGuestPaths", "TestXsysEmulatedFork",
}

// TestXsysGuestsSkipBeforeOnce: with no golang.org/x/sys in the module cache
// every test that needs a built x/sys guest skips, whatever order they run
// in. A builder's skip checks must run before its Once: a t.Skip inside the
// body marks the Once done with no guest built, so the first test skips and
// each later one fails with "the guest did not build". The probe is this
// test binary run again, with GOMODCACHE pointing nowhere and -test.shuffle
// on, over xsysOnceTests.
//
// Invariant: each of those tests skips at the module-cache check, so the
// probe exits 0 with one skip per test and nothing that passed or failed.
func TestXsysGuestsSkipBeforeOnce(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "-test.run", "^("+strings.Join(xsysOnceTests, "|")+")$",
		"-test.shuffle=on", "-test.count=1", "-test.v", "-test.timeout=2m")
	// GOMODCACHE and MANGOSIM_GATE come last, so they win over the parent's:
	// the child must skip at the cache check even under a gate, which fails
	// (cacheMiss) instead of skipping; an empty MANGOSIM_GATE is not "1".
	cmd.Env = append(os.Environ(), "GOMODCACHE=/nonexistent", "MANGOSIM_GATE=")
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("the probe did not finish within 3m (killed):\n%s", out)
	}
	if err != nil {
		t.Errorf("the probe failed (%v); every xsys test must skip:\n%s", err, out)
	}
	skips := map[string]int{}
	atCheck := 0
	for _, l := range strings.Split(string(out), "\n") {
		ran := strings.HasPrefix(l, "--- PASS") || strings.HasPrefix(l, "--- FAIL") || strings.HasPrefix(l, "panic:") || l == "FAIL"
		if ran {
			t.Errorf("probe line %q: a test passed, failed or panicked instead of skipping", l)
		}
		if f := strings.Fields(l); len(f) == 4 && f[0] == "---" && f[1] == "SKIP:" {
			skips[f[2]]++
		}
		if strings.Contains(l, "module cache") {
			atCheck++
		}
	}
	for _, name := range xsysOnceTests {
		if skips[name] != 1 {
			t.Errorf("%s skipped %d times in the probe, want once:\n%s", name, skips[name], out)
		}
	}
	if atCheck != len(xsysOnceTests) {
		t.Errorf("%d probe lines name the module cache, want %d (one per test: each skipped at the module-cache check):\n%s",
			atCheck, len(xsysOnceTests), out)
	}
}
