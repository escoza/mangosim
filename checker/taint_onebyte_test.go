package checker

import (
	"math"
	"slices"
	"strconv"
	"strings"
	"testing"

	"go.escoza.com/mangosim/trace"
)

// One-byte edits: a refused raft or join line gates its index, its joins and its refusal reason.

func idxBase() []string { return shapeBaseLines(idxShape()) }

// A refused APPLY that names a log index makes every acked write at that
// index undecided (the index gate, SPEC.md invariant 22), and a refused
// line that names no index — one trace.Parse refuses (whatever it holds), or
// a refused APPLY without the APPLY field count or whose index does not
// parse — makes every one undecided; the first refused line is the one
// named: the refused
// line may be the first APPLY at the index, and the next one would be read
// in its place. A refused APPEND, CHAIN or LOG line at 5 gates nothing. #513 review round 5 B1: etcdraft-s83807's
// "APPLY 37" with its node prefix garbled brought n0.0's APPLY forward
// into an "acked write lost". Each row refuses n1's APPLY at 5 (or both n1
// APPLYs, or adds another refused line naming 5): no "acked write"
// violation is left but put 3's real one, and exactly the gated ops are
// undecided, each naming its line.
func TestRefusedRaftLineGatesItsIndex(t *testing.T) {
	const lost9 = "acked write lost: k2=2.1 acknowledged at index 9, but n0.0 applied ffff there"
	b := idxBase()
	if r := check(t, b...); len(r.Unreadable) != 0 || !slices.Contains(Texts(r.Violations), lost9) || len(r.Violations) != 3 {
		t.Fatalf("idxBase: violations %q, unreadable %q, want 2 state machine safety and %q", Texts(r.Violations), r.Unreadable, lost9)
	}
	h1 := CmdHash("k0", "0.1")
	at := func(op, idx string) string {
		return "acked write of op " + op + " not decided: a refused line names its index " + idx + ": "
	}
	noIdx := func(op string) string {
		return "acked write of op " + op + " not decided: a refused line names no index: "
	}
	edit := func(l3, l6 string) []string { // b with n1's APPLY at 5 (and at 7) replaced
		ls := append([]string(nil), b...)
		ls[3] = l3
		if l6 != "" {
			ls[6] = l6
		}
		return ls
	}
	n2 := func(msg string) string { return line(1.8, "n2.0", msg) }
	prefix := "1.200000000 n1.0x | APPLY 5 3 " + h1
	term := line(1.2, "n1.0", "APPLY 5 3x "+h1)
	hash5, hash7 := line(1.2, "n1.0", "APPLY 5 3 XX"), line(1.4, "n1.0", "APPLY 7 3 XX")
	index := line(1.2, "n1.0", "APPLY 5x 3 "+h1)
	all := func(l string) []string { return []string{noIdx("1") + l, noIdx("2") + l, noIdx("3") + l} }
	// #513 review round 6 B1: a line refused for its field count has its
	// index at no known field, so it gates every index; each of these read
	// as an index-5 refusal let n0's APPLY 5 stand in (acked write lost).
	shaped := map[string]string{
		"field too many":                  b[3] + " x",
		"index field deleted":             line(1.2, "n1.0", "APPLY 3 "+h1),
		"one space deleted":               line(1.2, "n1.0", "APPLY 53 "+h1),
		"field inserted":                  line(1.2, "n1.0", "APPLY 9 5 3 "+h1),
		"hash dropped":                    line(1.2, "n1.0", "APPLY 5 3"),
		"node prefix with field too many": prefix + " x",
	}
	// First wins (B2): two refused APPLYs at 5, and two with no index.
	term5 := line(1.21, "n0.0", "APPLY 5 3x dddd")
	index7 := line(1.4, "n1.0", "APPLY 7x 3 "+CmdHash("k1", "1.1"))
	two5 := append([]string(nil), b...)
	two5[3], two5[4] = hash5, term5
	for _, tc := range []struct {
		name string   // the row's name
		ls   []string // the trace
		gate []string // the Unreadable gate reasons, in op order
		kept bool     // put 3's lost write is still a violation
	}{
		// trace.Parse refuses the garbled prefix, so the line gates every
		// index (round 13), and put 3's real lost write is undecided too.
		{"node prefix", edit(prefix, ""), all(prefix), false},
		{"field too many", edit(shaped["field too many"], ""), all(shaped["field too many"]), false},
		{"index field deleted", edit(shaped["index field deleted"], ""), all(shaped["index field deleted"]), false},
		{"one space deleted", edit(shaped["one space deleted"], ""), all(shaped["one space deleted"]), false},
		{"field inserted", edit(shaped["field inserted"], ""), all(shaped["field inserted"]), false},
		{"hash dropped", edit(shaped["hash dropped"], ""), all(shaped["hash dropped"]), false},
		{"node prefix with field too many", edit(shaped["node prefix with field too many"], ""), all(shaped["node prefix with field too many"]), false},
		{"two refused at 5: the first is named", two5, []string{at("1", "5") + hash5}, true},
		{"two with no index: the first is named", edit(index, index7), all(index), false},
		{"term", edit(term, ""), []string{at("1", "5") + term}, true},
		{"hash", edit(hash5, ""), []string{at("1", "5") + hash5}, true},
		{"both n1 APPLYs", edit(hash5, hash7), []string{at("1", "5") + hash5, at("2", "7") + hash7}, true},
		{"APPEND at 5: no gate", cat(b, []string{n2("APPEND 5 3 0 XX")}), nil, true},
		{"CHAIN at 5: no gate", cat(b, []string{n2("CHAIN 5 XX")}), nil, true},
		{"LOG at 5: no gate", cat(b, []string{n2("LOG 5 3 0 aa")}), nil, true},
		{"refused APPEND at 5: no gate", cat(b, []string{n2("APPEND 5 3 0 XX x")}), nil, true},
		{"refused CHAIN at 5: no gate", cat(b, []string{n2("CHAIN 5 XX y")}), nil, true},
		{"refused LOG at 5: no gate", cat(b, []string{n2("LOG 5 3 0 aa x")}), nil, true},
		{"index", edit(index, ""), []string{noIdx("1") + index, noIdx("2") + index, noIdx("3") + index}, false},
	} {
		r := check(t, tc.ls...)
		var acked, gates []string
		for _, v := range r.Violations {
			if strings.HasPrefix(v.Text(), "acked write") {
				acked = append(acked, v.Text())
			}
		}
		for _, u := range r.Unreadable {
			if strings.HasPrefix(u, "acked write of op ") {
				gates = append(gates, u)
			}
		}
		if tc.kept && !slices.Equal(acked, []string{lost9}) || !tc.kept && len(acked) != 0 {
			t.Errorf("%s: acked write violations %q, want put 3's only: %v", tc.name, acked, tc.kept)
		}
		if !slices.Equal(gates, tc.gate) {
			t.Errorf("%s: gates %q, want %q", tc.name, gates, tc.gate)
		}
	}
}

