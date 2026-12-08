package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/viewer"
)

// wantExecSource is what an exec trace's Recorded.Source says: spelled here
// so the test does not read the constant it pins.
const wantExecSource = "the test binary's output"

// wantExecNoVerdictNote is what an exec trace with no verdict line records
// (view_record.go execNoVerdictNote): spelled here so the test does not read
// the constant it pins.
const wantExecNoVerdictNote = "the test binary's output holds no verdict line (no --- FAIL: and no panic: at the start of a line); exec's class for the run is in its report, not in the trace"

// viewExecPage views trace and cuts the model out of the page.
func viewExecPage(t *testing.T, trace string) *viewer.Model {
	t.Helper()
	out := filepath.Join(t.TempDir(), "page.html")
	var so, se bytes.Buffer
	if rc := viewCmd([]string{"-o", out, trace}, &so, &se); rc != 0 {
		t.Fatalf("view: rc=%d %s%s", rc, so.String(), se.String())
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	return pageModel(t, string(b))
}

// runHits returns the page's hits the run recorded.
func runHits(m *viewer.Model) []viewer.Hit {
	var out []viewer.Hit
	for _, h := range m.Hits {
		if h.Src == "run" {
			out = append(out, h)
		}
	}
	return out
}

// execHdr is an exec run's trace header (host.Header.Exec).
const execHdr = `# mangosim-trace-header {"seed":3,"exec":{"test":"TestX","pkg":"example.com/pkg"}}`

// TestViewExecHitsUnit: the exec branch of readRecorded reads the test
// binary's verdict lines out of a trace through exec's own reader, one hit
// per --- FAIL: <test> and one per panic: line, and nothing else. A t.Log
// line that quotes a verdict is the test's own text, framed (^O) or plain,
// and never a hit; a child guest's output ("n0.0/p4", host/proc.go) is not
// the verdict either; a trace without the header's exec field takes the
// faults.json path and records nothing.
func TestViewExecHitsUnit(t *testing.T) {
	cases := []struct {
		name   string
		hdr    string   // the trace's header line, "" = none
		glines []string // the trace's lines after the spawn
		want   []string // the run hits' text prefixes, in order; nil = none
		lines  [][]int  // their RecordedHit.Lines
		state  string   // the page's run-record state
		inc    bool     // the record carries wantExecNoVerdictNote (no verdict line)
		class  string   // exec's final class for the trace (classify); "" = not asserted
		test   string   // the exec header's test name, for the classify call; "" = TestX
		marks  bool     // the guest's testing escapes marker bytes (guestErrMarks)
	}{
		{
			name: "framed fail",
			hdr:  execHdr,
			test: "TestX",
			glines: []string{
				`0.000000000 n0.0  | ` + "\x16" + `=== RUN   TestX`,
				`0.100000000 n0.0  | ` + "\x0f" + `    x_test.go:19: saw --- FAIL: TestX (0.1s)` + "\x0e",
				`0.200000000 n0.0  | ` + "\x16" + `--- FAIL: TestX (0.2s)`,
				`0.200000000 n0.0  exit 1`,
			},
			want:  []string{"--- FAIL: TestX (0.2s)"},
			lines: [][]int{{2, 3, 4}},
			state: "failed",
			class: clsFail,
			marks: true,
		},
		{
			name: "panic then framed fail",
			hdr:  execHdr,
			test: "TestP",
			glines: []string{
				`0.000000000 n0.0  | ` + "\x16" + `=== RUN   TestP`,
				`0.100000000 n0.0  | panic: assignment to entry in nil map`,
				`0.200000000 n0.0  | ` + "\x16" + `--- FAIL: TestP (0.2s)`,
				`0.200000000 n0.0  exit 2`,
			},
			want:  []string{"panic: assignment to entry in nil map", "--- FAIL: TestP (0.2s)"},
			lines: [][]int{{3}, {2, 3, 4}},
			state: "failed",
			class: clsFail,
			marks: true,
		},
		{
			name: "subtest and parent verdicts",
			hdr:  execHdr,
			test: "TestParent",
			glines: []string{
				`0.000000000 n0.0  | ` + "\x16" + `=== RUN   TestParent`,
				`0.100000000 n0.0  | ` + "\x16" + `=== RUN   TestParent/Bad`,
				`0.200000000 n0.0  | ` + "\x0f" + `    p_test.go:8: bad subtest ran` + "\x0e",
				`0.300000000 n0.0  | ` + "\x16" + `--- FAIL: TestParent/Bad (0.3s)`,
				`0.400000000 n0.0  | ` + "\x16" + `--- FAIL: TestParent (0.4s)`,
			},
			want:  []string{"--- FAIL: TestParent/Bad (0.3s)", "--- FAIL: TestParent (0.4s)"},
			lines: [][]int{{3, 4, 5}, {2, 3, 4, 5, 6}},
			state: "failed",
			class: clsFail,
			marks: true,
		},
		{
			name: "plain stream",
			hdr:  execHdr,
			test: "TestY",
			glines: []string{
				`0.000000000 n0.0  | === RUN   TestY`,
				`0.100000000 n0.0  |     y_test.go:12: note: --- FAIL: TestY (0.1s)`,
				`0.200000000 n0.0  | --- FAIL: TestY (0.2s)`,
			},
			want:  []string{"--- FAIL: TestY (0.2s)"},
			lines: [][]int{{2, 3, 4}},
			state: "failed",
			class: clsFail,
		},
		{
			// An indented subtest verdict on a plain stream (-test.v=true
			// prints a subtest's --- FAIL under its parent's indent):
			// TrimLeft before the match, as scanVerdict reads the line.
			name: "plain stream, indented subtest verdict",
			hdr:  execHdr,
			test: "TestW",
			glines: []string{
				`0.000000000 n0.0  | === RUN   TestW`,
				`0.100000000 n0.0  | === RUN   TestW/Bad`,
				`0.200000000 n0.0  |     w_test.go:9: bad`,
				`0.300000000 n0.0  |     --- FAIL: TestW/Bad (0.3s)`,
				`0.400000000 n0.0  | --- FAIL: TestW (0.4s)`,
			},
			want:  []string{"--- FAIL: TestW/Bad (0.3s)", "--- FAIL: TestW (0.4s)"},
			lines: [][]int{{3, 4, 5}, {2, 3, 4, 5, 6}},
			state: "failed",
			class: clsFail,
		},
		{
			// Review 1872-r1's repro 1: a deadlocked binary (exit 2, no
			// verdict line). Exec classes the run fail ("exit 2 without a
			// verdict for the test"); the page never reads clean — the record
			// is inconclusive, with the note pointing at exec's report.
			name: "deadlock, exit 2, no verdict",
			hdr:  execHdr,
			test: "TestD",
			glines: []string{
				`0.000000000 n0.0  | ` + "\x16" + `=== RUN   TestD`,
				`0.100000000 n0.0  | fatal error: all goroutines are asleep - deadlock!`,
				`0.200000000 n0.0  exit 2`,
			},
			state: "inconclusive",
			inc:   true,
			class: clsFail,
		},
		{
			// Review 1872-r1's repro 2: os.Exit(1) (or log.Fatal) with no
			// verdict: exec classes fail, the page never reads clean.
			name: "os.Exit(1), no verdict",
			hdr:  execHdr,
			test: "TestZ",
			glines: []string{
				`0.000000000 n0.0  | ` + "\x16" + `=== RUN   TestZ`,
				`0.200000000 n0.0  exit 1`,
			},
			state: "inconclusive",
			inc:   true,
			class: clsFail,
		},
		{
			// Review 1872-r1's repro 3: the guest's output joined to the
			// verdict on a plain stream. Exec's classifier reads the failure
			// anywhere in a line (failText) and classes fail; the page's hit
			// rule is a verdict at the text's start, so no hit — and never a
			// clean record.
			name: "output joined to the verdict, plain stream",
			hdr:  execHdr,
			test: "TestJ",
			glines: []string{
				`0.000000000 n0.0  | === RUN   TestJ`,
				`0.100000000 n0.0  | progress: 1--- FAIL: TestJ (0.1s)`,
				`0.200000000 n0.0  exit 1`,
			},
			state: "inconclusive",
			inc:   true,
			class: clsFail,
		},
		{
			// A wasm trap or runtime abort before the test prints anything:
			// the trace holds the spawn and the host's exit line only. Exec
			// classes it fail; the page reads it inconclusive with the note,
			// never clean (review 1872-r2, R2-1).
			name:   "no guest output at all",
			hdr:    execHdr,
			test:   "TestT",
			glines: []string{`0.200000000 n0.0  exit 2`},
			state:  "inconclusive",
			inc:    true,
			class:  clsFail,
		},
		{
			// The only output is a child guest's: not the test's verdict.
			name: "only a child guest's output",
			hdr:  execHdr,
			test: "TestT",
			glines: []string{
				`0.100000000 n0.0/p4  | --- FAIL: TestHelper (0.1s)`,
				`0.200000000 n0.0  exit 2`,
			},
			state: "inconclusive",
			inc:   true,
			class: clsFail,
		},
		{
			name: "child guest is not the verdict",
			hdr:  execHdr,
			test: "TestMain",
			glines: []string{
				`0.000000000 n0.0  | ` + "\x16" + `=== RUN   TestMain`,
				`0.100000000 n0.0/p4  | --- FAIL: TestHelper (0.1s)`,
				`0.200000000 n0.0  | ` + "\x16" + `--- FAIL: TestMain (0.2s)`,
			},
			want:  []string{"--- FAIL: TestMain (0.2s)"},
			lines: [][]int{{2, 4}},
			state: "failed",
			class: clsFail,
			marks: true,
		},
		{
			name:  "no exec field in the header",
			hdr:   `# mangosim-trace-header {"seed":3}`,
			state: "none",
		},
		{name: "no header", state: "none"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			in, out := filepath.Join(dir, "trace.txt"), filepath.Join(dir, "trace.html")
			ls := []string{}
			if c.hdr != "" {
				ls = append(ls, c.hdr)
			}
			ls = append(ls, "0.000000000 n0.0  spawn")
			ls = append(ls, c.glines...)
			ls = append(ls, "9.000000000 sim   stop")
			trace := []byte(strings.Join(ls, "\n") + "\n")
			if err := os.WriteFile(in, trace, 0o644); err != nil {
				t.Fatal(err)
			}
			if c.class != "" {
				// Exec's own final class for the same trace: the page is
				// checked against it below, the way the E2E flows are.
				if got := classify(errMarks(c.marks), c.test, &host.Result{Trace: trace}, nil, "0s", "0s").Class; got != c.class {
					t.Fatalf("exec's class %q, want %q", got, c.class)
				}
			}
			var so, se bytes.Buffer
			if rc := viewCmd([]string{"-o", out, in}, &so, &se); rc != 0 {
				t.Fatalf("view: rc=%d %s%s", rc, so.String(), se.String())
			}
			b, err := os.ReadFile(out)
			if err != nil {
				t.Fatal(err)
			}
			m := pageModel(t, string(b))
			if c.hdr == execHdr && m.Run.State == "clean" {
				t.Errorf("state %q: an exec trace never reads clean (exec writes one only for a run that did not pass)", m.Run.State)
			}
			if m.Run.State != c.state {
				t.Errorf("state %q, want %q", m.Run.State, c.state)
			}
			if c.state == "failed" && m.Run.Source != wantExecSource {
				t.Errorf("source %q, want %q", m.Run.Source, wantExecSource)
			}
			if got := len(m.Run.Inconclusive) > 0; got != c.inc {
				t.Errorf("inconclusive note %v (%q), want inc %v", got, m.Run.Inconclusive, c.inc)
			}
			if c.inc && (len(m.Run.Inconclusive) != 1 || m.Run.Inconclusive[0] != wantExecNoVerdictNote) {
				t.Errorf("inconclusive notes %q, want [%q]", m.Run.Inconclusive, wantExecNoVerdictNote)
			}
			got := runHits(m)
			if len(got) != len(c.want) {
				t.Fatalf("%d run hits (%v), want %d", len(got), got, len(c.want))
			}
			for i, h := range got {
				if !strings.HasPrefix(h.Msg, c.want[i]) {
					t.Errorf("hit %d = %q, want it to start %q", i, h.Msg, c.want[i])
				}
				if fmt.Sprint(h.Lines) != fmt.Sprint(c.lines[i]) {
					t.Errorf("hit %d (%q) lines %v, want %v", i, h.Msg, h.Lines, c.lines[i])
				}
			}
		})
	}
}

