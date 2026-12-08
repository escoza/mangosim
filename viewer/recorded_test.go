package viewer

import (
	"bytes"
	"fmt"
	"sort"
	"strings"
	"testing"
)

// recTrace is guideEvents with a KILL of n1.0 at 1s, before the four effects,
// and a seed header when seed >= 0. It returns the trace and the 0-based
// lines of the KILL and of the four effects (counting the header line).
func recTrace(seed int) (tr []byte, kill int, effects []int) {
	var ls []string
	if seed >= 0 {
		ls = append(ls, fmt.Sprintf(`# mangosim-trace-header {"seed":%d,"version":2}`, seed))
	}
	ls = append(ls,
		"0.000000000 n0.0  spawn",
		"0.000000000 n1.0  spawn",
		"1.000000000 n1.0  KILL",
		"1.412216504 n0.0  | EV effect id=c1-pay-2",
		"1.412882266 n0.0  | EV effect id=c1-pay-2",
		"1.414110612 n0.0  | EV effect id=c1-pay-2",
		"1.417784050 n0.0  | EV effect id=c1-pay-2",
		"1.500000000 n0.0  | EV effect id=other",
		"2.500000000 n0.1  | EV note",
		"3.000000000 sim   stop")
	for i, l := range ls {
		switch {
		case strings.Contains(l, "KILL"):
			kill = i
		case strings.Contains(l, "id=c1-pay-2"):
			effects = append(effects, i)
		}
	}
	return []byte(strings.Join(ls, "\n") + "\n"), kill, effects
}

const amo = `at-most-once: effect "c1-pay-2" applied 4 times (n0.0@1.412216504s)`

func runHitsOf(m *Model) []Hit {
	var out []Hit
	for _, h := range m.Hits {
		if h.Src == "run" {
			out = append(out, h)
		}
	}
	return out
}

// Every recorded violation is a run hit in the recorded order, none dropped
// or merged (a text recorded twice stays two hits), with the kit's effect
// lines for the at-most-once text and no line for the one it cannot place.
func TestRecordedFoldKeepsEveryViolation(t *testing.T) {
	tr, kill, effects := recTrace(7)
	rec := Recorded{Source: "faults.json", Seed: 7, HasSeed: true,
		Hits: []RecordedHit{{Text: "ack-without-effect: nothing"}, {Text: amo}, {Text: amo}}}
	m, err := ParseRecorded(tr, "t", rec)
	if err != nil {
		t.Fatal(err)
	}
	run := runHitsOf(m)
	if len(run) != len(rec.Hits) {
		t.Fatalf("%d run hits for %d recorded violations: %+v", len(run), len(rec.Hits), m.Hits)
	}
	for i, h := range run {
		if h.Msg != rec.Hits[i].Text {
			t.Errorf("run hit %d = %q, want %q (recorded order)", i, h.Msg, rec.Hits[i].Text)
		}
	}
	if run[0].Line != -1 || run[0].T != 0 || len(run[0].Lines) != 0 {
		t.Errorf("a violation the viewer cannot place has line %d t %d lines %v, want -1 0 []", run[0].Line, run[0].T, run[0].Lines)
	}
	for _, h := range run[1:] {
		if fmt.Sprint(h.Lines) != fmt.Sprint(effects) || h.Line != effects[0] || h.T != 1412216504 {
			t.Errorf("at-most-once hit lines %v line %d t %d, want %v line %d t 1412216504", h.Lines, h.Line, h.T, effects, effects[0])
		}
		if fmt.Sprint(h.Before) != fmt.Sprint([]int{kill}) {
			t.Errorf("before = %v, want [%d] (the KILL)", h.Before, kill)
		}
	}
	// no line: counted from the end of the run, so the KILL is before it too
	if fmt.Sprint(run[0].Before) != fmt.Sprint([]int{kill}) {
		t.Errorf("end-of-run hit before = %v, want [%d]", run[0].Before, kill)
	}
	if m.Run.State != "failed" || m.Run.Violations != 3 || !m.Run.SeedChecked {
		t.Errorf("run record = %+v", m.Run)
	}
}

