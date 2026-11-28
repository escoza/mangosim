// Package targetstest lets a test add entries to the targets registry for
// its own duration: the one owner of targets.All in tests (R7). See SPEC.md.
package targetstest

import (
	"testing"

	"go.escoza.com/mangosim/sim"
	"go.escoza.com/mangosim/targets"
)

// swapped is true while a With call's table is in place, so a second With
// before the first one's cleanup is refused (tests run serially, R27).
var swapped bool

// With appends extra to targets.All until t ends, then restores the table
// it found. It refuses (t.Fatal) a call while another With is in place, an
// empty extra, and an entry whose name is empty or already registered (a
// test entry never shadows a real one).
func With(t testing.TB, extra ...sim.Target) {
	t.Helper()
	if swapped {
		t.Fatal("targetstest.With: the registry is already swapped by an earlier With that has not been cleaned up")
		return
	}
	if len(extra) == 0 {
		t.Fatal("targetstest.With: no target to add")
		return
	}
	saved := targets.All
	all := append([]sim.Target{}, saved...)
	for _, e := range extra {
		if e.Name == "" {
			t.Fatal("targetstest.With: an entry has no Name")
			return
		}
		for _, have := range all {
			if have.Name == e.Name {
				t.Fatalf("targetstest.With: target %q is already registered", e.Name)
				return
			}
		}
		all = append(all, e)
	}
	targets.All, swapped = all, true
	t.Cleanup(func() { targets.All, swapped = saved, false })
}
