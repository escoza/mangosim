package checker

import (
	"strconv"
	"strings"
	"testing"
)

// Tests for the gaps SPEC.md recorded: the "committed entry lost" rule of
// CheckWith, TLANDJSON, and the store rules' silence on a trace with no
// "STORE kind=" line.

// dump formats one node's final log dump: header, one LOG line per entry
// (index, term, type, hash), and the closing FSM line.
func dump(t float64, who string, commit int, logs ...[4]string) []string {
	c := strconv.Itoa(commit)
	out := []string{line(t, who, "DUMP first=1 last=9 commit="+c+" applied="+c+" snap=0 term=2 state=Follower")}
	for _, l := range logs {
		out = append(out, line(t, who, "LOG "+strings.Join(l[:], " ")))
	}
	return append(out, line(t, who, "FSM {}"))
}

func hasViol(r *Report, sub string) bool {
	return strings.Contains(strings.Join(Texts(r.Violations), "\n"), sub)
}

func cat(parts ...[]string) []string {
	var out []string
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

// A committed index whose final-log entry differs from what was applied there
// is "committed entry lost". The entries here are unacknowledged, so no other
// rule fires and the violation is the only one.
func TestCommittedEntryLost(t *testing.T) {
	applied := append(base(), line(2, "n0.0", "APPLY 7 2 aaaa"), line(2, "n1.0", "APPLY 7 2 aaaa"))

	// n0's log holds a different entry at the applied, committed index 7.
	r := check(t, cat(applied, dump(19, "n0.0", 7, [4]string{"7", "2", "0", "bbbb"}))...)
	if len(r.Violations) != 1 || r.Violations[0].Text() != "committed entry lost: n0 log has (t2,bbbb) at committed index 7, applied was (t2,aaaa)" {
		t.Fatalf("want exactly the committed-entry-lost violation, got %q", Texts(r.Violations))
	}

	// A different term with the same hash is lost as well.
	r = check(t, cat(applied, dump(19, "n2.0", 7, [4]string{"7", "3", "0", "aaaa"}))...)
	if len(r.Violations) != 1 || !strings.Contains(r.Violations[0].Text(), "committed entry lost: n2 log has (t3,aaaa) at committed index 7, applied was (t2,aaaa)") {
		t.Fatalf("term mismatch: %q", Texts(r.Violations))
	}

	// A non-command entry type (a noop, a config change) at the applied,
	// committed index is lost too: an APPLY is printed for a command entry
	// only, so another type there is not the applied entry (verify-raft
	// 2026-12-05 item 2; this case was pinned silent before).
	r = check(t, cat(applied, dump(19, "n0.0", 7, [4]string{"7", "2", "1", "bbbb"}))...)
	if len(r.Violations) != 1 || r.Violations[0].Text() != "committed entry lost: n0 log has (t2,bbbb) at committed index 7, applied was (t2,aaaa)" {
		t.Fatalf("config entry: want exactly the committed-entry-lost violation, got %q", Texts(r.Violations))
	}

	// Silent cases: the same entry; an index above commit (not committed yet);
	// an index nobody applied.
	for name, d := range map[string][]string{
		"same entry":        dump(19, "n0.0", 7, [4]string{"7", "2", "0", "aaaa"}),
		"above commit":      dump(19, "n0.0", 6, [4]string{"7", "3", "0", "bbbb"}),
		"index not applied": dump(19, "n0.0", 9, [4]string{"9", "2", "0", "bbbb"}),
	} {
		r := check(t, cat(applied, d)...)
		if hasViol(r, "committed entry lost") {
			t.Errorf("%s: flagged: %q", name, Texts(r.Violations))
		}
	}

	// Every readable dump counts (review 1030 P2, SPEC.md invariant 22): an
	// earlier block that held another entry at a committed index is a fact
	// even when a later block of the node holds the applied one.
	r = check(t, cat(applied, dump(10, "n0.0", 7, [4]string{"7", "2", "0", "bbbb"}), dump(19, "n0.1", 7, [4]string{"7", "2", "0", "aaaa"}))...)
	if !hasViol(r, "committed entry lost: n0 log has (t2,bbbb) at committed index 7, applied was (t2,aaaa)") {
		t.Errorf("an earlier dump's lost entry was not flagged: %q", Texts(r.Violations))
	}
}

func TestTLANDJSON(t *testing.T) {
	tr := strings.Join([]string{
		`0.100000000 n0.0  | LEADER 2`,
		`0.200000000 n0.0  | TLA {"event":{"name":"BecomeLeader","nid":"1"}}`,
		`0.300000000 n1.0  | TLA {"event":{"name":"Commit","nid":"2"}}`,
		`0.300000000 n2.0  | not TLA {"x":1}`, // the marker must start the message
		`0.400000000 n2.0  | TLA not json`,    // no opening brace: not an event
		`0.500000000 n0.1  | TLA {"event":{"name":"Replicate","nid":"1"}} | trailing`,
		`0.600000000 n3.0  | H inv 1 0 put k 1 n0`,
		`0.700000000 n1.0  | TLA {"last":true}`, // no trailing newline after this one
	}, "\n")
	want := `{"event":{"name":"BecomeLeader","nid":"1"}}` + "\n" +
		`{"event":{"name":"Commit","nid":"2"}}` + "\n" +
		`{"event":{"name":"Replicate","nid":"1"}} | trailing` + "\n" +
		`{"last":true}` + "\n"
	if got := string(TLANDJSON([]byte(tr))); got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
	if string(TLANDJSON([]byte(tr))) != want {
		t.Fatal("not repeatable")
	}
	for _, in := range []string{"", "\n", "0.1 n0.0  | LEADER 1\n"} {
		if got := TLANDJSON([]byte(in)); len(got) != 0 {
			t.Errorf("TLANDJSON(%q) = %q, want empty", in, got)
		}
	}
}

// Invariant 1, store half: with no "STORE kind=" line a refusal or a failed
// restart is not a store violation, however the rest of the trace looks, and
// the full Check stays clean.
func TestNoStoreKindLineNoStoreViolation(t *testing.T) {
	extra := []string{
		line(7.1, "n1.0", "STOREERR 220 222 logic non-monotonic append"),
		line(7.2, "n1.0", "STOREERR 220 222 logic non-monotonic append"),
		hostLine(9.28, "n2.0", "exit 137"),
		line(9.61, "n2.1", "panic: sealed segment has no index block"),
		hostLine(9.61, "n2.1", "exit 2"),
	}
	tr := storeTrace(cat(base(), extra)...)
	wantNone(t, storeRules(tr, 3))
	if r := Check(tr, 3); !r.OK() {
		t.Fatalf("Check flagged a trace with no STORE kind= line: %s", r.Summary())
	}
	// The same lines with one "STORE kind=" line are flagged, so the silence
	// above is the missing marker and not a parse miss.
	got := storeRules(storeTrace(cat([]string{openLine("n1.0")}, extra)...), 3)
	if len(got) != 2 {
		t.Fatalf("with a STORE kind= line want 2 store violations, got %q", Texts(got))
	}
}
