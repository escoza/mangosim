package checker

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// Only a panic text in peerAmnesiaPanics, matched in full, is tagged after an
// amnesiac boot; any other panic stays a possible target bug (untagged), so a
// store-bug panic after another node's amnesia is not counted as amnesia-only.
// Each row is a panic of n2.0 at 3.5 s, after n0.1's amnesiac boot at 2.1 s,
// in a seed whose only other violation is tagged; untagged is 0 when the panic
// is tagged and 1 when it is not.
func TestGuestFatalPeerAmnesiaPanicText(t *testing.T) {
	// tail is the end of etcd/raft's commitTo panic, after its two numbers.
	const tail = "Was the raft log corrupted, truncated, or lost?"
	const tocommit = "tocommit(9) is out of range [lastIndex(5)]. " + tail
	for _, c := range []struct {
		name, text string
		tagged     bool
	}{
		{"etcd/raft maybeAppend conflict", "entry 5 conflict with committed entry [committed(7)]", true},
		{"etcd/raft commitTo out of range", tocommit, true},
		// Store-bug and guest-bug panics (raftguest, etcdraft): untagged.
		{"hashicorp/raft GetLog", "log not found", false},
		{"hashicorp/raft save term", "failed to save current term: write /data/raft/raft.db: I/O error", false},
		{"raft-wal sealed segment", "sealed segment has no index block", false},
		{"etcd/raft need snapshot", "need non-empty snapshot", false},
		// Near misses of each listed text (anchors, truncation, a field changed).
		{"conflict, leading text", "x entry 5 conflict with committed entry [committed(7)]", false},
		{"conflict, trailing text", "entry 5 conflict with committed entry [committed(7)] x", false},
		{"conflict, truncated", "entry 5 conflict", false},
		{"conflict, no index", "entry conflict with committed entry [committed(7)]", false},
		{"tocommit, leading text", "x " + tocommit, false},
		{"tocommit, trailing text", tocommit + " x", false},
		{"tocommit, truncated", "tocommit(9) is out of range [lastIndex(5)]", false},
		// Each numeric field of each listed text must be plain digits: a letter,
		// a sign, digits then a letter or nothing stays untagged, and so does the
		// tocommit text without its last "?".
		{"conflict, index not a number", "entry x conflict with committed entry [committed(7)]", false},
		{"conflict, negative index", "entry -5 conflict with committed entry [committed(7)]", false},
		{"conflict, index then a letter", "entry 5x conflict with committed entry [committed(7)]", false},
		{"conflict, committed not a number", "entry 5 conflict with committed entry [committed(x)]", false},
		{"conflict, negative committed", "entry 5 conflict with committed entry [committed(-7)]", false},
		{"conflict, committed then a letter", "entry 5 conflict with committed entry [committed(7x)]", false},
		{"conflict, empty committed", "entry 5 conflict with committed entry [committed()]", false},
		{"tocommit, index not a number", "tocommit(x) is out of range [lastIndex(5)]. " + tail, false},
		{"tocommit, negative index", "tocommit(-9) is out of range [lastIndex(5)]. " + tail, false},
		{"tocommit, index then a letter", "tocommit(9x) is out of range [lastIndex(5)]. " + tail, false},
		{"tocommit, empty index", "tocommit() is out of range [lastIndex(5)]. " + tail, false},
		{"tocommit, lastIndex not a number", "tocommit(9) is out of range [lastIndex(x)]. " + tail, false},
		{"tocommit, negative lastIndex", "tocommit(9) is out of range [lastIndex(-5)]. " + tail, false},
		{"tocommit, lastIndex then a letter", "tocommit(9) is out of range [lastIndex(5x)]. " + tail, false},
		{"tocommit, empty lastIndex", "tocommit(9) is out of range [lastIndex()]. " + tail, false},
		{"tocommit, no question mark", "tocommit(9) is out of range [lastIndex(5)]. Was the raft log corrupted, truncated, or lost", false},
	} {
		r := check(t, append(amnesiaRun(lostFsync, emptyBoot), line(3.5, "n2.0", "panic: "+c.text))...)
		gf := classOf(r, "guest fatal")
		want := 1
		if c.tagged {
			want = 0
		}
		if len(gf) != 1 || tagged(gf[0]) != c.tagged || r.AmnesiaUntagged != want || len(r.Violations) != 2 {
			t.Fatalf("%s: guest fatal = %q, viol=%d untagged=%d, want tagged=%t viol=2 untagged=%d (%s)",
				c.name, gf, len(r.Violations), r.AmnesiaUntagged, c.tagged, want, r.Summary())
		}
		if c.tagged && !strings.HasSuffix(gf[0], " [node-amnesia: n0.1 at 2.1s]") {
			t.Fatalf("%s: guest fatal = %q, want the n0.1 tag", c.name, gf[0])
		}
	}
}

