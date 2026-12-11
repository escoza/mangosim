package check

// The restart-failed excuse. A nutsdb start that fails on an injected EIO ends
// in `| FATAL ... I/O error` (or `input/output error`) and exit 1. When the
// guest has used up its start retries it also emits the harness ack
// "restart-failed-open". The checker believes that ack only where the
// incarnation never served (`| SERVER up `), had no other non-0/137 exit, and
// the trace backs it on place (the node and incarnation), time (FATAL at the
// exact exit 1 instant; host `disk: EIO` or pending-errseq fsync EIO at or
// within restartDiskWindow before it, after spawn and any prior RETRY) and
// site (the errno in the FATAL text, exit code 1). Every negative cell below
// edits one of these; each must stay a violation.

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"go.escoza.com/mangosim/checker"
)

// eioRun is a workload followed by a restart n0.4 at eioAt whose lines the
// fields below vary. Zero value of a string field is "absent".
type eioRun struct {
	eio       string // text of the host's disk line, e.g. "disk: EIO read ino=4 off=0 len=4096"
	eioNode   int    // node number the host line names; 0 = server n0
	eioInc    int    // incarnation the host line names
	eioAt     string // instant of the disk line; "" = eioAt
	fatal     string // text after "FATAL " on n<fatalNode>.<fatalInc>; "" = absent
	fatalNode int    // node number the FATAL line names; 0 = server n0
	fatalInc  int    // incarnation the FATAL line names
	fatalAt   string // instant of the FATAL line; "" = eioAt
	exitNode  int    // node number the exit line names; 0 = server n0
	exitInc   int    // incarnation the exit line names
	exitAt    string // instant of the exit line; "" = eioAt
	ack       string // harness ack id, e.g. "restart-failed-open"; "" = absent
	code      int    // exit code of the exit line
	later     string // FATAL text of a later incarnation n0.5 that exits 1 with no ack; "" = none
}

const eioAt = "14.363444164"

var (
	// realWASI is the FATAL shape from stock wasip1 (sweep-nutsdb-1208 B1).
	realWASI = eioRun{
		eio:      "disk: EIO read ino=4 off=0 len=4096",
		fatal:    "open /data: db.buildIndexes error: read /data/0.dat: I/O error",
		ack:      "restart-failed-open",
		code:     1,
		eioInc:   4,
		fatalInc: 4,
		exitInc:  4,
	}
	// realLinux is the FATAL shape under Linux/stdoverlay.
	realLinux = eioRun{
		eio:      "disk: EIO read ino=4 off=0 len=4096",
		fatal:    "open /data: db.buildIndexes error: read /data/0.dat: input/output error",
		ack:      "restart-failed-open",
		code:     1,
		eioInc:   4,
		fatalInc: 4,
		exitInc:  4,
	}
)

func (p eioRun) build() []byte {
	head := started().bytes()
	var b bytes.Buffer
	b.Write(head)
	ln := func(at string, node, inc int, text string) { fmt.Fprintf(&b, "%s n%d.%d  %s\n", at, node, inc, text) }
	at := func(s string) string {
		if s == "" {
			return eioAt
		}
		return s
	}
	ln(eioAt, 0, 4, "spawn")
	if p.eio != "" {
		ln(at(p.eioAt), p.eioNode, p.eioInc, p.eio)
	}
	if p.fatal != "" {
		ln(at(p.fatalAt), p.fatalNode, p.fatalInc, "| FATAL "+p.fatal)
	}
	if p.ack != "" {
		ln(eioAt, 0, 4, "| EV ack scope=harness id="+p.ack)
	}
	ln(at(p.exitAt), p.exitNode, p.exitInc, fmt.Sprintf("exit %d", p.code))
	if p.later != "" {
		ln("15.000000000", 0, 5, "spawn")
		ln("15.000000000", 0, 5, "| FATAL "+p.later)
		ln("15.000000000", 0, 5, "exit 1")
	}
	for k, d := range []string{"19.000000000", "19.250000000", "19.500000000", "19.750000000"} {
		ln(d, 1, 0, fmt.Sprintf(`| CLIENT dump retry %d 0 Get "http://n0:8080/dump": dial tcp: connection refused`, k))
	}
	ln("19.900000000", 1, 0, "| CLIENT dump FAILED puts 2 acked 2")
	ln("19.900000000", 1, 0, "| EV ack scope=harness id=dump-failed")
	ln("19.900000000", 1, 0, "| EV effect scope=harness id=dump-undecided")
	ln("19.900000000", 1, 0, "| CLIENT DONE puts 2 acked 2 gets 2")
	ln("20.000000000", 1, 0, "exit 0")
	return b.Bytes()
}

