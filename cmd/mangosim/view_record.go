package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/viewer"
)

// recordFile is the name of the run record a sim sweep writes beside the trace
// of a failing seed (sim.faultsJSON).
const recordFile = "faults.json"

// recordKeys are the faults.json keys readRecorded decides by. A key equal to
// one of them under case folding, but not exactly, is refused.
var recordKeys = []string{"format", "error", "seed", "violations", "inconclusive"}

// readRecorded reads what the run recorded about the trace: what the trace
// itself carries (an exec run's verdict is its test binary's own output),
// then the faults.json in dir beside it. It accepts every file mangosim
// writes under that name (TestViewRecordWriters drives each writer), and
// nothing else:
//
//   - the trace's own header names an exec run (host.Header.Exec): the
//     test binary's verdict lines in the trace (execRecorded); a
//     faults.json beside it is not read;
//   - no file: the zero Recorded (the page says the verdict is its own);
//   - a fault plan (host.PlanFormat, what `(*host.Plan).Marshal` writes for
//     guide's saveFail, exec's writePlanFile, the sweep targets' Artifacts,
//     raftsim's -faultsout and the drivers): a plan, not a record; it says
//     nothing about the run and is marked as one, never read as an empty list
//     of violations;
//   - a sim sweep's record (sim.faultsJSON): its seed and violation lines;
//   - the note a sweep target writes in the plan's place when the seed's plan
//     could not be generated (targets/raft and the nightly cases' Artifacts:
//     {"error": why} and nothing else): a record of no verdict (NoPlan). The
//     note stands alone: "error" beside "seed", "violations" (even null) or
//     "inconclusive" is refused, since no writer puts them together.
//
// A key that equals one of recordKeys only under case folding ("Violations",
// "SEED") is refused first: the decode would take it, the exact checks would
// not see it.
//
// A file it cannot read, parse or classify is an error, never a clean verdict
// (code-of-code R20): the caller writes no page. trace holds the trace's
// bytes (nil: unknown, so only dir is read); it decides the exec branch.
func readRecorded(dir string, trace []byte) (viewer.Recorded, error) {
	if execHeader(trace) {
		// An exec run's verdict is the test binary's own output in the trace
		// (readRecorded's doc): its faults.json beside the trace, when one is
		// there at all (exec_faults.go writePlanFile), is the seed's fault
		// plan, which says nothing about the verdict. No exec run writes a
		// sim sweep's record (TestViewRecordWriters).
		return execRecorded(trace), nil
	}
	path := filepath.Join(dir, recordFile)
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return viewer.Recorded{}, nil
	}
	if err != nil {
		return viewer.Recorded{}, err
	}
	// One reading of the keys for every decision below. encoding/json matches
	// an object key to a struct field by Unicode case folding ("Violations",
	// "SEED", "ſeed" with U+017F all fill Seed or Violations), while a map
	// lookup is exact; a check that looks keys up by name would then disagree
	// with the decode it guards. mangosim's writers write the names in
	// recordKeys exactly, so a key that differs from one of them only in case
	// is no writer's file and is refused before anything is read.
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(b, &obj); err != nil {
		return viewer.Recorded{}, fmt.Errorf("%s: not a run record: %w", path, err)
	}
	for _, k := range slices.Sorted(maps.Keys(obj)) {
		for _, n := range recordKeys {
			if k != n && strings.EqualFold(k, n) {
				return viewer.Recorded{}, fmt.Errorf("%s: not a run record: key %q differs only in case from %q, which mangosim writes", path, k, n)
			}
		}
	}
	var v struct {
		Format       string    `json:"format"`       // host.PlanFormat for a fault plan; "" for a run record
		Error        string    `json:"error"`        // why a sweep target could not generate the seed's plan (its Artifacts writes this and nothing else); "" = absent
		Seed         *uint64   `json:"seed"`         // the run's seed; nil = absent
		Violations   *[]string `json:"violations"`   // the run's violation lines; nil = absent
		Inconclusive []string  `json:"inconclusive"` // why the checks could not decide the seed
	}
	if err := json.Unmarshal(b, &v); err != nil {
		return viewer.Recorded{}, fmt.Errorf("%s: not a run record: %w", path, err)
	}
	if v.Format == host.PlanFormat {
		return viewer.Recorded{Source: recordFile, Plan: true}, nil
	}
	if v.Format != "" {
		return viewer.Recorded{}, fmt.Errorf("%s: format %q is neither a run record nor a %s", path, v.Format, host.PlanFormat)
	}
	if v.Error != "" {
		// The no-plan note stands alone: no writer puts "error" beside a record
		// key (sim.faultsJSON has no "error" field; the note is {"error": why}
		// and nothing else). Read as a note, the file would drop the record's
		// verdict; read as a record, it would drop the error. So "error" beside
		// any of "seed", "violations" (even null) or "inconclusive" is refused.
		// The keys are read from the object itself: a *[]string is nil for
		// "violations": null, as for no "violations" at all.
		// obj holds no case variant of these names (refused above), so this
		// exact lookup sees every key the decode filled.
		var beside []string
		for _, k := range []string{"seed", "violations", "inconclusive"} {
			if _, ok := obj[k]; ok {
				beside = append(beside, strconv.Quote(k))
			}
		}
		if len(beside) > 0 {
			return viewer.Recorded{}, fmt.Errorf("%s: not a run record: \"error\" beside %s is no writer's file", path, strings.Join(beside, ", "))
		}
		return viewer.Recorded{Source: recordFile, NoPlan: v.Error}, nil
	}
	if v.Violations == nil && v.Seed == nil {
		return viewer.Recorded{}, fmt.Errorf("%s: not a run record: it has no \"seed\" and no \"violations\"", path)
	}
	rec := viewer.Recorded{Source: recordFile, Inconclusive: v.Inconclusive}
	if v.Seed != nil {
		rec.Seed, rec.HasSeed = *v.Seed, true
	}
	if v.Violations != nil {
		for _, s := range *v.Violations {
			rec.Hits = append(rec.Hits, viewer.RecordedHit{Text: s})
		}
	}
	return rec, nil
}

