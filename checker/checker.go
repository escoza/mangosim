// Package checker reads a mangosim trace of the hashicorp/raft guest and
// checks it, host-side:
//
//   - linearizability of the client history (porcupine, KV model,
//     partitioned by key; indeterminate writes stay pending forever, failed
//     ops and failed reads are dropped);
//   - election safety: at most one node wins each term (also across
//     incarnations of the same node);
//   - state machine safety: every APPLY of an index, on every node and
//     incarnation, has the same term and command;
//   - hash-chain agreement (CHAIN lines, etcd/raft guest): the FSM chain head
//     after each index is identical on every node;
//   - no acknowledged write lost: the command applied at an acknowledged
//     write's index is that write, and so is the entry there in every final
//     log whose commit index covers it, or whose entry there has the ack's
//     term or a later one; and not lost on every store at once: with a
//     quorum of readable final logs, one of them holds the index or a
//     snapshot covers it ("acked write lost everywhere");
//   - leader completeness: an index that was applied is never stored at a
//     term above every term the trace showed before that APPLY, with
//     another entry ("leader completeness");
//   - log matching between the end-of-run log dumps;
//   - the generic invariant kit (kit.go, KIT.md) over the "EV" lines a guest
//     writes with mangosim.Event: at-most-once effects, lease and fencing
//     exclusivity, replica convergence and KV linearizability. A trace
//     without EV lines is not affected;
//   - liveness (liveness.go): with -liveness, the healed core makes progress
//     within the bound, or the run says why it cannot decide;
//   - the store rules (store.go) for real stores (-store bolt|wal): no
//     append refused without a disk error, and a crash alone never leaves a
//     store that a restart cannot open. A trace without STORE kind= and
//     STOREERR lines is not affected.
//
// What must stay true of this package: SPEC.md in this directory.
package checker

import (
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/anishathalye/porcupine"

	"go.escoza.com/mangosim/checker/internal/violation"
)

type Op struct {
	ID         int    // client-assigned op id (the "H inv" id), unique per trace
	Proc       int    // client process; a new one replaces a process after an indeterminate op
	Put        bool   // true: put; false: get
	Key, Val   string // Val: written value, or value read ("" = missing)
	Mode, Node string // Mode: read mode of a get ("" for a put); Node: "n<N>", the server the client called
	Call, Ret  int64  // virtual ns; Ret < 0: pending
	Status     string // "ok", "fail" or "info"; "" = no completion line
	Index      uint64 // raft log index an ok put was committed at; 0 = none reported
}

// apply is one APPLY, APPEND or CHAIN line, keyed by log index elsewhere.
type apply struct {
	term uint64 // raft term; 0 for a CHAIN line
	hash string // FNV of the command (APPEND: "type/hash"; CHAIN: chain head)
	who  string // "n<N>.<incarnation>" that wrote the line
	t    int64  // virtual ns of the line
}

// logEnt is one LOG line of an end-of-run dump.
type logEnt struct {
	term uint64 // raft term of the entry
	typ  string // raft log type, as the guest prints it ("0" = command)
	hash string // FNV of the entry data, 8 hex digits
}

// Dump is one node's end-of-run DUMP block with its LOG and FSM lines.
type Dump struct {
	Node            int               // server id
	First, Last     uint64            // first and last log index held; 0 = empty
	Commit, Applied uint64            // commit and applied raft index
	Snap            uint64            // last snapshot index; 0 = none
	Log             map[uint64]logEnt // entry per log index
	FSM             string            // the FSM line text after "FSM "; "" = none (unfinished block)
	T               int64             // virtual ns of the DUMP line
	// Bad marks a block with a field that did not parse (SPEC.md invariant
	// 22): the run is inconclusive on it (Report.Unreadable names the line),
	// and no check reads the block, so a garbled number can neither turn
	// into a violation nor silently disable one.
	Bad bool
}

// Report is the verdict of Check: counts, violations and the parsed history.
type Report struct {
	Violations   []Violation           // broken invariants; empty = pass
	Warnings     []string              // what the checks could not judge; its Inconclusive() subset is never a pass (the 1..M-1 dumps, 0/M-without-request and reads-without-write warnings are not in it: SPEC.md invariant 22)
	Ops          int                   // client ops in the history
	OKWrites     int                   // acknowledged puts
	OKReads      int                   // acknowledged gets
	Info         int                   // indeterminate ops (timeout or error)
	Fail         int                   // ops refused (not the leader), dropped
	Leaders      map[uint64]string     // raft term -> "n<N>.<inc>" that won it
	MaxIndex     uint64                // highest APPLY index seen; 0 = none
	Linearizable porcupine.CheckResult // porcupine verdict on the client history (Lin.Result)
	CheckTime    time.Duration         // wall time of the porcupine check
	Dumps        int                   // DUMP blocks parsed
	History      []Op                  // client ops in invocation order
	// Kit is the invariant kit's report (EV lines); its violations and
	// warnings are also in Violations and Warnings. Nil when the trace has
	// no EV lines.
	Kit *KitReport
	// Lin is the per-key linearizability verdict: how many keys were checked,
	// which are Illegal and which porcupine could not decide (Unknown: neutral,
	// neither clean nor a violation).
	Lin LinResult
	// Liveness is the verdict of the liveness rules (liveness.go): the
	// phase, the time the core took to progress and, when the run cannot
	// decide, why. Nil when the trace has no LIVENESS line (no -liveness).
	Liveness *LivenessResult
	// Vacuous says why the run exercised no workload (vacuousReasons): no
	// client op, or a node's usage exit before the first op. Non-empty: the
	// run is no evidence, never a pass; also in Warnings and Inconclusive.
	Vacuous []string
	// Unreadable lists each trace line or block the parse could not check
	// (fail closed, SPEC.md invariant 22): a client "H" line the parse
	// cannot fully account for (an unknown verb, a short line, a duplicate
	// or unknown op id, a put acknowledged without a usable index, a get
	// without its value), a server line whose numbers or hashes do not
	// parse (LEADER, APPEND, APPLY, CHAIN, DUMP, LOG), and a final DUMP
	// block that is unfinished (no FSM line) or is not a log the checks
	// can read, by dumpCovers's rule (an index above a snapshot the node
	// applied to is missing, an index outside the announced first..last
	// range, an impossible range). Each entry names the line or the node.
	// Non-empty: the affected checks are vacuous, so the run is
	// inconclusive, never a pass; also in Warnings.
	Unreadable []string
	// HostBound lists why a host bound, not the system under test, ended a
	// guest ("memory cap: n0.3", shard.MemCapReasons of host.Result.MemCapHit),
	// set by the run's builder (scenario), never by Check; nil = none. Never
	// a pass; last in Inconclusive.
	HostBound []string `json:",omitempty"`
	// NoEvidence lists why no raft check had anything to judge in a run
	// that is not vacuous (SPEC.md invariant 22): no client op was
	// acknowledged (OKWrites and OKReads both 0), or the client asked for
	// the final logs (a DUMPREQ line) and no server dumped one (0/M); nil = none, and nil for a vacuous run (Vacuous already
	// says why) and a kit-only one. Never a pass; also in Warnings and
	// Inconclusive.
	NoEvidence []string `json:",omitempty"`
	// Amnesia lists each server incarnation that booted with an empty store
	// after an earlier incarnation had persisted state and the node had an
	// injected disk fault (amnesia.go), in trace order; nil = none. Raft
	// safety violations raised after one end with "[node-amnesia: ...]".
	Amnesia []string
	// ClientOps counts the completed client ops of every kind: raft history
	// ops with an outcome (ok, fail or info) plus KitReport.ClientOps (kit
	// kv.* ops and acks). 0 = the run is vacuous (VacuousNoOps).
	ClientOps int
	// AmnesiaTagged counts the violations tagged node-amnesia (amnesia.go
	// tagFor: the evidence names an amnesiac boot), over every violation, not
	// the 3 the summary lists. 0 = no tagged violation (or no amnesia).
	AmnesiaTagged int
	// AmnesiaUntagged counts the violations without the node-amnesia tag:
	// Violations minus AmnesiaTagged. 0 = every violation is tagged (an
	// amnesia-only seed) or there is no violation.
	AmnesiaUntagged int
	// LivenessDamaged counts the liveness violations tagged
	// core-damaged-before-at (liveness.go damagedTag: the core was wedged by
	// its own injected fault). 0 = every liveness violation, if any, is
	// undamaged.
	LivenessDamaged int
	// RaftLines is true when the trace has a raft line: a client "H" line of
	// the raft history or a server LEADER, APPEND, APPLY, CHAIN, DUMP, LOG or
	// FSM line. False for a kit-only guest (bbolt, nutsdb, nats, ...): its
	// summary shows the kit counts and the raft-only warnings are not raised
	// (KitOnly).
	RaftLines bool
}

