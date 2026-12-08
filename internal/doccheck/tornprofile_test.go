package doccheck

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/internal/exporttree"
)

// Which torn crashes the simulated disk can produce is a value of
// disk.TornProfileMode, and -tornprofile takes it by name. The tests of this
// file keep the places a user reads those names in step with the type:
//
//   - the -tornprofile entry of every mangosim help golden (helpGoldenDir:
//     the -h text TestGoldenCLI records from sim/table.go), the -tornprofile
//     bullets of docs/cli.md, and docs/guide/10-crash-recovery.md, the
//     chapter that describes the rules (TestTornProfileNamesDocumented);
//   - the usage the nats adapter passes to its own -tornprofile flag
//     (TestAdapterTornProfileHelp: adapters/nats is a module of its own, so
//     its flag set cannot be reached from here and its source is read).
//
// A new profile with no name in any of them fails here, so it cannot ship
// unnamed.

const (
	// tornProfileFlag is the flag whose values these tests read.
	tornProfileFlag = "tornprofile"
	// crashChapter is the guide chapter that describes the torn rules.
	crashChapter = "docs/guide/10-crash-recovery.md"
	// cliPage lists every command's flags in short form.
	cliPage = "docs/cli.md"
	// natsScenario is the one adapter that registers a -tornprofile flag of
	// its own, relative to the module root. It is not a package of this
	// module: its flag set cannot be imported, so its source is read.
	natsScenario = "adapters/nats/scenario/scenario.go"
	// goldenUsageLine is how the flag package prints a flag's usage under
	// its line: four spaces, a tab, then the text.
	goldenUsageLine = "    \t"
	// unknownProfile is how disk.TornProfileMode.String names a value that
	// is not one of its constants.
	unknownProfile = "TornProfileMode("
)

// tornProfileFlagRE starts the -tornprofile entry of a help golden: the
// line the flag package prints for a flag, two spaces, the name, then a
// type word, a tab or the end of the line. A longer flag the name is a
// prefix of (-tornprofilex) does not match.
var tornProfileFlagRE = regexp.MustCompile(`(?m)^  -` + tornProfileFlag + `(?:[ \t\r]|$)`)

// tornProfileBulletRE is a -tornprofile bullet of docs/cli.md: a list item
// whose code span names the flag, to the end of its line.
var tornProfileBulletRE = regexp.MustCompile("(?m)^- `-tornprofile[^`]*`:.*$")

// tornProfileNames lists every disk.TornProfileMode by its flag name, in
// declaration order: the values from 0 up to the first gap (String names an
// unknown value TornProfileMode(N)). A list too short to be the type's is
// fatal: nothing was checked.
func tornProfileNames(t *testing.T) []string {
	t.Helper()
	var names []string
	for m := disk.TornProfileMode(0); !strings.HasPrefix(m.String(), unknownProfile); m++ {
		names = append(names, m.String())
	}
	if len(names) < 2 {
		t.Fatalf("disk.TornProfileMode names %q: want every profile, from 0 with no gap", names)
	}
	return names
}

// nameRE matches name as a whole word: glued on either side to a longer
// token is not a naming of it. `ordered` does not match inside `ordered512`,
// and no name matches as the right side of `key=name` (`data=ordered`,
// `profile=ordered512`), which names a mode of ext4 or a recorded value,
// not the flag's.
func nameRE(name string) *regexp.Regexp {
	return regexp.MustCompile(`(^|[^A-Za-z0-9_=-])` + regexp.QuoteMeta(name) + `([^A-Za-z0-9_]|$)`)
}

// missingNames lists, in the order of names, those that text does not name
// as a whole word. The flag's own `-tornprofile=name` spelling names the
// value (it is read as `-tornprofile name`); any other `key=name` does not.
func missingNames(text string, names []string) []string {
	text = strings.ReplaceAll(text, "-"+tornProfileFlag+"=", "-"+tornProfileFlag+" ")
	var miss []string
	for _, n := range names {
		if !nameRE(n).MatchString(text) {
			miss = append(miss, n)
		}
	}
	return miss
}

