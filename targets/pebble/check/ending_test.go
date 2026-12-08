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
	"time"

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
		// X16 (review #1904 r3): the same restart under the nosync arm. The ready
		// line's bool is no part of serverUpLine, so "nosync true" reads as up too.
		{"no warning, nosync true", started(0).stopExit("n0.0").raw("n0.1", "spawn").say("n0.1", "SERVER up nosync true").dumpFailed().bytes(), []string{"ack-without-effect", "harness-incomplete"}, false},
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

// cutoffCheckCase is one synthetic trace case for dumpCutoff verdict tests.
type cutoffCheckCase struct {
	name      string   // subtest label
	tr        []byte   // synthetic trace bytes
	classes   []string // expected r.Classes() in order; nil = clean (OK)
	warn      string   // substring expected in the one unread warning; "" = no unread warning
	failStops int      // expected r.Stats.FailStops count
}

func runCutoffCases(t *testing.T, cases []cutoffCheckCase) {
	t.Helper()
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := check(t, c.tr)
			if !slices.Equal(r.Classes(), c.classes) {
				t.Errorf("classes %q, want %q\n  summary=%s violations=%v warnings=%q", r.Classes(), c.classes, r.Summary(), r.Violations, r.Warnings)
			}
			if r.Stats.FailStops != c.failStops {
				t.Errorf("failstops %d, want %d", r.Stats.FailStops, c.failStops)
			}
			var own []string
			for _, w := range r.Warnings {
				if strings.Contains(w, stopWarn) || strings.Contains(w, tornWarn) {
					own = append(own, w)
				}
			}
			if c.warn == "" && len(own) != 0 || c.warn != "" && (len(own) != 1 || !strings.Contains(own[0], c.warn)) {
				t.Errorf("unread warnings %q, want %q", own, c.warn)
			}
		})
	}
}

