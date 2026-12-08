package checker

import (
	"fmt"
	"time"

	"go.escoza.com/mangosim/checker/internal/violation"
)

// Violation is one broken invariant: Class() is Class(Text()), fixed where
// the violation is made. The type lives in checker/internal/violation, whose
// fields are unexported, so the compiler lets no file outside that package
// (package checker included) build, write or convert to one: a Violation
// comes only from NewViolation, Violationsf, violationAt, a JSON decode that
// checks the class, or the zero value (class and text ""; Class("") is "").
// It encodes to JSON as {"Class":…,"Text":…}; the time is not encoded.
//
// At() is the virtual time of the trace line that completes the violation,
// or -1 when the violation is untimed (SPEC.md, "Violation time", lists the
// timed classes and each one's line). NewViolation, Violationsf, the zero
// value and a JSON decode are untimed.
type Violation = violation.Violation

// NewViolation makes an untimed Violation from a violation text, deriving
// its class with Class (the single derivation). Package checker's own files
// do not call it (TestViolationSitesDeclareTime): they call violationAt.
func NewViolation(text string) Violation { return violation.New(text) }

// Violationsf is NewViolation on a formatted text.
func Violationsf(format string, args ...any) Violation {
	return violation.New(fmt.Sprintf(format, args...))
}

// noTime is the at of a violation with no single instant in the trace: an
// end-of-run verdict, or a class not yet timed (SPEC.md, "Violation time").
const noTime time.Duration = -1

// violationAt is Violationsf with at, the virtual time of the trace line that
// completes the violation, or noTime. Every violation package checker makes
// goes through it or (*parsed).viol, so each site states its time.
func violationAt(at time.Duration, format string, args ...any) Violation {
	return violation.NewAt(fmt.Sprintf(format, args...), at)
}

// Texts is the violation texts of vs, in order; nil when vs is nil (so JSON
// bytes are unchanged).
func Texts(vs []Violation) []string {
	if vs == nil {
		return nil
	}
	out := make([]string, len(vs))
	for i, v := range vs {
		out[i] = v.Text()
	}
	return out
}
