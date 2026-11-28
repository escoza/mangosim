package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// `mangosim test` end to end on the httpretry example, with the default relative
// output directory (mangosim-out under the working directory): the fixed build
// passes (exit 0, nothing violating or errored), the planted bug fails
// (exit 1) with a summary and a replay command, and that command, run
// verbatim through sh with no extra environment, reproduces the failure, as
// does `mangosim replay <trace>`, which exits 1 for "identical, violating".
func TestMangosimTestEndToEnd(t *testing.T) {
	if testing.Short() {
		t.Skip("runs go test, builds a wasm guest and sweeps")
	}
	// A test binary's build ID (and so its bytes, and so the exe: fallback of
	// host.HostVersion, which go test binaries always use: they carry no vcs
	// stamp) must be the same in the recording `go test` below and in the
	// replayed one, or the replay reports "host changed" instead of
	// reproducing the failure. `go` hashes a package's directory into that ID
	// whenever the directory does not prefix-match its work dir, and with an
	// unclean TMPDIR (one containing "..") the cleaned package directory never
	// matches the raw work-dir string, so every `go test` invocation links
	// different bytes. A cleaned GOTMPDIR gives every invocation the same
	// work-dir prefix whatever the caller's TMPDIR is.
	t.Setenv("GOTMPDIR", filepath.Clean(t.TempDir()))
	t.Chdir("../..")
	t.Cleanup(func() {
		for _, d := range []string{"httpretry-fixed", "httpretry-buggy"} {
			os.RemoveAll(filepath.Join("mangosim-out", d))
		}
	})
	out := "mangosim-out"

	var so, se bytes.Buffer
	if rc := testCmd([]string{"./examples/httpretry", "-run", "^TestIdempotencyFixed$", "-seeds", "1:30", "-j", "2"}, &so, &se); rc != 0 {
		t.Fatalf("fixed build: rc=%d\n%s\n%s", rc, so.String(), se.String())
	}
	if !strings.Contains(so.String(), "httpretry-fixed") || !strings.Contains(so.String(), "30 seeds 1:30  0 violating  0 inconclusive  0 errored") {
		t.Fatalf("summary:\n%s", so.String())
	}
	b, err := os.ReadFile(filepath.Join(out, "httpretry-fixed", "summary.jsonl"))
	if err != nil || strings.Count(string(b), "\n") != 30 {
		t.Fatalf("summary.jsonl: %v %d lines", err, strings.Count(string(b), "\n"))
	}

	so.Reset()
	se.Reset()
	t.Setenv("MANGOSIM_DEMO_BUG", "1")
	if rc := testCmd([]string{"./examples/httpretry", "-run", "^TestIdempotencyDemoBug$", "-seeds", "1:40", "-j", "2"}, &so, &se); rc != 1 {
		t.Fatalf("buggy build: rc=%d, want 1\n%s\n%s", rc, so.String(), se.String())
	}
	s := so.String()
	m := regexp.MustCompile(`(?m)^      replay: (cd \S+ && MANGOSIM_REPLAY=\S+ go test \./examples/httpretry -run '\^TestIdempotencyDemoBug\$' -count=1)$`).FindStringSubmatch(s)
	if m == nil || !strings.Contains(s, "httpretry-buggy") || !strings.Contains(s, "violating") || !strings.Contains(s, "mangosim view ") {
		t.Fatalf("no summary with a replay command:\n%s", s)
	}
	if strings.Contains(m[1], "MANGOSIM_REPLAY=mangosim-out") || !strings.Contains(m[1], "MANGOSIM_REPLAY=/") {
		t.Fatalf("replay path is not absolute: %s", m[1])
	}
	for _, f := range []string{"trace.txt", "faults.json", "report.txt"} {
		if m, _ := filepath.Glob(filepath.Join(out, "httpretry-buggy", "fail", "*", f)); len(m) == 0 {
			t.Errorf("no fail/*/%s written", f)
		}
	}

	// The printed command, run as printed from another directory and without
	// MANGOSIM_DEMO_BUG, reproduces the failure (it must not skip).
	t.Setenv("MANGOSIM_DEMO_BUG", "")
	cmd := exec.Command("sh", "-c", m[1])
	cmd.Dir = os.TempDir()
	res, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(res), "reproduces") || !strings.Contains(string(res), "applied") || !strings.Contains(string(res), "REPRODUCED the failure") {
		t.Fatalf("replay command did not reproduce: err=%v\n%s", err, res)
	}

	// mangosim replay runs that go test command itself and exits with the
	// replay's own status: 1, identical and violating.
	trace := regexp.MustCompile(`MANGOSIM_REPLAY=(\S+)`).FindStringSubmatch(m[1])[1]
	so.Reset()
	se.Reset()
	if rc := replayCmd([]string{trace}, &so, &se); rc != 1 || !strings.Contains(so.String(), "mangosim replay: identical-violating (exit 1)") {
		t.Fatalf("mangosim replay of a sim trace: rc=%d\n%s\n%s", rc, so.String(), se.String())
	}
}
