package codecheck

// Function and file size check (Code of Code R16, R17): no function or method
// body spans more than 150 lines (from the line of `func` to the line of its
// closing `}`, both included), and no non-test .go file has more than 1,500
// lines. The check parses only, through the shared loadTree walker (like the
// concretedeps, codemap, relaxcall and registry checks), and walks the same
// set of files as TestFieldComments: every non-test .go file under mangosim/,
// minus the exempt paths (_overlay/, testdata/, dot directories) and
// generated files.
//
// Debt is held in size_baseline.txt, one "name  # why: reason" per line,
// sorted, with no line counts, so that editing a long function does not touch
// the baseline. A function is named "path/file.go:Func" or
// "path/file.go:Recv.Method" (the * of a pointer receiver is stripped), path
// relative to mangosim/; a too-long file is named "path/file.go". The test fails
// on a duplicate baseline line, on a baseline line without a reason, on an
// offender that is not in the baseline, and on a baseline line that is no
// longer an offender: delete it; the baseline only shrinks. A reviewer judges
// the reason (B2 functions are the expected case).
//
// To regenerate the baseline from the current tree (only to record a
// deliberate change; the reason is written in the same PR):
//
//	go test ./internal/codecheck -run TestSize -update

import (
	"go/ast"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"go.escoza.com/mangosim/internal/exporttree"
)

const sizeBaselineFile = "size_baseline.txt"

// maxFuncLines is the R16 limit: a function fits on two screens; over 150
// needs a `# why:` line in size_baseline.txt.
const maxFuncLines = 150

// maxFileLines is the R17 limit: files under about 1,500 lines.
const maxFileLines = 1500

// sizeFindings returns the sorted size findings of every non-test .go file in
// the loadTree walk of root that is not generated.
func sizeFindings(t testing.TB, root string) []finding {
	t.Helper()
	tr := loadTree(t, root)
	var all []finding
	for _, dir := range tr.dirs() {
		p := tr[dir]
		for _, f := range p.Files {
			if isGenerated(f) {
				continue
			}
			all = append(all, sizeFile(p.Fset, p.FileName(f), f)...)
		}
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].Key < all[j].Key })
	return all
}

// sizeFile returns the size findings of one parsed file: the file itself when
// it has more than maxFileLines lines, and every function or method whose body
// spans more than maxFuncLines lines.
func sizeFile(fset *token.FileSet, rel string, f *ast.File) []finding {
	var out []finding
	if n := fset.File(f.Pos()).LineCount(); n > maxFileLines {
		out = append(out, finding{Key: rel, Line: n})
	}
	for _, d := range f.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok || fd.Body == nil {
			continue
		}
		n := fset.Position(fd.End()).Line - fset.Position(fd.Pos()).Line + 1
		if n <= maxFuncLines {
			continue
		}
		name := fd.Name.Name
		if r := recvName(fd); r != "" {
			name = r + "." + name
		}
		out = append(out, finding{Key: rel + ":" + name, Line: n})
	}
	return out
}

// checkSize compares the findings with the reasoned baseline and returns one
// message per problem, in a fixed order: a duplicate baseline line, a baseline
// line without a reason, then a new offender, then a stale baseline line.
func checkSize(found []finding, base []reasonLine) []string {
	var msgs []string
	inBase := map[string]bool{}
	for _, b := range base {
		if inBase[b.Key] {
			msgs = append(msgs, "duplicate line "+itoa(b.Line)+" in "+sizeBaselineFile+": "+b.Key)
		}
		inBase[b.Key] = true
		if b.Why == "" || b.Why == "TODO" {
			msgs = append(msgs, "line "+itoa(b.Line)+" of "+sizeBaselineFile+" needs a reason: \""+
				b.Key+"  # why: <why the long function or file is deliberate (R16, R17)>\"")
		}
	}
	inFound := map[string]bool{}
	for _, f := range found {
		inFound[f.Key] = true
		if !inBase[f.Key] {
			msgs = append(msgs, "over the size limit (split it; R16, R17): "+f.Key+" ("+itoa(f.Line)+" lines). "+
				"Fix: split it, or add the line \""+f.Key+"  # why: <reason>\" to "+sizeBaselineFile)
		}
	}
	for _, b := range base {
		if !inFound[b.Key] {
			msgs = append(msgs, "baseline entry is no longer over the size limit; delete line "+itoa(b.Line)+" from "+sizeBaselineFile+": "+b.Key)
		}
	}
	return msgs
}

