package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strings"
	"testing"
	"unicode"

	"go.escoza.com/mangosim/diag"
	"go.escoza.com/mangosim/internal/goflags"
)

// Findings and native builds of the checkExit tests: the limit, the real
// error and the go vet finding are each in their own package, at a position
// of their own.
var (
	tLim = diag.Finding{Class: diag.Mmap, Package: "fx/a", Pos: "a/a.go:10:17", Msgs: []string{"undefined: syscall.Mmap"}}
	tBad = diag.Finding{Class: diag.Other, Package: "fx/b", Pos: "b/b.go:5:23", Msgs: []string{"undefined: nope"}}
	tVet = diag.Finding{Class: diag.Vet, Package: "fx/v", Pos: "v/v_test.go:8:40", Msgs: []string{`fmt.Printf format %d has arg "s" of wrong type string`}}
)

// tCgo is a CGO failure as diag reports it: the compiler's message and
// diag's note on the dropped cgo files.
var tCgo = diag.Finding{Class: diag.CGO, Package: "fx/a", Pos: "a/a.go:10:17", Msgs: []string{"undefined: helper" + diag.CgoNote + "c.go)"}}

// tLim2 is a limit with two messages at two lines of one file, as diag
// merges one package's messages of one class.
var tLim2 = diag.Finding{Class: diag.Mmap, Package: "fx/a", Pos: "a/a.go:10:17", Msgs: []string{"undefined: syscall.Mmap", "undefined: syscall.Mmap"}, Poss: []string{"a/a.go:10:17", "a/a.go:12:9"}}

// tooMany is the compiler's 10 errors in file and the "too many errors"
// line go 1.27 prints at the 10th's position.
func tooMany(file string) string {
	var b strings.Builder
	for i := 1; i <= 10; i++ {
		fmt.Fprintf(&b, "%s:%d:13: cannot use \"x\" (untyped string constant) as int value in variable declaration\n", file, i)
	}
	return b.String() + file + ":10:13: too many errors\n"
}

// tNative is a native build that failed in the packages failed, with output raw.
func tNative(raw string, failed ...string) *diag.Native {
	return &diag.Native{Failed: failed, Raw: raw}
}

// tSetup is tNative with the packages setup of failed ending "[setup failed]"
// and unbuilt the packages diag derives go never compiled for it.
func tSetup(raw string, setup, unbuilt []string, failed ...string) *diag.Native {
	return &diag.Native{Failed: failed, Setup: setup, Unbuilt: unbuilt, Raw: raw}
}

// loadErr is go's load error for file importing a package no module
// provides, and pkg's "[setup failed]" line: go compiled nothing of pkg.
func loadErr(pkg, file string) string {
	return "# " + pkg + "\n" + file + ":3:8: no required module provides package nonexist.example/x; to add it:\n\tgo get nonexist.example/x\nFAIL\t" + pkg + " [setup failed]\n"
}