func warned(r *Report) string { return strings.Join(r.Warnings, "\n") }

// Backed EIO startup failures (both stock wasip1 "I/O error" and Linux
// "input/output error") are inconclusive: no violation, a warning naming the
// node, incarnation, instant, FATAL and EIO.
func TestRestartFailedBackedIsInconclusive(t *testing.T) {
	for name, p := range map[string]eioRun{
		"wasip1 read EIO": realWASI,
		"linux read EIO":  realLinux,
		"wasip1 fsync EIO": {
			eio:      "disk: EIO fsync ino=3",
			fatal:    "open /data: db.rebuildBucketManager err:sync /data/bucket.Meta: I/O error",
			ack:      "restart-failed-open",
			code:     1,
			eioInc:   4,
			fatalInc: 4,
			exitInc:  4,
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := Check(p.build(), Config{Servers: 1})
			if !r.OK() {
				t.Fatalf("want no violation, got %s", strings.Join(checker.Texts(r.Violations), "\n"))
			}
			if !r.Inconclusive() {
				t.Fatalf("want inconclusive, got %+v", r)
			}
			w := warned(r)
			for _, want := range []string{"inconclusive: restart failed under injected EIO", "n0.4 exited with status 1 at " + eioAt + "s", p.fatal, p.eio} {
				if !strings.Contains(w, want) {
					t.Errorf("warning lacks %q: %s", want, w)
				}
			}
			if r.Stats.Dumped || !r.Stats.DumpFailed || !r.Stats.Done {
				t.Errorf("stats %+v", r.Stats)
			}
		})
	}
}

// TestRestartFailedProbeMatrix is the 3x3 table over {node, incarnation,
// instant} x {EIO leg, FATAL leg, exit leg}: each row moves ONE coordinate of
// ONE leg alone off n0.4@eioAt while the other two coordinates and the other
// two legs stay on n0.4@eioAt. Every row must reject n0.4's ack as unbacked,
// keep restart failure and harness-incomplete, and emit no inconclusive warning.
func TestRestartFailedProbeMatrix(t *testing.T) {
	if ctrl := Check(realWASI.build(), Config{Servers: 1}); !ctrl.OK() || !ctrl.Inconclusive() {
		t.Fatalf("control realWASI must be inconclusive with no violation, got %v / %v", ctrl.Violations, ctrl.Warnings)
	}
	cell := func(f func(*eioRun)) eioRun { p := realWASI; f(&p); return p }
	for _, tc := range []struct {
		name string // "<leg>/<axis>" moved alone off n0.4@eioAt
		p    eioRun // run with one coordinate moved
	}{
		// EIO leg moved alone (FATAL and exit stay on n0.4@eioAt)
		{"EIO/node", cell(func(p *eioRun) { p.eioNode = 1 })},
		{"EIO/incarnation", cell(func(p *eioRun) { p.eioInc = 3 })},
		{"EIO/instant", cell(func(p *eioRun) { p.eioAt = "14.363444163" })},
		// FATAL leg moved alone (EIO and exit stay on n0.4@eioAt)
		{"FATAL/node", cell(func(p *eioRun) { p.fatalNode = 1 })},
		{"FATAL/incarnation", cell(func(p *eioRun) { p.fatalInc = 3 })},
		{"FATAL/instant", cell(func(p *eioRun) { p.fatalAt = "14.363444163" })},
		// exit leg moved alone (EIO and FATAL stay on n0.4@eioAt)
		{"exit/node", cell(func(p *eioRun) { p.exitNode = 1 })},
		{"exit/incarnation", cell(func(p *eioRun) { p.exitInc = 3 })},
		{"exit/instant", cell(func(p *eioRun) { p.exitAt = "14.363444165" })},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := Check(tc.p.build(), Config{Servers: 1})
			for _, c := range []string{"restart failure", "harness-incomplete"} {
				if !hasClass(r, c) {
					t.Errorf("want %s, got %v", c, r.Violations)
				}
			}
			if !violated(r, "n0.4 acked restart-failed-open, but the trace does not back it:") {
				t.Errorf("want unbacked-ack violation for n0.4, got %v", r.Violations)
			}
			if strings.Contains(warned(r), "restart failed under injected EIO") {
				t.Errorf("an unbacked ack produced the inconclusive warning: %v", r.Warnings)
			}
		})
	}
}

