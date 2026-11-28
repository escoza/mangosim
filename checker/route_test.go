package checker

import (
	"os"
	"slices"
	"sort"
	"strings"
	"testing"

	"go.escoza.com/mangosim/trace"
)

// sameSet compares two sets: missing is in want but not got, extra in got
// but not want, each sorted. Equal sets give two empty lists.
func sameSet(got, want map[string]bool) (missing, extra []string) {
	for w := range want {
		if !got[w] {
			missing = append(missing, w)
		}
	}
	for g := range got {
		if !want[g] {
			extra = append(extra, g)
		}
	}
	sort.Strings(missing)
	sort.Strings(extra)
	return missing, extra
}

// sameSet is equality, not a subset check either way.
func TestSameSetIsEquality(t *testing.T) {
	ab, a, b := map[string]bool{"a": true, "b": true}, map[string]bool{"a": true}, map[string]bool{"b": true}
	for _, c := range []struct {
		name          string
		got, want     map[string]bool
		missing, xtra []string
	}{
		{"equal", ab, ab, nil, nil},
		{"got a superset", ab, a, nil, []string{"b"}},
		{"got a subset", a, ab, []string{"b"}, nil},
		{"disjoint", a, b, []string{"b"}, []string{"a"}},
	} {
		m, x := sameSet(c.got, c.want)
		if !slices.Equal(m, c.missing) || !slices.Equal(x, c.xtra) {
			t.Errorf("%s: missing %q extra %q, want %q %q", c.name, m, x, c.missing, c.xtra)
		}
	}
}

// editAlphabet is the byte set of the one-byte edits: the default set
// plus the first byte of each host word and prefix, or every byte from
// 0x00 to 0x7f with CHECKER_TAINT_FULL=1.
func editAlphabet() []byte {
	var a []byte
	if os.Getenv("CHECKER_TAINT_FULL") != "" {
		for b := 0; b < 0x80; b++ {
			a = append(a, byte(b))
		}
		return a
	}
	a = []byte(" \tx09.n|-:=")
	for w := range trace.HostWords {
		a = append(a, w[0])
	}
	for _, p := range trace.HostPrefixes {
		a = append(a, p[0])
	}
	slices.Sort(a)
	return slices.Compact(a)
}

// editEnd is the last edit position of a line: the end of the separator
// of a guest line, the end of the first word of a host line; -1 for a
// line of another kind.
// msg is Parse's: a host line's text from its first word.
func editEnd(l string, k trace.Kind, msg string) int {
	switch k {
	case trace.Guest:
		return len(l) - len(msg)
	case trace.Host:
		w, _, _ := strings.Cut(msg, " ")
		return len(l) - len(msg) + len(w)
	}
	return -1
}

// edgeBases are the panic:, FATAL, FS and DISK traces of the one-byte edit
// property (#513 review round 10 Q3): a guest fatal, a store recovery
// panic, and guest and host lines whose first word after the who field
// is a short host word.
func edgeBases() []taintBase {
	mk := func(name string, tr []byte) taintBase {
		return taintBase{name: name, lines: strings.Split(strings.TrimSuffix(string(tr), "\n"), "\n")}
	}
	return []taintBase{
		mk("FATAL", storeTrace(line(0.1, "n1.0", "FATAL boom"))),
		mk("panic: store recovery", storeTrace(openLine("n2.0"), hostLine(9.28, "n2.0", "exit 137"), line(9.61, "n2.1", "panic: sealed"), hostLine(9.61, "n2.1", "exit 2"))),
		mk("FS and DISK", []byte(strings.Join(append(base(),
			line(1.3, "n1.0", "FS READ-ONLY until the end"), line(1.31, "n2.0", "DISK FULL cleared"),
			hostLine(1.32, "n1.0", "FS READ-ONLY until 2s"), hostLine(1.33, "n2.0", "DISK FULL cleared"),
			hostLine(1.34, "n0.0", "FS SHUTDOWN cleared")), "\n"))),
	}
}

// byteEdit is one one-byte edit of a line, and the position it is at.
type byteEdit struct {
	line string
	pos  int
}

