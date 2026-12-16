package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/host"
)

// The command lines mangosim prints from a path or a name (the trace replay
// line of mangosim exec and of a fork, the shrink and view hints) quote every
// word, so a line pasted into a shell runs the words it names. Each test here
// reads the printed line back through bash itself: a line that is not valid
// shell, or that bash splits differently, fails.

// hostileNames are path elements that need quoting: a space, a single and a
// double quote, a dollar, a backslash and a tab.
var hostileNames = []string{"with space", "it's", `q"uote`, "d$ollar", `back\slash`, "tab\there"}

// parseBashWords is the argv bash makes of line, a simple command mangosim
// printed: line must pass `bash -n`, and its words are what `set --` gives
// (with -u so unset variables fail closed and -f so globs stay literal
// instead of expanding against the filesystem).
func parseBashWords(t *testing.T, line string) ([]string, error) {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	if out, err := exec.Command(bash, "-n", "-c", line).CombinedOutput(); err != nil {
		return nil, fmt.Errorf("bash -n rejects %q: %v %s", line, err, out)
	}
	out, err := exec.Command(bash, "-c", "set -fu\nset -- "+line+"\nprintf '%s\\0' \"$@\"").Output()
	if err != nil {
		return nil, fmt.Errorf("bash on %q: %v", line, err)
	}
	return strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00"), nil
}

// bashWords is parseBashWords, failing the test on error.
func bashWords(t *testing.T, line string) []string {
	t.Helper()
	words, err := parseBashWords(t, line)
	if err != nil {
		t.Fatal(err)
	}
	return words
}

// bashOneWord decodes raw, one shell-quoted word, through bash. It reports
// whether raw passed bash -n, expanded to one word, and equals shellQuote's
// exact form for that decoded word.
func bashOneWord(t *testing.T, raw string) (string, bool) {
	t.Helper()
	words, err := parseBashWords(t, "cat "+raw)
	if err != nil || len(words) != 2 || words[0] != "cat" {
		return "", false
	}
	if shellQuote(words[1]) != raw {
		return "", false
	}
	return words[1], true
}

// shellQuote round-trips every hostile path name and the empty word through bash
// inside a command line (TestShellQuoteRoundTrip covers terminal bytes).
func TestShellQuotePathWords(t *testing.T) {
	for _, s := range append([]string{"", "plain/path.txt"}, hostileNames...) {
		if got := bashWords(t, "x "+shellQuote(s)+" y"); !slices.Equal(got, []string{"x", s, "y"}) {
			t.Errorf("shellQuote(%q) = %s: bash reads %q", s, shellQuote(s), got)
		}
	}
}

// R-2: the trace replay line mangosim exec records (header, report and
// summary) names the trace as one word under any output directory, and pasted
// as printed it replays the recorded failure (exit 1) under every directory
// whose name a terminal shows as it is.
func TestExecReplayLineQuoted(t *testing.T) {
	bin := goldenBuildMangosim(t)
	wasm := buildTestWasm(t, filepath.Join(testWd, classifyDir))
	for _, sub := range append([]string{"plain"}, hostileNames...) {
		out := filepath.Join(t.TempDir(), sub)
		env := map[string]string{"MANGOSIM_SEEDS": "1:1", "MANGOSIM_OUT": out}
		rc, so, rep := runExec(t, classifyDir, wasm, env, "-test.run=^TestFail$")
		if len(rep.Tests) != 1 || len(rep.Tests[0].Seeds) != 1 || rep.Tests[0].Seeds[0].Replay == "" {
			t.Fatalf("%q: exec rc %d, no record\n%s", sub, rc, so)
		}
		rec := rep.Tests[0].Seeds[0]
		if got := bashWords(t, rec.Replay); !slices.Equal(got, []string{"mangosim", "replay", rec.Trace}) {
			t.Errorf("%q: replay line %s: bash reads %q", sub, rec.Replay, got)
		}
		if !strings.Contains(so, "mangosim exec:     replay: "+rec.Replay+"\n") {
			t.Errorf("%q: the summary does not print the replay line %s\n%s", sub, rec.Replay, so)
		}
		raw, err := os.ReadFile(rec.Trace)
		if err != nil {
			t.Fatal(err)
		}
		if h, _, err := host.ReadTraceFile(raw, host.TraceForView); err != nil || h.Replay != rec.Replay {
			t.Errorf("%q: header replay %q, record %q (%v)", sub, h.Replay, rec.Replay, err)
		}
		if termSafe(sub) != sub {
			continue // a header path a terminal acts on is refused by replay itself (host's header check), quoted or not
		}
		c := exec.Command("bash", "-c", rec.Replay)
		c.Dir = t.TempDir()
		c.Env = pasteEnv(bin)
		b, err := c.CombinedOutput()
		prc := 0
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			prc = ee.ExitCode()
		} else if err != nil {
			t.Fatal(err)
		}
		if prc != 1 || !strings.Contains(string(b), "identical trace") {
			t.Errorf("%q: the pasted replay line %s exited %d, want 1 (the recorded failure, identical trace)\n%s", sub, rec.Replay, prc, b)
		}
	}
}