// peerPanicSite is one of the two listed panic texts: the format string of
// its etcd/raft panic site (go.etcd.io/raft/v3 log.go), the numbers of one
// instance of it, each one digit, and the classes of the instance's characters.
// The format is copied by hand from that file, which the guest imports and
// the checker does not: no test reads the panic text out of the module.
type peerPanicSite struct {
	// name labels a failure message; "" is no site (never a row).
	name string
	// format is the panic's format string; each %d verb is a numeric field; "" is no site (never a row).
	format string
	// n holds the instance's numbers, in the order of the format's verbs, one
	// per verb and one digit each; both slots are set (every listed format has
	// two verbs), and 0 is a digit like any other, a value, never an absence.
	n [2]int
	// classes are the classes of the instance's characters, as
	// peerPanicClasses names them, in its order; nil is no class (the empty
	// format, which no row holds).
	classes []string
}

// peerPanicEdit is one edit of a listed panic text.
type peerPanicEdit struct {
	// kind names the edit, as a failure message does; "" is no kind (never a row).
	kind string
	// text is the panic text after the edit; "" is no text (one edit never empties a listed text).
	text string
	// listed says the edited text is still one of peerAmnesiaPanics; false leaves their language.
	listed bool
}

// peerPanicVerbs returns the indexes of a panic text that the %d verbs of its
// format string filled, each number being one digit: a verb takes two
// characters of the format and one of the text. A listed text may vary at
// these positions only.
func peerPanicVerbs(format string) []int {
	var out []int
	for f, k := 0, 0; f < len(format); f++ {
		if format[f] == '%' {
			out = append(out, f-k)
			k++
			f++ // the d of %d
		}
	}
	return out
}

// peerPanicStandin is one stand-in character and its class.
type peerPanicStandin struct {
	// class names the class of ch, as peerPanicClasses names it; "" is no class (the zero value is no stand-in).
	class string
	// ch is the stand-in character, one ASCII byte; 0 is no stand-in (the zero value is no stand-in).
	ch byte
}

// peerPanicMarks are the punctuation stand-ins, one per mark: those of the two
// texts (( ) [ ] . , ?) and those of a number's or a list's syntax (; : ! + -).
const peerPanicMarks = ".,;:!?()[]+-"

// peerPanicClasses are the classes of a stand-in, each with its stand-ins: the
// characters a character of another class takes and that a gap takes, one per
// class and one per punctuation mark. A tab is the whitespace of a regexp's
// \s other than a blank: no guest line carries one, so only the judgement by
// peerAmnesiaPanic sees it.
var peerPanicClasses = []struct {
	// class names the class of the characters in chars, as a failure message names it; "" is no class (never a row).
	class string
	// chars are the class's stand-in characters, one ASCII byte each; "" is no stand-in of the class (never a row).
	chars string
}{
	{"lower letter", "a"},
	{"upper letter", "A"},
	{"digit", "0"},
	{"blank", " "},
	{"tab", "\t"},
	{"punctuation", peerPanicMarks},
}

// peerPanicClass returns the class of ch, as peerPanicClasses names it: every
// character that is not a letter, a digit or a whitespace is punctuation.
func peerPanicClass(ch byte) string {
	switch {
	case 'a' <= ch && ch <= 'z':
		return "lower letter"
	case 'A' <= ch && ch <= 'Z':
		return "upper letter"
	case '0' <= ch && ch <= '9':
		return "digit"
	case ch == ' ':
		return "blank"
	case ch == '\t':
		return "tab"
	}
	return "punctuation"
}