// oneByteEdits is every one-byte insert, replace and delete of l with the
// bytes of alpha: a replace or delete of every byte from 0 to end-1, an
// insert before every byte from 0 to end-1 and one at end, just after it.
// l itself is left out.
func oneByteEdits(l string, end int, alpha []byte) []byteEdit {
	var out []byteEdit
	add := func(e string, pos int) {
		if e != l {
			out = append(out, byteEdit{e, pos})
		}
	}
	for pos := 0; pos <= end && pos <= len(l); pos++ {
		for _, b := range alpha {
			add(l[:pos]+string(b)+l[pos:], pos)
			if pos < end && pos < len(l) {
				add(l[:pos]+string(b)+l[pos+1:], pos)
			}
		}
		if pos < end && pos < len(l) {
			add(l[:pos]+l[pos+1:], pos)
		}
	}
	return out
}

// Every one-byte insert, replace and delete at every position from 0
// through the end of a guest line's separator or a host line's first word
// (oneByteEdits), on every line of the synthetic and liveness bases and of
// the panic:, FATAL, FS and DISK bases, has one of these outcomes, and no
// other (#513 review round 10 B1):
//   - refused;
//   - same: the same kind, t, who and message; the verdict must not change;
//   - value: the same kind and message, another t or who (a digit of the
//     time or the node name edited): a line the host could have printed,
//     which no parser can tell from a real one;
//   - message: the same kind, t and who, another message. On a guest line
//     only an edit that leaves the text through the separator as it is
//     does that ("|  H" for "| H"); on a host line, an edit of its first
//     word into another host word ("disk:" and "disk"). Both are edits
//     of the message, which the
//     message-edit properties (TestRefusing*) cover;
//   - untimed: a host line whose time no longer parses, read by the host
//     readers as before the router (SPEC.md invariant 22). Never from a
//     guest line: that one holds " | ", so it is refused.
//
// So no edit turns a guest line into a host line or back, and none is let
// through with a moved prefix. The byte set is editAlphabet's.
func TestOneByteEditIsRefusedOrSame(t *testing.T) {
	alpha := editAlphabet()
	n := map[string]int{}
	join := func(ls []string) []byte { return []byte(strings.Join(ls, "\n") + "\n") }
	for _, b := range append(syntheticBases(), edgeBases()...) {
		want := viols(Check(join(b.lines), 3))
		for i, l := range b.lines {
			k, pre, msg, _ := splitOf(l)
			end := editEnd(l, k, msg)
			if end < 0 {
				continue
			}
			for _, e := range oneByteEdits(l, end, alpha) {
				n["edits"]++
				k2, pre2, msg2, _ := splitOf(e.line)
				samePre := pre2.t == pre.t && pre2.who == pre.who
				switch {
				case k2 == trace.Refused:
					n["refused"]++
				case k2 == k && samePre && msg2 == msg:
					n["same"]++
					ls := slices.Clone(b.lines)
					ls[i] = e.line
					// A reason may quote the time as printed ("00.100000000"
					// for "0.100000000"): read it as the original's.
					ts, _, _ := strings.Cut(l, " ")
					ts2, _, _ := strings.Cut(e.line, " ")
					got := map[string]bool{}
					for v := range viols(Check(join(ls), 3)) {
						got[strings.ReplaceAll(v, ts2, ts)] = true
					}
					if !maps2Equal(got, want) {
						t.Errorf("%s: %q -> %q: unrefused, same line, verdict %v, want %v", b.name, l, e.line, got, want)
					}
				case k2 == k && !samePre && msg2 == msg:
					n["value"]++
				case k2 == k && samePre && (k == trace.Host || strings.HasPrefix(e.line, l[:end])):
					n["message"]++
				case k == trace.Host && k2 == trace.Untimed:
					n["untimed"]++
				default:
					t.Errorf("%s: %q -> %q (at %d): kind %d -> %d, prefix %+v -> %+v, msg %q -> %q, unrefused", b.name, l, e.line, e.pos, k, k2, pre, pre2, msg, msg2)
				}
			}
		}
	}
	t.Logf("ONEBYTE alphabet=%d edits=%d refused=%d same=%d value=%d message=%d untimed=%d", len(alpha), n["edits"], n["refused"], n["same"], n["value"], n["message"], n["untimed"])
	if n["edits"] == 0 || n["refused"] == 0 || n["same"] == 0 {
		t.Fatalf("vacuous: %v", n)
	}
}

