package doccheck

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// helpGoldenDir holds one golden file per mangosim command: the output of
// `mangosim <command> -h`, recorded by the cmd/mangosim golden test.
const helpGoldenDir = "cmd/mangosim/testdata/golden/help"

var (
	// cliSectionRE is a command heading of docs/cli.md; a command outside
	// the 0.x promise says " (experimental)" after its name.
	cliSectionRE = regexp.MustCompile(`(?m)^## mangosim (\S+)(?: \(experimental\))?\s*$`)
	// goldenFlagRE is a flag line of a Go flag set's help text: two spaces,
	// a dash, the name, then a type word (`  -j int`), a tab and the usage on
	// the same line (`  -q<TAB>usage`, which Go prints for a one-letter flag
	// with no type), or the end of the line (`  -v`).
	goldenFlagRE = regexp.MustCompile(`(?m)^  -(\S+)(?:[ \t\r]|$)`)
	// goldenHeaderRE is a line of a help golden's file header, as the golden
	// test writes it: the exit code, then the marker of each stream.
	goldenHeaderRE = regexp.MustCompile(`^(?:exit -?\d+|--- (?:stdout|stderr))$`)
)

// cliSections splits the page into the text of each `## mangosim <cmd>` section.
// A section runs to the next `## ` heading. A command listed twice keeps
// both texts joined, so a flag listed under either counts.
func cliSections(page string) map[string]string {
	out := map[string]string{}
	var cur string
	var in bool
	for _, line := range strings.SplitAfter(page, "\n") {
		if strings.HasPrefix(line, "## ") {
			m := cliSectionRE.FindStringSubmatch(strings.TrimRight(line, "\n"))
			in = m != nil
			if in {
				cur = m[1]
				out[cur] += ""
			}
			continue
		}
		if in {
			out[cur] += line
		}
	}
	return out
}

// goldenFlags returns the flag names a golden help file lists.
func goldenFlags(golden string) []string {
	var names []string
	for _, m := range goldenFlagRE.FindAllStringSubmatch(golden, -1) {
		names = append(names, m[1])
	}
	return names
}

