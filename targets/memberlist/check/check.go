// Package check judges one trace of the memberlist guest (../guest) against
// the three SWIM promises, host-side:
//
//   - convergence: once the last fault has healed and Settle has passed,
//     every live server's member list is the same (kit checker.Convergence
//     over the MEMBERS lines) and is exactly the set of live servers (a
//     server is live when its last process is running at the end and it
//     never began its graceful leave);
//   - no false death: a "Marking X as failed" decision by server D is a
//     violation when X was reachable from D for the whole suspicion window
//     before it, in the simulated network as the trace records it: X was
//     running and not leaving, neither X nor D was paused or had its clock
//     stepped, and no partition (symmetric or one-way, from the host's
//     "plan" lines) cut X from D. Random loss and delay spikes do not excuse
//     a death: they are what SWIM's suspicion and indirect probes are for.
//     A death is also excused when every accuser line that could have fed
//     its suspicion was born under a fault on the accuser's side
//     (accuserExcuse), peer confirmations included: a push/pull relay books
//     another node's suspicion against the receiver itself, so a
//     confirmation is not independent evidence, and the refutation is
//     best-effort gossip that need not reach the decider;
//   - no resurrection: once an observer has seen a node that began its
//     graceful leave go after the node's LEAVE start, the observer never
//     lists or re-admits it again. The leaver never runs memberlist again,
//     so any later sighting is stale state brought back. Seeing it go is an
//     EVENT leave ... state=left, or a state=dead (a failure another node
//     declared) at the leaver's final incarnation or later, the inc= of the
//     leaver's own state=left line: memberlist then refuses every alive at
//     that incarnation or older (state.go:1073), and the leaver sends no
//     newer one. A state=dead at an older incarnation does not arm the rule:
//     the leaver's refutation, sent before its leave, may re-admit it.
//
// An event line outside the guest's format (an EVENT leave without state=
// or inc=, from an older guest) is a violation, malformed-event: such a
// trace is refused, never judged. The run is vacuous (a violation, never a
// pass) when no Join succeeded or a
// server never reported its members, and inconclusive (a warning) when the
// fault schedule has a line this package does not know, or the run stopped
// before the settle window after the last fault.
package check

import (
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"go.escoza.com/mangosim/checker"
)

// Config tunes the checker. The zero value is the sweep's.
type Config struct {
	// Servers is the number of memberlist servers (node ids 0..Servers-1);
	// 0 = the n= of the guest's CONFIG lines.
	Servers int
	// Settle is how long after the last fault heals the live servers have to
	// agree; 0 = memberlist's own repair bound from the CONFIG line (see
	// trace.settle).
	Settle time.Duration
	// Every is the guest's MEMBERS line period (-every, in virtual time): a
	// convergence window shorter than it holds no "no state" evidence; <= 0 =
	// the guest's default (DefaultEvery).
	Every time.Duration
}

// Stats summarise the run, for the summary line and the vacuity rules.
type Stats struct {
	Joins   int // JOIN calls
	JoinsOK int // JOIN calls that contacted at least one peer
	Events  int // EVENT lines (join, leave, update)
	Members int // MEMBERS lines
	Failed  int // "Marking X as failed" decisions
	Excused int // of those, with a fault between the pair in the window
	// AfterLeave counts decisions a process made after its own graceful
	// leave completed (LEFT): memberlist v0.7.0's Shutdown does not stop the suspicion
	// timers, so one can fire on a shut-down node, which sends nothing.
	AfterLeave int
	Faults     int           // planned faults in the trace
	Leavers    int           // servers that began their graceful leave
	Live       int           // servers live at the end
	Gone       int           // servers permanently absent at the end (never started, exited, stayed out or a leaver): Live + Gone = Servers, and each gone member widens Settle by one blocked probe slot
	LastHeal   time.Duration // the last fault's end, a live server's last start or a leave
	Settle     time.Duration // the settle window used
	After      time.Duration // convergence is judged from here (LastHeal + Settle)
	End        time.Duration // the last trace time
}

// Ops is the run's membership workload: joins that reached a peer plus
// membership events, the "ops > 0" of the pre-flight.
func (s Stats) Ops() int { return s.JoinsOK + s.Events }

// Report is the result of checking one trace.
type Report struct {
	Violations []checker.Violation // broken invariants, each with its class fixed where it was made; empty = ok
	Warnings   []string            // the run could not be fully checked: inconclusive
	Stats      Stats               // workload counters
}

// OK reports a trace without violations (it may still be inconclusive).
func (r *Report) OK() bool { return len(r.Violations) == 0 }

// Classes are the distinct violation classes in first-occurrence order.
func (r *Report) Classes() []string {
	seen := map[string]bool{}
	var out []string
	for _, v := range r.Violations {
		if c := v.Class(); !seen[c] {
			seen[c] = true
			out = append(out, c)
		}
	}
	return out
}

// Inconclusive reports a trace with no violation whose check could not decide
// everything (Warnings): neither a pass nor a failure.
func (r *Report) Inconclusive() bool { return r.OK() && len(r.Warnings) > 0 }

