package codecheck

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// expFixture is the package of the Experimental-column fixtures: names
// marked in each place a marker can be, and names left unmarked.
const expFixture = `package p

// F is stable.
func F() {}

// G is new.
//
// Experimental: x.
func G() {}

// H is not marked.
func H() {}

// T is stable.
type T struct {
	// A is new.
	//
	// Experimental: x.
	A int
	B int
}

// M is new.
//
// Experimental: x.
func (T) M() {}

// N is not marked.
func (T) N() {}

// E is experimental.
//
// Experimental: x.
type E struct{ C int }

// K is on an experimental type.
func (E) K() {}

// Experimental: the group.
var (
	V = 1
)
`

// expHeader is the docs table header the fixtures use.
const expHeader = "| Package | Stable | Experimental |"

// expTree writes the fixture package at pkg, a docs table whose only row is
// pkg with Experimental cell cell, and pkg's golden (as the tree prints it)
// under the name golden in root/g. It returns root.
func expTree(t *testing.T, pkg, cell, golden string) string {
	t.Helper()
	return expTreeHeader(t, expHeader, pkg, cell, golden)
}

// expTreeHeader is expTree with the table header header.
func expTreeHeader(t *testing.T, header, pkg, cell, golden string) string {
	t.Helper()
	root := t.TempDir()
	for name, s := range map[string]string{
		pkg + "/p.go": expFixture,
		compatDoc:     stableSection + "\n\n" + header + "\n|---|---|---|\n| `" + pkg + "` | x | " + cell + " |\n",
	} {
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	g := filepath.Join(root, "g")
	if err := os.Mkdir(g, 0o755); err != nil {
		t.Fatal(err)
	}
	text := apiSurface(loadTree(t, root)[pkg], map[string]bool{pkg: true})
	if err := os.WriteFile(filepath.Join(g, golden+".txt"), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return root
}

// TestAPIExperimentalColumn: every backticked name in a row's Experimental
// cell is declared in that package and marked Experimental:, where it is
// declared or (for a method or field) on its type; a malformed cell fails
// closed; a nested package directory has a dotted golden name.
func TestAPIExperimentalColumn(t *testing.T) {
	const (
		unmarked = "which has no Experimental: doc paragraph"
		missing  = "which the package does not declare"
	)
	tests := []struct {
		name string
		pkg  string // the package directory
		cell string // the Experimental cell
		want []string
	}{
		{"marked func", "p", "`G`", nil},
		{"marked field", "p", "`T.A`", nil},
		{"marked method", "p", "`T.M`", nil},
		{"experimental type", "p", "`E`", nil},
		{"method of an experimental type", "p", "`E.K`", nil},
		{"field of an experimental type", "p", "`E.C`", nil},
		{"var in a marked group", "p", "`V`", nil},
		{"prose and no names", "p", "none", nil},
		{"unmarked func", "p", "`H`", []string{"names H, " + unmarked}},
		{"stable func", "p", "`F`", []string{"names F, " + unmarked}},
		{"unmarked field", "p", "`T.B`", []string{"names T.B, " + unmarked}},
		{"unmarked method", "p", "`T.N`", []string{"names T.N, " + unmarked}},
		{"undeclared name", "p", "`Z`", []string{"names Z, " + missing}},
		{"bogus name", "p", "`Bogus`", []string{"names Bogus, " + missing}},
		{"marked method named on another type", "p", "`E.M`", []string{"names E.M, " + missing}},
		{"method of a marked type named on another type", "p", "`T.K`", []string{"names T.K, " + missing}},
		{"undeclared member", "p", "`T.Z`", []string{"names T.Z, " + missing}},
		{"member of an undeclared type", "p", "`Q.A`", []string{"names Q.A, " + missing}},
		{"a method name is not a top-level name", "p", "`M`", []string{"names M, " + missing}},
		{"bad name last", "p", "`G`, `T.M` and `H`", []string{"names H, " + unmarked}},
		{"bad name first", "p", "`H`, `G` and `T.M`", []string{"names H, " + unmarked}},
		{"nested package", "a/p", "`G` and `T.M`", nil},
		{"nested package, bad name", "a/p", "`Z`", []string{"names Z, " + missing}},
		{"call syntax", "p", "`G()`", []string{`"G()" in the Experimental cell of p is not a Go name`}},
		{"qualified name", "p", "`p.G`", []string{`"p.G" in the Experimental cell`}},
		{"three parts", "p", "`T.A.X`", []string{`"T.A.X" in the Experimental cell`}},
		{"unbalanced backticks", "p", "`G", []string{"unbalanced backticks in the Experimental cell of p"}},
		{"empty backticks", "p", "``", []string{`"" in the Experimental cell`}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := expTree(t, tt.pkg, tt.cell, goldenName(tt.pkg))
			msgs := checkAPITree(t, root, filepath.Join(root, "g"), false)
			ok := len(msgs) == len(tt.want)
			for i := range msgs {
				ok = ok && strings.Contains(msgs[i], tt.want[i])
			}
			if !ok {
				t.Fatalf("messages = %q, want %d containing %q", msgs, len(tt.want), tt.want)
			}
		})
	}
	t.Run("nested golden under the last segment's name", func(t *testing.T) {
		root := expTree(t, "a/p", "`G`", "p")
		msgs := checkAPITree(t, root, filepath.Join(root, "g"), false)
		if len(msgs) != 2 || !strings.HasPrefix(msgs[0], "open ") || !strings.HasPrefix(msgs[1], "goldens in ") {
			t.Fatalf("messages = %q, want the missing a.p.txt and the golden set mismatch", msgs)
		}
	})
	t.Run("no Experimental cell", func(t *testing.T) {
		md := stableSection + "\n\n| Package | Stable | Experimental |\n|---|---|---|\n| `p` | x |\n"
		if _, _, err := packageTable(md); err == nil || !strings.Contains(err.Error(), "package p has no Experimental cell") {
			t.Fatalf("packageTable = %v, want the missing-cell error", err)
		}
	})
	// A header with no cell spelled exactly Experimental, or two, is refused
	// whatever the row's cell holds, so a renamed or dropped column cannot
	// turn the check off (a bogus name, the positive control above, fails
	// under the right header).
	for _, h := range []struct{ name, header string }{
		{"renamed header", "| Package | Stable | Experimental names |"},
		{"lower-case header", "| Package | Stable | experimental |"},
		{"no Experimental column", "| Package | Stable | Notes |"},
		{"two Experimental columns", "| Package | Experimental | Experimental |"},
	} {
		for _, cell := range []string{"`G`", "`Bogus`", "`G()`", "none"} {
			t.Run(h.name+" "+cell, func(t *testing.T) {
				root := expTreeHeader(t, h.header, "p", cell, "p")
				msgs := checkAPITree(t, root, filepath.Join(root, "g"), false)
				if len(msgs) != 1 || !strings.Contains(msgs[0], "header cells spelled exactly \"Experimental\", want 1") {
					t.Fatalf("messages = %q, want the header refusal", msgs)
				}
			})
		}
	}
	t.Run("stablePackages refuses a table with no Experimental column", func(t *testing.T) {
		md := stableSection + "\n\n| Package | Stable |\n|---|---|\n| `p` | x |\n"
		if pkgs, err := stablePackages(md); err == nil || pkgs != nil {
			t.Fatalf("stablePackages = %q, %v; want the header refusal", pkgs, err)
		}
	})
}
