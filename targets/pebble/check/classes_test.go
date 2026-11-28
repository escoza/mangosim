package check

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"go.escoza.com/mangosim/checker"
)

// classLit matches the start of a violation or warning literal: a class name
// (words, then an optional parenthesised qualifier) and a colon. Copied from
// adapters/paxi/check/classes_test.go.
var classLit = regexp.MustCompile(`^([a-zA-Z][a-zA-Z-]*(?: [a-zA-Z-]+)*(?: \([^)]*\))?): `)

// classFmt matches a format literal that renders its first argument as the
// class: "%s: ...". A class printed that way, through a string constant, is
// invisible to the literal scan alone (linexcuse.go's warning was).
var classFmt = regexp.MustCompile(`^%s: `)

// notClasses are the literals of that shape that are not classes. A literal
// of the shape that is neither here nor in Classes fails the test (allowlist).
var notClasses = map[string]string{
	"INCONCLUSIVE": "the verdict text of Report.Summary, not a violation or warning class",
	"panic":        "the Go runtime's panic line prefix the checker parses from the server log",
	"fatal error":  "the Go runtime's fatal error line prefix the checker parses from the server log",
}

// notFmtClasses are "%s: ..." format literals whose first argument is not a
// package-level string const and which do not render a class. Empty today:
// the package's only literal of the shape (linexcuse.go's warning format)
// renders a class held in a const. A real non-class use of the shape joins
// here with its excuse, the way notClasses excuses class-shaped literals.
var notFmtClasses = map[string]string{}

// sourceClasses returns the class names written in dir's non-test source,
// each mapped to its position: the prefix of every string literal shaped like
// "<class>: ...", plus the value of every string constant a "%s: ..." format
// literal renders as a class (a class printed through a const). It also
// returns problems: every "%s: ..." format call whose first argument is not
// one of those consts — a local variable, a package var, a const declared
// inside a function, a parameter, a selector, a call, a literal, and a local
// variable, parameter or function-local const that shadows a package const
// of the same name (pkgConst) — cannot be scanned, so the class it renders
// would be invisible to Classes; the caller fails on it, the scan never
// skips it silently.
func sourceClasses(t *testing.T, dir string) (out map[string]string, problems []string) {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no source files in %s: %v", dir, err)
	}
	fset := token.NewFileSet()
	var afs []*ast.File
	consts := map[string]string{} // package-level string constants, by name
	// top holds every package-level const spec, so pkgConst can tell one
	// from a local declaration that shadows it.
	top := map[*ast.ValueSpec]bool{}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		af, err := parser.ParseFile(fset, f, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", f, err)
		}
		afs = append(afs, af)
		for name, v := range fileConsts(af, top) {
			consts[name] = v
		}
	}
	out = map[string]string{}
	for _, af := range afs {
		ast.Inspect(af, func(n ast.Node) bool {
			if n, ok := n.(*ast.BasicLit); ok && n.Kind == token.STRING {
				if s, err := strconv.Unquote(n.Value); err == nil {
					if m := classLit.FindStringSubmatch(s); m != nil {
						out[m[1]] = fset.Position(n.Pos()).String()
					}
				}
			}
			c, ok := n.(*ast.CallExpr)
			if !ok || len(c.Args) < 2 {
				return true
			}
			lit, ok := c.Args[0].(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			s, err := strconv.Unquote(lit.Value)
			if err != nil || !classFmt.MatchString(s) {
				return true
			}
			if _, excuse := notFmtClasses[s]; excuse {
				return true // a real non-class use of the shape, allowlisted
			}
			pos := fset.Position(lit.Pos()).String()
			if id, ok := c.Args[1].(*ast.Ident); ok {
				if v, ok := pkgConst(id, consts, top); ok {
					out[v] = pos
					return true
				}
			}
			problems = append(problems, fmt.Sprintf("%s: the %q format renders a class through %s, which is not a package-level string const; hold the class in one (as linexcuse.go's readBeforeSyncReason is) or excuse the format in notFmtClasses", pos, s, argSrc(fset, c.Args[1])))
			return true
		})
	}
	return out, problems
}

// pkgConst returns the value of the package-level string const id names.
// The name is resolved through the AST scope, not by name alone: the parser
// sets id.Obj for a name declared in id's own file, and such a name counts
// only when its declaration is a top-level const spec (in top), so a local
// variable, a parameter or a function-local const that shadows a package
// const of the same name does not resolve. A name the file leaves unresolved
// (Obj nil) is declared in another file of the package, or nowhere; it is
// looked up among every file's consts.
func pkgConst(id *ast.Ident, consts map[string]string, top map[*ast.ValueSpec]bool) (string, bool) {
	if id.Obj != nil {
		if vs, ok := id.Obj.Decl.(*ast.ValueSpec); !ok || !top[vs] {
			return "", false // declared in this file, but not as a package-level const
		}
	}
	v, ok := consts[id.Name]
	return v, ok
}