// KitOnly is true for a run whose trace has kit events and no raft line: the
// raft counters (ok_w, terms, dumps, lin) say nothing about it and Summary
// leaves them out.
func (r *Report) KitOnly() bool { return !r.RaftLines && r.Kit != nil && r.Kit.Events > 0 }

func (r *Report) OK() bool { return len(r.Violations) == 0 }

// countTags sets the per-seed tag counts the summary string and the sweep
// records both read, computed once over every violation (not the 3 the
// summary lists): the node-amnesia split (amnesia.go tagFor) and the damaged
// liveness count (liveness.go damagedTag). Idempotent: it resets the counts
// first, so a report counted twice (CheckWith's finalize, then Summary) holds
// the same numbers. A violation carries at most one tag: the liveness rules
// tag their own damage (liveness.go) and are never amnesia-tagged
// (checker.go's amnesia note).
func (r *Report) countTags() {
	r.AmnesiaTagged, r.AmnesiaUntagged, r.LivenessDamaged = 0, 0, 0
	for _, v := range r.Violations {
		t := v.Text()
		if v.Class() == "liveness" {
			if hasTag(t, damagedTag) {
				r.LivenessDamaged++
			}
			continue
		}
		if hasTag(t, amnesiaTag) {
			r.AmnesiaTagged++
		}
	}
	r.AmnesiaUntagged = len(r.Violations) - r.AmnesiaTagged
}

// hasTag reports whether a violation text carries the tag " [<tag>: ...]"
// (amnesia.go, liveness.go): the one test countTags and Bucket share, so a
// record's labels and its tag counts agree.
func hasTag(text, tag string) bool { return strings.Contains(text, " ["+tag+": ") }

// livenessKinds are the liveness subclasses Bucket names: the K5 kinds
// (liveness.go Kind) and the kit's progress rule (kit.go "liveness: no
// progress"). A liveness text that starts with none of them is "other
// liveness".
var livenessKinds = []string{"no core leader", "leader without commit", "client stuck", "no progress"}

// Bucket is the sweep report's row label of one violation (the record's
// buckets field, scripts/sweep12h.sh): for a liveness violation its subclass
// (livenessKinds, the text after "liveness:", else "other liveness") with
// " [damaged]" when it carries the core-damaged-before-at tag; for any other
// class "[amnesia]" when it carries the node-amnesia tag, else "-". It is
// per violation, so a seed's tagged and untagged violations get labels of
// their own (countTags only counts them per seed).
func Bucket(v Violation) string {
	t := v.Text()
	if v.Class() != "liveness" {
		if hasTag(t, amnesiaTag) {
			return "[amnesia]"
		}
		return "-"
	}
	_, body, _ := strings.Cut(t, ":")
	body = strings.TrimSpace(body)
	k := "other liveness"
	for _, c := range livenessKinds {
		if strings.HasPrefix(body, c) {
			k = c
			break
		}
	}
	if hasTag(t, damagedTag) {
		k += " [damaged]"
	}
	return k
}

func (r *Report) Summary() string {
	r.countTags()
	var s string
	if r.KitOnly() {
		// ops= stays (always 0 here): the sweep readers take it as the
		// "summary is well-formed" field and then read kit_ops.
		s = fmt.Sprintf("ops=%d kit_events=%d kit_ops=%d", r.Ops, r.Kit.Events, r.Kit.ClientOps)
	} else {
		s = fmt.Sprintf("ops=%d ok_w=%d ok_r=%d info=%d fail=%d terms=%d max_index=%d dumps=%d lin=%s",
			r.Ops, r.OKWrites, r.OKReads, r.Info, r.Fail, len(r.Leaders), r.MaxIndex, r.Dumps, r.Linearizable)
		if len(r.Lin.Unknown) > 0 {
			s += fmt.Sprintf(" lin_unknown=%d/%d", len(r.Lin.Unknown), r.Lin.Keys)
		}
		if r.Kit != nil && r.Kit.Events > 0 {
			s += fmt.Sprintf(" kit_events=%d kit_ops=%d", r.Kit.Events, r.Kit.ClientOps)
		}
	}
	if len(r.Amnesia) > 0 {
		// Counted over every violation, not the 3 listed below: a reader
		// counts a seed as amnesia-only from untagged=0 (amnesia.go). The
		// counts are the report's own fields (countTags), so the sweep
		// records read the same numbers the summary shows.
		s += fmt.Sprintf(" amnesia_tagged=%d untagged=%d", r.AmnesiaTagged, r.AmnesiaUntagged)
	}
	if len(r.Violations) > 0 {
		s += fmt.Sprintf(" VIOLATIONS=%d: %s", len(r.Violations), strings.Join(first(Texts(r.Violations), 3), " | "))
	}
	return s
}

// Class is the violation class of one violation line: the invariant it
// breaks (the text before the first ':'). Log matching has two classes: a
// collision among stored entries, one (index, term) holding two different
// entries (hashicorp/raft #695), and final logs that agree at a later index
// but differ at an earlier one (#721). Liveness violations ("liveness: no
// core leader", "liveness: leader without commit", "liveness: client stuck")
// are one class, "liveness": a healed quorum core made no progress in time.
// "acked write lost everywhere" is its own class, not a form of "acked
// write lost" (ClassIs does not match it): that one says a final log holds
// another entry at the index, this one that no readable final log holds the
// index and no snapshot covers it (checkAckedEverywhere).
// "leader completeness" is its own class too: an index applied at term t
// is stored at a term above its bound (the highest APPEND term before the
// first APPLY) with another entry (checkLeaderCompleteness); "state
// machine safety" is about APPLY lines only, "log matching" about one
// (index, term) holding two entries, and neither sees a higher-term
// entry at an applied index.
//
// The derivation is violation.Class, shared with NewViolation so a
// Violation's class and Class of its text cannot drift apart.
func Class(v string) string { return violation.Class(v) }

// Classes are the distinct violation classes of the report, in the order
// they first occur (the checker's order), so Classes()[0] is the first class
// the run shows.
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

// ClassIs reports whether a class name is the wanted class: equal to it, or a
// sub-class of it ("log matching" matches both log matching classes). It is
// the match on a class string held on its own, without a violation.
func ClassIs(class, want string) bool {
	return class == want || strings.HasPrefix(class, want+" (")
}

// ClassMatches reports whether the violation's class is the wanted class
// (ClassIs on v.Class()).
func ClassMatches(v Violation, want string) bool { return ClassIs(v.Class(), want) }

func first(a []string, n int) []string {
	if len(a) > n {
		return a[:n]
	}
	return a
}

var reWho = regexp.MustCompile(`^n(\d+)\.(\d+)$`)

// reNode is the server name of an invocation, "n<N>" (workload emit).
var reNode = regexp.MustCompile(`^n[0-9]+$`)

// linePrefix is the prefix of a guest output line, "<time> <who> | ":
// host/sim.go tracef prints "%d.%09d %-5s " and then the guest's "| %s".
// It is checker's view of the prefix trace.Parse returns.
type linePrefix struct {
	t    int64  // virtual ns (trace.ParseTime)
	who  string // "n<N>.<inc>" as printed
	node int    // the node index N, from 0
	inc  int    // the incarnation number after the dot
}

// uparse is the one number parse of the raft trace lines, with the error
// kept: base 10 only, so a sign, a 0x/0o/0b prefix, a '_' or an empty
// field does not parse. A field that does not parse makes the run
// inconclusive (SPEC.md invariant 22), never a silent 0.
func uparse(s string) (uint64, bool) { v, err := strconv.ParseUint(s, 10, 64); return v, err == nil }