// Item 5: each server node's state at dumpCutoff (the earliest of "CLIENT dump
// FAILED", the HarnessScope "dump-failed" ack, and "CLIENT DONE"; matching
// checker/dumpfailed.go's strict at < dump.At) is built only from "SERVER up"
// lines at or before that instant and exit lines strictly before it. An exit
// at or after dumpCutoff leaves the server up through the dump window, so
// harness-incomplete and ack-without-effect ("dump-failed") must stand; a
// restart that has not printed "SERVER up" at or before dumpCutoff (still
// inside pebble.Open at the cutoff, spawned at or after it, or up only after
// it) does not undo an earlier fail-stop or teardown panic.
func TestFailStopAfterDumpFailed(t *testing.T) {
	// dumpAckFirst emits the dump-failed ack 1 ms before CLIENT dump FAILED,
	// with the ack at gap after n0.0's fail-stop exit (0 = tie, 1 ns = exit
	// strictly before the ack).
	dumpAckFirst := func(gap time.Duration) []byte {
		tr := started(0).stopExit("n0.0").after(gap)
		tr.ev(cl, "ack", "scope", "harness", "id", "dump-failed")
		tr.say(cl, "CLIENT dump FAILED puts 3 acked 3")
		tr.ev(cl, "effect", "scope", "harness", "id", "dump-undecided")
		tr.say(cl, "CLIENT DONE puts 3 acked 3 gets 0 flushes 0")
		return tr.raw(cl, "exit 0").bytes()
	}
	// doneOnly ends with CLIENT DONE and no dump-failed line, followed by a
	// server fail-stop after CLIENT DONE.
	doneOnly := func() []byte {
		tr := started(0)
		tr.ev(cl, "effect", "scope", "harness", "id", "dump-undecided")
		tr.say(cl, "CLIENT DONE puts 3 acked 3 gets 0 flushes 0").raw(cl, "exit 0")
		return tr.stopExit("n0.0").bytes()
	}
	// secondIncAfter: n0.0 fail-stopped before the dump, n0.1 came up and
	// stayed up through dump-failed, then n0.1 fail-stopped after it.
	secondIncAfter := func() []byte {
		tr := started(0).stopExit("n0.0")
		tr.raw("n0.1", "spawn").say("n0.1", "SERVER up nosync false")
		return tr.dumpFailed().stopExit("n0.1").bytes()
	}

	runCutoffCases(t, []cutoffCheckCase{
		{
			name:      "bug: fail-stop after dump-failed",
			tr:        started(0).dumpFailed().stopExit("n0.0").bytes(),
			classes:   []string{"ack-without-effect", "harness-incomplete"},
			failStops: 1,
		},
		{
			name:    "control: killed at stop after dump-failed",
			tr:      started(0).dumpFailed().raw("n0.0", "exit 137").bytes(),
			classes: []string{"ack-without-effect", "harness-incomplete"},
		},
		{
			name:      "control: fail-stop strictly before dump-failed",
			tr:        started(0).stopExit("n0.0").dumpFailed().bytes(),
			warn:      stopWarn,
			failStops: 1,
		},
		{
			name:      "boundary: fail-stop 1 ns before CLIENT dump FAILED",
			tr:        started(0).stopExit("n0.0").after(time.Nanosecond).dumpFailed().bytes(),
			warn:      stopWarn,
			failStops: 1,
		},
		{
			name:      "boundary: fail-stop tied with CLIENT dump FAILED",
			tr:        started(0).stopExit("n0.0").after(0).dumpFailed().bytes(),
			classes:   []string{"ack-without-effect", "harness-incomplete"},
			failStops: 1,
		},
		{
			name:      "boundary: fail-stop 1 ns before dump-failed ack before CLIENT dump FAILED",
			tr:        dumpAckFirst(time.Nanosecond),
			warn:      stopWarn,
			failStops: 1,
		},
		{
			name:      "boundary: fail-stop tied with dump-failed ack before CLIENT dump FAILED",
			tr:        dumpAckFirst(0),
			classes:   []string{"ack-without-effect", "harness-incomplete"},
			failStops: 1,
		},
		{
			name:      "boundary: fail-stop after CLIENT DONE with no dump-failed line",
			tr:        doneOnly(),
			classes:   []string{"ack-without-effect", "harness-incomplete"},
			failStops: 1,
		},
		{
			name:    "bug: open-teardown-panic after dump-failed",
			tr:      started(0).dumpFailed().tornExit("n0.0").bytes(),
			classes: []string{"ack-without-effect", "open-teardown-panic", "harness-incomplete"},
		},
		{
			name:    "boundary: open-teardown-panic tied with CLIENT dump FAILED",
			tr:      started(0).tornExit("n0.0").after(0).dumpFailed().bytes(),
			classes: []string{"ack-without-effect", "open-teardown-panic", "harness-incomplete"},
		},
		{
			name:    "control: open-teardown-panic strictly before dump-failed",
			tr:      started(0).tornExit("n0.0").dumpFailed().bytes(),
			classes: []string{"open-teardown-panic"},
			warn:    tornWarn,
		},
		{
			name:      "bug: second incarnation fail-stopped after dump-failed",
			tr:        secondIncAfter(),
			classes:   []string{"ack-without-effect", "harness-incomplete"},
			failStops: 2,
		},
		{
			name:      "control: fail-stop before dump-failed with late host line after",
			tr:        started(0).stopExit("n0.0").dumpFailed().raw("n0.0", crashLine).bytes(),
			warn:      stopWarn,
			failStops: 1,
		},
	})
}

