package doccheck

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// The guide page parser and listing are test-only code: only the tests of
// this package reach them (the runner is TestDocCheckRunExamples), so they
// sit in a _test.go file, as the tree walk does in tree_test.go (Code of
// Code B3: the dead-code gate).

// GuideDir is where the guide pages live, relative to the module root. A
// page is a guide page because it is a regular file named `*.md` (lowercase)
// directly in this directory, not because a table lists it, so a new chapter
// needs no edit outside its own file. Nothing else may sit there
// (GuidePages), so no spelling of a page's name or path puts it outside the
// check.
const GuideDir = "docs/guide"

// guidePageExt is the one extension a guide page's name ends with.
const guidePageExt = ".md"

// A guide page declares how it runs in its own text, and the parser rejects
// every shape it does not recognise (R22: parse and reject before running
// anything). Line 1 is the header comment
//
//	<!-- doccheck: start=module|scratch [env] -->
//
// `start=module` runs the page's tagged blocks in a mirror of the module,
// `start=scratch` in a plain scratch dir; `env` (a bare word, once) marks a
// page whose blocks assume the overlay environment `eval "$(mangosim env)"`
// sets. Each untagged shell block (a block whose language is a shell
// spelling but is not `<sh|bash> doccheck`) must have the line
//
//	<!-- doccheck: not run: <reason> -->
//
// directly above its opening fence. A bare fence (no language) is an error:
// output and other non-commands are fenced `text`, so every block is marked
// as a command or as not one. A page may have no tagged block (its blocks
// are text, or shell with a not-run reason): the runner then has nothing to
// run for it. The tagged blocks of a page run as one shell session: what a
// block exports (the PATH of its install line, the overlay its `eval
// "$(mangosim env)"` sets) holds for the blocks after it, as in the shell a
// reader gives them to. The two comments are the only doccheck
// directives; a third
// kind, a second header, a not-run comment above a block that is not an
// untagged shell block, a line with any other spacing or a line ending other
// than LF, is an error, never ignored. Guide pages never use the allow-list
// of the five older pages.
const (
	guideHeaderOpen = "<!-- doccheck: "
	notRunPrefix    = "<!-- doccheck: not run:"
	commentClose    = " -->"
)

// Guide is one parsed guide page.
type Guide struct {
	// Page is the page's path relative to the module root.
	Page string
	// Start is "module" or "scratch".
	Start string
	// Env reports the `env` flag of the header.
	Env bool
	// Blocks are the page's fenced blocks, as Parse returns them.
	Blocks []Block
	// NotRun maps the Start line of an untagged shell block to the reason
	// its not-run comment gives.
	NotRun map[int]string
}

// Tagged returns the page's tagged blocks, in document order.
func (g Guide) Tagged() []Block {
	var out []Block
	for _, b := range g.Blocks {
		if b.Tagged() {
			out = append(out, b)
		}
	}
	return out
}

// guideStarts is the closed set of start values.
var guideStarts = []string{"module", "scratch"}

// parseGuideHeader parses line 1 of a guide page.
func parseGuideHeader(page, line string) (start string, env bool, err error) {
	bad := func(format string, a ...any) (string, bool, error) {
		return "", false, fmt.Errorf("%s:1: %s; a guide page's first line is `<!-- doccheck: start=module|scratch [env] -->`", page, fmt.Sprintf(format, a...))
	}
	if len(line) < len(guideHeaderOpen)+len(commentClose) ||
		!strings.HasPrefix(line, guideHeaderOpen) || !strings.HasSuffix(line, commentClose) {
		return bad("no doccheck header comment (exact spacing, nothing before or after it)")
	}
	for _, f := range strings.Split(line[len(guideHeaderOpen):len(line)-len(commentClose)], " ") {
		k, v, hasEq := strings.Cut(f, "=")
		switch {
		case f == "":
			return bad("empty field (extra space)")
		case k == "start" && !hasEq:
			return bad("`start` has no value")
		case k == "start":
			if start != "" {
				return bad("`start=` given twice")
			}
			if !slices.Contains(guideStarts, v) {
				return bad("start=%q is not one of %s", v, strings.Join(guideStarts, ", "))
			}
			start = v
		case f == "env":
			if env {
				return bad("`env` given twice")
			}
			env = true
		default:
			return bad("unknown key %q", f)
		}
	}
	if start == "" {
		return bad("no `start=` key")
	}
	return start, env, nil
}

// parseNotRun parses a `<!-- doccheck: not run: <reason> -->` line and
// returns its reason.
func parseNotRun(page string, no int, line string) (string, error) {
	bad := func(why string) (string, error) {
		return "", fmt.Errorf("%s:%d: %s; the form is `<!-- doccheck: not run: <reason> -->`", page, no, why)
	}
	if len(line) < len(notRunPrefix)+len(commentClose) ||
		!strings.HasPrefix(line, notRunPrefix) || !strings.HasSuffix(line, commentClose) {
		return bad("malformed doccheck comment")
	}
	mid := line[len(notRunPrefix) : len(line)-len(commentClose)]
	reason := strings.TrimPrefix(mid, " ")
	if mid == reason || reason == "" || strings.TrimSpace(reason) != reason || strings.Contains(reason, "-->") {
		return bad("the reason is empty, padded with extra space, or holds `-->`")
	}
	return reason, nil
}