// iparse is uparse for the client's int fields (op id, process id): a
// number above math.MaxInt does not parse either, where a conversion would
// wrap it negative.
func iparse(s string) (int, bool) {
	v, ok := uparse(s)
	if !ok || v > math.MaxInt {
		return 0, false
	}
	return int(v), true
}

// shape is the field-count rule of one raft trace line type (SPEC.md
// invariant 22): exactly n fields, or, for a line that ends in the guest's
// free text (tail), n fields or more. Every line type the parse reads has
// its rule in lineShapes, so none is looser by accident.
type shape struct {
	n    int    // the exact field count, or the minimum when tail is set
	tail bool   // the fields after the n-th are free text no check reads
	what string // the line type in the Unreadable reason
}

// lineShapes holds the rule of every positional line the guests print. The
// client's lines (raftguest/workload emit) are "H <verb> <id> ...", so "H"
// is the rule of every one, and the verb's rule follows; the server lines
// are the hashicorp guest's (raftguest/server.go) and the etcd/raft
// guest's (adapters/etcdraft/main.go), which print the same shapes. A DUMP
// line is keyed, not positional: its rule is dumpLayouts.
var lineShapes = map[string]shape{
	"H":        {3, true, "client line"},              // H <verb> <id> ...
	"H inv":    {8, false, "invocation"},              // H inv <id> <proc> put|get <key> <value|mode> n<N>
	"H ok put": {4, false, "put acknowledgement"},     // H ok <id> <index> (etcd/raft: a 5th field "-", dropped first)
	"H ok get": {5, false, "get acknowledgement"},     // H ok <id> <index> <value|->
	"H fail":   {3, true, "failed completion"},        // H fail <id> <server reply...>, or H fail <id> read <status> <error...>
	"H info":   {5, true, "indeterminate completion"}, // H info <id> <status> <error> <reply...> (%v of a nil error is "<nil>")
	"LEADER":   {2, false, "leader line"},             // LEADER <term>
	"APPEND":   {5, false, "append line"},             // APPEND <index> <term> <type> <hash>
	"APPLY":    {4, false, "apply line"},              // APPLY <index> <term> <hash>
	"CHAIN":    {3, false, "chain line"},              // CHAIN <index> <head>
	"LOG":      {5, false, "log line"},                // LOG <index> <term> <type> <hash>
	"FSM":      {2, true, "fsm line"},                 // FSM <state...>: the block terminator, read by no check
}

// refused is the reason f breaks rule s, or "" when it keeps it.
func (s shape) refused(f []string) string {
	switch {
	case len(f) == s.n, s.tail && len(f) > s.n:
		return ""
	case s.tail:
		return fmt.Sprintf("%s cut short (under %d fields)", s.what, s.n)
	}
	return fmt.Sprintf("%s without exactly its %d fields", s.what, s.n)
}

// dumpLayouts are the DUMP lines the guests print, key for key: the
// etcd/raft guest's (adapters/etcdraft/main.go) and the hashicorp guest's,
// which adds state= (raftguest/server.go). Every value but state's is a
// decimal number. A DUMP line in any other layout (a field missing, extra,
// renamed or out of order) is unreadable (SPEC.md invariant 22).
var dumpLayouts = [][]string{
	{"first", "last", "commit", "applied", "snap", "term"},
	{"first", "last", "commit", "applied", "snap", "term", "state"},
}

// dumpLayout reports whether the DUMP line's fields f are one of
// dumpLayouts.
func dumpLayout(f []string) bool {
	for _, keys := range dumpLayouts {
		if len(f) == len(keys)+1 && keyed(f[1:], keys) {
			return true
		}
	}
	return false
}

// keyed reports whether each field is its key's "key=value".
func keyed(fields, keys []string) bool {
	for i, k := range keys {
		if !strings.HasPrefix(fields[i], k+"=") {
			return false
		}
	}
	return true
}

// u is the error-swallowing parse kept for liveness.go's own line walk:
// there a 0 fails in the generous direction (an ack with a garbled index is
// taken as the newer one, a garbled leader term as term 0), which cannot
// fabricate a violation. The main parser uses uparse and fails closed.
func u(s string) uint64 { v, _ := strconv.ParseUint(s, 10, 64); return v }

// isHex reports whether s is a non-empty lowercase hex string: the shape of
// the guests' entry hashes ("%08x" of an FNV uint32) and chain heads ("%x"
// of 8 bytes). Test fixtures abbreviate them ("aa", "aaaa"), so only the
// character set is enforced, not the length.
func isHex(s string) bool {
	if len(s) == 0 {
		return false
	}
	for _, c := range s {
		if !strings.ContainsRune("0123456789abcdef", c) {
			return false
		}
	}
	return true
}

func kv(fields []string, key string) string {
	for _, f := range fields {
		if strings.HasPrefix(f, key+"=") {
			return f[len(key)+1:]
		}
	}
	return ""
}

// CmdHash is the FNV-1a hash the guest prints for a put command.
func CmdHash(k, v string) string {
	h := uint32(2166136261)
	for _, c := range []byte("P\x00" + k + "\x00" + v) {
		h ^= uint32(c)
		h *= 16777619
	}
	return fmt.Sprintf("%08x", h)
}

// Check parses trace and runs every check. servers is the number of raft
// servers; node id == servers is the client.
func Check(trace []byte, servers int) *Report { return CheckWith(trace, servers, KitConfig{}) }

// NoAckedOp is the warning and NoEvidence reason of a raft run in which no
// client op was acknowledged: no check had an op to judge (SPEC.md
// invariant 22).
const NoAckedOp = "no acknowledged writes or reads (no progress): no check had an op to judge"

// CheckWith is Check with a configured invariant kit.
func CheckWith(trace []byte, servers int, kit KitConfig) *Report {
	rep := &Report{Leaders: map[uint64]string{}}
	p := parseTrace(trace, servers, rep)
	rep.Dumps = len(p.dumps)
	checked := p.checked()
	hist, pendingRet := p.buildHistory()
	loggedTerm := buildLoggedTerm(p, checked)
	p.checkAckedWrites(loggedTerm, checked)
	p.checkLinearizable(hist, pendingRet)
	latest, nodes := p.latestDumps()
	p.checkLatestDumps(latest, nodes)
	p.checkCommittedLost(checked)
	p.checkAckedEverywhere(latest, nodes, servers, loggedTerm)
	p.checkLeaderCompleteness()
	k := CheckKit(trace, kit)
	if k.Events > 0 || len(k.Violations) > 0 {
		rep.Kit = k
	}
	// The two raft-only warnings: a kit-only trace has no log dumps and no raft
	// writes to count (its progress is kit_ops, and vacuousReasons judges it).
	// 1..M-1 dumps and reads without a write stay warnings (invariant 22):
	// the dumped logs and the reads of the initial state are still judged.
	// No acknowledged op, or 0/M dumps after the client asked for them,
	// leaves nothing to judge: NoEvidence. A run stopped before the dump
	// request keeps 0/M a warning: no node was asked.
	var noEvidence []string
	if !rep.KitOnly() {
		if len(latest) < servers {
			w := fmt.Sprintf("only %d/%d servers dumped their logs", len(latest), servers)
			rep.Warnings = append(rep.Warnings, w)
			if len(latest) == 0 && p.dumpAsked {
				noEvidence = append(noEvidence, w)
			}
		}
		switch {
		case rep.OKWrites == 0 && rep.OKReads == 0:
			rep.Warnings = append(rep.Warnings, NoAckedOp)
			noEvidence = append(noEvidence, NoAckedOp)
		case rep.OKWrites == 0:
			rep.Warnings = append(rep.Warnings, "no acknowledged writes (no progress)")
		}
	}
	if rep.Kit != nil {
		rep.Violations = append(rep.Violations, k.Violations...)
		rep.Warnings = append(rep.Warnings, k.Warnings...)
	}
	rep.Amnesia = p.am.events
	// The store and liveness rules judge the store and the core themselves
	// (liveness has its own damage tag): no amnesia tag. guestFatalRulesWith
	// tags an incarnation-0 panic preceded by any node's amnesiac boot, since
	// another node's amnesia can trigger raft invariant panics on a peer.
	rep.Violations = append(rep.Violations, storeRules(trace, servers)...)
	rep.Violations = append(rep.Violations, guestFatalRulesWith(trace, servers, p.am)...)
	var lv []Violation
	rep.Liveness, lv = checkLiveness(trace, servers, p.t)
	rep.Violations = append(rep.Violations, lv...)
	if rep.Liveness != nil {
		rep.Warnings = append(rep.Warnings, rep.Liveness.Inconclusive...)
	}
	rep.countTags() // the record fields (shard.Outcome) read the same numbers the summary shows
	firstCall := rep.countClientOps(k)
	rep.Vacuous = vacuousReasons(trace, rep.ClientOps, firstCall)
	if len(rep.Vacuous) == 0 {
		rep.NoEvidence = noEvidence
	}
	rep.Warnings = append(rep.Warnings, rep.Unreadable...)
	rep.Warnings = append(rep.Warnings, rep.Vacuous...)
	return rep
}

