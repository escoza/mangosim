//go:build !wasip1

package examples_test

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// The crash kit's docs, relative to gosim2/. TestKitDocs ties them to the
// package and to each other (crash kit K8).
const (
	kitRecipe  = "cmd/mangosim/initdata/agents_crash.md" // the recipe: the AGENTS.md section `mangosim init crash` embeds and writes
	kitChapter = "docs/guide/11-crash-kit.md"            // guide chapter 11, which includes the recipe between the markers below
	kitCompat  = "docs/compatibility.md"                 // the stability table, whose crashtest row lists every exported name
	kitPkgDir  = "mangosim/crashtest"                    // the package whose exported names, rule ids and Run functions the docs must name
)

// The markers around the recipe in chapter 11, each alone on its line.
const (
	recipeBegin = "<!-- crash kit recipe: begin (cmd/mangosim/initdata/agents_crash.md) -->"
	recipeEnd   = "<!-- crash kit recipe: end -->"
)

// notRunPrefix starts the one kind of line the chapter adds inside the
// recipe: a guide page needs a doccheck not-run comment directly above each
// untagged shell block, and the recipe, which a user's AGENTS.md holds, has
// none.
const notRunPrefix = "<!-- doccheck: not run: "

// compatRowPrefix starts the crashtest row of compatibility.md's package
// table.
const compatRowPrefix = "| `mangosim/crashtest` |"

// kitIncluded returns the text chapter holds between the recipe markers, with
// every doccheck not-run line removed. It fails unless each marker is on
// exactly one line and the end comes after the begin.
func kitIncluded(chapter string) (string, error) {
	lines := strings.SplitAfter(chapter, "\n")
	begin, end := -1, -1
	for i, l := range lines {
		switch strings.TrimSuffix(l, "\n") {
		case recipeBegin:
			if begin >= 0 {
				return "", fmt.Errorf("%s: recipe begin marker on lines %d and %d", kitChapter, begin+1, i+1)
			}
			begin = i
		case recipeEnd:
			if end >= 0 {
				return "", fmt.Errorf("%s: recipe end marker on lines %d and %d", kitChapter, end+1, i+1)
			}
			end = i
		}
	}
	switch {
	case begin < 0:
		return "", fmt.Errorf("%s: no line %q", kitChapter, recipeBegin)
	case end < 0:
		return "", fmt.Errorf("%s: no line %q", kitChapter, recipeEnd)
	case end < begin:
		return "", fmt.Errorf("%s: recipe end marker (line %d) before its begin marker (line %d)", kitChapter, end+1, begin+1)
	}
	var b strings.Builder
	for _, l := range lines[begin+1 : end] {
		if !strings.HasPrefix(l, notRunPrefix) {
			b.WriteString(l)
		}
	}
	return b.String(), nil
}

// kitAPI is what TestKitDocs reads out of package crashtest's non-test files.
type kitAPI struct {
	names []string // every exported name: funcs, types and consts, and Type.Method and Type.Field of exported types, sorted
	rules []string // the rule ids: the string values of the exported consts named Rule*, sorted
	runs  []string // the shape entry points: the exported funcs named Run*, sorted
}

