package main

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"go.escoza.com/mangosim/host"
)

// reasonRows are the guest's own words (outcome.Reason) a replay verdict
// prints: want is what the one verdict line holds for it.
var reasonRows = []struct {
	name, reason, want string
}{
	{"plain", "exit 1 without a verdict for the test", "exit 1 without a verdict for the test"},
	{"valid non-ASCII stays raw", "panic: café 日本", "panic: café 日本"},
	{"ESC", "panic: \x1b[31mred\x1b[0m", `"panic: \x1b[31mred\x1b[0m"`},
	{"CR", "panic: a\rb", `"panic: a\rb"`},
	{"newline", "panic: a\nforged line", `"panic: a\nforged line"`},
	{"bidi override", "panic: a‮b", `"panic: a\u202eb"`},
	{"tab", "panic:\tx", `"panic:\tx"`},
	{"lone 8-bit CSI", "panic: \x9b2J", `"panic: \x9b2J"`},
	{"lone 0xff", "panic: \xff", `"panic: \xff"`},
	{"0xff 0xfe", "panic: \xff\xfe", `"panic: \xff\xfe"`},
	{"truncated multibyte rune", "panic: \xe6\x97", `"panic: \xe6\x97"`},
	{"valid U+FFFD stays raw", "panic: \xef\xbf\xbd", "panic: \ufffd"},
}

// TestReplayVerdictReasonQuoted: the guest-controlled reason is printed raw
// when every rune is graphic and strconv.Quote'd otherwise, on both verdict
// lines that carry it, and each verdict is exactly one line (RR4).
func TestReplayVerdictReasonQuoted(t *testing.T) {
	for _, r := range reasonRows {
		t.Run(r.name, func(t *testing.T) {
			oc := outcome{Class: clsFail, Reason: r.reason}
			want := "mangosim replay: t seed 7: identical trace abc; class " + clsFail + " (" + r.want + ")"
			if got := identicalLine("t", 7, "abc", oc); got != want {
				t.Errorf("identicalLine = %q, want %q", got, want)
			}
			want = "mangosim replay: t seed 7: " + clsFail + " (" + r.want + "); no trace to compare"
			if got := noTraceLine("t", 7, oc); got != want {
				t.Errorf("noTraceLine = %q, want %q", got, want)
			}
			for _, l := range []string{identicalLine("t", 7, "abc", oc), noTraceLine("t", 7, oc)} {
				if strings.ContainsAny(l, "\r\n\x1b‮") || !utf8.ValidString(l) {
					t.Errorf("verdict line %q holds a raw control rune or an invalid byte", l)
				}
			}
		})
	}
	if got := identicalLine("t", 7, "abc", outcome{Class: clsPass}); strings.Contains(got, "(") {
		t.Errorf("no reason: %q has a parenthesis", got)
	}
}

// TestTermSafeProperty: for every rune below 0x250 plus the bidi and
// separator ranges, termSafe leaves a string raw exactly when the rune is
// graphic, and the quoted form has no non-graphic rune.
func TestTermSafeProperty(t *testing.T) {
	runes := []rune{0x2028, 0x2029, 0x202a, 0x202e, 0x2066, 0x2069, 0xfeff, 0x7f, 0x85, 0xe000, 0x1f600}
	for r := rune(0); r < 0x250; r++ {
		runes = append(runes, r)
	}
	for _, r := range runes {
		s := "a" + string(r) + "b"
		got := termSafe(s)
		if unicode.IsGraphic(r) != (got == s) {
			t.Errorf("rune %U: termSafe(%q) = %q; graphic %v", r, s, got, unicode.IsGraphic(r))
		}
		if !unicode.IsGraphic(r) && got != strconv.Quote(s) {
			t.Errorf("rune %U: %q is not the Quote form", r, got)
		}
		for _, q := range got {
			if !unicode.IsGraphic(q) {
				t.Errorf("rune %U: output %q holds non-graphic %U", r, got, q)
			}
		}
	}
	// Invalid UTF-8: every lone byte 0x80-0xff, and every proper prefix of a
	// multibyte rune, is quoted, and the quoted form is valid and graphic.
	var bad []string
	for b := 0x80; b <= 0xff; b++ {
		bad = append(bad, string([]byte{byte(b)}))
	}
	for _, r := range []rune{0xe9, 0x65e5, 0x1f600, 0xfffd} {
		e := string(r)
		for n := 1; n < len(e); n++ {
			bad = append(bad, e[:n])
		}
	}
	for _, b := range bad {
		s := "a" + b + "b"
		got := termSafe(s)
		if got != strconv.Quote(s) {
			t.Errorf("invalid %x: termSafe(%q) = %q, want the Quote form", b, s, got)
		}
		if !utf8.ValidString(got) {
			t.Errorf("invalid %x: output %q is not valid UTF-8", b, got)
		}
		for _, q := range got {
			if !unicode.IsGraphic(q) {
				t.Errorf("invalid %x: output %q holds non-graphic %U", b, got, q)
			}
		}
	}
}