// Each cell removes a leg or alters the site/errno/exit-code off the trace's
// backing. It must stay a restart failure, and the missing dump a
// harness-incomplete.
func TestRestartFailedUnbackedStaysViolation(t *testing.T) {
	cell := func(base eioRun, f func(*eioRun)) eioRun { f(&base); return base }
	for _, tc := range []struct {
		name string
		p    eioRun
	}{
		{"EIO long before", cell(realWASI, func(p *eioRun) { p.eioAt = "10.000000000" })},
		{"no EIO", cell(realWASI, func(p *eioRun) { p.eio = "" })},
		{"disk line is not an EIO", cell(realWASI, func(p *eioRun) { p.eio = "disk: ENOSPC fsync ino=4" })},
		{"FATAL without the errno", cell(realWASI, func(p *eioRun) {
			p.fatal = "open /data: db.buildIndexes error: crc error"
		})},
		{"no FATAL", cell(realWASI, func(p *eioRun) { p.fatal = "" })},
		{"exit code 2", cell(realWASI, func(p *eioRun) { p.code = 2 })},
		{"exit code 137", cell(realWASI, func(p *eioRun) { p.code = 137 })},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := Check(tc.p.build(), Config{Servers: 1})
			for _, c := range []string{"restart failure", "harness-incomplete"} {
				if !hasClass(r, c) {
					t.Errorf("want %s, got %v", c, r.Violations)
				}
			}
			if !violated(r, "n0.4 acked restart-failed-open, but the trace does not back it:") {
				t.Errorf("want unbacked-ack violation for n0.4, got %v", r.Violations)
			}
			if strings.Contains(warned(r), "restart failed under injected EIO") {
				t.Errorf("an unbacked ack produced the inconclusive warning: %v", r.Warnings)
			}
		})
	}
}

// Without the ack nothing is excused, and a failed Open with no injected error
// before it (with or without a lying ack, or after an unrelated earlier EIO)
// stays a violation.
func TestRestartFailedNoAckOrNoErrorStaysViolation(t *testing.T) {
	noAck := realWASI
	noAck.ack = ""
	noInjected := eioRun{fatal: "open /data: db.buildIndexes error: crc error", code: 1, fatalInc: 4, eioInc: 4, exitInc: 4}
	earlyEIO := eioRun{eio: "disk: EIO read ino=4 off=0 len=4096", eioAt: "13.950000000", fatal: "open /data: db.buildIndexes error: crc error", code: 1, fatalInc: 4, eioInc: 4, exitInc: 4}
	lieNoInjected, lieEarly := noInjected, earlyEIO
	lieNoInjected.ack, lieEarly.ack = "restart-failed-open", "restart-failed-open"
	for name, p := range map[string]eioRun{
		"without ack":          noAck,
		"no injected error":    noInjected,
		"earlier EIO only":     earlyEIO,
		"no error with ack":    lieNoInjected,
		"earlier EIO with ack": lieEarly,
	} {
		t.Run(name, func(t *testing.T) {
			r := Check(p.build(), Config{Servers: 1})
			for _, c := range []string{"restart failure", "harness-incomplete"} {
				if !hasClass(r, c) {
					t.Errorf("want %s, got %v", c, r.Violations)
				}
			}
			if !strings.Contains(strings.Join(checker.Texts(r.Violations), "\n"), "n0.4 exited with status 1") {
				t.Errorf("want n0.4's exit named, got %v", r.Violations)
			}
			if strings.Contains(warned(r), "restart failed under injected EIO") {
				t.Errorf("excused without a backed ack: %v", r.Warnings)
			}
		})
	}
}

// The ack covers its own incarnation: a later incarnation n0.5 that fails for
// another reason is judged alone, and the missing dump is then no longer
// excused (n0.4 is not the last).
func TestRestartFailedCoversOnlyItsIncarnation(t *testing.T) {
	p := realWASI
	p.later = "open /data: db.buildIndexes error: crc error"
	r := Check(p.build(), Config{Servers: 1})
	vs := strings.Join(checker.Texts(r.Violations), "\n")
	if !strings.Contains(vs, "n0.5 exited with status 1") || strings.Contains(vs, "n0.4 exited") {
		t.Errorf("want a violation for n0.5 only, got %v", r.Violations)
	}
	if !hasClass(r, "harness-incomplete") {
		t.Errorf("n0.4 is not the last incarnation: want harness-incomplete, got %v", r.Violations)
	}
	if !strings.Contains(warned(r), "n0.4 exited with status 1") {
		t.Errorf("n0.4's own exit stays the inconclusive warning, got %v", r.Warnings)
	}
}

