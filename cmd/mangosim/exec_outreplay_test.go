package main

// Regression tests from the 2026-11-03 bug hunt of mangosim exec's output and
// replay (BH3, BH4, BH10, BH11). Each failed at origin/main 98c2d1f.

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.escoza.com/mangosim/host"
)

const (
	outreplayDir  = "testdata/exec/outreplay"
	outreplay2Dir = "testdata/exec/outreplay2"
)

// execMainIn runs mangosim exec in dir like runExec, but returns stderr too
// and reads no report.
func execMainIn(t *testing.T, dir, wasm string, env map[string]string, args ...string) (rc int, stdout, stderr string) {
	t.Helper()
	t.Chdir(filepath.Join(testWd, dir))
	var so, se bytes.Buffer
	rc = execMain(append([]string{wasm, "-test.paniconexit0", "-test.timeout=10m0s"}, args...), func(k string) string { return env[k] }, &so, &se)
	return rc, so.String(), se.String()
}

// BH4: with MANGOSIM_OUT set (go test -exec 'mangosim exec' ./... with one
// MANGOSIM_OUT for every package), each package writes under
// <MANGOSIM_OUT>/<package>, so a second package's same-named test and its
// report.json do not overwrite the first package's.
func TestExecOutPerPackage(t *testing.T) {
	out := t.TempDir()
	w1 := buildTestWasm(t, outreplayDir)
	w2 := buildTestWasm(t, outreplay2Dir)
	_, _, rep1 := runExec(t, outreplayDir, w1, map[string]string{"MANGOSIM_SEEDS": "1:1", "MANGOSIM_OUT": out}, "-test.run=^TestSkip$")
	if len(rep1.Tests) != 1 || rep1.Tests[0].Seeds[0].Trace == "" {
		t.Fatalf("setup: package 1 report %+v", rep1.Tests)
	}
	tr := rep1.Tests[0].Seeds[0].Trace
	_, _, rep2 := runExec(t, outreplay2Dir, w2, map[string]string{"MANGOSIM_SEEDS": "1:1", "MANGOSIM_OUT": out}, "-test.run=^TestSkip$")
	if len(rep2.Tests) != 1 || rep2.Tests[0].Seeds[0].Trace == "" {
		t.Fatalf("setup: package 2 report %+v", rep2.Tests)
	}
	if rep2.Tests[0].Seeds[0].Trace == tr {
		t.Errorf("both packages wrote their TestSkip seed 1 trace to %s", tr)
	}
	raw, err := os.ReadFile(tr)
	if err != nil {
		t.Fatal(err)
	}
	h, _, err := host.ReadTraceFile(raw, host.TraceForView)
	if err != nil {
		t.Fatal(err)
	}
	if h.Exec["dir"] != rep1.Dir {
		t.Errorf("package 1's trace %s now belongs to %s (want %s): the second package overwrote it", tr, h.Exec["dir"], rep1.Dir)
	}
	for _, c := range []struct{ trace, pkg string }{{tr, rep1.Package}, {rep2.Tests[0].Seeds[0].Trace, rep2.Package}} {
		// The report sits two levels above the trace (<out>/<test>/<seed>/trace.txt).
		b, err := os.ReadFile(filepath.Join(filepath.Dir(c.trace), "..", "..", "report.json"))
		if err != nil {
			t.Fatal(err)
		}
		var rep execReport
		if err := json.Unmarshal(b, &rep); err != nil {
			t.Fatal(err)
		}
		if rep.Package != c.pkg {
			t.Errorf("the report.json next to %s is %s's, want %s's", c.trace, rep.Package, c.pkg)
		}
	}
	if want := filepath.Join(out, filepath.FromSlash(rep1.Package)); !strings.HasPrefix(tr, want+string(filepath.Separator)) {
		t.Errorf("trace %s is not under <MANGOSIM_OUT>/<package> = %s", tr, want)
	}
}

