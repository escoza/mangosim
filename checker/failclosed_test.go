package checker

import (
	"slices"
	"strconv"
	"strings"
	"testing"
)

// Fail-closed tests (SPEC.md invariant 22): a trace line the parse cannot
// fully account for, and a dump block that is unfinished or does not cover
// the range it announces, are warnings the run is inconclusive on, never a
// silent drop. Each client "H" line is one Fprintf to the guest's
// unbuffered stdout (workload emit), so a kill lands between whole lines:
// a malformed line is not a cut but a format the checker does not know (a
// guest change or an edited trace), and the run says so. Every fixture
// below is clean (or, for its control, exactly as violating as stated) on
// a checker that swallows the parse error, and every assertion uses the
// Report surface that predates the fix, so the file also runs unchanged
// against the old checker and fails there.

// wantInconclusive fails unless r has no violation, exactly one
// Inconclusive reason and one warning that contains sub (other warnings,
// such as "only N/M servers dumped", may accompany it).
func wantInconclusive(t *testing.T, name string, r *Report, sub string) {
	t.Helper()
	if !r.OK() {
		t.Errorf("%s: violations on an unreadable trace: %v", name, Texts(r.Violations))
	}
	// One reason, or two when the refused line names an acked put: the op
	// gate (SPEC.md invariant 22) names the same line.
	inc := r.Inconclusive()
	if len(inc) == 0 || !strings.Contains(inc[0], sub) {
		t.Errorf("%s: Inconclusive() = %q, want one reason containing %q", name, inc, sub)
	} else if l := inc[0][strings.Index(inc[0], ": ")+2:]; len(inc) > 2 || len(inc) == 2 && !(strings.HasPrefix(inc[1], "acked write of op ") && strings.HasSuffix(inc[1], ": "+l)) {
		t.Errorf("%s: Inconclusive() = %q, want one reason containing %q, and at most the op gate naming its line", name, inc, sub)
	}
	n := 0
	for _, w := range r.Warnings {
		if strings.Contains(w, sub) {
			n++
		}
	}
	if n != 1 {
		t.Errorf("%s: %d warnings contain %q (warnings: %q), want exactly 1", name, n, sub, r.Warnings)
	}
}

// withGetAck returns base with the get's ack replaced: the shapes the get
// branch must fail closed on are the ack's own, not a second ack.
func withGetAck(ack string) []string {
	b := base()
	b[8] = line(1.2, "n3.0", ack)
	return b
}

// A put acknowledged without a parsable index was counted as an
// acknowledged write but exempt from both "acked write lost" checks, which
// gate on Index > 0: the trace passed clean while the write went unchecked.
// It is inconclusive now, naming the line, in each shape: the index missing,
// the index garbled, the index zero, and the id garbled (the ack matches no
// op, so it checks nothing).
func TestPutAckWithoutParsableIndexIsInconclusive(t *testing.T) {
	for _, tc := range []struct {
		name string // the row's name
		ok   string // the refused put ack line's message
		sub  string // a substring of the Unreadable reason
	}{
		{"index missing", "H ok 9", "put acknowledgement without exactly its 4 fields"},
		{"index garbled", "H ok 9 5x", "put acknowledged with an unparsable index"},
		{"index zero", "H ok 9 0", "put acknowledged at raft index 0"},
		{"id garbled", "H ok x9 5", "client line with an unparsable op id"},
	} {
		r := check(t, append(base(),
			line(1.2, "n3.0", "H inv 9 4 put k9 9.1 n0"),
			line(1.25, "n3.0", tc.ok),
		)...)
		wantInconclusive(t, tc.name, r, tc.sub)
		if got := strings.Join(r.Warnings, "\n"); !strings.Contains(got, tc.ok) {
			t.Errorf("%s: warning does not name the line: %q", tc.name, got)
		}
		if tc.name != "id garbled" && r.OKWrites != 2 {
			t.Errorf("%s: OKWrites = %d, want 2 (the ack still counts)", tc.name, r.OKWrites)
		}
	}

	// The invocation's fields fail closed too: a garbled process id, and
	// the op must not enter the history with a made-up process 0.
	r := check(t, append(base(), line(1.2, "n3.0", "H inv 9 x put k9 9.1 n0"))...)
	wantInconclusive(t, "process id garbled", r, "client line with an unparsable process id")
	if len(r.History) != 2 {
		t.Errorf("process id garbled: %d ops in the history, want 2 (base only; the unread op stays out)", len(r.History))
	}

	// A well-formed trace stays clean and decided (a get may legally ack
	// with index 0: a barrier or read-index reply).
	r = check(t, base()...)
	if !r.OK() || len(r.Inconclusive()) != 0 {
		t.Errorf("clean trace flagged or inconclusive: %v %q", Texts(r.Violations), r.Inconclusive())
	}
}

