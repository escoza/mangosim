package main

import (
	"bytes"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"go.escoza.com/mangosim/diag"
)

// docsAnchor is the link the NO VERDICT line ends with.
func docsAnchor(a string) string { return diag.DocsURL + "#" + a }

// exitRank orders the exit codes by how bad they are: 0 below 3 below 1
// below 2.
var exitRank = map[int]int{0: 0, 3: 1, 1: 2, 2: 3}

// seedClassOracle is the exit code of one test whose seeds are the classes
// in set (each at most once), written from the per-seed truth table of
// docs/compatibility.md "When the run fails" and independent of rollup and
// exitCounts: an internal seed is 2; a fault-fail, timeout or watchdog seed,
// or a failing seed with no passing one, is 1; a failing seed beside a
// passing one (F) is 1 unless the flaky excuse is set; then an inconclusive
// or unknown-class seed (I) is 3 unless the inconclusive excuse is set, and
// an unsupported seed (U) is 3 unless the unsupported excuse is set.
func seedClassOracle(set map[string]bool, o execOpts) int {
	known := map[string]bool{}
	for _, c := range execClasses {
		known[c] = true
	}
	unknown := false
	for c := range set {
		unknown = unknown || !known[c]
	}
	switch {
	case set[clsInternal]:
		return 2
	case set[clsFaultFail] || set[clsTimeout] || set[clsWatchdog] || set[clsFail] && !set[clsPass]:
		return 1
	case set[clsFail] && !o.excused[rollFlaky]:
		return 1
	case (set[clsInconclusive] || unknown) && !o.excused[rollInconclusive], set[clsUnsupported] && !o.excused[rollUnsupported]:
		return 3
	}
	return 0
}

// exc is the excuse set of classes, for a test's execOpts literal.
func exc(classes ...string) map[string]bool {
	m := map[string]bool{}
	for _, c := range classes {
		m[c] = true
	}
	return m
}

// okSet names the excuses o has set, by class and sorted, for a message.
func okSet(o execOpts) string {
	var on []string
	for _, e := range execExcuses {
		if o.excused[e.cls] {
			on = append(on, e.cls)
		}
	}
	return "excused " + strings.Join(on, ",")
}

// exitRuleOpts is every combination of the MANGOSIM_*_OK settings (one
// execOpts per subset of execExcuses, generated from the table).
func exitRuleOpts() []execOpts {
	all := make([]execOpts, 1<<len(execExcuses))
	for m := range all {
		set := map[string]bool{}
		for i, e := range execExcuses {
			if m&(1<<i) != 0 {
				set[e.cls] = true
			}
		}
		all[m] = execOpts{excused: set}
	}
	return all
}