// TestServerUpAtDumpCutoff pins that a restarted incarnation counts as up at
// dumpCutoff only once it prints "SERVER up nosync ..." at or before
// dumpCutoff (review #1904 r2 PROBE-C and PROBE-D plus the cutoff-1ns, tie,
// and missing boundaries). The tie is the kit's (checker/dumpfailed.go
// serverNotDown, SPEC.md item 21): a ready line at the cutoff's own instant
// is up and an exit at it is not, so a tie fails closed (#1920). With no
// cutoff line at all (dumpCutoff unbounded) every SERVER up line and every
// exit line counts, and the two unbounded rows pin each half of that (#1940
// r1).
func TestServerUpAtDumpCutoff(t *testing.T) {
	const errtext = `SERVER errtext eio="input/output error" enospc="no space left on device"`
	// probeC (review #1904 r2 PROBE-C): n0.0 fail-stopped before the dump,
	// n0.1 spawned before the cutoff and was still inside pebble.Open when
	// dump-failed landed (no SERVER up), then n0.1 fail-stopped after it.
	probeC := func() []byte {
		tr := started(0).stopExit("n0.0")
		tr.raw("n0.1", "spawn").say("n0.1", errtext).say("n0.1", "SERVER open begin")
		return tr.dumpFailed().stopExit("n0.1").bytes()
	}
	// probeD (review #1904 r2 PROBE-D): n0.0 fail-stopped before the dump,
	// n0.1 spawned before the cutoff, then printed SERVER up after dump-failed
	// and stayed up.
	probeD := func() []byte {
		tr := started(0).stopExit("n0.0")
		tr.raw("n0.1", "spawn").say("n0.1", errtext).say("n0.1", "SERVER open begin")
		return tr.dumpFailed().say("n0.1", "SERVER open done").say("n0.1", "SERVER up nosync false").bytes()
	}
	// upNearCutoff: n0.0 fail-stopped before the dump, n0.1 spawned before the
	// cutoff and printed SERVER up d off the virtual ns of CLIENT dump FAILED
	// (d < 0: before it, d == 0: tied with it, d > 0: after it).
	upNearCutoff := func(d time.Duration) []byte {
		tr := started(0).stopExit("n0.0")
		tr.raw("n0.1", "spawn").say("n0.1", errtext).say("n0.1", "SERVER open begin")
		if d < 0 {
			tr.say("n0.1", "SERVER up nosync false").after(-d)
			tr.say(cl, "CLIENT dump FAILED puts 3 acked 3")
		} else {
			tr.say(cl, "CLIENT dump FAILED puts 3 acked 3")
			tr.after(d).say("n0.1", "SERVER up nosync false")
		}
		tr.ev(cl, "ack", "scope", "harness", "id", "dump-failed")
		tr.ev(cl, "effect", "scope", "harness", "id", "dump-undecided")
		tr.say(cl, "CLIENT DONE puts 3 acked 3 gets 0 flushes 0")
		return tr.raw(cl, "exit 0").bytes()
	}
	// upMissing: n0.0 fail-stopped before the dump, n0.1 spawned and entered
	// pebble.Open before the cutoff, and never printed SERVER up.
	upMissing := func() []byte {
		tr := started(0).stopExit("n0.0")
		tr.raw("n0.1", "spawn").say("n0.1", errtext).say("n0.1", "SERVER open begin")
		return tr.dumpFailed().bytes()
	}

	runCutoffCases(t, []cutoffCheckCase{
		{
			name:      "bug: PROBE-C restart still in pebble.Open at dump-failed, fail-stops after",
			tr:        probeC(),
			warn:      stopWarn,
			failStops: 2,
		},
		{
			name:      "PROBE-D: restart spawns before dump-failed, SERVER up after, stays up",
			tr:        probeD(),
			warn:      stopWarn,
			failStops: 1,
		},
		{
			name:      "boundary: SERVER up 1 ns before CLIENT dump FAILED",
			tr:        started(0).stopExit("n0.0").raw("n0.1", "spawn").say("n0.1", "SERVER up nosync false").after(time.Nanosecond).dumpFailed().bytes(),
			classes:   []string{"ack-without-effect", "harness-incomplete"},
			failStops: 1,
		},
		// X16 (review #1904 r3): the same boundary under the nosync arm.
		// serverUpLine stops at "nosync ": the bool is no part of the ready
		// line, so "nosync true" reads the restart as up too.
		{
			name:      "nosync true: SERVER up 1 ns before CLIENT dump FAILED",
			tr:        started(0).stopExit("n0.0").raw("n0.1", "spawn").say("n0.1", "SERVER up nosync true").after(time.Nanosecond).dumpFailed().bytes(),
			classes:   []string{"ack-without-effect", "harness-incomplete"},
			failStops: 1,
		},
		// The tie is the kit's, fail closed (#1920): a SERVER up line at CLIENT
		// dump FAILED's own ns makes the restart up at the cutoff, so no unread
		// warning is given and dump-failed stands as ack-without-effect next to
		// harness-incomplete. One ns either side of that is unchanged.
		{
			name:      "tie: SERVER up at CLIENT dump FAILED's own ns counts as up",
			tr:        upNearCutoff(0),
			classes:   []string{"ack-without-effect", "harness-incomplete"},
			failStops: 1,
		},
		{
			name:      "boundary: SERVER up 1 ns before CLIENT dump FAILED's own ns",
			tr:        upNearCutoff(-time.Nanosecond),
			classes:   []string{"ack-without-effect", "harness-incomplete"},
			failStops: 1,
		},
		{
			name:      "boundary: SERVER up 1 ns after CLIENT dump FAILED's own ns",
			tr:        upNearCutoff(time.Nanosecond),
			warn:      stopWarn,
			failStops: 1,
		},
		{
			name:      "boundary: SERVER up missing (restart stuck in Open before dump-failed)",
			tr:        upMissing(),
			warn:      stopWarn,
			failStops: 1,
		},
		// Review #1940 r1: the same two predicates with no cutoff line at all
		// (no CLIENT dump FAILED, no dump-failed ack and no CLIENT DONE: the
		// client was cut off before any of them). Unbounded, both take every
		// line: a restart's SERVER up still makes the node up at the stop, so
		// no unread warning is given and the missing dump is
		// harness-incomplete; without that line n0.0's exit still counts
		// while the restart sits in pebble.Open, so the warning stands. The
		// two traces differ in n0.1's one line.
		{
			name:      "unbounded: restart SERVER up with no cutoff line counts as up",
			tr:        started(0).stopExit("n0.0").raw("n0.1", "spawn").say("n0.1", "SERVER up nosync false").bytes(),
			classes:   []string{"ack-without-effect", "vacuous run", "harness-incomplete"},
			failStops: 1,
		},
		{
			name:      "unbounded: fail-stop with no cutoff line counts (restart still in Open)",
			tr:        started(0).stopExit("n0.0").raw("n0.1", "spawn").say("n0.1", "SERVER open begin").bytes(),
			classes:   []string{"ack-without-effect", "vacuous run"},
			warn:      stopWarn,
			failStops: 1,
		},
	})
}

