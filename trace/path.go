package trace

import (
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// FormatPath returns p unchanged when p is non-empty and every rune is
// printable UTF-8 (not utf8.RuneError), non-space, and not '"'; otherwise it
// returns strconv.Quote(p). Normal paths stay unquoted; paths with spaces,
// quotes, control bytes, or invalid UTF-8 are canonically quoted so
// path=<token> is self-delimiting for CutPath.
func FormatPath(p string) string {
	if p == "" {
		return strconv.Quote(p)
	}
	for _, r := range p {
		if r == utf8.RuneError || !strconv.IsPrint(r) || unicode.IsSpace(r) || r == '"' {
			return strconv.Quote(p)
		}
	}
	return p
}

// CutPath parses one canonical FormatPath token from the start of s, returning
// the decoded path, the remaining suffix ("" or starting with ' '), and ok.
// Bare empty input, non-canonical quotes (e.g. a quoted plain path), invalid
// escapes, embedded quotes, control bytes, non-ASCII spaces, and missing
// space delimiters after a closing quote all return ok=false.
func CutPath(s string) (path, rest string, ok bool) {
	if s == "" || s[0] == ' ' {
		return "", "", false
	}
	if s[0] == '"' {
		q, err := strconv.QuotedPrefix(s)
		if err != nil {
			return "", "", false
		}
		v, err := strconv.Unquote(q)
		if err != nil || FormatPath(v) != q {
			return "", "", false
		}
		rest = s[len(q):]
		if rest != "" && rest[0] != ' ' {
			return "", "", false
		}
		return v, rest, true
	}
	tok := s
	if i := strings.IndexByte(s, ' '); i >= 0 {
		tok, rest = s[:i], s[i:]
	}
	if FormatPath(tok) != tok {
		return "", "", false
	}
	return tok, rest, true
}
