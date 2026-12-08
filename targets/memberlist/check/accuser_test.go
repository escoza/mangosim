package check

import (
	"bytes"
	"fmt"
	"math/rand"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/checker"
)

// --- accuser-origin excuse (accuserExcuse) ---

// The knobs give a short maximum suspicion (3 x 2 x max(1, log10 3) x 1 s =
// 6 s), so the lower edge of the accuser-line window is positive. The
// decision at 30 s (no confirmation) ran its full 6 s, so the suspicion began
// at 24 s. Every "Suspect node2" line in [24 s - 6 s - 2 probe intervals,
// 24 s] = [16 s, 24 s] must be explained, and the probe a line reports began
// up to 1.5 s (interval + timeout) before it. With a peer confirmation the
// window is [16 s, 30 s]: the start is no longer pinned and the firing
// confirmation itself is at the decision. push_pull=1s keeps the settle
// window (29 s) inside the 60 s run for the row whose explaining fault ends
// at 29 s; the rule reads no push/pull knob, only Settle does.
const (
	accDecide  = 30 * time.Second
	accStart   = 24 * time.Second // accDecide - the maximum suspicion
	accLo      = 16 * time.Second // accStart - maximum suspicion - 2 intervals
	accSuspect = "| ML INFO Suspect node2 has failed, no acks received"
	accFirst   = 23 * time.Second // a line inside the window
	accProbe   = accFirst - 1500*time.Millisecond
)

var accCfg = strings.Replace(strings.Replace(cfgLine, "suspicion_mult=4 suspicion_max_mult=6", "suspicion_mult=3 suspicion_max_mult=2", 1), "push_pull=30s", "push_pull=1s", 1)

func accBase(conf string) *tb {
	b := newTB()
	for i := range b.lines {
		b.lines[i].text = strings.Replace(b.lines[i].text, cfgLine, accCfg, 1)
	}
	return b.host(accDecide, "n0.0", "| ML INFO Marking node2 as failed, suspect timeout reached ("+conf+" peer confirmations)")
}

func accSim(text string) tline { return tline{0, "sim   " + text} }

func accSus(at time.Duration, who, text string) tline { return tline{at, who + "  " + text} }

// accLine is "who suspects node2" at at.
func accLine(at time.Duration, who string) tline { return accSus(at, who, accSuspect) }

// accTune rewrites every CONFIG line of b to the accuser scenario's knobs for
// n servers with suspicion_mult and suspicion_max_mult: tbN's CONFIG for the
// same n is the replaced source, accCfg's other replacement (push_pull=1s)
// rides along, so an accTune(tbN(3), 3, 3, 2) trace carries exactly accCfg.
func accTune(b *tb, n, mult, maxMult int) *tb {
	from := strings.Replace(cfgLine, "n=3", fmt.Sprintf("n=%d", n), 1)
	to := strings.Replace(from, "suspicion_mult=4 suspicion_max_mult=6", fmt.Sprintf("suspicion_mult=%d suspicion_max_mult=%d", mult, maxMult), 1)
	to = strings.Replace(to, "push_pull=30s", "push_pull=1s", 1)
	for i := range b.lines {
		b.lines[i].text = strings.Replace(b.lines[i].text, from, to, 1)
	}
	return b
}

func accPause(n int, at, d time.Duration) tline {
	return accSim(fmt.Sprintf("plan pause n%d at %v for %v", n, at, d))
}

func accStep(n int, at time.Duration) tline {
	return accSim(fmt.Sprintf("plan clock-step n%d at %v mono+2s real+0s", n, at))
}

func accCut(side int, from, to time.Duration) tline {
	return accSim(fmt.Sprintf("plan partition [%d] %v..%v", side, from, to))
}

// accKill is n1 killed at kill and respawned as n1.1 at restart.
func accKill(kill, restart time.Duration) []tline {
	return []tline{
		accSim(fmt.Sprintf("plan kill n1 at %v restart %v", kill, restart)),
		{kill, "n1.0  exit 137"}, {restart, "n1.1  spawn"}, {restart, "n1.1  | " + accCfg},
		{59 * time.Second, "n1.1  | MEMBERS node0,node1,node2"},
	}
}

func accJoin(ls ...[]tline) []tline {
	var out []tline
	for _, l := range ls {
		out = append(out, l...)
	}
	return out
}

