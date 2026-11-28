package checker

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// backing writes the trace legs of a startup failure under an injected disk
// error for node.inc at one instant: the host's disk line, the guest's FATAL
// line and the exit 1 (the shape of a real run, see restartBacked).
func backing(x *tr, at time.Duration, node, inc int) {
	ts := fmt.Sprintf("%d.%09d n%d.%d ", int64(at/time.Second), int64(at%time.Second), node, inc)
	x.b.WriteString(ts + " disk: EIO fsync ino=16\n")
	x.b.WriteString(ts + " | FATAL open: input/output error\n")
	x.b.WriteString(ts + " exit 1\n")
}

// The sweep path (checker.Check, so CheckKit with the zero config) excuses a
// restart-failed ack only when the trace backs it. An ack alone, or with a leg
// missing, at another instant or on another incarnation or node, is an
// ordinary unmatched ack, and the client's dump-failed is not covered by it.
func TestRestartFailedAckNeedsTraceBacking(t *testing.T) {
	const ts = "0.001000000 n0.0 "
	disk, fatal := ts+" disk: EIO fsync ino=16\n", ts+" | FATAL x: input/output error\n"
	cases := []struct {
		name  string
		tail  string
		valid bool
	}{
		{"backed", disk + fatal + ts + " exit 1\n", true},
		{"no lines", "", false},
		{"no exit", disk + fatal, false},
		{"no FATAL", disk + ts + " exit 1\n", false},
		{"no disk line", fatal + ts + " exit 1\n", false},
		{"exit 0", disk + fatal + ts + " exit 0\n", false},
		{"other instant", disk + fatal + "0.002000000 n0.0  exit 1\n", false},
		{"other incarnation", strings.ReplaceAll(disk+fatal+ts+" exit 1\n", "n0.0", "n0.1"), false},
		{"other node", strings.ReplaceAll(disk+fatal+ts+" exit 1\n", "n0.0", "n1.0"), false},
	}
	for _, tc := range cases {
		var x tr
		x.ev(1*ms, 0, "ack", "scope", HarnessScope, "id", "restart-failed-sync")
		x.ev(5*ms, 1, "ack", "scope", HarnessScope, "id", "dump-failed")
		x.b.WriteString(tc.tail)
		r := Check([]byte(x.b.String()), 1)
		if tc.valid {
			if len(r.Violations) != 0 || !hasWarn(r.Warnings, "restart-failed-sync") {
				t.Errorf("%s: want the excuse (a warning, no violation), got viol=%q warn=%q", tc.name, Texts(r.Violations), r.Warnings)
			}
			continue
		}
		var gotRF, gotDump bool
		for _, v := range r.Violations {
			gotRF = gotRF || strings.Contains(v.Text(), `"restart-failed-sync" (scope "harness") acknowledged`)
			gotDump = gotDump || strings.Contains(v.Text(), `"dump-failed" (scope "harness") acknowledged`)
		}
		if !gotRF || !gotDump || hasWarn(r.Warnings, "restart-failed-sync") {
			t.Errorf("%s: want both acks as ack-without-effect and no excuse, got viol=%q warn=%q", tc.name, Texts(r.Violations), r.Warnings)
		}
	}
}

// The backing on a real run (harness-checklist item 10: a real trace, edited).
// testdata/corpus/traces/bbolt-startupeio-s288.trace.gz is bbolt seed 288 with
// every restart of node 0 forced to EIO (adapters/bbolt TestRecordStartupEIO):
// n0.1 and n0.2, the last incarnation, ack restart-failed-* and exit 1 at their
// spawn instant after a host `disk: EIO` and a FATAL, and the client acks
// dump-failed. Each edit replaces n0.2's disk or FATAL line in place, so only the edited
// leg differs from the real run; the last three keep the disk line's text and
// move only its instant, incarnation or node (item 10: the fault's place and time).
func TestRestartBackingRealTrace(t *testing.T) {
	const (
		at    = "11.995096332 n0.2  "
		disk  = at + "disk: EIO write ino=3 off=196608 len=65536 landed=0\n"
		fatal = at + "| FATAL write /data/my.db: input/output error\n"
	)
	// the same disk line as the recorded one, at another instant or place
	moved := func(when, who string) string {
		return when + " " + who + "  disk: EIO write ino=3 off=196608 len=65536 landed=0\n"
	}
	real := realTrace(t, "bbolt-startupeio-s288")
	for _, l := range []string{disk, fatal, at + "exit 1\n", at + "| EV ack scope=harness id=restart-failed-write\n"} {
		if strings.Count(string(real), l) != 1 {
			t.Fatalf("precondition: the recorded trace has not exactly one %q: re-record or re-derive the edit", l)
		}
	}
	cases := []struct {
		name  string
		edits []string // old, new pairs
		valid bool
	}{
		{"recorded run", nil, true},
		// an honest fsync error reported late (the pending errseq) is an error too
		{"pending-EIO fsync", []string{disk, at + "disk: fsync ino=3 EIO (pending errseq)\n"}, true},
		// a lost fsync reported success, so it did not fail the startup; the
		// open then found a corrupt file, which the guest misnames
		{"LOST fsync, non-EIO FATAL", []string{disk, at + "disk: fsync ino=3 LOST\n",
			fatal, at + "| FATAL open /data/my.db: invalid database\n"}, false},
		{"LOST fsync only", []string{disk, at + "disk: fsync ino=3 LOST\n"}, false},
		{"malformed disk line", []string{disk, at + "disk: hello\n"}, false},
		// the disk leg alone moved (exit and FATAL stay at n0.2's instant): the
		// error was another instant, incarnation or node's, so it backs nothing
		{"disk error at another instant of n0.2", []string{disk, moved("11.995096331", "n0.2")}, false},
		{"disk error on another incarnation (n0.1)", []string{disk, moved("11.995096332", "n0.1")}, false},
		{"disk error on another node (n1.0)", []string{disk, moved("11.995096332", "n1.0")}, false},
	}
	for _, tc := range cases {
		tr := string(real)
		for i := 0; i < len(tc.edits); i += 2 {
			tr = strings.Replace(tr, tc.edits[i], tc.edits[i+1], 1)
		}
		r := Check([]byte(tr), 1)
		excused := hasWarn(r.Warnings, "restart-failed-write")
		if tc.valid {
			if len(r.Violations) != 0 || !excused {
				t.Errorf("%s: want the excuse (a warning, no violation), got viol=%q warn=%q", tc.name, Texts(r.Violations), r.Warnings)
			}
			continue
		}
		var gotRF, gotDump bool
		for _, v := range r.Violations {
			gotRF = gotRF || strings.Contains(v.Text(), `"restart-failed-write" (scope "harness") acknowledged`)
			gotDump = gotDump || strings.Contains(v.Text(), `"dump-failed" (scope "harness") acknowledged`)
		}
		if !gotRF || !gotDump || excused {
			t.Errorf("%s: want n0.2's ack and the client's dump-failed as ack-without-effect and no excuse, got viol=%q warn=%q", tc.name, Texts(r.Violations), r.Warnings)
		}
	}
}