// tornProfileUsage returns the usage text of the -tornprofile entry of a
// help golden: every usage line under the flag's line, up to the next
// entry. has is false when the golden has no such flag, so a caller can
// tell a command without the flag from one whose usage is empty.
func tornProfileUsage(golden string) (usage string, has bool) {
	loc := tornProfileFlagRE.FindStringIndex(golden)
	if loc == nil {
		return "", false
	}
	for _, l := range strings.Split(golden[loc[0]:], "\n")[1:] {
		if !strings.HasPrefix(l, goldenUsageLine) {
			break
		}
		usage += strings.TrimPrefix(l, goldenUsageLine) + "\n"
	}
	return usage, true
}

// readDoc reads the page at rel, relative to the module root.
func readDoc(t *testing.T, root, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatalf("read %s: %v", rel, err)
	}
	return string(b)
}

// TestTornProfileNamesDocumented: every torn profile (disk.TornProfileMode)
// is named where a user reads what -tornprofile takes: the -tornprofile
// entry of every mangosim help golden that has the flag, the -tornprofile
// bullet of every section of docs/cli.md that has one, and the guide's crash
// chapter. A surface with no -tornprofile text at all is a failure, not a
// pass: nothing was checked there.
func TestTornProfileNamesDocumented(t *testing.T) {
	names := tornProfileNames(t)
	root := moduleRoot(t)

	goldens := readGoldens(t, root)
	found := 0
	for _, cmd := range sortedKeys(goldens) {
		usage, has := tornProfileUsage(goldens[cmd])
		if !has {
			continue
		}
		found++
		if miss := missingNames(usage, names); len(miss) > 0 {
			t.Errorf("help golden %s/%s: -%s does not name %s: %q", helpGoldenDir, cmd, tornProfileFlag, strings.Join(miss, ", "), usage)
		}
	}
	if found == 0 {
		t.Errorf("no help golden under %s has a -%s flag: the help was not checked", helpGoldenDir, tornProfileFlag)
	}

	bullets := tornProfileBulletRE.FindAllString(readDoc(t, root, cliPage), -1)
	if len(bullets) == 0 {
		t.Errorf("%s: no -%s bullet: the page was not checked", cliPage, tornProfileFlag)
	}
	for _, b := range bullets {
		if miss := missingNames(b, names); len(miss) > 0 {
			t.Errorf("%s: a -%s bullet does not name %s: %q", cliPage, tornProfileFlag, strings.Join(miss, ", "), b)
		}
	}

	chapter := readDoc(t, root, crashChapter)
	if miss := missingNames(chapter, names); len(miss) > 0 {
		t.Errorf("%s: does not name %s", crashChapter, strings.Join(miss, ", "))
	}
}

// TestAdapterTornProfileHelp: the nats adapter's own -tornprofile flag names
// every profile in the usage it registers, read from its source. The public
// export does not ship adapters/nats/ (scripts/export-deny.txt), so the test
// is skipped there; in this tree a file that is missing, will not parse or
// registers no such flag is a failure.
func TestAdapterTornProfileHelp(t *testing.T) {
	exporttree.Skip(t, "adapters/nats/ is not shipped: the usage of its own -tornprofile flag cannot be read")
	names := tornProfileNames(t)
	path := filepath.Join(moduleRoot(t), filepath.FromSlash(natsScenario))
	usage, problems, err := textVarUsage(path, tornProfileFlag)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range problems {
		t.Errorf("%s", p)
	}
	if usage == "" {
		t.Fatalf("%s: no fs.TextVar call registers -%s with a string literal usage", natsScenario, tornProfileFlag)
	}
	if miss := missingNames(usage, names); len(miss) > 0 {
		t.Errorf("%s: -%s does not name %s: %q", natsScenario, tornProfileFlag, strings.Join(miss, ", "), usage)
	}
}