// A pointer "n<node>[.<inc>]@<time>" finds the guest lines of that node, at
// that exact time, in that incarnation: not another incarnation, not another
// node, not another time.
func TestRecordedTokenMatcher(t *testing.T) {
	tr := []byte(strings.Join([]string{
		"0.000000000 n0.0  spawn",
		"0.000000000 n1.0  spawn",
		"1.000000000 n0.0  | EV a",
		"1.000000000 n1.0  | EV b",
		"2.000000000 n0.0  KILL",
		"2.000000000 n0.1  spawn",
		"2.500000000 n0.1  | EV c",
		"2.500000000 n1.0  | EV d",
		"2.600000000 n0.1  | EV e",
		"3.000000000 sim   stop",
	}, "\n") + "\n")
	for _, c := range []struct {
		text string
		want []int
	}{
		{"kit: x at n0.1@2.5s", []int{6}},
		{"kit: x at n1.0@2.5s", []int{7}},
		{"kit: x at n0.0@2.5s", nil},
		{"kit: x at n0@1s", []int{2}},
		{"kit: x at n0@2.5s", []int{6}},
		{"kit: x at n1@1s", []int{3}},
		{"kit: x at n0.1@2.6000001s", nil},
		{"kit: x at n2.0@1s", nil},
		// a pointer is a whole word: the n of conn1, xn0 or a_n1 is not one,
		// so the text names no node and the hit has no line
		{"kit: conn1@2.5s", nil},
		{"kit: xn0@1s", nil},
		{"kit: a_n1@1s", nil},
		// anything that is not a word character may sit before it: the start
		// of the text, a bracket or a comma
		{"n0.1@2.5s: kit", []int{6}},
		{"kit: x(n0.1@2.5s)", []int{6}},
		{"kit: x,n1.0@2.5s", []int{7}},
	} {
		m, err := ParseRecorded(tr, "t", Recorded{Source: "faults.json", Hits: []RecordedHit{{Text: c.text}}})
		if err != nil {
			t.Fatal(err)
		}
		got := m.Hits[0].Lines
		if len(got) != len(c.want) || (len(got) > 0 && fmt.Sprint(got) != fmt.Sprint(c.want)) {
			t.Errorf("%q: lines %v, want %v", c.text, got, c.want)
		}
	}
}

// Before lists the last five distinct faults at or before the hit, oldest
// first, and never one after it.
func TestRecordedBeforeBounds(t *testing.T) {
	ls := []string{"0.000000000 n1.0  spawn", "0.000000000 n0.0  spawn"}
	for i := 0; i < 7; i++ {
		ls = append(ls,
			fmt.Sprintf("%d.%d00000000 n1.%d  KILL", 0, i+1, i),
			fmt.Sprintf("%d.%d50000000 n1.%d  spawn", 0, i+1, i+1))
	}
	ls = append(ls, "1.400000000 n0.0  | EV effect id=c1-pay-2", "1.600000000 n0.0  | EV effect id=c1-pay-2",
		"2.500000000 n1.7  KILL", "3.000000000 sim   stop")
	tr := []byte(strings.Join(ls, "\n") + "\n")
	m, err := ParseRecorded(tr, "t", Recorded{Source: "faults.json", Hits: []RecordedHit{{Text: amo}}})
	if err != nil {
		t.Fatal(err)
	}
	h := m.Hits[0]
	late := len(ls) - 2 // the KILL at 2.5s
	if len(h.Before) != beforeFaults {
		t.Fatalf("before = %v, want %d faults", h.Before, beforeFaults)
	}
	if !sort.IntsAreSorted(h.Before) {
		t.Errorf("before = %v is not oldest first", h.Before)
	}
	seen := map[int]bool{}
	for _, l := range h.Before {
		if seen[l] {
			t.Errorf("before = %v repeats line %d", h.Before, l)
		}
		seen[l] = true
		if l == late || m.lineTime(l) > h.T {
			t.Errorf("before = %v holds line %d, a fault after the hit at %d", h.Before, l, h.T)
		}
	}
	if h.Before[len(h.Before)-1] != 2+2*6 { // the 7th KILL (0.7s) is the latest at or before 1.4s
		t.Errorf("before = %v: the latest fault should be the KILL at line %d", h.Before, 2+2*6)
	}
}

