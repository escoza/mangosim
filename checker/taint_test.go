package checker

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
)

// The refusal taint as a property (SPEC.md invariant 22, review 1019
// Y1-Y2): on a trace with no refused line, refusing any one line never adds
// a violation. Each base line gets its shape edits (failshape_test.go), the
// refusal edits below and a deletion. A refused edit (Unreadable names a
// trace line) adds no violation; an edit the checker does not refuse (it
// skips it as no raft fact, or reads it as another valid line) adds none
// beyond what deleting the line does. The deletion is the control: on the
// absence bases each load-bearing line is listed, and its deletion must
// raise a violation, so the refused edits of that line reach the absence
// check that reads it.

// refusalEdits are the edits of one trace line beyond its shape edits: the
// body replaced by "H garbage", the verb's last letter changed (and an
// invocation's op kind's), the node prefix made unparsable, the line
// repeated, an invocation moved onto the id of another op (dupID, ""
// = none), and every prefix edit (prefixEdits).
func refusalEdits(l, dupID string) [][2]string {
	bar := strings.Index(l, " | ")
	head, msg := l[:bar], l[bar+3:]
	f := strings.Fields(msg)
	bump := func(i int) string {
		g := append([]string(nil), f...)
		last := byte('x')
		if strings.HasSuffix(g[i], "x") {
			last = 'y'
		}
		g[i] = g[i][:len(g[i])-1] + string(last)
		return head + " | " + strings.Join(g, " ")
	}
	verb := 0
	if f[0] == "H" && len(f) > 1 {
		verb = 1
	}
	out := [][2]string{
		{"body H garbage", head + " | H garbage"},
		{"verb letter", bump(verb)},
		{"node prefix", strings.Fields(head)[0] + " n3.0x | " + msg},
		{"repeated", l + "\n" + l},
	}
	if verb == 1 && f[1] == "inv" && len(f) > 4 {
		out = append(out, [2]string{"kind letter", bump(4)})
		if dupID != "" {
			g := append([]string(nil), f...)
			g[2] = dupID
			out = append(out, [2]string{"duplicate id", head + " | " + strings.Join(g, " ")})
		}
	}
	return append(out, prefixEdits(l)...)
}

// prefixEdits are the edits of one trace line's "<time> n<N>.<inc>"
// prefix (#513 review round 8 B1: a garbled time was read as another
// time): the time with a suffix, with an "x" for its seconds, without its
// dot, empty, with no seconds, with a fraction one digit short or long;
// the node name without its "n"; the inc not a number; a prefix field
// added (before or after the node name) or dropped. splitGuest refuses
// each one.
func prefixEdits(l string) [][2]string {
	bar := strings.Index(l, " | ")
	head, msg := l[:bar], l[bar+3:]
	hf := strings.Fields(head)
	tm, who := hf[0], hf[1]
	rest := head[len(tm):] // " n<N>.<inc>" and its padding
	dot := strings.IndexByte(tm, '.')
	node, _, _ := strings.Cut(who, ".")
	at := func(t, r string) string { return t + r + " | " + msg }
	return [][2]string{
		{"time suffix", at(tm+"x", rest)},
		{"time x. prefix", at("x"+tm[dot:], rest)},
		{"time no dot", at(tm[:dot]+tm[dot+1:], rest)},
		{"time empty", at("", rest)},
		{"time seconds empty", at(tm[dot:], rest)},
		{"time fraction short", at(tm[:len(tm)-1], rest)},
		{"time fraction long", at(tm+"0", rest)},
		{"node n dropped", at(tm, " "+who[1:]+" ")},
		{"inc not a number", at(tm, " "+node+".x ")},
		{"prefix field added", at(tm, " 0"+rest)},
		{"prefix field appended", at(tm, rest+"0 ")},
		{"prefix field dropped", at("", strings.TrimLeft(rest, " "))},
	}
}

