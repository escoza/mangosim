package main

import (
	"reflect"
	"testing"

	"go.escoza.com/mangosim/internal/goflags"
)

// diagGOFLAGS joins the environment's GOFLAGS and the diagnosis's flags the
// way the go command reads them: trimmed at goflags.Sep only, so another
// Unicode space at either end stays inside its flag.
func TestDiagGOFLAGS(t *testing.T) {
	for _, c := range []struct {
		name, env, flags, want string
	}{
		{"empty", "", "", ""},
		{"sep-only", " \t\n\r", "", ""},
		{"env-empty", "", "-tags=foo", "-tags=foo"},
		{"both", "-mod=mod", "-tags=foo", "-mod=mod -tags=foo"},
		{"inner-doubled", "-mod=mod  ", "-tags=x", "-mod=mod   -tags=x"},
		{"trailing-sep", "", "-tags=foo \n", "-tags=foo"},
		{"nbsp-lead", " -mod=mod", "-tags=x", " -mod=mod -tags=x"},
		{"nbsp-trail", "", "-tags=foo ", "-tags=foo "},
		{"vt-trail", "", "-tags=foo\v", "-tags=foo\v"},
		{"ff-trail", "", "-tags=foo\f", "-tags=foo\f"},
		{"nel-trail", "", "-tags=foo\u0085", "-tags=foo\u0085"},
		{"quoted", "'-gcflags=-l -N'", "-tags=x", "'-gcflags=-l -N' -tags=x"},
	} {
		got := diagGOFLAGS(c.env, c.flags)
		if got != c.want {
			t.Errorf("%s: diagGOFLAGS(%q, %q) = %q, want %q", c.name, c.env, c.flags, got, c.want)
		}
		// The helper only inserts one separator and trims separators at the
		// ends, so the fields are the environment's and the flags', in order.
		wantF := append(goflags.Fields(c.env), goflags.Fields(c.flags)...)
		gotF := goflags.Fields(got)
		if len(gotF) != len(wantF) || (len(wantF) > 0 && !reflect.DeepEqual(gotF, wantF)) {
			t.Errorf("%s: fields of %q = %q, want %q", c.name, got, gotF, wantF)
		}
	}
}
