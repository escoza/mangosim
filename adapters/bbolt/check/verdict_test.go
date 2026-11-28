package check

import (
	"slices"
	"strings"
	"testing"

	"go.escoza.com/mangosim/checker"
)

// readsClean reads a report as a clean run: no violation and no warning. An
// inconclusive run (no violation, but a warning) was not fully checked, so it
// is not a pass. TestExits's "" rows read their report through here.
func readsClean(r *Report) bool { return r.OK() && !r.Inconclusive() }

// refused and refused2 are exit lines the host never prints (no pad before the
// status): Check reads each as one warning, so the run is inconclusive.
const (
	refused  = "1.000000000 n0.0 exit 2\n"
	refused2 = "1.000000000 n1.0 exit 3\n"
)

// TestVerdictRows is the product of {a violation, none} x {0, 1, 2 warnings},
// each cell built by Check on a trace. No violation and no warning reads ok; a
// warning alone is inconclusive and reads nowhere as clean; a violation wins
// over a warning (not inconclusive); the count of warnings does not matter.
func TestVerdictRows(t *testing.T) {
	base := clean().exit(0, 137).bytes()
	crash := clean().exit(0, 2).bytes() // a server that exited 2: one restart failure
	for _, tc := range []struct {
		name       string
		tr         []byte
		violations int // the violations the report must name
		warnings   int // the warnings the report must carry
	}{
		{"no violation, no warning", base, 0, 0},
		{"no violation, one warning", append(slices.Clone(base), refused...), 0, 1},
		{"no violation, two warnings", append(slices.Clone(base), refused+refused2...), 0, 2},
		{"a violation, no warning", crash, 1, 0},
		{"a violation and one warning", append(slices.Clone(crash), refused...), 1, 1},
		{"a violation and two warnings", append(slices.Clone(crash), refused+refused2...), 1, 2},
	} {
		r := Check(tc.tr, Config{})
		if len(r.Violations) != tc.violations || len(r.Warnings) != tc.warnings {
			t.Errorf("%s: %d violation(s) and %d warning(s), want %d and %d: %v / %v", tc.name,
				len(r.Violations), len(r.Warnings), tc.violations, tc.warnings, checker.Texts(r.Violations), r.Warnings)
			continue
		}
		if r.OK() != (tc.violations == 0) {
			t.Errorf("%s: OK() = %v, want %v", tc.name, r.OK(), tc.violations == 0)
		}
		wantInconclusive := tc.violations == 0 && tc.warnings > 0
		if r.Inconclusive() != wantInconclusive {
			t.Errorf("%s: Inconclusive() = %v, want %v", tc.name, r.Inconclusive(), wantInconclusive)
		}
		if wantClean := tc.violations == 0 && tc.warnings == 0; readsClean(r) != wantClean {
			t.Errorf("%s: readsClean = %v, want %v", tc.name, readsClean(r), wantClean)
		}
		want := ": ok"
		switch {
		case tc.violations > 0:
			want = "violation(s): " // and never INCONCLUSIVE: the violation wins
			if strings.Contains(r.Summary(), "INCONCLUSIVE") {
				t.Errorf("%s: Summary() prints INCONCLUSIVE over a violation: %q", tc.name, r.Summary())
			}
		case tc.warnings > 0:
			want = ": INCONCLUSIVE: " + r.Warnings[0]
		}
		if s := r.Summary(); !strings.Contains(s, want) {
			t.Errorf("%s: Summary() = %q, want it to print %q", tc.name, s, want)
		}
	}
}
