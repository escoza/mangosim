package targetstest

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"go.escoza.com/mangosim/sim"
	"go.escoza.com/mangosim/targets"
)

// fakeTB records With's refusals and cleanups instead of ending the test, so
// the refusals can be asserted.
type fakeTB struct {
	// TB is the real test, for the methods With does not call.
	testing.TB
	// fatal is the message of the first Fatal or Fatalf; "" = none.
	fatal string
	// cleanups are the registered cleanup functions, in registration order.
	cleanups []func()
}

func (f *fakeTB) Helper() {}
func (f *fakeTB) Fatal(a ...any) {
	if f.fatal == "" {
		f.fatal = fmt.Sprint(a...)
	}
}
func (f *fakeTB) Fatalf(format string, a ...any) { f.Fatal(fmt.Sprintf(format, a...)) }
func (f *fakeTB) Cleanup(fn func())              { f.cleanups = append(f.cleanups, fn) }
func (f *fakeTB) cleanup() {
	for i := len(f.cleanups) - 1; i >= 0; i-- {
		f.cleanups[i]()
	}
}

// With adds the entry for the test's duration and restores the table it
// found; it refuses a nested call, an empty call, an unnamed entry and a
// name already registered, leaving the table as it was.
func TestWith(t *testing.T) {
	before := targets.Names()
	f := &fakeTB{TB: t}
	With(f, sim.Target{Name: "zz-a"})
	if f.fatal != "" {
		t.Fatalf("With refused a new entry: %s", f.fatal)
	}
	if _, err := targets.Lookup("zz-a"); err != nil {
		t.Fatalf("the added entry does not resolve: %v", err)
	}
	nested := &fakeTB{TB: t}
	With(nested, sim.Target{Name: "zz-b"})
	if !strings.Contains(nested.fatal, "already swapped") || len(nested.cleanups) != 0 {
		t.Errorf("nested With: fatal %q, %d cleanups; want an already-swapped refusal and none", nested.fatal, len(nested.cleanups))
	}
	f.cleanup()
	if got := targets.Names(); !slices.Equal(got, before) {
		t.Fatalf("after cleanup Names() = %v, want %v", got, before)
	}
	for _, c := range []struct {
		name  string
		extra []sim.Target
		want  string
	}{
		{"empty", nil, "no target to add"},
		{"unnamed", []sim.Target{{}}, "has no Name"},
		{"registered", []sim.Target{{Name: before[0]}}, "already registered"},
		{"twice", []sim.Target{{Name: "zz-c"}, {Name: "zz-c"}}, "already registered"},
	} {
		r := &fakeTB{TB: t}
		With(r, c.extra...)
		if !strings.Contains(r.fatal, c.want) || len(r.cleanups) != 0 {
			t.Errorf("%s: fatal %q, %d cleanups; want %q and none", c.name, r.fatal, len(r.cleanups), c.want)
		}
		if got := targets.Names(); !slices.Equal(got, before) {
			t.Errorf("%s: the refused call changed Names() to %v", c.name, got)
		}
	}
	// The refusals left no swap in place: a fresh With is accepted.
	g := &fakeTB{TB: t}
	With(g, sim.Target{Name: "zz-d"})
	if g.fatal != "" {
		t.Errorf("With after the refusals: %s", g.fatal)
	}
	g.cleanup()
}