// Every other H shape the parse cannot fully account for is inconclusive
// too, naming the line: a cut-short ack or invocation, an invocation with
// an extra field or an unknown kind, an unknown verb, a completion (ok,
// fail or info) of an id no invocation introduced, a duplicate completion,
// a duplicate invocation, and a get acknowledged without its index or its
// value or with a garbled index. On the old parse each of these was a
// silent continue (or, for the duplicate ack, a silent rewrite of the op's
// return time).
func TestUnaccountableClientLineIsInconclusive(t *testing.T) {
	for _, tc := range []struct {
		name string          // the row's name
		fix  func() []string // builds the trace with the unaccountable line
		sub  string          // a substring of the Unreadable reason
	}{
		{"ack cut short", func() []string { return append(base(), line(1.1, "n3.0", "H ok")) }, "client line cut short (under 3 fields)"},
		{"invocation cut short", func() []string {
			return append(base(), line(1.2, "n3.0", "H inv 9 4 put k9"))
		}, "invocation without exactly its 8 fields"},
		{"invocation with an extra field", func() []string {
			return append(base(), line(1.2, "n3.0", "H inv 9 4 put k9 9.1 n0 extra"))
		}, "invocation without exactly its 8 fields"},
		{"invocation of an unknown kind", func() []string {
			return append(base(), line(1.2, "n3.0", "H inv 9 4 del k9 9.1 n0"))
		}, "invocation of an unknown op kind"},
		{"unknown verb okk", func() []string {
			return append(base(), line(1.2, "n3.0", "H okk 9 7"))
		}, "client line with an unknown verb"},
		{"unknown verb ack", func() []string {
			return append(base(), line(1.2, "n3.0", "H ack 9 7"))
		}, "client line with an unknown verb"},
		{"ok of an unknown op id", func() []string {
			return append(base(), line(1.2, "n3.0", "H ok 99 7"))
		}, "completion of an unknown op id 99"},
		{"fail of an unknown op id", func() []string {
			return append(base(), line(1.2, "n3.0", "H fail 99 timeout"))
		}, "completion of an unknown op id 99"},
		{"info of an unknown op id", func() []string {
			return append(base(), line(1.2, "n3.0", "H info 99 0 stale"))
		}, "completion of an unknown op id 99"},
		{"duplicate ok", func() []string {
			return append(base(), line(5.0, "n3.0", "H ok 1 5"))
		}, "duplicate completion of op id 1"},
		{"duplicate fail after ok", func() []string {
			return append(base(), line(5.0, "n3.0", "H fail 1 timeout"))
		}, "duplicate completion of op id 1"},
		{"duplicate invocation", func() []string {
			return append(base(), line(5.0, "n3.0", "H inv 1 0 get k0 log n0"))
		}, "duplicate invocation of op id 1"},
		{"get acknowledged without its index", func() []string {
			return withGetAck("H ok 2")
		}, "get acknowledgement without exactly its 5 fields"},
		{"get acknowledged without its value field", func() []string {
			return withGetAck("H ok 2 6")
		}, "get acknowledgement without exactly its 5 fields"},
		{"get acknowledged with a garbled index", func() []string {
			return withGetAck("H ok 2 6x 0.1")
		}, "client line with an unparsable index"},
	} {
		r := check(t, tc.fix()...)
		wantInconclusive(t, tc.name, r, tc.sub)
		if got := strings.Join(r.Warnings, "\n"); !strings.Contains(got, " | H ") {
			t.Errorf("%s: warning does not name the trace line: %q", tc.name, got)
		}
	}

	// The duplicate ack does not silently rewrite the op: the write is
	// counted once and the return time is the first ack's (1.03s).
	r := check(t, append(base(), line(5.0, "n3.0", "H ok 1 5"))...)
	if r.OKWrites != 1 {
		t.Errorf("duplicate ok: OKWrites = %d, want 1", r.OKWrites)
	}
	if got := r.History[0].Ret; got != int64(1.03e9) {
		t.Errorf("duplicate ok: op 1 returns at %d, want 1030000000 (the second ack moves nothing)", got)
	}

	// The duplicate invocation does not overwrite the op either: base's
	// put and get still count, and the history still holds base's two ops.
	r = check(t, append(base(), line(5.0, "n3.0", "H inv 1 0 get k0 log n0"))...)
	if r.OKWrites != 1 || r.OKReads != 1 || len(r.History) != 2 {
		t.Errorf("duplicate invocation: OKWrites=%d OKReads=%d history=%d, want 1 1 2", r.OKWrites, r.OKReads, len(r.History))
	}

	// An unread invocation stays out of the history whatever shape stopped
	// it (a dropped guard would enter it, with made-up fields).
	for name, inv := range map[string]string{
		"cut short":    "H inv 9 4 put k9",
		"extra field":  "H inv 9 4 put k9 9.1 n0 extra",
		"unknown kind": "H inv 9 4 del k9 9.1 n0",
	} {
		r := check(t, append(base(), line(1.2, "n3.0", inv))...)
		if len(r.History) != 2 {
			t.Errorf("%s: %d ops in the history, want 2 (base only)", name, len(r.History))
		}
	}
}

// dlines is one node's dump block with an explicit first/last/snap range,
// so a fixture can announce a range its LOG lines do not cover.
func dlines(t float64, who string, first, last, commit, snap int, logs ...[4]string) []string {
	d := "DUMP first=" + strconv.Itoa(first) + " last=" + strconv.Itoa(last) +
		" commit=" + strconv.Itoa(commit) + " applied=" + strconv.Itoa(commit) +
		" snap=" + strconv.Itoa(snap) + " term=2 state=Follower"
	out := []string{line(t, who, d)}
	for _, l := range logs {
		out = append(out, line(t, who, "LOG "+strings.Join(l[:], " ")))
	}
	return append(out, line(t, who, "FSM {}"))
}

// dumpBlock is dlines for shapes dlines cannot spell: a raw DUMP line (a
// garbled or missing field) and a block with no FSM terminator.
func dumpBlock(t float64, who, d string, fsm bool, logs ...string) []string {
	out := []string{line(t, who, d)}
	for _, l := range logs {
		out = append(out, line(t, who, l))
	}
	if fsm {
		out = append(out, line(t, who, "FSM {}"))
	}
	return out
}

