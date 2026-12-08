package checker

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// Tests for "acked write lost everywhere" (checkAckedEverywhere): an acked
// write whose index no readable final dump holds and no snapshot covers, with
// a quorum of readable final dumps. Rows E1-E15 of the rule's test plan (the checker-rules plan of 2026-12-01).

const eClass = "acked write lost everywhere"

// eViol is the violation for k=v acked at idx, with n readable dumps listed.
func eViol(k, v string, idx uint64, n int, dumps ...string) string {
	return fmt.Sprintf("%s: %s=%s acknowledged at index %d, but none of %d final logs holds index %d and no snapshot covers it (%s)",
		eClass, k, v, idx, n, idx, strings.Join(dumps, ", "))
}

const eEmpty = "last=0 snap=0"

// emptyDump is a finished empty final dump (the M1 shape: every store came back empty).
func emptyDump(t float64, who string) []string {
	return dumpBlock(t, who, "DUMP first=0 last=0 commit=0 applied=0 snap=0 term=2 state=Follower", true)
}

// logDump is a final dump with the given range, commit, applied and snapshot, its LOG lines, and
// an FSM line when fsm is set.
func logDump(t float64, who string, first, last, commit, applied, snap uint64, fsm bool, logs ...string) []string {
	return dumpBlock(t, who, fmt.Sprintf("DUMP first=%d last=%d commit=%d applied=%d snap=%d term=2 state=Follower",
		first, last, commit, applied, snap), fsm, logs...)
}

// logLines are LOG lines for first..last, term 2, type 0, hash h.
func logLines(first, last uint64, h string) []string {
	var out []string
	for i := first; i <= last; i++ {
		out = append(out, fmt.Sprintf("LOG %d 2 0 %s", i, h))
	}
	return out
}

// amnesiaBoot is an amnesiac boot of node n ("n0"): the lost fsync at 0 s goes before the
// run's guest lines (eRow.pre), the power loss at 2 s and the empty boot at 2.1 s after them.
func amnesiaBoot(n string) (pre, post []string) {
	pre = []string{hostLn(0, n+".0", lostFsync)}
	post = []string{hostLn(2, n+".0", "KILL (power loss)"), hostLn(2, n+".0", crashLost),
		line(2.1, n+".1", "APPEND 1 1 1 bd1e6aba")}
	return pre, post
}

// withClient rewrites the client of a base() trace (n3) to n<N>, for runs with other servers counts.
func withClient(ls []string, n int) []string {
	out := make([]string, len(ls))
	for i, l := range ls {
		out[i] = strings.ReplaceAll(l, " n3.0  | ", fmt.Sprintf(" n%d.0  | ", n))
	}
	return out
}

// eRow is one row: what the rule says on a trace. The trace is pre, base() (one put k0=0.1 acked at
// index 5 at 1.03 s, one get acked at index 6) and lines, checked with servers servers (0 = 3).
type eRow struct {
	name       string   // the row
	pre        []string // host lines before base()
	lines      []string // the rest of the trace
	servers    int      // servers; 0 = 3
	viol       []string // the violations of the class, in order; nil = none
	other      int      // violations of every other class
	warnings   []string // the rule's own lines: the "... not judged for total loss" warning, then its "... not decided: no final log holds it" Unreadable; nil = none
	unreadable int      // len(Report.Unreadable)
}

// eLine reports whether a warning or Unreadable line is the rule's own.
func eLine(w string) bool {
	return strings.Contains(w, "not judged for total loss") || strings.Contains(w, "no final log holds it")
}

