package check

// The checker's stuck-dump class: a consume that decided the server's backlog
// stuck is inconclusive under its own class ("consume stuck"), never clean and
// never "consume undecided"; a stuck line that is malformed, out of its place
// (not from the client node, or outside its consume window), carrying counts
// the guest cannot print, or sharing its trace with any other dump outcome,
// fails closed (still inconclusive at least). Each case names the mutant it
// separates from the code.

import (
	"fmt"
	"strings"
	"testing"
)

// stuckTrace is the faultfree fixture with its consume decision replaced by a
// stuck one: the held kit acks are not released (dropped with the effects),
// the client prints its stuck state line, the FAILED accounting line and the
// dump-failed harness ack, and still reaches its end line. extra lines are
// appended after the state line (another dump outcome, for the fail-closed
// cases).
func stuckTrace(t *testing.T, stateL string, extra ...string) []byte {
	t.Helper()
	ff := load(t, "faultfree")
	inserted := false
	var out []string
	for _, l := range ff {
		switch {
		case strings.Contains(l, "CLIENT dump drained"):
			if !inserted {
				out = append(out, stateL,
					"13.871020023 n1.0  | CLIENT dump FAILED puts 578 acked 578",
					"13.871020023 n1.0  | EV ack scope=harness id=dump-failed")
				out = append(out, extra...)
				inserted = true
			}
		case strings.Contains(l, "EV ack scope=nsq"), strings.Contains(l, "EV effect scope=nsq"):
			// held: the stuck consume releases nothing
		default:
			out = append(out, l)
		}
	}
	if !inserted {
		t.Fatal("no CLIENT dump drained line in the faultfree fixture")
	}
	return join(out)
}

const stuckL = "13.871020023 n1.0  | CLIENT dump stuck depth=50 missing=1"

func hasWarning(r *Report, prefix string) bool {
	for _, w := range r.Warnings {
		if strings.HasPrefix(w, prefix) {
			return true
		}
	}
	return false
}

// A stuck consume is inconclusive under its own class: ok (no violation), with
// warnings, every one of them "consume stuck" and none "consume undecided".
// The mutant that classifies it undecided, or that lets it pass clean, fails.
func TestStuckDumpIsItsOwnInconclusiveClass(t *testing.T) {
	r := Check(stuckTrace(t, stuckL), Config{Servers: 1})
	if !r.OK() || len(r.Warnings) == 0 {
		t.Fatalf("want ok and inconclusive; got %s / %v / %v", r.Summary(), r.Violations, r.Warnings)
	}
	if !hasWarning(r, consumeStuck) {
		t.Fatalf("no %q warning: %v", consumeStuck, r.Warnings)
	}
	for _, w := range r.Warnings {
		if !strings.HasPrefix(w, consumeStuck) {
			t.Errorf("warning outside the stuck class: %q", w)
		}
	}
	if hasWarning(r, consumeUndecided) {
		t.Errorf("a stuck dump warned as undecided: %v", r.Warnings)
	}
	// The kit's dump-failed ack and the harness-incomplete moved under the
	// stuck prefix together: the run says why it could not observe durability.
	if len(r.Warnings) < 2 {
		t.Errorf("want the dump-failed ack and the harness-incomplete under the stuck prefix: %v", r.Warnings)
	}
	// Nothing is excused on a stuck run's word: no loss was released, so no
	// excuse may appear.
	if len(r.Excused) != 0 {
		t.Errorf("a stuck run excused %v", r.Excused)
	}
}

