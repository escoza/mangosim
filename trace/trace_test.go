package trace

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// sameSet compares two sets: missing is in want but not got, extra in got
// but not want, each sorted. Equal sets give two empty lists.
func sameSet(got, want map[string]bool) (missing, extra []string) {
	for w := range want {
		if !got[w] {
			missing = append(missing, w)
		}
	}
	for g := range got {
		if !want[g] {
			extra = append(extra, g)
		}
	}
	sort.Strings(missing)
	sort.Strings(extra)
	return missing, extra
}

// pkgConsts is every string constant of the package in dir ("../disk",
// "../trace"), by name.
func pkgConsts(t *testing.T, fset *token.FileSet, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	files, _ := filepath.Glob(dir + "/*.go")
	for _, fn := range files {
		if strings.HasSuffix(fn, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, fn, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			g, ok := d.(*ast.GenDecl)
			if !ok || g.Tok != token.CONST {
				continue
			}
			for _, s := range g.Specs {
				vs := s.(*ast.ValueSpec)
				for i, v := range vs.Values {
					if lit, ok := v.(*ast.BasicLit); ok && lit.Kind == token.STRING {
						u, _ := strconv.Unquote(lit.Value)
						out[vs.Names[i].Name] = u
					}
				}
			}
		}
	}
	return out
}

// tracefFirstWords derives the host first words from every host tracef
// site's resolved format (hostTracef, so a call form or format it refuses
// fails here too). A format whose first word starts with a verb fails t
// with its position. The guest writer's exact format "| %s" is left out
// and its sites returned. A first word that holds a verb gives its literal
// part up to the verb as a prefix ("conn=%d": "conn="); every other first
// word is a word. header is the format of tracef's own prefix Fprintf.
func tracefFirstWords(t *testing.T) (words, prefixes map[string]bool, guest []string, header string, formats map[string]bool) {
	t.Helper()
	sc := hostTracef(t)
	formats, words, prefixes = map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, s := range sc.sites {
		pos := s.File + ":" + strconv.Itoa(s.Line)
		if s.Format == "| %s" {
			guest = append(guest, pos)
			continue
		}
		formats[s.Format] = true
		w, _, _ := strings.Cut(s.Format, " ")
		switch i := strings.IndexByte(w, '%'); {
		case i == 0 || w == "":
			t.Errorf("%s: tracef format %q starts with a verb or a space", pos, s.Format)
		case i > 0:
			prefixes[w[:i]] = true
		default:
			words[w] = true
		}
	}
	return words, prefixes, guest, sc.header, formats
}

// The deferred-kill spellings are the four literals host/sim.go prints
// (an oracle written for this test, sharing no code with kill.go), in
// matching order, and the host's KILL formats are exactly an allowlist: the
// plain kill, the two power-loss lines, a child's signal, and the deferred
// set. A new deferred spelling printed by host fails here until KillDeferred
// or KillAfter holds it, so every reader matching through them follows; a
// spelling in the set the host no longer prints fails too.
func TestKillSpellings(t *testing.T) {
	if want := []string{"KILL (deferred: fsync in progress)", "KILL (deferred: disk op)"}; !slices.Equal(KillDeferred, want) {
		t.Errorf("KillDeferred = %q, want %q", KillDeferred, want)
	}
	if want := []string{"KILL (after fsync)", "KILL (after disk op)"}; !slices.Equal(KillAfter, want) {
		t.Errorf("KillAfter = %q, want %q", KillAfter, want)
	}
	for _, c := range []struct {
		msg             string
		deferred, after bool
	}{
		{"KILL (deferred: fsync in progress)", true, false},
		{"KILL (deferred: disk op)", true, false},
		{"KILL (after fsync)", false, true},
		{"KILL (after disk op)", false, true},
		{"KILL", false, false},
		{"KILL (power loss)", false, false},
		{"KILL (deferred: disk op) ", false, false},
		{"KILL (after disk op)\r", false, false},
		{"", false, false},
	} {
		if d, a := IsKillDeferred(c.msg), IsKillAfter(c.msg); d != c.deferred || a != c.after {
			t.Errorf("%q: IsKillDeferred %v, IsKillAfter %v; want %v, %v", c.msg, d, a, c.deferred, c.after)
		}
	}
	_, _, _, _, formats := tracefFirstWords(t)
	got := map[string]bool{}
	for f := range formats {
		if f == "KILL" || strings.HasPrefix(f, "KILL ") {
			got[f] = true
		}
	}
	want := map[string]bool{"KILL": true, "KILL (power loss)": true, "KILL (power loss, process down)": true, "KILL signal %d": true}
	for _, m := range append(slices.Clone(KillDeferred), KillAfter...) {
		want[m] = true
	}
	if m, x := sameSet(got, want); len(m)+len(x) != 0 {
		t.Errorf("host KILL formats: in the allowlist but not printed %q, printed but not allowed %q", m, x)
	}
}