// TestCheckExit is mangosim check's state matrix: {wasip1 builds, fails} x
// {native not run, builds, fails at the failure's file:line, fails elsewhere
// in its package, in its external test package, in another package, with no
// error line, stopped early by a syntax error or too many errors, never
// compiled ("[setup failed]") there, in a target that imports it (with and
// without another target that compiles it) or in another package, could not
// run} x
// {one package, a limit and a real error or a go vet finding in different
// packages, one limit with two messages}. 2 wins over 3, 3 over 1,
// 1 over 0; each message of a wasip1 failure is matched by its own file:line
// (the column and a "./" may differ), or by its text when it has no
// position, never by its package; exit 3 needs a native build that ran;
// MANGOSIM_UNSUPPORTED_OK changes nothing.
func TestCheckExit(t *testing.T) {
	cmp := func(native *diag.Native, fs ...diag.Finding) *diag.Comparison {
		return &diag.Comparison{Wasip1: &diag.Report{Failures: fs}, Native: native}
	}
	ran := &diag.Native{}
	failsA := tNative("# fx/a\na/a.go:10:17: undefined: syscall.Mmap\nFAIL\tfx/a [build failed]\n", "fx/a")
	failsB := tNative("# fx/b\nb/b.go:5:23: undefined: nope\nFAIL\tfx/b [build failed]\n", "fx/b")
	failsC := tNative("# fx/c\nc/c_linux.go:3:1: undefined: x\n", "fx/c")
	errNative := errors.New("go test -c: the native half could not run")
	noPos := diag.Finding{Class: diag.Mmap, Package: "fx/a", Msgs: []string{"imports fx/x: package fx/x is not in std"}}
	for _, c := range []struct {
		name string
		r    checkResult
		want int
	}{
		{"builds, native not run", checkResult{built: true}, 0},
		{"builds, interrupted", checkResult{built: true, err: errors.New("interrupted")}, 2},
		{"fails, no diagnosis", checkResult{}, 2},
		{"fails, native not run", checkResult{cmp: cmp(nil, tLim)}, 2},
		{"fails, native could not run", checkResult{cmp: cmp(nil, tLim), err: errNative}, 2},
		{"fails, native builds, one package", checkResult{cmp: cmp(ran, tLim)}, 3},
		{"fails, native builds, nothing blamed", checkResult{cmp: cmp(ran)}, 2},
		// matched by file:line
		{"fails, native fails at its file:line", checkResult{cmp: cmp(failsA, tLim)}, 1},
		{"fails, native fails at its file:line, other column", checkResult{cmp: cmp(tNative("# fx/a\na/a.go:10:5: undefined: syscall.Mmap\n", "fx/a"), tLim)}, 1},
		{"fails, native fails at its file:line, no column", checkResult{cmp: cmp(tNative("# fx/a\na/a.go:10: undefined: syscall.Mmap\n", "fx/a"), tLim)}, 1},
		{"fails, native fails at ./ its file:line", checkResult{cmp: cmp(tNative("# fx/a\n./a/a.go:10:17: undefined: syscall.Mmap\n", "fx/a"), tLim)}, 1},
		// matched by its text at that file:line: another error on its line is another error (hunt 11-26 C1)
		{"fails, native fails at its file:line, other text", checkResult{cmp: cmp(tNative("# fx/a\na/a.go:10:12: declared and not used: m\n", "fx/a"), tLim)}, 3},
		{"fails, native fails at its file:line, other text, then its text", checkResult{cmp: cmp(tNative("# fx/a\na/a.go:10:12: declared and not used: m\na/a.go:10:17: undefined: syscall.Mmap\n", "fx/a"), tLim)}, 1},
		{"fails, native fails at its file:line, its text, then other text", checkResult{cmp: cmp(tNative("# fx/a\na/a.go:10:17: undefined: syscall.Mmap\na/a.go:10:12: declared and not used: m\n", "fx/a"), tLim)}, 1},
		{"fails, native fails at its file:line, its text extended", checkResult{cmp: cmp(tNative("# fx/a\na/a.go:10:17: undefined: syscall.Mmapx\n", "fx/a"), tLim)}, 3},
		{"fails, native fails at its file:line, its text cut short", checkResult{cmp: cmp(tNative("# fx/a\na/a.go:10:17: undefined: syscall.Mma\n", "fx/a"), tLim)}, 3},
		{"fails, native fails at its file:line, other case", checkResult{cmp: cmp(tNative("# fx/a\na/a.go:10:17: Undefined: syscall.Mmap\n", "fx/a"), tLim)}, 3},
		{"fails, native has its text at its file:line with a CR", checkResult{cmp: cmp(tNative("# fx/a\na/a.go:10:17: undefined: syscall.Mmap\r\n", "fx/a"), tLim)}, 1},
		{"no message, native fails at its file:line", checkResult{cmp: cmp(failsA, diag.Finding{Class: diag.Mmap, Package: "fx/a", Pos: "a/a.go:10:17"})}, 3},
		{"cgo, native has the note's text", checkResult{cmp: cmp(tNative("# fx/a\na/a.go:10:17: "+tCgo.Msgs[0]+"\n", "fx/a"), tCgo)}, 3},
		{"fails, native fails in its file at another line", checkResult{cmp: cmp(tNative("# fx/a\na/a.go:11:17: undefined: syscall.Mmap\n", "fx/a"), tLim)}, 3},
		{"fails, native fails in its package in another file", checkResult{cmp: cmp(tNative("# fx/a\na/a_linux.go:10:17: undefined: x\n", "fx/a"), tLim)}, 3},
		{"fails, native fails at its line in another file", checkResult{cmp: cmp(tNative("# fx/c\nc/a.go:10:17: undefined: syscall.Mmap\n", "fx/c"), tLim)}, 3},
		// P5: the external test package fails natively in a file wasip1 never compiles
		{"fails, native fails in its external test", checkResult{cmp: cmp(tNative("# fx/a_test [fx/a.test]\na/a_ext_linux_test.go:3:13: cannot use \"x\" (untyped string constant) as int value in variable declaration\n", "fx/a_test"), tLim)}, 3},
		// P1: go vet's finding in the package's test, which only a package that compiled reaches
		{"fails, native vet finding in its package", checkResult{cmp: cmp(tNative("# [fx/a]\na/a_test.go:6:30: fmt.Printf format %d has arg \"s\" of wrong type string\n", "fx/a"), tLim)}, 3},
		// no error line to compare: unjudged
		{"fails, native fails in its package, no error line", checkResult{cmp: cmp(tNative("FAIL\tfx/a [build failed]\n", "fx/a"), tLim)}, 2},
		{"fails, native fails in its external test, no error line", checkResult{cmp: cmp(tNative("FAIL\tfx/a [build failed]\n", "fx/a_test"), tLim)}, 2},
		{"vet, native fails in its package, no error line", checkResult{cmp: cmp(tNative("# fx/v\n# []\nnot fx/v's\n", "fx/v"), tVet)}, 2},
		// native output that stops early in its package cannot show a miss: unjudged
		{"fails, native syntax error elsewhere in its package", checkResult{cmp: cmp(tNative("# fx/a\na/a_linux.go:3:9: syntax error: unexpected {, expected )\n", "fx/a"), tLim)}, 2},
		{"fails, native syntax error in its external test", checkResult{cmp: cmp(tNative("# fx/a_test [fx/a.test]\na/a_x_test.go:3:9: syntax error: unexpected {, expected )\n", "fx/a_test"), tLim)}, 2},
		{"fails, native too many errors in its package", checkResult{cmp: cmp(tNative("# fx/a\n"+tooMany("a/a_linux.go"), "fx/a"), tLim)}, 2},
		{"fails, native too many errors with no position", checkResult{cmp: cmp(tNative("# fx/a\na/a_linux.go:1:1: undefined: x\ntoo many errors\n", "fx/a"), tLim)}, 2},
		{"fails, native too many errors after its file:line", checkResult{cmp: cmp(tNative("# fx/a\na/a.go:10:17: undefined: syscall.Mmap\n"+tooMany("a/a_linux.go"), "fx/a"), tLim)}, 1},
		{"fails, native newline in string elsewhere, not an early stop", checkResult{cmp: cmp(tNative("# fx/a\na/a_linux.go:3:13: newline in string\n", "fx/a"), tLim)}, 3},
		{"fails, native syntax error in another package only", checkResult{cmp: cmp(tNative("# fx/c\nc/c.go:3:9: syntax error: unexpected {\n", "fx/c"), tLim)}, 3},
		{"fails, native fails in its package, syntax error in another", checkResult{cmp: cmp(tNative("# fx/a\na/a_linux.go:10:17: undefined: x\n# fx/c\nc/c.go:3:9: syntax error: unexpected {\n", "fx/a", "fx/c"), tLim)}, 3},
		{"fails, native syntax error in another, fails in its package", checkResult{cmp: cmp(tNative("# fx/c\nc/c.go:3:9: syntax error: unexpected {\n# fx/a\na/a_linux.go:10:17: undefined: x\n", "fx/a", "fx/c"), tLim)}, 3},
		// a load error ("[setup failed]"): go compiled nothing there, so its output cannot show a miss
		{"fails, native setup failed in its package", checkResult{cmp: cmp(tSetup(loadErr("fx/a", "a/a_linux.go"), []string{"fx/a"}, []string{"fx/a"}, "fx/a"), tLim)}, 2},
		{"fails, native setup failed for its external test", checkResult{cmp: cmp(tSetup("# fx/a_test [fx/a.test]\na/a_x_linux_test.go:3:8: no required module provides package nonexist.example/x\nFAIL\tfx/a [setup failed]\n", []string{"fx/a"}, []string{"fx/a", "fx/a_test"}, "fx/a_test"), tLim)}, 2},
		{"ext test fails, native setup failed for its package", checkResult{cmp: cmp(tSetup(loadErr("fx/a", "a/a_linux.go"), []string{"fx/a"}, []string{"fx/a", "fx/a_test"}, "fx/a"), diag.Finding{Class: diag.Mmap, Package: "fx/a_test", Pos: "a/a_x_test.go:4:9", Msgs: []string{"undefined: syscall.Mmap"}})}, 2},
		{"fails, native setup failed in another package only", checkResult{cmp: cmp(tSetup(loadErr("fx/c", "c/c_linux.go"), []string{"fx/c"}, []string{"fx/c"}, "fx/c"), tLim)}, 3},
		{"fails, native setup failed in another, fails in its package", checkResult{cmp: cmp(tSetup("# fx/a\na/a_linux.go:10:17: undefined: x\n"+loadErr("fx/c", "c/c_linux.go"), []string{"fx/c"}, []string{"fx/c"}, "fx/a", "fx/c"), tLim)}, 3},
		{"fails, native setup failed, at its file:line", checkResult{cmp: cmp(tSetup("# fx/a\na/a.go:10:17: undefined: syscall.Mmap\nFAIL\tfx/a [setup failed]\n", []string{"fx/a"}, []string{"fx/a"}, "fx/a"), tLim)}, 1},
		{"vet, native setup failed in its package", checkResult{cmp: cmp(tSetup(loadErr("fx/v", "v/v_linux.go"), []string{"fx/v"}, []string{"fx/v"}, "fx/v"), tVet)}, 2},
		// go names the setup failure by the target that imports f's package (review round 4's dep)
		{"fails, native setup failed in its importer", checkResult{cmp: cmp(tSetup(loadErr("fx/imp", "a/a_linux.go"), []string{"fx/imp"}, []string{"fx/a", "fx/imp"}, "fx/imp"), tLim)}, 2},
		{"fails, native setup failed in its importer, another target compiled it", checkResult{cmp: cmp(tSetup(loadErr("fx/imp", "a/a_linux.go"), []string{"fx/imp"}, []string{"fx/imp"}, "fx/imp"), tLim)}, 3},
		{"error, native setup failed in its importer", checkResult{cmp: cmp(tSetup(loadErr("fx/imp", "b/b_linux.go"), []string{"fx/imp"}, []string{"fx/b", "fx/imp"}, "fx/imp"), tBad)}, 2},
		// each message by its own position: a Finding is a native error only when each message is
		{"two messages, native has both", checkResult{cmp: cmp(tNative("# fx/a\na/a.go:10:5: undefined: syscall.Mmap\na/a.go:12:5: undefined: syscall.Mmap\n", "fx/a"), tLim2)}, 1},
		{"two messages, native has the first only", checkResult{cmp: cmp(tNative("# fx/a\na/a.go:10:5: declared and not used: m\n", "fx/a"), tLim2)}, 3},
		{"two messages, native has the second only", checkResult{cmp: cmp(tNative("# fx/a\na/a.go:12:5: declared and not used: m\n", "fx/a"), tLim2)}, 3},
		{"two messages, native has the first, stops early", checkResult{cmp: cmp(tNative("# fx/a\na/a.go:10:5: declared and not used: m\n"+tooMany("a/a_linux.go"), "fx/a"), tLim2)}, 2},
		// a failure with no position is matched by its message
		{"no position, native has its message", checkResult{cmp: cmp(tNative("package fx/a: imports fx/x: package fx/x is not in std\n", "fx/a"), noPos)}, 1},
		{"no position, native has another message", checkResult{cmp: cmp(tNative("package fx/a: imports fx/y: package fx/y is not in std\n", "fx/a"), noPos)}, 3},
		{"no position, native has its message at a position", checkResult{cmp: cmp(tNative("# fx/a\na/a.go:1:1: imports fx/x: package fx/x is not in std\n", "fx/a"), noPos)}, 3},
		{"position, native has its message with none", checkResult{cmp: cmp(tNative("package fx/a: undefined: syscall.Mmap\n", "fx/a"), tLim)}, 3},
		// several failures: 3 wins over 1
		{"fails, error matched", checkResult{cmp: cmp(failsB, tBad)}, 1},
		{"fails, native fails, limit and error apart", checkResult{cmp: cmp(failsB, tLim, tBad)}, 3},
		{"fails, native fails, error and limit apart", checkResult{cmp: cmp(failsB, tBad, tLim)}, 3},
		{"fails, native fails, could not judge", checkResult{cmp: cmp(failsB, tLim, tBad), err: errNative}, 2},
		{"fails, native builds, limit and error apart", checkResult{cmp: cmp(ran, tLim, tBad)}, 3},
		// a package only the native build blames decides no code
		{"fails, native fails elsewhere only", checkResult{cmp: cmp(failsC, tLim)}, 3},
		{"fails, error matched, native fails elsewhere too", checkResult{cmp: cmp(tNative(failsB.Raw+failsC.Raw, "fx/b", "fx/c"), tBad)}, 1},
		{"fails, native fails elsewhere and here", checkResult{cmp: cmp(tNative(failsA.Raw+failsC.Raw, "fx/a", "fx/c"), tLim)}, 1},
		{"fails, native fails elsewhere, could not judge", checkResult{cmp: cmp(failsC, tLim), err: errNative}, 2},
		// a go vet finding or a missing pattern is never a limit, on either target
		{"vet, native builds", checkResult{cmp: cmp(ran, tVet)}, 1},
		{"vet, native has it", checkResult{cmp: cmp(tNative("# [fx/v]\nv/v_test.go:8:40: fmt.Printf format %d has arg \"s\" of wrong type string\n", "fx/v"), tVet)}, 1},
		{"vet and limit, native builds", checkResult{cmp: cmp(ran, tLim, tVet)}, 3},
		{"vet and limit, vet first", checkResult{cmp: cmp(ran, tVet, tLim)}, 3},
		{"vet, native fails elsewhere only", checkResult{cmp: cmp(failsC, tVet)}, 1},
		{"pattern, native builds", checkResult{cmp: cmp(ran, diag.Finding{Class: diag.Pattern, Package: "fx/none", Msgs: []string{"no packages"}})}, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("MANGOSIM_UNSUPPORTED_OK", "1")
			if got := checkExit(c.r); got != c.want {
				t.Errorf("checkExit = %d, want %d", got, c.want)
			}
		})
	}
}