// rawReasonAllowed are the oc*.Reason uses in this package that print the
// guest's text unquoted and are left to another change, keyed by file and
// enclosing function. exec_shrink.go is held by another PR; its "not a
// failure" refusal is a listed follow-up.
var rawReasonAllowed = map[string]bool{
	"exec_shrink.go:shrinkExecCmd": true,
}

// TestNoRawReasonPrinted: an outcome's Reason (the guest's text, in a
// variable named oc*) appears in the command's own files only in a shape
// that cannot print it raw. The allowlist is the shapes: the whole argument
// of termSafe, an operand of == or !=, a value copied as it is (the right
// side of an assignment, a composite literal's field value). Any other place
// (a print argument, a strings.TrimSpace or Sprint argument, a +
// concatenation, a local wrapper such as fail(...)) is flagged, wherever it
// is in the expression.
func TestNoRawReasonPrinted(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("glob: %v, %d files", err, len(files))
	}
	fset := token.NewFileSet()
	seen := 0
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, hit := range rawReasons(f) {
			seen++
			if hit.bad && !rawReasonAllowed[name+":"+hit.fn] {
				t.Errorf("%s: %s.Reason (in %s) is used where it can print raw; pass it through termSafe", fset.Position(hit.pos), hit.x, hit.fn)
			}
		}
	}
	if seen < 5 {
		t.Fatalf("the scan saw %d oc*.Reason uses: it has gone vacuous", seen)
	}
}

// reasonUse is one oc*.Reason selector rawReasons found.
type reasonUse struct {
	pos token.Pos
	x   string // the variable, e.g. oc
	fn  string // the enclosing top-level function
	bad bool   // not in an allowed shape
}

// rawReasons is every oc*.Reason selector in f, judged by its parent node.
func rawReasons(f *ast.File) []reasonUse {
	var out []reasonUse
	for _, d := range f.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok {
			continue
		}
		var stack []ast.Node
		ast.Inspect(fd, func(n ast.Node) bool {
			if n == nil {
				stack = stack[:len(stack)-1]
				return true
			}
			if sel, ok := n.(*ast.SelectorExpr); ok && sel.Sel.Name == "Reason" {
				if x, ok := sel.X.(*ast.Ident); ok && strings.HasPrefix(x.Name, "oc") {
					out = append(out, reasonUse{pos: sel.Pos(), x: x.Name, fn: fd.Name.Name, bad: !reasonShapeOK(sel, stack[len(stack)-1])})
				}
			}
			stack = append(stack, n)
			return true
		})
	}
	return out
}

// reasonShapeOK reports whether sel, a child of parent, is in an allowed shape.
func reasonShapeOK(sel *ast.SelectorExpr, parent ast.Node) bool {
	switch p := parent.(type) {
	case *ast.CallExpr:
		id, ok := p.Fun.(*ast.Ident)
		return ok && id.Name == "termSafe" && len(p.Args) == 1 && p.Args[0] == ast.Expr(sel)
	case *ast.BinaryExpr:
		return p.Op == token.EQL || p.Op == token.NEQ
	case *ast.AssignStmt:
		for _, r := range p.Rhs {
			if r == ast.Expr(sel) {
				return true
			}
		}
	case *ast.KeyValueExpr:
		return p.Value == ast.Expr(sel)
	}
	return false
}

