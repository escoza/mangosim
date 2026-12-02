package checker

import (
	"fmt"
	"strings"
	"testing"
)

// The malformed-input class as a property (SPEC.md invariant 22, review
// 1015 X2): one well-formed instance of every line format the guests print
// (shapeBase), and every edit of one line from shapeEdits. Each edited
// line must be refused (Report.Unreadable names it) and must not turn into
// a violation; the unedited trace is clean. The edits the rules allow on
// purpose (a free-text tail, the etcd/raft DUMP layout) are named in
// shapeEdits and must read clean.

// shapeLine is one trace line of shapeBase with the kind of each of its
// fields:
//
//	v  a literal (the verb, the op kind): not edited
//	s  a free token no rule constrains (key, value, read mode)
//	u  a base-10 uint64
//	i  a base-10 int (op id, process id)
//	n  a server name n<N>
//	x  a lowercase hex hash
//	K  a DUMP key=<uint64>, S a DUMP key=<free text>
//	*  the free-text tail starts here (the line's fields from here on)
type shapeLine struct {
	t     float64 // virtual s of the line
	who   string  // the node prefix, n<N>.<inc>
	msg   string  // the line's message, after " | "
	kinds string  // one field kind per field of msg (the letters above)
	// alt: the line without its last field is the other guest's format
	// (the hashicorp DUMP without state= is the etcd/raft DUMP; the
	// etcd/raft put ack without "-" is the hashicorp one), read clean on
	// purpose.
	alt bool
}

func shapeBase() []shapeLine {
	h := CmdHash("k0", "0.1")
	head := "00112233aabbccdd"
	return []shapeLine{
		{0.4, "n0.0", "LEADER 2", "vu", false},
		{1.0, "n3.0", "H inv 1 0 put k0 0.1 n0", "vviivssn", false},
		{1.01, "n0.0", "APPEND 5 2 0 " + h, "vuuux", false},
		{1.01, "n1.0", "APPEND 5 2 0 " + h, "vuuux", false},
		{1.02, "n0.0", "APPLY 5 2 " + h, "vuux", false},
		{1.025, "n0.0", "CHAIN 5 " + head, "vux", false},
		{1.03, "n3.0", "H ok 1 5", "vviu", false},
		{1.04, "n1.0", "APPLY 5 2 " + h, "vuux", false},
		{1.045, "n1.0", "CHAIN 5 " + head, "vux", false},
		{1.1, "n3.0", "H inv 2 1 get k0 log n0", "vviivssn", false},
		{1.2, "n3.0", "H ok 2 6 0.1", "vvius", false},
		{1.3, "n3.0", "H inv 3 0 put k1 0.2 n1", "vviivssn", false},
		{1.35, "n3.0", "H fail 3 notleader n0", "vvi*", false},
		{1.4, "n3.0", "H inv 4 0 put k1 0.3 n0", "vviivssn", false},
		{2.4, "n3.0", `H info 4 0 Post "http://n0:8080/put?k=k1&v=0.3": timeout`, "vviuv*", false},
		{2.5, "n3.0", "H inv 5 1 get k1 log n0", "vviivssn", false},
		{2.6, "n3.0", "H fail 5 read 0 context deadline exceeded", "vvi*", false},
		{2.7, "n3.0", "H inv 6 1 put k2 0.4 n0", "vviivssn", false},
		{2.71, "n0.0", "APPLY 7 2 " + CmdHash("k2", "0.4"), "vuux", false},
		{2.72, "n3.0", "H ok 6 7 -", "vviuv", true},
		// The final logs hold 5..7, both acked puts' indices: a log that
		// lacked index 7 is "acked write lost everywhere" (checkAckedEverywhere),
		// and this base must read clean.
		{19, "n0.0", "DUMP first=5 last=7 commit=7 applied=7 snap=0 term=2 state=Leader", "vKKKKKKS", true},
		{19, "n0.0", "LOG 5 2 0 " + h, "vuuux", false},
		{19, "n0.0", "LOG 6 2 1 " + head[:8], "vuuux", false},
		{19, "n0.0", "LOG 7 2 0 " + CmdHash("k2", "0.4"), "vuuux", false},
		{19, "n0.0", `FSM {"k0":"0.1"}`, "vs*", false},
		{19, "n1.0", "DUMP first=5 last=7 commit=7 applied=7 snap=0 term=2", "vKKKKKK", false},
		{19, "n1.0", "LOG 5 2 0 " + h, "vuuux", false},
		{19, "n1.0", "LOG 6 2 1 " + head[:8], "vuuux", false},
		{19, "n1.0", "LOG 7 2 0 " + CmdHash("k2", "0.4"), "vuuux", false},
		{19, "n1.0", "FSM height=5 head=" + head, "vs*", false},
	}
}

