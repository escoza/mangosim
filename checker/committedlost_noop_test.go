package checker

import (
	"fmt"
	"reflect"
	"testing"
)

// Item 2 of the raft fail-open verification (2026-12-05), with item 6 beside
// it. k1=0.2 (an indeterminate put: H info) is stored at (7, t2) on n0 and
// n1, a majority, so committed, and n0 applies it. A buggy term-3 leader n2
// (it lacks index 7) stores an entry of type typ at (7, t3) on n2 and n1; n0
// then stores (7, t3) too. Every final log holds (7, t3, typ) at commit 7: a
// committed, applied command overwritten. lostIn used to skip every entry
// whose type is not a command (typ != "0"), so a noop overwrite was silent.
//
// lag=false: APPLY 7 2 comes before the term-3 APPEND (B[7] = 2).
// lag=true:  APPLY 7 2 comes after it (B[7] = 3, item 6): leader
// completeness is then silent by design (SPEC.md invariant 8: the
// higher-term APPEND can precede the APPLY it contradicts), and the loss is
// "committed entry lost"'s to report.
//
// at7 is the final logs' entry at 7 as "term typ hash"; "" is the default
// (t3, typ, the noop's empty-data hash for a non-command, eeee for a command).
func noopTrace(typ string, lag bool, at7 string) []string {
	h := CmdHash("k0", "0.1")
	h2 := CmdHash("k1", "0.2")
	x := "811c9dc5" // the hash of empty data (a LogNoop)
	if typ == "0" {
		x = "eeee"
	}
	if at7 == "" {
		at7 = "3 " + typ + " " + x
	}
	ls := append([]string{}, base()...)
	ls = append(ls,
		line(1.5, "n3.0", "H inv 3 0 put k1 0.2 n0"),
		line(1.51, "n0.0", "APPEND 7 2 0 "+h2),
		line(1.51, "n1.0", "APPEND 7 2 0 "+h2),
	)
	apply := line(1.52, "n0.0", "APPLY 7 2 "+h2)
	if !lag {
		ls = append(ls, apply)
	}
	ls = append(ls,
		line(2.0, "n2.0", "LEADER 3"),
		line(2.01, "n2.0", "APPEND 7 3 "+typ+" "+x),
		line(2.01, "n1.0", "APPEND 7 3 "+typ+" "+x),
	)
	if lag {
		ls = append(ls, line(2.5, "n0.0", "APPLY 7 2 "+h2))
	}
	ls = append(ls, line(2.6, "n0.0", "APPEND 7 3 "+typ+" "+x), line(3.5, "n3.0", "H info 3 0 timeout"))
	for _, n := range []string{"n0.0", "n1.0", "n2.0"} {
		ls = append(ls, logDump(19, n, 5, 7, 7, 7, 0, true, "LOG 5 2 0 "+h, "LOG 6 2 0 cccc", "LOG 7 "+at7)...)
	}
	return ls
}

// lostWant is the "committed entry lost" list for every node holding
// (term, hash) at 7 against the applied (t2, k1=0.2).
func lostWant(term int, hash string) []string {
	var out []string
	for n := 0; n < 3; n++ {
		out = append(out, fmt.Sprintf("committed entry lost: n%d log has (t%d,%s) at committed index 7, applied was (t2,%s)", n, term, hash, CmdHash("k1", "0.2")))
	}
	return out
}

const lostClass = "committed entry lost"

// The bug: on origin/main bd9ac7641 the run passes (r.OK()).
func TestCommittedEntryLostNoopOverwrite(t *testing.T) {
	r := check(t, noopTrace("1", true, "")...)
	if got, want := violsWith(r, lostClass), lostWant(3, "811c9dc5"); !reflect.DeepEqual(got, want) {
		t.Fatalf("committed (7,t2,k1=0.2) overwritten by a noop (7,t3) in every final log: want %q, got %q (%s)", want, got, r.Summary())
	}
}

// Positive control: the same trace with a command (type 0) at (7, t3).
func TestCommittedEntryLostNoopOverwriteControl(t *testing.T) {
	r := check(t, noopTrace("0", true, "")...)
	if got, want := violsWith(r, lostClass), lostWant(3, "eeee"); !reflect.DeepEqual(got, want) {
		t.Fatalf("control: want %q, got %q", want, got)
	}
}

// Boundaries of lostIn's equality: an entry of any non-command type the guests
// print (hashicorp/raft LogType 1-5: LogNoop, LogAddPeerDeprecated,
// LogRemovePeerDeprecated, LogBarrier, LogConfiguration; etcd raft EntryType
// 1-2: EntryConfChange, EntryConfChangeV2) at the applied index differs
// whatever its term and hash; a command (type 0) with the applied term and
// hash is the applied entry (silent); a command differing in term alone, or in
// hash alone, is flagged.
func TestCommittedEntryLostTypeBoundaries(t *testing.T) {
	h2 := CmdHash("k1", "0.2")
	for _, nt := range []struct {
		name, typ string
	}{
		{"type 1 (LogNoop / EntryConfChange)", "1"},
		{"type 2 (LogAddPeerDeprecated / EntryConfChangeV2)", "2"},
		{"type 3 (LogRemovePeerDeprecated)", "3"},
		{"type 4 (LogBarrier)", "4"},
		{"type 5 (LogConfiguration)", "5"},
	} {
		at7 := "2 " + nt.typ + " " + h2
		t.Run(nt.name+" with the applied term and hash", func(t *testing.T) {
			r := check(t, noopTrace(nt.typ, true, at7)...)
			if got, want := violsWith(r, lostClass), lostWant(2, h2); !reflect.DeepEqual(got, want) {
				t.Fatalf("final logs hold (7, %s): want %q, got %q", at7, want, got)
			}
		})
	}
	for _, tc := range []struct {
		name, at7 string
		want      []string
	}{
		{"configuration at a lower term", "1 5 abcd", lostWant(1, "abcd")},
		{"the applied command", "2 0 " + h2, nil},
		{"command, other term", "3 0 " + h2, lostWant(3, h2)},
		{"command, other hash", "2 0 abcd", lostWant(2, "abcd")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := check(t, noopTrace("1", true, tc.at7)...)
			if got := violsWith(r, lostClass); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("final logs hold (7, %s): want %q, got %q", tc.at7, tc.want, got)
			}
		})
	}
}

// Item 6 (refuted alone): with the APPLY after the term-3 APPEND, leader
// completeness stays silent (B[7] = 3, SPEC.md invariant 8), and the
// overwrite is still reported, by "committed entry lost".
func TestLeaderCompletenessLagLostCaught(t *testing.T) {
	r := check(t, noopTrace("1", true, "")...)
	if got := violsWith(r, "leader completeness"); len(got) != 0 {
		t.Fatalf("APPLY after the term-3 APPEND: leader completeness is legal-silent by design, got %q", got)
	}
	if got := violsWith(r, lostClass); len(got) == 0 {
		t.Fatalf("the overwrite must still be reported as %q: %q", lostClass, Texts(r.Violations))
	}
}

// Item 6, positive control: APPLY before the term-3 APPEND: leader
// completeness fires.
func TestLeaderCompletenessNoopAfterApply(t *testing.T) {
	r := check(t, noopTrace("1", false, "")...)
	if got := violsWith(r, "leader completeness"); len(got) == 0 {
		t.Fatalf("control: want leader completeness, got %q", Texts(r.Violations))
	}
}