// A fault at the hit's own time is "at or before" it: a KILL, or a partition
// that opens, in the same ns as the hit's line is listed, and one after it
// never is. A hit with no line counts from the end of the run, so a fault in
// the run's last ns is listed too. The table walks every (fault time, hit
// time) pair of three seconds, for a mark and for a band.
func TestRecordedBeforeAtHitTime(t *testing.T) {
	spawns := []string{"0.000000000 n0.0  spawn", "0.000000000 n1.0  spawn"}
	// trace is the lines in time order, the given order kept among those of
	// one time, as a trace records them
	trace := func(ls ...string) []byte {
		sort.SliceStable(ls, func(i, j int) bool {
			ti, _, _ := timedPrefix(ls[i])
			tj, _, _ := timedPrefix(ls[j])
			return ti < tj
		})
		return []byte(strings.Join(ls, "\n") + "\n")
	}
	lineOf := func(tr []byte, l string) int {
		for i, s := range strings.Split(strings.TrimSuffix(string(tr), "\n"), "\n") {
			if s == l {
				return i
			}
		}
		return -1
	}
	for _, c := range []struct {
		name  string
		fault func(sec int) string // the line of a fault that begins at sec seconds
	}{
		{"kill", func(sec int) string {
			return fmt.Sprintf("%d.000000000 n1.0  KILL", sec)
		}},
		{"band", func(sec int) string {
			return fmt.Sprintf("0.000000000 sim   plan partition [0 1] %ds..%ds", sec, sec+1)
		}},
	} {
		for ft := 1; ft <= 3; ft++ {
			for ht := 1; ht <= 3; ht++ {
				fl, hl := c.fault(ft), fmt.Sprintf("%d.000000000 n0.0  | EV note", ht)
				tr := trace(append(spawns, fl, hl, "4.000000000 sim   stop")...)
				m, err := ParseRecorded(tr, "t", Recorded{Source: "faults.json", Hits: []RecordedHit{{Text: "x: y", Lines: []int{lineOf(tr, hl)}}}})
				if err != nil {
					t.Fatal(err)
				}
				var want []int
				if ft <= ht {
					want = []int{lineOf(tr, fl)}
				}
				if got := m.Hits[0].Before; fmt.Sprint(got) != fmt.Sprint(want) {
					t.Errorf("%s at %ds, hit at %ds: before %v, want %v", c.name, ft, ht, got, want)
				}
			}
		}
		fl := c.fault(4) // the run ends at 4s
		tr := trace(append(spawns, fl, "4.000000000 sim   stop")...)
		m, err := ParseRecorded(tr, "t", Recorded{Source: "faults.json", Hits: []RecordedHit{{Text: "x: y"}}})
		if err != nil {
			t.Fatal(err)
		}
		if got, want := fmt.Sprint(m.Hits[0].Before), fmt.Sprint([]int{lineOf(tr, fl)}); got != want {
			t.Errorf("%s: end-of-run hit: before %s, want %s (the fault in the run's last ns)", c.name, got, want)
		}
	}
}