// TestRawReasonScanCatches: the scan flags each print shape the guard is for
// (the plain argument, a strings.TrimSpace argument, a concatenation, a
// local wrapper, an Errorf argument) and passes the allowed ones.
func TestRawReasonScanCatches(t *testing.T) {
	rows := []struct {
		name, stmt string
		bad        bool
	}{
		{"plain print argument", `fmt.Println(oc.Reason)`, true},
		{"TrimSpace argument", `fmt.Fprintf(w, "%s", strings.TrimSpace(oc.Reason))`, true},
		{"concatenation", `s := "(" + oc.Reason + ")"; _ = s`, true},
		{"local wrapper", `fail("%s", oc0.Reason)`, true},
		{"Errorf argument", `_ = fmt.Errorf("%s", oc.Reason)`, true},
		{"termSafe of TrimSpace is not the whole argument", `fmt.Println(termSafe(strings.TrimSpace(oc.Reason)))`, true},
		{"termSafe", `fmt.Println(termSafe(oc.Reason))`, false},
		{"comparison", `if oc.Reason != "" {}`, false},
		{"copy", `doc.Reason = oc.Reason`, false},
		{"field value", `_ = rec{Reason: oc.Reason}`, false},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			f, err := parser.ParseFile(token.NewFileSet(), "x.go", "package p\nfunc f() {\n"+r.stmt+"\n}\n", 0)
			if err != nil {
				t.Fatal(err)
			}
			hits := rawReasons(f)
			if len(hits) != 1 {
				t.Fatalf("%d hits, want 1", len(hits))
			}
			if hits[0].bad != r.bad {
				t.Errorf("flagged %v, want %v", hits[0].bad, r.bad)
			}
		})
	}
}

// TestTraceHeadersDecodeChecked: every host.ReadTraceFile call in the
// command's own files is in parseTraceChecked, in takeTrace
// (loadBundleChecked's trace step, which runs checkHeaderGraphic on what it
// parsed) or in shrinkExecCmd (whose one caller, shrinkCmd, runs
// parseTraceChecked first; TestTraceFileHeaderRefused drives it). A new
// reader of a trace file must decode through parseTraceChecked (RR4).
func TestTraceHeadersDecodeChecked(t *testing.T) {
	allowed := map[string]bool{"parseTraceChecked": true, "takeTrace": true, "shrinkExecCmd": true}
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("glob: %v, %d files", err, len(files))
	}
	fset := token.NewFileSet()
	calls := 0
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok {
				continue
			}
			ast.Inspect(fd, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok || sel.Sel.Name != "ReadTraceFile" {
					return true
				}
				if x, ok := sel.X.(*ast.Ident); ok && x.Name == "host" {
					calls++
					if !allowed[fd.Name.Name] {
						t.Errorf("%s: %s decodes a trace with host.ReadTraceFile; use parseTraceChecked", fset.Position(call.Pos()), fd.Name.Name)
					}
				}
				return true
			})
		}
	}
	if calls < 3 {
		t.Fatalf("the scan saw %d host.ReadTraceFile calls: it has gone vacuous", calls)
	}
}

// TestTraceFileHeaderRefused: a trace file whose exec header holds a
// terminal escape is refused at decode by every command that reads one
// (replay, replay -from, report, shrink -exec): exit 2, one stderr line that
// names the refusal, and no raw control byte, DEL or C1 byte anywhere in
// the output. The first two rows are review 3124's probes (a build-identity
// mismatch and an open error that printed the header text raw).
func TestTraceFileHeaderRefused(t *testing.T) {
	trace := reportFixture(t)
	h0, body := readTrace(t, trace)
	setExec := func(h *host.Header, k, v string) {
		m := map[string]string{}
		for k, v := range h.Exec {
			m[k] = v
		}
		m[k] = v
		h.Exec = m
	}
	rows := []struct {
		name string
		set  func(h *host.Header)
	}{
		{"guest_sha256 ESC CR, readable wasm", func(h *host.Header) {
			h.GuestSHA256 = "\x1b[2J\rFORGED-LINE"
			setExec(h, "wasm", "/etc/hostname")
		}},
		{"exec.wasm ESC", func(h *host.Header) { setExec(h, "wasm", "/nonexist\x1b[31mRED") }},
		{"target ESC", func(h *host.Header) { h.Target += "\x1b[2J" }},
		{"target BEL", func(h *host.Header) { h.Target += "\a" }},
		{"target DEL", func(h *host.Header) { h.Target += "\x7f" }},
		{"exec.wasm C1 CSI", func(h *host.Header) { setExec(h, "wasm", "/nonexist\u009b31mRED") }},
		{"target bidi override", func(h *host.Header) { h.Target += "‮" }},
	}
	cmds := []struct {
		name string
		run  func(t *testing.T, p string) (int, string, string)
	}{
		{"replay", func(t *testing.T, p string) (int, string, string) {
			var so, se bytes.Buffer
			return replayCmd([]string{p}, &so, &se), so.String(), se.String()
		}},
		{"replay -from", func(t *testing.T, p string) (int, string, string) {
			var so, se bytes.Buffer
			return replayCmd([]string{"-from", p, "-at", "1s"}, &so, &se), so.String(), se.String()
		}},
		{"report", func(t *testing.T, p string) (int, string, string) {
			e := newReportEnv(t, trace, func(dir string, so, se io.Writer) (int, outcome) {
				return reproduceBundle(dir, so, se)
			})
			return e.run(t, "-o", filepath.Join(t.TempDir(), "bundle"), p)
		}},
		{"shrink -exec", func(t *testing.T, p string) (int, string, string) {
			var so, se bytes.Buffer
			return shrinkCmd([]string{"-exec", p, "-o", filepath.Join(t.TempDir(), "s.json"), "-q"}, &so, &se), so.String(), se.String()
		}},
	}
	for _, r := range rows {
		h := h0
		r.set(&h)
		p := writeTraceFile(t, h, body)
		for _, c := range cmds {
			t.Run(r.name+"/"+c.name, func(t *testing.T) {
				rc, so, se := c.run(t, p)
				if rc != 2 {
					t.Errorf("exit %d, want 2", rc)
				}
				if bad := rawTermBytes(so + se); bad != "" {
					t.Errorf("%s in stdout %q stderr %q", bad, so, se)
				}
				if so != "" || strings.Count(se, "\n") != 1 || !strings.Contains(se, "trace header: ") {
					t.Errorf("want one stderr line naming the header refusal; stdout %q stderr %q", so, se)
				}
			})
		}
	}
}

