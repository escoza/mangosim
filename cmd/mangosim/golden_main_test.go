package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"go.escoza.com/mangosim/host"
)

// The main() half of the golden CLI test (golden_test.go): a mangosim binary,
// built by the test, run as a subprocess, so the dispatch in main, the usage
// text (short, and whole with `help -all`) and the legacy no-subcommand path
// are pinned with the commands.

// goldenBuildMangosim builds the mangosim binary with host.BuildRev linked to this
// test binary's host.HostVersion(), so the traces the in-process half writes
// and the binary replays have the same host and print no host-change
// warning, and the $HOSTREV rule covers both. GOFLAGS is cleared for the
// reason in buildMangosim.
func goldenBuildMangosim(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "mangosim")
	c := exec.Command("go", "build", "-ldflags=-X go.escoza.com/mangosim/host.BuildRev="+host.HostVersion(), "-o", bin, ".")
	c.Dir = testWd
	c.Env = append(os.Environ(), "GOFLAGS=")
	if b, err := c.CombinedOutput(); err != nil {
		t.Fatalf("go build mangosim: %v\n%s", err, b)
	}
	return bin
}

// goldenKVWasm builds the 3-node kv guest (./guest) of the legacy path and
// of bench's kv row, with -trimpath so its bytes do not hold the checkout's
// path. GOFLAGS is cleared as in goldenBuildMangosim.
func goldenKVWasm(t *testing.T) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "kv.wasm")
	c := exec.Command("go", "build", "-trimpath", "-buildvcs=false", "-o", out, "./guest")
	c.Dir = filepath.Join(testWd, "..", "..")
	c.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm", "GOFLAGS=")
	if b, err := c.CombinedOutput(); err != nil {
		t.Fatalf("go build ./guest: %v\n%s", err, b)
	}
	return out
}

// goldenRun runs the mangosim binary in dir, with the test's environment minus
// any MANGOSIM_* variable, plus env, and returns its exit code, stdout and
// stderr as one golden file.
func goldenRun(t *testing.T, bin, dir string, env []string, args ...string) string {
	t.Helper()
	c := exec.Command(bin, args...)
	c.Dir = dir
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "MANGOSIM_") {
			c.Env = append(c.Env, kv)
		}
	}
	c.Env = append(c.Env, env...)
	var so, se bytes.Buffer
	c.Stdout, c.Stderr = &so, &se
	rc := 0
	if err := c.Run(); err != nil {
		var ee *exec.ExitError
		if !errors.As(err, &ee) {
			t.Fatalf("mangosim %s: %v", strings.Join(args, " "), err)
		}
		rc = ee.ExitCode()
	}
	return fmt.Sprintf("exit %d\n--- stdout\n%s--- stderr\n%s", rc, so.String(), se.String())
}

