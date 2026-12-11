package compat

import "strings"

// GOFLAGS is read as the go command splits it (cmd/internal/quoted.Split): at
// space, tab, newline and carriage return, except that a field that starts
// with ' or " runs to the next same quote, white space included. A reader that
// splits at white space and knows one dash (-mod=, not --mod= or '-mod=mod')
// sees another build than the one that runs: with vendor/ present and
// GOFLAGS=--mod=mod the go command ignores the vendor tree, where such a
// reader would overlay it in place and apply nothing. The rule is the one of
// cmd/mangosim's goflagsSplit (unexported there, package main).

// goflagsSep is the bytes the go command splits GOFLAGS at: other Unicode
// spaces stay inside a flag.
const goflagsSep = " \t\n\r"

// goflagsFields splits a GOFLAGS value into its fields. A field keeps its
// quotes, so that fields joined with a space split the same way again. After
// an unterminated quote, which the go command refuses, the rest is one field.
func goflagsFields(s string) []string {
	var fields []string
	for {
		s = strings.TrimLeft(s, goflagsSep)
		if s == "" {
			return fields
		}
		n := strings.IndexAny(s, goflagsSep)
		if q := s[0]; q == '\'' || q == '"' {
			n = strings.IndexByte(s[1:], q) + 2
			if n == 1 {
				return append(fields, s)
			}
		} else if n < 0 {
			n = len(s)
		}
		fields, s = append(fields, s[:n]), s[n:]
	}
}

// flagField is the GOFLAGS field f as the go command reads it: a quoted field
// without its quotes.
func flagField(f string) string {
	if len(f) >= 2 && (f[0] == '\'' || f[0] == '"') && f[len(f)-1] == f[0] {
		return f[1 : len(f)-1]
	}
	return f
}

// flagName is the name of the flag in GOFLAGS field f ("-x", "--x", "-x=v" or
// "--x=v", quoted or not), "" if f is not a flag.
func flagName(f string) string {
	f = flagField(f)
	if !strings.HasPrefix(f, "-") {
		return ""
	}
	n := strings.TrimPrefix(strings.TrimPrefix(f, "-"), "-")
	n, _, _ = strings.Cut(n, "=")
	return n
}

// flagValue is the value of the last -name=v field of goflags, "" when the
// field has no "=", and whether goflags has the flag at all.
func flagValue(goflags, name string) (string, bool) {
	v, ok := "", false
	for _, f := range goflagsFields(goflags) {
		if flagName(f) == name {
			_, v, _ = strings.Cut(flagField(f), "=")
			ok = true
		}
	}
	return v, ok
}

// buildTags is the -tags value tags as go/build's BuildTags list, read as the
// go command's tagsFlag reads it: a value with a space or a single quote is
// split as GOFLAGS is (quoted fields, the quotes removed) and not at commas
// ("-tags 'a b'" is go 1.12's spelling); any other value is split at commas.
// Empty names are dropped.
func buildTags(tags string) []string {
	var names []string
	if strings.ContainsAny(tags, " '") {
		for _, f := range goflagsFields(tags) {
			if f = flagField(f); f != "" {
				names = append(names, f)
			}
		}
		return names
	}
	for _, t := range strings.Split(tags, ",") {
		if t != "" {
			names = append(names, t)
		}
	}
	return names
}