// A checker.Check hit that the run also recorded folds into the run hit; one it
// did not record stays a view hit; a recorded text twice is two run hits.
func TestRecordedFoldsViewHits(t *testing.T) {
	tr := fixture(t)
	base := Parse(tr, "t")
	if len(base.Hits) < 2 {
		t.Fatalf("fixture has %d hits, need 2", len(base.Hits))
	}
	for _, h := range base.Hits {
		if h.Src != "view" {
			t.Errorf("Parse hit %q has src %q, want view", h.Msg, h.Src)
		}
	}
	first := base.Hits[0].Msg
	m, err := ParseRecorded(tr, "t", Recorded{Source: "faults.json", Hits: []RecordedHit{{Text: first}, {Text: "unknown: thing"}}})
	if err != nil {
		t.Fatal(err)
	}
	run := runHitsOf(m)
	if len(run) != 2 || run[0].Msg != first || fmt.Sprint(run[0].Lines) != fmt.Sprint(base.Hits[0].Lines) {
		t.Fatalf("run hits = %+v, want the first view hit (lines %v) and the unknown one", run, base.Hits[0].Lines)
	}
	if len(m.Hits) != len(base.Hits)+1 {
		t.Errorf("%d hits, want %d (the folded one absorbed, one added)", len(m.Hits), len(base.Hits)+1)
	}
	m2, err := ParseRecorded(tr, "t", Recorded{Source: "faults.json", Hits: []RecordedHit{{Text: first}, {Text: first}}})
	if err != nil {
		t.Fatal(err)
	}
	if n := len(runHitsOf(m2)); n != 2 {
		t.Errorf("recorded twice: %d run hits, want 2", n)
	}
	for i, h := range m.Hits {
		if h.Before == nil || (h.Src != "run" && h.Src != "view") {
			t.Errorf("hit %d: before %v src %q", i, h.Before, h.Src)
		}
	}
}

// Each recorded hit absorbs at most one view hit of equal text, text by text:
// a view hit the run did not record stays, however many of its text the run
// recorded. The table walks every (recorded, view) count of one text up to
// three, beside a second text the run recorded once and the view reported
// twice; the hits that stay keep their order and their Src.
func TestRecordedUnfoldedAtMostOne(t *testing.T) {
	for r := 0; r <= 3; r++ {
		for v := 0; v <= 3; v++ {
			var run, view, want []Hit
			for i := 0; i < r; i++ {
				run = append(run, Hit{Msg: "a: x", Src: "run"})
			}
			run = append(run, Hit{Msg: "b: y", Src: "run"})
			for i := 0; i < v; i++ {
				view = append(view, Hit{Msg: "a: x", Src: "view"})
			}
			view = append(view, Hit{Msg: "b: y", Src: "view"}, Hit{Msg: "b: y", Src: "view"})
			for i := r; i < v; i++ {
				want = append(want, Hit{Msg: "a: x", Src: "view"})
			}
			want = append(want, Hit{Msg: "b: y", Src: "view"})
			m := &Model{Hits: view}
			if got := m.unfolded(run); fmt.Sprint(got) != fmt.Sprint(want) {
				t.Errorf("run a x%d + b, view a x%d + b x2: left %+v, want %+v (the second b stays)", r, v, got, want)
			}
		}
	}
}

// The caller may pass the lines itself; they win over the viewer's search, and
// one outside the trace is an error.
func TestRecordedCallerLines(t *testing.T) {
	tr, _, _ := recTrace(-1)
	m, err := ParseRecorded(tr, "t", Recorded{Source: "x", Hits: []RecordedHit{{Text: amo, Lines: []int{5, 3, 5}}}})
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(m.Hits[0].Lines) != "[3 5]" || m.Hits[0].Line != 3 {
		t.Errorf("lines %v line %d, want [3 5] 3", m.Hits[0].Lines, m.Hits[0].Line)
	}
	for _, bad := range [][]int{{len(m.Lines)}, {-1}} {
		if m, err := ParseRecorded(tr, "t", Recorded{Source: "x", Hits: []RecordedHit{{Text: amo, Lines: bad}}}); err == nil || m != nil {
			t.Errorf("lines %v: model %v err %v, want an error and no model", bad, m, err)
		}
	}
}

