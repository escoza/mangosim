package main

// TestExecVerdictReader replaces internal/codecheck's name-and-bytes pin of
// the exec branch of readRecorded (review 1872-r1): counting names and marker
// literals let two second readers of the framing bytes survive it. This test
// runs the reader itself — execRecorded, through readRecorded — beside exec's
// own classifier (guestLines, scanVerdict, classify) over one corpus of
// generated traces, and requires them to agree where their contracts meet:
//
//   - a panic hit exactly when the classifier's panicLine is set (both read
//     "panic: " at the raw line's start, so a line quoting panic mid-line is
//     no hit);
//   - a FAIL hit for the run's test only when the classifier reads the run
//     as failed (its verdict, or its failed-early signal, which reads the
//     failure anywhere in a line);
//   - a classifier verdict of FAIL for the run's test always a FAIL hit (an
//     indented subtest's verdict on a plain stream included);
//   - exec's final class for the trace (classify) is what the page's record
//     reads: failed with the verdict lines as hits, otherwise inconclusive
//     with execNoVerdictNote — an exec trace never reads clean, and its
//     framing is plainFrame's (plainOut's ground truth, which
//     TestPlainOutEscMarks pins), never a second reader's.
//
// The corpus is two parts. A set of hand-built rows pins one real shape each
// (the r1 repros: a deadlock, os.Exit(1), output joined to a verdict; a
// wasm trap that prints nothing; a child guest's output only; an indented
// subtest verdict; a name that starts with another test's name). The rest is
// generated as a product (execProbes x execStreams): the probe line's kind
// (a framed --- FAIL verdict behind raw output or the guest's own ^V and a
// run of 0-3 ^[; a plain verdict indented 0, 4 or 8 spaces; a panic: line
// indented 0, 4 or 8 spaces, one joined to a frame, and "panic: " after a
// frame or a ^O, which is no panic line; a t.Log line quoting a verdict or a
// panic, behind 0-3 ^[ before its ^O), the stream's framing
// (the === RUN line framed or plain), raw output lines before the first
// frame (0 or 1), and the probe's position (before or after the RUN line).
// The expectation of each cell is wantExecHits, written from plainFrame's
// and plainClean's reading and the verdict rule alone, never the reader's
// own code.
//

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/viewer"
)

// execHdrFor is an exec trace's header naming test.
func execHdrFor(test string) string {
	return `# mangosim-trace-header {"seed":3,"exec":{"test":"` + test + `","pkg":"example.com/pkg"}}`
}

// execVerdictCase is one corpus trace: the guest's output lines (after the
// spawn, as written after "| "), the guest's error marks (guestErrMarks),
// exec's final class for the trace, and the run hits the page must record.
type execVerdictCase struct {
	name   string
	glines []string
	marks  errMarks
	test   string
	class  string
	hits   []string // the RecordedHit texts, in order; nil = none
	lines  [][]int  // their RecordedHit.Lines, where the hit's section matters
	// wider: exec's scanVerdict reads a FAIL verdict from a line the page does
	// not take as testing's (it trims any leading spaces on a framed stream
	// and reads the frame inside a panic line), because it fails closed. The
	// page follows plainFrame, so the verdict-without-hit parity is skipped;
	// the state and note checks still run, so the page never reads clean.
	wider bool
}

// failLine is a framed --- FAIL verdict for test.
func failLine(test, at string) string {
	return at + `n0.0  | ` + frame + `--- FAIL: ` + test + ` (0.1s)`
}