// TestAccuserExcuse: one table. Each case is built in every order its lines
// can come in the builder; the builder sorts by time (stable), so the orders
// that change the trace are those of the plan lines (all at 0 s) and of lines
// at the same instant. Each case states its verdict once; it must not depend
// on the order.
func TestAccuserExcuse(t *testing.T) {
	sus := accLine
	for _, c := range []struct {
		name    string
		conf    string
		lines   []tline
		excused bool
	}{
		// the accuser's side faulted before its probe: excused
		{"pause covering the probe", "0", []tline{sus(accFirst, "n1.0"), accPause(1, accFirst-2*time.Second, time.Second)}, true},
		{"pause ending at the probe start", "0", []tline{sus(accFirst, "n1.0"), accPause(1, accProbe-time.Second, time.Second)}, true},
		{"pause ending 1ns before the probe start", "0", []tline{sus(accFirst, "n1.0"), accPause(1, accProbe-time.Second-1, time.Second)}, false},
		{"pause starting at the suspect line", "0", []tline{sus(accFirst, "n1.0"), accPause(1, accFirst, time.Second)}, true},
		{"pause starting 1ns after the suspect line", "0", []tline{sus(accFirst, "n1.0"), accPause(1, accFirst+1, time.Second)}, false},
		{"clock step in the probe", "0", []tline{sus(accFirst, "n1.0"), accStep(1, accFirst-time.Second)}, true},
		{"clock step at the probe start", "0", []tline{sus(accFirst, "n1.0"), accStep(1, accProbe)}, true},
		{"clock step 1ns before the probe start", "0", []tline{sus(accFirst, "n1.0"), accStep(1, accProbe-1)}, false},
		{"cut of the accuser from the dead node", "0", []tline{sus(accFirst, "n1.0"), accCut(1, accFirst-2*time.Second, accFirst-time.Second)}, true},
		{"cut ending at the probe start", "0", []tline{sus(accFirst, "n1.0"), accCut(1, accFirst-3*time.Second, accProbe)}, true},
		{"cut ending 1ns before the probe start", "0", []tline{sus(accFirst, "n1.0"), accCut(1, accFirst-3*time.Second, accProbe-1)}, false},
		{"cut starting at the suspect line", "0", []tline{sus(accFirst, "n1.0"), accCut(1, accFirst, accFirst+2*time.Second)}, true},
		{"cut starting 1ns after the suspect line", "0", []tline{sus(accFirst, "n1.0"), accCut(1, accFirst+1, accFirst+2*time.Second)}, false},
		// Item 4a: a prior kill of the accuser node never explains a failed
		// probe by the restarted incarnation (awareness.go:36, state.go:311,
		// net.go:565-596: fresh sockets and awareness 0).
		{"accuser killed through the probe", "0", accJoin(
			[]tline{sus(accFirst, "n1.1")}, accKill(accFirst-3*time.Second, accFirst-time.Second)), false},
		{"accuser respawned at the probe start", "0", accJoin(
			[]tline{sus(accFirst, "n1.1")}, accKill(accFirst-3*time.Second, accProbe)), false},
		{"accuser respawned 1ns before the probe start", "0", accJoin(
			[]tline{sus(accFirst, "n1.1")}, accKill(accFirst-3*time.Second, accProbe-1)), false},
		{"accuser restarted long before the probe", "0", accJoin(
			[]tline{sus(accFirst, "n1.1")}, accKill(accFirst-10*time.Second, accFirst-9*time.Second)), false},
		{"accuser restarted long before the probe, line labelled with the old incarnation", "0", accJoin(
			[]tline{sus(accFirst, "n1.0")}, accKill(accFirst-10*time.Second, accFirst-9*time.Second)), false},
		{"accuser killed through the probe, line labelled with the old incarnation", "0", accJoin(
			[]tline{sus(accFirst, "n1.0")}, accKill(accFirst-3*time.Second, accFirst-time.Second)), false},

		// the window of accusing lines, [accLo, accStart]
		{"line at the window start", "0", []tline{sus(accLo, "n1.0"), accPause(1, accLo-4*time.Second, 5*time.Second)}, true},
		{"line 1ns before the window", "0", []tline{sus(accLo-1, "n1.0"), accPause(1, accLo-4*time.Second, 5*time.Second)}, false},
		{"line at the suspicion start", "0", []tline{sus(accStart, "n1.0"), accPause(1, accStart-4*time.Second, 5*time.Second)}, true},
		{"line 1ns after the suspicion start", "0", []tline{sus(accStart+1, "n1.0"), accPause(1, accStart-4*time.Second, 5*time.Second)}, false},

		// every accusing line in the window must be explained, whatever its place
		{"two accusers, both faulted", "0", []tline{sus(accLo, "n1.0"), sus(accFirst, "n0.0"), accPause(1, accLo-time.Second, 2*time.Second), accPause(0, accFirst-time.Second, 2*time.Second)}, true},
		{"the same accuser twice, both faulted", "0", []tline{sus(accLo, "n1.0"), sus(accFirst, "n1.0"), accPause(1, accLo-time.Second, 2*time.Second), accPause(1, accFirst-time.Second, 2*time.Second)}, true},
		{"earliest accuser faulted, later one not", "0", []tline{sus(accFirst-time.Second, "n1.0"), sus(accFirst, "n0.0"), accPause(1, accFirst-3*time.Second, 2*time.Second)}, false},
		{"earliest accuser not faulted, later one is", "0", []tline{sus(accFirst-time.Second, "n0.0"), sus(accFirst, "n1.0"), accPause(1, accFirst-2*time.Second, 2*time.Second)}, false},
		{"tied accusers, one faulted", "0", []tline{sus(accFirst, "n0.0"), sus(accFirst, "n1.0"), accPause(1, accFirst-time.Second, time.Second)}, false},
		{"tied accusers, both faulted", "0", []tline{sus(accFirst, "n0.0"), sus(accFirst, "n1.0"), accPause(1, accFirst-time.Second, time.Second), accPause(0, accFirst-time.Second, time.Second)}, true},
		{"tied accusers, none faulted", "0", []tline{sus(accFirst, "n0.0"), sus(accFirst, "n1.0")}, false},
		// the reviewer's P1: n1 paused and accuses, node2 refutes, n1 accuses again with no fault
		{"re-raise by the same accuser", "0", []tline{sus(accLo, "n1.0"), accPause(1, accLo-2*time.Second, time.Second), sus(accFirst, "n1.0")}, false},
		// P2: another accuser, a little later, and tied with the faulted one
		{"healthy accuser a little after the faulted one", "0", []tline{sus(accFirst, "n1.0"), accPause(1, accFirst-2*time.Second, time.Second), sus(accFirst+80*time.Millisecond, "n0.0")}, false},
		{"healthy accuser tied with the faulted one", "0", []tline{sus(accFirst, "n1.0"), accPause(1, accFirst-2*time.Second, time.Second), sus(accFirst, "n0.0")}, false},
		// P3: a healthy accuser just before the 2-interval span, where gossip or a push/pull may still carry it
		{"healthy accuser before the 2-interval span", "0", []tline{sus(accFirst, "n1.0"), accPause(1, accFirst-2*time.Second, time.Second), sus(accStart-2*time.Second-105*time.Millisecond, "n0.0")}, false},
		{"healthy accuser at the window start", "0", []tline{sus(accFirst, "n1.0"), accPause(1, accFirst-2*time.Second, time.Second), sus(accLo, "n0.0")}, false},
		{"healthy accuser 1ns before the window", "0", []tline{sus(accFirst, "n1.0"), accPause(1, accFirst-2*time.Second, time.Second), sus(accLo-1, "n0.0")}, true},
		{"healthy accuser after the suspicion start", "0", []tline{sus(accFirst, "n1.0"), accPause(1, accFirst-2*time.Second, time.Second), sus(accStart+1, "n0.0")}, true},
		// B2: a cut of the decider alone, ending in the 0.5 s between the
		// probe window of a line at 22 s and the older rule's window
		{"cut of the decider alone ending in the probe window's extra half second", "0", []tline{sus(accStart-2*time.Second, "n1.0"), accCut(0, accStart-5*time.Second, accStart-3*time.Second-200*time.Millisecond)}, false},

		// what must stay a violation
		{"no accuser line, accuser side faulted", "0", []tline{accPause(1, accFirst-2*time.Second, time.Second)}, false},
		{"no accuser line, no fault", "0", nil, false},
		{"fault of the accuser far before the window", "0", []tline{sus(accFirst, "n1.0"), accPause(1, accFirst-10*time.Second, time.Second)}, false},
		{"fault of the accuser after the line", "0", []tline{sus(accFirst, "n1.0"), accPause(1, accFirst+2*time.Second, time.Second)}, false},
		{"fault on an unrelated node", "0", []tline{sus(accFirst, "n1.0"), accPause(3, accFirst-2*time.Second, time.Second)}, false},
		{"accuser line from a non-server", "0", []tline{sus(accFirst, "n3.0"), accPause(3, accFirst-2*time.Second, time.Second)}, false},
		{"accuser line about another node", "0", []tline{accSus(accFirst, "n1.0", "| ML INFO Suspect node0 has failed, no acks received"), accPause(1, accFirst-2*time.Second, time.Second)}, false},

		// a confirmed death (c >= 1): the window widens to the decision
		// ([accLo, accDecide]), every line in it must be explained, and at
		// least one must sit at or before accDecide - confirmTimeout (27 s
		// here, suspicion.go:89-95) to explain how the suspicion began.
		{"a peer confirmation", "1", []tline{sus(accFirst, "n1.0"), accPause(1, accFirst-2*time.Second, time.Second)}, true},
		{"two peer confirmations", "2", []tline{sus(accFirst, "n1.0"), accCut(1, accFirst-2*time.Second, accFirst-time.Second)}, true},
		{"confirmed, accuser at the decision only (no initiator)", "1", []tline{sus(accDecide, "n1.0"), accPause(1, accDecide-2*time.Second, time.Second)}, false},
		{"confirmed, initiator plus faulted confirmer at the decision", "1", []tline{sus(accFirst, "n1.0"), accPause(1, accFirst-2*time.Second, time.Second), sus(accDecide, "n0.0"), accPause(0, accDecide-2*time.Second, time.Second)}, true},
		{"confirmed, initiator plus healthy confirmer at the decision", "1", []tline{sus(accFirst, "n1.0"), accPause(1, accFirst-2*time.Second, time.Second), sus(accDecide, "n0.0")}, false},
		{"confirmed, accuser after the decision", "1", []tline{sus(accFirst, "n1.0"), accPause(1, accFirst-2*time.Second, time.Second), sus(accDecide+1, "n0.0")}, true},
		{"confirmed, second accuser unexplained", "1", []tline{sus(accFirst, "n1.0"), accPause(1, accFirst-2*time.Second, time.Second), sus(accStart+time.Second, "n0.0")}, false},
		{"confirmed, healthy accuser only", "1", []tline{sus(accFirst, "n0.0")}, false},
		{"confirmed, accuser at the lower edge", "1", []tline{sus(accLo, "n1.0"), accPause(1, accLo-2*time.Second, time.Second)}, true},
		{"confirmed, accuser before the lower edge", "1", []tline{sus(accLo-1, "n1.0"), accPause(1, accLo-2*time.Second-1, time.Second)}, false},
	} {
		orders := orderings(len(c.lines))
		for _, o := range orders {
			name := fmt.Sprintf("%s/%v", c.name, o)
			t.Run(name, func(t *testing.T) {
				b := accBase(c.conf)
				for _, i := range o {
					b.lines = append(b.lines, c.lines[i])
				}
				r := check(t, b)
				if c.excused {
					wantClean(t, r)
					if r.Stats.Excused != 1 || r.Stats.Failed != 1 {
						t.Fatalf("excused %d failed %d, want 1 and 1: %s", r.Stats.Excused, r.Stats.Failed, r.Summary())
					}
					return
				}
				wantClass(t, r, "false-death")
				if r.Stats.Excused != 0 {
					t.Fatalf("excused %d, want 0: %s", r.Stats.Excused, r.Summary())
				}
			})
		}
	}
}

