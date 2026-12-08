package checker

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// taint records which derived tables a refused line may have left
// incomplete (SPEC.md invariant 22). Each field holds the first refused
// line that may have stated a fact of that table, "" = the table is whole.
// A check that turns the absence of a fact into a violation consults the
// table it reads first, and reports Unreadable instead when it is tainted.
// Every refused line goes through one of the refuse methods below, each of
// which names its tables: there is no way to record a refusal without
// choosing them.
type taint struct {
	history string // the client history: an op or a completion may be missing
	applies string // the apply table: an APPLY may be missing
	logged  string // the log table (APPEND, LOG, FSM, DUMP) and the leader and chain lines
}

// record appends the refusal to rep.Unreadable and marks each table in
// tabs whose first refusal this is.
func (t *taint) record(rep *Report, reason, line string, tabs ...*string) {
	rep.Unreadable = append(rep.Unreadable, reason+": "+line)
	for _, tab := range tabs {
		if *tab == "" {
			*tab = line
		}
	}
}

// refuseHistory refuses a client line: the history may lack the op or the
// completion it states.
func (t *taint) refuseHistory(rep *Report, reason, line string) {
	t.record(rep, reason, line, &t.history)
}

// refuseApplies refuses an APPLY line.
func (t *taint) refuseApplies(rep *Report, reason, line string) {
	t.record(rep, reason, line, &t.applies)
}

// refuseLogged refuses an APPEND, LOG, FSM, DUMP, LEADER or CHAIN line.
func (t *taint) refuseLogged(rep *Report, reason, line string) {
	t.record(rep, reason, line, &t.logged)
}

// refuseAll refuses a line whose header does not parse: its body may be
// any fact of any table.
func (t *taint) refuseAll(rep *Report, reason, line string) {
	t.record(rep, reason, line, &t.history, &t.applies, &t.logged)
}

// why names the first refused line among the tables, "" = none tainted.
func why(tabs ...string) string {
	for _, l := range tabs {
		if l != "" {
			return "a refused line may be the missing fact: " + l
		}
	}
	return ""
}

// parsed is the parse of one raft trace: the derived tables the checks
// read, and the parse's own state.
type parsed struct {
	rep           *Report             // the report the parse fills (Unreadable, counters, in-line violations)
	t             taint               // the tables a refused line may have left incomplete
	am            *amnesia            // amnesiac boots, for the violation tags
	ops           map[int]*Op         // client op by id
	opTaint       map[int]string      // op id -> the first refused H line that names it (SPEC.md invariant 22): the op's joins are undecided
	idxTaint      map[uint64]string   // log index -> the first refused APPLY line that names it (SPEC.md invariant 22): the joins at that index are undecided
	anyIdx        string              // the first refused line that names no index (one trace.Parse refuses, whatever it holds, or a refused APPLY whose index is at no known field or does not parse), "" = none: the joins at every index are undecided
	order         []int               // op ids in invocation order
	applies       map[uint64]apply    // first APPLY per log index
	appends       map[[2]uint64]apply // first APPEND per (index, term)
	applyBound    map[uint64]uint64   // log index -> maxAppendTerm at its first APPLY: the rule "leader completeness" bound B, the highest APPEND term the trace shows before that APPLY; absent = the index was never applied
	chains        map[uint64]apply    // first CHAIN head per index
	seenConflict  map[[2]uint64]bool  // (index, term) already reported as a log matching conflict
	leaderAt      map[uint64]int64    // raft term -> virtual ns of rep.Leaders[term]'s LEADER line
	dumps         []*Dump             // every DUMP block, in trace order
	cur           map[int]*Dump       // the open DUMP block per node; nil = none
	last          int64               // virtual ns of the last guest line
	dumpAsked     bool                // the client printed a DUMPREQ line: it asked the servers for their final logs (raftguest/workload)
	maxAppendTerm uint64              // the highest term of the APPEND lines parsed so far (count of terms, running; a refused APPEND does not raise it); 0 = no APPEND parsed
}

// viol raises a raft safety or client-history violation whose evidence is
// refs; one whose evidence names a node after its amnesiac boot
// (amnesia.go) carries the tag. nil refs: never tagged. at is the virtual
// time of the trace line that completes it, or noTime (violationAt).
func (p *parsed) viol(at time.Duration, refs []ref, f string, a ...any) {
	p.rep.Violations = append(p.rep.Violations, violationAt(at, "%s%s", fmt.Sprintf(f, a...), p.am.tagFor(refs...)))
}

