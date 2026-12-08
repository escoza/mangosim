package checker

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/trace"
)

// Liveness rules (K5). A run with -liveness has one "LIVENESS core=n0,n1
// client=n3 at 14s bound 6s" line: at At the host healed the core (a quorum
// of the servers plus the client) and made every other fault permanent
// (host/liveness.go). The core can then make progress, so it must, within
// Bound. This is the TigerBeetle VOPR rule: fail only when recovery was
// possible. A trace without the line gets no liveness verdict; a trace where
// the precondition does not hold gets an inconclusive reason and never a
// violation (and never a pass).
//
// The bound starts when every core-to-core direction has no partition-imposed
// arrival floor: the sim keeps scheduling exactly as before the heal, so a
// segment held to the old heal, or a -partdrop resend still due, lands after
// At however healthy the core is. The host says so with a "LIVENESS clear at
// <t> (core links clear)" line (host.LivenessClearLine, right after the phase
// line); the window is [start, start+Bound] with start = clear when the line
// is present, else At. Damage to the core before the heal is still measured
// from At (coreDamage): what wedges the core is the run's own injection,
// whenever it landed.
//
// Progress is a put of the client acknowledged in [start, start+Bound] at a
// log index above everything any node had applied before start. When it is
// missing the violation names the observable state at the bound, in this
// order:
//
//   - no core leader: no core node was leader at any time in the window;
//   - leader without commit: a core node led, but no core node applied an
//     index above the one before At;
//   - client stuck: core nodes applied new entries, but no put of the client
//     was acknowledged.
//
// All three are "liveness: ..." lines, so Class gives "liveness" and a
// shrinker keyed on the class keeps any of them. A violation also says
// whether a core node was damaged before At (an injected disk fault, or a
// fail-stop of its store), as "[core-damaged-before-at: ...]" (see
// coreDamage): the core healed at At, but a node that lost durability or
// stopped itself earlier can wedge for a reason that is the run's own fault
// injection and not a liveness bug. It stays a violation (a wedge that
// outlives a healed fault is the bug this rule finds); the tag tells the
// reader which case to check first. A leader is a node incarnation with a
// LEADER line and no later step-down ("entering follower/candidate state" in
// hashicorp/raft, or an APPEND at a higher term in either guest), host
// kill/exit, or newer incarnation (host spawn or guest line).
const livenessMarker = "LIVENESS core="

// livenessClearMarker prefixes the clear line (host.LivenessClearLine): the
// window starts at its time instead of At. A host-side test asserts the two
// spellings agree.
const livenessClearMarker = "LIVENESS clear at "

// LivenessResult is what the liveness rules saw: the phase parsed from the
// trace and, when the precondition held, how long the core took.
type LivenessResult struct {
	At, Bound time.Duration // virtual time of the phase and the budget
	Core      []int         // core servers, ascending
	Client    int           // the client node when it is in the core, else -1
	// Clear is the clear line's time (host.LivenessClearLine): the latest
	// partition-imposed arrival floor on a core link at At, from when the
	// bound is counted. 0 = no clear line, the window starts at At.
	Clear time.Duration
	// TimeToProgress is the virtual time from the window start (At, or the
	// clear time) to the first acknowledged put at a new index, measured to
	// the end of the trace (not capped at Bound, so a late recovery shows
	// its real delay); -1 = none.
	TimeToProgress time.Duration
	// Kind is the observable state when the bound passed with no progress
	// ("no core leader", "leader without commit", "client stuck"); "" = the
	// core progressed in time, or the run is inconclusive.
	Kind string
	// Damaged says, per core node, what hit it before At: "n0 disk: EIO
	// fsync ino=4 at 13.448s, fail-stop at 14s" (first of each kind). Empty
	// = no core node was damaged before At. It is set whenever the phase
	// parsed, violation or not.
	Damaged []string
	// Inconclusive is why the precondition did not hold or the trace could
	// not decide it (core not a quorum, client outside the core, trace ends
	// before the bound, malformed phase line). Never a pass.
	Inconclusive []string
}