// BH11: a relative MANGOSIM_OUT would resolve against the package directory
// (go test runs mangosim exec there, with PWD set to it), not where the user
// ran go test, and the snapshot of the package directory would then copy
// the run's own output, so replays are refused. mangosim exec refuses it, and
// any MANGOSIM_OUT inside the copied package directory, before running.
func TestExecOutInsidePackageRejected(t *testing.T) {
	wasm := buildTestWasm(t, outreplayDir)
	pkgDir := filepath.Join(testWd, outreplayDir)
	for _, c := range []struct{ name, out, want string }{
		{"relative", "bh-out", "relative"},
		{"dot", ".", "relative"},
		// The run mounts the module root (outreplay is a package of the
		// checkout's module), so the refusal names the module root; the
		// package directory is inside it, and both wordings are true.
		{"inside", filepath.Join(pkgDir, "bh-out"), "inside the module root"},
		{"is the package dir", pkgDir, "inside the module root"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Cleanup(func() { os.RemoveAll(filepath.Join(pkgDir, "bh-out")) })
			rc, so, se := execMainIn(t, outreplayDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:1", "MANGOSIM_OUT": c.out}, "-test.run=^TestSkip$")
			if rc != 2 || !strings.Contains(se, c.want) {
				t.Errorf("MANGOSIM_OUT=%s: exit %d, want 2 with %q in stderr\nstdout: %s\nstderr: %s", c.out, rc, c.want, so, se)
			}
			if _, err := os.Stat(filepath.Join(pkgDir, "bh-out")); err == nil {
				t.Errorf("MANGOSIM_OUT=%s: mangosim exec created %s/bh-out", c.out, outreplayDir)
			}
		})
	}
	// Under a directory the snapshot skips (mangosim-out), it is accepted and
	// the run's own trace replays.
	t.Run("under mangosim-out", func(t *testing.T) {
		out := filepath.Join(pkgDir, "mangosim-out", "bh")
		// Its own bh, then the empty parents up to the package's mangosim-out; a sibling there stays.
		t.Cleanup(func() {
			if err := removeOwnDir(out, filepath.Join(pkgDir, "mangosim-out")); err != nil {
				t.Errorf("removing %s: %v", out, err)
			}
		})
		rc, so, rep := runExec(t, outreplayDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:1", "MANGOSIM_OUT": out}, "-test.run=^TestSkip$")
		if rc != 3 || len(rep.Tests) != 1 || rep.Tests[0].Seeds[0].Trace == "" {
			t.Fatalf("exit %d (want 3, TestSkip is inconclusive), report %+v\n%s", rc, rep.Tests, so)
		}
		var ro, re bytes.Buffer
		if got := replayCmd([]string{rep.Tests[0].Seeds[0].Trace}, &ro, &re); got == 2 {
			t.Errorf("replay of the run's own trace refused (exit 2):\n%s%s", ro.String(), re.String())
		}
	})
}

// coinSeeds is a seed range of TestCoin whose lowest seed passes and a later
// one fails (checked by TestExecPrintsFailingSeed, so a change in the
// guest's random stream shows up as a failed precondition, not a skip).
const coinSeeds = "1:8"

// BH10: mangosim exec printed only the lowest seed's output for each test, so
// when that seed passed and a later one failed, go test -json (test2json)
// saw "--- PASS: TestCoin" while the package failed. It prints the first
// failing seed's output instead.
func TestExecPrintsFailingSeed(t *testing.T) {
	wasm := buildTestWasm(t, outreplayDir)
	rc, so, rep := runExec(t, outreplayDir, wasm, map[string]string{"MANGOSIM_SEEDS": coinSeeds}, "-test.run=^TestCoin$", "-test.v=test2json")
	if len(rep.Tests) != 1 {
		t.Fatalf("setup: %+v", rep.Tests)
	}
	tt := rep.Tests[0]
	if tt.Rollup != rollFlaky || len(tt.Seeds) == 0 || tt.Seeds[0].Class != clsPass || rc != 1 {
		t.Fatalf("precondition: want seed %s's lowest seed to pass and a later one to fail (flaky, exit 1); got %s, seeds %+v, exit %d", coinSeeds, tt.Rollup, tt.Seeds, rc)
	}
	if !strings.Contains(so, execVerdictMarker+"--- FAIL: TestCoin") {
		t.Errorf("exit %d (package FAIL), but the test2json stream has no --- FAIL for TestCoin:\n%s", rc, so)
	}
	if strings.Contains(so, "--- PASS: TestCoin") {
		t.Errorf("the test2json stream has a --- PASS for TestCoin, which failed:\n%s", so)
	}
}

// BH3: mangosim replay of a t.Skip (inconclusive) trace exited 1, "the failure
// reproduced", though nothing failed. It exits 3; a failing trace still
// exits 1.
func TestExecReplayInconclusiveExit(t *testing.T) {
	wasm := buildTestWasm(t, outreplayDir)
	rc, out, rep := runExec(t, outreplayDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:1"}, "-test.run=^TestSkip$")
	if rc != 3 || len(rep.Tests) != 1 || rep.Tests[0].Seeds[0].Trace == "" {
		t.Fatalf("setup: exit %d, report %+v\n%s", rc, rep.Tests, out)
	}
	var so, se bytes.Buffer
	got := replayCmd([]string{rep.Tests[0].Seeds[0].Trace}, &so, &se)
	if got != 3 || !strings.Contains(so.String(), "inconclusive reproduced (not a failure)") {
		t.Errorf("replay of an inconclusive (t.Skip) trace: exit %d, want 3 with \"inconclusive reproduced (not a failure)\"\n%s%s", got, so.String(), se.String())
	}

	// A failing seed's trace still reproduces as a failure (exit 1).
	rc, out, rep = runExec(t, outreplayDir, wasm, map[string]string{"MANGOSIM_SEEDS": coinSeeds}, "-test.run=^TestCoin$")
	if rc != 1 || len(rep.Tests) != 1 {
		t.Fatalf("setup: exit %d, report %+v\n%s", rc, rep.Tests, out)
	}
	var fail *execRecord
	for i := range rep.Tests[0].Seeds {
		if s := &rep.Tests[0].Seeds[i]; s.Class == clsFail {
			fail = s
			break
		}
	}
	if fail == nil {
		t.Fatalf("setup: no failing TestCoin seed in %s", coinSeeds)
	}
	so.Reset()
	se.Reset()
	if got := replayCmd([]string{fail.Trace}, &so, &se); got != 1 {
		t.Errorf("replay of a failing trace: exit %d, want 1\n%s%s", got, so.String(), se.String())
	}
}
