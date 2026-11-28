package viewer

import (
	"strings"
	"testing"
)

// The viewer runs checker.Check, so a trace of non-raft guests that emit
// mangosim.Event lines is checked by the invariant kit and the hit is shown.
func TestViewerShowsKitViolations(t *testing.T) {
	trace := []byte(strings.Join([]string{
		line(0.1, "n0.0", "EV effect id=pay-1"),
		line(0.2, "n1.0", "EV ack id=pay-1"),
		line(0.3, "n0.0", "EV effect id=pay-1"),
	}, "\n") + "\n")
	m := Parse(trace, "kit")
	if len(m.Hits) != 1 || !strings.Contains(m.Hits[0].Msg, `at-most-once: effect "pay-1" applied 2 times`) {
		t.Fatalf("hits = %+v", m.Hits)
	}
	if !m.Checks.Verified || !strings.Contains(strings.Join(m.Checks.Ran, "|"), "invariant kit") || !strings.Contains(m.Checks.Events, "3 EV events") {
		t.Fatalf("checks = %+v", m.Checks)
	}
	clean := Parse([]byte(line(0.1, "n0.0", "EV effect id=a")+"\n"), "kit")
	if len(clean.Hits) != 0 || !clean.Checks.Verified {
		t.Fatalf("clean kit trace: %+v %+v", clean.Hits, clean.Checks)
	}
}

// A trace the kit could not read is shown as inconclusive, with the reason.
func TestViewerShowsKitWarnings(t *testing.T) {
	trace := []byte(strings.Join([]string{
		line(0.1, "n0.0", "EV effect id=a"),
		line(0.2, "n0.0", "EV effect id"),
		line(0.3, "n0.0", "EV lease.acquire lease=L holder=x ttl=150"),
	}, "\n") + "\n")
	m := Parse(trace, "kit")
	if len(m.Hits) != 0 || !m.Checks.Inconclusive || len(m.Checks.Warnings) < 2 {
		t.Fatalf("hits %+v checks %+v", m.Hits, m.Checks)
	}
	if !strings.Contains(strings.Join(m.Checks.Warnings, "|"), "bad ttl") {
		t.Fatalf("warnings %q", m.Checks.Warnings)
	}
	if page := render(t, trace); !strings.Contains(page, "INCONCLUSIVE") || !strings.Contains(page, `"inconclusive":true`) {
		t.Error("the page does not say inconclusive")
	}
}
