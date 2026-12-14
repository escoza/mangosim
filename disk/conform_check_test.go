package disk

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"go.escoza.com/mangosim/probes/linux/probe"
)

// Tests of the conformance checker itself (conform_test.go): each decision
// of the generator and checker has a planted input a test fails on (harness
// checklist items 10, 14, 15 and 16).

// conformFixture is a small clean table: three cells, every state reached by
// the kernels (plain and torn) and the plain sim, the torn sim one state more
// in the middle.
func conformFixture() []conformCell {
	kernels := func(ss ...string) map[string][]string {
		m := map[string][]string{}
		for _, k := range conformKernels() {
			m[k] = ss
		}
		return m
	}
	tornKernels := func(ss ...string) map[string]tornRec {
		m := map[string]tornRec{}
		for _, k := range conformKernels() {
			m[k] = tornRec{states: ss}
		}
		return m
	}
	return []conformCell{
		{litmus: "x", fs: "ext4", mark: "first", kernel: kernels("old"), tornKernel: tornKernels("old"), plain: []string{"old"}, torn: []string{"old"}},
		{litmus: "x", fs: "ext4", mark: "middle", kernel: kernels("old", "full"), tornKernel: tornKernels("old", "full"), plain: []string{"old", "full"}, torn: []string{"old", "full", "zeros"}},
		{litmus: "x", fs: "xfs", mark: "last", kernel: kernels("full"), tornKernel: tornKernels("full"), plain: []string{"full"}, torn: []string{"full"}},
	}
}

// conformFixtureExc is the exception list conformFixture needs: the middle
// cell's zeros is a torn-sim-only state.
var conformFixtureExc = map[string]string{"sim-only x ext4 middle zeros": "planted torn-sim-only"}

// distinctFixture is one cell where each kernel reaches a state of its own
// (and "all" together), so a union over only the first or only the last
// kernel loses a state the plain sim reaches.
func distinctFixture() []conformCell {
	ks := conformKernels()
	m := map[string][]string{}
	tm := map[string]tornRec{}
	plain := []string{"all"}
	for _, k := range ks {
		m[k] = []string{"all", "only-" + k}
		tm[k] = tornRec{states: []string{"all", "only-" + k}}
		plain = append(plain, "only-"+k)
	}
	return []conformCell{{litmus: "d", fs: "ext4", mark: "m", kernel: m, tornKernel: tm, plain: plain, torn: plain}}
}

// TestConformVerdict pins the one function that decides a cell.
func TestConformVerdict(t *testing.T) {
	for _, c := range []struct {
		k, p, t, tk bool
		want        string
	}{
		{true, true, true, true, "ok"}, {true, true, false, false, "ok"},
		{false, true, true, true, "sim-only"}, {false, true, false, false, "sim-only"},
		{true, false, false, false, "kernel-only"}, {true, false, true, true, "kernel-only"},
		{false, false, false, false, "ok"},
		// the torn side, the same two ways
		{true, true, true, false, "sim-only"},      // only the torn sim
		{false, false, true, false, "sim-only"},    // no kernel, no plain sim, a torn sim
		{true, true, false, true, "kernel-only"},   // only the torn kernels
		{false, false, false, true, "kernel-only"}, // a torn kernel alone
	} {
		if got := conformVerdict(c.k, c.p, c.t, c.tk); got != c.want {
			t.Errorf("conformVerdict(kernel %v, plain %v, torn %v, torn kernel %v) = %q, want %q", c.k, c.p, c.t, c.tk, got, c.want)
		}
	}
}

func hasErr(errs []string, sub string) bool {
	return slices.ContainsFunc(errs, func(e string) bool { return strings.Contains(e, sub) })
}