// The backing carries its errno (restartBacked), on a real run: bbolt seed 288
// (EIO at n0.2's restart, edited in place for the other errnos, item 10).
// Only the disk lines at the backing instant count, and a failure
// with two errnos there carries both, so it never reads as ENOSPC alone.
func TestRestartBackedErrno(t *testing.T) {
	const at = "11.995096332 n0.2  "
	disk := at + "disk: EIO write ino=3 off=196608 len=65536 landed=0\n"
	real := string(realTrace(t, "bbolt-startupeio-s288"))
	if strings.Count(real, disk) != 1 {
		t.Fatalf("precondition: the recorded trace has not exactly one %q", disk)
	}
	enospc := func(when string) string { return when + " n0.2  disk: ENOSPC write ino=3 off=0 len=1 landed=0\n" }
	for _, c := range []struct {
		name, old, new, want string
	}{
		{"recorded EIO", disk, disk, "EIO"},
		{"ENOSPC", disk, enospc("11.995096332"), "ENOSPC"},
		{"EROFS", disk, at + "disk: EROFS write ino=3\n", "EROFS"},
		{"pending-EIO fsync", disk, at + "disk: fsync ino=3 EIO (pending errseq)\n", "EIO"},
		{"EIO and ENOSPC at the instant", disk, disk + enospc("11.995096332"), "EIO+ENOSPC"},
		{"ENOSPC at another instant", disk, disk + enospc("11.995096331"), "EIO"},
		{"LOST fsync only: not backed", disk, at + "disk: fsync ino=3 LOST\n", ""},
	} {
		tr := strings.Replace(real, c.old, c.new, 1)
		if got := restartBacked([]byte(tr))["n0.2"]; got != c.want {
			t.Errorf("%s: n0.2 backing errno %q, want %q", c.name, got, c.want)
		}
	}
}

// A backed restart-failed ack is trusted whatever its errno (kit.go
// ackHasEffect, trusted): the errno restartBacked now carries changes no
// verdict. On the real runs of TestRestartBackedErrno, CheckKit (through
// Check, the sweep path) gives each non-EIO edit of bbolt seed 288 exactly
// the recorded EIO run's warnings and no violation. A trust test on the errno (only EIO, or only
// ENOSPC) fails here.
func TestRestartBackedErrnoTrusted(t *testing.T) {
	const at = "11.995096332 n0.2  "
	disk := at + "disk: EIO write ino=3 off=196608 len=65536 landed=0\n"
	enospc := at + "disk: ENOSPC write ino=3 off=0 len=1 landed=0\n"
	real := string(realTrace(t, "bbolt-startupeio-s288"))
	if strings.Count(real, disk) != 1 {
		t.Fatalf("precondition: the recorded trace has not exactly one %q", disk)
	}
	rec := Check([]byte(real), 1)
	if len(rec.Violations) != 0 || !hasWarn(rec.Warnings, `inconclusive: "restart-failed-write" (scope "harness") by n0.`) {
		t.Fatalf("recorded EIO run: want the restart-failed warning and no violation, got viol=%q warn=%q", Texts(rec.Violations), rec.Warnings)
	}
	for _, c := range []struct{ name, new string }{
		{"ENOSPC", enospc},
		{"EROFS", at + "disk: EROFS write ino=3\n"},
		{"EIO and ENOSPC at the instant", disk + enospc},
	} {
		tr := strings.Replace(real, disk, c.new, 1)
		if got := restartBacked([]byte(tr))["n0.2"]; got == "EIO" || got == "" {
			t.Fatalf("%s: precondition: n0.2 backing errno %q, want a non-EIO backing", c.name, got)
		}
		r := Check([]byte(tr), 1)
		if len(r.Violations) != 0 || !slices.Equal(r.Warnings, rec.Warnings) {
			t.Errorf("%s: want the recorded run's verdict (no violation, warn=%q), got viol=%q warn=%q", c.name, rec.Warnings, Texts(r.Violations), r.Warnings)
		}
	}
}

func hasWarn(ws []string, sub string) bool {
	for _, w := range ws {
		if strings.Contains(w, sub) {
			return true
		}
	}
	return false
}
