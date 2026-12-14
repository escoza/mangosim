// Package goflags splits and reads GOFLAGS values as the go command does
// (cmd/internal/quoted.Split): at space, tab, newline and carriage return,
// keeping single- and double-quoted fields intact. Package compat and
// cmd/mangosim share it so both read the same flags the go command runs with.
package goflags

import (
	"fmt"
	"strings"
)

// Sep is the bytes the go command splits GOFLAGS at
// (cmd/internal/quoted.Split, go1.27): other Unicode spaces stay inside a flag.
const Sep = " \t\n\r"

// Fields splits a GOFLAGS value into its fields the way the go command does
// (cmd/internal/quoted.Split, go1.27): at Sep, except that a field that starts
// with ' or " runs to the next same quote, white space included, and ends
// there. A field keeps its quotes, so that fields joined with a space split
// the same way again; Field is the flag the go command sees. After an
// unterminated quote, which the go command refuses (Split), the rest is one
// field.
func Fields(goflags string) []string {
	f, _ := Split(goflags)
	return f
}

// Split is Fields, with the go command's error for an unterminated quote.
func Split(s string) ([]string, error) {
	var fields []string
	for {
		s = strings.TrimLeft(s, Sep)
		if s == "" {
			return fields, nil
		}
		n := strings.IndexAny(s, Sep)
		if q := s[0]; q == '\'' || q == '"' {
			n = strings.IndexByte(s[1:], q) + 2
			if n == 1 {
				return append(fields, s), fmt.Errorf("unterminated %c string", q)
			}
		} else if n < 0 {
			n = len(s)
		}
		fields, s = append(fields, s[:n]), s[n:]
	}
}

// Field is the GOFLAGS field f (from Fields or Split) as the go command reads
// it: a quoted field without its quotes.
func Field(f string) string {
	if len(f) >= 2 && (f[0] == '\'' || f[0] == '"') && f[len(f)-1] == f[0] {
		return f[1 : len(f)-1]
	}
	return f
}

// Name is the name of the flag in GOFLAGS field f ("-x", "--x", "-x=v" or
// "--x=v", quoted or not), or "" if f is not a flag.
func Name(f string) string {
	f = Field(f)
	if !strings.HasPrefix(f, "-") {
		return ""
	}
	n := strings.TrimPrefix(strings.TrimPrefix(f, "-"), "-")
	n, _, _ = strings.Cut(n, "=")
	return n
}

// Value is the value of the last -name=v field of goflags, "" when the field
// has no "=", and whether goflags has the flag at all.
func Value(goflags, name string) (string, bool) {
	v, ok := "", false
	for _, f := range Fields(goflags) {
		if Name(f) == name {
			_, v, _ = strings.Cut(Field(f), "=")
			ok = true
		}
	}
	return v, ok
}
