package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The Commands and Settings tables of docs/compatibility.md ("Stable
// commands and settings in 0.x") are read the way the exit-code table is
// (parseExitCodes), and compared with stableFlags, the -h goldens and
// envSettings, so a name the page promises cannot drift from the code.

const (
	commandsHeading = "### Commands"
	commandsHeader  = "| Command | Stable flags | Experimental flags |"
	settingsHeading = "### Settings"
	settingsHeader  = "| Setting | Values |"
)

var (
	// cmdCellRE is the first cell of a Commands row.
	cmdCellRE = regexp.MustCompile("^`mangosim ([a-z]+)`$")
	// flagListRE is a flag cell: backquoted flag names after ", "; "none" is
	// the empty cell and is checked apart.
	flagListRE = regexp.MustCompile("^`-[a-z][a-z-]*`(, `-[a-z][a-z-]*`)*$")
	// commandListRE is the list of a Commands "Experimental:" line, as
	// nameList reads it once its last " and " is made a ", ".
	commandListRE = regexp.MustCompile("^`[a-z]+`(, `[a-z]+`)*$")
	// settingListRE is the first cell of a Settings row.
	settingListRE = regexp.MustCompile("^`MANGOSIM_[A-Z0-9_]+`(, `MANGOSIM_[A-Z0-9_]+`)*$")
	// settingExpRE is the line that lists the experimental settings: the list
	// is the first sentence, any prose may follow its full stop.
	settingExpRE = regexp.MustCompile("^Experimental: (`MANGOSIM_[A-Z0-9_]+`(?:, `MANGOSIM_[A-Z0-9_]+`)*)\\.(?: .*)?$")
	// commandExpRE is the line that lists the experimental commands: the
	// list is the first sentence's, ", " between the names and " and " before
	// the last, and the no-command mode after it; any prose may follow the
	// full stop.
	commandExpRE = regexp.MustCompile("^Experimental: the commands (`[a-z]+`(?:, `[a-z]+`)*(?: and `[a-z]+`)?), and `mangosim` with no command \\([^()]*\\) with its flags\\.(?: .*)?$")
)

// docFlags are the flags a Commands row lists, sorted.
type docFlags struct{ stable, experimental []string }

// nameList splits a cell of backquoted names that re accepts (or "none",
// when none is true) into its sorted names, with the backquotes kept off.
// A name twice in one cell is an error.
func nameList(cell string, re *regexp.Regexp, none bool) ([]string, error) {
	if none && cell == "none" {
		return nil, nil
	}
	if !re.MatchString(cell) {
		return nil, fmt.Errorf("%q is not a list of backquoted names separated by \", \"", cell)
	}
	var out []string
	for _, w := range strings.Split(cell, ", ") {
		n := strings.Trim(w, "`")
		if slices.Contains(out, n) {
			return nil, fmt.Errorf("%q lists %s twice", cell, n)
		}
		out = append(out, n)
	}
	slices.Sort(out)
	return out, nil
}

// parseCommandsTable reads the Commands table: a row per command with its
// stable flags and its experimental flags, each cell "none" or a list of
// backquoted flags; and the subsection's one "Experimental:" line, the
// commands that are not stable (command.stable). A flag in both columns of a
// row, a command in two rows, a name twice on the line, and any shape the
// page does not use are errors.
func parseCommandsTable(page string) (map[string]docFlags, []string, error) {
	body, err := stableSubsection(page, commandsHeading)
	if err != nil {
		return nil, nil, err
	}
	rows, rest, err := findTable(body, commandsHeader)
	if err != nil {
		return nil, nil, err
	}
	out := map[string]docFlags{}
	for _, l := range rows {
		cells, err := tableCells(l)
		if err != nil {
			return nil, nil, err
		}
		if len(cells) != 3 {
			return nil, nil, fmt.Errorf("commands row %q has %d cells, want 3", l, len(cells))
		}
		m := cmdCellRE.FindStringSubmatch(cells[0])
		if m == nil {
			return nil, nil, fmt.Errorf("commands row %q does not start with | `mangosim <command>` |", l)
		}
		if _, dup := out[m[1]]; dup {
			return nil, nil, fmt.Errorf("mangosim %s: two Commands rows", m[1])
		}
		st, err := nameList(cells[1], flagListRE, true)
		if err != nil {
			return nil, nil, fmt.Errorf("mangosim %s stable flags: %w", m[1], err)
		}
		ex, err := nameList(cells[2], flagListRE, true)
		if err != nil {
			return nil, nil, fmt.Errorf("mangosim %s experimental flags: %w", m[1], err)
		}
		for _, f := range st {
			if slices.Contains(ex, f) {
				return nil, nil, fmt.Errorf("mangosim %s: %s is in both flag columns", m[1], f)
			}
		}
		out[m[1]] = docFlags{st, ex}
	}
	if len(out) == 0 {
		return nil, nil, fmt.Errorf("%s has no row", commandsHeading)
	}
	var experimental []string
	nExp := 0
	for _, l := range rest {
		t := strings.TrimRight(l, " \t\r")
		if !strings.HasPrefix(strings.TrimSpace(t), "Experimental:") {
			continue
		}
		nExp++
		m := commandExpRE.FindStringSubmatch(t)
		if m == nil {
			return nil, nil, fmt.Errorf("line %q is not \"Experimental: the commands `x`, `y` and `z`, and `mangosim` with no command (...) with its flags.\" and then any prose", l)
		}
		names, err := nameList(strings.Replace(m[1], " and `", ", `", 1), commandListRE, false)
		if err != nil {
			return nil, nil, fmt.Errorf("line %q: %w", l, err)
		}
		experimental = names
	}
	if nExp != 1 {
		return nil, nil, fmt.Errorf("%d \"Experimental:\" lines in %s, want 1", nExp, commandsHeading)
	}
	return out, experimental, nil
}

// commandTableProblems compares the Commands table and its "Experimental:"
// line with the command table, stableFlags (the stable column) and the flags
// the -h goldens mark experimental (the experimental column): a stable
// command has a row, no other command does, each column lists exactly its
// flags, and the line lists exactly the commands that are not stable.
func commandTableProblems(doc map[string]docFlags, experimental []string, cmds []command, flags map[string]map[string]string, goldens map[string]string) []string {
	var probs []string
	known := map[string]bool{}
	for _, c := range cmds {
		known[c.name] = true
		d, ok := doc[c.name]
		if !c.stable {
			if ok {
				probs = append(probs, "docs/compatibility.md has a Commands row for mangosim "+c.name+", which is not a stable command")
			}
			if !slices.Contains(experimental, c.name) {
				probs = append(probs, "experimental command "+c.name+" is not listed as experimental in docs/compatibility.md")
			}
			continue
		}
		if slices.Contains(experimental, c.name) {
			probs = append(probs, "docs/compatibility.md lists mangosim "+c.name+" as experimental, but it is a stable command")
		}
		if !ok {
			probs = append(probs, "stable command "+c.name+" has no Commands row in docs/compatibility.md")
			continue
		}
		var want []string
		for f := range flags[c.name] {
			want = append(want, "-"+f)
		}
		slices.Sort(want)
		if !slices.Equal(d.stable, want) {
			probs = append(probs, fmt.Sprintf("mangosim %s: docs/compatibility.md Commands table lists stable flags %v, stableFlags %v", c.name, d.stable, want))
		}
		got, err := parseHelpFlags(goldens[c.name])
		if err != nil {
			probs = append(probs, "golden help/"+c.name+": "+err.Error())
			continue
		}
		var marked []string
		for _, f := range got {
			if strings.HasPrefix(f.usage, experimentalFlag) {
				marked = append(marked, "-"+f.name)
			}
		}
		slices.Sort(marked)
		if !slices.Equal(d.experimental, marked) {
			probs = append(probs, fmt.Sprintf("mangosim %s: docs/compatibility.md Commands table lists experimental flags %v, the -h golden marks %v", c.name, d.experimental, marked))
		}
	}
	for _, name := range slices.Sorted(func(yield func(string) bool) {
		for k := range doc {
			if !yield(k) {
				return
			}
		}
	}) {
		if !known[name] {
			probs = append(probs, "docs/compatibility.md has a Commands row for mangosim "+name+", which is not a command")
		}
	}
	for _, name := range experimental {
		if !known[name] {
			probs = append(probs, "docs/compatibility.md lists mangosim "+name+" as experimental, but commands does not have it")
		}
	}
	return probs
}

// parseSettingsTable reads the Settings subsection: the stable names, from
// the first cell of each table row (one or more backquoted names), and the
// experimental names, from the first sentence of the one "Experimental:"
// line. A name twice, in both lists, and any shape the page does not use
// are errors.
func parseSettingsTable(page string) (stable, experimental []string, err error) {
	body, err := stableSubsection(page, settingsHeading)
	if err != nil {
		return nil, nil, err
	}
	rows, rest, err := findTable(body, settingsHeader)
	if err != nil {
		return nil, nil, err
	}
	seen := map[string]bool{}
	for _, l := range rows {
		cells, err := tableCells(l)
		if err != nil {
			return nil, nil, err
		}
		if len(cells) != 2 {
			return nil, nil, fmt.Errorf("settings row %q has %d cells, want 2", l, len(cells))
		}
		names, err := nameList(cells[0], settingListRE, false)
		if err != nil {
			return nil, nil, fmt.Errorf("settings row %q: %w", l, err)
		}
		for _, n := range names {
			if seen[n] {
				return nil, nil, fmt.Errorf("%s is listed twice in %s", n, settingsHeading)
			}
			seen[n] = true
			stable = append(stable, n)
		}
	}
	nExp := 0
	for _, l := range rest {
		t := strings.TrimRight(l, " \t\r")
		if !strings.HasPrefix(strings.TrimSpace(t), "Experimental:") {
			continue
		}
		nExp++
		m := settingExpRE.FindStringSubmatch(t)
		if m == nil {
			return nil, nil, fmt.Errorf("line %q is not \"Experimental: `MANGOSIM_X`, `MANGOSIM_Y`.\" and then any prose", l)
		}
		names, err := nameList(m[1], settingListRE, false)
		if err != nil {
			return nil, nil, fmt.Errorf("line %q: %w", l, err)
		}
		for _, n := range names {
			if seen[n] {
				return nil, nil, fmt.Errorf("%s is listed twice in %s", n, settingsHeading)
			}
			seen[n] = true
		}
		experimental = names
	}
	if len(stable) == 0 {
		return nil, nil, fmt.Errorf("%s has no table row", settingsHeading)
	}
	if nExp != 1 {
		return nil, nil, fmt.Errorf("%d \"Experimental:\" lines in %s, want 1", nExp, settingsHeading)
	}
	slices.Sort(stable)
	return stable, experimental, nil
}

// settingsTableProblems compares the stable names of the Settings table and
// the experimental names of its "Experimental:" line with the tiers of table.
func settingsTableProblems(stable, experimental []string, table []envSetting) []string {
	var probs []string
	tier := map[string]envTier{}
	for _, s := range table {
		tier[s.name] = s.tier
	}
	for _, side := range []struct {
		tier envTier
		doc  []string
	}{{envStable, stable}, {envExperimental, experimental}} {
		for _, n := range side.doc {
			if got, ok := tier[n]; !ok {
				probs = append(probs, fmt.Sprintf("docs/compatibility.md lists %s as %s, but envSettings does not have it", n, side.tier))
			} else if got != side.tier {
				probs = append(probs, fmt.Sprintf("docs/compatibility.md lists %s as %s, but envSettings says %s", n, side.tier, got))
			}
		}
		for _, s := range table {
			if s.tier == side.tier && !slices.Contains(side.doc, s.name) {
				probs = append(probs, fmt.Sprintf("%s setting %s is not listed as %s in docs/compatibility.md", s.tier, s.name, side.tier))
			}
		}
	}
	return probs
}

func readCompatibility(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(moduleRoot(), "docs", "compatibility.md"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestStableCommandsTable: the Commands table of docs/compatibility.md lists
// the stable flags of stableFlags and the experimental flags of the goldens,
// and its "Experimental:" line lists the commands that are not stable.
func TestStableCommandsTable(t *testing.T) {
	doc, experimental, err := parseCommandsTable(readCompatibility(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range commandTableProblems(doc, experimental, commands, stableFlags, readHelpGoldens(t)) {
		t.Error(p)
	}
}

// TestStableSettingsTable: the Settings table and its "Experimental:" line
// list the stable and the experimental names of envSettings.
func TestStableSettingsTable(t *testing.T) {
	stable, experimental, err := parseSettingsTable(readCompatibility(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range settingsTableProblems(stable, experimental, envSettings) {
		t.Error(p)
	}
}

// commandsExpLine is the "Experimental:" line of commandsFixturePage: the
// one experimental command of its command table (cmds in the fixtures test).
const commandsExpLine = "Experimental: the commands `c`, and `mangosim` with no command (the kv guest) with its flags."

// commandsFixturePage is a small page in the shape of the real one: other
// subsections around the Commands table, whose rows must not be read.
const commandsFixturePage = (stableSection + "\n\n### Commands\n\nThe promise.\n\n" +
	"| Command | Stable flags | Experimental flags |\n|---|---|---|\n" +
	"| `mangosim a` | `-j`, `-v` | `-x` |\n| `mangosim b` | none | none |\n\n" +
	commandsExpLine + "\n\n### Exit codes\n\n| `mangosim q` | 9 | x |\n")

// TestStableCommandsTableFixtures: one row per class the Commands check must
// catch (the table against stableFlags and the goldens, the "Experimental:"
// line against the command table), and the malformed shapes of the two
// parsers. A row with wantErr must fail to parse with an error holding want;
// any other row parses, and want is a substring of a problem (or "" for none).
func TestStableCommandsTableFixtures(t *testing.T) {
	cmds := []command{{name: "a", stable: true}, {name: "b", stable: true}, {name: "c"}}
	golden := "exit 2\n--- stdout\n--- stderr\nusage: mangosim a\n  -j int\n    \tparallel\n  -v\tverbose\n  -x string\n    \texperimental: x\n"
	rep := func(old, new string) string { return strings.Replace(commandsFixturePage, old, new, 1) }
	const notExp = `is not "Experimental: the commands` // the parse error of a malformed line
	rows := []struct {
		name    string
		page    string
		flags   map[string]map[string]string // nil: the base
		golden  string                       // "": the base
		want    string
		wantErr bool
	}{
		{"clean", commandsFixturePage, nil, "", "", false},
		{"flags reordered in a cell", rep("`-j`, `-v`", "`-v`, `-j`"), nil, "", "", false},
		{"rows reordered", rep("| `mangosim a` | `-j`, `-v` | `-x` |\n| `mangosim b` | none | none |\n", "| `mangosim b` | none | none |\n| `mangosim a` | `-j`, `-v` | `-x` |\n"), nil, "", "", false},
		{"crlf", rep("| `-x` |\n", "| `-x` |\r\n"), nil, "", "", false},
		{"trailing space after the last bar", rep("| `-x` |\n", "| `-x` |  \n"), nil, "", "", false},
		{"stable flag renamed", rep("`-j`, `-v`", "`-jobs`, `-v`"), nil, "", "mangosim a: docs/compatibility.md Commands table lists stable flags [-jobs -v], stableFlags [-j -v]", false},
		{"stable flag missing from the table", rep("`-j`, `-v`", "`-v`"), nil, "", "lists stable flags [-v], stableFlags [-j -v]", false},
		{"stable flag extra in the table", rep("`-j`, `-v`", "`-j`, `-v`, `-w`"), nil, "", "lists stable flags [-j -v -w], stableFlags [-j -v]", false},
		{"stableFlags gained a flag", commandsFixturePage, map[string]map[string]string{"a": {"j": "int", "v": "", "q": ""}, "b": {}}, "", "lists stable flags [-j -v], stableFlags [-j -q -v]", false},
		{"experimental flag missing from the table", rep("| `-x` |", "| none |"), nil, "", "lists experimental flags [], the -h golden marks [-x]", false},
		{"experimental flag extra in the table", rep("| `-x` |", "| `-x`, `-y` |"), nil, "", "lists experimental flags [-x -y], the -h golden marks [-x]", false},
		{"experimental flag in the stable column", rep("`-j`, `-v` | `-x`", "`-j`, `-v`, `-x` | none"), nil, "", "lists stable flags [-j -v -x], stableFlags [-j -v]", false},
		{"golden marks a flag the table lacks", commandsFixturePage, nil, golden + "  -z\texperimental: z\n", "lists experimental flags [-x], the -h golden marks [-x -z]", false},
		{"flag in both columns", rep("| `-x` |", "| `-j` |"), nil, "", "-j is in both flag columns", true},
		{"row twice", rep("| `mangosim b` | none | none |\n", "| `mangosim b` | none | none |\n| `mangosim b` | none | none |\n"), nil, "", "two Commands rows", true},
		{"stable command has no row", rep("| `mangosim b` | none | none |\n", ""), nil, "", "stable command b has no Commands row", false},
		{"experimental command has a row", rep("| `mangosim b` | none | none |\n", "| `mangosim b` | none | none |\n| `mangosim c` | none | none |\n"), nil, "", "Commands row for mangosim c, which is not a stable command", false},
		{"unknown command has a row", rep("| `mangosim b` | none | none |\n", "| `mangosim b` | none | none |\n| `mangosim d` | none | none |\n"), nil, "", "Commands row for mangosim d, which is not a command", false},
		{"command prefix", rep("| `mangosim b` |", "| `mangosim bb` |"), nil, "", "stable command b has no Commands row", false},
		{"command two words", rep("| `mangosim b` |", "| `mangosim b c` |"), nil, "", "does not start with | `mangosim <command>` |", true},
		{"command not backquoted", rep("| `mangosim b` |", "| mangosim b |"), nil, "", "does not start with", true},
		{"no section", rep(stableSection, "## Stable"), nil, "", "0 sections", true},
		{"no subsection", rep(commandsHeading, "### Command"), nil, "", `0 subsections "### Commands"`, true},
		{"subsection twice", commandsFixturePage + commandsHeading + "\n", nil, "", "2 subsections", true},
		{"no rows", rep("| `mangosim a` | `-j`, `-v` | `-x` |\n| `mangosim b` | none | none |\n", ""), nil, "", "has no row", true},
		{"row starts with a space", rep("| `mangosim b` | none | none |", " | `mangosim b` | none | none |"), nil, "", "starts with whitespace", true},
		{"row starts with a tab", rep("| `mangosim b` | none | none |", "\t| `mangosim b` | none | none |"), nil, "", "starts with whitespace", true},
		{"leading-space duplicate row", rep("| `mangosim b` | none | none |\n", "| `mangosim b` | none | none |\n  | `mangosim b` | `-j` | none |\n"), nil, "", "starts with whitespace", true},
		{"comment after the last bar", rep("| `-x` |\n", "| `-x` | # c\n"), nil, "", "text after its last bar", true},
		{"comment inside a cell", rep("| `-x` |", "| `-x` # c |"), nil, "", "is not a list of backquoted names", true},
		{"cell with two spaces", rep("| `mangosim b` |", "|  `mangosim b` |"), nil, "", "is not one space, text, one space", true},
		{"cell with no space", rep("| `mangosim b` |", "|`mangosim b` |"), nil, "", "is not one space, text, one space", true},
		{"empty cell", rep("| `-x` |", "|  |"), nil, "", "is not one space, text, one space", true},
		{"two cells", rep("| `mangosim b` | none | none |", "| `mangosim b` | none |"), nil, "", "has 2 cells, want 3", true},
		{"four cells", rep("| `mangosim b` | none | none |", "| `mangosim b` | none | none | none |"), nil, "", "has 4 cells, want 3", true},
		{"list without a space", rep("`-j`, `-v`", "`-j`,`-v`"), nil, "", "is not a list of backquoted names", true},
		{"flag twice in a cell", rep("`-j`, `-v`", "`-j`, `-j`"), nil, "", "lists -j twice", true},
		{"flag with a value", rep("`-j`, `-v`", "`-j int`, `-v`"), nil, "", "is not a list of backquoted names", true},
		{"flag without a dash", rep("`-j`, `-v`", "`j`, `-v`"), nil, "", "is not a list of backquoted names", true},
		{"prose in a cell", rep("| none | none |", "| none, and `-test.*` pass through | none |"), nil, "", "is not a list of backquoted names", true},
		{"none with a comment", rep("| none | none |", "| none # c | none |"), nil, "", "is not a list of backquoted names", true},
		{"NONE", rep("| none | none |", "| NONE | none |"), nil, "", "is not a list of backquoted names", true},
		{"two flags in one backquote", rep("`-j`, `-v`", "`-j, -v`"), nil, "", "is not a list of backquoted names", true},
		{"row no leading bar", rep("| `mangosim b` | none | none |\n", "| `mangosim b` | none | none |\n`mangosim b` | `-j` | none |\n"), nil, "", "does not start with a bar", true},
		{"row no bar at either end", rep("| `mangosim b` | none | none |\n", "| `mangosim b` | none | none |\n`mangosim b` | `-j` | none\n"), nil, "", "does not start with a bar", true},
		{"row no leading bar, first row", rep("| `mangosim a` |", "`mangosim a` |"), nil, "", "does not start with a bar", true},
		{"second table no outer bars", rep("Experimental: the commands", "Command | Stable flags | Experimental flags\n---|---|---\n`mangosim b` | `-j` | none\n\nExperimental: the commands"), nil, "", "a second table", true},
		{"second table with bars", rep("Experimental: the commands", "| Command | Stable flags | Experimental flags |\n|---|---|---|\n| `mangosim b` | `-j` | none |\n\nExperimental: the commands"), nil, "", "a second table", true},
		{"prose glued to the table", rep("| `mangosim b` | none | none |\n\n", "| `mangosim b` | none | none |\nExperimental: the commands `d`.\n\n"), nil, "", "does not start with a bar", true},
		{"prose with a bar glued to the table", rep("| `mangosim b` | none | none |\n\n", "| `mangosim b` | none | none |\nnote | `mangosim b` | `-j`\n\n"), nil, "", "does not start with a bar", true},
		{"prose with a bar after a blank line", rep(commandsExpLine, "Experimental: `mangosim b` | `-j`."), nil, "", "a second table", true},
		{"prose with a bar in a code span", rep(commandsExpLine, commandsExpLine+" A `b | c` in a code span."), nil, "", "", false},
		{"bar in a code span inside the experimental list", rep(commandsExpLine, "Experimental: the commands `c | d`, and `mangosim` with no command (the kv guest) with its flags."), nil, "", notExp, true},

		// The "Experimental:" line against the command table, and its shapes.
		{"prose after the experimental sentence, a comment with it", rep("with its flags.\n", "with its flags. The flags of `d` are not promised. # c\n"), nil, "", "", false},
		{"crlf on the experimental line", rep("with its flags.\n", "with its flags.\r\n"), nil, "", "", false},
		{"trailing space on the experimental line", rep("with its flags.\n", "with its flags. \n"), nil, "", "", false},
		{"experimental command dropped from the line", rep("the commands `c`,", "the commands `d`,"), nil, "", "experimental command c is not listed as experimental in docs/compatibility.md", false},
		{"unknown name on the experimental line", rep("the commands `c`,", "the commands `c` and `d`,"), nil, "", "docs/compatibility.md lists mangosim d as experimental, but commands does not have it", false},
		{"name an extension of a valid one on the line", rep("the commands `c`,", "the commands `cc`,"), nil, "", "docs/compatibility.md lists mangosim cc as experimental", false},
		{"a stable command on the experimental line", rep("the commands `c`,", "the commands `c` and `b`,"), nil, "", "docs/compatibility.md lists mangosim b as experimental, but it is a stable command", false},
		{"the no-command mode named in the list", rep("the commands `c`,", "the commands `mangosim` and `c`,"), nil, "", "docs/compatibility.md lists mangosim mangosim as experimental", false},
		{"name twice on the experimental line", rep("the commands `c`,", "the commands `c` and `c`,"), nil, "", "lists c twice", true},
		{"no experimental line", rep("Experimental: the commands", "Experimentals: the commands"), nil, "", `0 "Experimental:" lines`, true},
		{"two experimental lines", rep("with its flags.\n", "with its flags.\n"+commandsExpLine+"\n"), nil, "", `2 "Experimental:" lines`, true},
		{"an empty line where the experimental line was", rep(commandsExpLine+"\n", "\n"), nil, "", `0 "Experimental:" lines`, true},
		{"the no-command mode dropped from the sentence", rep("the commands `c`, and `mangosim` with no command (the kv guest) with its flags.", "the commands `c`."), nil, "", notExp, true},
		{"the no-command clause reworded", rep("with its flags.", "with the flags of that mode."), nil, "", notExp, true},
		{"the no-command parenthetical dropped", rep(" (the kv guest)", ""), nil, "", notExp, true},
		{"no full stop before the prose", rep("with its flags.", "with its flags"), nil, "", notExp, true},
		{"experimental line starts with a space", rep("Experimental: the commands", " Experimental: the commands"), nil, "", notExp, true},
		{"a prefix of the commands word", rep("the commands `c`,", "the command `c`,"), nil, "", notExp, true},
		{"a comment inside the experimental list", rep("the commands `c`,", "the commands `c` # c,"), nil, "", notExp, true},
		{"experimental line with no names", rep("the commands `c`,", "the commands ,"), nil, "", notExp, true},
		{"experimental line with two words for one name", rep("the commands `c`,", "the commands `c` `d`,"), nil, "", notExp, true},
		{"a name without backquotes on the line", rep("the commands `c`,", "the commands c,"), nil, "", notExp, true},
		{"and before a name that is not last", rep("the commands `c`,", "the commands `c` and `d`, `e`,"), nil, "", notExp, true},
		{"empty line inside the table", rep("|---|---|---|\n", "|---|---|---|\n\n"), nil, "", "a second table", true},
		{"header changed", rep("| Stable flags |", "| Flags |"), nil, "", "table header", true},
		{"separator with two columns", rep("|---|---|---|", "|---|---|"), nil, "", "separator row", true},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			doc, experimental, err := parseCommandsTable(r.page)
			if r.wantErr {
				if err == nil || !strings.Contains(err.Error(), r.want) {
					t.Fatalf("parse error %v, want one with %q", err, r.want)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			flags := r.flags
			if flags == nil {
				flags = map[string]map[string]string{"a": {"j": "int", "v": ""}, "b": {}}
			}
			g := r.golden
			if g == "" {
				g = golden
			}
			probs := commandTableProblems(doc, experimental, cmds, flags, map[string]string{"a": g, "b": "exit 2\n--- stderr\nusage: mangosim b\n"})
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

// TestFindTableKeepsGluedLines: a line glued to a table of the real page,
// after its first data row or after its last row, is read as a row or makes
// the parse fail; it is never dropped, whatever block GFM might start with
// it. Only a blank line (spaces and tabs only) ends a table, and after the last
// row the page then parses as before. Each table read also accounts for
// every line of its subsection: header, separator, rows and rest add up to
// the body.
func TestFindTableKeepsGluedLines(t *testing.T) {
	page := readCompatibility(t)
	tables := []struct {
		heading, header string
		parse           func(string) error
	}{
		{exitCodesHeading, exitCodesHeader, func(p string) error { _, err := parseExitCodes(p); return err }},
		{commandsHeading, commandsHeader, func(p string) error { _, _, err := parseCommandsTable(p); return err }},
		{settingsHeading, settingsHeader, func(p string) error { _, _, err := parseSettingsTable(p); return err }},
	}
	shapes := []struct {
		line  string
		blank bool // GFM ends the table at this line
	}{
		{"#1", false}, {"#x", false}, {"# heading", false}, {"#### Note", false}, {"####### x", false},
		{"> quote", false}, {"> a | b", false}, {">", false},
		{"```x```", false}, {"```", false}, {"```go", false}, {"``x``", false}, {"```mangosim view``` 0, 2", false},
		{"~~~", false}, {"~~~ x", false},
		{"Plain prose without a bar.", false}, {"`MANGOSIM_WHOLE`", false}, {"`mangosim bench`", false},
		{"a | b", false}, {"|", false}, {"`mangosim view` | 0, 2 | x", false},
		{"    indented text", false}, {"  | a | b |", false}, {"\t| a | b |", false},
		{"- x", false}, {"***", false}, {"<div>", false}, {"| a |  x", false},
		{"| a | b |", false}, // a row: read, not dropped
		// a no-break space, form feed or vertical tab is not blank in GFM: a row
		{"\u00a0", false}, {"\f", false}, {"\v", false}, {" \u00a0 ", false},
		{"", true}, {" ", true}, {"    ", true}, {"\t", true}, {" \t ", true}, {"\r", true}, {" \t\r", true},
	}
	lines := strings.Split(page, "\n")
	for _, tb := range tables {
		body, err := stableSubsection(page, tb.heading)
		if err != nil {
			t.Fatal(err)
		}
		base, rest, err := findTable(body, tb.header)
		if err != nil || len(base) < 2 || len(base)+2+len(rest) != len(body) {
			t.Fatalf("%s: base table has %d rows and %d other lines of %d, err %v; want 2 or more rows and every line", tb.heading, len(base), len(rest), len(body), err)
		}
		h := slices.Index(lines, tb.heading)
		if h < 0 {
			t.Fatalf("%s not found", tb.heading)
		}
		for _, pos := range []struct{ name, row string }{{"first data row", base[0]}, {"last row", base[len(base)-1]}} {
			k := slices.Index(lines[h:], pos.row)
			if k < 0 {
				t.Fatalf("%s: %q not found after the heading", tb.heading, pos.row)
			}
			k += h
			for _, sh := range shapes {
				t.Run(fmt.Sprintf("%s/after %s/%q", tb.heading, pos.name, sh.line), func(t *testing.T) {
					glued := strings.Join(slices.Concat(lines[:k+1], []string{sh.line}, lines[k+1:]), "\n")
					gb, err := stableSubsection(glued, tb.heading)
					if err != nil {
						t.Fatal(err)
					}
					rows, rest, ferr := findTable(gb, tb.header)
					perr := tb.parse(glued)
					switch {
					case ferr == nil && len(rows)+2+len(rest) != len(gb):
						t.Fatalf("%d rows and %d other lines of %d: a line was dropped", len(rows), len(rest), len(gb))
					case sh.blank && pos.name == "last row":
						if ferr != nil || perr != nil || !slices.Equal(rows, base) {
							t.Fatalf("blank line after the table: rows %q, findTable err %v, parse err %v; want the base rows and no error", rows, ferr, perr)
						}
					case ferr == nil && !slices.Contains(rows, sh.line):
						t.Fatalf("line %q dropped: rows %q and no error", sh.line, rows)
					case ferr != nil && perr == nil:
						t.Fatalf("findTable failed (%v) but the parser accepted the page", ferr)
					}
				})
			}
		}
	}
}

// settingsFixturePage is a small page in the shape of the real one.
const settingsFixturePage = (stableSection + "\n\n### Commands\n\n| `mangosim q` | `-z` | none |\n\n### Settings\n\nThe promise.\n\n" +
	"| Setting | Values |\n|---|---|\n" +
	"| `MANGOSIM_A` | x |\n| `MANGOSIM_B`, `MANGOSIM_C` | y |\n\n" +
	"Experimental: `MANGOSIM_D`, `MANGOSIM_E`. The variables `MANGOSIM_F` are not settings.\n")

// TestStableSettingsTableFixtures: one row per class the Settings check must
// catch, and the malformed shapes of the table parser.
func TestStableSettingsTableFixtures(t *testing.T) {
	table := []envSetting{
		{"MANGOSIM_A", envStable, "x", execReads, ""}, {"MANGOSIM_B", envStable, "x", execReads, ""}, {"MANGOSIM_C", envStable, "x", execReads, ""},
		{"MANGOSIM_D", envExperimental, "x", execReads, ""}, {"MANGOSIM_E", envExperimental, "x", execReads, ""}, {"MANGOSIM_F", envInternal, "x", execReads, ""},
	}
	rep := func(old, new string) string { return strings.Replace(settingsFixturePage, old, new, 1) }
	rows := []struct {
		name    string
		page    string
		table   []envSetting // nil: the base
		want    string
		wantErr bool
	}{
		{"clean", settingsFixturePage, nil, "", false},
		{"rows reordered", rep("| `MANGOSIM_A` | x |\n| `MANGOSIM_B`, `MANGOSIM_C` | y |\n", "| `MANGOSIM_B`, `MANGOSIM_C` | y |\n| `MANGOSIM_A` | x |\n"), nil, "", false},
		{"names reordered in a cell", rep("`MANGOSIM_B`, `MANGOSIM_C`", "`MANGOSIM_C`, `MANGOSIM_B`"), nil, "", false},
		{"experimental list reordered", rep("`MANGOSIM_D`, `MANGOSIM_E`", "`MANGOSIM_E`, `MANGOSIM_D`"), nil, "", false},
		{"crlf", rep("| x |\n", "| x |\r\n"), nil, "", false},
		{"crlf on the experimental line", rep("settings.\n", "settings.\r\n"), nil, "", false},
		{"trailing space after the last bar", rep("| x |\n", "| x |   \n"), nil, "", false},
		{"trailing space on the experimental line", rep("settings.\n", "settings. \n"), nil, "", false},
		{"experimental line is only the list", rep(" The variables `MANGOSIM_F` are not settings.", ""), nil, "", false},
		{"experimental line without a full stop", rep("`MANGOSIM_E`.", "`MANGOSIM_E`"), nil, `is not "Experimental:`, true},
		{"experimental name in both lists", rep("| `MANGOSIM_A` | x |\n", "| `MANGOSIM_A` | x |\n| `MANGOSIM_E` | z |\n"), nil, "MANGOSIM_E is listed twice", true},
		{"stable name added to the experimental line", rep("`MANGOSIM_D`, `MANGOSIM_E`.", "`MANGOSIM_D`, `MANGOSIM_E`, `MANGOSIM_A`."), nil, "MANGOSIM_A is listed twice", true},
		{"stable name dropped from the table", rep("| `MANGOSIM_A` | x |\n", ""), nil, "stable setting MANGOSIM_A is not listed as stable", false},
		{"stable name dropped from a shared cell", rep("`MANGOSIM_B`, `MANGOSIM_C`", "`MANGOSIM_B`"), nil, "stable setting MANGOSIM_C is not listed as stable", false},
		{"experimental name dropped from the line", rep("`MANGOSIM_D`, `MANGOSIM_E`", "`MANGOSIM_D`"), nil, "experimental setting MANGOSIM_E is not listed as experimental", false},
		{"experimental name moved to the stable table", strings.Replace(rep("`MANGOSIM_D`, `MANGOSIM_E`", "`MANGOSIM_D`"), "| `MANGOSIM_A` | x |\n", "| `MANGOSIM_A` | x |\n| `MANGOSIM_E` | z |\n", 1), nil, "docs/compatibility.md lists MANGOSIM_E as stable, but envSettings says experimental", false},
		{"stable name moved to the experimental line", strings.Replace(rep("`MANGOSIM_D`, `MANGOSIM_E`", "`MANGOSIM_D`, `MANGOSIM_E`, `MANGOSIM_A`"), "| `MANGOSIM_A` | x |\n", "", 1), nil, "lists MANGOSIM_A as experimental, but envSettings says stable", false},
		{"internal name in the experimental line", rep("`MANGOSIM_D`, `MANGOSIM_E`", "`MANGOSIM_D`, `MANGOSIM_E`, `MANGOSIM_F`"), nil, "lists MANGOSIM_F as experimental, but envSettings says internal", false},
		{"internal name in the table", rep("| `MANGOSIM_A` | x |\n", "| `MANGOSIM_A` | x |\n| `MANGOSIM_F` | z |\n"), nil, "lists MANGOSIM_F as stable, but envSettings says internal", false},
		{"name envSettings lacks", rep("| `MANGOSIM_A` | x |\n", "| `MANGOSIM_A` | x |\n| `MANGOSIM_G` | z |\n"), nil, "lists MANGOSIM_G as stable, but envSettings does not have it", false},
		{"name an extension of a valid one", rep("| `MANGOSIM_A` |", "| `MANGOSIM_AX` |"), nil, "lists MANGOSIM_AX as stable, but envSettings does not have it", false},
		{"envSettings gained a stable name", settingsFixturePage, append(slices.Clone(table), envSetting{"MANGOSIM_H", envStable, "x", execReads, ""}), "stable setting MANGOSIM_H is not listed as stable", false},
		{"envSettings gained an experimental name", settingsFixturePage, append(slices.Clone(table), envSetting{"MANGOSIM_H", envExperimental, "x", execReads, ""}), "experimental setting MANGOSIM_H is not listed as experimental", false},
		{"name twice in the table", rep("| `MANGOSIM_A` | x |\n", "| `MANGOSIM_A` | x |\n| `MANGOSIM_A` | x |\n"), nil, "MANGOSIM_A is listed twice", true},
		{"name twice in a cell", rep("`MANGOSIM_B`, `MANGOSIM_C`", "`MANGOSIM_B`, `MANGOSIM_B`"), nil, "lists MANGOSIM_B twice", true},
		{"name twice in the experimental line", rep("`MANGOSIM_D`, `MANGOSIM_E`", "`MANGOSIM_D`, `MANGOSIM_D`"), nil, "lists MANGOSIM_D twice", true},
		{"no section", rep(stableSection, "## Stable"), nil, "0 sections", true},
		{"no subsection", rep(settingsHeading, "### Setting"), nil, `0 subsections "### Settings"`, true},
		{"subsection twice", settingsFixturePage + settingsHeading + "\n", nil, "2 subsections", true},
		{"no rows", rep("| `MANGOSIM_A` | x |\n| `MANGOSIM_B`, `MANGOSIM_C` | y |\n", ""), nil, "has no table row", true},
		{"no experimental line", rep("Experimental:", "Experimentals:"), nil, `0 "Experimental:" lines`, true},
		{"two experimental lines", settingsFixturePage + "\nExperimental: `MANGOSIM_H`.\n", nil, `2 "Experimental:" lines`, true},
		{"experimental line starts with a space", rep("Experimental:", " Experimental:"), nil, `is not "Experimental:`, true},
		{"experimental line without a space", rep("`MANGOSIM_D`, `MANGOSIM_E`", "`MANGOSIM_D`,`MANGOSIM_E`"), nil, `is not "Experimental:`, true},
		{"experimental line with a comment", rep("`MANGOSIM_E`.", "`MANGOSIM_E` # c"), nil, `is not "Experimental:`, true},
		{"experimental line with no names", rep("`MANGOSIM_D`, `MANGOSIM_E`", ""), nil, `is not "Experimental:`, true},
		{"experimental line with two words", rep("`MANGOSIM_D`, `MANGOSIM_E`", "`MANGOSIM_D` `MANGOSIM_E`"), nil, `is not "Experimental:`, true},
		{"row starts with a space", rep("| `MANGOSIM_A` | x |", " | `MANGOSIM_A` | x |"), nil, "starts with whitespace", true},
		{"leading-space duplicate row", rep("| `MANGOSIM_A` | x |\n", "| `MANGOSIM_A` | x |\n  | `MANGOSIM_A` | x |\n"), nil, "starts with whitespace", true},
		{"comment after the last bar", rep("| x |\n", "| x | # c\n"), nil, "text after its last bar", true},
		{"cell with two spaces", rep("| `MANGOSIM_A` | x |", "|  `MANGOSIM_A` | x |"), nil, "is not one space, text, one space", true},
		{"empty value cell", rep("| x |", "|  |"), nil, "is not one space, text, one space", true},
		{"one cell", rep("| `MANGOSIM_A` | x |", "| `MANGOSIM_A` |"), nil, "has 1 cells, want 2", true},
		{"three cells", rep("| `MANGOSIM_A` | x |", "| `MANGOSIM_A` | x | y |"), nil, "has 3 cells, want 2", true},
		{"lower-case name", rep("`MANGOSIM_A`", "`MANGOSIM_a`"), nil, "is not a list of backquoted names", true},
		{"bare prefix", rep("| `MANGOSIM_A` |", "| `MANGOSIM_` |"), nil, "is not a list of backquoted names", true},
		{"name not backquoted", rep("| `MANGOSIM_A` |", "| MANGOSIM_A |"), nil, "is not a list of backquoted names", true},
		{"two names in one backquote", rep("`MANGOSIM_B`, `MANGOSIM_C`", "`MANGOSIM_B, MANGOSIM_C`"), nil, "is not a list of backquoted names", true},
		{"list without a space", rep("`MANGOSIM_B`, `MANGOSIM_C`", "`MANGOSIM_B`,`MANGOSIM_C`"), nil, "is not a list of backquoted names", true},
		{"none in the setting cell", rep("`MANGOSIM_A`", "none"), nil, "is not a list of backquoted names", true},
		{"row no leading bar", rep("| `MANGOSIM_A` | x |\n", "| `MANGOSIM_A` | x |\n`MANGOSIM_A` | x |\n"), nil, "does not start with a bar", true},
		{"row no bar at either end", rep("| `MANGOSIM_A` | x |\n", "| `MANGOSIM_A` | x |\n`MANGOSIM_A` | x\n"), nil, "does not start with a bar", true},
		{"row no leading bar, first row", rep("| `MANGOSIM_A` |", "`MANGOSIM_A` |"), nil, "does not start with a bar", true},
		{"second table no outer bars", rep("Experimental:", "Setting | Values\n---|---\n`MANGOSIM_A` | x\n\nExperimental:"), nil, "a second table", true},
		{"second table with bars", rep("Experimental:", "| Setting | Values |\n|---|---|\n| `MANGOSIM_A` | x |\n\nExperimental:"), nil, "a second table", true},
		{"experimental line glued to the table", rep("| y |\n\nExperimental:", "| y |\nExperimental:"), nil, "does not start with a bar", true},
		{"prose with a bar glued to the table", rep("| y |\n\n", "| y |\nnote | `MANGOSIM_A`\n\n"), nil, "does not start with a bar", true},
		{"experimental line with a bar", rep("`MANGOSIM_E`.", "`MANGOSIM_E` | `MANGOSIM_A`."), nil, "a second table", true},
		{"experimental line with a bar in a code span", rep("settings.\n", "settings, not `a | b`.\n"), nil, "", false},
		{"empty line inside the table", rep("|---|---|\n", "|---|---|\n\n"), nil, "a second table", true},
		{"header changed", rep("| Values |", "| Value |"), nil, "table header", true},
		{"separator with three columns", rep("|---|---|", "|---|---|---|"), nil, "separator row", true},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			stable, exp, err := parseSettingsTable(r.page)
			if r.wantErr {
				if err == nil || !strings.Contains(err.Error(), r.want) {
					t.Fatalf("parse error %v, want one with %q", err, r.want)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			tb := r.table
			if tb == nil {
				tb = table
			}
			probs := settingsTableProblems(stable, exp, tb)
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