// readKitAPI parses the non-test .go files of dir (every build tag, so both
// platform files count) and returns the package's exported surface. It fails
// on a parse error and when it finds no exported name, no rule id or no Run
// function, so a scan that read nothing cannot pass.
func readKitAPI(dir string) (kitAPI, error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return kitAPI{}, err
	}
	seen := map[string]bool{}
	var api kitAPI
	add := func(list *[]string, s string) {
		if !seen[s] {
			seen[s] = true
			*list = append(*list, s)
		}
	}
	for _, e := range ents {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), filepath.Join(dir, name), nil, parser.SkipObjectResolution)
		if err != nil {
			return kitAPI{}, err
		}
		for _, d := range f.Decls {
			switch d := d.(type) {
			case *ast.FuncDecl:
				if !d.Name.IsExported() {
					continue
				}
				if d.Recv == nil {
					add(&api.names, d.Name.Name)
					if strings.HasPrefix(d.Name.Name, "Run") {
						add(&api.runs, "crashtest."+d.Name.Name)
					}
					continue
				}
				if recv := recvName(d.Recv); ast.IsExported(recv) {
					add(&api.names, recv+"."+d.Name.Name)
				}
			case *ast.GenDecl:
				for _, s := range d.Specs {
					switch s := s.(type) {
					case *ast.TypeSpec:
						if !s.Name.IsExported() {
							continue
						}
						add(&api.names, s.Name.Name)
						st, ok := s.Type.(*ast.StructType)
						if !ok {
							continue
						}
						for _, fl := range st.Fields.List {
							for _, n := range fl.Names {
								if n.IsExported() {
									add(&api.names, s.Name.Name+"."+n.Name)
								}
							}
						}
					case *ast.ValueSpec:
						for i, n := range s.Names {
							if !n.IsExported() {
								continue
							}
							add(&api.names, n.Name)
							if d.Tok != token.CONST || !strings.HasPrefix(n.Name, "Rule") || i >= len(s.Values) {
								continue
							}
							lit, ok := s.Values[i].(*ast.BasicLit)
							if !ok || lit.Kind != token.STRING {
								return kitAPI{}, fmt.Errorf("%s: rule constant %s is not a string literal", name, n.Name)
							}
							v, err := strconv.Unquote(lit.Value)
							if err != nil {
								return kitAPI{}, fmt.Errorf("%s: rule constant %s: %w", name, n.Name, err)
							}
							add(&api.rules, v)
						}
					}
				}
			}
		}
	}
	switch {
	case len(api.names) == 0:
		return kitAPI{}, fmt.Errorf("%s: no exported name", dir)
	case len(api.rules) == 0:
		return kitAPI{}, fmt.Errorf("%s: no rule id (const Rule* = \"...\")", dir)
	case len(api.runs) == 0:
		return kitAPI{}, fmt.Errorf("%s: no Run function", dir)
	}
	slices.Sort(api.names)
	slices.Sort(api.rules)
	slices.Sort(api.runs)
	return api, nil
}

// recvName returns the type name of a method receiver, without a pointer
// or type parameters.
func recvName(fl *ast.FieldList) string {
	t := fl.List[0].Type
	if s, ok := t.(*ast.StarExpr); ok {
		t = s.X
	}
	switch x := t.(type) {
	case *ast.Ident:
		return x.Name
	case *ast.IndexExpr:
		if id, ok := x.X.(*ast.Ident); ok {
			return id.Name
		}
	case *ast.IndexListExpr:
		if id, ok := x.X.(*ast.Ident); ok {
			return id.Name
		}
	}
	return ""
}

// compatExperimental returns the Experimental cell of compatibility.md's
// crashtest row: the third cell. It fails unless exactly one row starts with
// compatRowPrefix and the row has three cells.
func compatExperimental(compat string) (string, error) {
	var row string
	n := 0
	for _, l := range strings.Split(compat, "\n") {
		if strings.HasPrefix(l, compatRowPrefix) {
			row = l
			n++
		}
	}
	if n != 1 {
		return "", fmt.Errorf("%s: %d rows start with %q, want 1", kitCompat, n, compatRowPrefix)
	}
	cells := strings.Split(strings.TrimSuffix(strings.TrimPrefix(row, "|"), "|"), " | ")
	if len(cells) != 3 {
		return "", fmt.Errorf("%s: the crashtest row has %d cells, want 3 (package, stable, experimental)", kitCompat, len(cells))
	}
	return cells[2], nil
}