// WarningClasses are the distinct warning classes (the text before the first
// colon, as Classes does for violations) in first-occurrence order.
func (r *Report) WarningClasses() []string {
	seen := map[string]bool{}
	var out []string
	for _, w := range r.Warnings {
		if c := checker.Class(w); !seen[c] {
			seen[c] = true
			out = append(out, c)
		}
	}
	return out
}

// Summary is one line: counters and the verdict.
func (r *Report) Summary() string {
	s := r.Stats
	v := "ok"
	if !r.OK() {
		v = fmt.Sprintf("%d violation(s): %s", len(r.Violations), strings.Join(r.Classes(), ", "))
	} else if len(r.Warnings) > 0 {
		v = "INCONCLUSIVE: " + r.Warnings[0]
	}
	return fmt.Sprintf("ops=%d joins=%d/%d events=%d members=%d failed=%d excused=%d afterleave=%d faults=%d leavers=%d live=%d heal=%v settle=%v end=%v: %s",
		s.Ops(), s.JoinsOK, s.Joins, s.Events, s.Members, s.Failed, s.Excused, s.AfterLeave, s.Faults, s.Leavers, s.Live, s.LastHeal, s.Settle, s.End, v)
}

// window is a closed virtual-time interval.
type window struct {
	from time.Duration // virtual start, inclusive
	to   time.Duration // virtual end, inclusive
}

func (w window) overlaps(o window) bool { return w.from <= o.to && o.from <= w.to }

// cut is a planned partition: side is cut off from the rest (both ways), or
// with oneWay, only side's outgoing traffic is lost.
type cut struct {
	w      window       // when the cut is in effect
	side   map[int]bool // node ids on the cut-off side
	oneWay bool         // only side's outgoing traffic is lost
}

// separates reports whether c cuts traffic between nodes a and b.
func (c cut) separates(a, b int) bool { return c.side[a] != c.side[b] }

// proc is one process (incarnation) of a node.
type proc struct {
	node    int           // node id
	inc     int           // incarnation: 0 = first boot, +1 per restart
	start   time.Duration // spawn time
	end     time.Duration // exit or kill; -1 = running at the end
	leave   time.Duration // LEAVE start; -1 = none
	left    time.Duration // LEFT: Leave and Shutdown done; -1 = none
	ran     bool          // printed CONFIG: memberlist was created
	stayout bool          // a restarted leaver that stays out: no memberlist ever ran
}

// trace is the parsed run.
type trace struct {
	servers int                     // memberlist servers, ids 0..servers-1
	cfg     map[string]string       // the first CONFIG line's fields
	procs   map[[2]int]*proc        // by node, incarnation
	order   [][2]int                // procs in spawn order
	cuts    []cut                   // partitions
	stalls  map[int][]window        // per node: pauses
	clocks  map[int][]time.Duration // per node: clock-step instants
	downs   map[int][]window        // per node: planned kill and power-loss windows
	heal    time.Duration           // the last fault's end
	end     time.Duration           // the last trace time
	unknown []string                // plan lines this package does not know
	failed  []failDecision          // "Marking X as failed" decisions, in trace order
	lines   []guestLine             // guest output, in trace order
	errs    []string                // ERR or panic lines
	exits   []string                // non-0, non-137 exits
}

// failDecision is "D marked X as failed at t".
type failDecision struct {
	at   time.Duration // virtual time of the decision
	by   [2]int        // decider: node id, incarnation
	whom int           // node id declared failed
	line int           // 1-based trace line
	conf string        // peer confirmations, as logged
}

// guestLine is one guest output line.
type guestLine struct {
	at   time.Duration // virtual time
	who  [2]int        // node id, incarnation
	text string        // text after " | "
	line int           // 1-based trace line
}

var (
	lineRE   = regexp.MustCompile(`^(\d+)\.(\d{9}) (\S+)\s+(.*)$`)
	whoRE    = regexp.MustCompile(`^n(\d+)\.(\d+)$`)
	partRE   = regexp.MustCompile(`^plan partition \[([\d ]*)\] (\S+)\.\.(\S+)$`)
	oneWayRE = regexp.MustCompile(`^plan one-way partition n(\d+)->\* (\S+)\.\.(\S+)$`)
	killRE   = regexp.MustCompile(`^plan (?:kill|power-loss) n(\d+) at (\S+) restart (\S+)$`)
	allRE    = regexp.MustCompile(`^plan power-loss ALL at (\S+)$`)
	pauseRE  = regexp.MustCompile(`^plan pause n(\d+) at (\S+) for (\S+)$`)
	clockRE  = regexp.MustCompile(`^plan clock-step n(\d+) at (\S+) mono\+(\S+) real\S+$`)
	isoRE    = regexp.MustCompile(`^isolate-leader n(\d+) oneway=(true|false) until (\S+)$`)
	diskRE   = regexp.MustCompile(`^plan (?:slow-disk|disk-full|bad-range|fs-readonly|fs-shutdown) `)
	failRE   = regexp.MustCompile(`^ML INFO Marking node(\d+) as failed, suspect timeout reached \((\d+) peer confirmations\)`)
	// accuseRE is memberlist's probe-failure line (state.go probeNode): the
	// prober suspects X and gossips the suspicion.
	accuseRE = regexp.MustCompile(`^ML INFO Suspect node(\d+) has failed, no acks received`)
	nodeName = regexp.MustCompile(`^node(\d+)$`)
	// eventRE is the allowlist of event lines (the guest's evLine).
	eventRE = regexp.MustCompile(`^EVENT (?:(?:join|update) node\d+|leave node\d+ state=(?:left|dead) inc=\d+)$`)
)