// TestCheckExitMsgText is the text half of matching one message, as a
// property table: the position {a file:line, none, one posKey rejects (a
// directory with a space, a file with no line)} x the wasip1 text {as is,
// each unicode.IsSpace rune (generated over every rune) once or twice before
// or after it, base's one inner space doubled or replaced by each other space
// rune, a kept rune (one of each other kind, see kept) once before or
// after it, with diag's cgo note and files, with a cut note} x the native
// error {its base text at its position, another text there, its base text
// at another line (for no file:line: at a file:line)}. The wanted exit comes
// from the axes: a message at a file:line is its text trimmed and cut at
// diag.CgoNote, so the space rows and the cgo note match their base text,
// and the cut note and the kept rows do not (a trim that took a rune that
// is no space would turn their 3 into a 1); any other message is its raw
// text, so only "as is" does (as before hunt 11-26: a trim there would turn
// a 3 into a 1, at a position posKey rejects too).
// A match exits 1, anything else 3.
func TestCheckExitMsgText(t *testing.T) {
	const base, other = "undefined: syscall.Mmap", "undefined: syscall.Munmap"
	positions := []struct {
		name, pos string
		key       bool // a file:line posKey accepts
	}{
		{"file:line", "a/a.go:10:17", true},
		{"none", "", false},
		{"dir with a space", "my dir/a.go:10:17", false},
		{"file with no line", "a/a.go", false},
	}
	for _, p := range positions {
		if got := posKey(p.pos) != ""; got != p.key {
			t.Fatalf("posKey(%q) accepts=%v, the axis says %v", p.pos, got, p.key)
		}
	}
	type text struct {
		name, text string
		class      diag.Class
		asIs       bool // base itself
		trims      bool // a message at a file:line matches base after the trim and the cut
	}
	texts := []text{
		{"as is", base, diag.Mmap, true, true},
		{"cgo note and files", base + diag.CgoNote + "a_cgo.go, b_cgo.go)", diag.CGO, false, true},
		{"cut note", base + strings.TrimSuffix(diag.CgoNote, ": "), diag.CGO, false, false},
	}
	var spaces []rune
	for r := rune(0); r <= unicode.MaxRune; r++ {
		if unicode.IsSpace(r) {
			spaces = append(spaces, r)
		}
	}
	// Latin-1's 8 (\t \n \v \f \r, space, U+0085, U+00A0), then Unicode's 17
	// other White_Space runes
	if len(spaces) != 25 || !slices.Equal(spaces[:8], []rune("\t\n\v\f\r \u0085 ")) {
		t.Fatalf("unicode.IsSpace runes %U, want 25, Latin-1's 8 first", spaces)
	}
	for _, r := range spaces {
		for k := 1; k <= 2; k++ {
			ws := strings.Repeat(string(r), k)
			texts = append(texts,
				text{fmt.Sprintf("leading %U x%d", r, k), ws + base, diag.Mmap, false, true},
				text{fmt.Sprintf("trailing %U x%d", r, k), base + ws, diag.Mmap, false, true})
		}
	}
	// inner: base with its one inner space changed is another text at a
	// file:line, so a trim that collapses or rewrites spaces inside the text
	// would match it: all of these want 3.
	if got := strings.Count(base, " "); got != 1 {
		t.Fatalf("base %q has %d spaces, want 1", base, got)
	}
	texts = append(texts, text{"inner space doubled", strings.Replace(base, " ", "  ", 1), diag.Mmap, false, false})
	for _, r := range spaces {
		if r == ' ' {
			continue
		}
		texts = append(texts, text{fmt.Sprintf("inner %U", r), strings.Replace(base, " ", string(r), 1), diag.Mmap, false, false})
	}
	// kept: a rune of each kind there is besides the spaces, which the trim
	// must leave, so that a message with one before or after its text is
	// another text than the native error's: punctuation (full stop, close
	// parenthesis, apostrophe), a symbol (plus), a letter (x), a digit (7),
	// a combining mark (U+0301), a control that is no space (U+0001), a
	// format rune (U+200B ZERO WIDTH SPACE, which unicode.IsSpace does not
	// report) and one for private use (U+E000).
	kept := []rune{'.', ')', '\'', 'x', '7', '+', '\u0301', '\x01', '\u200b', '\ue000'}
	for _, r := range kept {
		if unicode.IsSpace(r) {
			t.Fatalf("kept rune %U is a space to unicode.IsSpace", r)
		}
		texts = append(texts,
			text{fmt.Sprintf("leading %U kept", r), string(r) + base, diag.Mmap, false, false},
			text{fmt.Sprintf("trailing %U kept", r), base + string(r), diag.Mmap, false, false})
	}
	natives := []struct {
		name       string
		pos, nopos string // the native output for a message at a file:line, for any other
		same       bool   // base text where the message is
	}{
		{"same text", "# fx/a\na/a.go:10:5: " + base + "\n", "package fx/a: " + base + "\n", true},
		{"other text", "# fx/a\na/a.go:10:5: " + other + "\n", "package fx/a: " + other + "\n", false},
		{"same text at another line", "# fx/a\na/a.go:11:17: " + base + "\n", "# fx/a\na/a.go:10:17: " + base + "\n", false},
	}
	n := 0
	for _, p := range positions {
		for _, tx := range texts {
			for _, nat := range natives {
				f := diag.Finding{Class: tx.class, Package: "fx/a", Pos: p.pos, Msgs: []string{tx.text}}
				raw := nat.nopos
				if p.key {
					raw = nat.pos
				}
				want := 3
				if nat.same && (tx.asIs || p.key && tx.trims) {
					want = 1
				}
				r := checkResult{cmp: &diag.Comparison{Wasip1: &diag.Report{Failures: []diag.Finding{f}}, Native: tNative(raw, "fx/a")}}
				t.Run(fmt.Sprintf("%s/%s/%s", p.name, tx.name, nat.name), func(t *testing.T) {
					if got := checkExit(r); got != want {
						t.Errorf("checkExit = %d, want %d", got, want)
					}
				})
				n++
			}
		}
	}
	if want, cases := len(positions)*len(texts)*len(natives), 4*(3+4*25+2*10+25)*3; n != want || n != cases {
		t.Errorf("%d cases, want %d and %d", n, want, cases)
	}
	// review 3364's probe: a CGO limit with no position whose text, without
	// the note, is a native error with no position stays a limit; review
	// 3369's: so does one at a position posKey rejects, and a trailing space
	// there is not trimmed
	cgo := "build constraints exclude all Go files in /m/my dir/a"
	lim := cgo + diag.CgoNote + "a_cgo.go)"
	for _, c := range []struct {
		name string
		f    diag.Finding
		raw  string
		want int
	}{
		{"probe, native without the note", diag.Finding{Class: diag.CGO, Package: "fx/a", Msgs: []string{lim}}, "package fx/a: " + cgo + "\n", 3},
		{"probe, native with the note", diag.Finding{Class: diag.CGO, Package: "fx/a", Msgs: []string{lim}}, "package fx/a: " + lim + "\n", 1},
		{"probe, dir with a space, native without the note", diag.Finding{Class: diag.CGO, Package: "fx/a", Pos: "my dir/a.go:3:8", Msgs: []string{lim}}, "package fx/a: " + cgo + "\n", 3},
		{"probe, file with no line, trailing space", diag.Finding{Class: diag.Mmap, Package: "fx/a", Pos: "a/a.go", Msgs: []string{"undefined: x "}}, "package fx/a: undefined: x\n", 3},
	} {
		r := checkResult{cmp: &diag.Comparison{Wasip1: &diag.Report{Failures: []diag.Finding{c.f}}, Native: tNative(c.raw, "fx/a")}}
		t.Run(c.name, func(t *testing.T) {
			if got := checkExit(r); got != c.want {
				t.Errorf("checkExit = %d, want %d", got, c.want)
			}
		})
	}
}