// checked holds the dump blocks with every field parsed. A bad block is
// already in Report.Unreadable and has tainted the log table (invariant
// 22): no check reads its fields, and every check that reads the absence
// of a log entry consults the taint, so the block's missing entries are
// never evidence.
func (p *parsed) checked() []*Dump {
	out := make([]*Dump, 0, len(p.dumps))
	for _, d := range p.dumps {
		if !d.Bad {
			out = append(out, d)
		}
	}
	return out
}

// buildLoggedTerm returns loggedTerm[index][hash]: the highest term at
// which a command entry with that data hash was seen at that index, in an
// APPEND line or in a checked dump's LOG. It dates an acked write that has
// no APPLY (checkAckedDumps). A refused APPEND or LOG line is missing from
// it, so its maximum is only an upper bound of what was read: the checks
// that read a maximum or an absence from it consult p.t.logged.
func buildLoggedTerm(p *parsed, checked []*Dump) map[uint64]map[string]uint64 {
	loggedTerm := map[uint64]map[string]uint64{}
	logged := func(idx, term uint64, hash string) {
		m := loggedTerm[idx]
		if m == nil {
			m = map[string]uint64{}
			loggedTerm[idx] = m
		}
		if t, ok := m[hash]; !ok || term > t {
			m[hash] = term
		}
	}
	for key, a := range p.appends {
		if i := strings.IndexByte(a.hash, '/'); i >= 0 {
			logged(key[0], key[1], a.hash[i+1:])
		}
	}
	for _, d := range checked {
		for idx, e := range d.Log {
			logged(idx, e.term, e.hash)
		}
	}
	return loggedTerm
}

// buildHistory counts the client ops into the report and returns the
// porcupine history, with the return time it gives the pending ops.
func (p *parsed) buildHistory() (hist []porcupine.Operation, pendingRet int64) {
	rep := p.rep
	pendingRet = p.last + int64(time.Hour)
	for _, id := range p.order {
		o := p.ops[id]
		rep.Ops++
		rep.History = append(rep.History, *o)
		switch {
		case o.Status == "ok" && o.Put:
			rep.OKWrites++
		case o.Status == "ok":
			rep.OKReads++
		case o.Status == "fail":
			rep.Fail++
			continue
		default:
			rep.Info++
			if !o.Put {
				continue // a read with unknown result has no effect
			}
		}
		ret := o.Ret
		if o.Status != "ok" {
			ret = pendingRet
		}
		var out any
		if !o.Put {
			out = o.Val
		}
		hist = append(hist, porcupine.Operation{ClientId: o.Proc, Input: kvIn{o.Put, o.Key, o.Val}, Call: o.Call, Output: out, Return: ret})
	}
	return hist, pendingRet
}

// checkAckedWrites checks that each acknowledged write is what was applied
// at its index (A1 of SPEC.md invariant 22), and that the final logs hold
// it (checkAckedDumps). Both join the op's client lines to raft facts, so
// they decide per op: an op named by a refused client line (opTaint) is
// undecided before either reads a table, because the refused line may be
// the op's own and an accepted line the one that took its place (review
// 1030 P1). Then the index gate: a refused APPLY that names the op's index
// (idxTaint), or a refused line that names no index (anyIdx: one
// `trace.Parse` refuses, whatever it holds, or a refused APPLY whose index
// is at no known field or does not parse),
// makes the op undecided before either leg reads the tables, because the
// refused line may be the first fact at that index and the tables would
// read the next one in its place (#513 review round 5 B1). "Never applied"
// is besides an absence of an APPLY, so a tainted apply table makes it
// undecided.
func (p *parsed) checkAckedWrites(loggedTerm map[uint64]map[string]uint64, checked []*Dump) {
	for _, id := range p.order {
		o := p.ops[id]
		if !o.Put || o.Status != "ok" || o.Index == 0 {
			continue
		}
		if l, tainted := p.opTaint[o.ID]; tainted {
			p.rep.Unreadable = append(p.rep.Unreadable, fmt.Sprintf("acked write of op %d not decided: a refused line names its id: %s", o.ID, l))
			continue
		}
		if l, tainted := p.idxTaint[o.Index]; tainted {
			p.rep.Unreadable = append(p.rep.Unreadable, fmt.Sprintf("acked write of op %d not decided: a refused line names its index %d: %s", o.ID, o.Index, l))
			continue
		}
		if p.anyIdx != "" {
			p.rep.Unreadable = append(p.rep.Unreadable, fmt.Sprintf("acked write of op %d not decided: a refused line names no index: %s", o.ID, p.anyIdx))
			continue
		}
		want := CmdHash(o.Key, o.Val)
		a, applied := p.applies[o.Index]
		switch undecided := why(p.t.applies); {
		case !applied && undecided != "":
			p.rep.Unreadable = append(p.rep.Unreadable, fmt.Sprintf("acked write at index %d not decided: no APPLY there, and %s", o.Index, undecided))
		case !applied:
			// Both SUTs reply ok only after their FSM printed APPLY for the
			// entry, at the index they reply with: raftguest via
			// hashicorp/raft's Apply future, which the FSM goroutine answers
			// after fsm.Apply returns; the etcdraft adapter via notify,
			// called from apply after its APPLY line. So an acked write with
			// no APPLY at its index anywhere was acked before it was applied
			// (review 301 on #198).
			p.viol(noTime, nil, "acked write never applied: %s=%s acknowledged at index %d, but no node applied index %d", o.Key, o.Val, o.Index, o.Index)
		case a.hash != want:
			// Evidence: the conflicting APPLY and the ack.
			p.viol(noTime, []ref{whoRef(a.who, a.t), nodeRef(o.Node, o.Ret)}, "acked write lost: %s=%s acknowledged at index %d, but %s applied %s there", o.Key, o.Val, o.Index, a.who, a.hash)
		}
		p.checkAckedDumps(o, want, loggedTerm, checked)
	}
}