// The checker's host first words are exactly the host source's (SPEC.md
// invariant 22): a tracef format added, removed or reworded in host/*.go
// or disk/trace.go fails here until HostWords or HostPrefixes follows. It
// also pins tracef's prefix format, so whoWidth and timeFrac follow too.
func TestHostWordsMatchTracefFormats(t *testing.T) {
	words, prefixes, guest, header, _ := tracefFirstWords(t)
	if want := "%d.%0" + strconv.Itoa(timeFrac) + "d %-" + strconv.Itoa(whoWidth) + "s "; header != want {
		t.Errorf("tracef prefix format %q, want %q (timeFrac, whoWidth)", header, want)
	}
	if len(guest) == 0 {
		t.Errorf("no guest writer: no tracef call with the format %q", "| %s")
	}
	t.Logf("guest writer \"| %%s\" left out at %v; %d host words, %d prefixes", guest, len(words), len(prefixes))
	if m, x := sameSet(HostWords, words); len(m)+len(x) != 0 {
		t.Errorf("HostWords: missing %q, not in the source %q", m, x)
	}
	pm := map[string]bool{}
	for _, p := range HostPrefixes {
		pm[p] = true
	}
	if m, x := sameSet(pm, prefixes); len(m)+len(x) != 0 {
		t.Errorf("HostPrefixes: missing %q, not in the source %q", m, x)
	}
	var short []string
	for w := range words {
		if len(w) <= 2 {
			short = append(short, w)
		}
	}
	sort.Strings(short)
	t.Logf("host words of 1 or 2 bytes: %q", short)
}

// hostWordsOracle is the hand literal of HostWords and HostPrefixes as
// trace.go held it on main, before the kinds table (PR-1) derived the two
// from Kinds: every host tracef format's first word, transcribed by hand
// and pinned to the source by TestHostWordsMatchTracefFormats. The derived
// sets must equal it, so a row that adds, drops or rewords a first word
// stays a visible diff (checker/SPEC.md invariant 22). hostPrefixesOracle
// lists its prefixes in the order hostWords appends them: that of their
// first Kinds row.
var (
	hostWordsOracle = map[string]bool{
		"BAD": true, "CLOCK": true, "CROSS-FILE": true, "DISK": true, "FS": true, "KILL": true, "LIVENESS": true, "PAUSE": true,
		"SLOW": true, "SUPERVISOR": true, "accept": true, "branch": true, "close": true, "crash": true, "dial": true,
		"disk": true, "disk:": true, "drop": true, "error": true, "exec": true, "exit": true, "faults": true,
		"held": true, "isolate-leader": true, "isolate-leader:": true, "link": true, "listen": true,
		"pctcp": true, "pipe": true, "plan": true, "quiescent:": true, "run": true, "spawn": true,
		"spinyield": true, "stop": true, "udp": true, "unsupported": true, "xsys:": true,
	}
	hostPrefixesOracle = []string{"conn="}
)

// TestHostWordsDerived: the sets derived from Kinds equal the hand literal
// main held (hostWordsOracle). HostWords is a map, so it is compared as a
// set; HostPrefixes is a slice that hostWords appends to once per prefix,
// so it is compared as an ordered slice (same length, same elements in the
// same order): a dropped dedupe or a shifted row shows, where a set compare
// let the duplicate through.
func TestHostWordsDerived(t *testing.T) {
	if m, x := sameSet(HostWords, hostWordsOracle); len(m)+len(x) != 0 {
		t.Errorf("HostWords: missing %q, not in the oracle %q", m, x)
	}
	if !slices.Equal(HostPrefixes, hostPrefixesOracle) {
		t.Errorf("HostPrefixes = %q, want %q (same length, same order)", HostPrefixes, hostPrefixesOracle)
	}
}