// directiveLike reports whether a line outside every fenced block looks like
// an attempt at a doccheck directive, well formed or not.
func directiveLike(line string) bool {
	l := strings.ToLower(line)
	return strings.Contains(l, "doccheck") &&
		(strings.Contains(l, "<!--") || strings.Contains(l, "-->") || strings.Contains(l, "doccheck:"))
}

// ParseGuide parses one guide page: the header, the fenced blocks (with
// every rule of Parse) and the not-run comments. It returns the first
// violation, naming the page and line.
func ParseGuide(page string, src []byte) (Guide, error) {
	g := Guide{Page: page, NotRun: map[int]string{}}
	text := string(src)
	// One line-ending rule keeps the line numbers of this scan and of Parse
	// the same: LF only. CRLF would also leave a CR on every comment line.
	if i := strings.IndexByte(text, '\r'); i >= 0 {
		return g, fmt.Errorf("%s:%d: carriage return in a guide page; guide pages use LF line endings", page, 1+strings.Count(text[:i], "\n"))
	}
	lines := strings.Split(text, "\n")
	var err error
	if g.Start, g.Env, err = parseGuideHeader(page, lines[0]); err != nil {
		return g, err
	}
	if g.Blocks, err = Parse(page, src); err != nil {
		return g, err
	}
	for _, b := range g.Blocks {
		// The five older pages fence recorded output with a bare fence; a
		// guide page says `text` instead, so a command can never hide in a
		// block no rule marks.
		if b.Lang() == "" {
			return g, fmt.Errorf("%s:%d: bare fence (no language); a guide page names the language of every block: `text` for output and other non-commands, `sh` or `bash` for a command block (tagged `sh doccheck` to run it, or with a `<!-- doccheck: not run: <reason> -->` line directly above)", page, b.Start)
		}
	}
	inBlock := map[int]bool{} // 1-based lines of every fence and content line
	byStart := map[int]Block{}
	for _, b := range g.Blocks {
		byStart[b.Start] = b
		for no := b.Start; no <= b.Start+len(b.Lines)+1; no++ {
			inBlock[no] = true
		}
	}
	for i, line := range lines {
		no := i + 1
		if no == 1 || inBlock[no] || !directiveLike(line) {
			continue
		}
		reason, err := parseNotRun(page, no, line)
		if err != nil {
			return g, err
		}
		if b, ok := byStart[no+1]; !ok || !b.UntaggedShell() {
			return g, fmt.Errorf("%s:%d: not-run comment is not directly above an untagged shell block", page, no)
		}
		g.NotRun[no+1] = reason
	}
	for _, b := range g.Blocks {
		if _, ok := g.NotRun[b.Start]; b.UntaggedShell() && !ok {
			return g, fmt.Errorf("%s:%d: shell block is not tagged `sh doccheck` and has no `<!-- doccheck: not run: <reason> -->` line directly above it (first line: %q)",
				page, b.Start, b.FirstLine())
		}
	}
	return g, nil
}

// GuidePages returns the guide pages under root: every regular file whose
// name ends in guidePageExt, directly in GuideDir, as paths relative to root
// with forward slashes, sorted by name. A root with no such page returns
// none without an error. Anything else in that directory is an error that
// names each entry: a page under a subdirectory, with another extension or
// in another case would otherwise be silently not checked, and what is a
// page may not depend on how its name is spelled.
func GuidePages(root string) ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(root, filepath.FromSlash(GuideDir)))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("list %s: %w", GuideDir, err)
	}
	var pages, bad []string
	for _, e := range entries {
		rel := GuideDir + "/" + e.Name()
		switch {
		case e.IsDir():
			bad = append(bad, rel+"/")
		case !e.Type().IsRegular():
			bad = append(bad, rel+" (not a regular file)")
		case !strings.HasSuffix(e.Name(), guidePageExt):
			bad = append(bad, rel)
		default:
			pages = append(pages, rel)
		}
	}
	if len(bad) > 0 {
		return nil, fmt.Errorf("%s: only regular files named *%s (lowercase) are guide pages, and nothing else may sit there; move or rename %s", GuideDir, guidePageExt, strings.Join(bad, ", "))
	}
	// os.ReadDir lists by name, so the pages and the problems below are in
	// that order without a sort of their own.
	return pages, nil
}

// LoadGuidePages reads and parses every guide page under root. A page that
// cannot be read or parsed is one problem; the rest still load. No page at
// all is one problem too: nothing was checked, which on a tree that holds
// the chapters means docs/guide was renamed or removed.
func LoadGuidePages(root string) ([]Guide, []string) {
	names, err := GuidePages(root)
	if err != nil {
		return nil, []string{err.Error()}
	}
	if len(names) == 0 {
		return nil, []string{GuideDir + ": no guide page, so nothing was checked (is the directory renamed or removed?)"}
	}
	var guides []Guide
	var problems []string
	for _, name := range names {
		src, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(name)))
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s: %v", name, err))
			continue
		}
		g, err := ParseGuide(name, src)
		if err != nil {
			problems = append(problems, err.Error())
			continue
		}
		guides = append(guides, g)
	}
	return guides, problems
}