// fileConsts returns af's package-level string constants, by name, and adds
// every package-level const spec of af to top (string-valued or not).
func fileConsts(af *ast.File, top map[*ast.ValueSpec]bool) map[string]string {
	out := map[string]string{}
	for _, d := range af.Decls {
		g, ok := d.(*ast.GenDecl)
		if !ok || g.Tok != token.CONST {
			continue
		}
		for _, s := range g.Specs {
			vs, ok := s.(*ast.ValueSpec)
			if !ok {
				continue
			}
			top[vs] = true
			for i, name := range vs.Names {
				if i >= len(vs.Values) {
					continue
				}
				if lit, ok := vs.Values[i].(*ast.BasicLit); ok && lit.Kind == token.STRING {
					if s, err := strconv.Unquote(lit.Value); err == nil {
						out[name.Name] = s
					}
				}
			}
		}
	}
	return out
}

// argSrc renders e as it is written in the source, for problem messages.
func argSrc(fset *token.FileSet, e ast.Expr) string {
	var b strings.Builder
	if err := printer.Fprint(&b, fset, e); err != nil {
		return fmt.Sprintf("an expression of type %T", e)
	}
	return b.String()
}

// Every class the source prints is in Classes, and every row of Classes is
// printed by the source (a stale row would let a registry row name a class
// that can never occur).
func TestClassesComplete(t *testing.T) {
	src, problems := sourceClasses(t, ".")
	for _, p := range problems {
		t.Error(p)
	}
	if len(src) < 6 {
		t.Fatalf("found only %d classes in the source, the scan is broken: %v", len(src), src)
	}
	for name, pos := range src {
		if _, skip := notClasses[name]; skip {
			continue
		}
		if known, _ := ClassKnown(name); !known {
			t.Errorf("%s: class %q is printed by the checker but not in Classes (add it to classes.go)", pos, name)
		}
	}
	for _, c := range Classes {
		if _, ok := src[c.Name]; !ok {
			t.Errorf("Classes has %q, but no literal in the source prints it", c.Name)
		}
	}
}

// The scan finds a planted class literal, and a class planted through a
// string constant rendered by a "%s: ..." format, and ClassKnown rejects
// both, so the test above fails on a source that prints a class the table
// lacks either way.
func TestClassesScanSeesPlant(t *testing.T) {
	dir := t.TempDir()
	src := "package p\n" +
		"import \"fmt\"\n" +
		"const reason = \"planted const class\"\n" +
		"var _ = \"planted new class: detail\"\n" +
		"var _ = \"INCONCLUSIVE: x\"\n" +
		"var _ = \"no colon here\"\n" +
		"var _ = fmt.Sprintf(\"%s: through a const\", reason)\n"
	if err := os.WriteFile(filepath.Join(dir, "p.go"), []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	got, problems := sourceClasses(t, dir)
	if len(problems) != 0 {
		t.Errorf("scan problems %v, want none: the format's argument is a package-level string const", problems)
	}
	for _, want := range []string{"planted new class", "INCONCLUSIVE", "planted const class"} {
		if _, ok := got[want]; !ok {
			t.Errorf("scan found %v, want %q among them", got, want)
		}
	}
	if len(got) != 3 {
		t.Errorf("scan found %d classes (%v), want 3", len(got), got)
	}
	if k, _ := ClassKnown("planted new class"); k {
		t.Error("a planted class is known")
	}
	if k, _ := ClassKnown("planted const class"); k {
		t.Error("a planted const class is known")
	}
}

// A "%s: ..." format whose first argument the scan cannot resolve to a
// package-level string const is a problem, not a silent skip: the class such
// a call renders would be invisible to Classes, which is the gap this scan
// exists to close. Every form of unresolvable argument is planted: the
// round-1 review's local variable, a package var, a const declared inside a
// function, a selector, a call, a literal, a local variable ahead of a
// resolvable const (which pins that the scan reads the first format
// argument, not the last), and the round-2 review's three shadows: a local
// variable, a function-local const and a parameter, each named like a
// package-level string const beside it (which pins that the scan resolves
// the name through the scope, not by name alone).
func TestClassesScanFlagsUnresolvedFmtArg(t *testing.T) {
	for _, tc := range []struct{ name, src string }{
		{"local-var", "func warn(n int) string {\n\tcause := \"planted local class\"\n\treturn fmt.Sprintf(\"%s: %d\", cause, n)\n}\n"},
		{"package-var", "var cause = \"planted var class\"\n\nvar _ = fmt.Sprintf(\"%s: detail\", cause)\n"},
		{"func-const", "func warn() string {\n\tconst cause = \"planted fn const class\"\n\treturn fmt.Sprintf(\"%s: detail\", cause)\n}\n"},
		{"selector", "var _ = fmt.Sprintf(\"%s: detail\", pkg.Reason)\n"},
		{"call", "var _ = fmt.Sprintf(\"%s: detail\", reason())\n"},
		{"literal", "var _ = fmt.Sprintf(\"%s: detail\", \"planted literal class\")\n"},
		{"local-var-before-const", "const okReason = \"planted ok class\"\n\nfunc warn(n int) string {\n\tcause := \"planted local class\"\n\treturn fmt.Sprintf(\"%s: %d of %s\", cause, n, okReason)\n}\n"},
		{"shadow-local", "const cause = \"planted pkg class\"\n\nfunc warn(n int) string {\n\tcause := \"planted local class\"\n\treturn fmt.Sprintf(\"%s: %d\", cause, n)\n}\n"},
		{"shadow-fnconst", "const cause = \"planted pkg class\"\n\nfunc warn(n int) string {\n\tconst cause = \"planted fn const class\"\n\treturn fmt.Sprintf(\"%s: %d\", cause, n)\n}\n"},
		{"shadow-param", "const cause = \"planted pkg class\"\n\nfunc warn(cause string, n int) string {\n\treturn fmt.Sprintf(\"%s: %d\", cause, n)\n}\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			src := "package p\n\nimport \"fmt\"\n\n" + tc.src
			if err := os.WriteFile(filepath.Join(dir, "p.go"), []byte(src), 0o600); err != nil {
				t.Fatal(err)
			}
			got, problems := sourceClasses(t, dir)
			if len(problems) != 1 {
				t.Fatalf("scan reported %d problems (%v), want exactly one flagging the format", len(problems), problems)
			}
			if !strings.Contains(problems[0], "p.go:") {
				t.Errorf("problem %q does not name the file:line", problems[0])
			}
			if len(got) != 0 {
				t.Errorf("scan classes %v, want none: a class rendered through an unresolvable argument must not reach the table unflagged", got)
			}
		})
	}
}

