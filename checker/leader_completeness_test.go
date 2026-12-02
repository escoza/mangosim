package checker

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// Tests for "leader completeness" (checkLeaderCompleteness): an index that was applied, then stored
// at a term above its bound (the highest APPEND term the trace shows before the index's first APPLY)
// with another entry. Rows L1-L9 of the rule's test plan (the checker-rules plan of 2026-12-01), and
// the rows the mutant-class sweep needs.

const lClass = "leader completeness"

const (
	lH    = "ccc91951" // the command applied at index 66 (the M2-nx-linux-10 line)
	lH3   = "811c9dc5" // the type-1 entry stored at index 66 at term 3 (the same line)
	lNoop = "bd1e6aba" // a leader's no-op entry
)

// lViol is the violation for idx applied as (t<at>,<ah>) by ap, then stored as (t<st>,<sh>) by by.
func lViol(idx, at uint64, ah, ap string, st uint64, sh, by string) string {
	return fmt.Sprintf("%s: index %d applied as (t%d,%s) by %s, then stored as (t%d,%s) by %s", lClass, idx, at, ah, ap, st, sh, by)
}

// lNotDecided is the rule's Unreadable line for idx when refused is the first refused line that may
// be the fact the bound depends on.
func lNotDecided(idx uint64, refused string) string {
	return fmt.Sprintf("leader completeness at index %d not decided: a refused line may be the missing fact: %s", idx, refused)
}

// lBase is index 66 stored and applied at term 2 by n1.0 (n2.0 stores and applies it too): bound 2.
// n2.0's APPLY is what makes its later empty boot in the amnesia rows an amnesiac one (amnesia.go judges
// a boot after the node's APPLY line; an APPEND alone is not "persisted state lost").
func lBase() []string {
	return []string{
		line(0.4, "n0.0", "LEADER 2"),
		line(1.0, "n1.0", "APPEND 66 2 0 "+lH),
		line(1.0, "n2.0", "APPEND 66 2 0 "+lH),
		line(1.01, "n1.0", "APPLY 66 2 "+lH),
		line(1.02, "n2.0", "APPLY 66 2 "+lH),
	}
}

// lStored is a type-1 entry (hash lH3) stored at index 66 at term st by by at t.
func lStored(by string, t float64, st uint64) string {
	return line(t, by, fmt.Sprintf("APPEND 66 %d 1 %s", st, lH3))
}

// lRow is one row: what the rule says on a trace. The trace is pre, then lines, checked with
// servers servers (0 = 3).
type lRow struct {
	name       string   // the row
	pre        []string // host lines before lines
	lines      []string // the trace
	servers    int      // servers; 0 = 3
	viol       []string // the violations of the class, in order; nil = none
	other      int      // violations of every other class
	own        []string // the rule's own Unreadable lines ("leader completeness at index N not decided: ..."); nil = none
	unreadable int      // len(Report.Unreadable)
}

// lLine reports whether an Unreadable line is the rule's own.
func lLine(u string) bool {
	return strings.Contains(u, "leader completeness at index")
}

// runLRow checks the trace and compares the verdict and every text the rule prints.
func runLRow(t *testing.T, tc lRow) *Report {
	t.Helper()
	servers := tc.servers
	if servers == 0 {
		servers = 3
	}
	ls := append(append([]string{}, tc.pre...), tc.lines...)
	r := Check([]byte(strings.Join(ls, "\n")+"\n"), servers)
	if got := violsWith(r, lClass); !reflect.DeepEqual(got, tc.viol) {
		t.Errorf("%s: violations = %q, want %q", tc.name, got, tc.viol)
	}
	if got := len(r.Violations) - len(violsWith(r, lClass)); got != tc.other {
		t.Errorf("%s: %d violations of other classes (%q), want %d", tc.name, got, Texts(r.Violations), tc.other)
	}
	var own []string
	for _, u := range r.Unreadable {
		if lLine(u) {
			own = append(own, u)
		}
	}
	if !reflect.DeepEqual(own, tc.own) {
		t.Errorf("%s: rule lines = %q, want %q", tc.name, own, tc.own)
	}
	if len(r.Unreadable) != tc.unreadable {
		t.Errorf("%s: %d Unreadable lines %q, want %d", tc.name, len(r.Unreadable), r.Unreadable, tc.unreadable)
	}
	return r
}