// A server line whose numbers or hashes do not parse is inconclusive,
// naming the line, for every verb: LEADER, APPEND, APPLY, CHAIN (cut short,
// garbled number, malformed hash), DUMP (each field a check reads, garbled
// or missing) and LOG (cut short, garbled, malformed hash, or outside any
// block), and an FSM line outside a block or without its state. On the old
// parse each of these was a silent continue, or a 0 the checks read as a
// real number.
func TestUnparsableServerLineIsInconclusive(t *testing.T) {
	h := CmdHash("k0", "0.1")
	dump := "DUMP first=5 last=6 commit=5 applied=5 snap=0 term=2 state=Follower"
	dumpNoCommit := "DUMP first=5 last=6 applied=6 snap=0 term=2 state=Follower"
	for _, tc := range []struct {
		name  string   // the row's name
		lines []string // the lines added to base()
		sub   string   // a substring of the Unreadable reason
	}{
		{"leader cut short", []string{line(2, "n1.0", "LEADER")}, "leader line without exactly its 2 fields"},
		{"leader term garbled", []string{line(2, "n1.0", "LEADER x2")}, "server line with an unparsable term"},
		{"append cut short", []string{line(2, "n1.0", "APPEND 5 2 0")}, "append line without exactly its 5 fields"},
		{"append index garbled", []string{line(2, "n1.0", "APPEND 5x 2 0 "+h)}, "server line with an unparsable index or term"},
		{"append term garbled", []string{line(2, "n1.0", "APPEND 5 2x 0 "+h)}, "server line with an unparsable index or term"},
		{"append type garbled", []string{line(2, "n1.0", "APPEND 5 2 x "+h)}, "server line with an unparsable log type"},
		{"append hash malformed", []string{line(2, "n1.0", "APPEND 5 2 0 "+h+"!")}, "server line with a malformed entry hash"},
		{"apply cut short", []string{line(2, "n1.0", "APPLY 5 2")}, "apply line without exactly its 4 fields"},
		{"apply index garbled", []string{line(2, "n1.0", "APPLY 5x 2 aaaa")}, "server line with an unparsable index or term"},
		{"apply hash malformed", []string{line(2, "n1.0", "APPLY 5 2 aa!a")}, "server line with a malformed entry hash"},
		{"chain cut short", []string{line(2, "n1.0", "CHAIN 5")}, "chain line without exactly its 3 fields"},
		{"chain index garbled", []string{line(2, "n1.0", "CHAIN 5x aaaa")}, "server line with an unparsable index"},
		{"chain head malformed", []string{line(2, "n1.0", "CHAIN 5 aa!a")}, "server line with a malformed chain head"},
		{"log outside a dump block", []string{line(19, "n0.0", "LOG 5 2 0 "+h)}, "log line outside a dump block"},
		{"fsm outside a dump block", []string{line(19, "n0.0", "FSM {}")}, "fsm line outside a dump block"},
		{"dump commit missing", dumpBlock(19, "n0.0", dumpNoCommit, true, "LOG 5 2 0 "+h, "LOG 6 2 0 cccc"), "dump line without a guest's field layout"},
		{"dump first garbled", dumpBlock(19, "n0.0", "DUMP first=5x last=6 commit=5 applied=5 snap=0 term=2 state=Follower", true, "LOG 5 2 0 "+h, "LOG 6 2 0 cccc"), "dump line with an unparsable first index"},
		{"dump last garbled", dumpBlock(19, "n0.0", "DUMP first=5 last=6x commit=5 applied=5 snap=0 term=2 state=Follower", true, "LOG 5 2 0 "+h, "LOG 6 2 0 cccc"), "dump line with an unparsable last index"},
		{"dump commit garbled", dumpBlock(19, "n0.0", "DUMP first=5 last=6 commit=5x applied=5 snap=0 term=2 state=Follower", true, "LOG 5 2 0 "+h, "LOG 6 2 0 cccc"), "dump line with an unparsable commit index"},
		{"dump applied garbled", dumpBlock(19, "n0.0", "DUMP first=5 last=6 commit=5 applied=5x snap=0 term=2 state=Follower", true, "LOG 5 2 0 "+h, "LOG 6 2 0 cccc"), "dump line with an unparsable applied index"},
		{"dump snap garbled", dumpBlock(19, "n0.0", "DUMP first=5 last=6 commit=5 applied=5 snap=0x term=2 state=Follower", true, "LOG 5 2 0 "+h, "LOG 6 2 0 cccc"), "dump line with an unparsable snapshot index"},
		{"log cut short", dumpBlock(19, "n0.0", dump, true, "LOG 5 2 0 "+h, "LOG 6 2"), "log line without exactly its 5 fields"},
		{"log term garbled", dumpBlock(19, "n0.0", dump, true, "LOG 5 2 0 "+h, "LOG 6 2x 0 cccc"), "log line with an unparsable index or term"},
		{"log type garbled", dumpBlock(19, "n0.0", dump, true, "LOG 5 2 0 "+h, "LOG 6 2 x cccc"), "log line with an unparsable log type"},
		{"log hash malformed", dumpBlock(19, "n0.0", dump, true, "LOG 5 2 0 "+h, "LOG 6 2 0 cccc!"), "log line with a malformed entry hash"},
		{"fsm without its state", dumpBlock(19, "n0.0", dump, false, "LOG 5 2 0 "+h, "LOG 6 2 0 cccc", "FSM"), "fsm line cut short (under 2 fields)"},
	} {
		r := check(t, append(base(), tc.lines...)...)
		wantInconclusive(t, tc.name, r, tc.sub)
		if got := strings.Join(r.Warnings, "\n"); !strings.Contains(got, " | ") {
			t.Errorf("%s: warning does not name the trace line: %q", tc.name, got)
		}
	}
}

