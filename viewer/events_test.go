package viewer

import (
	"bytes"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"testing"

	"go.escoza.com/mangosim/checker"
	"go.escoza.com/mangosim/mangosim"
	"go.escoza.com/mangosim/trace"
)

// The guest marks (SPEC 3a): a guest line that none of the op and raft cases
// took draws exactly one mark: event (an "EV <kind> ..." line, named by its
// kind, decided before anything else the line holds or ends in), assert (a
// "VIOLATION ..." line) or out (anything else the guest printed); out marks
// are bucketed per lane, event marks past maxEventMarks per lane and kind;
// Model.Kinds counts the event kinds. Before them, every such line drew
// nothing.

// isGuestMark says whether kind is one of the marks guestMark draws.
func isGuestMark(kind string) bool { return kind == "event" || kind == "assert" || kind == "out" }

// guestMarks lists the marks of the guest kinds of m in mark order, each as
// "kind:name@line+c" (":name" and "+c" only when set).
func guestMarks(m *Model) []string {
	var out []string
	for _, k := range m.Marks {
		if !isGuestMark(k.Kind) {
			continue
		}
		s := k.Kind
		if k.Name != "" {
			s += ":" + k.Name
		}
		s += "@" + strconv.Itoa(k.Line)
		if k.Count > 0 {
			s += fmt.Sprintf("+%d", k.Count)
		}
		out = append(out, s)
	}
	return out
}

// guideEvents is the event side of guide 04's example (seed 2 of the
// quickstart's buggy payment service, 04-reading-results.md "Find the lines
// in the trace"): four "EV effect" lines on n0.0 and one "EV ack" on n1.0,
// at the guide's times.
func guideEvents() []byte {
	return []byte(strings.Join([]string{
		"0.000000000 n0.0  spawn",
		"0.000000000 n1.0  spawn",
		"1.412216504 n0.0  | EV effect id=c1-pay-2",
		"1.412882266 n0.0  | EV effect id=c1-pay-2",
		"1.414110612 n0.0  | EV effect id=c1-pay-2",
		"1.417784050 n0.0  | EV effect id=c1-pay-2",
		"2.019843780 n1.0  | EV ack id=c1-pay-2",
		"3.000000000 sim   stop",
	}, "\n") + "\n")
}

// The guide's five EV lines are five event marks named by their kind, each
// on its line, time and lane; Model.Kinds counts the kinds sorted by name,
// and the page carries them.
func TestEventMarks(t *testing.T) {
	tr := guideEvents()
	m := Parse(tr, "guide")
	want := []string{"event:effect@2", "event:effect@3", "event:effect@4", "event:effect@5", "event:ack@6"}
	if got := guestMarks(m); fmt.Sprint(got) != fmt.Sprint(want) || len(m.Marks) != len(want) {
		t.Fatalf("marks = %q (all marks %+v), want %q", got, m.Marks, want)
	}
	wantT := []int64{1412216504, 1412882266, 1414110612, 1417784050, 2019843780}
	for i, k := range m.Marks {
		if k.T != wantT[i] || k.Lane != i/4 || k.Count != 0 || k.Hit {
			t.Errorf("mark %d = %+v, want t=%d lane=%d", i, k, wantT[i], i/4)
		}
	}
	if got := fmt.Sprint(m.Kinds); got != "[{ack 1} {effect 4}]" {
		t.Errorf("kinds = %s, want [{ack 1} {effect 4}] (sorted by name)", got)
	}
	if page := render(t, tr); !strings.Contains(page, `"kinds":[{"name":"ack","count":1},{"name":"effect","count":4}]`) {
		t.Error("the page does not carry the event kinds")
	}
}

// Kinds are sorted by name whatever the line order, and count every EV line
// of the kind, named with or without fields; a bare "EV" is output.
func TestKindsSortedAndCounted(t *testing.T) {
	tr := []byte(strings.Join([]string{
		"0.000000000 n0.0  spawn",
		line(0.1, "n0.0", "EV zeta id=1"),
		line(0.2, "n1.0", "EV alpha id=2"),
		line(0.3, "n0.0", "EV zeta id=3"),
		line(0.4, "n0.0", "EV zeta"),
		line(0.5, "n0.0", "EV"),
		"1.000000000 sim   stop",
	}, "\n") + "\n")
	m := Parse(tr, "kinds")
	if got := fmt.Sprint(m.Kinds); got != "[{alpha 1} {zeta 3}]" {
		t.Errorf("kinds = %s, want [{alpha 1} {zeta 3}]", got)
	}
	want := []string{"event:zeta@1", "event:alpha@2", "event:zeta@3", "event:zeta@4", "out@5"}
	if got := guestMarks(m); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("marks = %q, want %q", got, want)
	}
}