// runERow checks the trace and compares the verdict and every text the rule prints.
func runERow(t *testing.T, tc eRow) *Report {
	t.Helper()
	servers := tc.servers
	if servers == 0 {
		servers = 3
	}
	baseLines := base()
	if servers != 3 {
		baseLines = withClient(baseLines, servers)
	}
	ls := append(append(append([]string{}, tc.pre...), baseLines...), tc.lines...)
	r := Check([]byte(strings.Join(ls, "\n")+"\n"), servers)
	if got := violsWith(r, eClass); !reflect.DeepEqual(got, tc.viol) {
		t.Errorf("%s: violations = %q, want %q", tc.name, got, tc.viol)
	}
	if got := len(r.Violations) - len(violsWith(r, eClass)); got != tc.other {
		t.Errorf("%s: %d violations of other classes (%q), want %d", tc.name, got, Texts(r.Violations), tc.other)
	}
	var own []string
	for _, w := range r.Warnings {
		if eLine(w) {
			own = append(own, w)
		}
	}
	if !reflect.DeepEqual(own, tc.warnings) {
		t.Errorf("%s: rule lines = %q, want %q", tc.name, own, tc.warnings)
	}
	if len(r.Unreadable) != tc.unreadable {
		t.Errorf("%s: %d Unreadable lines %q, want %d", tc.name, len(r.Unreadable), r.Unreadable, tc.unreadable)
	}
	return r
}