// checkKitDocs reads the kit's docs and package under root and returns every
// problem, joined: chapter 11 does not hold the recipe byte for byte between
// its markers; the chapter or the recipe leaves out a rule id or a Run
// function; compatibility.md's crashtest row does not list an exported name
// in its Experimental cell; or the chapter or the recipe names a project from
// the README's bug list. The real test and every fixture go through here.
func checkKitDocs(root string) error {
	read := func(rel string) (string, error) {
		b, err := os.ReadFile(filepath.Join(root, rel))
		return string(b), err
	}
	readme, err := read("README.md")
	if err != nil {
		return err
	}
	projects, err := readmeProjects(readme)
	if err != nil {
		return err
	}
	api, err := readKitAPI(filepath.Join(root, kitPkgDir))
	if err != nil {
		return err
	}
	docs := map[string]string{}
	for _, rel := range []string{kitRecipe, kitChapter, kitCompat} {
		if docs[rel], err = read(rel); err != nil {
			return err
		}
	}
	var errs []error
	if inc, err := kitIncluded(docs[kitChapter]); err != nil {
		errs = append(errs, err)
	} else if inc != docs[kitRecipe] {
		errs = append(errs, fmt.Errorf("%s: the text between the recipe markers differs from %s; copy the recipe in again, with a doccheck not-run line above its shell block:\n%s",
			kitChapter, kitRecipe, firstDiff(docs[kitRecipe], inc)))
	}
	for _, rel := range []string{kitRecipe, kitChapter} {
		spans := codeSpans(docs[rel])
		for _, want := range slices.Concat(api.rules, api.runs) {
			if !spans[want] {
				errs = append(errs, fmt.Errorf("%s: does not name `%s`", rel, want))
			}
		}
		for _, h := range nameHits(projects, docs[rel]) {
			errs = append(errs, fmt.Errorf("%s:%d: names %s, a project from the README's bug list", rel, h.line, h.name))
		}
	}
	if cell, err := compatExperimental(docs[kitCompat]); err != nil {
		errs = append(errs, err)
	} else {
		spans := codeSpans(cell)
		for _, name := range api.names {
			if !spans[name] {
				errs = append(errs, fmt.Errorf("%s: the crashtest row's Experimental cell does not list `%s`", kitCompat, name))
			}
		}
	}
	return errors.Join(errs...)
}

// codeSpans returns the set of inline code spans of a Markdown text: the
// exact text between each pair of backticks, paired in order as Markdown
// pairs them, after every fenced block (a line starting with three backticks
// up to the next such line) is dropped. A doc names a rule id or a Go name
// only when one span is exactly that name: a longer name that starts or ends
// with it, an unquoted mention and a mention inside a code block do not
// count.
func codeSpans(text string) map[string]bool {
	var prose strings.Builder
	fenced := false
	for _, l := range strings.SplitAfter(text, "\n") {
		if strings.HasPrefix(l, "```") {
			fenced = !fenced
			continue
		}
		if !fenced {
			prose.WriteString(l)
		}
	}
	parts := strings.Split(prose.String(), "`")
	spans := map[string]bool{}
	for i := 1; i < len(parts)-1; i += 2 {
		spans[parts[i]] = true
	}
	return spans
}

// firstDiff names the first line where got leaves want, for the failure text.
func firstDiff(want, got string) string {
	w, g := strings.Split(want, "\n"), strings.Split(got, "\n")
	for i := 0; i < len(w) || i < len(g); i++ {
		var wl, gl string
		if i < len(w) {
			wl = w[i]
		}
		if i < len(g) {
			gl = g[i]
		}
		if wl != gl || i >= len(w) || i >= len(g) {
			return fmt.Sprintf("line %d of the recipe: want %q, the chapter has %q", i+1, wl, gl)
		}
	}
	return "no line differs"
}

// TestKitDocs fails when guide chapter 11 drifts from the recipe `mangosim
// init crash` writes, when the chapter or the recipe leaves out a rule id or
// a shape's Run function, when compatibility.md leaves out an exported name
// of crashtest, or when the chapter or the recipe names a project from the
// README's bug list (the recipe's directory is also under
// TestKitNamesNoStore).
func TestKitDocs(t *testing.T) {
	if err := checkKitDocs(".."); err != nil {
		t.Fatal(err)
	}
}

// kitDocsFixture is a small kit for checkKitDocs: a package with a rule id,
// a Run function, a struct with an exported and an unexported field, a
// method, unexported names that must not be required, and a second file
// behind a build tag; a recipe with one shell block; a chapter that includes
// it; and a compatibility row that lists exactly the exported names.
type kitDocsFixture struct {
	recipe  string // agents_crash.md
	chapter string // 11-crash-kit.md
	compat  string // compatibility.md
	src     string // crashtest/a.go
	srcTag  string // crashtest/b_wasip1.go, behind //go:build wasip1
}