// TestCheckExitPermutations: checkExit over every order of every non-empty
// subset of {limit with two messages, vet with two messages, real error} as
// the wasip1 failures, crossed with each failure's native state: an error at
// each message's file:line (another column), at the first message's only, at
// the last message's only, in its file at other lines, another error at each
// message's file:line, no native error in its
// package, a native failure of its package with no error line, a syntax
// error in another file of its package (the compiler stops there), a load
// error in another file ("[setup failed]": go compiled nothing of it), the
// same reported on a target that imports it (go names the target; diag's
// Unbuilt holds both), a setup failure of a target that does not reach it
// (it compiled, with no error), or a compile error in a package it imports
// (go never compiled it; diag's Unbuilt holds it). The want comes from the rule, not from the
// order: 2 when any failure has a miss the native output cannot show (no
// line to compare, it stopped early, or it never compiled), else 3 when any
// failure that is not go vet's has a message with no native error at its
// file:line, else 1. So a scan that reads only the first or the last
// failure, or only the first or the last message of one, or matches by
// package or by file, or a setup failure by the name go gives it, gives a
// wrong code somewhere, and so does one that matches by file:line alone.
// Cases: 3 orders of one failure x 12 states, 6 of two x 12^2, 6 of three
// x 12^3.
func TestCheckExitPermutations(t *testing.T) {
	type state int
	const (
		matched state = iota
		firstOnly
		lastOnly
		otherLine
		otherText
		clean
		noLine
		early
		setup
		importerSetup
		otherSetup
		depFails
		nStates
	)
	vet2 := tVet
	vet2.Msgs = []string{tVet.Msgs[0], "unreachable code"}
	vet2.Poss = []string{tVet.Pos, "v/v_test.go:11:2"}
	all := []diag.Finding{tLim2, vet2, tBad}
	// lines is the file and line of each message of f.
	lines := func(f diag.Finding) (files, nums []string) {
		poss := f.Poss
		if poss == nil {
			poss = []string{f.Pos}
		}
		for _, p := range poss {
			file, line, _ := strings.Cut(p, ":")
			line, _, _ = strings.Cut(line, ":")
			files, nums = append(files, file), append(nums, line)
		}
		return files, nums
	}
	var orders [][]int
	var perm func(cur []int, used int)
	perm = func(cur []int, used int) {
		if len(cur) > 0 {
			orders = append(orders, append([]int(nil), cur...))
		}
		for i := range all {
			if used&(1<<i) == 0 {
				perm(append(cur, i), used|1<<i)
			}
		}
	}
	perm(nil, 0)
	if len(orders) != 15 {
		t.Fatalf("%d orders, want 15", len(orders))
	}
	n := 0
	for _, order := range orders {
		combos := 1
		for range order {
			combos *= int(nStates)
		}
		for k := 0; k < combos; k++ {
			var fs []diag.Finding
			var raw strings.Builder
			var failed, setups, unbuilt []string
			want, any3, any2 := 1, false, false
			for i, x := k, 0; x < len(order); i, x = i/int(nStates), x+1 {
				f := all[order[x]]
				fs = append(fs, f)
				files, nums := lines(f)
				last := len(files) - 1
				hdr := "# " + f.Package + "\n"
				if f.Class == diag.Vet {
					hdr = "# [" + f.Package + "]\n"
				}
				miss := func() { any3 = any3 || f.Class != diag.Vet }
				switch s := state(i % int(nStates)); s {
				case matched, firstOnly, lastOnly:
					raw.WriteString(hdr)
					for j := range files {
						if s == firstOnly && j > 0 || s == lastOnly && j < last {
							continue
						}
						fmt.Fprintf(&raw, "%s:%s:1: %s\n", files[j], nums[j], f.Msgs[j])
					}
					failed = append(failed, f.Package)
					if s != matched && last > 0 {
						miss()
					}
				case otherLine:
					raw.WriteString(hdr)
					for j := range files {
						fmt.Fprintf(&raw, "%s:%s9:1: %s\n", files[j], nums[j], f.Msgs[j])
					}
					failed = append(failed, f.Package)
					miss()
				case otherText: // another error at each message's file:line (hunt 11-26 C1)
					raw.WriteString(hdr)
					for j := range files {
						fmt.Fprintf(&raw, "%s:%s:1: declared and not used: q\n", files[j], nums[j])
					}
					failed = append(failed, f.Package)
					miss()
				case clean:
					miss()
				case noLine:
					fmt.Fprintf(&raw, "FAIL\t%s [build failed]\n", f.Package)
					failed = append(failed, f.Package)
					any2 = true
				case early:
					fmt.Fprintf(&raw, "# %s\n%s_linux.go:3:9: syntax error: unexpected newline\n", f.Package, strings.TrimSuffix(files[0], ".go"))
					failed = append(failed, f.Package)
					any2 = true
				case setup:
					raw.WriteString(loadErr(f.Package, strings.TrimSuffix(files[0], ".go")+"_linux.go"))
					failed, setups, unbuilt = append(failed, f.Package), append(setups, f.Package), append(unbuilt, f.Package)
					any2 = true
				case importerSetup: // go names the target that imports f's package; diag's Unbuilt holds both
					imp := f.Package + "imp"
					raw.WriteString(loadErr(imp, strings.TrimSuffix(files[0], ".go")+"_linux.go"))
					failed, setups, unbuilt = append(failed, imp), append(setups, imp), append(unbuilt, imp, f.Package)
					any2 = true
				case otherSetup: // a target that does not reach f's package: f's is compiled, with no error
					other := f.Package + "other"
					raw.WriteString(loadErr(other, other[len("fx/"):]+"/o_linux.go"))
					failed, setups, unbuilt = append(failed, other), append(setups, other), append(unbuilt, other)
					miss()
				case depFails: // a package f's imports fails natively, so go never compiled f's; diag's Unbuilt holds f's
					dep := f.Package + "dep"
					fmt.Fprintf(&raw, "# %s\n%s/d_linux.go:3:13: undefined: x\n", dep, dep[len("fx/"):])
					failed, unbuilt = append(failed, dep), append(unbuilt, f.Package)
					any2 = true
				}
			}
			switch {
			case any2:
				want = 2
			case any3:
				want = 3
			}
			r := checkResult{cmp: &diag.Comparison{Wasip1: &diag.Report{Failures: fs}, Native: tSetup(raw.String(), setups, unbuilt, failed...)}}
			if got := checkExit(r); got != want {
				var names []string
				for _, f := range fs {
					names = append(names, string(f.Class))
				}
				t.Errorf("failures %v, native output:\n%s\ncheckExit = %d, want %d", names, raw.String(), got, want)
			}
			n++
		}
	}
	if want := 3*12 + 6*144 + 6*1728; n != want {
		t.Errorf("%d cases, want %d", n, want)
	}
}

