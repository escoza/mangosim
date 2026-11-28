package check

// The last incarnation's ending (serverExits) against a reference model:
// every sequence of 1-3 server incarnations, each ended one of 7 ways, with
// the dump run on any incarnation that came up or never run, plus a seeded
// sample of longer sequences. The model reads only the last incarnation's
// ending, so any state an earlier incarnation leaves behind shows as a
// mismatch (the class of the round-1 and round-2 reset survivors of #440).

import (
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"testing"

	"go.escoza.com/mangosim/checker"
)

// incEnd is how one synthetic server incarnation ends.
type incEnd int

const (
	incUp          incEnd = iota // still up at the stop: only the last incarnation
	incSelfStop                  // exits 0
	incFailStop                  // fail-stops on an injected fsync EIO, exit 1: excused
	incTorn                      // dies in pebble.Open's teardown after a fault, exit 2
	incKill                      // the host's KILL, exit 137
	incPowerLoss                 // the host's KILL (power loss), exit 137
	incRestartFail               // an unnamed fatal, exit 1: a restart failure
	nIncEnds
)

var incEndNames = [nIncEnds]string{"up", "self-stop", "fail-stop", "torn", "kill", "power-loss", "restart-fail"}

// lineOrder is a set of line-order variants of endingRun. Real traces print
// lines of an incarnation after its exit ("n0.0  disk crash: ..." follows
// "n0.0  exit 137" in t723 and t1134), and other nodes' lines in between. No
// variant changes which incarnation is the last or how each one ends, so
// endingModel, which reads incarnation order only, is the same for all of
// them (review 818: one fixed order left the spawn and exit guards of
// serverExits unpinned).
type lineOrder int

const (
	crashAfterExit lineOrder   = 1 << iota // the host's same-incarnation "disk crash:" line and a client line after each exit line
	exitAfterSpawn                         // each ending but the last's (an exit line, or a kill's KILL and exit 137 together) printed after the next incarnation's spawn (and up) line
	lateAfterNext                          // a late line of each incarnation printed after the next one's ending
	nLineOrders    = 1 << iota             // every combination: 0..nLineOrders-1
)

// crashLine is the host's line after a server exit, from t723.
const crashLine = "disk crash: sectors kept 0/0, journal ops kept 0/0, files 8 profile=ordered"

// endingRun is incarnations n0.0..n0.k ending as seq, lines in order o; the
// dump runs on incarnation dumpAt right after it comes up, or never (-1: the
// client gives up on it at the end).
func endingRun(seq []incEnd, dumpAt int, o lineOrder) []byte {
	tr := started(0)
	// an ending writes one incarnation's last lines: its exit line, or the
	// host's kill line and exit 137 at one instant (tb.killed).
	exitLine := func(who, line string) func() { return func() { tr.raw(who, line) } }
	exit := func(who string, ending func()) {
		ending()
		if o&crashAfterExit != 0 {
			tr.raw(who, crashLine).say(cl, "CLIENT waiting")
		}
	}
	var held func() // the previous incarnation's ending not yet printed
	prev := ""      // its who
	for i, e := range seq {
		who := fmt.Sprintf("n0.%d", i)
		if i > 0 {
			tr.raw(who, "spawn")
			if e != incTorn {
				tr.say(who, "SERVER up nosync false")
			}
			if held != nil {
				exit(prev, held)
				held = nil
			}
		}
		if i == dumpAt {
			tr.dumped(who, ids...)
		}
		var x func()
		switch e {
		case incSelfStop:
			x = exitLine(who, "exit 0")
		case incFailStop:
			tr.stopLines(who)
			x = exitLine(who, "exit 1")
		case incTorn:
			tr.tornLines(who)
			x = exitLine(who, "exit 2")
		case incKill:
			x = func() { tr.killed(who, "KILL") }
		case incPowerLoss:
			x = func() { tr.killed(who, "KILL (power loss)") }
		case incRestartFail:
			tr.say(who, "PEBBLE fatal (not an injected disk error): x")
			x = exitLine(who, "exit 1")
		}
		switch {
		case x != nil && o&exitAfterSpawn != 0 && i < len(seq)-1:
			held = x
		case x != nil:
			exit(who, x)
		}
		if i > 0 && o&lateAfterNext != 0 {
			tr.raw(prev, crashLine)
		}
		prev = who
	}
	if dumpAt < 0 {
		tr.dumpFailed()
	}
	return tr.bytes()
}

