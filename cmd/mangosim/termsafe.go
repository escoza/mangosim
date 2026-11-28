package main

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// termSafe is s for the terminal (RR4): s itself when it is valid UTF-8 and
// every rune is graphic (unicode.IsGraphic: no line break, tab, ESC or bidi
// override), else its strconv.Quote form. An invalid byte (a lone 0x9b is the
// 8-bit CSI) decodes as U+FFFD, which is graphic, so validity comes first.
// oc.Reason is the guest's own text, so replay prints it through this and
// never raw.
func termSafe(s string) string {
	if !utf8.ValidString(s) {
		return strconv.Quote(s)
	}
	for _, r := range s {
		if !unicode.IsGraphic(r) {
			return strconv.Quote(s)
		}
	}
	return s
}

// termSafeErr is err for the terminal: err itself when every line of its
// text is termSafe (a refusal's own line breaks, such as a Header.Diff list,
// are kept), else err quoted as one line (quotedErr, as loadBundle does).
func termSafeErr(err error) error {
	for _, l := range strings.Split(err.Error(), "\n") {
		if termSafe(l) != l {
			return quotedErr{err}
		}
	}
	return err
}

// shellANSIC is s as one bash or zsh $'...' word that expands to exactly s:
// graphic runes as they are (\, ' and ! escaped), tab, LF and CR by name, and
// each byte of any other rune, and each invalid byte, as \xHH. Bytes, not \u:
// the shell converts \u through the current locale, a \xHH is that byte in
// any locale. Always two hex digits, so a hex digit after it is not read into
// the escape. The result holds only graphic ASCII and graphic runes, so a
// terminal acts on none of it.
func shellANSIC(s string) string {
	var b strings.Builder
	b.WriteString("$'")
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == '\\' || r == '\'':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r == '\t':
			b.WriteString(`\t`)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r != '!' && n == len(string(r)) && unicode.IsGraphic(r):
			b.WriteString(s[i : i+n])
		default:
			for _, c := range []byte(s[i : i+n]) {
				fmt.Fprintf(&b, `\x%02x`, c)
			}
		}
		i += n
	}
	b.WriteByte('\'')
	return b.String()
}

// noTraceLine is the one verdict line when the re-run left no trace.
func noTraceLine(target string, seed uint64, oc outcome) string {
	return fmt.Sprintf("mangosim replay: %s seed %d: %s (%s); no trace to compare", target, seed, oc.Class, termSafe(oc.Reason))
}

// identicalLine is the one verdict line when the re-run's trace is the recorded one.
func identicalLine(target string, seed uint64, hash string, oc outcome) string {
	s := fmt.Sprintf("mangosim replay: %s seed %d: identical trace %s; class %s", target, seed, hash, oc.Class)
	if oc.Reason != "" {
		s += " (" + termSafe(oc.Reason) + ")"
	}
	return s
}