// Fail closed: a stuck line that does not parse (dumpStuckAnyRE without
// dumpStuckRE), or one together with another dump outcome (drained, timeout,
// failed), or one out of its place or with counts the guest cannot print
// (stuckWhy), never passes clean and never decides the stuck class. Each case
// must be ok-with-warnings at best and carry a "consume stuck" warning.
func TestStuckLineFailsClosed(t *testing.T) {
	cases := []struct {
		name   string // the shape that must not decide the stuck class
		trace  []byte // the faultfree fixture with its consume decision replaced
		undecd bool   // the harness classes stay "consume undecided" (no decided stuck); false when the trace drained, so they carry no prefix at all
	}{
		{"malformed: missing is not a number", stuckTrace(t, "13.871020023 n1.0  | CLIENT dump stuck depth=50 missing=one"), true},
		{"malformed: depth is not a number", stuckTrace(t, "13.871020023 n1.0  | CLIENT dump stuck depth=many missing=1"), true},
		{"malformed: fields missing", stuckTrace(t, "13.871020023 n1.0  | CLIENT dump stuck depth=50"), true},
		{"malformed: trailing text", stuckTrace(t, "13.871020023 n1.0  | CLIENT dump stuck depth=50 missing=1 extra"), true},
		{"stuck and drained", stuckTrace(t, stuckL, "13.940000000 n1.0  | CLIENT dump drained recv=578 missing=0 acked=578 restarts=0"), false},
		{"stuck and timeout", stuckTrace(t, stuckL, "13.940000000 n1.0  | CLIENT dump timeout connected=true restarts=0"), true},
		{"stuck and failed", stuckTrace(t, stuckL, "13.940000000 n1.0  | CLIENT dump failed err=x"), true},
		// The guest prints its stuck line only from its own (client) node —
		// exactly n == servers — so one from a server node, or from a node the
		// run does not even have, is not the guest's decision.
		{"out of place: from a server node", stuckTrace(t, "13.871020023 n0.0  | CLIENT dump stuck depth=50 missing=1"), true},
		{"out of place: from a node the run does not have", stuckTrace(t, "13.871020023 n2.0  | CLIENT dump stuck depth=50 missing=1"), true},
		// The consume loop runs between "CLIENT dump start" and the client's
		// end; a stuck line before the start is not the guest's decision.
		{"out of place: before the dump start", stuckTrace(t, "1.000000000 n1.0  | CLIENT dump stuck depth=50 missing=1"), true},
		{"out of place: after the client's end", stuckTrace(t, "21.000000000 n1.0  | CLIENT dump stuck depth=50 missing=1"), true},
		// Every stuck line in the trace must be the guest's own: one bad line
		// anywhere — first, middle or last — fails closed (TestStuckWhyPermutations
		// walks every bad shape at every position; these rows pin it through
		// the whole Check path). The malformed line sits at its own time, so
		// the well-formed line cannot stand in for it.
		{"two stuck lines: valid, then a malformed one", stuckTrace(t, stuckL, "13.500000000 n1.0  | CLIENT dump stuck depth=50 missing=one"), true},
		{"two stuck lines: a malformed one, then valid", stuckTrace(t, "13.500000000 n1.0  | CLIENT dump stuck depth=50 missing=one", stuckL), true},
		{"three stuck lines: the malformed one in the middle", stuckTrace(t, stuckL, "13.500000000 n1.0  | CLIENT dump stuck depth=50 missing=one", "13.600000000 n1.0  | CLIENT dump stuck depth=50 missing=1"), true},
		{"two stuck lines: valid, then one from a server node", stuckTrace(t, stuckL, "13.500000000 n0.0  | CLIENT dump stuck depth=50 missing=1"), true},
		{"two stuck lines: one from a server node, then valid", stuckTrace(t, "13.500000000 n0.0  | CLIENT dump stuck depth=50 missing=1", stuckL), true},
		{"two stuck lines: valid, then one from a node the run does not have", stuckTrace(t, stuckL, "13.500000000 n2.0  | CLIENT dump stuck depth=50 missing=1"), true},
		{"two stuck lines from different nodes, neither the client's", stuckTrace(t, "13.500000000 n0.0  | CLIENT dump stuck depth=50 missing=1", "13.600000000 n2.0  | CLIENT dump stuck depth=50 missing=1"), true},
		// The watch arms only on a non-zero backlog, and the missing count is
		// between 1 and the acked messages still waited for; the guest cannot
		// print depth=0 missing=0 or a missing above the acked count.
		{"counts the guest cannot print: depth 0 with a message missing", stuckTrace(t, "13.871020023 n1.0  | CLIENT dump stuck depth=0 missing=1"), true},
		{"counts the guest cannot print: missing 0 with a backlog", stuckTrace(t, "13.871020023 n1.0  | CLIENT dump stuck depth=50 missing=0"), true},
		{"counts the guest cannot print: depth 0, missing 0", stuckTrace(t, "13.871020023 n1.0  | CLIENT dump stuck depth=0 missing=0"), true},
		{"counts the guest cannot print: one more missing than acked", stuckTrace(t, "13.871020023 n1.0  | CLIENT dump stuck depth=50 missing=579"), true},
		{"counts the guest cannot print: missing far above acked", stuckTrace(t, "13.871020023 n1.0  | CLIENT dump stuck depth=50 missing=999999"), true},
	}
	for _, c := range cases {
		r := Check(c.trace, Config{Servers: 1})
		if r.OK() && len(r.Warnings) == 0 {
			t.Errorf("%s: clean, want inconclusive: %s", c.name, r.Summary())
		}
		if !hasWarning(r, consumeStuck) {
			t.Errorf("%s: no %q warning: %v / %v", c.name, consumeStuck, r.Violations, r.Warnings)
		}
		if hasWarning(r, consumeUndecided) != c.undecd {
			t.Errorf("%s: consume-undecided warning = %v, want %v: %v", c.name, hasWarning(r, consumeUndecided), c.undecd, r.Warnings)
		}
	}
}