// TestAccuserExcuseMonotone is the property behind the "every accusing line"
// rule: adding a healthy accusing line (n0, never faulted) to an excused
// death turns it into a reported one when the line is in the window
// [accLo, accStart], and changes nothing outside it. The positions are the
// window's edges, the instants of the existing lines (ties), and 200 random
// instants over the whole run.
func TestAccuserExcuseMonotone(t *testing.T) {
	sus := accLine
	bases := map[string][]tline{
		"pause":      {sus(accFirst, "n1.0"), accPause(1, accFirst-2*time.Second, time.Second)},
		"clock step": {sus(accFirst, "n1.0"), accStep(1, accFirst-time.Second)},
		"cut":        {sus(accFirst, "n1.0"), accCut(1, accFirst-2*time.Second, accFirst-time.Second)},
		"two lines":  {sus(accLo, "n1.0"), sus(accFirst, "n1.0"), accPause(1, accLo-time.Second, 2*time.Second), accPause(1, accFirst-time.Second, 2*time.Second)},
	}
	pos := []time.Duration{0, accLo - time.Second, accLo - 1, accLo, accLo + 1, accFirst - 1, accFirst, accFirst + 1,
		accStart - 1, accStart, accStart + 1, accDecide - 1, accDecide, accDecide + time.Second}
	rng := rand.New(rand.NewSource(7))
	for len(pos) < 220 {
		pos = append(pos, time.Duration(rng.Int63n(int64(accDecide+5*time.Second))))
	}
	for name, base := range bases {
		b := accBase("0")
		b.lines = append(b.lines, base...)
		if r := check(t, b); !r.OK() || r.Stats.Excused != 1 {
			t.Fatalf("%s: control without the healthy line is not excused: %s %v", name, r.Summary(), r.Violations)
		}
		for _, p := range pos {
			b := accBase("0")
			b.lines = append(b.lines, base...)
			b.lines = append(b.lines, sus(p, "n0.0"))
			r := check(t, b)
			in := accLo <= p && p <= accStart
			switch {
			case in && (r.Stats.Excused != 0 || !strings.Contains(strings.Join(checker.Texts(r.Violations), ";"), "false-death")):
				t.Errorf("%s: healthy accuser line at %v (in the window) left the death excused: %s", name, p, r.Summary())
			case !in && (!r.OK() || r.Stats.Excused != 1):
				t.Errorf("%s: healthy accuser line at %v (outside the window) changed the verdict: %s %v", name, p, r.Summary(), r.Violations)
			}
		}
	}
}

