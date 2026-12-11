package checker

// The invariant kit: generic checkers over "EV" trace lines that any guest
// can emit with mangosim.Event, no matter what protocol it speaks. KIT.md in this
// directory is the reference for the events; this file is the implementation.
//
//	at-most-once   "effect"                       one side effect per (scope, id)
//	ack-has-effect "ack" + "effect"               an acknowledged request has its effect
//	lease          "lease.acquire/.release"       no two holders overlap in virtual time
//	fencing        "lease.acquire" + "fence.accept"  tokens grow, stale tokens are refused
//	convergence    "state"                        replicas agree once the run has settled
//	kv             "kv.inv/.ok/.fail/.info"       linearizable (porcupine, with Prune)
//
// Every checker is a pure function of the event list (in trace order), so a
// verdict depends on the trace only.
//
// Each checker returns violations and warnings. A warning means the checker
// could not decide (see KitReport.Warnings): it is never a pass.

import (
	"bytes"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/anishathalye/porcupine"

	"go.escoza.com/mangosim/disk"
)

// KitConfig tunes the kit. The zero value is what checker.Check uses.
type KitConfig struct {
	// Converge says when the run has settled; see ConvergeConfig.
	Converge ConvergeConfig
	// LinTimeout is porcupine's wall-clock budget for the kv history (zero:
	// 20 s). Running out of it is an inconclusive result, never a pass.
	LinTimeout time.Duration
	// Progress, when Progress.Kind or Progress.Min is set, requires the run to
	// keep making progress; see ProgressConfig. The zero value checks nothing.
	Progress ProgressConfig
	// FsyncErr is the run's failed-fsync model (disk.Mode.FsyncErr, the
	// -fsyncerr flag, sim.RaftOptions.Model). Under disk.FsyncErrLinux an
	// ack-without-effect violation names the latest fsync EIO before the ack
	// (fsyncEIOMark, SPEC.md invariant 26); the zero value (posix) and
	// any other value add nothing, so a reader that does not know the model
	// fails closed to the unmarked text.
	FsyncErr disk.FsyncErrMode
}

// ProgressConfig defines "the service still makes progress": the liveness
// half of a quiet run (K5). The host's liveness phase heals a core and holds
// the other faults; a service that acknowledges work must keep doing so
// after the core is healed.
type ProgressConfig struct {
	// After is the virtual time from which events count (the liveness
	// phase's At). Zero: every event counts.
	After time.Duration
	// Kind is the event kind that is a unit of progress. Empty: "ack",
	// the K2 schema's acknowledgement.
	Kind string
	// Min is how many events of Kind at or after After the run needs. Zero
	// with Kind empty: the rule is off. Zero with Kind set: 1.
	Min int
}

// on reports whether the progress rule is configured.
func (c ProgressConfig) on() bool { return c.Kind != "" || c.Min > 0 }

// ConvergeConfig defines "replicas agree after faults stop".
type ConvergeConfig struct {
	// After is the virtual time at which the run is quiet: the last fault has
	// healed and the replicas had a window to catch up (for example the
	// scenario's last fault end plus the protocol's repair time). Only state
	// events at or after After count. Zero: every state event counts, and the
	// last one per replica is compared.
	After time.Duration
	// Replicas, if positive, is how many replicas must report state at or
	// after After. Fewer is a violation (a replica that never settled).
	Replicas int
	// Only, if non-empty, restricts the comparison to these replicas (names
	// as in the "replica" field, or "n<node>" when absent), for example the
	// healed core of a liveness phase. State from any other replica is
	// ignored. A listed replica with no state event at or after After is a
	// violation, as with Replicas.
	Only []string
}

// KitEvent is one parsed "EV" line.
type KitEvent struct {
	At     time.Duration     // virtual time
	Node   int               // node id
	Inc    int               // incarnation of the node; 0 = first boot
	Kind   string            // event kind, e.g. "effect", "lease.acquire"
	Fields map[string]string // name=value pairs after the kind; absent name = ""
	Line   int               // 1-based line number in the trace
}

// Get returns the field, or "" if absent.
func (e KitEvent) Get(name string) string { return e.Fields[name] }

// Who is "n<node>.<incarnation>".
func (e KitEvent) Who() string { return fmt.Sprintf("n%d.%d", e.Node, e.Inc) }