// checkLiveness reads the liveness phase of trace. servers is the number of
// raft servers (node id == servers is the client). It returns nil when the
// trace has no LIVENESS line, so a run without -liveness is not affected.
//
// t is the parse's taint (SPEC.md invariant 22, A5): every liveness
// violation reads the absence of a put ack in the window, and "no core
// leader" and "leader without commit" also the absence of a LEADER or an
// APPLY line. With any table tainted, the would-be violation is
// an inconclusive reason instead.
func checkLiveness(tr []byte, servers int, t taint) (res *LivenessResult, violations []Violation) {
	text := string(tr)
	if !strings.Contains(text, livenessMarker) {
		return nil, nil
	}
	res = &LivenessResult{Client: -1, TimeToProgress: -1}
	bad := func(f string, a ...any) {
		res.Inconclusive = append(res.Inconclusive, "liveness: "+fmt.Sprintf(f, a...))
	}

	// Pass 1: the phase line and, when present, the clear line.
	phases := 0
	clears := 0
	var core map[int]bool
	var clear int64
	clearSet := false // the trace has a clear line (its time may be any >= 0)
	var lastT int64
	lines := strings.Split(text, "\n")
	for _, line := range lines {
		pre, _, guest, ok, _ := splitGuest(line)
		if !guest {
			if strings.Contains(line, " sim ") && strings.Contains(line, livenessMarker) {
				phases++
				if phases == 1 {
					core = parsePhase(line, servers, res, bad)
				}
				continue
			}
			if strings.Contains(line, " sim ") && strings.Contains(line, livenessClearMarker) {
				clears++
				if clears == 1 {
					t, okT := parseClear(line)
					if !okT {
						bad("malformed clear line %q", strings.TrimSpace(line[strings.Index(line, livenessClearMarker):]))
						return res, nil
					}
					clear, clearSet = t, true
				}
			}
			continue
		}
		// A guest line whose prefix splitGuest refuses has no time: it
		// leaves lastT as it is, which can only end the trace earlier
		// (inconclusive). The parse refused the line, and pass 2 taints
		// on it.
		if ok {
			lastT = pre.t
		}
	}
	if phases != 1 {
		bad("%d LIVENESS phase lines, want exactly 1", phases)
		return res, nil
	}
	if core == nil {
		return res, nil // parsePhase said why
	}
	if clears > 1 {
		bad("%d LIVENESS clear lines, want at most 1", clears)
		return res, nil
	}
	// The line's presence is the line count, never the parsed time: a clear
	// at 0s or At-1ns is a line before the phase, inconclusive, not "absent".
	if clearSet && clear < int64(res.At) {
		bad("clear at %v is before the phase at %v", time.Duration(clear), res.At)
		return res, nil
	}
	// The window starts at the clear time when the core links were clear
	// only then, else at At.
	at, start := int64(res.At), int64(res.At)
	if clearSet {
		start = clear
		res.Clear = time.Duration(clear)
	}
	end := start + int64(res.Bound)
	if lastT < end {
		bad("trace ends at %v, before the bound %v: the run cannot show whether the core progressed", time.Duration(lastT), time.Duration(end))
		return res, nil
	}

	res.Damaged = coreDamage(lines, core, at)

	// Pass 2: the observable state.
	var (
		baseline  uint64 // highest index applied by any node before At
		coreApply uint64 // highest index applied by a core node in [At, end]
		leaders   = map[string]uint64{}
		sawLeader bool
		leaderStr string
		isPut     = map[int]bool{}
		started   bool
		// The client's activity (the precondition that it was still
		// asking the core): a put invoked in [At, end], one of them sent to
		// a core server (or to an unnamed one), the servers outside the
		// core it sent puts to, and when it printed CLIENT DONE (-1 = never).
		putInWin   bool
		putToCore  bool
		putOutside = map[string]bool{}
		doneAt     = int64(-1)
		lastInc    = map[int]int{} // node -> newest incarnation seen so far
	)
	coreLeader := func() (string, bool) {
		var who []string
		for w := range leaders {
			if m := reWho.FindStringSubmatch(w); m != nil {
				if n, _ := strconv.Atoi(m[1]); core[n] {
					who = append(who, w)
				}
			}
		}
		if len(who) == 0 {
			return "", false
		}
		sort.Strings(who)
		return fmt.Sprintf("%s (term %d)", who[0], leaders[who[0]]), true
	}
	check := func() {
		if started && !sawLeader {
			if s, ok := coreLeader(); ok {
				sawLeader, leaderStr = true, s
			}
		}
	}
	clearOlder := func(node, inc int) {
		if inc > lastInc[node] {
			lastInc[node] = inc
			for w := range leaders {
				if wn, wi, ok := trace.ParseWho(w); ok && wn == node && wi < inc {
					delete(leaders, w)
				}
			}
		}
	}
	skipped := "" // the first guest line this pass skips for its prefix, "" = none
	for _, line := range lines {
		// A line trace.Parse refuses is skipped here, and the skip taints like
		// the parse's refusal of the same line (refuseAll): it may be a CLIENT
		// DONE, a role or an incarnation line, an ack or an APPLY, so every
		// would-be violation below is undecided (#513 review round 9 B1).
		ln := trace.Parse(line)
		switch ln.Kind {
		case trace.Refused:
			if skipped == "" {
				skipped = line
			}
			continue
		case trace.Host:
			node, inc, okW := trace.ParseWho(ln.Pre.Who)
			if !okW || node >= servers {
				continue
			}
			dead := hostDead(line, ln.Msg)
			newer := ln.Msg == trace.FmtSpawn && inc > lastInc[node]
			if !dead && !newer {
				continue
			}
			// A leader that dies or is replaced strictly after start was
			// alive at start and counts for the window; one dead at or before
			// start does not.
			if ln.Pre.T > start && !started {
				started = true
				check()
			}
			if newer {
				clearOlder(node, inc)
			}
			if dead {
				delete(leaders, ln.Pre.Who)
			}
			continue
		case trace.Guest:
		default:
			continue
		}
		t, node, inc := ln.Pre.T, ln.Pre.Node, ln.Pre.Inc
		f := strings.Fields(ln.Msg)
		if len(f) == 0 {
			continue
		}
		// A line of a newer incarnation of a node means the older one is
		// dead (killed or crashed): it is no longer a leader, whatever its
		// last role line said.
		clearOlder(node, inc)
		if t >= start && !started {
			started = true
			check()
		}
		inWin := t >= start && t <= end
		if node == servers {
			if f[0] == "CLIENT" && len(f) > 1 && f[1] == "DONE" && doneAt < 0 {
				doneAt = t
			}
			if f[0] != "H" || len(f) < 3 {
				continue
			}
			id, _ := strconv.Atoi(f[2])
			switch {
			case f[1] == "inv" && len(f) > 4:
				isPut[id] = f[4] == "put"
				if isPut[id] && inWin {
					putInWin = true
					// "H inv <id> <proc> put <k> <v> n<N>": the server the
					// client called. A line without a server there counts as
					// the core, so a malformed line cannot silence a violation.
					if n, ok := nodeNum(fieldAt(f, 7)); ok && n < servers && !core[n] {
						putOutside[f[7]] = true
					} else {
						putToCore = true
					}
				}
			case f[1] == "ok" && isPut[id] && t >= start:
				idx := uint64(0)
				if len(f) > 3 {
					idx = u(f[3])
				}
				// Index 0 = the guest reported none: take the ack as new.
				if idx == 0 || idx > baseline {
					if res.TimeToProgress < 0 {
						res.TimeToProgress = time.Duration(t - start)
					}
				}
			}
			continue
		}
		switch f[0] {
		case "LEADER":
			if len(f) > 1 {
				leaders[ln.Pre.Who] = u(f[1])
				if inWin {
					check()
				}
			}
		case "APPEND":
			// A leader only appends entries in its own term (hashicorp/raft
			// raft.go:572-573, 1480-1484; go.etcd.io/raft/v3 raft.go:891-900,
			// 960-965). Storing an entry of a higher term proves this
			// incarnation stepped down (etcdraft discards its logger and
			// prints no follower-state line, adapters/etcdraft/main.go:315).
			if len(f) > 2 {
				if term, ok := uparse(f[2]); ok {
					if lt, ok := leaders[ln.Pre.Who]; ok && term > lt {
						delete(leaders, ln.Pre.Who)
					}
				}
			}
		case "raft:":
			msg := strings.Join(f[1:], " ")
			if strings.Contains(msg, "entering follower state") || strings.Contains(msg, "entering candidate state") {
				delete(leaders, ln.Pre.Who)
			}
		case "APPLY":
			if len(f) < 4 {
				continue
			}
			idx := u(f[1])
			switch {
			case t < start:
				if idx > baseline {
					baseline = idx
				}
			case t <= end && core[node] && idx > coreApply:
				coreApply = idx
			}
		}
	}

	if res.TimeToProgress >= 0 && res.TimeToProgress <= res.Bound {
		return res, nil
	}
	// No progress. It is a violation only if the client was still asking:
	// an idle client (stopped by -client-stop, a shrunk plan, or never
	// started) acks nothing however healthy the core is.
	if !putInWin {
		bad("client issued no put in [%v, %v]: no progress to expect", time.Duration(start), time.Duration(end))
		return res, nil
	}
	// A put sent only to servers outside the core (paused or cut off for
	// good) times out whatever the core does: the client never asked the
	// core, as if it were idle (seed 80479: every put of the window went to
	// the paused n2). That excuses only the verdicts that need the client's
	// puts: an ack ("client stuck") and a new commit ("leader without
	// commit": a leader elected before At has nothing new to commit without
	// them). Electing a leader needs no client, so "no core leader" stays a
	// violation wherever the puts went (review 605 N1).
	if !putToCore && sawLeader {
		out := make([]string, 0, len(putOutside))
		for w := range putOutside {
			out = append(out, w)
		}
		sort.Strings(out)
		bad("client sent its puts in [%v, %v] only to servers outside the core (%s): none reached the core, no progress to expect", time.Duration(start), time.Duration(end), strings.Join(out, ","))
		return res, nil
	}
	if doneAt >= 0 && doneAt < end {
		bad("client finished (CLIENT DONE at %v) before the bound %v: no progress to expect", time.Duration(doneAt), time.Duration(end))
		return res, nil
	}
	ids := make([]string, 0, len(res.Core))
	for _, n := range res.Core {
		ids = append(ids, "n"+strconv.Itoa(n))
	}
	where := fmt.Sprintf("within %v of %v: core %s", res.Bound, time.Duration(start), strings.Join(ids, ","))
	tag := ""
	if len(res.Damaged) > 0 {
		tag = " [" + damagedTag + ": " + strings.Join(res.Damaged, "; ") + "]"
	}
	var kind, v string
	switch {
	case !sawLeader:
		kind = "no core leader"
		v = fmt.Sprintf("liveness: no core leader %s elected no leader, and nothing past index %d was applied%s", where, baseline, tag)
	case coreApply <= baseline:
		kind = "leader without commit"
		v = fmt.Sprintf("liveness: leader without commit %s had leader %s but applied nothing past index %d%s", where, leaderStr, baseline, tag)
	default:
		kind = "client stuck"
		v = fmt.Sprintf("liveness: client stuck %s applied up to index %d (was %d) but no put of the client was acknowledged%s", where, coreApply, baseline, tag)
	}
	if undecided := why(t.history, t.applies, t.logged, skipped); undecided != "" {
		bad("%s not decided %s: %s", kind, where, undecided)
		return res, nil
	}
	res.Kind = kind
	return res, append(violations, violationAt(noTime, "%s", v))
}