// A CONFIG that lacks a knob the rule needs excuses nothing (fail closed): the
// death is reported, the run is not judged by a guess.
func TestAccuserExcuseNeedsConfig(t *testing.T) {
	for _, knob := range []string{"probe_timeout=500ms ", "suspicion_max_mult=2 ", "suspicion_mult=3 "} {
		b := accBase("0")
		if !strings.Contains(accCfg, knob) {
			t.Fatalf("CONFIG has no %q", knob)
		}
		b.lines = append(b.lines, accLine(accFirst, "n1.0"), accPause(1, accFirst-2*time.Second, time.Second))
		for i := range b.lines {
			b.lines[i].text = strings.Replace(b.lines[i].text, knob, "", 1)
		}
		r := check(t, b)
		if r.OK() && !r.Inconclusive() {
			t.Fatalf("without %q: want a violation or an inconclusive run, got ok: %s", knob, r.Summary())
		}
		if r.Stats.Excused != 0 {
			t.Fatalf("without %q: excused %d: %s", knob, r.Stats.Excused, r.Summary())
		}
	}
}

// With SuspicionMult 2 memberlist expects no confirmations (k < 1) and starts
// the timer at the minimum, not the maximum, so the start the rule computes
// would be wrong: nothing is excused, confirmed or not, even with the faulted
// accuser line where the wrong start would put it. Here the maximum is
// 2 x 3 = 6 s again, the minimum 2 s, and the decision at 30 s is the minimum
// timer of a suspicion that began at 28 s.
func TestAccuserExcuseExpectsConfirmations(t *testing.T) {
	for _, conf := range []string{"0", "1"} {
		b := accBase(conf)
		b.lines = append(b.lines, accLine(accFirst, "n1.0"), accPause(1, accFirst-2*time.Second, time.Second))
		for i := range b.lines {
			b.lines[i].text = strings.Replace(b.lines[i].text, "suspicion_mult=3 suspicion_max_mult=2", "suspicion_mult=2 suspicion_max_mult=3", 1)
		}
		r := check(t, b)
		wantClass(t, r, "false-death")
		if r.Stats.Excused != 0 {
			t.Fatalf("conf %s: excused %d: %s", conf, r.Stats.Excused, r.Summary())
		}
	}
}