// peerPanicSubs returns the stand-ins that replace ch, one of every class and
// never ch itself. Of its own class ch takes the next digit, another letter
// of its case (a: b, A: B) or every other punctuation mark; a blank has none
// of its own. A letter takes its own case flip as the other case's stand-in,
// and a digit every ASCII letter as well (a numeric field loosened to a
// letter range).
func peerPanicSubs(ch byte) []peerPanicStandin {
	class := peerPanicClass(ch)
	var out []peerPanicStandin
	for _, c := range peerPanicClasses {
		chars := c.chars
		switch {
		case c.class == class && class == "digit":
			next := (ch - '0' + 1) % 10
			chars = string(next + '0')
		case c.class == class && class == "lower letter":
			chars = "a"
			if ch == 'a' {
				chars = "b"
			}
		case c.class == class && class == "upper letter":
			chars = "A"
			if ch == 'A' {
				chars = "B"
			}
		case c.class == class && class == "punctuation":
			chars = strings.ReplaceAll(peerPanicMarks, string(ch), "")
		case c.class == class: // a blank: no other blank
			chars = ""
		case class == "digit" && c.class == "lower letter":
			chars = "abcdefghijklmnopqrstuvwxyz"
		case class == "digit" && c.class == "upper letter":
			chars = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
		case class == "lower letter" && c.class == "upper letter":
			chars = string(ch + 'A' - 'a')
		case class == "upper letter" && c.class == "lower letter":
			chars = string(ch + 'a' - 'A')
		}
		for k := 0; k < len(chars); k++ {
			out = append(out, peerPanicStandin{c.class, chars[k]})
		}
	}
	return out
}

// peerPanicEdits lists the edits of text, whose %d verbs filled the indexes
// verbs, each made alone:
//   - at every character, its stand-ins of every class (peerPanicSubs) and
//     its deletion;
//   - at every gap, the one before the first character and the one after the
//     last included, one stand-in of every class (peerPanicClasses) and a copy
//     of each neighbouring character (a doubled character);
//   - at every %d field, its digit to a decimal (5.0): the one number form two
//     characters away from a digit, so out of reach of the edits above.
//
// An edit keeps the text in the regexp's language only by leaving digits, at
// least one, in every %d field: a digit replaced by the next one, or a digit
// or a doubling inserted at one of a field's two gaps. The numbers are one
// digit, so a deleted digit empties its field.
func peerPanicEdits(text string, verbs []int) []peerPanicEdit {
	at := func(i int) bool { return i >= 0 && i < len(text) && slices.Contains(verbs, i) }
	var out []peerPanicEdit
	add := func(kind, s string, listed bool) { out = append(out, peerPanicEdit{kind, s, listed}) }
	// insert puts s into the gap i: listed when s is a digit next to a field's.
	insert := func(i int, kind string, s byte) {
		add(kind, text[:i]+string(s)+text[i:], '0' <= s && s <= '9' && (at(i-1) || at(i)))
	}
	for i := 0; i <= len(text); i++ {
		if i < len(text) {
			head, rest := text[:i], text[i+1:]
			for _, s := range peerPanicSubs(text[i]) {
				add(peerPanicClass(text[i])+" to "+s.class, head+string(s.ch)+rest, at(i) && s.class == "digit")
			}
			add("delete", head+rest, false)
			if at(i) {
				add("digit to a decimal", head+string(text[i])+".0"+rest, false)
			}
		}
		for _, c := range peerPanicClasses {
			for k := 0; k < len(c.chars); k++ {
				insert(i, "insert "+c.class, c.chars[k])
			}
		}
		if i > 0 {
			insert(i, "double", text[i-1]) // a copy of the left neighbour
		}
		if i < len(text) && (i == 0 || text[i-1] != text[i]) {
			insert(i, "double", text[i]) // a copy of the right neighbour, once between two alike
		}
	}
	return out
}