func TestExecVerdictReader(t *testing.T) {
	cases := []execVerdictCase{
		{
			name: "framed fail",
			glines: []string{
				`0.000000000 n0.0  | ` + frame + `=== RUN   TestA`,
				`0.100000000 n0.0  | ` + errB + `    a_test.go:5: boom` + errE,
				failLine("TestA", `0.200000000 `),
				`0.200000000 n0.0  exit 1`,
			},
			marks: errMarks(true),
			test:  "TestA",
			class: clsFail,
			hits:  []string{"--- FAIL: TestA (0.1s)"},
		},
		{
			// Plain -v prints a subtest's verdict under its parent's indent:
			// execVerdict trims the plain line's leading spaces, scanVerdict's
			// own read, so the verdict is a hit and the classifier's verdict
			// for the parent agrees.
			name: "plain stream, indented subtest verdict",
			glines: []string{
				`0.000000000 n0.0  | === RUN   TestA`,
				`0.100000000 n0.0  | === RUN   TestA/sub`,
				`0.200000000 n0.0  |     a_test.go:9: bad`,
				`0.300000000 n0.0  |     --- FAIL: TestA/sub (0.3s)`,
				`0.400000000 n0.0  | --- FAIL: TestA (0.4s)`,
			},
			test:  "TestA",
			class: clsFail,
			hits:  []string{"--- FAIL: TestA/sub (0.3s)", "--- FAIL: TestA (0.4s)"},
		},
		{
			name: "panic at the start of a line",
			glines: []string{
				`0.000000000 n0.0  | ` + frame + `=== RUN   TestP`,
				`0.100000000 n0.0  | panic: assignment to entry in nil map`,
				failLine("TestP", `0.200000000 `),
				`0.200000000 n0.0  exit 2`,
			},
			marks: errMarks(true),
			test:  "TestP",
			class: clsFail,
			hits:  []string{"panic: assignment to entry in nil map", "--- FAIL: TestP (0.1s)"},
		},
		{
			// A log line quoting panic mid-line is the test's own text: the
			// panic rule reads the raw line's start, the classifier's
			// panicLine with it.
			name: "panic quoted mid-line is no hit",
			glines: []string{
				`0.000000000 n0.0  | ` + frame + `=== RUN   TestQ`,
				`0.100000000 n0.0  | ` + errB + `    q_test.go:4: recovered panic: nil map` + errE,
				failLine("TestQ", `0.200000000 `),
				`0.200000000 n0.0  exit 1`,
			},
			marks: errMarks(true),
			test:  "TestQ",
			class: clsFail,
			hits:  []string{"--- FAIL: TestQ (0.1s)"},
		},
		{
			// An unframed line on a framed stream is raw output, not a
			// verdict: testing framed this stream, and this line it did not
			// write (a fmt.Println of verdict-shaped text).
			name: "unframed verdict-shaped line on a framed stream",
			glines: []string{
				`0.000000000 n0.0  | ` + frame + `=== RUN   TestR`,
				`0.100000000 n0.0  | --- FAIL: TestFake (0.0s)`,
				failLine("TestR", `0.200000000 `),
				`0.200000000 n0.0  exit 1`,
			},
			marks: errMarks(true),
			test:  "TestR",
			class: clsFail,
			hits:  []string{"--- FAIL: TestR (0.1s)"},
		},
		{
			// The guest's own ^V, which testing escaped (^[ ^V), keeps the
			// stream plain (plainFrame reads the pair as an escape): the
			// plain verdict lines after it are hits.
			name: "escaped marker byte keeps a plain stream plain",
			glines: []string{
				`0.000000000 n0.0  | === RUN   TestE`,
				`0.100000000 n0.0  | x ` + esc + frame + ` y_test.go:1: own verdict byte`,
				`0.200000000 n0.0  | --- FAIL: TestE (0.1s)`,
				`0.200000000 n0.0  exit 1`,
			},
			test:  "TestE",
			class: clsFail,
			hits:  []string{"--- FAIL: TestE (0.1s)"},
		},
		{
			// The test's own text after the frame is read as plainOut reads
			// it (plainClean): a doubled ^[ is the test's one ^[, in a
			// verdict's tail and in a panic line alike.
			name: "escaped ^[ in the verdict's tail is unescaped",
			glines: []string{
				`0.000000000 n0.0  | ` + frame + `=== RUN   TestK`,
				`0.100000000 n0.0  | panic: k` + esc + esc + `p`,
				`0.100000000 n0.0  | ` + frame + `--- FAIL: TestK (0.1s) k` + esc + esc + `v`,
				`0.200000000 n0.0  exit 2`,
			},
			marks: errMarks(true),
			test:  "TestK",
			class: clsFail,
			hits:  []string{"panic: k" + esc + "p", "--- FAIL: TestK (0.1s) k" + esc + "v"},
		},
		{
			// execRunStart's section boundary: TestAB starts at its own
			// === RUN, never at TestA's (a name that starts with another
			// test's name is not its subtest).
			name: "TestAB is not TestA's section",
			glines: []string{
				`0.000000000 n0.0  | ` + frame + `=== RUN   TestA`,
				`0.100000000 n0.0  | ` + frame + `=== PAUSE TestA`,
				`0.100000000 n0.0  | ` + frame + `=== CONT  TestA`,
				`0.100000000 n0.0  | ` + frame + `=== RUN   TestAB`,
				failLine("TestAB", `0.200000000 `),
				`0.200000000 n0.0  exit 1`,
			},
			marks: errMarks(true),
			test:  "TestAB",
			class: clsFail,
			hits:  []string{"--- FAIL: TestAB (0.1s)"},
			lines: [][]int{{5, 6}},
		},
		{
			// A verdict whose own === RUN is not in the output (a name that
			// starts with another test's name is still not its subtest): the
			// hit holds its own line only, never TestA's section.
			name: "TestAB with only TestA's RUN above it",
			glines: []string{
				`0.000000000 n0.0  | ` + frame + `=== RUN   TestA`,
				failLine("TestAB", `0.200000000 `),
				`0.200000000 n0.0  exit 1`,
			},
			marks: errMarks(true),
			test:  "TestAB",
			class: clsFail,
			hits:  []string{"--- FAIL: TestAB (0.1s)"},
			lines: [][]int{{3}},
		},
		{
			// Output joined to the verdict on a plain stream: the classifier
			// reads the failure anywhere in the line (failText) and classes
			// fail; the page's verdict rule reads the text's start, so no
			// hit — the record reads inconclusive, never clean.
			name: "output joined to the verdict",
			glines: []string{
				`0.000000000 n0.0  | === RUN   TestJ`,
				`0.100000000 n0.0  | progress: 1--- FAIL: TestJ (0.1s)`,
				`0.200000000 n0.0  exit 1`,
			},
			test:  "TestJ",
			class: clsFail,
			hits:  nil,
		},
		{
			// Review 1872-r1's repro 1: a deadlocked binary, exit 2, no
			// verdict line: exec classes fail, the page never reads clean.
			name: "deadlock, exit 2, no verdict",
			glines: []string{
				`0.000000000 n0.0  | ` + frame + `=== RUN   TestD`,
				`0.100000000 n0.0  | fatal error: all goroutines are asleep - deadlock!`,
				`0.200000000 n0.0  exit 2`,
			},
			test:  "TestD",
			class: clsFail,
			hits:  nil,
		},
		{
			// Review 1872-r1's repro 2: os.Exit(1) (or log.Fatal) with no
			// verdict: exec classes fail, the page never reads clean.
			name: "os.Exit(1), no verdict",
			glines: []string{
				`0.000000000 n0.0  | ` + frame + `=== RUN   TestZ`,
				`0.200000000 n0.0  exit 1`,
			},
			test:  "TestZ",
			class: clsFail,
			hits:  nil,
		},
		{
			// A wasm trap or runtime abort before the test prints anything
			// leaves only the spawn and the host's exit line: no guest output
			// line at all. Exec classes it fail; the page reads it
			// inconclusive with the note, never clean (review 1872-r2, R2-1).
			name:   "no guest output at all",
			glines: []string{`0.200000000 n0.0  exit 2`},
			test:   "TestT",
			class:  clsFail,
		},
		{
			// The only output is a child guest's ("n0.0/p4"): not the test's
			// verdict, so the node's own output is empty (review 1872-r2, R2-1).
			name: "only a child guest's output",
			glines: []string{
				`0.100000000 n0.0/p4  | --- FAIL: TestHelper (0.1s)`,
				`0.100000000 n0.0/p4  | panic: helper`,
				`0.200000000 n0.0  exit 2`,
			},
			test:  "TestT",
			class: clsFail,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			runExecVerdictCase(t, c)
		})
	}

	// The generated product: every probe line in every stream shape.
	for _, st := range execStreams() {
		for _, p := range execProbes() {
			texts := st.texts(p.line)
			want := wantExecHits(texts)
			framed := false
			for _, l := range texts {
				framed = framed || plainFrame(l) >= 0
			}
			glines := make([]string, 0, len(texts)+1)
			for i, l := range texts {
				glines = append(glines, fmt.Sprintf("0.%03d000000 n0.0  | %s", i+1, l))
			}
			glines = append(glines, "0.900000000 n0.0  exit 1")
			t.Run("gen/"+st.name+"/"+p.name, func(t *testing.T) {
				runExecVerdictCase(t, execVerdictCase{
					glines: glines,
					marks:  errMarks(framed),
					test:   "TestE",
					class:  clsFail,
					hits:   want,
					wider:  p.wider(st),
				})
			})
		}
	}
}

