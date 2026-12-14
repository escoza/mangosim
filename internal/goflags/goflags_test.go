package goflags

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
)

// quotedSplit is cmd/internal/quoted.Split of go1.27, copied as the oracle
// that Fields plus Field must agree with.
func quotedSplit(s string) ([]string, error) {
	isSpace := func(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' }
	var f []string
	for len(s) > 0 {
		for len(s) > 0 && isSpace(s[0]) {
			s = s[1:]
		}
		if len(s) == 0 {
			break
		}
		if s[0] == '"' || s[0] == '\'' {
			quote := s[0]
			s = s[1:]
			i := 0
			for i < len(s) && s[i] != quote {
				i++
			}
			if i >= len(s) {
				return nil, fmt.Errorf("unterminated %c string", quote)
			}
			f = append(f, s[:i])
			s = s[i+1:]
			continue
		}
		i := 0
		for i < len(s) && !isSpace(s[i]) {
			i++
		}
		f = append(f, s[:i])
		s = s[i:]
	}
	return f, nil
}

// checkSplit is the property of Split on s: the error iff the go command's,
// and otherwise its fields unquoted (Field) are the go command's, and joining
// them with a space gives the same fields again.
func checkSplit(t *testing.T, s string) {
	t.Helper()
	got, err := Split(s)
	want, werr := quotedSplit(s)
	if (err != nil) != (werr != nil) {
		t.Errorf("Split(%q) error %v, go command's %v", s, err, werr)
		return
	}
	if err != nil {
		return
	}
	var un []string
	for _, f := range got {
		un = append(un, Field(f))
	}
	if !slices.Equal(un, want) {
		t.Errorf("Split(%q) unquoted = %q, go command's %q (raw %q)", s, un, want, got)
	}
	if again := Fields(strings.Join(got, " ")); !slices.Equal(again, got) {
		t.Errorf("Split(%q) = %q, joined and split again %q", s, got, again)
	}
}

// TestSplitAndFields checks Split and Fields on quoted, white-space and
// unterminated inputs against the go command's split.
func TestSplitAndFields(t *testing.T) {
	for _, c := range []struct {
		name, in string   // row label and raw GOFLAGS value
		fields   []string // raw fields returned by Split and Fields
		bad      bool     // the go command refuses it: unterminated
	}{
		{"plain", " -a\t-b=c\r\n-d ", []string{"-a", "-b=c", "-d"}, false},
		{"empty", "", nil, false},
		{"only separators", " \t\r\n", nil, false},
		{"single quoted, spaces kept", "'-gcflags=all=-l -trimpath=/x' -v", []string{"'-gcflags=all=-l -trimpath=/x'", "-v"}, false},
		{"double quoted", `"-tags=a b"`, []string{`"-tags=a b"`}, false},
		{"other quote inside", `'-tags="a b"' "-x='y'"`, []string{`'-tags="a b"'`, `"-x='y'"`}, false},
		{"two quoted, no space between", "'-a''-b'", []string{"'-a'", "'-b'"}, false},
		{"quoted, then a word", "'-a'-b", []string{"'-a'", "-b"}, false},
		{"quote mid-field does not quote", "-tags='a b'", []string{"-tags='a", "b'"}, false},
		{"empty quotes", "'' -x", []string{"''", "-x"}, false},
		{"empty double quotes", `"" -x`, []string{`""`, "-x"}, false},
		{"unterminated single", "-x '-tags=a b", []string{"-x", "'-tags=a b"}, true},
		{"unterminated double", `"`, []string{`"`}, true},
		{"lone quote after a field", "-x '", []string{"-x", "'"}, true},
		{"no-break space stays inside", "-modfile=a b -v", []string{"-modfile=a b", "-v"}, false},
		{"tab and newline inside quotes", "'-a=b\tc\nd'", []string{"'-a=b\tc\nd'"}, false},
	} {
		got, err := Split(c.in)
		if !slices.Equal(got, c.fields) || (err != nil) != c.bad {
			t.Errorf("%s: Split(%q) = %q, %v; want %q, error %v", c.name, c.in, got, err, c.fields, c.bad)
		}
		if f := Fields(c.in); !slices.Equal(f, c.fields) {
			t.Errorf("%s: Fields(%q) = %q, want %q", c.name, c.in, f, c.fields)
		}
		checkSplit(t, c.in)
	}
	if f := Fields("-mod=mod '-overlay=a b.json'\t-trimpath\n"); strings.Join(f, "|") != "-mod=mod|'-overlay=a b.json'|-trimpath" {
		t.Errorf("Fields: %q", f)
	}
	// The quote boundary: an empty quoted field is two bytes (+2), and an
	// unterminated quote (IndexByte -1, +2 = 1) is the rest as one field.
	for _, c := range []struct {
		in, want string // input string and pipe-joined fields
	}{
		{"'' -x", "''|-x"},
		{`"" -x`, `""|-x`},
		{"'a b' -x", "'a b'|-x"},
		{"'abc", "'abc"},
		{"'a b", "'a b"},
		{"a'b c", "a'b|c"},
	} {
		if got := strings.Join(Fields(c.in), "|"); got != c.want {
			t.Errorf("Fields(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// TestField checks unquoting of single- and double-quoted fields.
func TestField(t *testing.T) {
	for _, c := range []struct {
		in, out string // raw field and unquoted flag
	}{
		{"'-a'", "-a"}, {`"-a"`, "-a"}, {"''", ""}, {"'", "'"}, {`"`, `"`}, {"'a", "'a"}, {`'a"`, `'a"`}, {"a'", "a'"}, {"-a", "-a"}, {"", ""},
	} {
		if got := Field(c.in); got != c.out {
			t.Errorf("Field(%q) = %q, want %q", c.in, got, c.out)
		}
	}
}

// TestValue checks Value across dash spellings, quoting, separators and
// repeated flags (the last wins).
func TestValue(t *testing.T) {
	for _, c := range []struct {
		goflags, name, value string // raw GOFLAGS, flag name and expected value
		ok                   bool   // whether the flag is present
	}{
		{"'-modfile=alt.mod'", "modfile", "alt.mod", true}, // the field the go command reads as -modfile=alt.mod
		{`"--modfile=a b.mod"`, "modfile", "a b.mod", true},
		{"'-tags=a b' -tags=c", "tags", "c", true},
		{"-tags=c '-tags=a b'", "tags", "a b", true},
		{"-tags='a b'", "tags", "'a", true}, // as the go command splits it
		{"'' -x", "x", "", true},            // '' is not a flag
		{"'-tags=a", "tags", "", false},     // unterminated: not a flag
		{"'-trimpath'", "trimpath", "", true},
		{"-mod=mod", "mod", "mod", true},
		{"--mod=mod", "mod", "mod", true},
		{"'-mod=mod'", "mod", "mod", true},
		{`"-mod=vendor"`, "mod", "vendor", true},
		{"-mod=readonly\t-trimpath", "mod", "readonly", true},
		{"-tags=a -modfile=x.mod\n-mod=mod\r\n-trimpath", "mod", "mod", true},
		{"-mod=vendor -mod=mod", "mod", "mod", true},
		{"-mod=mod -mod=readonly", "mod", "readonly", true},
		{"-mod", "mod", "", true},
		{"-modfile=cache/compat-k/mangosim.mod", "mod", "", false},
		{"-modx=mod", "mod", "", false},
		{"-trimpath", "mod", "", false},
		{"", "mod", "", false},
	} {
		v, ok := Value(c.goflags, c.name)
		if v != c.value || ok != c.ok {
			t.Errorf("Value(%q, %s) = %q, %v; want %q, %v", c.goflags, c.name, v, ok, c.value, c.ok)
		}
	}
}

// TestSplitProperty checks Split against the go command's split on random
// strings of separators, quotes and flag bytes.
func TestSplitProperty(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	alpha := []string{" ", "\t", "\n", "'", `"`, "-", "a", "=", " "}
	for range 20000 {
		var b strings.Builder
		for range r.IntN(12) {
			b.WriteString(alpha[r.IntN(len(alpha))])
		}
		checkSplit(t, b.String())
	}
}
