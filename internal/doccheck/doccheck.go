// Package doccheck extracts fenced shell examples from the five user doc
// pages (README.md, docs/quickstart.md, docs/exec.md, docs/writing-tests.md,
// docs/demo.md) and checks that each one is either tagged for the run or
// listed as deliberately not run.
//
// The tag convention (C1): a fenced block whose info string is exactly
// `<shell lang> doccheck` — one word after the language sh or bash,
// nothing else — is a runnable example; internal/doccheck's test runs it
// with `bash -euo pipefail` in a scratch dir (README.md and
// docs/quickstart.md run in a scratch dir whose entry named by the page's
// own `cd <dir>` line is a link to a mirror of the module; docs/exec.md and docs/demo.md run in that
// mirror itself, docs/writing-tests.md in a plain scratch dir. A mirror links every entry of the
// module but mangosim-out and .mangosim (real directories of its own: mirrorOwn in docs_test.go), so no page writes into the module root). A block
// whose language is a shell spelling (sh, bash, shell, console, zsh,
// shell-session — matched case-insensitively) without the tag must have a
// row in the test's allow-list, with a reason; a block in another known
// language (go, text) or a bare fence is ignored. A bare fence is ignored
// because these pages use bare fences for recorded command *output* and
// file listings, which no machine can tell from a command by content: a
// shell *command* block must say so, so the test can see it. The same
// trade-off accepts a 4-space indented code block, which the parser also
// cannot see (it holds no fence marker); the pages use it only for such
// output and listings, never for a command.
//
// The parser fails closed on every shape it does not recognise: any line
// holding a fence marker (``` or ~~~) that is not a column-0 fence it
// handles — a blockquote or list-marker fence, an inline span, an indented
// fence, a fence of more than three backticks, fence text inside a block —
// is an error, as is a first info-string word outside the closed known set
// above, and so is an HTML code block: a line holding a `<pre` or `<code`
// tag renders as a code block that can declare a language of its own
// (`<pre lang="sh">`, `<code class="language-bash">`) and could hide a
// shell block from both rules. An unrecognised shape or language errors
// for exactly that reason.
//
// Guide pages (the `*.md` files directly under docs/guide/, parsed by the
// test file guide_page_test.go)
// do not use the allow-list or the page table: each declares its own start
// and its not-run blocks in comments, fences no bare block, and ParseGuide
// rejects any other shape.
package doccheck

import (
	"fmt"
	"sort"
	"strings"
)

// Block is one fenced code block of one page.
type Block struct {
	// Page is the page's path relative to the mangosim module root, as the
	// docs link them ("README.md", "docs/quickstart.md").
	Page string
	// Start is the 1-based line number of the opening fence.
	Start int
	// Lines are the block's content lines, \r stripped.
	Lines []string
	// Info is the opening fence's info string, \r and surrounding spaces
	// stripped; empty for a bare fence.
	Info string
}

// FirstLine returns the block's first content line, or "" if it is empty.
func (b Block) FirstLine() string {
	if len(b.Lines) == 0 {
		return ""
	}
	return b.Lines[0]
}

// Lang returns the info string's first word, the fenced block's language
// ("sh", "go", ...); empty for a bare fence.
func (b Block) Lang() string {
	fields := strings.Fields(b.Info)
	if len(fields) == 0 {
		return ""
	}
	return fields[0]
}

// Tagged reports whether the block is tagged for the run: the info string
// is exactly `<lang> doccheck` with the language sh or bash (matched
// case-insensitively, like every language here). Any other spelling (a
// prefix extension like `doccheckx`, a second word, another shell
// language, another language) is not the tag.
func (b Block) Tagged() bool {
	fields := strings.Fields(b.Info)
	return len(fields) == 2 && fields[1] == "doccheck" &&
		(strings.EqualFold(fields[0], "sh") || strings.EqualFold(fields[0], "bash"))
}

// shellLangs are the shell spellings the untagged rule covers, matched
// case-insensitively: a block in one of them without the tag must be
// allow-listed. These are the spellings a shell block can carry and still
// render as shell (the command-highlight names, plus zsh and
// shell-session).
var shellLangs = []string{"sh", "bash", "shell", "console", "zsh", "shell-session"}

// nonShellLangs are the non-shell languages the five pages fence with.
var nonShellLangs = []string{"go", "text"}

// knownLangList names the closed known set, for the error message.
var knownLangList = strings.Join(append(append([]string{}, shellLangs...), nonShellLangs...), ", ")

func langIn(list []string, lang string) bool {
	for _, l := range list {
		if strings.EqualFold(l, lang) {
			return true
		}
	}
	return false
}

// isShellLang reports whether lang (a first info-string word) is one of
// the shell spellings, case-insensitively.
func isShellLang(lang string) bool { return langIn(shellLangs, lang) }

// knownLang reports whether lang (a first info-string word) is in the
// closed known set: the shell spellings, the non-shell languages the pages
// use, or empty (a bare fence).
func knownLang(lang string) bool {
	return lang == "" || isShellLang(lang) || langIn(nonShellLangs, lang)
}

// UntaggedShell reports whether the block declares a shell language but
// carries no doccheck tag, so it needs an allow-list row.
func (b Block) UntaggedShell() bool {
	return !b.Tagged() && isShellLang(b.Lang())
}