// A garbled DUMP or LOG number must not turn a violation off or on (review
// 993 P5b, P6): the block is unreadable and no check reads it, while the
// same block with the number spelled right still decides.
func TestGarbledDumpNumberIsNotAViolation(t *testing.T) {
	h := CmdHash("k0", "0.1")
	// p5b builds base, an APPLY at 6, and n0's dump with the given commit
	// field and LOG lines.
	p5 := func(commit string, log6 string) []string {
		return cat(base(),
			[]string{line(2, "n0.0", "APPLY 6 2 cccc")},
			dumpBlock(19, "n0.0", "DUMP first=5 last=6 commit="+commit+" applied=6 snap=0 term=2 state=Follower", true,
				"LOG 5 2 0 "+h, log6))
	}
	// P5b: commit=6x once turned the committed-entry check off.
	r := check(t, p5("6x", "LOG 6 2 0 dddd")...)
	wantInconclusive(t, "commit garbled", r, "dump line with an unparsable commit index")
	// Control P5a: commit=6 and the dump's entry 6 differs from the
	// applied one: a violation.
	r = check(t, p5("6", "LOG 6 2 0 dddd")...)
	if r.OK() || !strings.Contains(strings.Join(Texts(r.Violations), "\n"), "committed entry lost: n0 log has (t2,dddd) at committed index 6, applied was (t2,cccc)") {
		t.Errorf("commit=6 control: violations = %v", Texts(r.Violations))
	}

	// P6: LOG 6 2x once read term 0 and raised a false violation.
	r = check(t, p5("6", "LOG 6 2x 0 cccc")...)
	wantInconclusive(t, "log term garbled", r, "log line with an unparsable index or term")
	// Control: the term parses (0) and really differs from the applied
	// term: the same violation text, now from a number the guest wrote.
	r = check(t, p5("6", "LOG 6 0 0 cccc")...)
	if r.OK() || !strings.Contains(strings.Join(Texts(r.Violations), "\n"), "committed entry lost: n0 log has (t0,cccc) at committed index 6, applied was (t2,cccc)") {
		t.Errorf("term=0 control: violations = %v", Texts(r.Violations))
	}
	// Control: numbers right, entry right: clean and decided.
	r = check(t, p5("6", "LOG 6 2 0 cccc")...)
	if !r.OK() || len(r.Inconclusive()) != 0 {
		t.Errorf("clean control flagged or inconclusive: %v %q", Texts(r.Violations), r.Inconclusive())
	}
}

// A block marked Bad is read by no check: not the final-log pair walk, not
// the acked-write dump leg, not the logged-term table that dates an acked
// write. Each leg is pinned with a fixture whose Bad block would raise (or
// silence) a violation if the filter walked all dumps instead.
func TestBadDumpIsReadByNoCheck(t *testing.T) {
	h := CmdHash("k0", "0.1")
	dump := "DUMP first=5 last=6 commit=6 applied=6 snap=0 term=2 state=Follower"

	// Final-log matching: n0 and n1 disagree at index 6.
	badN1 := dumpBlock(19, "n1.0", dump, true, "LOG 5 2x 0 "+h, "LOG 6 2 0 dddd")
	r := check(t, append(base(), append(dumpBlock(19, "n0.0", dump, true, "LOG 5 2 0 "+h, "LOG 6 2 0 cccc"), badN1...)...)...)
	wantInconclusive(t, "log matching over a bad block", r, "log line with an unparsable index or term")
	r = check(t, append(base(), append(dumpBlock(19, "n0.0", dump, true, "LOG 5 2 0 "+h, "LOG 6 2 0 cccc"),
		dumpBlock(19, "n1.0", dump, true, "LOG 5 2 0 "+h, "LOG 6 2 0 dddd")...)...)...)
	if r.OK() || !strings.Contains(strings.Join(Texts(r.Violations), "\n"), "log matching: n0 and n1 agree at index 6") {
		t.Errorf("log matching control: violations = %v", Texts(r.Violations))
	}

	// The acked-write dump leg: n0's log holds another entry at the acked
	// index 5, and the block's applied index is garbled.
	r = check(t, append(base(),
		dumpBlock(19, "n0.0", "DUMP first=5 last=5 commit=5 applied=5x snap=0 term=2 state=Follower", true, "LOG 5 2 0 deadbeef")...)...)
	wantInconclusive(t, "acked-write leg over a bad block", r, "dump line with an unparsable applied index")
	r = check(t, append(base(),
		dumpBlock(19, "n0.0", "DUMP first=5 last=5 commit=5 applied=5 snap=0 term=2 state=Follower", true, "LOG 5 2 0 deadbeef")...)...)
	if r.OK() || !strings.Contains(strings.Join(Texts(r.Violations), "\n"), "acked write lost: k0=0.1 at index 5, final log of n0 has") {
		t.Errorf("acked-write control: violations = %v", Texts(r.Violations))
	}

	// The logged-term table: the acked write has no APPLY and no APPEND at
	// its index, so its term comes from dumps alone. n0's bad block holds
	// the only sighting of the acked entry (term 9); with the filter it
	// counts for nothing, and the refused line taints the log table, so
	// n1's stale entry is undecided, not "never logged" (review 1019
	// Y1(b): the refused LOG line may be the missing sighting). Without the
	// filter it would date the ack at term 9 and silence n1's entry (term
	// 3, past n1's commit 0) with no reason.
	noApply := []string{
		line(0.4, "n0.0", "LEADER 2"),
		line(1.0, "n3.0", "H inv 1 0 put k0 0.1 n0"),
		line(1.03, "n3.0", "H ok 1 5"),
	}
	r = check(t, cat(noApply,
		dumpBlock(19, "n0.0", "DUMP first=5 last=5 commit=0x applied=0 snap=0 term=2 state=Follower", true, "LOG 5 9 0 "+h),
		dumpBlock(19, "n1.0", "DUMP first=5 last=5 commit=0 applied=0 snap=0 term=2 state=Follower", true, "LOG 5 3 0 deadbeef"),
	)...)
	if len(r.Violations) != 1 || !strings.Contains(r.Violations[0].Text(), "acked write never applied") {
		t.Errorf("logged-term walk: violations = %q, want never-applied only", Texts(r.Violations))
	}
	if inc := r.Inconclusive(); len(inc) != 2 || !strings.Contains(inc[0], "dump line with an unparsable commit index") ||
		!strings.Contains(inc[1], "acked write at index 5 not decided: n1 holds (t3,deadbeef) past its commit") {
		t.Errorf("logged-term walk: Inconclusive() = %q, want the bad n0 block, then n1's entry undecided", inc)
	}
}

