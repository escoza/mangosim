package main

import (
	"errors"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/shrink"
)

// A knob the budget did not reach on shrink's second un-randomise pass is
// printed under "not tried", never under "needed" (plan hunt-fixes-1125
// R4). The oracle needs fault 1 and -eio, unless fault 0 is gone: the start
// plan needs -eio, the shrunk one does not.
func TestUnrandomisedLineStarvedKnob(t *testing.T) {
	test := func(c shrink.Candidate) ([]string, string, error) {
		has := map[int]bool{}
		for _, e := range c.Plan.Faults {
			has[e.ID] = true
		}
		if has[1] && (!c.Knobs[0].AtDefault() || !has[0]) {
			return []string{"log matching"}, "bug", nil
		}
		return nil, "clean", nil
	}
	start := func() shrink.Candidate {
		p := &host.Plan{Format: host.PlanFormat, Version: host.PlanVersion, Seed: 1}
		for i := 0; i < 3; i++ {
			p.Faults = append(p.Faults, host.FaultEvent{ID: i, At: host.Dur(time.Duration(i+2) * time.Second), Kind: host.FPartition, Nodes: []int{i}, Dur: host.Dur(2 * time.Second)})
		}
		return shrink.Candidate{Plan: p, Knobs: []shrink.Knob{{Flag: "-eio", Value: "0.01"}}}
	}
	full, err := shrink.Shrink(start(), test, shrink.Options{Budget: 200})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range []struct {
		budget int
		want   string
	}{
		{full.Runs - 1, "un-randomised: none; not tried: -eio 0.01"},
		{full.Runs, "un-randomised: -eio 0.01 -> default"},
	} {
		res, err := shrink.Shrink(start(), test, shrink.Options{Budget: r.budget})
		if err != nil {
			t.Fatal(err)
		}
		if got := unrandomisedLine(start().Knobs, res); got != r.want || strings.Contains(got, "needed") {
			t.Errorf("budget %d (full run %d, steps %q): %q, want %q", r.budget, full.Runs, res.Steps, got, r.want)
		}
	}
}

// A knob whose every reset run errored (shrinkRun1's test returns an error
// for a run stopped by -seed-timeout or the night's deadline) judged
// nothing: it prints under "not tried", never under "needed".
func TestUnrandomisedLineErroredReset(t *testing.T) {
	knobs := []shrink.Knob{{Flag: "-eio", Value: "0.01"}}
	start := shrink.Candidate{
		Plan:  &host.Plan{Seed: 1, Faults: []host.FaultEvent{{ID: 1, Kind: host.FPause, Nodes: []int{0}, At: host.Dur(time.Second), Dur: host.Dur(time.Second)}}},
		Knobs: knobs,
	}
	resets := 0
	test := func(c shrink.Candidate) ([]string, string, error) {
		if c.Knobs[0].AtDefault() {
			resets++
			return nil, "", errors.New("timeout: stopped after 1s of wall time, counted as not reproduced: " + host.ErrStopped.Error())
		}
		if len(c.Plan.Faults) == 0 {
			return nil, "clean", nil
		}
		return []string{"log matching"}, "bug", nil
	}
	res, err := shrink.Shrink(start, test, shrink.Options{Budget: 20})
	if err != nil {
		t.Fatal(err)
	}
	const want = "un-randomised: none; not tried: -eio 0.01"
	if got := unrandomisedLine(knobs, res); resets == 0 || got != want {
		t.Errorf("%d reset runs, all errored: %q, want %q (untried %q)", resets, got, want, res.Untried)
	}
}