// leaveInc is the memberlist incarnation of an "EVENT leave <node> state=S
// inc=K" line's fields; false for any other line or a K that is not a uint32.
func leaveInc(f []string) (uint32, bool) {
	if len(f) != 5 || f[0] != "EVENT" || f[1] != "leave" || !strings.HasPrefix(f[4], "inc=") {
		return 0, false
	}
	k, err := strconv.ParseUint(strings.TrimPrefix(f[4], "inc="), 10, 32)
	return uint32(k), err == nil
}

func dur(s string) (time.Duration, error) { return time.ParseDuration(s) }

func parse(tr []byte, servers int) *trace {
	t := &trace{servers: servers, procs: map[[2]int]*proc{}, stalls: map[int][]window{}, clocks: map[int][]time.Duration{}, downs: map[int][]window{}}
	bad := func(l string) { t.unknown = append(t.unknown, l) }
	for i, raw := range strings.Split(string(tr), "\n") {
		m := lineRE.FindStringSubmatch(raw)
		if m == nil {
			continue
		}
		sec, _ := strconv.ParseInt(m[1], 10, 64)
		ns, _ := strconv.ParseInt(m[2], 10, 64)
		at := time.Duration(sec)*time.Second + time.Duration(ns)
		t.end = max(t.end, at)
		who, rest := m[3], strings.TrimSpace(m[4])
		if who == "sim" {
			t.simLine(rest, bad)
			continue
		}
		w := whoRE.FindStringSubmatch(who)
		if w == nil {
			continue
		}
		node, _ := strconv.Atoi(w[1])
		inc, _ := strconv.Atoi(w[2])
		key := [2]int{node, inc}
		if g, ok := strings.CutPrefix(rest, "| "); ok {
			t.lines = append(t.lines, guestLine{at: at, who: key, text: strings.TrimSpace(g), line: i + 1})
			continue
		}
		switch {
		case rest == "spawn":
			t.procs[key] = &proc{node: node, inc: inc, start: at, end: -1, leave: -1, left: -1}
			t.order = append(t.order, key)
		case strings.HasPrefix(rest, "exit "):
			if p := t.procs[key]; p != nil && p.end < 0 {
				p.end = at
			}
			if c := strings.TrimPrefix(rest, "exit "); c != "0" && c != "137" {
				t.exits = append(t.exits, fmt.Sprintf("n%d.%d exited with status %s at %v", node, inc, c, at))
			}
		}
	}
	// A stop kills every process at the end; that is not a death.
	for _, p := range t.procs {
		if p.end == t.end {
			p.end = -1
		}
	}
	for _, g := range t.lines {
		t.guest(g)
	}
	return t
}

// simLine reads a host "sim" line: the fault plan, and leader isolation.
func (t *trace) simLine(l string, bad func(string)) {
	at := func(s string) time.Duration {
		d, err := dur(s)
		if err != nil {
			bad(l)
		}
		return d
	}
	heal := func(d time.Duration) { t.heal = max(t.heal, d) }
	switch {
	case !strings.HasPrefix(l, "plan ") && !strings.HasPrefix(l, "isolate-leader"):
		return
	case l == "isolate-leader: no leader known":
		return
	}
	if m := partRE.FindStringSubmatch(l); m != nil {
		c := cut{w: window{at(m[2]), at(m[3])}, side: map[int]bool{}}
		for _, f := range strings.Fields(m[1]) {
			n, _ := strconv.Atoi(f)
			c.side[n] = true
		}
		t.cuts = append(t.cuts, c)
		heal(c.w.to)
	} else if m := oneWayRE.FindStringSubmatch(l); m != nil {
		n, _ := strconv.Atoi(m[1])
		c := cut{w: window{at(m[2]), at(m[3])}, side: map[int]bool{n: true}, oneWay: true}
		t.cuts = append(t.cuts, c)
		heal(c.w.to)
	} else if m := isoRE.FindStringSubmatch(l); m != nil {
		// Traced when it fires: the leader known to the host is cut off now.
		n, _ := strconv.Atoi(m[1])
		c := cut{w: window{0, at(m[3])}, side: map[int]bool{n: true}, oneWay: m[2] == "true"}
		t.cuts = append(t.cuts, c)
		heal(c.w.to)
	} else if m := killRE.FindStringSubmatch(l); m != nil {
		n, _ := strconv.Atoi(m[1])
		from, to := at(m[2]), at(m[3])
		if to == 0 {
			to = math.MaxInt64 // stays dead
			heal(from)
		} else {
			heal(to)
		}
		t.downs[n] = append(t.downs[n], window{from, to})
	} else if m := allRE.FindStringSubmatch(l); m != nil {
		a := at(m[1])
		for n := 0; n < t.servers; n++ {
			t.downs[n] = append(t.downs[n], window{a, a})
		}
		heal(a)
	} else if m := pauseRE.FindStringSubmatch(l); m != nil {
		n, _ := strconv.Atoi(m[1])
		w := window{at(m[2]), at(m[2]) + at(m[3])}
		t.stalls[n] = append(t.stalls[n], w)
		heal(w.to)
	} else if m := clockRE.FindStringSubmatch(l); m != nil {
		n, _ := strconv.Atoi(m[1])
		a := at(m[2])
		t.clocks[n] = append(t.clocks[n], a)
		heal(a + at(m[3]))
	} else if diskRE.MatchString(l) {
		// memberlist keeps nothing on disk but the leaver's marker.
	} else {
		bad(l)
		return
	}
}

