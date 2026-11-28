package shrink

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/host"
)

func plan(n int) *host.Plan {
	p := &host.Plan{Format: host.PlanFormat, Version: host.PlanVersion, Seed: 1}
	for i := 0; i < n; i++ {
		p.Faults = append(p.Faults, host.FaultEvent{ID: i, At: host.Dur(time.Duration(i+2) * time.Second), Kind: host.FPartition,
			Nodes: []int{i % 3}, Dur: host.Dur(2 * time.Second)})
	}
	return p
}

func has(c Candidate, id int) bool {
	for _, e := range c.Plan.Faults {
		if e.ID == id {
			return true
		}
	}
	return false
}

// The bug needs faults 1 and 4 together; fault 1 alone gives a different
// class ("election safety"), and so does a run without fault 4's window
// being long enough. The shrinker must keep exactly {1, 4}, never accept the
// smaller plan {1} that fails differently, and stay in budget.
func TestShrinkKeepsClass(t *testing.T) {
	runs := 0
	test := func(c Candidate) ([]string, string, error) {
		runs++
		switch {
		case has(c, 1) && has(c, 4):
			for _, e := range c.Plan.Faults {
				if e.ID == 4 && e.Dur.D() < 500*time.Millisecond {
					return []string{"election safety"}, "short", nil
				}
			}
			if c.Workload.Clients == 1 {
				return nil, "clean", nil // needs 2 clients
			}
			if c.Workload.ClientStop != 0 && c.Workload.ClientStop < 9*time.Second {
				return nil, "clean", nil
			}
			return []string{"linearizability", "log matching (stored entries)"}, "bug", nil
		case has(c, 1):
			return []string{"election safety"}, "other", nil
		}
		return nil, "clean", nil
	}
	var log strings.Builder
	r, err := Shrink(Candidate{Plan: plan(6)}, test, Options{Class: "log matching", Budget: 50, Clients: 3,
		ClientStart: 2 * time.Second, ClientStop: 16 * time.Second, Log: &log})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%s", log.String())
	if len(r.Best.Plan.Faults) != 2 || !has(r.Best, 1) || !has(r.Best, 4) {
		t.Fatalf("best plan %v", r.Best.Plan.Faults)
	}
	if r.Runs > 50 || runs != r.Runs {
		t.Fatalf("runs %d (counted %d)", r.Runs, runs)
	}
	for _, e := range r.Best.Plan.Faults {
		if e.ID == 4 && (e.Dur.D() < 500*time.Millisecond || e.Dur.D() > time.Second) {
			t.Fatalf("fault 4 window %v: not shortened to the edge", e.Dur)
		}
		if e.ID == 1 && e.Dur.D() != 250*time.Millisecond {
			t.Fatalf("fault 1 window %v, want 3 halvings to 250ms", e.Dur)
		}
	}
	if r.Best.Workload.Clients != 2 || r.Best.Workload.ClientStop < 9*time.Second || r.Best.Workload.ClientStop > 10*time.Second {
		t.Fatalf("workload %+v", r.Best.Workload)
	}
	if r.ID != "bug" {
		t.Fatalf("best run id %q", r.ID)
	}
}

// A class that is not in the original run is an error, and so is a clean run.
func TestShrinkNeedsTheClass(t *testing.T) {
	test := func(c Candidate) ([]string, string, error) { return []string{"election safety"}, "", nil }
	if _, err := Shrink(Candidate{Plan: plan(3)}, test, Options{Class: "log matching"}); err == nil {
		t.Fatal("accepted a start without the class")
	}
	clean := func(c Candidate) ([]string, string, error) { return nil, "", nil }
	if _, err := Shrink(Candidate{Plan: plan(3)}, clean, Options{}); err == nil {
		t.Fatal("accepted a clean start")
	}
	// Default class is the original's first class.
	r, err := Shrink(Candidate{Plan: plan(3)}, test, Options{})
	if err != nil || r.Class != "election safety" || len(r.Best.Plan.Faults) != 0 {
		t.Fatalf("%v %+v", err, r)
	}
}