// execProbe is one generated line of the guest's output.
type execProbe struct{ name, line string }

// wider reports whether exec's classifier reads a FAIL verdict from this
// probe in stream st that the page does not take as testing's (see
// execVerdictCase.wider): a plain verdict line on a stream that has a frame,
// or a panic line joined to a frame.
func (p execProbe) wider(st execStream) bool {
	return strings.HasPrefix(p.name, "plain/verdict/") && st.framed || p.name == "panic+frame"
}

// execProbes is the probe lines of the generated corpus: the line kinds
// crossed with their escape prefixes and indent depths.
func execProbes() []execProbe {
	var ps []execProbe
	verdict := "--- FAIL: TestE (0.00s)"
	// A framed verdict (or a word that is no frame word), after raw output
	// or the guest's own unescaped ^V, behind a run of 0-3 ^[.
	for _, pre := range []struct{ name, text string }{{"col0", ""}, {"raw", "raw output "}, {"ownV", "own " + frame + "byte "}} {
		for _, w := range []struct{ name, tail string }{{"failword", verdict}, {"notframe", "--- FAILX TestE (0.00s)"}} {
			for n := 0; n <= 3; n++ {
				ps = append(ps, execProbe{"framed/" + w.name + "/" + pre.name + "/esc" + strconv.Itoa(n), pre.text + strings.Repeat(esc, n) + frame + w.tail})
			}
		}
	}
	// A plain verdict and a panic line, indented 0, 4 and 8 spaces (a subtest
	// verdict under -test.v=true; a t.Log continuation line).
	for _, d := range []int{0, 4, 8} {
		in := strings.Repeat(" ", d)
		ps = append(ps,
			execProbe{"plain/verdict/indent" + strconv.Itoa(d), in + verdict},
			execProbe{"plain/panic/indent" + strconv.Itoa(d), in + "panic: boom"})
	}
	// A panic joined to a frame on one line.
	ps = append(ps, execProbe{"panic+frame", "panic: boom" + frame + verdict})
	// A frame (or the ^O of a quoted line) followed by "panic: " is no panic
	// line: the line does not start with it as written, whatever the
	// markers clean to.
	for n := 0; n <= 3; n++ {
		ps = append(ps, execProbe{"frame+panic/esc" + strconv.Itoa(n), strings.Repeat(esc, n) + frame + "panic: boom"})
	}
	ps = append(ps, execProbe{"quote+panic", errB + "panic: boom" + errE})
	// A t.Log line quoting a verdict or a panic: ^O after a run of 0-3 ^[.
	for _, q := range []struct{ name, text string }{{"verdict", verdict}, {"panic", "panic: boom"}} {
		for n := 0; n <= 3; n++ {
			ps = append(ps, execProbe{"quote/" + q.name + "/esc" + strconv.Itoa(n), strings.Repeat(esc, n) + errB + "    e_test.go:1: " + q.text + errE})
		}
	}
	return ps
}

