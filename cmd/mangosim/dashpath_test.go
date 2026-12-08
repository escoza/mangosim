package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/host"
)

// A relative -out or -from whose first byte is `-` reaches the lines mangosim
// prints to be pasted: a fork's replay line, the -from refusal that points at
// a fork, and mangosim test's view hints. Each row runs the real command from
// a temporary directory, reads the printed line back through bash (bash -n,
// then its words) and pastes it: the command takes the path for its argument,
// not for a flag (exit 2, "flag provided but not defined"), and replays or
// views the file.

// pastedIn runs line, as mangosim printed it, the way a user pastes it: bash -c
// line in dir, with mangosim (bin) first on PATH. It returns bash's exit code
// and the combined output.
func pastedIn(t *testing.T, bin, dir, line string) (int, string) {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	c := exec.Command(bash, "-c", line)
	c.Dir, c.Env = dir, pasteEnv(bin)
	b, err := c.CombinedOutput()
	rc := 0
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		rc = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return rc, string(b)
}

func TestDashPathPrintedLines(t *testing.T) {
	bin := goldenBuildMangosim(t)
	wasmPath, wasm := buildRaft(t)
	// mangosim test -out -r prints view hints for a violating and an
	// inconclusive seed; a go shim stands in for go test below and copies a
	// sweep's results where mangosim test directed it. The two seeds' fail/
	// directories are what the real sweep wrote (evSweep, run from the package
	// directory, so before the chdir): a stand-in written by hand drifted from
	// the writer once (#1825's reader refused it, stop-the-line 2026-12-03).
	real := []struct{ seed, scen string }{{"2", evSweep(t, "malformed", 2)}, {"7", evSweep(t, "dup", 7)}}
	trace, _ := seedTrace(t, wasm, 2, 3, 6*time.Second)
	dir := t.TempDir()
	t.Chdir(dir) // -out -f, -from -x.trace and -out -r are relative to here
	// The pasted lines name no -wasm: replay looks for raft.wasm near the
	// trace and in the working directory.
	wasmBytes, err := os.ReadFile(wasmPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "raft.wasm"), wasmBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	if rc, so, se := replayArgs(t, wasmPath, "-from", trace, "-at", "2s", "-branch", "1:1", "-out", "-f"); rc != 0 && rc != 1 {
		t.Fatalf("-branch -out -f: rc=%d\n%s\n%s", rc, so, se)
	}
	fork := filepath.Join(dir, "-f", forkFileName(2, 2*time.Second, 1))
	raw, err := os.ReadFile(fork)
	if err != nil {
		t.Fatal(err)
	}
	h, _, err := host.ReadTraceFile(raw, host.TraceForView)
	if err != nil {
		t.Fatal(err)
	}
	// The same fork under a name that starts with `-`: -from refuses it.
	if err := os.WriteFile(filepath.Join(dir, "-x.trace"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	rc, _, se := replayArgs(t, wasmPath, "-from", "-x.trace", "-at", "2s")
	const p = "use the fork's own header: "
	i := strings.Index(se, p)
	if rc != 2 || i < 0 {
		t.Fatalf("-from a fork: rc=%d, want 2 and the hint\n%s", rc, se)
	}
	hint, _, _ := strings.Cut(se[i+len(p):], "\n")

	// The scenario directory the shim copies: shard.json is go test's summary
	// (shard.Meta) as the shim would print it; fail/<seed>/ is the real sweep's
	// own, trace.txt and faults.json alike, under the hint's seed.
	sweep := t.TempDir()
	svc := filepath.Join(sweep, "svc")
	if err := os.MkdirAll(svc, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, r := range real {
		if err := os.CopyFS(filepath.Join(svc, "fail", r.seed), os.DirFS(filepath.Join(r.scen, "fail", r.seed))); err != nil {
			t.Fatal(err)
		}
	}
	os.WriteFile(filepath.Join(svc, "shard.json"), []byte(`{"runs":10,"seed_from":1,"seed_to":10,"bad_seeds":[7],"inconclusive_seeds":[2],"wall_seconds":1}`), 0o644)
	shim := t.TempDir()
	script := "#!/bin/sh\nmkdir -p \"$MANGOSIM_OUT\" && cp -r \"$DASHPATH_SWEEP\"/. \"$MANGOSIM_OUT/\"\n"
	if err := os.WriteFile(filepath.Join(shim, "go"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DASHPATH_SWEEP", sweep)
	// The shim must be the go a lookup finds, or the real one would run.
	t.Setenv("PATH", shim+string(os.PathListSeparator)+os.Getenv("PATH"))
	if g, err := exec.LookPath("go"); err != nil || g != filepath.Join(shim, "go") {
		t.Fatalf("go resolves to %q (%v), not the shim: refusing to run the real go", g, err)
	}
	var so, se2 bytes.Buffer
	if rc := testCmd([]string{"-out", "-r", "."}, &so, &se2); rc != 1 { // 1: the inconclusive seed fails the run
		t.Fatalf("mangosim test -out -r: rc=%d, want 1\n%s%s", rc, so.String(), se2.String())
	}
	var views []string
	for _, l := range strings.Split(so.String(), "\n") {
		if _, line, ok := strings.Cut(l, "view:   "); ok {
			views = append(views, line)
		}
	}
	if len(views) != 2 {
		t.Fatalf("mangosim test -out -r: %d view hints, want 2\n%s", len(views), so.String())
	}

	for _, c := range []struct {
		name  string
		line  string
		words []string // what bash must read: the path is the argument
		codes []int    // the pasted line's exit codes
		has   string   // and a line of its output
	}{
		{"fork header replay line", h.Replay, []string{"mangosim", "replay", "./-f/" + filepath.Base(fork)}, []int{0, 1}, "trace identical to"},
		{"-from refusal hint", hint, []string{"mangosim", "replay", "./-x.trace"}, []int{0, 1}, "trace identical to"},
		{"view hint, inconclusive seed", views[0], []string{"mangosim", "view", "./-r/svc/fail/2/trace.txt"}, []int{0}, "wrote ./-r/svc/fail/2/trace.html"},
		{"view hint, violating seed", views[1], []string{"mangosim", "view", "./-r/svc/fail/7/trace.txt"}, []int{0}, "wrote ./-r/svc/fail/7/trace.html"},
	} {
		if got := bashWords(t, c.line); !slices.Equal(got, c.words) {
			t.Errorf("%s: bash reads %q as %q, want %q", c.name, c.line, got, c.words)
		}
		if rc, out := pastedIn(t, bin, dir, c.line); !slices.Contains(c.codes, rc) || !strings.Contains(out, c.has) {
			t.Errorf("%s: pasted, %q exits %d (want one of %v) and prints:\n%s", c.name, c.line, rc, c.codes, out)
		}
	}
}
