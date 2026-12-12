package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/host"
)

func writeTrace(t *testing.T, dir string, h host.Header, wasm []byte) string {
	t.Helper()
	if wasm != nil {
		h.GuestSHA256 = host.NewHeader(wasm, 0, nil, disk.Strict).GuestSHA256
	}
	p := filepath.Join(dir, "trace.txt")
	if err := os.WriteFile(p, h.Marshal([]byte("0.000000000 sim x\n")), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestReplayRefusals(t *testing.T) {
	dir := t.TempDir()
	wasm := []byte("\x00asm not really")
	os.WriteFile(filepath.Join(dir, "raft.wasm"), wasm, 0o644)
	cur := host.NewHeader(wasm, 3, []string{"-seed", "3"}, disk.Strict)

	run := func(h host.Header, extra ...string) (int, string) {
		var out, errb bytes.Buffer
		code := replayCmd(append(extra, writeTrace(t, dir, h, nil)), &out, &errb)
		return code, errb.String()
	}

	// A guest that differs: refused, naming the field, before anything runs.
	bad := cur
	bad.GuestSHA256 = strings.Repeat("0", 64)
	if code, msg := run(bad); code != 2 || !strings.Contains(msg, "guest_sha256") || !strings.Contains(msg, "refusing to replay") {
		t.Fatalf("guest mismatch: %d %q", code, msg)
	}
	// A host that differs (an image-built trace replayed by another build):
	// refused only with -strict-host; otherwise a warning, and the replay goes
	// on (and here fails on the stand-in wasm, which is not a refusal).
	bad = cur
	bad.Host = "exe:deadbeef0000"
	if code, msg := run(bad, "-strict-host"); code != 2 || !strings.Contains(msg, "host: trace has exe:deadbeef0000") || strings.Contains(msg, "not a host identity") {
		t.Fatalf("host mismatch, strict: %d %q", code, msg)
	}
	if _, msg := run(bad); strings.Contains(msg, "refusing to replay") || !strings.Contains(msg, "warning: this mangosim differs") || !strings.Contains(msg, "host changed from exe:deadbeef0000 to ") {
		t.Fatalf("host mismatch, default: %q", msg)
	}
	// A malformed host (not a form host.HostVersion writes, here an 8-digit
	// exe: digest) stays a soft difference on the raft path, quoted and tagged
	// so the user sees its bytes.
	bad = cur
	bad.Host = "exe:deadbeef"
	if code, msg := run(bad, "-strict-host"); code != 2 || !strings.Contains(msg, `host: trace has "exe:deadbeef"`) || !strings.Contains(msg, "(not a host identity mangosim writes)") {
		t.Fatalf("malformed host, strict: %d %q", code, msg)
	}
	if _, msg := run(bad); strings.Contains(msg, "refusing to replay") || !strings.Contains(msg, "warning: this mangosim differs") || !strings.Contains(msg, `host changed from "exe:deadbeef" to `) {
		t.Fatalf("malformed host, default: %q", msg)
	}
	// A Go toolchain that differs.
	bad = cur
	bad.Go = "go1.0"
	if code, msg := run(bad, "-strict-host"); code != 2 || !strings.Contains(msg, "go: trace has go1.0") {
		t.Fatalf("go mismatch, strict: %d %q", code, msg)
	}
	if _, msg := run(bad); strings.Contains(msg, "refusing to replay") || !strings.Contains(msg, "Go toolchain changed from go1.0 to ") {
		t.Fatalf("go mismatch, default: %q", msg)
	}
	// A sim.Run trace whose replay line is not the go test command sim.Run
	// writes is refused, showing the line; nothing runs (no shell).
	sim := cur
	sim.Target, sim.Replay = "sim:kv", "MANGOSIM_REPLAY=x go test ./sim -run '^TestKV$' -count=1; touch "+filepath.Join(dir, "pwned")
	if code, msg := run(sim); code != 2 || !strings.Contains(msg, sim.Replay) || !strings.Contains(msg, "unsupported shell syntax") {
		t.Fatalf("sim target: %d %q", code, msg)
	}
	if _, err := os.Stat(filepath.Join(dir, "pwned")); err == nil {
		t.Fatal("the replay line went through a shell")
	}
	// No header at all.
	p := filepath.Join(dir, "old.txt")
	os.WriteFile(p, []byte("0.000000000 sim x\n"), 0o644)
	var out, errb bytes.Buffer
	if code := replayCmd([]string{p}, &out, &errb); code != 2 || !strings.Contains(errb.String(), "no \"# mangosim-trace-header\" header") {
		t.Fatalf("headerless: %d %q", code, errb.String())
	}
}

func TestParseSimReplay(t *testing.T) {
	for _, tc := range []struct{ line, dir, pkg, run string }{
		{"cd /a/b && MANGOSIM_REPLAY=/a/b/mangosim-out/x/fail/3/trace.txt go test ./svc -run '^TestA$/^b c$' -count=1", "/a/b", "./svc", "^TestA$/^b c$"},
		{"cd '/a b/it'\\''s' && MANGOSIM_REPLAY='/a b/t.txt' go test . -run '^T$' -count=1", "/a b/it's", ".", "^T$"},
		{"MANGOSIM_REPLAY=t.txt go test ./sim -run '^TestKV$' -count=1", "", "./sim", "^TestKV$"},
	} {
		dir, pkg, run, err := parseSimReplay(tc.line)
		if err != nil || dir != tc.dir || pkg != tc.pkg || run != tc.run {
			t.Errorf("%s: %q %q %q %v", tc.line, dir, pkg, run, err)
		}
	}
	for _, bad := range []string{
		"MANGOSIM_REPLAY=t go test -exec=/bin/evil -run x -count=1",
		"MANGOSIM_REPLAY=t go test ./a -run x -count=1 && rm -rf /",
		"MANGOSIM_REPLAY=t go test ./a -run x -count=1 | sh",
		"MANGOSIM_REPLAY=$(evil) go test ./a -run x -count=1",
		"go test ./a -run x -count=1",
		"cd /x && MANGOSIM_REPLAY='t go test ./a -run x -count=1",
	} {
		if _, _, _, err := parseSimReplay(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestFindWasm(t *testing.T) {
	root := t.TempDir()
	deep := filepath.Join(root, "raft", "sha256-x", "1-5-abc", "fail", "3")
	os.MkdirAll(deep, 0o755)
	if got := findWasm(filepath.Join(deep, "trace.txt"), "raft.wasm"); got != "/raft.wasm" {
		t.Fatalf("nothing near the trace: %q", got)
	}
	os.WriteFile(filepath.Join(root, "raft", "sha256-x", "raft.wasm"), nil, 0o644)
	if got := findWasm(filepath.Join(deep, "trace.txt"), "raft.wasm"); got != filepath.Join(root, "raft", "sha256-x", "raft.wasm") {
		t.Fatalf("wasm three levels up not found: %q", got)
	}
}

func TestSummarize(t *testing.T) {
	out := t.TempDir()
	d := filepath.Join(out, "svc", "fail", "7")
	os.MkdirAll(d, 0o755)
	os.WriteFile(filepath.Join(out, "svc", "shard.json"), []byte(`{"runs":10,"seed_from":1,"seed_to":10,"bad_seeds":[7],"wall_seconds":1.5}`), 0o644)
	os.WriteFile(filepath.Join(d, "faults.json"), []byte(`{"violations":["\"EFFECT a\" applied 2 times","x"],"replay":"MANGOSIM_REPLAY=mangosim-out/svc/fail/7/trace.txt go test ./svc -run '^TestSvc$' -count=1"}`), 0o644)
	// A stale sweep from before this run is not reported.
	os.MkdirAll(filepath.Join(out, "old"), 0o755)
	os.WriteFile(filepath.Join(out, "old", "shard.json"), []byte(`{"runs":1,"bad_seeds":[]}`), 0o644)
	old := time.Now().Add(-time.Hour)
	os.Chtimes(filepath.Join(out, "old", "shard.json"), old, old)

	var w bytes.Buffer
	summarize(&w, out, "mangosim-out", time.Now().Add(-time.Minute), 0)
	s := w.String()
	for _, want := range []string{"svc", "10 seeds 1:10", "1 violating", "seed 7:", "(+1 more)", "replay: MANGOSIM_REPLAY=mangosim-out/svc/fail/7/trace.txt go test ./svc", "mangosim view mangosim-out/svc/fail/7/trace.txt"} {
		if !strings.Contains(s, want) {
			t.Errorf("summary lacks %q:\n%s", want, s)
		}
	}
	if strings.Contains(s, "old") {
		t.Errorf("stale scenario reported:\n%s", s)
	}
}

// Errored seeds are listed with their message; "0 violating" never stands alone.
func TestSummarizeListsErroredSeeds(t *testing.T) {
	out := t.TempDir()
	os.MkdirAll(filepath.Join(out, "svc"), 0o755)
	os.WriteFile(filepath.Join(out, "svc", "shard.json"), []byte(`{"runs":3,"seed_from":1,"seed_to":3,"bad_seeds":[],"error_seeds":[2],"wall_seconds":1}`), 0o644)
	os.WriteFile(filepath.Join(out, "svc", "summary.jsonl"), []byte(`{"seed":1,"ok":true}`+"\n"+`{"seed":2,"ok":false,"error":"timeout: seed 2 did not finish"}`+"\n"), 0o644)
	var w bytes.Buffer
	summarize(&w, out, "mangosim-out", time.Now().Add(-time.Minute), 0)
	s := w.String()
	if !strings.Contains(s, "0 violating  0 inconclusive  1 errored") || !strings.Contains(s, "seed 2 ERRORED (no verdict): timeout: seed 2 did not finish") {
		t.Fatalf("summary:\n%s", s)
	}
}

// Inconclusive seeds are listed apart from violating ones, with the reason,
// and summarize reports their number so that `mangosim test` can fail the run.
func TestSummarizeListsInconclusiveSeeds(t *testing.T) {
	out := t.TempDir()
	d := filepath.Join(out, "svc", "fail", "2")
	os.MkdirAll(d, 0o755)
	os.WriteFile(filepath.Join(out, "svc", "shard.json"), []byte(`{"runs":3,"seed_from":1,"seed_to":3,"bad_seeds":[],"inconclusive_seeds":[2],"wall_seconds":1}`), 0o644)
	os.WriteFile(filepath.Join(d, "faults.json"), []byte(`{"inconclusive":["kv linearizability: inconclusive, porcupine did not decide a history of 43 ops within 20s"],"replay":"go test ./svc"}`), 0o644)
	var w bytes.Buffer
	n := summarize(&w, out, "mangosim-out", time.Now().Add(-time.Minute), 0)
	s := w.String()
	if n != 1 || !strings.Contains(s, "0 violating  1 inconclusive  0 errored") ||
		!strings.Contains(s, "seed 2 INCONCLUSIVE (a check could not decide; not a pass): kv linearizability: inconclusive") ||
		!strings.Contains(s, "mangosim view mangosim-out/svc/fail/2/trace.txt") {
		t.Fatalf("n=%d summary:\n%s", n, s)
	}
}

func TestTestCmdFlagErrors(t *testing.T) {
	for _, tt := range []struct {
		args []string // the mangosim test arguments, after the subcommand
		want string   // a stderr substring
	}{
		// -j 0 keeps the inverted row a fast refusal: if the seeds order
		// check ever drops, the row falls through to -j instead of running
		// a real child `go test ./...` suite before it can fail.
		{[]string{"./...", "-seeds", "9:1", "-j", "0"}, "bad -seeds (want a:b): 9:1"},
		{[]string{"-seeds", "x"}, "bad -seeds (want a:b): x"},
		{[]string{"-seeds", "5:7x"}, "bad -seeds (want a:b): 5:7x"},
		{[]string{"-j", "0"}, "bad -j: 0"},
	} {
		var out, errb bytes.Buffer
		if code := testCmd(tt.args, &out, &errb); code != 2 || !strings.Contains(errb.String(), tt.want) {
			t.Errorf("%v: exit %d, want 2 with %q (%s)", tt.args, code, tt.want, errb.String())
		}
	}
	// A good a:b passes the seeds check: the command fails later, on -j
	// (never on seeds).
	var out, errb bytes.Buffer
	if code := testCmd([]string{"-seeds", "3:7", "-j", "0"}, &out, &errb); code != 2 ||
		strings.Contains(errb.String(), "bad -seeds") || !strings.Contains(errb.String(), "bad -j: 0") {
		t.Errorf("good a:b: exit %d (%s)", code, errb.String())
	}
}

// TestTestCmdHelp: mangosim test -h lists every flag with its description and
// its default (flag.PrintDefaults, as mangosim env -h does).
func TestTestCmdHelp(t *testing.T) {
	var out, errb bytes.Buffer
	if code := testCmd([]string{"-h"}, &out, &errb); code != 2 {
		t.Errorf("exit %d, want 2", code)
	}
	h := errb.String()
	if !strings.HasPrefix(h, "usage: mangosim test [packages] ") {
		t.Errorf("no usage line first:\n%s", h)
	}
	ncpu := strconv.Itoa(min(runtime.NumCPU(), 4))
	for _, want := range []string{
		"  -seeds string\n    \tseed range a:b (inclusive) (default \"1:100\")\n",
		"  -j int\n    \tparallel runs (default " + ncpu + ")\n",
		"  -out string\n    \toutput directory (default \"mangosim-out\")\n",
		"  -cache string\n    \tpersistent wazero compile cache dir (default <user cache dir>/mangosim/wazero; \"off\" for none)\n",
		"  -run string\n    \tonly tests matching this regexp (go test -run)\n",
		"  -timeout string\n    \tgo test -timeout (0 = none; a big sweep outlives go test's 10m default) (default \"0\")\n",
		"  -v\tgo test -v\n",
		"  -allow-udp\n    \texperimental: run guests whose own code calls UDP APIs",
	} {
		if !strings.Contains(h, want) {
			t.Errorf("-h lacks %q:\n%s", want, h)
		}
	}
}

// TestTestSummaryGoTestFailed (11-25 hunt, plan PR-E item I5): with no sweep
// to summarize, mangosim test names go test's own exit when it is not 0 (it
// used to blame the user's test, "a test must call sim.Run", after a compile
// error or a go.mod that asks for a newer Go) and keeps that hint when the
// exit is 0; with a sweep to summarize, the summary is the same at every
// exit. A scenario's shard.json is written only when its sweep finishes, so
// with no sweep the line says so (a sweep that started and was cut short
// is none); exit 2 is go test's own for a bad flag or a failed build. A go
// shim stands in for go test: it exits as told (killed, for -1) and, for
// the sweep rows, writes one scenario's shard.json where mangosim test
// directed it.
func TestTestSummaryGoTestFailed(t *testing.T) {
	shim := t.TempDir()
	script := `#!/bin/sh
[ "$MANGOSIM_TEST_SWEEP" = true ] && { mkdir -p "$MANGOSIM_OUT/svc" && echo '{"runs":3,"seed_from":1,"seed_to":3,"bad_seeds":[],"wall_seconds":1}' > "$MANGOSIM_OUT/svc/shard.json"; }
echo '# example.com/m/svc' >&2
[ "$MANGOSIM_TEST_EXIT" != -1 ] || kill -KILL $$
exit "$MANGOSIM_TEST_EXIT"
`
	if err := os.WriteFile(filepath.Join(shim, "go"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	// The shim must be the go a lookup finds, or the real one would run.
	t.Setenv("PATH", shim+string(os.PathListSeparator)+os.Getenv("PATH"))
	if p, err := exec.LookPath("go"); err != nil || p != filepath.Join(shim, "go") {
		t.Fatalf("go resolves to %q (%v), not the shim: refusing to run the real go", p, err)
	}
	const (
		failed  = "mangosim: go test failed (exit "
		hint    = "mangosim: no scenario sweeps ran (a test must call sim.Run)"
		results = "mangosim: results in "
	)
	for _, c := range []struct {
		name  string
		exit  int
		sweep bool
		want  string
	}{
		{"exit 0, no sweep: the hint", 0, false, hint},
		{"exit 1, no sweep: go test failed", 1, false, failed + "1) before any scenario sweep finished"},
		{"exit 2, no sweep: go test failed", 2, false, failed + "2) before any scenario sweep finished"},
		{"killed, no sweep: go test failed", -1, false, failed + "-1) before any scenario sweep finished"},
		{"exit 0, a sweep: results", 0, true, results},
		{"exit 1, a sweep: results", 1, true, results},
		{"exit 2, a sweep: results", 2, true, results},
		{"killed, a sweep: results", -1, true, results},
	} {
		t.Setenv("MANGOSIM_TEST_EXIT", strconv.Itoa(c.exit))
		t.Setenv("MANGOSIM_TEST_SWEEP", strconv.FormatBool(c.sweep))
		var so, se bytes.Buffer
		if rc := testCmd([]string{"-out", t.TempDir(), "."}, &so, &se); rc != c.exit {
			t.Errorf("%s: exit %d, want go test's %d\n%s%s", c.name, rc, c.exit, so.String(), se.String())
		}
		got := so.String() + se.String()
		if !strings.Contains(got, c.want) {
			t.Errorf("%s: output lacks %q\n%s%s", c.name, c.want, so.String(), se.String())
		}
		// Exactly one of the three lines: which one is the whole change.
		for _, l := range []string{failed, hint, results} {
			if has, want := strings.Contains(got, l), strings.HasPrefix(c.want, l); has != want {
				t.Errorf("%s: output has %q = %v, want %v\n%s%s", c.name, l, has, want, so.String(), se.String())
			}
		}
	}
}