// endingWant is the reference model's verdict.
type endingWant struct {
	torn, restartFails, failStops int    // open-teardown-panic and restart failure violations; excused exits
	incomplete                    bool   // a harness-incomplete violation
	warn                          string // the one unread warning's text; "" = none
}

const (
	tornWarn = "died in pebble.Open's teardown"
	stopWarn = "fail-stopped on an injected disk error"
)

// endingModel: every torn or unnamed exit is its own violation and every
// fail-stop is counted; when the dump never ran, only the last incarnation's
// ending decides: torn or fail-stopped is a warning, anything else is
// harness-incomplete.
func endingModel(seq []incEnd, dumpAt int) endingWant {
	var w endingWant
	for _, e := range seq {
		switch e {
		case incTorn:
			w.torn++
		case incRestartFail:
			w.restartFails++
		case incFailStop:
			w.failStops++
		}
	}
	if dumpAt >= 0 {
		return w
	}
	switch seq[len(seq)-1] {
	case incTorn:
		w.warn = tornWarn
	case incFailStop:
		w.warn = stopWarn
	default:
		w.incomplete = true
	}
	return w
}

// endingMismatch is how r differs from the model, "" = it does not.
func endingMismatch(r *Report, w endingWant, dumped bool) string {
	var d []string
	if got := count(r, "open-teardown-panic"); got != w.torn {
		d = append(d, fmt.Sprintf("open-teardown-panic %d, want %d", got, w.torn))
	}
	if got := count(r, "restart failure"); got != w.restartFails {
		d = append(d, fmt.Sprintf("restart failure %d, want %d", got, w.restartFails))
	}
	if got := hasClass(r, "harness-incomplete"); got != w.incomplete {
		d = append(d, fmt.Sprintf("harness-incomplete %v, want %v", got, w.incomplete))
	}
	if r.Stats.FailStops != w.failStops {
		d = append(d, fmt.Sprintf("fail-stops %d, want %d", r.Stats.FailStops, w.failStops))
	}
	var own []string
	for _, x := range r.Warnings {
		if strings.Contains(x, tornWarn) || strings.Contains(x, stopWarn) {
			own = append(own, x)
		}
	}
	if w.warn == "" && len(own) != 0 || w.warn != "" && (len(own) != 1 || !strings.Contains(own[0], w.warn)) {
		d = append(d, fmt.Sprintf("unread warnings %q, want %q", own, w.warn))
	}
	for _, c := range r.Classes() {
		switch c {
		case "open-teardown-panic", "restart failure", "harness-incomplete":
		case "ack-without-effect":
			// The kit's dump-failed ack is a violation only next to
			// harness-incomplete; under the warning it is moved to it.
			if !w.incomplete {
				d = append(d, "ack-without-effect without harness-incomplete")
			}
		default:
			d = append(d, "unexpected class "+c)
		}
	}
	if dumped && len(r.Warnings) != 0 {
		d = append(d, fmt.Sprintf("warnings in a dumped run: %q", r.Warnings))
	}
	return strings.Join(d, "; ")
}

// endingCases is every sequence of 1-3 incarnations (only the last may be
// up) and n seeded ones of 4-6, each with every dump placement.
func endingCases(n int) (seqs [][]incEnd) {
	var grow func(seq []incEnd)
	grow = func(seq []incEnd) {
		for e := incUp; e < nIncEnds; e++ {
			s := append(append([]incEnd(nil), seq...), e)
			seqs = append(seqs, s)
			if e != incUp && len(s) < 3 {
				grow(s)
			}
		}
	}
	grow(nil)
	rng := rand.New(rand.NewSource(440))
	for range n {
		s := make([]incEnd, 4+rng.Intn(3))
		for i := range s {
			s[i] = incEnd(1 + rng.Intn(int(nIncEnds)-1))
		}
		s[len(s)-1] = incEnd(rng.Intn(int(nIncEnds)))
		seqs = append(seqs, s)
	}
	return seqs
}

