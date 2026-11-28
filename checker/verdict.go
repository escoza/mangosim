package checker

import (
	"fmt"
	"strings"
)

// Verdict is the judgement of one seed, the closed set of seed-line forms.
// The order is the precedence: a seed with violations is VerdictBad whatever
// else it shows; a harness error outranks an inconclusive reason, since a
// run the harness spoiled says nothing about the target.
type Verdict int

const (
	// VerdictOK: no violation, no warning, no harness error.
	VerdictOK Verdict = iota
	// VerdictInconclusive: a check could not decide (a warning); neither
	// clean nor bad.
	VerdictInconclusive
	// VerdictHarnessError: a judged run the harness spoiled (an injected
	// transient the target cannot act on, a guest stand-in bug); never
	// clean. Not "errored": that is a seed with no seed line at all.
	VerdictHarnessError
	// VerdictBad: at least one violation.
	VerdictBad
)

// The verdict prefixes of the seed line, the log a person reads. The sweep
// reads a judge host's records (driver.record, summary.jsonl), not this line;
// scripts/sweep_preflight.sh's F0_KNOWN still matches the "N violation(s): "
// form of VerdictBad, so a new prefix needs that reader first.
const (
	inconclusivePrefix = "INCONCLUSIVE: "
	harnessErrorPrefix = "HARNESS-ERROR: "
)

// String is the verdict's name in Go messages. No reader parses it: the
// seed-line contract is the prefixes above (a harness error is the
// "HARNESS-ERROR: " prefix, whatever String prints).
func (v Verdict) String() string {
	switch v {
	case VerdictOK:
		return "ok"
	case VerdictInconclusive:
		return "inconclusive"
	case VerdictHarnessError:
		return "harness-error"
	case VerdictBad:
		return "bad"
	}
	return fmt.Sprintf("Verdict(%d)", int(v))
}

// Summarize is the verdict text that ends a seed line, the only producer of
// it: "ok", "INCONCLUSIVE: <reasons[0]>", "HARNESS-ERROR: <reasons[0]>" or
// "<len(reasons)> violation(s): <classes, comma-joined>" (reasons are then
// the violation lines and classes their distinct classes, in order). It
// fails closed: a non-ok verdict without a reason still gets its prefix and
// a placeholder, and an unknown Verdict gets a text that reads as a bad
// seed, never ok.
//
// Summarize does not pick the verdict: precedence is the caller's job. A
// caller passes the highest that applies, in the order VerdictBad >
// VerdictHarnessError > VerdictInconclusive > VerdictOK (any violation is
// VerdictBad, whatever warnings or harness errors the seed also shows).
// Summarize prints the v it is given, so VerdictOK with warnings prints "ok".
func Summarize(v Verdict, reasons []string, classes []string) string {
	first := "(no reason given)"
	if len(reasons) > 0 {
		first = reasons[0]
	}
	switch v {
	case VerdictOK:
		return "ok"
	case VerdictInconclusive:
		return inconclusivePrefix + first
	case VerdictHarnessError:
		return harnessErrorPrefix + first
	case VerdictBad:
		cl := strings.Join(classes, ", ")
		if cl == "" {
			cl = "(no class given)"
		}
		return fmt.Sprintf("%d violation(s): %s", max(len(reasons), 1), cl)
	}
	return fmt.Sprintf("UNKNOWN-VERDICT %s: %s", v, first)
}
