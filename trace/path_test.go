package trace

import "testing"

func TestFormatCutPath(t *testing.T) {
	// Round-trip: every path formats canonically and cuts back to itself,
	// both standalone and followed by a space-delimited suffix.
	roundTrip := []struct {
		path string // input path
		want string // expected FormatPath token
	}{
		{"data/MANIFEST", "data/MANIFEST"},
		{"/", "/"},
		{"a/b/c.mem", "a/b/c.mem"},
		{"tmp/TestX123/001/000002.mem", "tmp/TestX123/001/000002.mem"},
		{"", `""`},
		{"tmp/log 1.db", `"tmp/log 1.db"`},
		{"tmp/a  b", `"tmp/a  b"`},
		{`a"b`, `"a\"b"`},
		{"a\nb", `"a\nb"`},
		{"a\tb", `"a\tb"`},
		{"tmp/fake LOST", `"tmp/fake LOST"`},
		{"a\x00b", `"a\x00b"`},
		{"a\xffb", `"a\xffb"`},
		{string([]rune{'a', 0x00a0, 'b'}), `"a` + `\` + `u00a0b"`},
	}
	for _, tc := range roundTrip {
		got := FormatPath(tc.path)
		if got != tc.want {
			t.Errorf("FormatPath(%q) = %q, want %q", tc.path, got, tc.want)
			continue
		}
		p, rest, ok := CutPath(got)
		if !ok || p != tc.path || rest != "" {
			t.Errorf("CutPath(%q) = (%q, %q, %v), want (%q, \"\", true)", got, p, rest, ok, tc.path)
		}
		p, rest, ok = CutPath(got + " [0,512) until 1s")
		if !ok || p != tc.path || rest != " [0,512) until 1s" {
			t.Errorf("CutPath(%q + tail) = (%q, %q, %v), want (%q, \" [0,512) until 1s\", true)", got, p, rest, ok, tc.path)
		}
	}

	// Malformed or non-canonical tokens must be rejected (fail closed).
	bad := []string{
		"",
		" x",
		`"data/MANIFEST"`,                // non-canonical quote on plain path
		`"a"`,                            // non-canonical quote on plain path
		`"\x41"`,                         // non-canonical escape
		`"a\qb"`,                         // invalid Go escape
		`"unclosed`,                      // unclosed quote
		`"a b"extra`,                     // missing space after closing quote
		`a"b`,                            // unquoted quote
		"a\tb",                           // unquoted tab
		"a\nb",                           // unquoted newline
		"a\x00b",                         // unquoted NUL
		"a\x7fb",                         // unquoted DEL
		"a\xffb",                         // unquoted invalid UTF-8
		string([]rune{'a', 0x00a0, 'b'}), // unquoted non-ASCII space
	}
	for _, s := range bad {
		if p, rest, ok := CutPath(s); ok {
			t.Errorf("CutPath(%q) = (%q, %q, true), want ok=false", s, p, rest)
		}
	}
}
