package nutsdbadapter

import (
	"testing"

	"go.escoza.com/mangosim/checker"
	"go.escoza.com/mangosim/raftguest/scenario"

	"nutsdbadapter/check"
)

// kitInconclusive is the kit-side dimension of TestReadsClean: no reason, or one of
// three reasons the kit sets without a violation (a host bound ended a guest,
// part of the trace did not parse, no workload ran).
var kitInconclusive = []struct {
	name string                // the reason's kind; "" = the kit report carries none
	set  func(*checker.Report) // adds the reason to the kit report; nil = none
}{
	{"", nil},
	{"host bound", func(k *checker.Report) { k.HostBound = []string{"host bound: memcap ended n0"} }},
	{"unreadable", func(k *checker.Report) { k.Unreadable = []string{"client line does not parse: \"CLIENT put ?\""} }},
	{"vacuous", func(k *checker.Report) { k.Vacuous = []string{"no client op ran"} }},
}

// TestReadsClean is the product of {a kit violation, none} x {a kit inconclusive reason
// (host bound, unreadable, vacuous), none} x {an adapter violation, none} x
// {an adapter warning, none} fed to readsClean. The rows with only a warning, or
// only a kit inconclusive reason, are the ones that read clean before: neither
// is a violation, so out.Bad() and OK() alone pass them.
func TestReadsClean(t *testing.T) {
	const warn = "inconclusive: exit line not read (not as the host prints it): \"1.000000000 n0.0 exit 2\""
	viol := checker.NewViolation("restart failure: n0.0 exited with status 2 at 9s")
	for mask := 0; mask < 8; mask++ {
		kit, bad, warned := mask&1 != 0, mask&2 != 0, mask&4 != 0
		for _, inc := range kitInconclusive {
			out := &scenario.Outcome{Report: &checker.Report{}}
			r := &check.Report{}
			if kit {
				out.Report.Violations = []checker.Violation{viol}
			}
			if inc.set != nil {
				inc.set(out.Report)
				if !kit && (out.Bad() || len(out.Report.Inconclusive()) == 0) {
					t.Fatalf("kit %s: Bad()=%v Inconclusive()=%q, want an inconclusive kit report with no violation", inc.name, out.Bad(), out.Report.Inconclusive())
				}
			}
			if bad {
				r.Violations = []checker.Violation{viol}
			}
			if warned {
				r.Warnings = []string{warn}
			}
			want := !kit && inc.set == nil && !bad && !warned
			if got := readsClean(out, r); got != want {
				t.Errorf("kit violation=%v, kit inconclusive=%q, adapter violation=%v, warning=%v: readsClean = %v, want %v", kit, inc.name, bad, warned, got, want)
			}
		}
	}
}