// A guest "VIOLATION <msg>" line is an assert mark. The shape is sim's own
// ("VIOLATION " with the space, sim/sim.go builtin): a bare "VIOLATION" or a
// line with the word elsewhere is output. Assert marks are never merged:
// two at one instant stay two.
func TestAssertMarks(t *testing.T) {
	tr := []byte(strings.Join([]string{
		"0.000000000 n0.0  spawn",
		line(0.1, "n0.0", "VIOLATION balance negative"),
		line(0.2, "n0.0", "VIOLATION"),
		line(0.3, "n0.0", "x VIOLATION y"),
		line(0.4, "n0.0", "VIOLATION "),
		line(0.5, "n0.0", "VIOLATION a"),
		line(0.5, "n0.0", "VIOLATION b"),
		"1.000000000 sim   stop",
	}, "\n") + "\n")
	m := Parse(tr, "assert")
	want := []string{"assert@1", "out@2", "out@3", "assert@4", "assert@5", "assert@6"}
	if got := guestMarks(m); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("marks = %q, want %q", got, want)
	}
	if len(m.Kinds) != 0 {
		t.Errorf("kinds = %+v, want none", m.Kinds)
	}
}

// Every other guest line is an out mark on its line, and the page has the
// output checkbox (on by default only for a trace without EV lines, which
// the script decides from Model.Kinds).
func TestOutMarks(t *testing.T) {
	ls := []string{"0.000000000 n0.0  spawn"}
	for i, msg := range []string{"step 1 ok", "=== RUN   TestFetch", "    flaky_test.go:19: Fetch: flaky: backend timed out", "--- FAIL: TestFetch (0.05s)", "panic: oops"} {
		ls = append(ls, line(0.1*float64(i+1), "n0.0", msg))
	}
	tr := []byte(strings.Join(append(ls, "1.000000000 sim   stop"), "\n") + "\n")
	m := Parse(tr, "out")
	want := []string{"out@1", "out@2", "out@3", "out@4", "out@5"}
	if got := guestMarks(m); fmt.Sprint(got) != fmt.Sprint(want) || len(m.Marks) != len(want) {
		t.Fatalf("marks = %q (all %+v), want %q", got, m.Marks, want)
	}
	for i, k := range m.Marks {
		if k.Name != "" || k.Count != 0 || k.T != int64(i+1)*1e8 || k.Lane != 0 {
			t.Errorf("mark %d = %+v", i, k)
		}
	}
	if len(m.Kinds) != 0 {
		t.Errorf("kinds = %+v, want none", m.Kinds)
	}
	page := render(t, tr)
	for _, w := range []string{`id="cOut"`, `id="cEv"`, `$("cOut").checked = M.kinds.length === 0`, `"kinds":[]`} {
		if !strings.Contains(page, w) {
			t.Errorf("page lacks %s", w)
		}
	}
}