// amTagRe is the amnesia tag of a violation: an annotation of its evidence
// (amnesia.go reads APPLY and APPEND lines too), so it is not compared.
var amTagRe = regexp.MustCompile(` \[` + amnesiaTag + `: [^\]]*\]`)

func viols(r *Report) map[string]bool {
	m := map[string]bool{}
	for _, v := range r.Violations {
		m[amTagRe.ReplaceAllString(v.Text(), "")] = true
	}
	return m
}

// conflictRe allowlists the violations that compare two raft lines. On a
// trace that already has violations, refusing one of two conflicting lines
// can bring another pair forward (the tables keep the first line per index
// or term), so such a violation may be new by its text; both of its lines
// are in the full trace. No absence-derived violation is listed, and no
// "acked write" one: those join a client op to raft facts (SPEC.md
// invariant 22), and the op is undecided whenever a refused line may stand
// on either side of the join: the op gate (a refused client line naming
// the op's id) and the index gate (a refused APPLY naming the op's index,
// or a refused APPLY without the APPLY field count or whose index does not
// parse). So a refused APPLY moves
// no join to the next APPLY at the index; it makes the op undecided. Other
// refused raft lines feed the joins only through the log-table guard.
var conflictRe = regexp.MustCompile(`^(election safety|state machine safety|state machine chain|committed entry lost): |^log matching: entry \(`)

// refuses reports whether r refused one of the lines in ls.
func refuses(r *Report, ls []string) bool {
	for _, u := range r.Unreadable {
		for _, l := range ls {
			if strings.HasSuffix(u, ": "+l) {
				return true
			}
		}
	}
	return false
}

// taintBase is one trace the property edits, with what it expects.
type taintBase struct {
	name     string      // the base's name, for the failure text
	lines    []string    // the trace
	kinds    []shapeLine // the lines with their field kinds (nil: no shape edits)
	conflict bool        // the base has violations: a new conflictRe violation is allowed
	// bearing lists a substring of each line whose deletion raises a
	// violation (nil: not checked, a corpus trace). On an everyGuest base
	// it lists lines that must be among them, not all of them.
	bearing []string
	// everyGuest: every guest line is edited, not only the raft lines, and
	// a line whose deletion also drops one of the base's violations is
	// load-bearing (#513 review round 9 B1: a liveness verdict reads
	// "CLIENT DONE" and "raft:" lines). An edit that is not refused may
	// drop a violation only when deleting the line drops it too.
	everyGuest bool
}

func shapeBaseLines(b []shapeLine) []string {
	out := make([]string, len(b))
	for i, l := range b {
		out[i] = line(l.t, l.who, l.msg)
	}
	return out
}

// editOne runs the edits of line i of b and reports each break of the
// property; it returns whether deleting the line raised a violation, and
// how many of the edits were refused.
func editOne(t *testing.T, b taintBase, before *Report, i int, edits [][2]string) (bearing bool, refused int) {
	with := func(repl string) []string {
		ls := append(append([]string(nil), b.lines[:i]...), strings.Split(repl, "\n")...)
		if repl == "" {
			ls = ls[:i]
		}
		return append(ls, b.lines[i+1:]...)
	}
	allowed := viols(before)
	newViols := func(r *Report, also map[string]bool) []string {
		var out []string
		for v := range viols(r) {
			if !allowed[v] && !also[v] && !(b.conflict && conflictRe.MatchString(v)) {
				out = append(out, v)
			}
		}
		return out
	}
	// lost lists the base violations r no longer has.
	lost := func(r *Report) []string {
		var out []string
		got := viols(r)
		for v := range allowed {
			if !got[v] {
				out = append(out, v)
			}
		}
		return out
	}
	delLines := with("")
	del := check(t, delLines...)
	if refuses(del, delLines) {
		if nv := newViols(del, nil); len(nv) > 0 {
			t.Errorf("%s: deleting %q refuses another line, yet adds violations %q", b.name, b.lines[i], nv)
		}
	} else {
		bearing = len(newViols(del, nil)) > 0 || (b.everyGuest && len(lost(del)) > 0)
	}
	delViols := viols(del)
	for _, e := range edits {
		ls := with(e[1])
		r := check(t, ls...)
		if refuses(r, ls) {
			refused++
			if nv := newViols(r, nil); len(nv) > 0 {
				t.Errorf("%s: line %q, %s (%q): refused, yet adds violations %q", b.name, b.lines[i], e[0], e[1], nv)
			}
			continue
		}
		if nv := newViols(r, delViols); len(nv) > 0 {
			t.Errorf("%s: line %q, %s (%q): not refused, and adds violations beyond its deletion's: %q", b.name, b.lines[i], e[0], e[1], nv)
		}
		if !b.everyGuest {
			continue
		}
		for _, v := range lost(r) {
			if delViols[v] {
				t.Errorf("%s: line %q, %s (%q): not refused, and hides %q, which its deletion keeps", b.name, b.lines[i], e[0], e[1], v)
			}
		}
	}
	return bearing, refused
}