// sepDeleted is l with the "|" of its " | " separator deleted: the guest
// line's message is left with no separator, so trace.Parse refuses the line
// and it holds no " | " whose message could name an APPLY (#513 review
// round 12, pre-review of round 11 candidate 1).
func sepDeleted(l string) string {
	i := strings.Index(l, " | ")
	if i < 0 {
		return l
	}
	return l[:i+1] + l[i+2:]
}

// The property review 1094 B1 asks, under round 13's rule: every one-byte
// insert, replace and delete (TestOneByteEditIsRefusedOrSame's alphabet
// and positions) of every line the acked-write join reads in idxBase and
// its n2 lines (APPLY, H inv, H ok, APPEND, CHAIN, LOG), that trace.Parse
// refuses leaves every join that is still an acked write undecided — the
// anyIdx gate names the edited line, whatever the line holds — and raises
// no "acked write" violation at all (the unedited trace has put 3's real
// one; a gated join decides nothing). The expected refusal reason is an
// oracle of the test's own, never Parse's hasBar (review round 14 B1:
// reading splitGuest's hasBar — the value under test — let a wrong hasBar
// at two of trace.Parse's refused returns survive): the test itself looks for
// a " | " in the edited line (strings.Contains) — still there: a guest
// line with a malformed prefix; gone: a line that is neither a host nor a
// guest line. The named rows pin the two shapes the review's
// survivors were bred on (the "|" or the space around it deleted or
// replaced: no " | " left) against the new code, plus one with the
// separator kept, and round 12's empty-message control: a refused line
// with " | " and an empty message gates every join too (round 12 expected
// no gate there; the line's message is no longer read at all).
func TestOneByteEditOfJoinLineGatesEveryJoin(t *testing.T) {
	const lost9 = "acked write lost: k2=2.1 acknowledged at index 9, but n0.0 applied ffff there"
	gate := func(op, l string) string {
		return "acked write of op " + op + " not decided: a refused line names no index: " + l
	}
	// n2's APPEND and CHAIN, and a dump block with its LOG lines (the LOG at
	// 5 term 2 matches the APPEND, past the block's commit: silent for every
	// ack at term 3): the line kinds the join reads that idxBase itself
	// lacks, each well formed, so the base stays clean. The APPEND is also
	// "leader completeness"'s fourth violation of the base: idxBase has APPLY
	// lines and no APPEND, so the bound at index 5 is 0 (no APPEND term before
	// the first APPLY) and n2.0's stale (5, t2) at 1.8 s is above it. A real
	// trace prints the committed entry's APPEND before its APPLY, which makes
	// the bound the commit term; here the acked-write joins are what is tested.
	const lost5 = "leader completeness: index 5 applied as (t3,9ad7d83b) by n1.0, then stored as (t2,0/aa) by n2.0"
	// lGate: a refused line that gates the joins also gates "leader completeness" at
	// index 5 (the base's would-be violation, lost5): its "not decided" line comes
	// after the join gates (the rule is a pass after the parse) and names the first
	// refused line.
	lGate := func(l string) string {
		return "leader completeness at index 5 not decided: a refused line may be the missing fact: " + l
	}
	b := cat(idxBase(), []string{
		line(1.8, "n2.0", "APPEND 5 2 0 aa"),
		line(1.8, "n2.0", "CHAIN 5 aa"),
	}, dumpBlock(19, "n2.0", "DUMP first=4 last=5 commit=4 applied=4 snap=0 term=3 state=Follower", true, "LOG 4 2 0 aaaa", "LOG 5 2 0 aa"))
	if r := check(t, b...); len(r.Unreadable) != 0 || !slices.Contains(Texts(r.Violations), lost9) || !slices.Contains(Texts(r.Violations), lost5) || len(r.Violations) != 4 {
		t.Fatalf("base: violations %q, unreadable %q, want 2 state machine safety, %q and %q", Texts(r.Violations), r.Unreadable, lost9, lost5)
	}
	alpha := editAlphabet()
	nEdits, nGates := 0, 0
	for i, l := range b {
		k, _, msg, _ := splitOf(l)
		f := strings.Fields(msg)
		if len(f) == 0 || !raftVerb[f[0]] && f[0] != "H" {
			continue // only the lines the acked-write join reads
		}
		op := "" // the op an edited H line drops: no invocation, or no ack
		if f[0] == "H" {
			op = f[2]
		}
		end := editEnd(l, k, msg)
		if end < 0 {
			continue
		}
		for _, e := range oneByteEdits(l, end, alpha) {
			if k2, _, _, _ := splitOf(e.line); k2 != trace.Refused {
				continue
			}
			nEdits++
			ls := slices.Clone(b)
			ls[i] = e.line
			r := check(t, ls...)
			reason := prefixReason + e.line
			if !strings.Contains(e.line, " | ") {
				reason = neitherReason + e.line
			}
			if !slices.Contains(r.Unreadable, reason) {
				t.Errorf("%q -> %q: no Unreadable %q, got %q", l, e.line, reason, r.Unreadable)
			}
			var want, got []string
			for _, id := range []string{"1", "2", "3"} {
				if id != op {
					want = append(want, gate(id, e.line))
				}
			}
			for _, u := range r.Unreadable {
				if strings.HasPrefix(u, "acked write of op ") {
					got = append(got, u)
				}
			}
			if !slices.Equal(got, want) {
				t.Errorf("%q -> %q: gates %q, want %q", l, e.line, got, want)
				continue
			}
			nGates += len(got)
			for _, v := range r.Violations {
				if strings.HasPrefix(v.Text(), "acked write") {
					t.Errorf("%q -> %q: violation %q beside a refused line that gates every join", l, e.line, v.Text())
				}
			}
		}
	}
	t.Logf("JOINEDIT refused-edits=%d gates=%d", nEdits, nGates)
	if nEdits == 0 || nGates == 0 {
		t.Fatalf("vacuous: %d refused edits, %d gates", nEdits, nGates)
	}
	// The named shapes: the review's two survivors (a byte of the " | "
	// region damaged so no " | " is left) and one with the separator kept.
	h1 := CmdHash("k0", "0.1")
	apl := line(1.2, "n1.0", "APPLY 5 3 "+h1)
	bar := strings.Index(apl, " | ")
	for _, tc := range []struct {
		name, l string
		bar     bool // the edited line still holds a " | "
	}{
		{"| deleted", sepDeleted(apl), false},
		{"space after | deleted", apl[:bar+2] + apl[bar+3:], false},
		{"pad space replaced", apl[:bar] + "x" + apl[bar+1:], false},
		{"pad byte inserted", padEdit(apl, 'x'), true},
	} {
		ls := slices.Clone(b)
		ls[3] = tc.l
		r := check(t, ls...)
		reason := prefixReason + tc.l
		if !tc.bar {
			reason = neitherReason + tc.l
		}
		want := []string{reason, gate("1", tc.l), gate("2", tc.l), gate("3", tc.l), lGate(tc.l)}
		if !slices.Equal(r.Unreadable, want) {
			t.Errorf("%s: Unreadable %q, want %q", tc.name, r.Unreadable, want)
		}
		for _, v := range r.Violations {
			if strings.HasPrefix(v.Text(), "acked write") {
				t.Errorf("%s: violation %q beside a refused line that gates every join", tc.name, v.Text())
			}
		}
	}
	// Round 12's control under the new rule: a refused line that keeps
	// " | " with an empty message also gates every join (the old taintIndex
	// read its empty message and gated nothing).
	empt := padEdit(line(1.9, "n3.0", ""), 'x')
	r := check(t, cat(b, []string{empt})...)
	want := []string{prefixReason + empt, gate("1", empt), gate("2", empt), gate("3", empt), lGate(empt)}
	if !slices.Equal(r.Unreadable, want) {
		t.Errorf("empty message: Unreadable %q, want %q", r.Unreadable, want)
	}
	if slices.Contains(Texts(r.Violations), lost9) {
		t.Errorf("empty message: violations %q, want %q gone", Texts(r.Violations), lost9)
	}
	// First wins for the every-index gate too: of two lines trace.Parse
	// refuses, the gate names the first (round 13's m6 mutant, a last-wins
	// gateEveryIndex, survived every other test).
	l1 := sepDeleted(line(1.8, "n2.0", "APPEND 5 2 0 aa"))
	l2 := sepDeleted(line(1.85, "n2.0", "CHAIN 5 aa"))
	r = check(t, cat(b, []string{l1, l2})...)
	want = []string{neitherReason + l1, neitherReason + l2, gate("1", l1), gate("2", l1), gate("3", l1), lGate(l1)}
	if !slices.Equal(r.Unreadable, want) {
		t.Errorf("two refused lines: Unreadable %q, want %q", r.Unreadable, want)
	}
	if slices.Contains(Texts(r.Violations), lost9) {
		t.Errorf("two refused lines: violations %q, want %q gone", Texts(r.Violations), lost9)
	}
}