// hostDead reports whether a host trace line leaves the incarnation that
// printed it not alive: a host kill line that ends the process (hostKill),
// any "exit <code>" line (trace.ExitOf), or a power loss of an
// already-down process (trace.FmtKillPowerLossDown). That last line ends
// nothing, as hostKill's doc says: the process is already down and the host
// terminates none (host/node.go kill), so the incarnation stays dead and
// never counts as a leader after it. Deferred kills (trace.IsKillDeferred)
// leave the process alive until the wait completes, so they return false.
func hostDead(line, msg string) bool {
	if hostKill(msg) || msg == trace.FmtKillPowerLossDown {
		return true
	}
	_, ok := trace.ExitOf(line)
	return ok
}

// damagedTag marks a liveness violation whose core was damaged before At.
const damagedTag = "core-damaged-before-at"

// coreDamage lists what hit the core nodes before at, in node order: the
// first injected disk fault (disk.IsFaultTrace: EIO, ENOSPC, EROFS, a lost or
// pending-error fsync) and the first fail-stop (a "panic:" or "FATAL" line of
// the guest) of each node. A fail-stop after At that follows a disk fault
// before At is covered by the fault itself. Only the core counts: a node
// outside it cannot be what stops the core.
func coreDamage(lines []string, core map[int]bool, at int64) []string {
	type dmg struct {
		fault string // first injected disk fault line plus its time; "" = none
		stop  string // first fail-stop ("fail-stop at <t>"); "" = none
	}
	got := map[int]*dmg{}
	for _, line := range lines {
		// A guest line whose prefix splitGuest refuses is skipped: the
		// parse refused it, so the liveness verdict this tag annotates is
		// undecided.
		if refusedGuest(line) {
			continue
		}
		f := strings.Fields(line)
		if len(f) < 3 {
			continue
		}
		node, _, okW := trace.ParseWho(f[1])
		if !okW || !core[node] {
			continue
		}
		// A host line's time that does not parse (a guest line's always
		// parses here) cannot show that the line came after At: it counts
		// as before, so it keeps the damage tag (an excuse is
		// never dropped on a malformed field), and its text is the raw field.
		t, okT := trace.ParseTime(f[0])
		if okT && t >= at {
			continue
		}
		d := got[node]
		if d == nil {
			d = &dmg{}
			got[node] = d
		}
		when := f[0]
		if okT {
			when = time.Duration(t).Round(time.Millisecond).String()
		}
		switch {
		case f[2] == "|":
			if len(f) > 3 && (f[3] == "panic:" || f[3] == "FATAL") && d.stop == "" {
				d.stop = fmt.Sprintf("fail-stop at %v", when)
			}
		case disk.IsFaultTrace(strings.Join(f[2:], " ")) && d.fault == "":
			d.fault = fmt.Sprintf("%s at %v", strings.Join(f[2:], " "), when)
		}
	}
	nodes := make([]int, 0, len(got))
	for n := range got {
		nodes = append(nodes, n)
	}
	sort.Ints(nodes)
	var out []string
	for _, n := range nodes {
		var parts []string
		for _, p := range []string{got[n].fault, got[n].stop} {
			if p != "" {
				parts = append(parts, p)
			}
		}
		if len(parts) > 0 {
			out = append(out, fmt.Sprintf("n%d %s", n, strings.Join(parts, ", ")))
		}
	}
	return out
}