// guest reads the guest lines the rules need.
func (t *trace) guest(g guestLine) {
	p := t.procs[g.who]
	if p != nil && strings.HasPrefix(g.text, "CONFIG ") {
		p.ran = true
	}
	switch {
	case strings.HasPrefix(g.text, "CONFIG ") && t.cfg == nil:
		t.cfg = map[string]string{}
		for _, f := range strings.Fields(g.text)[1:] {
			if k, v, ok := strings.Cut(f, "="); ok {
				t.cfg[k] = v
			}
		}
	case g.text == "LEAVE start":
		if p != nil && p.leave < 0 {
			p.leave = g.at
		}
	case g.text == "LEFT":
		if p != nil && p.left < 0 {
			p.left = g.at
		}
	case g.text == "STAYOUT":
		// The leaver prints STAYOUT after LEFT, having run memberlist (it is
		// a live member until its LEAVE start); a restarted leaver prints it
		// instead of CONFIG, and never ran.
		if p != nil && !p.ran {
			p.stayout = true
		}
	case strings.HasPrefix(g.text, "ERR") || strings.HasPrefix(g.text, "panic"):
		t.errs = append(t.errs, fmt.Sprintf("n%d.%d at %v: %s", g.who[0], g.who[1], g.at, g.text))
	}
	if m := failRE.FindStringSubmatch(g.text); m != nil {
		x, _ := strconv.Atoi(m[1])
		t.failed = append(t.failed, failDecision{at: g.at, by: g.who, whom: x, line: g.line, conf: m[2]})
	}
}

// running reports whether node n had a running memberlist process, not
// leaving, through all of w.
func (t *trace) running(n int, w window) bool {
	for _, d := range t.downs[n] {
		if d.overlaps(w) {
			return false
		}
	}
	for _, k := range t.order {
		p := t.procs[k]
		if p.node != n {
			continue
		}
		end := p.end
		if end < 0 {
			end = math.MaxInt64
		}
		if p.leave >= 0 {
			end = min(end, p.leave)
		}
		if p.stayout {
			continue
		}
		if p.start <= w.from && w.to <= end {
			return true
		}
	}
	return false
}

// excuse names a fault that could make d's decision about x legitimate in
// w, or "" when x was reachable from d all along.
func (t *trace) excuse(d, x int, w window) string {
	if !t.running(x, w) {
		return fmt.Sprintf("node%d not running (killed, restarting or leaving)", x)
	}
	for _, n := range []int{x, d} {
		if why := t.stalled(n, w); why != "" {
			return why
		}
	}
	for _, c := range t.cuts {
		if c.w.overlaps(w) && c.separates(d, x) {
			return fmt.Sprintf("partition %v..%v between n%d and n%d (one-way=%v)", c.w.from, c.w.to, d, x, c.oneWay)
		}
	}
	return ""
}

// stalled names a pause or clock step of node n inside w, or "".
func (t *trace) stalled(n int, w window) string {
	for _, s := range t.stalls[n] {
		if s.overlaps(w) {
			return fmt.Sprintf("n%d paused %v..%v", n, s.from, s.to)
		}
	}
	for _, c := range t.clocks[n] {
		if w.from <= c && c <= w.to {
			return fmt.Sprintf("n%d clock step at %v", n, c)
		}
	}
	return ""
}