// The rule and each of its conditions.
func TestLeaderCompleteness(t *testing.T) {
	h2, h4 := CmdHash("k0", "0.1"), CmdHash("k1", "0.2")
	for _, tc := range []lRow{
		// L1: the M2-nx-linux-10 lines. The entry is stored at term 3 on three nodes after the APPLY: one
		// violation, the first APPEND at (66, 3).
		{"L1 applied at t2, stored at t3", nil, append(lBase(), lStored("n2.0", 2, 3), lStored("n1.0", 2.01, 3), lStored("n0.0", 2.02, 3)), 0,
			[]string{lViol(66, 2, lH, "n1.0", 3, "1/"+lH3, "n2.0")}, 0, nil, 0},
		// L1b: a type-0 entry with another hash at a higher term is another entry too.
		{"L1b another command at a higher term", nil, append(lBase(), line(2, "n2.0", "APPEND 66 3 0 "+h4)), 0,
			[]string{lViol(66, 2, lH, "n1.0", 3, "0/"+h4, "n2.0")}, 0, nil, 0},
		// L2: Figure 8 of the raft paper with the stale leader, five nodes. n0 leads term 2 and stores (10, t2)
		// alone; n2 wins term 3 and stores its no-op (10, t3) alone; n0 wins term 4, replicates (10, t2) and
		// (11, t4), and the cluster applies (10, t2); n2, cut off with n4, then replicates (10, t3) to n4 after
		// the APPLY. Legal raft: silent. The bound is 4, and even without term 4 the no-op's APPEND makes it 3,
		// so the APPLY's term (2) is not the bound (that is the spec's form, false on this run).
		{"L2 Figure 8 with a stale leader", nil, []string{
			line(0.4, "n0.0", "LEADER 2"), line(0.5, "n0.0", "APPEND 10 2 0 "+h2),
			line(1.0, "n2.0", "LEADER 3"), line(1.01, "n2.0", "APPEND 10 3 1 "+lNoop),
			line(1.5, "n0.0", "LEADER 4"), line(1.51, "n1.0", "APPEND 10 2 0 "+h2), line(1.52, "n1.0", "APPEND 11 4 0 "+h4),
			line(1.53, "n0.0", "APPEND 11 4 0 "+h4),
			line(1.6, "n1.0", "APPLY 10 2 "+h2), line(1.61, "n0.0", "APPLY 10 2 "+h2),
			line(2.0, "n4.0", "APPEND 10 3 1 "+lNoop),
		}, 5, nil, 0, nil, 0},
		// L3: the higher-term APPEND comes before the APPLY (why the rule is a pass after the parse, not
		// in-line in parseEntry): the bound is 3, the APPEND at term 3 is not above it, and the last APPEND
		// before the APPLY is at term 2 (the bound is the maximum, not the last one).
		{"L3 higher-term APPEND before the APPLY", nil, []string{
			line(0.4, "n0.0", "LEADER 2"), line(0.9, "n2.0", "APPEND 66 3 1 "+lH3),
			line(1.0, "n1.0", "APPEND 66 2 0 "+lH), line(1.0, "n2.0", "APPEND 66 2 0 "+lH), line(1.01, "n1.0", "APPLY 66 2 "+lH),
			lStored("n2.0", 2, 3),
		}, 0, nil, 0, nil, 0},
		// L4: the same entry (type 0, same hash) at a higher term: the hash condition keeps it silent.
		{"L4 same entry at a higher term", nil, append(lBase(), line(2, "n2.0", "APPEND 66 3 0 "+lH)), 0, nil, 0, nil, 0},
		// L4b: another type with the applied hash is another entry (both halves of "differs").
		{"L4b type-1 entry with the applied hash", nil, append(lBase(), line(2, "n2.0", "APPEND 66 3 1 "+lH)), 0,
			[]string{lViol(66, 2, lH, "n1.0", 3, "1/"+lH, "n2.0")}, 0, nil, 0},
		// L5: the bound is the first APPLY's. A second APPLY of 66 by the restarted n1.1 comes after an APPEND
		// of term 3 at another index (67); it does not move the bound to 3, so the APPEND at term 3 violates.
		{"L5 second APPLY after a term-3 APPEND", nil, append(lBase(), line(1.5, "n2.0", "APPEND 67 3 0 "+h4),
			line(1.6, "n1.1", "APPLY 66 2 "+lH), lStored("n2.0", 2, 3)), 0,
			[]string{lViol(66, 2, lH, "n1.0", 3, "1/"+lH3, "n2.0")}, 0, nil, 0},
		// L9: two higher terms at one index, the higher one stored first in the trace: two violations, sorted
		// by term.
		{"L9 two higher terms at one index", nil, append(lBase(), line(2, "n0.0", "APPEND 66 4 1 "+h4), lStored("n2.0", 2.1, 3)), 0,
			[]string{lViol(66, 2, lH, "n1.0", 3, "1/"+lH3, "n2.0"), lViol(66, 2, lH, "n1.0", 4, "1/"+h4, "n0.0")}, 0, nil, 0},
		// L9b: two indices, 66's APPEND first in the trace and at the lower term: sorted by index first, so
		// 60 (t4) comes before 66 (t3).
		{"L9b two indices", nil, append(lBase(),
			line(1.1, "n1.0", "APPEND 60 2 0 "+h2), line(1.11, "n1.0", "APPLY 60 2 "+h2),
			lStored("n2.0", 2, 3), line(2.1, "n2.0", "APPEND 60 4 1 "+h4)), 0,
			[]string{"leader completeness: index 60 applied as (t2," + h2 + ") by n1.0, then stored as (t4,1/" + h4 + ") by n2.0",
				lViol(66, 2, lH, "n1.0", 3, "1/"+lH3, "n2.0")}, 0, nil, 0},
		// L10: an index stored at a higher term and never applied is not this rule's (no APPLY to compare
		// with; a final log's entry there is "committed entry lost"'s, if the index was committed).
		{"L10 never applied", nil, []string{
			line(0.4, "n0.0", "LEADER 2"), line(1.0, "n1.0", "APPEND 66 2 0 "+lH), lStored("n2.0", 2, 3),
		}, 0, nil, 0, nil, 0},
	} {
		runLRow(t, tc)
	}
}

