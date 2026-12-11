package host

import (
	"bytes"
	"testing"
)

// armSim is a Sim with the fault window On/Off (OffMatch optional), before
// any line was read. Parent lines come from the node's own stdout (fd 1).
func armSim(offMatch func(armedLine, line []byte) bool) *Sim {
	return &Sim{
		cfg: Config{RunSpec: RunSpec{Arm: &Arm{On: "=== RUN ", Off: "--- ", OffMatch: offMatch}}},
		arm: &armState{},
	}
}

// verdictOf stands in for cmd/mangosim's execArmOffMatch: line is the verdict
// of the run armedLine opened ("--- PASS: " or "--- FAIL: ", its name and an
// optional " (duration)") or the binary's final "PASS".
func verdictOf(armedLine, line []byte) bool {
	name := bytes.TrimPrefix(armedLine, []byte("=== RUN   "))
	for _, v := range []string{"--- PASS: ", "--- FAIL: "} {
		if rest, ok := bytes.CutPrefix(line, []byte(v)); ok {
			rest, ok = bytes.CutPrefix(rest, name)
			return ok && (len(rest) == 0 || bytes.HasPrefix(rest, []byte(" (")))
		}
	}
	return bytes.Equal(line, []byte("PASS"))
}

// fed passes line to s as node n's stdout, a write of its own.
func fed(s *Sim, n *node, line string) { s.armCheck(n, 1, 0, []byte(line)) }

// staysArmed fails unless line leaves the window open: it closed no open run
// (or opened one).
func staysArmed(t *testing.T, s *Sim, n *node, line string) {
	t.Helper()
	fed(s, n, line)
	if !s.arm.armed {
		t.Fatalf("%q left the window closed, want open", line)
	}
}

// closes fails unless line leaves the window closed.
func closes(t *testing.T, s *Sim, n *node, line string) {
	t.Helper()
	fed(s, n, line)
	if s.arm.armed {
		t.Fatalf("%q left the window open, want closed", line)
	}
}

// TestArmCheckChildIgnored verifies that stdout lines from a child process
// (n.proc != nil) neither arm nor disarm the fault window.
func TestArmCheckChildIgnored(t *testing.T) {
	s := armSim(nil)
	parent := &node{name: "n0.0"}
	child := &node{name: "n0.0/p4", proc: &proc{}}

	// Child cannot arm the window.
	s.armCheck(child, 1, 0, []byte("=== RUN   TestFoo"))
	if s.arm.armed {
		t.Fatal("child stdout armed the fault window")
	}

	// Parent arms the window.
	s.armCheck(parent, 1, 0, []byte("\x16=== RUN   TestFoo"))
	if !s.arm.armed {
		t.Fatal("parent stdout failed to arm the fault window")
	}

	// Child cannot disarm the window.
	s.armCheck(child, 1, 0, []byte("--- PASS: TestFoo (0.00s)"))
	if !s.arm.armed {
		t.Fatal("child stdout disarmed the fault window")
	}

	// Parent disarms the window.
	s.armCheck(parent, 1, 0, []byte("\x16--- PASS: TestFoo (0.00s)"))
	if s.arm.armed {
		t.Fatal("parent stdout failed to disarm the fault window")
	}
}

// TestArmCheckOffMatch verifies that Arm.OffMatch receives the armed line
// (copied out of the caller's buffer, with ^V stripped) and gates disarming.
func TestArmCheckOffMatch(t *testing.T) {
	var seenArmed, seenLine string
	s := armSim(func(armedLine, line []byte) bool {
		seenArmed, seenLine = string(armedLine), string(line)
		return bytes.Equal(armedLine, []byte("=== RUN   TestFoo")) && bytes.Equal(line, []byte("--- PASS: TestFoo (0.00s)"))
	})
	parent := &node{name: "n0.0"}

	// Mutate the input buffer after armCheck to prove armedLine was copied.
	buf := []byte("\x16=== RUN   TestFoo")
	s.armCheck(parent, 1, 0, buf)
	copy(buf, "XXXXXXXXXXXXXXXXX")
	if !s.arm.armed {
		t.Fatal("failed to arm")
	}

	// Non-matching Off line keeps window armed.
	s.armCheck(parent, 1, 0, []byte("\x16--- PASS: TestFoo/sub (0.00s)"))
	if !s.arm.armed {
		t.Fatal("non-matching OffMatch disarmed the window")
	}
	if seenArmed != "=== RUN   TestFoo" || seenLine != "--- PASS: TestFoo/sub (0.00s)" {
		t.Fatalf("OffMatch saw (%q, %q)", seenArmed, seenLine)
	}

	// Matching Off line disarms.
	s.armCheck(parent, 1, 0, []byte("\x16--- PASS: TestFoo (0.00s)"))
	if s.arm.armed {
		t.Fatal("matching OffMatch did not disarm the window")
	}
}