// textVarUsage returns the usage (the fourth argument) of the fs.TextVar
// call in the Go file at path that registers the flag name, "" when the
// file has no such call. The usage must be a string literal: one built at
// run time cannot be read here, and is a problem, not a skip. A flag
// registered more than once is a problem too. err is a parse failure.
func textVarUsage(path, name string) (usage string, problems []string, err error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, nil, 0)
	if err != nil {
		return "", nil, err
	}
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || len(call.Args) != 4 {
			return true
		}
		if sel, ok := call.Fun.(*ast.SelectorExpr); !ok || sel.Sel.Name != "TextVar" {
			return true
		}
		nm, _ := call.Args[1].(*ast.BasicLit)
		if nm == nil || nm.Kind != token.STRING {
			return true
		}
		if s, err := strconv.Unquote(nm.Value); err != nil || s != name {
			return true
		}
		if usage != "" {
			problems = append(problems, path+": -"+name+" is registered more than once")
		}
		u, ok := call.Args[3].(*ast.BasicLit)
		if !ok || u.Kind != token.STRING {
			problems = append(problems, path+": the usage of -"+name+" is not a string literal, so it cannot be read: "+fset.Position(call.Pos()).String())
			return true
		}
		s, err := strconv.Unquote(u.Value)
		if err != nil {
			problems = append(problems, path+": the usage of -"+name+" does not unquote: "+err.Error())
			return true
		}
		usage = s
		return true
	})
	return usage, problems, nil
}

// TestTornProfileNameShapes pins what tornProfileUsage reads from a golden
// and what missingNames counts as a name: one row per shape, a failing one
// beside each that passes, so a line or a spelling the readers cannot see
// cannot pass unnoticed.
func TestTornProfileNameShapes(t *testing.T) {
	names := []string{"posix", "ordered", "writeback", "ordered512"}
	head := "exit 2\n--- stderr\nUsage of x:\n  -torn\n    \ttorn writes\n"
	entry := "  -tornprofile value\n    \trule: posix (...),\n    \tordered (...), writeback (...), ordered512 (...)\n"
	usage := "rule: posix (...),\nordered (...), writeback (...), ordered512 (...)\n"
	cases := []struct {
		name   string
		golden string
		want   string
		has    bool
	}{
		{name: "the entry, then the next flag", golden: head + entry + "  -wasm string\n    \tmodule\n", want: usage, has: true},
		{name: "the last entry of the file", golden: head + entry, want: usage, has: true},
		{name: "the first line of the file", golden: entry + "  -v\n", want: usage, has: true},
		{name: "no trailing newline (the usage line still ends with one)", golden: head + "  -tornprofile value\n    \trule: posix", want: "rule: posix\n", has: true},
		{name: "CRLF golden", golden: "  -tornprofile value\r\n    \trule: posix\r\n  -v\r\n", want: "rule: posix\r\n", has: true},
		{name: "a command without the flag", golden: head + "  -v\n    \tverbose\n"},
		{name: "a longer flag the name is a prefix of", golden: "  -tornprofilex value\n    \trule: posix\n"},
		{name: "the flag named in another flag's usage", golden: "  -no-relax-check\n    \twith -tornprofile ordered in place of posix\n"},
		{name: "the flag line with no usage", golden: head + "  -tornprofile value\n  -v\n", has: true},
		{name: "empty golden"},
	}
	for _, c := range cases {
		got, has := tornProfileUsage(c.golden)
		if got != c.want || has != c.has {
			t.Errorf("%s: tornProfileUsage = %q, %v; want %q, %v", c.name, got, has, c.want, c.has)
		}
	}

	texts := []struct {
		name    string
		text    string
		missing string
	}{
		{name: "every name", text: "posix (a), ordered (b), writeback (c), ordered512 (d)"},
		{name: "backticked, at both ends of the text", text: "`ordered512` is `ordered` for posix; writeback too"},
		{name: "only the longer name", text: "ordered512", missing: "posix, ordered, writeback"},
		{name: "glued to the left to a longer token", text: "pre-ordered, unordered512", missing: "posix, ordered, writeback, ordered512"},
		{name: "the right side of key=value", text: "data=ordered, profile=ordered512, fs=posix, mode=writeback", missing: "posix, ordered, writeback, ordered512"},
		{name: "the flag's own -tornprofile=value spelling, one per name", text: "-tornprofile=ordered512; -tornprofile=posix; -tornprofile=ordered; -tornprofile=writeback"},
		{name: "the flag's own spelling for one name, key=value for the rest", text: "-tornprofile=ordered512; profile=posix; fs=ordered; mode=writeback", missing: "posix, ordered, writeback"},
		{name: "the first name missing", text: "ordered, writeback, ordered512", missing: "posix"},
		{name: "one name missing in the middle", text: "posix, ordered, ordered512", missing: "writeback"},
		{name: "the last name missing", text: "posix, ordered, writeback", missing: "ordered512"},
		{name: "empty text", text: "", missing: "posix, ordered, writeback, ordered512"},
	}
	for _, c := range texts {
		if got := strings.Join(missingNames(c.text, names), ", "); got != c.missing {
			t.Errorf("%s: missingNames = %q, want %q", c.name, got, c.missing)
		}
	}
}