// The const a "%s: ..." format renders can live in another file than the
// format: the scan collects every non-test file's consts before it resolves
// any use. Both glob orders must find the class (keeping only the first, or
// only the last, file's consts loses it; the round-1 review's last-only
// mutant survived exactly that gap).
func TestClassesScanSeesConstAcrossFiles(t *testing.T) {
	for _, tc := range []struct{ constFile, useFile string }{
		{"a.go", "b.go"}, // the const's file is scanned first
		{"b.go", "a.go"}, // the const's file is scanned last
	} {
		t.Run("const in "+tc.constFile, func(t *testing.T) {
			dir := t.TempDir()
			decl := "package p\n\nconst crossReason = \"planted cross-file class\"\n"
			use := "package p\n\nimport \"fmt\"\n\nvar _ = fmt.Sprintf(\"%s: rendered in another file\", crossReason)\n"
			if err := os.WriteFile(filepath.Join(dir, tc.constFile), []byte(decl), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, tc.useFile), []byte(use), 0o600); err != nil {
				t.Fatal(err)
			}
			got, problems := sourceClasses(t, dir)
			if len(problems) != 0 {
				t.Errorf("scan problems %v, want none: crossReason is a package-level string const", problems)
			}
			if _, ok := got["planted cross-file class"]; !ok {
				t.Errorf("scan found %v, want the class of a const declared in %s and rendered in %s", got, tc.constFile, tc.useFile)
			}
			if len(got) != 1 {
				t.Errorf("scan found %d classes (%v), want 1", len(got), got)
			}
		})
	}
}

// ClassKnown reads both tables and fails closed.
func TestClassKnown(t *testing.T) {
	for _, c := range []struct {
		name        string
		known, warn bool
	}{
		{"open-teardown-panic", true, false},
		{"client crash", true, false},
		{"restart failure", true, false},
		{"vacuous run", true, false},
		{"harness-incomplete", true, false},
		{"batch-atomicity", true, false},
		{"read before WAL sync, lost at power loss", true, true},
		{"kv linearizability", true, false}, // checker.KitClasses
		{"inconclusive", true, true},        // checker.KitClasses, the warning class
		{"", false, false},
		{"no such class", false, false},
	} {
		if k, w := ClassKnown(c.name); k != c.known || w != c.warn {
			t.Errorf("ClassKnown(%q) = %v, %v; want %v, %v", c.name, k, w, c.known, c.warn)
		}
	}
	seen := map[string]bool{}
	for _, c := range Classes {
		if c.Name == "" || strings.Contains(c.Name, ":") || seen[c.Name] {
			t.Errorf("bad or duplicate class %q", c.Name)
		}
		seen[c.Name] = true
	}
}

// Every warning class the pinned read-before-sync traces print (the excuse's
// warning, which goes through the readBeforeSyncReason const the literal scan
// alone could not see) is a known warning class: ClassKnown with warn=true.
// Before the class was added to Classes, a known-bug row naming it was
// refused (ClassKnown failed closed on it).
func TestRealReadBeforeSyncClassKnown(t *testing.T) {
	for _, f := range []string{"read-before-sync-seed173.txt.gz", "read-before-sync-seed329.txt.gz"} {
		r := Check(load(t, f), Config{Servers: 1})
		if len(r.Warnings) == 0 {
			t.Fatalf("%s: want the read-before-sync warning, got none: %s", f, r.Summary())
		}
		for _, w := range r.Warnings {
			c := checker.Class(w)
			known, warn := ClassKnown(c)
			if !known || !warn {
				t.Errorf("%s: warning class %q: ClassKnown = %v, %v; want true, true (a warning class of Classes)", f, c, known, warn)
			}
		}
	}
}