// sizeBaseline renders the full text of size_baseline.txt for the current
// findings: the two header lines, then one line per finding in found's order,
// keeping the existing reason for a key already in the baseline and writing
// TODO for a new one. A baseline entry that is no longer an offender is not
// written. Pure: TestSize only writes what it returns.
func sizeBaseline(found []finding, base []reasonLine) string {
	why := map[string]string{}
	for _, b := range base {
		why[b.Key] = b.Why
	}
	var sb strings.Builder
	sb.WriteString("# Function and file size debt (Code of Code R16, R17); see size_test.go.\n")
	sb.WriteString("# One \"path/file.go:Name  # why: reason\" per line (a too-long file is \"path/file.go\"). Only shrinks; a reviewer judges the reason.\n")
	for _, f := range found {
		w := why[f.Key]
		if w == "" {
			w = "TODO"
		}
		sb.WriteString(f.Key + "  # why: " + w + "\n")
	}
	return sb.String()
}

// TestSize checks mangosim/ against the baseline.
func TestSize(t *testing.T) {
	found := sizeFindings(t, filepath.Join("..", ".."))
	base := readReasoned(t, sizeBaselineFile)
	if *update {
		if err := os.WriteFile(sizeBaselineFile, []byte(sizeBaseline(found, base)), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("wrote %d entries to %s", len(found), sizeBaselineFile)
		return
	}
	base = shippedRows(t, exporttree.Exported(t), filepath.Join("..", ".."), base, func(b reasonLine) string { return keyPath(b.Key) })
	for _, m := range checkSize(found, base) {
		t.Error(m)
	}
}

// TestSizeBaselineWriter checks sizeBaseline, the pure writer behind
// -update: a kept entry keeps its exact reason, a new entry gets TODO, a
// baseline entry no longer found is not written, the output order follows
// found, and the two header lines are exact.
func TestSizeBaselineWriter(t *testing.T) {
	const header = "" +
		"# Function and file size debt (Code of Code R16, R17); see size_test.go.\n" +
		"# One \"path/file.go:Name  # why: reason\" per line (a too-long file is \"path/file.go\"). Only shrinks; a reviewer judges the reason.\n"
	tests := []struct {
		name string
		have []finding
		base []reasonLine
		want string
	}{
		{name: "kept entry keeps its exact reason",
			have: []finding{{Key: "f.go:big", Line: 151}},
			base: []reasonLine{{Key: "f.go:big", Why: "pre-existing, shrink only (R16)", Line: 1}},
			want: header + "f.go:big  # why: pre-existing, shrink only (R16)\n"},
		{name: "new entry gets TODO",
			have: []finding{{Key: "f.go:big", Line: 151}},
			want: header + "f.go:big  # why: TODO\n"},
		{name: "baseline entry no longer found is not written",
			have: []finding{{Key: "f.go:big", Line: 151}},
			base: []reasonLine{
				{Key: "f.go:big", Why: "pre-existing (R16)", Line: 1},
				{Key: "f.go:old", Why: "gone", Line: 2},
			},
			want: header + "f.go:big  # why: pre-existing (R16)\n"},
		{name: "output order follows found",
			have: []finding{{Key: "z.go:zap", Line: 200}, {Key: "a.go:ant", Line: 300}},
			base: []reasonLine{
				{Key: "a.go:ant", Why: "second", Line: 1},
				{Key: "z.go:zap", Why: "first", Line: 2},
			},
			want: header + "z.go:zap  # why: first\na.go:ant  # why: second\n"},
		{name: "empty findings write exactly the two header lines",
			want: header},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := sizeBaseline(tt.have, tt.base); got != tt.want {
				t.Errorf("sizeBaseline =\n%q\nwant\n%q", got, tt.want)
			}
		})
	}
}

// funcSrc returns a file whose single function big spans n lines, from the
// `func` line to the closing `}` line, both included.
func funcSrc(n int) string {
	return "package p\n\nfunc big() {\n" + strings.Repeat("\t_ = 0\n", n-2) + "}\n"
}

