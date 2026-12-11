package rosedbadapter

// The restart-failed-open ack through the real host path (guest/main.go
// restartFailedID). With an fsync costing 1 ms of virtual time (ext4), seed
// 3858 of flipOpts (the args of the sweep sw-rosedb-flip-1114: the sweep arm,
// -fsyncerr linux, -mem 512, which flipOpts drops) restarts the server (n0.4)
// at 13.25s into an injected EIO on a read of a segment (000000002.SEG) while
// rosedb.Open rebuilds the index: the guest exits 1 and the dump finds no
// server. It is the lowest seed of 1-10000 with that shape and a failed dump
// with acks held (job f2-scanA, the same scan as streams4-c5b-scan-fl1 and
// -fl2; also 8594; 3212, 5483, 7163, 8654 and 9258 have the shape but a dump
// that succeeded). At stream layout 3 before the cost the seed was 4661, at
// 12.88s on n0.4 into 000000002.SEG (jobs streams4-c5b-scan-fl1 and -fl2). At layout 2 the seed was 11678, at 8.71s on n0.4 into
// 000000001.SEG (jobs streams3f5-rosedb-flip1 to -flip3). At layout 1 the seed
// was 206253 of that sweep, at 14.46s on n0.3. Before the ack that read as
// ack-without-effect "dump-failed", a lost-write violation for a fail-stop
// the run itself injected.

import (
	"regexp"
	"strings"
	"testing"

	"go.escoza.com/mangosim/checker"
	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/sim"
)

// flipOpts are the args of the sweep sw-rosedb-flip-1114 (its trace header)
// but for its -mem 512. MemMiB is a field of the pool key (host.poolKey reads
// Config.MemPages), so a run at 512 MiB does not take the runtime sweepOpts
// warmed for the default size (deadline's Precompile): it made its own under
// the test's 30 s (Compiler.Compiles +1; the compile is an engine cache hit,
// since the warm compiled the same module: about 60 ms, not the first
// compile's seconds). The fault needs no memory cap: -mem is a host option
// the guest never sees (sim.guestArgs), and the cap changes only a run whose
// memory.grow it refuses (Result.MemCapHit); seed 206253 peaked at 12 MiB and
// its trace was the same at both sizes (layout 1).
func flipOpts(t *testing.T) sim.RaftOptions {
	o := sweepOpts(t)
	o.FsyncErr = disk.FsyncErrLinux
	return o
}

// rfAck is the restart-failed-open ack of a server incarnation.
var rfAck = regexp.MustCompile(`(?m)^\S+ n0\.(\d+) +\| EV ack scope=harness id=restart-failed-open$`)

func TestStartupEIOIsRestartFailedOpen(t *testing.T) {
	o := flipOpts(t)
	// The run compiles nothing: it takes the runtime sweepOpts warmed. The
	// counter is the run's Compiler, resolved as host.Config.compiler does.
	c := o.Compiler
	if c == nil {
		c = host.DefaultCompiler()
	}
	warm := c.Compiles()
	out := run(t, 3858, o)
	if n := c.Compiles(); n != warm {
		t.Errorf("the run compiled %d time(s) under its deadline: flipOpts left the pool key sweepOpts warmed", n-warm)
	}
	tr := string(out.Result.Trace)
	// Precondition: the run still reaches the EIO at Open.
	if !strings.Contains(tr, "n0.4  disk: EIO read ") || !strings.Contains(tr, "n0.4  | FATAL open /data: read /data/000000002.SEG: I/O error") {
		t.Fatalf("seed 3858 no longer fails n0.4's Open on an injected EIO read; find another seed")
	}
	if m := rfAck.FindAllStringSubmatch(tr, -1); len(m) != 1 || m[0][1] != "4" {
		t.Fatalf("want one restart-failed-open ack, by n0.4, got %v", m)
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
	const eioLine = "13.251104579 n0.4  disk: EIO read ino=5 off=0 path=data/000000002.SEG\n"
	if !strings.Contains(tr, eioLine) {
		t.Fatalf("no line %q in the trace", eioLine)
	}
	for _, c := range []struct{ what, with string }{
		{"no disk line", ""},
		{"disk line earlier", "13.251104578 n0.4  disk: EIO read ino=5 off=0 path=data/000000002.SEG\n"},
		{"disk line on another incarnation", "13.251104579 n0.3  disk: EIO read ino=5 off=0 path=data/000000002.SEG\n"},
		{"disk line on the client", "13.251104579 n1.0  disk: EIO read ino=5 off=0 path=data/000000002.SEG\n"},
	} {
		er := checker.Check([]byte(strings.Replace(tr, eioLine, c.with, 1)), 1)
		if !strings.Contains(strings.Join(checker.Texts(er.Violations), "\n"), `ack-without-effect: "dump-failed" (scope "harness")`) {
			t.Errorf("%s: want the dump-failed violation, got %v", c.what, er.Violations)
		}
	}
}
