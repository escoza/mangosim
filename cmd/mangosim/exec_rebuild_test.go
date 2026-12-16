package main

// The rebuild of a recorded exec run's test binary (exec_rebuild.go): a
// replay, shrink -exec or report whose trace's binary no candidate has builds
// it again and takes the bytes only when their sha256 is the trace's
// guest_sha256. The tests record real runs the way a user does (go test
// -exec "<mangosim> exec" under eval "$(mangosim env)" — the build whose
// bytes a recording's guest_sha256 names: go test omits the test main's
// debug info from the binary it hands its -exec tool and keeps it for
// go test -c, so a `go test -c` fixture would record a hash no rebuild can
// reproduce), remove everything a replay could fall back to (the binary, the
// out directory and its copy), copy the fixture to another path, and replay
// from the copy.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/internal/goenv"
	"go.escoza.com/mangosim/stdoverlay"
	"go.escoza.com/mangosim/viewer"
)

var (
	rebuildBinOnce sync.Once
	rebuildBinDir  string
	rebuildBinErr  error
)

// rebuildBin is the mangosim command as a real binary, built once for the
// rebuild tests: their recordings go through the user's flow (go test -exec
// "<mangosim> exec", evalGoTestCmd), and the tool there must be the command,
// not this test binary. TestMain removes the directory.
func rebuildBin(t *testing.T) string {
	t.Helper()
	rebuildBinOnce.Do(func() {
		d, err := os.MkdirTemp("", "mangosim-cli-bin-") // not execRebuildDirPrefix: assertNoRebuildTempDir owns that prefix
		if err != nil {
			rebuildBinErr = err
			return
		}
		rebuildBinDir = d
		c := exec.Command("go", "build", "-o", filepath.Join(d, "mangosim"), ".")
		c.Dir = testWd
		c.Env = append(os.Environ(), "GOFLAGS=") // buildMangosim's rule: no test GOFLAGS in this module's build
		if b, err := c.CombinedOutput(); err != nil {
			rebuildBinErr = fmt.Errorf("go build: %v\n%s", err, b)
		}
	})
	if rebuildBinErr != nil {
		t.Fatalf("build mangosim: %v", rebuildBinErr)
	}
	return filepath.Join(rebuildBinDir, "mangosim")
}

// removeRebuildBin removes the once-built mangosim binary of the rebuild
// tests (TestMain).
func removeRebuildBin() {
	if rebuildBinDir != "" {
		os.RemoveAll(rebuildBinDir)
	}
}

// assertNoRebuildTempDir refuses a test that left a rebuild's temporary
// directory behind (execBuildWasm removes it before returning, on a match
// and on a refusal alike).
func assertNoRebuildTempDir(t *testing.T) {
	t.Helper()
	ents, err := os.ReadDir(os.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), execRebuildDirPrefix) {
			t.Errorf("the rebuild left %s behind", filepath.Join(os.TempDir(), e.Name()))
		}
	}
}

// rebuildRecordEnv evaluates mangosim env in dir (args select the -std sets
// a recording ran with) in-process and returns its output with the KEY=VALUE
// pairs an eval of it exports: the environment in force there, whose
// MANGOSIM_ENV_GOFLAGS is what execBuildWasm reads to take the environment
// as the shell holds it.
func rebuildRecordEnv(t *testing.T, dir string, args ...string) (string, map[string]string) {
	t.Helper()
	rc, out, se := runEnv(t, dir, args...)
	if rc != 0 {
		t.Fatalf("mangosim env in %s: exit %d\n%s", dir, rc, se)
	}
	return out, envVars(t, out)
}

// rebuildRecord records one failing TestPanics run of the checkout dir the
// way a user does (evalGoTestCmd: eval "$(mangosim env)" && go test -count=1
// -exec "<mangosim> exec" -run ^TestPanics$ ., one seed; extra are more go
// test flags, as a -vet=off recording was made with) and returns the trace
// file's path, its header and body, and the out directory it wrote. A test
// removes the out directory, so no candidate of a replay can find the binary
// or the traces.
func rebuildRecord(t *testing.T, dir, bin, envOut string, extra ...string) (trace string, h host.Header, body []byte, out string) {
	t.Helper()
	out = t.TempDir()
	args := append([]string{"-run", `^TestPanics$`}, extra...)
	c := evalGoTestCmd(dir, envOut, bin, []string{"MANGOSIM_OUT=" + out, "MANGOSIM_SEEDS=1:1", "MANGOSIM_J=1"}, args...)
	b, err := c.CombinedOutput()
	if err != nil && !strings.Contains(string(b), "FAIL") { // TestPanics fails; that is the run being recorded
		t.Fatalf("recording in %s: %v\n%s", dir, err, b)
	}
	trace = rebuildTraceFromReport(t, out, dir, b)
	raw, err := os.ReadFile(trace)
	if err != nil {
		t.Fatal(err)
	}
	h, body, err = host.ReadTraceFile(raw, host.TraceForView)
	if err != nil {
		t.Fatal(err)
	}
	return trace, h, body, out
}