// TestKindsMatchSource: the Kinds table equals the host source both ways
// — every host tracef site's
// resolved format is exactly one row's Format (the guest writer's "| %s"
// its one Guest row), and every row's Format is written by at least one
// site — and the rows are well formed: names and formats unique and
// non-empty, every Doc one plain sentence, Guest only on the guest
// writer's row. (The five disk rows are pinned to disk's own constants by
// TestDiskRowsPinDisk in kinds_disk_test.go, an external test file:
// disk imports trace, so this internal one cannot import it back.)
func TestKindsMatchSource(t *testing.T) {
	src := map[string]int{}
	for _, s := range tracefSites(t) {
		src[s.Format]++
	}
	rows, names := map[string]int{}, map[string]bool{}
	for _, k := range Kinds {
		if k.Name == "" {
			t.Error("a row of Kinds has no Name")
		} else if names[k.Name] {
			t.Errorf("Kinds: two rows named %q", k.Name)
		}
		names[k.Name] = true
		if k.Format == "" {
			t.Errorf("Kinds row %q has no Format", k.Name)
		}
		if k.Doc == "" || strings.Contains(k.Doc, "\n") || !strings.HasSuffix(k.Doc, ".") {
			t.Errorf("Kinds row %q: Doc %q is not one plain sentence", k.Name, k.Doc)
		}
		if k.Guest && k.Format != FmtGuestOut {
			t.Errorf("Kinds row %q: Guest with format %q, want only the guest writer's", k.Name, k.Format)
		}
		rows[k.Format]++
		if src[k.Format] == 0 {
			t.Errorf("Kinds row %q: format %q is no host site's format", k.Name, k.Format)
		}
	}
	for f := range src {
		if rows[f] != 1 {
			t.Errorf("host format %q: %d rows of Kinds, want exactly one", f, rows[f])
		}
	}
}

// literalErrors enforces the literal ban that closes refactor step 11:
// every host tracef site's format is a trace.Kinds (or disk) constant, so
// a literal format in host/ is an error; each error names the file, the
// line and the format, and says the format must move to a trace.Kinds
// constant. The errors follow the sites' order.
func literalErrors(sites []tracefSite) []string {
	var errs []string
	for _, s := range sites {
		if !s.Const {
			errs = append(errs, fmt.Sprintf("%s:%d holds a literal tracef format %q; a literal format in host/ is not allowed: move it to a trace.Kinds constant", s.File, s.Line, s.Format))
		}
	}
	return errs
}

// TestNoLiteral: the live half scans the host source and holds no literal
// tracef format (the review's positive control plants one and re-runs this
// test), and the table pins literalErrors on each shape: the clean rows it
// passes and the literal rows it refuses, with the full error text.
func TestNoLiteral(t *testing.T) {
	for _, e := range literalErrors(tracefSites(t)) {
		t.Error(e)
	}
	con := tracefSite{File: "a.go", Line: 1, Format: FmtCloseUDP, Const: true}
	litA := tracefSite{File: "a.go", Line: 3, Format: "y %d"}
	litB := tracefSite{File: "b.go", Line: 7, Format: "x %d"}
	litErr := func(f string, line int, fmtStr string) string {
		return fmt.Sprintf("%s:%d holds a literal tracef format %q; a literal format in host/ is not allowed: move it to a trace.Kinds constant", f, line, fmtStr)
	}
	for _, c := range []struct {
		name  string
		sites []tracefSite
		want  []string // the full errors, in order; nil for none
	}{
		{"all constant", []tracefSite{con, {File: "b.go", Line: 2, Format: FmtCloseUDP, Const: true}}, nil},
		{"no sites", nil, nil},
		{"one literal", []tracefSite{con, litB}, []string{litErr("b.go", 7, "x %d")}},
		{"two literals, two files, in file order", []tracefSite{litA, con, litB}, []string{litErr("a.go", 3, "y %d"), litErr("b.go", 7, "x %d")}},
	} {
		if errs := literalErrors(c.sites); !slices.Equal(errs, c.want) {
			t.Errorf("%s: errors %q, want %q", c.name, errs, c.want)
		}
	}
}

