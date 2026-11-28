package viewer

import (
	"strings"
	"testing"

	"go.escoza.com/mangosim/checker"
)

// A violation raised after a node's amnesia ends with the checker's
// "[node-amnesia: ...]" tag. The tag must change neither the viewer's rule,
// nor its class, nor its capture groups, for every violation format.
func TestAmnesiaTagKeepsRuleAndClass(t *testing.T) {
	const tag = " [node-amnesia: n0.1 at 2.1s]"
	for _, f := range checkerFormats(t) {
		plain, tagged := sample(f), sample(f)+tag
		r0, g0 := match(plain)
		r1, g1 := match(tagged)
		if r0 == nil || r1 != r0 || strings.Join(g0, "|") != strings.Join(g1, "|") {
			t.Errorf("%q: the tag changed the viewer rule", f)
		}
		if checker.Class(tagged) != checker.Class(plain) {
			t.Errorf("%q: the tag changed the class to %q", f, checker.Class(tagged))
		}
	}
}

// End to end: a tagged violation in a trace is shown with its tag, on its
// lines; and the liveness "puts only outside the core" inconclusive reason
// reaches the page as a check warning, not as a violation.
func TestViewerShowsAmnesiaTagAndLivenessInconclusive(t *testing.T) {
	h := checker.CmdHash("k0", "0.1")
	ls := []string{
		"0.000000000 n0.0  disk: fsync ino=3 LOST",
		line(0.4, "n0.0", "LEADER 2"),
		line(1.0, "n3.0", "H inv 1 0 put k0 0.1 n0"),
		line(1.01, "n0.0", "APPEND 5 2 0 "+h),
		line(1.01, "n1.0", "APPEND 5 2 0 "+h),
		line(1.02, "n0.0", "APPLY 5 2 "+h),
		line(1.03, "n3.0", "H ok 1 5"),
		line(1.04, "n1.0", "APPLY 5 2 "+h),
		"2.000000000 n0.0  KILL (power loss)",
		"2.000000000 n0.0  disk crash: sectors kept 0/0, journal ops kept 0/3, files 0",
		line(2.1, "n0.1", "APPEND 1 1 1 bd1e6aba"),
		line(3, "n0.1", "APPLY 5 3 bb"), // state machine safety after the amnesiac boot
	}
	trace := []byte(strings.Join(ls, "\n") + "\n")
	m := Parse(trace, "t.txt")
	var sms *Hit
	for i, h := range m.Hits {
		if checker.Class(h.Msg) == "state machine safety" {
			sms = &m.Hits[i]
		}
	}
	if sms == nil || !strings.Contains(sms.Msg, "[node-amnesia: n0.1 at 2.1s]") || len(sms.Lines) == 0 {
		t.Fatalf("no tagged, localized state machine safety hit: %+v", m.Hits)
	}
	if page := render(t, trace); !strings.Contains(page, "node-amnesia: n0.1 at 2.1s") {
		t.Error("the page lacks the amnesia tag")
	}
}

// The liveness "puts only outside the core" reason is an inconclusive
// warning: the viewer shows it as a check warning, never as a hit.
func TestViewerShowsLivenessInconclusive(t *testing.T) {
	h := checker.CmdHash("k0", "0.1")
	ls := []string{
		line(0.4, "n0.0", "LEADER 2"),
		line(1.0, "n3.0", "H inv 1 0 put k0 0.1 n0"),
		line(1.01, "n0.0", "APPEND 5 2 0 "+h),
		line(1.01, "n1.0", "APPEND 5 2 0 "+h),
		line(1.02, "n0.0", "APPLY 5 2 "+h),
		line(1.03, "n3.0", "H ok 1 5"),
		line(1.04, "n1.0", "APPLY 5 2 "+h),
		"14.000000000 sim   LIVENESS core=n0,n1 client=n3 at 14s bound 6s",
		line(14.5, "n3.0", "H inv 90 9 put k0 0.9 n2"),
		line(16, "n3.0", "H info 90 0 timeout"),
		line(25, "n2.0", "raft: [DEBUG] raft: tick"),
	}
	trace := []byte(strings.Join(ls, "\n") + "\n")
	m := Parse(trace, "t.txt")
	for _, h := range m.Hits {
		t.Errorf("a put sent outside the core is no violation: %q", h.Msg)
	}
	warned := false
	for _, w := range m.Checks.Warnings {
		warned = warned || strings.Contains(w, "only to servers outside the core (n2)")
	}
	if !warned {
		t.Errorf("the liveness inconclusive reason is not shown: %q", m.Checks.Warnings)
	}
	if page := render(t, trace); !strings.Contains(page, "outside the core") {
		t.Error("the page lacks the liveness reason")
	}
}
