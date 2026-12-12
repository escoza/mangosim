package check

import (
	"bytes"
	"fmt"
	"strconv"
	"strings"

	"go.escoza.com/mangosim/checker"
	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/host"
)

// ---- excuses and verdict assembly ----

// putDrops counts the put drops that can stand for a lost message, split by
// the error nsqd names: distinct nsqd message ids, logged by a server node
// (n < servers), at or after the client's "CLIENT dump start" and at or before
// its "CLIENT dump <state>" decision, of a message the consumer never received
// (no "EV recv nid=" with that id). nsqd logs the drop when the channel
// created at the dump takes the message from the topic, so a line outside the
// window, from another node, a repeat of an id, or of a delivered message
// stands for no lost message. A trace without both window lines counts none.
// An input/output error drop counts as it always has, bound to no host line; a
// no space left on device drop (a full disk, the IO subsystem refusing writes)
// counts only when the host traced an injected ENOSPC on that node in that
// incarnation earlier in the trace: the write the drop names went through the
// host's derr, which logs `disk: ENOSPC <op>` (disk/trace.go TraceENOSPC,
// host/fs.go) before nsqd can log the drop, so a drop with no such line before
// it is not this run's injected error and stands for no excused loss (fail
// closed).
func putDrops(trace []byte, servers int) (eio, enospc int) {
	st, de := dumpStartRE.FindSubmatch(trace), dumpDecideRE.FindSubmatch(trace)
	if st == nil || de == nil {
		return 0, 0
	}
	from, to := secs(st[1]), secs(de[1])
	got := map[string]bool{}
	for _, m := range recvRE.FindAllSubmatch(trace, -1) {
		got[string(m[2])] = true
	}
	// One walk in trace order: a host ENOSPC line marks that node's
	// incarnation as having taken an injected ENOSPC, and each put drop is
	// judged against the marks set before it.
	full := map[string]bool{}
	ids := map[string]bool{}
	for _, m := range lineRE.FindAllSubmatch(trace, -1) {
		inc := "n" + string(m[2]) + "." + string(m[3])
		text := string(m[4])
		if isENOSPC(text) {
			full[inc] = true
			continue
		}
		if !strings.Contains(text, "failed to put msg(") {
			continue
		}
		p := putDropRE.FindSubmatch(m[0])
		if p == nil {
			continue
		}
		at, nid := secs(m[1]), string(p[4])
		node, _ := strconv.Atoi(string(m[2]))
		if node >= servers || at < from || at > to || got[nid] || ids[nid] {
			continue
		}
		if string(p[5]) == enospcText && !full[inc] {
			continue
		}
		ids[nid] = true
		if string(p[5]) == enospcText {
			enospc++
		} else {
			eio++
		}
	}
	return eio, enospc
}