// The record fails closed: another seed than the header's, and a fault plan
// with a verdict, are errors and no model; no header means the seed is not
// checked, and the page says so.
func TestRecordedFailsClosed(t *testing.T) {
	tr, _, _ := recTrace(7)
	if m, err := ParseRecorded(tr, "t", Recorded{Source: "faults.json", Seed: 8, HasSeed: true}); err == nil || m != nil || !strings.Contains(err.Error(), "seed 8") {
		t.Errorf("seed mismatch: model %v err %v", m, err)
	}
	m, err := ParseRecorded(tr, "t", Recorded{Source: "faults.json", Seed: 7, HasSeed: true})
	if err != nil || !m.Run.SeedChecked || m.Run.State != "clean" {
		t.Errorf("same seed: %+v %v", m, err)
	}
	for _, p := range []Recorded{
		{Source: "faults.json", Plan: true, Hits: []RecordedHit{{Text: amo}}},
		{Source: "faults.json", Plan: true, Inconclusive: []string{"x"}},
		{Source: "faults.json", NoPlan: "why", Plan: true},
		{Source: "faults.json", NoPlan: "why", Hits: []RecordedHit{{Text: amo}}},
		{Source: "faults.json", NoPlan: "why", Inconclusive: []string{"x"}},
		{Source: "faults.json", NoPlan: "why", Seed: 7, HasSeed: true},
	} {
		if m, err := ParseRecorded(tr, "t", p); err == nil || m != nil {
			t.Errorf("plan or no-plan note with a verdict %+v: model %v err %v", p, m, err)
		}
	}
	nh, _, _ := recTrace(-1)
	m, err = ParseRecorded(nh, "t", Recorded{Source: "faults.json", Seed: 8, HasSeed: true})
	if err != nil || m.Run.SeedChecked || !m.Run.HasSeed {
		t.Errorf("no header: %+v %v, want the seed unchecked", m.Run, err)
	}
}

// The record states, and the empty lists the page iterates.
func TestRecordedStates(t *testing.T) {
	tr, _, _ := recTrace(-1)
	base := len(Parse(tr, "t").Hits) // what the trace itself says
	for _, c := range []struct {
		rec   Recorded
		state string
	}{
		{Recorded{}, "none"},
		{Recorded{Source: "faults.json"}, "clean"},
		{Recorded{Source: "faults.json", Inconclusive: []string{"why"}}, "inconclusive"},
		{Recorded{Source: "faults.json", Hits: []RecordedHit{{Text: "x: y"}}}, "failed"},
		{Recorded{Source: "faults.json", Hits: []RecordedHit{{Text: "x: y"}}, Inconclusive: []string{"why"}}, "failed"},
		{Recorded{Source: "faults.json", Plan: true}, "plan"},
		{Recorded{Source: "faults.json", NoPlan: "fault plans do not support -branch"}, "noplan"},
	} {
		m, err := ParseRecorded(tr, "t", c.rec)
		if err != nil {
			t.Fatal(err)
		}
		if m.Run.State != c.state || m.Run.Inconclusive == nil || len(m.Hits) != base+len(c.rec.Hits) || m.Run.NoPlan != c.rec.NoPlan {
			t.Errorf("%+v: run %+v, %d hits, want state %s", c.rec, m.Run, len(m.Hits), c.state)
		}
		var buf bytes.Buffer
		if err := Render(&buf, tr, "t", c.rec); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(buf.String(), `"run":{"state":"`+c.state+`"`) || !strings.Contains(buf.String(), `"inconclusive":[`) {
			t.Errorf("state %s: the page does not carry the run record", c.state)
		}
		if c.state == "noplan" && !strings.Contains(buf.String(), `"noplan":"`+c.rec.NoPlan+`"`) {
			t.Errorf("state noplan: the page does not carry the reason %q", c.rec.NoPlan)
		}
	}
}

