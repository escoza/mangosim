package shrink

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/host"
)

// Exact keeps only the class itself: "fail" keeps no "fail (a_test.go:40)"
// run, at the start or in a step; without it a sub-class counts (ClassIs).
func TestShrinkExact(t *testing.T) {
	// Two faults fail bare; one fails at a location; none passes.
	test := func(c Candidate) ([]string, string, error) {
		switch len(c.Plan.Faults) {
		case 0:
			return nil, "pass", nil
		case 1:
			return []string{"fail (a_test.go:40)"}, "one", nil
		}
		return []string{"fail"}, "many", nil
	}
	for _, r := range []struct {
		exact  bool
		faults int // faults left
	}{{true, 2}, {false, 1}} {
		res, err := Shrink(Candidate{Plan: plan(3)}, test, Options{Class: "fail", Exact: r.exact, NoMerge: true})
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Best.Plan.Faults) != r.faults || res.Class != "fail" {
			t.Errorf("exact %v: %d faults, classes %v, want %d faults", r.exact, len(res.Best.Plan.Faults), res.Classes, r.faults)
		}
	}
	// The start: a run that shows only the sub-class does not show "fail".
	located := func(c Candidate) ([]string, string, error) { return []string{"fail (a_test.go:40)"}, "one", nil }
	if _, err := Shrink(Candidate{Plan: plan(2)}, located, Options{Class: "fail", Exact: true}); err == nil {
		t.Error("exact: a start that shows only \"fail (a_test.go:40)\" was taken as \"fail\"")
	}
	if _, err := Shrink(Candidate{Plan: plan(2)}, located, Options{Class: "fail"}); err != nil {
		t.Errorf("ClassIs: %v", err)
	}
}

// The match on a fail key, in both directions: which key the start wants
// and which one a run shows. Each row's verdicts are written out: Exact
// keeps a run iff the two keys are equal; ClassIs (raft) also keeps a run
// whose key is a sub-class of the wanted one, never the reverse. Each row is
// checked at the start (the original run shows got) and in a step (a
// smaller candidate shows got).
func TestShrinkExactKeyPairs(t *testing.T) {
	const (
		bare   = "fail"
		l40    = "fail (a_test.go:40)"
		l41    = "fail (a_test.go:41)"
		l4     = "fail (a_test.go:4)"
		l12    = "fail (a_test.go:12, a_test.go:40)"
		lpanic = "fail (a_test.go:40; panic: x)"
		lm     = "log matching"
		lmSub  = "log matching (stored entries)"
	)
	for _, r := range []struct {
		want, got      string
		exact, classIs bool
	}{
		{bare, bare, true, true},
		{l40, l40, true, true},
		{lm, lm, true, true},
		{bare, l40, false, true},
		{l40, bare, false, false},
		{l40, l41, false, false},
		{l41, l40, false, false},
		{l4, l40, false, false},
		{l40, l4, false, false},
		{l40, l12, false, false},
		{l12, l40, false, false},
		{l40, lpanic, false, false},
		{lpanic, l40, false, false},
		{bare, l12, false, true},
		{l12, bare, false, false},
		{bare, lpanic, false, true},
		{lpanic, bare, false, false},
		{bare, "failed", false, false},
		{"failed", bare, false, false},
		{lm, lmSub, false, true},
		{lmSub, lm, false, false},
		// A key keeps its case in every part that has one: the class, the
		// file, the panic text. A key that differs only in case is another
		// failure, in both directions.
		{bare, "FAIL", false, false},
		{"FAIL", bare, false, false},
		{l40, "fail (A_test.go:40)", false, false},
		{"fail (A_test.go:40)", l40, false, false},
		{"fail (a_test.go:40; panic: EOF)", "fail (a_test.go:40; panic: eof)", false, false},
		{"fail (a_test.go:40; panic: eof)", "fail (a_test.go:40; panic: EOF)", false, false},
	} {
		for _, exact := range []bool{true, false} {
			keep := r.classIs
			if exact {
				keep = r.exact
			}
			name := fmt.Sprintf("want %q got %q exact %v", r.want, r.got, exact)
			o := Options{Class: r.want, Exact: exact, NoMerge: true}
			// The start: the original run shows got.
			shows := func(Candidate) ([]string, string, error) { return []string{r.got}, "got", nil }
			if _, err := Shrink(Candidate{Plan: plan(2)}, shows, o); (err == nil) != keep {
				t.Errorf("%s: start taken %v, want %v (err %v)", name, err == nil, keep, err)
			}
			// A step: the original shows want, a smaller non-empty plan got.
			step := func(c Candidate) ([]string, string, error) {
				switch len(c.Plan.Faults) {
				case 0:
					return nil, "pass", nil
				case 3:
					return []string{r.want}, "start", nil
				}
				return []string{r.got}, "got", nil
			}
			res, err := Shrink(Candidate{Plan: plan(3)}, step, o)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			wantFaults := 3
			if keep {
				wantFaults = 1
			}
			if n := len(res.Best.Plan.Faults); n != wantFaults || res.Runs < 2 {
				t.Errorf("%s: step left %d faults in %d runs, want %d (kept %v)", name, n, res.Runs, wantFaults, keep)
			}
		}
	}
}

