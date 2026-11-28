package check

// The late leg of the FAILSTOP excuse for a stop on the open path (check.go's
// incarnation.openStopCause; the sweep sw-pebble-enospc-1119 seeds 516612,
// 517023 and 517170's shape): pebble.Open tears down for 69-138 ms of virtual
// time after a failed create of its temporary OPTIONS file
// ("temporary.NNNNNN.dbtmp"), far outside failStopWindow, and neither late leg
// covers it — the fault is a write, so the stop never names a failed sync
// (syncStopCause), and the dbtmp file is no WAL, so no walerr line ties it
// (walStopCause). The stop is excused past failStopWindow only through the
// causal tie: the stop's site is "open" and the same incarnation was injected
// a fault of the same kind while it was opening (between its "SERVER open
// begin" and "SERVER open done", incarnation.opening), at or before the stop,
// with no upper bound in time. Every broken tie keeps the restart failure.
// Mutants: O1 the tie dropped, O2 the kind match dropped
// (TestOpenStopKindMatch's mismatched rows), O3 the incarnation scoping
// dropped, O4 the open-site requirement dropped (TestOpenStopSiteGuard's
// rows), O5 the opening window dropped — each of those fails a row here, and
// window_test.go's rows still hold (no "SERVER open begin" line there, so no
// fault is ever traced while opening).

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// The recorded shape, seed 516612's lines verbatim (n0.2: the fault while
// opening at 6.619 s, the stop 74969265 ns later): openFault is the injected
// disk-fault line, openStop the guest's FAILSTOP line, both the enospc
// instance of openFaultLine and openStopLine below.
const (
	openFault = "disk: ENOSPC write ino=17 off=0 len=2785 landed=0"
	openStop  = "FAILSTOP io=enospc open: open /data: write /data/temporary.000012.dbtmp: no space left on device"
)

// openFaultLine and openStopLine are the injected disk-fault line and the
// guest's FAILSTOP line of kind k (eio or enospc), the recorded shape's text
// with the kind's own errno word: the fault's errno word after "disk:" is the
// kind the tie matches, the stop's io= word the kind it names. openStopLine's
// enospc instance is byte-identical to openStop.
func openFaultLine(kind string) string {
	return fmt.Sprintf("disk: %s write ino=17 off=0 len=2785 landed=0", strings.ToUpper(kind))
}

func openStopLine(kind string) string {
	errno := "input/output error"
	if kind == "enospc" {
		errno = "no space left on device"
	}
	return fmt.Sprintf("FAILSTOP io=%s open: open /data: write /data/temporary.000012.dbtmp: %s", kind, errno)
}

// openStopTr is the seed shape: the incarnation's "SERVER open begin", the
// fault while it is opening (after its "SERVER open done" when afterOpen: the
// incarnation's open had already finished), the stop gap later (past
// failStopWindow), its restart-failed ack and its exit. The node comes back
// for the dump.
func openStopTr(fault, stop string, code int, gap time.Duration, afterOpen bool) []byte {
	tr := started(0)
	tr.say("n0.0", "SERVER open begin")
	if afterOpen {
		tr.say("n0.0", "SERVER open done")
	}
	tr.raw("n0.0", fault)
	tr.t += gap - time.Millisecond // raw adds the 1 ms of the next line
	tr.say("n0.0", stop)
	tr.ev("n0.0", "ack", "scope", "harness", "id", "restart-failed-"+strings.Fields(stop)[1][3:])
	tr.raw("n0.0", fmt.Sprintf("exit %d", code))
	tr.say("n0.1", "SERVER up nosync false")
	return tr.dumped("n0.1", ids...).bytes()
}