// A guest line draws at most one mark (SPEC invariant 5): the op, raft and
// dump lines keep what they drew before and draw no out mark; an EV line is
// one event mark first, whatever else it holds or ends in ("EV conn
// result=refused" is the service's own event, not an injected fault; "EV io
// err=[ERROR]" is its event, not a warning; a line whose fields the kit
// cannot read is still its event); a [WARN] or [ERROR] line that is no event
// is a warn mark, whatever else its first word says; a VIOLATION line one
// assert mark, never an out mark too. The event class is the kit's own
// (eventKind, TestEventClassIsTheKits): no case variant, extension or other
// position of "EV" makes an event, and a bare "EV" is output; a tab after
// EV is the separator it is for the kit. name is the kind of an event mark.
func TestGuestLineOneMark(t *testing.T) {
	h := checker.CmdHash("k0", "0.1")
	rows := []struct{ who, msg, mark, name string }{
		{"n3.0", "H inv 1 0 put k0 0.1 n0", "", ""},
		{"n3.0", "H ok 1 5", "", ""},
		{"n3.0", "H fail 2 notleader n1", "", ""},
		{"n3.0", "H info 3 0 timeout", "", ""},
		{"n0.0", "LEADER 2", "leader", ""},
		{"n0.0", "APPEND 5 2 0 " + h, "append", ""},
		{"n0.0", "APPLY 5 2 " + h, "apply", ""},
		{"n0.0", "CHAIN 5 aa", "", ""},
		{"n0.0", "DUMP first=4 last=6 commit=6 applied=6 snap=0 term=2 state=Leader", "", ""},
		{"n0.0", "LOG 5 2 0 aaaa", "", ""},
		{"n0.0", "raft: [WARN]  raft: heartbeat timeout reached", "warn", ""},
		{"n0.0", "x [ERROR] y", "warn", ""},
		{"n0.0", "EV effect id=p1", "event", "effect"},
		{"n0.0", "EV effect id=[WARN]", "event", "effect"},
		{"n0.0", "EV conn result=refused", "event", "conn"},
		{"n0.0", "EV io err=[ERROR]", "event", "io"},
		{"n0.0", "EV effect id", "event", "effect"},
		{"n0.0", "EV\tx", "event", "x"},
		{"n0.0", "ev x", "out", ""},
		{"n0.0", "Ev x", "out", ""},
		{"n0.0", "EVENT x", "out", ""},
		{"n0.0", "EVX y", "out", ""},
		{"n0.0", "xEV y", "out", ""},
		{"n0.0", "EV=v x", "out", ""},
		{"n0.0", "EV", "out", ""},
		{"n0.0", "EV ", "out", ""},
		{"n0.0", "EV\v x", "out", ""},
		{"n0.0", "EV\u00a0x", "out", ""}, // a non-breaking space: not a separator for the kit, so not an event
		{"n0.0", "x EV y", "out", ""},
		{"n0.0", "VIOLATION EV x", "assert", ""},
		{"n0.0", "VIOLATION balance negative", "assert", ""},
		{"n0.0", "VIOLATION balance [ERROR]", "warn", ""},
		{"n0.0", "step ok", "out", ""},
		{"n0.0", "", "", ""},
		{"n0.0", "dial n1:7000 refused", "fault", ""},
		{"n0.0", "FSM {}", "out", ""},
	}
	ls := []string{"0.000000000 n0.0  spawn", "0.000000000 n3.0  spawn"}
	for i, r := range rows {
		ls = append(ls, line(0.1+0.1*float64(i), r.who, r.msg)) // 100 ms apart: one bucket each
	}
	m := Parse([]byte(strings.Join(ls, "\n")+"\n"), "one")
	for i, r := range rows {
		var got []string
		for _, k := range m.Marks {
			if k.Line == i+2 {
				got = append(got, k.Kind)
				if k.Kind == "event" && k.Name != r.name {
					t.Errorf("line %d (%q): event of kind %q, want %q", i+2, r.msg, k.Name, r.name)
				}
			}
		}
		if r.mark == "" && len(got) != 0 || r.mark != "" && fmt.Sprint(got) != "["+r.mark+"]" {
			t.Errorf("line %d (%q): marks %q, want %q", i+2, r.msg, got, r.mark)
		}
	}
	if got := fmt.Sprint(m.Kinds); got != "[{conn 1} {effect 3} {io 1} {x 1}]" {
		t.Errorf("kinds = %s, want [{conn 1} {effect 3} {io 1} {x 1}]", got)
	}
	if page := render(t, []byte(strings.Join(ls, "\n")+"\n")); !strings.Contains(page, `"kinds":[{"name":"conn","count":1},{"name":"effect","count":3},{"name":"io","count":1},{"name":"x","count":1}]`) {
		t.Error("the page does not carry every event kind, refused and [ERROR] lines included")
	}
}