// accuserExcuse names a fault on the accusers' side that makes d's decision
// f a legitimate SWIM false positive, or "".
//
// The suspicion the decision ran out was started by a suspect message, and
// the trace does not say which one: it may be any accuser's — a probe of x
// after x refuted (a new timer at a higher incarnation), a gossip copy that
// reached d first, or a push/pull of an accuser's suspect state (mergeState
// suspects with d as the sender, so no accuser line names it). So the rule
// quantifies over all of them: every "Suspect x has failed" line in the
// window W must be explained, and the death is excused only then. One
// unexplained line anywhere in W, the earliest or not, keeps the death
// reported.
//
// W = [f.at - 2*maxSuspicion - 2*probe_interval, hi]: the decision's own
// timer started at the latest at f.at - maxSuspicion (only a full maximum
// runs that long), and the lower edge is the oldest accuser whose own timer
// was still running then (it relays its suspect state by push/pull for at
// most one maximum) plus two probe intervals of gossip. hi is the latest
// line that can have fed the decision. With no peer confirmation the timer
// ran its full maximum, so its start is exactly f.at - maxSuspicion and hi
// is that start: a later line cannot have started it. With one or more
// confirmations the start is no longer pinned and the firing confirmation
// itself is at f.at (Confirm resets the timer to its remaining time and
// fires it at once when that is spent), so hi is f.at. A confirmation is
// not independent evidence — the count does not decide, the lines do: a
// push/pull relay of an accuser's suspect or dead state makes the receiver
// suspect x with itself as the sender (mergeState), booking the accuser's
// probe failure against the receiver's own timer, which is the one that
// fires — so a healthy accuser's probe is an unexplained line in W and
// keeps the death reported whatever the count says.
//
// A line at t_a is explained when the accuser a was paused, clock-stepped or
// not running, or a cut separated a from x, in [t_a - probe_interval -
// probe_timeout, t_a] (the failed probe started up to one round plus the ack
// wait before its line). Without any accuser line nothing is excused: x's
// refutation missing d is not explained by a fault. Nothing is excused
// either when memberlist's expected confirmations, SuspicionMult-2, are
// below 1, or when memberlist clamps them to 0 because the cluster is too
// small to deliver them (the quote at the check below): the timer then
// starts at the minimum, not the maximum, and W would be wrong.
//
// The knobs are the ones the guest prints from the memberlist.Config it
// built (guest/main.go, CONFIG line), the same source as maxSuspicion.
func (t *trace) accuserExcuse(f failDecision) string {
	c, err := strconv.Atoi(f.conf)
	if err != nil || c < 0 {
		return ""
	}
	mult, err := strconv.Atoi(t.cfg["suspicion_mult"])
	if err != nil || mult-2 < 1 {
		return ""
	}
	// The same refusal when the cluster is too small for the expected
	// confirmations: memberlist then expects none, the timer starts at the
	// minimum, and W would be wrong the same way. Verbatim, memberlist v0.7.0
	// (adapters/memberlist/go.mod), state.go:1210-1218:
	//
	//	k := m.config.SuspicionMult - 2
	//
	//	// If there aren't enough nodes to give the expected confirmations, just
	//	// set k to 0 to say that we don't expect any. Note we subtract 2 from n
	//	// here to take out ourselves and the node being probed.
	//	n := m.estNumNodes()
	//	if n-2 < k {
	//		k = 0
	//	}
	//
	// estNumNodes is memberlist's live estimate, which the trace does not
	// carry; the configured server count (CONFIG n=) bounds it from above, so
	// a configured n with n-2 < SuspicionMult-2 means the clamp held for the
	// whole run and nothing is excused (fail closed; a missing or unparsable
	// n refuses the same way).
	if n, err := strconv.Atoi(t.cfg["n"]); err != nil || n-2 < mult-2 {
		return ""
	}
	interval, err := t.cfgDur("probe_interval")
	if err != nil {
		return ""
	}
	probeTimeout, err := t.cfgDur("probe_timeout")
	if err != nil {
		return ""
	}
	susp, err := t.maxSuspicion(interval)
	if err != nil {
		return ""
	}
	start := f.at - susp
	in := window{start - susp - 2*interval, start}
	if c > 0 {
		in.to = f.at
	}
	var whys []string
	for _, g := range t.lines {
		m := accuseRE.FindStringSubmatch(g.text)
		if m == nil || g.who[0] >= t.servers || g.at < in.from || g.at > in.to {
			continue
		}
		if x, _ := strconv.Atoi(m[1]); x != f.whom {
			continue
		}
		why := t.accuserFault(g.who[0], f.whom, g.at, interval+probeTimeout)
		if why == "" {
			return ""
		}
		whys = append(whys, why)
	}
	if len(whys) == 0 {
		return ""
	}
	sort.Strings(whys)
	return fmt.Sprintf("%s (all %d accuser lines about node%d in %v..%v are explained; %d peer confirmations)", whys[0], len(whys), f.whom, in.from, in.to, c)
}

// accuserFault names the fault of accuser a that explains its failed probe
// of x, reported at line, or "". The probe began up to lead before line.
func (t *trace) accuserFault(a, x int, line, lead time.Duration) string {
	probe := window{max(0, line-lead), line}
	if !t.running(a, probe) {
		return fmt.Sprintf("accuser node%d not running when it began probing node%d (suspect line at %v)", a, x, line)
	}
	if why := t.stalled(a, probe); why != "" {
		return fmt.Sprintf("accuser %s before its suspect line about node%d at %v", why, x, line)
	}
	for _, c := range t.cuts {
		if c.w.overlaps(probe) && c.separates(a, x) {
			return fmt.Sprintf("accuser node%d cut from node%d by partition %v..%v before its suspect line at %v (one-way=%v)", a, x, c.w.from, c.w.to, line, c.oneWay)
		}
	}
	return ""
}

// suspicionWindow is how far back a fault can explain a death: the longest
// suspicion timeout memberlist can run (SuspicionMaxTimeoutMult x
// SuspicionMult x max(1, log10 n) x ProbeInterval) plus three probe
// intervals for the failed probe, the indirect probes and the gossip of the
// suspicion to the decider.
func (t *trace) suspicionWindow() (time.Duration, error) {
	interval, err := t.cfgDur("probe_interval")
	if err != nil {
		return 0, err
	}
	susp, err := t.maxSuspicion(interval)
	return susp + 3*interval, err
}