// KitReport is what the kit found in a trace.
type KitReport struct {
	Violations []Violation // broken invariants; empty = pass
	// Warnings are the reasons the kit could not fully check the trace: a
	// malformed or incomplete event, or a kv history porcupine could not
	// decide in time. A trace with warnings and no violations is
	// INCONCLUSIVE, not clean: sim.Run reports such a seed separately and
	// fails the run.
	Warnings []string
	Events   int            // EV lines parsed
	Kinds    map[string]int // events per kind
	// Linearizable is the verdict of the generic KV check (porcupine.Ok when
	// there were no kv events).
	Linearizable porcupine.CheckResult
	KVOps        int // kv ops that reached the porcupine check; 0 = none
	ClientOps    int // completed client ops in the events (kitClientOps); 0 = none
	// FirstOp is the virtual ns of the first counted client op's invocation;
	// math.MaxInt64 = none (ClientOps is 0).
	FirstOp int64

	lastInc map[int]int       // last incarnation per node that is not a trailing mid-retry cutoff (lastNonCutoffIncarnations)
	backed  map[string]string // errno of each incarnation whose startup failure the trace shows (restartBacked); absent = not backed
	// serversDown: the trace shows every server down when the dump failed
	// (dumpExcuseBlocker is ""), so the dump-failed excuse may apply. False,
	// the zero value and every trace with no dump-failed ack, keeps the
	// dump-failed and no-acked-put violations.
	serversDown bool
	// unreadable: the "store unreadable" lines of the run (storeUnreadable),
	// printed only right after the dump-failed ack-without-effect violation.
	unreadable []Violation
	// eioMark: fsyncEIOMark of the run, nil when KitConfig.FsyncErr is not
	// linux; ackHasEffect appends its clause to an ack-without-effect.
	eioMark func(KitEvent) string
}

var evRE = regexp.MustCompile(`^(\d+)\.(\d{9})\s+n(\d+)\.(\d+)\s+\| EV\s+(\S+)(.*)$`)

// evLoose matches any guest line whose text starts with the word EV, so that
// a line evRE does not take is reported rather than skipped silently.
var evLoose = regexp.MustCompile(`^\d+\.\d{9}\s+n\d+\.\d+\s+\| EV(\s|$)`)

var evMarker = []byte(" | EV")

// ParseEvents returns the EV lines of a trace in trace order, and a warning
// for each malformed one (a field without "=" or an unterminated quote).
func ParseEvents(trace []byte) (evs []KitEvent, warnings []string) {
	if !bytes.Contains(trace, evMarker) {
		return nil, nil
	}
	for i, line := range strings.Split(string(trace), "\n") {
		if !strings.Contains(line, " | EV") {
			continue
		}
		m := evRE.FindStringSubmatch(line)
		if m == nil {
			if evLoose.MatchString(line) {
				warnings = append(warnings, fmt.Sprintf("line %d: unparseable event %q", i+1, strings.TrimSpace(line)))
			}
			continue
		}
		sec, _ := strconv.ParseInt(m[1], 10, 64)
		ns, _ := strconv.ParseInt(m[2], 10, 64)
		node, _ := strconv.Atoi(m[3])
		inc, _ := strconv.Atoi(m[4])
		f, err := parseFields(m[6])
		if err != "" {
			warnings = append(warnings, fmt.Sprintf("line %d: malformed event %q: %s", i+1, strings.TrimSpace(m[5]+m[6]), err))
			continue
		}
		evs = append(evs, KitEvent{At: time.Duration(sec)*time.Second + time.Duration(ns), Node: node, Inc: inc, Kind: m[5], Fields: f, Line: i + 1})
	}
	return evs, warnings
}

// parseFields reads ` name=value name="quoted value"`. A repeated name keeps
// the last value.
func parseFields(s string) (map[string]string, string) {
	f := map[string]string{}
	for {
		s = strings.TrimLeft(s, " \t")
		if s == "" {
			return f, ""
		}
		eq := strings.IndexByte(s, '=')
		sp := strings.IndexAny(s, " \t")
		if eq < 0 || (sp >= 0 && sp < eq) {
			return nil, "field without '=': " + strings.Fields(s)[0]
		}
		name := s[:eq]
		s = s[eq+1:]
		var val string
		if strings.HasPrefix(s, `"`) {
			end := -1
			for j := 1; j < len(s); j++ {
				if s[j] == '\\' {
					j++
				} else if s[j] == '"' {
					end = j
					break
				}
			}
			if end < 0 {
				return nil, "unterminated quote in field " + name
			}
			u, err := strconv.Unquote(s[:end+1])
			if err != nil {
				return nil, "bad quoting in field " + name
			}
			val, s = u, s[end+1:]
		} else if sp := strings.IndexAny(s, " \t"); sp >= 0 {
			val, s = s[:sp], s[sp:]
		} else {
			val, s = s, ""
		}
		f[name] = val
	}
}