// cliProblems compares the page with the goldens and names each gap:
// a command without a section, a section without a command, and a flag the
// golden lists that the section lacks. goldens maps a command to its golden
// text. A flag counts as listed when a bullet starts with "- `-name`" or
// "- `-name type`", so `-j` is not satisfied by `-jobs`.
func cliProblems(goldens map[string]string, page string) []string {
	var probs []string
	sections := cliSections(page)
	for _, cmd := range sortedKeys(goldens) {
		body, ok := sections[cmd]
		if !ok {
			probs = append(probs, "command "+cmd+" has a golden but no `## mangosim "+cmd+"` section")
			continue
		}
		for _, f := range goldenFlags(goldens[cmd]) {
			bullet := regexp.MustCompile("(?m)^- `-" + regexp.QuoteMeta(f) + "[ `]")
			if !bullet.MatchString(body) {
				probs = append(probs, "section mangosim "+cmd+": flag -"+f+" is in the golden help but has no bullet")
			}
		}
	}
	for _, cmd := range sortedKeys(sections) {
		if _, ok := goldens[cmd]; !ok {
			probs = append(probs, "section `## mangosim "+cmd+"` has no command golden")
		}
	}
	return probs
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// readGoldens reads every help golden under the module root.
func readGoldens(t *testing.T, root string) map[string]string {
	t.Helper()
	dir := filepath.Join(root, helpGoldenDir)
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	goldens := map[string]string{}
	for _, e := range ents {
		if e.IsDir() {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatalf("read golden %s: %v", e.Name(), err)
		}
		goldens[e.Name()] = string(b)
	}
	if len(goldens) == 0 {
		t.Fatalf("no help goldens in %s", dir)
	}
	return goldens
}

// TestCLIPageCoversEveryCommand keeps docs/cli.md in step with the help
// goldens: one section per command, and every flag of the command in it.
func TestCLIPageCoversEveryCommand(t *testing.T) {
	root := moduleRoot(t)
	b, err := os.ReadFile(filepath.Join(root, "docs", "cli.md"))
	if err != nil {
		t.Fatalf("read docs/cli.md: %v", err)
	}
	for _, p := range cliProblems(readGoldens(t, root), string(b)) {
		t.Errorf("docs/cli.md: %s", p)
	}
}

// TestCLIProblems shows that each kind of gap is reported, and that a page
// that matches is not.
func TestCLIProblems(t *testing.T) {
	goldens := map[string]string{
		"alpha": "exit 2\n--- stdout\n--- stderr\nUsage of alpha:\n  -j int\n    \tparallel runs\n  -q\tquiet\n  -v\n    \tverbose\n",
		"beta":  "exit 2\n--- stdout\n--- stderr\nusage: mangosim beta\n",
	}
	page := func(s ...string) string { return "# T\n\n" + strings.Join(s, "\n") }
	alpha := "## mangosim alpha\n\nText.\n\n- `-j int`: runs\n- `-q`: quiet\n- `-v`: verbose\n"
	beta := "## mangosim beta\n\nText.\n"
	cases := []struct {
		name string
		page string
		want []string // substrings, one per expected problem
	}{
		{"complete", page(alpha, beta), nil},
		{"missing section", page(alpha), []string{"command beta has a golden but no"}},
		{"stray section", page(alpha, beta, "## mangosim gamma\n\nText.\n"), []string{"section `## mangosim gamma` has no command golden"}},
		{"missing flag", page(strings.Replace(alpha, "- `-v`: verbose\n", "", 1), beta), []string{"mangosim alpha: flag -v "}},
		{"missing one-line flag (name, tab, usage)", page(strings.Replace(alpha, "- `-q`: quiet\n", "", 1), beta), []string{"mangosim alpha: flag -q "}},
		{"flag only in prose", page(strings.Replace(alpha, "- `-q`: quiet\n", "Use `-q` to be quiet.\n", 1), beta), []string{"mangosim alpha: flag -q "}},
		{"heading with extra text is not the section", page(strings.Replace(alpha, "## mangosim alpha\n", "## mangosim alpha extra\n", 1), beta), []string{"command alpha has a golden but no"}},
		{"prefix flag does not count", page(strings.Replace(alpha, "`-j int`", "`-jobs int`", 1), beta), []string{"mangosim alpha: flag -j "}},
		{"flag only in another section", page(strings.Replace(alpha, "- `-v`: verbose\n", "", 1), beta+"\n- `-v`: verbose\n"), []string{"mangosim alpha: flag -v "}},
		{"other heading is not a command", page(alpha, beta, "## Exit codes\n\n- `-v`: x\n"), nil},
		{"empty page", "", []string{"command alpha has", "command beta has"}},
	}
	for _, c := range cases {
		got := cliProblems(goldens, c.page)
		if len(got) != len(c.want) {
			t.Errorf("%s: got %d problems %q, want %d", c.name, len(got), got, len(c.want))
			continue
		}
		for i, w := range c.want {
			if !strings.Contains(got[i], w) {
				t.Errorf("%s: problem %d is %q, want it to contain %q", c.name, i, got[i], w)
			}
		}
	}
}

// TestGoldenFlagShapes pins what goldenFlags reads from each shape of line,
// so a flag line the parser cannot see (the one-line tab form, a CRLF file)
// or a line it should not read cannot pass unnoticed.
func TestGoldenFlagShapes(t *testing.T) {
	cases := []struct {
		name   string
		golden string
		want   string // flag names joined by ","
	}{
		{"name and type", "  -j int\n    \tparallel\n", "j"},
		{"bool, usage on the next line", "  -v\n    \tverbose\n", "v"},
		{"one-letter, tab, usage on the same line", "  -q\tquiet\n", "q"},
		{"tab form without type, long name", "  -quiet\tquiet\n", "quiet"},
		{"name at end of file, no newline", "  -v", "v"},
		{"CRLF", "  -j int\r\n    \tx\r\n  -q\tx\r\n  -v\r\n", "j,q,v"},
		{"trailing space", "  -v \n  -j int \n", "v,j"},
		{"trailing comment-like text", "  -v # note\n", "v"},
		{"two type words", "  -j int extra\n", "j"},
		{"empty golden", "", ""},
		{"empty line", "\n\n", ""},
		{"one space of indent", " -v\n", ""},
		{"three spaces of indent", "   -v\n", ""},
		{"no indent", "-v\n", ""},
		{"usage line", "Usage of x:\nusage: mangosim x [-v]\n", ""},
		{"description line", "    \t-v is not a flag line\n", ""},
		{"bare dash", "  -\n", ""},
		{"two flags", "  -a\tx\n  -b int\n    \ty\n", "a,b"},
	}
	for _, c := range cases {
		if got := strings.Join(goldenFlags(c.golden), ","); got != c.want {
			t.Errorf("%s: goldenFlags = %q, want %q", c.name, got, c.want)
		}
	}
}

// TestCLISectionShapes pins which headings cliSections counts as a command
// section: only "## mangosim <word>", optionally followed by blanks.
func TestCLISectionShapes(t *testing.T) {
	cases := []struct {
		name string
		page string
		want string // section names joined by ","
	}{
		{"plain", "## mangosim x\n- `-a`\n", "x"},
		{"CRLF", "## mangosim x\r\n- `-a`\r\n", "x"},
		{"trailing space", "## mangosim x \n", "x"},
		{"no newline at end", "## mangosim x", "x"},
		{"trailing comment", "## mangosim x # c\n", ""},
		{"extra words", "## mangosim x extra\n", ""},
		{"two commands in one heading", "## mangosim x y\n", ""},
		{"no command", "## mangosim\n", ""},
		{"no space after mangosim", "## mangosimx\n", ""},
		{"deeper heading", "### mangosim x\n", ""},
		{"one hash", "# mangosim x\n", ""},
		{"empty page", "", ""},
		{"empty line", "\n", ""},
		{"prefix is another section", "## mangosim x\n## mangosim xy\n", "x,xy"},
		{"plain text, no heading", "mangosim x\n", ""},
	}
	for _, c := range cases {
		got := strings.Join(sortedKeys(cliSections(c.page)), ",")
		if got != c.want {
			t.Errorf("%s: sections = %q, want %q", c.name, got, c.want)
		}
	}
	// A heading that is not a command closes the section before it.
	secs := cliSections("## mangosim x\n- `-a`\n## mangosim x extra\n- `-b`\n")
	if strings.Contains(secs["x"], "-b") {
		t.Errorf("section x runs past a non-command heading: %q", secs["x"])
	}
}

// usageLine reports whether line is the first line of the usage text of
// cmd: `usage: mangosim <cmd>` at column 0, followed by a space or the end
// of the line. Another command word (a prefix, an extension), another
// spelling (`Usage:`) or a leading blank is not one.
func usageLine(cmd, line string) bool {
	rest, ok := strings.CutPrefix(line, "usage: mangosim "+cmd)
	return ok && (rest == "" || rest[0] == ' ')
}

// continuationLine reports whether line continues a usage text: it starts
// with a space or a tab, then `mangosim`.
func continuationLine(line string) bool {
	rest := strings.TrimLeft(line, " \t")
	return rest != line && strings.HasPrefix(rest, "mangosim")
}

// usageLines returns the usage lines lines opens with, for cmd: lines[0]
// when usageLine says it is cmd's, then each line right after it that
// continues the usage. The run stops at the first line that does not. nil
// when lines does not open with cmd's usage line, wherever another sits.
// The page's block and the golden's top are read by this one function.
func usageLines(cmd string, lines []string) []string {
	if len(lines) == 0 || !usageLine(cmd, lines[0]) {
		return nil
	}
	out := []string{lines[0]}
	for _, l := range lines[1:] {
		if !continuationLine(l) {
			break
		}
		out = append(out, l)
	}
	return out
}

// goldenTop returns the lines of a help golden from its first content line:
// the file header (exit code, stream markers) and blank lines are skipped.
// nil when every line is one of those.
func goldenTop(golden string) []string {
	lines := strings.Split(golden, "\n")
	for i, l := range lines {
		if !goldenHeaderRE.MatchString(l) && strings.TrimSpace(l) != "" {
			return lines[i:]
		}
	}
	return nil
}

// goldenUsage returns the usage lines at the top of the help golden of cmd
// and whether the golden opens with a shape this test reads: a usage line
// (usage is the usage text, as usageLines reads it), or the flag package's
// `Usage of <cmd>:` header (usage is nil: the command prints no usage
// line). A golden whose first content line is anything else, or that has
// none, is not read: known is false.
func goldenUsage(cmd, golden string) (usage []string, known bool) {
	top := goldenTop(golden)
	if len(top) > 0 && top[0] == "Usage of "+cmd+":" {
		return nil, true
	}
	if usage := usageLines(cmd, top); usage != nil {
		return usage, true
	}
	return nil, false
}

// quoted names the first of lines, quoted, or none when there is no line.
func quoted(lines []string, none string) string {
	if len(lines) == 0 {
		return none
	}
	return fmt.Sprintf("%q", lines[0])
}

// cliUsageProblems names each way the usage lines docs/cli.md opens a
// command section with differ from the command's help golden. goldens maps
// a command to its golden text. A section's usage lines are the ones its
// first ```text block opens with (usageLines); they must equal the golden's,
// line for line and byte for byte. Reported: a line that differs, a golden
// line the page lacks, a page line the golden lacks, a section with no
// usage line where the golden has one, and a golden of a shape goldenUsage
// does not read. A command that prints no usage line (`Usage of <cmd>:`)
// has nothing to match, so its section's usage lines are not compared. A
// command without a section is cliProblems' to report. An error means a
// section's fences are not a shape Parse reads.
func cliUsageProblems(goldens map[string]string, page string) ([]string, error) {
	var probs []string
	sections := cliSections(page)
	for _, cmd := range sortedKeys(goldens) {
		body, ok := sections[cmd]
		if !ok {
			continue
		}
		blocks, err := Parse("docs/cli.md `## mangosim "+cmd+"`", []byte(body))
		if err != nil {
			return nil, err
		}
		var open []string // the lines of the section's first ```text block
		found := false
		for _, b := range blocks {
			if strings.EqualFold(b.Lang(), "text") {
				open, found = b.Lines, true
				break
			}
		}
		want, known := goldenUsage(cmd, goldens[cmd])
		if !known {
			probs = append(probs, fmt.Sprintf("section mangosim %s: the golden opens with %s, neither `usage: mangosim %s` nor `Usage of %s:`: a shape this test does not read", cmd, quoted(goldenTop(goldens[cmd]), "no content line"), cmd, cmd))
			continue
		}
		if want == nil {
			continue
		}
		got := usageLines(cmd, open)
		if got == nil {
			how := "has no ```text block"
			if found {
				how = "opens its first ```text block with " + quoted(open, "nothing: the block is empty")
			}
			probs = append(probs, fmt.Sprintf("section mangosim %s: no `usage: mangosim %s` line to match the golden's %d usage lines (the first %q): the section %s", cmd, cmd, len(want), want[0], how))
			continue
		}
		for i := 0; i < len(got) || i < len(want); i++ {
			switch {
			case i >= len(want):
				probs = append(probs, fmt.Sprintf("section mangosim %s: usage line %d is %q; the golden prints %d usage lines and no such line", cmd, i+1, got[i], len(want)))
			case i >= len(got):
				probs = append(probs, fmt.Sprintf("section mangosim %s: usage line %d is missing from the page; the golden prints %q", cmd, i+1, want[i]))
			case got[i] != want[i]:
				probs = append(probs, fmt.Sprintf("section mangosim %s: usage line %d is %q; the golden's is %q", cmd, i+1, got[i], want[i]))
			}
		}
	}
	return probs, nil
}

// TestCLIUsageMatchesGolden keeps the usage lines docs/cli.md opens each
// command section with equal to the ones `mangosim <cmd> -h` prints.
func TestCLIUsageMatchesGolden(t *testing.T) {
	root := moduleRoot(t)
	b, err := os.ReadFile(filepath.Join(root, "docs", "cli.md"))
	if err != nil {
		t.Fatalf("read docs/cli.md: %v", err)
	}
	goldens := readGoldens(t, root)
	probs, err := cliUsageProblems(goldens, string(b))
	if err != nil {
		t.Fatalf("docs/cli.md: %v", err)
	}
	for _, p := range probs {
		t.Errorf("docs/cli.md: %s", p)
	}
	// The commands that print no usage line are named, so a -v run shows
	// which sections' synopsis nothing checks.
	var unchecked []string
	for _, cmd := range sortedKeys(goldens) {
		if u, known := goldenUsage(cmd, goldens[cmd]); known && u == nil {
			unchecked = append(unchecked, cmd)
		}
	}
	t.Logf("no usage line in the golden, so the section's synopsis is not compared: %s", strings.Join(unchecked, ", "))
}

// TestUsageLines pins which line is a usage line, which continues one, and
// where the run stops.
func TestUsageLines(t *testing.T) {
	const (
		u    = "usage: mangosim x [-v]"
		cont = "       mangosim x -y"
	)
	cases := []struct {
		name  string
		lines []string
		want  string // usage lines joined by "\n"
	}{
		{"no lines", nil, ""},
		{"empty line only", []string{""}, ""},
		{"usage line alone", []string{u}, u},
		{"bare command, end of line", []string{"usage: mangosim x"}, "usage: mangosim x"},
		{"one word after the command", []string{"usage: mangosim x y"}, "usage: mangosim x y"},
		{"usage line and one continuation", []string{u, cont}, u + "\n" + cont},
		{"two continuations", []string{u, cont, "  mangosim x -z"}, u + "\n" + cont + "\n  mangosim x -z"},
		{"run stops at the first other line", []string{u, cont, "  -v", "  mangosim x -z"}, u + "\n" + cont},
		{"blank line ends the run", []string{u, "", cont}, u},
		{"continuation before the usage line", []string{cont, u}, ""},
		{"usage line not first", []string{"# x", u}, ""},
		{"extension of the command word", []string{"usage: mangosim xy"}, ""},
		{"prefix of the command word", []string{"usage: mangosim "}, ""},
		{"other command", []string{"usage: mangosim y"}, ""},
		{"other binary", []string{"usage: other x"}, ""},
		{"no space after the colon", []string{"usage:mangosim x"}, ""},
		{"two spaces after the colon", []string{"usage:  mangosim x"}, ""},
		{"capitalised", []string{"Usage: mangosim x"}, ""},
		{"plural", []string{"usages: mangosim x"}, ""},
		{"leading blank", []string{" usage: mangosim x"}, ""},
		{"trailing comment", []string{"usage: mangosim x # note"}, "usage: mangosim x # note"},
		{"trailing space", []string{"usage: mangosim x "}, "usage: mangosim x "},
		{"continuation with one space", []string{u, " mangosim x -y"}, u + "\n mangosim x -y"},
		{"continuation with a tab", []string{u, "\tmangosim x -y"}, u + "\n\tmangosim x -y"},
		{"continuation at column 0", []string{u, "mangosim x -y"}, u},
		{"line of blanks", []string{u, "   "}, u},
	}
	for _, c := range cases {
		if got := strings.Join(usageLines("x", c.lines), "\n"); got != c.want {
			t.Errorf("%s: usageLines = %q, want %q", c.name, got, c.want)
		}
	}
}

// TestGoldenUsage pins how a help golden is read: where its content starts,
// which first line is the usage text, which is the flag package's header,
// and which shape is not read.
func TestGoldenUsage(t *testing.T) {
	const hdr = "exit 2\n--- stdout\n--- stderr\n"
	cases := []struct {
		name   string
		golden string
		want   string // usage lines joined by "\n"
		known  bool
	}{
		{"usage on stderr, then flags", hdr + "usage: mangosim x [-v]\n       mangosim x -y\n  -v\n    \tverbose\n", "usage: mangosim x [-v]\n       mangosim x -y", true},
		{"usage on stdout, then a description", "exit 0\n--- stdout\nusage: mangosim x\n\nRuns x.\n--- stderr\n", "usage: mangosim x", true},
		{"blank lines before the usage", hdr + "\n\nusage: mangosim x\n", "usage: mangosim x", true},
		{"no file header", "usage: mangosim x\n", "usage: mangosim x", true},
		{"flag package header", hdr + "Usage of x:\n  -j int\n    \truns\n", "", true},
		{"flag package header, usage line lower down", hdr + "Usage of x:\n  -h\n    \tsee usage: mangosim x\n", "", true},
		{"flag package header of another flag set", hdr + "Usage of mangosim x:\n", "", false},
		{"flag package header of another command", hdr + "Usage of y:\n", "", false},
		{"flag package header without the colon", hdr + "Usage of x\n", "", false},
		{"flag package header with a trailing space", hdr + "Usage of x: \n", "", false},
		{"description before the usage", hdr + "Runs x.\nusage: mangosim x\n", "", false},
		{"usage of another command", hdr + "usage: mangosim y\n", "", false},
		{"exit code line malformed", "exit two\n--- stdout\n--- stderr\nusage: mangosim x\n", "", false},
		{"CRLF", "exit 2\r\n--- stdout\r\n--- stderr\r\nusage: mangosim x\r\n", "", false},
		{"file header only", hdr, "", false},
		{"blank lines only", hdr + "\n\n", "", false},
		{"empty golden", "", "", false},
	}
	for _, c := range cases {
		got, known := goldenUsage("x", c.golden)
		if j := strings.Join(got, "\n"); j != c.want || known != c.known {
			t.Errorf("%s: goldenUsage = %q, %t; want %q, %t", c.name, j, known, c.want, c.known)
		}
	}
}

// TestCLIUsageProblems shows that each kind of difference is reported, and
// that a page that matches is not.
func TestCLIUsageProblems(t *testing.T) {
	const hdr = "exit 2\n--- stdout\n--- stderr\n"
	goldens := map[string]string{
		"alpha": hdr + "usage: mangosim alpha [-v]\n       mangosim alpha -x\n  -v\n    \tverbose\n",
		"beta":  "exit 0\n--- stdout\nusage: mangosim beta\n\nRuns beta.\n--- stderr\n",
		"gamma": hdr + "Usage of gamma:\n  -j int\n    \truns\n",
		"delta": hdr,
		"eps":   hdr + "Runs eps.\n",
		"zeta":  "exit 2\r\n--- stdout\r\n--- stderr\r\nusage: mangosim zeta\r\n",
		"eta":   hdr + "Usage of mangosim eta:\n",
	}
	page := func(s ...string) string { return "# T\n\n" + strings.Join(s, "\n") }
	// sec is a command section with text before its flags: fenced blocks,
	// and nothing when text is empty.
	sec := func(cmd, text string) string {
		return "## mangosim " + cmd + "\n\nText.\n\n" + text + "Flags:\n\n- `-v`: x\n"
	}
	fence := func(lines ...string) string { return "```text\n" + strings.Join(lines, "\n") + "\n```\n" }
	const (
		usage = "usage: mangosim alpha [-v]"
		cont  = "       mangosim alpha -x"
	)
	// none is the problem of a section whose first text block has no usage line.
	none := "mangosim alpha: no `usage: mangosim alpha` line to match the golden's 2 usage lines (the first \"usage: mangosim alpha [-v]\"): the section "
	alpha := sec("alpha", fence(usage, cont))
	beta := sec("beta", fence("usage: mangosim beta", "", "go test -exec 'mangosim beta' ./..."))
	gamma := sec("gamma", fence("usage: mangosim gamma -out DIR"))
	cases := []struct {
		name string
		page string
		want []string // substrings, one per expected problem
	}{
		{"complete", page(alpha, beta, gamma), nil},
		{"CRLF page", strings.ReplaceAll(page(alpha, beta, gamma), "\n", "\r\n"), nil},
		{"golden prints no usage line: the synopsis is not compared", sec("gamma", fence("usage: mangosim gamma --anything at all")), nil},
		// A command with a golden but no section is cliProblems' to report.
		{"no section", page(beta, gamma), nil},
		{"first usage line, one word changed", sec("alpha", fence("usage: mangosim alpha [-w]", cont)), []string{`mangosim alpha: usage line 1 is "usage: mangosim alpha [-w]"; the golden's is "usage: mangosim alpha [-v]"`}},
		{"last usage line, one word changed", sec("alpha", fence(usage, "       mangosim alpha -y")), []string{`mangosim alpha: usage line 2 is "       mangosim alpha -y"; the golden's is "       mangosim alpha -x"`}},
		{"last usage line deleted", sec("alpha", fence(usage)), []string{`mangosim alpha: usage line 2 is missing from the page; the golden prints "       mangosim alpha -x"`}},
		{"trailing space on the first usage line", sec("alpha", fence(usage+" ", cont)), []string{`usage line 1 is "usage: mangosim alpha [-v] "; the golden's is "usage: mangosim alpha [-v]"`}},
		{"trailing space on the last usage line", sec("alpha", fence(usage, cont+" ")), []string{`usage line 2 is "       mangosim alpha -x "; the golden's is "       mangosim alpha -x"`}},
		{"trailing comment", sec("alpha", fence(usage+" # note", cont)), []string{`usage line 1 is "usage: mangosim alpha [-v] # note"`}},
		{"page line the golden lacks, last", sec("alpha", fence(usage, cont, "       mangosim alpha -y")), []string{`mangosim alpha: usage line 3 is "       mangosim alpha -y"; the golden prints 2 usage lines and no such line`}},
		{"page line the golden lacks, in the middle", sec("alpha", fence(usage, "       mangosim alpha -m", cont)), []string{`usage line 2 is "       mangosim alpha -m"; the golden's is "       mangosim alpha -x"`, `usage line 3 is "       mangosim alpha -x"; the golden prints 2 usage lines and no such line`}},
		{"blank line before the continuation", sec("alpha", fence(usage, "", cont)), []string{"mangosim alpha: usage line 2 is missing from the page"}},
		{"other line before the continuation", sec("alpha", fence(usage, "  -v", cont)), []string{"mangosim alpha: usage line 2 is missing from the page"}},
		{"no usage line in the block", sec("alpha", fence("Flags:", usage, cont)), []string{none + "opens its first ```text block with \"Flags:\""}},
		{"no text block", sec("alpha", ""), []string{none + "has no ```text block"}},
		{"empty text block", sec("alpha", "```text\n```\n"), []string{"the section opens its first ```text block with nothing: the block is empty"}},
		{"usage line only in the second text block", sec("alpha", fence("Flags:")+fence(usage, cont)), []string{none + "opens its first ```text block with \"Flags:\""}},
		{"shell block, then the text block", sec("alpha", "```sh\n"+usage+"\n```\n"+fence(usage, cont)), nil},
		{"usage text only in a shell block", sec("alpha", "```sh\n"+usage+"\n"+cont+"\n```\n"), []string{none + "has no ```text block"}},
		{"usage line of another command", sec("alpha", fence("usage: mangosim beta")), []string{none + "opens its first ```text block with \"usage: mangosim beta\""}},
		{"extension of the command word", sec("alpha", fence("usage: mangosim alphax")), []string{"the section opens its first ```text block with \"usage: mangosim alphax\""}},
		{"capitalised usage line", sec("alpha", fence("Usage: mangosim alpha [-v]", cont)), []string{"the section opens its first ```text block with \"Usage: mangosim alpha [-v]\""}},
		{"usage line not first", sec("alpha", fence("# how to run", usage, cont)), []string{"the section opens its first ```text block with \"# how to run\""}},
		{"golden with no content line", sec("delta", fence("usage: mangosim delta")), []string{"mangosim delta: the golden opens with no content line, neither `usage: mangosim delta` nor `Usage of delta:`: a shape this test does not read"}},
		{"golden opening with a description", sec("eps", fence("usage: mangosim eps")), []string{`mangosim eps: the golden opens with "Runs eps.", neither`}},
		{"CRLF golden", sec("zeta", fence("usage: mangosim zeta")), []string{`mangosim zeta: the golden opens with "exit 2\r", neither`}},
		{"header of another flag set", sec("eta", fence("usage: mangosim eta")), []string{`mangosim eta: the golden opens with "Usage of mangosim eta:", neither`}},
	}
	for _, c := range cases {
		got, err := cliUsageProblems(goldens, c.page)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if len(got) != len(c.want) {
			t.Errorf("%s: got %d problems %q, want %d", c.name, len(got), got, len(c.want))
			continue
		}
		for i, w := range c.want {
			if !strings.Contains(got[i], w) {
				t.Errorf("%s: problem %d is %q, want it to contain %q", c.name, i, got[i], w)
			}
		}
	}
	// A section whose fences Parse rejects is an error, never a pass.
	if _, err := cliUsageProblems(goldens, page(sec("alpha", "~~~text\n"+usage+"\n~~~\n"))); err == nil || !strings.Contains(err.Error(), "~~~ fences") {
		t.Errorf("a section fenced with ~~~: err = %v, want Parse's error", err)
	}
}
