package harness

import (
	"strings"
	"testing"

	"go.escoza.com/mangosim/checker"
	"go.escoza.com/mangosim/raftguest/scenario"

	"badgeradapter/check"
)

// WantUndecided decides a verdict (a stopped run must be bad with exactly the
// dump-undecided marker), so each failure path has a case, and the deciding
// element sits first, in the middle and last of the violation list (harness
// checklist items 14 and 16).
func TestUndecidedProblem(t *testing.T) {
	const marker = `ack-without-effect: "dump-undecided" (scope "harness") acknowledged`
	const other = `ack-without-effect: "k7" (scope "badger") acknowledged`
	const lin = "linearizability: no order"
	cases := []struct {
		name string
		viol []string
		want string // "" = accepted, else a substring of the problem
	}{
		{"ok verdict", nil, "kit verdict is ok"},
		{"marker only", []string{marker}, ""},
		{"marker among other classes (first)", []string{marker, lin, lin}, ""},
		{"marker among other classes (middle)", []string{lin, marker, lin}, ""},
		{"marker among other classes (last)", []string{lin, lin, marker}, ""},
		{"other ack only", []string{other}, "not the dump-undecided marker"},
		{"other ack first", []string{other, lin, marker}, "not the dump-undecided marker"},
		{"other ack middle", []string{lin, other, lin, marker}, "not the dump-undecided marker"},
		{"other ack last", []string{marker, lin, other}, "not the dump-undecided marker"},
		{"no ack violation at all", []string{lin}, "0 ack-without-effect"},
		{"two markers", []string{marker, lin, marker}, "2 ack-without-effect"},
		{"marker id with another scope", []string{`ack-without-effect: "dump-undecided" (scope "badger") acknowledged`}, "not the dump-undecided marker"},
		{"marker id with a suffix", []string{`ack-without-effect: "dump-undecided-2" (scope "harness") acknowledged`}, "not the dump-undecided marker"},
	}
	for _, c := range cases {
		var vs []checker.Violation
		for _, l := range c.viol {
			vs = append(vs, checker.NewViolation(l))
		}
		out := &scenario.Outcome{Report: &checker.Report{Violations: vs}}
		got := undecidedProblem(out)
		if c.want == "" && got != "" || c.want != "" && !strings.Contains(got, c.want) {
			t.Errorf("%s: problem %q, want %q", c.name, got, c.want)
		}
	}
}

// kitInconclusive is the kit-side dimension of TestClean: no reason, or one of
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

// TestClean is the product of {a kit violation, none} x {a kit inconclusive reason
// (host bound, unreadable, vacuous), none} x {an adapter violation, none} x
// {an adapter warning, none} fed to Clean. The rows with only a warning, or
// only a kit inconclusive reason, are the ones that read clean before: neither
// is a violation, so out.Bad() and OK() alone pass them.
func TestClean(t *testing.T) {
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
			if got := Clean(out, r); got != want {
				t.Errorf("kit violation=%v, kit inconclusive=%q, adapter violation=%v, warning=%v: Clean = %v, want %v", kit, inc.name, bad, warned, got, want)
			}
		}
	}
}