// The late open stop is excused through the tie, whatever the gap: Open's
// teardown after the failed create is virtual time the trace cannot otherwise
// account for, so the tie, like the other two, is causal, not temporal.
func TestOpenStopExcused(t *testing.T) {
	for name, c := range map[string]struct {
		// fault is the injected disk-fault line, verbatim ("disk: ENOSPC
		// write ..."): the errno word after "disk:" is the fault's kind,
		// the one the tie matches against the stop's io= word. There is no
		// zero value here: every row injects exactly one fault, and a
		// trace with no fault line has nothing for the tie to tie (the
		// no-fault shape is TestOpenStopNotExcused's first row).
		fault string
		// stop is the guest's FAILSTOP line, verbatim: its io= word names
		// the stop's kind and the word before the first colon its site
		// ("open" in every row — other sites are TestOpenStopSiteGuard's
		// table). There is no zero value here either: a row without a
		// FAILSTOP line has no stop to judge.
		stop string
		// gap is the fault-to-stop distance in virtual time, trace
		// nanoseconds (openStopTr advances the scaffold's clock by it).
		// Zero puts the stop on the fault's own instant, inside
		// failStopWindow: the window leg alone would excuse it, the tie
		// unconsulted. Every row here uses a gap past failStopWindow, so
		// only the tie can excuse the stop and the row pins the tie, not
		// the window.
		gap time.Duration
	}{
		"open enospc (seed 516612's shape)": {openFault, openStop, 74969265 * time.Nanosecond},
		"open eio": {"disk: EIO write ino=17 off=0 len=2785 landed=0",
			"FAILSTOP io=eio open: open /data: write /data/temporary.000012.dbtmp: input/output error", 80 * time.Millisecond},
		"a minute later":  {openFault, openStop, time.Minute},
		"on the far side": {openFault, openStop, failStopWindow + time.Minute},
	} {
		r := check(t, openStopTr(c.fault, c.stop, 1, c.gap, false))
		wantOK(t, name, r)
		if r.Stats.FailStops != 1 || len(r.Stats.StopGaps) != 1 || r.Stats.StopGaps[0] != c.gap {
			t.Fatalf("%s: stats %s", name, r.Summary())
		}
	}
}

// Every remaining tie of the open excuse, broken in turn (the kind match and
// the site guard have their own tables below): the exit stays a restart
// failure, exactly as it was judged before the tie existed.
func TestOpenStopNotExcused(t *testing.T) {
	for name, tr := range map[string][]byte{
		// The positive control: an open stop with no injected fault in the
		// incarnation at all. Mutant O1 (the tie dropped) fails here too.
		"no injected fault at all": openNoFaultTr(),
		// O3: the enospc fault landed while n0.1 was opening — n0.1 never
		// exits, so no line of any incarnation separates its fault from the
		// stop — and the stop is n0.2's, an incarnation with no fault of its
		// own. Only the incarnation scoping keeps n0.2's exit a restart
		// failure: pooling the node's faults backs the stop.
		"the fault in an earlier incarnation (O3)": openEarlierIncTr(),
		// O5: the fault landed after the incarnation's open had finished, so
		// the stop on the open path is not its own.
		"the fault after the open finished (O5)": openStopTr(openFault, openStop, 1, 80*time.Millisecond, true),
	} {
		wantClass(t, name, check(t, tr), "restart failure")
	}
}

// TestOpenStopSiteGuard pins the tie's site guard (check.go: the guard reads
// `if site != "open"`, any/all) to the open site only: a fault that hit the
// open does not leak into another site's excuse. Every non-open site word
// gets a row — the two the guest prints (fatal, the exit-1 fatal path; panic,
// an exit-2 recovered panic) and one the checker has never seen — each after
// a fault of the stop's own kind while opening, 80 ms before the stop, past
// failStopWindow. Every stop keeps its restart failure. Mutant: the guard
// narrowed to `site == "fatal"` excuses the panic site and fails that row;
// the unknown word's row pins the guard's any-word shape, though its verdict
// path (the exit verdict's switch has no case for an unseen site) drops the
// cause regardless, so the panic row is the one that kills the mutant.
func TestOpenStopSiteGuard(t *testing.T) {
	for name, c := range map[string]struct {
		// stop is the guest's FAILSTOP line, verbatim in shape: its io=
		// word names the stop's kind (the injected fault's kind), the word
		// before the first colon the site under test — never "open".
		// There is no zero value: a row without a FAILSTOP line has no
		// site to guard.
		stop string
		// code is the exit code the site's path ends with: 1 for fatal,
		// 2 for panic (the runtime's own exit), 1 for the unseen word.
		// Zero would be a clean exit and would not reach the stop's
		// verdict at all, so no row uses it.
		code int
	}{
		"a fatal stop past the window (O4)": {openSiteStop("enospc", "fatal",
			"pebble: fatal commit error: write /data/000002.log: no space left on device"), 1},
		"a panic stop past the window (O4)": {openSiteStop("enospc", "panic",
			"pebble: panic flushing: write /data/000002.log: no space left on device"), 2},
		"a site the checker has never seen (O4)": {openSiteStop("enospc", "wobble",
			"pebble: something unforeseen: write /data/000002.log: no space left on device"), 1},
	} {
		r := check(t, openStopTr(openFault, c.stop, c.code, 80*time.Millisecond, false))
		wantClass(t, name, r, "restart failure")
	}
}

// openSiteStop is the guest's FAILSTOP line of kind k at site site, the
// recorded open stop's shape with the site word and the body swapped: the
// kind and the site are what the FAILSTOP branch parses out of it, the body
// is only ever read by the other two ties' path and sync legs.
func openSiteStop(kind, site, body string) string {
	return fmt.Sprintf("FAILSTOP io=%s %s: %s", kind, site, body)
}

