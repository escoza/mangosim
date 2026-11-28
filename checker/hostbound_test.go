package checker

import (
	"fmt"
	"testing"
)

// Report.Inconclusive lists HostBound last, after the checker's own
// reasons; a report without it lists exactly what it did before. HostBound
// never touches OK: a capped run with a violation is still bad.
func TestInconclusiveHostBound(t *testing.T) {
	for _, c := range []struct {
		r    Report
		want string
	}{
		{Report{}, "[]"},
		{Report{HostBound: []string{}}, "[]"},
		{Report{Unreadable: []string{"u"}, Vacuous: []string{"v"}}, "[u v]"},
		{Report{HostBound: []string{"memory cap: n0.0"}}, "[memory cap: n0.0]"},
		{Report{Unreadable: []string{"u"}, Vacuous: []string{"v"}, HostBound: []string{"memory cap: n0.0", "memory cap: n1.2"}}, "[u v memory cap: n0.0 memory cap: n1.2]"},
	} {
		if got := fmt.Sprint(c.r.Inconclusive()); got != c.want {
			t.Errorf("%+v: Inconclusive() = %s, want %s", c.r, got, c.want)
		}
	}
	r := Report{HostBound: []string{"memory cap: n0.0"}, Violations: []Violation{NewViolation("log matching: x")}}
	if r.OK() {
		t.Error("a capped report with a violation is OK")
	}
}