// shapeEdit is one edit of a line: the edited message, a name, and
// whether the rules read it clean on purpose.
type shapeEdit struct {
	name  string // what the edit does, for the failure text
	msg   string // the edited message
	clean bool   // the rules read the edited line clean on purpose; false = it must be refused
}

// Number edits: no sign, no prefix, no '_', no letter, no overflow.
var (
	numEdits = []string{"6x", "0x6", "+6", "-6", "1_0", "18446744073709551616"}
	intEdits = append([]string{"9223372036854775808"}, numEdits...) // above math.MaxInt
	hexEdits = []string{"6x", "0x6", "-6", "AB"}
)

func shapeEdits(l shapeLine) []shapeEdit {
	f := strings.Fields(l.msg)
	fixed := strings.IndexByte(l.kinds, '*') // fields before the free tail
	if fixed < 0 {
		fixed = len(f)
	}
	tail := fixed < len(f) || strings.HasSuffix(l.kinds, "*")
	join := func(g []string) string { return strings.Join(g, " ") }
	with := func(i int, v string) string {
		g := append([]string(nil), f...)
		g[i] = v
		return join(g)
	}
	without := func(i int) string { return join(append(append([]string(nil), f[:i]...), f[i+1:]...)) }
	var out []shapeEdit
	out = append(out,
		shapeEdit{"one field too many", l.msg + " 7", tail},
		shapeEdit{"last field dropped", join(f[:len(f)-1]), (tail && len(f) > fixed) || l.alt},
	)
	if tail {
		out = append(out, shapeEdit{"cut below its fixed fields", join(f[:fixed-1]), false})
	}
	// A cut anywhere from after the verb to the start of the last fixed
	// field (a cut inside the last field leaves a shorter value of the
	// same type, which no syntax rule can tell from a real one; the
	// guests write each line with one write, so they never cut one).
	last := 0
	for i, at := 0, 0; i < fixed; i++ {
		at += strings.Index(l.msg[at:], f[i])
		last = at
		at += len(f[i])
	}
	for c := len(f[0]) + 1; c <= last; c++ {
		cut := l.msg[:c]
		out = append(out, shapeEdit{fmt.Sprintf("cut at byte %d", c), cut,
			l.alt && strings.TrimSpace(cut) == join(f[:len(f)-1])})
	}
	for i := 1; i < fixed; i++ {
		var edits []string
		switch l.kinds[i] {
		case 'u':
			edits = numEdits
		case 'i':
			edits = intEdits
		case 'x':
			edits = hexEdits
		case 'n':
			for _, e := range numEdits[:5] { // a name is not a number: no overflow
				edits = append(edits, "n"+e)
			}
			edits = append(edits, "n", "x0", "0")
		case 'K', 'S':
			k, v, _ := strings.Cut(f[i], "=")
			out = append(out, shapeEdit{"key " + k + " renamed", with(i, k+"x="+v), false})
			if l.kinds[i] == 'S' {
				continue
			}
			out = append(out, shapeEdit{"key " + k + " empty", with(i, k+"="), false})
			for _, e := range numEdits {
				out = append(out, shapeEdit{"key " + k + "=" + e, with(i, k+"="+e), false})
			}
			continue
		default:
			continue
		}
		out = append(out, shapeEdit{fmt.Sprintf("field %d empty", i), without(i), false})
		for _, e := range edits {
			out = append(out, shapeEdit{fmt.Sprintf("field %d = %q", i, e), with(i, e), false})
		}
	}
	return out
}

func shapeTrace(base []shapeLine, at int, msg string) *Report {
	lines := make([]string, len(base))
	for i, l := range base {
		m := l.msg
		if i == at {
			m = msg
		}
		lines[i] = line(l.t, l.who, m)
	}
	return Check([]byte(strings.Join(lines, "\n")+"\n"), 3)
}

func TestEveryMalformedLineIsRefused(t *testing.T) {
	base := shapeBase()
	if r := shapeTrace(base, -1, ""); len(r.Unreadable) != 0 || !r.OK() || r.OKWrites != 2 || r.OKReads != 1 || r.Dumps != 2 {
		t.Fatalf("base trace not clean: unreadable %q, violations %q, OKWrites=%d OKReads=%d Dumps=%d, want 2 1 2",
			r.Unreadable, Texts(r.Violations), r.OKWrites, r.OKReads, r.Dumps)
	}
	n := 0
	for i, l := range base {
		for _, e := range shapeEdits(l) {
			n++
			r := shapeTrace(base, i, e.msg)
			switch {
			case !r.OK():
				t.Errorf("%q, %s (%q): violations %q", l.msg, e.name, e.msg, Texts(r.Violations))
			case e.clean && len(r.Unreadable) != 0:
				t.Errorf("%q, %s (%q): allowed on purpose, but unreadable %q", l.msg, e.name, e.msg, r.Unreadable)
			case !e.clean && len(r.Unreadable) == 0:
				t.Errorf("%q, %s (%q): read clean, want refused", l.msg, e.name, e.msg)
			}
		}
	}
	if n < 300 {
		t.Fatalf("only %d edits: the edit generator lost a class", n)
	}
}