// A knob whose reset run errored judged nothing: it stays in Untried, also
// when the last pass's reset is the errored run's cached result; a reset
// that ran without error (and lost the class) is needed.
func TestShrinkErroredResetUntried(t *testing.T) {
	errRun := errors.New("timeout: stopped after 1s of wall time, counted as not reproduced: " + host.ErrStopped.Error())
	for _, r := range []struct {
		name    string
		kind    string
		dur     time.Duration // the fault's window; a kill's 0 cannot halve
		errs    func(c Candidate) bool
		resets  int  // reset runs made
		untried bool // -eio in Untried; false = needed
	}{
		// The halved plan's reset is a new run, and errors too.
		{"every reset errors", host.FPause, time.Second, func(Candidate) bool { return true }, 2, true},
		// Nothing halves: the last pass's reset is the first's cached error.
		{"errored cache hit", host.FKill, 0, func(Candidate) bool { return true }, 1, true},
		// The first reset errors, the halved plan's runs and loses the class.
		{"errors then judged", host.FPause, time.Second, func(c Candidate) bool { return c.Plan.Faults[0].Dur.D() == time.Second }, 2, false},
		{"never errors", host.FPause, time.Second, func(Candidate) bool { return false }, 2, false},
	} {
		resets := 0
		test := func(c Candidate) ([]string, string, error) {
			if len(c.Plan.Faults) == 0 {
				return nil, "clean", nil
			}
			if c.Knobs[0].AtDefault() {
				resets++
				if r.errs(c) {
					return nil, "", errRun
				}
				return nil, "clean", nil
			}
			return []string{"log matching"}, c.key(), nil
		}
		start := Candidate{
			Plan:  &host.Plan{Seed: 1, Faults: []host.FaultEvent{{ID: 1, Kind: r.kind, Nodes: []int{0}, At: host.Dur(time.Second), Dur: host.Dur(r.dur)}}},
			Knobs: []Knob{{Flag: "-eio", Value: "0.01"}},
		}
		var log strings.Builder
		res, err := Shrink(start, test, Options{Budget: 20, Log: &log})
		if err != nil {
			t.Fatal(err)
		}
		untried := strings.Join(res.Untried, " ") == "-eio"
		if res.Best.Knobs[0].AtDefault() || untried != r.untried || !untried && len(res.Untried) != 0 || resets != r.resets {
			t.Errorf("%s: knobs %+v untried %q, %d reset runs; want untried %v, %d reset runs\n%s", r.name, res.Best.Knobs, res.Untried, resets, r.untried, r.resets, log.String())
		}
	}
}