// An ack from a client node, or one whose node is outside Config.Servers, is
// not a server's start failure.
func TestRestartFailedAckOfNonServer(t *testing.T) {
	tr := realWASI.build()
	r := Check(tr, Config{Servers: 1})
	if !r.OK() {
		t.Fatalf("control: %v", r.Violations)
	}
	moved := []byte(strings.ReplaceAll(string(tr), " n0.4  ", " n1.4  "))
	r = Check(moved, Config{Servers: 1})
	if vs := strings.Join(checker.Texts(r.Violations), "\n"); !strings.Contains(vs, "n1.4 acked restart-failed-open, but the trace does not back it: not a server node") {
		t.Errorf("an ack on the client node must be named as not a server's: %v", r.Violations)
	}
	if !hasClass(r, "client crash") {
		t.Errorf("the client node's exit stays a client crash: %v", r.Violations)
	}
	if strings.Contains(warned(r), "restart failed under injected EIO") {
		t.Errorf("client node excused: %v", r.Warnings)
	}
}

// TestRestartFailedSecondOrNonOneExitStaysViolation pins Bug 5a: an unbacked
// second exit or non-1 exit on the same incarnation must NOT be excused by a
// backed exit 1, and both check.Check and r.Kit (checker.CheckKit) must agree.
func TestRestartFailedSecondOrNonOneExitStaysViolation(t *testing.T) {
	base := string(realWASI.build())
	for _, tc := range []struct {
		name  string // test case name
		extra string // extra exit line appended after n0.4's exit 1
	}{
		{"unbacked exit 2 later", "15.000000000 n0.4  exit 2\n"},
		{"unbacked exit 2 same instant", eioAt + " n0.4  exit 2\n"},
		{"unbacked second exit 1 later", "15.000000000 n0.4  exit 1\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := strings.Replace(base, eioAt+" n0.4  exit 1\n", eioAt+" n0.4  exit 1\n"+tc.extra, 1)
			r := Check([]byte(tr), Config{Servers: 1})
			if r.OK() {
				t.Fatalf("check.Check fail-open: excused %s with 0 violations; warnings=%v", tc.name, r.Warnings)
			}
			if len(r.Kit.Violations) == 0 {
				t.Fatalf("r.Kit fail-open: excused %s with 0 violations; warnings=%v", tc.name, r.Kit.Warnings)
			}
			for _, c := range []string{"restart failure", "harness-incomplete", "ack-without-effect"} {
				if !hasClass(r, c) {
					t.Errorf("want class %q, got %v", c, r.Violations)
				}
			}
			if strings.Contains(warned(r), "restart failed under injected EIO") {
				t.Errorf("unbacked extra exit still produced inconclusive warning: %v", r.Warnings)
			}
		})
	}
}

// TestRestartFailedAfterServerUpStaysViolation pins Bug 5b: an incarnation
// that printed "| SERVER up " already served puts and must NEVER be excused as
// a startup failure ("never served"), in both check.Check and r.Kit.
func TestRestartFailedAfterServerUpStaysViolation(t *testing.T) {
	makeTrace := func(upAt string) []byte {
		return []byte("0.000000000 n0.0  spawn\n" +
			"0.000000000 n1.0  spawn\n" +
			upAt + " n0.0  | SERVER up sync true seg 65536\n" +
			"0.001000000 n1.0  | EV ack scope=harness id=dump-undecided\n" +
			"2.000000000 n1.0  | EV kv.inv id=c0-0 op=put key=k0 val=c0-0\n" +
			"2.002000000 n1.0  | EV kv.ok id=c0-0\n" +
			"10.000000000 n0.0  disk: EIO fsync ino=4\n" +
			"10.000000000 n0.0  | FATAL open /data: sync /data/0.dat: I/O error\n" +
			"10.000000000 n0.0  | EV ack scope=harness id=restart-failed-open\n" +
			"10.000000000 n0.0  exit 1\n" +
			"19.900000000 n1.0  | CLIENT dump FAILED puts 1 acked 1\n" +
			"19.900000000 n1.0  | EV ack scope=harness id=dump-failed\n" +
			"19.900000000 n1.0  | EV effect scope=harness id=dump-undecided\n" +
			"19.900000000 n1.0  | CLIENT DONE puts 1 acked 1 gets 0\n" +
			"20.000000000 n1.0  exit 0\n")
	}
	for _, tc := range []struct {
		name string // test case name
		upAt string // timestamp of "| SERVER up " on n0.0
	}{
		{"SERVER up before EIO", "0.001000000"},
		{"SERVER up after exit", "11.000000000"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := Check(makeTrace(tc.upAt), Config{Servers: 1})
			if r.OK() {
				t.Fatalf("check.Check fail-open: excused incarnation that printed SERVER up; warnings=%v", r.Warnings)
			}
			if len(r.Kit.Violations) == 0 {
				t.Fatalf("r.Kit fail-open: excused incarnation that printed SERVER up; warnings=%v", r.Kit.Warnings)
			}
			for _, c := range []string{"restart failure", "harness-incomplete", "ack-without-effect"} {
				if !hasClass(r, c) {
					t.Errorf("want class %q, got %v", c, r.Violations)
				}
			}
			if strings.Contains(warned(r), "never served") {
				t.Errorf("excused incarnation falsely claimed 'never served': %v", r.Warnings)
			}
		})
	}
}

