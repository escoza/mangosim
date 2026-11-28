// Package trace parses the lines of a mangosim trace file by the exact shapes
// host/sim.go tracef prints. It is the one strict line reader the trace
// consumers route through (checker, shard, and the readers still to move
// onto it); the fail-closed rule it keeps is invariant 22 of
// checker/SPEC.md. It writes nothing and draws nothing.
package trace

import (
	"math"
	"strconv"
	"strings"
)

// whoWidth is the width host/sim.go tracef pads the who field to, "%-5s".
const whoWidth = 5

// hostWords derives the host first words and prefixes from the Kinds table:
// each non-guest row's format contributes its first word, or, when the word
// holds a verb, its literal part up to the verb ("conn=%d" gives "conn=").
// A row whose first word is empty or starts with a verb is a malformed
// table: TestKindsMatchSource refuses it against the source, and the
// derivation panics here rather than derive a prefix every word matches.
func hostWords(kinds []HostKind) (map[string]bool, []string) {
	words, prefixes := map[string]bool{}, []string{}
	seen := map[string]bool{}
	for _, k := range kinds {
		if k.Guest {
			continue
		}
		w, _, _ := strings.Cut(k.Format, " ")
		switch i := strings.IndexByte(w, '%'); {
		case i == 0 || w == "":
			panic("trace: Kinds row " + k.Name + ": format " + strconv.Quote(k.Format) + " has an empty first word or one that starts with a verb")
		case i > 0:
			if p := w[:i]; !seen[p] {
				seen[p] = true
				prefixes = append(prefixes, p)
			}
		default:
			words[w] = true
		}
	}
	return words, prefixes
}

// HostWords is the closed set of the host's trace first words: the first
// word of every tracef format in host/*.go, a disk.X format read from its
// disk/trace.go constant, and the guest writer's "| %s" (host/sim.go
// writeOut and flushOut) left out. A first word that holds a verb gives
// its literal part to HostPrefixes instead. Derived from the Kinds table
// in the initializer below; pinned to the source by
// TestHostWordsMatchTracefFormats and to the set the hand literal held on
// main by TestHostWordsDerived.
var HostWords, HostPrefixes = hostWords(Kinds)

// Kind is what Parse makes of one trace line.
type Kind int

const (
	Untimed Kind = iota // no tracef time and no " | ": left to the host readers
	Host                // time, who, then a host first word
	Guest               // time, node name, then "| " and the message
	Refused             // anything else: refused (checker/SPEC.md invariant 22)
)

// Prefix is the prefix of a guest output line, "<time> <who> | ":
// host/sim.go tracef prints "%d.%09d %-5s " and then the guest's "| %s".
// A host line's prefix holds only T and Who; Node and Inc are 0.
type Prefix struct {
	T    int64  // virtual ns (ParseTime)
	Who  string // "n<N>.<inc>" as printed
	Node int    // the node index N, from 0
	Inc  int    // the incarnation number after the dot
}

// Line is Parse's result for one trace line. For a guest line Pre is its
// prefix and Msg its message; for a host line Pre holds only T and Who,
// and Msg is the text from its first word. For a refused line Msg is the
// text after its first " | ", or "" when it has none; HasBar reports
// which it is. For Untimed and Refused Pre is the zero Prefix.
type Line struct {
	Kind   Kind   // one of Untimed, Host, Guest, Refused
	Pre    Prefix // the parsed time and who; zero for Untimed and Refused
	Msg    string // the message: see the field list above for which
	HasBar bool   // true when the line holds a " | " anywhere
}

