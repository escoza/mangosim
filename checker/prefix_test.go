package checker

import (
	"slices"
	"strings"
	"testing"
)

// The line prefix (SPEC.md invariant 22, #513 review round 8 B1): a guest
// line is "<sec>.<9 digits> n<N>.<inc> | <msg>", as host/sim.go tracef
// prints it. splitGuest accepts exactly that and refuses every other
// prefix, so no check reads a guessed time or node.
func TestLinePrefixGrammar(t *testing.T) {
	type acc struct {
		line, who, msg string
		t              int64
		node, inc      int
	}
	for _, c := range []acc{
		{"1.200000000 n3.0  | H ok 2 6 0.1", "n3.0", "H ok 2 6 0.1", 1_200_000_000, 3, 0},
		{"0.000000000 n0.0  | LEADER 2", "n0.0", "LEADER 2", 0, 0, 0},
		{"12.000000001 n10.12 | APPLY 5 2 ab", "n10.12", "APPLY 5 2 ab", 12_000_000_001, 10, 12},
		{"1.200000000 n03.007 | x", "n03.007", "x", 1_200_000_000, 3, 7},
		{"9223372035.999999999 n0.0  | x", "n0.0", "x", 9_223_372_035_999_999_999, 0, 0},
		{"1.200000000 n1.0  | a | b", "n1.0", "a | b", 1_200_000_000, 1, 0},
		{"1.200000000 n1.0  | ", "n1.0", "", 1_200_000_000, 1, 0},
	} {
		pre, msg, guest, ok, _ := splitGuest(c.line)
		if !guest || !ok || pre != (linePrefix{c.t, c.who, c.node, c.inc}) || msg != c.msg {
			t.Errorf("%q: got %+v msg %q guest=%v ok=%v, want %+v msg %q", c.line, pre, msg, guest, ok, linePrefix{c.t, c.who, c.node, c.inc}, c.msg)
		}
	}
	for _, l := range []string{
		"1.200000000 n0.0  disk: fsync ino=3 LOST",
		"1.200000000 sim   LIVENESS core=n0",
		"",
		// A host line that quotes a guest string with " | " in it: its
		// first word after the who field is a host word (trace.Parse).
		"1.200000000 n1.0  spawn by n0.0: sh -c a | b",
		"1.200000000 n0.0  error x | APPLY 5 3 ff",
		"1.200000000 n0.0  exec | x: not found",
	} {
		if _, _, guest, _, _ := splitGuest(l); guest {
			t.Errorf("%q: a guest line, want a host line", l)
		}
	}
	// A guest line edited inside its prefix, or with its separator glued to
	// the message, is no host line: its first word is no host word, so the
	// line is refused.
	for _, l := range []string{
		"1.200000000 n3 0  | x",
		"1.200000000 n3.0  |H ok 2 6 0.1",
		"1.2 00000000 n3.0  | x",
		"1.200000000 n 3.0  | x",
		"1.200000000 n3. 0  | x",
	} {
		if _, _, guest, ok, _ := splitGuest(l); !guest || ok {
			t.Errorf("%q: guest=%v ok=%v, want a refused guest line", l, guest, ok)
		}
	}
	for _, c := range []struct{ name, line string }{
		{"time suffix", "1.200000000x n3.0  | H ok 2 6 0.1"},
		{"time x. prefix", "x.200000000 n3.0  | H ok 2 6 0.1"},
		{"time no dot", "1200000000 n3.0  | H ok 2 6 0.1"},
		{"time two dots", "1.20000.000 n3.0  | H ok 2 6 0.1"},
		{"time seconds empty", ".200000000 n3.0  | H ok 2 6 0.1"},
		{"time fraction empty", "1. n3.0  | H ok 2 6 0.1"},
		{"time fraction short", "1.20000000 n3.0  | H ok 2 6 0.1"},
		{"time fraction long", "1.2000000000 n3.0  | H ok 2 6 0.1"},
		{"time seconds sign", "+1.200000000 n3.0  | H ok 2 6 0.1"},
		{"time fraction sign", "1.+20000000 n3.0  | H ok 2 6 0.1"},
		{"time fraction letter", "1.20000000x n3.0  | H ok 2 6 0.1"},
		{"time seconds overflow", "9223372036.000000000 n3.0  | H ok 2 6 0.1"},
		{"who without n", "1.200000000 x3.0  | H ok 2 6 0.1"},
		{"who n dropped", "1.200000000 3.0  | H ok 2 6 0.1"},
		{"who node empty", "1.200000000 n.0  | H ok 2 6 0.1"},
		{"who node letter", "1.200000000 nx.0  | H ok 2 6 0.1"},
		{"who node sign", "1.200000000 n+3.0  | H ok 2 6 0.1"},
		{"who node overflow", "1.200000000 n2147483648.0  | H ok 2 6 0.1"},
		{"who no dot", "1.200000000 n3  | H ok 2 6 0.1"},
		{"inc empty", "1.200000000 n3.  | H ok 2 6 0.1"},
		{"inc letter", "1.200000000 n3.x  | H ok 2 6 0.1"},
		{"inc suffix", "1.200000000 n3.0x | H ok 2 6 0.1"},
		{"inc overflow", "1.200000000 n3.2147483648  | H ok 2 6 0.1"},
		{"field added", "1.200000000 0 n3.0  | H ok 2 6 0.1"},
		{"field appended", "1.200000000 n3.0 0 | H ok 2 6 0.1"},
		{"time dropped", "n3.0  | H ok 2 6 0.1"},
		{"time empty", " n3.0  | H ok 2 6 0.1"},
		{"who dropped", "1.200000000 | H ok 2 6 0.1"},
		{"both dropped", " | H ok 2 6 0.1"},
	} {
		pre, msg, guest, ok, _ := splitGuest(c.line)
		if !guest || ok || pre != (linePrefix{}) || msg != "H ok 2 6 0.1" {
			t.Errorf("%s (%q): got %+v msg %q guest=%v ok=%v, want refused with its msg", c.name, c.line, pre, msg, guest, ok)
		}
	}
}