// TestAccuserExcuseKClamp: memberlist expects no confirmations not only when
// SuspicionMult-2 < 1 (the test above) but also when it clamps k to 0
// because the cluster is too small (the state.go quote in accuserExcuse), and
// the excuse refuses both the same way. suspicion_mult=6 with
// suspicion_max_mult=1 keeps the maximum suspicion at 6 s (6 x 1 x 1 x 1 s),
// so with n=3 (n-2 = 1 < k = 4) the very trace the accCfg knobs excuse
// reports the same violation, byte for byte, as its unexcused neighbour (the
// pause ending 1 ns before the probe began). accCfg itself sits at the
// clamp's edge (k = 1 = n-2) and stays excused, and a CONFIG with no n= is
// refused (fail closed). The boundary table walks n-2 across k = mult-2 on
// both sides (n-2 == k-1, k, k+1, each row stating its n, k and verdict), so
// an off-by-one on either side of the guard (n-2 < mult-2) flips a row's
// verdict, and so does any later <= or -1 drift.
func TestAccuserExcuseKClamp(t *testing.T) {
	faulted := []tline{accLine(accFirst, "n1.0"), accPause(1, accFirst-2*time.Second, time.Second)}
	clamped := strings.Replace(accCfg, "suspicion_mult=3 suspicion_max_mult=2", "suspicion_mult=6 suspicion_max_mult=1", 1)
	retune := func(b *tb, from, to string) *tb {
		for i := range b.lines {
			b.lines[i].text = strings.Replace(b.lines[i].text, from, to, 1)
		}
		return b
	}
	t.Run("k clamped to 0 reports the unexcused violation verbatim", func(t *testing.T) {
		b := accBase("0")
		b.lines = append(b.lines, faulted...)
		r := check(t, retune(b, accCfg, clamped))
		wantClass(t, r, "false-death")
		if r.Stats.Excused != 0 {
			t.Fatalf("excused %d, want 0: %s", r.Stats.Excused, r.Summary())
		}
		// the same lines with the pause 1 ns short of the probe: unexcused
		// today (row "pause ending 1ns before the probe start")
		c := accBase("0")
		c.lines = append(c.lines, accLine(accFirst, "n1.0"), accPause(1, accProbe-time.Second-1, time.Second))
		want := check(t, c)
		if got, w := strings.Join(checker.Texts(r.Violations), "\n"), strings.Join(checker.Texts(want.Violations), "\n"); got != w {
			t.Fatalf("clamped run reports:\n%s\nwant the unexcused run's violation:\n%s", got, w)
		}
	})
	t.Run("k at the edge, n-2 == k: still excused", func(t *testing.T) {
		b := accBase("0") // accCfg: n=3, suspicion_mult=3, k = 1 = n-2
		b.lines = append(b.lines, faulted...)
		r := check(t, b)
		wantClean(t, r)
		if r.Stats.Excused != 1 || r.Stats.Failed != 1 {
			t.Fatalf("excused %d failed %d, want 1 and 1: %s", r.Stats.Excused, r.Stats.Failed, r.Summary())
		}
	})
	t.Run("boundary n-2 vs k, both sides", func(t *testing.T) {
		rows := []struct {
			name             string
			n, mult, maxMult int
			excused          bool
		}{
			// k = mult-2; memberlist clamps k to 0 when n-2 < k. The rows
			// walk n-2 across that edge on both sides, each with the
			// product mult x maxMult x max(1, log10 n) at 6 s (a clamped
			// row refuses before any window is computed, its knobs only
			// keep the trace otherwise identical), so the same faulted
			// trace flips verdict across the edge. The middle row is the
			// accCfg trace itself (n=3, mult=3, k=1 = n-2).
			{"n=3 mult=4: n-2=1 = k-1, the last clamped n: refused", 3, 4, 1, false},
			{"n=3 mult=3: n-2=1 = k, the clamp's edge: excused", 3, 3, 2, true},
			{"n=4 mult=3: n-2=2 = k+1, the first n past the clamp: excused", 4, 3, 2, true},
		}
		for _, row := range rows {
			row := row
			t.Run(row.name, func(t *testing.T) {
				b := accTune(tbN(row.n), row.n, row.mult, row.maxMult)
				b.host(accDecide, "n0.0", "| ML INFO Marking node2 as failed, suspect timeout reached (0 peer confirmations)")
				b.lines = append(b.lines, faulted...)
				r := Check(b.bytes(), Config{Servers: row.n})
				if row.excused {
					wantClean(t, r)
					if r.Stats.Excused != 1 || r.Stats.Failed != 1 {
						t.Fatalf("excused %d failed %d, want 1 and 1: %s", r.Stats.Excused, r.Stats.Failed, r.Summary())
					}
					return
				}
				wantClass(t, r, "false-death")
				if r.Stats.Excused != 0 {
					t.Fatalf("excused %d, want 0: %s", r.Stats.Excused, r.Summary())
				}
			})
		}
	})
	t.Run("no n= in CONFIG: refused", func(t *testing.T) {
		b := accBase("0")
		b.lines = append(b.lines, faulted...)
		r := check(t, retune(b, "n=3 ", ""))
		wantClass(t, r, "false-death")
		if r.Stats.Excused != 0 {
			t.Fatalf("excused %d, want 0: %s", r.Stats.Excused, r.Summary())
		}
	})
}