// TestConformCheck: the checker passes a clean table, fails a planted
// sim-only and kernel-only state in the first, the middle and the last cell
// unless the exception of that kind is listed, fails an unused, malformed or
// reasonless exception, and flags a torn-only state as sim-only.
func TestConformCheck(t *testing.T) {
	if errs := conformCheck(conformFixture(), conformFixtureExc); len(errs) != 0 {
		t.Fatalf("clean table (the torn-sim-only state is excepted): %v", errs)
	}
	for i := range conformFixture() {
		name := conformFixture()[i].name()
		simOnly := conformFixture()
		simOnly[i].plain = append(simOnly[i].plain, "hole")
		simOnly[i].torn = append(simOnly[i].torn, "hole")
		kernelOnly := conformFixture()
		for _, k := range conformKernels() {
			kernelOnly[i].kernel[k] = append(slices.Clone(kernelOnly[i].kernel[k]), "hole")
		}
		tornSimOnly := conformFixture() // torn side only: no plain sim, no kernel
		tornSimOnly[i].torn = append(tornSimOnly[i].torn, "hole")
		for _, c := range []struct {
			kind, other string
			cells       []conformCell
		}{{"sim-only", "kernel-only", simOnly}, {"kernel-only", "sim-only", kernelOnly}, {"sim-only", "kernel-only", tornSimOnly}} {
			key := c.kind + " " + name + " hole"
			if errs := conformCheck(c.cells, nil); !hasErr(errs, name+`: state "hole" is `+c.kind) {
				t.Errorf("planted %s state in %s: errs = %v", c.kind, name, errs)
			}
			exc := maps.Clone(conformFixtureExc)
			exc[key] = "planted"
			if errs := conformCheck(c.cells, exc); len(errs) != 0 {
				t.Errorf("listed %s: errs = %v", key, errs)
			}
			wrong := map[string]string{c.other + " " + name + " hole": "wrong kind"}
			if errs := conformCheck(c.cells, wrong); !hasErr(errs, "has no exception") || !hasErr(errs, "unused") {
				t.Errorf("exception of the wrong kind for %s: errs = %v", key, errs)
			}
		}
	}
	clean := conformFixture()
	for _, c := range []struct{ name, key, want string }{
		{"unused", "sim-only x ext4 first old", "unused"},
		{"unknown kind", "torn-sim x ext4 middle zeros", "malformed"},
		{"unknown cell", "sim-only x ext4 nowhere a", "malformed"},
		{"unknown state", "sim-only x ext4 first qq", "malformed"},
		{"too short", "sim-only x ext4 first", "malformed"},
		{"too long", "sim-only x ext4 first old a", "malformed"},
		{"empty", "", "malformed"},
	} {
		if errs := conformCheck(clean, map[string]string{c.key: "r"}); !hasErr(errs, c.want) {
			t.Errorf("%s: errs = %v, want %q", c.name, errs, c.want)
		}
	}
	planted := conformFixture()
	planted[0].plain = append(planted[0].plain, "hole")
	if errs := conformCheck(planted, map[string]string{"sim-only x ext4 first hole": " "}); !hasErr(errs, "no reason") {
		t.Errorf("empty reason: errs = %v", errs)
	}
	for name, c := range map[string]struct {
		mut  func(c *conformCell)
		want string
	}{
		"no kernel rows":   {func(c *conformCell) { c.kernel = map[string][]string{} }, "kernel " + conformKernels()[0] + " missing"},
		"a kernel missing": {func(c *conformCell) { delete(c.kernel, conformKernels()[0]) }, "kernel " + conformKernels()[0] + " missing"},
		"last kernel missing": {func(c *conformCell) {
			delete(c.kernel, conformKernels()[len(conformKernels())-1])
		}, "kernel " + conformKernels()[len(conformKernels())-1] + " missing"},
		"first kernel without states": {func(c *conformCell) { c.kernel[conformKernels()[0]] = nil }, "kernel " + conformKernels()[0] + " has no states"},
		"last kernel without states": {func(c *conformCell) {
			c.kernel[conformKernels()[len(conformKernels())-1]] = []string{}
		}, "kernel " + conformKernels()[len(conformKernels())-1] + " has no states"},
		"an unexpected kernel": {func(c *conformCell) { c.kernel["9.9.9"] = []string{"old"} }, "unexpected kernel 9.9.9"},
		"no torn kernel rows":  {func(c *conformCell) { c.tornKernel = map[string]tornRec{} }, "torn kernel " + conformKernels()[0] + " missing"},
		"first torn kernel missing": {func(c *conformCell) {
			delete(c.tornKernel, conformKernels()[0])
		}, "torn kernel " + conformKernels()[0] + " missing"},
		"last torn kernel missing": {func(c *conformCell) {
			delete(c.tornKernel, conformKernels()[len(conformKernels())-1])
		}, "torn kernel " + conformKernels()[len(conformKernels())-1] + " missing"},
		"first torn kernel without states": {func(c *conformCell) {
			c.tornKernel[conformKernels()[0]] = tornRec{}
		}, "torn kernel " + conformKernels()[0] + " has no states"},
		"last torn kernel without states": {func(c *conformCell) {
			c.tornKernel[conformKernels()[len(conformKernels())-1]] = tornRec{states: nil}
		}, "torn kernel " + conformKernels()[len(conformKernels())-1] + " has no states"},
		"an unexpected torn kernel": {func(c *conformCell) { c.tornKernel["9.9.9"] = tornRec{states: []string{"old"}} }, "unexpected torn kernel 9.9.9"},
		"no plain states":           {func(c *conformCell) { c.plain = nil }, "no sim states"},
		"no torn states":            {func(c *conformCell) { c.torn = nil }, "no sim states"},
	} {
		for _, at := range []int{0, len(conformFixture()) - 1} {
			cells := conformFixture()
			c.mut(&cells[at])
			if errs := conformCheck(cells, nil); !hasErr(errs, cells[at].name()+": "+c.want) {
				t.Errorf("%s in cell %d: errs = %v, want %q", name, at, errs, c.want)
			}
		}
	}
	// A kernel with no states while the others have some: only the per-kernel
	// check sees it (the sim-only and kernel-only verdicts do not).
	one := conformFixture()
	one[1].kernel[conformKernels()[1]] = nil
	if errs := conformCheck(one, nil); !hasErr(errs, "kernel "+conformKernels()[1]+" has no states") {
		t.Errorf("middle kernel without states: errs = %v", errs)
	}
}