// goldenMainOutputs adds to got the outputs of the mangosim binary, run once
// in scratch: usage and help, the legacy path, every -h, bench, build and
// the error exits. raftTrace is a failing raft trace of the in-process
// sweep (replay refused and differs, the shrink error).
func goldenMainOutputs(t *testing.T, fx goldenFixtures, scratch, raftTrace string, got map[string]string) {
	t.Helper()
	module, _ := filepath.Abs(filepath.Join(testWd, "..", ".."))
	run := func(key, dir string, env []string, args ...string) {
		got[key] = goldenRun(t, fx.bin, dir, env, args...)
	}
	cache := nightlyCache()

	// main: the short usage (help, -h, --help), the whole of it (help -all),
	// -h -all (the flag package stops at -h: still the short form) and the
	// unknown command.
	run("main/help", scratch, nil, "help")
	run("main/help-all", scratch, nil, "help", "-all")
	run("main/dash-h", scratch, nil, "-h")
	run("main/dashdash-help", scratch, nil, "--help")
	run("main/dash-h-all", scratch, nil, "-h", "-all")
	run("main/unknown", scratch, nil, "nosuch")
	// The legacy no-subcommand path: one run, a sweep, a -cache error.
	run("main/legacy-run", scratch, nil, "-wasm", fx.kvWasm, "-seed", "1", "-stop", "2s", "-cache", cache)
	run("main/legacy-sweep", scratch, nil, "-wasm", fx.kvWasm, "-sweep", "2", "-stop", "2s", "-j", "2", "-cache", cache)
	run("main/legacy-cache-error", scratch, nil, "-wasm", fx.kvWasm, "-cache", "/dev/null/x")
	// Under a -mem cap below the module's minimum (every guest refused at
	// start): one run exits 2 with the reasons, a sweep exits 0 and lists
	// its seeds as inconclusive (kv.go kvTally).
	run("main/legacy-run-memcap", scratch, nil, "-wasm", fx.kvWasm, "-seed", "1", "-stop", "2s", "-mem", "6", "-cache", cache)
	run("main/legacy-sweep-memcap", scratch, nil, "-wasm", fx.kvWasm, "-fixed", "-sweep", "2", "-j", "2", "-mem", "6", "-cache", cache)
	// Every command's -h, from the command table (a new command gets a golden).
	for _, c := range commands {
		run("help/"+c.name, scratch, nil, c.name, "-h")
	}

	// mangosim bench: the one-seed j=1 kv row (no raft, net or cpu rows).
	run("bench/kv", scratch, nil, "bench", "-only", "kv", "-kv-seeds", "1", "-j", "1", "-kv-wasm", fx.kvWasm, "-cache", cache)

	// mangosim build: a clean package, -o of a main package (its success
	// line), -o of a package that is not main (refused), a diagnosed failure.
	// The golden dir is mangosim-build/, not build/: the repo's root .gitignore
	// ignores every build/ directory. GOFLAGS is cleared (the go build that
	// mangosim build runs inherits it), as in goldenBuildMangosim.
	const bfx = "./diag/testdata/fixtures/"
	noGoflags := []string{"GOFLAGS="}
	run("mangosim-build/clean", module, noGoflags, "build", bfx+"clean")
	run("mangosim-build/main-o", module, noGoflags, "build", "-o", filepath.Join(scratch, "mainudp.wasm"), bfx+"mainudp")
	run("mangosim-build/nonmain-o", module, noGoflags, "build", "-o", filepath.Join(scratch, "clean.wasm"), bfx+"clean")
	run("mangosim-build/mmap", module, noGoflags, "build", bfx+"mmap")

	// mangosim exec: a runner error (no such test binary), and a run where every
	// test passes (exit 0).
	// goldenRun strips MANGOSIM_*, so each exec run is handed the test's
	// compile cache: without it the binary's exec compiles into the user
	// cache dir (sim.CacheDirFrom's default), which a test run must not grow.
	execCache := "MANGOSIM_CACHE=" + cache
	fixture := filepath.Join(testWd, goldenFixtureDir)
	run("errors/exec-runner-error", fixture, []string{execCache}, "exec", filepath.Join(scratch, "nosuch.test.wasm"), "-test.run=^TestNoIO$")
	run("exec/all-pass", fixture, []string{"MANGOSIM_OUT=" + filepath.Join(scratch, "exec-pass"), "MANGOSIM_SEEDS=1:2", "MANGOSIM_J=2", execCache},
		"exec", fx.execWasm, "-test.paniconexit0", "-test.timeout=10m0s", "-test.run=^TestNoIO$")
	// mangosim exec runs that end in no verdict (exit 3, the NO VERDICT line)
	// and one with a failure beside an unsupported test (exit 1, FAIL).
	nv := filepath.Join(testWd, noVerdictDir)
	for _, r := range []struct{ key, run string }{
		{"exec/no-verdict-unsupported", "^(TestPass|TestSymlink|TestSkip)$"},
		{"exec/no-verdict-skip-only", "^(TestPass|TestSkip)$"},
		{"exec/fail-and-unsupported", "^(TestFail|TestSymlink)$"},
	} {
		run(r.key, nv, []string{"MANGOSIM_OUT=" + filepath.Join(scratch, "exec-nv"), "MANGOSIM_SEEDS=1:2", "MANGOSIM_J=2", execCache},
			"exec", fx.nvWasm, "-test.paniconexit0", "-test.timeout=10m0s", "-test.run="+r.run)
	}

	// mangosim replay: refused (exit 2, another guest), differs (exit 3, the
	// trace's last line edited, and its header given the edited body's
	// sha256 as another run's recording would have, so the two hashes the
	// differs line prints differ).
	run("errors/replay-refused", scratch, nil, "replay", "-wasm", fx.execWasm, "-cache", cache, raftTrace)
	// mangosim replay of a 0.1.x trace (stream layout 1, the committed
	// testdata/layout1 recording): refused before the run, exit 2, the
	// layout message (TestReplayRefusesOldLayout covers the other paths).
	run("errors/replay-streams", scratch, nil, "replay", "-wasm", fx.raftWasm, "-cache", cache, filepath.Join(testWd, "testdata", "layout1", "raft.txt"))
	b, err := os.ReadFile(raftTrace)
	if err != nil {
		t.Fatal(err)
	}
	edited := filepath.Join(scratch, "edited-trace.txt")
	if err := os.WriteFile(edited, goldenEditTrace(t, b), 0o644); err != nil {
		t.Fatal(err)
	}
	run("errors/replay-differs", scratch, nil, "replay", "-wasm", fx.raftWasm, "-cache", cache, "-no-relax-check", edited)

	// mangosim shrink -exec of a raft trace: refused, exit 2.
	run("errors/shrink-not-exec", scratch, nil, "shrink", "-exec", raftTrace)
}

// goldenEditTrace returns the trace file raw with " edited" appended to its
// last line, and its header's trace_sha256 set to the sha256 of the edited
// body, as the trace of another run would record.
func goldenEditTrace(t *testing.T, raw []byte) []byte {
	t.Helper()
	h, body, err := host.ReadTraceFile(raw, host.TraceForView)
	if err != nil {
		t.Fatal(err)
	}
	header, _, _ := bytes.Cut(raw, []byte("\n"))
	if h.TraceSHA256 == "" || !bytes.Contains(header, []byte(h.TraceSHA256)) {
		t.Fatalf("trace header has no trace_sha256 to edit: %s", header)
	}
	newBody := strings.TrimSuffix(string(body), "\n") + " edited\n"
	sum := sha256.Sum256([]byte(newBody))
	newHeader := strings.Replace(string(header), h.TraceSHA256, hex.EncodeToString(sum[:]), 1)
	return []byte(newHeader + "\n" + newBody)
}
