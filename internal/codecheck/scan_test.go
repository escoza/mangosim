package codecheck

import (
	"reflect"
	"testing"
)

// TestScanTree runs the checker on testdata/fields: commented, uncommented,
// name-only-comment, embedded, anonymous-struct, local-type and generated-file
// cases, plus the _overlay/, testdata/ and _test.go exemptions.
func TestScanTree(t *testing.T) {
	var got []string
	for _, f := range scanTree(t, "testdata/fields") {
		got = append(got, f.Key)
	}
	want := []string{
		"a.go:Bare.GA",               // grouped names, comment only repeats them
		"a.go:Bare.GB",               // grouped names, comment only repeats them
		"a.go:Bare.ID2",              // digit inside the name, comment only repeats it
		"a.go:Bare.Max_n",            // underscore in the name, comment only repeats it
		"a.go:Bare.OA",               // grouped names, one a prefix of the other, comment only repeats them
		"a.go:Bare.OAX",              // grouped names, one a prefix of the other, comment only repeats them
		"a.go:Bare.Pq",               // underscores glued to both ends of the name, comment only repeats it
		"a.go:Bare.Pu",               // a comment of only underscores is not content
		"a.go:Bare.Pv",               // trailing underscore glued to the name, comment only repeats it
		"a.go:Bare.Pw_2",             // underscore before a digit, comment only repeats it
		"a.go:Bare.Ta_",              // trailing underscore on the name, comment written as the name
		"a.go:Bare.Tb_",              // trailing underscore on the name, comment trimmed
		"a.go:Bare.Up",               // uppercase comment that only repeats the name
		"a.go:Bare.Val",              // comment only repeats the name
		"a.go:Bare.X",                // no comment
		"a.go:Bare.Y",                // comment only repeats the name
		"a.go:Bare._Tc",              // leading underscore on the name, comment written as the name
		"a.go:Bare._Td",              // leading underscore on the name, comment trimmed
		"a.go:Bare.__Te__",           // underscores on both ends of the name, comment written as the name
		"a.go:Bare.__Tf__",           // underscores on both ends of the name, comment trimmed
		"a.go:Bare.method.struct1.L", // anonymous struct in a method body
		"a.go:Embedded.Own",          // embedded fields are skipped, Own is not
		"a.go:Outer.In.P",            // field of an anonymous struct field
		"a.go:Outer.Slice.R",         // anonymous struct as slice element
		"a.go:global.struct1.G",      // anonymous struct in a var declaration
		"a.go:localType.M",           // type declared inside a function
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("findings\n got: %q\nwant: %q", got, want)
	}
}

// TestDiffBaseline checks the ratchet: a new finding and a stale baseline entry
// are both reported, and an exact match is clean.
func TestDiffBaseline(t *testing.T) {
	found := []finding{{Key: "a.go:T.A"}, {Key: "a.go:T.B"}}
	newF, stale := diffBaseline(found, []string{"a.go:T.A", "a.go:T.B"})
	if len(newF) != 0 || len(stale) != 0 {
		t.Errorf("exact match: new=%v stale=%v", newF, stale)
	}
	newF, stale = diffBaseline(found, []string{"a.go:T.A", "a.go:T.Gone"})
	if len(newF) != 1 || newF[0].Key != "a.go:T.B" {
		t.Errorf("new = %v, want a.go:T.B", newF)
	}
	if !reflect.DeepEqual(stale, []string{"a.go:T.Gone"}) {
		t.Errorf("stale = %v, want a.go:T.Gone", stale)
	}
}