// bigSigSrc returns a file whose single function big has a two-line doc
// comment above it and a four-line signature, and spans n lines from the
// `func` line to the closing `}` line, both included. The doc comment is not
// part of the count, and the signature spans four lines, so counting from the
// body's `{` would give n-3.
func bigSigSrc(n int) string {
	body := n - 5 // "func big(", two parameters, ") {", "}"
	return "package p\n\n" +
		"// big is a fixture.\n// Its doc comment is not part of the count.\n" +
		"func big(\n\ta int,\n\tb int,\n) {\n" + strings.Repeat("\t_ = 0\n", body) + "}\n"
}

// methodSrc returns a file whose single pointer-receiver method T.M spans n
// lines, counted the same way.
func methodSrc(n int) string {
	return "package p\n\ntype T struct{}\n\nfunc (t *T) M() {\n" + strings.Repeat("\t_ = 0\n", n-2) + "}\n"
}

// fileSrc returns a file of exactly n lines: a package clause, comment
// padding, and a two-line function last.
func fileSrc(n int) string {
	pad := n - 5 // package, blank, blank, "func f() {", "}"
	if pad < 0 {
		pad = 0
	}
	return "package p\n\n" + strings.Repeat("// pad\n", pad) + "\nfunc f() {\n}\n"
}

// fileTailSrc returns a file of exactly n lines whose last two lines are
// comments after the last declaration: the limit measures the file's own line
// count, not the end of the last declaration.
func fileTailSrc(n int) string {
	pad := n - 6 // package, blank, "func f() {", "}", two trailing comments
	if pad < 0 {
		pad = 0
	}
	return "package p\n\n" + strings.Repeat("// pad\n", pad) + "func f() {\n}\n// tail\n// comments\n"
}

