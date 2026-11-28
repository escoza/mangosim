package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"go.escoza.com/mangosim/sim"
)

const (
	// stableSection and exitCodesHeading locate the exit-code table of
	// docs/compatibility.md.
	stableSection    = "## Stable commands and settings in 0.x"
	exitCodesHeading = "### Exit codes"
	exitCodesHeader  = "| Command | Exit codes | Meaning |"
)

var (
	// helpFlagRE is a flag line of a Go flag set's -h text: the name, an
	// optional type word, and the usage after a tab when it is on the same
	// line (a one-letter bool flag).
	helpFlagRE = regexp.MustCompile(`^  -([^\s=]+)(?: (\S+))?(?:\t(.*))?$`)
	// cliHeadingRE is a command heading of docs/cli.md.
	cliHeadingRE = regexp.MustCompile(`^## mangosim (\S+)( \(experimental\))?$`)
	// exitRowRE is a row of the exit-code table: command, codes.
	exitRowRE = regexp.MustCompile("^\\| `mangosim ([a-z]+)` \\| ([^|]*) \\|")
)

// helpFlag is one flag of a -h text.
type helpFlag struct {
	name  string // without the dash
	typ   string // the value type word -h prints; "" for a bool
	usage string // the first line of the usage text
}

// parseHelpFlags returns the flags of a -h text in order. A line that starts
// like a flag line but is not one, a flag with no usage line or an empty
// usage, and a flag listed twice are errors, so a malformed golden cannot
// pass by losing a flag.
func parseHelpFlags(text string) ([]helpFlag, error) {
	lines := strings.Split(text, "\n")
	var out []helpFlag
	seen := map[string]bool{}
	for i := 0; i < len(lines); i++ {
		l := lines[i]
		if !strings.HasPrefix(l, "  -") {
			continue
		}
		m := helpFlagRE.FindStringSubmatch(l)
		if m == nil || strings.HasSuffix(l, " ") {
			return nil, fmt.Errorf("line %d is not a flag line: %q", i+1, l)
		}
		f := helpFlag{name: m[1], typ: m[2], usage: m[3]}
		if !strings.Contains(l, "\t") {
			if i+1 >= len(lines) || !strings.HasPrefix(lines[i+1], "    \t") {
				return nil, fmt.Errorf("flag -%s (line %d) has no usage line", f.name, i+1)
			}
			i++
			f.usage = strings.TrimPrefix(lines[i], "    \t")
		}
		if strings.TrimSpace(f.usage) == "" || strings.Contains(f.usage, "\r") {
			return nil, fmt.Errorf("flag -%s has an empty or malformed usage %q", f.name, f.usage)
		}
		if seen[f.name] {
			return nil, fmt.Errorf("flag -%s listed twice", f.name)
		}
		seen[f.name] = true
		out = append(out, f)
	}
	return out, nil
}

// stableCLIProblems ties the command table, stableFlags, the -h goldens
// (command -> text; a missing key is a missing golden) and docs/cli.md: the
// stable commands are exactly stableFlags' keys; every flag of a stable
// command is a stableFlags entry with its type or is marked experimental,
// never both; every entry is in the golden; and a cli.md command heading
// says "(experimental)" exactly when the command is not stable.
func stableCLIProblems(cmds []command, flags map[string]map[string]string, goldens map[string]string, cliPage string) []string {
	var probs []string
	known := map[string]bool{}
	for _, c := range cmds {
		known[c.name] = true
		if _, ok := flags[c.name]; ok != c.stable {
			probs = append(probs, fmt.Sprintf("command %s: stable=%v, but stableFlags has an entry: %v", c.name, c.stable, ok))
		}
	}
	for _, name := range slices.Sorted(func(yield func(string) bool) {
		for k := range flags {
			if !yield(k) {
				return
			}
		}
	}) {
		if !known[name] {
			probs = append(probs, "stableFlags names "+name+", which is not a command")
		}
	}
	for _, c := range cmds {
		if !c.stable {
			continue
		}
		golden, ok := goldens[c.name]
		if !ok {
			probs = append(probs, "stable command "+c.name+" has no -h golden")
			continue
		}
		got, err := parseHelpFlags(golden)
		if err != nil {
			probs = append(probs, "golden help/"+c.name+": "+err.Error())
			continue
		}
		seen := map[string]bool{}
		for _, f := range got {
			seen[f.name] = true
			want, listed := flags[c.name][f.name]
			marked := strings.HasPrefix(f.usage, experimentalFlag)
			switch {
			case listed && marked:
				probs = append(probs, fmt.Sprintf("mangosim %s -%s: a stable flag whose usage starts %q", c.name, f.name, experimentalFlag))
			case listed && f.typ != want:
				probs = append(probs, fmt.Sprintf("mangosim %s -%s: type %q, stableFlags promises %q", c.name, f.name, f.typ, want))
			case !listed && !marked:
				probs = append(probs, fmt.Sprintf("mangosim %s -%s: neither in stableFlags nor marked %q", c.name, f.name, experimentalFlag))
			}
		}
		for _, name := range slices.Sorted(func(yield func(string) bool) {
			for k := range flags[c.name] {
				if !yield(k) {
					return
				}
			}
		}) {
			if !seen[name] {
				probs = append(probs, fmt.Sprintf("mangosim %s -%s: in stableFlags, but not in mangosim %s -h", c.name, name, c.name))
			}
		}
	}
	headings := map[string]bool{} // command -> heading says experimental
	for _, l := range strings.Split(cliPage, "\n") {
		if !strings.HasPrefix(l, "## mangosim") {
			continue
		}
		m := cliHeadingRE.FindStringSubmatch(l)
		if m == nil {
			probs = append(probs, fmt.Sprintf("docs/cli.md heading %q is not `## mangosim <command>` with an optional ` (experimental)`", l))
			continue
		}
		if _, dup := headings[m[1]]; dup {
			probs = append(probs, fmt.Sprintf("docs/cli.md has two headings for mangosim %s", m[1]))
			continue
		}
		headings[m[1]] = m[2] != ""
	}
	for _, c := range cmds {
		exp, ok := headings[c.name]
		switch {
		case !ok:
			probs = append(probs, "docs/cli.md has no heading for mangosim "+c.name)
		case exp == c.stable:
			probs = append(probs, fmt.Sprintf("docs/cli.md heading of mangosim %s: (experimental) is %v, the command is stable=%v", c.name, exp, c.stable))
		}
	}
	return probs
}