// A stuck line is a decision line: the put-drop window ends at it. rules_test
// pins putDrops on it directly (this test is the same level: putDrops, not the
// whole Check path; Check-level behavior is the two tests above).
func TestStuckLineClosesThePutDropWindow(t *testing.T) {
	for _, c := range []struct {
		name string // the window shape the row names
		tr   []byte // the trace lines: a dump start, a put drop, a stuck line
		want int    // the put drops that may stand for a lost message
	}{
		{"a stuck line closes the window", lines(startL, putDrop("12.000000000", "n0.0", "a"), stuckL), 1},
		{"after a stuck line closes it", lines(startL, stuckL, putDrop("21.000000000", "n0.0", "a")), 0},
	} {
		if e, n := putDrops(c.tr, 1); e != c.want || n != 0 {
			t.Errorf("%s: putDrops = %d eio, %d enospc; want %d, 0", c.name, e, n, c.want)
		}
	}
}

// stuckWhy over every arrangement of stuck lines: any bad line among them —
// malformed at a time of its own (so the well-formed twin cannot stand in for
// it), from the wrong node (a server's, or a node the run does not have: the
// client is exactly n == servers), outside the consume window, or carrying
// counts the guest cannot print — fails closed wherever it sits: first,
// middle or last. All-valid arrangements count, alone or together, and so do
// a start line and end line from the client node. The row's line order is the
// trace's line order; the window checks read times, not line order.
func TestStuckWhyPermutations(t *testing.T) {
	const (
		winStart = "10.000000000 n1.0  | CLIENT dump start acked 9"
		winEnd   = "20.000000000 n1.0  | CLIENT DONE puts 9 acked 9"
	)
	valid := []string{
		"11.000000000 n1.0  | CLIENT dump stuck depth=9 missing=1",
		"12.000000000 n1.0  | CLIENT dump stuck depth=9 missing=9",
	}
	bad := []struct {
		name string // the bad shape's name
		line string // the bad stuck line, at a time no valid line shares
	}{
		{"a malformed line", "13.000000000 n1.0  | CLIENT dump stuck depth=9 missing=one"},
		{"a line from a server node", "13.000000000 n0.0  | CLIENT dump stuck depth=9 missing=1"},
		{"a line from a node the run does not have", "13.000000000 n2.0  | CLIENT dump stuck depth=9 missing=1"},
		{"a line before the dump start", "9.000000000 n1.0  | CLIENT dump stuck depth=9 missing=1"},
		{"a line after the client's end", "21.000000000 n1.0  | CLIENT dump stuck depth=9 missing=1"},
		{"a line with depth 0", "13.000000000 n1.0  | CLIENT dump stuck depth=0 missing=1"},
		{"a line with missing 0", "13.000000000 n1.0  | CLIENT dump stuck depth=9 missing=0"},
		{"a line with one more missing than acked", "13.000000000 n1.0  | CLIENT dump stuck depth=9 missing=10"},
	}
	why := func(name string, want bool, ls ...string) {
		t.Helper()
		got := stuckWhy(lines(ls...), 1)
		if want && got != "" {
			t.Errorf("%s: stuckWhy refused it (%q), want accepted", name, got)
		}
		if !want && got == "" {
			t.Errorf("%s: stuckWhy accepted it, want refused", name)
		}
	}
	// Valid arrangements count: one stuck line, two stuck lines.
	why("one valid stuck line", true, winStart, valid[0], winEnd)
	why("two valid stuck lines", true, winStart, valid[0], valid[1], winEnd)
	// Every bad shape fails closed alone, and at every position among the
	// valid lines: first, middle (of three) and last.
	for _, b := range bad {
		why(b.name+" alone", false, winStart, b.line, winEnd)
		for pos := 0; pos <= len(valid); pos++ {
			ls := append([]string{winStart}, valid[:pos]...)
			ls = append(ls, b.line)
			ls = append(ls, valid[pos:]...)
			ls = append(ls, winEnd)
			why(fmt.Sprintf("%s at position %d of %d", b.name, pos, len(ls)-2), false, ls...)
		}
	}
	// The start line's node is checked too: a start from any other node is
	// not the client's, and a missing start line refuses everything.
	why("a dump start from a server node", false,
		"10.000000000 n0.0  | CLIENT dump start acked 9", valid[0], winEnd)
	why("a dump start from a node the run does not have", false,
		"10.000000000 n2.0  | CLIENT dump start acked 9", valid[0], winEnd)
	why("no dump start at all", false, valid[0], winEnd)
	// An end line from another node is not the client's end: it bounds
	// nothing, and the stuck line still counts (the client's own end line,
	// before the stuck line, is the refused row "a line after the client's
	// end" turned around — pinned by the out-of-place rows of
	// TestStuckLineFailsClosed).
	why("an end line from a node the run does not have", true,
		winStart, valid[0], "20.000000000 n2.0  | CLIENT DONE puts 9 acked 9")
	// ... not even when it lands before the stuck line in time: only the
	// client's own end closes the window.
	why("an end line from a node the run does not have before the stuck line", true,
		winStart, "15.000000000 n1.0  | CLIENT dump stuck depth=9 missing=1", "12.000000000 n2.0  | CLIENT DONE puts 9 acked 9")
	// The client node is exactly n == servers: with two servers the client is
	// n2, and the same shapes move with it — from n2 they count, and n1,
	// a server now, does not.
	twoServers := []struct {
		name string // the row's shape
		tr   []byte // the whole trace
		want bool   // true when stuckWhy must accept it
	}{
		{"two servers: the stuck line from n2 counts", lines(
			"10.000000000 n2.0  | CLIENT dump start acked 9",
			"11.000000000 n2.0  | CLIENT dump stuck depth=9 missing=1",
			"20.000000000 n2.0  | CLIENT DONE puts 9 acked 9"), true},
		{"two servers: a stuck line from n1, a server, does not", lines(
			"10.000000000 n2.0  | CLIENT dump start acked 9",
			"11.000000000 n1.0  | CLIENT dump stuck depth=9 missing=1",
			"20.000000000 n2.0  | CLIENT DONE puts 9 acked 9"), false},
	}
	for _, c := range twoServers {
		if got := stuckWhy(c.tr, 2); (got == "") != c.want {
			t.Errorf("%s: stuckWhy refused = %v, want %v (%q)", c.name, got != "", c.want, got)
		}
	}
}