// A raft line whose prefix splitGuest refuses is Unreadable and adds no
// violation. The first three base()[8] rows are the review's "base() line
// 8" probes (#513 review round 8 B1): before the fix each was read with a
// guessed time and gave "linearizability: history of 2 ops is not
// linearizable".
func TestMalformedPrefixRaftLineIsRefused(t *testing.T) {
	b := base()
	if r := check(t, b...); len(r.Unreadable) != 0 || len(r.Violations) != 0 {
		t.Fatalf("base not clean: unreadable %q, violations %q", r.Unreadable, Texts(r.Violations))
	}
	for _, c := range []struct {
		name string
		at   int // the base line replaced
		repl string
	}{
		{"base()[8] time suffix", 8, "1.200000000x n3.0  | H ok 2 6 0.1"},
		{"base()[8] time x. prefix", 8, "x.200000000 n3.0  | H ok 2 6 0.1"},
		{"base()[8] time no dot", 8, "1200000000 n3.0  | H ok 2 6 0.1"},
		{"base()[8] time empty", 8, " n3.0  | H ok 2 6 0.1"},
		{"base()[8] time fraction short", 8, "1.20000000 n3.0  | H ok 2 6 0.1"},
		{"base()[8] inc not a number", 8, "1.200000000 n3.x  | H ok 2 6 0.1"},
		{"base()[8] prefix field added", 8, "1.200000000 0 n3.0  | H ok 2 6 0.1"},
		{"base()[8] prefix field appended", 8, "1.200000000 n3.0 0 | H ok 2 6 0.1"},
		{"base()[8] prefix field dropped", 8, "n3.0  | H ok 2 6 0.1"},
		{"base()[1] invocation time suffix", 1, "1.000000000x n3.0  | H inv 1 0 put k0 0.1 n0"},
		{"base()[4] APPLY time no dot", 4, "1020000000 n0.0  | APPLY 5 2 " + CmdHash("k0", "0.1")},
	} {
		ls := slices.Clone(b)
		ls[c.at] = c.repl
		r := check(t, ls...)
		want := prefixReason + c.repl
		if !slices.Contains(r.Unreadable, want) {
			t.Errorf("%s: unreadable %q, want %q", c.name, r.Unreadable, want)
		}
		if len(r.Violations) != 0 {
			t.Errorf("%s: refused, yet violations %q", c.name, Texts(r.Violations))
		}
	}
}