// The state matrix: the M1 shape and its excuses.
func TestAckedEverywhere(t *testing.T) {
	h := CmdHash("k0", "0.1")
	all3 := []string{"n0 " + eEmpty, "n1 " + eEmpty, "n2 " + eEmpty}
	three := func(d float64) []string {
		return append(append(emptyDump(d, "n0.0"), emptyDump(d, "n1.0")...), emptyDump(d, "n2.0")...)
	}
	for _, tc := range []eRow{
		// E1: the M1 shape. The get acked at index 6 is not judged (only puts are).
		{"E1 three empty dumps", nil, three(19), 0, []string{eViol("k0", "0.1", 5, 3, all3...)}, 0, nil, 0},
		// E2: seeds 2 and 8 of the spike, two empty dumps and a node that never dumps: still a quorum.
		{"E2 two empty dumps, one node down", nil, append(emptyDump(19, "n0.0"), emptyDump(19, "n1.0")...), 0,
			[]string{eViol("k0", "0.1", 5, 2, "n0 "+eEmpty, "n1 "+eEmpty)}, 0, nil, 0},
		// E3: one empty dump of three: under a quorum, not judged; a warning.
		{"E3 one empty dump", nil, emptyDump(19, "n0.0"), 0, nil, 0,
			[]string{"1 acked writes not judged for total loss: only 1/3 final logs"}, 0},
		// E4: one dump holds index 5, whoever it is (the walk reads every dump, not the first or the last only).
		{"E4 first dump holds the index", nil, append(append(logDump(19, "n0.0", 4, 6, 6, 6, 0, true,
			"LOG 4 2 0 aaaa", "LOG 5 2 0 "+h, "LOG 6 2 0 cccc"), emptyDump(19, "n1.0")...), emptyDump(19, "n2.0")...), 0, nil, 0, nil, 0},
		{"E4 middle dump holds the index", nil, append(append(emptyDump(19, "n0.0"), logDump(19, "n1.0", 4, 6, 6, 6, 0, true,
			"LOG 4 2 0 aaaa", "LOG 5 2 0 "+h, "LOG 6 2 0 cccc")...), emptyDump(19, "n2.0")...), 0, nil, 0, nil, 0},
		{"E4 last dump holds the index", nil, append(append(emptyDump(19, "n0.0"), emptyDump(19, "n1.0")...),
			logDump(19, "n2.0", 4, 6, 6, 6, 0, true, "LOG 4 2 0 aaaa", "LOG 5 2 0 "+h, "LOG 6 2 0 cccc")...), 0, nil, 0, nil, 0},
		// E4b: with any content: the entry's content is checkAckedDumps's job (its two violations), not this rule's.
		{"E4b a dump holds the index with another entry", nil, append(append(logDump(19, "n0.0", 4, 6, 6, 6, 0, true,
			"LOG 4 2 0 aaaa", "LOG 5 2 0 dddd", "LOG 6 2 0 cccc"), emptyDump(19, "n1.0")...), emptyDump(19, "n2.0")...), 0, nil, 2, nil, 0},
		// E5: a snapshot that covers index 5: silent (what the snapshot holds is rule L's and linearizability's).
		{"E5 snapshot covers the index", nil, threeLogs(49, 70, 70, 70, 64), 0, nil, 0, nil, 0},
		{"E5b snap equals applied", nil, threeLogs(49, 70, 70, 64, 64), 0, nil, 0, nil, 0},
		{"E5c the index equals the snapshot", nil, threeLogs(6, 70, 70, 64, 5), 0, nil, 0, nil, 0},
		// E6: snap above applied on every dump: the dumps are whole (every index of first..last is held), and a
		// snapshot above applied covers nothing: a violation.
		{"E6 snap above applied", nil, threeLogs(49, 70, 70, 10, 64), 0,
			[]string{eViol("k0", "0.1", 5, 3, "n0 last=70 snap=64", "n1 last=70 snap=64", "n2 last=70 snap=64")}, 0, nil, 0},
		// E7: truncation alone is no excuse: first=10 with no snapshot, and a snapshot that does not reach index 5.
		{"E7 truncated log, no snapshot", nil, threeLogs(10, 12, 12, 12, 0), 0,
			[]string{eViol("k0", "0.1", 5, 3, "n0 last=12 snap=0", "n1 last=12 snap=0", "n2 last=12 snap=0")}, 0, nil, 0},
		{"E7b snapshot below the index", nil, threeLogs(0, 0, 1, 1, 1), 0,
			[]string{eViol("k0", "0.1", 5, 3, "n0 last=0 snap=1", "n1 last=0 snap=1", "n2 last=0 snap=1")}, 0, nil, 0},
		// E9: two unfinished blocks and an empty one: under a quorum, not judged; Unreadable already holds the
		// unfinished blocks, so no warning of this rule; never a pass.
		{"E9 two unfinished blocks", nil, append(append(logDump(19, "n0.0", 0, 0, 0, 0, 0, false), logDump(19, "n1.0", 0, 0, 0, 0, 0, false)...),
			emptyDump(19, "n2.0")...), 0, nil, 0, nil, 2},
		{"E9b one incomplete block", nil, append(logDump(19, "n0.0", 4, 6, 6, 6, 0, true, "LOG 4 2 0 aaaa", "LOG 6 2 0 cccc"), emptyDump(19, "n1.0")...), 0, nil, 0,
			[]string{"1 acked writes not judged for total loss: only 1/3 final logs"}, 1},
		// E9c: two refused (bad) blocks and an empty one: the bad ones are no readable dump, so one dump is under
		// a quorum: not judged, the refusals are in Unreadable, and the warning names the node without a block.
		{"E9c two refused blocks", nil, append(append(
			dumpBlock(19, "n0.0", "DUMP first=0 last=0 commit=0 applied=0 snap=0 term=2 state=Follower", true, "LOG 5 2 0 zz"),
			dumpBlock(19, "n1.0", "DUMP first=0 last=0 commit=0 applied=0 snap=0 term=2 state=Follower", true, "LOG 5 2 0 zz")...),
			emptyDump(19, "n2.0")...), 0, nil, 0,
			[]string{"1 acked writes not judged for total loss: only 1/3 final logs"}, 2},
		// E10: a dump older than the ack is not final evidence: counted as missing, so two empty ones are a quorum
		// (the old one holds the index: still a violation), and at the ack's own time it is still missing.
		{"E10 one dump older than the ack", nil, append(append(logDump(1.02, "n0.0", 4, 6, 6, 6, 0, true,
			"LOG 4 2 0 aaaa", "LOG 5 2 0 "+h, "LOG 6 2 0 cccc"), emptyDump(19, "n1.0")...), emptyDump(19, "n2.0")...), 0,
			[]string{eViol("k0", "0.1", 5, 2, "n1 "+eEmpty, "n2 "+eEmpty)}, 0, nil, 0},
		{"E10b one dump at the ack's time", nil, append(append(logDump(1.03, "n0.0", 4, 6, 6, 6, 0, true,
			"LOG 4 2 0 aaaa", "LOG 5 2 0 "+h, "LOG 6 2 0 cccc"), emptyDump(19, "n1.0")...), emptyDump(19, "n2.0")...), 0,
			[]string{eViol("k0", "0.1", 5, 2, "n1 "+eEmpty, "n2 "+eEmpty)}, 0, nil, 0},
		{"E10c one dump just after the ack", nil, append(append(logDump(1.04, "n0.0", 4, 6, 6, 6, 0, true,
			"LOG 4 2 0 aaaa", "LOG 5 2 0 "+h, "LOG 6 2 0 cccc"), emptyDump(19, "n1.0")...), emptyDump(19, "n2.0")...), 0, nil, 0, nil, 0},
		{"E10d two dumps older than the ack", nil, append(append(emptyDump(1.02, "n0.0"), emptyDump(1.02, "n1.0")...), emptyDump(19, "n2.0")...), 0, nil, 0,
			[]string{"1 acked writes not judged for total loss: only 1/3 final logs"}, 0},
		// E10e: every dump older than the ack: held, none readable. Not the "no dump at all" state: CheckWith's
		// 0/M warning counts blocks, not their time, so this rule's warning is the only line, and it names 0.
		{"E10e all three dumps older than the ack", nil, three(1.02), 0, nil, 0,
			[]string{"1 acked writes not judged for total loss: only 0/3 final logs"}, 0},
		{"E10f one dump older than the ack, two nodes down", nil, emptyDump(1.02, "n0.0"), 0, nil, 0,
			[]string{"1 acked writes not judged for total loss: only 0/3 final logs"}, 0},
		// E14: no dump at all: nothing new (the 0/M warning and NoEvidence are CheckWith's).
		{"E14 no dump at all", nil, nil, 0, nil, 0, nil, 0},
		// E14b: a block on every node, none finished and whole: held == 0, the "no dump at all" state for this
		// rule (nothing new here; Unreadable already holds each unfinished block). E14c, one node down: the same.
		{"E14b three unfinished blocks", nil, append(append(logDump(19, "n0.0", 0, 0, 0, 0, 0, false), logDump(19, "n1.0", 0, 0, 0, 0, 0, false)...), logDump(19, "n2.0", 0, 0, 0, 0, 0, false)...), 0, nil, 0, nil, 3},
		{"E14c two unfinished blocks, one node down", nil, append(logDump(19, "n0.0", 0, 0, 0, 0, 0, false), logDump(19, "n1.0", 0, 0, 0, 0, 0, false)...), 0, nil, 0, nil, 2},
		// E15: a put that was not acknowledged is not judged.
		{"E15 a failed put", nil, append(three(19), line(1.5, "n3.0", "H inv 4 0 put k1 0.2 n0"), line(1.51, "n3.0", "H fail 4 n0 not leader")), 0,
			[]string{eViol("k0", "0.1", 5, 3, all3...)}, 0, nil, 0},
	} {
		runERow(t, tc)
	}
}

