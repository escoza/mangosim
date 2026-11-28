// Package violation holds checker.Violation, one broken invariant whose class
// is Class of its text; a package of its own so that the compiler, not a
// lint, keeps every other file, package checker's included, off its fields.
// Only package checker imports it (see checker/SPEC.md).
package violation

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Violation is one broken invariant. Its class is Class(Text()), fixed where
// the violation is made: the fields are unexported and this package is
// internal to checker, so everywhere else, package checker included, a
// Violation comes only from New or the zero value (class and text "";
// Class("") is ""). The compiler rejects a literal with elements, a field
// read or write, and a conversion or assignment from a struct type with the
// same fields (unexported field names of different packages never match).
type Violation struct {
	class string // Class(text), set once by New; "" only on the zero Violation
	text  string // the full violation text; the only thing ever printed
}

// New makes a Violation from a violation text, deriving its class with Class
// (the single derivation).
func New(text string) Violation { return Violation{class: Class(text), text: text} }

// Class is the violation class of one violation line: the text before the
// first ':', with log matching split into "log matching (stored entries)"
// (the text after the colon starts with "entry (") and "log matching (final
// logs)". checker.Class documents the classes.
func Class(v string) string {
	c, rest, _ := strings.Cut(v, ":")
	if c == "log matching" {
		if strings.HasPrefix(strings.TrimSpace(rest), "entry (") {
			return "log matching (stored entries)"
		}
		return "log matching (final logs)"
	}
	return c
}

// Class is the violation's class, as fixed by New.
func (v Violation) Class() string { return v.class }

// Text is the violation text, unchanged.
func (v Violation) Text() string { return v.text }

// String is the violation text, unchanged.
func (v Violation) String() string { return v.text }

// violationJSON is the JSON form of a Violation: the bytes the exported
// {Class, Text} struct encoded to before its fields were unexported.
type violationJSON struct {
	Class string // the class
	Text  string // the text
}

// MarshalJSON encodes v as {"Class":…,"Text":…}, byte-identical to the
// exported struct it replaced.
func (v Violation) MarshalJSON() ([]byte, error) {
	return json.Marshal(violationJSON{v.class, v.text})
}

// UnmarshalJSON decodes the MarshalJSON form through New, and fails when the
// recorded class is not Class of the text, so a decoded Violation keeps the
// invariant too.
func (v *Violation) UnmarshalJSON(b []byte) error {
	var j violationJSON
	if err := json.Unmarshal(b, &j); err != nil {
		return err
	}
	nv := New(j.Text)
	if nv.class != j.Class {
		return fmt.Errorf("checker: violation class %q is not the class %q of its text %q", j.Class, nv.class, j.Text)
	}
	*v = nv
	return nil
}