// TestArmCheckStderrIgnored (fix round 1, bug 1): a line on fd 2 never arms
// or disarms the window, framed or not, even a frame that began its own
// write; the same bytes on fd 1 do.
func TestArmCheckStderrIgnored(t *testing.T) {
	s := armSim(nil)
	parent := &node{name: "n0.0"}
	s.armCheck(parent, 2, 0, []byte("=== RUN   TestFoo"))
	s.armCheck(parent, 2, 0, []byte("\x16=== RUN   TestFoo"))
	if s.arm.armed {
		t.Fatal("stderr armed the window")
	}
	staysArmed(t, s, parent, "\x16=== RUN   TestFoo")
	s.armCheck(parent, 2, 0, []byte("--- PASS: TestFoo (0.00s)"))
	s.armCheck(parent, 2, 0, []byte("\x16--- PASS: TestFoo (0.00s)"))
	s.armCheck(parent, 2, 1, []byte(".\x16--- PASS: TestFoo (0.00s)"))
	if !s.arm.armed {
		t.Fatal("stderr disarmed the window")
	}
	closes(t, s, parent, "\x16--- PASS: TestFoo (0.00s)")
}

// TestArmCheckFrameAnywhere (fix round 1, bug 2): the frame is found anywhere
// in the line, as scanVerdict, iterFrames and plainOut do, so output printed
// without a newline before it neither stops arming nor disarming, and the
// armed line OffMatch reads is the frame's text alone.
func TestArmCheckFrameAnywhere(t *testing.T) {
	var seenArmed string
	s := armSim(func(armedLine, line []byte) bool {
		seenArmed = string(armedLine)
		return verdictOf(armedLine, line)
	})
	parent := &node{name: "n0.0"}

	// A TestMain banner with no newline: the frame begins its own write
	// after the pending tail (tail = len(banner)).
	banner := "banner-no-newline:"
	s.armCheck(parent, 1, len(banner), []byte(banner+"\x16=== RUN   TestFoo"))
	if !s.arm.armed {
		t.Fatal("a frame after an unterminated write did not arm the window")
	}
	if seenArmed != "" {
		t.Fatalf("OffMatch called while arming: %q", seenArmed)
	}

	// A frame that began inside this write (after a newline in it) is not
	// testing's own once the run is framed: it moves nothing.
	s.armCheck(parent, 1, -1, []byte("\x16=== RUN   TestBar"))
	s.armCheck(parent, 1, -1, []byte("\x16--- PASS: TestFoo (0.00s)"))
	if !s.arm.armed || len(s.arm.runs) != 1 {
		t.Fatalf("a frame inside a write moved the window: armed=%v runs=%d", s.arm.armed, len(s.arm.runs))
	}

	// The test's own "." with no newline, then testing's verdict in the next
	// write: the frame is at tail, and the line disarms.
	s.armCheck(parent, 1, 1, []byte(".\x16--- PASS: TestFoo (0.00s)"))
	if s.arm.armed {
		t.Fatal("a frame after an unterminated write did not disarm the window")
	}
	if seenArmed != "=== RUN   TestFoo" {
		t.Fatalf("OffMatch saw armedLine %q, want the frame's text alone", seenArmed)
	}

	// The next test arms and closes again: nothing stayed locked.
	staysArmed(t, s, parent, "\x16=== RUN   TestBar")
	closes(t, s, parent, "\x16--- PASS: TestBar (0.00s)")
}