// rebuildTraceFromReport is the one trace file of the report a recording
// wrote in out (the recording ran one seed of one test).
func rebuildTraceFromReport(t *testing.T, out, dir string, goTestOut []byte) string {
	t.Helper()
	rb, err := os.ReadFile(filepath.Join(execPkgOut(t, out, dir), "report.json"))
	if err != nil {
		t.Fatalf("no report from the recording in %s: %v\n%s", dir, err, goTestOut)
	}
	var rep execReport
	if err := json.Unmarshal(rb, &rep); err != nil {
		t.Fatal(err)
	}
	trace := ""
	for _, tt := range rep.Tests {
		for _, s := range tt.Seeds {
			trace = s.Trace
		}
	}
	if trace == "" {
		t.Fatalf("no trace in the recording's report:\n%s", goTestOut)
	}
	return trace
}

// recordRebuildFixture copies the pathrepro fixture to checkout <base>/<sub>,
// records one failing TestPanics run there the way a user does, and removes
// everything a replay could fall back to: the out directory (the recorded
// binary's path is in the go command's cache, and the trace is read into
// memory before the copy is removed). It returns the checkout (intact, so a
// test can copy or break it), the trace file and its header and body.
func recordRebuildFixture(t *testing.T, base, sub string) (dir, trace string, h host.Header, body []byte) {
	t.Helper()
	a := copyFixture(t, base, sub)
	bin := rebuildBin(t)
	envOut, _ := rebuildRecordEnv(t, a)
	trace, h, body, out := rebuildRecord(t, a, bin, envOut)
	if err := os.RemoveAll(out); err != nil {
		t.Fatal(err)
	}
	return a, trace, h, body
}

// rebuildEnvForce puts the environment an eval of mangosim env leaves in the
// test process (execBuildWasm's shell-env branch: the way a replay runs in
// that shell).
func rebuildEnvForce(t *testing.T, pairs map[string]string) {
	t.Helper()
	for k, v := range pairs {
		t.Setenv(k, v)
	}
}

// rebuildEnvClear takes a mangosim env out of force (MANGOSIM_ENV_GOFLAGS
// empty: execBuildWasm falls back to what mangosim env computes), so a test
// neither inherits one from the machine nor keeps one an earlier helper set.
func rebuildEnvClear(t *testing.T) {
	t.Helper()
	t.Setenv("GOFLAGS", "")
	t.Setenv(envGoflagsVar, "")
	t.Setenv(envGorootVar, "")
}

// rebuildReplay is one replay of trace from a fresh copy of the fixture at
// <base>/<sub>, run in that copy's directory. It returns the exit code and
// the output, and asserts no rebuild's temporary directory was left behind.
func rebuildReplay(t *testing.T, base, sub, trace string, h host.Header, body []byte, wasmPath string, allowBuild bool) (int, string) {
	t.Helper()
	b := copyFixture(t, base, sub)
	t.Chdir(b)
	var so, se bytes.Buffer
	code := replayExec(trace, h, body, wasmPath, "", execHostWarn, nil, &so, &se, allowBuild)
	return code, so.String() + se.String()
}

// TestReplayRebuildFreshCopy: with the shell's mangosim env in force (the
// way the recording was built), a trace whose binary and out directory are
// gone replays byte-identically from a fresh copy of the checkout at another
// path: the rebuild's binary hashes to the trace's guest_sha256, the note
// says so, and no temporary directory is left behind.
func TestReplayRebuildFreshCopy(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go")
	}
	defer assertNoRebuildTempDir(t)
	base := t.TempDir()
	a, trace, h, body := recordRebuildFixture(t, base, "checkoutA")
	_, pairs := rebuildRecordEnv(t, a) // the env the recording was built with, in force
	rebuildEnvForce(t, pairs)
	if err := os.RemoveAll(a); err != nil {
		t.Fatal(err)
	}
	code, out := rebuildReplay(t, base, "elsewhere/much/longer/freshB", trace, h, body, "", true)
	if code != 1 || !strings.Contains(out, "identical trace") {
		t.Fatalf("replay from a fresh copy = %d, want 1 (reproduced) with an identical trace:\n%s", code, out)
	}
	if !strings.Contains(out, "rebuilt the test binary from ") || !strings.Contains(out, ": its sha256 matches the trace") {
		t.Errorf("replay from a fresh copy does not say the binary was rebuilt:\n%s", out)
	}
	if !strings.Contains(out, execRebuildStart(filepath.Join(base, "elsewhere/much/longer/freshB"))) {
		t.Errorf("the rebuild printed no line before its build:\n%s", out)
	}
}

