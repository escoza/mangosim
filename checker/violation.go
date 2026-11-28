package checker

import (
	"fmt"

	"go.escoza.com/mangosim/checker/internal/violation"
)

// Violation is one broken invariant: Class() is Class(Text()), fixed where
// the violation is made. The type lives in checker/internal/violation, whose
// fields are unexported, so the compiler lets no file outside that package
// (package checker included) build, write or convert to one: a Violation
// comes only from NewViolation, Violationsf, a JSON decode that checks the
// class, or the zero value (class and text ""; Class("") is ""). It encodes
// to JSON as {"Class":…,"Text":…}.
type Violation = violation.Violation

// NewViolation makes a Violation from a violation text, deriving its class
// with Class (the single derivation).
func NewViolation(text string) Violation { return violation.New(text) }

// Violationsf is NewViolation on a formatted text.
func Violationsf(format string, args ...any) Violation {
	return violation.New(fmt.Sprintf(format, args...))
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
