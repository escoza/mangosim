package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestExecStrippedEqualsUnstripped (PR 1 row 6): exec on one package's test
// binary linked as go test -exec links it (-s -w: no name section) and as
// go test -c does gives the same stdout and the same trace body (its sha256)
// seed by seed, every run of both on the Fast path. Stdout is compared with
// each run's MANGOSIM_OUT masked: the two runs write to different places.
func TestExecStrippedEqualsUnstripped(t *testing.T) {
	if testing.Short() {
		t.Skip("builds two test binaries")
	}
	plain := buildTestWasm(t, outreplayDir, "-trimpath")
	stripped := buildTestWasm(t, outreplayDir, "-trimpath", "-ldflags=-s -w")
	var outs [2]string
	var reps [2]*execReport
	slow0 := execSlowConfigs.Load()
	for i, w := range []string{plain, stripped} {
		b, err := os.ReadFile(w)
		if err != nil {
			t.Fatal(err)
		}
		if hasNameSection(t, b) != (i == 0) {
			t.Fatalf("binary %d: name section %v, want %v", i, hasNameSection(t, b), i == 0)
		}
		// Each run writes under its own MANGOSIM_OUT, which stdout names (the
		// replay and report lines): compare stdout with it masked. Cleaned,
		// as execOutDir cleans it before stdout names it: a t.TempDir() under
		// a TMPDIR with a ".." keeps that spelling, which the lines lack.
		out := filepath.Clean(t.TempDir())
		_, so, rep := runExec(t, outreplayDir, w, map[string]string{"MANGOSIM_SEEDS": "1:8", "MANGOSIM_OUT": out})
		outs[i], reps[i] = strings.ReplaceAll(so, out, "$MANGOSIM_OUT"), rep
	}
	if outs[0] != outs[1] || outs[0] == "" {
		t.Fatalf("stdout differs:\n-- go test -c --\n%s\n-- -s -w --\n%s", outs[0], outs[1])
	}
	if n := execSlowConfigs.Load() - slow0; n != 0 {
		t.Fatalf("%d runs took the non-Fast path", n)
	}
	if len(reps[0].Tests) != len(reps[1].Tests) {
		t.Fatalf("%d tests against %d", len(reps[0].Tests), len(reps[1].Tests))
	}
	n := 0
	for ti, tc := range reps[0].Tests {
		other := reps[1].Tests[ti]
		if tc.Name != other.Name || len(tc.Seeds) != len(other.Seeds) {
			t.Fatalf("test %d: %s with %d seeds against %s with %d", ti, tc.Name, len(tc.Seeds), other.Name, len(other.Seeds))
		}
		for si := range tc.Seeds {
			a, b := tc.Seeds[si].TraceSHA256, other.Seeds[si].TraceSHA256
			if a != b || a == "" {
				t.Fatalf("%s seed %d: trace body sha256 %q against %q", tc.Name, tc.Seeds[si].Seed, a, b)
			}
			n++
		}
	}
	if n == 0 {
		t.Fatal("no trace compared")
	}
	t.Logf("%d traces equal; stdout %d bytes equal", n, len(outs[0]))
}