// raftLine reports whether l is a raft line the parse reads.
func raftLine(l string) bool {
	bar := strings.Index(l, " | ")
	if bar < 0 {
		return false
	}
	f := strings.Fields(l[bar+3:])
	return len(f) > 0 && raftVerb[f[0]]
}

// runTaint edits every stride-th raft line of b (every guest line on an
// everyGuest base; rotating through the
// refusal edits when one is set: every edit of every line when one is 0),
// on parallel workers. The lines and edits each worker gets are fixed, so
// the run does not depend on -shuffle or -count.
func runTaint(t *testing.T, b taintBase, stride int) {
	before := check(t, b.lines...)
	if len(before.Unreadable) != 0 {
		t.Fatalf("%s: the base refuses lines: %q", b.name, before.Unreadable)
	}
	if b.conflict != (len(before.Violations) > 0) {
		t.Fatalf("%s: base violations %q, want some: %v", b.name, Texts(before.Violations), b.conflict)
	}
	firstInv := ""
	for _, l := range b.lines {
		if f := strings.Fields(l); len(f) > 5 && f[3] == "H" && f[4] == "inv" {
			firstInv = f[5]
			break
		}
	}
	var idx []int
	for i, l := range b.lines {
		if raftLine(l) || (b.everyGuest && strings.Contains(l, " | ")) {
			idx = append(idx, i)
		}
	}
	bearing := make([]bool, len(b.lines))
	refused := make([]int, len(b.lines))
	var wg sync.WaitGroup
	work := make(chan int)
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for n := range work {
				i := idx[n]
				f := strings.Fields(b.lines[i])
				dup := ""
				if len(f) > 5 && f[5] != firstInv {
					dup = firstInv
				}
				edits := refusalEdits(b.lines[i], dup)
				if stride > 1 {
					edits = edits[(n/stride)%len(edits) : (n/stride)%len(edits)+1]
				}
				if b.kinds != nil {
					for _, e := range shapeEdits(b.kinds[i]) {
						edits = append(edits, [2]string{e.name, line(b.kinds[i].t, b.kinds[i].who, e.msg)})
					}
				}
				bearing[i], refused[i] = editOne(t, b, before, i, edits)
			}
		}()
	}
	for n := range idx {
		if stride <= 1 || n%stride == 0 {
			work <- n
		}
	}
	close(work)
	wg.Wait()
	total := 0
	for _, n := range refused {
		total += n
	}
	if total == 0 {
		t.Fatalf("%s: no edit was refused: the property ran vacuously", b.name)
	}
	if b.bearing == nil {
		return
	}
	var got []string
	for i, ok := range bearing {
		if ok {
			got = append(got, b.lines[i])
			if refused[i] == 0 {
				t.Errorf("%s: no edit of the load-bearing line %q was refused", b.name, b.lines[i])
			}
		}
	}
	if b.everyGuest {
		for _, want := range b.bearing {
			if !slices.ContainsFunc(got, func(l string) bool { return strings.Contains(l, want) }) {
				t.Errorf("%s: load-bearing lines %q, want one containing %q", b.name, got, want)
			}
		}
		return
	}
	if len(got) != len(b.bearing) {
		t.Errorf("%s: load-bearing lines %q, want one per %q", b.name, got, b.bearing)
		return
	}
	for k, want := range b.bearing {
		if !strings.Contains(got[k], want) {
			t.Errorf("%s: load-bearing line %d is %q, want one containing %q", b.name, k, got[k], want)
		}
	}
}

