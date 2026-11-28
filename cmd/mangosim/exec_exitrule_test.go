package main

import (
	"bytes"
	"fmt"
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
// passing one (F) is 1 unless flakyOK; then an inconclusive or unknown-class
// seed (I) is 3 unless incOK, and an unsupported seed (U) is 3 unless unsOK.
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
	case set[clsFail] && !o.flakyOK:
		return 1
	case (set[clsInconclusive] || unknown) && !o.incOK, set[clsUnsupported] && !o.unsOK:
		return 3
	}
	return 0
}

// okSet names the three settings of o, for a message.
func okSet(o execOpts) string {
	return fmt.Sprintf("flakyOK %v, incOK %v, unsOK %v", o.flakyOK, o.incOK, o.unsOK)
}

// exitRuleOpts is every combination of the three MANGOSIM_*_OK settings.
func exitRuleOpts() []execOpts {
	var all []execOpts
	for m := 0; m < 8; m++ {
		all = append(all, execOpts{flakyOK: m&1 != 0, incOK: m&2 != 0, unsOK: m&4 != 0})
	}
	return all
}

// judgeSeeds rolls one test of the given seed classes up with the real
// rollTest and judges it with the real execExit and printVerdict.
func judgeSeeds(t *testing.T, classes []string, o execOpts) (int, string) {
	t.Helper()
	var recs []execRecord
	for i, c := range classes {
		recs = append(recs, execRecord{Test: "TestT", Seed: uint64(i + 1), Class: c, Reason: "reason of " + c})
	}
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
		{[]string{clsInconclusive, clsUnsupported}, execOpts{incOK: true}, 3, pkgNV + "1 unsupported (TestT: reason of unsupported); see " + docsAnchor("unsupported-call")},
		{[]string{clsInconclusive, clsUnsupported}, execOpts{unsOK: true}, 3, pkgNV + "1 inconclusive; see " + docsAnchor("inconclusive")},
		{[]string{clsInconclusive, clsUnsupported}, execOpts{incOK: true, unsOK: true}, 0, "PASS"},
		{[]string{clsFail, clsPass, clsTimeout}, execOpts{flakyOK: true}, 1, "FAIL"},
		{[]string{clsFail, clsPass, clsWatchdog}, execOpts{flakyOK: true}, 1, "FAIL"},
		{[]string{clsFail, clsPass, clsInconclusive}, execOpts{flakyOK: true}, 3, pkgNV + "1 inconclusive; see " + docsAnchor("inconclusive")},
		{[]string{clsFail, clsPass, clsUnsupported}, execOpts{flakyOK: true}, 3, pkgNV + "1 unsupported (TestT: reason of unsupported); see " + docsAnchor("unsupported-call")},
		{[]string{clsFail, clsPass, clsUnsupported}, execOpts{flakyOK: true, unsOK: true}, 0, "PASS"},
		{[]string{clsPass, clsUnsupported, "bogus"}, execOpts{unsOK: true}, 3, pkgNV + "1 inconclusive; see " + docsAnchor("inconclusive")},
	} {
		for _, seeds := range seedOrders(c.seeds) {
			if rc, line := judgeSeeds(t, seeds, c.o); rc != c.exit || line != c.line {
				t.Errorf("seeds %v, %s: exit %d, line\n %q\nwant exit %d, line\n %q", seeds, okSet(c.o), rc, line, c.exit, c.line)
			}
		}
	}
}