// L6, L7: fail closed. A refused line that may be the fact the bound depends on (the APPEND that
// raises it, the first APPLY that fixes it, a line naming no index) turns a would-be violation into
// "not decided", once per run: never a violation, and never a pass.
func TestLeaderCompletenessNotDecided(t *testing.T) {
	refusedAppend := line(1.005, "n2.0", "APPEND 67 x 0 abcd") // unparsable term: a refused APPEND
	for _, tc := range []lRow{
		// L6: before the APPLY: it may be the line that raises the bound above 3.
		{"L6 refused APPEND before the APPLY", nil, append(lBase()[:3], refusedAppend, lBase()[3], lStored("n2.0", 2, 3)), 0, nil, 0,
			[]string{lNotDecided(66, refusedAppend)}, 2},
		// L6b: after the APPLY: a refused APPEND is anywhere a fact the maximum may have missed.
		{"L6b refused APPEND after the APPLY", nil, append(lBase(), lStored("n2.0", 2, 3), refusedAppend), 0, nil, 0,
			[]string{lNotDecided(66, refusedAppend)}, 2},
		// L6c: two would-be violations (L9's lines): one line, once per run.
		{"L6c one line for two would-be violations", nil, append(lBase(), refusedAppend,
			line(2, "n0.0", "APPEND 66 4 1 "+CmdHash("k1", "0.2")), lStored("n2.0", 2.1, 3)), 0, nil, 0,
			[]string{lNotDecided(66, refusedAppend)}, 2},
		// L7: a refused APPLY at the index before the first parsed one (a malformed hash: it names the
		// index): it may be the first APPLY, the one that fixes the bound.
		{"L7 refused APPLY names the index", nil, append(lBase()[:3], line(1.005, "n2.0", "APPLY 66 2 zz"), lBase()[3], lStored("n2.0", 2, 3)), 0, nil, 0,
			[]string{lNotDecided(66, line(1.005, "n2.0", "APPLY 66 2 zz"))}, 2},
		// L7b: a refused APPLY cut short names no index: every index is undecided.
		{"L7b refused APPLY names no index", nil, append(lBase()[:3], line(1.005, "n2.0", "APPLY 66 2"), lBase()[3], lStored("n2.0", 2, 3)), 0, nil, 0,
			[]string{lNotDecided(66, line(1.005, "n2.0", "APPLY 66 2"))}, 2},
		// L7c: a refused APPLY at another index (67) is no fact about 66: 66 is decided, a violation.
		{"L7c refused APPLY at another index", nil, append(lBase(), line(1.02, "n2.0", "APPLY 67 2 zz"), lStored("n2.0", 2, 3)), 0,
			[]string{lViol(66, 2, lH, "n1.0", 3, "1/"+lH3, "n2.0")}, 0, nil, 1},
		// L7d: a refused line with no violation to decide prints nothing of this rule's.
		{"L7d refused line, no would-be violation", nil, append(lBase()[:3], refusedAppend, lBase()[3]), 0, nil, 0, nil, 1},
	} {
		r := runLRow(t, tc)
		if len(tc.own) > 0 && (len(r.Violations) != 0 || len(r.Inconclusive()) == 0) {
			t.Errorf("%s: %d violations and Inconclusive %q: the refusal must leave the run undecided, not violating", tc.name, len(r.Violations), r.Inconclusive())
		}
	}
}