// TestEventClassIsTheKits ties the viewer's event class (eventKind, through
// Parse) to the kit's own EV reader, checker.ParseEvents: the reader that
// gives an EV line its meaning, so the two cannot drift. The same guest lines
// are events for both, of the same kind. The corpus is every shape around the
// "EV <kind>" boundary: the first word (the exact "EV", its case variants,
// extensions of it, a word holding it, "EV="), what follows it (each white
// space byte of Go regexp's \s, a \v and a non-breaking space, which are none
// there, two of them, nothing), the kind (a word, a letter, none, a \v and a
// non-breaking space inside it) and the rest (none, a field, "result=refused",
// "err=[ERROR]", a field the kit cannot read, each behind a space; then a
// field behind a tab, a form feed and a carriage return, the other three
// bytes of \s a trace line holds after the kind: each ends the kind, as it
// ends the kit's (\S+), so a kind cut at a space only fails on these rows;
// and one behind a \v, which ends nothing for either reader, so it is inside
// the kind). A line the kit reads is an event of that kind for the viewer; a
// line the kit reports as a malformed event is still an event for the viewer
// (the kit drops it and warns; the page draws it, SPEC 5); every other line
// is no event for the viewer either, and draws exactly one other mark. Then
// the writer's own lines (mangosim.Format), kind and values whatever they
// hold, are events of the kind it wrote for both. A widened gate (a
// case-insensitive or prefix "EV", a \v as a separator) fails here on the row
// it widens.
func TestEventClassIsTheKits(t *testing.T) {
	heads := []string{"EV", "ev", "Ev", "eV", "EVEN", "EVX", "xEV", "EV=", "E"}
	seps := []string{" ", "\t", "\v", "\f", "\r", "  ", " \t", "\u00a0", ""}
	kinds := []string{"effect", "x", "", "a\vb", "a\u00a0b"}
	// A field behind a tab, a form feed and a carriage return (the other bytes
	// of \s a trace line holds after the kind: each ends it), then one behind
	// a \v (no separator for either reader, so it is inside the kind).
	rests := []string{"", " id=1", " result=refused", " err=[ERROR]", " [WARN] refused",
		"\tresult=x", "\frun=1", "\rerr=[ERROR]", "\vresult=x"}
	var msgs []string
	for _, h := range heads {
		for _, s := range seps {
			for _, k := range kinds {
				for _, r := range rests {
					msgs = append(msgs, h+s+k+r)
				}
			}
		}
	}
	// One trace, one second per line (under 4000 lines, so a bucket is under
	// a second wide), so no two out marks share a bucket and every mark keeps
	// its own line; the marks are read back per line.
	ls := make([]string, len(msgs))
	for i, msg := range msgs {
		ls[i] = line(float64(i+1), "n0.0", msg)
	}
	byLine := map[int][]Mark{} // trace line -> its marks
	for _, k := range Parse([]byte(strings.Join(ls, "\n")+"\n"), "kits").Marks {
		byLine[k.Line] = append(byLine[k.Line], k)
	}
	nEv, nMal := 0, 0
	for i, msg := range msgs {
		vk, vev, others := "", false, []string{}
		for _, k := range byLine[i] {
			if k.Kind == "event" {
				vk, vev = k.Name, true
			} else {
				others = append(others, k.Kind)
			}
		}
		kk, kev, kmal := "", false, false
		if evs, warns := checker.ParseEvents([]byte(ls[i])); len(evs) == 1 {
			kk, kev = evs[0].Kind, true
		} else {
			for _, w := range warns {
				kmal = kmal || strings.Contains(w, "malformed event")
			}
		}
		switch {
		case kev:
			nEv++
			if !vev || vk != kk {
				t.Errorf("%q: an event of kind %q for the kit; the viewer draws an event %v of kind %q (other marks %q)", msg, kk, vev, vk, others)
			}
		case kmal:
			nMal++
			if !vev {
				t.Errorf("%q: a malformed event for the kit; the viewer draws no event (%q)", msg, others)
			}
		default:
			if vev {
				t.Errorf("%q: no event for the kit; the viewer draws an event of kind %q", msg, vk)
			}
			if len(others) != 1 {
				t.Errorf("%q: no event, so one other mark; the viewer draws %d: %q", msg, len(others), others)
			}
		}
	}
	if nEv == 0 || nMal == 0 {
		t.Fatalf("%d corpus lines: %d kit events, %d malformed; the corpus no longer reaches both", len(msgs), nEv, nMal)
	}
	t.Logf("%d corpus lines: %d events for both, %d malformed events (events for the viewer, warnings for the kit), %d no event for either", len(msgs), nEv, nMal, len(msgs)-nEv-nMal)
	// The writer: mangosim.Event writes "EV ", the kind and its fields, and
	// never anything else, so every line it can write is an event of the kind
	// it wrote, for the viewer and for the kit, whatever the values hold.
	for _, c := range []struct {
		kind string
		kv   []any
	}{
		{"effect", nil},
		{"conn", []any{"result", "refused"}},
		{"io", []any{"err", "[ERROR]"}},
		{"kv.inv", []any{"id", "p1", "op", "put", "key", "k", "val", "v"}},
		{"lease.acquire", []any{"lease", "db", "holder", "n1.0", "ttl", "150ms"}},
		{"a b", nil},           // a space in the kind: the writer writes "_"
		{"", []any{"id", "x"}}, // no kind: the writer writes "_"
		{"effect", []any{"msg", `a "quoted" [WARN] value`, "n", 7}},
	} {
		msg := mangosim.Format(c.kind, c.kv...)
		one := line(1, "n0.0", msg) + "\n"
		var vk string
		var vev bool
		var others []string
		for _, k := range Parse([]byte(one), "writer").Marks {
			if k.Kind == "event" {
				vk, vev = k.Name, true
			} else {
				others = append(others, k.Kind)
			}
		}
		evs, _ := checker.ParseEvents([]byte(one))
		if !vev || len(evs) != 1 || vk != evs[0].Kind || len(others) != 0 {
			t.Errorf("mangosim.Format(%q, %v) = %q: the viewer draws event %v of kind %q and %q, the kit reads %+v", c.kind, c.kv, msg, vev, vk, others, evs)
		}
	}
}

