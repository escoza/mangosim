package shrink

import (
	"fmt"
	"hash/fnv"
	"math/rand"
	"sort"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/checker"
)

// eioOracle is the class iff fault 3 is present and (-eio is on, or fault 0
// is absent, when maskedBy0): with maskedBy0, fault 0 masks the bug unless
// -eio is on, so the start plan needs -eio and the shrunk one does not.
func eioOracle(maskedBy0 bool) Test {
	return func(c Candidate) ([]string, string, error) {
		eio := !c.Knobs[0].AtDefault()
		if has(c, 3) && (eio || maskedBy0 && !has(c, 0)) {
			return []string{"log matching"}, c.key(), nil
		}
		return nil, c.key(), nil
	}
}

func eioStart() Candidate {
	return Candidate{Plan: plan(4), Knobs: []Knob{{Flag: "-eio", Value: "0.01", Default: ""}}}
}

// A knob judged needed before ddmin is tried again once the faults are
// reduced, so a knob the final plan does not need is reset; one the final
// plan needs stays and is not untried; and one the budget did not reach on
// the second pass is untried, never needed (plan hunt-fixes-1125 R4).
func TestShrinkRetriesKnobsAfterDdmin(t *testing.T) {
	const retry = "un-randomised: -eio 0.01 -> default"
	// The full run: its last run is the second pass's -eio reset.
	full, err := Shrink(eioStart(), eioOracle(true), Options{Budget: 200})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("full: runs %d faults %v knobs %+v untried %v steps %q", full.Runs, ids(full.Best.Plan.Faults), full.Best.Knobs, full.Untried, full.Steps)
	if got := ids(full.Best.Plan.Faults); len(got) != 1 || got[0] != 3 {
		t.Fatalf("faults %v, want [3]", got)
	}
	if len(full.Steps) == 0 || full.Steps[len(full.Steps)-1] != retry {
		t.Fatalf("steps %q, want the last one %q", full.Steps, retry)
	}
	n := full.Runs
	rows := []struct {
		budget  int
		reset   bool // -eio back at its default
		untried bool // -eio listed in Untried
	}{
		{n - 1, false, true}, // the second pass is starved: untried, not needed
		{n, true, false},     // the second pass's one run fits
		{n + 1, true, false},
	}
	for _, r := range rows {
		res, err := Shrink(eioStart(), eioOracle(true), Options{Budget: r.budget})
		if err != nil {
			t.Fatal(err)
		}
		untried := strings.Join(res.Untried, " ") == "-eio"
		if res.Best.Knobs[0].AtDefault() != r.reset || untried != r.untried || (!r.untried && len(res.Untried) != 0) {
			t.Errorf("budget %d (full run %d): knobs %+v untried %q, want reset %v untried %v", r.budget, n, res.Best.Knobs, res.Untried, r.reset, r.untried)
		}
		if res.Runs > r.budget {
			t.Errorf("budget %d: %d runs", r.budget, res.Runs)
		}
	}
	// The final plan needs -eio: it stays, it is not untried, and the
	// reset of the final plan really loses the class.
	res, err := Shrink(eioStart(), eioOracle(false), Options{Budget: 200})
	if err != nil {
		t.Fatal(err)
	}
	if res.Best.Knobs[0].AtDefault() || len(res.Untried) != 0 {
		t.Errorf("needed knob: knobs %+v untried %q", res.Best.Knobs, res.Untried)
	}
	c := res.Best.clone()
	c.Knobs[0].Value = c.Knobs[0].Default
	if cls, _, _ := eioOracle(false)(c); len(cls) != 0 {
		t.Errorf("needed knob: the final plan without it still shows %v", cls)
	}
}

// neededHolds fails t for every knob of r.Best left on, not untried, whose
// reset on the final plan still shows the class: "needed" must be a fact
// of the final plan.
func neededHolds(t *testing.T, name string, r *Result, test Test) {
	t.Helper()
	untried := " " + strings.Join(r.Untried, " ") + " "
	for i, k := range r.Best.Knobs {
		if k.AtDefault() || strings.Contains(untried, " "+k.Flag+" ") {
			continue
		}
		c := r.Best.clone()
		c.Knobs[i].Value = k.Default
		if cls, _, _ := test(c); len(cls) > 0 && checker.ClassIs(cls[0], r.Class) {
			t.Errorf("%s: %s kept as needed, yet the final plan without it shows %v (knobs %+v, untried %q, steps %q)", name, k.Flag, cls, r.Best.Knobs, r.Untried, r.Steps)
		}
	}
}

// Review 3328's counterexample: -a is judged with -b still on, then -b's
// reset is kept in the same pass. The class is fault 3 and (-a on or -b
// off) and (fault 0 absent or -b on), from faults 0..3, -a 1, -b 1. The
// passes run to a fixpoint, so -a is tried again once -b is off and goes.
func TestReviewKnobOrderNeeded(t *testing.T) {
	test := func(c Candidate) ([]string, string, error) {
		a, b := !c.Knobs[0].AtDefault(), !c.Knobs[1].AtDefault()
		if has(c, 3) && (a || !b) && (!has(c, 0) || b) {
			return []string{"log matching"}, c.key(), nil
		}
		return nil, c.key(), nil
	}
	start := Candidate{Plan: plan(4), Knobs: []Knob{{Flag: "-a", Value: "1"}, {Flag: "-b", Value: "1"}}}
	r, err := Shrink(start, test, Options{Budget: 200})
	if err != nil {
		t.Fatal(err)
	}
	if !r.Best.Knobs[0].AtDefault() || !r.Best.Knobs[1].AtDefault() || len(r.Untried) != 0 {
		t.Errorf("knobs %+v untried %q steps %q, want both reset", r.Best.Knobs, r.Untried, r.Steps)
	}
	neededHolds(t, "review", r, test)
}

