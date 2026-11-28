package checker

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"go.escoza.com/mangosim/mangosim"
)

// TestRestartFailedIncarnationsSets pins RestartFailedIncarnations, the entry
// the adapter checks (badger, bbolt) call for the restart-failed excuse. Its
// doc: "acked has every one ("n0.2"); final has those that are also the last
// incarnation of their node in the trace ... the missing dump only while no
// later incarnation of the node exists (final): a later one has to be judged
// on its own." So an ack from n0.2 with a later n0.3 line in the trace is
// acked but not final, an ack from a node's last incarnation is both, and an
// ack in another scope or without the prefix excuses nothing. restartFailedSets
// (the sets per ack list) has its own tests; this pins the wrapper that parses
// the trace, which nothing else covered.
func TestRestartFailedIncarnationsSets(t *testing.T) {
	var x tr
	fmt.Fprintf(&x.b, "0.001000000 n0.2  | %s\n", mangosim.Format("ack", "scope", HarnessScope, "id", RestartFailedPrefix+"sync"))
	fmt.Fprintf(&x.b, "0.002000000 n0.3  | %s\n", mangosim.Format("note", "note", "a later incarnation of node 0"))
	fmt.Fprintf(&x.b, "0.003000000 n1.0  | %s\n", mangosim.Format("ack", "scope", HarnessScope, "id", RestartFailedPrefix+"open"))
	fmt.Fprintf(&x.b, "0.004000000 n2.0  | %s\n", mangosim.Format("ack", "scope", "bbolt", "id", RestartFailedPrefix+"sync"))
	fmt.Fprintf(&x.b, "0.005000000 n3.0  | %s\n", mangosim.Format("ack", "scope", HarnessScope, "id", "dump-failed"))
	acked, final := RestartFailedIncarnations([]byte(x.b.String()))
	wantA, wantF := map[string]bool{"n0.2": true, "n1.0": true}, map[string]bool{"n1.0": true}
	if !reflect.DeepEqual(acked, wantA) {
		t.Fatalf("acked = %v, want %v", acked, wantA)
	}
	if !reflect.DeepEqual(final, wantF) {
		t.Fatalf("final = %v, want %v", final, wantF)
	}

	// no restart-failed ack, and no events at all: both sets empty
	for _, trace := range []string{"", "0.001000000 n0.0  | LEADER 1\n"} {
		acked, final = RestartFailedIncarnations([]byte(trace))
		if len(acked) != 0 || len(final) != 0 {
			t.Fatalf("trace %q: acked = %v, final = %v, want both empty", trace, acked, final)
		}
	}
}

// TestParseClearAbsentMarkerAndTime pins parseClear's two not-OK arms. Its
// doc: "parseClear reads "<time> sim   LIVENESS clear at 16.650452789s (core
// links clear)" and returns the clear time; ok = false when the line's time
// does not parse, which the caller turns into an inconclusive verdict." A
// line without the clear marker at all, and one whose marker is followed by
// no time token, are both not-OK with time 0; the doc's own example line is
// the OK control. (A present but unparseable time token is another arm,
// pinned by TestLivenessClearShiftsWindow's "malformed time" row.)
func TestParseClearAbsentMarkerAndTime(t *testing.T) {
	for _, c := range []struct {
		name string
		line string
		t    int64
		ok   bool
	}{
		{"doc example line", hostLine(16.65, "sim", "LIVENESS clear at 16.650452789s (core links clear)"), 16650452789, true},
		{"no clear marker", hostLine(14, "sim", "LIVENESS core=n0,n1 client=n3 at 14s bound 6s"), 0, false},
		{"marker, no time after it", hostLine(16, "sim", "LIVENESS clear at "), 0, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, ok := parseClear(c.line)
			if got != c.t || ok != c.ok {
				t.Fatalf("parseClear(%q) = (%d, %v), want (%d, %v)", c.line, got, ok, c.t, c.ok)
			}
		})
	}
}

// TestLivenessClearLineWithoutTimeIsInconclusive pins the verdict end of the
// same contract through Check: a clear line that ends at its marker (the
// guest never wrote a time) makes the run inconclusive with
// `liveness: malformed clear line "LIVENESS clear at"`, and the liveness pass
// emits no violation for it, exactly like the "malformed time" shape in
// TestLivenessClearShiftsWindow.
func TestLivenessClearLineWithoutTimeIsInconclusive(t *testing.T) {
	r := Check(lvTrace("", nil, hostLine(16, "sim", "LIVENESS clear at ")), 3)
	if v := liveViolations(r); len(v) != 0 {
		t.Fatalf("a clear line without a time has a liveness violation: %q", v)
	}
	if got := strings.Join(r.Liveness.Inconclusive, "|"); !strings.Contains(got, `liveness: malformed clear line "LIVENESS clear at"`) {
		t.Fatalf("reasons %q lack the malformed clear line", got)
	}
}