// TestEventKindCutsAtRegExpSpace pins the white space of eventKind to Go
// regexp's \s, " \t\n\f\r" (SPEC invariant 5), on both sides of the kind: a
// byte of that set after EV opens the kind, and the first one after the kind
// ends it; no other byte does either. TestEventClassIsTheKits ties the bytes
// a trace line can hold to the kit's own reader, through Parse; this one asks
// eventKind directly, so the \n is covered too (it ends a trace line before
// it can sit inside a message). Every byte 0-255 is asked on each side
// against the set written here, so a set with a byte removed, a wider one (a
// \v, U+0085 or U+00A0, which strings.Fields and unicode.IsSpace take for
// white space) or a kind cut at a space only fails on the byte that moved.
// Then the shapes themselves, the kind "conn" as the SPEC's examples have it.
func TestEventKindCutsAtRegExpSpace(t *testing.T) {
	const ws = " \t\n\f\r" // Go regexp's \s, the set the SPEC names
	for b := 0; b < 256; b++ {
		c := string(byte(b))
		inSet := strings.IndexByte(ws, byte(b)) >= 0
		wKind, wOK := "", false
		if inSet {
			wKind, wOK = "conn", true
		}
		if kind, ok := eventKind("EV" + c + "conn"); kind != wKind || ok != wOK {
			t.Errorf("EV, byte %#02x, conn: eventKind = %q, %v; want %q, %v", b, kind, ok, wKind, wOK)
		}
		msg, want := "EV conn"+c+"x", "conn"+c+"x" // a byte outside the set is inside the kind
		if inSet {
			want = "conn"
		}
		if kind, ok := eventKind(msg); !ok || kind != want {
			t.Errorf("EV, a space, conn, byte %#02x, x: eventKind = %q, %v; want %q, true", b, kind, ok, want)
		}
	}
	for _, r := range []struct{ msg, kind string }{
		// A field behind each byte of the set: the kind ends at it.
		{"EV conn result=x", "conn"},
		{"EV conn\tresult=x", "conn"},
		{"EV conn\nresult=x", "conn"},
		{"EV conn\fresult=x", "conn"},
		{"EV conn\rresult=x", "conn"},
		// A \v and a non-breaking space: inside the kind, for the kit's (\S+) too.
		{"EV conn\vresult=x", "conn\vresult=x"},
		{"EV conn\u00a0result=x", "conn\u00a0result=x"},
		{"EV conn\v x", "conn\v"},
		{"EV conn\u00a0 x", "conn\u00a0"},
		// The whole set opens the kind and ends it; nothing after it is fine too.
		{"EV\tconn\tx", "conn"},
		{"EV \t\n\f\rconn \t\n\f\rx", "conn"},
		{"EV conn", "conn"},
		{"EV conn\t", "conn"},
	} {
		if kind, ok := eventKind(r.msg); !ok || kind != r.kind {
			t.Errorf("eventKind(%q) = %q, %v; want %q, true", r.msg, kind, ok, r.kind)
		}
	}
}

// stamp formats a virtual time as the host prints it.
func stamp(sec, nsec int64) string { return fmt.Sprintf("%d.%09d", sec, nsec) }

// Out marks are bucketed per lane: at most one per markBuckets-th of the
// run (integer ns), the first line of a bucket keeping the mark and counting
// the lines merged into it. A 4 s run has 1 ms buckets: [0, 1 ms), [1 ms,
// 2 ms), [2 ms, 3 ms) and so on (stamp takes seconds and nanoseconds).
func TestOutMarksBucketed(t *testing.T) {
	ls := []string{
		"0.000000000 n0.0  spawn", "0.000000000 n1.0  spawn",
		stamp(0, 0) + " n0.0  | a",       // bucket 0
		stamp(0, 500000) + " n0.0  | b",  // bucket 0: merged
		stamp(0, 900000) + " n1.0  | c",  // lane 1, bucket 0: its own mark
		stamp(0, 1000000) + " n0.0  | d", // bucket 1
		stamp(0, 1999999) + " n0.0  | e", // bucket 1: merged
		stamp(0, 2900000) + " n0.0  | f", // bucket 2
		stamp(4, 0) + " sim   stop",
	}
	// Line 7 is the "f" line: the eighth line of the trace, at 2.9 ms, in
	// bucket 2. Line 6 ("e", 1.999999 ms) is bucket 1 with "d" and merges into
	// d's mark, so it draws no mark of its own. Each kept mark keeps its own
	// line's time and lane: a and d on lane 0, c on lane 1, f on lane 0.
	m := Parse([]byte(strings.Join(ls, "\n")+"\n"), "buckets")
	want := []string{"out@2+1", "out@4", "out@5+1", "out@7"}
	if got := guestMarks(m); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("marks = %q, want %q", got, want)
	}
	if len(m.Marks) != len(want) {
		t.Fatalf("%d marks, want %d", len(m.Marks), len(want))
	}
	for i, k := range m.Marks {
		if k.Lane != [4]int{0, 1, 0, 0}[i] || k.T != [4]int64{0, 900000, 1000000, 2900000}[i] {
			t.Errorf("mark %d = %+v", i, k)
		}
	}
}

// The bound holds on a large trace: 10,000 output lines a millisecond apart
// over a 10 s run (2.5 ms buckets) give 4000 out marks, and every line is
// still stood for (the sum of Count + 1 is the number of lines).
func TestOutMarksBounded(t *testing.T) {
	var b strings.Builder
	b.WriteString("0.000000000 n0.0  spawn\n")
	for i := 0; i < 10000; i++ {
		fmt.Fprintf(&b, "%s n0.0  | line %d\n", stamp(int64(i/1000), int64(i%1000)*1_000_000), i)
	}
	b.WriteString("10.000000000 sim   stop\n")
	m := Parse([]byte(b.String()), "bound")
	var n, lines int
	for _, k := range m.Marks {
		if k.Kind != "out" {
			t.Fatalf("a mark that is not out: %+v", k)
		}
		n++
		lines += k.Count + 1
	}
	if n != markBuckets || lines != 10000 {
		t.Errorf("%d out marks standing for %d lines, want %d marks for 10000 lines", n, lines, markBuckets)
	}
}