// checkAckedDumps is the acked-write dump leg (A2 of SPEC.md invariant
// 22). A dump whose commit index covers o.Index must hold the acked entry
// there (as in "committed entry lost"). Past its commit, a lagging node may
// legally hold a stale entry of an older term that no leader has
// overwritten yet: silent. A differing entry of the ack's term or later is
// flagged whatever the dump's commit. The acked entry is committed, so by
// Leader Completeness every leader of a later term holds it at o.Index,
// and a term has one leader, so no leader of a term >= the ack's wrote a
// different entry there.
//
// The ack's term is the term of the APPLY at o.Index when that APPLY is
// the acked command. Without one (an ack-before-commit bug acks an entry
// nobody applies; flagged as never applied, and this leg says where it was
// lost), it is the highest term at which the acked command was seen at
// o.Index in an APPEND line or a dump's LOG. That is sound when every
// APPLY, APPEND and LOG line was read: the client was told the entry
// committed, and in a correct run no entry at a committed index has a term
// above the committed entry's, so the max is never above the true ack
// term, and a lagging node's stale entry of an older term stays silent. If
// the acked command was never seen at o.Index, every differing entry in a
// dump is flagged, whatever its commit or term: an acked entry must be
// durable on a quorum, so in a correct run some APPEND line or dump shows
// it at o.Index.
//
// Both of those (the term maximum and "never logged") read an absence: a
// refused APPLY may be the acked one, a refused APPEND or LOG line (or a
// bad dump block) the one with the higher term or the acked entry. So with
// the apply or log table tainted they are undecided, and the guard comes
// before them. checkAckedWrites calls this leg only for an op the index
// gate passed, so the apply-table guard here (like the one on "never
// applied") is a trace-wide backstop: today every refused APPLY names an
// index or none and is gated there first, and the backstop keeps these
// absence reads undecided beside a refused APPLY at another index. The
// commit case compares two parsed facts (the ack and a fully parsed dump)
// and stays a violation.
func (p *parsed) checkAckedDumps(o *Op, want string, loggedTerm map[uint64]map[string]uint64, checked []*Dump) {
	ackTerm, haveTerm := p.ackTerm(o, want, loggedTerm)
	undecided, told := why(p.t.applies, p.t.logged), false
	for _, d := range checked {
		e, ok := d.Log[o.Index]
		if !ok || e.hash == want {
			continue
		}
		refs := []ref{{d.Node, d.T}, nodeRef(o.Node, o.Ret)} // the dump and the ack
		switch {
		case o.Index <= d.Commit:
			p.viol(noTime, refs, "acked write lost: %s=%s at index %d, final log of n%d has (t%d,%s)", o.Key, o.Val, o.Index, d.Node, e.term, e.hash)
		case undecided != "":
			if !told {
				told = true
				p.rep.Unreadable = append(p.rep.Unreadable, fmt.Sprintf("acked write at index %d not decided: n%d holds (t%d,%s) past its commit, and %s", o.Index, d.Node, e.term, e.hash, undecided))
			}
		case staleExcused(d, o.Index, want, ackTerm, haveTerm):
			// silent: a lagging node's stale entry of an older term
		case haveTerm:
			p.viol(noTime, refs, "acked write lost: %s=%s at index %d, final log of n%d has (t%d,%s)", o.Key, o.Val, o.Index, d.Node, e.term, e.hash)
		default:
			p.viol(noTime, refs, "acked write lost: %s=%s at index %d was never logged, final log of n%d has (t%d,%s)", o.Key, o.Val, o.Index, d.Node, e.term, e.hash)
		}
	}
}

// ackTerm is the term of the acked command o (hash want) at o.Index, by
// checkAckedDumps's rule: the term of the APPLY there when that APPLY is
// the acked command, else the highest term the command was seen at there
// in an APPEND line or a dump's LOG (loggedTerm); false when neither.
func (p *parsed) ackTerm(o *Op, want string, loggedTerm map[uint64]map[string]uint64) (uint64, bool) {
	if a, ok := p.applies[o.Index]; ok && a.hash == want {
		return a.term, true
	}
	t, ok := loggedTerm[o.Index][want]
	return t, ok
}

// staleExcused reports whether d's entry at idx is the stale entry
// checkAckedDumps leaves silent: another entry than the acked command
// want, past d's commit, of a term below the ack's (ackTerm, known:
// haveTerm). A lagging node legally keeps such an entry until a leader's
// conflicting AppendEntries deletes it (hashicorp/raft raft.go:1541-1543
// at 4c8f61a; etcd raft truncates an unstable suffix only on a conflict,
// log_unstable.go:200 truncateAndAppend at v3.7.0), so it is no violation,
// and it does not hold the write either (accounts).
func staleExcused(d *Dump, idx uint64, want string, ackTerm uint64, haveTerm bool) bool {
	e, ok := d.Log[idx]
	return ok && e.hash != want && idx > d.Commit && haveTerm && e.term < ackTerm
}

// checkLinearizable runs porcupine on the history (A3 of SPEC.md
// invariant 22): a non-linearizable history with the history tainted is
// undecided, because a refused line may be the invocation of the write a
// read returned.
func (p *parsed) checkLinearizable(hist []porcupine.Operation, pendingRet int64) {
	rep := p.rep
	if !NoPrune {
		hist = Prune(hist, pendingRet)
	}
	t0 := time.Now()
	lin := checkLin(hist, LinTimeout)
	rep.CheckTime = time.Since(t0)
	rep.Lin, rep.Linearizable = lin, lin.Result
	switch {
	case len(lin.Illegal) > 0 && p.t.history != "":
		rep.Unreadable = append(rep.Unreadable, "linearizability not decided: the history may lack an op or a completion of a refused line: "+p.t.history)
	case len(lin.Illegal) > 0:
		// The checker cannot name the nodes of a non-linearizable history:
		// never tagged (amnesia.go).
		p.viol(noTime, nil, "linearizability: history of %d ops is not linearizable", len(hist))
	}
	if len(lin.Unknown) > 0 {
		rep.Warnings = append(rep.Warnings, linTimedOut(lin))
	}
}

// latestDumps returns the latest dump block per node and the nodes in
// order, for the final-log checks (checkLatestDumps) and the "only N/M
// servers dumped" warning. A node whose latest block is bad has none: its
// last log state is unknown, and an older block is not its final log.
func (p *parsed) latestDumps() (map[int]*Dump, []int) {
	latest := map[int]*Dump{}
	for _, d := range p.dumps {
		latest[d.Node] = d
	}
	nodes := make([]int, 0, len(latest))
	for n, d := range latest {
		if d.Bad {
			delete(latest, n)
			continue
		}
		nodes = append(nodes, n)
	}
	sort.Ints(nodes)
	return latest, nodes
}

// checkLatestDumps fails closed on the shape of the latest block per node
// (SPEC.md invariant 22), in two distinct shapes, then checks log matching
// across the final dumps:
//
//   - unfinished: no FSM line ended the block. The guest writes the DUMP
//     line, one LOG per entry and the FSM line as separate writes
//     (server.go /dump), but the block is atomic in virtual time: the host
//     fires events (a KILL among them) only between guest steps, and a
//     step ends only when the guest parks in poll_oneoff, which
//     straight-line Fprintf writes never do (host/sim.go, its package
//     comment). So a healthy guest never leaves an unfinished block — the
//     shape means a trace the guest did not write this way (an edited
//     trace, a future guest change) — and the checks below must not read
//     that prefix as the whole log.
//   - incomplete: the block finished, but its LOG lines are not a log the
//     checks can read, by dumpCovers's rule: an index above the snapshot
//     is missing (a hole the snapshot does not cover), an index outside
//     the announced first..last range, or an impossible range. An index
//     at or below snap may be missing (the snapshot covers it), provided
//     snap <= applied: both guests keep that order, so a snap above
//     applied covers nothing (dumpCovers). A hole above the snapshot in a
//     finished block is a real store state, not a cut: store.Entries skips
//     nil slots (raftguest/store) and x2store.Entries skips indices whose
//     GetLog errors (an injected EIO), so the run is inconclusive on that
//     store, never silent and never a violation by itself.
func (p *parsed) checkLatestDumps(latest map[int]*Dump, nodes []int) {
	rep := p.rep
	for _, n := range nodes {
		d := latest[n]
		if d.FSM == "" {
			rep.Unreadable = append(rep.Unreadable, fmt.Sprintf("unfinished dump: n%d announced first=%d last=%d, but no FSM line ended the block", d.Node, d.First, d.Last))
			continue
		}
		if !dumpCovers(d) {
			// The rule the block broke: with snap <= applied (as both guests
			// write) an index at or below snap may be missing; with snap >
			// applied nothing is covered (dumpCovers), and the reason says so.
			rule := fmt.Sprintf("every index above snap=%d must be held, and none outside the range", d.Snap)
			if d.Snap > d.Applied {
				rule = fmt.Sprintf("every index in first..last must be held: snap=%d is above applied=%d, a block the guest does not write", d.Snap, d.Applied)
			}
			rep.Unreadable = append(rep.Unreadable, fmt.Sprintf("incomplete dump: n%d announced first=%d last=%d snap=%d, its LOG lines hold %d indices (%s)", d.Node, d.First, d.Last, d.Snap, len(d.Log), rule))
		}
	}
	for i := 0; i < len(nodes); i++ {
		for j := i + 1; j < len(nodes); j++ {
			a, b := latest[nodes[i]], latest[nodes[j]]
			var common []uint64
			for idx := range a.Log {
				if _, ok := b.Log[idx]; ok {
					common = append(common, idx)
				}
			}
			sort.Slice(common, func(x, y int) bool { return common[x] < common[y] })
			// highest common index where the terms agree
			var top uint64
			for _, idx := range common {
				if a.Log[idx].term == b.Log[idx].term {
					top = idx
				}
			}
			for _, idx := range common {
				if idx > top {
					break
				}
				ea, eb := a.Log[idx], b.Log[idx]
				if ea != eb {
					p.viol(noTime, []ref{{a.Node, a.T}, {b.Node, b.T}}, "log matching: n%d and n%d agree at index %d (t%d) but differ at %d: (t%d,%s) vs (t%d,%s)",
						a.Node, b.Node, top, a.Log[top].term, idx, ea.term, ea.hash, eb.term, eb.hash)
					break
				}
			}
		}
	}
}