// stuckWhy reports why the trace's stuck line does not count as the consume's
// stuck decision: "" when it does. A stuck line counts only when every stuck
// line in the trace is well formed (dumpStuckAnyRE matched by dumpStuckRE at
// the same time and node), comes from the client node (n == servers: the
// servers are n0..servers-1 and the one client is nservers, so a line from a
// server, or from a node the run does not have, is not the guest's), sits at
// or after the client's "CLIENT dump start" line — itself from the client
// node — and at or before its end line ("CLIENT DONE" of the client node,
// when the trace has one), and carries depth > 0 and 0 < missing <= the start
// line's acked count — the guest prints the line only inside its consume
// loop, with a backlog that held non-zero and a missing count between 1 and
// the acked messages it is still waiting for — and no other dump outcome
// shares the trace. Anything else is a line the guest cannot print, and fails
// closed.
func stuckWhy(trace []byte, servers int) string {
	if dumpEndRE.Match(trace) {
		return "the client decided the consume stuck together with another dump outcome"
	}
	st := dumpStartRE.FindSubmatch(trace)
	var startAt int64
	var startNode, acked int
	if st != nil {
		startAt, startNode, acked = secs(st[1]), atoi10(st[2]), atoi10(st[3])
	}
	end := clientEndRE.FindSubmatch(trace)
	var endAt int64
	var endNode int
	if end != nil {
		endAt, endNode = secs(end[1]), atoi10(end[2])
	}
	for _, a := range dumpStuckAnyRE.FindAllSubmatch(trace, -1) {
		var m [][]byte
		for _, w := range dumpStuckRE.FindAllSubmatch(trace, -1) {
			if bytes.Equal(w[1], a[1]) && bytes.Equal(w[2], a[2]) {
				m = w
				break
			}
		}
		if m == nil {
			return "the client's stuck-depth decision line is malformed"
		}
		if node := atoi10(a[2]); node != servers {
			return fmt.Sprintf("the client's stuck-depth decision line is not from the client node (n%s)", a[2])
		} else if st == nil || startNode != servers || startAt > secs(a[1]) {
			return "the client's stuck-depth decision line has no CLIENT dump start of the client node before it"
		} else if end != nil && endNode == servers && endAt < secs(a[1]) {
			return "the client's stuck-depth decision line came after the client's end"
		} else if depth, missing := atoi10(m[3]), atoi10(m[4]); depth <= 0 || missing <= 0 || missing > acked {
			return fmt.Sprintf("the client's stuck-depth decision line (depth=%d missing=%d against %d acked) has counts the guest cannot print", depth, missing, acked)
		}
	}
	return ""
}

// excuse moves the nsq-scope ack-without-effect violations that nsq's
// documented caveat covers out of Violations into Excused, each with its
// reason: first every loss that a power loss (caveats.lost), a metadata read
// error (caveats.metaLost), the torn metadata a failed metadata-temp fsync
// and a power loss left (caveats.metaTornLost), a data-file read error on the
// file that held the message (caveats.readLost) or, last, a power loss while
// the message's OK was on the wire (caveats.inFlightLost) covers, then up to
// putDrops of the rest,
// one per put drop nsqd logged (an input/output error, or a no space left on
// device the host itself traced an ENOSPC for). A loss the earlier rules
// already excused does not spend rule 5's budget: its own reason stands on
// its own (seed 3894:
// the power loss accounts for 40 of the 41 the abandoned file held, the read
// error for the one acked past it, under the one depth line's K=40).
// A run whose harness did not account for every ack (any harness-incomplete
// violation left) excuses nothing: its losses are not the store's.
func (r *Report) excuse(trace []byte, servers int) {
	for _, v := range r.Violations {
		if strings.HasPrefix(v.Text(), "harness-incomplete") {
			return
		}
	}
	eio, enospc := putDrops(trace, servers)
	pl := newCaveats(trace, servers)
	var kept []checker.Violation
	for _, v := range r.Violations {
		m := lossIDRE.FindStringSubmatch(v.Text())
		if m == nil {
			kept = append(kept, v)
			continue
		}
		why := pl.lost(m[1])
		if why == "" {
			why = pl.metaLost(m[1])
		}
		if why == "" {
			why = pl.metaTornLost(m[1])
		}
		if why == "" {
			why = pl.readLost(m[1])
		}
		if why == "" {
			why = pl.inFlightLost(m[1])
		}
		if why != "" {
			r.Excused = append(r.Excused, v.Text()+" [excused: "+why+"]")
			continue
		}
		if eio > 0 {
			r.Excused = append(r.Excused, v.Text()+" [excused: nsqd logged an "+eioText+" dropping an undelivered message in the consume window]")
			eio--
			continue
		}
		if enospc > 0 {
			r.Excused = append(r.Excused, v.Text()+" [excused: nsqd logged "+enospcText+" (a full disk) dropping an undelivered message in the consume window]")
			enospc--
			continue
		}
		kept = append(kept, v)
	}
	r.Violations = kept
}