// maxSuspicion is memberlist's longest suspicion timeout (no confirmations).
func (t *trace) maxSuspicion(interval time.Duration) (time.Duration, error) {
	var ints [2]int
	for i, k := range []string{"suspicion_mult", "suspicion_max_mult"} {
		v, ok := t.cfg[k]
		if !ok {
			return 0, fmt.Errorf("CONFIG has no %s", k)
		}
		var err error
		if ints[i], err = strconv.Atoi(v); err != nil {
			return 0, fmt.Errorf("CONFIG %s=%q: %w", k, v, err)
		}
	}
	scale := math.Max(1, math.Log10(float64(max(1, t.servers))))
	return time.Duration(float64(ints[0]*ints[1]) * scale * float64(interval)), nil
}

// cfgDur is the duration CONFIG field k.
func (t *trace) cfgDur(k string) (time.Duration, error) {
	v, ok := t.cfg[k]
	if !ok {
		return 0, fmt.Errorf("CONFIG has no %s", k)
	}
	d, err := dur(v)
	if err != nil {
		return 0, fmt.Errorf("CONFIG %s=%q: %w", k, v, err)
	}
	return d, nil
}

// awarenessMaxMultiplier is memberlist's AwarenessMaxMultiplier, which the
// guest leaves at DefaultLANConfig's 8 (config.go:320) and so does not print
// on CONFIG: awareness scales a timeout by score+1 with the score capped at
// max-1 (awareness.go:44-76), so 8x is the most a degraded probe interval can
// grow to.
const awarenessMaxMultiplier = 8

// DefaultEvery is the guest's -every flag default (guest/main.go), mirrored
// here because the guest is a main package this checker cannot import;
// TestDefaultEveryPinned keeps the two equal.
const DefaultEvery = 500 * time.Millisecond

// settle is memberlist's own repair bound after the last fault. A node that
// missed a leave or a death (it was cut off while the message went round)
// cannot lean on push/pull: that path carries the gone node only while some
// peer still registers it, which ends GossipToTheDeadTime (30 s, config.go:324)
// after it went away, so the observer's own failure detection is the path that
// must fit. That probe loop is synchronous, one probeNode per probe tick
// (state.go:137-140, 232-273), and a probe of a node that stays down occupies
// its slot until both the ack handler's timer and the TCP fallback's deadline
// pass — the awareness-scaled probe interval (state.go:311, 327, 339, 486),
// i.e. up to awarenessMaxMultiplier x ProbeInterval, not one interval. Of the
// other n-1 members, each live one costs one ProbeInterval (its probe returns
// at RTT), each of the gone ones blocks for that scaled interval at most, so
// with `gone` permanently-absent members (goneAtEnd: a leaver in any shape,
// also one killed mid-leave and restarted, a node that stayed out, exited or
// never started) the last one's suspicion is armed within (n-1-gone) x
// ProbeInterval + gone x
// max(8 x ProbeInterval, ProbeTimeout) and fires maxSuspicion later (the timer
// starts at max and only moves earlier, suspicion.go:72-76, 106-131; a
// re-suspect of a node that is not alive does not re-arm it, state.go:1184);
// the node leaves the members list the moment the timer fires. A node that
// was falsely declared dead comes back at the next push/pull round, which is
// why the push/pull interval still bounds that direction. The bound is the
// longer repair path plus a reconnect round and one probe interval.
func (t *trace) settle(gone int) (time.Duration, error) {
	var d [4]time.Duration
	for i, k := range []string{"probe_interval", "probe_timeout", "push_pull", "reconnect"} {
		var err error
		if d[i], err = t.cfgDur(k); err != nil {
			return 0, err
		}
	}
	interval, probeTimeout, pushPull, reconnect := d[0], d[1], d[2], d[3]
	susp, err := t.maxSuspicion(interval)
	if err != nil {
		return 0, err
	}
	live := max(0, t.servers-1-gone)
	blocked := max(time.Duration(awarenessMaxMultiplier)*interval, probeTimeout)
	probePhase := time.Duration(live)*interval + time.Duration(gone)*blocked
	return max(pushPull, probePhase+susp) + reconnect + interval, nil
}

// goneAtEnd reports whether server n is a permanently-absent member at the
// end of the run: no process at all, its last process exited or was killed,
// it stays out after its graceful leave, or any of its processes began the
// leave (leftAt) — a leaver killed mid-leave and restarted is still gone even
// while its last process runs, because the leave marker makes it print STAYOUT
// (or nothing yet, if the run ends first) instead of CONFIG. Both the gone
// count that sizes the settle window and the live set convergence is judged
// over come from this one predicate, so the two cannot drift: gone + live =
// servers.
func goneAtEnd(n int, last map[int]*proc, leftAt map[int]time.Duration) bool {
	if p := last[n]; p == nil || p.end >= 0 || p.stayout || p.leave >= 0 {
		return true
	}
	_, isLeaver := leftAt[n]
	return isLeaver
}