// checkCommittedLost checks that each readable dump block holds, at every
// index up to its commit, the command that was applied there. It compares
// two parsed lines, so it reads every checked block, not only the latest
// per node: an older good block of a node whose latest block is bad still
// states a fact (review 1030 P2). Order: sorted by node, within a node from
// its latest checked block back to its first, within a block by index,
// each (index, entry) once per node, so the latest block's violations come
// first and an older block only adds what it shows besides. Each block's
// judgment is lostIn's, which reads that block alone. The violation
// order is part of the verdict text (Summary lists the first three), so no
// map iteration here (SPEC.md, Determinism).
func (p *parsed) checkCommittedLost(checked []*Dump) {
	byNode := map[int][]*Dump{}
	var nodes []int
	for _, d := range checked {
		if byNode[d.Node] == nil {
			nodes = append(nodes, d.Node)
		}
		byNode[d.Node] = append(byNode[d.Node], d)
	}
	sort.Ints(nodes)
	for _, n := range nodes {
		seen := map[lostAt]bool{}
		ds := byNode[n]
		for k := len(ds) - 1; k >= 0; k-- {
			d := ds[k]
			for _, l := range lostIn(d, p.applies) {
				if seen[l] {
					continue
				}
				seen[l] = true
				ap := p.applies[l.idx]
				p.viol(noTime, []ref{{d.Node, d.T}, whoRef(ap.who, ap.t)}, "committed entry lost: n%d log has (t%d,%s) at committed index %d, applied was (t%d,%s)", d.Node, l.e.term, l.e.hash, l.idx, ap.term, ap.hash)
			}
		}
	}
}

// lostAt is one committed entry of a block that differs from what was
// applied at its index: the dedupe key of checkCommittedLost, so one node
// reports each (index, entry) pair once.
type lostAt struct {
	idx uint64 // the committed index
	e   logEnt // the entry the block holds there
}

// lostIn is the judgment of one dump block (SPEC.md invariant 23): the
// entries at an index up to the block's own commit that differ from the
// first APPLY there, in index order. An APPLY is printed for a command
// entry only (hashicorp/raft calls FSM.Apply for LogCommand alone,
// fsm.go:104-107 at 4c8f61a; the etcdraft adapter prints it for a
// non-empty EntryNormal, type 0), so an entry of another type (a noop, a
// configuration) at an applied index differs from what was applied
// whatever its term and hash (verify-raft 2026-12-05 item 2). It reads d and the apply
// table only, so no value of another block (its commit, its entries) can
// enter it (#513 review rounds 5 and 6 B3: the latest, the largest and the
// oldest block's commit each hid or invented a loss).
func lostIn(d *Dump, applies map[uint64]apply) []lostAt {
	idxs := make([]uint64, 0, len(d.Log))
	for idx := range d.Log {
		idxs = append(idxs, idx)
	}
	sort.Slice(idxs, func(x, y int) bool { return idxs[x] < idxs[y] })
	var out []lostAt
	for _, idx := range idxs {
		e := d.Log[idx]
		ap, ok := applies[idx]
		if !ok || idx > d.Commit || (e.typ == "0" && e.term == ap.term && e.hash == ap.hash) {
			continue
		}
		out = append(out, lostAt{idx, e})
	}
	return out
}

// dumpCovers reports whether d.Log is a log the checks can read: exactly
// one entry per index the snapshot does not cover, and no index outside
// the first..last range the DUMP line announces.
//
// The guest derives first and last from the entry slice its /dump walks
// (the first and last entry's index; raftguest/server.go, etcdraft
// main.go) and snap from the store's last snapshot index (0 = none). The
// rule, each part fail closed:
//
//   - every index in max(first, snap+1)..last must be held. A missing one
//     there is a real store state, not a cut (store.Entries skips nil
//     slots, x2store.Entries skips indices whose GetLog errors on an
//     injected EIO), and the checks must not read the rest as the log.
//   - an index in first..snap may be missing. hashicorp/raft on a
//     non-monotonic log store (the guests' stores) leaves that hole after
//     InstallSnapshot: compactLogs deletes only up to
//     min(snap, last-TrailingLogs), so the node's old suffix first..k
//     stays, raft appends from snap+1, and the store holds first..k, a
//     gap k+1..snap, then snap+1..last. The snapshot covers the gap, so
//     it is not a lost entry.
//   - snap >= last: every index in first..last may be missing, the same
//     rule with an empty required range. A node that restored a snapshot
//     and got nothing after it holds only its old suffix (first..k with
//     k <= snap), all under the snapshot; raft produces that shape, so it
//     is not refused as impossible.
//   - snap > applied: no index is covered. Both guests keep
//     snap <= applied (hashicorp/raft snapshots at the applied index, so
//     last_snapshot_index <= applied_index; etcdraft sets applied = snap
//     on restore and snapIdx = idx at an applied idx, adapters/etcdraft
//     main.go), so snap > applied is a block the guest does not write,
//     and its snap is not trusted to cover a hole: every index in
//     first..last must be held, as with snap = 0. A full log needs no
//     cover, so it stays readable.
//   - snap = 0 is no snapshot: every index in first..last must be held.
//   - an index outside first..last is a format disagreement, as are an
//     impossible range (last < first, or entries with first=0 last=0) and
//     an empty log announcing a nonzero range, whatever snap says (the
//     guest derives first and last from a nonempty entry slice). An empty
//     log announces first=0 last=0 and prints no LOG line (log indexes
//     start at 1, so index 0 is not part of any range).
func dumpCovers(d *Dump) bool {
	if d.Last == 0 || d.Last < d.First {
		return d.First == 0 && len(d.Log) == 0
	}
	if len(d.Log) == 0 {
		return false // an empty log announcing a nonzero range, whatever snap says
	}
	// outside: an index the DUMP line did not announce.
	for idx := range d.Log {
		if idx < d.First || idx > d.Last {
			return false
		}
	}
	for idx := d.First; idx <= d.Last; idx++ {
		if d.Snap > 0 && d.Snap <= d.Applied && idx <= d.Snap {
			continue // at or below a snapshot the node applied to: covered, may be missing
		}
		if _, ok := d.Log[idx]; !ok {
			return false
		}
	}
	return true
}

// accounts reports whether the dump block d accounts for the acked command
// want at log index idx: it holds an entry there that is not a stale entry
// checkAckedDumps excuses (staleExcused: what any other entry is, is
// checkAckedDumps's job, which flags it), or the node's snapshot covers idx,
// by dumpCovers's cover rule: a snapshot the node applied to (snap > 0 and
// snap <= applied) at or above idx. An excused stale entry is no account:
// it is legal because it is not the write, so it cannot hold the write
// (verify-raft 2026-12-05 item 1: a stale (5,t1) on the one node that kept
// index 5 hid an acked write lost on every node). A trailing-log truncation
// alone (first > idx with snap < idx) is no account. It reads d, idx and the
// ack (want, ackTerm, haveTerm) only, like lostIn.
func accounts(d *Dump, idx uint64, want string, ackTerm uint64, haveTerm bool) bool {
	if _, ok := d.Log[idx]; ok && !staleExcused(d, idx, want, ackTerm, haveTerm) {
		return true
	}
	return d.Snap > 0 && d.Snap <= d.Applied && idx <= d.Snap
}

// anyAccounts reports whether any of the dumps accounts for the ack at idx.
func anyAccounts(ds []*Dump, idx uint64, want string, ackTerm uint64, haveTerm bool) bool {
	for _, d := range ds {
		if accounts(d, idx, want, ackTerm, haveTerm) {
			return true
		}
	}
	return false
}