// A DUMP block with no FSM terminator is unfinished, and the run is
// inconclusive on that node's dump, once, whatever its LOG lines hold. The
// block is atomic in virtual time (the host fires events only between guest
// steps; the handler's writes never park the guest), so a healthy guest
// never produces the shape — it is pinned here as a trace the guest did not
// write this way. A finished block whose LOG lines do not cover the
// announced range, or that announces an impossible range (last < first, or
// entries with first=0 last=0), is a distinct shape with its own text.
func TestUnfinishedDumpIsInconclusive(t *testing.T) {
	h := CmdHash("k0", "0.1")
	dump := "DUMP first=5 last=6 commit=5 applied=5 snap=0 term=2 state=Follower"
	for _, tc := range []struct {
		name  string   // the row's name
		lines []string // the dump block added to base()
		sub   string   // a substring of the Unreadable reason
	}{
		{"full range, no terminator", dumpBlock(19, "n0.0", dump, false, "LOG 5 2 0 "+h, "LOG 6 2 0 cccc"), "unfinished dump: n0 announced first=5 last=6, but no FSM line ended the block"},
		{"with a hole, no terminator", dumpBlock(19, "n0.0", dump, false, "LOG 5 2 0 "+h), "unfinished dump: n0 announced first=5 last=6"},
		{"no LOG lines, no terminator", dumpBlock(19, "n0.0", dump, false), "unfinished dump: n0 announced first=5 last=6"},
		{"empty range with a LOG line", dumpBlock(19, "n0.0", "DUMP first=0 last=0 commit=0 applied=0 snap=0 term=2 state=Follower", true, "LOG 5 2 0 "+h), "incomplete dump: n0 announced first=0 last=0 snap=0, its LOG lines hold 1 indices (every index above snap=0 must be held, and none outside the range)"},
		{"last before first", dumpBlock(19, "n0.0", "DUMP first=7 last=5 commit=5 applied=5 snap=0 term=2 state=Follower", true, "LOG 5 2 0 "+h, "LOG 6 2 0 cccc", "LOG 7 2 0 dddd"), "incomplete dump: n0 announced first=7 last=5"},
	} {
		r := check(t, append(base(), tc.lines...)...)
		wantInconclusive(t, tc.name, r, tc.sub)
	}

	// An unfinished block that a later dump of the same node supersedes
	// decides nothing: only the latest dump per node is shape-checked.
	r := check(t, cat(base(),
		dumpBlock(10, "n0.0", dump, false, "LOG 5 2 0 "+h),
		dlines(19, "n0.0", 5, 6, 5, 0, [4]string{"5", "2", "0", h}, [4]string{"6", "2", "0", "cccc"}),
	)...)
	if !r.OK() || len(r.Inconclusive()) != 0 {
		t.Errorf("superseded unfinished dump flagged: %v %q", Texts(r.Violations), r.Inconclusive())
	}
}