// CheckKit parses the EV lines of trace and runs every kit checker.
func CheckKit(trace []byte, cfg KitConfig) *KitReport {
	evs, warns := ParseEvents(trace)
	r := &KitReport{Warnings: warns, Events: len(evs), Kinds: map[string]int{}, Linearizable: porcupine.Ok}
	for _, e := range evs {
		r.Kinds[e.Kind]++
	}
	r.ClientOps, r.FirstOp = kitClientOps(evs)
	if len(evs) == 0 && cfg.Converge.Replicas == 0 && len(cfg.Converge.Only) == 0 && !cfg.Progress.on() {
		return r
	}
	// Only ack-has-effect reads these whole-trace passes; past the early
	// return, so a run with no EV lines (every raft run) skips them.
	r.lastInc = lastNonCutoffIncarnations(trace)
	r.backed = restartBacked(trace)
	r.serversDown = dumpExcuseBlocker(trace, evs) == ""
	r.unreadable = storeUnreadable(trace, evs)
	r.eioMark = fsyncEIOMark(trace, evs, cfg.FsyncErr)
	for _, rule := range kitRules {
		v, w := rule.Check(evs, cfg, r)
		r.Violations = append(r.Violations, v...)
		r.Warnings = append(r.Warnings, w...)
	}
	return r
}

func hms(d time.Duration) string { return d.String() }

// reqKey is the identity of a request: the optional scope and the id, kept
// apart so that no choice of separator can make two requests collide.
type reqKey struct {
	scope string // scope field of the event; "" = absent
	id    string // id field of the event
}

func idKey(e KitEvent) reqKey { return reqKey{e.Get("scope"), e.Get("id")} }

func (k reqKey) String() string {
	if k.scope == "" {
		return strconv.Quote(k.id)
	}
	return fmt.Sprintf("%q (scope %q)", k.id, k.scope)
}

// need reports a warning for the first of names that e lacks.
func need(e KitEvent, names ...string) string {
	for _, n := range names {
		if e.Get(n) == "" {
			return fmt.Sprintf("line %d: %s event from %s lacks %q", e.Line, e.Kind, e.Who(), n)
		}
	}
	return ""
}

// AtMostOnce: each (scope, id) has at most one "effect" event, over the whole
// run and across restarts. An effect event without an id is a warning.
func AtMostOnce(evs []KitEvent) (violations []Violation, warnings []string) {
	seen := map[reqKey][]KitEvent{}
	var order []reqKey
	for _, e := range evs {
		if e.Kind != "effect" {
			continue
		}
		if w := need(e, "id"); w != "" {
			warnings = append(warnings, w)
			continue
		}
		k := idKey(e)
		if _, ok := seen[k]; !ok {
			order = append(order, k)
		}
		seen[k] = append(seen[k], e)
	}
	for _, k := range order {
		if es := seen[k]; len(es) > 1 {
			var at []string
			for _, e := range es {
				at = append(at, fmt.Sprintf("%s@%s", e.Who(), hms(e.At)))
			}
			violations = append(violations, violationAt(noTime, "at-most-once: effect %s applied %d times (%s)", k, len(es), strings.Join(at, ", ")))
		}
	}
	return violations, warnings
}

