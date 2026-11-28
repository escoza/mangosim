package check

// The restart-failed excuse (harness-checklist item 10). A badger start that
// fails on an injected EIO (the open itself, or the guest's own stand-in fsync
// after it) ends in `| FATAL ... input/output error` and exit 1. When the guest
// has used up its start retries it also emits the harness ack
// "restart-failed-open". The checker believes that ack only where the trace
// backs it on place (the node and incarnation), time (one instant: the host's
// `disk: EIO`, the FATAL and the exit) and site (the errno in the FATAL text,
// exit code 1). Every cell below edits one of these on a trace whose head is the
// real golden trace and whose tail is the real shape of the sweep's classes A
// and B (triage-badger/lifecycle-digest.txt); a cell that moves any one of them
// must be a violation again.

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"go.escoza.com/mangosim/checker"
)

// eioRun is the tail of a golden-trace head: a restart at tail instant `at`
// whose server n0.4 hits the lines below. The zero value of a field is "absent".
type eioRun struct {
	eio      string // text of the host's disk line, e.g. "disk: EIO fsync ino=16"
	eioNode  int    // node and incarnation the host line names
	eioInc   int
	eioAt    string // its instant; "" = the exit's instant
	fatal    string // text after "FATAL " on n0.<fatalInc>
	fatalInc int
	fatalAt  string // "" = the exit's instant
	ack      string // harness ack id, e.g. "restart-failed-open"
	code     int    // exit code of n0.4
	later    string // FATAL text of a later incarnation n0.5 that exits 1 with no ack
}

const eioAt = "14.363444164"

// realA and realB are the FATAL lines of the sweep's classes (digest): the
// stand-in fsync after a successful open (A), and the EIO inside badger.Open (B).
var (
	realA = eioRun{
		eio: "disk: EIO fsync ino=16", fatal: "fsync 000004.vlog: sync /data/000004.vlog: input/output error",
		ack: "restart-failed-open", code: 1, eioInc: 4, fatalInc: 4,
	}
	realB = eioRun{
		eio:   "disk: EIO truncate ino=12 size=11590",
		fatal: "open /data: while opening memtables err: while opening fid: 3 err: while updating skiplist err: while truncate file: /data/00003.mem, error: truncate /data/00003.mem: input/output error",
		ack:   "restart-failed-open", code: 1, eioInc: 4, fatalInc: 4,
	}
)

// build is the golden trace up to the last restart, then the run's lines, then
// the client's real failed dump (digest) and end.
func (p eioRun) build(t *testing.T) []byte {
	t.Helper()
	g := golden(t)
	i := bytes.Index(g, []byte(" n0.4  spawn\n"))
	if i < 0 {
		t.Fatal("no n0.4 spawn in the golden trace")
	}
	i = bytes.LastIndexByte(g[:i], '\n') + 1
	head := g[:i]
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
		ln(at(p.fatalAt), 0, p.fatalInc, "| FATAL "+p.fatal)
	}
	if p.ack != "" {
		ln(eioAt, 0, 4, "| EV ack scope=harness id="+p.ack)
	}
	ln(eioAt, 0, 4, fmt.Sprintf("exit %d", p.code))
	if p.later != "" {
		ln("15.000000000", 0, 5, "spawn")
		ln("15.000000000", 0, 5, "| FATAL "+p.later)
		ln("15.000000000", 0, 5, "exit 1")
	}
	seen := ackedSeen(head)
	for k, d := range []string{"19.000000000", "19.250000000", "19.500000000", "19.750000000"} {
		ln(d, 1, 0, fmt.Sprintf(`| CLIENT dump retry %d 0 Get "http://n0:8080/dump": dial tcp: connection refused`, k))
	}
	ln("19.900000000", 1, 0, fmt.Sprintf("| CLIENT dump FAILED puts %d acked %d", seen+10, seen))
	ln("19.900000000", 1, 0, "| EV ack scope=harness id=dump-failed")
	ln("19.900000000", 1, 0, "| EV effect scope=harness id=dump-undecided")
	ln("19.900000000", 1, 0, fmt.Sprintf("| CLIENT DONE puts %d acked %d gets 370", seen+10, seen))
	ln("20.000000000", 1, 0, "exit 0")
	return b.Bytes()
}

func warned(r *Report) string { return strings.Join(r.Warnings, "\n") }