// The excuse message names the confirmation count, so a triage reading it can
// tell a confirmed excuse (a relayed suspicion) from an unconfirmed one. The
// Report lists only the counters, so this pins the string at its source.
func TestAccuserExcuseMessage(t *testing.T) {
	b := accBase("1")
	b.lines = append(b.lines, accLine(accFirst, "n1.0"), accPause(1, accFirst-2*time.Second, time.Second))
	tr := parse(b.bytes(), 3)
	if len(tr.failed) != 1 {
		t.Fatalf("decisions: %d, want 1", len(tr.failed))
	}
	msg := tr.accuserExcuse(tr.failed[0])
	if msg == "" {
		t.Fatal("a confirmed death whose only accuser line is explained was not excused")
	}
	for _, want := range []string{"all 1 accuser lines about node2", "; 1 peer confirmations"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("message %q has no %q", msg, want)
		}
	}
}

// Seeds 8504 and 9747 (testdata, trimmed to the lines the checker reads):
// a node marked a live node failed with no confirmation, because the
// accuser's own probe failed under a fault on the accuser's side and the
// refutation then missed the decider. Seed 8504: n4 suspected node2 at 7.0 s
// while a partition cut {2,0} from n4 (5.24..7.22 s), n0 marked node2 at
// 31.41 s. Seed 9747: n4 suspected node0 at 3.47 s, paused 2.05..3.47 s, n1
// marked node0 at 27.61 s.
func TestRealAccuser(t *testing.T) {
	for _, c := range []struct {
		file, accuser, plan string
		early, other        string   // the fault moved before the probe window; the fault on a node not involved
		mark                string   // the decision, with 0 confirmations
		healthy             []string // accusing lines of unfaulted servers that must keep the death reported
		confHealthy         string   // a healthy accusing line that must keep the confirmed (1-peer) death reported
		fails, excused      int      // 8504 has a second decision, excused by the older (clock-step) rule
	}{
		// 8504: s = 31.41 - 24 s = 7.41 s, so the window is [0, 7.41 s]
		// (its start is negative). n3 and n1 are healthy before the cut
		// begins at 5.24 s.
		{"accuser-seed8504-faults4.txt.gz", "7.000000000 n4.0  | ML INFO Suspect node2 has failed, no acks received\n",
			"plan partition [2 0] 5.241111527s..7.21802001s",
			"plan partition [2 0] 5.241111527s..5.4s", "plan partition [3] 5.241111527s..7.21802001s",
			"31.409819445 n0.0  | ML INFO Marking node2 as failed, suspect timeout reached (0 peer confirmations)\n",
			[]string{"1.000000000 n3.0  | ML INFO Suspect node2 has failed, no acks received\n",
				"4.000000000 n3.0  | ML INFO Suspect node2 has failed, no acks received\n",
				"5.000000000 n1.0  | ML INFO Suspect node2 has failed, no acks received\n"},
			// no fault touches n3 or node2 in [18.5 s, 20 s]: the plan's
			// faults are a clock step of n1 at 9.04 s, a kill of n4 at
			// 11.0..11.49 s, and partitions [2 0] 5.24..7.22 s and
			// [1] 7.95..8.63 s
			"20.000000000 n3.0  | ML INFO Suspect node2 has failed, no acks received\n", 2, 2},
		// 9747: s = 27.61 - 24 s = 3.61 s, window [0, 3.61 s]; n3 is
		// unfaulted until its clock step at 10.46 s.
		{"accuser-seed9747-faults4.txt.gz", "3.472155151 n4.0  | ML INFO Suspect node0 has failed, no acks received\n",
			"plan pause n4 at 2.04584283s for 1.426312321s",
			"plan pause n4 at 0.5s for 0.1s", "plan pause n2 at 2.04584283s for 1.426312321s",
			"27.605206821 n1.0  | ML INFO Marking node0 as failed, suspect timeout reached (0 peer confirmations)\n",
			[]string{"1.500000000 n3.0  | ML INFO Suspect node0 has failed, no acks received\n",
				"3.472155151 n3.0  | ML INFO Suspect node0 has failed, no acks received\n",
				"3.552155151 n3.0  | ML INFO Suspect node0 has failed, no acks received\n"}, "", 1, 1},
	} {
		t.Run(c.file, func(t *testing.T) {
			tr := load(t, c.file)
			for _, l := range []string{c.accuser, c.plan, c.mark} {
				if !bytes.Contains(tr, []byte(l)) {
					t.Fatalf("recorded trace has no %q", l)
				}
			}
			r := Check(tr, Config{Servers: 5})
			wantClean(t, r)
			if r.Stats.Failed != c.fails || r.Stats.Excused != c.excused {
				t.Fatalf("stats: %s", r.Summary())
			}
			// each variant leaves the decision unexcused and must report it
			// (and only it: the other decision keeps its own excuse)
			id := strings.Fields(c.mark)[1] // n0.0
			want := fmt.Sprintf("false-death: %s marked", id)
			// a peer confirmation no longer keeps the accuser excuse: the
			// confirmed decision is excused like the base, for the same
			// explained accuser line (the count is the relay, not evidence)
			confirmed := bytes.Replace(tr, []byte(c.mark), []byte(strings.Replace(c.mark, "(0 peer", "(1 peer", 1)), 1)
			if r := Check(confirmed, Config{Servers: 5}); !r.OK() || r.Stats.Excused != c.excused {
				t.Errorf("confirmation: want clean with %d excused, got:\n%s\n%v", c.excused, r.Summary(), r.Violations)
			}
			variants := map[string][]byte{
				"no accuser line":        bytes.Replace(tr, []byte(c.accuser), nil, 1),
				"fault before the probe": bytes.Replace(tr, []byte(c.plan), []byte(c.early), 1),
				"fault on another node":  bytes.Replace(tr, []byte(c.plan), []byte(c.other), 1),
			}
			if c.confHealthy != "" {
				variants["confirmation with a healthy accuser"] = insertLine(t, confirmed, strings.TrimSuffix(c.confHealthy, "\n"))
			}
			// a healthy accusing line in the window, anywhere (before the
			// faulted one, tied with it, a little after): the faulted line is
			// then not shown to be the suspicion's origin
			for _, h := range c.healthy {
				variants["healthy accuser line "+strings.Fields(h)[0]] = insertLine(t, tr, strings.TrimSuffix(h, "\n"))
			}
			for name, v := range variants {
				r := Check(v, Config{Servers: 5})
				if got := strings.Count(strings.Join(checker.Texts(r.Violations), ";"), want); got != 1 || r.Stats.Excused != c.excused-1 {
					t.Errorf("%s: want exactly one %q and %d excused, got:\n%s\n%v", name, want, c.excused-1, r.Summary(), r.Violations)
				}
			}
		})
	}
}

