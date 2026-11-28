package doccheck

import (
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
