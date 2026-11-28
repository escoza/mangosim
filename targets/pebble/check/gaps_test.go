package check

// Tests for statement blocks no test covered (found by `go tool cover -func`
// on the three files of this package, 2026-11-19): each test pins exactly
// what the block's own comment says, and each has a planted mutant in the PR
// body that it fails on.

import (
	"strings"
	"testing"

	"go.escoza.com/mangosim/checker"
)

// Summary's verdict word (check.go:146-156) was reached by no test: it only
// ran inside t.Fatalf messages, which a passing test never prints. Three
// branches decide the run line's verdict: "ok", the violation count with the
// classes in first-occurrence order, or "INCONCLUSIVE: " with the first
// warning. The violation texts are Check's own, so the classes are the real
// ones of the Classes table.
func TestSummaryVerdictWord(t *testing.T) {
	vacuous := checker.Violationsf("vacuous run: the client never printed CLIENT DONE (workload did not run to its end)")
	unmatched := checker.Violationsf("harness-incomplete: the client reports %d acked writes but the trace records %d", 3, 2)
	inconclusive := "inconclusive: the last server incarnation died in pebble.Open's teardown (open-teardown-panic) and was not restarted before the dump; durability of the 3 acked writes was not observed"
	for _, tc := range []struct {
		name string
		r    Report
		want string // the summary line's suffix: the verdict word
	}{
		{"clean", Report{}, ": ok"},
		{"the violation count is raw, the class list deduped",
			Report{Violations: []checker.Violation{vacuous, unmatched, vacuous}},
			": 3 violation(s): vacuous run, harness-incomplete"},
		{"warning only", Report{Warnings: []string{inconclusive, "second"}},
			": INCONCLUSIVE: " + inconclusive},
	} {
		if got := tc.r.Summary(); !strings.HasSuffix(got, tc.want) {
			t.Errorf("%s: Summary = %q, want it to end in %q", tc.name, got, tc.want)
		}
	}
}

// markerCause's ENOSPC arm (check.go:431-432), whose doc pins "the panic text
// is the errno text of kind k": the Marker.Move fail-stop of the EIO record
// (seed 1134, pinned by TestRealMarkerMovePanicIsFailStop) with both the
// injected fault and the panic text moved to ENOSPC is excused as that
// fail-stop too — the enospc errno text of the guest's errtext line, not only
// the eio one, names the fault kind that excuses the panic.
func TestRealMarkerMoveEnospcPanicIsFailStop(t *testing.T) {
	tr := mutate(load(t, "marker-move-eio-seed1134.txt.gz"), func(l string) []string {
		switch {
		case strings.Contains(l, "n0.1  disk: EIO fsync ino=2"):
			return []string{at(l) + " n0.1  disk: ENOSPC fsync ino=2"}
		case strings.Contains(l, "n0.1  | panic: sync /data: input/output error"):
			return []string{at(l) + " n0.1  | panic: sync /data: no space left on device"}
		}
		return []string{l}
	})
	r := Check(tr, Config{Servers: 1})
	if !r.OK() || r.Stats.FailStops != 1 || hasClass(r, "open-teardown-panic") {
		t.Fatalf("want the ENOSPC Marker.Move panic counted as one excused fail-stop and the run clean: %s %v", r.Summary(), r.Violations)
	}
}

// namesFailedSync's no-split guard (check.go:724-727), whose doc pins "a body
// with none has no verb/path split at all" and "neither is a body that ends
// at the verb ('... sync'), which names no file": a FAILSTOP body whose rest,
// past the errno and the ": ", holds no space names no file, so it is not a
// failed fsync and the exit it reports is not excused as one. The errno is
// started()'s eio errtext, as in TestLateSyncStopTextProperty.
func TestNamesFailedSyncEndsAtVerb(t *testing.T) {
	const errno = "input/output error"
	for _, body := range []string{
		// the verb alone: the doc's "... sync"
		"sync: " + errno,
		// any other lone word is no verb/path split either
		"quit: " + errno,
	} {
		if namesFailedSync(body, errno) {
			t.Errorf("%q: a body that ends at the verb names no file, so no failed fsync", body)
		}
	}
}