// TestViewExecFailE2E: the user's path of docs/exec.md end to end. mangosim
// exec runs the classify fixture (one test per class); the page of every
// recorded trace is checked against exec's final class for the run: a trace
// reads failed (the verdict lines are run hits) or inconclusive (no verdict
// line; exec's class is in its report), never clean, and failed only for a
// class that is a failure. A --- FAIL or a panic line in the classifier's
// reading is a run hit in the page. TestFail's page is asserted in full: one
// run hit, the test's output lines above the verdict and the verdict itself,
// the marks on them flagged.
func TestViewExecFailE2E(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a wasm guest and runs mangosim exec")
	}
	t.Setenv("GOTMPDIR", filepath.Clean(t.TempDir())) // see TestMangosimTestEndToEnd
	wasm := buildTestWasm(t, classifyDir)
	wasmB, err := os.ReadFile(wasm)
	if err != nil {
		t.Fatal(err)
	}
	rc, out, rep := runExec(t, classifyDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:1", "MANGOSIM_TIMEOUT": "3s", "MANGOSIM_J": "4"})
	if rc != 1 {
		t.Fatalf("exec: rc=%d, want 1\n%s", rc, out)
	}
	seen := 0
	for _, tt := range rep.Tests {
		if tt.Name == "" || tt.Name[0] == '(' {
			continue
		}
		for _, r := range tt.Seeds {
			if r.Trace == "" {
				// A pass writes no trace; neither does a timeout (the run was
				// stopped before a verdict).
				if r.Class != clsPass && r.Class != clsTimeout {
					t.Errorf("%s seed %d (%s): no trace", tt.Name, r.Seed, r.Class)
				}
				continue
			}
			seen++
			// exec's own reading of the same trace: its classifier's inputs.
			b, err := os.ReadFile(r.Trace)
			if err != nil {
				t.Fatal(err)
			}
			g, _, _, _, _ := guestLines(b)
			_, _, panicLine, _ := scanVerdict(guestErrMarks(wasmB), tt.Name, g.asWritten())
			m := viewExecPage(t, r.Trace)
			hits := runHits(m)
			var failHit, panicHit bool
			for _, h := range hits {
				failHit = failHit || strings.Contains(h.Msg, "--- FAIL: ")
				panicHit = panicHit || strings.HasPrefix(h.Msg, "panic: ")
			}
			// The page is checked against exec's final class (r.Class), not
			// against the classifier's verdict reading: a trace exists only
			// for a run that did not pass, so its record reads failed (the
			// verdict lines are on the page) or inconclusive (execNoVerdictNote:
			// no verdict line, exec's class is in its report) — never clean,
			// and failed only for a class that is a failure.
			if m.Run.State != "failed" && m.Run.State != "inconclusive" {
				t.Errorf("%s seed %d (%s): run-record state %q, want failed or inconclusive", tt.Name, r.Seed, r.Class, m.Run.State)
			}
			if m.Run.State == "inconclusive" && (len(m.Run.Inconclusive) != 1 || m.Run.Inconclusive[0] != wantExecNoVerdictNote) {
				t.Errorf("%s seed %d (%s): inconclusive notes %q, want [%q]", tt.Name, r.Seed, r.Class, m.Run.Inconclusive, wantExecNoVerdictNote)
			}
			if got := failHit; got != (m.Run.State == "failed") {
				t.Errorf("%s seed %d (%s): page FAIL hit %v with run-record state %q", tt.Name, r.Seed, r.Class, got, m.Run.State)
			}
			if failClass := r.Class == clsFail || r.Class == clsFaultFail; m.Run.State == "failed" && !failClass {
				t.Errorf("%s seed %d: page reads failed, exec's class is %q", tt.Name, r.Seed, r.Class)
			}
			if got, want := panicHit, panicLine != ""; got != want {
				t.Errorf("%s seed %d: page panic hit %v, exec's classifier panic line %q", tt.Name, r.Seed, got, panicLine)
			}
			if tt.Name != "TestFail" {
				continue
			}
			if m.Run.State != "failed" || m.Run.Source != wantExecSource || m.Run.Violations != 1 {
				t.Fatalf("TestFail: run record %+v", m.Run)
			}
			if len(hits) != 1 || !strings.HasPrefix(hits[0].Msg, "--- FAIL: TestFail (") {
				t.Fatalf("TestFail: hits %v", hits)
			}
			h := hits[0]
			if len(h.Lines) < 2 || !strings.Contains(m.Lines[h.Lines[len(h.Lines)-1]], "--- FAIL: TestFail") {
				t.Errorf("TestFail: hit lines %v, want the test's output and the verdict", h.Lines)
			}
			nLog := 0
			for _, l := range h.Lines {
				if !strings.Contains(m.Lines[l], "| ") {
					t.Errorf("hit line %d is %q, not guest output", l, m.Lines[l])
				}
				if strings.Contains(m.Lines[l], "classify_test.go:") {
					nLog++
				}
			}
			if nLog != 1 {
				t.Errorf("the test's log line is %d of the hit's lines %v", nLog, h.Lines)
			}
			flagged := false
			for _, k := range m.Marks {
				for _, l := range h.Lines {
					if k.Line == l && k.Hit {
						flagged = true
					}
				}
			}
			if !flagged {
				t.Errorf("no mark on the hit's lines %v carries hit", h.Lines)
			}
		}
	}
	if seen < 5 {
		t.Errorf("%d traces viewed, want the fixture's failures, skip and timeout", seen)
	}
}

