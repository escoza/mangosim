package checker

import (
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// Refusal-site scenarios: every refusal site taints, and a refusal never hides a violation.

// One reaching test per refusal site (plan §4): a control trace whose
// absence check raises want, and the same trace with the absent fact's
// line present but refused, where the check is undecided instead. keep is
// a violation the refusal must leave in place (the site taints only its
// own table).
func TestRefusalSiteReachesItsCheck(t *testing.T) {
	h7 := CmdHash("k7", "7.1")
	h := CmdHash("k0", "0.1")
	readK8 := []string{line(2.1, "n3.0", "H inv 12 5 get k8 log n0"), line(2.2, "n3.0", "H ok 12 9 8.1")}
	acked8 := []string{line(1.5, "n3.0", "H inv 9 2 put k7 7.1 n0"), line(1.6, "n3.0", "H ok 9 8")}
	lin := "linearizability: history of"
	linU := "linearizability not decided"
	never := "acked write never applied"
	neverG := "acked write of op 9 not decided: a refused line names its index 8: "
	neverAny := "acked write of op 9 not decided: a refused line names no index: "
	logged := "was never logged"
	loggedU := "acked write at index 5 not decided: n1 holds (t4,eeee) past its commit"
	for _, tc := range []struct {
		name, refused, want, undecided, keep string   // the row's name, the refused line, the control's violation, the undecided reason, a violation the refusal leaves ("" = none)
		control                              []string // the trace without the refused line
		at                                   int      // where the refused line goes in control
	}{
		{"MalformedHeaderIsRefused/client", "2.0 n3.0x | H inv 11 4 put k8 8.1 n1", lin, linU, "", cat(base(), readK8), len(base())},
		// A line trace.Parse refuses gates every index (round 13), so the
		// refused n0.0x APPLY 8 no longer names index 8: anyIdx.
		{"MalformedHeaderIsRefused/server", "1.55 n0.0x | APPLY 8 2 " + h7, never, neverAny, "", cat(base(), acked8), len(base()) + 1},
		{"DuplicateInvocationIsInconclusive", line(2.0, "n3.0", "H inv 1 4 put k8 8.1 n1"), lin, linU, "", cat(base(), readK8), len(base())},
		{"UnknownOpKindIsInconclusive", line(2.0, "n3.0", "H inv 11 4 pux k8 8.1 n1"), lin, linU, "", cat(base(), readK8), len(base())},
		{"UnparsableProcessIsInconclusive", line(2.0, "n3.0", "H inv 11 4x put k8 8.1 n1"), lin, linU, "", cat(base(), readK8), len(base())},
		{"MalformedServerNameIsInconclusive", line(2.0, "n3.0", "H inv 11 4 put k8 8.1 x1"), lin, linU, "", cat(base(), readK8), len(base())},
		{"ShortInvocationIsInconclusive", line(2.0, "n3.0", "H inv 11 4 put k8 8.1"), lin, linU, "", cat(base(), readK8), len(base())},
		{"UnparsableOpIDIsInconclusive", line(2.0, "n3.0", "H inv 1x 4 put k8 8.1 n1"), lin, linU, "", cat(base(), readK8), len(base())},
		{"ShortClientLineIsInconclusive", line(2.0, "n3.0", "H inv"), lin, linU, "", cat(base(), readK8), len(base())},
		{"UnknownClientVerbIsInconclusive", line(2.0, "n3.0", "H inx 11 4 put k8 8.1 n1"), lin, linU, "", cat(base(), readK8), len(base())},
		{"CompletionWithoutInvocationTaintsHistory/ok", line(2.0, "n3.0", "H ok 11 9"), lin, linU, "", cat(base(), readK8), len(base())},
		{"CompletionWithoutInvocationTaintsHistory/info", line(2.0, "n3.0", "H info 11 0 timeout x"), lin, linU, "", cat(base(), readK8), len(base())},
		{"CompletionWithoutInvocationTaintsHistory/fail", line(2.0, "n3.0", "H fail 11 x"), lin, linU, "", cat(base(), readK8), len(base())},
		{"ApplyUnparsableIndexHidesNeverApplied", line(1.55, "n0.0", "APPLY 8x 2 "+h7), never, neverAny, "", cat(base(), acked8), len(base()) + 1},
		{"ApplyUnparsableTermHidesNeverApplied", line(1.55, "n0.0", "APPLY 8 2x "+h7), never, neverG, "", cat(base(), acked8), len(base()) + 1},
		{"ApplyMalformedHashHidesNeverApplied", line(1.55, "n0.0", "APPLY 8 2 X"+h7), never, neverG, "", cat(base(), acked8), len(base()) + 1},
		{"ApplyShortHidesNeverApplied", line(1.55, "n0.0", "APPLY 8 2"), never, neverAny, "", cat(base(), acked8), len(base()) + 1},
		{"AppendUnparsableIndexIsInconclusive", line(1.01, "n0.0", "APPEND 5x 3 0 "+h), logged, loggedU, never, noApplyTrace(false, false), 1},
		{"AppendUnparsableTermIsInconclusive", line(1.01, "n0.0", "APPEND 5 3x 0 "+h), logged, loggedU, never, noApplyTrace(false, false), 1},
		{"AppendUnparsableTypeIsInconclusive", line(1.01, "n0.0", "APPEND 5 3 0x "+h), logged, loggedU, never, noApplyTrace(false, false), 1},
		{"AppendMalformedHashIsInconclusive", line(1.01, "n0.0", "APPEND 5 3 0 X"+h), logged, loggedU, never, noApplyTrace(false, false), 1},
		{"AppendShortIsInconclusive", line(1.01, "n0.0", "APPEND 5 3 0"), logged, loggedU, never, noApplyTrace(false, false), 1},
		// Same: the refused APPEND gates the op before its dump leg runs,
		// so the undecided reason is the anyIdx gate, not the dump leg.
		{"MalformedHeaderIsRefused/append", "1.01 n0.0x | APPEND 5 3 0 " + h, logged, "acked write of op 1 not decided: a refused line names no index", "", noApplyTrace(false, false), 1},
	} {
		ctrl := check(t, tc.control...)
		if !strings.Contains(strings.Join(Texts(ctrl.Violations), "\n"), tc.want) {
			t.Errorf("%s control: violations %q, want %q", tc.name, Texts(ctrl.Violations), tc.want)
		}
		ls := append(append(append([]string(nil), tc.control[:tc.at]...), tc.refused), tc.control[tc.at:]...)
		r := check(t, ls...)
		got := strings.Join(Texts(r.Violations), "\n")
		if strings.Contains(got, tc.want) {
			t.Errorf("%s: violations %q, want no %q", tc.name, Texts(r.Violations), tc.want)
		}
		if tc.keep != "" && !strings.Contains(got, tc.keep) {
			t.Errorf("%s: violations %q, want %q kept (the refusal taints one table)", tc.name, Texts(r.Violations), tc.keep)
		}
		if tc.keep == "" && !r.OK() {
			t.Errorf("%s: violations %q, want none", tc.name, Texts(r.Violations))
		}
		inc := strings.Join(r.Inconclusive(), "\n")
		if !strings.Contains(inc, tc.undecided) || !strings.Contains(inc, ": "+tc.refused) {
			t.Errorf("%s: Inconclusive() = %q, want %q and the refusal of %q", tc.name, r.Inconclusive(), tc.undecided, tc.refused)
		}
	}
}

// Review 1019 Y1(b): a bad dump block hides the acked entry from "never
// logged". n0's LOG of the acked entry is refused (its block is bad); n1
// and n2 hold a stale t2 entry past their commit. The truth is clean: with
// the LOG line readable, the run has no violation. And noApplyTrace(false,
// true) with n0's acked LOG refused: the bad block tainted the log table,
// so the dump leg is undecided while "never applied" stays.
func TestBadDumpHidesNeverLogged(t *testing.T) {
	h := CmdHash("k0", "0.1")
	trace := func(log5 string) []string {
		return cat([]string{
			line(1.0, "n3.0", "H inv 1 0 put k0 0.1 n0"),
			line(1.02, "n0.0", "APPLY 5 3 "+h),
			line(1.03, "n3.0", "H ok 1 5"),
		}, dumpBlock(19, "n0.0", "DUMP first=4 last=5 commit=5 applied=5 snap=0 term=3 state=Leader", true, "LOG 4 2 0 aaaa", log5),
			dumpBlock(19, "n1.0", "DUMP first=4 last=5 commit=4 applied=4 snap=0 term=3 state=Follower", true, "LOG 4 2 0 aaaa", "LOG 5 2 0 eeee"),
			dumpBlock(19, "n2.0", "DUMP first=4 last=5 commit=4 applied=4 snap=0 term=3 state=Follower", true, "LOG 4 2 0 aaaa", "LOG 5 2 0 eeee"))
	}
	if r := check(t, trace("LOG 5 3 0 "+h)...); !r.OK() || len(r.Inconclusive()) != 0 {
		t.Errorf("control: violations %q, inconclusive %q, want neither", Texts(r.Violations), r.Inconclusive())
	}
	// Review probe verbatim: the APPLY refused too.
	r := check(t, append(trace("LOG 5 3 0 "+h+" x"), line(1.02, "n0.0", "APPLY 5 3 "+h+" x"))...)
	if !r.OK() {
		t.Errorf("probe Y1(b): violations %q, want none", Texts(r.Violations))
	}
	ls := noApplyTrace(false, true)
	for i, l := range ls {
		if strings.HasSuffix(l, "| LOG 5 3 0 "+h) {
			ls[i] = line(19, "n0.0", "LOG 5 3x 0 "+h)
		}
	}
	r = check(t, ls...)
	got := strings.Join(Texts(r.Violations), "\n")
	if strings.Contains(got, "acked write lost") || !strings.Contains(got, "acked write never applied") {
		t.Errorf("bad n0 block: violations %q, want never-applied only", Texts(r.Violations))
	}
	if inc := strings.Join(r.Inconclusive(), "\n"); !strings.Contains(inc, "acked write at index 5 not decided: n1 holds (t4,eeee) past its commit") {
		t.Errorf("bad n0 block: Inconclusive() = %q, want the undecided dump leg", r.Inconclusive())
	}
}

// Review 1019 Y1(c): a refused APPEND (and APPLY) at a higher term must
// not lower the ack's term. Read, n1's lines date the ack at t4, so n2's
// t3 entry past its commit is silent. With both refused, the refused APPLY
// (one field too many, so its index is at no known field) gates every op
// (the index gate, anyIdx). With only the APPEND refused and no
// APPLY, the max over what was read is t2, and the log-table guard must
// come before the term case; "never applied" stays (the refusal taints the
// log table only).
func TestRefusedAppendDoesNotLowerAckTerm(t *testing.T) {
	h := CmdHash("k0", "0.1")
	trace := func(x string) []string {
		return cat([]string{
			line(1.0, "n3.0", "H inv 1 0 put k0 0.1 n0"),
			line(1.01, "n0.0", "APPEND 5 2 0 "+h),
			line(1.01, "n1.0", "APPEND 5 4 0 "+h+x),
			line(1.02, "n1.0", "APPLY 5 4 "+h+x),
			line(1.03, "n3.0", "H ok 1 5"),
		}, dumpBlock(19, "n2.0", "DUMP first=4 last=5 commit=4 applied=4 snap=0 term=3 state=Follower", true, "LOG 4 2 0 aaaa", "LOG 5 3 0 eeee"))
	}
	if r := check(t, trace("")...); !r.OK() {
		t.Errorf("control: violations %q, want none", Texts(r.Violations))
	}
	r := check(t, trace(" x")...)
	if !r.OK() {
		t.Errorf("refused n1 lines: violations %q, want none", Texts(r.Violations))
	}
	gate := "acked write of op 1 not decided: a refused line names no index: " + line(1.02, "n1.0", "APPLY 5 4 "+h+" x")
	if inc := r.Inconclusive(); !slices.Contains(inc, gate) {
		t.Errorf("refused n1 lines: Inconclusive() = %q, want %q", inc, gate)
	}
	appendOnly := slices.Delete(trace(" x"), 3, 4) // no APPLY
	r = check(t, appendOnly...)
	if !slices.Equal(Texts(r.Violations), []string{neverApplied}) {
		t.Errorf("refused APPEND, no APPLY: violations %q, want only %q", Texts(r.Violations), neverApplied)
	}
	if inc := strings.Join(r.Inconclusive(), "\n"); !strings.Contains(inc, "acked write at index 5 not decided: n2 holds (t3,eeee) past its commit") {
		t.Errorf("refused APPEND, no APPLY: Inconclusive() = %q, want the undecided dump leg", r.Inconclusive())
	}
}

// A5: liveness reads the absence of a put ack. The client's ack of put 91
// is refused (an unknown verb), so "client stuck" is undecided; the
// control without the line is client stuck, and with the ack readable the
// core progressed.
func TestRefusedAckIsNotClientStuck(t *testing.T) {
	put := line(15.5, "n3.0", "H inv 91 9 put k0 0.3 n0")
	mk := func(ack ...string) *Report {
		return Check(lvTrace("", nil, append([]string{line(15, "n0.0", "APPLY 6 2 aa"), put}, ack...)...), 3)
	}
	if v := liveViolations(mk()); len(v) != 1 || !strings.HasPrefix(v[0], "liveness: client stuck") {
		t.Fatalf("control: %q, want client stuck", v)
	}
	if r := mk(line(16, "n3.0", "H ok 91 7")); len(liveViolations(r)) != 0 || len(r.Liveness.Inconclusive) != 0 {
		t.Fatalf("readable ack: %q / %q, want progress", liveViolations(r), r.Liveness.Inconclusive)
	}
	r := mk(line(16, "n3.0", "H ox 91 7"))
	if v := liveViolations(r); len(v) != 0 || r.Liveness.Kind != "" {
		t.Errorf("refused ack: %q (kind %q), want none", v, r.Liveness.Kind)
	}
	if inc := strings.Join(r.Liveness.Inconclusive, "\n"); !strings.Contains(inc, "liveness: client stuck not decided") || !strings.Contains(inc, "H ox 91 7") {
		t.Errorf("refused ack: liveness inconclusive %q, want client stuck undecided naming the line", r.Liveness.Inconclusive)
	}
}

// A refusal removes evidence, never creates a conflict, so a check on two
// parsed facts that disagree stays a violation beside any refused line
// (mutant 6 of the plan: a conflict check that consults the taint). The
// refused line goes first, so the taint is set while the conflict is
// parsed, and last. The acked-write rows join the ack to raft lines, so
// a refused APPLY whose index does not parse gates them (it may be the
// first APPLY at 5: TestRefusedRaftLineGatesItsIndex), and one naming
// another index (9) leaves them decided.
func TestRefusalKeepsConflictViolations(t *testing.T) {
	noIndex := line(0.1, "n0.0", "APPLY 9x 2 aa")
	malformed := "0.1 n3.0x | H inv 11 4 put k8 8.1 n1" // trace.Parse refuses it: every table, every index
	every := []string{
		malformed,
		noIndex,
		line(0.1, "n0.0", "APPLY 9 2 XX"),
		line(0.1, "n0.0", "APPEND 9x 2 0 aa"),
		line(0.1, "n3.0", "H inx 11"),
	}
	for _, tc := range []struct {
		name, want string   // the row's name, the conflict violation it adds
		extra      []string // the lines added to the trace
	}{
		{"election safety", "election safety: term 2 won by n0.0 and n1.0", []string{line(0.5, "n1.0", "LEADER 2")}},
		{"state machine safety", "state machine safety: index 5 applied as", []string{line(1.05, "n2.0", "APPLY 5 2 dddd")}},
		{"log matching entries", "log matching: entry (index 5, term 2)", []string{line(1.05, "n2.0", "APPEND 5 2 0 dddd")}},
		{"acked write lost (apply)", "acked write lost: k0=0.1 acknowledged at index 5, but n2.0 applied dddd there", nil},
		{"acked write lost (committed dump)", "acked write lost: k0=0.1 at index 5, final log of n2 has (t2,dddd)",
			dumpBlock(19, "n2.0", "DUMP first=5 last=5 commit=5 applied=5 snap=0 term=2 state=Follower", true, "LOG 5 2 0 dddd")},
	} {
		tr := base()
		if tc.name == "acked write lost (apply)" {
			// n2's APPLY is the only one at the acked index.
			tr = []string{line(1.0, "n3.0", "H inv 1 0 put k0 0.1 n0"), line(1.02, "n2.0", "APPLY 5 2 dddd"), line(1.03, "n3.0", "H ok 1 5")}
		}
		tr = append(tr, tc.extra...)
		for _, refused := range every {
			for _, ls := range [][]string{append([]string{refused}, tr...), append(append([]string(nil), tr...), refused)} {
				r := check(t, ls...)
				// A line that names no index (a refused APPLY whose index does
				// not parse, or any line trace.Parse refuses) gates the join.
				gated := (refused == noIndex || refused == malformed) && strings.HasPrefix(tc.name, "acked write")
				if !gated && !strings.Contains(strings.Join(Texts(r.Violations), "\n"), tc.want) {
					t.Errorf("%s beside %q: violations %q, want %q", tc.name, refused, Texts(r.Violations), tc.want)
				}
				gate := "acked write of op 1 not decided: a refused line names no index: " + refused
				if gated && (strings.Contains(strings.Join(Texts(r.Violations), "\n"), "acked write") || !slices.Contains(r.Unreadable, gate)) {
					t.Errorf("%s beside %q: violations %q, unreadable %q, want only the gate %q", tc.name, refused, Texts(r.Violations), r.Unreadable, gate)
				}
				if !refuses(r, []string{refused}) {
					t.Errorf("%s beside %q: not refused: %q", tc.name, refused, r.Unreadable)
				}
			}
		}
	}
}

// Every refusal site taints a table, and liveness reads all three: one
// refused line per site (parse.go, in source order) turns the control's
// "client stuck" into an undecided reason naming the line. pre is what the
// line needs before it (an invocation for an ack, a DUMP for a LOG).
func TestEveryRefusalSiteTaints(t *testing.T) {
	inv91 := line(15.5, "n3.0", "H inv 91 9 put k0 0.3 n0")
	inv92 := line(15.5, "n3.0", "H inv 92 9 get k0 log n0")
	// liveness's own walk reads an ack after At as progress, so a refused
	// put ack goes before At, where it is no progress either way.
	early := line(13.4, "n3.0", "H inv 91 9 put k0 0.3 n0")
	dump := line(19, "n0.0", "DUMP first=1 last=1 commit=1 applied=1 snap=0 term=2")
	for _, tc := range []struct {
		site, refused, pre string // the refusal site, the refused line, a line placed before it ("" = none)
		names              string // the op id the refused line names, "" = none (the site refuses before the id parses, or is a raft line)
		gate               string // "before:<msg>" or "after:<msg>": a client line naming op 1 at this site, placed before or after base()'s op 1 lines; "" = the site leaves no join to gate
	}{
		{"malformed prefix", "15.6 n0.0x | APPLY 7 2 aa", "", "", ""},
		{"H shape", "H inv", "", "", ""},
		{"op id", "H inv 9x 9 put k0 0.3 n0", "", "", ""},
		{"inv shape", "H inv 91 9 put k0 0.3 n0 extra", "", "91", "after:H inv 1 9 put k0 0.3 n0 extra"},
		{"duplicate inv", "H inv 1 9 put k0 0.3 n0", "", "1", "after:H inv 1 9 put k0 0.3 n0"},
		{"process id", "H inv 91 9x put k0 0.3 n0", "", "91", "before:H inv 1 9x put k0 0.3 n0"},
		{"op kind", "H inv 91 9 pux k0 0.3 n0", "", "91", "before:H inv 1 9 pux k0 0.3 n0"},
		{"server name", "H inv 91 9 put k0 0.3 x0", "", "91", "before:H inv 1 9 put k0 0.3 x0"},
		{"ok of unknown id", "H ok 95 7", "", "95", "before:H ok 1 5"},
		{"duplicate ok", "H ok 1 5", "", "1", "after:H ok 1 5"},
		{"put ack shape", "H ok 91 7 1 2", early, "91", ""},
		{"put ack index", "H ok 91 7x", early, "91", ""},
		{"put ack index 0", "H ok 91 0", early, "91", ""},
		{"get ack shape", "H ok 92 9", inv92, "92", ""},
		{"get ack index", "H ok 92 9x 0.1", inv92, "92", ""},
		{"info shape", "H info 91", inv91, "91", "after:H info 1"},
		{"info status", "H info 91 0x timeout", inv91, "91", "after:H info 1 0x timeout"},
		{"info of unknown id", "H info 95 0 timeout", "", "95", "before:H info 1 0 timeout"},
		{"duplicate fail", "H fail 1 x", "", "1", "after:H fail 1 x"},
		{"unknown client verb", "H inx 91", "", "91", "after:H inx 1"},
		{"APPLY shape", "APPLY 7 2", "", "", ""},
		{"APPEND shape", "APPEND 7 2 0", "", "", ""},
		{"LEADER term", "LEADER 2x", "", "", ""},
		{"CHAIN index", "CHAIN 7x aa", "", "", ""},
		{"CHAIN head", "CHAIN 7 XX", "", "", ""},
		{"APPEND index", "APPEND 7x 2 0 aa", "", "", ""},
		{"APPEND type", "APPEND 7 2 0x aa", "", "", ""},
		{"APPEND hash", "APPEND 7 2 0 XX", "", "", ""},
		{"APPLY index", "APPLY 7x 2 aa", "", "", ""},
		{"APPLY hash", "APPLY 7 2 XX", "", "", ""},
		{"DUMP layout", "DUMP first=1 bogus=1", "", "", ""},
		{"DUMP term", "DUMP first=1 last=1 commit=1 applied=1 snap=0 term=2x", "", "", ""},
		{"DUMP field", "DUMP first=1x last=1 commit=1 applied=1 snap=0 term=2", "", "", ""},
		{"LOG outside a block", "LOG 1 2 0 aa", "", "", ""},
		{"LOG index", "LOG 1x 2 0 aa", dump, "", ""},
		{"LOG type", "LOG 1 2 0x aa", dump, "", ""},
		{"LOG hash", "LOG 1 2 0 XX", dump, "", ""},
		{"FSM outside a block", "FSM x", "", "", ""},
	} {
		refused := tc.refused
		if !strings.Contains(refused, " | ") {
			who, at := "n0.0", 15.6
			if strings.HasPrefix(refused, "H ") {
				who = "n3.0"
			}
			switch tc.pre {
			case dump:
				at = 19
			case early:
				at = 13.5
			}
			refused = line(at, who, refused)
		}
		extra := []string{line(15, "n0.0", "APPLY 6 2 aa")}
		if tc.pre != "" {
			extra = append(extra, tc.pre)
		}
		ctrl := Check(lvTrace("", nil, extra...), 3)
		if v := liveViolations(ctrl); len(v) != 1 || !strings.HasPrefix(v[0], "liveness: client stuck") {
			t.Errorf("%s control: %q, want client stuck", tc.site, v)
			continue
		}
		r := Check(lvTrace("", nil, append(extra, refused)...), 3)
		if !refuses(r, []string{refused}) {
			t.Errorf("%s: %q not refused: Unreadable %q", tc.site, refused, r.Unreadable)
		}
		if v := liveViolations(r); len(v) != 0 {
			t.Errorf("%s: %q refused, yet %q", tc.site, refused, v)
		}
		if inc := strings.Join(r.Liveness.Inconclusive, "\n"); !strings.Contains(inc, "client stuck not decided") {
			t.Errorf("%s: liveness inconclusive %q, want client stuck undecided", tc.site, r.Liveness.Inconclusive)
		}
		// The op gate: a site after the op id parses records the id
		// (opTaint), and no other site does.
		pt := parseTrace(lvTrace("", nil, append(extra, refused)...), 3, &Report{Leaders: map[uint64]string{}})
		want := map[int]string{}
		if tc.names != "" {
			// The expected id comes from the test's own literal, never
			// the parse's iparse (review round 14: an expectation the
			// code under test computes cannot catch the code being wrong).
			id, err := strconv.Atoi(tc.names)
			if err != nil {
				t.Fatalf("%s: bad names literal %q", tc.site, tc.names)
			}
			want[id] = refused
		}
		if !maps.Equal(pt.opTaint, want) {
			t.Errorf("%s: opTaint %v, want %v", tc.site, pt.opTaint, want)
		}
		// The gated op is undecided, naming the line: the same site with
		// op 1, base()'s acked put at 5, named. A refused put ack leaves
		// its op acked at no index, and a get has no join, so those sites
		// gate no join (their gate is "").
		if tc.gate == "" {
			continue
		}
		where, msg, _ := strings.Cut(tc.gate, ":")
		g := line(1.5, "n3.0", msg)
		ls := append(base()[:7], g)
		if where == "before" {
			g = line(0.9, "n3.0", msg)
			ls = cat([]string{g}, base()[:7])
		}
		gr := check(t, ls...)
		gateText := "acked write of op 1 not decided: a refused line names its id: " + g
		if !slices.Contains(gr.Unreadable, gateText) || len(gr.Violations) != 0 {
			t.Errorf("%s: gate trace %s: violations %q, Unreadable %q, want the op 1 gate and no violation", tc.site, where, Texts(gr.Violations), gr.Unreadable)
		}
	}
}

// A refused client line that names an op makes that op's joins undecided,
// whatever the site (op gate, SPEC.md invariant 22), and leaves every other
// op decided. Review 1030 P1: op 1's invocation carries id 2, so the real
// "H inv 2" is refused as a duplicate and "H ok 2 6" joins op 1's put: an
// "acked write lost" made by the refusal. An ok before its invocation is
// refused as unknown and names the op too. A refused line that names
// another op, or no op, keeps "never applied" and "acked write lost" of an
// untainted op (the history taint is no longer read there).
func TestRefusalNamingAnOpGatesIt(t *testing.T) {
	jb := joinBase()
	if r := check(t, jb...); !r.OK() || len(r.Unreadable) != 0 {
		t.Fatalf("joinBase: violations %q, unreadable %q, want neither", Texts(r.Violations), r.Unreadable)
	}
	p1 := append([]string(nil), jb...)
	p1[1] = line(1.0, "n3.0", "H inv 2 0 put k0 0.1 n0")
	// The first refused line naming the op is the one the gate names.
	early := cat([]string{line(0.9, "n3.0", "H ok 1 5")}, jb, []string{line(2.0, "n3.0", "H ok 1 5")})
	for _, tc := range []struct {
		name  string   // the row's name
		ls    []string // the trace
		gated []string // "op N: <line>" for each op the refusal gates
	}{
		{"P1 duplicate id before the real one", p1, []string{"op 2: " + jb[1+1]}},
		{"ok of an op before its invocation", early, []string{"op 1: " + early[0]}},
	} {
		r := check(t, tc.ls...)
		if !r.OK() {
			t.Errorf("%s: violations %q, want none", tc.name, Texts(r.Violations))
		}
		for _, g := range tc.gated {
			id, l, _ := strings.Cut(g, ": ")
			want := "acked write of " + id + " not decided: a refused line names its id: " + l
			if !slices.Contains(r.Unreadable, want) {
				t.Errorf("%s: Unreadable %q, want %q", tc.name, r.Unreadable, want)
			}
		}
	}
	// Untainted ops stay decided beside a refused client line naming another
	// op (95), or none (op 0 is the id a line without one would name).
	lost := []string{line(1.0, "n3.0", "H inv 0 0 put k0 0.1 n0"), line(1.02, "n2.0", "APPLY 5 2 dddd"), line(1.03, "n3.0", "H ok 0 5")}
	for _, refused := range []string{line(0.1, "n3.0", "H ok 95 7"), line(0.1, "n3.0", "H inv"), line(0.1, "n3.0", "H inv 9x 0 put k0 0.1 n0")} {
		for _, tc := range []struct {
			ls   []string // the trace, before the refused line is added
			want string   // the violation the refusal must leave
		}{
			{noApplyTrace(false, false), neverApplied},
			{lost, "acked write lost: k0=0.1 acknowledged at index 5, but n2.0 applied dddd there"},
		} {
			r := check(t, append([]string{refused}, tc.ls...)...)
			if !refuses(r, []string{refused}) || !strings.Contains(strings.Join(Texts(r.Violations), "\n"), tc.want) {
				t.Errorf("beside %q: violations %q, unreadable %q, want %q kept", refused, Texts(r.Violations), r.Unreadable, tc.want)
			}
		}
	}
}
