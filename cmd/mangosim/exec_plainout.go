package main

import (
	"slices"
	"strings"
)

// errEndMarker is ^N: under -test.v=test2json go1.27's testing ends a
// t.Error, t.Errorf, t.Fatal or t.Fatalf message with it (markErrEnd), before
// the newline of its last line. go1.25 and go1.26 write no error marks.
const errEndMarker = "\x0e"

// plainOut re-lays raw, a guest's stdout lines as written under
// -test.v=test2json, into the lines plain -test.v=true prints (plan
// mangosim-020-test-json, PR B; not wired until PR C).
//
// Precondition: raw is the stream of a guest whose testing escapes marker
// bytes, the guests guestErrMarks names (its function table holds
// testing.escapeMarkers: Go 1.27 and newer). go1.25 and go1.26 frame with
// ^V but write no ^[ and no ^O or ^N, so in their stream every such byte is
// the test's own, and plainOut would strip it or read it as a frame. Such a
// stream is out of contract: row "out of contract" of TestPlainOutRows pins
// what comes out of one. PR C keeps -test.v=true for a guest without the
// gate, so plainOut never sees one. The oracle, TestPlainOutMatchesTesting,
// builds its fixture with the host's Go and refuses one older than 1.27.
//
// The two layouts differ in three lines of the test2json stream (go1.27.3
// testing.go flushToParent 916 and Run 2274; the same lines at go1.25.0 and
// go1.26.0), and the printer undoes each:
//   - a subtest's --- PASS/FAIL/SKIP is printed when the subtest finishes
//     (flushToParent: c.chatty.json writes to the output, plain to the
//     parent's indenting buffer). The printer holds it under its parent,
//     indented four spaces per level, with what the subtest itself held, and
//     prints the list right after the parent's verdict.
//   - === NAME  <parent> after every t.Run return (Run: t.chatty.json). The
//     printer drops it and prints === NAME  <name> before a log line only
//     when plain's last-printed test name differs (chattyPrinter.Printf).
//   - === NAME  (empty) after each top-level test. Dropped.
//
// Markers: the frame (^V) is stripped, ^O and ^N are stripped and ^[ pairs
// are unescaped (plainClean). A stream is framed when any line holds a ^V
// outside an escape pair, at any column: raw output printed with no newline
// before a frame (a TestMain banner) puts the frame mid-line, and the text
// before it is raw output (plainStream.line). A stream with no frame is a
// plain stream (-test.v=true, a 0.1.x trace) or a test2json stream that
// ended before its first frame, and it fails closed (plainStrip): a line
// with no ^V, ^O or ^N comes back unchanged, and from any other line those
// bytes go. So the output holds a ^V, ^O or ^N only where a framed stream
// held it escaped (the test's own byte), never one testing wrote, with the
// exceptions below. Testing escapes only the lines it writes itself
// (go1.27.3 writeLine: [^O] and indent in front, [^N] and a newline at the
// end); raw output is not, so a guest's bare ESC printed with no newline
// right before testing's frame or error line (x^[^V=== RUN   T) looks like
// an escape pair. One rule reads every run of ^[ before a ^V or a ^O
// (plainGuestRun): after an even run the mark is unescaped, so testing's;
// after an odd run it is testing's when a frame follows the ^V
// (plainFrameWord) or four spaces follow the ^O. The whole run is then the
// guest's and stays, and the mark goes; any other run is the test's escape
// pairs, as before. The rule errs in three shapes, each pinned by a row of
// TestPlainOutRows:
//   - a test's own ^V logged right before a frame, in a line that holds no
//     ^N after it: a t.Log line, or a line of a multi-line t.Error but its
//     last (=== ATTR and === ARTIFACTS, whose value may hold a ^N: any log
//     line). It reads as testing's: the ^[ stays and the test's ^V goes. A
//     line that ends in ^N after the frame (a one-line t.Error, a multi-line
//     one's last line) is the test's, since a frame naming a test never
//     holds a ^N.
//   - a test's own ^O logged right before four spaces, in any log line (a
//     guest's ESC before a one-line t.Error's ^O ends in ^N too). It reads
//     as testing's: the ^[ stays and the test's ^O goes.
//   - a guest's bare ESC before a frame the stream's end cut (x^[^V=== RU)
//     reads as the test's escaped ^V: testing's ^V is printed, the ESC lost.
//
// The first two are byte for byte what a guest's bare ESC before testing's
// mark writes after a raw prefix shaped like a log line, so no rule can
// tell them apart.
//
// Two intended differences from plain, both pinned by TestPlainOutRows. A
// binary that dies with no flush (the memory cap, a timeout, os.Exit) leaves
// plain's buffer unflushed, so plain loses the subtest verdicts it held: the
// printer prints them at the end of the stream, each list in the order its
// parent first held a line. (A panic is not such a death: testing flushes
// every verdict up to the top-level test before it ends the binary.) And a
// raw print that starts with four spaces, between a subtest's return and the
// parent's next log line, looks like a log line, so it can move one === NAME
// line up by a few lines.
func plainOut(raw []string) []string {
	framed := false
	for _, l := range raw {
		if plainFrame(l) >= 0 {
			framed = true
			break
		}
	}
	if !framed {
		return plainStrip(raw)
	}
	s := &plainStream{tests: map[string]*plainTest{}}
	for _, l := range raw {
		s.line(l)
	}
	return s.end()
}