// A record page is the same bytes every time, holds no second </script>
// whatever the violation text says, and the title slot is not the data slot.
func TestRecordedRenderTwiceIdenticalAndSelfContained(t *testing.T) {
	tr, _, _ := recTrace(7)
	rec := Recorded{Source: "faults.json", Seed: 7, HasSeed: true,
		Hits: []RecordedHit{{Text: amo}, {Text: `x: </script><script>alert(1)</script> /*MANGOSIM_DATA*/ {{TITLE}}`}}}
	var a, b bytes.Buffer
	for _, w := range []*bytes.Buffer{&a, &b} {
		if err := Render(w, tr, "t", rec); err != nil {
			t.Fatal(err)
		}
	}
	if !bytes.Equal(a.Bytes(), b.Bytes()) {
		t.Fatal("two renders of one record differ")
	}
	var plain bytes.Buffer
	if err := Render(&plain, tr, "t", Recorded{}); err != nil {
		t.Fatal(err)
	}
	if got, want := strings.Count(a.String(), "</script"), strings.Count(plain.String(), "</script"); got != want {
		t.Errorf("%d </script> in the record page, %d in the plain one", got, want)
	}
	// the hostile text sits in the data (JSON); it never fills a slot: one
	// data slot, and the title is the title
	if strings.Count(a.String(), "const M = {") != 1 || strings.Contains(a.String(), "const M = /*MANGOSIM_DATA*/null") ||
		!strings.Contains(a.String(), "<title>mangosim trace: t</title>") {
		t.Error("a violation text reached a template slot")
	}
}

// The kit's at-most-once rule takes the effect lines of that (scope, id)
// only: an effect of the same id under another scope, and an ack of the same
// (scope, id), are not lines of the hit.
func TestRecordedKitRuleScopeAndKind(t *testing.T) {
	tr := []byte(strings.Join([]string{
		"0.000000000 n0.0  spawn",
		"0.000000000 n1.0  spawn",
		"1.000000000 n0.0  | EV effect id=c1 scope=a",
		"1.500000000 n0.0  | EV ack id=c1 scope=a",
		"2.000000000 n0.0  | EV effect id=c1 scope=b",
		"2.500000000 n1.0  | EV effect id=c1 scope=a",
		"3.000000000 sim   stop",
	}, "\n") + "\n")
	for _, c := range []struct {
		text string
		want []int
	}{
		{`at-most-once: effect "c1" (scope "a") applied 2 times (n0.0@1s, n1.0@2.5s)`, []int{2, 5}},
		{`at-most-once: effect "c1" (scope "b") applied 1 times (n0.0@2s)`, []int{4}},
		// no effect of that (scope, id): the rule finds nothing, and the
		// pointer fallback gives the guest line the text names
		{`at-most-once: effect "c1" (scope "zz") applied 1 times (n1.0@2.5s)`, []int{5}},
	} {
		m, err := ParseRecorded(tr, "t", Recorded{Source: "faults.json", Hits: []RecordedHit{{Text: c.text}}})
		if err != nil {
			t.Fatal(err)
		}
		if got := m.Hits[0].Lines; fmt.Sprint(got) != fmt.Sprint(c.want) {
			t.Errorf("%s: lines %v, want %v", c.text, got, c.want)
		}
	}
}

// The kit's rule is the whole localizer of an at-most-once violation: once it
// has the effect lines of that (scope, id), the pointer fallback adds nothing.
// The kit's pointer names the node and time of the first effect, where other
// guest lines may sit (virtual time does not move while a guest computes), and
// none of them is a line of the hit.
func TestRecordedKitRuleWinsOverPointer(t *testing.T) {
	tr := []byte(strings.Join([]string{
		"0.000000000 n0.0  spawn",
		"0.000000000 n1.0  spawn",
		"1.000000000 n0.0  | EV note",                 // 2: the pointer's node and time, no effect
		"1.000000000 n0.0  | EV effect id=c1 scope=a", // 3
		"1.000000000 n0.0  | EV effect id=c2 scope=a", // 4: another id, the pointer's node and time
		"2.000000000 n0.0  | EV effect id=c1 scope=a", // 5
		"3.000000000 sim   stop",
	}, "\n") + "\n")
	text := `at-most-once: effect "c1" (scope "a") applied 2 times (n0.0@1s, n0.0@2s)`
	m, err := ParseRecorded(tr, "t", Recorded{Source: "faults.json", Hits: []RecordedHit{{Text: text}}})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := fmt.Sprint(m.Hits[0].Lines), fmt.Sprint([]int{3, 5}); got != want {
		t.Errorf("%s: lines %s, want %s (the effect lines of c1 in scope a only)", text, got, want)
	}
}