// finalDumps returns, in nodes order, the latest block per node that is final
// evidence for the acked op o (readable: finished, an FSM line ended it;
// whole, dumpCovers; and later than the ack, d.T > o.Ret: a dump older than
// the ack states the store from before it), and held, the count of finished,
// whole blocks whatever their time. A block older than the ack is held and
// not readable. A latest block that is bad is not in latest (latestDumps).
func finalDumps(o *Op, latest map[int]*Dump, nodes []int) (readable []*Dump, held int) {
	for _, n := range nodes {
		d := latest[n]
		if d.FSM == "" || !dumpCovers(d) {
			continue
		}
		held++
		if d.T > o.Ret {
			readable = append(readable, d)
		}
	}
	return readable, held
}

// dumpRefs are the refs of the dumps, one per block: its node and the
// virtual ns of its DUMP line.
func dumpRefs(ds []*Dump) []ref {
	refs := make([]ref, len(ds))
	for i, d := range ds {
		refs[i] = ref{d.Node, d.T}
	}
	return refs
}

// dumpText lists the dumps for the violation text, in order: "n0 last=0
// snap=0, n1 last=0 snap=0".
func dumpText(ds []*Dump) string {
	parts := make([]string, len(ds))
	for i, d := range ds {
		parts[i] = fmt.Sprintf("n%d last=%d snap=%d", d.Node, d.Last, d.Snap)
	}
	return strings.Join(parts, ", ")
}

// checkAckedEverywhere is the rule "acked write lost everywhere" (SPEC.md
// invariant 8): an acknowledged write whose index no readable final dump
// accounts for, when a quorum of readable final dumps exists. checkAckedDumps
// judges each dump that holds the index and skips one that lacks it, so a
// write lost on every store at once (the WAL never fsynced, then a power
// loss on every node) was silent.
//
// Readable is finalDumps's: the node's latest block, finished, whole, and
// later than the ack. An account is accounts's: an entry there that is not
// a stale one checkAckedDumps excuses, or a snapshot that covers the index. The quorum is q = servers/2 + 1. Why a
// quorum is enough: an ack means the entry was stored on a majority, any two
// majorities share a node, and a correct node removes a committed entry only
// by compaction up to its snapshot index, which then covers it. So in a
// correct run every quorum of final dumps has a member that holds the acked entry
// at the index or covers it (the guests have no membership change).
//
// Per op, the ops checkAckedWrites judges (an ok put with an index, past the
// op, index and every-index gates, so a refused line on either side of the
// join stays the gates' "not decided"):
//
//   - no finished, whole block at all (held == 0): nothing new; CheckWith's
//     0/M warning or NoEvidence already says the run has no final evidence.
//   - a readable dump accounts: silent.
//   - none does, fewer than q readable: not judged. A latest block that is
//     bad, unfinished or incomplete is in Unreadable already (the parse,
//     checkLatestDumps). A node without a block, or one whose block is older
//     than the ack, is not: a warning once per run, naming the fewest final
//     logs one of these writes had. Every block older than the ack (held,
//     none readable) is that state too, and the warning reads "only 0/M":
//     CheckWith's 0/M warning counts blocks, not their time, so this rule's
//     is the only line. A warning, not inconclusive: two nodes down at the
//     end with a lagging third is a correct run (plan risk 4).
//   - none does, at least q readable, log table tainted: the refused line
//     may be the LOG line that held the entry, so Unreadable "... not
//     decided", once per run (checkAckedDumps's undecided/told idiom).
//   - none does, at least q readable: a violation per op, naming each
//     readable dump (node, last index, snapshot index).
//
// Amnesia tag (amnesia.go): the refs are the honest nodes' dumps, those
// with no amnesiac boot before them, when they are a quorum on their own: a
// loss that two honest final logs show is not excused by a wiped node's.
// Otherwise every readable dump, so the tag names the boots that may explain
// it. The ack is no ref: the ack is a fact with or without a boot.
//
// Order: ops in p.order, dumps in nodes order; no map iteration (SPEC.md,
// Determinism).
func (p *parsed) checkAckedEverywhere(latest map[int]*Dump, nodes []int, servers int, loggedTerm map[uint64]map[string]uint64) {
	q := servers/2 + 1
	undecided, told := why(p.t.logged), false
	unjudged, fewest := 0, 0 // acked writes under a quorum of final logs, and the fewest readable dumps one of them had
	for _, id := range p.order {
		o := p.ops[id]
		if !o.Put || o.Status != "ok" || o.Index == 0 {
			continue
		}
		if _, tainted := p.opTaint[o.ID]; tainted {
			continue
		}
		if _, tainted := p.idxTaint[o.Index]; tainted {
			continue
		}
		if p.anyIdx != "" {
			continue
		}
		readable, held := finalDumps(o, latest, nodes)
		want := CmdHash(o.Key, o.Val)
		ackTerm, haveTerm := p.ackTerm(o, want, loggedTerm)
		if held == 0 || anyAccounts(readable, o.Index, want, ackTerm, haveTerm) {
			continue
		}
		if len(readable) < q {
			if len(latest) < servers || len(readable) < held {
				if unjudged == 0 || len(readable) < fewest {
					fewest = len(readable)
				}
				unjudged++
			}
			continue
		}
		if undecided != "" {
			if !told {
				told = true
				p.rep.Unreadable = append(p.rep.Unreadable, fmt.Sprintf("acked write at index %d not decided: no final log holds it, and %s", o.Index, undecided))
			}
			continue
		}
		refs := dumpRefs(readable)
		var honest []ref
		for _, r := range refs {
			if p.am.tagFor(r) == "" {
				honest = append(honest, r)
			}
		}
		if len(honest) >= q {
			refs = honest
		}
		p.viol(noTime, refs, "acked write lost everywhere: %s=%s acknowledged at index %d, but none of %d final logs holds index %d and no snapshot covers it (%s)",
			o.Key, o.Val, o.Index, len(readable), o.Index, dumpText(readable))
	}
	if unjudged > 0 {
		p.rep.Warnings = append(p.rep.Warnings, fmt.Sprintf("%d acked writes not judged for total loss: only %d/%d final logs", unjudged, fewest, servers))
	}
}

// checkLeaderCompleteness is the rule "leader completeness" (SPEC.md
// invariant 8): an index that was applied is stored by some node at a
// term above its bound B with another entry. The first APPEND at (index,
// term) is a violation when the index was applied, term > B and the
// stored entry differs from the applied one (another log type, or another
// command hash). B is the highest APPEND term the trace shows before the
// index's first APPLY (parsed.applyBound, set by parseEntry). Text:
// "leader completeness: index 66 applied as (t2,ccc91951) by n1.0, then
// stored as (t3,1/811c9dc5) by n2.1"; refs: the APPLY and the APPEND.
//
// Why term > B is sound. Let tc be the term whose leader first committed
// the index. Committing needs an entry of term tc stored on a majority,
// and a store prints APPEND inside StoreLogs, so an APPEND of term tc
// precedes every APPLY of the index: B >= tc. Leader Completeness: every
// leader of a term above tc holds the index's committed entry, so no
// entry (index, t') with t' > tc is ever created. Hence t' > B is a
// violation on any node, any restart. The spec's t' > t (the APPLY's
// term) is false on a legal run: Figure 8 of the raft paper plus a stale
// leader stores (i, t3) after (i, t2) was applied. term > B also means
// the APPEND comes after the APPLY in the trace (every APPEND before the
// APPLY has a term <= B), so the pass compares no times, and equal
// timestamps cannot matter.
//
// The rule is keyed by index, not by node or incarnation: Leader
// Completeness is a cluster property, and who is read for the text and
// the amnesia tag only. The first APPLY of an index fixes its bound; a
// restarted node's second APPLY of the same entry never moves it, and a
// restarted node prints no APPEND for the entries it recovers (STORE).
//
// Fail closed: with the log table tainted a refused APPEND may be the
// line that raises B; a refused APPLY at the index may be the first one
// that fixes it; a refused line naming no index may be either. A
// would-be violation is then Unreadable ("leader completeness at index N
// not decided: ..."), once per run (lNotDecided): never silent, never a
// violation.
//
// Order: the keys of p.appends sorted by (index, term), so one index's
// violations come in term order and three nodes storing one entry give
// one violation (the first APPEND per (index, term)); no map iteration
// reaches a text (SPEC.md, Determinism).
func (p *parsed) checkLeaderCompleteness() {
	keys := make([][2]uint64, 0, len(p.appends))
	for k := range p.appends {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i][0] != keys[j][0] {
			return keys[i][0] < keys[j][0]
		}
		return keys[i][1] < keys[j][1]
	})
	told := false
	for _, k := range keys {
		ap, applied := p.applies[k[0]]
		a := p.appends[k]
		if !applied || k[1] <= p.applyBound[k[0]] || a.hash == "0/"+ap.hash {
			continue
		}
		if w := p.lNotDecided(k[0]); w != "" {
			if !told {
				told = true
				p.rep.Unreadable = append(p.rep.Unreadable, fmt.Sprintf("leader completeness at index %d not decided: %s", k[0], w))
			}
			continue
		}
		p.viol(noTime, []ref{whoRef(ap.who, ap.t), whoRef(a.who, a.t)}, "leader completeness: index %d applied as (t%d,%s) by %s, then stored as (t%d,%s) by %s",
			k[0], ap.term, ap.hash, ap.who, a.term, a.hash, a.who)
	}
}