// htmlCodeTag reports whether line holds an HTML code-block tag: `<pre`
// or `<code`, case-insensitively. It fails closed: a match counts as a tag
// unless the byte right after the tag name is an ASCII letter or digit
// (so a word that merely starts like a tag — `<prefix><key>`, `<codec>` —
// stays prose); the line's end counts as a tag. This covers everything the
// HTML tokenizer accepts after a tag name, including whitespace it
// normalises away (space, tab, newline, lone CR, form feed) plus `>` and
// `/`, so `<pre\rlang="sh">` or `<pre\flang="sh">` cannot slip through.
func htmlCodeTag(line string) bool {
	lower := strings.ToLower(line)
	for _, tag := range []string{"<pre", "<code"} {
		for i := 0; ; {
			j := strings.Index(lower[i:], tag)
			if j < 0 {
				break
			}
			i += j + len(tag)
			if i == len(lower) || !isASCIILetterOrDigit(lower[i]) {
				return true
			}
		}
	}
	return false
}

// isASCIILetterOrDigit reports whether b is an ASCII letter or digit: the
// only bytes that extend a tag name into a longer word rather than open or
// continue an HTML tag.
func isASCIILetterOrDigit(b byte) bool {
	return 'a' <= b && b <= 'z' || 'A' <= b && b <= 'Z' || '0' <= b && b <= '9'
}

// Parse splits a doc page into its fenced code blocks. Only the fence
// shapes the parser handles count, and all of them sit at column 0: an
// opening fence is a line starting with exactly three backticks whose info
// string holds no backtick and whose first word is a known language (or is
// empty, a bare fence); a closing fence is a line that is ``` and nothing
// but whitespace. Every other line that holds a fence marker (``` or ~~~)
// fails closed with the page and the line number — a blockquote or
// list-marker fence, an inline span, an indented fence, a fence of more
// than three backticks, fence text inside a block — and so does any line
// holding an HTML code-block tag (a `<pre` or `<code` tag), because a
// shape the parser does not recognise could hide a shell block from both
// rules.
func Parse(page string, src []byte) ([]Block, error) {
	var blocks []Block
	var cur *Block
	// CommonMark line endings: CRLF stays one ending, a lone CR is one
	// too, so a lone-CR page is split into lines like any other page
	// (before this, a lone-CR page was one line and `<pre\r>` rode inside
	// a prose line the fence rules never saw).
	lines := strings.Split(strings.ReplaceAll(
		strings.ReplaceAll(string(src), "\r\n", "\n"), "\r", "\n"), "\n")
	for i, line := range lines {
		no := i + 1
		if htmlCodeTag(line) {
			return nil, fmt.Errorf("%s:%d: HTML code block (<pre> or <code>) is not recognised here; the doc pages fence with ```", page, no)
		}
		if !strings.Contains(line, "```") && !strings.Contains(line, "~~~") {
			if cur != nil {
				cur.Lines = append(cur.Lines, line)
			}
			continue
		}
		if strings.Contains(line, "~~~") {
			return nil, fmt.Errorf("%s:%d: ~~~ fences are not recognised here; use ```", page, no)
		}
		if !strings.HasPrefix(line, "```") {
			return nil, fmt.Errorf("%s:%d: line holds a fence marker but is not a fence at column 0 (a blockquote, list marker, indent or inline fence); the doc pages fence at column 0", page, no)
		}
		rest := line[3:]
		if strings.Contains(rest, "`") {
			return nil, fmt.Errorf("%s:%d: fence of more than three backticks, or a backtick in the info string; the doc pages fence with exactly three", page, no)
		}
		if cur == nil {
			info := strings.TrimSpace(rest)
			lang := ""
			if fields := strings.Fields(info); len(fields) > 0 {
				lang = fields[0]
			}
			if !knownLang(lang) {
				return nil, fmt.Errorf("%s:%d: unknown fence language %q; known here: %s (or a bare fence)", page, no, lang, knownLangList)
			}
			cur = &Block{Page: page, Start: no, Info: info}
			continue
		}
		if strings.TrimSpace(rest) != "" {
			return nil, fmt.Errorf("%s:%d: fence line inside a block that is not a bare closing fence", page, no)
		}
		if cur.Tagged() && len(cur.Lines) == 0 {
			return nil, fmt.Errorf("%s:%d: tagged block is empty", page, cur.Start)
		}
		blocks = append(blocks, *cur)
		cur = nil
	}
	if cur != nil {
		return nil, fmt.Errorf("%s:%d: unterminated fenced block", page, cur.Start)
	}
	return blocks, nil
}

// Rule is one allow-list row: a shell block on Page whose first content
// line is FirstLine is deliberately not run, for Reason.
type Rule struct {
	// Page is the page's path relative to the mangosim module root.
	Page string
	// FirstLine is the block's first content line, matched exactly.
	FirstLine string
	// Reason is why the block is not run (shown when the row goes stale).
	Reason string
}

// Check applies the tag and allow-list rules to already parsed pages and
// returns one problem per violation: an untagged shell block without a row,
// or a row that matches no block (a stale row would silently retire a
// rule). It does not run anything.
func Check(pages map[string][]Block, allow []Rule) []string {
	var problems []string
	matched := make([]bool, len(allow))
	for _, blocks := range pages {
		for _, b := range blocks {
			if !b.UntaggedShell() {
				continue
			}
			found := false
			for i, r := range allow {
				if r.Page == b.Page && r.FirstLine == b.FirstLine() {
					matched[i] = true
					found = true
					break
				}
			}
			if !found {
				problems = append(problems, fmt.Sprintf(
					"%s:%d: shell block is not tagged `sh doccheck` and not allow-listed (first line: %q)",
					b.Page, b.Start, b.FirstLine()))
			}
		}
	}
	for i, r := range allow {
		if !matched[i] {
			problems = append(problems, fmt.Sprintf(
				"stale allow-list row: no block in %s starts %q (reason was: %s)", r.Page, r.FirstLine, r.Reason))
		}
	}
	sort.Strings(problems)
	return problems
}