// Seed 116354 (sweep sw-memberlist-long-1119): n1's probe of node3 failed
// inside the partition [1 4] (its Suspect line at 9 s is the trace's only one
// about node3) and its own timer marked node3 failed at 33 s with no
// confirmation, which the decider-side rule excuses. n1's push/pull then
// carried node3 as dead to n2, whose mergeState booked that suspicion as a
// peer confirmation of its own 24 s timer with 23.9 s already spent, so it
// fired at once (1 peer confirmation): the confirmation is n1's
// partition-caused suspicion relayed back, not independent evidence, and the
// accuser rule excuses it too. The fourth decision (n0 marking the leaver
// node4 at 13.009 s) is excused by the decider-side rule, node4 not running.
// One healthy accuser line inside the widened window (n0 at 20 s, no fault
// near it) keeps exactly that confirmed death reported.
func TestConfirmedRealTrace(t *testing.T) {
	tr := load(t, "confirmed-seed116354-faults4.txt.gz")
	mark := "33.139165365 n2.0  | ML INFO Marking node3 as failed, suspect timeout reached (1 peer confirmations)\n"
	if !bytes.Contains(tr, []byte(mark)) {
		t.Fatalf("recorded trace has no %q", mark)
	}
	r := Check(tr, Config{Servers: 5})
	wantClean(t, r)
	if r.Stats.Failed != 4 || r.Stats.Excused != 3 || r.Stats.AfterLeave != 1 {
		t.Fatalf("stats: %s", r.Summary())
	}
	healthy := insertLine(t, tr, "20.000000000 n0.0  | ML INFO Suspect node3 has failed, no acks received")
	r = Check(healthy, Config{Servers: 5})
	want := "false-death: n2.0 marked node3 failed at 33.139165365s (1 peer confirmations"
	if got := strings.Join(checker.Texts(r.Violations), ";"); strings.Count(got, want) != 1 {
		t.Fatalf("healthy accuser line: want exactly one %q:\n%s\n%v", want, r.Summary(), r.Violations)
	}
	if r.Stats.Excused != 2 || r.Stats.AfterLeave != 1 {
		t.Fatalf("healthy accuser line: stats: %s", r.Summary())
	}
}