// A run shorter than markBuckets nanoseconds has no 1/4000 to take: the
// bucket is one ns, so lines a ns apart keep their marks and lines at one
// instant merge (and nothing divides by zero).
func TestOutMarksShortRun(t *testing.T) {
	for _, c := range []struct {
		name  string
		lines []string
		end   int64
		want  string
	}{
		{"one line at t=0", []string{stamp(0, 0) + " n0.0  | a"}, 0, "[out@1]"},
		{"one instant", []string{stamp(0, 0) + " n0.0  | a", stamp(0, 0) + " n0.0  | b", stamp(0, 0) + " n0.0  | c"}, 0, "[out@1+2]"},
		{"one ns apart", []string{stamp(0, 0) + " n0.0  | a", stamp(0, 1000) + " n0.0  | b", stamp(0, 2000) + " n0.0  | c"}, 2000, "[out@1 out@2 out@3]"},
	} {
		m := Parse([]byte(strings.Join(append([]string{"0.000000000 n0.0  spawn"}, c.lines...), "\n")+"\n"), "short")
		if m.End != c.end || fmt.Sprint(guestMarks(m)) != c.want {
			t.Errorf("%s: end %d, marks %s, want end %d and %s", c.name, m.End, guestMarks(m), c.end, c.want)
		}
	}
}

// Marks stay in time order after bucketing (the page's lowerBound window
// reads them sorted): guest marks interleave with the others at their times.
func TestMarksSorted(t *testing.T) {
	for _, c := range []struct {
		name string
		tr   []byte
	}{
		{"guide", guideEvents()},
		{"fixture", fixture(t)},
		{"mixed", []byte(strings.Join([]string{
			"0.000000000 n0.0  spawn",
			line(0.1, "n0.0", "step 1"),
			line(0.15, "n0.0", "EV effect id=p1"),
			line(0.2, "n0.0", "LEADER 1"),
			line(0.25, "n0.0", "step 2"),
			line(0.3, "n0.0", "VIOLATION x"),
			"0.400000000 n0.0  KILL",
			line(0.45, "n0.0", "step 3"),
			line(0.5, "n0.0", "EV ack id=p1"),
			"1.000000000 sim   stop",
		}, "\n") + "\n")},
	} {
		name, tr := c.name, c.tr
		m := Parse(tr, name)
		var order []string
		for i, k := range m.Marks {
			if i > 0 && k.T < m.Marks[i-1].T {
				t.Errorf("%s: marks out of time order at %d: %+v after %+v", name, k.T, k, m.Marks[i-1])
			}
			order = append(order, k.Kind)
		}
		if name == "mixed" && fmt.Sprint(order) != "[out event leader out assert fault out event]" {
			t.Errorf("mixed: mark order = %q", order)
		}
	}
}

// manyEvents is a trace of n EV lines in kinds a, b and c alternating on two
// lanes, a millisecond apart, with one "EV d" line first and one "EV e" line
// last: two kinds a bucket walk could lose at its ends.
func manyEvents(n int) []byte {
	var b strings.Builder
	b.WriteString("0.000000000 n0.0  spawn\n0.000000000 n1.0  spawn\n")
	b.WriteString(stamp(0, 0) + " n0.0  | EV d i=0\n")
	kinds, lanes := []string{"a", "b", "c"}, []string{"n0.0", "n1.0"}
	for i := 0; i < n-2; i++ {
		fmt.Fprintf(&b, "%s %s  | EV %s i=%d\n", stamp(int64(i/1000), int64(i%1000)*1_000_000), lanes[(i/3)%2], kinds[i%3], i+1)
	}
	fmt.Fprintf(&b, "%s n1.0  | EV e i=%d\n", stamp(int64((n-2)/1000)+10, 0), n-1)
	fmt.Fprintf(&b, "%s sim   stop\n", stamp(int64((n-2)/1000)+11, 0))
	return []byte(b.String())
}