// parsePhase reads "<time> sim   LIVENESS core=n0,n1 client=n3 at 14s bound
// 6s". It fills res and returns the core servers, or nil with an
// inconclusive reason in res when the line is malformed or the core is not a
// quorum of the servers with the client in it (the precondition of the rule).
func parsePhase(line string, servers int, res *LivenessResult, bad func(string, ...any)) map[int]bool {
	i := strings.Index(line, livenessMarker)
	f := strings.Fields(line[i:])
	var coreArg, clientArg, atArg, boundArg string
	for j := 0; j < len(f); j++ {
		switch {
		case strings.HasPrefix(f[j], "core="):
			coreArg = f[j][len("core="):]
		case strings.HasPrefix(f[j], "client="):
			clientArg = f[j][len("client="):]
		case f[j] == "at" && j+1 < len(f):
			atArg = f[j+1]
			j++
		case f[j] == "bound" && j+1 < len(f):
			boundArg = f[j+1]
			j++
		}
	}
	at, err1 := time.ParseDuration(atArg)
	bound, err2 := time.ParseDuration(boundArg)
	if err1 != nil || err2 != nil || at < 0 || bound <= 0 {
		bad("malformed phase line %q", strings.TrimSpace(line[i:]))
		return nil
	}
	res.At, res.Bound = at, bound
	core := map[int]bool{}
	for _, s := range strings.Split(coreArg, ",") {
		n, ok := nodeNum(s)
		if !ok || n >= servers || core[n] {
			bad("malformed core %q for %d servers", coreArg, servers)
			return nil
		}
		core[n] = true
		res.Core = append(res.Core, n)
	}
	sort.Ints(res.Core)
	if clientArg != "" {
		if n, ok := nodeNum(clientArg); ok && n == servers {
			res.Client = n
		}
	}
	if len(core)*2 <= servers {
		bad("partitioned minority: core %s is %d of %d servers, not a quorum", coreArg, len(core), servers)
		return nil
	}
	if res.Client < 0 {
		bad("client outside the core: its puts need not complete")
		return nil
	}
	return core
}

// parseClear reads "<time> sim   LIVENESS clear at 16.650452789s (core links
// clear)" and returns the clear time; ok = false when the line's time does
// not parse, which the caller turns into an inconclusive verdict.
func parseClear(line string) (int64, bool) {
	i := strings.Index(line, livenessClearMarker)
	if i < 0 {
		return 0, false
	}
	f := strings.Fields(line[i+len(livenessClearMarker):])
	if len(f) == 0 {
		return 0, false
	}
	t, err := time.ParseDuration(f[0])
	if err != nil || t < 0 {
		return 0, false
	}
	return int64(t), true
}

// fieldAt is f[i], or "" past its end.
func fieldAt(f []string, i int) string {
	if i < len(f) {
		return f[i]
	}
	return ""
}

// nodeNum parses "n<N>".
func nodeNum(s string) (int, bool) {
	if len(s) < 2 || s[0] != 'n' {
		return 0, false
	}
	n, err := strconv.Atoi(s[1:])
	return n, err == nil && n >= 0
}