// clientAbsenceBase is clean, and each of its client absences is a single
// line: put 9 is applied once (APPLY 8), put 11 never completes and its
// value is read, put 13 is indeterminate and its value is read.
func clientAbsenceBase() []shapeLine {
	h := CmdHash("k0", "0.1")
	return []shapeLine{
		{0.4, "n0.0", "LEADER 2", "vu", false},
		{1.0, "n3.0", "H inv 1 0 put k0 0.1 n0", "vviivssn", false},
		{1.01, "n0.0", "APPEND 5 2 0 " + h, "vuuux", false},
		{1.02, "n0.0", "APPLY 5 2 " + h, "vuux", false},
		{1.03, "n3.0", "H ok 1 5", "vviu", false},
		{1.04, "n1.0", "APPLY 5 2 " + h, "vuux", false},
		{1.5, "n3.0", "H inv 9 2 put k7 7.1 n0", "vviivssn", false},
		{1.55, "n0.0", "APPLY 8 2 " + CmdHash("k7", "7.1"), "vuux", false},
		{1.6, "n3.0", "H ok 9 8", "vviu", false},
		{1.7, "n3.0", "H inv 10 3 get k7 log n0", "vviivssn", false},
		{1.8, "n3.0", "H ok 10 9 7.1", "vvius", false},
		{2.0, "n3.0", "H inv 11 4 put k8 8.1 n1", "vviivssn", false},
		{2.1, "n3.0", "H inv 12 5 get k8 log n0", "vviivssn", false},
		{2.2, "n3.0", "H ok 12 9 8.1", "vvius", false},
		{2.3, "n3.0", "H inv 13 6 put k9 9.1 n0", "vviivssn", false},
		{2.4, "n3.0", "H info 13 0 timeout x", "vviuv*", false},
		{2.5, "n3.0", "H inv 14 7 get k9 log n0", "vviivssn", false},
		{2.6, "n3.0", "H ok 14 9 9.1", "vvius", false},
	}
}

// serverAbsenceBase is noApplyTrace as shape lines: an acked put at 5
// that no node applied (a violation), dated at term 3 by its APPEND line
// (withAppend) or by n0's dump (withN0), and a t4 entry in n1's and n2's
// logs past their commit (a violation because 4 >= 3). The dating line is
// load-bearing: without it the entry is "never logged".
func serverAbsenceBase(withAppend, withN0 bool) []shapeLine {
	h := CmdHash("k0", "0.1")
	ls := []shapeLine{{1.0, "n3.0", "H inv 1 0 put k0 0.1 n0", "vviivssn", false}}
	if withAppend {
		ls = append(ls, shapeLine{1.01, "n0.0", "APPEND 5 3 0 " + h, "vuuux", false})
	}
	ls = append(ls, shapeLine{1.03, "n3.0", "H ok 1 5", "vviu", false})
	dump := func(who, term, log5 string) {
		ls = append(ls,
			shapeLine{19, who, "DUMP first=4 last=5 commit=4 applied=4 snap=0 term=" + term + " state=Follower", "vKKKKKKS", true},
			shapeLine{19, who, "LOG 4 2 0 aaaa", "vuuux", false},
			shapeLine{19, who, "LOG 5 " + log5, "vuuux", false},
			shapeLine{19, who, "FSM x", "vs*", false})
	}
	if withN0 {
		dump("n0.0", "3", "3 0 "+h)
	}
	dump("n1.0", "4", "4 0 eeee")
	dump("n2.0", "4", "4 0 eeee")
	return ls
}