// TestExecExcuses pins the excuse table (A3) and that each entry reaches the
// three readers: a name is well formed, unique and an envSettings row, every
// envSettings name of the MANGOSIM_*_OK family is an entry, the class is a
// roll-up, exitOf gives the class its code alone and 0 under its own excuse
// alone, and execOptions sets exactly the classes whose variables are 1.
func TestExecExcuses(t *testing.T) {
	known := readRollups(t)
	seen := map[string]bool{}
	for _, e := range execExcuses {
		if !envRowNameRE.MatchString(e.env) {
			t.Errorf("excuse name %q is not MANGOSIM_ and upper-case words", e.env)
		}
		if seen[e.env] {
			t.Errorf("excuse %s listed twice", e.env)
		}
		seen[e.env] = true
		if i := slices.IndexFunc(envSettings, func(s envSetting) bool { return s.name == e.env }); i < 0 {
			t.Errorf("excuse %s is not an envSettings row", e.env)
		}
		if !slices.Contains(known, e.cls) && e.cls != tagFaultSurfaced {
			t.Errorf("excuse %s: class %q is neither a roll-up nor the fault-surfaced tag", e.env, e.cls)
		}
		if e.code != 1 && e.code != 3 {
			t.Errorf("excuse %s: code %d, want 1 (a failure) or 3 (no verdict)", e.env, e.code)
		}
		if strings.TrimSpace(e.doc) == "" || strings.Contains(e.doc, "\n") {
			t.Errorf("excuse %s: doc must be one non-empty line", e.env)
		}
		if got := exitOf(map[string]int{e.cls: 1}, &execOpts{}); got != e.code {
			t.Errorf("exitOf([%s]) with no excuse = %d, want %d", e.cls, got, e.code)
		}
		for _, o := range exitRuleOpts() {
			want := e.code
			if o.excused[e.cls] {
				want = 0
			}
			if got := exitOf(map[string]int{e.cls: 1}, &o); got != want {
				t.Errorf("exitOf([%s]) with %s = %d, want %d: an excuse reaches only its own class", e.cls, okSet(o), got, want)
			}
		}
		// execOptions with the variable at 1 under a disk profile: exactly
		// this class is excused; under no profile, an excuse that needs
		// faults is refused and the others are set.
		value := func(setting, profile string) func(string) string {
			return func(k string) string {
				switch k {
				case e.env:
					return setting
				case "MANGOSIM_FAULTS":
					return profile
				}
				return ""
			}
		}
		o, err := execOptions(value("1", "disk"))
		if err != nil {
			t.Fatal(err)
		}
		if len(o.excused) != 1 || !o.excused[e.cls] {
			t.Errorf("execOptions with %s=1 excuses %v, want %s alone", e.env, o.excused, e.cls)
		}
		o, err = execOptions(value("1", "none"))
		if e.faults {
			if err == nil || !strings.Contains(err.Error(), e.env+"=1 needs a MANGOSIM_FAULTS profile") {
				t.Errorf("execOptions with %s=1 and MANGOSIM_FAULTS=none: %v, want the refusal", e.env, err)
			}
		} else if err != nil || !o.excused[e.cls] {
			t.Errorf("execOptions with %s=1 and MANGOSIM_FAULTS=none: %v, %v; want it set", e.env, o.excused, err)
		}
		// Any other value: refused by a strict excuse, read as unset by the others.
		o, err = execOptions(value("true", "disk"))
		if e.strict {
			if err == nil || !strings.Contains(err.Error(), e.env+`="true": want 1 (or 0/unset)`) {
				t.Errorf("execOptions with %s=true: %v, want the refusal", e.env, err)
			}
		} else if err != nil || len(o.excused) != 0 {
			t.Errorf("execOptions with %s=true: %v, %v; want it unset", e.env, o.excused, err)
		}
	}
	for _, s := range envSettings {
		if strings.HasPrefix(s.name, "MANGOSIM_") && strings.HasSuffix(s.name, "_OK") && !seen[s.name] {
			t.Errorf("%s is a MANGOSIM_*_OK setting but not an execExcuses entry", s.name)
		}
	}
}

// judgeSeeds rolls one test of the given seed classes up with the real
// rollTest and judges it with the real execExit and printVerdict.
func judgeSeeds(t *testing.T, classes []string, o execOpts) (int, string) {
	t.Helper()
	var recs []execRecord
	for i, c := range classes {
		recs = append(recs, execRecord{Test: "TestT", Seed: uint64(i + 1), Class: c, Reason: "reason of " + c})
	}
	return judgeRecs(t, recs, o)
}

// judgeRecs is judgeSeeds over records, a tag on a fault-fail record included.
func judgeRecs(t *testing.T, recs []execRecord, o execOpts) (int, string) {
	t.Helper()
	rep := &execReport{Package: "p", Tests: []execTest{rollTest("TestT", recs)}}
	rep.Exit = execExit(rep, &o)
	var b bytes.Buffer
	printVerdict(&b, rep, &o)
	return rep.Exit, strings.TrimSuffix(b.String(), "\n")
}

// seedOrders is every order the seed-order property judges seeds in: every
// permutation when there are at most 5 seeds, else every rotation of seeds
// and of their reverse. The first order is seeds itself. Each order is a
// fresh slice, so a caller may keep it.
func seedOrders[T any](seeds []T) [][]T {
	n := len(seeds)
	var out [][]T
	if n <= 5 {
		var perm func(prefix []T, rest []T)
		perm = func(prefix []T, rest []T) {
			if len(rest) == 0 {
				out = append(out, append([]T(nil), prefix...))
				return
			}
			for i := range rest {
				next := append(append([]T(nil), rest[:i]...), rest[i+1:]...)
				perm(append(append([]T(nil), prefix...), rest[i]), next)
			}
		}
		perm(nil, seeds)
		return out
	}
	rev := make([]T, n)
	for i, s := range seeds {
		rev[n-1-i] = s
	}
	for _, base := range [][]T{seeds, rev} {
		for r := 0; r < n; r++ {
			out = append(out, append(append([]T(nil), base[r:]...), base[:r]...))
		}
	}
	return out
}