// tornExcuse names the torn record behind every phantom body of the trace, or
// "" when there is none, when the run has more than one server (the recv line
// does not name the delivering nsqd, so one server's phantom could borrow
// another's loss), when the client's count of unpublished deliveries (other,
// its end line's "other") is not the number of phantom recv events (a
// redelivery or a body the recv events do not show), or when any phantom is
// not a torn record with a power-loss chain of its own (tornBy). Then the
// violation stands. Phantoms take losses greedily in recv order, each the
// earliest loss that fits it: every excused phantom then has its own loss
// (sound), and a set that only another assignment would cover keeps its
// violation (fail closed).
func tornExcuse(trace []byte, servers, other int, net host.NetConfig) string {
	ps := phantoms(trace)
	if servers != 1 || len(ps) == 0 || len(ps) != other {
		return ""
	}
	inv, got, c := pubInvAt(trace), intact(trace), newCaveats(trace, servers)
	c.bound, c.bounded = netBound(net)
	used := map[int]bool{}
	var why []string
	for _, ph := range ps {
		i, w := c.tornBy(ph, inv, got, used)
		if w == "" {
			return ""
		}
		used[i] = true
		why = append(why, w)
	}
	return strings.Join(why, "; ")
}

// excusePhantom moves the phantom-delivery violation out of Violations into
// Excused when every received body that no publish invoked is a torn record
// under a power loss (tornExcuse): go-diskqueue carries no record checksum
// and nsq bounds its durability promise to the OS and IO subsystem, so
// delivering that record is the target's design, not a bug. The excused
// deliveries stay counted and listed, and any other phantom body keeps the
// violation.
func (r *Report) excusePhantom(trace []byte, cfg Config) {
	var kept []checker.Violation
	for _, v := range r.Violations {
		if strings.HasPrefix(v.Text(), "phantom-delivery") {
			if why := tornExcuse(trace, cfg.Servers, r.Stats.Phantom, cfg.Net); why != "" {
				r.Excused = append(r.Excused, v.Text()+" [excused: "+why+"]")
				continue
			}
		}
		kept = append(kept, v)
	}
	r.Violations = kept
}

// undecided moves the consume phase's own classes to Warnings when the client
// gave up on the consume (DumpFailed) or the run stopped before it decided
// (!Done): the "did not drain" harness-incomplete, the open harness acks
// dump-failed and dump-undecided, and the kit's "store unreadable" lines that
// follow the dump-failed one (checker SPEC.md invariant 25). Durability was then not observed, so the run
// is inconclusive, not a finding (nsq-fb seeds 1014, 1084, 1098: a message in
// flight on a dead connection). A consume that decided "stuck" gets the same
// treatment under its own prefix (consumeStuck). The ack-count mismatches stay
// violations.
func (r *Report) undecided(prefix string) {
	var kept []checker.Violation
	for _, v := range r.Violations {
		t := v.Text()
		if strings.HasPrefix(t, notDrained) || strings.HasPrefix(t, "store unreadable: ") || (strings.HasPrefix(t, nsqLossPrefix) &&
			(strings.Contains(t, undecidedAck) || strings.Contains(t, failedAck))) {
			r.Warnings = append(r.Warnings, prefix+t)
			continue
		}
		kept = append(kept, v)
	}
	r.Violations = kept
}

// stall drops the harness classes that a stuck nsqd explains: with the topic's
// guid generator looping on a backwards clock the client never reaches its end
// line, so nothing was observed. It is inconclusive, not a durability finding.
func (r *Report) stall() {
	var kept []checker.Violation
	for _, v := range r.Violations {
		t := v.Text()
		if strings.HasPrefix(t, "vacuous run") || strings.HasPrefix(t, "harness-incomplete") ||
			(strings.HasPrefix(t, nsqLossPrefix) && strings.Contains(t, undecidedAck)) {
			continue
		}
		kept = append(kept, v)
	}
	r.Violations = kept
	r.Warnings = append(r.Warnings, "nsqd stalled: topic message-id generation failed (time has gone backwards after a clock step), so the workload did not run to its end and nothing was checked")
}