// TestArmCheckFramedOnly (fix round 1, bug 1): once a frame that began its
// write was seen, only such lines move the window. A line with no frame (a
// child's plain -test.v output teed or echoed by the guest, guest text) and a
// line whose frame sits inside a write (a child's test2json output echoed in
// one write) neither arm nor disarm; an escaped frame is the test's own byte.
func TestArmCheckFramedOnly(t *testing.T) {
	s := armSim(verdictOf)
	parent := &node{name: "n0.0"}

	// Before any frame the window reads plain lines, as it always did.
	staysArmed(t, s, parent, "=== RUN   TestPlain")
	closes(t, s, parent, "--- PASS: TestPlain (0.00s)")
	if s.arm.framed {
		t.Fatal("a plain line set framed")
	}

	staysArmed(t, s, parent, "\x16=== RUN   TestFoo")
	if !s.arm.framed {
		t.Fatal("a frame that began its write did not set framed")
	}
	// Unframed lines never move the window again: a teed plain child's
	// "=== RUN", its "--- PASS" with the parent's own name, and "PASS".
	for _, l := range []string{"=== RUN   TestFoo", "--- PASS: TestFoo (0.00s)", "--- FAIL: TestFoo (0.00s)", "PASS"} {
		staysArmed(t, s, parent, l)
	}
	// A frame inside a write moves nothing: the echoed child stream, in one
	// write after its first line (tail -1) or after a pending tail (the
	// frame not at tail).
	s.armCheck(parent, 1, -1, []byte("\x16--- PASS: TestFoo (0.00s)"))
	s.armCheck(parent, 1, 3, []byte("ab\x16--- PASS: TestFoo (0.00s)"))
	if !s.arm.armed {
		t.Fatal("a frame inside a write disarmed the window")
	}
	s.armCheck(parent, 1, -1, []byte("\x16=== RUN   TestBar"))
	if len(s.arm.runs) != 1 {
		t.Fatalf("an unframed === RUN opened a run in a framed window: runs=%d", len(s.arm.runs))
	}
	// An escaped frame is the test's own byte (a t.Log of one), not testing's.
	staysArmed(t, s, parent, "\x1b\x16--- PASS: TestFoo (0.00s)")
	// Two frames in one line: the last is the frame (as scanVerdict reads
	// it) and it did not begin the write, so the line is not testing's own:
	// it neither opens a run nor closes one.
	s.armCheck(parent, 1, 0, []byte("\x16=== RUN   TestFoo\x16--- PASS: TestFoo (0.00s)"))
	if !s.arm.armed || len(s.arm.runs) != 1 {
		t.Fatalf("a line with two frames moved the window: armed=%v runs=%d", s.arm.armed, len(s.arm.runs))
	}
	// The parent's own framed verdict of a run opened again disarms too.
	staysArmed(t, s, parent, "\x16=== RUN   TestFoo")
	closes(t, s, parent, "\x16--- PASS: TestFoo (0.00s)")
}

// TestArmCheckRuns (fix round 1, bug 3): every On line opens a run of its
// own and the window closes with the last open run's verdict, so with two
// parallel top-level tests the first verdict leaves the window open. A
// subtest's run closes on its own verdict and never on its parent's; the
// binary's final verdict closes every open run.
func TestArmCheckRuns(t *testing.T) {
	s := armSim(verdictOf)
	parent := &node{name: "n0.0"}
	staysArmed(t, s, parent, "\x16=== RUN   TestParFast")
	staysArmed(t, s, parent, "\x16=== RUN   TestParSlow")
	if len(s.arm.runs) != 2 {
		t.Fatalf("open runs=%d, want 2", len(s.arm.runs))
	}
	// === PAUSE and === CONT lines are no verdict.
	staysArmed(t, s, parent, "\x16=== PAUSE TestParFast")
	staysArmed(t, s, parent, "\x16=== CONT  TestParSlow")
	staysArmed(t, s, parent, "\x16--- PASS: TestParFast (0.00s)")
	if len(s.arm.runs) != 1 || string(s.arm.runText[s.arm.runs[0].from:s.arm.runs[0].to]) != "=== RUN   TestParSlow" {
		t.Fatalf("open runs after the first verdict: %q", s.arm.runText)
	}
	closes(t, s, parent, "\x16--- PASS: TestParSlow (0.00s)")
	if len(s.arm.runs) != 0 || len(s.arm.runText) != 0 {
		t.Fatalf("runs left open after the window closed: %v %q", s.arm.runs, s.arm.runText)
	}

	// A subtest's run, a verdict for a name that is not open, and the final
	// verdict.
	staysArmed(t, s, parent, "\x16=== RUN   TestSub")
	staysArmed(t, s, parent, "\x16=== RUN   TestSub/sub")
	staysArmed(t, s, parent, "\x16--- PASS: TestSub/other (0.00s)")
	staysArmed(t, s, parent, "\x16--- PASS: TestSub/sub (0.00s)")
	closes(t, s, parent, "\x16--- PASS: TestSub (0.00s)")
	// PASS closes every open run, subtests included.
	staysArmed(t, s, parent, "\x16=== RUN   TestLast")
	staysArmed(t, s, parent, "\x16=== RUN   TestLast/sub")
	closes(t, s, parent, "\x16PASS")
	// After it the next run arms and closes as before.
	staysArmed(t, s, parent, "\x16=== RUN   TestAgain")
	closes(t, s, parent, "\x16--- FAIL: TestAgain (0.01s)")
}

// TestArmCheckOffLines (plain mode, no OffMatch): an On line while armed
// opens nothing and the first Off line closes, as before OffMatch existed.
func TestArmCheckOffLines(t *testing.T) {
	s := armSim(nil)
	parent := &node{name: "n0.0"}
	staysArmed(t, s, parent, "=== RUN   TestFoo")
	staysArmed(t, s, parent, "=== RUN   TestBar")
	staysArmed(t, s, parent, "plain text")
	closes(t, s, parent, "--- PASS: TestBar (0.00s)")
}