// AckHasEffect: every (scope, id) with an "ack" event has an "effect" event
// somewhere in the run. This is weaker than "no acknowledged write is lost":
// it is set-based, so it does not check that the effect came before the ack,
// and it cannot see an effect that was recorded and then lost (a crash that
// rolled it back). Use Convergence or the kv checker for durability.
//
// A HarnessScope ack whose id starts with RestartFailedPrefix is not an
// ack-without-effect: the guest's server exited at start on an injected disk
// error, so the store was never read back. It is one warning per id (the run
// is inconclusive), and a HarnessScope "dump-failed" ack in the same run, the
// client's view of the same missing server, is covered by that warning while
// the acking incarnation is the last of its node. Any other unmatched ack, a
// "dump-failed" in a run with no restart-failed ack, or with a later
// incarnation of the acking node, included, stays a violation, except in a
// run with no restart-failed ack where the final dump never ran, no write
// was acked (dumpNeverRanUnacked) and every exit of a status other than 0 and
// 137 is backed (unbackedExit): its "dump-failed" and "no-acked-put" are one
// inconclusive warning. AckHasEffect has no trace to show the exits, so it
// never gives that warning. CheckKit also prints, right after a "dump-failed"
// ack-without-effect violation and only there, one "store unreadable"
// violation per server whose state at the ack is a failed open of its store
// with the store's own error (storeUnreadable; AckHasEffect has no trace and
// never prints it). CheckKit also
// requires the trace to back the restart-failed ack (restartBacked); an
// unbacked one is an ordinary unmatched ack, a violation even next to a backed
// ack of the same id (before or after it), and excuses nothing.
func AckHasEffect(evs []KitEvent) (violations []Violation, warnings []string) {
	return ackHasEffect(evs, nil, nil, false, nil, nil)
}

// ackHasEffect is AckHasEffect given the highest incarnation per node on any
// trace line and the incarnations whose startup failure the trace shows
// (CheckKit passes both; nil means only the events tell and every restart-failed
// ack is trusted), and whether the trace shows every server down when the
// dump failed (serversDown: dumpExcuseBlocker is ""; false keeps the
// dump-failed and no-acked-put violations), and the run's "store unreadable"
// lines (storeUnreadable), printed right after the dump-failed
// ack-without-effect violation and only with it, and the run's fsync EIO
// clause (fsyncEIOMark; nil appends nothing).
func ackHasEffect(evs []KitEvent, last map[int]int, backed map[string]string, serversDown bool, unreadable []Violation, mark func(KitEvent) string) (violations []Violation, warnings []string) {
	effect := map[reqKey]bool{}
	for _, e := range evs {
		if e.Kind == "effect" && e.Get("id") != "" {
			effect[idKey(e)] = true
		}
	}
	// Each ack is judged on its own backing, so the dedupe is per verdict: a
	// trusted restart-failed ack of an id warns once (warned), and an ack of
	// that id the trace does not back is still a violation once (violated), in
	// either order.
	warned, violated := map[reqKey]bool{}, map[reqKey]bool{}
	// A restart-failed ack excuses the dump-failed only while its incarnation is
	// the last of its node: a later incarnation (spawned or exited, with or
	// without an EV line) may have failed for another reason, and is not
	// covered, unless it is a trailing mid-retry cutoff (legs.isRetryCutoff).
	lastInc := map[int]int{}
	for n, i := range last {
		lastInc[n] = i
	}
	for _, e := range evs {
		lastInc[e.Node] = max(lastInc[e.Node], e.Inc)
	}
	// trusted: a restart-failed ack the trace backs (backed nil: the events
	// alone, as AckHasEffect has no trace). An unbacked one is the guest's word
	// only, so it is an ordinary unmatched ack below and excuses nothing.
	trusted := func(e KitEvent) bool { return backed == nil || backed[e.Who()] != "" }
	var acks []KitEvent
	for _, e := range restartFailedAcks(evs) {
		if trusted(e) {
			acks = append(acks, e)
		}
	}
	_, final := restartFailedSets(acks, lastInc)
	restartFailed := len(final) > 0
	// The dump never ran and no write was acked: its "dump-failed" and the
	// client's "no-acked-put" are one inconclusive warning, not violations. A
	// run with any restart-failed ack (backed or not, last incarnation or not)
	// keeps that rule's verdict, and so does a run whose trace does not show
	// every server down (serversDown false: an exit it does not back, or a
	// server not stopped backed or host-killed at the dump-failed ack's
	// instant, serverNotDown): that server stopped or hung on its own, and its
	// failed dump is the verdict.
	dumpAt, unacked := dumpNeverRanUnacked(evs)
	unacked = unacked && len(restartFailedAcks(evs)) == 0 && serversDown
	if unacked {
		warnings = append(warnings, fmt.Sprintf("inconclusive: %s by %s@%s: the final dump never ran and no write was acked, so no acked write could be missing and nothing was checked", idKey(dumpAt), dumpAt.Who(), hms(dumpAt.At)))
	}
	for _, e := range evs {
		if e.Kind != "ack" {
			continue
		}
		if w := need(e, "id"); w != "" {
			warnings = append(warnings, w)
			continue
		}
		if e.Get("scope") == HarnessScope {
			id := e.Get("id")
			if strings.HasPrefix(id, RestartFailedPrefix) && trusted(e) {
				if k := idKey(e); !warned[k] {
					warned[k] = true
					warnings = append(warnings, fmt.Sprintf("inconclusive: %s by %s@%s: the server exited at start on an injected disk error, so the store was never read back and no acked write could be checked", k, e.Who(), hms(e.At)))
				}
				continue
			}
			if id == dumpFailedID && restartFailed {
				continue
			}
			if unacked && (id == dumpFailedID || id == noAckedPutID) {
				continue
			}
		}
		if k := idKey(e); !effect[k] && !violated[k] {
			violated[k] = true
			var clause string
			if mark != nil {
				clause = mark(e)
			}
			violations = append(violations, violationAt(e.At, "ack-without-effect: %s acknowledged by %s@%s but no effect was ever recorded%s", k, e.Who(), hms(e.At), clause))
			if e.Get("scope") == HarnessScope && e.Get("id") == dumpFailedID {
				violations = append(violations, unreadable...)
			}
		}
	}
	return violations, warnings
}