// execRecordSource is Recorded.Source for an exec trace: the verdict comes
// from the test binary's own output in the trace, not from a file beside it.
const execRecordSource = "the test binary's output"

// execLine is one guest output line of the test binary's node: its 0-based
// trace line, and its text as written after "| " (framing bytes included).
type execLine struct {
	// line is the guest line's 0-based trace line number; -1 never occurs.
	line int
	// text is the line's text as written after "| ", framing bytes included;
	// empty for a line the guest filter dropped.
	text string
}

// execHeader reports whether the trace is an exec run's: its header carries
// the exec parameters (host.Header.Exec, which only exec_report.go writes).
// viewCmd has already read the header line through host.CheckTraceVersion,
// so a header here parses; one that does not is nobody's exec trace and
// takes the faults.json path.
func execHeader(trace []byte) bool {
	line, _, _ := bytes.Cut(trace, []byte("\n"))
	if !host.HasTraceHeader(line) {
		return false
	}
	// The header's JSON follows the magic's second word: cut both spaces of
	// "# mangosim-trace-header {...}".
	_, js, ok := bytes.Cut(line, []byte(" "))
	if !ok {
		return false
	}
	_, js, ok = bytes.Cut(js, []byte(" "))
	if !ok {
		return false
	}
	var h struct {
		// Exec is the header's exec parameters, present only in a trace
		// exec_report.go wrote; nil (zero value) leaves the faults.json path.
		Exec map[string]string `json:"exec"`
	}
	if err := json.Unmarshal(js, &h); err != nil {
		return false
	}
	return h.Exec != nil
}

// execNoVerdictNote is the inconclusive note of an exec trace whose test
// binary's output holds no verdict line (execRecorded).
const execNoVerdictNote = "the test binary's output holds no verdict line (no --- FAIL: and no panic: at the start of a line); exec's class for the run is in its report, not in the trace"

