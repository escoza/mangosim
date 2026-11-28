package check

// A server that never came up (harness-checklist item 10). When the guest uses
// up its start retries on the first incarnation, the run has 0 acked puts: the
// client's puts all end as kv.info, the dump never answers and the client names
// "dump-failed". The violation "vacuous run: no put was acknowledged" is skipped
// only where startupEIO holds: a restart-failed-open ack the trace backs
// (place, time, site: see restart_failed_test.go) on the node's last
// incarnation, and no dump. Every other 0-ack run keeps it. The trace is the
// shape of a real run of the guest with picks n0:0..11=eio
// (TestScenarioExhaustedB in the badger package), which has no plan lines.

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"go.escoza.com/mangosim/checker"
)

// neverUp is a run whose server n0.0 fails its first start.
type neverUp struct {
	eioLine  bool // the host's disk: EIO line at the exit's instant
	fatalEIO bool // the FATAL names the errno
	ack      bool // the harness ack restart-failed-open
	next     bool // a later incarnation n0.1 is spawned (n0.0 is not the last)
	nextExit bool // ... and it fails to open for another reason
	dumped   bool // the client's dump answered
	noAcked  bool // the guest also emitted no-acked-put (it must not, with no dump)
}

var backedNeverUp = neverUp{eioLine: true, fatalEIO: true, ack: true}

const (
	neverUpExit = "1.500000000"
	vacuousAck  = "vacuous run: no put was acknowledged"
)

func (p neverUp) build() []byte {
	var b bytes.Buffer
	ln := func(at string, node, inc int, text string) { fmt.Fprintf(&b, "%s n%d.%d  %s\n", at, node, inc, text) }
	ln("0.000000000", 0, 0, "spawn")
	ln("0.000000000", 1, 0, "spawn")
	ln("0.000000000", 1, 0, "| EV ack scope=harness id=dump-undecided")
	ids := []string{"c0-0", "c1-0", "c2-0"}
	for _, id := range ids {
		ln("2.000000000", 1, 0, "| EV kv.inv id="+id+" op=put key=k1 val="+id)
	}
	if p.eioLine {
		ln(neverUpExit, 0, 0, "disk: EIO truncate ino=12 size=11590")
	}
	fatal := "open /data: while opening memtables err: while opening fid: 3 err: Create a new file"
	if p.fatalEIO {
		fatal = "open /data: while opening memtables err: while truncate file: /data/00003.mem, error: truncate /data/00003.mem: input/output error"
	}
	ln(neverUpExit, 0, 0, "| FATAL "+fatal)
	if p.ack {
		ln(neverUpExit, 0, 0, "| EV ack scope=harness id=restart-failed-open")
	}
	ln(neverUpExit, 0, 0, "exit 1")
	if p.next {
		ln("2.500000000", 0, 1, "spawn")
		if p.nextExit {
			ln("2.600000000", 0, 1, "| FATAL open /data: a stand-in error with no errno")
			ln("2.600000000", 0, 1, "exit 1")
		}
	}
	for _, id := range ids {
		ln("3.500000000", 1, 0, "| EV kv.info id="+id)
	}
	if p.dumped {
		ln("16.000000000", 1, 0, "| CLIENT dump journal=0")
	} else {
		ln("18.900000000", 1, 0, "| CLIENT dump FAILED puts 3 acked 0")
		ln("18.900000000", 1, 0, "| EV ack scope=harness id=dump-failed")
	}
	ln("18.900000000", 1, 0, "| EV effect scope=harness id=dump-undecided")
	if p.noAcked {
		ln("18.900000000", 1, 0, "| EV ack scope=harness id=no-acked-put")
	}
	ln("19.000000000", 1, 0, "| CLIENT DONE puts 3 acked 0 gets 0")
	ln("20.000000000", 1, 0, "exit 0")
	return b.Bytes()
}

func violated(r *Report, s string) bool {
	return strings.Contains(strings.Join(checker.Texts(r.Violations), "\n"), s)
}

// startupEIO: a backed ack on the last incarnation, no dump: inconclusive.
func TestNeverUpBackedIsInconclusive(t *testing.T) {
	r := Check(backedNeverUp.build(), Config{Servers: 1})
	if !r.OK() {
		t.Fatalf("want no violation, got %v", r.Violations)
	}
	if !strings.Contains(warned(r), "n0.0 exited with status 1 at "+neverUpExit+"s") {
		t.Errorf("want the inconclusive warning for n0.0, got %v", r.Warnings)
	}
	if s := r.Stats; s.AckedSeen != 0 || s.Acked != 0 || !s.Done || !s.DumpFailed || s.Dumped {
		t.Errorf("stats %+v: not the 0-ack never-up shape", s)
	}
}

// Each cell removes one leg of startupEIO, and the vacuous violation is back.
func TestNeverUpWithoutStartupEIOStaysVacuous(t *testing.T) {
	cell := func(f func(*neverUp)) neverUp { p := backedNeverUp; f(&p); return p }
	for _, tc := range []struct {
		name string
		p    neverUp
	}{
		{"no ack", cell(func(p *neverUp) { p.ack = false })},
		{"ack without the host's EIO line", cell(func(p *neverUp) { p.eioLine = false })},
		{"ack, FATAL without the errno", cell(func(p *neverUp) { p.fatalEIO = false })},
		{"ack, but n0.0 is not the last incarnation", cell(func(p *neverUp) { p.next = true })},
		{"ack, but the dump ran", cell(func(p *neverUp) { p.dumped = true })},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := Check(tc.p.build(), Config{Servers: 1})
			if !violated(r, vacuousAck) {
				t.Errorf("want %q, got %v", vacuousAck, r.Violations)
			}
		})
	}
}

// The guest names "no-acked-put" only when the dump returned. With no dump the
// ack would never get an effect, so a guest that emitted it anyway (the run has
// "dump-failed" already) is an ack-without-effect again: the excuse is not
// widened to the guest's extra ack.
func TestNeverUpNoAckedPutAckIsNotExcused(t *testing.T) {
	p := backedNeverUp
	p.noAcked = true
	r := Check(p.build(), Config{Servers: 1})
	if !violated(r, "ack-without-effect") || !violated(r, "no-acked-put") {
		t.Errorf("want ack-without-effect for no-acked-put, got %v", r.Violations)
	}
}

// A backed ack on n0.0 does not excuse a later incarnation: n0.1's own failed
// open is judged alone, and the run stays vacuous (n0.0 is not the last).
func TestNeverUpBackedDoesNotCoverNextIncarnation(t *testing.T) {
	p := backedNeverUp
	p.next, p.nextExit = true, true
	r := Check(p.build(), Config{Servers: 1})
	if !violated(r, "n0.1 exited with status 1") || violated(r, "n0.0 exited") || !violated(r, vacuousAck) {
		t.Errorf("want n0.1's exit and the vacuous run, not n0.0's exit; got %v", r.Violations)
	}
}