// TestViewExecSubtestE2E: the subtests fixture's page carries both verdicts
// the test binary printed, the failing subtest's and its parent's, each with
// its own lines.
func TestViewExecSubtestE2E(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a wasm guest and runs mangosim exec")
	}
	t.Setenv("GOTMPDIR", filepath.Clean(t.TempDir()))
	wasm := buildTestWasm(t, "testdata/exec/subtests")
	rc, out, rep := runExec(t, "testdata/exec/subtests", wasm, map[string]string{"MANGOSIM_SEEDS": "1:1", "MANGOSIM_J": "4"})
	if rc != 1 {
		t.Fatalf("exec: rc=%d, want 1\n%s", rc, out)
	}
	var trace string
	for _, tt := range rep.Tests {
		for _, r := range tt.Seeds {
			if tt.Name == "TestParent" && r.Class == clsFail {
				trace = r.Trace
			}
		}
	}
	if trace == "" {
		t.Fatalf("TestParent wrote no failing trace:\n%s", out)
	}
	m := viewExecPage(t, trace)
	var msgs []string
	for _, h := range runHits(m) {
		msgs = append(msgs, h.Msg)
	}
	want := 2 // --- FAIL: TestParent/Bad and --- FAIL: TestParent
	if len(msgs) != want {
		t.Fatalf("%d run hits %q, want %d", len(msgs), msgs, want)
	}
	if !strings.HasPrefix(msgs[0], "--- FAIL: TestParent/Bad") || !strings.HasPrefix(msgs[1], "--- FAIL: TestParent (") {
		t.Errorf("hits %q, want the subtest's verdict then the parent's", msgs)
	}
}