// Both classes, and every real FATAL shape the digest has, are inconclusive:
// no violation, a warning that names the node, incarnation, instant, FATAL and EIO.
func TestRestartFailedBackedIsInconclusive(t *testing.T) {
	var cases = map[string]eioRun{"A fsync vlog": realA, "B truncate mem": realB}
	for name, f := range map[string][2]string{
		"A fsync KEYREGISTRY": {"disk: EIO fsync ino=5", "fsync KEYREGISTRY: sync /data/KEYREGISTRY: input/output error"},
		"A fsync sst":         {"disk: EIO fsync ino=17", "fsync 000003.sst: sync /data/000003.sst: input/output error"},
		"B truncate vlog":     {"disk: EIO truncate ino=16 size=20", "open /data: During db.vlog.open err: while truncating last value log file: /data/000004.vlog err: while truncate file: /data/000004.vlog, error: truncate /data/000004.vlog: input/output error"},
		"B sync dir":          {"disk: EIO fsync ino=2", "open /data: While syncing directory: /data. err: sync /data: input/output error"},
	} {
		p := realA
		p.eio, p.fatal = f[0], f[1]
		cases[name] = p
	}
	for name, p := range cases {
		t.Run(name, func(t *testing.T) {
			r := Check(p.build(t), Config{Servers: 1})
			if !r.OK() {
				t.Fatalf("want no violation, got %s", strings.Join(checker.Texts(r.Violations), "\n"))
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

// Each cell moves one of place, time or site off the trace's backing. It must
// stay a restart failure, and the missing dump a harness-incomplete.
func TestRestartFailedUnbackedStaysViolation(t *testing.T) {
	cell := func(base eioRun, f func(*eioRun)) eioRun { f(&base); return base }
	for _, tc := range []struct {
		name string
		p    eioRun
	}{
		{"EIO on another node", cell(realA, func(p *eioRun) { p.eioNode, p.eioInc = 1, 0 })},
		{"EIO on another incarnation", cell(realA, func(p *eioRun) { p.eioInc = 3 })},
		{"EIO a nanosecond earlier", cell(realA, func(p *eioRun) { p.eioAt = "14.363444163" })},
		{"EIO long before", cell(realA, func(p *eioRun) { p.eioAt = "10.000000000" })},
		{"no EIO", cell(realA, func(p *eioRun) { p.eio = "" })},
		{"disk line is not an EIO", cell(realA, func(p *eioRun) { p.eio = "disk: ENOSPC fsync ino=16" })},
		{"FATAL without the errno", cell(realA, func(p *eioRun) {
			p.fatal = "open /data: while opening memtables err: while opening fid: 2 err: Create a new file"
		})},
		{"FATAL of another incarnation", cell(realA, func(p *eioRun) { p.fatalInc = 3 })},
		{"FATAL at another instant", cell(realA, func(p *eioRun) { p.fatalAt = "14.363444000" })},
		{"no FATAL", cell(realA, func(p *eioRun) { p.fatal = "" })},
		{"exit code 2", cell(realA, func(p *eioRun) { p.code = 2 })},
		{"exit code 137", cell(realA, func(p *eioRun) { p.code = 137 })},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := Check(tc.p.build(t), Config{Servers: 1})
			for _, c := range []string{"restart failure", "harness-incomplete"} {
				if !hasClass(r, c) {
					t.Errorf("want %s, got %v", c, r.Violations)
				}
			}
			if strings.Contains(warned(r), "restart failed under injected EIO") {
				t.Errorf("an unbacked ack produced the inconclusive warning: %v", r.Warnings)
			}
		})
	}
}

// Without the ack nothing is excused, whatever the trace holds: the same real
// lines as realA with no ack, and two recorded violations of the sweep (851: the
// zero-length .mem; an unrelated EIO earlier on the incarnation) with and without a lying ack.
func TestRestartFailedNoAckNoExcuse(t *testing.T) {
	noAck := realA
	noAck.ack = ""
	bug851 := eioRun{fatal: "open /data: while opening memtables err: while opening fid: 2 err: Create a new file", code: 1, fatalInc: 4, eioInc: 4}
	// an unrelated EIO earlier on the same incarnation, then a FATAL with no errno
	bugEarly := eioRun{eio: "disk: EIO fsync ino=4", eioAt: "13.950000000", fatal: "open /data: a stand-in error with no errno", code: 1, fatalInc: 4, eioInc: 4}
	lie851, lieEarly := bug851, bugEarly
	lie851.ack, lieEarly.ack = "restart-failed-open", "restart-failed-open"
	for name, p := range map[string]eioRun{"A without ack": noAck, "851": bug851, "earlier EIO": bugEarly, "851 with an ack": lie851, "earlier EIO with an ack": lieEarly} {
		t.Run(name, func(t *testing.T) {
			r := Check(p.build(t), Config{Servers: 1})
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
	p := realA
	p.later = "open /data: a stand-in error with no errno"
	r := Check(p.build(t), Config{Servers: 1})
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
	tr := realA.build(t)
	// the same backed lines, but the checker is told n0 is not a server
	r := Check(tr, Config{Servers: 1})
	if !r.OK() {
		t.Fatalf("control: %v", r.Violations)
	}
	// move the whole n0.4 story to the client node n1.4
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

// ENOSPC at start (a restart landing in an injected disk-full window): the same
// backing, with the errno of the FATAL equal to the errno of the host's disk
// line. Both lines are the real shape of badger's pid-file write failing under
// a disk-full window (seeds 5, 23, 36).
var realENOSPC = eioRun{
	eio:   "disk: ENOSPC write ino=3 off=0 len=2 landed=0",
	fatal: `open /data: Cannot write pid file "/data/LOCK" err: write /data/LOCK: no space left on device`,
	ack:   "restart-failed-open", code: 1, eioInc: 4, fatalInc: 4,
}

func TestRestartFailedENOSPCBackedIsInconclusive(t *testing.T) {
	r := Check(realENOSPC.build(t), Config{Servers: 1})
	if !r.OK() {
		t.Fatalf("want no violation, got %s", strings.Join(checker.Texts(r.Violations), "\n"))
	}
	w := warned(r)
	for _, want := range []string{"inconclusive: restart failed under injected ENOSPC", "n0.4 exited with status 1 at " + eioAt + "s", fmt.Sprintf("%q", "| FATAL "+realENOSPC.fatal), realENOSPC.eio} {
		if !strings.Contains(w, want) {
			t.Errorf("warning lacks %q: %s", want, w)
		}
	}
	if r.Stats.Dumped || !r.Stats.DumpFailed || !r.Stats.Done {
		t.Errorf("stats %+v", r.Stats)
	}
}

// A true violation is still caught: the errno of the FATAL must be the errno of
// the host's disk line, and each leg must be present, on the same node,
// incarnation and instant.
func TestRestartFailedENOSPCUnbackedStaysViolation(t *testing.T) {
	cell := func(base eioRun, f func(*eioRun)) eioRun { f(&base); return base }
	for _, tc := range []struct {
		name string
		p    eioRun
	}{
		{"ENOSPC FATAL with only an EIO disk line", cell(realENOSPC, func(p *eioRun) { p.eio = "disk: EIO fsync ino=16" })},
		{"EIO FATAL with only an ENOSPC disk line", cell(realA, func(p *eioRun) { p.eio = "disk: ENOSPC create" })},
		{"ENOSPC FATAL with no disk line", cell(realENOSPC, func(p *eioRun) { p.eio = "" })},
		{"ENOSPC on another node", cell(realENOSPC, func(p *eioRun) { p.eioNode, p.eioInc = 1, 0 })},
		{"ENOSPC on another incarnation", cell(realENOSPC, func(p *eioRun) { p.eioInc = 3 })},
		{"ENOSPC a nanosecond earlier", cell(realENOSPC, func(p *eioRun) { p.eioAt = "14.363444163" })},
		{"ENOSPC FATAL at another instant", cell(realENOSPC, func(p *eioRun) { p.fatalAt = "14.363444000" })},
		{"ENOSPC with exit code 2", cell(realENOSPC, func(p *eioRun) { p.code = 2 })},
		{"ENOSPC with no ack", cell(realENOSPC, func(p *eioRun) { p.ack = "" })},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := Check(tc.p.build(t), Config{Servers: 1})
			for _, c := range []string{"restart failure", "harness-incomplete"} {
				if !hasClass(r, c) {
					t.Errorf("want %s, got %v", c, r.Violations)
				}
			}
			if strings.Contains(warned(r), "restart failed under injected") {
				t.Errorf("an unbacked ack produced the inconclusive warning: %v", r.Warnings)
			}
		})
	}
}