// readHelpGoldens reads testdata/golden/help/<command> for every command
// that has one.
func readHelpGoldens(t *testing.T) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, c := range commands {
		b, err := os.ReadFile(filepath.Join(testWd, goldenDir, "help", c.name))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		out[c.name] = string(b)
	}
	return out
}

// TestStableCLI: the stable commands, their flags and the docs headings
// agree with stableFlags.
func TestStableCLI(t *testing.T) {
	page, err := os.ReadFile(filepath.Join(moduleRoot(), "docs", "cli.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range stableCLIProblems(commands, stableFlags, readHelpGoldens(t), string(page)) {
		t.Error(p)
	}
}

// TestStableCLIFixtures: one row per class TestStableCLI must catch.
func TestStableCLIFixtures(t *testing.T) {
	golden := "exit 2\n--- stdout\n--- stderr\nusage: mangosim a\n  -j int\n    \tparallel runs\n  -v\tverbose\n  -x string\n    \texperimental: x\n"
	base := func() ([]command, map[string]map[string]string, map[string]string, string) {
		return []command{{name: "a", stable: true}, {name: "b"}},
			map[string]map[string]string{"a": {"j": "int", "v": ""}},
			map[string]string{"a": golden, "b": "  -q\tnot checked\n"},
			"## mangosim a\n\n## mangosim b (experimental)\n"
	}
	rows := []struct {
		name string
		edit func(cmds *[]command, flags map[string]map[string]string, goldens map[string]string, page *string)
		want string // a substring of a problem; "" = none
	}{
		{"clean", func(*[]command, map[string]map[string]string, map[string]string, *string) {}, ""},
		{"new unmarked flag", func(_ *[]command, _ map[string]map[string]string, g map[string]string, _ *string) {
			g["a"] += "  -new\n    \tnew\n"
		}, "mangosim a -new: neither in stableFlags nor marked"},
		{"stable flag marked", func(_ *[]command, _ map[string]map[string]string, g map[string]string, _ *string) {
			g["a"] = strings.Replace(g["a"], "parallel runs", "experimental: parallel runs", 1)
		}, "mangosim a -j: a stable flag whose usage starts"},
		{"stable flag removed", func(_ *[]command, _ map[string]map[string]string, g map[string]string, _ *string) {
			g["a"] = strings.Replace(g["a"], "  -j int\n    \tparallel runs\n", "", 1)
		}, "mangosim a -j: in stableFlags, but not in mangosim a -h"},
		{"stable flag renamed", func(_ *[]command, _ map[string]map[string]string, g map[string]string, _ *string) {
			g["a"] = strings.Replace(g["a"], "  -j int", "  -jobs int", 1)
		}, "mangosim a -j: in stableFlags, but not"},
		{"type changed", func(_ *[]command, _ map[string]map[string]string, g map[string]string, _ *string) {
			g["a"] = strings.Replace(g["a"], "  -j int", "  -j string", 1)
		}, `mangosim a -j: type "string", stableFlags promises "int"`},
		{"bool became a value", func(_ *[]command, _ map[string]map[string]string, g map[string]string, _ *string) {
			g["a"] = strings.Replace(g["a"], "  -v\tverbose", "  -v value\n    \tverbose", 1)
		}, `mangosim a -v: type "value", stableFlags promises ""`},
		{"command flipped to experimental", func(c *[]command, _ map[string]map[string]string, _ map[string]string, _ *string) {
			(*c)[0].stable = false
		}, "command a: stable=false, but stableFlags has an entry: true"},
		{"command flipped to stable", func(c *[]command, _ map[string]map[string]string, _ map[string]string, _ *string) {
			(*c)[1].stable = true
		}, "command b: stable=true, but stableFlags has an entry: false"},
		{"command removed", func(c *[]command, _ map[string]map[string]string, _ map[string]string, _ *string) {
			*c = (*c)[1:]
		}, "stableFlags names a, which is not a command"},
		{"golden missing", func(_ *[]command, _ map[string]map[string]string, g map[string]string, _ *string) {
			delete(g, "a")
		}, "stable command a has no -h golden"},
		{"heading lacks experimental", func(_ *[]command, _ map[string]map[string]string, _ map[string]string, p *string) {
			*p = strings.Replace(*p, "## mangosim b (experimental)", "## mangosim b", 1)
		}, "heading of mangosim b: (experimental) is false"},
		{"stable heading marked", func(_ *[]command, _ map[string]map[string]string, _ map[string]string, p *string) {
			*p = strings.Replace(*p, "## mangosim a\n", "## mangosim a (experimental)\n", 1)
		}, "heading of mangosim a: (experimental) is true"},
		{"heading missing", func(_ *[]command, _ map[string]map[string]string, _ map[string]string, p *string) {
			*p = strings.Replace(*p, "## mangosim a\n", "", 1)
		}, "no heading for mangosim a"},
		{"heading malformed", func(_ *[]command, _ map[string]map[string]string, _ map[string]string, p *string) {
			*p = strings.Replace(*p, "## mangosim b (experimental)", "## mangosim b (experimental) # x", 1)
		}, `heading "## mangosim b (experimental) # x" is not`},
		{"heading trailing space", func(_ *[]command, _ map[string]map[string]string, _ map[string]string, p *string) {
			*p = strings.Replace(*p, "## mangosim a\n", "## mangosim a \n", 1)
		}, `heading "## mangosim a " is not`},
		{"heading comment", func(_ *[]command, _ map[string]map[string]string, _ map[string]string, p *string) {
			*p = strings.Replace(*p, "## mangosim a\n", "## mangosim a # x\n", 1)
		}, `heading "## mangosim a # x" is not`},
		{"heading crlf", func(_ *[]command, _ map[string]map[string]string, _ map[string]string, p *string) {
			*p = strings.Replace(*p, "## mangosim a\n", "## mangosim a\r\n", 1)
		}, `heading "## mangosim a\r" is not`},
		{"heading two words", func(_ *[]command, _ map[string]map[string]string, _ map[string]string, p *string) {
			*p = strings.Replace(*p, "## mangosim a\n", "## mangosim a b\n", 1)
		}, `heading "## mangosim a b" is not`},
		{"heading prefix", func(_ *[]command, _ map[string]map[string]string, _ map[string]string, p *string) {
			*p = strings.Replace(*p, "## mangosim a\n", "## mangosim aa\n", 1)
		}, "no heading for mangosim a"},
		{"headings reordered", func(_ *[]command, _ map[string]map[string]string, _ map[string]string, p *string) {
			*p = "## mangosim b (experimental)\n\n## mangosim a\n"
		}, ""},
		{"heading twice, same marker", func(_ *[]command, _ map[string]map[string]string, _ map[string]string, p *string) {
			*p += "\n## mangosim a\n"
		}, "two headings for mangosim a"},
		{"heading twice, other marker", func(_ *[]command, _ map[string]map[string]string, _ map[string]string, p *string) {
			*p += "\n## mangosim a (experimental)\n"
		}, "two headings for mangosim a"},
		{"experimental heading twice, other marker", func(_ *[]command, _ map[string]map[string]string, _ map[string]string, p *string) {
			*p += "\n## mangosim b\n"
		}, "two headings for mangosim b"},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			cmds, flags, goldens, page := base()
			r.edit(&cmds, flags, goldens, &page)
			probs := stableCLIProblems(cmds, flags, goldens, page)
			if r.want == "" {
				if len(probs) != 0 {
					t.Fatalf("want no problem, got %q", probs)
				}
				return
			}
			if !strings.Contains(strings.Join(probs, "\n"), r.want) {
				t.Fatalf("want a problem with %q, got %q", r.want, probs)
			}
		})
	}
}

