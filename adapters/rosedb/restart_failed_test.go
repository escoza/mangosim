package rosedbadapter

// The restart-failed-open ack through the real host path (guest/main.go
// restartFailedID). Seed 206253 of the sweep sw-rosedb-flip-1114 (its args:
// the sweep arm, -fsyncerr linux, -mem 512; recorded on d41358d9, whose guest
// is byte-identical to main's before this change) restarts the server at
// 14.46s into an injected EIO on a read of a segment while rosedb.Open rebuilds
// the index: the guest exits 1 and the dump finds no server. Before the ack
// that read as ack-without-effect "dump-failed", a lost-write violation for a
// fail-stop the run itself injected.

import (
	"regexp"
	"strings"
	"testing"

	"go.escoza.com/mangosim/checker"
	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/sim"
)

// flipOpts are the args of the sweep sw-rosedb-flip-1114 (its trace header).
func flipOpts(t *testing.T) sim.RaftOptions {
	o := sweepOpts(t)
	o.FsyncErr = disk.FsyncErrLinux
	o.MemMiB = 512
	return o
}

// rfAck is the restart-failed-open ack of a server incarnation.
var rfAck = regexp.MustCompile(`(?m)^\S+ n0\.(\d+) +\| EV ack scope=harness id=restart-failed-open$`)

func TestStartupEIOIsRestartFailedOpen(t *testing.T) {
	out := run(t, 206253, flipOpts(t))
	tr := string(out.Result.Trace)
	// Precondition: the run still reaches the EIO at Open.
	if !strings.Contains(tr, "n0.3  disk: EIO read ") || !strings.Contains(tr, "n0.3  | FATAL open /data: read /data/000000002.SEG: I/O error") {
		t.Fatalf("seed 206253 no longer fails n0.3's Open on an injected EIO read; find another seed")
	}
	if m := rfAck.FindAllStringSubmatch(tr, -1); len(m) != 1 || m[0][1] != "3" {
		t.Fatalf("want one restart-failed-open ack, by n0.3, got %v", m)
	}
	if s := statsOf(out.Result.Trace); !s.DumpFailed || s.Dumped || s.Acked == 0 {
		t.Fatalf("not a run whose dump failed with acks held: %+v", s)
	}
	r := out.Report
	if out.Bad() {
		t.Fatalf("EIO at Open: want no violation, got %v", r.Violations)
	}
	if w := strings.Join(r.Warnings, "\n"); !strings.Contains(w, `inconclusive: "restart-failed-open" (scope "harness")`) {
		t.Fatalf("EIO at Open: want the inconclusive restart-failed-open warning, got %v", r.Warnings)
	}
	if len(r.Inconclusive()) == 0 {
		t.Fatalf("EIO at Open: the report is not inconclusive: %v", r.Warnings)
	}

	// The same real trace, edited so the injected EIO no longer fits the
	// failure by place or time (harness-checklist item 10): the kit does not
	// trust the ack, and the dump-failed is a violation again.
	const eioLine = "14.461147344 n0.3  disk: EIO read ino=5 off=0\n"
	if !strings.Contains(tr, eioLine) {
		t.Fatalf("no line %q in the trace", eioLine)
	}
	for _, c := range []struct{ what, with string }{
		{"no disk line", ""},
		{"disk line earlier", "14.461147343 n0.3  disk: EIO read ino=5 off=0\n"},
		{"disk line on another incarnation", "14.461147344 n0.2  disk: EIO read ino=5 off=0\n"},
		{"disk line on the client", "14.461147344 n1.0  disk: EIO read ino=5 off=0\n"},
	} {
		er := checker.Check([]byte(strings.Replace(tr, eioLine, c.with, 1)), 1)
		if !strings.Contains(strings.Join(checker.Texts(er.Violations), "\n"), `ack-without-effect: "dump-failed" (scope "harness")`) {
			t.Errorf("%s: want the dump-failed violation, got %v", c.what, er.Violations)
		}
	}
}