// TestRestartFailedPendingErrseqMatchesKit pins Bug 5c: check.Check and r.Kit
// must agree on Linux pending-errseq fsync EIO ("disk: fsync ino=N EIO
// (pending errseq)"), while still rejecting LOST fsync and malformed lines.
func TestRestartFailedPendingErrseqMatchesKit(t *testing.T) {
	for _, tc := range []struct {
		name   string // test case name
		eio    string // host disk line text
		fatal  string // FATAL text
		wantOK bool   // true when both check.Check and r.Kit must be inconclusive (0 violations)
	}{
		{"pending errseq linux", "disk: fsync ino=3 EIO (pending errseq)", "open /data: db.rebuildBucketManager err:sync /data/bucket.Meta: input/output error", true},
		{"pending errseq wasip1", "disk: fsync ino=3 EIO (pending errseq)", "open /data: db.rebuildBucketManager err:sync /data/bucket.Meta: I/O error", true},
		{"fsync LOST rejected", "disk: fsync ino=3 LOST", "open /data: db.rebuildBucketManager err:sync /data/bucket.Meta: input/output error", false},
		{"pending errseq malformed ino rejected", "disk: fsync ino= EIO (pending errseq)", "open /data: db.rebuildBucketManager err:sync /data/bucket.Meta: input/output error", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := realLinux
			p.eio = tc.eio
			p.fatal = tc.fatal
			r := Check(p.build(), Config{Servers: 1})
			kitOK := len(r.Kit.Violations) == 0
			if r.OK() != kitOK {
				t.Fatalf("check.Check (OK=%v, viol=%v) disagrees with r.Kit (OK=%v, viol=%v)", r.OK(), r.Violations, kitOK, r.Kit.Violations)
			}
			if r.OK() != tc.wantOK {
				t.Fatalf("OK=%v, want %v; viol=%v warn=%v", r.OK(), tc.wantOK, r.Violations, r.Warnings)
			}
			if tc.wantOK {
				if !r.Inconclusive() {
					t.Fatalf("want inconclusive warning, got %+v", r)
				}
			} else {
				for _, c := range []string{"restart failure", "harness-incomplete"} {
					if !hasClass(r, c) {
						t.Errorf("want class %q, got %v", c, r.Violations)
					}
				}
				if strings.Contains(warned(r), "restart failed under injected EIO") {
					t.Errorf("unbacked ack produced inconclusive warning: %v", r.Warnings)
				}
			}
		})
	}
}