// TestParseHelpFlags: the parser's shapes, well formed and malformed.
func TestParseHelpFlags(t *testing.T) {
	rows := []struct {
		name, text string
		want       string // the flags as "name:type:usage;" ...
		err        string // a substring of the error; "" = none
	}{
		{"go's two forms", "usage\n  -j int\n    \tparallel\n  -v\tverbose\n", "j:int:parallel;v::verbose;", ""},
		{"backquoted type", "  -from FILE\n    \tresume FILE\n", "from:FILE:resume FILE;", ""},
		{"continuation line", "  -j int\n    \tparallel\n    \t  -x is not a flag\n", "j:int:parallel;", ""},
		{"no flags", "exit 2\n--- stderr\nusage: mangosim exec\n", "", ""},
		{"empty text", "", "", ""},
		{"crlf", "  -j int\r\n    \tparallel\r\n", "", "is not a flag line"},
		{"crlf on a one-line flag", "  -v\tverbose\r\n", "", "empty or malformed usage"},
		{"crlf on a usage line", "  -j int\n    \tparallel\r\n", "", "empty or malformed usage"},
		{"trailing space", "  -j int \n    \tparallel\n", "", "is not a flag line"},
		{"trailing space on a one-line flag", "  -v\tverbose \n", "", "is not a flag line"},
		{"trailing comment", "  -j int # c\n    \tparallel\n", "", "is not a flag line"},
		{"two type words", "  -j int extra\n    \tparallel\n", "", "is not a flag line"},
		{"name with value", "  -fastpath=false\n    \tx\n", "", "is not a flag line"},
		{"no usage line", "  -j int\n", "", "has no usage line"},
		{"last line", "  -j int", "", "has no usage line"},
		{"empty line instead of usage", "  -j int\n\n", "", "has no usage line"},
		{"empty usage", "  -j int\n    \t\n", "", "empty or malformed usage"},
		{"blank usage", "  -v\t \n", "", "is not a flag line"},
		{"listed twice", "  -v\tverbose\n  -v\tverbose\n", "", "listed twice"},
		{"listed twice, last", "  -a\tx\n  -v\tverbose\n  -v\tverbose\n", "", "-v listed twice"},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			fs, err := parseHelpFlags(r.text)
			if r.err != "" {
				if err == nil || !strings.Contains(err.Error(), r.err) {
					t.Fatalf("err %v, want one with %q", err, r.err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var b strings.Builder
			for _, f := range fs {
				fmt.Fprintf(&b, "%s:%s:%s;", f.name, f.typ, f.usage)
			}
			if b.String() != r.want {
				t.Fatalf("got %q, want %q", b.String(), r.want)
			}
		})
	}
}

// hasBar reports whether l holds a bar outside a code span (a run of
// backquotes up to the next run of the same length; an unclosed run is
// literal). GFM reads such a line as a table row, with or without bars at
// its ends.
func hasBar(l string) bool {
	for i := 0; i < len(l); {
		switch l[i] {
		case '`':
			n := backquoteRun(l, i)
			closed := -1
			for j := i + n; j < len(l) && closed < 0; {
				if l[j] != '`' {
					j++
					continue
				}
				m := backquoteRun(l, j)
				if m == n {
					closed = j + m
				}
				j += m
			}
			if closed >= 0 {
				i = closed
			} else {
				i += n
			}
		case '|':
			return true
		default:
			i++
		}
	}
	return false
}

// backquoteRun is the length of the run of backquotes of l that starts at i.
func backquoteRun(l string, i int) int {
	n := 0
	for i+n < len(l) && l[i+n] == '`' {
		n++
	}
	return n
}

// endsTable reports whether l ends a table that precedes it: only a blank
// line does, one that is empty or holds only spaces and tabs (CommonMark 2.1;
// a trailing CR is the line ending of a CRLF page). A line of a no-break
// space, form feed or vertical tab is not blank, so it stays a row. GFM also
// ends a table at the start of another block, but whether a line starts one
// has many cases (`#1` and "```x```" do not, GFM keeps them as one-cell
// rows), so any other line stays in the block and must be a row (rowShape):
// a heading, quote or fence glued to a table is an error, never a silent end.
func endsTable(l string) bool {
	return strings.Trim(l, " \t\r") == ""
}

// rowShape is an error for a table line GFM would not read the way the page
// writes it: one that starts with whitespace, has no bar at its start (GFM
// still renders it as a row, so a second code set for a command could hide
// there), or has text after its last bar (GFM renders that text as a cell).
func rowShape(l string) error {
	switch {
	case l != strings.TrimLeft(l, " \t"):
		return fmt.Errorf("table row %q starts with whitespace", l)
	case !strings.HasPrefix(l, "|"):
		return fmt.Errorf("table row %q does not start with a bar", l)
	case !strings.HasSuffix(strings.TrimRight(l, " \t\r"), "|"):
		return fmt.Errorf("table row %q has text after its last bar", l)
	}
	return nil
}

// findTable reads the one table of a subsection body. The table is the block
// of lines from the first line that holds a bar outside a code span to the
// first blank line or the end of the body (endsTable). Every line of the
// block must be a row (rowShape); the first is the header row, equal to
// header, and the second the separator row with as many columns. The other lines of the body
// are returned as rest, and none of them holds a bar outside a code span: a
// line that does either starts a second table, which is an error, or is part
// of the block. The data rows are returned as lines.
func findTable(body []string, header string) (rows, rest []string, err error) {
	blocks := 0
	for i := 0; i < len(body); {
		if !hasBar(body[i]) {
			rest = append(rest, body[i])
			i++
			continue
		}
		if blocks++; blocks > 1 {
			return nil, nil, fmt.Errorf("a second table at %q", body[i])
		}
		j := i + 1
		for j < len(body) && !endsTable(body[j]) {
			j++
		}
		for _, l := range body[i:j] {
			if err := rowShape(l); err != nil {
				return nil, nil, err
			}
		}
		if h := strings.TrimRight(body[i], " \t\r"); h != header {
			return nil, nil, fmt.Errorf("table header %q, want %q", h, header)
		}
		if j-i < 2 || !tableSepRE.MatchString(body[i+1]) || strings.Count(body[i+1], "|") != strings.Count(header, "|") {
			return nil, nil, fmt.Errorf("table header %q is not followed by a separator row of %d columns", header, strings.Count(header, "|")-1)
		}
		rows = body[i+2 : j]
		i = j
	}
	if blocks == 0 {
		return nil, nil, fmt.Errorf("no table with header %q", header)
	}
	return rows, rest, nil
}

// tableSepRE is the separator row of a table.
var tableSepRE = regexp.MustCompile(`^\|(---+\|)+\s*$`)

// tableCells splits a row line into its cells. Each cell is one space, the
// text with no space at either end, one space; so a cell that "looks" the
// same but has two spaces or none cannot differ from what a reader sees.
func tableCells(l string) ([]string, error) {
	parts := strings.Split(strings.TrimRight(l, " \t\r"), "|")
	var out []string
	for _, c := range parts[1 : len(parts)-1] {
		if len(c) < 3 || c[0] != ' ' || c[len(c)-1] != ' ' || strings.TrimSpace(c) != c[1:len(c)-1] {
			return nil, fmt.Errorf("table row %q: cell %q is not one space, text, one space", l, c)
		}
		out = append(out, c[1:len(c)-1])
	}
	return out, nil
}

// stableSubsection returns the lines of the subsection heading of the section
// stableSection; the subsection must be there exactly once.
func stableSubsection(page, heading string) ([]string, error) {
	sec, err := mdSection(page, stableSection)
	if err != nil {
		return nil, err
	}
	var body []string
	n, in := 0, false
	for _, l := range strings.Split(sec, "\n") {
		if strings.HasPrefix(l, "### ") {
			in = l == heading
			if in {
				n++
			}
			continue
		}
		if in {
			body = append(body, l)
		}
	}
	if n != 1 {
		return nil, fmt.Errorf("%d subsections %q in %q, want 1", n, heading, stableSection)
	}
	return body, nil
}

// parseExitCodes reads the exit-code table: the subsection exitCodesHeading
// of the section stableSection. The subsection holds one table (findTable);
// every row of it other than the header and the separator must be a
// `mangosim <command>` row with codes "a, b, ...".
func parseExitCodes(page string) (map[string][]int, error) {
	body, err := stableSubsection(page, exitCodesHeading)
	if err != nil {
		return nil, err
	}
	rows, _, err := findTable(body, exitCodesHeader)
	if err != nil {
		return nil, err
	}
	out := map[string][]int{}
	for _, l := range rows {
		m := exitRowRE.FindStringSubmatch(l)
		if m == nil {
			return nil, fmt.Errorf("exit-code row %q is not | `mangosim <command>` | codes | ... |", l)
		}
		if _, dup := out[m[1]]; dup {
			return nil, fmt.Errorf("mangosim %s: two exit-code rows", m[1])
		}
		var codes []int
		for _, w := range strings.Split(m[2], ", ") {
			c, err := strconv.Atoi(w)
			if err != nil || c < 0 || strconv.Itoa(c) != w {
				return nil, fmt.Errorf("mangosim %s: exit codes %q are not \"a, b, ...\"", m[1], m[2])
			}
			codes = append(codes, c)
		}
		out[m[1]] = codes
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s has no exit-code row", exitCodesHeading)
	}
	return out, nil
}

// exitCodeProblems compares the docs table with stableExitCodes and with
// the stable commands, and mangosim replay's codes with sim.ReplayStatus.
func exitCodeProblems(doc, table map[string][]int, stable []string, replay []int) []string {
	var probs []string
	for _, name := range stable {
		if _, ok := table[name]; !ok {
			probs = append(probs, "stable command "+name+" has no stableExitCodes row")
		}
	}
	for name, codes := range table {
		if !slices.Contains(stable, name) {
			probs = append(probs, "stableExitCodes names "+name+", which is not a stable command")
		}
		if !slices.IsSorted(codes) || len(slices.Compact(slices.Clone(codes))) != len(codes) {
			probs = append(probs, fmt.Sprintf("stableExitCodes %s: %v is not sorted and unique", name, codes))
		}
		if d, ok := doc[name]; !ok || !slices.Equal(d, codes) {
			probs = append(probs, fmt.Sprintf("mangosim %s: docs/compatibility.md exit codes %v, stableExitCodes %v", name, d, codes))
		}
	}
	for name := range doc {
		if _, ok := table[name]; !ok {
			probs = append(probs, "docs/compatibility.md has exit codes for mangosim "+name+", which stableExitCodes lacks")
		}
	}
	if !slices.Equal(replay, table["replay"]) {
		probs = append(probs, fmt.Sprintf("mangosim replay: sim.ReplayStatus exit codes %v, stableExitCodes %v", replay, table["replay"]))
	}
	return probs
}

// replayExitCodes is the sorted set of sim.ReplayStatus exit codes.
func replayExitCodes() []int {
	var out []int
	for _, st := range []sim.ReplayStatus{sim.ReplayClean, sim.ReplayViolates, sim.ReplayInconclusive, sim.ReplayRefused, sim.ReplayDiffers} {
		out = append(out, st.ExitCode())
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// TestStableExitCodes: the exit-code table of the stable commands equals
// the one in docs/compatibility.md, and replay's equals sim.ReplayStatus's.
func TestStableExitCodes(t *testing.T) {
	b, err := os.ReadFile(filepath.Join(moduleRoot(), "docs", "compatibility.md"))
	if err != nil {
		t.Fatal(err)
	}
	doc, err := parseExitCodes(string(b))
	if err != nil {
		t.Fatal(err)
	}
	var stable []string
	for _, c := range commands {
		if c.stable {
			stable = append(stable, c.name)
		}
	}
	for _, p := range exitCodeProblems(doc, stableExitCodes, stable, replayExitCodes()) {
		t.Error(p)
	}
}

// TestStableExitCodesFixtures: one row per class TestStableExitCodes must
// catch, and the malformed shapes of the table parser.
func TestStableExitCodesFixtures(t *testing.T) {
	page := stableSection + "\n\n### Commands\n\n| `mangosim a` | 9 | x |\n\n" + exitCodesHeading + "\n\n| Command | Exit codes | Meaning |\n|---|---|---|\n| `mangosim a` | 0, 2 | x |\n| `mangosim replay` | 0, 1 | y |\n\n### Settings\n\n| `mangosim a` | 7 | z |\n"
	table := func() map[string][]int { return map[string][]int{"a": {0, 2}, "replay": {0, 1}} }
	stable := []string{"a", "replay"}
	rows := []struct {
		name    string
		page    string
		edit    func(map[string][]int)
		replay  []int
		want    string // a substring of a problem or of the parse error; "" = none
		wantErr bool
	}{
		{"clean", page, nil, []int{0, 1}, "", false},
		{"docs code changed", strings.Replace(page, "| 0, 2 |", "| 0, 3 |", 1), nil, []int{0, 1}, "mangosim a: docs/compatibility.md exit codes [0 3], stableExitCodes [0 2]", false},
		{"table code changed", page, func(m map[string][]int) { m["a"] = []int{0, 1, 2} }, []int{0, 1}, "stableExitCodes [0 1 2]", false},
		{"docs row missing", strings.Replace(page, "| `mangosim a` | 0, 2 | x |\n", "", 1), nil, []int{0, 1}, "mangosim a: docs/compatibility.md exit codes []", false},
		{"docs extra row", strings.Replace(page, "| `mangosim a` | 0, 2 | x |\n", "| `mangosim a` | 0, 2 | x |\n| `mangosim b` | 0 | x |\n", 1), nil, []int{0, 1}, "exit codes for mangosim b, which stableExitCodes lacks", false},
		{"table row for experimental", page, func(m map[string][]int) { m["b"] = []int{0} }, []int{0, 1}, "stableExitCodes names b, which is not a stable command", false},
		{"table row missing", page, func(m map[string][]int) { delete(m, "a") }, []int{0, 1}, "stable command a has no stableExitCodes row", false},
		{"unsorted", strings.Replace(page, "| 0, 2 |", "| 2, 0 |", 1), func(m map[string][]int) { m["a"] = []int{2, 0} }, []int{0, 1}, "is not sorted and unique", false},
		{"replay status added", page, nil, []int{0, 1, 4}, "mangosim replay: sim.ReplayStatus exit codes [0 1 4]", false},
		{"no section", strings.Replace(page, stableSection, "## Stable", 1), nil, nil, "0 sections", true},
		{"no subsection", strings.Replace(page, exitCodesHeading, "### Exit", 1), nil, nil, `0 subsections "### Exit codes"`, true},
		{"subsection twice", page + exitCodesHeading + "\n", nil, nil, `2 subsections`, true},
		{"no rows", strings.Replace(strings.Replace(page, "| `mangosim a` | 0, 2 | x |\n", "", 1), "| `mangosim replay` | 0, 1 | y |\n", "", 1), nil, nil, "no exit-code row", true},
		{"crlf", strings.Replace(page, "| 0, 2 | x |\n", "| 0, 2 | x |\r\n", 1), nil, []int{0, 1}, "", false},
		{"codes trailing space", strings.Replace(page, "| 0, 2 |", "| 0, 2  |", 1), nil, nil, `exit codes "0, 2 " are not`, true},
		{"codes no space", strings.Replace(page, "| 0, 2 |", "| 0,2 |", 1), nil, nil, `exit codes "0,2" are not`, true},
		{"codes comment", strings.Replace(page, "| 0, 2 |", "| 0, 2 # x |", 1), nil, nil, `are not`, true},
		{"codes empty", strings.Replace(page, "| 0, 2 |", "|  |", 1), nil, nil, `are not`, true},
		{"codes leading zero", strings.Replace(page, "| 0, 2 |", "| 0, 02 |", 1), nil, nil, `are not`, true},
		{"two words", strings.Replace(page, "| `mangosim a` | 0, 2", "| `mangosim a b` | 0, 2", 1), nil, nil, "is not | `mangosim <command>`", true},
		{"command prefix", strings.Replace(page, "| `mangosim a` | 0, 2", "| `mangosim aa` | 0, 2", 1), nil, []int{0, 1}, "exit codes for mangosim aa, which stableExitCodes lacks", false},
		{"codes duplicate", strings.Replace(page, "| 0, 2 |", "| 0, 2, 2 |", 1), func(m map[string][]int) { m["a"] = []int{0, 2, 2} }, []int{0, 1}, "is not sorted and unique", false},
		{"codes negative", strings.Replace(page, "| 0, 2 |", "| 0, -1 |", 1), nil, nil, `exit codes "0, -1" are not`, true},
		{"row twice", strings.Replace(page, "| `mangosim a` | 0, 2 | x |\n", "| `mangosim a` | 0, 2 | x |\n| `mangosim a` | 0, 2 | x |\n", 1), nil, nil, "two exit-code rows", true},
		{"row twice other codes", strings.Replace(page, "| `mangosim a` | 0, 2 | x |\n", "| `mangosim a` | 0, 2 | x |\n| `mangosim a` | 0, 3 | x |\n", 1), nil, nil, "two exit-code rows", true},
		{"row twice leading space", strings.Replace(page, "| `mangosim a` | 0, 2 | x |\n", "| `mangosim a` | 0, 2 | x |\n | `mangosim a` | 0, 3 | x |\n", 1), nil, nil, "starts with whitespace", true},
		{"row leading tab", strings.Replace(page, "| `mangosim a` | 0, 2 | x |\n", "\t| `mangosim a` | 0, 2 | x |\n", 1), nil, nil, "starts with whitespace", true},
		{"row trailing comment", strings.Replace(page, "| 0, 2 | x |\n", "| 0, 2 | x | # c\n", 1), nil, nil, "text after its last bar", true},
		{"row trailing text no bar", strings.Replace(page, "| 0, 2 | x |\n", "| 0, 2 | x # c\n", 1), nil, nil, "text after its last bar", true},
		{"row trailing space", strings.Replace(page, "| 0, 2 | x |\n", "| 0, 2 | x | \n", 1), nil, []int{0, 1}, "", false},
		{"rows reordered", strings.Replace(page, "| `mangosim a` | 0, 2 | x |\n| `mangosim replay` | 0, 1 | y |\n", "| `mangosim replay` | 0, 1 | y |\n| `mangosim a` | 0, 2 | x |\n", 1), nil, []int{0, 1}, "", false},
		{"crlf every line", strings.ReplaceAll(page, "\n", "\r\n"), nil, nil, "sections", true},
		{"heading crlf", strings.Replace(page, exitCodesHeading+"\n", exitCodesHeading+"\r\n", 1), nil, nil, `0 subsections "### Exit codes"`, true},
		{"heading trailing space", strings.Replace(page, exitCodesHeading+"\n", exitCodesHeading+" \n", 1), nil, nil, `0 subsections "### Exit codes"`, true},
		{"empty line inside table", strings.Replace(page, "|---|---|---|\n", "|---|---|---|\n\n", 1), nil, nil, "a second table", true},
		{"row no leading bar", strings.Replace(page, "| `mangosim a` | 0, 2 | x |\n", "| `mangosim a` | 0, 2 | x |\n`mangosim a` | 0, 3 | x |\n", 1), nil, nil, "does not start with a bar", true},
		{"row no bar at either end", strings.Replace(page, "| `mangosim a` | 0, 2 | x |\n", "| `mangosim a` | 0, 2 | x |\n`mangosim a` | 0, 3 | x\n", 1), nil, nil, "does not start with a bar", true},
		{"second table no outer bars", strings.Replace(page, "\n### Settings", "\nCommand | Exit codes | Meaning\n---|---|---\n`mangosim a` | 0, 3 | x\n\n### Settings", 1), nil, nil, "a second table", true},
		{"second table with bars", strings.Replace(page, "\n### Settings", "\n| Command | Exit codes | Meaning |\n|---|---|---|\n| `mangosim a` | 0, 3 | x |\n\n### Settings", 1), nil, nil, "a second table", true},
		{"prose glued to table", strings.Replace(page, "| `mangosim replay` | 0, 1 | y |\n", "| `mangosim replay` | 0, 1 | y |\nExit 3 for mangosim a.\n", 1), nil, nil, "does not start with a bar", true},
		{"prose with bar glued to table", strings.Replace(page, "| `mangosim replay` | 0, 1 | y |\n", "| `mangosim replay` | 0, 1 | y |\nnote | `mangosim a` | 0, 3\n", 1), nil, nil, "does not start with a bar", true},
		{"prose with bar after blank", strings.Replace(page, "\n### Settings", "\nnote | `mangosim a` | 0, 3\n\n### Settings", 1), nil, nil, "a second table", true},
		{"prose with bar in code span", strings.Replace(page, "\n### Settings", "\nUse `a | b` here.\n\n### Settings", 1), nil, []int{0, 1}, "", false},
		{"prose with bar in unclosed code span", strings.Replace(page, "\n### Settings", "\nUse `a | b here.\n\n### Settings", 1), nil, nil, "a second table", true},
		{"prose with bar in code span of other length", strings.Replace(page, "\n### Settings", "\nUse ``a ` | b`` here.\n\n### Settings", 1), nil, []int{0, 1}, "", false},
		{"prose before table", strings.Replace(page, exitCodesHeading+"\n\n", exitCodesHeading+"\n\nThe codes of each command.\n\n", 1), nil, []int{0, 1}, "", false},
		{"table ended by the next subsection", strings.Replace(page, "| `mangosim replay` | 0, 1 | y |\n\n### Settings", "| `mangosim replay` | 0, 1 | y |\n### Settings", 1), nil, []int{0, 1}, "", false},
		{"table ended by a line of spaces", strings.Replace(page, "| `mangosim replay` | 0, 1 | y |\n\n### Settings", "| `mangosim replay` | 0, 1 | y |\n   \n### Settings", 1), nil, []int{0, 1}, "", false},
		{"table ended by a line of tabs", strings.Replace(page, "| `mangosim replay` | 0, 1 | y |\n\n### Settings", "| `mangosim replay` | 0, 1 | y |\n\t \t\nNote.\n\n### Settings", 1), nil, []int{0, 1}, "", false},
		{"quote glued to the table", strings.Replace(page, "| `mangosim replay` | 0, 1 | y |\n\n### Settings", "| `mangosim replay` | 0, 1 | y |\n> note\n\n### Settings", 1), nil, nil, "does not start with a bar", true},
		{"sub-heading glued to the table", strings.Replace(page, "| `mangosim replay` | 0, 1 | y |\n", "| `mangosim replay` | 0, 1 | y |\n#### Note\n", 1), nil, nil, "does not start with a bar", true},
		{"backquote fence glued to the table", strings.Replace(page, "| `mangosim replay` | 0, 1 | y |\n", "| `mangosim replay` | 0, 1 | y |\n```\nplain\n```\n", 1), nil, nil, "does not start with a bar", true},
		{"tilde fence glued to the table", strings.Replace(page, "| `mangosim replay` | 0, 1 | y |\n", "| `mangosim replay` | 0, 1 | y |\n~~~\nplain\n~~~\n", 1), nil, nil, "does not start with a bar", true},
		{"fence after a blank line", strings.Replace(page, "| `mangosim replay` | 0, 1 | y |\n", "| `mangosim replay` | 0, 1 | y |\n\n```\nplain\n```\n", 1), nil, []int{0, 1}, "", false},
		{"quote with a bar glued to the table", strings.Replace(page, "| `mangosim replay` | 0, 1 | y |\n", "| `mangosim replay` | 0, 1 | y |\n> a | b\n", 1), nil, nil, "does not start with a bar", true},
		{"heading with a bar glued to the table", strings.Replace(page, "| `mangosim replay` | 0, 1 | y |\n", "| `mangosim replay` | 0, 1 | y |\n#### a | b\n", 1), nil, nil, "does not start with a bar", true},
		{"quoted second table glued to the table", strings.Replace(page, "| `mangosim replay` | 0, 1 | y |\n", "| `mangosim replay` | 0, 1 | y |\n> | Command | Exit codes | Meaning |\n> |---|---|---|\n> | `mangosim a` | 0, 3 | x |\n", 1), nil, nil, "does not start with a bar", true},
		{"quoted second table after a blank line", strings.Replace(page, "\n### Settings", "\n> | Command | Exit codes | Meaning |\n> |---|---|---|\n> | `mangosim a` | 0, 3 | x |\n\n### Settings", 1), nil, nil, "a second table", true},
		{"lone bar line after blank", strings.Replace(page, "\n### Settings", "\n| lone | row |\n\n### Settings", 1), nil, nil, "a second table", true},
		{"bar in span with longer run", strings.Replace(page, "\n### Settings", "\nUse `a``|` here.\n\n### Settings", 1), nil, []int{0, 1}, "", false},
		{"header is the last line", stableSection + "\n\n" + exitCodesHeading + "\n\n| Command | Exit codes | Meaning |", nil, nil, "not followed by a separator row", true},
		{"header changed", strings.Replace(page, "| Command | Exit codes | Meaning |", "| Command | Codes | Meaning |", 1), nil, nil, "table header", true},
		{"header no outer bars", strings.Replace(page, "| Command | Exit codes | Meaning |", "Command | Exit codes | Meaning", 1), nil, nil, "does not start with a bar", true},
		{"separator two columns", strings.Replace(page, "|---|---|---|", "|---|---|", 1), nil, nil, "separator row", true},
		{"separator missing", strings.Replace(page, "|---|---|---|\n", "", 1), nil, nil, "separator row", true},
		{"no table at all", strings.Replace(strings.Replace(strings.Replace(strings.Replace(strings.Replace(page, "| Command | Exit codes | Meaning |\n|---|---|---|\n", "", 1), "| `mangosim a` | 0, 2 | x |\n", "", 1), "| `mangosim replay` | 0, 1 | y |\n", "", 1), "\n### Settings", "\n### Settings", 1), exitCodesHeading, exitCodesHeading+"\n\nNone.", 1), nil, nil, "no table with header", true},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			doc, err := parseExitCodes(r.page)
			if r.wantErr {
				if err == nil || !strings.Contains(err.Error(), r.want) {
					t.Fatalf("parse error %v, want one with %q", err, r.want)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			tb := table()
			if r.edit != nil {
				r.edit(tb)
			}
			probs := exitCodeProblems(doc, tb, stable, r.replay)
			if r.want == "" {
				if len(probs) != 0 {
					t.Fatalf("want no problem, got %q", probs)
				}
				return
			}
			if !strings.Contains(strings.Join(probs, "\n"), r.want) {
				t.Fatalf("want a problem with %q, got %q", r.want, probs)
			}
		})
	}
}
