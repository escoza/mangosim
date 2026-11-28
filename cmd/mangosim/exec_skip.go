package main

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// testFlagValue is the value of the last -name flag in a test binary's
// arguments (-name=v or -name v, with one or two dashes, as the flag package
// takes them; the last one wins there too), and whether there is one.
func testFlagValue(args []string, name string) (val string, ok bool) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !strings.HasPrefix(a, "-") {
			continue
		}
		n, v, hasVal := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(a, "-"), "-"), "=")
		if n != name {
			continue
		}
		if !hasVal {
			if i+1 >= len(args) {
				continue // the flag package rejects a missing value; nothing to apply
			}
			i++
			v = args[i]
		}
		val, ok = v, true
	}
	return val, ok
}

// skipExcludes reports whether -test.skip=skip keeps the top-level test name
// from running at all, by the testing package's rule (testing/match.go): the
// pattern is split at top-level "|" into alternatives and each at top-level
// "/" into per-level elements (splitRunPattern's rule); the first alternative
// whose first element matches name decides, and it excludes the test only
// when it has no further elements (otherwise it names subtests, and the test
// runs). An invalid pattern excludes nothing: the guest reports it, as
// natively. -test.list ignores -test.skip, so mangosim exec applies this to the
// listed tests (BH1).
func skipExcludes(skip, name string) bool {
	if skip == "" {
		return false
	}
	type alt struct {
		first *regexp.Regexp // the alternative's first (top-level test) element, compiled
		n     int            // its elements
	}
	var alts []alt
	for _, a := range splitAlternatives(skip) {
		var elems []string
		for rest := a; ; {
			top, sub := splitRunPattern(rest)
			elems = append(elems, top)
			if len(top) == len(rest) {
				break // no top-level "/" left
			}
			rest = sub
		}
		// The testing package compiles every element first and exits on an
		// invalid one, so an invalid pattern anywhere excludes nothing.
		var first *regexp.Regexp
		for i, e := range elems {
			re, err := regexp.Compile(rewriteTestPattern(e))
			if err != nil {
				return false
			}
			if i == 0 {
				first = re
			}
		}
		alts = append(alts, alt{first, len(elems)})
	}
	for _, a := range alts {
		if a.first.MatchString(name) {
			return a.n == 1
		}
	}
	return false
}

// splitAlternatives splits a test pattern at its top-level "|" (outside
// brackets, parentheses and escapes), as the testing package's splitRegexp.
func splitAlternatives(s string) []string {
	var alts []string
	cs, cp := 0, 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '[':
			cs++
		case ']':
			if cs--; cs < 0 {
				cs = 0
			}
		case '(':
			if cs == 0 {
				cp++
			}
		case ')':
			if cs == 0 {
				cp--
			}
		case '\\':
			i++
		case '|':
			if cs == 0 && cp == 0 {
				alts = append(alts, s[:i])
				s, i = s[i+1:], -1
			}
		}
	}
	return append(alts, s)
}

// rewriteTestPattern is the testing package's rewrite of a pattern element:
// spaces become "_" and unprintable runes their escapes, as in test names.
func rewriteTestPattern(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case unicode.IsSpace(r):
			b.WriteByte('_')
		case !strconv.IsPrint(r):
			q := strconv.QuoteRune(r)
			b.WriteString(q[1 : len(q)-1])
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}