// TestSeedOrders pins seedOrders' shape: n! distinct orders up to 5 seeds,
// 2n rotations above, the first being the input, and each a rearrangement of
// it, so the seed-order property cannot pass by judging fewer orders.
func TestSeedOrders(t *testing.T) {
	fact := []int{1, 1, 2, 6, 24, 120}
	for n := 1; n <= 9; n++ {
		var seeds []int
		for i := 0; i < n; i++ {
			seeds = append(seeds, i)
		}
		orders := seedOrders(seeds)
		want := 2 * n
		if n <= 5 {
			want = fact[n]
		}
		if len(orders) != want {
			t.Errorf("n=%d: %d orders, want %d", n, len(orders), want)
		}
		seen := map[string]bool{}
		firstAt := map[int]bool{}
		for i, o := range orders {
			if i == 0 && fmt.Sprint(o) != fmt.Sprint(seeds) {
				t.Errorf("n=%d: first order %v, want %v", n, o, seeds)
			}
			k := fmt.Sprint(o)
			if seen[k] {
				t.Errorf("n=%d: order %v twice", n, o)
			}
			seen[k] = true
			in := map[int]int{}
			for _, x := range o {
				in[x]++
			}
			if len(o) != n || len(in) != n {
				t.Errorf("n=%d: order %v is not a rearrangement of %v", n, o, seeds)
			}
			firstAt[o[0]] = true
		}
		if len(firstAt) != n {
			t.Errorf("n=%d: only %d of the seeds ever come first", n, len(firstAt))
		}
	}
}

// TestExitSeedClasses is the exit rule per seed: every non-empty set of the
// classes of execClasses plus one unknown class (511 sets) as the seeds of
// one test, under every MANGOSIM_*_OK combination, against seedClassOracle.
// Three properties hold without the oracle: adding a seed that is not a pass
// never lowers the code's rank (exitRank); the verdict line is PASS exactly
// at 0, FAIL at 1 and 2, and at 3 a NO VERDICT line with a term besides
// "0 failed"; and every order of the seeds (seedOrders) gives the exit and
// the line of the registry order, so no seed position is skipped.
func TestExitSeedClasses(t *testing.T) {
	classes := append(append([]string{}, execClasses...), "bogus")
	nonPass := func(c string) bool { return c != clsPass }
	type key struct{ set, opts int }
	got := map[key]int{}
	opts := exitRuleOpts()
	for set := 1; set < 1<<len(classes); set++ {
		var seeds []string
		in := map[string]bool{}
		for i, c := range classes {
			if set&(1<<i) != 0 {
				seeds = append(seeds, c)
				in[c] = true
			}
		}
		for oi, o := range opts {
			rc, line := judgeSeeds(t, seeds, o)
			got[key{set, oi}] = rc
			for _, order := range seedOrders(seeds)[1:] {
				if orc, oline := judgeSeeds(t, order, o); orc != rc || oline != line {
					t.Errorf("seeds %v, %s: exit %d, line %q; in order %v: exit %d, line %q", seeds, okSet(o), rc, line, order, orc, oline)
				}
			}
			if want := seedClassOracle(in, o); rc != want {
				t.Errorf("seeds %v, %s: exit %d, want %d", seeds, okSet(o), rc, want)
			}
			switch {
			case rc == 0 && line != "PASS", (rc == 1 || rc == 2) && line != "FAIL":
				t.Errorf("seeds %v, %s: exit %d, line %q", seeds, okSet(o), rc, line)
			case rc == 3:
				prefix := "mangosim exec: p: NO VERDICT (exit 3): 0 failed"
				if !strings.HasPrefix(line, prefix+", ") {
					t.Errorf("seeds %v, %s: exit 3, line %q names no class besides \"0 failed\"", seeds, okSet(o), line)
				}
			}
		}
	}
	for set := 1; set < 1<<len(classes); set++ {
		for i, c := range classes {
			if set&(1<<i) != 0 || !nonPass(c) {
				continue
			}
			for oi, o := range opts {
				before, after := got[key{set, oi}], got[key{set | 1<<i, oi}]
				if exitRank[after] < exitRank[before] {
					t.Errorf("seed set %s, %s: adding a %s seed lowers the exit from %d to %d", setNames(classes, set), okSet(o), c, before, after)
				}
			}
		}
	}
}