// lNotDecided is why "leader completeness" cannot judge idx: the first of
// a tainted log table (a refused APPEND may be the line that raises the
// bound), a refused APPLY naming idx (it may be the first APPLY, the one
// that fixes the bound) and a refused line naming no index (either);
// "" = the rule can judge idx.
func (p *parsed) lNotDecided(idx uint64) string {
	if w := why(p.t.logged); w != "" {
		return w
	}
	if l, tainted := p.idxTaint[idx]; tainted {
		return "a refused line may be the missing fact: " + l
	}
	if p.anyIdx != "" {
		return "a refused line may be the missing fact: " + p.anyIdx
	}
	return ""
}

// countClientOps sets rep.ClientOps (raft history ops with an outcome + the kit's client ops) and returns the
// virtual ns of the first counted op's invocation (math.MaxInt64: none). It is a method so that the corpus
// tests (corpus_test.go) run this code on a rebuilt Report, not a copy of its rule.
func (rep *Report) countClientOps(k *KitReport) (firstCall int64) {
	firstCall = k.FirstOp
	rep.ClientOps = k.ClientOps
	for _, o := range rep.History {
		firstCall = min(firstCall, o.Call)
		if o.Status != "" {
			rep.ClientOps++
		}
	}
	return firstCall
}

// kvIn is a porcupine input: one put or get on the KV model.
type kvIn struct {
	put      bool   // true: put; false: get
	key, val string // val: written value; "" for a get
}

// NoPrune disables Prune (to compare verdicts against the unpruned search).
var NoPrune = false

// LinTimeout is porcupine's wall-clock budget for each key of the raft
// history (the keys are checked concurrently, so it bounds the whole check).
// A key that runs out is Unknown: the warning "linearizability check timed
// out on U/K keys", which makes the run inconclusive (Report.Inconclusive)
// unless another check found a violation. Tests shrink it.
var LinTimeout = 20 * time.Second

// Inconclusive lists why the checks could not decide this run: porcupine ran
// out of time on some key (Lin.Unknown), the invariant kit could not read or
// decide part of the trace, part of the trace itself was unreadable
// (Unreadable: a client line that does not parse, an acknowledged put
// without its index, an incomplete dump), or the run was vacuous (Vacuous:
// no workload ran), or a run that is not vacuous left the raft checks
// nothing to judge (NoEvidence: no acknowledged op, or no server's log),
// or a host bound ended a guest (HostBound, last). Such a
// run is neither clean nor a pass. The
// list can be non-empty for a run with violations too (another key or check
// decided it); callers rank violations first.
func (r *Report) Inconclusive() []string {
	var w []string
	switch {
	case len(r.Lin.Unknown) > 0:
		w = append(w, fmt.Sprintf("%s (porcupine, %v of wall time)", linTimedOut(r.Lin), LinTimeout))
	// Belt and braces: unreachable through Check today (linCombine
	// records every Unknown key); pinned by TestInconclusivePorcupineTimeout.
	case r.Linearizable == porcupine.Unknown:
		w = append(w, fmt.Sprintf("linearizability check timed out (porcupine, %v of wall time)", LinTimeout))
	}
	if r.Kit != nil {
		w = append(w, r.Kit.Warnings...)
	}
	if r.Liveness != nil {
		w = append(w, r.Liveness.Inconclusive...)
	}
	return append(append(append(append(w, r.Unreadable...), r.Vacuous...), r.NoEvidence...), r.HostBound...)
}

// linTimedOut is the warning for the keys of l porcupine could not decide.
func linTimedOut(l LinResult) string {
	return fmt.Sprintf("linearizability check timed out on %d/%d keys: %s", len(l.Unknown), l.Keys, strings.Join(first(l.Unknown, 5), " "))
}

// Prune rewrites a KV history into one with the same linearizability verdict
// that porcupine searches much faster. It only touches indeterminate writes,
// the ones whose Return is pending (+inf):
//
//  1. A pending write whose value no read returns is dropped. If the rest is
//     linearizable, appending the write at the end of that order is valid (its
//     interval is open to +inf and nothing observes its value). Conversely,
//     removing it from a valid order leaves every read's last preceding write
//     unchanged, because a read placed between it and the next write on its key
//     would have returned its value.
//  2. A pending write whose key/value is written exactly once and is returned
//     by some reads gets Return = the earliest Return among those reads. In
//     every valid order it precedes each read that saw it, so its
//     linearization point is already before that time: the tighter interval
//     admits no new orders and loses none. Porcupine orders calls before
//     returns at equal timestamps, so ties stay concurrent. Rule 2 never
//     applies to the value "": the model's initial state is "", so a read of
//     "" need not have seen the write.
//
// Without this, a run with tens of indeterminate writes makes them concurrent
// with every later operation and porcupine hits its 20 s budget (Unknown).
func Prune(h []porcupine.Operation, pending int64) []porcupine.Operation {
	type kvKey struct {
		k string // key
		v string // value written or read
	}
	writes := map[kvKey]int{}
	firstRead := map[kvKey]int64{}
	for _, o := range h {
		in := o.Input.(kvIn)
		if in.put {
			writes[kvKey{in.key, in.val}]++
			continue
		}
		kk := kvKey{in.key, o.Output.(string)}
		if r, ok := firstRead[kk]; !ok || o.Return < r {
			firstRead[kk] = o.Return
		}
	}
	out := make([]porcupine.Operation, 0, len(h))
	for _, o := range h {
		in := o.Input.(kvIn)
		if !in.put || o.Return != pending {
			out = append(out, o)
			continue
		}
		kk := kvKey{in.key, in.val}
		r, seen := firstRead[kk]
		if !seen {
			continue // rule 1
		}
		if in.val != "" && writes[kk] == 1 && r < o.Return && r >= o.Call {
			o.Return = r // rule 2
		}
		out = append(out, o)
	}
	return out
}

var kvModel = porcupine.Model{
	Partition: func(h []porcupine.Operation) [][]porcupine.Operation {
		by := map[string][]porcupine.Operation{}
		var keys []string
		for _, o := range h {
			k := o.Input.(kvIn).key
			if _, ok := by[k]; !ok {
				keys = append(keys, k)
			}
			by[k] = append(by[k], o)
		}
		sort.Strings(keys)
		out := make([][]porcupine.Operation, 0, len(keys))
		for _, k := range keys {
			out = append(out, by[k])
		}
		return out
	},
	Init: func() any { return "" },
	Step: func(state, input, output any) (bool, any) {
		in := input.(kvIn)
		if in.put {
			return true, in.val
		}
		return output.(string) == state.(string), state
	},
	Equal: func(a, b any) bool { return a == b },
	DescribeOperation: func(input, output any) string {
		in := input.(kvIn)
		if in.put {
			return fmt.Sprintf("put(%s,%s)", in.key, in.val)
		}
		return fmt.Sprintf("get(%s)->%q", in.key, output)
	},
}