// cutoffPos places a server event relative to dumpCutoff.
type cutoffPos int

const (
	posNone   cutoffPos = iota // event does not occur
	posBefore                  // strictly before dumpCutoff
	posAt                      // at dumpCutoff's exact virtual ns
	posAfter                   // strictly after dumpCutoff
)

var cutoffPosNames = [...]string{posNone: "none", posBefore: "before", posAt: "at", posAfter: "after"}

// cutoffCase describes one two-incarnation trace around dumpCutoff.
type cutoffCase struct {
	exit0Kind incEnd    // how n0.0 ends (incFailStop, incTorn, or incKill)
	exit0Pos  cutoffPos // when n0.0 exits relative to dumpCutoff
	spawn1Pos cutoffPos // when n0.1 spawns; posNone = no restart
	up1Pos    cutoffPos // when n0.1 prints SERVER up; posNone = never reaches SERVER up (dies or stays in Open)
	end1      incEnd    // how n0.1 ends (incUp, incFailStop, or incTorn); unused when spawn1Pos == posNone
	exit1Pos  cutoffPos // when n0.1 exits; posNone when spawn1Pos == posNone or end1 == incUp
}

// cutoffTrace builds a trace matching c with CLIENT dump FAILED as dumpCutoff.
func cutoffTrace(c cutoffCase) []byte {
	const errtext = `SERVER errtext eio="input/output error" enospc="no space left on device"`
	tr := started(0)
	emitExit := func(who string, k incEnd) {
		switch k {
		case incFailStop:
			tr.stopExit(who)
		case incTorn:
			tr.tornExit(who)
		case incKill:
			tr.killed(who, "KILL")
		}
	}
	prepAtExit := func(who string, k incEnd) {
		switch k {
		case incFailStop:
			tr.stopLines(who)
		case incTorn:
			tr.tornLines(who)
		}
	}
	finishAtExit := func(who string, k incEnd) {
		switch k {
		case incFailStop:
			tr.after(0).raw(who, "exit 1")
		case incTorn:
			tr.after(0).raw(who, "exit 2")
		case incKill:
			tr.after(0).killed(who, "KILL")
		}
	}

	// Events strictly before dumpCutoff.
	if c.exit0Pos == posBefore {
		emitExit("n0.0", c.exit0Kind)
	} else if c.exit0Pos == posAt {
		prepAtExit("n0.0", c.exit0Kind)
	}
	if c.spawn1Pos == posBefore {
		tr.raw("n0.1", "spawn").say("n0.1", errtext)
		if c.up1Pos == posBefore {
			tr.say("n0.1", "SERVER up nosync false")
		}
		if c.exit1Pos == posBefore {
			emitExit("n0.1", c.end1)
		} else if c.exit1Pos == posAt {
			prepAtExit("n0.1", c.end1)
		}
	}

	// dumpCutoff: CLIENT dump FAILED, plus any events tied at that exact ns.
	tr.say(cl, "CLIENT dump FAILED puts 3 acked 3")
	if c.exit0Pos == posAt {
		finishAtExit("n0.0", c.exit0Kind)
	}
	if c.spawn1Pos == posAt {
		tr.after(0).raw("n0.1", "spawn")
	}
	if c.up1Pos == posAt {
		tr.after(0).say("n0.1", "SERVER up nosync false")
	}
	if c.exit1Pos == posAt {
		finishAtExit("n0.1", c.end1)
	}

	// Remaining dumpFailed lines (all strictly after dumpCutoff).
	tr.ev(cl, "ack", "scope", "harness", "id", "dump-failed")
	tr.ev(cl, "effect", "scope", "harness", "id", "dump-undecided")
	tr.say(cl, "CLIENT DONE puts 3 acked 3 gets 0 flushes 0")
	tr.raw(cl, "exit 0")

	// Events strictly after dumpCutoff.
	if c.exit0Pos == posAfter {
		emitExit("n0.0", c.exit0Kind)
	}
	if c.spawn1Pos == posAfter {
		tr.raw("n0.1", "spawn").say("n0.1", errtext)
	}
	if c.up1Pos == posAfter {
		tr.say("n0.1", "SERVER up nosync false")
	}
	if c.exit1Pos == posAfter {
		emitExit("n0.1", c.end1)
	}
	return tr.bytes()
}