// prefixReason is the Unreadable reason of a guest line whose prefix
// splitGuest refuses, before the line itself; neitherReason the reason of
// a line that holds no " | " at all (Parse's hasBar is false).
const (
	prefixReason  = "guest line with a malformed time or node prefix: "
	neitherReason = "trace line that is neither a host nor a guest line: "
)

// lvLines is the liveness trace tr with its line at replaced by repl.
func lvLines(tr []byte, at, repl string) []byte {
	return []byte(strings.Replace(string(tr), at+"\n", repl+"\n", 1))
}

// Every guest line whose prefix splitGuest refuses is refused, whatever
// its msg (#513 review round 9 B1). The CLIENT DONE and "raft:" rows are
// the review's probes (TestProbeR9Liveness): before the fix each edited
// line was dropped with no refusal, and the CLIENT DONE edits made
// "liveness: leader without commit" (Unreadable empty), the step-down and
// restart edits hid "no core leader". The controls keep the line as the
// host prints it.
func TestMalformedPrefixGuestLineIsRefused(t *testing.T) {
	done := lvTrace("", nil, lvDone)
	nocore := lvTraceClient(false, "", []string{lvFollower}, lvPutN2...)
	stale := lvTraceClient(false, "", []string{lvRestart}, lvPutN2...)
	if r := Check(done, 3); len(liveViolations(r)) != 0 || !strings.Contains(strings.Join(r.Liveness.Inconclusive, "|"), "client finished (CLIENT DONE at 17s)") {
		t.Fatalf("CLIENT DONE control: %q / %q", liveViolations(r), r.Liveness.Inconclusive)
	}
	for name, tr := range map[string][]byte{"step-down": nocore, "restart": stale} {
		if r := Check(tr, 3); len(r.Unreadable) != 0 || r.Liveness.Kind != "no core leader" {
			t.Fatalf("%s control: %q, unreadable %q", name, liveViolations(r), r.Unreadable)
		}
	}
	for _, c := range []struct {
		name     string // the row's name
		tr       []byte // the base trace
		at, repl string // the base line, and its edit
	}{
		{"CLIENT DONE time suffix", done, lvDone, "17.000000000x n3.0  | CLIENT DONE ops=40"},
		{"CLIENT DONE time no dot", done, lvDone, "17000000000 n3.0  | CLIENT DONE ops=40"},
		{"CLIENT DONE time fraction short", done, lvDone, "17.00000000 n3.0  | CLIENT DONE ops=40"},
		{"CLIENT DONE inc not a number", done, lvDone, "17.000000000 n3.x  | CLIENT DONE ops=40"},
		{"CLIENT DONE prefix field added", done, lvDone, "17.000000000 0 n3.0  | CLIENT DONE ops=40"},
		{"raft: step-down time suffix", nocore, lvFollower, "13.000000000x n0.0  | raft: [INFO] raft: entering follower state"},
		{"raft: step-down inc not a number", nocore, lvFollower, "13.000000000 n0.x  | raft: [INFO] raft: entering follower state"},
		{"raft: restart time suffix", stale, lvRestart, "12.000000000x n0.1  | raft: [INFO] raft: initial configuration"},
	} {
		r := Check(lvLines(c.tr, c.at, c.repl), 3)
		// The trace holds put 1 acked at 5 (base()[:7]), so the refused
		// line gates its join too (round 13: whatever the line holds).
		want := []string{prefixReason + c.repl, "acked write of op 1 not decided: a refused line names no index: " + c.repl}
		if !slices.Equal(r.Unreadable, want) {
			t.Errorf("%s: unreadable %q, want %q", c.name, r.Unreadable, want)
		}
		if len(r.Violations) != 0 || r.Liveness == nil || len(r.Liveness.Inconclusive) == 0 {
			t.Errorf("%s: violations %q, liveness %+v, want none and an inconclusive reason", c.name, Texts(r.Violations), r.Liveness)
		}
	}
	// Bodies no check reads are refused too: the line may be any fact.
	for _, c := range []struct{ name, repl string }{
		{"panic", "1.300000000x n0.0  | panic: boom"},
		{"FATAL", "1.300000000 n0.x  | FATAL boom"},
		{"other text", "1.300000000 0 n1.0  | hello"},
		{"empty msg", "1.30000000 n1.0  | "},
	} {
		r := check(t, append(base(), c.repl)...)
		want := []string{prefixReason + c.repl, "acked write of op 1 not decided: a refused line names no index: " + c.repl}
		if !slices.Equal(r.Unreadable, want) || len(r.Violations) != 0 {
			t.Errorf("%s: unreadable %q, violations %q, want %q and no violation", c.name, r.Unreadable, Texts(r.Violations), want)
		}
	}
	// A host line that quotes " | " is no guest line: it is not refused.
	for _, l := range []string{"1.300000000 n1.0  spawn by n0.0: sh -c a | b", "1.300000000 n0.0  error x | APPLY 5 3 ff"} {
		if r := check(t, append(base(), l)...); len(r.Unreadable) != 0 || len(r.Violations) != 0 {
			t.Errorf("%q: unreadable %q, violations %q, want neither", l, r.Unreadable, Texts(r.Violations))
		}
	}
}

