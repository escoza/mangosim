package rosedbadapter

// The guest's two trust lines that no sweep seed reaches on its own (harness
// checklist item 14), each run through the real host path: the "no-acked-put"
// vacuity marker, and the dump-time failure (the reopen fails while the server
// is up, so /dump answers 500). The torn-batch scan and the dump decision are
// unit-tested in guest/scan_test.go on hand-built key sets.

import (
	"strings"
	"testing"

	"go.escoza.com/mangosim/checker"
)

// ackViolations are the verdict's ack-without-effect violations.
func ackViolations(vs []checker.Violation) (out []checker.Violation) {
	for _, v := range vs {
		if v.Class() == "ack-without-effect" {
			out = append(out, v)
		}
	}
	return out
}

// A run in which no put is ever acked (the clients start after they must stop:
// -client-start 17s, the default -client-stop 16s) is bad, never ok with no
// durability to observe. The one ack violation is the named no-acked-put
// marker; the dump itself succeeds.
func TestNoAckedPutIsBad(t *testing.T) {
	o := opts(t, 0, "")
	o.ExtraArgs = []string{"-client-start=17s"}
	out := run(t, 1, o)
	s := statsOf(out.Result.Trace)
	if !s.Done || !s.Dumped || s.Acked != 0 {
		t.Fatalf("not a zero-ack run with a dump: %+v", s)
	}
	if !out.Bad() {
		t.Fatalf("a run with no acked put is ok: %v", checker.Texts(out.Report.Violations))
	}
	av := ackViolations(out.Report.Violations)
	if len(av) != 1 || !strings.Contains(av[0].Text(), `"no-acked-put" (scope "harness")`) {
		t.Fatalf("want exactly the no-acked-put ack violation, got %v", checker.Texts(out.Report.Violations))
	}
}

// A 500 from /dump (the reopen failed with the server up: ENOSPC 0.01 fails it
// on seed 4, the first of 34 such seeds of 1-200; it was seed 2, the first of
// 159, before the ENOSPC block rule kept injected ENOSPC for writes that
// allocate a block, under which seed 2's dump-time reopen succeeds and its
// dump completes; seed 1 stopped answering 500 when the phase draw of a late
// writeback timer shifted the disk's random stream and so its ENOSPC draws:
// its /dump connection now drops on a server panic) is not a dump: the held
// acks stay held, and the one ack violation is the named dump-failed marker,
// however many puts were acked. If a 500
// counted as an answer the held acks would be released against a store nobody
// read, and each would show as ack-without-effect.
func TestDumpTimeFailureHoldsAcks(t *testing.T) {
	o := opts(t, 0, "")
	o.ENOSPC = 0.01
	out := run(t, 4, o)
	s := statsOf(out.Result.Trace)
	tr := string(out.Result.Trace)
	if !s.Done || !s.DumpFailed || s.Dumped || s.Acked == 0 || !strings.Contains(tr, "CLIENT dump retry 0 500 <nil>") {
		t.Fatalf("not a run whose dump answered 500 with acks held: %+v", s)
	}
	av := ackViolations(out.Report.Violations)
	if !out.Bad() || len(av) != 1 || !strings.Contains(av[0].Text(), `"dump-failed" (scope "harness")`) {
		t.Fatalf("want exactly the dump-failed ack violation, got %v", checker.Texts(out.Report.Violations))
	}
}
