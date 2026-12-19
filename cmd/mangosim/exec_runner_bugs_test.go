package main

// The G3a bug hunt in execMain: runner error
// paths and exit codes, each through execMain with a real test binary.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.escoza.com/mangosim/host"
)

// TestExecVirtualLimitTimeout: a test still running when virtual time
// reaches MANGOSIM_VIRTUAL_LIMIT is a timeout, at every seed. (TestPass sleeps
// 1s of virtual time.)
func TestExecVirtualLimitTimeout(t *testing.T) {
	wasm := buildTestWasm(t, classifyDir)
	rc, out, rep := runExec(t, classifyDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:2", "MANGOSIM_VIRTUAL_LIMIT": "500ms"}, "-test.run=^TestPass$")
	if rc != 1 || len(rep.Tests) != 1 {
		t.Fatalf("exit %d, %d tests, want exit 1 and one test\n%s", rc, len(rep.Tests), out)
	}
	tt := rep.Tests[0]
	if tt.Rollup != rollTimeout {
		t.Errorf("rollup %s (%s), want %s", tt.Rollup, tt.Reason, rollTimeout)
	}
	for _, s := range tt.Seeds {
		if s.Class != clsTimeout || !strings.Contains(s.Reason, "MANGOSIM_VIRTUAL_LIMIT") {
			t.Errorf("seed %d: class %s (%s), want %s at MANGOSIM_VIRTUAL_LIMIT", s.Seed, s.Class, s.Reason, clsTimeout)
		}
	}
}

// TestExecVirtualLimitFlakyOK: a test that passes at some seeds and reaches
// MANGOSIM_VIRTUAL_LIMIT at others is a timeout, which MANGOSIM_FLAKY_OK does not
// excuse (exit 1). As a fail it rolled up as flaky, and exited 0.
func TestExecVirtualLimitFlakyOK(t *testing.T) {
	wasm := buildTestWasm(t, vlimitDir)
	// 32 seeds: the fixture sleeps past the limit at about half of them
	// (math/rand, seeded from the seed), so all landing on one side is a
	// 2^-31 chance. The classification is asserted per seed (a pass or a
	// timeout, never a fail), and the roll-up from those.
	rc, out, rep := runExec(t, vlimitDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:32", "MANGOSIM_VIRTUAL_LIMIT": "1m", "MANGOSIM_FLAKY_OK": "1"})
	if len(rep.Tests) != 1 || len(rep.Tests[0].Seeds) != 32 {
		t.Fatalf("exit %d, %d tests, want one with 32 seeds\n%s", rc, len(rep.Tests), out)
	}
	n := map[string]int{}
	for _, s := range rep.Tests[0].Seeds {
		n[s.Class]++
		if s.Class != clsPass && s.Class != clsTimeout {
			t.Errorf("seed %d: class %s (%s), want pass or timeout", s.Seed, s.Class, s.Reason)
		}
	}
	if n[clsPass] == 0 || n[clsTimeout] == 0 {
		t.Fatalf("seed classes %v, want both pass and timeout (the fixture's random split)", n)
	}
	if rc != 1 || rep.Tests[0].Rollup != rollTimeout {
		t.Errorf("exit %d, rollup %s, want 1 and %s (MANGOSIM_FLAKY_OK excuses flaky only)\n%s", rc, rep.Tests[0].Rollup, rollTimeout, out)
	}
}

// TestExecVirtualLimitAfterFail: a test that printed --- FAIL has finished,
// so a binary that then outlives MANGOSIM_VIRTUAL_LIMIT (falseclean's TestMain
// sleeps 1s of virtual time after m.Run) is still a fail: it is not a
// timeout (exec-runner.md: "with the test still running"), which would drop
// the seed from Failing, skip the faults-off control and refuse
// mangosim shrink.
func TestExecVirtualLimitAfterFail(t *testing.T) {
	wasm := buildStdWasm(t, falseCleanDir, "syscall")
	rc, out, rep := runExec(t, falseCleanDir, wasm, map[string]string{"MANGOSIM_WHOLE": "1", "MANGOSIM_SEEDS": "1:1", "MANGOSIM_VIRTUAL_LIMIT": "500ms"}, "-test.run=^TestLookupFail$")
	if rc != 1 || len(rep.Tests) != 1 {
		t.Fatalf("exit %d, %d tests, want exit 1 and one test\n%s", rc, len(rep.Tests), out)
	}
	tt := rep.Tests[0]
	if tt.Rollup != rollStableFail || len(tt.Failing) != 1 || tt.Failing[0] != 1 || tt.Seeds[0].Class != clsFail {
		t.Errorf("rollup %s failing %v class %s (%s), want %s failing [1] class %s", tt.Rollup, tt.Failing, tt.Seeds[0].Class, tt.Seeds[0].Reason, rollStableFail, clsFail)
	}
}

// TestClassifyStopMatrix: classify on synthetic traces of a run that
// reached the virtual limit ("sim stop", then the host's own exit 137),
// by the test's verdict. Only a test still running is a timeout.
func TestClassifyStopMatrix(t *testing.T) {
	tr := func(stop bool, lines ...string) *host.Result {
		var b strings.Builder
		for _, l := range lines {
			b.WriteString("0.000000000 n0.0      " + l + "\n")
		}
		if stop {
			b.WriteString("0.000000000 sim      stop\n")
			b.WriteString("0.000000000 n0.0      exit 137\n")
		}
		return &host.Result{Trace: []byte(b.String())}
	}
	for _, c := range []struct {
		name  string
		r     *host.Result
		class string
	}{
		{"no verdict", tr(true, "| === RUN   TestX"), clsTimeout},
		{"PASS then linger", tr(true, "| === RUN   TestX", "| --- PASS: TestX (0.00s)"), clsTimeout},
		{"FAIL then linger", tr(true, "| === RUN   TestX", "| --- FAIL: TestX (0.00s)"), clsFail},
		{"FAIL, no stop, no exit", tr(false, "| === RUN   TestX", "| --- FAIL: TestX (0.00s)"), clsInconclusive},
		{"no verdict, no stop, no exit", tr(false, "| === RUN   TestX"), clsInconclusive},
	} {
		if o := classify(withErrMarks, "TestX", c.r, nil, "10m", "0s"); o.Class != c.class {
			t.Errorf("%s: class %s (%s), want %s", c.name, o.Class, o.Reason, c.class)
		}
	}
}

const vlimitDir = "testdata/exec/vlimit"

// TestExecUserListNoExit: a -test.list run whose guest never exits (here
// falseclean's TestMain sleeps 1s of virtual time after m.Run, past a 500ms
// MANGOSIM_VIRTUAL_LIMIT) is a runner error, exit 2.
func TestExecUserListNoExit(t *testing.T) {
	wasm := buildStdWasm(t, falseCleanDir, "syscall")
	rc, out, _ := runExec(t, falseCleanDir, wasm, map[string]string{"MANGOSIM_VIRTUAL_LIMIT": "500ms"}, "-test.list=.")
	if rc != 2 {
		t.Fatalf("-test.list with a guest that did not exit: exit %d, want 2\n%s", rc, out)
	}
	// The same listing within the limit still exits 0 with the list.
	rc, out, _ = runExec(t, falseCleanDir, wasm, map[string]string{}, "-test.list=.")
	if rc != 0 || !strings.Contains(out, "TestLookupFail\n") {
		t.Fatalf("-test.list: exit %d, want 0 and TestLookupFail listed\n%s", rc, out)
	}
}

// TestExecSeedsStrict: MANGOSIM_SEEDS is a:b and nothing else. fmt.Sscanf
// stops at the first non-digit, so "1:1e3" ran seed 1 only, silently; a range
// that ends at the largest uint64 wrapped the seed loop and panicked.
func TestExecSeedsStrict(t *testing.T) {
	for _, s := range []string{"1:1e3", "1:5x", "1:5 ", "1:5:9", " 1:5", "1:", ":5", "5:1", "-1:5",
		"1:18446744073709551615", "0:18446744073709551614", "1:18446744073709551616",
		fmt.Sprintf("0:%d", uint64(execMaxSeeds)), fmt.Sprintf("5:%d", uint64(execMaxSeeds)+5)} {
		if _, err := execOptions(func(k string) string {
			if k == "MANGOSIM_SEEDS" {
				return s
			}
			return ""
		}); err == nil {
			t.Errorf("MANGOSIM_SEEDS=%q accepted, want an error", s)
		}
	}
	for s, want := range map[string][2]uint64{"1:5": {1, 5}, "7:7": {7, 7}, "0:0": {0, 0}, "100:2000": {100, 2000},
		// the cap is on the count: execMaxSeeds seeds are allowed, one more is not
		fmt.Sprintf("0:%d", uint64(execMaxSeeds)-1):                            {0, uint64(execMaxSeeds) - 1},
		"18446744073709551615:18446744073709551615":                            {math.MaxUint64, math.MaxUint64},
		fmt.Sprintf("%d:%d", uint64(math.MaxUint64)-1, uint64(math.MaxUint64)): {math.MaxUint64 - 1, math.MaxUint64}} {
		o, err := execOptions(func(k string) string {
			if k == "MANGOSIM_SEEDS" {
				return s
			}
			return ""
		})
		if err != nil || o.lo != want[0] || o.hi != want[1] {
			t.Errorf("MANGOSIM_SEEDS=%q: %v, want %v", s, err, want)
		}
	}
	// Through the runner: refused before any run, so no report.
	wasm := buildTestWasm(t, classifyDir)
	rc, out, rep := runExec(t, classifyDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:2junk"}, "-test.run=^TestPass$")
	if rc != 2 || len(rep.Tests) != 0 {
		t.Fatalf("MANGOSIM_SEEDS=1:2junk: exit %d, %d tests, want exit 2 and no run\n%s", rc, len(rep.Tests), out)
	}
}

// TestExecSeedsMaxUint64: a range that ends at the largest uint64 runs
// exactly its seeds. The seed loop (s <= hi; s++) wrapped to 0 and the run
// panicked with an index out of range. Through the real execMain.
func TestExecSeedsMaxUint64(t *testing.T) {
	wasm := buildTestWasm(t, classifyDir)
	const max = "18446744073709551615"
	for _, c := range []struct {
		seeds string
		want  []uint64
	}{
		{max + ":" + max, []uint64{math.MaxUint64}},
		{"18446744073709551614:" + max, []uint64{math.MaxUint64 - 1, math.MaxUint64}},
	} {
		rc, out, rep := runExec(t, classifyDir, wasm, map[string]string{"MANGOSIM_SEEDS": c.seeds}, "-test.run=^TestPass$")
		if rc != 0 || len(rep.Tests) != 1 || len(rep.Tests[0].Seeds) != len(c.want) {
			t.Fatalf("MANGOSIM_SEEDS=%s: exit %d, want 0 and %d seeds\n%s", c.seeds, rc, len(c.want), out)
		}
		for i, s := range rep.Tests[0].Seeds {
			if s.Seed != c.want[i] || s.Class != clsPass {
				t.Errorf("MANGOSIM_SEEDS=%s: seed[%d] = %d (%s), want %d pass", c.seeds, i, s.Seed, s.Class, c.want[i])
			}
		}
	}
}

// TestExecWasmCopyRepaired: the test binary copy that replay commands point
// at is rewritten when the file at its path is not the binary (a run killed
// or out of space while writing it left it truncated), so the replay of a
// failing seed reproduces instead of being refused for ever.
func TestExecWasmCopyRepaired(t *testing.T) {
	wasm := buildTestWasm(t, classifyDir)
	b, err := os.ReadFile(wasm)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(b)
	out := t.TempDir()
	pkgOut := execPkgOut(t, out, classifyDir)
	copyPath := filepath.Join(pkgOut, "test-"+hex.EncodeToString(sum[:])[:12]+".wasm")
	if err := os.MkdirAll(pkgOut, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(copyPath, b[:len(b)/2], 0o644); err != nil {
		t.Fatal(err)
	}
	// held shares the truncated file's inode: a copy rewritten in place
	// changes held too, one replaced by rename (R22: never a partial
	// binary at the path) leaves it as it was.
	held := filepath.Join(t.TempDir(), "held")
	if err := os.Link(copyPath, held); err != nil {
		t.Fatal(err)
	}
	rc, so, rep := runExec(t, classifyDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:1", "MANGOSIM_OUT": out}, "-test.run=^TestFail$")
	if rc != 1 || len(rep.Tests) != 1 || len(rep.Tests[0].Seeds) != 1 || rep.Tests[0].Seeds[0].Trace == "" {
		t.Fatalf("exit %d, want 1 and one failing seed with a trace\n%s", rc, so)
	}
	if got, _ := os.ReadFile(copyPath); !bytes.Equal(got, b) {
		t.Errorf("%s: %d bytes, want the %d-byte test binary", copyPath, len(got), len(b))
	}
	if got, _ := os.ReadFile(held); len(got) != len(b)/2 {
		t.Errorf("the truncated copy was rewritten in place (%d bytes, was %d): not an atomic replacement", len(got), len(b)/2)
	}
	if left, _ := filepath.Glob(copyPath + ".tmp*"); len(left) != 0 {
		t.Errorf("temporary files left behind: %v", left)
	}
	var ro, re bytes.Buffer
	if rc, _ := replayFile(rep.Tests[0].Seeds[0].Trace, "", "", &ro, &re); rc != 1 {
		t.Errorf("replay: exit %d, want 1 (reproduced)\n%s%s", rc, ro.String(), re.String())
	}
}

// TestExecRefusalLeavesNoOutput: a run refused on its options or the binary
// (R22: validate before any side effect), and a -test.list run, write
// nothing: no report directory, no test binary copy.
func TestExecRefusalLeavesNoOutput(t *testing.T) {
	wasm := buildTestWasm(t, classifyDir)
	for _, c := range []struct {
		name string
		env  map[string]string
		args []string
		want int
	}{
		{"sched without the set", map[string]string{"MANGOSIM_SCHED": "fifo"}, nil, 2},
		{"top-level | with /", map[string]string{}, []string{"-test.run=TestA|TestB/x"}, 2},
		{"-test.list", map[string]string{}, []string{"-test.list=."}, 0},
	} {
		out := t.TempDir()
		c.env["MANGOSIM_OUT"] = out
		rc, so, _ := runExec(t, classifyDir, wasm, c.env, c.args...)
		if rc != c.want {
			t.Errorf("%s: exit %d, want %d\n%s", c.name, rc, c.want, so)
		}
		if ents, _ := os.ReadDir(out); len(ents) != 0 {
			t.Errorf("%s: MANGOSIM_OUT has %d entries, want none", c.name, len(ents))
		}
	}
}

// TestExecReportWriteFailure: a report that cannot be written is a runner
// error (exit 2), not a clean exit with the error on stderr only.
// It holds for both report files and for both ways out of a run: after the
// tests ran, and for a package that imports an unsupported client (no test
// runs).
func TestExecReportWriteFailure(t *testing.T) {
	wasm := buildTestWasm(t, classifyDir)
	// The same binary with a docker import marker: packageUnsupported
	// decides on the bytes, before anything runs.
	b, err := os.ReadFile(wasm)
	if err != nil {
		t.Fatal(err)
	}
	// The marker rides in a trailing custom section (id 0, size, name "m"),
	// so the file stays a valid module.
	const marker = "github.com/ory/dockertest"
	dockerWasm := filepath.Join(t.TempDir(), "docker.test.wasm")
	b = append(b, append([]byte{0, byte(2 + len(marker)), 1, 'm'}, marker...)...)
	if err := os.WriteFile(dockerWasm, b, 0o644); err != nil {
		t.Fatal(err)
	}
	// Control: with a writable report the unsupported package is what the
	// cases below rely on.
	if rc, so, rep := runExec(t, classifyDir, dockerWasm, map[string]string{"MANGOSIM_SEEDS": "1:1"}, "-test.run=^TestPass$"); rc != 3 || !strings.Contains(rep.Unsupported, "docker") {
		t.Fatalf("control: exit %d, unsupported %q, want exit 3 and docker\n%s", rc, rep.Unsupported, so)
	}
	for _, c := range []struct{ name, wasm, blocked string }{
		{"run, report.json", wasm, "report.json"},
		{"run, report.md", wasm, "report.md"},
		{"unsupported package, report.json", dockerWasm, "report.json"},
		{"unsupported package, report.md", dockerWasm, "report.md"},
	} {
		out := t.TempDir()
		// A directory where the file goes.
		if err := os.MkdirAll(filepath.Join(execPkgOut(t, out, classifyDir), c.blocked), 0o755); err != nil {
			t.Fatal(err)
		}
		rc, so, _ := runExec(t, classifyDir, c.wasm, map[string]string{"MANGOSIM_SEEDS": "1:1", "MANGOSIM_OUT": out}, "-test.run=^TestPass$")
		if rc != 2 {
			t.Errorf("%s not writable: exit %d, want 2\n%s", c.name, rc, so)
		}
		if strings.Contains(so, "\nPASS\n") || strings.Contains(so, "\nFAIL\n") {
			t.Errorf("%s: printed a verdict with no report\n%s", c.name, so)
		}
	}
}
