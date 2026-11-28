package checker

import "go.escoza.com/mangosim/trace"

// splitGuest is trace.Parse for the passes that read guest lines: guest is
// true for a guest line and for a refused line, and ok only for a guest
// line, whose prefix pre and message msg it returns, with hasBar
// (Parse's own result) telling whether the line holds a " | " whose
// message msg is. A refused line may
// state any fact of any node, so the parse refuses it whatever it holds
// (parseTrace, SPEC.md invariant 22), and every other pass that reads
// guest lines skips it: none reads it with a guessed time or node.
func splitGuest(line string) (pre linePrefix, msg string, guest, ok, hasBar bool) {
	l := trace.Parse(line)
	pre = linePrefix{t: l.Pre.T, who: l.Pre.Who, node: l.Pre.Node, inc: l.Pre.Inc}
	return pre, l.Msg, l.Kind == trace.Guest || l.Kind == trace.Refused, l.Kind == trace.Guest, l.HasBar
}

// refusedGuest reports whether trace.Parse refuses line: the parse refused
// it (SPEC.md invariant 22), so a pass that splits lines itself skips it
// rather than read a guessed time or node.
func refusedGuest(line string) bool {
	return trace.Parse(line).Kind == trace.Refused
}