// setNames is the classes of a bit set over classes, for a message.
func setNames(classes []string, set int) string {
	var n []string
	for i, c := range classes {
		if set&(1<<i) != 0 {
			n = append(n, c)
		}
	}
	return fmt.Sprint(n)
}

// TestExitSeedClassesMixed pins the cases the roll-up alone got wrong, each
// as one test's seeds in every order (seedOrders): two no-verdict classes
// need both excuses, and MANGOSIM_FLAKY_OK never excuses a timeout,
// watchdog, inconclusive or unsupported seed of a flaky test. The line names
// one class per test, unsupported first (docs/compatibility.md "When the run
// fails").
func TestExitSeedClassesMixed(t *testing.T) {
	const pkgNV = "mangosim exec: p: NO VERDICT (exit 3): 0 failed, "
	for _, c := range []struct {
		seeds []string
		o     execOpts
		exit  int
		line  string
	}{
		{[]string{clsInconclusive, clsUnsupported}, execOpts{}, 3, pkgNV + "1 unsupported (TestT: reason of unsupported); see " + docsAnchor("unsupported-call")},
		{[]string{clsInconclusive, clsUnsupported}, execOpts{excused: exc(rollInconclusive)}, 3, pkgNV + "1 unsupported (TestT: reason of unsupported); see " + docsAnchor("unsupported-call")},
		{[]string{clsInconclusive, clsUnsupported}, execOpts{excused: exc(rollUnsupported)}, 3, pkgNV + "1 inconclusive; see " + docsAnchor("inconclusive")},
		{[]string{clsInconclusive, clsUnsupported}, execOpts{excused: exc(rollInconclusive, rollUnsupported)}, 0, "PASS"},
		{[]string{clsFail, clsPass, clsTimeout}, execOpts{excused: exc(rollFlaky)}, 1, "FAIL"},
		{[]string{clsFail, clsPass, clsWatchdog}, execOpts{excused: exc(rollFlaky)}, 1, "FAIL"},
		{[]string{clsFail, clsPass, clsInconclusive}, execOpts{excused: exc(rollFlaky)}, 3, pkgNV + "1 inconclusive; see " + docsAnchor("inconclusive")},
		{[]string{clsFail, clsPass, clsUnsupported}, execOpts{excused: exc(rollFlaky)}, 3, pkgNV + "1 unsupported (TestT: reason of unsupported); see " + docsAnchor("unsupported-call")},
		{[]string{clsFail, clsPass, clsUnsupported}, execOpts{excused: exc(rollFlaky, rollUnsupported)}, 0, "PASS"},
		{[]string{clsPass, clsUnsupported, "bogus"}, execOpts{excused: exc(rollUnsupported)}, 3, pkgNV + "1 inconclusive; see " + docsAnchor("inconclusive")},
	} {
		for _, seeds := range seedOrders(c.seeds) {
			if rc, line := judgeSeeds(t, seeds, c.o); rc != c.exit || line != c.line {
				t.Errorf("seeds %v, %s: exit %d, line\n %q\nwant exit %d, line\n %q", seeds, okSet(c.o), rc, line, c.exit, c.line)
			}
		}
	}
}

// surfacedExitOracle is the exit code of one test whose seeds are recs,
// written from the per-seed truth table of docs/exec.md "Exit codes" and
// independent of rollup, exitCounts and exitOf: an internal seed is 2; a
// fail seed is 1, unless beside a passing seed only, under the flaky excuse;
// a fault-fail seed is 1 unless the test is tagged fault-surfaced (no fail
// and no untagged fault-fail seed) under the fault-surfaced excuse; a
// timeout or watchdog seed is 1; then an inconclusive or unknown-class seed
// (or no seed at all) is 3 unless the inconclusive excuse is set, and an
// unsupported seed is 3 unless the unsupported excuse is set.
func surfacedExitOracle(recs []execRecord, o execOpts) int {
	tagged := true
	var pass, fail, ff, timeout, watchdog, inc, uns, internal int
	for _, r := range recs {
		switch r.Class {
		case clsPass:
			pass++
		case clsFail:
			fail++
			tagged = false
		case clsFaultFail:
			ff++
			if r.Tag != tagFaultSurfaced {
				tagged = false
			}
		case clsTimeout:
			timeout++
		case clsWatchdog:
			watchdog++
		case clsInconclusive:
			inc++
		case clsUnsupported:
			uns++
		case clsInternal:
			internal++
		default:
			inc++
		}
	}
	switch {
	case internal > 0:
		return 2
	case fail > 0 && (ff > 0 || pass == 0 || !o.excused[rollFlaky]):
		return 1
	case ff > 0 && !(tagged && o.excused[tagFaultSurfaced]):
		return 1
	case timeout > 0 || watchdog > 0:
		return 1
	case (inc > 0 || len(recs) == 0) && !o.excused[rollInconclusive]:
		return 3
	case uns > 0 && !o.excused[rollUnsupported]:
		return 3
	}
	return 0
}