// TestRestartFailedRollbackWindowMatchesKit pins Bug 3 in check.Check and
// r.Kit: a post-EIO rollback delay under OpLat>0 or slow-io (up to 300ms after
// disk: EIO, at or after spawn, strictly after any prior RETRY, with FATAL at
// exact exit 1 instant) is backed by both checkers, while outside the window,
// before spawn, after exit, or before a RETRY is rejected by both.
func TestRestartFailedRollbackWindowMatchesKit(t *testing.T) {
	makeTrace := func(spawn, retry, diskLine, fatalAt, exitAt string) []byte {
		var b bytes.Buffer
		b.Write(started().bytes())
		ln := func(at string, node, inc int, text string) { fmt.Fprintf(&b, "%s n%d.%d  %s\n", at, node, inc, text) }
		ln(spawn, 0, 4, "spawn")
		if retry != "" {
			ln(retry, 0, 4, "| RETRY open try 1 after open /data: I/O error")
		}
		if diskLine != "" {
			b.WriteString(diskLine + "\n")
		}
		ln(exitAt, 0, 4, "| EV ack scope=harness id=restart-failed-open")
		ln(fatalAt, 0, 4, "| FATAL open /data: write /data/bucket.Meta: I/O error")
		ln(exitAt, 0, 4, "exit 1")
		ln("19.900000000", 1, 0, "| CLIENT dump FAILED puts 2 acked 2")
		ln("19.900000000", 1, 0, "| EV ack scope=harness id=dump-failed")
		ln("19.900000000", 1, 0, "| EV effect scope=harness id=dump-undecided")
		ln("19.900000000", 1, 0, "| CLIENT DONE puts 2 acked 2 gets 2")
		ln("20.000000000", 1, 0, "exit 0")
		return b.Bytes()
	}
	eio := func(at string) string { return at + " n0.4  disk: EIO write ino=3 off=0 len=43 landed=0" }
	for _, tc := range []struct {
		name   string // test case name
		tr     []byte // trace bytes
		wantOK bool   // true when both check.Check and r.Kit must be inconclusive (0 violations)
	}{
		{"561us OpLat rollback", makeTrace("13.000000000", "13.800000000", eio("14.362882677"), "14.363444164", "14.363444164"), true},
		{"150ms slow-io rollback", makeTrace("13.000000000", "13.800000000", eio("14.213444164"), "14.363444164", "14.363444164"), true},
		{"exact 300ms boundary", makeTrace("13.000000000", "13.800000000", eio("14.063444164"), "14.363444164", "14.363444164"), true},
		{"pending-errseq 561us rollback", makeTrace("13.000000000", "13.800000000", "14.362882677 n0.4  disk: fsync ino=3 EIO (pending errseq)", "14.363444164", "14.363444164"), true},
		{"300ms+1ns past window", makeTrace("13.000000000", "13.800000000", eio("14.063444163"), "14.363444164", "14.363444164"), false},
		{"1ns after exit", makeTrace("13.000000000", "13.800000000", eio("14.363444165"), "14.363444164", "14.363444164"), false},
		{"1ns before spawn", makeTrace("14.363444164", "", eio("14.363444163"), "14.363444164", "14.363444164"), false},
		{"at prior RETRY instant", makeTrace("13.000000000", "14.200000000", eio("14.200000000"), "14.363444164", "14.363444164"), false},
		{"before prior RETRY", makeTrace("13.000000000", "14.250000000", eio("14.200000000"), "14.363444164", "14.363444164"), false},
		{"FATAL shifted off exit", makeTrace("13.000000000", "13.800000000", eio("14.362882677"), "14.362882677", "14.363444164"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := Check(tc.tr, Config{Servers: 1})
			kitOK := len(r.Kit.Violations) == 0
			if r.OK() != kitOK {
				t.Fatalf("check.Check (OK=%v, viol=%v) disagrees with r.Kit (OK=%v, viol=%v)", r.OK(), r.Violations, kitOK, r.Kit.Violations)
			}
			if r.OK() != tc.wantOK {
				t.Fatalf("OK=%v, want %v; viol=%v warn=%v", r.OK(), tc.wantOK, r.Violations, r.Warnings)
			}
			if !tc.wantOK {
				for _, c := range []string{"restart failure", "harness-incomplete"} {
					if !hasClass(r, c) {
						t.Errorf("want class %q, got %v", c, r.Violations)
					}
				}
				if strings.Contains(warned(r), "restart failed under injected EIO") {
					t.Errorf("unbacked ack produced inconclusive warning: %v", r.Warnings)
				}
			}
		})
	}
}