// raftVerb is the first field of every raft line the parse reads.
var raftVerb = map[string]bool{"H": true, "LEADER": true, "APPEND": true, "APPLY": true, "CHAIN": true, "DUMP": true, "LOG": true, "FSM": true}

// parseTrace reads every line of trace into the derived tables.
func parseTrace(trace []byte, servers int, rep *Report) *parsed {
	p := &parsed{rep: rep, am: newAmnesia(servers), ops: map[int]*Op{}, opTaint: map[int]string{}, idxTaint: map[uint64]string{},
		applies: map[uint64]apply{}, appends: map[[2]uint64]apply{}, applyBound: map[uint64]uint64{}, chains: map[uint64]apply{},
		seenConflict: map[[2]uint64]bool{}, leaderAt: map[uint64]int64{}, cur: map[int]*Dump{}}
	for _, line := range strings.Split(string(trace), "\n") {
		pre, msg, guest, ok, hasBar := splitGuest(line)
		if !guest {
			p.am.hostLine(line)
			continue
		}
		if !ok {
			// trace.Parse refuses every line that is neither a host line
			// nor a guest line exactly as host/sim.go tracef prints them
			// (route.go): a time that is not "<digits>.<9 digits>", a
			// node name that is not "n<N>.<inc>", padding of the wrong
			// width, a " | " that is not at the exact position, a first
			// word that is not a host word. It is refused whatever it
			// holds: a raft verb, "CLIENT DONE", a "raft:" role or
			// incarnation line, "panic:", "FATAL", any other text or
			// none. Any of them may state a fact a check reads, of any
			// node at any time (#513 review round 9 B1, round 10 B1: a
			// dropped CLIENT DONE, "raft:" or APPLY line made a violation,
			// or hid one): every table is incomplete, and every index is
			// undecided (gateEveryIndex) — nothing of the line's own text
			// is read, so no property of that text can narrow the gate
			// (#513 review round 12 B1, round 13: a second string test of
			// the line drifted from Parse's and two narrowings of it
			// survived). The reason still tells the two shapes apart by
			// Parse's own result (hasBar): a line with a " | " looks
			// like a guest line whose prefix is damaged.
			reason := "guest line with a malformed time or node prefix"
			if !hasBar {
				reason = "trace line that is neither a host nor a guest line"
			}
			p.t.refuseAll(rep, reason, line)
			p.gateEveryIndex(line)
			continue
		}
		f := strings.Fields(msg)
		t := pre.t
		p.last = t
		if len(f) == 0 {
			continue
		}
		p.am.guestLine(pre.node, pre.inc, pre.who, t, f)
		switch {
		case pre.node == servers && f[0] == "H":
			rep.RaftLines = true
			p.parseClient(f, line, t)
		case pre.node == servers && f[0] == "DUMPREQ":
			p.dumpAsked = true // 0/M dumped after a request is NoEvidence (SPEC.md invariant 22)
		case pre.node != servers:
			p.parseServer(f, msg, line, pre.node, pre.who, t)
		}
	}
	return p
}

// gateEveryIndex enters a line trace.Parse refused in the every-index gate
// (SPEC.md invariant 22, anyIdx): the line is not read at all, so
// whatever it holds may be the first APPLY of any index, and a join that
// read the tables would read the next APPLY in its place (#513 review
// round 5 B1, round 12 B1). The first such line is the one named.
func (p *parsed) gateEveryIndex(line string) {
	if p.anyIdx == "" {
		p.anyIdx = line
	}
}

// taintIndex enters a refused APPLY line in the index gate (SPEC.md
// invariant 22): the apply table keeps the first APPLY per index, so the
// refused line may be the index's first APPLY, and the acked-write check
// would compare the ack with the next one in its place (#513 review round 5
// B1: a refused APPLY made a later APPLY with another hash the one an ack
// was compared with). It reads only lines trace.Parse accepted, whose prefix
// names a real node and time: a line trace.Parse refuses gates every index
// instead (gateEveryIndex). Only a line that keeps the APPLY field count
// has its index at f[1], so only such a line whose f[1] parses taints
// that one index. A line refused for its field count (a field deleted,
// inserted or merged: review round 6 B1, "APPLY 53 <hash>" or
// "APPLY 9 5 3 <hash>") has its index at an unknown field, and one whose
// f[1] does not parse names none, so either may be the first APPLY of any
// index: it taints every index (anyIdx). The first refused line per index,
// and the first for anyIdx, is the one named. Other raft lines move no
// join: the acked-write legs read no APPEND, CHAIN or LEADER line but
// through the log-table guard, and a refused LOG line makes its dump
// block bad (read by no check).
func (p *parsed) taintIndex(f []string, line string) {
	if len(f) == 0 || f[0] != "APPLY" {
		return
	}
	var idx uint64
	ok := false
	if lineShapes["APPLY"].refused(f) == "" {
		idx, ok = uparse(f[1])
	}
	switch {
	case ok:
		if _, seen := p.idxTaint[idx]; !seen {
			p.idxTaint[idx] = line
		}
	case p.anyIdx == "":
		p.anyIdx = line
	}
}