// TestConformKernelUnion: the kernel column of a cell is the union over all
// kernels, so a state only the first or only the last kernel reaches is a
// kernel state (a mutant that unions one kernel shows as sim-only).
func TestConformKernelUnion(t *testing.T) {
	if errs := conformCheck(distinctFixture(), nil); len(errs) != 0 {
		t.Fatalf("distinct fixture: %v", errs)
	}
	for _, k := range conformKernels() {
		cells := distinctFixture()
		cells[0].kernel[k] = []string{"all"} // drop its own state: the plain sim now reaches one no kernel does
		if errs := conformCheck(cells, nil); !hasErr(errs, `"only-`+k+`" is sim-only`) {
			t.Errorf("kernel %s drops its state: errs = %v", k, errs)
		}
	}
}

// TestTornReach: the strongest miss it says is "not seen (all subsets)",
// only where every kernel has a torn record and none sampled, and never
// "unreachable"; a sampled miss is "not seen (sampled)", a record missing is
// "unknown" (an error conformCheck reports), and a state some kernel reached
// is seen even when another kernel missed it.
func TestTornReach(t *testing.T) {
	ks := conformKernels()
	rec := func(sampled bool, states ...string) map[string]tornRec {
		m := map[string]tornRec{}
		for _, k := range ks {
			m[k] = tornRec{states: states, sampled: sampled}
		}
		return m
	}
	for _, c := range []struct {
		name string
		tk   map[string]tornRec
		want string
	}{
		{"no record", nil, tornUnknown},
		{"seen", rec(false, "a"), tornSeen},
		{"seen though sampled", rec(true, "a"), tornSeen},
		{"enumerated miss", rec(false, "b"), tornAllSubsets},
		{"sampled miss", rec(true, "b"), tornSampled},
		{"sampled empty", rec(true), tornSampled},
		{"enumerated empty", rec(false), tornAllSubsets},
	} {
		if got := (conformCell{tornKernel: c.tk}).tornReach("a"); got != c.want {
			t.Errorf("%s: tornReach = %q, want %q", c.name, got, c.want)
		}
	}
	for i := range ks { // one kernel sampled or missing: first, middle, last
		smp := rec(false, "b")
		smp[ks[i]] = tornRec{states: []string{"b"}, sampled: true}
		if got := (conformCell{tornKernel: smp}).tornReach("a"); got != tornSampled {
			t.Errorf("only %s sampled: tornReach = %q, want %q", ks[i], got, tornSampled)
		}
		miss := rec(false, "b")
		delete(miss, ks[i])
		if got := (conformCell{tornKernel: miss}).tornReach("a"); got != tornUnknown {
			t.Errorf("%s has no record: tornReach = %q, want %q", ks[i], got, tornUnknown)
		}
		some := rec(false, "b")
		some[ks[i]] = tornRec{states: []string{"a"}}
		if got := (conformCell{tornKernel: some}).tornReach("a"); got != tornSeen {
			t.Errorf("only %s reached it: tornReach = %q, want %q", ks[i], got, tornSeen)
		}
		// One kernel reached it and every other has no record: still seen.
		alone := map[string]tornRec{ks[i]: {states: []string{"a"}}}
		if got := (conformCell{tornKernel: alone}).tornReach("a"); got != tornSeen {
			t.Errorf("%s alone has a record and reached it: tornReach = %q, want %q", ks[i], got, tornSeen)
		}
		// The same lone record without the state: nothing is known.
		if got := (conformCell{tornKernel: map[string]tornRec{ks[i]: {states: []string{"b"}}}}).tornReach("a"); got != tornUnknown {
			t.Errorf("%s alone has a record and missed it: tornReach = %q, want %q", ks[i], got, tornUnknown)
		}
	}
	cell := conformFixture()[1]
	cell.tornKernel = rec(false, "zzz")
	if got := conformTable([]conformCell{cell}, nil); !strings.Contains(got, "tornk=not_seen_(all_subsets)") || strings.Contains(got, "tornk=unreachable") {
		t.Errorf("table of an enumerated cell:\n%s", got)
	}
	cell.tornKernel = rec(true, "old")
	if got := conformTable([]conformCell{cell}, nil); !strings.Contains(got, "tornk=not_seen_(sampled)") || strings.Contains(got, "tornk=unreachable") {
		t.Errorf("table of a sampled cell:\n%s", got)
	}
	broken := conformFixture()[1]
	broken.tornKernel = rec(false, "old")
	delete(broken.tornKernel, ks[0])
	if got := conformTable([]conformCell{broken}, nil); !strings.Contains(got, "tornk=unknown") {
		t.Errorf("table of a cell with a record missing:\n%s", got)
	}
}