// plainStream is the state of one re-lay: what plainOut keeps between the
// lines of a stream.
type plainStream struct {
	tests     map[string]*plainTest // by test name; an === RUN line replaces the name's entry (plainStart)
	tail      []*plainTest          // every entry that ever held a line, once each, in the order it first held one: what the end of a stream that died prints
	jsonLast  string                // test2json's last-printed test name, which the stream's === NAME lines follow; "": none yet
	plainLast string                // plain's last-printed test name (chattyPrinter's lastName), simulated; "": none yet
	pending   string                // raw output printed before a frame on the same line, not printed yet; "": none
	out       []string              // the lines printed so far
}

// line takes one line of the stream.
func (s *plainStream) line(l string) {
	j := plainFrame(l)
	text := plainClean(l)
	if j >= 0 {
		s.pending += plainCleanTo(l, j) // raw output before the frame starts the next line printed
		text = plainClean(l[j+1:])
	}
	emit := func(l string) {
		s.out = append(s.out, s.pending+l)
		s.pending = ""
	}
	// hold adds lines to p's list; the first time, p to the tail's order.
	hold := func(p *plainTest, lines ...string) {
		if !p.inTail {
			p.inTail = true
			s.tail = append(s.tail, p)
		}
		p.held = append(p.held, lines...)
	}
	var name string
	switch {
	case j < 0:
		// A log line (writeLine: four spaces, or ^O and four spaces) or raw
		// output. Plain prints a name line before a log line only when its
		// last-printed test differs (chattyPrinter.Printf); a line that
		// starts with four spaces is what a log line looks like.
		if strings.HasPrefix(text, "    ") && s.jsonLast != "" {
			if s.plainLast != "" && s.plainLast != s.jsonLast {
				emit("=== NAME  " + s.jsonLast)
			}
			s.plainLast = s.jsonLast
		}
		emit(text)
	case strings.HasPrefix(text, "=== RUN   "):
		name = text[len("=== RUN   "):]
		s.tests[name] = plainStart(name, s.tests)
		s.jsonLast, s.plainLast = name, name
		emit(text)
	case strings.HasPrefix(text, "=== PAUSE "), strings.HasPrefix(text, "=== CONT  "):
		name = text[len("=== PAUSE "):]
		plainEntry(name, s.tests).paused = strings.HasPrefix(text, "=== PAUSE ")
		s.jsonLast, s.plainLast = name, name
		emit(text)
	case strings.HasPrefix(text, "=== NAME  "):
		// Eager (after t.Run) or lazy (before a log line): dropped either
		// way; the lazy one is decided at the log line.
		s.jsonLast = text[len("=== NAME  "):]
	case strings.HasPrefix(text, "--- PASS: "), strings.HasPrefix(text, "--- FAIL: "), strings.HasPrefix(text, "--- SKIP: "):
		name, _, _ = strings.Cut(text[len("--- PASS: "):], " (")
		s.jsonLast = name
		p := plainEntry(name, s.tests)
		p.done = true
		if p.level == 0 {
			// A top-level test's verdict prints at once, with what it held.
			emit(text)
			s.out = append(s.out, p.held...)
			p.held = nil
			s.plainLast = name
		} else {
			// A subtest's verdict is held under its parent, with what the subtest held.
			q := plainEntry(p.parent, s.tests)
			hold(q, strings.Repeat("    ", p.level)+text)
			hold(q, p.held...)
			p.held = nil
		}
	case strings.HasPrefix(text, "=== "):
		// === ARTIFACTS or === ATTR: Updatef names the test right after the keyword.
		_, name, _ = strings.Cut(text[len("=== "):], " ")
		s.jsonLast, s.plainLast = name, name
		emit(text)
	default:
		// ^VPASS, ^VFAIL, testing's own warnings: no test named.
		emit(text)
	}
}

