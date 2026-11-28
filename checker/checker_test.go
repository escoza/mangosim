package checker

import (
	"fmt"
	"strings"
	"testing"

	"github.com/anishathalye/porcupine"
)

// line formats one trace line as the host writes it.
func line(t float64, who, msg string) string {
	ns := int64(t * 1e9)
	return fmt.Sprintf("%d.%09d %-5s | %s", ns/1e9, ns%1e9, who, msg)
}

func check(t *testing.T, lines ...string) *Report {
	t.Helper()
	return Check([]byte(strings.Join(lines, "\n")+"\n"), 3)
}

func base() []string {
	h := CmdHash("k0", "0.1")
	return []string{
		line(0.4, "n0.0", "LEADER 2"),
		line(1.0, "n3.0", "H inv 1 0 put k0 0.1 n0"),
		line(1.01, "n0.0", "APPEND 5 2 0 "+h),
		line(1.01, "n1.0", "APPEND 5 2 0 "+h),
		line(1.02, "n0.0", "APPLY 5 2 "+h),
		line(1.03, "n3.0", "H ok 1 5"),
		line(1.04, "n1.0", "APPLY 5 2 "+h),
		line(1.1, "n3.0", "H inv 2 1 get k0 log n0"),
		line(1.2, "n3.0", "H ok 2 6 0.1"),
	}
}

func TestClean(t *testing.T) {
	r := check(t, base()...)
	if !r.OK() || r.Linearizable != porcupine.Ok || r.OKWrites != 1 || r.OKReads != 1 {
		t.Fatalf("clean history flagged: %s", r.Summary())
	}
}

func TestStaleRead(t *testing.T) {
	r := check(t, append(base(),
		line(1.3, "n3.0", "H inv 3 1 get k0 barrier n1"),
		line(1.4, "n3.0", "H ok 3 0 -"), // missing after a completed write
	)...)
	if r.OK() || r.Linearizable != porcupine.Illegal {
		t.Fatalf("stale read not flagged: %s", r.Summary())
	}
}

// An indeterminate write may take effect later: reading it is fine.
func TestInfoWriteMayApply(t *testing.T) {
	r := check(t, append(base(),
		line(1.3, "n3.0", "H inv 3 2 put k0 0.2 n0"),
		line(2.3, "n3.0", "H info 3 0 timeout"),
		line(2.4, "n3.0", "H inv 4 3 get k0 log n1"),
		line(2.5, "n3.0", "H ok 4 9 0.2"),
	)...)
	if !r.OK() {
		t.Fatalf("info write flagged: %s", r.Summary())
	}
}

func TestElectionSafety(t *testing.T) {
	r := check(t, append(base(), line(2, "n1.0", "LEADER 2"))...)
	if r.OK() || !strings.Contains(r.Violations[0].Text(), "election safety") {
		t.Fatalf("%v", Texts(r.Violations))
	}
}

func TestLogMatchingAppend(t *testing.T) {
	r := check(t, append(base(), line(2, "n2.0", "APPEND 5 2 0 deadbeef"))...)
	if r.OK() || !strings.Contains(r.Violations[0].Text(), "log matching") {
		t.Fatalf("%v", Texts(r.Violations))
	}
}

func TestStateMachineSafetyAndAckedLost(t *testing.T) {
	r := check(t, append(base(), line(2, "n2.0", "APPLY 5 3 deadbeef"))...)
	if r.OK() || !strings.Contains(strings.Join(Texts(r.Violations), "\n"), "state machine safety") {
		t.Fatalf("%v", Texts(r.Violations))
	}
	// acked write whose index was applied as something else
	lines := base()
	lines[4] = line(1.02, "n0.0", "APPLY 5 2 deadbeef")
	lines[6] = line(1.04, "n1.0", "APPLY 5 2 deadbeef")
	r = check(t, lines...)
	if r.OK() || !strings.Contains(strings.Join(Texts(r.Violations), "\n"), "acked write lost") {
		t.Fatalf("%v", Texts(r.Violations))
	}
}

func TestDumpLogMatching(t *testing.T) {
	r := check(t, append(base(),
		line(19, "n0.0", "DUMP first=4 last=6 commit=6 applied=6 snap=0 term=2 state=Follower"),
		line(19, "n0.0", "LOG 4 2 0 aaaa"),
		line(19, "n0.0", "LOG 5 2 0 "+CmdHash("k0", "0.1")),
		line(19, "n0.0", "LOG 6 2 0 cccc"),
		line(19, "n0.0", "FSM {}"),
		line(19, "n1.0", "DUMP first=4 last=6 commit=6 applied=6 snap=0 term=2 state=Leader"),
		line(19, "n1.0", "LOG 4 2 0 bbbb"),
		line(19, "n1.0", "LOG 5 2 0 "+CmdHash("k0", "0.1")),
		line(19, "n1.0", "LOG 6 2 0 cccc"),
		line(19, "n1.0", "FSM {}"),
	)...)
	if r.OK() || !strings.Contains(r.Violations[0].Text(), "log matching: n0 and n1 agree at index 6") {
		t.Fatalf("%v", Texts(r.Violations))
	}
}