// A malformed run: the dump ran and the client also acked dump-failed, and the
// last incarnation then died in Open's teardown. The read-back happened, so
// no warning explains the ack: the kit's ack-without-effect stays (fails
// closed; review 812's B-dumped-ignored mutant drops it).
func TestDumpedRunKeepsDumpFailedAck(t *testing.T) {
	tr := started(0)
	tr.ev(cl, "ack", "scope", "harness", "id", "dump-failed")
	tr.dumped("n0.0", ids...).killed("n0.0", "KILL")
	tr.raw("n0.1", "spawn").tornExit("n0.1")
	r := check(t, tr.bytes())
	if !slices.ContainsFunc(r.Violations, func(v checker.Violation) bool {
		return strings.HasPrefix(v.Text(), `ack-without-effect: "dump-failed"`)
	}) {
		t.Fatalf("want the dump-failed ack-without-effect kept, got %s %v %v", r.Summary(), r.Violations, r.Warnings)
	}
	if count(r, "open-teardown-panic") != 1 || len(r.Warnings) != 0 {
		t.Fatalf("want one open-teardown-panic and no warning, got %s %v %v", r.Summary(), r.Violations, r.Warnings)
	}
}

// The harness acks dump-failed and restart-failed-eio (excusedAckRE) are
// dropped from the kit's verdict only when the unread warning or the vacuous
// verdict explains them (harnessAckExplained); anywhere else they stay. A
// restart-failed ack is dropped only when each incarnation that sent it had a
// backed fail-stop (or teardown after a FAILSTOP) on an injected fault of the
// same errno; a dump-failed only under the unread warning. Mutants: always
// dropping them fails "no warning"; dropping them only under the warning
// fails "vacuous, no client"; round 2's gate (!Dumped && unread != endUp) and
// round 4's (unreadWarn != "" || vacuous, unbacked) fail "vacuous, server
// killed" and the P5 cells; ignoring the errno fails "other errno"; not
// backing a teardown fails "vacuous, torn"; adding dump-undecided to
// excusedAckRE (review 826's undecided-dropped) fails both P6 cells.
func TestExcusedAcksDroppedOnlyWhenExplained(t *testing.T) {
	up := func(tr *tb, who string) *tb { return tr.say(who, "SERVER up nosync false") }
	errtext := `SERVER errtext eio="input/output error" enospc="no space left on device"`
	noPuts := &tb{} // the client acked no put, then gave up on the dump; the server was killed
	up(noPuts.say("n0.0", errtext), "n0.0").ev(cl, "ack", "scope", "harness", "id", "dump-undecided")
	noPuts.killed("n0.0", "KILL")
	noPuts.say(cl, "CLIENT dump FAILED puts 0 acked 0").ev(cl, "ack", "scope", "harness", "id", "dump-failed")
	noPuts.ev(cl, "effect", "scope", "harness", "id", "dump-undecided")
	noPuts.say(cl, "CLIENT DONE puts 0 acked 0 gets 0 flushes 0").raw(cl, "exit 0")
	noClient := &tb{} // review 818's P2: the server fail-stopped, no client line at all
	up(noClient.say("n0.0", errtext), "n0.0").stopExit("n0.0")
	ack := func(tr *tb, who, id string) *tb { return tr.ev(who, "ack", "scope", "harness", "id", id) }
	// Review 826's P5: no client line; the server acks restart-failed-eio with
	// no injected fault in the trace, then the host kills it.
	p5 := &tb{}
	ack(up(p5.say("n0.0", errtext), "n0.0"), "n0.0", "restart-failed-eio").killed("n0.0", "KILL")
	// P5c: an unbacked restart-failed-enospc, killed, then n0.1 comes up.
	p5c := &tb{}
	ack(up(p5c.say("n0.0", errtext), "n0.0"), "n0.0", "restart-failed-enospc").killed("n0.0", "KILL")
	up(p5c.raw("n0.1", "spawn"), "n0.1")
	// An excused fail-stop on an injected ENOSPC that acks restart-failed-eio:
	// the ack's errno is not the fault's, so it is unbacked.
	otherErrno := &tb{}
	up(otherErrno.say("n0.0", errtext), "n0.0").raw("n0.0", enospcLine).say("n0.0", "FAILSTOP io=enospc fatal: x")
	ack(otherErrno, "n0.0", "restart-failed-eio").raw("n0.0", "exit 1")
	// The backed counterpart through the teardown path: an open-path FAILSTOP
	// on an injected EIO, its ack, then the teardown panic.
	torn := &tb{}
	torn.say("n0.0", errtext).say("n0.0", "SERVER open begin").raw("n0.0", eioLine).say("n0.0", "FAILSTOP io=eio open: x")
	ack(torn, "n0.0", "restart-failed-eio").say("n0.0", "panic: runtime error: invalid memory address or nil pointer dereference").raw("n0.0", "exit 2")
	// An unbacked ack on n0.0 (killed) and a backed fail-stop on n0.1, the
	// last incarnation, before the dump: the warning is given, but it does not
	// explain n0.0's ack.
	earlier := ack(started(0), "n0.0", "restart-failed-eio").killed("n0.0", "KILL")
	up(earlier.raw("n0.1", "spawn"), "n0.1").stopExit("n0.1").dumpFailed()
	// Review 826's P6: the client started (an open dump-undecided), no DONE,
	// the server was killed. P6 stopped: the server's last incarnation
	// fail-stopped instead, so the unread warning is given too.
	p6 := &tb{}
	ack(up(p6.say("n0.0", errtext), "n0.0"), cl, "dump-undecided").killed("n0.0", "KILL")
	p6stopped := started(0).stopExit("n0.0")
	for _, c := range []struct {
		name    string
		tr      []byte
		classes []string // r.Classes(), in order
		warn    bool     // the unread fail-stop warning
	}{
		{"warning", started(0).stopExit("n0.0").dumpFailed().bytes(), nil, true},
		{"no warning", up(started(0).stopExit("n0.0").raw("n0.1", "spawn"), "n0.1").dumpFailed().bytes(), []string{"ack-without-effect", "harness-incomplete"}, false},
		{"vacuous, no client", noClient.bytes(), []string{"vacuous run"}, false},
		{"vacuous, server killed", noPuts.bytes(), []string{"vacuous run", "harness-incomplete"}, false}, // the kit: dump never ran, nothing acked: inconclusive
		{"P5 unbacked eio ack, killed", p5.bytes(), []string{"ack-without-effect", "vacuous run"}, false},
		{"P5c unbacked enospc ack, killed, restarted", p5c.bytes(), []string{"ack-without-effect", "vacuous run"}, false},
		{"vacuous, other errno", otherErrno.bytes(), []string{"ack-without-effect", "vacuous run"}, false},
		{"vacuous, torn", torn.bytes(), []string{"open-teardown-panic", "vacuous run"}, false},
		{"warning, earlier unbacked ack", earlier.bytes(), []string{"ack-without-effect"}, true},
		{"P6 open dump-undecided", p6.bytes(), []string{"ack-without-effect", "vacuous run"}, false},
		{"P6 stopped, open dump-undecided", p6stopped.bytes(), []string{"ack-without-effect", "vacuous run"}, true},
	} {
		r := check(t, c.tr)
		warn := slices.ContainsFunc(r.Warnings, func(w string) bool { return strings.Contains(w, stopWarn) })
		if !slices.Equal(r.Classes(), c.classes) || warn != c.warn {
			t.Errorf("%s: classes %q warn %v, want %q warn %v\n  %v %v", c.name, r.Classes(), warn, c.classes, c.warn, r.Violations, r.Warnings)
		}
		// The P6 cells' ack-without-effect is the open dump-undecided marker.
		if strings.HasPrefix(c.name, "P6") && !slices.ContainsFunc(r.Violations, func(v checker.Violation) bool {
			return strings.HasPrefix(v.Text(), `ack-without-effect: "dump-undecided"`)
		}) {
			t.Errorf("%s: want the dump-undecided ack-without-effect kept, got %v", c.name, r.Violations)
		}
	}
}

