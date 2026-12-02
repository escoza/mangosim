package main

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// formatSample is a framed stream (^V frames, a ^O/^N error mark) whose lines
// as written hold marker bytes, and whose plain() does not.
func formatSample() guestOut {
	return newGuestOut([]string{
		frame + "=== RUN   TestA",
		frame + "=== RUN   TestA/sub",
		errB + "    a_test.go:5: boom" + errE,
		frame + "--- FAIL: TestA/sub (0.00s)",
		frame + "--- FAIL: TestA (0.00s)",
	})
}

// noMarker reports a test2json marker byte in s, raw or as an escape a %q or
// %#v print would write for it.
func noMarker(t *testing.T, what, s string) {
	t.Helper()
	if markerBytes.MatchString(s) {
		t.Errorf("%s: a marker byte reached the print: %q", what, s)
	}
	for _, e := range []string{`\x16`, `\x0f`, `\x0e`, `\x1b`, `\u0016`, `\u000f`, `\u000e`, `\u001b`} {
		if strings.Contains(s, e) {
			t.Errorf("%s: an escaped marker %s reached the print: %q", what, e, s)
		}
	}
}

// TestGuestOutFormat: whatever fmt verb prints a guestOut, the plain lines
// come out and no marker byte, so a stray Println(oc.Out) cannot put the
// framed stream on a plain terminal. It covers the verbs of the review (%v,
// %+v, %#v, %s, %q), a width and a precision, the value and a pointer to it,
// and an outcome (its exported Out field is a value fmt can call Format on).
// The first check shows the sample is framed, so the marker checks are not
// vacuous. The prints fmt reaches by reflection (an unexported field, %p) are
// TestGuestOutNoMarkerBytes.
func TestGuestOutFormat(t *testing.T) {
	g := formatSample()
	if !markerBytes.MatchString(strings.Join(g.asWritten(), "\n")) {
		t.Fatalf("the sample has no marker byte: %q", g.asWritten())
	}
	plain := g.plain()
	if len(plain) == 0 || markerBytes.MatchString(strings.Join(plain, "\n")) {
		t.Fatalf("the sample's plain lines %q: want some, with no marker byte", plain)
	}
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%10v", "%-8s", "%.3v", "%8.3q", "% v", "%+q"} {
		want := fmt.Sprintf(verb, plain)
		for _, c := range []struct {
			name string
			arg  any
		}{{"value", g}, {"pointer", &g}} {
			got := fmt.Sprintf(verb, c.arg)
			noMarker(t, verb+" "+c.name, got)
			if got != want {
				t.Errorf("%s of a guestOut %s:\n got: %q\nwant: %q (the plain lines)", verb, c.name, got, want)
			}
		}
	}
	for _, p := range []func(...any) string{fmt.Sprint, fmt.Sprintln} {
		got := p(g)
		noMarker(t, "Print", got)
		if want := p(plain); got != want {
			t.Errorf("Print of a guestOut: %q, want %q", got, want)
		}
	}

	// An outcome holds the value in an exported field: fmt calls Format on it.
	oc := outcome{Class: "fail", Out: g, Exit: 1}
	for _, verb := range []string{"%v", "%+v", "%#v"} {
		noMarker(t, verb+" outcome", fmt.Sprintf(verb, oc))
		noMarker(t, verb+" *outcome", fmt.Sprintf(verb, &oc))
	}
	if got := fmt.Sprintf("%+v", oc); !strings.Contains(got, "Out:["+strings.Join(plain, " ")+"]") {
		t.Errorf("%%+v of an outcome: %q, want its Out field as the plain lines", got)
	}
}

// Holder shapes for TestGuestOutNoMarkerBytes: each holds a guestOut, an
// outcome or an execRecord the way a later print site might, including the
// ways fmt cannot call Format (an unexported field) and reaches the lines by
// reflection.
type (
	holdUnexpG  struct{ g guestOut }
	holdUnexpO  struct{ o outcome }
	holdUnexpR  struct{ r execRecord }
	holdUnexpPG struct{ g *guestOut }
	holdUnexpPO struct{ o *outcome }
	holdExpG    struct{ G guestOut }
	holdExpO    struct{ O outcome }
	holdExpR    struct{ R execRecord }
	holdEmbedG  struct{ guestOut }
	holdEmbedPG struct{ *guestOut }
	holdEmbedO  struct{ outcome }
	holdEmbedR  struct{ execRecord }
	holdDeepG   struct {
		a struct{ b struct{ g guestOut } }
	}
	holdDeepO struct {
		a struct{ b struct{ o outcome } }
	}
	holdDeepR struct {
		a struct{ b struct{ r execRecord } }
	}
	holdDeepPtrG struct{ a *struct{ g guestOut } }
)