// cutoffModel is the reference verdict for c: every fail-stop and torn exit
// in the trace is counted/flagged, while the unread warning vs
// harness-incomplete decision depends solely on the server's state at
// dumpCutoff: exits strictly before it count, a restarted incarnation counts
// as up once it prints SERVER up at or before it (the kit's tie, #1920: a
// ready line at the cutoff's own instant is up), and nothing at or after it
// does.
func cutoffModel(c cutoffCase) endingWant {
	var w endingWant
	tally := func(k incEnd) {
		switch k {
		case incFailStop:
			w.failStops++
		case incTorn:
			w.torn++
		}
	}
	tally(c.exit0Kind)
	if c.spawn1Pos != posNone {
		tally(c.end1)
	}
	stateAtCutoff := incUp
	if c.exit0Pos == posBefore {
		stateAtCutoff = c.exit0Kind
	}
	if c.up1Pos == posBefore || c.up1Pos == posAt {
		stateAtCutoff = incUp
	}
	if c.exit1Pos == posBefore {
		stateAtCutoff = c.end1
	}
	switch stateAtCutoff {
	case incTorn:
		w.warn = tornWarn
	case incFailStop:
		w.warn = stopWarn
	default:
		w.incomplete = true
	}
	return w
}

// TestServerStateAtCutoffPermutations checks serverExits against cutoffModel
// over every causal combination of {n0.0 exit kind: fail-stop/torn/kill} x
// {n0.0 exit: before/at/after cutoff} x {n0.1 spawn: none/before/at/after
// cutoff} x {n0.1 SERVER up: none/before/at/after cutoff} x {n0.1 ending:
// up/fail-stop/torn} x {n0.1 exit: before/at/after}. Covers PROBE-A (n0.0
// fail-stop before, n0.1 spawn after and fail-stop -> unread warning), PROBE-B
// (n0.0 fail-stop before, n0.1 spawn+up after and stays up -> unread warning),
// PROBE-C (n0.0 fail-stop before, n0.1 spawn before without SERVER up and
// fail-stop after -> unread warning), PROBE-D (n0.0 fail-stop before, n0.1
// spawn before, SERVER up after and stays up -> unread warning), and PROBE-E
// (n0.0 fail-stop before, n0.1 SERVER up before, fail-stop after ->
// harness-incomplete). A SERVER up at the cutoff's own ns is up, the kit's
// tie (#1920); an exit at that ns stays strict.
func TestServerStateAtCutoffPermutations(t *testing.T) {
	runs := 0
	for _, exit0Kind := range []incEnd{incFailStop, incTorn, incKill} {
		for _, exit0Pos := range []cutoffPos{posBefore, posAt, posAfter} {
			for _, spawn1Pos := range []cutoffPos{posNone, posBefore, posAt, posAfter} {
				if spawn1Pos != posNone && spawn1Pos < exit0Pos {
					continue
				}
				ends1 := []incEnd{incUp}
				if spawn1Pos != posNone {
					ends1 = []incEnd{incUp, incFailStop, incTorn}
				}
				for _, end1 := range ends1 {
					exit1Positions := []cutoffPos{posNone}
					if spawn1Pos != posNone && end1 != incUp {
						exit1Positions = nil
						for _, p := range []cutoffPos{posBefore, posAt, posAfter} {
							if p >= spawn1Pos && (spawn1Pos == posBefore || p == posAfter) {
								exit1Positions = append(exit1Positions, p)
							}
						}
					}
					for _, exit1Pos := range exit1Positions {
						up1Positions := []cutoffPos{posNone}
						if spawn1Pos != posNone && end1 != incTorn {
							for _, u := range []cutoffPos{posBefore, posAt, posAfter} {
								if u < spawn1Pos {
									continue
								}
								if exit1Pos != posNone && u > exit1Pos {
									continue
								}
								if exit1Pos == posAt && u == posAt {
									continue
								}
								up1Positions = append(up1Positions, u)
							}
						}
						for _, up1Pos := range up1Positions {
							c := cutoffCase{
								exit0Kind: exit0Kind,
								exit0Pos:  exit0Pos,
								spawn1Pos: spawn1Pos,
								up1Pos:    up1Pos,
								end1:      end1,
								exit1Pos:  exit1Pos,
							}
							runs++
							r := check(t, cutoffTrace(c))
							want := cutoffModel(c)
							d := endingMismatch(r, want, false)
							if want.incomplete && !hasClass(r, "ack-without-effect") {
								if d != "" {
									d += "; "
								}
								d += "harness-incomplete without ack-without-effect"
							}
							if d != "" {
								t.Errorf("exit0=%s@%s spawn1=%s up1=%s end1=%s@%s: %s\n  %s %v %v",
									incEndNames[exit0Kind], cutoffPosNames[exit0Pos],
									cutoffPosNames[spawn1Pos], cutoffPosNames[up1Pos],
									incEndNames[end1], cutoffPosNames[exit1Pos],
									d, r.Summary(), r.Violations, r.Warnings)
							}
						}
					}
				}
			}
		}
	}
	if runs != 141 {
		t.Fatalf("ran %d permutations, want 141", runs)
	}
}

// The kit's "store unreadable" line goes with the "dump-failed" violation it
// follows: explained exactly when that one is, whatever the unbacked set.
func TestHarnessAckExplainedStoreUnreadable(t *testing.T) {
	fail := `ack-without-effect: "dump-failed" (scope "harness") acknowledged by n1.0@19s but no effect was ever recorded`
	su := "store unreadable: n0.2 could not open its store at 7.001000000 (restart): open /data: x (no disk error injected on n0 before it)"
	for _, stopped := range []bool{false, true} {
		for _, unbacked := range []map[string]bool{nil, {"dump-failed": true, "restart-failed-eio": true}} {
			if a, b := harnessAckExplained(fail, unbacked, stopped), harnessAckExplained(su, unbacked, stopped); a != stopped || b != a {
				t.Errorf("stopped=%v unbacked=%v: dump-failed %v, store unreadable %v", stopped, unbacked, a, b)
			}
		}
	}
	if harnessAckExplained("store unreadable", nil, true) || harnessAckExplained("x store unreadable: y", nil, true) {
		t.Error("a text that is not a store unreadable line is explained")
	}
}
