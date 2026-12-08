package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// TestShrinkSimCLI: the real tool end to end on examples/httpretry's demo bug.
// A failing seed's trace.txt, shrunk with mangosim shrink -sim, exits 0 with
// "N -> M faults" (M <= N), writes the plan to -o (an absolute path), and the
// printed replay line, run as printed through sh from another directory,
// reproduces the failure (exit 1, a violation). mangosim shrink -exec of the
// same trace is refused with exit 2 and names shrink -sim.
func TestShrinkSimCLI(t *testing.T) {
	if testing.Short() {
		t.Skip("runs go test, builds a wasm guest and shrinks")
	}
	// See TestMangosimTestEndToEnd: a cleaned GOTMPDIR keeps the recording and
	// the replaying go test binaries identical.
	t.Setenv("GOTMPDIR", filepath.Clean(t.TempDir()))
	t.Chdir("../..")
	t.Cleanup(func() { os.RemoveAll(filepath.Join("mangosim-out", "httpretry-buggy")) })
	t.Setenv("MANGOSIM_DEMO_BUG", "1")

	var so, se bytes.Buffer
	if rc := testCmd([]string{"./examples/httpretry", "-run", "^TestIdempotencyDemoBug$", "-seeds", "1:40", "-j", "2"}, &so, &se); rc != 1 {
		t.Fatalf("buggy build: rc=%d, want 1\n%s\n%s", rc, so.String(), se.String())
	}
	m := regexp.MustCompile(`MANGOSIM_REPLAY=(\S+)`).FindStringSubmatch(so.String())
	if m == nil {
		t.Fatalf("no replay command:\n%s", so.String())
	}
	trace := m[1]
	t.Setenv("MANGOSIM_DEMO_BUG", "") // the shrink and its replay line must not need it
	out := filepath.Join(t.TempDir(), "shrunk.json")

	so.Reset()
	se.Reset()
	if rc := shrinkCmd([]string{"-sim", trace, "-o", out, "-q"}, &so, &se); rc != 0 {
		t.Fatalf("shrink -sim: rc=%d, want 0\nstdout %s\nstderr %s", rc, so.String(), se.String())
	}
	s := so.String()
	sm := regexp.MustCompile(`(?m)^mangosim shrink: \S+: (\d+) -> (\d+) faults in \d+ runs, keeps "[^"]+"`).FindStringSubmatch(s)
	if sm == nil {
		t.Fatalf("no summary line:\n%s", s)
	}
	from, _ := strconv.Atoi(sm[1])
	to, _ := strconv.Atoi(sm[2])
	if to > from {
		t.Errorf("shrunk to more faults than it began with: %d -> %d", from, to)
	}
	if _, err := os.Stat(out); err != nil {
		t.Errorf("no plan written to -o: %v", err)
	}
	rm := regexp.MustCompile(`(?m)^mangosim shrink: replay: (.*)$`).FindStringSubmatch(s)
	if rm == nil || !strings.Contains(rm[1], "MANGOSIM_PLAN="+out) {
		t.Fatalf("no replay line naming the plan:\n%s", s)
	}
	cmd := exec.Command("sh", "-c", rm[1])
	cmd.Dir = os.TempDir()
	res, err := cmd.CombinedOutput()
	if ee, ok := err.(*exec.ExitError); !ok || ee.ExitCode() != 1 {
		t.Fatalf("replay line: err=%v, want exit 1 (a violation)\n%s", err, res)
	}

	so.Reset()
	se.Reset()
	if rc := shrinkCmd([]string{"-exec", trace}, &so, &se); rc != 2 || !strings.Contains(se.String(), "shrink -sim") {
		t.Errorf("shrink -exec of a sim trace: rc=%d, want 2 naming shrink -sim\n%s", rc, se.String())
	}
}
