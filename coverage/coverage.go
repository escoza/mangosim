// Package coverage counts what a run reached, read off its
// trace after the run. It never touches the simulation, so counting changes
// no trace byte: a run with the counters is the same run without them.
//
// A run's coverage is a set of keys, one per distinct thing the trace shows:
//
//	ev:<kind>                   a mangosim.Event kind ("EV <kind> ..." guest lines)
//	mk:<mark>                   a guest trace point: the first word of a guest
//	                            line (APPEND, LEADER, STORE ...), or for a
//	                            hashicorp/raft log line its message template
//	                            ("mk:raft:entering candidate state")
//	st:<node>:<role>:<term>     a (node, state, term) the node was in: role is
//	                            init, follower, candidate, leader or down
//	ft:<node>:<fault>:<role>    a (node, fault, state) tuple: a host fault (or
//	                            other host event line) hit the node while it
//	                            was in that role; node "net" for network
//	                            faults with no single node
//	sq:<fault>><fault>          two faults in a row (any nodes), in time order
//	pr:<op>@<bg>                an operation started while a background activity
//	                            ran on the same node incarnation, or the other
//	                            way round: the two overlapped there ("EV
//	                            op.begin" and "EV bg.begin" guest lines)
//
// Keys are deterministic: the same trace gives the same set, and the same seed
// gives the same trace. A sweep's coverage is the union of its runs' sets.
package coverage

import (
	"bytes"
	"sort"
	"strconv"
	"strings"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/mangosim"
	"go.escoza.com/mangosim/trace"
)

// pairPrefix starts a pair key: pr:<operation>@<activity>, an operation that
// started while a background activity ran (Analyze). Set.Pairs reads the keys,
// so no caller of this package spells the prefix.
const pairPrefix = "pr:"

// Set is a set of coverage keys.
type Set map[string]struct{}

// Counts are the sizes of a Set by key class.
type Counts struct {
	Events int `json:"events"`          // distinct mangosim.Event kinds (ev:)
	Marks  int `json:"marks"`           // distinct guest trace points (mk:)
	States int `json:"states"`          // distinct (node, state, term) (st:)
	Faults int `json:"faults"`          // distinct (node, fault, state) (ft:)
	Seqs   int `json:"seqs"`            // distinct consecutive fault pairs (sq:)
	Pairs  int `json:"pairs,omitempty"` // distinct (operation, activity) pairs (pr:); 0 = none, left out of the JSON
	Total  int `json:"total"`           // all keys
}

// Counts sizes s by key class.
func (s Set) Counts() Counts {
	var c Counts
	for k := range s {
		switch k[:3] {
		case "ev:":
			c.Events++
		case "mk:":
			c.Marks++
		case "st:":
			c.States++
		case "ft:":
			c.Faults++
		case "sq:":
			c.Seqs++
		case pairPrefix:
			c.Pairs++
		}
	}
	c.Total = len(s)
	return c
}