// pubCounts counts the publish op ids invoked (a pub.inv) and the ones that
// have a pub.ok in the trace: the ops and acks as they happened, independent of
// the client's own end-of-run counters.
func pubCounts(trace []byte) (invoked, acked int) {
	puts := map[string]bool{}
	for _, m := range pubInvRE.FindAllSubmatch(trace, -1) {
		puts[string(m[1])] = true
	}
	invoked = len(puts)
	n := 0
	for _, m := range pubOKRE.FindAllSubmatch(trace, -1) {
		if id := string(m[1]); puts[id] {
			n++
			delete(puts, id) // an op id is acked once
		}
	}
	return invoked, n
}

// mainReady is nsqd Main's first log line: past it, the startup is over.
const mainReady = "| nsqd INFO: TCP: listening on "

// isEIO reports whether a host trace text is an injected EIO that returned an
// error to the guest: `disk: EIO <op>` or a pending-EIO fsync. ENOSPC, EROFS
// and a LOST fsync (it reported success) are not.
func isEIO(text string) bool {
	if !disk.IsErrorTrace(text) {
		return false
	}
	f := strings.Fields(text)
	return f[1] == "EIO" || (f[1] == "fsync" && f[3] == "EIO")
}

// isENOSPC reports whether a host trace text is an injected ENOSPC that
// returned an error to the guest: `disk: ENOSPC <op>` (disk/trace.go
// TraceENOSPC via host/fs.go derr, written for every op the full-disk state
// fails, disk/states.go spaceErr). EIO, EROFS and a LOST fsync are not.
func isENOSPC(text string) bool {
	return disk.IsErrorTrace(text) && strings.Fields(text)[1] == "ENOSPC"
}

// startupMetaEIO names the injected disk error that incarnation node.inc's
// exit 1 is nsqd's fail-stop on, or "". The stock startup
// (apps/nsqd/main.go:68-74, the guest's start) exits 1 when LoadMetadata or
// PersistMetadata fails, and the guest's first step, creating the data dir
// (os.MkdirAll), fails the same way; nsq's promise excepts a failed IO
// subsystem, and an injected EIO and a full disk's ENOSPC are that alike. It
// is excused only when, in that incarnation's own lines and in order, no Main
// line (mainReady) comes first, the incarnation's last host disk error before
// the FATAL (any op derr traced an error for: isEIO, isENOSPC, or another
// errno, which matches neither FATAL arm) is of the FATAL's own errno, and
// then the incarnation's first FATAL is either a metadata step failing with
// that errno on a metadata path (metaFatalRE, metaPathRE), or the data dir's
// mkdir failing with it (mkdirFatalRE; the last error must be that mkdir's
// own: the incarnation's last error text is mkdirEIO or mkdirENOSPC, whole,
// so "mkdir data/t", "mkdir data2" or trailing text do not count). The
// failing startup step is the incarnation's last op before its FATAL, so
// binding to the last error only tightens shapes a guest cannot print. Lines
// of another node or incarnation do not count; a FATAL after Main listened,
// on another path, or with no matching host error before it excuses nothing.
func startupMetaEIO(trace []byte, node, inc string) string {
	// errno, last, at: the incarnation's last host disk error so far: its
	// errno class ("eio", "enospc", "other"), its trace text and its time
	// ("" errno: none yet).
	errno, last, at := "", "", ""
	for _, m := range lineRE.FindAllSubmatch(trace, -1) {
		if string(m[2]) != node || string(m[3]) != inc {
			continue
		}
		text := string(m[4])
		switch {
		case strings.HasPrefix(text, mainReady):
			return ""
		case disk.IsErrorTrace(text):
			errno, last, at = "other", text, string(m[1])
			if isEIO(text) {
				errno = "eio"
			} else if isENOSPC(text) {
				errno = "enospc"
			}
		case strings.HasPrefix(text, "| FATAL "):
			if f := metaFatalRE.FindStringSubmatch(text); f != nil && ((f[2] == eioText && errno == "eio") || (f[2] == enospcText && errno == "enospc")) && metaPathRE.MatchString(f[1]) {
				return fmt.Sprintf("n%s.%s failed its startup metadata step on %s (injected %s at %ss) before Main listened: nsqd's fail-stop on an IO subsystem failure", node, inc, f[1], last, at)
			}
			if f := mkdirFatalRE.FindStringSubmatch(text); f != nil && ((f[2] == eioText && errno == "eio" && last == mkdirEIO) || (f[2] == enospcText && errno == "enospc" && last == mkdirENOSPC)) {
				return fmt.Sprintf("n%s.%s could not create its data directory %s (injected %s at %ss) before Main listened: nsqd's fail-stop on an IO subsystem failure", node, inc, f[1], last, at)
			}
			return ""
		}
	}
	return ""
}