// A DUMP block whose LOG lines do not cover exactly the announced
// first..last range left every dump check vacuous for that node: final-log
// matching had fewer common indices, "committed entry lost" fewer entries
// to walk, the acked-write dump leg no entry at the ack's index. It is
// inconclusive now, naming the node, for a gap anywhere in the range, for
// no LOG lines at all, and for an index outside the range.
func TestIncompleteDumpIsInconclusive(t *testing.T) {
	h := CmdHash("k0", "0.1")
	// base's acked write sits at index 5, so a present LOG 5 must match it.
	for _, tc := range []struct {
		name string      // the row's name
		logs [][4]string // n0's LOG lines as index, term, type, hash; nil = none
	}{
		{"zero LOG lines", nil},
		{"one missing in the middle", [][4]string{{"5", "2", "0", h}, {"7", "2", "0", "cccc"}}},
		{"first index missing", [][4]string{{"6", "2", "0", "bbbb"}, {"7", "2", "0", "cccc"}}},
		{"last index missing", [][4]string{{"5", "2", "0", h}, {"6", "2", "0", "bbbb"}}},
		{"an index outside the range", [][4]string{{"5", "2", "0", h}, {"6", "2", "0", "bbbb"}, {"7", "2", "0", "cccc"}, {"8", "2", "0", "dddd"}}},
	} {
		r := check(t, append(base(), dlines(19, "n0.0", 5, 7, 5, 0, tc.logs...)...)...)
		wantInconclusive(t, tc.name, r, "incomplete dump: n0 announced first=5 last=7")
	}

	// Well-formed dumps stay clean: after a snapshot the range starts at
	// the trailing logs' first index (snap may equal it), and an empty log
	// announces first=0 last=0 with no LOG line.
	for name, d := range map[string][]string{
		"full range":     dlines(19, "n0.0", 5, 7, 5, 0, [4]string{"5", "2", "0", h}, [4]string{"6", "2", "0", "bbbb"}, [4]string{"7", "2", "0", "cccc"}),
		"after snapshot": dlines(19, "n0.0", 5, 7, 7, 5, [4]string{"5", "2", "0", h}, [4]string{"6", "2", "0", "bbbb"}, [4]string{"7", "2", "0", "cccc"}),
		"empty log":      dlines(19, "n0.0", 0, 0, 0, 0),
	} {
		r := check(t, append(base(), d...)...)
		if !r.OK() || len(r.Inconclusive()) != 0 {
			t.Errorf("%s: flagged or inconclusive: %v %q", name, Texts(r.Violations), r.Inconclusive())
		}
	}

	// An incomplete block that a later dump of the same node supersedes
	// decides nothing: only the latest dump per node is checked.
	r := check(t, cat(base(),
		dlines(10, "n0.0", 5, 7, 5, 0, [4]string{"5", "2", "0", h}),
		dlines(19, "n0.0", 5, 7, 5, 0, [4]string{"5", "2", "0", h}, [4]string{"6", "2", "0", "bbbb"}, [4]string{"7", "2", "0", "cccc"}),
	)...)
	if !r.OK() || len(r.Inconclusive()) != 0 {
		t.Errorf("superseded incomplete dump flagged: %v %q", Texts(r.Violations), r.Inconclusive())
	}

	// The deciding node in the middle of the dumping nodes is the one
	// named, not the first or the last.
	r = check(t, cat(base(),
		dlines(19, "n0.0", 5, 7, 5, 0, [4]string{"5", "2", "0", h}, [4]string{"6", "2", "0", "bbbb"}, [4]string{"7", "2", "0", "cccc"}),
		dlines(19, "n1.0", 5, 7, 5, 0, [4]string{"5", "2", "0", h}),
		dlines(19, "n2.0", 5, 7, 5, 0, [4]string{"5", "2", "0", h}, [4]string{"6", "2", "0", "bbbb"}, [4]string{"7", "2", "0", "cccc"}),
	)...)
	wantInconclusive(t, "middle node", r, "incomplete dump: n1 announced first=5 last=7")
}

// Violations from the final-log checks come in one fixed order (node, then
// index), so two Check calls on the same trace print the same list and
// Summary the same first three. The fixture has committed-entry violations
// on all three nodes and two indices of one node, so any map order shows.
func TestViolationOrderSorted(t *testing.T) {
	applied := []string{
		line(0.4, "n0.0", "LEADER 2"),
		line(1.0, "n0.0", "APPLY 5 2 aaaa"), line(1.0, "n1.0", "APPLY 5 2 aaaa"), line(1.0, "n2.0", "APPLY 5 2 aaaa"),
		line(1.0, "n0.0", "APPLY 6 2 cccc"), line(1.0, "n1.0", "APPLY 6 2 cccc"), line(1.0, "n2.0", "APPLY 6 2 cccc"),
		line(1.0, "n0.0", "APPLY 7 2 dddd"), line(1.0, "n1.0", "APPLY 7 2 dddd"), line(1.0, "n2.0", "APPLY 7 2 dddd"),
	}
	dumps := cat(
		dlines(19, "n0.0", 5, 7, 7, 0, [4]string{"5", "2", "0", "bbbb"}, [4]string{"6", "2", "0", "eeee"}, [4]string{"7", "2", "0", "dddd"}),
		dlines(19, "n1.0", 5, 7, 7, 0, [4]string{"5", "2", "0", "bbbb"}, [4]string{"6", "2", "0", "cccc"}, [4]string{"7", "2", "0", "dddd"}),
		dlines(19, "n2.0", 5, 7, 7, 0, [4]string{"5", "2", "0", "aaaa"}, [4]string{"6", "2", "0", "cccc"}, [4]string{"7", "2", "0", "ffff"}),
	)
	want := []string{
		"log matching: n0 and n1 agree at index 7 (t2) but differ at 6: (t2,eeee) vs (t2,cccc)",
		"log matching: n0 and n2 agree at index 7 (t2) but differ at 5: (t2,bbbb) vs (t2,aaaa)",
		"log matching: n1 and n2 agree at index 7 (t2) but differ at 5: (t2,bbbb) vs (t2,aaaa)",
		"committed entry lost: n0 log has (t2,bbbb) at committed index 5, applied was (t2,aaaa)",
		"committed entry lost: n0 log has (t2,eeee) at committed index 6, applied was (t2,cccc)",
		"committed entry lost: n1 log has (t2,bbbb) at committed index 5, applied was (t2,aaaa)",
		"committed entry lost: n2 log has (t2,ffff) at committed index 7, applied was (t2,dddd)",
	}
	a := check(t, cat(applied, dumps)...)
	if len(a.Violations) != len(want) {
		t.Fatalf("%d violations, want %d:\n%s", len(a.Violations), len(want), strings.Join(Texts(a.Violations), "\n"))
	}
	// Twenty checks: a map iteration order that happens to match once
	// (a 3-entry map iterates as a rotation of its insertion order) must
	// not slip through. -count=50 re-runs the whole test on top.
	for n := 0; n < 20; n++ {
		b := check(t, cat(applied, dumps)...)
		for i := range want {
			if b.Violations[i].Text() != want[i] {
				t.Fatalf("check %d: violation %d = %q, want %q (full list:\n%s)", n, i, b.Violations[i].Text(), want[i], strings.Join(Texts(b.Violations), "\n"))
			}
		}
	}
	if s := a.Summary(); !strings.Contains(s, "VIOLATIONS=7: "+want[0]+" | "+want[1]+" | "+want[2]) {
		t.Fatalf("Summary lists another order or set: %s", s)
	}
}