// peerPanicSites are the listed panic sites, one row per regexp of
// peerAmnesiaPanics and in no order of its own: each test pairs a row with
// the regexp built from its format. Both formats are the panic texts of
// go.etcd.io/raft/v3 log.go as v3.6.0 and v3.7.0 spell them (maybeAppend and
// commitTo), the two versions the guests build against.
var peerPanicSites = []peerPanicSite{
	// log.go raftLog.maybeAppend, with the numbers of peerPanic.
	{"conflict", "entry %d conflict with committed entry [committed(%d)]", [2]int{5, 7}, []string{"lower letter", "digit", "blank", "punctuation"}},
	// raftLog.commitTo, as seed 83807 printed it.
	{"tocommit", "tocommit(%d) is out of range [lastIndex(%d)]. Was the raft log corrupted, truncated, or lost?", [2]int{9, 5}, []string{"lower letter", "upper letter", "digit", "blank", "punctuation"}},
}

// peerPanicDup ties the rows of peerPanicSites and the strings of listed (the
// source of each regexp of peerAmnesiaPanics) to a one-to-one pairing, past
// the length test the regexp test already makes: "" when no two rows share a
// name, no two share a format and no two strings of listed are equal, else
// one line naming the kind (name, format or regexp) and the duplicated value.
// Without it a row copied from its neighbour and left partly edited passes
// the per-row pairing of TestGuestFatalPeerAmnesiaPanicRegexp and a listed
// regexp loses its row unheard (R30). The scan order is fixed, pair by pair
// with the name, the format and then the regexp strings first: the first
// duplicate found wins, so the message never depends on map iteration.
func peerPanicDup(sites []peerPanicSite, listed []string) string {
	for i := 1; i < len(sites); i++ {
		for j := 0; j < i; j++ {
			if sites[i].name == sites[j].name {
				return fmt.Sprintf("two sites are named %q", sites[i].name)
			}
			if sites[i].format == sites[j].format {
				return fmt.Sprintf("two sites have the format %q", sites[i].format)
			}
		}
	}
	for i := 1; i < len(listed); i++ {
		for j := 0; j < i; j++ {
			if listed[i] == listed[j] {
				return fmt.Sprintf("two listed regexps are %q", listed[i])
			}
		}
	}
	return ""
}

// TestPeerPanicDup pins peerPanicDup itself: the real tables pass it, and a
// row copied from its neighbour, two rows that differ only in a name, two
// that differ only in a format and one listed regexp twice each fail it with
// a message naming the duplicated value.
func TestPeerPanicDup(t *testing.T) {
	var realListed []string
	for _, re := range peerAmnesiaPanics {
		realListed = append(realListed, re.String())
	}
	copied := append([]peerPanicSite(nil), peerPanicSites...)
	copied[1] = copied[0]
	for _, c := range []struct {
		name     string
		sites    []peerPanicSite
		listed   []string
		dup      string // the duplicated value; "" = peerPanicDup must pass them
		wantWord string // the kind the message names; "" with dup
	}{
		{"the real tables", peerPanicSites, realListed, "", ""},
		{"row 2 a copy of row 1", copied, realListed, "conflict", "name"},
		// Differ only in a name (same format): kills a mutant that drops the
		// format comparison.
		{"two sites differ only in a name", []peerPanicSite{
			{"conflict", "entry %d conflict", [2]int{5, 7}, nil},
			{"tocommit", "entry %d conflict", [2]int{5, 7}, nil},
		}, realListed, "entry %d conflict", "format"},
		// Differ only in a format (same name): kills a mutant that drops the
		// name comparison.
		{"two sites differ only in a format", []peerPanicSite{
			{"conflict", "entry %d conflict", [2]int{5, 7}, nil},
			{"conflict", "tocommit(%d) lost", [2]int{5, 7}, nil},
		}, realListed, "conflict", "name"},
		// The regexp strings, not the sites, are duplicated. dup is the
		// quoted form: the helper %q-quotes the duplicated value in its
		// message, and the regexp source carries backslashes.
		{"one listed regexp twice", peerPanicSites, []string{realListed[0], realListed[0]}, fmt.Sprintf("%q", realListed[0]), "regexp"},
	} {
		got := peerPanicDup(c.sites, c.listed)
		if c.dup == "" {
			if got != "" {
				t.Fatalf("%s: %q, want \"\"", c.name, got)
			}
			continue
		}
		if !strings.Contains(got, c.dup) || !strings.Contains(got, c.wantWord) {
			t.Fatalf("%s: %q, want a message naming %q as a %s", c.name, got, c.dup, c.wantWord)
		}
	}
}