func syntheticBases() []taintBase {
	mk := func(name string, k []shapeLine, conflict bool, bearing ...string) taintBase {
		return taintBase{name: name, lines: shapeBaseLines(k), kinds: k, conflict: conflict, bearing: bearing}
	}
	return []taintBase{
		// Each fact of shapeBase is stated twice (two APPENDs, APPLYs and
		// dumps of index 5), except put 6's APPLY 7: no other deletion
		// raises a violation, and the absence bases below pin the rest.
		mk("shapeBase", shapeBase(), false, "APPLY 7 2 "),
		mk("clientAbsenceBase", clientAbsenceBase(), false, "APPLY 8 2 ", "H inv 11 "),
		mk("serverAbsenceBase(APPEND)", serverAbsenceBase(true, false), true, "APPEND 5 3 0 "),
		mk("serverAbsenceBase(n0 dump)", serverAbsenceBase(false, true), true, "| LOG 5 3 0 "),
		// Deleting n1's APPLY at 5 or 7 brings n0's forward (acked
		// write lost), deleting n0's APPLY 9 leaves put 3 never applied.
		mk("idxBase", idxShape(), true, "APPLY 5 3 "+CmdHash("k0", "0.1"), "APPLY 7 3 "+CmdHash("k1", "1.1"), "APPLY 9 3 ffff"),
		lvBase("lv CLIENT DONE before the bound", lvTrace("", nil, lvDone), false, "CLIENT DONE"),
		lvBase("lv step-down before At", lvTrace("", []string{lvFollower}), true, "entering follower state"),
		lvBase("lv restart before At", lvTrace("", []string{lvRestart}), true, "initial configuration"),
		lvBase("lv no core leader, puts only to n2", lvTraceClient(false, "", []string{lvFollower}, lvPutN2...), true, "entering follower state"),
	}
}

// The liveness lines of the everyGuest bases (#513 review round 9 B1):
// the client's CLIENT DONE before the bound (an excuse: the run is
// inconclusive), n0.0 stepping down before At and n0's newer incarnation
// starting before At (each leaves the core without a leader: "no core
// leader"), and a put that went only to n2, outside the core.
var (
	lvDone     = line(17, "n3.0", "CLIENT DONE ops=40")
	lvFollower = line(13, "n0.0", "raft: [INFO] raft: entering follower state")
	lvRestart  = line(12, "n0.1", "raft: [INFO] raft: initial configuration")
	lvPutN2    = []string{line(14.5, "n3.0", "H inv 91 9 put k0 0.9 n2"), line(16, "n3.0", "H info 91 0 timeout")}
)

// lvBase is a liveness trace as an everyGuest base: every guest line gets
// every edit, and bearing names the lines whose deletion must move the
// verdict.
func lvBase(name string, tr []byte, conflict bool, bearing ...string) taintBase {
	return taintBase{name: name, lines: strings.Split(strings.TrimSuffix(string(tr), "\n"), "\n"), conflict: conflict, bearing: bearing, everyGuest: true}
}

// TestRefusingAnyLineNeverTurnsCleanIntoBad: the bases without violations
// (shapeBase, clientAbsenceBase, the inconclusive liveness base with CLIENT
// DONE before the bound, and the clean corpus trace etcdraft-s80479) stay
// free of violations under every edit of one line. The corpus trace gets every
// 16th raft line with one rotating edit by default, every line with every
// edit with CHECKER_TAINT_FULL=1.
func TestRefusingAnyLineNeverTurnsCleanIntoBad(t *testing.T) {
	for _, b := range syntheticBases() {
		if !b.conflict {
			runTaint(t, b, 0)
		}
	}
	stride := 16
	if os.Getenv("CHECKER_TAINT_FULL") != "" {
		stride = 0
	}
	runTaint(t, taintBase{name: "etcdraft-s80479", lines: strings.Split(string(realTrace(t, "etcdraft-s80479")), "\n")}, stride)
}