// parseClient reads one client "H" line. Fail closed (SPEC.md invariant
// 22): every H line the parse cannot fully account for is refused, which
// taints the history, never a silent drop. Each H line is one Fprintf to
// the guest's unbuffered stdout (workload emit), so a kill lands between
// whole lines: a malformed line is not a cut but a format the checker does
// not know (a guest change or an edited trace), and the run says so. Each
// line type has one field-count rule (lineShapes), and every number parses
// base 10 (uparse, iparse).
//
// A refusal after the op id parses also taints that op (opTaint): the
// refused line may be the op's own, so an accepted line may have taken its
// slot, and every join of the op is undecided (checkAckedWrites).
//
// It is one switch over the verbs, over 80 lines (R16): the verb's shape,
// id and value rules sit beside the branch that reads them.
func (p *parsed) parseClient(f []string, line string, t int64) {
	id, named := 0, false // named: f[2] parsed, so a refusal names op id
	refuse := func(reason string) {
		p.t.refuseHistory(p.rep, reason, line)
		if _, seen := p.opTaint[id]; named && !seen {
			p.opTaint[id] = line
		}
	}
	if r := lineShapes["H"].refused(f); r != "" {
		refuse(r)
		return
	}
	var ok bool
	if id, ok = iparse(f[2]); !ok {
		refuse("client line with an unparsable op id")
		return
	}
	named = true
	switch f[1] {
	case "inv":
		// A fresh id, a known kind, and the server's name n<N>.
		if r := lineShapes["H inv"].refused(f); r != "" {
			refuse(r)
			return
		}
		if _, dup := p.ops[id]; dup {
			refuse(fmt.Sprintf("duplicate invocation of op id %d", id))
			return
		}
		proc, ok := iparse(f[3])
		switch {
		case !ok:
			refuse("client line with an unparsable process id")
			return
		case f[4] != "put" && f[4] != "get":
			refuse("invocation of an unknown op kind")
			return
		case !reNode.MatchString(f[7]):
			refuse("invocation with a malformed server name")
			return
		}
		o := &Op{ID: id, Proc: proc, Put: f[4] == "put", Key: f[5], Call: t, Ret: -1, Node: f[7]}
		if o.Put {
			o.Val = f[6]
		} else {
			o.Mode = f[6]
		}
		p.ops[id] = o
		p.order = append(p.order, id)
	case "ok":
		o := p.ops[id]
		switch {
		case o == nil:
			refuse(fmt.Sprintf("completion of an unknown op id %d", id))
			return
		case o.Status != "":
			refuse(fmt.Sprintf("duplicate completion of op id %d", id))
			return
		}
		// Both guests reply "ok <index>" with the applied index (>= 1) for
		// a put, "ok <index> <value|->" for a get (0 is legal there: a
		// barrier or read-index reply). The acked-write checks key on a
		// put's index, so an ack without a usable one is unchecked: the run
		// is inconclusive, never clean. A put's ack still counts as an
		// acknowledged write (round 1); a get's does not count until its
		// index and value parse, else the read would be recorded as
		// returning "" — a fabricated violation.
		if o.Put {
			o.Ret, o.Status = t, "ok"
			g := f
			if len(g) == 5 && g[4] == "-" {
				g = g[:4] // the etcd/raft guest acks a put "ok <index> -" (adapters/etcdraft/main.go:414)
			}
			if r := lineShapes["H ok put"].refused(g); r != "" {
				refuse(r)
				return
			}
			idx, ok := uparse(f[3])
			switch {
			case !ok:
				refuse("put acknowledged with an unparsable index")
			case idx == 0:
				refuse("put acknowledged at raft index 0")
			default:
				o.Index = idx
			}
			return
		}
		if r := lineShapes["H ok get"].refused(f); r != "" {
			refuse(r)
			return // the read's result stays unknown
		}
		idx, ok := uparse(f[3])
		if !ok {
			refuse("client line with an unparsable index")
			return
		}
		o.Ret, o.Status, o.Index = t, "ok", idx
		if f[4] != "-" {
			o.Val = f[4]
		}
	case "fail", "info":
		if r := lineShapes["H "+f[1]].refused(f); r != "" {
			refuse(r)
			return
		}
		if f[1] == "info" {
			if _, ok := uparse(f[3]); !ok {
				refuse("indeterminate completion with an unparsable status")
				return
			}
		}
		o := p.ops[id]
		switch {
		case o == nil:
			refuse(fmt.Sprintf("completion of an unknown op id %d", id))
		case o.Status != "":
			refuse(fmt.Sprintf("duplicate completion of op id %d", id))
		default:
			o.Ret, o.Status = t, f[1]
		}
	default:
		refuse("client line with an unknown verb " + strconv.Quote(f[1]))
	}
}