const (
	fixRecipe   = "## Recipe\n\nCall `crashtest.RunKV`; a failure starts with `rule-a`.\n\n```sh\ngo test ./...\n```\n\nNever weaken a check.\n"
	fixNotRun   = notRunPrefix + "runs in your module -->\n"
	fixCompatOK = "| Package | Stable | Experimental |\n|---|---|---|\n| `mangosim/crashtest` | none | `TB`, `RuleA`, `RunKV`, `KVStore`, `KVStore.Put`, `KVStore.Close`, `Platform` |\n"
	fixSrc      = "package crashtest\n\ntype TB interface{ Helper() }\n\nconst RuleA = \"rule-a\"\n\nconst ruleHidden = \"hidden\"\n\nfunc RunKV(t TB) {}\n\nfunc helper() {}\n\ntype KVStore struct {\n\tPut   func() error\n\tclose int\n}\n\nfunc (s *KVStore) Close() {}\n\ntype kv struct{ X int }\n\nfunc (k kv) M() {}\n"
	fixSrcTag   = "//go:build wasip1\n\npackage crashtest\n\nfunc Platform() {}\n"
)

// fixChapter returns a chapter that holds head, then recipe between the
// markers with the not-run line above its shell block, then a tail.
func fixChapter(head, recipe string) string {
	return "<!-- doccheck: start=module -->\n# Chapter\n" + head + recipeBegin + "\n" +
		strings.Replace(recipe, "```sh\n", fixNotRun+"```sh\n", 1) + recipeEnd + "\n\nNext.\n"
}

func cleanKitDocs() kitDocsFixture {
	return kitDocsFixture{recipe: fixRecipe, chapter: fixChapter("", fixRecipe), compat: fixCompatOK, src: fixSrc, srcTag: fixSrcTag}
}