// A chain of m knobs where k_i's reset keeps the class only once every
// later knob is off: the first pass (before ddmin) resets the last knob,
// and each later pass exactly one more, so the fixpoint needs one pass per
// knob still on. With needFirst, k0 is needed by every plan: it stays, is
// not untried, and its reset loses the class.
func TestShrinkKnobChainFixpoint(t *testing.T) {
	for m := 1; m <= 5; m++ {
		for _, needFirst := range []bool{false, true} {
			var knobs []Knob
			for i := 0; i < m; i++ {
				knobs = append(knobs, Knob{Flag: fmt.Sprintf("-k%d", i), Value: "1"})
			}
			test := func(c Candidate) ([]string, string, error) {
				if needFirst && c.Knobs[0].AtDefault() {
					return nil, c.key(), nil
				}
				for i := range c.Knobs {
					later := false
					for _, k := range c.Knobs[i+1:] {
						later = later || !k.AtDefault()
					}
					if c.Knobs[i].AtDefault() && later {
						return nil, c.key(), nil
					}
				}
				return []string{"log matching"}, c.key(), nil
			}
			name := fmt.Sprintf("m=%d needFirst=%v", m, needFirst)
			r, err := Shrink(Candidate{Plan: plan(2), Knobs: knobs}, test, Options{Budget: 500})
			if err != nil {
				t.Fatal(err)
			}
			for i, k := range r.Best.Knobs {
				if want := needFirst && i == 0; k.AtDefault() == want {
					t.Errorf("%s: knob %s on=%v, want on=%v (steps %q)", name, k.Flag, !k.AtDefault(), want, r.Steps)
				}
			}
			if len(r.Untried) != 0 {
				t.Errorf("%s: untried %q", name, r.Untried)
			}
			neededHolds(t, name, r, test)
		}
	}
}

// Property, over 2000 random hash oracles and every order of three knobs
// (two non-draw, one draw): Shrink terminates, Best re-runs with the
// class, ID is Best's, Runs <= Budget, and every knob left on and not
// untried is needed by the final plan (its reset loses the class). The
// oracle hashes the knobs sorted by flag, so it is the same function of
// the plan in every order.
func TestShrinkProperty(t *testing.T) {
	orders := [][3]int{{0, 1, 2}, {0, 2, 1}, {1, 0, 2}, {1, 2, 0}, {2, 0, 1}, {2, 1, 0}}
	all := []Knob{{Flag: "-a", Value: "1"}, {Flag: "-b", Value: "2"}, {Flag: "-servers", Value: "5", Default: "3", Draw: true}}
	for seed := int64(0); seed < 2000; seed++ {
		rng := rand.New(rand.NewSource(seed))
		n := 1 + rng.Intn(8)
		p := plan(n)
		for i := range p.Faults {
			if rng.Intn(3) == 0 {
				p.Faults[i].Nodes = []int{0}
			}
		}
		salt := rng.Uint64()
		thr := uint64(rng.Intn(100))
		need := rng.Intn(n)
		budget := 2 + rng.Intn(60)
		test := func(c Candidate) ([]string, string, error) {
			c = c.clone()
			sort.Slice(c.Knobs, func(i, j int) bool { return c.Knobs[i].Flag < c.Knobs[j].Flag })
			k := strings.Replace(c.key(), `{"F":[],`, `{"F":null,`, 1) // nil and empty fault lists are the same plan
			h := fnv.New64a()
			fmt.Fprintf(h, "%d|%s", salt, k)
			v := h.Sum64()
			if (has(c, need) && v%100 >= thr/2) || v%100 < thr/4 {
				return []string{"log matching (x)"}, fmt.Sprintf("%x", v), nil
			}
			return []string{"other"}, fmt.Sprintf("%x", v), nil
		}
		for _, ord := range orders {
			knobs := []Knob{all[ord[0]], all[ord[1]], all[ord[2]]}
			start := Candidate{Plan: p, Knobs: knobs, Workload: Workload{}}
			if cls, _, _ := test(start); cls[0] == "other" {
				break // the same plan in every order
			}
			name := fmt.Sprintf("seed %d order %v", seed, ord)
			done := make(chan struct{})
			var r *Result
			var err error
			go func() {
				r, err = Shrink(start, test, Options{Class: "log matching", Budget: budget, Clients: 3, ClientStart: 2 * time.Second, ClientStop: 16 * time.Second})
				close(done)
			}()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatalf("%s: Shrink did not terminate", name)
			}
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			cls, id, _ := test(r.Best)
			if cls[0] == "other" {
				t.Errorf("%s: Best does not show the class: %v", name, cls)
			}
			if id != r.ID {
				t.Errorf("%s: ID %s, Best runs as %s", name, r.ID, id)
			}
			if r.Runs > budget {
				t.Errorf("%s: runs %d > budget %d", name, r.Runs, budget)
			}
			neededHolds(t, name, r, test)
		}
	}
}