// TestReportFailuresMsgs is review 3229's firstmsg shape: a limit whose
// first message's line holds another native error gets an "unsupported"
// line at that first message (hunt 11-26 C1: the line's native error is not
// the limit), and so does a one-message limit on that line, beside the
// error's own line.
func TestReportFailuresMsgs(t *testing.T) {
	lim := diag.Finding{Class: diag.Mmap, Package: "fx/f", Pos: "f/f.go:5:24", Msgs: []string{"undefined: syscall.Mmap", "undefined: syscall.Mmap"}, Poss: []string{"f/f.go:5:24", "f/f.go:7:21"}}
	unused := diag.Finding{Class: diag.Other, Package: "fx/f", Pos: "f/f.go:5:12", Msgs: []string{"declared and not used: m"}}
	native := tNative("# fx/f\nf/f.go:5:12: declared and not used: m\nf/f.go:5:15: declared and not used: err\n", "fx/f")
	for _, c := range []struct {
		name string
		fs   []diag.Finding
		rc   int
		want []string
	}{
		{"limit and error", []diag.Finding{lim, unused}, 3, []string{
			"mangosim: unsupported: fx/f: mmap: undefined: syscall.Mmap at f/f.go:5:24",
			"mangosim: compile error: fx/f: declared and not used: m at f/f.go:5:12",
		}},
		{"error and limit", []diag.Finding{unused, lim}, 3, []string{
			"mangosim: compile error: fx/f: declared and not used: m at f/f.go:5:12",
			"mangosim: unsupported: fx/f: mmap: undefined: syscall.Mmap at f/f.go:5:24",
		}},
		{"two failures on one line, one native error", []diag.Finding{unused, {Class: diag.Mmap, Package: "fx/f", Pos: "f/f.go:5:24", Msgs: []string{"undefined: syscall.Mmap"}}}, 3, []string{
			"mangosim: compile error: fx/f: declared and not used: m at f/f.go:5:12",
			"mangosim: unsupported: fx/f: mmap: undefined: syscall.Mmap at f/f.go:5:24",
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			cmp := &diag.Comparison{Wasip1: &diag.Report{Failures: c.fs}, Native: native}
			if rc := checkExit(checkResult{cmp: cmp}); rc != c.rc {
				t.Errorf("checkExit = %d, want %d", rc, c.rc)
			}
			var so bytes.Buffer
			reportFailures(cmp, &so)
			var got []string
			for _, l := range strings.Split(strings.TrimSpace(so.String()), "\n") {
				got = append(got, strings.SplitN(l, " (", 2)[0])
				got[len(got)-1] = strings.SplitN(got[len(got)-1], ": also fails", 2)[0]
			}
			if !reflect.DeepEqual(got, c.want) {
				t.Errorf("reportFailures:\n%s\nlines %q, want %q", so.String(), got, c.want)
			}
		})
	}
}