const inf = time.Duration(1<<63 - 1)

// parseTTL reads a Go duration with a unit ("150ms"; the one unitless value
// accepted is "0"). A bare integer is rejected: it is ambiguous (ns or ms?),
// and reading it as nanoseconds would hide real overlaps.
func parseTTL(s string) (time.Duration, error) {
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, fmt.Errorf("bad ttl %q: want a Go duration with a unit, such as 150ms", s)
	}
	if d < 0 {
		return 0, fmt.Errorf("bad ttl %q: negative", s)
	}
	return d, nil
}

type hold struct {
	holder     string        // lease holder name (the holder field, else "n<node>")
	start, end time.Duration // [start, end); end == inf: until released
	who        string        // node.incarnation that emitted the acquire
}

// LeaseExclusivity: for each lease, the holders' intervals never overlap in
// virtual time. A hold runs from its "lease.acquire" until the first of: the
// ttl running out, a "lease.release" by the same holder, or the same holder
// acquiring again (a renewal, which starts a new interval). Intervals are
// half-open, [acquire, expiry): a lease that expires exactly when another
// holder acquires does not overlap. The verdict does not depend on the order
// of events that share a timestamp.
//
// A lease event without a lease name, or an acquire with a ttl that is not a
// Go duration with a unit (or is negative), is skipped and reported as a
// warning: the result is then inconclusive, never "held forever".
func LeaseExclusivity(evs []KitEvent) (violations []Violation, warnings []string) {
	holds := map[string][]*hold{}
	open := map[[2]string]*hold{} // (lease, holder) -> latest interval
	var leases []string
	for _, e := range evs {
		if e.Kind != "lease.acquire" && e.Kind != "lease.release" {
			continue
		}
		if w := need(e, "lease"); w != "" {
			warnings = append(warnings, w)
			continue
		}
		lease := e.Get("lease")
		holder := e.Get("holder")
		if holder == "" {
			holder = fmt.Sprintf("n%d", e.Node)
		}
		ttl := inf
		if t, has := e.Fields["ttl"]; has && e.Kind == "lease.acquire" {
			d, err := parseTTL(t)
			if err != nil {
				warnings = append(warnings, fmt.Sprintf("line %d: lease.acquire from %s: %v", e.Line, e.Who(), err))
				continue
			}
			ttl = d
		}
		k := [2]string{lease, holder}
		if p := open[k]; p != nil && p.end > e.At {
			p.end = e.At // released, or renewed: the old interval stops here
		}
		if e.Kind == "lease.release" {
			continue
		}
		h := &hold{holder: holder, start: e.At, end: inf, who: e.Who()}
		if ttl != inf {
			h.end = e.At + ttl
		}
		if _, ok := holds[lease]; !ok {
			leases = append(leases, lease)
		}
		holds[lease] = append(holds[lease], h)
		open[k] = h
	}
	sort.Strings(leases)
	for _, lease := range leases {
		hs := holds[lease]
		reported := map[[2]string]bool{}
		for i := range hs {
			for j := i + 1; j < len(hs); j++ {
				a, b := hs[i], hs[j]
				if a.holder == b.holder || a.start >= b.end || b.start >= a.end {
					continue
				}
				pair := [2]string{a.holder, b.holder}
				if a.holder > b.holder {
					pair = [2]string{b.holder, a.holder}
				}
				if reported[pair] {
					continue
				}
				reported[pair] = true
				lo, hi := max(a.start, b.start), min(a.end, b.end)
				violations = append(violations, violationAt(lo, "lease exclusivity: lease %q held by %s (%s, from %s until %s) and by %s (%s, from %s until %s): overlap [%s, %s)",
					lease, a.holder, a.who, hms(a.start), until(a.end), b.holder, b.who, hms(b.start), until(b.end), hms(lo), until(hi)))
			}
		}
	}
	return violations, warnings
}