// A refused client line turns a linearizability failure into an
// inconclusive run, never a violation (SPEC.md invariant 22): the read of
// a refused put's value is not evidence, and a refused completion may be
// the one the history lacks (a stale read beside it is undecided too,
// review 1019 Y2: the history table is tainted by every refused H line).
func TestRefusedInvocationIsNoLinViolation(t *testing.T) {
	stale := []string{
		line(1.3, "n3.0", "H inv 3 1 get k0 barrier n1"),
		line(1.4, "n3.0", "H ok 3 0 -"), // missing after a completed write
	}
	if r := check(t, append(base(), stale...)...); !strings.Contains(strings.Join(Texts(r.Violations), "\n"), "linearizability: history of") {
		t.Fatalf("stale-read control: violations %q, want the stale read", Texts(r.Violations))
	}
	for name, tc := range map[string]struct {
		lines   []string // the lines added to base()
		refused string   // the message of the line among them the parse refuses
	}{
		"refused put, its value read": {[]string{
			line(1.5, "n3.0", "H inv 9 2 put k7 7.1 n0 extra"),
			line(1.6, "n3.0", "H ok 9 8"),
			line(1.7, "n3.0", "H inv 10 3 get k7 log n0"),
			line(1.8, "n3.0", "H ok 10 9 7.1"),
		}, "H inv 9 2 put k7 7.1 n0 extra"},
		"stale read and a refused duplicate completion": {append(stale, line(1.5, "n3.0", "H fail 1 x")), "H fail 1 x"},
		"stale read and a refused ack of a known op": {append(stale,
			line(1.5, "n3.0", "H inv 9 2 put k7 7.1 n0"), line(1.6, "n3.0", "H ok 9 8 1 2")), "H ok 9 8 1 2"},
	} {
		r := check(t, append(base(), tc.lines...)...)
		if !r.OK() {
			t.Errorf("%s: violations %q, want none", name, Texts(r.Violations))
		}
		if got := strings.Join(r.Inconclusive(), "\n"); !strings.Contains(got, "linearizability not decided") || !strings.Contains(got, tc.refused) {
			t.Errorf("%s: Inconclusive() = %q, want the undecided linearizability naming the refused line", name, got)
		}
	}
}

// The same class on the server side: "acked write never applied" and
// "was never logged" are checks on an absence, so a refused APPLY or APPEND
// line (it may be the missing one) makes them undecided, not violations:
// at the ack's index by the index gate, elsewhere by the table taint.
// The controls, without the refused line, keep both violations.
func TestRefusedServerLineIsNoAbsenceViolation(t *testing.T) {
	h := CmdHash("k0", "0.1")
	for _, tc := range []struct {
		name, refused, viol, undecided string   // the row's name, the refused line's message, the control's violation, the undecided reason
		trace                          []string // the control trace, without the refused line
	}{
		// One field too many: the index is at no known field (anyIdx).
		{"refused APPLY", "APPLY 5 3 " + h + " x", "acked write never applied", "not decided: a refused line names no index",
			noApplyTrace(true, true)},
		{"refused APPLY term", "APPLY 5 3x " + h, "acked write never applied", "not decided: a refused line names its index 5",
			noApplyTrace(true, true)},
		// The apply-table backstop (SPEC.md invariant 22): a refused APPLY
		// at another index leaves "never applied" undecided too.
		{"refused APPLY at another index", "APPLY 6 3x " + h, "acked write never applied", "no APPLY there, and a refused line may be the missing fact",
			noApplyTrace(true, true)},
		{"refused APPEND", "APPEND 5 3 0 " + h + " x", "was never logged", "past its commit, and a refused line may be the missing fact",
			noApplyTrace(false, false)},
	} {
		if got := strings.Join(Texts(check(t, tc.trace...).Violations), "\n"); !strings.Contains(got, tc.viol) {
			t.Errorf("%s control: no %q violation without the refused line", tc.name, tc.viol)
		}
		r := check(t, append(tc.trace, line(1.02, "n0.0", tc.refused))...)
		if got := strings.Join(Texts(r.Violations), "\n"); strings.Contains(got, tc.viol) {
			t.Errorf("%s: violations %q, want no %q", tc.name, got, tc.viol)
		}
		if got := strings.Join(r.Inconclusive(), "\n"); !strings.Contains(got, tc.undecided) || !strings.Contains(got, tc.refused) {
			t.Errorf("%s: Inconclusive() = %q, want %q naming %q", tc.name, got, tc.undecided, tc.refused)
		}
	}
}