// parseServer reads one server line: LEADER, APPEND, APPLY and CHAIN here,
// the dump block's DUMP, LOG and FSM in parseDump. Any other line (the
// guest's own output) is no raft fact and is skipped.
func (p *parsed) parseServer(f []string, msg, line string, node int, who string, t int64) {
	rep := p.rep
	switch f[0] {
	case "LEADER", "APPEND", "APPLY", "CHAIN", "LOG", "FSM":
		rep.RaftLines = true
		// One field-count rule per line type (lineShapes). A line that
		// breaks it while the node's dump block is open makes the block bad
		// (the block is atomic, so only its LOG and FSM lines are written
		// there).
		if r := lineShapes[f[0]].refused(f); r != "" {
			if f[0] == "APPLY" {
				p.t.refuseApplies(rep, r, line)
			} else {
				p.t.refuseLogged(rep, r, line)
			}
			p.taintIndex(f, line)
			if d := p.cur[node]; d != nil {
				d.Bad = true
			}
			return
		}
	case "DUMP":
		rep.RaftLines = true
	}
	refuse := func(reason string) { p.t.refuseLogged(rep, reason, line) }
	switch f[0] {
	case "LEADER":
		term, ok := uparse(f[1])
		if !ok {
			refuse("server line with an unparsable term")
			return
		}
		if prev, ok := rep.Leaders[term]; ok {
			if prev == who {
				break // the same leader announced twice is one leader
			}
			p.viol(noTime, []ref{whoRef(prev, p.leaderAt[term]), whoRef(who, t)}, "election safety: term %d won by %s and %s", term, prev, who)
		} else {
			rep.Leaders[term], p.leaderAt[term] = who, t
		}
	case "APPEND", "APPLY":
		p.parseEntry(f, line, who, t)
	case "CHAIN":
		// FSM hash chain (etcd/raft guest): the chain head after applying
		// index i is the same on every node and incarnation.
		idx, ok := uparse(f[1])
		switch {
		case !ok:
			refuse("server line with an unparsable index")
			return
		case !isHex(f[2]):
			refuse("server line with a malformed chain head")
			return
		}
		if prev, ok := p.chains[idx]; !ok {
			p.chains[idx] = apply{hash: f[2], who: who, t: t}
		} else if prev.hash != f[2] {
			p.viol(noTime, []ref{whoRef(prev.who, prev.t), whoRef(who, t)}, "state machine chain: head after index %d is %s on %s but %s on %s", idx, prev.hash, prev.who, f[2], who)
		}
	case "DUMP", "LOG", "FSM":
		p.parseDump(f, msg, line, node, t)
	}
}