// TestNativeErrs: every error line of a native go test -c output, in order,
// from a "# p", "# p [p.test]" or go vet's "# [p]" block (vet true, and only
// there: fx/imp follows a vet block) or a "package p" line (its message, or
// the indented lines below a bare one), with its file:line[:col] split off
// when it has one, and nothing from go test's FAIL summary (fx/setup has no
// error line, so no entry: the report then points at -v) or from under a
// header that names no package (fx/hdr).
func TestNativeErrs(t *testing.T) {
	raw := "# fx/realerror\n" +
		"realerror/realerror.go:5:23: undefined: nope\n" +
		"realerror/realerror.go:6:2: second error\n" +
		"FAIL\tfx/realerror [build failed]\n" +
		"not an error of any package\n" +
		"# fx/both [fx/both.test]\n" +
		"./both/both.go:13: undefined: missing\n" +
		"package fx/gone: cannot find package\n" +
		"# [fx/vetonly]\n" +
		"vetonly/v.go:3:2: vet message\n" +
		"package fx/imp\n" +
		"\timports fx/nothere: package fx/nothere is not in std\n" +
		"package fx/setup\n" +
		"FAIL\tfx/setup [setup failed]\n" +
		"# fx/hdr\n" +
		"# []\n" +
		"under a header no package has, so not fx/hdr's\n" +
		"# fx/vettest\n" +
		"# [fx/vettest]\n" +
		"vettest/vettest_test.go:8:29: fmt.Printf format %d has arg \"s\" of wrong type string\n"
	want := []nativeErr{
		{pkg: "fx/realerror", pos: "realerror/realerror.go:5:23", text: "undefined: nope"},
		{pkg: "fx/realerror", pos: "realerror/realerror.go:6:2", text: "second error"},
		{pkg: "fx/both", pos: "./both/both.go:13", text: "undefined: missing"},
		{pkg: "fx/gone", text: "cannot find package"},
		{pkg: "fx/vetonly", pos: "vetonly/v.go:3:2", text: "vet message", vet: true},
		{pkg: "fx/imp", text: "imports fx/nothere: package fx/nothere is not in std"},
		{pkg: "fx/vettest", pos: "vettest/vettest_test.go:8:29", text: "fmt.Printf format %d has arg \"s\" of wrong type string", vet: true},
	}
	if got := nativeErrs(raw); !reflect.DeepEqual(got, want) {
		t.Errorf("nativeErrs:\n got %+v\nwant %+v", got, want)
	}
	if got := nativeErrs(""); got != nil {
		t.Errorf("nativeErrs(\"\") = %+v, want none", got)
	}
}