// end takes the end of the stream and returns plainOut's lines. A binary
// that died left the verdicts plain held in its buffers unprinted, so every
// list not handed on by then is printed, in the order its parent first held
// a line, each once.
func (s *plainStream) end() []string {
	if s.pending != "" {
		s.out = append(s.out, s.pending)
		s.pending = ""
	}
	for _, p := range s.tail {
		s.out = append(s.out, p.held...)
	}
	return s.out
}

// plainTest is what plainOut knows about one test name in one run of it
// (-test.count > 1 runs every name again). Its states, each against every
// event (TestPlainOutStates has one row per cell), for a subtest T/x under a
// top-level T. "T's list" is what the end of the stream prints then; "ghost"
// is an entry made for a name whose === RUN was never seen.
//
// State        RUN                   PAUSE        CONT         NAME     Verdict              End
// not started  running               ghost+pause  ghost        nothing  held under T         nothing
// running      running               paused       running      nothing  held under T         nothing
// paused       running               paused       running      nothing  held under T         nothing
// held         running, list to tail paused+held  running+held nothing  its line, then list  its list
// done         running               done+paused  done         nothing  held under T again   T's list
// reported     running, top-level   done+paused  done         nothing  held under T again   that line
type plainTest struct {
	parent  string   // its parent's name, "" for a top-level test
	level   int      // nesting depth: 0 for a top-level test; a verdict line's indent is four spaces per level
	started bool     // an === RUN line was seen
	done    bool     // a verdict was seen since its === RUN
	paused  bool     // an === PAUSE was seen since its === RUN or the last === CONT
	held    []string // the verdict lines held under it, indented, in the order held; nil: none, or handed to its parent or printed with its own verdict
	inTail  bool     // it is in the stream's tail: set when it first held a line, never cleared, so the end of a stream prints its list once
}

// plainStart is the entry for a name whose === RUN line was seen: a new
// one, started. Everything the name owned in its last run is left with that
// run's entry at once (-test.count > 1 runs a name again): done, paused, the
// parent and level (found again among the tests of this run) and the held
// list. The list is not dropped: its entry stays in the stream's tail, so a
// verdict the last run never handed on is printed at the end of the stream,
// once, as a death's is.
func plainStart(name string, tests map[string]*plainTest) *plainTest {
	p := plainNew(name, tests)
	p.started = true
	tests[name] = p
	return p
}

// plainNew is a fresh entry for name, not started: the parent plainParent
// names among tests and the level below it.
func plainNew(name string, tests map[string]*plainTest) *plainTest {
	parent := plainParent(name, tests)
	level := 0
	if q := tests[parent]; q != nil {
		level = q.level + 1
	}
	return &plainTest{parent: parent, level: level}
}

