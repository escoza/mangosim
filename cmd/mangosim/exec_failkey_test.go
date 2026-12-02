package main

import (
	"testing"

	"go.escoza.com/mangosim/checker"
)

// failKey is the class mangosim shrink -exec keeps, so two runs that fail
// different assertions, or panic differently, must key apart, and two runs
// of the same failure must key alike (plan hunt-fixes-1125 R3).
func TestFailKeyDistinguishesAssertions(t *testing.T) {
	fail := func(lines ...string) outcome { return outcome{Class: clsFail, Out: newGuestOut(lines)} }
	run := "=== RUN   TestX"
	verdict := execVerdictMarker + "--- FAIL: TestX (0.01s)"
	nilDeref := "panic: runtime error: invalid memory address or nil pointer dereference [recovered]"
	index := "panic: runtime error: index out of range [5] with length 3 [recovered]"
	pairs := []struct {
		name  string
		a, b  outcome
		equal bool
	}{
		{"assertions at :10 and :11, both log at :12",
			fail(run, "    x_test.go:10: replica count: got 2, want 3", "    x_test.go:12: checked 3 replicas", verdict),
			fail(run, "    x_test.go:11: data lost: key k7 missing", "    x_test.go:12: checked 3 replicas", verdict), false},
		{"the same lines, other repeat counts",
			fail(run, "    x_test.go:10: a", "    x_test.go:12: b", verdict),
			fail(run, "    x_test.go:12: b", "    x_test.go:10: a", "    x_test.go:12: b", "    x_test.go:10: c", verdict), true},
		{"two different panics",
			fail(run, verdict, nilDeref),
			fail(run, verdict, index), false},
		{"the same panic, another goroutine number",
			fail(run, verdict, "panic: worker stuck in goroutine 7 [recovered]"),
			fail(run, verdict, "panic: worker stuck in goroutine 19 [recovered]"), true},
		{"the same panic, other addresses",
			fail(run, verdict, "panic: bad node 0xc000012340 [recovered]"),
			fail(run, verdict, "panic: bad node 0xc0000a8f00 [recovered]"), true},
		{"only the first panic line counts",
			fail(run, verdict, nilDeref, "\tpanic: runtime error: index out of range [recovered]", index),
			fail(run, verdict, nilDeref), true},
		{"a location after --- FAIL does not count",
			fail(run, "    x_test.go:10: a", verdict, "    x_test.go:40: late"),
			fail(run, "    x_test.go:10: a", verdict), true},
		{"a location before === RUN does not count",
			fail("    x_test.go:3: init", run, "    x_test.go:10: a", verdict),
			fail(run, "    x_test.go:10: a", verdict), true},
		{"a panic line before === RUN does not count",
			fail("panic: printed by init", run, "    x_test.go:10: a", verdict),
			fail(run, "    x_test.go:10: a", verdict), true},
		{"the same locations with and without a panic",
			fail(run, "    x_test.go:10: a", verdict),
			fail(run, "    x_test.go:10: a", verdict, nilDeref), false},
		{"a non-fail class is the class alone",
			outcome{Class: clsTimeout, Out: newGuestOut([]string{run, "    x_test.go:10: a"})},
			outcome{Class: clsTimeout, Out: newGuestOut([]string{run, "    x_test.go:11: b", nilDeref})}, true},
	}
	for _, p := range pairs {
		ka, kb := failKey("TestX", p.a), failKey("TestX", p.b)
		if (ka == kb) != p.equal {
			t.Errorf("%s: keys %q and %q, want equal=%v", p.name, ka, kb, p.equal)
		}
		// A key must never be a ClassIs prefix match of a different one,
		// or the shrinker keeps the other failure.
		if !p.equal && (checker.ClassIs(ka, kb) || checker.ClassIs(kb, ka)) {
			t.Errorf("%s: keys %q and %q match as classes", p.name, ka, kb)
		}
	}
	exact := []struct {
		name string
		oc   outcome
		want string
	}{
		{"one location", fail(run, "    x_test.go:10: a", verdict), "fail (x_test.go:10)"},
		{"locations sorted, each once", fail(run, "    x_test.go:12: b", "    x_test.go:10: a", "    x_test.go:12: b", verdict),
			"fail (x_test.go:10, x_test.go:12)"},
		{"no location and no panic", fail(run, verdict), "fail"},
		{"nothing at all", fail(), "fail"},
		{"from the first === RUN (-test.count 2, the first run passed)",
			fail(run, "    x_test.go:11: b", execVerdictMarker+"--- PASS: TestX (0.01s)", run, "    x_test.go:10: a", verdict),
			"fail (x_test.go:10, x_test.go:11)"},
		{"no === RUN line: from the first line", fail("    x_test.go:10: a", verdict), "fail (x_test.go:10)"},
		{"panic only", fail(run, verdict, "panic: node 0xc000012340 in goroutine 7 [recovered]"),
			"fail (panic: node 0x? in goroutine ? [recovered])"},
		{"locations and a panic", fail(run, "    x_test.go:10: a", verdict, nilDeref),
			"fail (x_test.go:10; " + nilDeref + ")"},
		{"a non-fail class", outcome{Class: clsTimeout, Out: newGuestOut([]string{run, "    x_test.go:10: a"})}, clsTimeout},
	}
	for _, e := range exact {
		if got := failKey("TestX", e.oc); got != e.want {
			t.Errorf("%s: key %q, want %q", e.name, got, e.want)
		}
	}
}