// Past maxEventMarks the event marks are bucketed per lane and kind, and no
// kind disappears: each kind keeps at least one mark, every line is stood
// for, and the kinds a, b and c of both lanes stay apart. At the bound
// itself the marks stay one per line.
func TestKindsSurviveBucketing(t *testing.T) {
	for _, c := range []struct {
		n       int
		bucketd bool
	}{{maxEventMarks, false}, {maxEventMarks + 1, true}} {
		m := Parse(manyEvents(c.n), "many")
		perKind, lines := map[string]int{}, 0
		onePerLine := true
		for _, k := range m.Marks {
			if k.Kind != "event" {
				t.Fatalf("n=%d: a mark that is not an event: %+v", c.n, k)
			}
			perKind[k.Name]++
			lines += k.Count + 1
			onePerLine = onePerLine && k.Count == 0
		}
		if lines != c.n {
			t.Errorf("n=%d: the marks stand for %d lines", c.n, lines)
		}
		if got := fmt.Sprint(m.Kinds); got != fmt.Sprintf("[{a %d} {b %d} {c %d} {d 1} {e 1}]", (c.n-2+2)/3, (c.n-2+1)/3, (c.n-2)/3) {
			t.Errorf("n=%d: kinds = %s", c.n, got)
		}
		for _, k := range m.Kinds {
			if perKind[k.Name] == 0 {
				t.Errorf("n=%d: kind %q lost its last mark", c.n, k.Name)
			}
		}
		if c.bucketd && (onePerLine || len(m.Marks) >= c.n) {
			t.Errorf("n=%d: %d event marks, want them bucketed below the line count", c.n, len(m.Marks))
		}
		if !c.bucketd && (!onePerLine || len(m.Marks) != c.n) {
			t.Errorf("n=%d: %d event marks, want one per line", c.n, len(m.Marks))
		}
		// The first and last event lines keep their own marks.
		for _, k := range m.Marks {
			if (k.Name == "d" && k.Line != 2) || (k.Name == "e" && k.Line != c.n+1) {
				t.Errorf("n=%d: an end kind's mark points at line %d: %+v", c.n, k.Line, k)
			}
		}
	}
}

// Under maxEventMarks the event marks stay one per line, in a trace whose out
// marks are bucketed: two EV lines of one kind on one lane at one instant,
// beside two output lines at that instant, give two event marks and one out
// mark standing for both lines.
func TestEventsNotBucketedUnderBound(t *testing.T) {
	ls := []string{
		"0.000000000 n0.0  spawn",
		stamp(0, 0) + " n0.0  | EV a i=1",
		stamp(0, 0) + " n0.0  | EV a i=2",
		stamp(0, 0) + " n0.0  | x",
		stamp(0, 0) + " n0.0  | y",
		stamp(1, 0) + " sim   stop",
	}
	m := Parse([]byte(strings.Join(ls, "\n")+"\n"), "under")
	if got := fmt.Sprint(guestMarks(m)); got != "[event:a@1 event:a@2 out@3+1]" {
		t.Errorf("marks = %s, want [event:a@1 event:a@2 out@3+1]", got)
	}
	if got := fmt.Sprint(m.Kinds); got != "[{a 2}]" {
		t.Errorf("kinds = %s, want [{a 2}]", got)
	}
}

// The page and the model are a pure function of the trace: two runs agree
// byte for byte (no map reaches the output, no clock).
func TestRenderTwiceIdentical(t *testing.T) {
	for _, tr := range [][]byte{guideEvents(), manyEvents(maxEventMarks + 1)} {
		if a, b := render(t, tr), render(t, tr); a != b {
			t.Error("two renders differ")
		}
		if a, b := modelJSON(t, Parse(tr, "x")), modelJSON(t, Parse(tr, "x")); !bytes.Equal(a, b) {
			t.Error("two models differ")
		}
	}
}

// guestDraw classifies a guest line by what its writers say it is, never by
// the order of viewer.go's cases (the first oracle copied that order and so
// agreed with the bug it should have caught: an EV line drawn as a fault or a
// warning). It is the oracle of checkGuestMarks and returns the mark kind the
// line draws, "" for a line that draws no guest mark (an op, raft or dump
// line, a line ending in "refused", a warn line), and the event kind.
//
// The event class is the kit's own: checker.ParseEvents, the reader that gives
// an EV line its meaning, is asked first, so an event line is an event
// whatever else it holds or ends in, as mangosim.Event wrote it. A line whose
// fields the kit cannot read it reports as a malformed event: still an event
// line, of the kind eventKind reads (the shape TestEventClassIsTheKits ties
// to the kit's); the kit drops it and warns, the page draws it (SPEC 5).
// Then, in the order the regex reader and sim's check fixed: the op and raft
// words (H, LEADER, APPEND, APPLY, CHAIN, DUMP, LOG) draw what they drew
// before the guest marks; a line ending in "refused" is a fault mark; a line
// holding "[WARN]" or "[ERROR]" is a warn mark; "VIOLATION <msg>" (the space
// included, sim's built-in check) an assert mark; anything else output.
func guestDraw(line string) (kind, name string) {
	msg := trace.Parse(line).Msg
	if evs, warns := checker.ParseEvents([]byte(line)); len(evs) == 1 {
		return "event", evs[0].Kind
	} else if len(evs) == 0 && len(warns) == 1 && strings.Contains(warns[0], "malformed event") {
		k, _ := eventKind(msg)
		return "event", k
	}
	f := strings.Fields(msg)
	if len(f) == 0 || strings.HasSuffix(msg, "refused") {
		return "", ""
	}
	switch f[0] {
	case "H", "LEADER", "APPEND", "APPLY", "CHAIN", "DUMP", "LOG":
		return "", ""
	}
	if strings.Contains(msg, "[WARN]") || strings.Contains(msg, "[ERROR]") {
		return "", ""
	}
	if strings.HasPrefix(msg, "VIOLATION ") {
		return "assert", ""
	}
	return "out", ""
}

