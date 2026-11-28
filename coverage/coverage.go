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
	"go.escoza.com/mangosim/trace"
)

// Set is a set of coverage keys.
type Set map[string]struct{}

// Counts are the sizes of a Set by key class.
type Counts struct {
	Events int `json:"events"` // distinct mangosim.Event kinds (ev:)
	Marks  int `json:"marks"`  // distinct guest trace points (mk:)
	States int `json:"states"` // distinct (node, state, term) (st:)
	Faults int `json:"faults"` // distinct (node, fault, state) (ft:)
	Seqs   int `json:"seqs"`   // distinct consecutive fault pairs (sq:)
	Total  int `json:"total"`  // all keys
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

// String is the counts as one report line.
func (c Counts) String() string {
	return "events=" + strconv.Itoa(c.Events) + " marks=" + strconv.Itoa(c.Marks) + " states=" + strconv.Itoa(c.States) +
		" faults=" + strconv.Itoa(c.Faults) + " seqs=" + strconv.Itoa(c.Seqs) + " total=" + strconv.Itoa(c.Total)
}

// node is what the analysis tracks per node.
type node struct {
	inc  int    // incarnation of the last line seen
	role string // current role
	term int    // last term seen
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
func Analyze(tr []byte) Set {
	s := Set{}
	nodes := map[string]*node{}
	get := func(name string, inc int) *node {
		n := nodes[name]
		if n == nil {
			n = &node{inc: inc, role: "init"}
			nodes[name] = n
		}
		return n
	}
	state := func(name string, n *node) {
		s["st:"+name+":"+n.role+":"+strconv.Itoa(n.term)] = struct{}{}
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
			if ln.Pre.Inc > n.inc { // a restarted node: a new process, role unknown
				n.inc, n.role = ln.Pre.Inc, "init"
				state(name, n)
			}
			guestLine(s, name, n, strings.Fields(ln.Msg), state)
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
					n.role = "down"
					state(name, n)
					continue
				}
				kind := hostKind(msg)
				if kind == "" {
					continue
				}
				fault(name, kind, n)
				if kind == "power-loss" || kind == "kill" && !trace.IsKillDeferred(msg) { // deferred: up until its death line
					n.role = "down"
					state(name, n)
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

// guestLine adds the keys of one guest line's words w (after the "|").
func guestLine(s Set, name string, n *node, w []string, state func(string, *node)) {
	if len(w) == 0 {
		return
	}
	switch {
	case w[0] == "EV" && len(w) > 1:
		s["ev:"+w[1]] = struct{}{}
	case w[0] == "raft:" && len(w) > 3 && w[2] == "raft:":
		msg := strings.Join(w[3:], " ")
		if i := strings.IndexAny(msg, ":="); i >= 0 {
			msg = msg[:i]
		}
		msg = strings.TrimSpace(strings.ToLower(msg))
		s["mk:raft:"+msg] = struct{}{}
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