// noWho is a timed line whose who field is empty: the time and its
// separator space, then the six spaces an empty "%-5s" who field and the
// field separator after it print, then text. Parse refuses it before
// it can read a host word or the guest separator (the first space after
// the time is the who field's start, so its length is 0), whatever text
// follows (#513 review round 12, pre-review of round 11 candidate 2).
func noWho(text string) string { return "1.000000000 " + strings.Repeat(" ", 6) + text }

// Parse on hand rows: one per rule of the grammar. The expected Pre
// (T, Who, Node, Inc), Msg and HasBar are literals written for this table,
// an oracle that shares no code with the parse under test (#513 review
// rounds 16-17: a table that read only Pre.Who let a dropped host time
// survive, and one without trailing-space and bar-holding messages let a
// trimmed or shifted Msg survive).
func TestClassifyGrammar(t *testing.T) {
	const sec = 1_000_000_000
	for _, c := range []struct {
		name, line string
		kind       Kind
		who, msg   string
		t          int64 // the expected prefix time, in nanoseconds
		node, inc  int   // the expected node and incarnation of a guest who
		bar        bool  // the expected HasBar, a literal written for this row
	}{
		{"guest, 4-byte who", "17.000000000 n3.0  | CLIENT DONE ops=40", Guest, "n3.0", "CLIENT DONE ops=40", 17 * sec, 3, 0, true},
		{"guest, 5-byte who", "1.000000000 n10.0 | x", Guest, "n10.0", "x", sec, 10, 0, true},
		{"guest, 6-byte who", "1.000000000 n10.12 | x", Guest, "n10.12", "x", sec, 10, 12, true},
		{"guest, empty msg", "1.000000000 n1.0  | ", Guest, "n1.0", "", sec, 1, 0, true},
		{"guest, msg ends in a space", "1.000000000 n1.0  | x ", Guest, "n1.0", "x ", sec, 1, 0, true},
		{"guest, msg only spaces", "1.000000000 n1.0  |   ", Guest, "n1.0", "  ", sec, 1, 0, true},
		{"guest, msg holds a bar", "1.000000000 n1.0  | a | b", Guest, "n1.0", "a | b", sec, 1, 0, true},
		{"host word", "1.000000000 sim   LIVENESS core=n0", Host, "sim", "LIVENESS core=n0", sec, 0, 0, false},
		{"host word, 5-byte who", "1.000000000 n10.0 exit 2", Host, "n10.0", "exit 2", sec, 0, 0, false},
		{"host word alone", "1.000000000 n0.0  stop", Host, "n0.0", "stop", sec, 0, 0, false},
		{"host word, msg ends in a space", "1.000000000 sim   stop ", Host, "sim", "stop ", sec, 0, 0, false},
		{"host verb prefix", "1.000000000 net   conn=3 ok", Host, "net", "conn=3 ok", sec, 0, 0, false},
		{"host disk const", "1.000000000 n0.0  disk: EIO write", Host, "n0.0", "disk: EIO write", sec, 0, 0, false},
		{"host quotes | ", "1.300000000 n1.0  spawn by n0.0: sh -c a | b", Host, "n1.0", "spawn by n0.0: sh -c a | b", 1_300_000_000, 0, 0, true},
		{"host 2-byte word", "1.000000000 n0.0  FS READ-ONLY until the end", Host, "n0.0", "FS READ-ONLY until the end", sec, 0, 0, false},
		{"host 4-byte word with | ", "1.000000000 n0.0  DISK FULL | x", Host, "n0.0", "DISK FULL | x", sec, 0, 0, true},
		{"host msg ends in a bar and space", "1.000000000 n0.0  DISK x | ", Host, "n0.0", "DISK x | ", sec, 0, 0, true},
		{"untimed", "seed 7", Untimed, "", "", 0, 0, 0, false},
		{"untimed empty", "", Untimed, "", "", 0, 0, 0, false},
		{"refused: pad insert", "17.000000000 n3.0 x | CLIENT DONE ops=40", Refused, "", "CLIENT DONE ops=40", 0, 0, 0, true},
		{"refused: pad short", "17.000000000 n3.0 | CLIENT DONE ops=40", Refused, "", "CLIENT DONE ops=40", 0, 0, 0, true},
		{"refused: pad long", "17.000000000 n3.0   | CLIENT DONE ops=40", Refused, "", "CLIENT DONE ops=40", 0, 0, 0, true},
		{"refused: tab pad", "17.000000000 n3.0\t | CLIENT DONE ops=40", Refused, "", "CLIENT DONE ops=40", 0, 0, 0, true},
		{"refused: two spaces after time", "17.000000000  n3.0  | x", Refused, "", "x", 0, 0, 0, true},
		{"refused: |x", "1.200000000 n3.0  |H ok 2 6 0.1", Refused, "", "", 0, 0, 0, false},
		{"refused: guest who not a node", "1.000000000 sim   | x", Refused, "", "x", 0, 0, 0, true},
		{"refused: not a host word", "1.000000000 sim   hello", Refused, "", "", 0, 0, 0, false},
		{"refused: host word with a suffix", "1.000000000 sim   LIVENESSx core", Refused, "", "", 0, 0, 0, false},
		{"refused: verb prefix as a word", "1.000000000 net   conn x", Refused, "", "", 0, 0, 0, false},
		{"refused: host word with a prefix", "1.000000000 sim   xrun", Refused, "", "", 0, 0, 0, false},
		{"refused: 2-byte word with |", "1.000000000 n0.0  FS x | y", Refused, "", "y", 0, 0, 0, true},
		{"refused: who only", "1.000000000 sim", Refused, "", "", 0, 0, 0, false},
		{"refused: who then pad only", "1.000000000 sim   ", Refused, "", "", 0, 0, 0, false},
		{"refused: untimed with |", "1.20000000 n3.0  | x", Refused, "", "x", 0, 0, 0, true},
		{"refused: untimed host-like with |", "x n0.0  error x | APPLY 5 3 ff", Refused, "", "APPLY 5 3 ff", 0, 0, 0, true},
		{"refused: empty who before a host word", noWho("stop"), Refused, "", "", 0, 0, 0, false},
		{"refused: empty who before conn=", noWho("conn=3 ok"), Refused, "", "", 0, 0, 0, false},
		{"refused: empty who before disk:", noWho("disk: EIO write"), Refused, "", "", 0, 0, 0, false},
		{"refused: empty who before a 2-byte word", noWho("FS READ-ONLY until the end"), Refused, "", "", 0, 0, 0, false},
		{"refused: empty who before a word with |", noWho("spawn x | y"), Refused, "", "y", 0, 0, 0, true},
		{"refused: empty who before the separator", noWho("| x"), Refused, "", "x", 0, 0, 0, true},
		{"refused: pad byte before a host word", "1.000000000 sim x stop", Refused, "", "", 0, 0, 0, false},
		{"refused: pad byte before the separator", "1.000000000 n3.0 x| CLIENT DONE ops=40", Refused, "", "", 0, 0, 0, false},
	} {
		l := Parse(c.line)
		if l.Kind != c.kind || l.Pre != (Prefix{T: c.t, Who: c.who, Node: c.node, Inc: c.inc}) || l.Msg != c.msg || l.HasBar != c.bar {
			t.Errorf("%s (%q): kind %d pre %+v msg %q hasBar %v, want %d %+v %q %v", c.name, c.line, l.Kind, l.Pre, l.Msg, l.HasBar, c.kind,
				Prefix{T: c.t, Who: c.who, Node: c.node, Inc: c.inc}, c.msg, c.bar)
		}
	}
}