// TestSizeFixtures checks the boundaries of both limits, the two count shapes
// (a multi-line signature with a doc comment, a file ending in comments) and
// the baseline failure modes of checkSize on generated sources in a temp
// directory.
func TestSizeFixtures(t *testing.T) {
	tests := []struct {
		name string
		src  string
		base []reasonLine
		want []string // message prefixes, in order; nil means no message
	}{
		{name: "func of exactly 150 lines passes", src: funcSrc(150)},
		{name: "func of 151 lines is an offender", src: funcSrc(151),
			want: []string{"over the size limit (split it; R16, R17): f.go:big (151 lines)"}},
		{name: "pointer-receiver method of 151 lines is named T.M", src: methodSrc(151),
			want: []string{"over the size limit (split it; R16, R17): f.go:T.M (151 lines)"}},
		{name: "func of 151 lines, multi-line signature and doc comment, is an offender", src: bigSigSrc(151),
			want: []string{"over the size limit (split it; R16, R17): f.go:big (151 lines)"}},
		{name: "func of exactly 150 lines, multi-line signature and doc comment, passes", src: bigSigSrc(150)},
		{name: "func of 149 lines, multi-line signature and doc comment, passes", src: bigSigSrc(149)},
		{name: "file of exactly 1500 lines passes", src: fileSrc(maxFileLines)},
		{name: "file of 1501 lines is an offender", src: fileSrc(maxFileLines + 1),
			want: []string{"over the size limit (split it; R16, R17): f.go (1501 lines)"}},
		{name: "file of 1499 lines ending in comments passes", src: fileTailSrc(maxFileLines - 1)},
		{name: "file of exactly 1500 lines ending in comments passes", src: fileTailSrc(maxFileLines)},
		{name: "file of 1501 lines ending in comments is an offender", src: fileTailSrc(maxFileLines + 1),
			want: []string{"over the size limit (split it; R16, R17): f.go (1501 lines)"}},
		{name: "stale baseline line fails", src: "package p\n\nfunc ok() {}\n",
			base: []reasonLine{{Key: "f.go:big", Why: "pre-existing (R16)", Line: 1}},
			want: []string{"baseline entry is no longer over the size limit; delete line 1"}},
		{name: "new offender not in the baseline fails", src: funcSrc(151),
			base: []reasonLine{{Key: "f.go:old", Why: "gone", Line: 3}},
			want: []string{
				"over the size limit (split it; R16, R17): f.go:big (151 lines)",
				"baseline entry is no longer over the size limit; delete line 3",
			}},
		{name: "new offender with a baseline reason passes", src: funcSrc(151),
			base: []reasonLine{{Key: "f.go:big", Why: "pre-existing, shrink only (R16)", Line: 1}}},
		{name: "baseline line without a reason fails", src: funcSrc(151),
			base: []reasonLine{{Key: "f.go:big", Line: 1}},
			want: []string{"line 1 of " + sizeBaselineFile + " needs a reason"}},
		{name: "baseline line with TODO as the reason fails", src: funcSrc(151),
			base: []reasonLine{{Key: "f.go:big", Why: "TODO", Line: 1}},
			want: []string{"line 1 of " + sizeBaselineFile + " needs a reason"}},
		{name: "two identical baseline lines give one duplicate message", src: funcSrc(151),
			base: []reasonLine{
				{Key: "f.go:big", Why: "pre-existing (R16)", Line: 1},
				{Key: "f.go:big", Why: "pre-existing (R16)", Line: 2},
			},
			want: []string{"duplicate line 2 in " + sizeBaselineFile + ": f.go:big"}},
		{name: "same key twice with different reasons is still a duplicate", src: funcSrc(151),
			base: []reasonLine{
				{Key: "f.go:big", Why: "one", Line: 1},
				{Key: "f.go:big", Why: "two", Line: 2},
			},
			want: []string{"duplicate line 2 in " + sizeBaselineFile + ": f.go:big"}},
		{name: "duplicate line with a TODO reason reports the duplicate first, then the missing reason", src: funcSrc(151),
			base: []reasonLine{{Key: "f.go:big", Why: "pre-existing (R16)", Line: 1}, {Key: "f.go:big", Why: "TODO", Line: 2}},
			want: []string{"duplicate line 2 in " + sizeBaselineFile + ": f.go:big", "line 2 of " + sizeBaselineFile + " needs a reason"}},
		{name: "three identical baseline lines give two duplicate messages, for lines 2 and 3", src: funcSrc(151),
			base: []reasonLine{{Key: "f.go:big", Why: "pre-existing (R16)", Line: 1}, {Key: "f.go:big", Why: "pre-existing (R16)", Line: 2}, {Key: "f.go:big", Why: "pre-existing (R16)", Line: 3}},
			want: []string{"duplicate line 2 in " + sizeBaselineFile + ": f.go:big", "duplicate line 3 in " + sizeBaselineFile + ": f.go:big"}},
		{name: "two stale baseline lines both fail", src: "package p\n\nfunc ok() {}\n",
			base: []reasonLine{
				{Key: "f.go:big", Why: "pre-existing (R16)", Line: 1},
				{Key: "f.go:old", Why: "pre-existing (R16)", Line: 2},
			},
			want: []string{
				"baseline entry is no longer over the size limit; delete line 1",
				"baseline entry is no longer over the size limit; delete line 2",
			}},
		{name: "stale baseline line first, live line second", src: funcSrc(151),
			base: []reasonLine{
				{Key: "f.go:stale", Why: "gone", Line: 1},
				{Key: "f.go:big", Why: "pre-existing (R16)", Line: 2},
			},
			want: []string{"baseline entry is no longer over the size limit; delete line 1 from " + sizeBaselineFile + ": f.go:stale"}},
		{name: "live baseline line first, stale line second", src: funcSrc(151),
			base: []reasonLine{
				{Key: "f.go:big", Why: "pre-existing (R16)", Line: 1},
				{Key: "f.go:stale", Why: "gone", Line: 2},
			},
			want: []string{"baseline entry is no longer over the size limit; delete line 2 from " + sizeBaselineFile + ": f.go:stale"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "f.go"), []byte(tt.src), 0o644); err != nil {
				t.Fatal(err)
			}
			msgs := checkSize(sizeFindings(t, dir), tt.base)
			if len(msgs) != len(tt.want) {
				t.Fatalf("messages = %q, want %d", msgs, len(tt.want))
			}
			for i, w := range tt.want {
				if !strings.HasPrefix(msgs[i], w) {
					t.Errorf("msgs[%d] = %q, want prefix %q", i, msgs[i], w)
				}
			}
		})
	}
}