// threeLogs is three identical final dumps of the log first..last (hash aaaa); last 0 is an empty log.
func threeLogs(first, last, commit, applied, snap uint64) []string {
	var logs []string
	if last > 0 {
		logs = logLines(first, last, "aaaa")
	}
	var out []string
	for _, n := range []string{"n0.0", "n1.0", "n2.0"} {
		out = append(out, logDump(19, n, first, last, commit, applied, snap, true, logs...)...)
	}
	return out
}

// E8: a refused LOG line makes its block bad and taints the log table. The two other dumps are a
// quorum of empty logs, but the refused line may be the one that held the entry: not decided, once
// per run (two acked writes here), never a violation.
func TestAckedEverywhereTaintedLog(t *testing.T) {
	h1 := CmdHash("k1", "0.2")
	refused := line(19, "n0.0", "LOG 5 2 0 zz")
	ls := []string{
		line(1.05, "n3.0", "H inv 4 0 put k1 0.2 n0"),
		line(1.06, "n0.0", "APPEND 7 2 0 "+h1), line(1.06, "n0.0", "APPLY 7 2 "+h1), line(1.07, "n3.0", "H ok 4 7"),
	}
	ls = append(ls, dumpBlock(19, "n0.0", "DUMP first=0 last=0 commit=0 applied=0 snap=0 term=2 state=Follower", true, "LOG 5 2 0 zz")...)
	ls = append(ls, emptyDump(19, "n1.0")...)
	ls = append(ls, emptyDump(19, "n2.0")...)
	tc := eRow{"E8 refused LOG line, quorum of empty dumps", nil, ls, 0, nil, 0,
		[]string{"acked write at index 5 not decided: no final log holds it, and a refused line may be the missing fact: " + refused}, 2}
	r := runERow(t, tc)
	if len(r.Inconclusive()) == 0 {
		t.Errorf("a tainted log table made the run a pass")
	}
}