// TestRestartFailedSupervisedCutoffAtStop pins Bug 2 across check.Check and
// r.Kit: a supervised restart cut off mid-retryEIO at StopAt (or host kill)
// keeps the prior EIO-backed incarnation final, while a later incarnation that
// hung without EIO, served, failed with FATAL/exit 1, self-exited 137 mid-run,
// or exceeded retryCutoffWindow still strips rfFinal.
func TestRestartFailedSupervisedCutoffAtStop(t *testing.T) {
	makeTrace := func(tail string) []byte {
		var b bytes.Buffer
		b.Write(started().bytes())
		ln := func(at string, node, inc int, text string) { fmt.Fprintf(&b, "%s n%d.%d  %s\n", at, node, inc, text) }
		ln("17.000000000", 0, 2, "spawn")
		ln("18.500000000", 0, 2, "disk: EIO open /data/bucket.Meta")
		ln("18.500000000", 0, 2, "| EV ack scope=harness id=restart-failed-open")
		ln("18.500000000", 0, 2, "| FATAL open /data: open /data/bucket.Meta: I/O error")
		ln("18.500000000", 0, 2, "exit 1")
		b.WriteString(tail)
		ln("19.900000000", 1, 0, "| CLIENT dump FAILED puts 2 acked 2")
		ln("19.900000000", 1, 0, "| EV ack scope=harness id=dump-failed")
		ln("19.900000000", 1, 0, "| EV effect scope=harness id=dump-undecided")
		ln("19.900000000", 1, 0, "| CLIENT DONE puts 2 acked 2 gets 2")
		ln("20.000000000", 1, 0, "exit 0")
		return b.Bytes()
	}
	for _, tc := range []struct {
		name   string // test case name
		tail   string // trace lines for later incarnation(s)
		wantOK bool   // true when both check.Check and r.Kit must be inconclusive (0 violations)
	}{
		{
			"n0.3 cut off mid-retryEIO at StopAt",
			"19.000000000 n0.3  spawn\n" +
				"19.000000000 n0.3  disk: EIO open /data/bucket.Meta\n" +
				"19.000000000 n0.3  | RETRY open try 1 after open /data: open /data/bucket.Meta: I/O error\n" +
				"19.500000000 n0.3  disk: EIO open /data/bucket.Meta\n" +
				"19.500000000 n0.3  | RETRY open try 2 after open /data: open /data/bucket.Meta: I/O error\n" +
				"20.000000000 n0.3  exit 137\n",
			true,
		},
		{
			"n0.3 cut off mid-rollback before RETRY at StopAt",
			"19.950000000 n0.3  spawn\n" +
				"19.990000000 n0.3  disk: EIO write ino=3 off=0 len=43 landed=0\n" +
				"20.000000000 n0.3  exit 137\n",
			true,
		},
		{
			"n0.3 hung with no disk error",
			"19.000000000 n0.3  spawn\n" +
				"20.000000000 n0.3  exit 137\n",
			false,
		},
		{
			"n0.3 printed RETRY without host disk error",
			"19.000000000 n0.3  spawn\n" +
				"19.500000000 n0.3  | RETRY open try 1 after open /data: I/O error\n" +
				"20.000000000 n0.3  exit 137\n",
			false,
		},
		{
			"n0.3 hung past retryCutoffWindow after EIO",
			"18.600000000 n0.3  spawn\n" +
				"18.600000000 n0.3  disk: EIO open /data/bucket.Meta\n" +
				"18.600000000 n0.3  | RETRY open try 1 after open /data: I/O error\n" +
				"20.000000000 n0.3  exit 137\n",
			false,
		},
		{
			"n0.3 came up SERVER up then hung",
			"19.000000000 n0.3  spawn\n" +
				"19.000000000 n0.3  disk: EIO open /data/bucket.Meta\n" +
				"19.000000000 n0.3  | RETRY open try 1 after open /data: I/O error\n" +
				"19.500000000 n0.3  | SERVER up sync true seg 65536\n" +
				"20.000000000 n0.3  exit 137\n",
			false,
		},
		{
			"n0.3 self-exited 137 mid-run without host kill",
			"19.000000000 n0.3  spawn\n" +
				"19.000000000 n0.3  disk: EIO open /data/bucket.Meta\n" +
				"19.000000000 n0.3  | RETRY open try 1 after open /data: I/O error\n" +
				"19.200000000 n0.3  exit 137\n",
			false,
		},
		{
			"n0.3 host-killed cutoff followed by n0.4 crc failure",
			"19.000000000 n0.3  spawn\n" +
				"19.000000000 n0.3  disk: EIO open /data/bucket.Meta\n" +
				"19.000000000 n0.3  | RETRY open try 1 after open /data: I/O error\n" +
				"19.200000000 n0.3  KILL\n" +
				"19.200000000 n0.3  exit 137\n" +
				"19.400000000 n0.4  spawn\n" +
				"19.400000000 n0.4  | FATAL open /data: crc error\n" +
				"19.400000000 n0.4  exit 1\n",
			false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := Check(makeTrace(tc.tail), Config{Servers: 1})
			kitOK := len(r.Kit.Violations) == 0
			if r.OK() != kitOK {
				t.Fatalf("check.Check (OK=%v, viol=%v) disagrees with r.Kit (OK=%v, viol=%v)", r.OK(), r.Violations, kitOK, r.Kit.Violations)
			}
			if r.OK() != tc.wantOK {
				t.Fatalf("OK=%v, want %v; viol=%v warn=%v", r.OK(), tc.wantOK, r.Violations, r.Warnings)
			}
			if !tc.wantOK && !hasClass(r, "harness-incomplete") {
				t.Errorf("want harness-incomplete for non-cutoff later incarnation, got %v", r.Violations)
			}
		})
	}
}