// realCells builds the cells from the committed kernel tables (plain and
// torn) once.
func realCells(t *testing.T) []conformCell {
	t.Helper()
	b5tabs, l1tabs, l1counts, b5torn, l1torn := conformInputs(t)
	cells, _, err := conformCells(b5tabs, l1tabs, l1counts, b5torn, l1torn)
	if err != nil {
		t.Fatal(err)
	}
	return cells
}

// cloneCells deep-copies cells so a test can plant a state.
func cloneCells(cells []conformCell) []conformCell {
	out := make([]conformCell, len(cells))
	for i, c := range cells {
		c.plain, c.torn = slices.Clone(c.plain), slices.Clone(c.torn)
		k := map[string][]string{}
		for kn, ss := range c.kernel {
			k[kn] = slices.Clone(ss)
		}
		c.kernel = k
		tk := map[string]tornRec{}
		for kn, r := range c.tornKernel {
			tk[kn] = tornRec{states: slices.Clone(r.states), sampled: r.sampled}
		}
		c.tornKernel = tk
		out[i] = c
	}
	return out
}

// TestConformRealPlants plants states and a missing kernel into the real
// committed tables (the output of conformCells, the real convExceptions) at
// the first, a middle and the last cell: each is flagged, and the unplanted
// real tables are clean.
func TestConformRealPlants(t *testing.T) {
	real := realCells(t)
	if errs := conformCheck(cloneCells(real), convExceptions); len(errs) != 0 {
		t.Fatalf("real tables: %v", errs)
	}
	ks := conformKernels()
	for _, at := range []int{0, len(real) / 2, len(real) - 1} {
		name := real[at].name()
		for _, c := range []struct {
			what string
			mut  func(c *conformCell)
			want string
		}{
			{"sim-only", func(c *conformCell) { c.plain = append(c.plain, "hole"); c.torn = append(c.torn, "hole") }, `state "hole" is sim-only`},
			{"kernel-only", func(c *conformCell) {
				for _, k := range ks {
					c.kernel[k] = append(c.kernel[k], "hole")
				}
			}, `state "hole" is kernel-only`},
			{"first kernel only", func(c *conformCell) { c.kernel[ks[0]] = append(c.kernel[ks[0]], "hole") }, `state "hole" is kernel-only`},
			{"last kernel only", func(c *conformCell) {
				c.kernel[ks[len(ks)-1]] = append(c.kernel[ks[len(ks)-1]], "hole")
			}, `state "hole" is kernel-only`},
			{"first kernel missing", func(c *conformCell) { delete(c.kernel, ks[0]) }, "kernel " + ks[0] + " missing"},
			{"last kernel missing", func(c *conformCell) { delete(c.kernel, ks[len(ks)-1]) }, "kernel " + ks[len(ks)-1] + " missing"},
			{"middle kernel without states", func(c *conformCell) { c.kernel[ks[1]] = nil }, "kernel " + ks[1] + " has no states"},
			{"torn sim-only", func(c *conformCell) { c.torn = append(c.torn, "hole") }, `state "hole" is sim-only`},
			{"torn kernel-only", func(c *conformCell) {
				for _, k := range ks {
					r := c.tornKernel[k]
					r.states = append(r.states, "hole")
					c.tornKernel[k] = r
				}
			}, `state "hole" is kernel-only`},
			{"first torn kernel only", func(c *conformCell) {
				r := c.tornKernel[ks[0]]
				r.states = append(r.states, "hole")
				c.tornKernel[ks[0]] = r
			}, `state "hole" is kernel-only`},
			{"last torn kernel only", func(c *conformCell) {
				r := c.tornKernel[ks[len(ks)-1]]
				r.states = append(r.states, "hole")
				c.tornKernel[ks[len(ks)-1]] = r
			}, `state "hole" is kernel-only`},
			{"first torn kernel missing", func(c *conformCell) { delete(c.tornKernel, ks[0]) }, "torn kernel " + ks[0] + " missing"},
			{"last torn kernel missing", func(c *conformCell) {
				delete(c.tornKernel, ks[len(ks)-1])
			}, "torn kernel " + ks[len(ks)-1] + " missing"},
			{"middle torn kernel without states", func(c *conformCell) {
				c.tornKernel[ks[1]] = tornRec{}
			}, "torn kernel " + ks[1] + " has no states"},
		} {
			cells := cloneCells(real)
			c.mut(&cells[at])
			if errs := conformCheck(cells, convExceptions); !hasErr(errs, name+": "+c.want) {
				t.Errorf("%s planted in cell %d (%s): errs = %v, want %q", c.what, at, name, errs, c.want)
			}
		}
	}
}