// TestGuestFatalPeerAmnesiaPanicTextSubstitution (review of #1929, round 2;
// review 4264, round 1) is a substitution property over the two listed texts:
// one instance of each site, and every edit of peerPanicEdits alone. An edited
// text is not tagged, unless the edit stays in the regexp's language on
// purpose: digits, at least one, left in every %d field (another digit, or a
// digit or a doubling inserted next to one). The oracle is the panic site's
// format string, never the regexp: its %d verbs are the only positions a
// listed text may vary at. So a regexp loosened at any character to any
// character class (an anchor dropped, a (?i) prefix, `\.` turned into `.` or
// `,`, a `[` that takes `(`, a sign or a decimal in a numeric field, a letter
// class for a letter, a blank before the last `?`) fails here, where the row
// test's hand-written near misses pass it. Each edit is judged twice: by
// peerAmnesiaPanic, the regexp's language exactly, and by Check, the tag on
// the guest fatal, for every text a guest line can carry (a line's fields are
// joined by one blank, so a doubled blank or a tab reads as the unchanged
// text). The enumeration is fixed: no draws, so -shuffle and -count change
// nothing.
func TestGuestFatalPeerAmnesiaPanicTextSubstitution(t *testing.T) {
	for _, c := range peerPanicSites {
		text := fmt.Sprintf(c.format, c.n[0], c.n[1])
		verbs := peerPanicVerbs(c.format)
		// want is every kind that must leave the language at least once: a
		// stand-in of every class for a character of every class of the text,
		// one inserted of every class, a deletion, a doubling and a decimal.
		// Another digit stays in the language, and a blank has no other blank.
		var want []string
		for _, x := range c.classes {
			for _, y := range peerPanicClasses {
				if x == y.class && x != "lower letter" && x != "upper letter" && x != "punctuation" {
					continue
				}
				want = append(want, x+" to "+y.class)
			}
		}
		for _, y := range peerPanicClasses {
			want = append(want, "insert "+y.class)
		}
		want = append(want, "delete", "double", "digit to a decimal")

		var in int
		outs, carried := map[string]int{}, map[string]int{}
		for _, e := range peerPanicEdits(text, verbs) {
			if got := peerAmnesiaPanic(e.text); got != e.listed {
				t.Fatalf("%s: %s -> %q: listed=%t, want %t", c.name, e.kind, e.text, got, e.listed)
			}
			if e.listed {
				in++
			} else {
				outs[e.kind]++
			}
			if strings.Join(strings.Fields(e.text), " ") != e.text {
				continue // no guest line carries this text: its fields would be read joined by one blank
			}
			carried[e.kind]++
			gf := classOf(check(t, append(amnesiaRun(lostFsync, emptyBoot), line(3.5, "n2.0", "panic: "+e.text))...), "guest fatal")
			if len(gf) != 1 || tagged(gf[0]) != e.listed {
				t.Fatalf("%s: %s -> %q: guest fatal = %q, want tagged=%t", c.name, e.kind, e.text, gf, e.listed)
			}
		}
		// Not vacuous: at each %d field exactly five edits stay in the language
		// (another digit; a digit and a doubling at each of its two gaps), every
		// kind in want leaves it, and every kind in want but those whose stand-in
		// is a blank or a tab, which no guest line carries, reaches Check.
		if in != 5*len(verbs) {
			t.Fatalf("%s: %d edits stay in the language, want %d", c.name, in, 5*len(verbs))
		}
		for _, k := range want {
			uncarried := strings.HasSuffix(k, " to blank") || strings.HasSuffix(k, " to tab") || k == "insert blank" || k == "insert tab"
			if outs[k] == 0 || (!uncarried && carried[k] == 0) {
				t.Fatalf("%s: %d edits of kind %q leave the language and %d of the kind reach Check, want at least one of each unless its stand-in is a blank or a tab",
					c.name, outs[k], k, carried[k])
			}
		}
	}
}