// The reason property over every line kind, not only the join lines
// (#513 review round 15 B1, on rounds 13-14): every join line the earlier
// property edits holds " | ", and one byte cannot both delete the
// separator and empty the who field, so no join-line edit reaches one of
// Parse's refused returns without a bar — exactly where a wrong hasBar
// survived two rounds. This property runs the same test-owned reason
// oracle over the one-byte edits of every line kind Parse sees — guest
// lines, host lines and untimed lines — and asserts, for each refused
// edit, whatever branch refuses it, that the run's Unreadable holds
// exactly the oracle's reason for the edited line (a " | " still there: a
// guest line with a malformed prefix; gone: a line that is neither a host
// nor a guest line), never the other one.
//
// It also pins Parse's whole result — kind, pre, msg and hasBar
// together — on every line, base lines and edits alike (#513 review
// rounds 16-17 B1, on round 15): hasBar must equal the line's own
// strings.Contains(line, " | ") on every line, not only a refused one, and
// on every accepted line (guest or host) kind, pre and msg must equal
// oracleClassify's, a parse written for this test that shares no code with
// the one under test. A refused or untimed line keeps the documented zero
// values: the zero prefix, the message read from the line's own " | " (""
// with none), and an untimed line never holding one. Before round 16,
// every test discarded Parse's 4th result, so a wrong hasBar on a line
// that is not refused survived three rounds; round 17 closed the same gap
// for msg and kind, which no test had compared either.
func TestOneByteEditRefusalReasonPerLineKind(t *testing.T) {
	// One trace holding every kind: idxBase's guest verb and client lines,
	// a guest "raft:" line and the client's CLIENT DONE, host lines (exit,
	// and FS, a 2-byte first word), and two untimed lines — the header
	// every real trace starts with (host/header.go; its compact JSON holds
	// no two bytes a single edit could turn into " | ", so its edits stay
	// untimed) and a host line whose time no longer parses (the untimed
	// outcome class of TestOneByteEditIsRefusedOrSame), whose pad spaces do
	// take a one-byte "|" insert.
	b := cat(idxBase(),
		[]string{lvFollower, lvDone, hostLine(9.28, "n2.0", "exit 137"), hostLine(1.32, "n1.0", "FS READ-ONLY until 2s")},
		[]string{`# mangosim-trace-header {"seed":109,"nodes":4}`,
			"x" + strings.TrimPrefix(hostLine(1.34, "n1", "FS SHUTDOWN cleared"), "1")})
	if r := check(t, b...); len(r.Unreadable) != 0 {
		t.Fatalf("base: Unreadable %q, want none (the base holds no refused line)", r.Unreadable)
	}
	pinnedByKind := map[trace.Kind]int{} // accepted lines whose whole result the oracle pinned
	// pin asserts Parse's whole result on one line — kind, pre, msg and
	// hasBar together against oracleClassify on an accepted line, the
	// documented zero values on a refused or untimed one (the zero prefix,
	// the message read from the line's own " | ", "" with none, and untimed
	// never holding one) — and returns that result's kind and message
	// (editEnd wants the message).
	pin := func(l string) (k trace.Kind, msg string) {
		k, pre, msg, hb := splitOf(l)
		wk, wpre, wmsg, whb, ok := oracleClassify(l)
		if hb != whb {
			t.Errorf("%q: Parse hasBar %v, want strings.Contains(line, \" | \") %v", l, hb, whb)
		}
		if k == trace.Guest || k == trace.Host {
			if !ok || k != wk {
				t.Errorf("%q: Parse kind %d, want oracle kind %d (oracle parsed it: %v)", l, k, wk, ok)
			}
			if pre != wpre {
				t.Errorf("%q: Parse pre %+v, want oracle %+v", l, pre, wpre)
			}
			if msg != wmsg {
				t.Errorf("%q: Parse msg %q, want oracle %q", l, msg, wmsg)
			}
			pinnedByKind[k]++
		} else {
			if pre != (linePrefix{}) {
				t.Errorf("%q: kind %d pre %+v, want the zero prefix", l, k, pre)
			}
			if want := barMsg(l); msg != want {
				t.Errorf("%q: kind %d msg %q, want the documented refused message %q", l, k, msg, want)
			}
			if k == trace.Untimed && hb {
				t.Errorf("%q: kind untimed with hasBar, want refused when the line holds \" | \"", l)
			}
		}
		return k, msg
	}
	alpha := editAlphabet()
	kinds, refusedByKind := map[trace.Kind]bool{}, map[trace.Kind]int{}
	for i, l := range b {
		k, msg := pin(l)
		end := editEnd(l, k, msg)
		if k == trace.Untimed {
			end = len(l) // an untimed line is all message: edit all of it
		}
		if end < 0 {
			t.Fatalf("%q: kind %d has no edit region", l, k)
		}
		kinds[k] = true
		for _, e := range oneByteEdits(l, end, alpha) {
			if k2, _ := pin(e.line); k2 != trace.Refused {
				continue
			}
			refusedByKind[k]++
			ls := slices.Clone(b)
			ls[i] = e.line
			r := check(t, ls...)
			reason, other := prefixReason+e.line, neitherReason+e.line
			if !strings.Contains(e.line, " | ") {
				reason, other = other, reason
			}
			if !slices.Contains(r.Unreadable, reason) || slices.Contains(r.Unreadable, other) {
				t.Errorf("%q -> %q: Unreadable %q, want exactly %q", l, e.line, r.Unreadable, reason)
			}
		}
	}
	t.Logf("REASONKIND guest=%d host=%d untimed=%d pinned guest=%d host=%d", refusedByKind[trace.Guest],
		refusedByKind[trace.Host], refusedByKind[trace.Untimed], pinnedByKind[trace.Guest], pinnedByKind[trace.Host])
	for _, k := range []trace.Kind{trace.Guest, trace.Host, trace.Untimed} {
		if !kinds[k] || refusedByKind[k] == 0 {
			t.Fatalf("vacuous: kind %d edited=%v refused=%d", k, kinds[k], refusedByKind[k])
		}
	}
	// The coverage floor: 90% of the counts measured at the head this was
	// written at (guest=736, host=355). A quieter property — a lost base
	// line or edit region — fails here instead of shrinking silently
	// (#513 review round 17).
	minPinned := map[trace.Kind]int{trace.Guest: 662, trace.Host: 319}
	for _, k := range []trace.Kind{trace.Guest, trace.Host} {
		if pinnedByKind[k] < minPinned[k] {
			t.Fatalf("coverage dropped: kind %d pinned %d, want at least %d (90%% of the measured 736/355)", k, pinnedByKind[k], minPinned[k])
		}
	}
}