// TestRestartFailedHungStartupIsNotCutoff pins review #2023 r3 B2 across
// check.Check and r.Kit: n0.2 makes a backed restart-failed-open at 12.5s and
// the supervisor's n0.3 then hangs in startup for seconds (a liveness bug: no
// SERVER up, no FATAL) before one disk EIO, or its first RETRY, lands near
// StopAt or a host kill. n0.3 is not cut off mid-retry, so n0.2 is not final
// and the failed dump stays a violation (as it was before the cutoff rule);
// the 1s-spawn control is a real cutoff and stays inconclusive.
func TestRestartFailedHungStartupIsNotCutoff(t *testing.T) {
	makeTrace := func(tail string) []byte {
		var b bytes.Buffer
		b.Write(started().bytes())
		ln := func(at string, node, inc int, text string) { fmt.Fprintf(&b, "%s n%d.%d  %s\n", at, node, inc, text) }
		ln("12.000000000", 0, 2, "spawn")
		ln("12.500000000", 0, 2, "disk: EIO open /data/bucket.Meta")
		ln("12.500000000", 0, 2, "| EV ack scope=harness id=restart-failed-open")
		ln("12.500000000", 0, 2, "| FATAL open /data: open /data/bucket.Meta: I/O error")
		ln("12.500000000", 0, 2, "exit 1")
		b.WriteString(tail)
		ln("19.900000000", 1, 0, "| CLIENT dump FAILED puts 2 acked 2")
		ln("19.900000000", 1, 0, "| EV ack scope=harness id=dump-failed")
		ln("19.900000000", 1, 0, "| EV effect scope=harness id=dump-undecided")
		ln("19.900000000", 1, 0, "| CLIENT DONE puts 2 acked 2 gets 2")
		ln("20.000000000", 1, 0, "exit 0")
		return b.Bytes()
	}
	for _, tc := range []struct {
		name   string // test case name
		tail   string // n0.3's trace lines
		wantOK bool   // true when both check.Check and r.Kit must be inconclusive (0 violations)
	}{
		{"hung 7s then one disk EIO near StopAt", "13.000000000 n0.3  spawn\n19.900000000 n0.3  disk: EIO read ino=4 off=0 len=4096\n20.000000000 n0.3  exit 137\n", false},
		{"hung 6.5s then first RETRY near StopAt", "13.000000000 n0.3  spawn\n19.500000000 n0.3  disk: EIO open /data/bucket.Meta\n19.500000000 n0.3  | RETRY open try 1 after open /data: I/O error\n20.000000000 n0.3  exit 137\n", false},
		{"hung 3s then disk EIO and host kill", "13.000000000 n0.3  spawn\n15.900000000 n0.3  disk: EIO read ino=4 off=0 len=4096\n16.000000000 n0.3  KILL\n16.000000000 n0.3  exit 137\n", false},
		{"hung with no disk error", "13.000000000 n0.3  spawn\n20.000000000 n0.3  exit 137\n", false},
		{"control: spawned 1s before StopAt, disk EIO, cut off", "19.000000000 n0.3  spawn\n19.900000000 n0.3  disk: EIO read ino=4 off=0 len=4096\n20.000000000 n0.3  exit 137\n", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := Check(makeTrace(tc.tail), Config{Servers: 1})
			kitOK := len(r.Kit.Violations) == 0
			if r.OK() != kitOK {
				t.Fatalf("check.Check (OK=%v, viol=%v) disagrees with r.Kit (OK=%v, viol=%v)", r.OK(), r.Violations, kitOK, r.Kit.Violations)
			}
			if r.OK() != tc.wantOK {
				t.Fatalf("OK=%v, want %v; viol=%v warn=%v", r.OK(), tc.wantOK, r.Violations, r.Warnings)
			}
			if !tc.wantOK && !hasClass(r, "harness-incomplete") {
				t.Errorf("want harness-incomplete for non-cutoff later incarnation, got %v", r.Violations)
			}
		})
	}
}

// TestLostAckStillViolatesWithRestartFailedRules verifies the negative
// direction: a real lost acked put is still flagged as ack-without-effect in
// both check.Check and r.Kit even after an earlier backed startup EIO.
func TestLostAckStillViolatesWithRestartFailedRules(t *testing.T) {
	tr := started()
	// n0.1 fails startup with backed EIO, then n0.2 comes up and dumps only c0-0 (losing c1-0).
	tr.b.WriteString("5.000000000 n0.1  spawn\n" +
		"5.000000000 n0.1  disk: EIO write ino=3 off=0 len=43 landed=0\n" +
		"5.000000000 n0.1  | EV ack scope=harness id=restart-failed-open\n" +
		"5.000000000 n0.1  | FATAL open /data: write /data/bucket.Meta: I/O error\n" +
		"5.000000000 n0.1  exit 1\n" +
		"5.500000000 n0.2  spawn\n" +
		"5.500000000 n0.2  | SERVER up sync true seg 65536\n")
	tr.ev(0, "effect", "scope", "nutsdb", "id", "c0-0") // c1-0 is lost!
	tr.say(1, "CLIENT dump journal=1").ackAll("c0-0", "c1-0").decided().finalReads()
	tr.say(1, "CLIENT DONE puts 2 acked 2 gets 2").exit(1, 0)
	r := Check(tr.bytes(), Config{Servers: 1})
	if r.OK() || len(r.Kit.Violations) == 0 {
		t.Fatalf("real lost ack c1-0 was not flagged: check=%v kit=%v", r.Violations, r.Kit.Violations)
	}
	if !violated(r, `"c1-0"`) || !hasClass(r, "ack-without-effect") {
		t.Fatalf("want ack-without-effect for c1-0, got %v", r.Violations)
	}
}