// splitOf is trace.Parse in this file's own shapes: the kind, the prefix
// (a linePrefix), the message and hasBar.
func splitOf(line string) (k trace.Kind, pre linePrefix, msg string, hasBar bool) {
	l := trace.Parse(line)
	return l.Kind, linePrefix{t: l.Pre.T, who: l.Pre.Who, node: l.Pre.Node, inc: l.Pre.Inc}, l.Msg, l.HasBar
}

func maps2Equal(a, b map[string]bool) bool {
	m, x := sameSet(a, b)
	return len(m)+len(x) == 0
}

// padEdit inserts c into the who field's padding of a guest line, just
// before " | ": "n3.0  | x" becomes "n3.0 c | x".
func padEdit(l string, c byte) string {
	i := strings.Index(l, " | ")
	return l[:i] + string(c) + l[i:]
}

// The review's padding probes (#513 review round 10 B1, TestProbeR10OneEdit
// and TestProbeR10Padding) as permanent rows: before the fix each edited
// line was read as a host line, dropped with Unreadable empty, and made
// "leader without commit" (done), hid "no core leader" (nocore, stale,
// stepdown) or hid "guest fatal" (fatal).
func TestPaddingEditIsRefused(t *testing.T) {
	fatal := line(0.1, "n1.0", "FATAL boom")
	for _, c := range []struct {
		name string
		tr   []byte
		at   string
		live bool
		gate bool // the trace holds an acked write: the refusal gates its join too
	}{
		{"done", lvTrace("", nil, lvDone), lvDone, true, true},
		{"nocore", lvTraceClient(false, "", []string{lvFollower}, lvPutN2...), lvFollower, true, true},
		{"stale", lvTraceClient(false, "", []string{lvRestart}, lvPutN2...), lvRestart, true, true},
		{"stepdown", lvTrace("", []string{lvFollower}), lvFollower, true, true},
		{"fatal", storeTrace(fatal), fatal, false, false},
	} {
		for _, b := range []byte("x-:") {
			e := padEdit(c.at, b)
			r := Check(lvLines(c.tr, c.at, e), 3)
			want := []string{prefixReason + e}
			if c.gate {
				want = append(want, "acked write of op 1 not decided: a refused line names no index: "+e)
			}
			if !slices.Equal(r.Unreadable, want) || len(r.Violations) != 0 {
				t.Errorf("%s-pad-%c %q: unreadable %q, violations %q, want %q and no violation", c.name, b, e, r.Unreadable, Texts(r.Violations), want)
			}
			if c.live && (r.Liveness == nil || len(r.Liveness.Inconclusive) == 0) {
				t.Errorf("%s-pad-%c: liveness %+v, want an inconclusive reason", c.name, b, r.Liveness)
			}
		}
	}
}

// TestProbeR10PadRaft as a permanent row: an 'x' in the padding of every
// raft line of the synthetic bases is refused, and no edit adds a
// violation unrefused (before the fix: new-unrefused-violations=8, an
// "acked write lost" and a "not linearizable" among them).
func TestPaddingEditOfRaftLineIsRefused(t *testing.T) {
	edits, unrefused := 0, 0
	for _, b := range syntheticBases() {
		want := viols(check(t, b.lines...))
		for i, l := range b.lines {
			if !raftLine(l) {
				continue
			}
			edits++
			ls := slices.Clone(b.lines)
			ls[i] = padEdit(l, 'x')
			r := check(t, ls...)
			if !refuses(r, []string{ls[i]}) {
				t.Errorf("%s: %q not refused (unreadable %q)", b.name, ls[i], r.Unreadable)
				for v := range viols(r) {
					if !want[v] {
						unrefused++
					}
				}
			}
		}
	}
	t.Logf("PADRAFT edits=%d new-unrefused-violations=%d", edits, unrefused)
	if edits == 0 || unrefused != 0 {
		t.Fatalf("edits=%d new-unrefused-violations=%d", edits, unrefused)
	}
}
