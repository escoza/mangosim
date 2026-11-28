package pebble

import (
	"reflect"
	"testing"
)

// warnClasses is pinned on warning lines: the distinct classes in
// first-occurrence order, without "vacuous run" (the old classes() dropped
// it: a run that did nothing is no bug class), read from plain lines
// (checker.Class, the text before the first colon). The rows are not
// palindromes, so a reversed walk or a reversed append cannot pass.
func TestWarnClasses(t *testing.T) {
	for _, c := range []struct {
		name string   // row name
		warn []string // warning lines, in run order
		want []string // distinct classes, first-occurrence order, no "vacuous run"
	}{
		{"repeat within a class", []string{"a: x", "a: y", "b: z"}, []string{"a", "b"}},
		{"non-palindromic order", []string{"b: z", "a: x", "c: w", "a: y"}, []string{"b", "a", "c"}},
		{"vacuous run dropped", []string{"vacuous run: no seed ran", "a: x"}, []string{"a"}},
		{"only vacuous run", []string{"vacuous run: no seed ran"}, nil},
	} {
		if got := warnClasses(c.warn); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: warnClasses(%q) = %q, want %q", c.name, c.warn, got, c.want)
		}
	}
}