// E11: the amnesia tag. One amnesiac node and two honest empty ones: the honest dumps are a quorum,
// so the violation is not tagged. Two amnesiac nodes and one honest one: the honest dump is under a
// quorum, so every dump is evidence and the tag names both boots.
func TestAckedEverywhereAmnesiaTag(t *testing.T) {
	all3 := []string{"n0 " + eEmpty, "n1 " + eEmpty, "n2 " + eEmpty}
	pre0, post0 := amnesiaBoot("n0")
	pre1, post1 := amnesiaBoot("n1")
	runERow(t, eRow{"E11 one amnesiac node", pre0, append(append(append(post0, emptyDump(19, "n0.1")...), emptyDump(19, "n1.0")...), emptyDump(19, "n2.0")...), 0,
		[]string{eViol("k0", "0.1", 5, 3, all3...)}, 0, nil, 0})
	ls := append(append(append([]string{}, post0...), post1...), emptyDump(19, "n0.1")...)
	ls = append(ls, emptyDump(19, "n1.1")...)
	ls = append(ls, emptyDump(19, "n2.0")...)
	runERow(t, eRow{"E11 two amnesiac nodes", append(pre0, pre1...), ls, 0,
		[]string{eViol("k0", "0.1", 5, 3, all3...) + " [node-amnesia: n0.1 at 2.1s; n1.1 at 2.1s]"}, 0, nil, 0})
}

// E12: the gates of checkAckedWrites. A refused client line naming the op, a refused APPLY at its
// index, or a refused line that names no index leaves the op to the gate's "not decided": this rule
// adds no line of its own, though three empty dumps would otherwise be a violation.
func TestAckedEverywhereGated(t *testing.T) {
	// three is a function: a shared slice with spare capacity would let each row's append overwrite the
	// extra line of the rows before it (the first two rows then held the third's line).
	three := func(extra ...string) []string {
		return append(append(append(emptyDump(19, "n0.0"), emptyDump(19, "n1.0")...), emptyDump(19, "n2.0")...), extra...)
	}
	for _, tc := range []eRow{
		{"E12 refused client line names the op", nil, three(line(1.5, "n3.0", "H inv 1 0 put k1 x n0")), 0, nil, 0, nil, 2},
		{"E12 refused APPLY names the index", nil, three(line(1.25, "n1.0", "APPLY 5 2 zz")), 0, nil, 0, nil, 2},
		{"E12 refused APPLY names no index", nil, three(line(1.25, "n1.0", "APPLY 7 2")), 0, nil, 0, nil, 2},
	} {
		r := runERow(t, tc)
		if len(r.Violations) != 0 || len(r.Inconclusive()) == 0 {
			t.Errorf("%s: %d violations and Inconclusive %q: the gate must leave the run undecided, not violating", tc.name, len(r.Violations), r.Inconclusive())
		}
	}
}