func until(d time.Duration) string {
	if d == inf {
		return "the end"
	}
	return hms(d)
}

// Fencing checks the fencing-token discipline of a lease with a protected
// resource, in trace order:
//
//   - tokens on "lease.acquire" never decrease per lease, and strictly
//     increase when the lease passes to a different holder;
//   - a resource never accepts ("fence.accept res=R token=N") a token lower
//     than one it already accepted: that is a stale holder's write landing
//     after a newer holder's.
//
// Equal tokens are fine (the same holder writing again). A lease.acquire
// without a token is not part of the fencing scheme and is ignored; a token
// that is not an unsigned integer, or a fence.accept without a resource and a
// token, is a warning.
func Fencing(evs []KitEvent) (violations []Violation, warnings []string) {
	type grant struct {
		token  uint64 // fencing token of the acquire
		holder string // holder it was granted to
	}
	last := map[string]grant{}
	type acc struct {
		token uint64        // highest token the resource accepted
		who   string        // "n<N>.<inc>" that emitted the accept
		at    time.Duration // virtual time of the accept
	}
	top := map[string]acc{}
	for _, e := range evs {
		switch e.Kind {
		case "lease.acquire":
			ts := e.Get("token")
			lease := e.Get("lease")
			if ts == "" || lease == "" {
				continue
			}
			tok, err := strconv.ParseUint(ts, 10, 64)
			if err != nil {
				warnings = append(warnings, fmt.Sprintf("line %d: lease.acquire from %s: token %q is not an unsigned integer", e.Line, e.Who(), ts))
				continue
			}
			holder := e.Get("holder")
			if holder == "" {
				holder = fmt.Sprintf("n%d", e.Node)
			}
			if p, ok := last[lease]; ok && (tok < p.token || (tok == p.token && holder != p.holder)) {
				violations = append(violations, violationAt(noTime, "fencing: lease %q granted token %d to %s (%s@%s) after token %d to %s: tokens must increase across holders",
					lease, tok, holder, e.Who(), hms(e.At), p.token, p.holder))
			}
			if p, ok := last[lease]; !ok || tok >= p.token {
				last[lease] = grant{tok, holder}
			}
		case "fence.accept":
			res := e.Get("res")
			if res == "" {
				res = e.Get("lease")
			}
			if res == "" {
				warnings = append(warnings, fmt.Sprintf("line %d: fence.accept from %s lacks \"res\"", e.Line, e.Who()))
				continue
			}
			tok, err := strconv.ParseUint(e.Get("token"), 10, 64)
			if err != nil {
				warnings = append(warnings, fmt.Sprintf("line %d: fence.accept from %s: token %q is not an unsigned integer", e.Line, e.Who(), e.Get("token")))
				continue
			}
			if p, ok := top[res]; ok && tok < p.token {
				violations = append(violations, violationAt(noTime, "fencing: resource %q accepted stale token %d (%s@%s) after token %d (%s@%s)",
					res, tok, e.Who(), hms(e.At), p.token, p.who, hms(p.at)))
			}
			if p, ok := top[res]; !ok || tok > p.token {
				top[res] = acc{tok, e.Who(), e.At}
			}
		}
	}
	return violations, warnings
}