// openNoFaultTr: the incarnation's open begins and stops with no injected
// fault in the incarnation at all (the disk was not faulted; the stop has
// nothing to be excused by).
func openNoFaultTr() []byte {
	tr := started(0)
	tr.say("n0.0", "SERVER open begin")
	tr.t += 80 * time.Millisecond
	tr.say("n0.0", openStop)
	tr.ev("n0.0", "ack", "scope", "harness", "id", "restart-failed-enospc")
	tr.raw("n0.0", "exit 1")
	tr.say("n0.1", "SERVER up nosync false")
	return tr.dumped("n0.1", ids...).bytes()
}

// openKindGap is the fault-to-stop gap every row of TestOpenStopKindMatch
// uses: past failStopWindow, so only the tie can excuse the stop.
const openKindGap = 80 * time.Millisecond

// TestOpenStopKindMatch pins the tie's kind match (check.go's
// `f.kind == kind`) to the stop's own kind, over the full permutation of the
// two injected kinds: the two matched pairs are excused, the two mismatched
// pairs keep their restart failure. Each mismatched row also injects its
// stop's kind after "SERVER open done" (which Open survives): faultGap only
// reaches the tie when a fault of the stop's kind precedes it, so without
// that fault the row would test the tie's reachability, not the kind match —
// and the fault-while-opening of the other kind is then the only fault that
// could wrongly excuse the stop. Mutants: the match widened by one arm
// (`|| kind == "eio"`, `|| kind == "enospc"`) excuses the mismatched pair of
// that other kind and fails that row; the match dropped outright fails both
// mismatched rows.
func TestOpenStopKindMatch(t *testing.T) {
	for name, c := range map[string]struct {
		// faultKind is the kind of the fault injected while the
		// incarnation was opening (openFaultLine's errno word); stopKind
		// the kind of the open stop (openStopLine's io= word). Neither
		// has a zero value: an empty kind is neither eio nor enospc and
		// would never reach the tie at all.
		faultKind, stopKind string
		// notExcused is the row's verdict: true = the stop must stay a
		// restart failure (the mismatched pairs), false = excused with
		// the fault-to-stop gap recorded (the matched pairs). Zero means
		// excused, the row set the map for.
		notExcused bool
	}{
		"enospc fault while opening, enospc stop": {"enospc", "enospc", false},
		"eio fault while opening, eio stop":       {"eio", "eio", false},
		"eio fault while opening, enospc stop":    {"eio", "enospc", true},
		"enospc fault while opening, eio stop":    {"enospc", "eio", true},
	} {
		r := check(t, openKindTr(c.faultKind, c.stopKind))
		if c.notExcused {
			wantClass(t, name, r, "restart failure")
			continue
		}
		wantOK(t, name, r)
		if r.Stats.FailStops != 1 || len(r.Stats.StopGaps) != 1 || r.Stats.StopGaps[0] != openKindGap {
			t.Fatalf("%s: stats %s", name, r.Summary())
		}
	}
}

// openKindTr is the seed shape parameterized by kind: a <faultKind> fault
// while the incarnation is opening, and a <stopKind> open stop 80 ms later,
// past failStopWindow. A mismatched pair (faultKind != stopKind) also
// injects its stop's kind after "SERVER open done"; see
// TestOpenStopKindMatch for why.
func openKindTr(faultKind, stopKind string) []byte {
	tr := started(0)
	tr.say("n0.0", "SERVER open begin")
	tr.raw("n0.0", openFaultLine(faultKind))
	if faultKind != stopKind {
		tr.say("n0.0", "SERVER open done")
		tr.raw("n0.0", openFaultLine(stopKind))
	}
	tr.t += openKindGap - time.Millisecond // the stop say adds 1 ms
	tr.say("n0.0", openStopLine(stopKind))
	tr.ev("n0.0", "ack", "scope", "harness", "id", "restart-failed-"+stopKind)
	tr.raw("n0.0", "exit 1")
	tr.say("n0.1", "SERVER up nosync false")
	return tr.dumped("n0.1", ids...).bytes()
}

// openEarlierIncTr: the enospc fault lands while n0.1 is opening; n0.1 never
// exits, and the stop is n0.2's, whose own trace holds no fault.
func openEarlierIncTr() []byte {
	tr := started(0)
	tr.raw("n0.0", "exit 0")
	tr.say("n0.1", "SERVER open begin")
	tr.raw("n0.1", openFault)
	tr.t += 80 * time.Millisecond
	tr.say("n0.2", "SERVER open begin")
	tr.say("n0.2", openStop)
	tr.ev("n0.2", "ack", "scope", "harness", "id", "restart-failed-enospc")
	tr.raw("n0.2", "exit 1")
	tr.say("n0.3", "SERVER up nosync false")
	return tr.dumped("n0.3", ids...).bytes()
}