// TestConformTableRows: the table says who reached each state on the plain
// and the torn side, so a reviewer sees a change on either side.
func TestConformTableRows(t *testing.T) {
	cells := conformFixture()
	cells[1].plain = append(cells[1].plain, "hole")
	exc := maps.Clone(conformFixtureExc)
	exc["sim-only x ext4 middle hole"] = "r"
	got := conformTable(cells, exc)
	for _, want := range []string{
		"x ext4 first old plain=y torn=y 6.1.190=y 6.18.60=y 7.2.15=y tornk=seen ok\n",
		"x ext4 middle zeros plain=n torn=y 6.1.190=n 6.18.60=n 7.2.15=n tornk=not_seen_(all_subsets) sim-only exception\n",
		"x ext4 middle hole plain=y torn=n 6.1.190=n 6.18.60=n 7.2.15=n tornk=not_seen_(all_subsets) sim-only exception\n",
		"x xfs last full plain=y torn=y 6.1.190=y 6.18.60=y 7.2.15=y tornk=seen ok\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("table lacks %q:\n%s", want, got)
		}
	}
}

// TestL1Real: the committed tables parse to the known reach, and every
// malformed or inconsistent variant of them is an error naming the cause.
func TestL1Real(t *testing.T) {
	_, tabs, counts, _, _ := conformInputs(t)
	res, err := l1Real(tabs, counts)
	if err != nil {
		t.Fatal(err)
	}
	for k, want := range map[string]string{
		"6.1.190 ext4 l1_commit committed": "zerotail",
		"6.1.190 ext4 l1_wait committed":   "old",
		"7.2.15 ext4 l1_ctl committed":     "full",
	} {
		if got := strings.Join(res[k], "|"); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	for _, k := range []string{"6.1.190 xfs l1_commit committed", "6.18.60 xfs l1_wait committed", "7.2.15 xfs l1_ctl committed"} {
		if len(res[k]) == 0 || slices.Contains(res[k], "zerotail") {
			t.Errorf("%s = %v: XFS has rows and no zerotail", k, res[k])
		}
	}
	file := "tab-6.1.190.txt"
	row := "6.1.190 ext4 r1 l1_commit committed mount=ok file=present size=52757 zerotail\n"
	for _, c := range []struct{ name, old, new, want string }{
		{"state typo", "size=52757 zerotail\n", "size=52757 zerotial\n", "unknown state"},
		{"fs typo", "6.1.190 ext4 r1 l1_commit committed", "6.1.190 ext5 r1 l1_commit committed", "unknown fs"},
		{"variant typo", "r1 l1_commit committed", "r1 l1_comit committed", "unknown variant"},
		{"rep typo", "r1 l1_commit committed", "r9 l1_commit committed", "unknown rep"},
		{"mark typo", "r1 l1_commit committed", "r1 l1_commit comitted", "unknown mark"},
		{"kernel in the wrong file", row, strings.Replace(row, "6.1.190", "6.18.60", 1), "cannot read"},
		{"mount failed", "committed mount=ok", "committed mount=fail", "cannot read"},
		{"file absent", "committed mount=ok file=present", "committed mount=ok file=absent", "cannot read"},
		{"size does not match the state", "size=52757 zerotail\n", "size=52664 zerotail\n", "size does not match"},
		{"short row", row, "6.1.190 ext4 r1 l1_commit committed\n", "cannot read"},
		{"committed row dropped", row, "", "rows do not add up"},
		{"committed row doubled", row, row + row, "rows do not add up"},
		{"zerotail turned full", row, strings.Replace(row, "zerotail", "full", 1), "rows do not add up"},
		{"summary count", "1 mount=ok file=present size=52757 zerotail;", "2 mount=ok file=present size=52757 zerotail;", "rows do not add up"},
		{"summary stray token", "1 mount=ok file=present size=52757 zerotail;", "1 mount=ok file=present size=52757 zerotail ;", "cannot read the summary"},
		{"summary garbled", "r5 l1_ctl SUMMARY:", "r5 l1_ctl SUMMARY: 0 junk;", "cannot read the summary"},
	} {
		if !strings.Contains(tabs[file], c.old) {
			t.Errorf("%s: testdata lacks %q", c.name, c.old)
			continue
		}
		bad := maps.Clone(tabs)
		bad[file] = strings.Replace(tabs[file], c.old, c.new, 1)
		if _, err := l1Real(bad, counts); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want %q", c.name, err, c.want)
		}
	}
	// a whole rep, and the last rep, dropped: the rep count fails
	for _, rep := range []string{"r1", "r5"} {
		var keep []string
		for _, l := range strings.Split(tabs[file], "\n") {
			if !strings.HasPrefix(l, "6.1.190 ext4 "+rep+" l1_ctl ") {
				keep = append(keep, l)
			}
		}
		bad := maps.Clone(tabs)
		bad[file] = strings.Join(keep, "\n")
		if _, err := l1Real(bad, counts); err == nil || !strings.Contains(err.Error(), "4 reps, want 5") {
			t.Errorf("rep %s dropped: err = %v", rep, err)
		}
	}
	line := "6.1.190 ext4 l1_commit 5/5\n"
	for _, c := range []struct{ name, counts, want string }{
		{"changed", strings.Replace(counts, line, "6.1.190 ext4 l1_commit 4/5\n", 1), "committed zerotail"},
		{"dropped", strings.Replace(counts, line, "", 1), "counts has"},
		{"repeated", counts + line, "repeated or unknown"},
		{"unknown", counts + "9.9 ext4 l1_commit 5/5\n", "repeated or unknown"},
		{"short", counts + "x\n", "cannot read"},
		{"empty", "", "cannot read"},
	} {
		if !strings.Contains(counts, line) {
			t.Fatalf("counts.txt lacks %q", line)
		}
		if _, err := l1Real(tabs, c.counts); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("counts %s: err = %v, want %q", c.name, err, c.want)
		}
	}
	if _, err := l1Real(map[string]string{}, counts); err == nil {
		t.Error("no tables: no error")
	}
}

// TestL1Sim: the sim side of L1 gives the control's full data, and the zero
// tail in a torn crash and, since 2x, in a plain one: the unrelated fsync's
// commit carries the in-block size (Inode.floorSize) and a crash that does
// not tear the file keeps it (commitFloor), as on all three kernels.
func TestL1Sim(t *testing.T) {
	run := func(torn bool, variant string) []string {
		return conformSet(FSExt4, torn, func(m Mode, s uint64) string { return l1Sim(m, s, variant, "committed") })
	}
	if got := run(false, probe.L1Ctl); fmt.Sprint(got) != "[full]" {
		t.Errorf("l1_ctl committed plain = %v, want [full] (the append was fsynced)", got)
	}
	if got := run(true, probe.L1Commit); !slices.Contains(got, "zerotail") {
		t.Errorf("l1_commit committed torn = %v, want zerotail among them", got)
	}
	if got := run(false, probe.L1Commit); fmt.Sprint(got) != "[zerotail]" {
		t.Errorf("l1_commit committed plain = %v, want [zerotail] (the commit ext4 performs carried the size, commitFloor)", got)
	}
}