// parseEntry reads an APPEND or APPLY line: one log entry stored or
// applied by a node. A refused APPEND taints the log table, a refused APPLY
// the apply table and its index (taintIndex).
func (p *parsed) parseEntry(f []string, line, who string, t int64) {
	rep := p.rep
	refuse := func(reason string) { p.t.refuseLogged(rep, reason, line) }
	refuseApply := func(reason string) { p.t.refuseApplies(rep, reason, line); p.taintIndex(f, line) }
	switch f[0] {
	case "APPEND":
		// Log Matching holds for every entry ever stored, committed or not:
		// one (index, term) means one entry.
		idx, okIdx := uparse(f[1])
		term, okTerm := uparse(f[2])
		_, okType := uparse(f[3])
		switch {
		case !okIdx || !okTerm:
			refuse("server line with an unparsable index or term")
			return
		case !okType:
			refuse("server line with an unparsable log type")
			return
		case !isHex(f[4]):
			refuse("server line with a malformed entry hash")
			return
		}
		// Every parsed APPEND raises the running maximum that the first
		// APPLY of an index records as its bound (checkLeaderCompleteness).
		p.maxAppendTerm = max(p.maxAppendTerm, term)
		key := [2]uint64{idx, term}
		a := apply{term, f[3] + "/" + f[4], who, t}
		if prev, ok := p.appends[key]; !ok {
			p.appends[key] = a
		} else if prev.hash != a.hash && !p.seenConflict[key] {
			p.seenConflict[key] = true
			p.viol(time.Duration(t), []ref{whoRef(prev.who, prev.t), whoRef(who, t)}, "log matching: entry (index %d, term %d) stored as type/hash %s by %s and %s by %s",
				key[0], key[1], prev.hash, prev.who, a.hash, a.who)
		}
	case "APPLY":
		idx, okIdx := uparse(f[1])
		term, okTerm := uparse(f[2])
		switch {
		case !okIdx || !okTerm:
			refuseApply("server line with an unparsable index or term")
			return
		case !isHex(f[3]):
			refuseApply("server line with a malformed entry hash")
			return
		}
		a := apply{term, f[3], who, t}
		if prev, ok := p.applies[idx]; !ok {
			p.applies[idx] = a
			p.applyBound[idx] = p.maxAppendTerm // the first APPLY fixes the bound; a later APPLY never moves it
		} else if prev.term != a.term || prev.hash != a.hash {
			p.viol(noTime, []ref{whoRef(prev.who, prev.t), whoRef(who, t)}, "state machine safety: index %d applied as (t%d,%s) by %s and (t%d,%s) by %s",
				idx, prev.term, prev.hash, prev.who, a.term, a.hash, a.who)
		}
		rep.MaxIndex = max(rep.MaxIndex, idx)
	}
}

// parseDump reads the DUMP, LOG and FSM lines of a node's end-of-run dump
// block. A field that does not parse makes the block bad (Dump.Bad) and
// taints the log table: the block's entries are missing from it.
func (p *parsed) parseDump(f []string, msg, line string, node int, t int64) {
	refuse := func(reason string, d *Dump) {
		p.t.refuseLogged(p.rep, reason, line)
		if d != nil {
			d.Bad = true
		}
	}
	switch f[0] {
	case "DUMP":
		// "DUMP first=N last=N commit=N applied=N snap=N term=N [state=S]"
		// (dumpLayouts; no check reads term= or state=): the layout must be
		// a guest's and every number must parse, else the block is bad.
		d := &Dump{Node: node, Log: map[uint64]logEnt{}, T: t}
		p.dumps = append(p.dumps, d)
		p.cur[node] = d
		if !dumpLayout(f) {
			refuse("dump line without a guest's field layout", d)
			return
		}
		var ok bool
		if _, ok = uparse(kv(f, "term")); !ok {
			refuse("dump line with an unparsable term", d)
		}
		for _, fl := range []struct {
			key, what string  // the DUMP key, and its name in the refusal reason
			to        *uint64 // the Dump field the value parses into
		}{{"first", "first index", &d.First}, {"last", "last index", &d.Last}, {"commit", "commit index", &d.Commit},
			{"applied", "applied index", &d.Applied}, {"snap", "snapshot index", &d.Snap}} {
			if *fl.to, ok = uparse(kv(f, fl.key)); !ok {
				refuse("dump line with an unparsable "+fl.what, d)
			}
		}
	case "LOG":
		// "LOG <index> <term> <type> <hash>": one line per stored entry,
		// inside the node's open DUMP block.
		d := p.cur[node]
		if d == nil {
			refuse("log line outside a dump block", nil)
			return
		}
		idx, okIdx := uparse(f[1])
		term, okTerm := uparse(f[2])
		_, okType := uparse(f[3])
		switch {
		case !okIdx || !okTerm:
			refuse("log line with an unparsable index or term", d)
		case !okType:
			refuse("log line with an unparsable log type", d)
		case !isHex(f[4]):
			refuse("log line with a malformed entry hash", d)
		default:
			d.Log[idx] = logEnt{term, f[3], f[4]}
		}
	case "FSM":
		// Both guests print "FSM <state>" as the block's terminator: the
		// block is unfinished until it (server.go:315, etcdraft
		// main.go:442). A terminator without its state is a format the
		// checker does not know (lineShapes).
		d := p.cur[node]
		if d == nil {
			refuse("fsm line outside a dump block", nil)
			return
		}
		d.FSM = strings.TrimPrefix(msg, "FSM ")
		p.cur[node] = nil
	}
}