// The exact bounds of what the guest can print: a missing count equal to the
// start line's acked count (every acked message still missing) and a depth of
// exactly 1 are its own decisions and must count; one missing more than
// acked, or a depth of 0, are not (missing > acked must not grow to >=, nor
// depth <= 0 to <= 1). The accepted rows decide the stuck class through the
// whole Check path, with no fail-closed warning; the refused rows fail
// closed.
func TestStuckLineAcceptsThePrintableBounds(t *testing.T) {
	for _, c := range []struct {
		name   string // the bound's shape
		stateL string // the stuck state line that carries it
		wantOK bool   // true when the guest can print it and it must decide the stuck class
	}{
		{"missing equal to the acked count", "13.871020023 n1.0  | CLIENT dump stuck depth=50 missing=578", true},
		{"a depth of exactly 1", "13.871020023 n1.0  | CLIENT dump stuck depth=1 missing=1", true},
		{"one more missing than the acked count", "13.871020023 n1.0  | CLIENT dump stuck depth=50 missing=579", false},
		{"a depth of exactly 0", "13.871020023 n1.0  | CLIENT dump stuck depth=0 missing=1", false},
	} {
		tr := stuckTrace(t, c.stateL)
		if why := stuckWhy(tr, 1); (why == "") != c.wantOK {
			t.Errorf("%s: stuckWhy refused = %v, want %v (%q)", c.name, why != "", c.wantOK, why)
			continue
		}
		r := Check(tr, Config{Servers: 1})
		if c.wantOK {
			if !r.OK() || !hasWarning(r, consumeStuck) || hasWarning(r, consumeUndecided) {
				t.Errorf("%s: want the decided stuck class; got %s / %v", c.name, r.Summary(), r.Warnings)
			}
		} else if !hasWarning(r, consumeStuck) || !hasWarning(r, consumeUndecided) {
			t.Errorf("%s: want fail closed under the undecided classes; got %s / %v", c.name, r.Summary(), r.Warnings)
		}
	}
}