// peerPanicRegexp returns the source of the regexp of a listed panic site
// with this format string: ^, then every literal character of the format as
// regexp.QuoteMeta spells it and every verb by its mapping, then $. The one
// mapping is %d to \d+ (a numeric field: one or more digits, and no sign,
// blank or letter). Any other verb, %% included, is refused: a field with no
// mapping is never guessed at.
func peerPanicRegexp(format string) (string, error) {
	var b strings.Builder
	b.WriteString(`^`)
	lit := 0 // the first character of the format's literal run not written yet
	for i := 0; i < len(format); i++ {
		if format[i] != '%' {
			continue
		}
		b.WriteString(regexp.QuoteMeta(format[lit:i]))
		if i+1 >= len(format) || format[i+1] != 'd' {
			verb := format[i:]
			if len(verb) > 2 {
				verb = verb[:2]
			}
			return "", fmt.Errorf("format %q: verb %q at byte %d has no mapping", format, verb, i)
		}
		b.WriteString(`\d+`)
		i++ // the d of %d
		lit = i + 1
	}
	b.WriteString(regexp.QuoteMeta(format[lit:]))
	b.WriteString(`$`)
	return b.String(), nil
}

// TestPeerPanicRegexp pins peerPanicRegexp itself. The site rows above hold
// two %d verbs each, so the cases they leave are here: no verb, one verb, two
// in a row, a literal on either side of a verb, every mark QuoteMeta escapes
// before a verb and after the last one, and each unmapped verb refused.
func TestPeerPanicRegexp(t *testing.T) {
	for _, c := range []struct {
		format string
		want   string // the regexp's source; "" = refused
	}{
		{"", `^$`},
		{"plain text", `^plain text$`},
		{"%d", `^\d+$`},
		{"%d%d", `^\d+\d+$`},
		{"%dentry", `^\d+entry$`},
		{"entry%d", `^entry\d+$`},
		{"a.b?[x]{2}|^$\\()+*-%d", `^a\.b\?\[x\]\{2\}\|\^\$\\\(\)\+\*-\d+$`},
		{"%d (x).[y]?", `^\d+ \(x\)\.\[y\]\?$`},
		{"(a)%d.[b]", `^\(a\)\d+\.\[b\]$`},
		// Refused: a % that ends the format, a literal % (%%), a verb of
		// another field, a flag, a width, and one unmapped verb among mapped
		// ones (the whole format, not the one verb).
		{"50%", ""},
		{"%%", ""},
		{"%s", ""},
		{"%+d", ""},
		{"%5d", ""},
		{"x %v at %d", ""},
	} {
		got, err := peerPanicRegexp(c.format)
		if c.want == "" {
			if err == nil {
				t.Fatalf("%q: regexp %q, want a refusal", c.format, got)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Fatalf("%q: regexp %q, %v, want %q", c.format, got, err, c.want)
		}
	}
}

// TestGuestFatalPeerAmnesiaPanicRegexp is the structural oracle the
// substitution property (TestGuestFatalPeerAmnesiaPanicTextSubstitution)
// cannot be: the source of a listed regexp is exactly what its panic site's
// format string spells (peerPanicRegexp), so the regexp is loosened at no
// character, whatever the class. The property judges one instance's edits by
// the regexp's language, so it sees a widening only through a stand-in
// character, one per class (peerPanicClasses): a mark outside the stand-ins
// (`\][./] Was`), another letter of the stand-in's class (`[VW]as the`), a
// mark of another class in a class (`[\[{]lastIndex`), a numeric field that
// takes an underscore or any Unicode digit (`[\d_]+`, `\pN+`) all keep every
// stand-in edit out of the language and pass it. Here each such regexp
// differs from its format's shape. The formats are peerPanicSites', copied
// from upstream (see peerPanicSite); this oracle ties a regexp to its format
// and the real-trace test ties a format's text to what the guest printed.
// No listed regexp differs from its format's shape. A site that must differ
// (two spellings of one text, a field narrowed on purpose) gets its own case
// in this test with its regexp and the reason, never a skip of the oracle.
func TestGuestFatalPeerAmnesiaPanicRegexp(t *testing.T) {
	if len(peerAmnesiaPanics) != len(peerPanicSites) {
		t.Fatalf("%d listed regexps for %d sites: a regexp added to or removed from peerAmnesiaPanics adds or removes its row of peerPanicSites",
			len(peerAmnesiaPanics), len(peerPanicSites))
	}
	var listed []string
	for _, re := range peerAmnesiaPanics {
		listed = append(listed, re.String())
	}
	if msg := peerPanicDup(peerPanicSites, listed); msg != "" {
		t.Fatalf("%s", msg)
	}
	for _, c := range peerPanicSites {
		want, err := peerPanicRegexp(c.format)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		n := 0
		for _, re := range peerAmnesiaPanics {
			if re.String() == want {
				n++
			}
		}
		if n != 1 {
			t.Fatalf("%s: %d of the listed regexps are %q, want exactly one; listed: %q", c.name, n, want, listed)
		}
	}
}

// Two amnesiac boots, n0.1 at 2.1 s and n1.1 at 4.1 s: a listed peer panic
// between them names only the first boot, one after both names both, and one
// before both is untagged (every boot is a candidate, not only the first or
// the last one).
func TestGuestFatalPeerAmnesiaTwoBoots(t *testing.T) {
	second := []string{hostLn(3.8, "n1.0", lostFsync), hostLn(4, "n1.0", "KILL (power loss)"), hostLn(4, "n1.0", crashLost),
		line(4.1, "n1.1", "APPEND 1 1 1 bd1e6aba"), line(4.1, "n1.1", "APPEND 2 1 1 bc1e6927")}
	for _, c := range []struct {
		name string
		at   float64
		tag  string // "" = untagged
	}{
		{"before both", 1.5, ""},
		{"between", 3.5, " [node-amnesia: n0.1 at 2.1s]"},
		{"after both", 4.5, " [node-amnesia: n0.1 at 2.1s; n1.1 at 4.1s]"},
	} {
		ls := append(amnesiaRun(lostFsync, emptyBoot), second...)
		ls = append(ls, line(c.at, "n2.0", peerPanic))
		r := check(t, ls...)
		if len(r.Amnesia) != 2 {
			t.Fatalf("%s: Amnesia = %q, want the boots of n0.1 and n1.1", c.name, r.Amnesia)
		}
		gf := classOf(r, "guest fatal")
		if len(gf) != 1 || tagged(gf[0]) != (c.tag != "") || (c.tag != "" && !strings.HasSuffix(gf[0], c.tag)) {
			t.Fatalf("%s: guest fatal = %q, want tag %q", c.name, gf, c.tag)
		}
	}
}

// On the real etcdraft seed 83807 trace (n0.1 booted empty at 9.731s), a
// first-incarnation n1.0 panic after the boot is tagged only for a listed
// text: etcd/raft's commitTo panic is tagged, while "need non-empty snapshot"
// (the text this very trace prints on n2.1, a restart) stays untagged on an
// incarnation 0 and adds one untagged violation (139 -> 140).
func TestGuestFatalRealTraceStoreBugPanicUntagged(t *testing.T) {
	tr := realTrace(t, "etcdraft-s83807")
	for _, c := range []struct {
		text                  string
		tagged, untagged, all int
	}{
		{"tocommit(9) is out of range [lastIndex(5)]. Was the raft log corrupted, truncated, or lost?", 196, 139, 335},
		{"need non-empty snapshot", 195, 140, 335},
	} {
		r := Check(append(slices.Clone(tr), "24.980000000 n1.0  | panic: "+c.text+"\n"...), 3)
		if len(r.Violations) != c.all || r.AmnesiaTagged != c.tagged || r.AmnesiaUntagged != c.untagged {
			t.Fatalf("%q: viol=%d tagged=%d untagged=%d, want %d/%d/%d", c.text,
				len(r.Violations), r.AmnesiaTagged, r.AmnesiaUntagged, c.all, c.tagged, c.untagged)
		}
		wantTagged := c.untagged == 139
		if gf := classOf(r, "guest fatal"); len(gf) != 1 || tagged(gf[0]) != wantTagged {
			t.Fatalf("%q: guest fatal = %q, want tagged=%t", c.text, gf, wantTagged)
		}
	}
}