// execStream is a stream shape the probe line is placed in.
type execStream struct {
	name     string
	framed   bool // the === RUN line carries testing's frame
	rawFirst bool // a raw output line before the first frame
	before   bool // the probe line comes before the === RUN line
}

// texts returns the stream's guest output lines around the probe.
func (s execStream) texts(probe string) []string {
	run := "=== RUN   TestE"
	if s.framed {
		run = frame + run
	}
	var ls []string
	if s.rawFirst {
		ls = append(ls, "init output")
	}
	if s.before {
		return append(ls, probe, run)
	}
	return append(ls, run, probe)
}

// execStreams is every combination of the stream shape's three axes.
func execStreams() []execStream {
	var ss []execStream
	for _, framed := range []bool{false, true} {
		for _, raw := range []bool{false, true} {
			for _, before := range []bool{false, true} {
				n := map[bool]string{false: "plainRUN", true: "framedRUN"}[framed]
				n += map[bool]string{false: "", true: "+raw"}[raw]
				n += map[bool]string{false: "/after", true: "/before"}[before]
				ss = append(ss, execStream{n, framed, raw, before})
			}
		}
	}
	return ss
}

// wantExecHits is the page's run hits for guest output lines (as written
// after "| "), from the verdict rule alone: a line is a panic hit when it
// starts with "panic: "; otherwise a verdict hit when testing's frame
// (plainFrame) is followed by "--- FAIL: ", or, on a stream with no frame on
// any line (plain "go test -v"), when the line without its leading spaces
// starts with it. The hit's text is the verdict from its start, without the
// markers (plainClean).
func wantExecHits(texts []string) []string {
	framed := false
	for _, l := range texts {
		framed = framed || plainFrame(l) >= 0
	}
	var hits []string
	for _, l := range texts {
		if strings.HasPrefix(l, "panic: ") {
			hits = append(hits, plainClean(l))
			continue
		}
		if j := plainFrame(l); j >= 0 {
			if strings.HasPrefix(l[j+1:], "--- FAIL: ") {
				hits = append(hits, plainClean(l[j+1:]))
			}
			continue
		}
		if t := strings.TrimLeft(l, " "); !framed && strings.HasPrefix(t, "--- FAIL: ") {
			hits = append(hits, plainClean(t))
		}
	}
	return hits
}