// barMsg is the message Parse documents for a line it does not accept
// (route.go): the text after the line's first " | ", or "" when it has
// none. pin asserts it on every refused and untimed line.
func barMsg(l string) string {
	if bar := strings.Index(l, " | "); bar >= 0 {
		return l[bar+3:]
	}
	return ""
}

// oracleClassify is the reason property's own parse of a trace line,
// written for this test and sharing no code with the parse under test (no
// Parse, ParseTime, ParseWho or decimal; #513 review rounds 16-17). For
// a line whose "<sec>.<9 frac digits>" time, who word and %-5s pad parse
// it returns the whole result Parse gives an accepted line: kind
// (trace.Guest when the text after the who field starts "| ", trace.Host
// otherwise), pre (t and who, plus node and inc for a guest who
// "n<N>.<inc>"; a host line's prefix holds only t and who), msg
// (rest[end+2:] for a guest line — the message after its "| " — and
// rest[end:] for a host line — the text from its first word) and hasBar
// (strings.Contains of " | "). ok is false for any other shape: the
// oracle refuses to guess the accepted reading, so pin asserts the
// documented zero values instead. The oracle does not know the host word
// set, so ok is also true for lines trace.Parse refuses for their first
// word; pin consults it only on lines trace.Parse accepts, where the whole
// 4-tuple must agree.
func oracleClassify(line string) (kind trace.Kind, pre linePrefix, msg string, hasBar bool, ok bool) {
	digits := func(s string) bool {
		if s == "" {
			return false
		}
		for i := 0; i < len(s); i++ {
			if s[i] < '0' || s[i] > '9' {
				return false
			}
		}
		return true
	}
	hasBar = strings.Contains(line, " | ")
	ts, rest, sp := strings.Cut(line, " ")
	if !sp {
		return trace.Refused, pre, "", hasBar, false
	}
	secs, frac, dot := strings.Cut(ts, ".")
	if !dot || len(frac) != 9 || !digits(secs) || !digits(frac) { // tracef prints %09d
		return trace.Refused, pre, "", hasBar, false
	}
	sec, errS := strconv.ParseInt(secs, 10, 64)
	ns, errF := strconv.ParseInt(frac, 10, 64)
	if errS != nil || errF != nil || sec > math.MaxInt64/1_000_000_000-1 {
		return trace.Refused, pre, "", hasBar, false
	}
	n := strings.IndexByte(rest, ' ')
	if n <= 0 {
		return trace.Refused, pre, "", hasBar, false
	}
	who := rest[:n]
	end := n + max(0, 5-len(who)) + 1 // the %-5s pad, then the field space
	if end > len(rest) || strings.Trim(rest[n:end], " ") != "" {
		return trace.Refused, pre, "", hasBar, false
	}
	pre = linePrefix{t: sec*1_000_000_000 + ns, who: who}
	if m, isGuest := strings.CutPrefix(rest[end:], "| "); isGuest { // m = rest[end+2:]
		name, isN := strings.CutPrefix(who, "n")
		node, inc, dot2 := strings.Cut(name, ".")
		if !isN || !dot2 || !digits(node) || !digits(inc) {
			return trace.Refused, linePrefix{}, "", hasBar, false
		}
		nd, e1 := strconv.ParseInt(node, 10, 64)
		ic, e2 := strconv.ParseInt(inc, 10, 64)
		if e1 != nil || e2 != nil || nd > math.MaxInt32 || ic > math.MaxInt32 {
			return trace.Refused, linePrefix{}, "", hasBar, false
		}
		pre.node, pre.inc = int(nd), int(ic)
		return trace.Guest, pre, m, hasBar, true
	}
	return trace.Host, pre, rest[end:], hasBar, true
}
