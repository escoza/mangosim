package trace

import "strings"

// Exit is one "exit <code>" line the trace holds: the time and who words
// as printed, the who's node index, and the code as printed.
type Exit struct {
	At   string // the time word as printed ("1.000000000", "01.000000000"); never re-formatted from Pre.T
	Who  string // the who word as printed ("n0.0"); never re-formatted
	Node int    // the who's node index N, from 0
	Code string // the exit code as printed ("0", "137", "2")
}

// Exits reads every host "exit <code>" line of the trace through Parse
// (as shard.Analyze and host.FaultLines read theirs). Only Host lines
// count: a guest line's message follows "| " and never was an exit (the
// reader wants `exit` right after the who field), and a spawned child's
// traced line ("n0.0/p4 ...") is not taken — ParseWho reads node names
// only. exitCode keeps the old reader's message grammar: a non-empty run
// of ASCII digits and nothing else. The time and who words are copied as
// printed (Pre.T is parsed; verdicts key on the printed spelling), never
// re-formatted from Pre.T: ParseTime accepts spellings a re-format would
// not print, such as a leading-zero seconds field ("01.000000000" would
// come back "1.000000000").
//
// An exit line is evidence for a verdict, so a line Exits does not take is
// never dropped in silence: every line IsExitLine calls exit-looking that
// is not an exit exactly as tracef prints it (a prefix with a missing or
// extra pad or a tab gap, a time or who out of range, a child's who, a
// code with a sign, a second word or a trailing "\r", an exit word on a
// line of its own) comes back in refused, as printed, and the caller
// reports each one as inconclusive (SPEC.md invariant 22).
func Exits(tr []byte) (exits []Exit, refused []string) {
	for _, l := range strings.Split(string(tr), "\n") {
		if e, ok := ExitOf(l); ok {
			exits = append(exits, e)
		} else if IsExitLine(l) {
			refused = append(refused, l)
		}
	}
	return exits, refused
}

// ExitOf reads one line (no trailing newline) as an exit, by Exits' rule;
// ok is false for a line that is not a host "exit <code>" line exactly as
// tracef prints it. It is Exits one line at a time, for a reader that walks
// the trace itself because it needs each line's byte offset or line number
// (the nats checker orders an exit and the SUPERVISOR line of the same
// instant by byte order): such a reader reports a line that is !ok and
// IsExitLine as refused, as Exits does.
func ExitOf(l string) (e Exit, ok bool) {
	ln := Parse(l)
	if ln.Kind != Host {
		return Exit{}, false
	}
	node, _, okW := ParseWho(ln.Pre.Who)
	if !okW {
		return Exit{}, false
	}
	code, okC := exitCode(ln.Msg)
	if !okC {
		return Exit{}, false
	}
	at, _, _ := strings.Cut(l, " ") // the time as printed; Parse validated its shape
	return Exit{At: at, Who: ln.Pre.Who, Node: node, Code: code}, true
}

// IsExitLine reports whether a line looks like a host exit line whatever
// its prefix: a field among its first three, before any "|" (the guest's
// text), starts with "exit". It is wider than Exits on purpose, so that a
// reader can tell an exit line it refused from a line that never was one.
func IsExitLine(line string) bool {
	f := strings.Fields(line)
	for i := 0; i < len(f) && i < 3; i++ {
		if f[i] == "|" {
			return false
		}
		if strings.HasPrefix(f[i], "exit") {
			return true
		}
	}
	return false
}

// exitCode reads the code word of a host "exit <code>" message the way the
// exit reader always has: a non-empty run of ASCII digits and nothing else
// — no sign, no second word, no trailing space or "\r" (a "$" that does not
// match before a "\r"). ok is false on any other message.
func exitCode(msg string) (code string, ok bool) {
	rest, isExit := strings.CutPrefix(msg, "exit ")
	if !isExit || rest == "" {
		return "", false
	}
	for i := 0; i < len(rest); i++ {
		if rest[i] < '0' || rest[i] > '9' {
			return "", false
		}
	}
	return rest, true
}

// WhoLine is one timed trace line with a node-name who, as a line reader
// before Parse saw it: the time and who words as printed, and the text
// from the who field — the message for a host line, "| "+the message for
// a guest line (the guest writer's "| " is part of the line's text, and
// readers such as the badger restart backing key on it).
type WhoLine struct {
	At   string // the time word as printed ("1.000000000"); never re-formatted from Pre.T
	Who  string // the who word as printed ("n0.0")
	Text string // the line's text from the who field (the message for a host line, "| "+the message for a guest line)
}

// WhoLines reads every Guest or Host line whose who is a node name
// ("n<N>.<inc>") through Parse, on the same fail-closed rule as Exits: a
// line whose prefix is not exactly as tracef prints it is refused and
// yields nothing. A spawned child's traced line ("n0.0/p4 ...") is refused
// by name — ParseWho reads node names only. Both kinds are kept: a host
// reader may want the host's `disk:` and `exit` lines (Host) and the
// guest's `| FATAL` lines (Guest) alike.
func WhoLines(tr []byte) []WhoLine {
	var out []WhoLine
	for _, l := range strings.Split(string(tr), "\n") {
		ln := Parse(l)
		var text string
		switch ln.Kind {
		case Host:
			text = ln.Msg
		case Guest:
			text = "| " + ln.Msg
		default:
			continue
		}
		if _, _, okW := ParseWho(ln.Pre.Who); !okW {
			continue
		}
		at, _, _ := strings.Cut(l, " ") // the time as printed; Parse validated its shape
		out = append(out, WhoLine{At: at, Who: ln.Pre.Who, Text: text})
	}
	return out
}

// ChildGuestLine reports whether line is the traced output of a spawned
// child process, and its time. host/proc.go:420 names a child
// "<node>/p<pid>", so Parse refuses the child's "| message" line
// (ParseWho reads node names only), but that line is guest output all the
// same (host/sim.go traces it under the child's name) and it counts for
// shard.Analyze's workload window, exactly as it did before Analyze read
// through Parse: the old strings.Fields reader took any third field "|" as
// the guest separator. Its callers ask it only about lines Parse refused,
// so a who that is a bare node name never reaches it (shard.Analyze; the
// paxi checker's parseLines skips a child's line, as its old reader did).
func ChildGuestLine(line string) (at int64, guest bool) {
	f := strings.Fields(line)
	if len(f) < 3 || f[2] != "|" {
		return 0, false
	}
	name, pid, ok := strings.Cut(f[1], "/p")
	if !ok || pid == "" {
		return 0, false
	}
	if _, _, ok := ParseWho(name); !ok {
		return 0, false
	}
	for i := 0; i < len(pid); i++ {
		if pid[i] < '0' || pid[i] > '9' {
			return 0, false
		}
	}
	t, ok := ParseTime(f[0])
	return t, ok
}