// TestExitFaultSurfaced (T5): the state matrix
// of the fault-surfaced excuse. One test's seed sets, each in every order
// (seedOrders), under every combination of the excuses (exitRuleOpts,
// generated from execExcuses): the exit is the oracle's (surfacedExitOracle)
// and the verdict line is PASS, FAIL or a NO VERDICT line by it; and the
// summary lists the test in a row, or folds it into its one fault-surfaced
// line, as the row says: a tagged test whose every other seed passed or is a
// (tagged) fault-fail is folded; a fail or an untagged fault-fail seed clears
// the tag, and a timeout, watchdog, inconclusive, unsupported, internal or
// unknown-class seed beside the surfaced one keeps the row (the test did not
// fail only on an injected error). Every excuse has a row where it moves the
// exit beside some combination of the others, so an excuse without a row fails.
func TestExitFaultSurfaced(t *testing.T) {
	rec := func(seed uint64, class string) execRecord {
		return execRecord{Test: "TestT", Seed: seed, Class: class, Reason: "reason of " + class}
	}
	surfaced := func(seed uint64) execRecord {
		r := rec(seed, clsFaultFail)
		r.Tag, r.FaultKinds = tagFaultSurfaced, "1 disk-eio"
		return r
	}
	const pkgNV = "mangosim exec: p: NO VERDICT (exit 3): 0 failed, "
	rows := []struct {
		name   string
		recs   []execRecord
		listed bool // the test has a row of its own; else it is in the fault-surfaced line
	}{
		{"surfaced", []execRecord{surfaced(1)}, false},
		{"surfaced, pass", []execRecord{rec(1, clsPass), surfaced(2)}, false},
		{"surfaced, untagged fault-fail", []execRecord{surfaced(1), rec(2, clsFaultFail)}, true},
		{"surfaced, fail", []execRecord{surfaced(1), rec(2, clsFail)}, true},
		{"surfaced, timeout", []execRecord{surfaced(1), rec(2, clsTimeout)}, true},
		{"surfaced, watchdog", []execRecord{surfaced(1), rec(2, clsWatchdog)}, true},
		{"surfaced, inconclusive", []execRecord{surfaced(1), rec(2, clsInconclusive)}, true},
		{"surfaced, unsupported", []execRecord{surfaced(1), rec(2, clsUnsupported)}, true},
		{"surfaced, internal", []execRecord{surfaced(1), rec(2, clsInternal)}, true},
		{"surfaced, unknown class", []execRecord{surfaced(1), rec(2, "bogus")}, true},
		{"flaky", []execRecord{rec(1, clsPass), rec(2, clsFail)}, true},
		{"stable-fail", []execRecord{rec(1, clsFail)}, true},
	}
	moved := map[string]bool{}
	for _, c := range rows {
		for _, order := range seedOrders(c.recs) {
			for _, o := range exitRuleOpts() {
				rc, line := judgeRecs(t, order, o)
				if want := surfacedExitOracle(order, o); rc != want {
					t.Errorf("%s in order %v, %s: exit %d, want %d", c.name, seedsOf(order), okSet(o), rc, want)
				}
				switch {
				case rc == 0 && line != "PASS", (rc == 1 || rc == 2) && line != "FAIL":
					t.Errorf("%s in order %v, %s: exit %d, line %q", c.name, seedsOf(order), okSet(o), rc, line)
				case rc == 3 && !strings.HasPrefix(line, pkgNV):
					t.Errorf("%s in order %v, %s: exit 3, line %q names no class", c.name, seedsOf(order), okSet(o), line)
				}
				// The display twin: a row of its own, or the one line.
				got := summaryRows(t, order)
				wantLine := "mangosim exec:   fault-surfaced: 1 tests failed only on an injected error their own check reported (disk-eio); list: report.md\n"
				if c.listed != summaryHasRow(got) || (!c.listed && got != wantLine) {
					t.Errorf("%s in order %v: summary rows\n%s\nwant %v", c.name, seedsOf(order), got, !c.listed)
				}
				// Which excuses move the exit on this row, beside this combination.
				for _, e := range execExcuses {
					if o.excused[e.cls] {
						continue
					}
					with := o
					with.excused = exc(e.cls)
					for cls := range o.excused {
						with.excused[cls] = true
					}
					if surfacedExitOracle(order, o) != surfacedExitOracle(order, with) {
						moved[e.env] = true
					}
				}
			}
		}
	}
	for _, e := range execExcuses {
		if !moved[e.env] {
			t.Errorf("%s moves the exit on no row of the matrix: add a seed set where it matters", e.env)
		}
	}
}