// TestRefusingALineNeverAddsAViolation: on the bases with violations (the
// server absence bases, idxBase, the three "no core leader" liveness bases
// and the three bad corpus traces), refusing one line adds none, but for a
// conflictRe violation brought forward; on the liveness bases an edit that
// is not refused hides none that its deletion keeps. The corpus
// traces get every 128th raft line with one rotating edit by default,
// every 8th with CHECKER_TAINT_FULL=1.
func TestRefusingALineNeverAddsAViolation(t *testing.T) {
	for _, b := range syntheticBases() {
		if b.conflict {
			runTaint(t, b, 0)
		}
	}
	stride := 128
	if os.Getenv("CHECKER_TAINT_FULL") != "" {
		stride = 8
	}
	for _, name := range []string{"etcdraft-s26973", "etcdraft-s83807", "etcdraft-s36690"} {
		runTaint(t, taintBase{name: name, lines: strings.Split(string(realTrace(t, name)), "\n"), conflict: true}, stride)
	}
}

// joinBase is review 1030's P1 control, clean: put 1 acked at 5 and put 2
// acked at 6, each applied by n0 and n1.
func joinBase() []string {
	h0, h1 := CmdHash("k0", "0.1"), CmdHash("k1", "1.1")
	return []string{
		line(0.4, "n0.0", "LEADER 2"),
		line(1.0, "n3.0", "H inv 1 0 put k0 0.1 n0"),
		line(1.1, "n3.0", "H inv 2 1 put k1 1.1 n0"),
		line(1.2, "n0.0", "APPLY 5 2 "+h0),
		line(1.21, "n1.0", "APPLY 5 2 "+h0),
		line(1.3, "n3.0", "H ok 1 5"),
		line(1.4, "n0.0", "APPLY 6 2 "+h1),
		line(1.41, "n1.0", "APPLY 6 2 "+h1),
		line(1.5, "n3.0", "H ok 2 6"),
	}
}

// idxBase has two acked puts whose index holds two APPLYs: put 1 at 5 and
// put 2 at 7, each applied as acked by n1 first and as another hash by n0
// after (state machine safety, not "acked write lost": the tables keep the
// first APPLY per index). Put 3 at 9 is really lost: n0's APPLY there is
// the only one. Terms are 3, so an index gate keyed on the term field
// gates nothing. As shape lines it is a conflict base of
// TestRefusingALineNeverAddsAViolation (syntheticBases), so the shape
// edits run on a trace with a second APPLY per index (#513 review round 6
// B1).
func idxShape() []shapeLine {
	return []shapeLine{
		{1.0, "n3.0", "H inv 1 0 put k0 0.1 n0", "vviivssn", false},
		{1.1, "n3.0", "H inv 2 1 put k1 1.1 n0", "vviivssn", false},
		{1.15, "n3.0", "H inv 3 2 put k2 2.1 n0", "vviivssn", false},
		{1.2, "n1.0", "APPLY 5 3 " + CmdHash("k0", "0.1"), "vuux", false},
		{1.21, "n0.0", "APPLY 5 3 dddd", "vuux", false},
		{1.3, "n3.0", "H ok 1 5", "vviu", false},
		{1.4, "n1.0", "APPLY 7 3 " + CmdHash("k1", "1.1"), "vuux", false},
		{1.41, "n0.0", "APPLY 7 3 eeee", "vuux", false},
		{1.5, "n3.0", "H ok 2 7", "vviu", false},
		{1.6, "n0.0", "APPLY 9 3 ffff", "vuux", false},
		{1.7, "n3.0", "H ok 3 9", "vviu", false},
	}
}