// TestGuestOutNoMarkerBytes is the property behind guestOut's design: no fmt
// print, in any verb, of a guestOut, an outcome or an execRecord, held in any
// shape a print site might use, puts a test2json marker byte (^V, ^O, ^N) on
// the output. The cases are the product verbs x shapes, so a new verb or a
// new shape is one row. The sample stream is framed and holds all three
// markers (a stream without them would pass any print). A holder whose field
// fmt cannot call Format on (unexported), a verb that does not fit a holder
// (%s, %q on a struct: fmt's bad-verb path re-prints it with %v at the top
// level) and a reflect.Value are the reflection paths: the lines sit behind
// a func, which fmt prints as an address at every depth and for every verb.
// Round 2 held them behind a *[]string, which the bad-verb path printed as
// &[...] with the marker bytes.
func TestGuestOutNoMarkerBytes(t *testing.T) {
	g := formatSample()
	joined := strings.Join(g.asWritten(), "\n")
	for _, m := range []string{"\x16", "\x0f", "\x0e"} {
		if !strings.Contains(joined, m) {
			t.Fatalf("the sample lacks the marker %q: the property would not cover it", m)
		}
	}
	oc := outcome{Class: "fail", Out: g, Exit: 1}
	rec := newRecord(g)
	shapes := []struct {
		name string
		v    any
	}{
		{"guestOut", g},
		{"*guestOut", &g},
		{"outcome", oc},
		{"*outcome", &oc},
		{"execRecord", rec},
		{"*execRecord", &rec},
		{"zero guestOut", guestOut{}},
		{"unexported guestOut field", holdUnexpG{g}},
		{"*struct with unexported guestOut field", &holdUnexpG{g}},
		{"unexported outcome field", holdUnexpO{oc}},
		{"unexported execRecord field", holdUnexpR{rec}},
		{"unexported *guestOut field", holdUnexpPG{&g}},
		{"unexported *outcome field", holdUnexpPO{&oc}},
		{"exported guestOut field", holdExpG{g}},
		{"exported outcome field", holdExpO{oc}},
		{"exported execRecord field", holdExpR{rec}},
		{"embedded guestOut", holdEmbedG{g}},
		{"embedded *guestOut", holdEmbedPG{&g}},
		{"embedded outcome", holdEmbedO{oc}},
		{"embedded execRecord", holdEmbedR{rec}},
		{"two levels deep, guestOut", holdDeepG{struct{ b struct{ g guestOut } }{struct{ g guestOut }{g}}}},
		{"two levels deep, outcome", holdDeepO{struct{ b struct{ o outcome } }{struct{ o outcome }{oc}}}},
		{"two levels deep, execRecord", holdDeepR{struct{ b struct{ r execRecord } }{struct{ r execRecord }{rec}}}},
		{"pointer in the middle", holdDeepPtrG{&struct{ g guestOut }{g}}},
		{"[]guestOut", []guestOut{g, g}},
		{"[]*guestOut", []*guestOut{&g}},
		{"[1]guestOut", [1]guestOut{g}},
		{"map[string]guestOut", map[string]guestOut{"a": g}},
		{"[]outcome", []outcome{oc}},
		{"[]execRecord", []execRecord{rec}},
		{"map[string]outcome", map[string]outcome{"a": oc}},
		{"[]any", []any{g, oc, rec, &g, &oc, &rec, holdUnexpG{g}, holdUnexpO{oc}}},
		{"[]holdUnexpG", []holdUnexpG{{g}}},
		{"map[string]holdUnexpO", map[string]holdUnexpO{"a": {oc}}},
		{"reflect.Value of a guestOut", reflect.ValueOf(g)},
		{"reflect.Value of an unexported guestOut field", reflect.ValueOf(holdUnexpG{g}).Field(0)},
		{"reflect.Value of an unexported outcome field", reflect.ValueOf(holdUnexpO{oc}).Field(0)},
		{"reflect.Value of the get func", reflect.ValueOf(g).Field(0)},
	}
	verbs := []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%X", "%p", "%T", "%d"}
	for _, verb := range verbs {
		for _, sh := range shapes {
			noMarker(t, verb+" of "+sh.name, fmt.Sprintf(verb, sh.v))
		}
	}
	// Not vacuous the other way: a top-level print still shows the lines.
	if got := fmt.Sprintf("%v", g); !strings.Contains(got, "=== RUN   TestA") {
		t.Errorf("%%v of a guestOut: %q, want the plain lines", got)
	}
}

// TestGuestOutZeroValue: the zero guestOut is usable and is no lines (a nil
// func), through every reader, so a record or outcome built without
// newGuestOut cannot panic a print or a classification.
func TestGuestOutZeroValue(t *testing.T) {
	var g guestOut
	if got := g.asWritten(); len(got) != 0 {
		t.Errorf("zero guestOut asWritten() = %q, want no lines", got)
	}
	if got := g.plain(); len(got) != 0 {
		t.Errorf("zero guestOut plain() = %q, want no lines", got)
	}
	if got := g.framed(); len(got) != 0 {
		t.Errorf("zero guestOut framed() = %q, want no lines", got)
	}
	if got := fmt.Sprintf("%v", g); strings.Contains(got, "PANIC") {
		t.Errorf("%%v of a zero guestOut = %q, want no panic", got)
	}
}