// checkGuestMarks is the oracle of the guest marks on a parsed trace: every
// guest line the reader reads has at most one mark, of the class guestDraw
// gives it; each event, assert or out mark stands on a guest line of its
// class, at its time and lane; bucketing loses nothing (the lines a mark
// stands for, Count + 1, sum to its class's line count per lane and kind,
// and assert marks are never merged); event marks are one per line under
// maxEventMarks; Model.Kinds is the sorted per-kind count of the EV lines;
// and the marks are in time order.
func checkGuestMarks(t *testing.T, name string, m *Model) {
	t.Helper()
	type cls struct {
		lane int
		kind string
		name string
	}
	want, got := map[cls]int{}, map[cls]int{}
	kindCount := map[string]int{}
	nEvent := 0
	byLine := map[int][]Mark{} // line -> the marks on it
	for _, k := range m.Marks {
		byLine[k.Line] = append(byLine[k.Line], k)
	}
	for li, l := range m.Lines {
		ln := trace.Parse(l)
		if ln.Kind != trace.Guest {
			continue
		}
		lt, who, ok := timedPrefix(l)
		node, _, okWho := trace.ParseWho(who)
		if !ok || !okWho || ln.Pre.Who != who {
			continue // the reader's own gates: the line draws nothing
		}
		kind, kname := guestDraw(l)
		if marks := byLine[li]; len(marks) > 1 {
			t.Errorf("%s: line %d draws %d marks: %+v", name, li, len(marks), marks)
		}
		for _, k := range byLine[li] {
			if k.Lane != node || k.T != lt {
				t.Errorf("%s: line %d: mark %+v is not at the line's lane %d and time %d", name, li, k, node, lt)
			}
		}
		if kind == "" {
			continue
		}
		want[cls{node, kind, kname}]++
		if kind == "event" {
			kindCount[kname]++
		}
	}
	var last int64
	for _, k := range m.Marks {
		if k.T < last {
			t.Errorf("%s: marks out of time order at line %d: %d after %d", name, k.Line, k.T, last)
		}
		last = k.T
		if !isGuestMark(k.Kind) {
			continue
		}
		if k.Line < 0 || k.Line >= len(m.Lines) {
			t.Errorf("%s: mark %+v points at no line", name, k)
			continue
		}
		ln := trace.Parse(m.Lines[k.Line])
		if kind, kname := guestDraw(m.Lines[k.Line]); ln.Kind != trace.Guest || kind != k.Kind || kname != k.Name {
			t.Errorf("%s: mark %+v stands on a line of class %q %q", name, k, kind, kname)
			continue
		}
		if node, _, _ := trace.ParseWho(ln.Pre.Who); node != k.Lane {
			t.Errorf("%s: mark %+v is not on the lane of its line", name, k)
		}
		if k.Count < 0 || k.Count > 0 && k.Kind == "assert" {
			t.Errorf("%s: mark %+v merges %d lines", name, k, k.Count)
		}
		got[cls{k.Lane, k.Kind, k.Name}] += k.Count + 1
		if k.Kind == "event" {
			nEvent += k.Count + 1
		}
	}
	for c, n := range want {
		if got[c] != n {
			t.Errorf("%s: lane %d %q %q: the marks stand for %d lines, want %d", name, c.lane, c.kind, c.name, got[c], n)
		}
	}
	for c, n := range got {
		if want[c] != n {
			t.Errorf("%s: lane %d %q %q: marks for %d lines the reader does not read as that class (want %d)", name, c.lane, c.kind, c.name, n, want[c])
		}
	}
	if nEvent <= maxEventMarks {
		for _, k := range m.Marks {
			if k.Kind == "event" && k.Count != 0 {
				t.Errorf("%s: %d event lines, under the bound, yet a merged mark %+v", name, nEvent, k)
			}
		}
	}
	names := make([]string, 0, len(kindCount))
	for n := range kindCount {
		names = append(names, n)
	}
	sort.Strings(names)
	if len(m.Kinds) != len(names) {
		t.Errorf("%s: kinds %+v, want %d", name, m.Kinds, len(names))
	}
	for i, k := range m.Kinds {
		if i < len(names) && (k.Name != names[i] || k.Count != kindCount[names[i]]) {
			t.Errorf("%s: kinds[%d] = %+v, want {%s %d}", name, i, k, names[i], kindCount[names[i]])
		}
	}
}