// seedsOf is the seeds of recs, for a message.
func seedsOf(recs []execRecord) []uint64 {
	var s []uint64
	for _, r := range recs {
		s = append(s, r.Seed)
	}
	return s
}

// summaryHasRow reports whether the summary rows got, of the one test "T"
// (summaryRows), hold a row of its own for the test.
func summaryHasRow(got string) bool {
	return regexp.MustCompile(`(?m)^mangosim exec:   [a-z-]+( \([a-z-]+\))? +T( |:|$)`).MatchString(got)
}

// testNames is the display names of tests, for a message.
func testNames(tests []execTest) []string {
	names := make([]string, len(tests))
	for i, t := range tests {
		names[i] = t.Name
	}
	return names
}

// TestExecExitPairsRequire is execExit's MANGOSIM_PAIRS_REQUIRE precedence:
// the run's base code (0, 1, 2, 3, and a flaky run under MANGOSIM_FLAKY_OK,
// which is 0) crosses the setting (off, on) and where the one test with a
// missing pair sits among three tests (first, middle, last, or none), in
// every order (seedOrders). Off, the exit is the base code. On, a missing
// pair exits 1 unless the base code is 2, a failure of mangosim itself, and
// with no missing pair the base code. docs/exec.md "Exit codes" and the
// MANGOSIM_PAIRS_REQUIRE row are the contract, so an inconclusive run (3)
// with a missing pair is 1 and an internal one (2) stays 2.
func TestExecExitPairsRequire(t *testing.T) {
	pass := func(name string) execTest { return execTest{Name: name, Rollup: rollStablePass} }
	missingTest := pass("TestMissing")
	missingTest.PairsMissing = []string{"Get@compaction"}
	bases := []struct {
		name string
		test execTest // the test that gives the run its base code; the zero value for a pass run
		o    execOpts
		code int
	}{
		{name: "pass", code: 0},
		{name: "stable-fail", test: execTest{Name: "TestFail", Rollup: rollStableFail}, code: 1},
		{name: "internal", test: execTest{Name: "TestInternal", Rollup: rollInternal}, code: 2},
		{name: "inconclusive", test: execTest{Name: "TestInconclusive", Rollup: rollInconclusive}, code: 3},
		{name: "flaky excused", test: execTest{Name: "TestFlaky", Rollup: rollFlaky, Seeds: []execRecord{
			{Test: "TestFlaky", Seed: 1, Class: clsPass},
			{Test: "TestFlaky", Seed: 2, Class: clsFail},
		}}, o: execOpts{excused: exc(rollFlaky)}, code: 0},
	}
	// threeTests builds the run's three tests with the missing-pair test at
	// at (0, 1 or 2), or with none when at is -1: the base test when the
	// base code needs one, pass fillers elsewhere.
	threeTests := func(base execTest, at int) []execTest {
		var ts []execTest
		placed := false
		for i := 0; i < 3; i++ {
			switch {
			case i == at:
				ts = append(ts, missingTest)
			case base.Name != "" && !placed:
				ts = append(ts, base)
				placed = true
			default:
				ts = append(ts, pass(fmt.Sprintf("TestFiller%d", i)))
			}
		}
		return ts
	}
	for _, b := range bases {
		for _, at := range []int{-1, 0, 1, 2} {
			for _, order := range seedOrders(threeTests(b.test, at)) {
				for _, req := range []bool{false, true} {
					o := b.o
					o.pairsReq = req
					want := b.code
					if req && at >= 0 && b.code != 2 {
						want = 1
					}
					rep := &execReport{Package: "p", Tests: order}
					if got := execExit(rep, &o); got != want {
						t.Errorf("%s, missing pair at %d, require=%v, tests %v: exit %d, want %d",
							b.name, at, req, testNames(order), got, want)
					}
				}
			}
		}
	}
}