// plainEntry returns tests[name], made if missing (not started).
func plainEntry(name string, tests map[string]*plainTest) *plainTest {
	if p := tests[name]; p != nil {
		return p
	}
	p := plainNew(name, tests)
	tests[name] = p
	return p
}

// plainParent returns the parent of name among the tests seen so far: its
// longest proper prefix at a "/" boundary that started and has neither
// finished nor paused, or "" for a top-level test. A test running t.Run is
// exactly that: it is unfinished and unpaused, and no longer proper prefix
// of the name exists. A name made by t.Run("a/b") has no test "a" behind it
// unless one ran, and one that finished (TestSlashNestedFirst) or paused
// does not adopt the verdict.
func plainParent(name string, tests map[string]*plainTest) string {
	for i := strings.LastIndex(name, "/"); i >= 0; i = strings.LastIndex(name[:i], "/") {
		if p := tests[name[:i]]; p != nil && p.started && !p.done && !p.paused {
			return name[:i]
		}
	}
	return ""
}

// plainStrip is plainOut's fallback for a stream with no frame: raw itself
// when no line holds a ^V, ^O or ^N, else a copy where every such byte, and
// a ^[ right before one, is dropped. The stream holds no escape testing
// wrote (testing escapes only inside a framed test), so no ^[ pair is read
// as one: a ^V, ^O or ^N never reaches the output.
func plainStrip(raw []string) []string {
	if !slices.ContainsFunc(raw, plainHasMarker) {
		return raw
	}
	out := make([]string, len(raw))
	for i, l := range raw {
		if !plainHasMarker(l) {
			out[i] = l
			continue
		}
		var b strings.Builder
		for j := 0; j < len(l); j++ {
			switch {
			case l[j] == execEscapeMarker && j+1 < len(l) && plainHasMarker(l[j+1:j+2]):
				// the ^[ of a pair goes with its byte
			case plainHasMarker(l[j : j+1]):
			default:
				b.WriteByte(l[j])
			}
		}
		out[i] = b.String()
	}
	return out
}

// plainHasMarker reports whether s holds a ^V, ^O or ^N.
func plainHasMarker(s string) bool {
	return strings.ContainsAny(s, execVerdictMarker+execErrorMarker+errEndMarker)
}

// plainFrameWord reports whether s, the rest of a line after a ^V, is a
// frame testing writes there. go1.27.3 writes chattyPrinter.prefix() only
// before === RUN, PAUSE, CONT and NAME (Printf), === ATTR and ARTIFACTS
// (Updatef) and --- PASS, FAIL and SKIP (flushToParent), each with a test
// name after it, and before the whole lines PASS, FAIL and two messages
// (MainStart's run). A ^N after the ^V tells a one-line t.Error (it ends in
// ^N: outputWriter.write, isErr && i == last-1) from a frame naming a test,
// which never holds one (rewrite quotes every non-printable rune of a
// name); === ATTR's value and === ARTIFACTS' directory are written as
// given, so a ^N tells nothing there.
func plainFrameWord(s string) bool {
	switch s {
	case "PASS", "FAIL", "FAIL: package testing must run tests", "testing: race detected outside of test execution":
		return true
	}
	if strings.HasPrefix(s, "=== ATTR  ") || strings.HasPrefix(s, "=== ARTIFACTS ") {
		return true
	}
	if strings.Contains(s, errEndMarker) {
		return false // a t.Error line, not a frame
	}
	for _, w := range [...]string{"=== RUN   ", "=== PAUSE ", "=== CONT  ", "=== NAME  ", "--- PASS: ", "--- FAIL: ", "--- SKIP: "} {
		if strings.HasPrefix(s, w) {
			return true
		}
	}
	return false
}