// committedLostTrace is base() with (t2,cccc) applied at index 4 and n0's
// good dump block holding (t3,eeee) there below its commit, then a second
// n0 block whose commit is latest (a readable or a garbled value), and,
// with others, good blocks of n1 and n2 that agree with the applies.
func committedLostTrace(latest string, others bool) []string {
	tr := append(base(),
		line(2.0, "n0.0", "APPLY 4 2 cccc"),
		line(2.01, "n1.0", "APPLY 4 2 cccc"))
	tr = append(tr, dumpBlock(10, "n0.0", "DUMP first=4 last=5 commit=5 applied=5 snap=0 term=3 state=Follower", true, "LOG 4 3 0 eeee")...)
	tr = append(tr, dumpBlock(20, "n0.0", "DUMP first=4 last=4 commit="+latest+" applied=5 snap=0 term=3 state=Follower", true, "LOG 4 3 0 eeee")...)
	if others {
		for _, who := range []string{"n1.0", "n2.0"} {
			tr = append(tr, dumpBlock(20, who, "DUMP first=4 last=4 commit=5 applied=5 snap=0 term=3 state=Follower", true, "LOG 4 2 0 cccc")...)
		}
	}
	return tr
}

// Review 1030 P2: "committed entry lost" compares two parsed lines (a LOG
// at a committed index and an APPLY), so it reads every readable block. A
// later bad block of the same node (commit=5x) does not hide what the
// older good block shows, and two blocks showing one entry raise it once.
func TestBadLatestDumpKeepsCommittedLost(t *testing.T) {
	const want = "committed entry lost: n0 log has (t3,eeee) at committed index 4, applied was (t2,cccc)"
	for _, latest := range []string{"5", "5x"} {
		r := check(t, committedLostTrace(latest, false)...)
		if got := strings.Join(Texts(r.Violations), "\n"); strings.Count(got, want) != 1 {
			t.Errorf("latest commit=%s: violations %q, want %q once", latest, Texts(r.Violations), want)
		}
	}
	// Two good blocks, each with its own lost entry: the latest block's
	// first, then what the older one adds (SPEC.md invariant 23).
	tr := append(base(), line(2.0, "n0.0", "APPLY 4 2 cccc"), line(2.01, "n0.0", "APPLY 3 2 bbbb"))
	tr = append(tr, dumpBlock(10, "n0.0", "DUMP first=3 last=4 commit=4 applied=4 snap=0 term=3 state=Follower", true, "LOG 3 3 0 eeee", "LOG 4 2 0 cccc")...)
	tr = append(tr, dumpBlock(20, "n0.0", "DUMP first=3 last=4 commit=4 applied=4 snap=0 term=3 state=Follower", true, "LOG 3 2 0 bbbb", "LOG 4 3 0 ffff")...)
	r := check(t, tr...)
	wantOrder := []string{
		"committed entry lost: n0 log has (t3,ffff) at committed index 4, applied was (t2,cccc)",
		"committed entry lost: n0 log has (t3,eeee) at committed index 3, applied was (t2,bbbb)",
	}
	if !slices.Equal(Texts(r.Violations), wantOrder) {
		t.Errorf("two blocks: violations %q, want %q", Texts(r.Violations), wantOrder)
	}
}

// Each block is judged by its own commit, and the dedupe key is the
// (index, entry) pair (SPEC.md invariant 23; #513 review round 5 B3). n0
// applied (t2,cccc) at 4. Own commit: the older block has commit=3 and a
// different, uncommitted entry at 4, which the latest block (commit=4)
// replaced by the applied one: no violation, where the latest or the
// largest commit would report the older entry. One index, two entries:
// both blocks are committed at 4 and each holds its own lost entry, so both
// are reported, the latest block's first; a dedupe on the index alone
// would report one.
func TestCommittedLostReadsEachBlocksCommit(t *testing.T) {
	tr := append(base(), line(2.0, "n0.0", "APPLY 4 2 cccc"))
	block := func(at float64, commit, log4 string) []string {
		return dumpBlock(at, "n0.0", "DUMP first=3 last=4 commit="+commit+" applied="+commit+" snap=0 term=3 state=Follower", true, "LOG 3 2 0 bbbb", "LOG 4 "+log4)
	}
	r := check(t, cat(tr, block(10, "3", "3 0 eeee"), block(20, "4", "2 0 cccc"))...)
	if lost := strings.Join(Texts(r.Violations), "\n"); strings.Contains(lost, "committed entry lost") {
		t.Errorf("own commit: violations %q, want no committed entry lost", Texts(r.Violations))
	}
	r = check(t, cat(tr, block(10, "4", "3 0 eeee"), block(20, "4", "3 0 ffff"))...)
	want := []string{
		"committed entry lost: n0 log has (t3,ffff) at committed index 4, applied was (t2,cccc)",
		"committed entry lost: n0 log has (t3,eeee) at committed index 4, applied was (t2,cccc)",
	}
	if !slices.Equal(Texts(r.Violations), want) {
		t.Errorf("one index, two entries: violations %q, want %q", Texts(r.Violations), want)
	}
}

