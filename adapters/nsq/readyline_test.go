package nsqadapter

import (
	"go/ast"
	"go/constant"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// guestMain is the guest source TestNoServerUpInGuest reads.
const guestMain = "guest/main.go"

// serverUpText is the ready line's text as the checker reads it
// (checker/dumpfailed.go, serverUpLine: the prefix "| SERVER up ").
const serverUpText = "SERVER up"

// serverUpLines returns the lines of the Go source at path where a string
// constant holds serverUpText, in source order and each once, wherever in
// the file the constant stands.
//
// nsqd's Main returns only once the server stopped, so a line that reads as a
// ready line reports a stop where the checker reads readiness. Where a line
// is written says nothing about when it runs: one after Main, one before it
// that runs after (defer, a closure called later, goto back) and one in a
// helper all can. The guest prints no ready line, so the scan refuses the
// text itself, by no position.
//
// Covered: a string literal, or a parenthesized or "+"-joined chain of them
// (stringConst), in any expression of the file: a call's argument, a
// declaration's or assignment's value, a composite's element or field, in
// any function and at package level.
//
// Not covered (the scan reads constants, not what a call prints, and folds
// no name):
//   - operands that only join into the text as the call prints them:
//     fmt.Println("SERVER", "up") and fmt.Printf("SERVER %s\n", "up");
//   - a call that builds the text from constants at run time:
//     strings.Join([]string{"SERVER", "up"}, " ") and strings.ToUpper("server up");
//   - a name, which is not folded: const sp = " up" with fmt.Println("SERVER" + sp);
//   - a "+" chain that starts with a name, so no constant part holds the text:
//     sep + "SERVER " + "up", which Go groups as (sep + "SERVER ") + "up";
//   - text from pieces that are not constants: "SERVER " + u, u a run-time value.
//
// guestMutants has a row per form above, and its "not covered" rows pass the
// scan on purpose: that list is true of this scan, or the test fails.
//
// The scan fails closed: a source that does not parse, an empty file too, is
// an error, never no line.
func serverUpLines(path string) ([]int, error) {
	fset := token.NewFileSet()
	af, err := parser.ParseFile(fset, path, nil, 0)
	if err != nil {
		return nil, err
	}
	var lines []int
	ast.Inspect(af, func(n ast.Node) bool {
		e, ok := n.(ast.Expr)
		if !ok {
			return true
		}
		if v, ok := stringConst(e); ok && strings.Contains(v, serverUpText) {
			// The walk is in source order, so one line repeats only next to
			// itself (a parenthesized literal, an operand of its own chain,
			// two arguments on a line).
			if line := fset.Position(e.Pos()).Line; len(lines) == 0 || lines[len(lines)-1] != line {
				lines = append(lines, line)
			}
		}
		return true
	})
	return lines, nil
}

// stringConst returns the value of e when e is a string constant the scan can
// fold: a string literal, or a parenthesized or "+"-joined chain of them
// (go/constant reads a literal). An identifier is not folded, so a named
// constant is not a constant here (serverUpLines, Not covered).
func stringConst(e ast.Expr) (string, bool) {
	switch e := ast.Unparen(e).(type) {
	case *ast.BasicLit:
		if e.Kind != token.STRING {
			return "", false
		}
		v := constant.MakeFromLiteral(e.Value, token.STRING, 0) // nil for a literal it cannot read
		if v == nil || v.Kind() != constant.String {
			return "", false
		}
		return constant.StringVal(v), true
	case *ast.BinaryExpr:
		if e.Op != token.ADD {
			return "", false
		}
		x, ok := stringConst(e.X)
		if !ok {
			return "", false
		}
		y, ok := stringConst(e.Y)
		if !ok {
			return "", false
		}
		return x + y, true
	}
	return "", false
}

// edit replaces anchor with text in a copy of guest/main.go (guestCopy).
type edit struct {
	anchor string // the text replaced in the copy; it must occur exactly once; "": the whole source, so text "" is an empty file
	text   string // what replaces anchor; "": removes it
}

// The lines of guest/main.go the edits anchor to; each occurs once.
const (
	mainCall = "if err := d.Main(); err != nil {"            // runServer's Main call
	park     = "select {}"                                   // runServer's last statement, after the "SERVER stopped" line
	below    = "// start is the stock nsqd binary's startup" // the comment above start, the first func below runServer
	mainFunc = "func main() {"                               // the first func of the file
)

// at inserts lines before anchor, wherever it is in the file.
func at(anchor string, lines ...string) []edit {
	return []edit{{anchor, strings.Join(lines, "\n") + "\n" + anchor}}
}

// after inserts lines before the park, where runServer runs after Main;
// before inserts them before the Main call, where it runs before it.
func after(lines ...string) []edit { return at(park, lines...) }

func before(lines ...string) []edit { return at(mainCall, lines...) }

// verdict is what serverUpLines must report for a copy.
type verdict string

const (
	refused    verdict = "refused" // exactly n lines, n >= 1, and no error
	clean      verdict = "clean"   // no line, no error
	failClosed verdict = "error"   // an error, never a line count
)

// guestMutants are copies of guest/main.go, each with one change, the
// verdict the scan must give it and n: the exact number of lines the scan
// reports for a refused or clean copy (a failClosed copy gets an error
// instead).
var guestMutants = []struct {
	name  string  // the subtest's name
	edits []edit  // the change, applied to a copy of guest/main.go; nil: the guest as it is
	want  verdict // what the scan must report
	n     int     // refused or clean: the exact number of lines the scan reports
}{
	// The forms that passed the scan before it was widened (#1943's review:
	// it looked only at a string literal argument of a fmt.Print* call).
	{"Fprintln", after(`fmt.Fprintln(os.Stdout, "SERVER up (nsqd.Main returned)")`), refused, 1},
	{"println builtin", after(`println("SERVER up (nsqd.Main returned)")`), refused, 1},
	{"concatenation", after(`fmt.Println("SERVER " + "up (nsqd.Main returned)")`), refused, 1},
	{"parenthesized constant", after(`fmt.Println("SERVER " + ("up (nsqd.Main returned)"))`), refused, 1},
	{"Sprintf", after(`fmt.Println(fmt.Sprintf("SERVER up %d", opts.MemQueueSize))`), refused, 1},
	{"variable", after(`readyText := "SERVER up (nsqd.Main returned)"`, `fmt.Println(readyText)`), refused, 1},
	// One line is reported once.
	{"parenthesized literal", after(`fmt.Println(("SERVER up (nsqd.Main returned)"))`), refused, 1},
	{"two constants on one line", after(`fmt.Println("SERVER up (nsqd.Main returned)", "SERVER up again")`), refused, 1},
	// Two lines hold the text: the scan reports each line once, and the
	// count is the lines that hold it, not the constants.
	{"two lines, each once", after(`fmt.Println("SERVER up (nsqd.Main returned)")`, `fmt.Println("SERVER up again")`), refused, 2},
	{"two lines, the second with two constants", after(`fmt.Println("SERVER up (nsqd.Main returned)")`, `fmt.Println("SERVER up again", "SERVER up a third time")`), refused, 2},
	// Execution order is not source order (#1957's review, B1): each form
	// holds the text in a constant the scan sees, before Main or across it.
	{"ready line before Main", before(`fmt.Println("SERVER up (nsqd.Main returned)")`), refused, 1},
	{"defer before Main", before(`defer fmt.Println("SERVER up (nsqd.Main returned)")`), refused, 1},
	{"closure called later", append(before(`up := func() { fmt.Println("SERVER up (nsqd.Main returned)") }`), after(`up()`)...), refused, 1},
	{"deferred print of a name", before(`readyText := "SERVER up (nsqd.Main returned)"`, `defer fmt.Println(readyText)`), refused, 1},
	{"goto back across Main", append(before("again:", `fmt.Println("SERVER up (nsqd.Main returned)")`), after("goto again")...), refused, 1},
	{"one line before Main and one after", append(before(`fmt.Println("SERVER up early")`), after(`fmt.Println("SERVER up (nsqd.Main returned)")`)...), refused, 2},
	{"a copy of a name", append(before(`readyText := "SERVER up (nsqd.Main returned)"`, `readyToo := readyText`), after(`fmt.Println(readyToo)`)...), refused, 1},
	{"a slice element", append(before(`readyText := []string{"SERVER up (nsqd.Main returned)"}`), after(`fmt.Println(readyText[0])`)...), refused, 1},
	{"a struct field", append(before(`readyText := struct{ s string }{"SERVER up (nsqd.Main returned)"}`), after(`fmt.Println(readyText.s)`)...), refused, 1},
	{"strings.Join of a constant holding the text", after(`fmt.Println(strings.Join([]string{"SERVER up (nsqd.Main returned)", "nsqd"}, " "))`), refused, 1},
	{"strings.ToUpper of a constant holding the text", after(`fmt.Println(strings.ToUpper("SERVER up (nsqd.Main returned)"))`), refused, 1},
	// Scope: the whole file, and any place inside the constant.
	{"helper below runServer", at(below, `func ready() { fmt.Println("SERVER up (nsqd.Main returned)") }`), refused, 1},
	{"package-level var", at(mainFunc, `var readyBanner = "SERVER up (nsqd.Main returned)"`), refused, 1},
	{"text after a newline in the constant", after(`fmt.Print("x\nSERVER up (nsqd.Main returned)\n")`), refused, 1},
	// Another text is clean.
	{"another text", after(`fmt.Println("SERVER stopped again (nsqd.Main returned)")`), clean, 0},
	// The forms the scan cannot see (serverUpLines, Not covered). Each passes
	// on purpose, so that list is true of the scan: when the scan learns a
	// form, its row fails, and the two move together.
	{"not covered: Println joining its operands", after(`fmt.Println("SERVER", "up")`), clean, 0},
	{"not covered: Printf format", after(`fmt.Printf("SERVER %s\n", "up")`), clean, 0},
	{"not covered: strings.Join of two constants", after(`fmt.Println(strings.Join([]string{"SERVER", "up"}, " "))`), clean, 0},
	{"not covered: strings.ToUpper of a lower-case constant", after(`fmt.Println(strings.ToUpper("server up (nsqd.main returned)"))`), clean, 0},
	{"not covered: a named constant", append(before(`const sp = " up"`), after(`fmt.Println("SERVER" + sp)`)...), clean, 0},
	{"not covered: a run-time piece", after(`suffix := " up"`, `fmt.Println("SERVER" + suffix)`), clean, 0},
	{"not covered: a chain that starts with a name", after(`sep := ""`, `fmt.Println(sep + "SERVER " + "up")`), clean, 0},
	// A source the scan cannot read fails closed.
	{"unparsable", []edit{{park, "select {("}}, failClosed, 0},
	{"no package clause", []edit{{"package main", ""}}, failClosed, 0},
	{"empty source", []edit{{"", ""}}, failClosed, 0},
}

// guestCopy writes a copy of guest/main.go to a temp dir with the edits
// applied, each replacing its anchor, which must occur exactly once, and
// returns the copy's path.
func guestCopy(t *testing.T, edits []edit) string {
	t.Helper()
	b, err := os.ReadFile(guestMain)
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	for _, e := range edits {
		if e.anchor == "" {
			src = e.text // the whole source
			continue
		}
		if n := strings.Count(src, e.anchor); n != 1 {
			t.Fatalf("%s: edit anchor %q occurs %d times, want 1", guestMain, e.anchor, n)
		}
		src = strings.Replace(src, e.anchor, e.text, 1)
	}
	path := filepath.Join(t.TempDir(), "main.go")
	if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestNoServerUpInGuest pins #1935: the line runServer prints once nsqd's
// Main returns says "SERVER stopped", and nothing that reads as a ready line
// (the checker's "| SERVER up ", checker/dumpfailed.go serverUpLine) may be
// anywhere in guest/main.go: Main returns only once the server stopped, so
// such a line reports a stop wherever it is printed. Until #1935 the line
// said "SERVER up memqueue ...", and planting that text back passed every
// test: the targethash pin saw only the literal's length.
func TestNoServerUpInGuest(t *testing.T) {
	lines, err := serverUpLines(guestMain)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range lines {
		t.Errorf("guest/main.go:%d: %q reads as a ready line (checker/dumpfailed.go, serverUpLine); nsqd's Main returns only once the server stopped, so printed anywhere it reports a stop where the checker reads readiness", line, serverUpText)
	}
}

// TestGuestMutants runs the scan over each copy of guest/main.go in
// guestMutants and wants its verdict: every form that holds the text in a
// constant is refused, on exactly its lines; the forms the scan cannot see
// and another text are clean; and a source the scan cannot read is an error.
func TestGuestMutants(t *testing.T) {
	for _, m := range guestMutants {
		t.Run(m.name, func(t *testing.T) {
			lines, err := serverUpLines(guestCopy(t, m.edits))
			switch m.want {
			case refused, clean:
				if err != nil {
					t.Fatal(err)
				}
				if len(lines) != m.n || (m.want == refused && len(lines) == 0) {
					t.Fatalf("%d line(s) refused, %v; want exactly %d", len(lines), lines, m.n)
				}
			case failClosed:
				if err == nil {
					t.Fatalf("lines %v, no error; want the scan to fail closed", lines)
				}
			}
		})
	}
}