// Parse reads a trace line by the exact shape host/sim.go tracef prints,
// "%d.%09d %-5s " and then the format (checker/SPEC.md invariant 22):
//   - Host line: the time parses (ParseTime); then exactly one space; then
//     the who field exactly as %-5s gives it (a name, then pad spaces to
//     width 5; no pad when the name is 5 or longer); then exactly one
//     space; then a first word from the closed set of host first words
//     (HostWords, or a word that starts with a HostPrefixes entry). A host
//     first word of 1 or 2 bytes ("FS") is reachable by a one-byte edit,
//     so a line with one that also holds " | " is refused.
//   - Guest line: the time, one space, the who as %-5s (a ParseWho name),
//     one space, then "| " and the message, exactly as the guest writer
//     prints it (host/sim.go writeOut and flushOut, tracef(n.name, "| %s")).
//   - Every other line whose time and who parse is refused: a " | " that
//     is not at the exact position, padding of the wrong width, a third
//     field that is not a host word, with or without a " | " anywhere. So
//     is a line whose time parses but whose who field is missing.
//   - A line whose time does not parse is refused when it holds " | ", and
//     is otherwise an untimed line, read by the host readers (Untimed).
//
// For a guest line Pre is its prefix and Msg its message; for a host
// line Pre holds only T and Who, and Msg is the text from its first word.
// For a refused line Msg is the
// text after its first " | ", or "" when it has none; HasBar reports
// which it is (Parse found a " | ", so Msg is the line's message,
// "" right after one). The parse's refusal reason reads HasBar, never a
// second string test of the line (#513 review round 13): the two cannot
// drift apart. HasBar is set once, before any return, and every refused
// return is bare (#513 review round 15, on rounds 13-14): a per-branch
// HasBar argument left a wrong value at one refused return that no test
// saw, because every join line holds " | ".
func Parse(line string) (l Line) {
	bar := strings.Index(line, " | ")
	l.HasBar = bar >= 0
	if l.HasBar {
		l.Msg = line[bar+3:]
	}
	l.Kind = Refused // the default; each accepted shape below overwrites it
	ts, rest, _ := strings.Cut(line, " ")
	t, okT := ParseTime(ts)
	if !okT {
		if !l.HasBar {
			l.Kind = Untimed
		}
		return
	}
	n := strings.IndexByte(rest, ' ')
	if n <= 0 {
		return
	}
	who := rest[:n]
	end := n + max(0, whoWidth-len(who)) + 1 // the pad, then one space
	if len(rest) <= end || strings.Trim(rest[n:end], " ") != "" {
		return
	}
	text := rest[end:]
	if m, isGuest := strings.CutPrefix(text, "| "); isGuest {
		node, inc, okW := ParseWho(who)
		if !okW {
			return
		}
		l.Pre = Prefix{T: t, Who: who, Node: node, Inc: inc}
		l.Msg, l.Kind = m, Guest
		return
	}
	w, _, _ := strings.Cut(text, " ")
	if !isHostWord(w) || (len(w) <= 2 && l.HasBar) {
		return
	}
	l.Pre = Prefix{T: t, Who: who}
	l.Msg, l.Kind = text, Host
	return
}

// isHostWord reports whether w, the first word after a line's who field,
// is a host first word: in HostWords, or starting with a HostPrefixes
// entry.
func isHostWord(w string) bool {
	if HostWords[w] {
		return true
	}
	for _, p := range HostPrefixes {
		if strings.HasPrefix(w, p) {
			return true
		}
	}
	return false
}

// timeFrac is the width of a trace time's fraction: host/sim.go tracef
// prints every line's time as "%d.%09d", seconds and nanoseconds.
const timeFrac = 9

// ParseTime reads a trace time as tracef prints it: one or more decimal
// digits, one dot, then exactly timeFrac decimal digits. ok is false on
// any other form (an empty field, a sign, a suffix or a prefix, a missing
// dot, a fraction of another width, seconds past the int64 nanosecond
// range), never a silent 0 (checker/SPEC.md invariant 22).
func ParseTime(s string) (int64, bool) {
	secs, frac, dot := strings.Cut(s, ".")
	if !dot {
		return 0, false
	}
	if len(frac) != timeFrac {
		return 0, false
	}
	sec, ok := decimal(secs)
	if !ok || sec > math.MaxInt64/1_000_000_000-1 {
		return 0, false
	}
	ns, ok := decimal(frac)
	if !ok {
		return 0, false
	}
	return sec*1e9 + ns, true
}

// decimal reads a non-empty run of ASCII digits that fits in an int64:
// no sign, no space, no other byte.
func decimal(s string) (int64, bool) {
	if s == "" {
		return 0, false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
	}
	v, err := strconv.ParseInt(s, 10, 64)
	return v, err == nil
}

// ParseWho reads a node name, "n<N>.<inc>" (host/sim.go names node N's
// incarnation inc so): N and inc are each a decimal() that fits in an
// int32. ok is false on any other form.
func ParseWho(s string) (node, inc int, ok bool) {
	rest, isN := strings.CutPrefix(s, "n")
	ns, is, dot := strings.Cut(rest, ".")
	if !isN || !dot {
		return 0, 0, false
	}
	n, okN := decimal(ns)
	if !okN || n > math.MaxInt32 {
		return 0, 0, false
	}
	i, okI := decimal(is)
	if !okI || i > math.MaxInt32 {
		return 0, 0, false
	}
	return int(n), int(i), true
}