// L8: the amnesia tag. The APPEND is by n2 after its amnesiac boot (a lost fsync, a power loss that
// dropped its files, an empty boot at 2.1 s): the violation is tagged, naming that boot.
func TestLeaderCompletenessAmnesiaTag(t *testing.T) {
	pre, post := amnesiaBoot("n2")
	ls := append(append(append([]string{}, pre...), lBase()...), post...)
	ls = append(ls, lStored("n2.1", 2.5, 3))
	runLRow(t, lRow{"L8 APPEND by a node after its amnesiac boot", nil, ls, 0,
		[]string{lViol(66, 2, lH, "n1.0", 3, "1/"+lH3, "n2.1") + " [node-amnesia: n2.1 at 2.1s]"}, 0, nil, 0})
	// The APPEND by an honest node is not tagged by n2's boot: the APPLY (n1.0) is honest too.
	ls = append(append(append([]string{}, pre...), lBase()...), post...)
	ls = append(ls, lStored("n0.0", 2.5, 3))
	runLRow(t, lRow{"L8b honest APPEND", nil, ls, 0,
		[]string{lViol(66, 2, lH, "n1.0", 3, "1/"+lH3, "n0.0")}, 0, nil, 0})
	// L8c: the APPLY is the amnesiac node's evidence (n2.1 applies after its empty boot) and the APPEND
	// honest: tagged too. Both refs are evidence. n2.0 applied index 65 before the boot (what makes the
	// boot amnesiac); 66's first APPLY is n2.1's.
	h2 := CmdHash("k0", "0.1")
	ls = append(append(append([]string{}, pre...), lBase()[:3]...), line(1.0, "n1.0", "APPEND 65 2 0 "+h2), line(1.01, "n2.0", "APPLY 65 2 "+h2))
	ls = append(ls, post...)
	ls = append(ls, line(2.2, "n2.1", "APPLY 66 2 "+lH), lStored("n0.0", 2.5, 3))
	runLRow(t, lRow{"L8c APPLY by a node after its amnesiac boot", nil, ls, 0,
		[]string{lViol(66, 2, lH, "n2.1", 3, "1/"+lH3, "n0.0") + " [node-amnesia: n2.1 at 2.1s]"}, 0, nil, 0})
}