// editAlphabet is the byte set of the one-byte edits: the default set
// plus the first byte of each host word and prefix, or every byte from
// 0x00 to 0x7f with CHECKER_TAINT_FULL=1.
func editAlphabet() []byte {
	var a []byte
	if os.Getenv("CHECKER_TAINT_FULL") != "" {
		for b := 0; b < 0x80; b++ {
			a = append(a, byte(b))
		}
		return a
	}
	a = []byte(" \tx09.n|-:=")
	for w := range HostWords {
		a = append(a, w[0])
	}
	for _, p := range HostPrefixes {
		a = append(a, p[0])
	}
	slices.Sort(a)
	return slices.Compact(a)
}

// oneByteEdits is every one-byte insert, replace and delete of l with the
// bytes of alpha: a replace or delete of every byte from 0 to end-1, an
// insert before every byte from 0 to end-1 and one at end, just after it.
// l itself is left out.
func oneByteEdits(l string, end int, alpha []byte) []byteEdit {
	var out []byteEdit
	add := func(e string, pos int) {
		if e != l {
			out = append(out, byteEdit{e, pos})
		}
	}
	for pos := 0; pos <= end && pos <= len(l); pos++ {
		for _, b := range alpha {
			add(l[:pos]+string(b)+l[pos:], pos)
			if pos < end && pos < len(l) {
				add(l[:pos]+string(b)+l[pos+1:], pos)
			}
		}
		if pos < end && pos < len(l) {
			add(l[:pos]+l[pos+1:], pos)
		}
	}
	return out
}

