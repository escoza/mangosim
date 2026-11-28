package main

import "testing"

func TestShownSeed(t *testing.T) {
	recs := func(cs ...string) []execRecord {
		var r []execRecord
		for _, c := range cs {
			r = append(r, execRecord{Class: c})
		}
		return r
	}
	for _, c := range []struct {
		classes []string
		want    int
	}{
		{nil, -1},
		{[]string{clsPass, clsPass}, 0},
		{[]string{clsPass, clsFail, clsFail}, 1},
		{[]string{clsPass, clsFaultFail, clsFail}, 2},
		{[]string{clsPass, clsTimeout, clsFaultFail}, 2},
		{[]string{clsInconclusive, clsTimeout}, 1},
		{[]string{clsUnsupported, clsInconclusive}, 1},
		{[]string{clsPass, clsUnsupported}, 1},
		// internal shows first: a failure of mangosim outranks a fail of the test
		{[]string{clsPass, clsFail, clsInternal}, 2},
		{[]string{clsFail, clsInternal}, 1},
		{[]string{clsInternal, clsFail}, 0},
		{[]string{clsPass, "bogus"}, 1}, // an unknown class is shown, not hidden behind a pass
	} {
		if got := shownSeed(recs(c.classes...)); got != c.want {
			t.Errorf("shownSeed(%v) = %d, want %d", c.classes, got, c.want)
		}
	}
}

func TestReplayExecExit(t *testing.T) {
	for _, c := range []struct {
		class string
		want  int
	}{
		{clsPass, 0}, {clsFail, 1}, {clsFaultFail, 1}, {clsTimeout, 1},
		{clsInconclusive, 3}, {clsUnsupported, 3},
		{"", 3}, {"bogus", 3}, // unknown: never "reproduced", never a pass
	} {
		if got, _ := replayExecExit(c.class); got != c.want {
			t.Errorf("replayExecExit(%q) = %d, want %d", c.class, got, c.want)
		}
	}
}