// Convergence: after the run has settled (cfg.After), every replica that
// reports state holds the same value.
//
// A "state" event is one replica's complete report of one key
// (replica=R key=K value=V), or of its whole-store digest (no key). The last
// report per (replica, key) at or after cfg.After is the replica's final
// value. Two kinds of report are compared separately, so a service may mix
// them:
//
//   - keyed reports: among the replicas that sent any keyed report, for every
//     key anyone reported. A replica that did not report a key holds the
//     empty value "" for it: a missing key and a key holding "" are the same
//     thing (as in the kv model, where a read of an unwritten key is ""), so
//     a deleted key reported as "" agrees with a replica that omits it.
//   - digest reports: among the replicas that sent a digest.
//
// A replica that sent only digests is not compared on keys, and one that sent
// only keys is not compared on digests. With no state events and no
// cfg.Replicas, there is nothing to compare and the check passes.
func Convergence(evs []KitEvent, cfg ConvergeConfig) (violations []Violation, warnings []string) {
	keyed := map[string]map[string]string{} // replica -> key -> value
	digest := map[string]string{}           // replica -> value
	replicas := map[string]bool{}
	keySet := map[string]bool{}
	var only map[string]bool
	if len(cfg.Only) > 0 {
		only = map[string]bool{}
		for _, r := range cfg.Only {
			only[r] = true
		}
	}
	for _, e := range evs {
		if e.Kind != "state" || e.At < cfg.After {
			continue
		}
		r := e.Get("replica")
		if r == "" {
			r = fmt.Sprintf("n%d", e.Node)
		}
		if only != nil && !only[r] {
			continue
		}
		replicas[r] = true
		if k := e.Get("key"); k != "" {
			if keyed[r] == nil {
				keyed[r] = map[string]string{}
			}
			keyed[r][k] = e.Get("value")
			keySet[k] = true
		} else {
			digest[r] = e.Get("value")
		}
	}
	if cfg.Replicas > 0 && len(replicas) < cfg.Replicas {
		violations = append(violations, violationAt(noTime, "convergence: only %d of %d replicas reported state at or after %s", len(replicas), cfg.Replicas, hms(cfg.After)))
	}
	for _, r := range cfg.Only {
		if !replicas[r] {
			violations = append(violations, violationAt(noTime, "convergence: replica %s reported no state at or after %s", r, hms(cfg.After)))
		}
	}
	sorted := func(m map[string]bool) []string {
		var out []string
		for k := range m {
			out = append(out, k)
		}
		sort.Strings(out)
		return out
	}
	disagree := func(what string, rs []string, val func(r string) string) {
		distinct := map[string]bool{}
		var parts []string
		for _, r := range rs {
			v := val(r)
			distinct[v] = true
			parts = append(parts, fmt.Sprintf("%s=%q", r, v))
		}
		if len(distinct) > 1 {
			violations = append(violations, violationAt(noTime, "convergence: replicas disagree on %s after %s: %s", what, hms(cfg.After), strings.Join(parts, " ")))
		}
	}
	var drs, krs []string
	for r := range digest {
		drs = append(drs, r)
	}
	for r := range keyed {
		krs = append(krs, r)
	}
	sort.Strings(drs)
	sort.Strings(krs)
	disagree("state", drs, func(r string) string { return digest[r] })
	for _, k := range sorted(keySet) {
		disagree(fmt.Sprintf("key %q", k), krs, func(r string) string { return keyed[r][k] })
	}
	return violations, nil
}

// Progress requires at least cfg.Min (default 1) events of cfg.Kind (default
// "ack") at or after cfg.After, else "liveness: no progress". With the rule
// off (the zero config) it checks nothing.
func Progress(evs []KitEvent, cfg ProgressConfig) (violations []Violation, warnings []string) {
	if !cfg.on() {
		return nil, nil
	}
	kind, min := cfg.Kind, cfg.Min
	if kind == "" {
		kind = "ack"
	}
	if min <= 0 {
		min = 1
	}
	n := 0
	for _, e := range evs {
		if e.Kind == kind && e.At >= cfg.After {
			n++
		}
	}
	if n < min {
		violations = append(violations, violationAt(noTime, "liveness: no progress: %d %q events at or after %s, want at least %d", n, kind, hms(cfg.After), min))
	}
	return violations, nil
}

// KVLinearizable is kvLinearizable with porcupine's default budget (20 s).
func KVLinearizable(evs []KitEvent) (violations []Violation, warnings []string, res porcupine.CheckResult, nops int) {
	return kvLinearizable(evs, 0)
}

