package checker

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"regexp"
	"strconv"
	"testing"
)

// kitClassLit matches the start of a violation or warning literal: a class
// name and a colon. "line %d: ..." per-line warnings do not match (the digit
// verb is not a letter).
var kitClassLit = regexp.MustCompile(`^([a-zA-Z][a-zA-Z-]*(?: [a-zA-Z-]+)*): `)

// kitSourceClasses returns the class prefix of every string literal in file
// shaped like "<class>: ...".
func kitSourceClasses(t *testing.T, file string) map[string]bool {
	t.Helper()
	af, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	ast.Inspect(af, func(n ast.Node) bool {
		if bl, ok := n.(*ast.BasicLit); ok && bl.Kind == token.STRING {
			if s, err := strconv.Unquote(bl.Value); err == nil {
				if m := kitClassLit.FindStringSubmatch(s); m != nil {
					out[m[1]] = true
				}
			}
		}
		return true
	})
	return out
}

// KitClasses equals the set of classes the literals of kit.go and
// storeunreadable.go (the kit's "store unreadable" lines) print, both ways: a
// new literal needs a row, and a row needs a literal.
func TestKitClassesComplete(t *testing.T) {
	src := kitSourceClasses(t, "kit.go")
	for c := range kitSourceClasses(t, "storeunreadable.go") {
		src[c] = true
	}
	if len(src) < 6 {
		t.Fatalf("found only %d classes in kit.go, the scan is broken: %v", len(src), src)
	}
	rows := map[string]bool{}
	for _, c := range KitClasses {
		if c.Name == "" || rows[c.Name] {
			t.Errorf("empty or duplicate KitClasses row %q", c.Name)
		}
		rows[c.Name] = true
		if !src[c.Name] {
			t.Errorf("KitClasses has %q, but no literal in kit.go prints it", c.Name)
		}
	}
	for name := range src {
		if !rows[name] {
			t.Errorf("kit.go prints class %q, but KitClasses lacks it (add a row in kitclasses.go)", name)
		}
	}
}

// The scan sees a planted literal and skips per-line warnings.
func TestKitSourceClassesScan(t *testing.T) {
	dir := t.TempDir()
	f := dir + "/p.go"
	if err := os.WriteFile(f, []byte("package p\nvar _ = \"planted: x\"\nvar _ = \"line %d: y\"\nvar _ = \"no colon\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got := kitSourceClasses(t, f)
	if len(got) != 1 || !got["planted"] {
		t.Errorf("scan found %v, want only planted", got)
	}
}

// TestClassFromViolation: a violation's class is Class of its text, fixed by
// NewViolation; ClassMatches and Classes read that class.
func TestClassFromViolation(t *testing.T) {
	v := NewViolation("log matching: entry (index 1, term 1) y")
	if v.Class() != "log matching (stored entries)" || v.Text() != "log matching: entry (index 1, term 1) y" {
		t.Fatalf("NewViolation = class %q text %q", v.Class(), v.Text())
	}
	if !ClassMatches(v, "log matching") || ClassMatches(v, "log matching (final logs)") {
		t.Fatal("ClassMatches does not follow ClassIs on the violation's class")
	}
	r := &Report{Violations: []Violation{v}}
	if cs := r.Classes(); len(cs) != 1 || cs[0] != "log matching (stored entries)" {
		t.Fatalf("Classes = %v, want [log matching (stored entries)]", cs)
	}
	if v.String() != v.Text() {
		t.Fatalf("String = %q, want the text", v.String())
	}
	if (NewViolation("") != Violation{}) || Class("") != "" {
		t.Fatal(`the zero Violation is not NewViolation(""): a zero value would break class == Class(text)`)
	}
	if w := Violationsf("%s: %d", "election safety", 3); w != NewViolation("election safety: 3") {
		t.Fatalf("Violationsf = %q/%q, want NewViolation of the formatted text", w.Class(), w.Text())
	}
}

// TestViolationJSON: a Violation encodes as the exported {Class, Text} struct
// it replaced did, and decodes back only when the class is Class of the text.
func TestViolationJSON(t *testing.T) {
	vs := []Violation{NewViolation("election safety: term 3"), {}}
	b, err := json.Marshal(vs)
	if want := `[{"Class":"election safety","Text":"election safety: term 3"},{"Class":"","Text":""}]`; err != nil || string(b) != want {
		t.Fatalf("Marshal = %s, %v; want %s", b, err, want)
	}
	var back []Violation
	if err := json.Unmarshal(b, &back); err != nil || len(back) != 2 || back[0] != vs[0] || back[1] != vs[1] {
		t.Fatalf("Unmarshal = %v, %v; want %v", back, err, vs)
	}
	for _, bad := range []string{`{"Class":"x","Text":"election safety: term 3"}`, `{"Class":"","Text":"a: b"}`, `{"Class":"a","Text":""}`, `[1]`} {
		var v Violation
		if err := json.Unmarshal([]byte(bad), &v); err == nil {
			t.Errorf("Unmarshal(%s) = %q/%q, want an error", bad, v.Class(), v.Text())
		}
	}
}

// Texts is nil-preserving, so a record with no violations marshals its
// violations as null, exactly as the []string it replaced did.
func TestTextsNilPreserving(t *testing.T) {
	if got := Texts(nil); got != nil {
		t.Fatalf("Texts(nil) = %v, want nil", got)
	}
	got := Texts([]Violation{})
	if got == nil || len(got) != 0 {
		t.Fatalf("Texts([]Violation{}) = %v (nil: %v), want a non-nil empty slice", got, got == nil)
	}
}