// seedTr splices lines recorded from a real trace (verbatim, with their own
// timestamps) after the scaffold's start. The scaffold's clock then resumes
// one instant after the last recorded line: with up, the node is back and the
// dump reads the store back; with "", the client gives up on the dump and the
// run ends as the recorded one did.
func seedTr(up string, lines ...string) []byte {
	tr := started(0)
	for _, l := range lines {
		tr.b.WriteString(l + "\n")
	}
	tr.t = time.Duration(nsAt(at(lines[len(lines)-1])))
	if up == "" {
		tr.say(cl, "CLIENT dump FAILED puts 3 acked 3")
		tr.ev(cl, "effect", "scope", "harness", "id", "dump-undecided")
		tr.say(cl, "CLIENT DONE puts 3 acked 3 gets 0 flushes 0")
		return tr.raw(cl, "exit 0").bytes()
	}
	tr.say(up, "SERVER up nosync false")
	return tr.dumped(up, ids...).bytes()
}

// The three sweep seeds, from the recorded traces' own lines: each stop is a
// fail-stop on the injected ENOSPC that hit Open's create of the temporary
// OPTIONS file, 69-138 ms before the FAILSTOP line — past failStopWindow, with
// no walerr line (the dbtmp file is no WAL) and no "sync" verb in the stop
// text, so only the open tie excuses it.
func TestRealOpenStopSeeds(t *testing.T) {
	for name, c := range map[string]struct {
		up         string          // the incarnation that reads back, "" = no dump
		lines      []string        // the recorded lines, verbatim
		gaps       []time.Duration // fault-to-stop gaps, in trace order
		dumpFailed bool            // the recorded client gave up on the dump
	}{
		"seed 516612, n0.2": {up: "n0.3", gaps: []time.Duration{74969265},
			lines: []string{
				"6.353417080 n0.2  | SERVER open begin",
				"6.618979774 n0.2  disk: ENOSPC write ino=17 off=0 len=2785 landed=0",
				"6.693949039 n0.2  | FAILSTOP io=enospc open: open /data: write /data/temporary.000012.dbtmp: no space left on device",
				"6.693949039 n0.2  | EV ack scope=harness id=restart-failed-enospc",
				"6.693949039 n0.2  exit 1",
			}},
		"seed 517023, n0.1": {up: "n0.2", gaps: []time.Duration{114561638},
			lines: []string{
				"3.678416068 n0.1  | SERVER open begin",
				"4.351639855 n0.1  disk: ENOSPC write ino=13 off=0 len=2785 landed=0",
				"4.466201493 n0.1  | FAILSTOP io=enospc open: open /data: write /data/temporary.000008.dbtmp: no space left on device",
				"4.466201493 n0.1  | EV ack scope=harness id=restart-failed-enospc",
				"4.466201493 n0.1  exit 1",
			}},
		"seed 517170, n0.2 and n0.3": {up: "", dumpFailed: true,
			gaps: []time.Duration{69072679, 138153152},
			lines: []string{
				"3.821995132 n0.2  | SERVER open begin",
				"4.169698342 n0.2  disk: ENOSPC write ino=17 off=0 len=2785 landed=0",
				"4.238771021 n0.2  | FAILSTOP io=enospc open: open /data: write /data/temporary.000012.dbtmp: no space left on device",
				"4.238771021 n0.2  | EV ack scope=harness id=restart-failed-enospc",
				"4.238771021 n0.2  exit 1",
				"4.738771021 n0.3  | SERVER open begin",
				"5.035566028 n0.3  disk: ENOSPC write ino=21 off=0 len=2785 landed=0",
				"5.173719180 n0.3  | FAILSTOP io=enospc open: open /data: write /data/temporary.000016.dbtmp: no space left on device",
				"5.173719180 n0.3  | EV ack scope=harness id=restart-failed-enospc",
				"5.173719180 n0.3  exit 1",
			}},
	} {
		r := check(t, seedTr(c.up, c.lines...))
		if hasClass(r, "restart failure") || hasClass(r, "ack-without-effect") {
			t.Errorf("%s: want the stops excused, got %s %v", name, r.Summary(), r.Violations)
			continue
		}
		if r.Stats.FailStops != len(c.gaps) || !slices.Equal(r.Stats.StopGaps, c.gaps) {
			t.Errorf("%s: want %d excused stops with gaps %v, got %s", name, len(c.gaps), c.gaps, r.Summary())
		}
		if (len(r.Warnings) > 0) != c.dumpFailed {
			t.Errorf("%s: warnings %v, dumpFailed=%v", name, r.Warnings, c.dumpFailed)
		}
	}
}