// runExecVerdictCase builds the case's trace and checks it three ways: exec's
// final class (classify) is the case's, the run record (readRecorded's exec
// branch) carries exactly the case's hits and the state that class asks for,
// and the record agrees with the classifier's own reading of the trace
// (scanVerdict): panic parity both ways, a FAIL hit only for a run the
// classifier reads as failed, and a classifier FAIL verdict never without the
// hit.
func runExecVerdictCase(t *testing.T, c execVerdictCase) {
	t.Helper()
	ls := []string{execHdrFor(c.test), "0.000000000 n0.0  spawn"}
	ls = append(ls, c.glines...)
	ls = append(ls, "9.000000000 sim   stop")
	trace := []byte(strings.Join(ls, "\n") + "\n")
	if got := classify(c.marks, c.test, &host.Result{Trace: trace}, nil, "0s", "0s").Class; got != c.class {
		t.Fatalf("exec's class %q, want %q", got, c.class)
	}
	// exec's classifier's own reading of the same trace.
	g, _, _, _, _ := guestLines(trace)
	verdict, _, panicLine, failedEarly := scanVerdict(c.marks, c.test, g.asWritten())
	rec, err := readRecorded(t.TempDir(), trace)
	if err != nil {
		t.Fatalf("readRecorded: %v", err)
	}
	if rec.Source != wantExecSource {
		t.Errorf("source %q, want %q", rec.Source, wantExecSource)
	}
	wantState := "inconclusive"
	if len(c.hits) > 0 {
		wantState = "failed"
	}
	if m, err := viewer.ParseRecorded(trace, "t", rec); err != nil {
		t.Fatalf("ParseRecorded: %v", err)
	} else if m.Run.State != wantState {
		t.Errorf("record state %q, want %q", m.Run.State, wantState)
	}
	if wantState == "inconclusive" && (len(rec.Inconclusive) != 1 || rec.Inconclusive[0] != wantExecNoVerdictNote) {
		t.Errorf("inconclusive notes %q, want [%q]", rec.Inconclusive, wantExecNoVerdictNote)
	}
	if wantState == "failed" && len(rec.Inconclusive) != 0 {
		t.Errorf("inconclusive notes %q with hits, want none", rec.Inconclusive)
	}
	if len(rec.Hits) != len(c.hits) {
		t.Fatalf("%d run hits (%v), want %d", len(rec.Hits), rec.Hits, len(c.hits))
	}
	var panicHit, failHit bool
	for i, h := range rec.Hits {
		if h.Text != c.hits[i] {
			t.Errorf("hit %d = %q, want %q", i, h.Text, c.hits[i])
		}
		panicHit = panicHit || strings.HasPrefix(h.Text, "panic: ")
		failHit = failHit || strings.HasPrefix(h.Text, "--- FAIL: "+c.test+" (")
	}
	for i, want := range c.lines {
		if got := rec.Hits[i].Lines; !slices.Equal(got, want) {
			t.Errorf("hit %d (%q) lines %v, want %v", i, rec.Hits[i].Text, got, want)
		}
	}
	if got, want := panicHit, panicLine != ""; got != want {
		t.Errorf("panic hit %v, classifier panic line %q", got, panicLine)
	}
	if failHit && verdict != "FAIL" && !failedEarly {
		t.Errorf("FAIL hit for %s, but the classifier reads no failure (verdict %q, failedEarly %v)", c.test, verdict, failedEarly)
	}
	if verdict == "FAIL" && !failHit && !c.wider {
		t.Errorf("classifier verdict FAIL for %s, but no FAIL hit (%v)", c.test, rec.Hits)
	}
}