// Keys returns s sorted.
func (s Set) Keys() []string {
	ks := make([]string, 0, len(s))
	for k := range s {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

// Pairs returns the pairs in s, the pairPrefix keys without the prefix, sorted
// and each once: "<operation>@<activity>". A key that is exactly the prefix
// still comes back, as "" (an empty operation and activity). nil = none.
func (s Set) Pairs() []string {
	var ps []string
	for k := range s {
		if p, ok := strings.CutPrefix(k, pairPrefix); ok {
			ps = append(ps, p)
		}
	}
	sort.Strings(ps)
	return ps
}

// Add adds every key of o to s and returns the keys that were new, sorted.
func (s Set) Add(o Set) []string {
	var added []string
	for k := range o {
		if _, ok := s[k]; !ok {
			s[k] = struct{}{}
			added = append(added, k)
		}
	}
	sort.Strings(added)
	return added
}

// AddKeys adds keys to s.
func (s Set) AddKeys(keys []string) {
	for _, k := range keys {
		s[k] = struct{}{}
	}
}

// String is the counts as one report line. A line with no pair is the line
// it always was: the pair count is printed only when it is above zero.
func (c Counts) String() string {
	s := "events=" + strconv.Itoa(c.Events) + " marks=" + strconv.Itoa(c.Marks) + " states=" + strconv.Itoa(c.States) +
		" faults=" + strconv.Itoa(c.Faults) + " seqs=" + strconv.Itoa(c.Seqs) + " total=" + strconv.Itoa(c.Total)
	if c.Pairs > 0 {
		s += " pairs " + strconv.Itoa(c.Pairs)
	}
	return s
}

// node is what the analysis tracks per node.
type node struct {
	inc  int            // incarnation of the last line seen
	role string         // current role
	term int            // last term seen
	ops  map[string]int // open operations by name (op.begin less op.end); empty = none
	bgs  map[string]int // running background activities by name (bg.begin less bg.end); empty = none
}

// Analyze reads a trace (the body, without a header) and returns its keys.
// Every line goes through trace.Parse, the strict reader of the shapes
// host/sim.go tracef prints, so a line whose prefix is malformed counts for
// nothing: an edited trace cannot claim a mark, a state or a fault with a
// guessed time or who. The one name Parse refuses that the old fields reader
// also ignored is a spawned child's output line ("<node>/p<pid> | message",
// host/proc.go:420): ParseWho reads node names only, so the line is refused
// and counts for nothing here, exactly as before — the old strings.Fields
// reader took its who for a non-node and skipped it.
//
// A guest line from an older incarnation than the newest seen is an event of
// the old process: it counts as ev:/mk:, but it neither pairs nor moves the
// current process's state.
func Analyze(tr []byte) Set {
	s := Set{}
	nodes := map[string]*node{}
	get := func(name string, inc int) *node {
		n := nodes[name]
		if n == nil {
			n = &node{inc: inc, role: "init", ops: map[string]int{}, bgs: map[string]int{}}
			nodes[name] = n
		}
		return n
	}
	state := func(name string, n *node) {
		s["st:"+name+":"+n.role+":"+strconv.Itoa(n.term)] = struct{}{}
	}
	// down marks the node down: its process ended, so nothing it was running
	// (an operation, a background activity) survived into its next lines.
	down := func(name string, n *node) {
		n.role, n.ops, n.bgs = "down", map[string]int{}, map[string]int{}
		state(name, n)
	}
	prev := ""
	fault := func(name, kind string, n *node) {
		role := "-"
		if n != nil {
			role = n.role
		}
		s["ft:"+name+":"+kind+":"+role] = struct{}{}
		if prev != "" {
			s["sq:"+prev+">"+kind] = struct{}{}
		}
		prev = kind
	}
	for _, l := range bytes.Split(tr, []byte("\n")) {
		ln := trace.Parse(string(l))
		switch ln.Kind {
		case trace.Guest:
			name, _, _ := strings.Cut(ln.Pre.Who, ".")
			n := get(name, ln.Pre.Inc)
			if ln.Pre.Inc > n.inc { // a restarted node: a new process, role unknown, nothing running
				n.inc, n.role, n.ops, n.bgs = ln.Pre.Inc, "init", map[string]int{}, map[string]int{}
				state(name, n)
			}
			stale := ln.Pre.Inc < n.inc
			guestLine(s, name, n, strings.Fields(ln.Msg), stale, state)
		case trace.Host:
			// The message is normalised the way the old fields reader saw
			// it (strings.Join(f[2:], " ")): Parse keeps the message as
			// printed, so a run of spaces, a tab or a trailing \r would
			// otherwise miss the exact and suffix comparisons below — and
			// count as another fault or state where the old reader counted
			// nothing different. Fields also folds \r and tabs, which the
			// old reader's Fields split dropped the same way.
			who, msg := ln.Pre.Who, strings.Join(strings.Fields(ln.Msg), " ")
			_, inc, isNode := trace.ParseWho(who)
			if isNode {
				// The node name is the who's "n<N>" part, cut exactly as the
				// old reader cut it; ParseWho has checked the whole who.
				name, _, _ := strings.Cut(who, ".")
				n := get(name, inc)
				if trace.IsKillAfter(msg) { // a deferred kill's death: counted at its "KILL (deferred: ...)" line
					down(name, n)
					continue
				}
				kind := hostKind(msg)
				if kind == "" {
					continue
				}
				fault(name, kind, n)
				if kind == "power-loss" || kind == "kill" && !trace.IsKillDeferred(msg) { // deferred: up until its death line
					down(name, n)
				}
				continue
			}
			if who == "net" {
				w := strings.Fields(msg)
				switch {
				case strings.HasPrefix(msg, "held ") && strings.Contains(msg, " by partition") && len(w) > 2:
					src, _, _ := strings.Cut(w[2], "->")
					fault(src, "partition-held", nodes[src])
				case strings.HasPrefix(msg, "conn=") && strings.HasSuffix(msg, "(partition)") && strings.Contains(msg, " DROP "):
					fault("net", "partition-drop", nil)
				case strings.HasPrefix(msg, "conn=") && strings.Contains(msg, " LOST "):
					fault("net", "msg-lost", nil)
				case strings.HasPrefix(msg, "conn=") && strings.HasSuffix(msg, " RESET fault"):
					fault("net", "reset", nil)
				}
			}
		}
	}
	return s
}

// guestLine adds the keys of one guest line's words w (after the "|"). stale
// is a line from an older incarnation than the current process: it still
// counts as an event and a mark, but it neither pairs nor moves n's state.
func guestLine(s Set, name string, n *node, w []string, stale bool, state func(string, *node)) {
	if len(w) == 0 {
		return
	}
	switch {
	case w[0] == "EV" && len(w) > 1:
		s["ev:"+w[1]] = struct{}{}
		if stale {
			break
		}
		pairLine(s, n, w[1], w[2:])
	case w[0] == "raft:" && len(w) > 3 && w[2] == "raft:":
		msg := strings.Join(w[3:], " ")
		if i := strings.IndexAny(msg, ":="); i >= 0 {
			msg = msg[:i]
		}
		msg = strings.TrimSpace(strings.ToLower(msg))
		s["mk:raft:"+msg] = struct{}{}
		if stale {
			break
		}
		role := ""
		switch {
		case strings.HasPrefix(msg, "entering follower state"):
			role = "follower"
		case strings.HasPrefix(msg, "entering candidate state"):
			role = "candidate"
			if t, ok := field(w, "term="); ok {
				n.term = t
			}
		case strings.HasPrefix(msg, "entering leader state"):
			role = "leader"
		}
		if role != "" {
			n.role = role
			state(name, n)
		}
	case w[0] == "LEADER" && len(w) > 1:
		s["mk:LEADER"] = struct{}{}
		if stale {
			break
		}
		if t, err := strconv.Atoi(w[1]); err == nil {
			n.role, n.term = "leader", t
			state(name, n)
		}
	default:
		if isWord(w[0]) {
			s["mk:"+w[0]] = struct{}{}
		}
	}
}

// pairLine adds the pair keys of one op.begin, op.end, bg.begin or bg.end
// event and keeps n's counts of what runs; w is the event's words after the
// kind. An operation that starts while a background activity runs on n pairs
// with each activity that runs, and an activity that starts while an
// operation runs pairs with each operation that runs: pr:<op>@<bg>. An end
// takes its name off its count, and never below zero. The name is the name=
// word as Event wrote it, a quoted one unquoted; a line with no such word or
// an empty name changes no count and pairs nothing. The caller decides a line
// is from the current incarnation. Iterating the two maps adds to a set only,
// so their order reaches nothing.
func pairLine(s Set, n *node, kind string, w []string) {
	name := nameField(w, "name=")
	if name == "" {
		return
	}
	switch kind {
	case mangosim.KindOpBegin:
		for bg, c := range n.bgs {
			if c > 0 {
				s[pairPrefix+name+"@"+bg] = struct{}{}
			}
		}
		n.ops[name]++
	case mangosim.KindBgBegin:
		for op, c := range n.ops {
			if c > 0 {
				s[pairPrefix+op+"@"+name] = struct{}{}
			}
		}
		n.bgs[name]++
	case mangosim.KindOpEnd:
		if n.ops[name] > 0 {
			n.ops[name]--
		}
	case mangosim.KindBgEnd:
		if n.bgs[name] > 0 {
			n.bgs[name]--
		}
	}
}

// nameField finds "<prefix><name>" among w and returns the name as Event
// wrote it: a value Event quoted is unquoted. "" when no word starts with the
// prefix, when the name is empty, or when Event quoted it across words (a
// name with a space), which no single word holds whole.
func nameField(w []string, prefix string) string {
	for _, x := range w {
		if v, ok := strings.CutPrefix(x, prefix); ok {
			if strings.HasPrefix(v, `"`) {
				u, err := strconv.Unquote(v)
				if err != nil {
					return ""
				}
				return u
			}
			return v
		}
	}
	return ""
}

// Wants returns the pairs a trace declares: the "<op>@<bg>" of its pair.want
// lines (mangosim.Want), sorted and each once. tr is the body, without a
// header, and every line goes through trace.Parse as in Analyze.
func Wants(tr []byte) []string {
	set := Set{}
	for _, l := range bytes.Split(tr, []byte("\n")) {
		ln := trace.Parse(string(l))
		if w := strings.Fields(ln.Msg); ln.Kind == trace.Guest && len(w) > 2 && w[0] == "EV" && w[1] == mangosim.KindPairWant {
			if op, bg := nameField(w[2:], "op="), nameField(w[2:], "bg="); op != "" && bg != "" {
				set[op+"@"+bg] = struct{}{}
			}
		}
	}
	return set.Keys()
}

// field finds "<prefix><int>" among w.
func field(w []string, prefix string) (int, bool) {
	for _, x := range w {
		if v, ok := strings.CutPrefix(x, prefix); ok {
			if t, err := strconv.Atoi(v); err == nil {
				return t, true
			}
		}
	}
	return 0, false
}

func isWord(x string) bool {
	if x == "" || len(x) > 24 {
		return false
	}
	for _, r := range x {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r == '_' || r == '-') {
			return false
		}
	}
	return true
}

// hostKind names a host line about a node: its leading upper-case words
// ("SLOW DISK x20 until" is slow-disk, "KILL (power loss)" and "KILL (power
// loss, process down)" power-loss), or disk-error for a disk fault trace;
// "" for any other line.
func hostKind(msg string) string {
	if msg == "KILL (power loss)" || msg == "KILL (power loss, process down)" {
		return "power-loss"
	}
	if disk.IsFaultTrace(msg) {
		return "disk-error"
	}
	var ws []string
	for _, x := range strings.Fields(msg) {
		if len(x) < 2 || strings.ToUpper(x) != x || strings.ToLower(x) == x || !isWord(x) {
			break
		}
		ws = append(ws, strings.ToLower(x))
	}
	return strings.Join(ws, "-")
}