// Check runs every rule on a trace.
func Check(tr []byte, cfg Config) *Report {
	r := &Report{}
	bad := func(f string, a ...any) { r.Violations = append(r.Violations, checker.Violationsf(f, a...)) }
	warn := func(f string, a ...any) { r.Warnings = append(r.Warnings, fmt.Sprintf(f, a...)) }
	t := parse(tr, cfg.Servers)
	if t.servers == 0 && t.cfg != nil {
		t.servers, _ = strconv.Atoi(t.cfg["n"])
	}
	s := &r.Stats
	s.End, s.LastHeal, s.Failed = t.end, t.heal, len(t.failed)
	for _, g := range t.lines {
		switch {
		case strings.HasPrefix(g.text, "JOIN "):
			s.Joins++
			if !strings.Contains(g.text, " ok=0 ") {
				s.JoinsOK++
			}
		case strings.HasPrefix(g.text, "EVENT "):
			s.Events++
			if _, incOK := leaveInc(strings.Fields(g.text)); !eventRE.MatchString(g.text) || (strings.HasPrefix(g.text, "EVENT leave ") && !incOK) {
				bad("malformed-event: n%d.%d at %v (line %d): %q is not EVENT join|update <node> or EVENT leave <node> state=left|dead inc=<uint32> (a guest from before state= and inc= cannot tell a failure from a graceful leave, so the trace is refused)",
					g.who[0], g.who[1], g.at, g.line, g.text)
			}
		case strings.HasPrefix(g.text, "MEMBERS "):
			s.Members++
		}
	}
	s.Faults = len(t.cuts) + len(t.unknown)
	for n := range t.clocks {
		s.Faults += len(t.clocks[n]) // steps, not nodes: two steps on one node are two faults
	}
	for n := range t.downs {
		s.Faults += len(t.downs[n])
	}
	for n := range t.stalls {
		s.Faults += len(t.stalls[n])
	}

	for _, l := range t.unknown {
		warn("unknown-fault: the trace plans a fault this checker does not model, so reachability is unknown: %q", l)
	}
	for _, e := range t.errs {
		bad("guest error: %s", e)
	}
	for _, e := range t.exits {
		bad("guest crash: %s", e)
	}
	if t.cfg == nil || t.servers == 0 {
		bad("vacuous run: no CONFIG line, so no server ran memberlist")
		return r
	}
	// Leavers: a node with any process that began its graceful leave.
	leftAt := map[int]time.Duration{}
	for _, k := range t.order {
		p := t.procs[k]
		if p.node < t.servers && p.leave >= 0 {
			if _, ok := leftAt[p.node]; !ok {
				leftAt[p.node] = p.leave
			}
		}
	}
	s.Leavers = len(leftAt)
	// A leaver's final incarnation: the inc= of its own state=left line at or
	// after its LEAVE start (deadNode sets it from the leaver's own dead
	// message, state.go:1292, which every observer's state=left carries too).
	finalInc := map[int]uint32{}
	for _, g := range t.lines {
		la, isLeaver := leftAt[g.who[0]]
		f := strings.Fields(g.text)
		if k, ok := leaveInc(f); ok && isLeaver && g.at >= la && f[2] == fmt.Sprintf("node%d", g.who[0]) && f[3] == "state=left" {
			if _, seen := finalInc[g.who[0]]; !seen {
				finalInc[g.who[0]] = k
			}
		}
	}

	// Vacuity: the workload ran.
	if s.JoinsOK == 0 {
		bad("vacuous run: no Join reached a peer")
	}
	last := map[int]*proc{}
	for _, k := range t.order {
		if p := t.procs[k]; p.node < t.servers {
			last[p.node] = p
		}
	}
	for n := 0; n < t.servers; n++ {
		if _, ok := last[n]; !ok {
			bad("vacuous run: server n%d never started", n)
		}
	}

	// The permanently-absent members a live server must still drop from its
	// list: the complement of the live set (goneAtEnd). Each of them blocks
	// one probe slot for a scaled interval on the way to the last one's
	// suspicion (see settle).
	gone := 0
	for n := 0; n < t.servers; n++ {
		if goneAtEnd(n, last, leftAt) {
			gone++
		}
	}
	s.Gone = gone
	settle := cfg.Settle
	if settle == 0 {
		var err error
		if settle, err = t.settle(gone); err != nil {
			warn("convergence: cannot size the settle window: %v", err)
		}
	}
	s.Settle = settle

	// No false death.
	w, err := t.suspicionWindow()
	if err != nil {
		warn("false-death: cannot size the suspicion window: %v", err)
	} else {
		for _, f := range t.failed {
			if p := t.procs[f.by]; p != nil && p.left >= 0 && f.at >= p.left {
				s.AfterLeave++
				continue
			}
			win := window{max(0, f.at-w), f.at}
			if why := t.excuse(f.by[0], f.whom, win); why != "" {
				s.Excused++
				continue
			}
			if why := t.accuserExcuse(f); why != "" {
				s.Excused++
				continue
			}
			bad("false-death: n%d.%d marked node%d failed at %v (%s peer confirmations, line %d), but node%d was running and reachable from it for the whole %v window before (no kill, pause, clock step or partition between them)",
				f.by[0], f.by[1], f.whom, f.at, f.conf, f.line, f.whom, w)
		}
	}

	// No resurrection: per observer process, after it saw a leaver go.
	unknownFinal := map[int]bool{}
	for _, k := range t.order {
		p := t.procs[k]
		if p.node >= t.servers {
			continue
		}
		gone := map[int]time.Duration{}
		for _, g := range t.lines {
			if g.who != k {
				continue
			}
			f := strings.Fields(g.text)
			inc, isLeave := leaveInc(f)
			switch {
			case isLeave:
				x, ok := nodeID(f[2])
				la, isLeaver := leftAt[x]
				if !ok || !isLeaver || g.at < la {
					break
				}
				// Only the leaver's own dead message makes memberlist set
				// StateLeft (state.go:1296-1301), at the leaver's final
				// incarnation. A state=dead is a failure some node declared:
				// at an older incarnation the leaver's refutation, sent
				// before its leave, may legitimately undo it even after its
				// LEAVE start (seed 2795); at the final incarnation or later
				// it is as final as a left. Either way the observer then
				// refuses every alive at that incarnation or older
				// (state.go:1073), and the leaver never sends a newer one.
				fin, known := finalInc[x]
				switch {
				case f[3] == "state=left":
				case !known:
					if !unknownFinal[x] {
						unknownFinal[x] = true
						warn("resurrection: node%d began its leave at %v but printed no own EVENT leave node%d state=left, so its final incarnation is unknown: state=dead leaves of it (first by n%d.%d at %v, line %d) are not judged",
							x, la, x, p.node, p.inc, g.at, g.line)
					}
					continue
				case inc < fin:
					continue
				}
				if _, seen := gone[x]; !seen {
					gone[x] = g.at
				}
			case len(f) == 3 && f[0] == "EVENT" && f[1] == "join":
				if x, ok := nodeID(f[2]); ok {
					if at, seen := gone[x]; seen {
						bad("resurrection: n%d.%d re-admitted node%d at %v (line %d), after it saw node%d leave at %v; node%d left gracefully at %v and never ran memberlist again",
							p.node, p.inc, x, g.at, g.line, x, at, x, leftAt[x])
						delete(gone, x)
					}
				}
			case len(f) == 2 && f[0] == "MEMBERS":
				for _, name := range strings.Split(f[1], ",") {
					if x, ok := nodeID(name); ok {
						if at, seen := gone[x]; seen {
							bad("resurrection: n%d.%d lists node%d at %v (line %d), after it saw node%d leave at %v; node%d left gracefully at %v",
								p.node, p.inc, x, g.at, g.line, x, at, x, leftAt[x])
							delete(gone, x)
						}
					}
				}
			}
		}
	}

	// Convergence over the live servers: the complement of goneAtEnd.
	var live []string
	isLive := map[int]bool{}
	want := []string{}
	for n := 0; n < t.servers; n++ {
		if goneAtEnd(n, last, leftAt) {
			continue
		}
		live, isLive[n] = append(live, fmt.Sprintf("n%d", n)), true
		want = append(want, fmt.Sprintf("node%d", n))
		t.heal = max(t.heal, last[n].start)
	}
	for _, la := range leftAt {
		t.heal = max(t.heal, la)
	}
	s.Live, s.LastHeal = len(live), t.heal
	s.After = t.heal + settle
	every := cfg.Every
	if every <= 0 {
		every = DefaultEvery
	}
	switch {
	case settle == 0:
	case len(live) == 0:
		warn("convergence: no server is live at the end, nothing to compare")
	case s.After > t.end:
		warn("convergence: the run stopped at %v, before the settle window ended (last fault healed at %v, settle %v)", t.end, t.heal, settle)
	default:
		// A window shorter than one -every period may hold no tick for a live
		// server, so "no state" is not a finding there; a MEMBERS line in the
		// window is evidence and the checks below still run on it.
		short := t.end-s.After < every
		if short {
			warn("convergence: the run stopped at %v, only %v after After %v, shorter than one MEMBERS period %v, so a live server may have printed no line in the window", t.end, t.end-s.After, s.After, every)
		}
		var evs []checker.KitEvent
		for _, g := range t.lines {
			if g.at < s.After || !strings.HasPrefix(g.text, "MEMBERS ") {
				continue
			}
			if p := last[g.who[0]]; p == nil || p.inc != g.who[1] || !isLive[g.who[0]] {
				continue
			}
			evs = append(evs, checker.KitEvent{At: g.at, Node: g.who[0], Inc: g.who[1], Kind: "state", Line: g.line,
				Fields: map[string]string{"replica": fmt.Sprintf("n%d", g.who[0]), "value": strings.TrimPrefix(g.text, "MEMBERS ")}})
		}
		// Only drives the kit's no-state check; a silent live server is a
		// finding once the window covers one full period.
		cc := checker.ConvergeConfig{After: s.After}
		if !short {
			cc.Only = live
		}
		v, ws := checker.Convergence(evs, cc)
		r.Violations = append(r.Violations, v...)
		r.Warnings = append(r.Warnings, ws...)
		sort.Strings(want)
		exp := strings.Join(want, ",")
		// The kit compares the final lists; converged also means every list
		// from After on is the live set (memberlist keeps suspects listed,
		// so a healed cluster's lists do not flap). One line per server.
		flagged := map[int]bool{}
		for _, e := range evs {
			if v := e.Get("value"); v != exp && !flagged[e.Node] {
				flagged[e.Node] = true
				bad("convergence: n%d.%d lists %q at %v (line %d), %v after the last fault healed; the live servers are %q",
					e.Node, e.Inc, v, e.At, e.Line, e.At-t.heal, exp)
			}
		}
	}
	return r
}

func nodeID(name string) (int, bool) {
	m := nodeName.FindStringSubmatch(name)
	if m == nil {
		return 0, false
	}
	n, _ := strconv.Atoi(m[1])
	return n, true
}