// The summary's shrink hint, fault plan path, fault-surfaced list path and
// closing report path each name their file as one shell word. The run holds
// one test of each kind: TestIgnoresWriteErrors fails on its data (fault-fail,
// not surfaced: it keeps its row, fault plan and shrink hint),
// TestWriteFsyncRead on the error it checks (folded into the fault-surfaced
// line).
func TestExecShrinkHintQuoted(t *testing.T) {
	wasm := faultsFixture(t)
	out := filepath.Join(t.TempDir(), strings.Join(hostileNames, " "))
	env := map[string]string{"MANGOSIM_FAULTS": "disk", "MANGOSIM_FAULT_RATE": "1", "MANGOSIM_SEEDS": "1:12", "MANGOSIM_J": "4", "MANGOSIM_OUT": out}
	rc, so, rep := runExec(t, faultsDir, wasm, env, "-test.run=^Test(WriteFsyncRead|IgnoresWriteErrors)$")
	tt := testByName(rep, "TestIgnoresWriteErrors")
	if tt == nil || tt.Tag != "" || firstSeed(tt, clsFaultFail) == nil {
		t.Fatalf("exec rc %d: no fault-fail seed of TestIgnoresWriteErrors outside the fold\n%s", rc, so)
	}
	rec := firstSeed(tt, clsFaultFail)
	const p = "mangosim exec:     shrink: "
	row := strings.Index(so, "TestIgnoresWriteErrors failing seeds [")
	i := strings.Index(so, p)
	if row < 0 || i < row || strings.Count(so, p) != 1 {
		t.Fatalf("no one shrink hint under the TestIgnoresWriteErrors row\n%s", so)
	}
	line, _, _ := strings.Cut(so[i+len(p):], "\n")
	if got := bashWords(t, line); !slices.Equal(got, []string{"mangosim", "shrink", "-exec", rec.Trace}) {
		t.Errorf("shrink hint %s: bash reads %q, want the trace %q", line, got, rec.Trace)
	}
	wantReport := filepath.Join(execPkgOut(t, out, faultsDir), "report.md")
	if wf := testByName(rep, "TestWriteFsyncRead"); wf == nil || wf.Tag != tagFaultSurfaced {
		t.Fatalf("TestWriteFsyncRead: %+v, want fault-fail (fault-surfaced)\n%s", wf, so)
	}
	const l = "; list: "
	j := strings.Index(so, l)
	if j < 0 {
		t.Fatalf("no fault-surfaced list line\n%s", so)
	}
	list, _, _ := strings.Cut(so[j+len(l):], "\n")
	if got := bashWords(t, "cat "+list); !slices.Equal(got, []string{"cat", wantReport}) {
		t.Errorf("fault-surfaced list path %s: bash reads %q, want the report %q", list, got, wantReport)
	}
	if md, err := os.ReadFile(wantReport); err != nil || !strings.Contains(string(md), "TestWriteFsyncRead [") {
		t.Errorf("the listed report does not name the folded test (%v)\n%s", err, md)
	}
	t.Run("fault_plan", func(t *testing.T) {
		fp := fmt.Sprintf("mangosim exec:     seed %d fault plan ", rec.Seed)
		fi := strings.Index(so, fp)
		if fi < row || strings.Count(so, fp) != 1 {
			t.Fatalf("no one fault plan line under the TestIgnoresWriteErrors row\n%s", so)
		}
		fline, _, _ := strings.Cut(so[fi+len(fp):], "\n")
		plan, ok := strings.CutSuffix(fline, " ("+rec.FaultKinds+")")
		if !ok {
			t.Fatalf("fault plan line %q does not end with (%s)", fline, rec.FaultKinds)
		}
		if got := bashWords(t, "cat "+plan); !slices.Equal(got, []string{"cat", rec.FaultPlan}) {
			t.Errorf("fault plan path %s: bash reads %q, want %q", plan, got, rec.FaultPlan)
		}
		if _, err := os.Stat(rec.FaultPlan); err != nil {
			t.Errorf("fault plan %q does not exist: %v", rec.FaultPlan, err)
		}
	})
	t.Run("report", func(t *testing.T) {
		const r = "\nmangosim exec: report "
		k := strings.Index(so, r)
		if k < 0 {
			t.Fatalf("no report line\n%s", so)
		}
		report, _, _ := strings.Cut(so[k+len(r):], "\n")
		if got := bashWords(t, "cat "+report); !slices.Equal(got, []string{"cat", wantReport}) {
			t.Errorf("report path %s: bash reads %q, want %q", report, got, wantReport)
		}
	})
}