// The FSM hash chain (etcd/raft guest) must agree across nodes and incarnations.
func TestChainDivergence(t *testing.T) {
	ok := check(t, line(1, "n0.0", "CHAIN 5 aaaa"), line(1.1, "n1.0", "CHAIN 5 aaaa"), line(2, "n1.1", "CHAIN 5 aaaa"))
	if !ok.OK() {
		t.Fatalf("agreeing chains flagged: %s", ok.Summary())
	}
	bad := check(t, line(1, "n0.0", "CHAIN 5 aaaa"), line(1.1, "n1.0", "CHAIN 5 bbbb"))
	if bad.OK() || !strings.Contains(bad.Summary(), "state machine chain") {
		t.Fatalf("diverging chains not flagged: %s", bad.Summary())
	}
}

// TestReportCountTags pins the per-seed tag counts the summary string and
// the sweep records both read (countTags): the node-amnesia split over every
// violation (not the 3 the summary lists), the damaged liveness count, and
// their idempotence (a report counted twice, by the check's finalize and
// then Summary, holds the same numbers).
func TestReportCountTags(t *testing.T) {
	r := &Report{
		Amnesia: []string{"n0.1 at 2.1s"},
		Violations: []Violation{
			NewViolation("state machine safety: index 5 applied as (t2,aa) by n0.0 and (t3,bb) by n0.1 [node-amnesia: n0.1 at 2.1s]"),
			NewViolation("election safety: term 3 voted twice"),
			NewViolation("liveness: client stuck within 1s of 10s: core n0 applied up to index 3 (was 3) but no put of the client was acknowledged [core-damaged-before-at: n0 disk: EIO fsync ino=4 at 2s]"),
			NewViolation("liveness: no core leader within 1s of 10s: core n0 elected no leader, and nothing past index 3 was applied"),
		},
	}
	r.countTags()
	if r.AmnesiaTagged != 1 || r.AmnesiaUntagged != 3 || r.LivenessDamaged != 1 {
		t.Fatalf("counts = tagged %d untagged %d damaged %d, want 1, 3, 1", r.AmnesiaTagged, r.AmnesiaUntagged, r.LivenessDamaged)
	}
	if s := r.Summary(); !strings.Contains(s, " amnesia_tagged=1 untagged=3 ") {
		t.Fatalf("summary %q lacks the counted amnesia split", s)
	}
	r.countTags() // idempotent: the same numbers again
	if r.AmnesiaTagged != 1 || r.AmnesiaUntagged != 3 || r.LivenessDamaged != 1 {
		t.Fatalf("second count = tagged %d untagged %d damaged %d, want 1, 3, 1", r.AmnesiaTagged, r.AmnesiaUntagged, r.LivenessDamaged)
	}
	// The amnesia-only boundary the sweep readers key on: untagged 0 with
	// every violation tagged.
	only := &Report{Amnesia: []string{"n0.1 at 2.1s"}, Violations: []Violation{
		NewViolation("state machine safety: index 5 applied twice [node-amnesia: n0.1 at 2.1s]"),
		NewViolation("election safety: term 3 voted twice [node-amnesia: n1.0 at 3.2s]"),
	}}
	only.countTags()
	if only.AmnesiaTagged != 2 || only.AmnesiaUntagged != 0 {
		t.Fatalf("amnesia-only counts = tagged %d untagged %d, want 2, 0", only.AmnesiaTagged, only.AmnesiaUntagged)
	}
}

// TestBucket pins the per-violation report label (Bucket) the sweep records
// carry in buckets: each liveness subclass with and without the damage tag,
// the "other liveness" fallback, the amnesia tag on a safety class, an
// untagged safety class, and a liveness text with the amnesia tag (liveness is
// never filed as amnesia; its subclass decides).
func TestBucket(t *testing.T) {
	const dam = " [core-damaged-before-at: n0 disk: EIO fsync ino=4 at 2s]"
	const am = " [node-amnesia: n0.1 at 2.1s]"
	for _, c := range []struct {
		text string // the violation text
		want string // its Bucket label
	}{
		{"liveness: no core leader within 1s of 10s: core n0 elected no leader", "no core leader"},
		{"liveness: no core leader within 1s of 10s: core n0 elected no leader" + dam, "no core leader [damaged]"},
		{"liveness: leader without commit within 1s of 10s: n1 led" + dam, "leader without commit [damaged]"},
		{"liveness: leader without commit within 1s of 10s: n1 led", "leader without commit"},
		{"liveness: client stuck within 1s of 10s: no put acknowledged", "client stuck"},
		{"liveness: client stuck within 1s of 10s: no put acknowledged" + dam, "client stuck [damaged]"},
		{"liveness: no progress: 0 \"ack\" events at or after 10s, want at least 1", "no progress"},
		{"liveness: no leader for 30s", "other liveness"},
		{"liveness: no leader for 30s" + dam, "other liveness [damaged]"},
		{"liveness: client stuck within 1s" + am, "client stuck"},
		{"state machine safety: index 5 applied as (t2,aa) by n0.0 and (t3,bb) by n0.1" + am, "[amnesia]"},
		{"state machine safety: index 5 applied as (t2,aa) by n0.0 and (t3,bb) by n1.1", "-"},
		{"election safety: term 3 voted twice" + dam, "-"},
	} {
		if got := Bucket(NewViolation(c.text)); got != c.want {
			t.Errorf("Bucket(%q) = %q, want %q", c.text, got, c.want)
		}
	}
}