// Liveness pass 2 taints on a guest line it skips for its prefix, on its
// own: given no parse taint, a CLIENT DONE with a refused prefix leaves
// "leader without commit" undecided, not a violation.
func TestLivenessSkipTaints(t *testing.T) {
	if _, v := checkLiveness(lvTrace("", nil), 3, taint{}); len(v) != 1 || !strings.Contains(v[0].Text(), "leader without commit") {
		t.Fatalf("control: %q, want leader without commit", Texts(v))
	}
	bad := "17.000000000x n3.0  | CLIENT DONE ops=40"
	res, v := checkLiveness(lvTrace("", nil, bad), 3, taint{})
	got := strings.Join(res.Inconclusive, "|")
	if len(v) != 0 || !strings.Contains(got, "leader without commit not decided") || !strings.Contains(got, bad) {
		t.Fatalf("skipped line: violations %q, inconclusive %q", Texts(v), res.Inconclusive)
	}
	// The reason quotes the first skipped line (SPEC.md invariant 22), not
	// a later one.
	later := "17.500000000 n3.0 x | CLIENT DONE ops=41"
	res, v = checkLiveness(lvTrace("", nil, bad, later), 3, taint{})
	got = strings.Join(res.Inconclusive, "|")
	if len(v) != 0 || !strings.Contains(got, bad) || strings.Contains(got, later) {
		t.Fatalf("two skipped lines: violations %q, inconclusive %q, want the first one quoted", v, res.Inconclusive)
	}
}

// The passes that split lines themselves skip a guest line whose prefix
// is refused: no store, guest-fatal or damage fact comes from it. Each
// control is the same line as the host prints it.
func TestRefusedGuestLineFeedsNoPass(t *testing.T) {
	recov := func(p string) []byte {
		return storeTrace(openLine("n2.0"), hostLine(9.28, "n2.0", "exit 137"), p, hostLine(9.61, "n2.1", "exit 2"))
	}
	wantOne(t, storeRules(recov(line(9.61, "n2.1", "panic: sealed")), 3), "store recovery: n2.1")
	wantNone(t, storeRules(recov("9.610000000x n2.1  | panic: sealed"), 3))
	wantOne(t, guestFatalRules(storeTrace(line(0.1, "n1.0", "FATAL boom")), 3), "guest fatal: n1.0")
	wantNone(t, guestFatalRules(storeTrace("0.100000000x n1.0  | FATAL boom"), 3))
	stop := "panic: store: fail-stop"
	if r := Check(lvTrace("", []string{line(13.2, "n1.0", stop)}), 3); !slices.Equal(r.Liveness.Damaged, []string{"n1 fail-stop at 13.2s"}) {
		t.Fatalf("damage control: %q", r.Liveness.Damaged)
	}
	if r := Check(lvTrace("", []string{"13.200000000x n1.0  | " + stop}), 3); len(r.Liveness.Damaged) != 0 {
		t.Fatalf("refused fail-stop line tagged the core: %q", r.Liveness.Damaged)
	}
}