// execRecorded reads an exec trace's verdict: one RecordedHit per
// "--- FAIL: <test>" verdict line the test binary printed and one per
// "panic: " line, with Source execRecordSource. The guest filter is
// guestLines's (exec_classify.go), copied: guestLines's own line list carries
// no trace line numbers, which a hit's Lines need. The framing bytes are
// plainOut's reader, not the classifier's: plainFrame tells testing's frame
// on a line from a marker byte of the test's own text, and plainClean strips
// the markers plain "go test -v" does not print — so a t.Log line that quotes
// a verdict is never a hit (TestViewExecHitsUnit). The classifier itself
// reads the frames with lastMark and errLine (scanVerdict, exec_classify.go)
// and fails closed where the two readings differ; plainFrame's reading is
// the ground truth (TestPlainOutEscMarks). A second reader of the framing
// bytes here, beside plainFrame's, would drift from both (TestExecVerdictReader
// runs execRecorded and the classifier over a generated corpus and requires
// agreement).
//
// A trace with no verdict line and no panic is never a clean record: exec
// writes a trace only for a run that did not pass (exec_report.go
// writeExecTrace), so the run's class is fail or worse, and the record reads
// inconclusive (viewer/recorded.go recordState) with execNoVerdictNote. Exec's
// class itself is not restated here: it needs the guest's error marks
// (guestErrMarks of the wasm, exec_compat.go), which the trace does not
// carry, so reading it would be a second classifier beside exec's.
func execRecorded(trace []byte) viewer.Recorded {
	rec := viewer.Recorded{Source: execRecordSource}
	// The test binary's output lines, as written, with their trace lines: a
	// child guest ("n0.0/p4", host/proc.go) is excluded, its output is not
	// the test's verdict.
	var out []execLine
	for i, ln := range strings.Split(string(trace), "\n") {
		_, rest, ok := strings.Cut(ln, " ") // "<sec.ns> <who>  <text>"
		if !ok {
			continue
		}
		who, text, _ := strings.Cut(strings.TrimLeft(rest, " "), " ")
		text = strings.TrimLeft(text, " ")
		if strings.Contains(who, "/p") {
			continue
		}
		if text == "|" || strings.HasPrefix(text, "| ") {
			out = append(out, execLine{i, strings.TrimPrefix(strings.TrimPrefix(text, "|"), " ")})
		}
	}
	// A stream is framed when any line holds one of testing's frames
	// (plainOut's own rule): its verdict lines carry them, and a plain
	// stream's ("-test.v=true") hold the verdict at the start of the line.
	framed := false
	for _, g := range out {
		if plainFrame(g.text) >= 0 {
			framed = true
			break
		}
	}
	for i, g := range out {
		panicHit := strings.HasPrefix(g.text, "panic: ") // exec's own panic rule: as written, at the line's start
		tail, plain := execVerdict(g, framed)
		if !panicHit && (!plain || !strings.HasPrefix(tail, "--- FAIL: ")) {
			continue
		}
		lines := []int{g.line}
		if !panicHit {
			// The verdict's test's own section: from the === RUN of the test
			// (or of its nearest ancestor) to the verdict, both included.
			name, _, _ := strings.Cut(strings.TrimPrefix(tail, "--- FAIL: "), " (")
			if k := execRunStart(out, i, name, framed); k >= 0 {
				lines = lines[:0]
				for _, o := range out[k : i+1] {
					lines = append(lines, o.line)
				}
			}
		}
		// The hit's text is the verdict as the page reads it, from its start:
		// the line's tail after testing's frame, or the line itself for a
		// panic (raw output and the escapes before a frame are not part of it).
		text := tail
		if panicHit {
			text = g.text
		}
		rec.Hits = append(rec.Hits, viewer.RecordedHit{Text: plainClean(text), Lines: lines})
	}
	if len(rec.Hits) == 0 {
		// Fail closed (viewer/recorded.go recordState reads a Source with no
		// hits and no note as clean): a trace here exists because the run did
		// not pass, so "no violations recorded" is never right for one.
		rec.Inconclusive = append(rec.Inconclusive, execNoVerdictNote)
	}
	return rec
}

// execVerdict returns the text g's line is read as a verdict from: the tail
// after testing's frame (plainFrame), or, on a plain stream (framed false),
// the line with its leading spaces trimmed — scanVerdict's own read of an
// unframed line, so an indented subtest's "--- FAIL:" is a verdict here too;
// plain reports whether the line was read at all.
func execVerdict(g execLine, framed bool) (tail string, plain bool) {
	if j := plainFrame(g.text); j >= 0 {
		return g.text[j+1:], true
	}
	return strings.TrimLeft(g.text, " "), !framed
}

// execRunStart returns out's index of the === RUN line the verdict at i
// names: the nearest one above it naming test or one of its ancestors
// ("TestParent/Bad" under "TestParent"), -1 when none is there.
func execRunStart(out []execLine, i int, test string, framed bool) int {
	for k := i - 1; k >= 0; k-- {
		t, plain := execVerdict(out[k], framed)
		if !plain || !strings.HasPrefix(t, "=== RUN   ") {
			continue
		}
		if n := strings.TrimRight(t[len("=== RUN   "):], " "); n == test || strings.HasPrefix(test, n+"/") {
			return k
		}
	}
	return -1
}
