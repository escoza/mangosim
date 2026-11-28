package checker

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// vacuousIn fails unless r's Vacuous reasons are exactly want (substrings,
// in order) and every one is also in Warnings and Inconclusive.
func vacuousIn(t *testing.T, r *Report, want ...string) {
	t.Helper()
	if len(r.Vacuous) != len(want) {
		t.Fatalf("Vacuous = %q, want %d reasons %q", r.Vacuous, len(want), want)
	}
	for i, w := range want {
		if !strings.Contains(r.Vacuous[i], w) {
			t.Fatalf("Vacuous[%d] = %q, want it to contain %q", i, r.Vacuous[i], w)
		}
		if !slices.Contains(r.Warnings, r.Vacuous[i]) || !slices.Contains(r.Inconclusive(), r.Vacuous[i]) {
			t.Fatalf("vacuous reason %q missing from Warnings %q or Inconclusive %q", r.Vacuous[i], r.Warnings, r.Inconclusive())
		}
	}
}

// A run whose client issued no op is vacuous, with or without a raft that
// elected and applied: nothing judged a workload.
func TestVacuousNoOps(t *testing.T) {
	h := CmdHash("k0", "0.1")
	r := check(t, line(0.4, "n0.0", "LEADER 2"), line(1.02, "n0.0", "APPLY 5 2 "+h))
	vacuousIn(t, r, VacuousNoOps)
	if r.Ops != 0 || !r.OK() {
		t.Fatalf("no-op run: ops=%d ok=%v, want ops=0 and no violation (vacuous is not a violation)", r.Ops, r.OK())
	}
	vacuousIn(t, check(t), VacuousNoOps) // an empty trace too
}

// Every node exiting 2 at boot (the etcdraft guest given -client-stop):
// ops=0 and one usage reason per node.
func TestVacuousAllUsageExit(t *testing.T) {
	var ls []string
	for i := 0; i < 4; i++ {
		who := fmt.Sprintf("n%d.0", i)
		ls = append(ls, line(0, who, "flag provided but not defined: -client-stop"), hostLine(0, who, "exit 2"))
	}
	vacuousIn(t, check(t, ls...), VacuousNoOps, "n0.0 exited 2 at 0s", "n1.0 exited 2", "n2.0 exited 2", "n3.0 exited 2")
}

// One server exiting 2 before the first op makes a run with ops vacuous:
// the cluster the workload ran on was not the one configured.
func TestVacuousUsageExitBeforeFirstOp(t *testing.T) {
	r := check(t, append([]string{hostLine(0.001, "n2.0", "exit 2")}, base()...)...)
	vacuousIn(t, r, "n2.0 exited 2 at 1ms, before the first client op")
	if r.Ops != 2 {
		t.Fatalf("ops=%d, want 2", r.Ops)
	}
	// At the first op's own invocation time (1.0s) is still before it ran.
	vacuousIn(t, check(t, append(base(), hostLine(1.0, "n2.0", "exit 2"))...), "n2.0 exited 2 at 1s")
}

// An exit 2 whose time does not parse cannot show it came after the first
// op: it counts as before, so the run stays vacuous, and the reason quotes
// the time raw (#513 review round 9 B2). The control is the same exit at a
// time that parses, after the first op: not vacuous.
func TestVacuousUnparsedExitTime(t *testing.T) {
	if r := check(t, append(base(), hostLine(1.05, "n1.0", "exit 2"))...); len(r.Vacuous) != 0 {
		t.Fatalf("control: Vacuous = %q, want none", r.Vacuous)
	}
	vacuousIn(t, check(t, append(base(), "1.050000000x n1.0  exit 2")...), "n1.0 exited 2 at 1.050000000x, before the first client op")
}

// The adversarial false-positive pass: runs with a workload that must not
// be called vacuous.
func TestVacuousSilent(t *testing.T) {
	cases := map[string][]string{
		"clean":                         base(),
		"exit 2 after the first op":     append(base(), hostLine(1.05, "n1.0", "exit 2")),
		"restarted node exits 2 later":  append(base(), hostLine(1.1, "n2.0", "KILL"), hostLine(1.1, "n2.0", "exit 137"), hostLine(1.15, "n2.1", "exit 2")),
		"killed at boot (exit 137)":     append([]string{hostLine(0.1, "n2.0", "exit 137")}, base()...),
		"exit 1 at boot":                append([]string{hostLine(0.1, "n3.1", "exit 1")}, base()...),
		"guest prints exit 2":           append([]string{line(0, "n0.0", "exit 2")}, base()...),
		"host line with more fields":    append([]string{hostLine(0, "n0.0", "exit 2 now")}, base()...),
		"exit 2 of a non-node":          append([]string{hostLine(0, "sim", "exit 2")}, base()...),
		"client exits 0 after its ops":  append(base(), hostLine(1.3, "n3.0", "exit 0")),
		"servers exit 0 (clean finish)": append(base(), hostLine(1.3, "n0.0", "exit 0")),
	}
	for name, ls := range cases {
		if r := check(t, ls...); len(r.Vacuous) != 0 {
			t.Errorf("%s: Vacuous = %q, want none", name, r.Vacuous)
		}
	}
}