func TestLastEndingPermutations(t *testing.T) {
	runs, bad := 0, 0
	for _, seq := range endingCases(200) {
		for dumpAt := -1; dumpAt < len(seq); dumpAt++ {
			if dumpAt >= 0 && seq[dumpAt] == incTorn {
				continue // a torn incarnation never came up, so it never dumps
			}
			for o := range lineOrder(nLineOrders) {
				runs++
				r := check(t, endingRun(seq, dumpAt, o))
				if d := endingMismatch(r, endingModel(seq, dumpAt), dumpAt >= 0); d != "" {
					if bad++; bad <= 20 {
						var names []string
						for _, e := range seq {
							names = append(names, incEndNames[e])
						}
						t.Errorf("%s, dump on inc %d, line order %03b: %s\n  %s %v %v", strings.Join(names, ","), dumpAt, o, d, r.Summary(), r.Violations, r.Warnings)
					}
				}
			}
		}
	}
	if bad > 0 {
		t.Errorf("%d of %d runs differ from the model", bad, runs)
	}
	// 7 + 6*7 + 36*7 = 301 enumerated sequences and 200 seeded ones, each in
	// every line order, so at least that many runs.
	if runs < (301+200)*nLineOrders {
		t.Fatalf("only %d runs", runs)
	}
}
