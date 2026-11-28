package shard

import (
	"strings"
	"testing"
)

// The WARNING fires above 1% errored and on an empty sweep (fails closed),
// and not at or below 1%.
func TestErroredWarning(t *testing.T) {
	for _, tc := range []struct {
		errored, runs int
		want          string // prefix; "" = no warning
	}{
		{0, 100, ""},
		{1, 100, ""}, // exactly 1%: not over
		{2, 100, "WARNING: 2 of 100 seeds errored (2.0%, over 1%)"},
		{872000, 872000, "WARNING: 872000 of 872000 seeds errored (100.0%"},
		{1, 1, "WARNING: 1 of 1 seeds errored"},
		{0, 0, "WARNING: no seed ran"},
		{0, -1, "WARNING: no seed ran"},
	} {
		got := ErroredWarning(tc.errored, 0, tc.runs)
		if (tc.want == "") != (got == "") || !strings.HasPrefix(got, tc.want) {
			t.Errorf("ErroredWarning(%d, 0, %d) = %q, want prefix %q", tc.errored, tc.runs, got, tc.want)
		}
	}
}