// TestPosKey: a position's file:line, with "./" and the column dropped, and
// "" for anything that is not file.go:line[:col].
func TestPosKey(t *testing.T) {
	for pos, want := range map[string]string{
		"a/a.go:10:17": "a/a.go:10", "a/a.go:10": "a/a.go:10", "./a/a.go:10:3": "a/a.go:10",
		"a.go:1:2": "a.go:1", "": "", "a/a.go": "", "a/a.go:x": "", "a/a.go:10:17:3": "", "a/a.txt:1:1": "",
	} {
		if got := posKey(pos); got != want {
			t.Errorf("posKey(%q) = %q, want %q", pos, got, want)
		}
	}
}

// TestParseCheckWhiteSpace: a -tags or -modfile value with white space is
// refused (exit 2) before any go command runs, since GOFLAGS would split it:
// space, tab, newline and carriage return at the start, in the middle and at
// the end of each flag's value, then every rune up to U+3100 (past the last
// Unicode space) against the go command's split: cmd/internal/quoted.Split
// (go1.27) splits at those four bytes only, so \v, \f, U+0085, U+00A0 and the
// other Unicode spaces stay inside one flag and are accepted.
func TestParseCheckWhiteSpace(t *testing.T) {
	for _, name := range []string{"tags", "modfile"} {
		for _, ws := range []string{" ", "\t", "\n", "\r"} {
			for _, v := range []string{ws + "a", "a" + ws + "b", "a" + ws} {
				var se bytes.Buffer
				if _, ok := parseCheck([]string{"-" + name, v, "./p"}, &se); ok || !strings.HasPrefix(se.String(), fmt.Sprintf("mangosim check: -%s %q: GOFLAGS is split at white space", name, v)) {
					t.Errorf("-%s %q: ok %v, stderr %q; want refused", name, v, ok, se.String())
				}
			}
		}
		for r := rune(0); r <= 0x3100; r++ {
			v := "a" + string(r) + "b"
			split := r == ' ' || r == '\t' || r == '\n' || r == '\r'
			if _, ok := parseCheck([]string{"-" + name + "=" + v}, io.Discard); ok == split {
				t.Errorf("-%s %q (U+%04X): accepted %v, but GOFLAGS splits it: %v", name, v, r, ok, split)
			}
		}
	}
	var se bytes.Buffer
	if f, ok := parseCheck([]string{"-tags=a,b", "-modfile=alt.mod"}, &se); !ok || f.tags != "a,b" || f.modfile != "alt.mod" || se.Len() != 0 {
		t.Errorf("-tags=a,b -modfile=alt.mod: %+v ok %v stderr %q", f, ok, se.String())
	}
}