// TestReplayRebuildFallbackSets: without a mangosim env in force, the rebuild
// builds with what mangosim env computes for the directory (the default -std
// sets, the compat overlay the trace records). The recording here is a real
// one made under that env, so a fresh copy replays byte-identically.
func TestReplayRebuildFallbackSets(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go")
	}
	defer assertNoRebuildTempDir(t)
	base := t.TempDir()
	a, trace, h, body := recordRebuildFixture(t, base, "checkoutA")
	if err := os.RemoveAll(a); err != nil {
		t.Fatal(err)
	}
	rebuildEnvClear(t)
	code, out := rebuildReplay(t, base, "freshB", trace, h, body, "", true)
	if code != 1 || !strings.Contains(out, "identical trace") || !strings.Contains(out, "rebuilt the test binary from ") {
		t.Fatalf("replay from a fresh copy = %d, want 1 (reproduced) with an identical trace and a rebuilt binary:\n%s", code, out)
	}
}

// TestReplayRebuildChangedCode: code changed since the recording, the rebuilt
// binary hashes to other bytes and the replay is refused (exit 2) with the
// trace's hash and the rebuild's, nothing replayed, the refusal still ending
// with the run-that-seed-again command, and no temporary directory left.
func TestReplayRebuildChangedCode(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go")
	}
	defer assertNoRebuildTempDir(t)
	base := t.TempDir()
	a, trace, h, body := recordRebuildFixture(t, base, "checkoutA")
	if err := os.RemoveAll(a); err != nil {
		t.Fatal(err)
	}
	rebuildEnvClear(t)
	b := copyFixture(t, base, "freshB")
	if err := os.WriteFile(filepath.Join(b, "extra_test.go"), []byte("package pathrepro\n\nimport \"testing\"\n\nfunc TestExtraRebuild(t *testing.T) {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(b)
	var so, se bytes.Buffer
	code := replayExec(trace, h, body, "", "", execHostWarn, nil, &so, &se, true)
	out := so.String() + se.String()
	if code != 2 || strings.Contains(out, "identical trace") || strings.Contains(so.String(), "replay:") {
		t.Fatalf("replay of changed code = %d, want 2 with nothing replayed:\n%s", code, out)
	}
	if !strings.Contains(out, "rebuilt from "+b+": sha256 ") {
		t.Errorf("the refusal does not name the rebuild and its sha256:\n%s", out)
	}
	if !strings.Contains(out, h.GuestSHA256) {
		t.Errorf("the refusal does not name the trace's guest_sha256:\n%s", out)
	}
	if !strings.Contains(out, execRebuildMismatch()) {
		t.Errorf("the refusal does not say what a differing rebuild hash means:\n%s", out)
	}
	if !strings.Contains(out, "to run this seed again") {
		t.Errorf("the refusal lost the run-that-seed-again line:\n%s", out)
	}
}

// TestReplayRebuildBuildError: a copy that does not build is refused (exit 2)
// with the build's first error line, not replayed, no temporary directory
// left, and the run-that-seed-again line still last. A build error is not a
// hash mismatch, so the refusal does not say what a differing hash means.
func TestReplayRebuildBuildError(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go")
	}
	defer assertNoRebuildTempDir(t)
	base := t.TempDir()
	a, trace, h, body := recordRebuildFixture(t, base, "checkoutA")
	if err := os.RemoveAll(a); err != nil {
		t.Fatal(err)
	}
	rebuildEnvClear(t)
	b := copyFixture(t, base, "freshB")
	if err := os.WriteFile(filepath.Join(b, "extra_test.go"), []byte("package pathrepro\n\nfunc Broken(\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(b)
	var so, se bytes.Buffer
	code := replayExec(trace, h, body, "", "", execHostWarn, nil, &so, &se, true)
	out := so.String() + se.String()
	if code != 2 || strings.Contains(out, "identical trace") {
		t.Fatalf("replay of a copy that does not build = %d, want 2:\n%s", code, out)
	}
	if !strings.Contains(out, "rebuilt from "+b+": ") || !strings.Contains(out, "extra_test.go") {
		t.Errorf("the refusal does not name the build's error:\n%s", out)
	}
	if strings.Contains(out, execRebuildMismatch()) {
		t.Errorf("a build error is not a hash difference, but the refusal says what one means:\n%s", out)
	}
	if !strings.Contains(out, "to run this seed again") {
		t.Errorf("the refusal lost the run-that-seed-again line:\n%s", out)
	}
}

// TestReplayRebuildSecondDirMatches: the recorded directory is still there
// but its code has moved on, and the replay runs from a fresh copy of the
// recording's checkout — the rebuild tries the recorded directory (whose
// bytes differ), then the fresh copy around the working directory, and takes
// the second: the replay is identical, and the note names it.
func TestReplayRebuildSecondDirMatches(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go")
	}
	defer assertNoRebuildTempDir(t)
	base := t.TempDir()
	a, trace, h, body := recordRebuildFixture(t, base, "checkoutA")
	_, pairs := rebuildRecordEnv(t, a)
	rebuildEnvForce(t, pairs)
	// The recorded directory stays, with code that moved on.
	if err := os.WriteFile(filepath.Join(a, "extra_test.go"), []byte("package pathrepro\n\nimport \"testing\"\n\nfunc TestMovedOn(t *testing.T) {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	b := copyFixture(t, base, "freshB") // the recorded code, as a fresh checkout
	t.Chdir(b)
	var so, se bytes.Buffer
	code := replayExec(trace, h, body, "", "", execHostWarn, nil, &so, &se, true)
	out := so.String() + se.String()
	if code != 1 || !strings.Contains(out, "identical trace") {
		t.Fatalf("replay with the recorded dir changed and a fresh copy as the working directory = %d, want 1:\n%s", code, out)
	}
	if !strings.Contains(out, execRebuildStart(a)) || !strings.Contains(out, execRebuildStart(b)) {
		t.Errorf("the rebuild did not announce both builds it tried:\n%s", out)
	}
	if !strings.Contains(out, execRebuildNote(b)) {
		t.Errorf("the note does not name the directory the matching bytes came from:\n%s", out)
	}
	if strings.Contains(out, "refusing") {
		t.Errorf("a matching second directory still refused:\n%s", out)
	}
}

// TestReplayRebuildEveryDirRefused: every directory the rebuild can try
// holds code that has moved on — the refusal lists each build it tried with
// its sha256, says what a differing hash means, and still ends with the
// run-that-seed-again line.
func TestReplayRebuildEveryDirRefused(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go")
	}
	defer assertNoRebuildTempDir(t)
	base := t.TempDir()
	a, trace, h, body := recordRebuildFixture(t, base, "checkoutA")
	_, pairs := rebuildRecordEnv(t, a)
	rebuildEnvForce(t, pairs)
	movedOn := []byte("package pathrepro\n\nimport \"testing\"\n\nfunc TestMovedOn(t *testing.T) {}\n")
	b := copyFixture(t, base, "freshB") // a fresh checkout, also with the moved-on code
	for _, d := range []string{a, b} {
		if err := os.WriteFile(filepath.Join(d, "extra_test.go"), movedOn, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(b)
	var so, se bytes.Buffer
	code := replayExec(trace, h, body, "", "", execHostWarn, nil, &so, &se, true)
	out := so.String() + se.String()
	if code != 2 || strings.Contains(out, "identical trace") {
		t.Fatalf("replay of a changed recorded dir and a changed fresh copy = %d, want 2:\n%s", code, out)
	}
	if !strings.Contains(out, "rebuilt from "+a+": sha256 ") || !strings.Contains(out, "rebuilt from "+b+": sha256 ") {
		t.Errorf("the refusal does not list every directory the rebuild tried:\n%s", out)
	}
	if !strings.Contains(out, execRebuildMismatch()) {
		t.Errorf("the refusal does not say what a differing rebuild hash means:\n%s", out)
	}
	if !strings.Contains(out, "to run this seed again") {
		t.Errorf("the refusal lost the run-that-seed-again line:\n%s", out)
	}
}

// TestReplayRebuildTwiceInPlace: two replays in a row of the same trace in
// the same fresh copy both rebuild and match — the second build must not
// take the go command's cached test result of the first (a cached result
// skips the -exec tool and leaves no binary to copy).
func TestReplayRebuildTwiceInPlace(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go")
	}
	defer assertNoRebuildTempDir(t)
	base := t.TempDir()
	a, trace, h, body := recordRebuildFixture(t, base, "checkoutA")
	_, pairs := rebuildRecordEnv(t, a)
	rebuildEnvForce(t, pairs)
	if err := os.RemoveAll(a); err != nil {
		t.Fatal(err)
	}
	b := filepath.Join(base, "freshB")
	for i := 1; i <= 2; i++ {
		code, out := rebuildReplay(t, base, "freshB", trace, h, body, "", true)
		if code != 1 || !strings.Contains(out, "identical trace") || !strings.Contains(out, execRebuildNote(b)) {
			t.Fatalf("replay %d of a fresh copy = %d, want 1 with a rebuilt binary:\n%s", i, code, out)
		}
	}
}

// TestReplayRebuildVetOff: the recording was made with -vet=off (a vet
// finding in the checkout), and the rebuild builds with -vet=off too, so the
// replay is identical; with vet on, the same build would fail on code the
// recording itself ran with.
func TestReplayRebuildVetOff(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go")
	}
	defer assertNoRebuildTempDir(t)
	base := t.TempDir()
	a := copyFixture(t, base, "checkoutA")
	if err := os.WriteFile(filepath.Join(a, "vetbad.go"), []byte("package pathrepro\n\nimport \"fmt\"\n\nfunc VetBad() {\n\tfmt.Printf(\"%d\", \"not a number\")\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	bin := rebuildBin(t)
	envOut, pairs := rebuildRecordEnv(t, a)
	rebuildEnvForce(t, pairs)
	trace, h, body, out := rebuildRecord(t, a, bin, envOut, "-vet=off")
	if err := os.RemoveAll(out); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(a); err != nil {
		t.Fatal(err)
	}
	// The fresh copy of the recorded checkout carries the vet-bad file too.
	b := copyFixture(t, base, "freshB")
	if err := os.WriteFile(filepath.Join(b, "vetbad.go"), []byte("package pathrepro\n\nimport \"fmt\"\n\nfunc VetBad() {\n\tfmt.Printf(\"%d\", \"not a number\")\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(b)
	var so, se bytes.Buffer
	code := replayExec(trace, h, body, "", "", execHostWarn, nil, &so, &se, true)
	got := so.String() + se.String()
	if code != 1 || !strings.Contains(got, "identical trace") || !strings.Contains(got, execRebuildNote(filepath.Join(base, "freshB"))) {
		t.Fatalf("replay of a -vet=off recording from a fresh copy = %d, want 1:\n%s", code, got)
	}
}

// TestReplayRebuildWasmFlagAlone: an explicit -wasm is the only candidate
// (the alone rule), so a wrong one is refused and no build is started, even
// though a rebuild from the fresh copy would have matched.
func TestReplayRebuildWasmFlagAlone(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go")
	}
	defer assertNoRebuildTempDir(t)
	base := t.TempDir()
	a, trace, h, body := recordRebuildFixture(t, base, "checkoutA")
	_, pairs := rebuildRecordEnv(t, a)
	rebuildEnvForce(t, pairs)
	if err := os.RemoveAll(a); err != nil {
		t.Fatal(err)
	}
	wrong := filepath.Join(t.TempDir(), "wrong.wasm")
	if err := os.WriteFile(wrong, []byte("not a wasm module"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out := rebuildReplay(t, base, "freshB", trace, h, body, wrong, true)
	if code != 2 || strings.Contains(out, "identical trace") {
		t.Fatalf("replay with a wrong -wasm = %d, want 2:\n%s", code, out)
	}
	if strings.Contains(out, "rebuilt") || strings.Contains(out, "rebuilding") {
		t.Errorf("a rebuild was started although -wasm was given:\n%s", out)
	}
	if !strings.Contains(out, wrong) {
		t.Errorf("the refusal does not name the -wasm file:\n%s", out)
	}
}

// TestReplayRebuildNoBuild: -no-build refuses as before the rebuild existed:
// no build, no rebuilt line, the refusal naming the candidates it tried.
func TestReplayRebuildNoBuild(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go")
	}
	defer assertNoRebuildTempDir(t)
	base := t.TempDir()
	a, trace, h, body := recordRebuildFixture(t, base, "checkoutA")
	_, pairs := rebuildRecordEnv(t, a)
	rebuildEnvForce(t, pairs)
	if err := os.RemoveAll(a); err != nil {
		t.Fatal(err)
	}
	code, out := rebuildReplay(t, base, "freshB", trace, h, body, "", false)
	if code != 2 || strings.Contains(out, "identical trace") {
		t.Fatalf("replay with -no-build = %d, want 2:\n%s", code, out)
	}
	if strings.Contains(out, "rebuilt") || strings.Contains(out, "rebuilding") {
		t.Errorf("-no-build rebuilt the binary anyway:\n%s", out)
	}
	if !strings.Contains(out, "no test binary has the trace's guest_sha256") {
		t.Errorf("the refusal is not the no-binary one:\n%s", out)
	}
}

// TestReplayRebuildSchedSet: a binary recorded with the sched std overlay set
// in force (the header records it, Header.Sched) is rebuilt with the set:
// without it the bytes would differ and the replay would be refused.
func TestReplayRebuildSchedSet(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go")
	}
	defer assertNoRebuildTempDir(t)
	base := t.TempDir()
	a := copyFixture(t, base, "checkoutA")
	bin := rebuildBin(t)
	envOut, _ := rebuildRecordEnv(t, a, "-std", defaultStd+",sched")
	trace, h, body, out := rebuildRecord(t, a, bin, envOut)
	if err := os.RemoveAll(out); err != nil {
		t.Fatal(err)
	}
	if h.Sched == "" {
		t.Fatalf("the recorded header has no sched, though the binary was built with the sched set")
	}
	if err := os.RemoveAll(a); err != nil {
		t.Fatal(err)
	}
	rebuildEnvClear(t)
	code, got := rebuildReplay(t, base, "freshB", trace, h, body, "", true)
	if code != 1 || !strings.Contains(got, "identical trace") || !strings.Contains(got, "rebuilt the test binary from ") {
		t.Fatalf("replay of a sched-set binary from a fresh copy = %d, want 1 with an identical trace:\n%s", code, got)
	}
}

// TestExecRebuildDirs is the rebuild's directory list, in order and without
// a duplicate: every candidate of execDirCandidates that exists, with the
// same directory under two spellings tried once; -dir is the only one, when
// given.
func TestExecRebuildDirs(t *testing.T) {
	base := t.TempDir()
	mod := filepath.Join(base, "mod")
	if err := os.MkdirAll(filepath.Join(mod, "pkg"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mod, "go.mod"), []byte("module spike.example/mod\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	pkg := filepath.Join(mod, "pkg")
	link := filepath.Join(base, "link-to-pkg")
	if err := os.Symlink(pkg, link); err != nil {
		t.Skip("no symlinks")
	}
	gone := filepath.Join(base, "gone")
	fileCand := filepath.Join(base, "isfile")
	if err := os.WriteFile(fileCand, []byte("not a directory"), 0o644); err != nil {
		t.Fatal(err)
	}
	h := func(rec string) host.Header {
		return host.Header{Exec: map[string]string{"dir": rec, "guest_dir": "g", "pkg_rel": "pkg", "pkg": "spike.example/mod/pkg"}}
	}
	for _, c := range []struct {
		name    string
		rec     string
		wd      string
		dirPath string
		want    []string
	}{
		{"recorded is the working copy's package: one build", pkg, mod, "", []string{pkg}},
		{"recorded under a symlink: one build", link, mod, "", []string{link}},
		{"recorded gone: the working copy's package", gone, mod, "", []string{pkg}},
		{"recorded path is a file, not a directory: the working copy's package", fileCand, mod, "", []string{pkg}},
		{"recorded elsewhere: it first, then the working copy's", base, mod, "", []string{base, pkg}},
		{"-dir given: it alone", gone, base, base, []string{base}},
		{"-dir given and missing: none", gone, base, gone, nil},
		{"nothing exists: none", gone, base, "", nil}, // the working directory is outside every module
	} {
		t.Chdir(c.wd)
		got := execRebuildDirs("trace.txt", h(c.rec), c.dirPath)
		if len(got) != len(c.want) {
			t.Errorf("%s: dirs %q, want %q", c.name, got, c.want)
			continue
		}
		for i := range got {
			if got[i] != c.want[i] {
				t.Errorf("%s: dirs[%d] = %q, want %q", c.name, i, got[i], c.want[i])
			}
		}
	}
}

// TestExecRebuildSets is the rebuild's build choice: the default sets, the
// recorded sched set added, and the compat overlay only when the trace
// records one ("none" was built without it).
func TestExecRebuildSets(t *testing.T) {
	def, err := stdSets(defaultStd)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := stdoverlay.Lookup("sched"); !ok {
		t.Fatal("no sched set")
	}
	for _, c := range []struct {
		name         string
		h            host.Header
		wantSets     string
		wantWithComp bool
	}{
		{"default", host.Header{}, stdSetNames(def), true},
		{"compat none recorded", host.Header{Exec: map[string]string{"compat": "none"}}, stdSetNames(def), false},
		{"compat named", host.Header{Exec: map[string]string{"compat": "go.etcd.io/bbolt@v1.4.3"}}, stdSetNames(def), true},
		{"sched recorded", host.Header{Sched: "random"}, stdSetNames(def) + ",sched", true},
	} {
		sets, withCompat, err := execRebuildSets(c.h)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got := stdSetNames(sets); got != c.wantSets {
			t.Errorf("%s: sets %q, want %q", c.name, got, c.wantSets)
		}
		if withCompat != c.wantWithComp {
			t.Errorf("%s: compat overlay %t, want %t", c.name, withCompat, c.wantWithComp)
		}
	}
}

// TestExecBuildErrLine is the first error line of a failed rebuild build:
// banners, download progress, blank lines and go test verdicts are skipped, so the refusal's
// rebuild entry names the compiler's own message.
func TestExecBuildErrLine(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"# spike.example/plain\n./x_test.go:4:2: undefined: nosuch\nFAIL\tspike.example/plain [build failed]\n", "./x_test.go:4:2: undefined: nosuch"},
		{"\n\n# pkg\n\nFAIL\t\n", "# pkg"}, // no error line of its own: the first non-blank line, the package banner, names something
		{"go: downloading example.com/dep v1.0.0\nx.go:3:8: example.com/dep@v1.0.0: dial tcp: no route to host\n", "x.go:3:8: example.com/dep@v1.0.0: dial tcp: no route to host"},
		{"flag provided but not defined: -nope\nusage: go test ...\n", "flag provided but not defined: -nope"},
		{"", "the go command printed nothing"},
		{"   \n\t\n", "the go command printed nothing"},
	} {
		if got := execBuildErrLine([]byte(c.in)); got != c.want {
			t.Errorf("execBuildErrLine(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// TestReportRebuildsGoneBinary: report of a trace whose recorded test binary
// is gone publishes a rebuild that hashes to the trace's guest_sha256, and
// -no-build refuses with the recorded-path error as before the rebuild.
func TestReportRebuildsGoneBinary(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go")
	}
	trace := reportRebuildFixture(t)
	h, _ := readTrace(t, trace)
	// In force, with the environment the recording was built under (what an
	// eval of mangosim env in the recorded package directory exports), so the
	// rebuild builds the same bytes.
	_, pairs := rebuildRecordEnv(t, filepath.Join(testWd, classifyDir))
	rebuildEnvForce(t, pairs)
	defer assertNoRebuildTempDir(t)
	wasm := h.Exec["wasm"]
	if wasm == "" {
		t.Fatalf("the fixture records no binary path")
	}
	keep, err := os.ReadFile(wasm)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(wasm); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.WriteFile(wasm, keep, 0o644) }()
	e := newReportEnv(t, trace, reproduceBundle)
	e.deps.tool = func() viewer.ReportTool {
		return viewer.ReportTool{ModuleVersion: "v0.1.0", OS: runtime.GOOS, Arch: runtime.GOARCH}
	}
	dir := filepath.Join(t.TempDir(), "bundle")
	rc, so, se := e.run(t, "-o", dir, trace)
	if rc != 0 || !strings.Contains(se, "rebuilt the test binary from ") {
		t.Fatalf("report of a trace whose binary is gone = %d, want 0 with a rebuilt binary:\n%s%s", rc, so, se)
	}
	wb, err := os.ReadFile(filepath.Join(dir, bundleName(roleWasm)))
	if err != nil {
		t.Fatal(err)
	}
	if sum := sha256.Sum256(wb); hex.EncodeToString(sum[:]) != h.GuestSHA256 {
		t.Errorf("the bundle's test.wasm sha256 %x, want the trace's %s", sum, h.GuestSHA256)
	}
	// -no-build refuses with today's error, and the bundle is not written.
	dir2 := filepath.Join(t.TempDir(), "bundle2")
	rc2, so2, se2 := e.run(t, "-o", dir2, "-no-build", trace)
	if rc2 != 2 || !strings.Contains(se2, "the recorded test binary") {
		t.Fatalf("report -no-build of a trace whose binary is gone = %d, want 2 with the recorded-path error:\n%s%s", rc2, so2, se2)
	}
	if _, err := os.Stat(dir2); !os.IsNotExist(err) {
		t.Errorf("report -no-build wrote %s", dir2)
	}
	if strings.Contains(se2, "rebuilt") {
		t.Errorf("-no-build rebuilt the binary anyway:\n%s", se2)
	}
}

// reportRebuildFixture records one classify run the way a user does (go test
// -exec "<mangosim> exec" under eval "$(mangosim env)", ZONEINFO set, one
// seed of TestFail) into a fresh out directory and returns the trace file.
// Unlike reportFixture, the recorded binary is the build the go command
// hands its -exec tool — the only build a rebuild can reproduce.
func reportRebuildFixture(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(testWd, classifyDir)
	bin := rebuildBin(t)
	out := t.TempDir()
	envOut, _ := rebuildRecordEnv(t, dir)
	trace := rebuildRecordClassify(t, dir, bin, envOut, out)
	t.Cleanup(func() { _ = os.RemoveAll(out) })
	return trace
}

// rebuildRecordClassify records one failing TestFail run of the classify-style
// module dir the way a user does (ZONEINFO set, one seed) into out and
// returns the trace file.
func rebuildRecordClassify(t *testing.T, dir, bin, envOut, out string) string {
	t.Helper()
	goroot, err := goenv.GOROOT()
	if err != nil {
		t.Fatal(err)
	}
	c := evalGoTestCmd(dir, envOut, bin, []string{"MANGOSIM_OUT=" + out, "MANGOSIM_SEEDS=1:1", "MANGOSIM_J=1", "ZONEINFO=" + filepath.Join(goroot, "lib", "time", "zoneinfo.zip")}, "-run", `^TestFail$`)
	b, err := c.CombinedOutput()
	if err != nil && !strings.Contains(string(b), "FAIL") {
		t.Fatalf("recording in %s: %v\n%s", dir, err, b)
	}
	return rebuildTraceFromReport(t, out, dir, b)
}

// copyClassifyFixture copies the classify fixture (its test, its testdata and
// a go.mod of its own, so a copy outside the repository builds) to
// <base>/<sub> and returns it.
func copyClassifyFixture(t *testing.T, base, sub string) string {
	t.Helper()
	d := filepath.Join(base, sub)
	if err := os.MkdirAll(filepath.Join(d, "testdata"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d, "go.mod"), []byte("module spike.example/classify\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, f := range []struct{ src, dst string }{
		{filepath.Join(testWd, classifyDir, "classify_test.go"), filepath.Join(d, "classify_test.go")},
		{filepath.Join(testWd, classifyDir, "testdata", "hello.txt"), filepath.Join(d, "testdata", "hello.txt")},
	} {
		b, err := os.ReadFile(f.src)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f.dst, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return d
}

// TestReportRebuildSecondDirMatches: the recorded package directory is still
// there but its code has moved on, and the report runs in a fresh copy of the
// recorded checkout — the rebuild tries the recorded directory (whose bytes
// differ), then the fresh copy around the working directory, and takes the
// second: exit 0, and the bundle's test.wasm hashes to the trace's
// guest_sha256.
func TestReportRebuildSecondDirMatches(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go")
	}
	defer assertNoRebuildTempDir(t)
	base := t.TempDir()
	a := copyClassifyFixture(t, base, "checkoutA")
	bin := rebuildBin(t)
	envOut, pairs := rebuildRecordEnv(t, a)
	out := t.TempDir()
	trace := rebuildRecordClassify(t, a, bin, envOut, out)
	t.Cleanup(func() { _ = os.RemoveAll(out) })
	rebuildEnvForce(t, pairs)
	// The recorded directory stays, with code that moved on; the fresh copy of
	// the recorded checkout is where the report runs. The moved-on file must
	// build (it imports testing): a broken file makes the recorded directory's
	// rebuild a build error instead of a differing hash, and then no wrong
	// bytes are on the table for the hash check to refuse.
	if err := os.WriteFile(filepath.Join(a, "extra_test.go"), []byte("package classify\n\nimport \"testing\"\n\nfunc TestMovedOn(t *testing.T) {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	b := copyClassifyFixture(t, base, "freshB")
	h, _ := readTrace(t, trace)
	// The saved binary is gone (only the trace was kept): without this the
	// recorded bytes still match and no rebuild runs, which is not the
	// scenario (TestReportRebuildsGoneBinary removes the same file).
	if err := os.Remove(h.Exec["wasm"]); err != nil {
		t.Fatal(err)
	}
	e := newReportEnv(t, trace, reproduceBundle)
	// Report runs from the fresh copy, so its git facts are asked about b;
	// the fake answers for the directory the run resolves, as a real fresh
	// checkout would (every report test answers git through this fake).
	e.git.pkgDir = b
	e.deps.tool = func() viewer.ReportTool {
		return viewer.ReportTool{ModuleVersion: "v0.1.0", OS: runtime.GOOS, Arch: runtime.GOARCH}
	}
	t.Chdir(b)
	dir := filepath.Join(t.TempDir(), "bundle")
	var so, se bytes.Buffer
	rc := reportRun([]string{"-o", dir, trace}, e.deps, &so, &se)
	if rc != 0 || !strings.Contains(se.String(), execRebuildNote(b)) {
		t.Fatalf("report with the recorded dir changed and a fresh copy as the working directory = %d, want 0 with a rebuilt binary from the fresh copy:\n%s%s", rc, so.String(), se.String())
	}
	wb, err := os.ReadFile(filepath.Join(dir, bundleName(roleWasm)))
	if err != nil {
		t.Fatal(err)
	}
	if sum := sha256.Sum256(wb); hex.EncodeToString(sum[:]) != h.GuestSHA256 {
		t.Errorf("the bundle's test.wasm sha256 %x, want the trace's %s", sum, h.GuestSHA256)
	}
}