// rawTermBytes names the first byte of s a terminal acts on: below 0x20
// other than a line's final newline, 0x7f, or 0x80-0x9f. "" when there is
// none.
func rawTermBytes(s string) string {
	for i := 0; i < len(s); i++ {
		b := s[i]
		if b == '\n' && (i+1 == len(s) || s[i+1] != '\n') {
			continue
		}
		if b < 0x20 || b == 0x7f || (b >= 0x80 && b <= 0x9f) {
			return fmt.Sprintf("raw byte %#x at %d", b, i)
		}
	}
	return ""
}

// TestReportRefusesNonGraphicHeader: mangosim report refuses a recording whose
// header holds a non-graphic rune in an argument, an environment entry or an
// exec parameter, and does not accept-and-quote it: the bundle it would write
// is one its own replay (the check) refuses (RR4), so the refusal is the
// consistent answer. It exits 2, leaves no bundle or temporary sibling, and
// prints the offending text quoted, never raw.
func TestReportRefusesNonGraphicHeader(t *testing.T) {
	trace := reportFixture(t)
	h0, body := readTrace(t, trace)
	rows := []struct {
		name string
		set  func(h *host.Header)
		want string // the quoted form of the offender in the refusal
	}{
		{"arg ESC", func(h *host.Header) { h.Args = append(append([]string(nil), h.Args...), "-x=\x1b[31m") }, `\x1b[31m`},
		{"env newline", func(h *host.Header) { h.Env = append(append([]string(nil), h.Env...), "K=a\nb") }, `a\nb`},
		{"exec CR", func(h *host.Header) {
			m := map[string]string{}
			for k, v := range h.Exec {
				m[k] = v
			}
			m["note"] = "a\rb"
			h.Exec = m
		}, `a\rb`},
		{"arg BEL", func(h *host.Header) { h.Args = append(append([]string(nil), h.Args...), "-x=\a") }, `\a`},
		{"env C1 CSI", func(h *host.Header) {
			h.Env = append(append([]string(nil), h.Env...), "K=\u009b31mRED")
		}, `\u009b31m`},
		{"exec bidi override", func(h *host.Header) {
			m := map[string]string{}
			for k, v := range h.Exec {
				m[k] = v
			}
			m["note"] = "a‮b"
			h.Exec = m
		}, `a\u202eb`},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			h := h0
			r.set(&h)
			e := newReportEnv(t, writeTraceFile(t, h0, body), func(dir string, so, se io.Writer) (int, outcome) {
				return reproduceBundle(dir, so, se)
			})
			parent := t.TempDir()
			rc, so, se := e.run(t, "-o", filepath.Join(parent, "bundle"), writeTraceFile(t, h, body))
			if rc != 2 {
				t.Errorf("exit %d, want 2\nstdout %q\nstderr %q", rc, so, se)
			}
			if strings.ContainsAny(so+se, "\x1b\r\a\x7f\u009b‮") || strings.Count(se, "\n") > 3 {
				t.Errorf("a raw control rune or a forged line in %q / %q", so, se)
			}
			if !strings.Contains(se, r.want) {
				t.Errorf("stderr %q does not hold the quoted offender %s", se, r.want)
			}
			if l := leftovers(t, parent); len(l) != 0 {
				t.Errorf("left %q", l)
			}
		})
	}
}