// TestNativeFails: the native build failing in pkg or in its external test
// package counts; a package whose path only starts with pkg's does not.
func TestNativeFails(t *testing.T) {
	n := &diag.Native{Failed: []string{"fx/a_test", "fx/bc"}}
	for pkg, want := range map[string]bool{"fx/a": true, "fx/b": false, "fx/bc": true, "fx/c": false} {
		if got := nativeFails(n, pkg); got != want {
			t.Errorf("nativeFails(%v, %q) = %v, want %v", n.Failed, pkg, got, want)
		}
	}
}

// TestGoflagsSplitOneRule: every GOFLAGS edit mangosim makes (goflags.Value,
// dropFlag, withTrimpath) splits at the go command's four bytes only, so a
// -modfile value holding any other rune up to U+3100 survives a -tags edit
// whole, and a value ending in U+00A0 keeps it.
func TestGoflagsSplitOneRule(t *testing.T) {
	for r := rune(1); r <= 0x3100; r++ {
		if strings.ContainsRune(goflags.Sep, r) {
			continue
		}
		v := "a" + string(r) + "b"
		g := "-modfile=" + v + " -tags=x"
		if got := dropFlag(g, "tags"); got != "-modfile="+v {
			t.Errorf("dropFlag(%q, tags) = %q", g, got)
		}
		if got, ok := goflags.Value(g, "modfile"); !ok || got != v {
			t.Errorf("goflags.Value(%q, modfile) = %q, %v", g, got, ok)
		}
	}
	for in, want := range map[string]string{"": "-trimpath", " \t": "-trimpath", "-modfile=a ": "-modfile=a  -trimpath", " -x ": " -x -trimpath"} {
		if got := withTrimpath(in); got != want {
			t.Errorf("withTrimpath(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestReportFailuresVia: a package that fails natively with no error line of
// its own, on the import chain of a wasip1 failure that is a native error
// too (fx/u), gets no "fails natively only" line: it fails only through that
// dependency. A package on the chain with an error line of its own (fx/w)
// and one off the chain with none (fx/x) still get one.
func TestReportFailuresVia(t *testing.T) {
	c := &diag.Comparison{
		Wasip1: &diag.Report{Failures: []diag.Finding{{Class: diag.Other, Package: "fx/d", Pos: "d/d.go:3:13", Msgs: []string{"m"}, Via: []string{"fx/u", "fx/w"}}}},
		Native: tNative("# fx/d\nd/d.go:3:13: m\n# fx/w\nw/w_linux.go:1:1: own\nFAIL\tfx/u [build failed]\nFAIL\tfx/x [build failed]\n", "fx/d", "fx/u", "fx/w", "fx/x"),
	}
	var so bytes.Buffer
	reportFailures(c, &so)
	var got []string
	for _, l := range strings.Split(strings.TrimSpace(so.String()), "\n") {
		w := strings.SplitN(l, ": ", 4)
		got = append(got, strings.Join(w[:min(3, len(w))], ": "))
	}
	want := []string{"mangosim: compile error: fx/d", "mangosim: fails natively only: fx/w", "mangosim: fails natively only: fx/x"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("reportFailures:\n%s\nlines %q, want %q", so.String(), got, want)
	}
}