// write lays the fixture out under a temp root with the real README.
func (f kitDocsFixture) write(t *testing.T, readme []byte) string {
	t.Helper()
	root := t.TempDir()
	for rel, body := range map[string]string{
		"README.md":                string(readme),
		kitRecipe:                  f.recipe,
		kitChapter:                 f.chapter,
		kitCompat:                  f.compat,
		kitPkgDir + "/a.go":        f.src,
		kitPkgDir + "/b_wasip1.go": f.srcTag,
		kitPkgDir + "/a_test.go":   "package crashtest\n\nfunc TestOnly() {}\n",
		kitPkgDir + "/notes.md":    "not Go\n",
		kitPkgDir + "/sub/c.go":    "package sub\n\nfunc Nested() {}\n",
	} {
		full := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// TestKitDocsFixture is TestKitDocs's positive control: one row per way the
// docs can drift, each with the error it must give, and the clean fixture
// first. Each row changes one thing of the clean fixture.
func TestKitDocsFixture(t *testing.T) {
	readme, err := os.ReadFile("../README.md")
	if err != nil {
		t.Fatalf("read README: %v", err)
	}
	rows := []struct {
		name string
		edit func(f *kitDocsFixture)
		want []string // substrings of the error, in any order; nil means no error
	}{
		// The clean fixture also holds a test file, a non-Go file and a
		// subpackage, none of which may add a required name.
		{name: "clean", edit: func(*kitDocsFixture) {}},
		// The recipe inclusion: every line counts, first and last included.
		{name: "one byte differs", edit: func(f *kitDocsFixture) {
			f.chapter = strings.Replace(f.chapter, "go test ./...", "go vet ./...", 1)
		}, want: []string{"differs from " + kitRecipe, `want "go test ./...", the chapter has "go vet ./..."`}},
		{name: "first line dropped", edit: func(f *kitDocsFixture) {
			f.chapter = strings.Replace(f.chapter, recipeBegin+"\n## Recipe\n", recipeBegin+"\n", 1)
		}, want: []string{"differs from " + kitRecipe, "line 1 of the recipe"}},
		{name: "last line dropped", edit: func(f *kitDocsFixture) {
			f.chapter = strings.Replace(f.chapter, "Never weaken a check.\n"+recipeEnd, recipeEnd, 1)
		}, want: []string{"differs from " + kitRecipe}},
		{name: "a line added after the recipe", edit: func(f *kitDocsFixture) {
			f.chapter = strings.Replace(f.chapter, recipeEnd, "More.\n"+recipeEnd, 1)
		}, want: []string{"differs from " + kitRecipe}},
		{name: "an HTML comment that is not a not-run line", edit: func(f *kitDocsFixture) {
			f.chapter = strings.Replace(f.chapter, "## Recipe\n", "## Recipe\n<!-- a note -->\n", 1)
		}, want: []string{"differs from " + kitRecipe}},
		{name: "a not-run line in the recipe itself", edit: func(f *kitDocsFixture) {
			f.recipe = strings.Replace(f.recipe, "```sh\n", fixNotRun+"```sh\n", 1)
		}, want: []string{"differs from " + kitRecipe}},
		// The markers fail closed.
		{name: "no begin marker", edit: func(f *kitDocsFixture) {
			f.chapter = strings.Replace(f.chapter, recipeBegin+"\n", "", 1)
		}, want: []string{"no line \"" + recipeBegin}},
		{name: "no end marker", edit: func(f *kitDocsFixture) {
			f.chapter = strings.Replace(f.chapter, recipeEnd+"\n", "", 1)
		}, want: []string{"no line \"" + recipeEnd}},
		{name: "two begin markers", edit: func(f *kitDocsFixture) {
			f.chapter = strings.Replace(f.chapter, recipeBegin+"\n", recipeBegin+"\n"+recipeBegin+"\n", 1)
		}, want: []string{"recipe begin marker on lines"}},
		{name: "two end markers", edit: func(f *kitDocsFixture) {
			f.chapter = strings.Replace(f.chapter, recipeEnd+"\n", recipeEnd+"\n"+recipeEnd+"\n", 1)
		}, want: []string{"recipe end marker on lines"}},
		{name: "end before begin", edit: func(f *kitDocsFixture) {
			f.chapter = recipeEnd + "\n" + strings.Replace(f.chapter, recipeEnd+"\n", "", 1)
		}, want: []string{"before its begin marker"}},
		{name: "a marker with trailing space is not a marker", edit: func(f *kitDocsFixture) {
			f.chapter = strings.Replace(f.chapter, recipeEnd+"\n", recipeEnd+" \n", 1)
		}, want: []string{"no line \"" + recipeEnd}},
		// Rule ids and Run functions, in both files.
		{name: "the recipe leaves out a rule id", edit: func(f *kitDocsFixture) {
			f.recipe = strings.Replace(f.recipe, "`rule-a`", "a rule", 1)
			f.chapter = fixChapter("", f.recipe)
		}, want: []string{kitRecipe + ": does not name `rule-a`", kitChapter + ": does not name `rule-a`"}},
		{name: "the recipe leaves out a Run function", edit: func(f *kitDocsFixture) {
			f.recipe = strings.Replace(f.recipe, "`crashtest.RunKV`", "the workload", 1)
			f.chapter = fixChapter("", f.recipe)
		}, want: []string{kitRecipe + ": does not name `crashtest.RunKV`"}},
		{name: "a second rule id only the package has", edit: func(f *kitDocsFixture) {
			f.src += "\nconst RuleB = \"rule-b\"\n"
			f.compat = strings.Replace(f.compat, "`Platform`", "`Platform`, `RuleB`", 1)
		}, want: []string{kitRecipe + ": does not name `rule-b`", kitChapter + ": does not name `rule-b`"}},
		{name: "a Run function in the tagged file only", edit: func(f *kitDocsFixture) {
			f.srcTag += "\nfunc RunLog(t TB) {}\n"
			f.compat = strings.Replace(f.compat, "`Platform`", "`Platform`, `RunLog`", 1)
		}, want: []string{kitRecipe + ": does not name `crashtest.RunLog`"}},
		{name: "the recipe names a longer Run function only", edit: func(f *kitDocsFixture) {
			f.recipe = strings.Replace(f.recipe, "`crashtest.RunKV`", "`crashtest.RunKVBatch`", 1)
			f.chapter = fixChapter("", f.recipe)
		}, want: []string{kitRecipe + ": does not name `crashtest.RunKV`", kitChapter + ": does not name `crashtest.RunKV`"}},
		{name: "the recipe names a longer rule id only", edit: func(f *kitDocsFixture) {
			f.recipe = strings.Replace(f.recipe, "`rule-a`", "`rule-ab`", 1)
			f.chapter = fixChapter("", f.recipe)
		}, want: []string{kitRecipe + ": does not name `rule-a`", kitChapter + ": does not name `rule-a`"}},
		{name: "the recipe names a longer rule id ending in it only", edit: func(f *kitDocsFixture) {
			f.recipe = strings.Replace(f.recipe, "`rule-a`", "`no-rule-a`", 1)
			f.chapter = fixChapter("", f.recipe)
		}, want: []string{kitRecipe + ": does not name `rule-a`", kitChapter + ": does not name `rule-a`"}},
		{name: "the recipe names a Run function ending in it only", edit: func(f *kitDocsFixture) {
			f.recipe = strings.Replace(f.recipe, "`crashtest.RunKV`", "`mycrashtest.RunKV`", 1)
			f.chapter = fixChapter("", f.recipe)
		}, want: []string{kitRecipe + ": does not name `crashtest.RunKV`", kitChapter + ": does not name `crashtest.RunKV`"}},
		{name: "the recipe names a rule id unquoted only", edit: func(f *kitDocsFixture) {
			f.recipe = strings.Replace(f.recipe, "`rule-a`", "rule-a", 1)
			f.chapter = fixChapter("", f.recipe)
		}, want: []string{kitRecipe + ": does not name `rule-a`", kitChapter + ": does not name `rule-a`"}},
		{name: "the recipe names a rule id inside a code block only", edit: func(f *kitDocsFixture) {
			f.recipe = strings.Replace(strings.Replace(f.recipe, "`rule-a`", "a rule", 1), "go test ./...\n", "go test ./... # `rule-a`\n", 1)
			f.chapter = fixChapter("", f.recipe)
		}, want: []string{kitRecipe + ": does not name `rule-a`", kitChapter + ": does not name `rule-a`"}},
		// Third-party names, outside and inside the recipe.
		{name: "a bug-list project in the chapter outside the recipe", edit: func(f *kitDocsFixture) {
			f.chapter = fixChapter("Like Pebble does.\n", f.recipe)
		}, want: []string{kitChapter + ":3: names pebble"}},
		{name: "a bug-list project in the recipe", edit: func(f *kitDocsFixture) {
			f.recipe = strings.Replace(f.recipe, "Never weaken a check.", "Never weaken a check, as nutsdb users know.", 1)
			f.chapter = fixChapter("", f.recipe)
		}, want: []string{kitRecipe + ":9: names nutsdb", kitChapter + ":13: names nutsdb"}},
		// compatibility.md lists every exported name in the Experimental cell.
		{name: "compat leaves out a field", edit: func(f *kitDocsFixture) {
			f.compat = strings.Replace(f.compat, " `KVStore.Put`,", "", 1)
		}, want: []string{"does not list `KVStore.Put`"}},
		{name: "compat leaves out a method", edit: func(f *kitDocsFixture) {
			f.compat = strings.Replace(f.compat, " `KVStore.Close`,", "", 1)
		}, want: []string{"does not list `KVStore.Close`"}},
		{name: "compat leaves out a type", edit: func(f *kitDocsFixture) {
			f.compat = strings.Replace(f.compat, "`TB`, ", "", 1)
		}, want: []string{"does not list `TB`"}},
		{name: "compat leaves out the tagged file's func", edit: func(f *kitDocsFixture) {
			f.compat = strings.Replace(f.compat, ", `Platform`", "", 1)
		}, want: []string{"does not list `Platform`"}},
		{name: "compat leaves out a rule constant", edit: func(f *kitDocsFixture) {
			f.compat = strings.Replace(f.compat, "`RuleA`, ", "", 1)
		}, want: []string{"does not list `RuleA`"}},
		{name: "compat lists a longer name only", edit: func(f *kitDocsFixture) {
			f.compat = strings.Replace(f.compat, "`KVStore.Put`", "`KVStore.PutAll`", 1)
		}, want: []string{"does not list `KVStore.Put`"}},
		{name: "compat lists a longer name ending in it only", edit: func(f *kitDocsFixture) {
			f.compat = strings.Replace(f.compat, "`TB`", "`MyTB`", 1)
		}, want: []string{"does not list `TB`"}},
		{name: "compat lists a name unquoted only", edit: func(f *kitDocsFixture) {
			f.compat = strings.Replace(f.compat, "`TB`", "TB", 1)
		}, want: []string{"does not list `TB`"}},
		{name: "compat lists a name in the Stable cell only", edit: func(f *kitDocsFixture) {
			f.compat = strings.Replace(strings.Replace(f.compat, "| none |", "| `RunKV` |", 1), "`RunKV`, `KVStore`", "`KVStore`", 1)
		}, want: []string{"does not list `RunKV`"}},
		{name: "compat has no crashtest row", edit: func(f *kitDocsFixture) {
			f.compat = strings.Replace(f.compat, "`mangosim/crashtest`", "`mangosim/crash`", 1)
		}, want: []string{"0 rows start with"}},
		{name: "compat has two crashtest rows", edit: func(f *kitDocsFixture) {
			f.compat += strings.Split(f.compat, "\n")[2] + "\n"
		}, want: []string{"2 rows start with"}},
		// Generic types: their methods are names too, for one type
		// parameter (IndexExpr) and for two (IndexListExpr).
		{name: "compat leaves out a method of a generic type", edit: func(f *kitDocsFixture) {
			f.src += "\ntype Model[K comparable] struct{ Keys []K }\n\nfunc (m *Model[K]) Check() {}\n\ntype Pair[K, V any] struct{}\n\nfunc (p Pair[K, V]) Get() {}\n"
			f.compat = strings.Replace(f.compat, "`Platform`", "`Platform`, `Model`, `Model.Keys`, `Pair`, `Pair.Get`", 1)
		}, want: []string{"does not list `Model.Check`"}},
		{name: "compat leaves out a method of a two-parameter generic type", edit: func(f *kitDocsFixture) {
			f.src += "\ntype Model[K comparable] struct{ Keys []K }\n\nfunc (m *Model[K]) Check() {}\n\ntype Pair[K, V any] struct{}\n\nfunc (p Pair[K, V]) Get() {}\n"
			f.compat = strings.Replace(f.compat, "`Platform`", "`Platform`, `Model`, `Model.Keys`, `Model.Check`, `Pair`", 1)
		}, want: []string{"does not list `Pair.Get`"}},
		// An exported const that is not a Rule* id is a name, not a rule id:
		// an int const must not fail the scan, and a string const must not
		// be required in the recipe and the chapter.
		{name: "exported consts that are not rule ids", edit: func(f *kitDocsFixture) {
			f.src += "\nconst DefaultOps = 200\n\nconst ShapeName = \"kv\"\n"
			f.compat = strings.Replace(f.compat, "`Platform`", "`Platform`, `DefaultOps`, `ShapeName`", 1)
		}},
		{name: "compat crashtest row with four cells", edit: func(f *kitDocsFixture) {
			f.compat = strings.Replace(f.compat, "| none |", "| none | stray |", 1)
		}, want: []string{"the crashtest row has 4 cells, want 3"}},
		// The package scan fails closed.
		{name: "no rule id in the package", edit: func(f *kitDocsFixture) {
			f.src = strings.Replace(f.src, "const RuleA = \"rule-a\"\n", "", 1)
		}, want: []string{"no rule id"}},
		{name: "no Run function in the package", edit: func(f *kitDocsFixture) {
			f.src = strings.Replace(f.src, "func RunKV(t TB) {}\n", "", 1)
		}, want: []string{"no Run function"}},
		{name: "no exported name in the package", edit: func(f *kitDocsFixture) {
			f.src, f.srcTag = "package crashtest\n", "package crashtest\n"
		}, want: []string{"no exported name"}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			f := cleanKitDocs()
			row.edit(&f)
			err := checkKitDocs(f.write(t, readme))
			if row.want == nil {
				if err != nil {
					t.Fatalf("checkKitDocs = %v, want nil", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("checkKitDocs = nil, want an error with %q", row.want)
			}
			for _, w := range row.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("checkKitDocs error lacks %q:\n%v", w, err)
				}
			}
		})
	}
}