// E13: the quorum. With 5 servers (q = 3) three empty dumps are a violation and two are not judged;
// with 4 servers (q = 3) likewise; one dump more than the quorum is still a violation.
func TestAckedEverywhereQuorum(t *testing.T) {
	dumps := func(k int) []string {
		var out []string
		for i := 0; i < k; i++ {
			out = append(out, emptyDump(19, fmt.Sprintf("n%d.0", i))...)
		}
		return out
	}
	n := func(k int) []string {
		var out []string
		for i := 0; i < k; i++ {
			out = append(out, fmt.Sprintf("n%d %s", i, eEmpty))
		}
		return out
	}
	for _, tc := range []eRow{
		{"E13 5 servers, 2 dumps", nil, dumps(2), 5, nil, 0, []string{"1 acked writes not judged for total loss: only 2/5 final logs"}, 0},
		{"E13 5 servers, 3 dumps", nil, dumps(3), 5, []string{eViol("k0", "0.1", 5, 3, n(3)...)}, 0, nil, 0},
		{"E13 5 servers, 4 dumps", nil, dumps(4), 5, []string{eViol("k0", "0.1", 5, 4, n(4)...)}, 0, nil, 0},
		{"E13 4 servers, 2 dumps", nil, dumps(2), 4, nil, 0, []string{"1 acked writes not judged for total loss: only 2/4 final logs"}, 0},
		{"E13 4 servers, 3 dumps", nil, dumps(3), 4, []string{eViol("k0", "0.1", 5, 3, n(3)...)}, 0, nil, 0},
		{"E13 4 servers, 4 dumps", nil, dumps(4), 4, []string{eViol("k0", "0.1", 5, 4, n(4)...)}, 0, nil, 0},
	} {
		runERow(t, tc)
	}
}

// The under-quorum warning is one per run and names the fewest final logs one of its writes had:
// with 5 servers (q = 3), two acked writes are both under a quorum, the first with two readable
// dumps (n1's at 1.05 is after its ack) and the second with one (n1's dump is before its ack).
func TestAckedEverywhereWarnOnce(t *testing.T) {
	h1 := CmdHash("k1", "0.2")
	ls := []string{
		line(1.05, "n5.0", "H inv 4 0 put k1 0.2 n0"),
		line(1.06, "n0.0", "APPEND 7 2 0 "+h1), line(1.06, "n0.0", "APPLY 7 2 "+h1), line(1.07, "n5.0", "H ok 4 7"),
	}
	ls = append(ls, emptyDump(1.05, "n1.0")...)
	ls = append(ls, emptyDump(19, "n0.0")...)
	runERow(t, eRow{"two acked writes under a quorum", nil, ls, 5, nil, 0,
		[]string{"2 acked writes not judged for total loss: only 1/5 final logs"}, 0})
}

// accounts at its bounds: a snapshot covers an index when there is a snapshot (snap >= 1), the node
// applied to it (applied >= snap) and the index is at or below it (idx <= snap); an entry held at the
// index accounts whatever the snapshot says, unless it is a stale entry checkAckedDumps excuses:
// another entry than the acked command, past the dump's commit (idx > commit), with the ack's term
// known (haveTerm) and above the entry's (verify-raft 2026-12-05 item 1). Index 0 is never an acked
// put's (the parse refuses it).
func TestAccountsBounds(t *testing.T) {
	for _, snap := range []uint64{0, 1, 64} {
		for _, da := range []int{-1, 0, 1} {
			for _, di := range []int{-1, 0, 1} {
				for _, held := range []string{"", "aaaa", "dddd"} { // none, the acked command, another entry (term 2)
					for _, ack := range []struct {
						term uint64
						have bool
					}{{0, false}, {3, false}, {1, true}, {2, true}, {3, true}} {
						for _, dc := range []uint64{0, 1} { // commit = idx-1, idx
							applied, idx := snap, snap
							if snap == 0 {
								applied, idx = uint64(da+1), uint64(di+1)
							} else {
								applied, idx = uint64(int64(snap)+int64(da)), uint64(int64(snap)+int64(di))
							}
							d := &Dump{Snap: snap, Applied: applied, Commit: idx - 1 + dc, Log: map[uint64]logEnt{}}
							if held != "" {
								d.Log[idx] = logEnt{2, "0", held}
							}
							stale := held == "dddd" && idx > d.Commit && ack.have && 2 < ack.term
							want := (held != "" && !stale) || (snap >= 1 && applied >= snap && idx <= snap)
							if got := accounts(d, idx, "aaaa", ack.term, ack.have); got != want {
								t.Errorf("accounts(snap=%d applied=%d idx=%d commit=%d held=%q ack=%+v) = %v, want %v", snap, applied, idx, d.Commit, held, ack, got, want)
							}
						}
					}
				}
			}
		}
	}
}