// exhaustFixtures are runs that reach every step a budget can cut: ddmin,
// halving, clients and client stop (keeps class); a merge and its retimes;
// knob resets, draw knobs last (swarm); a second un-randomise pass (eio).
// The "... last" ones end with that step (no later step has a candidate), so
// a budget cut there is seen by that step's check alone.
func exhaustFixtures() map[string]func() (Candidate, Test, Options) {
	return map[string]func() (Candidate, Test, Options){
		"keeps class": keepsClassFixture,
		"merge":       mergeFixture,
		"ddmin last": func() (Candidate, Test, Options) {
			p := plan(6)
			for i := range p.Faults {
				p.Faults[i].Kind, p.Faults[i].Dur = host.FKill, 0 // a kill that stays down: no window, no merge
			}
			test := func(c Candidate) ([]string, string, error) {
				if has(c, 1) && has(c, 4) {
					return []string{"log matching"}, c.key(), nil
				}
				return nil, "clean", nil
			}
			return Candidate{Plan: p}, test, Options{}
		},
		"halving last": func() (Candidate, Test, Options) {
			start, test, _ := keepsClassFixture()
			return start, test, Options{Class: "log matching"}
		},
		"clients last": func() (Candidate, Test, Options) {
			start, test, o := keepsClassFixture()
			o.ClientStart = 0
			return start, test, o
		},
		// Two 10ms cuts of node 0 that must cover 2s to 2.015s: neither
		// alone does, their merge (15ms, too short to halve) does.
		"merge last": func() (Candidate, Test, Options) {
			p := &host.Plan{Seed: 1, Faults: []host.FaultEvent{
				{ID: 0, Kind: host.FPartition, Nodes: []int{0}, At: durOf("2s"), Dur: durOf("10ms")},
				{ID: 1, Kind: host.FPartition, Nodes: []int{0}, At: durOf("2.005s"), Dur: durOf("10ms")},
			}}
			test := func(c Candidate) ([]string, string, error) {
				lo, hi := durOf("1h"), host.Dur(0)
				for _, e := range c.Plan.Faults {
					lo, hi = min(lo, e.At), max(hi, e.At+e.Dur)
				}
				if lo <= durOf("2s") && hi >= durOf("2.015s") {
					return []string{"log matching"}, c.key(), nil
				}
				return nil, "clean", nil
			}
			return Candidate{Plan: p}, test, Options{}
		},
		"swarm": func() (Candidate, Test, Options) {
			test := func(c Candidate) ([]string, string, error) {
				if !knob(c, "-enospc").AtDefault() {
					return []string{"store append refused"}, c.key(), nil
				}
				return nil, "clean", nil
			}
			return Candidate{Plan: plan(5), Knobs: swarmKnobs()}, test, Options{}
		},
		"eio": func() (Candidate, Test, Options) { return eioStart(), eioOracle(true), Options{} },
	}
}

// summary is what a budget must not change once it covers the full run.
func summary(r *Result) string {
	return fmt.Sprintf("runs=%d best=%s id=%s steps=%q derived=%q untried=%q exhausted=%v", r.Runs, r.Best.key(), r.ID, r.Steps, r.Derived, r.Untried, r.Exhausted)
}

// Exhausted is set iff the budget is below the runs the unlimited shrink
// makes (N): every budget from 1 to N+1, on every fixture. At N and above
// the result is the unlimited one; below, some step still had a candidate.
func TestShrinkExhausted(t *testing.T) {
	for name, fx := range exhaustFixtures() {
		start, test, o := fx()
		o.Budget = 500
		full, err := Shrink(start, test, o)
		if err != nil {
			t.Fatal(err)
		}
		n := full.Runs
		if full.Exhausted || n < 3 {
			t.Fatalf("%s: unlimited run: %d runs, exhausted %v", name, n, full.Exhausted)
		}
		for b := 1; b <= n+1; b++ {
			start, test, o := fx()
			o.Budget = b
			res, err := Shrink(start, test, o)
			if err != nil {
				t.Fatal(err)
			}
			if res.Exhausted != (b < n) || res.Runs > b {
				t.Errorf("%s: budget %d (unlimited %d runs): exhausted %v, %d runs", name, b, n, res.Exhausted, res.Runs)
			}
			if b >= n && summary(res) != summary(full) {
				t.Errorf("%s: budget %d: %s\nunlimited: %s", name, b, summary(res), summary(full))
			}
		}
	}
}