// The budget is a hard cap.
func TestShrinkBudget(t *testing.T) {
	n := 0
	test := func(c Candidate) ([]string, string, error) {
		n++
		if len(c.Plan.Faults) == 20 {
			return []string{"x"}, fmt.Sprint(n), nil
		}
		return nil, "", nil
	}
	r, err := Shrink(Candidate{Plan: plan(20)}, test, Options{Budget: 7})
	if err != nil || r.Runs != 7 || n != 7 || len(r.Best.Plan.Faults) != 20 {
		t.Fatalf("%v runs=%d n=%d faults=%d", err, r.Runs, n, len(r.Best.Plan.Faults))
	}
}

// A 1-minimal plan of two overlapping leader isolations plus a pause: no
// single fault can go, but one isolation covering both windows can, once the
// pause moves 150ms earlier. A pause and a kill never merge.
func TestShrinkMergeRetime(t *testing.T) {
	s := func(v string) host.Dur { d, _ := time.ParseDuration(v); return host.Dur(d) }
	p := &host.Plan{Format: host.PlanFormat, Version: host.PlanVersion, Seed: 1, Faults: []host.FaultEvent{
		{ID: 5, At: s("2s"), Kind: host.FIsolate, Dur: s("1s")},
		{ID: 4, At: s("2.5s"), Kind: host.FIsolate, Dur: s("1.5s"), OneWay: true},
		{ID: 3, At: s("6s"), Kind: host.FPause, Nodes: []int{2}, Dur: s("1s")},
		{ID: 1, At: s("7s"), Kind: host.FKill, Nodes: []int{2}, Dur: s("1s")},
	}}
	test := func(c Candidate) ([]string, string, error) {
		var iso []host.FaultEvent
		var pause *host.FaultEvent
		for i, e := range c.Plan.Faults {
			switch e.Kind {
			case host.FIsolate:
				iso = append(iso, e)
			case host.FPause:
				pause = &c.Plan.Faults[i]
			}
		}
		if pause == nil || pause.Dur != s("1s") {
			return nil, "", nil
		}
		if len(iso) == 2 && pause.At == s("6s") {
			return []string{"log matching (stored entries)"}, "orig", nil
		}
		if len(iso) == 1 && iso[0].At == s("2s") && iso[0].Dur == s("2s") && !iso[0].OneWay && iso[0].ID == 4 && pause.At == s("5.85s") {
			return []string{"log matching (stored entries)"}, "merged", nil
		}
		return []string{"linearizability"}, "other", nil
	}
	var log strings.Builder
	r, err := Shrink(Candidate{Plan: p}, test, Options{Budget: 50, Log: &log})
	t.Logf("%s", log.String())
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Best.Plan.Faults) != 2 || r.ID != "merged" || r.Runs > 50 {
		t.Fatalf("best %v id=%s runs=%d", r.Best.Plan.Faults, r.ID, r.Runs)
	}
	if len(r.Derived) != 1 || !strings.Contains(r.Derived[0], "merge faults 5+4") || !strings.Contains(r.Derived[0], "fault 3 moved -150ms") {
		t.Fatalf("derived %q", r.Derived)
	}
	// -merge=false: a subset, so the 1-minimal 3 faults.
	r2, err := Shrink(Candidate{Plan: p}, test, Options{Budget: 50, NoMerge: true})
	if err != nil || len(r2.Best.Plan.Faults) != 3 || len(r2.Derived) != 0 || r2.ID != "orig" {
		t.Fatalf("NoMerge: %v %v %q %s", err, r2.Best.Plan.Faults, r2.Derived, r2.ID)
	}
	if _, ok := merge(p.Faults[2], p.Faults[3]); ok {
		t.Fatal("merged a pause with a kill")
	}
	if _, ok := merge(p.Faults[3], host.FaultEvent{Kind: host.FKill, Nodes: []int{2}}); ok {
		t.Fatal("merged two point faults")
	}
}