// exits judges every exit with a status other than 0 or 137: a server's is a
// restart failure unless startupMetaEIO excuses its exit 1, a client's is a
// client crash. It returns the excused incarnations ("n<node>.<inc>") and
// their excuses in exit order.
func (r *Report) exits(trace []byte, servers int) (excused map[string]bool, whys []string) {
	excused = map[string]bool{}
	for _, m := range exitRE.FindAllSubmatch(trace, -1) {
		node, _ := strconv.Atoi(string(m[2]))
		code := string(m[4])
		if code == "0" || code == "137" {
			continue
		}
		if node >= servers {
			r.Violations = append(r.Violations, checker.Violationsf("client crash: n%s.%s exited with status %s at %ss (harness)", m[2], m[3], code, m[1]))
			continue
		}
		if why := startupMetaEIO(trace, string(m[2]), string(m[3])); code == "1" && why != "" {
			r.Excused = append(r.Excused, fmt.Sprintf("restart failure: n%s.%s exited with status %s at %ss [excused: %s]", m[2], m[3], code, m[1], why))
			excused["n"+string(m[2])+"."+string(m[3])] = true
			whys = append(whys, why)
			continue
		}
		r.Violations = append(r.Violations, checker.Violationsf("restart failure: n%s.%s exited with status %s at %ss", m[2], m[3], code, m[1]))
	}
	return excused, whys
}

// serverIncarnationsBefore lists the server incarnations ("n<node>.<inc>",
// node < servers) that have a trace line in trace[:end], spawn lines
// included, once each in first-appearance order.
func serverIncarnationsBefore(trace []byte, end, servers int) []string {
	seen := map[string]bool{}
	var out []string
	for _, m := range lineRE.FindAllSubmatch(trace[:end], -1) {
		node, _ := strconv.Atoi(string(m[2]))
		inc := "n" + string(m[2]) + "." + string(m[3])
		if node >= servers || seen[inc] {
			continue
		}
		seen[inc] = true
		out = append(out, inc)
	}
	return out
}

// startupOnly is rule S's trace test: at least one server exit was excused
// as a startup EIO (excused, from exits) and every server incarnation with a
// line before the client's end line ("CLIENT DONE") is one of them. An
// incarnation that existed in the client's window for any other reason
// (listened, hung, killed) fails it, and so does a trace with no end line.
func startupOnly(trace []byte, servers int, excused map[string]bool) bool {
	end := doneRE.FindIndex(trace)
	if len(excused) == 0 || end == nil {
		return false
	}
	for _, inc := range serverIncarnationsBefore(trace, end[0], servers) {
		if !excused[inc] {
			return false
		}
	}
	return true
}

// startupFailed makes a vacuous run that startupOnly explains inconclusive: it
// drops exactly the two statements of "nothing was acked" (vacuousNoAck and
// the guest's unmatched no-acked-put harness ack) and warns once under
// startupEIO. Every other violation stays; unlike stall, it keeps
// harness-incomplete.
func (r *Report) startupFailed(whys []string) {
	var kept []checker.Violation
	for _, v := range r.Violations {
		t := v.Text()
		if t == vacuousNoAck || (strings.HasPrefix(t, nsqLossPrefix) && strings.Contains(t, noAckedPutAck)) {
			continue
		}
		kept = append(kept, v)
	}
	r.Violations = kept
	r.Warnings = append(r.Warnings, startupEIO+"every server incarnation before the client's end line exited on an injected EIO before Main listened ("+
		strings.Join(whys, "; ")+"), so no publish could be acknowledged and nothing was checked")
}