// kvLinearizable checks the "kv.*" events as a register-per-key history with
// the same model, pruning and time budget as Check's raft history:
//
//	kv.inv  id=<unique> op=put|get key=<k> [val=<v>]   (the call; val is the value written)
//	kv.ok   id=<same> [val=<v>]                         (the return; val is the value read, absent = no such key)
//	kv.fail id=<same>                                   (the op did not happen)
//	kv.info id=<same>                                   (outcome unknown, e.g. a timeout)
//
// An invocation with no completion is indeterminate, like kv.info: an
// indeterminate put may take effect at any later time, an indeterminate get
// is dropped. Calls and returns with the same timestamp are concurrent. If
// porcupine does not decide within timeout (zero: 20 s) the result is Unknown
// and a warning says the check was inconclusive.
func kvLinearizable(evs []KitEvent, timeout time.Duration) (violations []Violation, warnings []string, res porcupine.CheckResult, nops int) {
	if timeout <= 0 {
		timeout = 20 * time.Second
	}
	type op struct {
		in        kvIn   // put or get with key and value
		proc      int    // client process: the node of the kv.inv event
		call, ret int64  // virtual ns; ret < 0: pending
		status    string // "ok", "fail" or "info"; "" = never completed
		out       string // value a get returned, from the completion's val field
	}
	ops := map[string]*op{}
	var order []string
	var last int64
	for _, e := range evs {
		if !strings.HasPrefix(e.Kind, "kv.") {
			continue
		}
		last = int64(e.At)
		id := e.Get("id")
		switch e.Kind {
		case "kv.inv":
			if id == "" || ops[id] != nil {
				warnings = append(warnings, fmt.Sprintf("line %d: kv.inv with a missing or repeated id %q", e.Line, id))
				continue
			}
			o := &op{proc: e.Node, call: int64(e.At), ret: -1}
			switch e.Get("op") {
			case "put":
				o.in = kvIn{true, e.Get("key"), e.Get("val")}
			case "get":
				o.in = kvIn{false, e.Get("key"), ""}
			default:
				warnings = append(warnings, fmt.Sprintf("line %d: kv.inv %q has op=%q, want put or get", e.Line, id, e.Get("op")))
				continue
			}
			ops[id] = o
			order = append(order, id)
		case "kv.ok", "kv.fail", "kv.info":
			o := ops[id]
			if o == nil || o.status != "" {
				warnings = append(warnings, fmt.Sprintf("line %d: %s for unknown or completed id %q", e.Line, e.Kind, id))
				continue
			}
			o.ret, o.status = int64(e.At), strings.TrimPrefix(e.Kind, "kv.")
			o.out = e.Get("val")
		default:
			warnings = append(warnings, fmt.Sprintf("line %d: unknown event kind %q", e.Line, e.Kind))
		}
	}
	pendingRet := last + int64(time.Hour)
	var hist []porcupine.Operation
	for _, id := range order {
		o := ops[id]
		switch o.status {
		case "fail":
			continue
		case "ok":
		default: // info, or never completed
			if !o.in.put {
				continue
			}
		}
		ret := o.ret
		if o.status != "ok" {
			ret = pendingRet
		}
		var out any
		if !o.in.put {
			out = o.out
		}
		hist = append(hist, porcupine.Operation{ClientId: o.proc, Input: o.in, Call: o.call, Output: out, Return: ret})
	}
	nops = len(hist)
	if nops == 0 {
		return nil, warnings, porcupine.Ok, 0
	}
	if !NoPrune {
		hist = Prune(hist, pendingRet)
	}
	lin := checkLin(hist, timeout)
	if len(lin.Illegal) > 0 {
		// The key list names the failing keys (sorted, first 5) so triage
		// need not scan the history by hand; the form matches the Unknown
		// warning below.
		violations = append(violations, violationAt(noTime, "kv linearizability: history of %d ops is not linearizable on %d/%d keys (%s)",
			len(hist), len(lin.Illegal), lin.Keys, strings.Join(first(lin.Illegal, 5), " ")))
	}
	if len(lin.Unknown) > 0 {
		warnings = append(warnings, fmt.Sprintf("kv linearizability: inconclusive, porcupine did not decide %d/%d keys (%s) of a history of %d ops within %v",
			len(lin.Unknown), lin.Keys, strings.Join(first(lin.Unknown, 5), " "), len(hist), timeout))
	}
	return violations, warnings, lin.Result, nops
}