// plainTestingMark reports whether l[i], a ^V or a ^O after an odd run of
// ^[, is a mark testing wrote rather than the test's own byte the run's
// last ^[ escapes: a frame (plainFrameWord) follows the ^V, or an error
// line's indent (writeLine's four spaces a level) follows the ^O.
func plainTestingMark(l string, i int) bool {
	switch l[i] {
	case execVerdictMarker[0]:
		return plainFrameWord(l[i+1:])
	case execErrorMarker[0]:
		return strings.HasPrefix(l[i+1:], "    ")
	}
	return false
}

// plainGuestRun is the one rule for a run of ^[ that starts at l[i] (or at
// an even offset into it): it returns the run's end e and whether every ^[
// of the run is the guest's raw byte before a mark testing wrote at l[e].
// Testing writes a ^V or a ^O only at the start of what it writes (a frame;
// writeLine's error line), and nothing before one on its line is escaped,
// so the run before an unescaped ^V or ^O (an even run) is the guest's, and
// so is an odd run when plainTestingMark reads the mark as testing's. Any
// other run is ^[ pairs (escapeMarkers), the last ^[ of an odd one escaping
// l[e].
func plainGuestRun(l string, i int) (e int, guest bool) {
	e = i
	for e < len(l) && l[e] == execEscapeMarker {
		e++
	}
	if e == len(l) || l[e] != execVerdictMarker[0] && l[e] != execErrorMarker[0] {
		return e, false
	}
	return e, (e-i)%2 == 0 || plainTestingMark(l, e)
}

// plainFrame is the index in l of the last frame ^V testing wrote, or -1
// when the line holds none: a ^V the run of ^[ before it escapes
// (plainGuestRun) is the test's own byte.
func plainFrame(l string) int {
	at := -1
	for i := 0; i < len(l); i++ {
		switch l[i] {
		case execEscapeMarker:
			e, guest := plainGuestRun(l, i)
			if !guest && (e-i)%2 == 1 {
				e++ // the run's last ^[ escapes l[e]
			}
			i = e - 1
		case execVerdictMarker[0]:
			at = i
		}
	}
	return at
}

// plainClean is l without the markers testing writes around a test's own
// text (plainCleanTo).
func plainClean(l string) string {
	return plainCleanTo(l, len(l))
}

// plainCleanTo is l[:end] without the markers testing writes around a
// test's own text, reading l from end on as plainGuestRun does (end is the
// frame plainFrame found, or len(l)): every unescaped ^V, ^O and ^N is
// dropped (a ^V here is one before the last on its line, which only raw
// output before a frame can hold); a run of ^[ before a mark testing wrote
// is the guest's and stays whole; otherwise each ^[ ^[ is the test's ^[,
// and a ^[ before a marker byte (markEscape) is that byte, the test's own.
// A ^[ before any other byte is raw output (an ANSI color sequence is
// ESC [ m) and stays; one with nothing after it (a stream cut inside the
// pair) goes.
func plainCleanTo(l string, end int) string {
	if !strings.ContainsAny(l[:end], "\x16\x0f\x0e\x1b") {
		return l[:end]
	}
	var b strings.Builder
	b.Grow(end)
	for i := 0; i < end; i++ {
		switch c := l[i]; c {
		case execEscapeMarker:
			e, guest := plainGuestRun(l, i)
			if guest {
				b.WriteString(l[i:e]) // the guest's raw ^[ run; the mark at e goes next
			} else {
				b.WriteString(l[i : i+(e-i)/2]) // each ^[ ^[ pair: the test's ^[
				if (e-i)%2 == 1 {
					switch {
					case e >= end:
						// a dangling escape
					case strings.IndexByte(execVerdictMarker+execErrorMarker+errEndMarker, l[e]) >= 0:
						b.WriteByte(l[e]) // the test's own marker byte
						e++
					default:
						b.WriteByte(c)
					}
				}
			}
			i = e - 1
		case execVerdictMarker[0], execErrorMarker[0], errEndMarker[0]:
			// a frame or an error mark
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}