// Departure 5 of #513: a bad latest block makes its node count as not
// dumped for the final-log checks; an older block is no stand-in. n0's
// older block is incomplete (it announces 4..5 and holds 4): read as n0's
// final log, it would be an "incomplete dump" and n0 would count as dumped.
func TestBadLatestDumpCountsAsNoDump(t *testing.T) {
	r := check(t, committedLostTrace("5x", true)...)
	if warn := strings.Join(r.Warnings, "\n"); !strings.Contains(warn, "only 2/3 servers dumped their logs") {
		t.Errorf("warnings %q, want only 2/3 servers dumped", r.Warnings)
	}
	if inc := strings.Join(r.Inconclusive(), "\n"); strings.Contains(inc, "incomplete dump: n0") {
		t.Errorf("Inconclusive() = %q: n0's older block read as its final log", r.Inconclusive())
	}
	// The control: with the latest block readable, n0 dumped.
	if r := check(t, committedLostTrace("5", true)...); strings.Contains(strings.Join(r.Warnings, "\n"), "servers dumped") {
		t.Errorf("control: warnings %q, want all 3 dumped", r.Warnings)
	}
}

// Review 1030 P5: only an APPLY is refused (the one that dates the ack at
// t4), the APPEND at t2 is read, and n2 holds (t3,eeee) past its commit.
// The refused APPLY has one field too many (its index is at no known
// field), and with its term garbled it names the ack's index 5: either way
// the index gate makes the op
// undecided before the dump leg reads a term: never "acked write lost"
// from the lower t2.
func TestRefusedApplyLeavesPastCommitEntryUndecided(t *testing.T) {
	h := CmdHash("k0", "0.1")
	trace := func(x string) []string {
		return cat([]string{
			line(1.0, "n3.0", "H inv 1 0 put k0 0.1 n0"),
			line(1.01, "n0.0", "APPEND 5 2 0 "+h),
			line(1.02, "n1.0", "APPLY 5 4 "+h+x),
			line(1.03, "n3.0", "H ok 1 5"),
		}, dumpBlock(19, "n2.0", "DUMP first=4 last=5 commit=4 applied=4 snap=0 term=3 state=Follower", true, "LOG 4 2 0 aaaa", "LOG 5 3 0 eeee"))
	}
	if r := check(t, trace("")...); !r.OK() || len(r.Inconclusive()) != 0 {
		t.Errorf("control: violations %q, inconclusive %q, want neither", Texts(r.Violations), r.Inconclusive())
	}
	r := check(t, trace(" x")...)
	if got := strings.Join(Texts(r.Violations), "\n"); strings.Contains(got, "acked write") {
		t.Errorf("refused APPLY: violations %q, want no acked write violation", Texts(r.Violations))
	}
	gate := "acked write of op 1 not decided: a refused line names no index: " + line(1.02, "n1.0", "APPLY 5 4 "+h+" x")
	if inc := r.Inconclusive(); !slices.Contains(inc, gate) {
		t.Errorf("refused APPLY: Inconclusive() = %q, want %q", inc, gate)
	}
	termTr := trace("")
	termTr[2] = line(1.02, "n1.0", "APPLY 5 4x "+h)
	r = check(t, termTr...)
	if got := strings.Join(Texts(r.Violations), "\n"); strings.Contains(got, "acked write") {
		t.Errorf("refused APPLY term: violations %q, want no acked write violation", Texts(r.Violations))
	}
	gate = "acked write of op 1 not decided: a refused line names its index 5: " + termTr[2]
	if inc := r.Inconclusive(); !slices.Contains(inc, gate) {
		t.Errorf("refused APPLY term: Inconclusive() = %q, want %q", inc, gate)
	}
	// The apply-table backstop: with no APPLY at 5 and a refused one at 6,
	// the ack's term is the APPEND's t2, and n2's (t3,eeee) past its commit
	// stays undecided, never "acked write lost".
	tr := trace("")
	tr[2] = line(1.02, "n1.0", "APPLY 6 4x "+h)
	r = check(t, tr...)
	if got := strings.Join(Texts(r.Violations), "\n"); strings.Contains(got, "acked write") {
		t.Errorf("refused APPLY at 6: violations %q, want no acked write violation", Texts(r.Violations))
	}
	if inc := strings.Join(r.Inconclusive(), "\n"); !strings.Contains(inc, "acked write at index 5 not decided: n2 holds (t3,eeee) past its commit") {
		t.Errorf("refused APPLY at 6: Inconclusive() = %q, want the undecided dump leg", r.Inconclusive())
	}
}