// TestTextVarUsage pins what textVarUsage reads and reports: the literal
// usage of the call that registers the named flag, and each shape it
// reports or skips. A reported shape is one row with its problem text.
func TestTextVarUsage(t *testing.T) {
	dir := t.TempDir()
	file := func(name, body string) string {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("package p\n\n"+body+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	cases := []struct {
		name     string
		src      string
		want     string
		problems []string
	}{
		{name: "a string literal usage", src: `var _ = fs.TextVar(&o.P, "tornprofile", o.P, "rule: posix, ordered512")`, want: "rule: posix, ordered512"},
		{name: "the flag name built from two literals (not read, so not counted)", src: `var _ = fs.TextVar(&o.P, "torn" + "profile", o.P, "rule")`},
		{name: "a usage with escaped quotes", src: `var _ = fs.TextVar(&o.P, "tornprofile", o.P, "rule: \"posix\"")`, want: `rule: "posix"`},
		{name: "another flag only", src: `var _ = fs.TextVar(&o.F, "fsyncerr", o.F, "x")`},
		{name: "no TextVar call", src: `var _ = fs.StringVar(&o.F, "tornprofile", "x")`},
		{name: "a usage built at run time", src: `var _ = fs.TextVar(&o.P, "tornprofile", o.P, "rule: "+names)`, problems: []string{"the usage of -tornprofile is not a string literal"}},
		{name: "registered twice", src: `var _ = []any{fs.TextVar(&o.P, "tornprofile", o.P, "a"), fs.TextVar(&o.P, "tornprofile", o.P, "b")}`, want: "b", problems: []string{"is registered more than once"}},
	}
	for _, c := range cases {
		got, problems, err := textVarUsage(file("x.go", c.src), "tornprofile")
		if err != nil {
			t.Errorf("%s: textVarUsage: %v", c.name, err)
			continue
		}
		if got != c.want || len(problems) != len(c.problems) {
			t.Errorf("%s: textVarUsage = %q, %q; want %q, %d problem(s)", c.name, got, problems, c.want, len(c.problems))
			continue
		}
		for i, w := range c.problems {
			if !strings.Contains(problems[i], w) {
				t.Errorf("%s: problem %d is %q, want it to contain %q", c.name, i, problems[i], w)
			}
		}
	}
	if _, _, err := textVarUsage(filepath.Join(dir, "broken.go"), "tornprofile"); err == nil {
		t.Error("a missing file: textVarUsage gave no error")
	}
	if _, _, err := textVarUsage(file("syntax.go", "func {"), "tornprofile"); err == nil {
		t.Error("a file that does not parse: textVarUsage gave no error")
	}
}