// R-2's sibling: a fork trace's header replay line, and the -from refusal
// that points at it, name the fork file as one word.
func TestForkReplayLineQuoted(t *testing.T) {
	wasmPath, wasm := buildRaft(t)
	trace, _ := seedTrace(t, wasm, 2, 3, 6*time.Second)
	dir := filepath.Join(t.TempDir(), strings.Join(hostileNames, " "))
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if rc, so, se := replayArgs(t, wasmPath, "-from", trace, "-at", "2s", "-branch", "1:1", "-out", dir); rc != 0 && rc != 1 {
		t.Fatalf("-branch: rc=%d\n%s\n%s", rc, so, se)
	}
	f := filepath.Join(dir, forkFileName(2, 2*time.Second, 1))
	raw, err := os.ReadFile(f)
	if err != nil {
		t.Fatal(err)
	}
	h, _, err := host.ReadTraceFile(raw, host.TraceForView)
	if err != nil {
		t.Fatal(err)
	}
	if got := bashWords(t, h.Replay); !slices.Equal(got, []string{"mangosim", "replay", f}) {
		t.Errorf("fork header replay %s: bash reads %q, want the fork %q", h.Replay, got, f)
	}
	rc, _, se := replayArgs(t, wasmPath, "-from", f, "-at", "2s")
	const p = "use the fork's own header: "
	i := strings.Index(se, p)
	if rc != 2 || i < 0 {
		t.Fatalf("-from a fork: rc=%d, want 2 and the hint\n%s", rc, se)
	}
	line, _, _ := strings.Cut(se[i+len(p):], "\n")
	if got := bashWords(t, line); !slices.Equal(got, []string{"mangosim", "replay", f}) {
		t.Errorf("-from hint %s: bash reads %q, want the fork %q", line, got, f)
	}
}

// mangosim test's view hints (a violating and an inconclusive seed) name the
// trace as one word whatever -out is.
func TestSummarizeViewLineQuoted(t *testing.T) {
	out := t.TempDir()
	for _, seed := range []string{"2", "7"} {
		os.MkdirAll(filepath.Join(out, "svc", "fail", seed), 0o755)
	}
	os.WriteFile(filepath.Join(out, "svc", "shard.json"), []byte(`{"runs":10,"seed_from":1,"seed_to":10,"bad_seeds":[7],"inconclusive_seeds":[2],"wall_seconds":1}`), 0o644)
	os.WriteFile(filepath.Join(out, "svc", "fail", "7", "faults.json"), []byte(`{"violations":["x"],"replay":"go test ./svc"}`), 0o644)
	os.WriteFile(filepath.Join(out, "svc", "fail", "2", "faults.json"), []byte(`{"inconclusive":["y"],"replay":"go test ./svc"}`), 0o644)
	shown := strings.Join(hostileNames, " ")
	var w strings.Builder
	summarize(&w, out, shown, time.Now().Add(-time.Minute), 0)
	var got [][]string
	for _, l := range strings.Split(w.String(), "\n") {
		if _, line, ok := strings.Cut(l, "view:   "); ok {
			got = append(got, bashWords(t, line))
		}
	}
	want := [][]string{
		{"mangosim", "view", shown + "/svc/fail/2/trace.txt"},
		{"mangosim", "view", shown + "/svc/fail/7/trace.txt"},
	}
	if !slices.EqualFunc(got, want, slices.Equal) {
		t.Errorf("view lines read by bash: %q, want %q\n%s", got, want, w.String())
	}
}

// R-3, the reader's side: parseSimReplay reads the quoting sim.Run writes
// (shq: single quotes, and a quote inside them closed, escaped and reopened)
// exactly as bash does, for a pattern holding each hostile name and for a quoted package.
func TestParseSimReplayHostile(t *testing.T) {
	for _, c := range []struct{ line, pkg, run string }{
		{`MANGOSIM_REPLAY=t go test ./a -run '^TestA$/^it'\''s$' -count=1`, "./a", `^TestA$/^it's$`},
		{`MANGOSIM_REPLAY=t go test ./a -run '^TestA$/^q"uote \$x \\b	t$' -count=1`, "./a", "^TestA$/^q\"uote \\$x \\\\b\tt$"},
		{`MANGOSIM_REPLAY='/a b/t' go test './it'\''s dir' -run '^TestA$/^$' -count=1`, "./it's dir", "^TestA$/^$"},
	} {
		_, pkg, run, err := parseSimReplay(c.line)
		if err != nil || pkg != c.pkg || run != c.run {
			t.Errorf("parseSimReplay(%s) = %q %q %v, want %q %q", c.line, pkg, run, err, c.pkg, c.run)
		}
		w, err := shellWords(c.line)
		if b := bashWords(t, c.line); err != nil || !slices.Equal(w, b) {
			t.Errorf("shellWords(%s) = %q %v; bash reads %q", c.line, w, err, b)
		}
	}
}