// byteEdit is one one-byte edit of a line, and the position it is at.
type byteEdit struct {
	line string // the edited line
	pos  int    // the byte position the edit is at
}

// Every one-byte edit at every position from 0 through the end of a guest
// line's separator or a host line's first word (oneByteEdits), on every
// line of the grammar table's guest and host rows, keeps the parse
// fail-closed: the edited line is refused, or the same guest or host line
// with only its time, who or message changed (a digit edited, or the
// message after the separator), never a line of the other kind with a
// moved prefix. The byte set is editAlphabet's.
func TestOneByteEditIsRefusedOrSameKind(t *testing.T) {
	alpha := editAlphabet()
	n := map[string]int{}
	for _, c := range []string{
		"17.000000000 n3.0  | CLIENT DONE ops=40",
		"1.000000000 n10.12 | x",
		"1.000000000 n1.0  | a | b",
		"1.000000000 sim   LIVENESS core=n0",
		"1.000000000 n0.0  disk: EIO write",
		"1.300000000 n1.0  spawn by n0.0: sh -c a | b",
		"1.000000000 n0.0  FS READ-ONLY until the end",
	} {
		l := Parse(c)
		end := len(c) - len(l.Msg)
		if l.Kind == Host {
			w, _, _ := strings.Cut(l.Msg, " ")
			end = len(c) - len(l.Msg) + len(w)
		}
		if l.Kind != Guest && l.Kind != Host {
			t.Fatalf("%q: kind %d has no edit region", c, l.Kind)
		}
		for _, e := range oneByteEdits(c, end, alpha) {
			n["edits"]++
			l2 := Parse(e.line)
			samePre := l2.Pre.T == l.Pre.T && l2.Pre.Who == l.Pre.Who
			switch {
			case l2.Kind == Refused:
				n["refused"]++
			case l2.Kind == l.Kind && samePre:
				n["message"]++ // the time and who held; the message or its padding may have moved
				if l2.Msg == l.Msg {
					n["same"]++
				}
			case l2.Kind == l.Kind && !samePre && l2.Msg == l.Msg:
				n["value"]++ // a digit of the time or the node name edited
			case l.Kind == Host && l2.Kind == Untimed:
				n["untimed"]++ // a host line whose time no longer parses; a guest line holds " | ", so it is refused instead
			default:
				t.Errorf("%q -> %q (at %d): kind %d -> %d, prefix %+v -> %+v, msg %q -> %q", c, e.line, e.pos, l.Kind, l2.Kind, l.Pre, l2.Pre, l.Msg, l2.Msg)
			}
		}
	}
	t.Logf("ONEBYTE alphabet=%d edits=%d refused=%d same=%d value=%d message=%d untimed=%d", len(alpha), n["edits"], n["refused"], n["same"], n["value"], n["message"], n["untimed"])
	if n["edits"] == 0 || n["refused"] == 0 || n["same"] == 0 {
		t.Fatalf("vacuous: %v", n)
	}
}