// Before is taken from the faults in time order, marks and bands together: a
// partition planned at the start (a band that opens later) sits between two
// KILLs, and a hit lists it there, never a fault that began after the hit.
func TestRecordedBeforeBandsInOrder(t *testing.T) {
	ls := []string{
		"0.000000000 sim   plan partition [0 1] 500ms..900ms", // 0: the band opens at 0.5s
		"0.000000000 n0.0  spawn",
		"0.000000000 n1.0  spawn",
		"0.200000000 n1.0  KILL", // 3
		"0.200000000 n1.1  spawn",
		"0.600000000 n1.1  | EV note", // 5: between the KILLs
		"0.700000000 n0.0  KILL",      // 6
		"0.700000000 n0.1  spawn",
		"1.000000000 n0.1  | EV effect id=c1-pay-2", // 8: after both
		"3.000000000 sim   stop",
	}
	tr := []byte(strings.Join(ls, "\n") + "\n")
	m, err := ParseRecorded(tr, "t", Recorded{Source: "faults.json", Hits: []RecordedHit{
		{Text: "a: b", Lines: []int{5}}, {Text: "c: d", Lines: []int{8}}}})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := fmt.Sprint(m.Hits[0].Before), fmt.Sprint([]int{3, 0}); got != want {
		t.Errorf("hit at 0.6s: before %s, want %s (the KILL at 0.2s, the partition at 0.5s; not the KILL at 0.7s)", got, want)
	}
	if got, want := fmt.Sprint(m.Hits[1].Before), fmt.Sprint([]int{3, 0, 6}); got != want {
		t.Errorf("hit at 1.0s: before %s, want %s (oldest first)", got, want)
	}
}

// A band whose Line is not a trace line is no fault a hit can link to: it is
// skipped, so Before never holds -1 or an index past the end of the trace (the
// page would draw a bar for a line that does not exist). The parser always sets
// a band's line, so the model is built by hand.
func TestRecordedBeforeSkipsBandsWithoutALine(t *testing.T) {
	lines := []string{"0.000000000 n0.0  spawn", "1.000000000 n0.0  | EV note", "2.000000000 sim   stop"}
	m := &Model{Lines: lines, End: 2_000_000_000, Bands: []Band{
		{Kind: "partition", From: 0, Line: -1},            // no line
		{Kind: "partition", From: 1_500_000_000, Line: 3}, // past the end
		{Kind: "partition", From: 1_000_000_000, Line: 2}, // the stop line, at 1s here
		{Kind: "down", From: 1_000_000_000, Line: 0},      // the spawn line
	}, Hits: []Hit{
		{Msg: "x: y", Src: "run", Line: 1, T: 1_000_000_000},
		{Msg: "z: w", Src: "run", Line: -1, T: 0}, // the end of the run
	}}
	m.setBefore()
	for _, h := range m.Hits {
		if got, want := fmt.Sprint(h.Before), fmt.Sprint([]int{0, 2}); got != want {
			t.Errorf("hit at line %d: before %s, want %s (the two bands with a line; neither one without)", h.Line, got, want)
		}
	}
	only := &Model{Lines: lines, End: 2_000_000_000, Bands: []Band{
		{Kind: "partition", From: 0, Line: -1}, {Kind: "down", From: 1_000_000_000, Line: 99},
	}, Hits: []Hit{{Msg: "x: y", Src: "run", Line: 1, T: 1_000_000_000}}}
	only.setBefore()
	if got := only.Hits[0].Before; got == nil || len(got) != 0 {
		t.Errorf("bands without a line only: before %v, want an empty list", got)
	}
}

// Render writes nothing for a record it cannot trust.
func TestRecordedRenderRefuses(t *testing.T) {
	tr, _, _ := recTrace(7)
	var buf bytes.Buffer
	if err := Render(&buf, tr, "t", Recorded{Source: "faults.json", Seed: 8, HasSeed: true}); err == nil || buf.Len() != 0 {
		t.Errorf("seed mismatch: err %v, %d bytes written, want an error and nothing", err, buf.Len())
	}
}
