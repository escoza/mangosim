package doccheck

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"
)

// moduleRoot is the mangosim module root this test file sits in.
func moduleRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	return filepath.Dir(filepath.Dir(filepath.Dir(file)))
}

// docPages are the five user pages the test keeps honest, with the
// directory a page's tagged blocks start in:
//   - "module": a mirror of the module itself, never the module root (every
//     run in the checkout shares its mangosim-out/); the page assumes cwd is the module
//     directory (README.md and docs/quickstart.md say "in the directory that
//     holds go.mod" and install mangosim from there; docs/exec.md says where its commands ran; docs/demo.md says
//     every command runs there with mangosim already installed, so it
//     uses the runner's prebuilt mangosim; mangosimEnv stays off because its
//     act 1 builds natively, and the one block that needs the overlay
//     runs its own `eval "$(mangosim env)"`).
//   - "scratch": a plain scratch dir; the page builds its own module there.
var docPages = []docPage{
	{"README.md", "module", false, true, false},
	{"docs/quickstart.md", "module", false, true, false},
	{"docs/exec.md", "module", true, false, false},
	{"docs/writing-tests.md", "scratch", false, false, false},
	{"docs/demo.md", "module", false, false, false},
}

// docPage is how one page runs.
type docPage struct {
	name  string
	start string
	// mangosimEnv marks a page whose examples assume the overlay environment
	// its first block sets with `eval "$(mangosim env)"` (docs/exec.md). The
	// runner evaluates it once into the page's session environment.
	mangosimEnv bool
	// install marks a page whose first tagged block installs mangosim itself
	// with `go install ./cmd/mangosim` (README.md, docs/quickstart.md). Such a
	// page runs with a scratch GOPATH and no prebuilt mangosim on PATH, so the
	// doc's own install line is what puts mangosim where the run finds it and
	// nothing outside the scratch dir is written (see installPageEnv).
	install bool
	// guide marks a guide page (docs/guide/, parsed by ParseGuide), which may
	// have no tagged block: ParseGuide has then seen that its blocks are text
	// or shell with a not-run reason, and the runner skips the page. Its
	// tagged blocks run as one shell session (runBlocks). The five older
	// pages have no such parser and must keep a tagged block, or their
	// examples stopped being run unnoticed.
	guide bool
}

// guideDocPage is how a guide page runs, read from its own header: guide
// pages never install mangosim, they use the runner's prebuilt one.
func guideDocPage(g Guide) docPage {
	return docPage{name: g.Page, start: g.Start, mangosimEnv: g.Env, guide: true}
}

// docAllowList is the allow-list of shell blocks that are deliberately not
// run: one row per block, matched by page and exact first content line. A
// row that matches no block is itself a failure (see Check), so a removed
// or reworded block must retire its row in the same change.
var docAllowList = []Rule{
	// README.md: the crash path's run shows the example store's planted
	// missing fsync being caught, so it exits 1 by design; the replay after
	// it reads that run's output and fails again by design.
	{"README.md", `MANGOSIM_DEMO_BUG=nosync MANGOSIM_SEEDS=1:50 go test -count=1 -timeout 0 -exec "mangosim exec" ./examples/crashkv`,
		"exits 1 by design: it catches the planted missing fsync of examples/crashkv"},
	{"README.md", "mangosim replay mangosim-out/exec/go.escoza.com/mangosim/examples/crashkv/TestCrashKV/1/trace.txt",
		"replays the trace of the allow-listed run above, which alone produces it, and fails again by design"},
	// quickstart.md: the demo-bug run shows the planted bug being found, so
	// it exits 1 by design; the blocks after it read that run's output.
	{"docs/quickstart.md", "MANGOSIM_DEMO_BUG=1 mangosim test ./examples/httpretry -seeds 1:50 -j 2",
		"exits 1 by design: the run demonstrates the planted bug being found"},
	{"docs/quickstart.md", "cd /home/you/mangosim && MANGOSIM_REPLAY=/home/you/mangosim/mangosim-out/httpretry-buggy/fail/4/trace.txt go test ./examples/httpretry -run '^TestIdempotencyDemoBug$' -count=1",
		"a placeholder checkout path: the reader copies the replay line of their own run"},
	{"docs/quickstart.md", "mangosim view mangosim-out/httpretry-buggy/fail/4/trace.txt",
		"needs the demo-bug run's output directory, which only the allow-listed run above produces"},
	{"docs/quickstart.md", `eval "$(mangosim env)"`,
		"runs ./yourpkg, which stands for a package of the reader's own module"},
	// exec.md: the generic ./... line is the reader's own module; the
	// 200-seed run exits 1 by design (it finds the flaky bug), and the
	// replay reads that run's output.
	{"docs/exec.md", "mangosim check ./...",
		"the block starts with the check and then runs go test over ./..., which stand for the reader's own module; in this one, ./... is every mangosim package, a far longer run than the page's one-package example below"},
	{"docs/exec.md", "MANGOSIM_SEEDS=1:200 go test -count=1 -timeout 0 -exec 'mangosim exec' -run '^TestFetch$' ./examples/flaky",
		"exits 1 by design: it finds the planted flaky bug in examples/flaky"},
	{"docs/exec.md", "mangosim replay mangosim-out/exec/go.escoza.com/mangosim/examples/flaky/TestFetch/91/trace.txt",
		"replays the trace of the allow-listed run above, which alone produces it"},
	// writing-tests.md: every mangosim test block needs the tutorial's own
	// module, which the page shows as file contents, not as commands; most
	// of the runs also exit 1 by design (they find the planted bugs).
	{"docs/writing-tests.md", "mangosim test . -seeds 1:30 -j 2",
		"needs the tutorial module, which the page shows as file contents, not commands; exits 1 by design"},
	{"docs/writing-tests.md", `mangosim test . -run '^TestCounter$' -seeds 7:7`,
		"needs the tutorial module, which the page shows as file contents, not commands"},
	{"docs/writing-tests.md", "mangosim test . -run TestReplicatedPartitionsOnly -seeds 1:100 -j 2",
		"needs the tutorial module, which the page shows as file contents, not commands"},
	{"docs/writing-tests.md", `mangosim test . -run 'TestReplicated$' -seeds 1:100 -j 2`,
		"needs the tutorial module, which the page shows as file contents, not commands; exits 1 by design"},
	{"docs/writing-tests.md", `mangosim test . -run 'TestReplicated$/fixed' -seeds 1:100 -j 2`,
		"needs the tutorial module, which the page shows as file contents, not commands"},
	{"docs/writing-tests.md", "mangosim test . -run 'TestReplicated$/fixed' -seeds 1:100     # only the fixed variant",
		"needs the tutorial module, which the page shows as file contents, not commands"},
	{"docs/writing-tests.md", `grep -n "c2-pay-1" mangosim-out/httpretry-buggy/fail/4/trace.txt`,
		"reads the output of the quickstart's demo-bug run, which exits 1 by design and is not run"},
}

// TestDocCheckPages parses the five real pages and applies the tag and
// allow-list rules without running anything: fast, so it stays in the unit
// gate. A new shell block must either carry the `sh doccheck` tag or add a
// row to docAllowList, or this fails.
func TestDocCheckPages(t *testing.T) {
	root := moduleRoot(t)
	pages := map[string][]Block{}
	tagged := map[string]int{}
	for _, p := range docPages {
		src, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(p.name)))
		if err != nil {
			t.Fatalf("read %s: %v", p.name, err)
		}
		blocks, err := Parse(p.name, src)
		if err != nil {
			t.Fatalf("parse %s: %v", p.name, err)
		}
		for _, b := range blocks {
			if b.Tagged() {
				tagged[p.name]++
			}
		}
		pages[p.name] = blocks
	}
	for _, p := range docPages {
		if tagged[p.name] == 0 {
			t.Errorf("%s: no block is tagged `sh doccheck`; the page's runnable examples are not covered", p.name)
		}
	}
	for _, problem := range Check(pages, docAllowList) {
		t.Error(problem)
	}
}

// TestDocCheckOverlayCheckLine pins the README install block's overlay
// check. The block evals `mangosim env`, and under `bash -euo pipefail` a
// failed command substitution inside `eval ""` is lost: eval of the empty
// string exits 0, so a broken eval (`mangosim envx`, a renamed subcommand)
// would pass the block and the page would go on without the overlay. A line
// of the same block after the eval therefore asserts the overlay, and fails
// the block when it is off. This test fails closed on every way to lose
// that line: no tagged block evals mangosim env, the check moved above the
// eval, dropped, or reworded. (That a check line present and correct also
// fails a broken eval is TestDocCheckRunExamples's README run, the mutant
// `eval "$(mangosim envx)"` in the PR's table.)
func TestDocCheckOverlayCheckLine(t *testing.T) {
	src, err := os.ReadFile(filepath.Join(moduleRoot(t), "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	blocks, err := Parse("README.md", src)
	if err != nil {
		t.Fatal(err)
	}
	eval, evalAt := -1, -1
	for i, b := range blocks {
		if !b.Tagged() {
			continue
		}
		for j, l := range b.Lines {
			if strings.HasPrefix(l, `eval "$(mangosim env`) {
				eval, evalAt = i, j
				break
			}
		}
	}
	if eval < 0 {
		t.Fatalf("README.md: no tagged block evals %q: the page's overlay line is gone or unchecked by this pin", `eval "$(mangosim env)"`)
	}
	b := blocks[eval]
	const check = `test "$(go env GOOS) $(go env GOARCH)" = "wasip1 wasm"`
	for _, l := range b.Lines[evalAt+1:] {
		if l == check {
			return
		}
	}
	t.Errorf("README.md:%d: the block that evals %q has no overlay check after it: add %q, so a broken eval fails the block instead of eval'ing the empty string", b.Start, `eval "$(mangosim env)"`, check)
}

// TestDocCheckParse is the malformed-shape table for the fence parser.
// CRLF stays one line ending and a lone CR is one too; every shape here
// fails closed, so it can never hide a shell block from the tag or
// allow-list rules — including an HTML code-block tag (`<pre`/`<code`),
// which fails closed after the tag name: anything but an ASCII letter or
// digit (the line's end included) is a tag, while a word that merely
// starts like one (`<prefix>`, `<codec>`, `pre`, `precode`) must stay
// prose. TestDocCheckHTMLBytes pins that predicate over every ASCII byte.
func TestDocCheckParse(t *testing.T) {
	tests := []struct {
		name    string
		src     string
		wantErr string // "" = parses
		want    string // "" = an error is expected; "tag", "shell", "other" once parsed
	}{
		{"tagged block", "```sh doccheck\necho hi\n```\n", "", "tag"},
		{"tagged block uppercase lang", "```SH doccheck\necho hi\n```\n", "", "tag"},
		{"tagged block title-case lang", "```Bash doccheck\necho hi\n```\n", "", "tag"},
		{"unterminated fence", "```sh doccheck\necho hi\n", "unterminated fenced block", ""},
		{"tilde fence", "~~~sh doccheck\necho hi\n~~~\n", "~~~ fences are not recognised", ""},
		{"tilde fence inline", "text ~~~ more\n", "~~~ fences are not recognised", ""},
		{"tagged block with CRLF", "```sh doccheck\r\necho hi\r\n```\r\n", "", "tag"},
		{"tag with trailing space", "```sh doccheck \necho hi\n```\n", "", "tag"},
		{"doccheckx prefix extension", "```sh doccheckx\necho hi\n```\n", "", "shell"},
		{"info string with two tags", "```sh doccheck doccheck\necho hi\n```\n", "", "shell"},
		{"tag with trailing comment", "```sh doccheck # why not\necho hi\n```\n", "", "shell"},
		{"empty tagged block", "```sh doccheck\n```\n", "tagged block is empty", ""},
		{"block indented in a list item", "  ```sh doccheck\necho hi\n  ```\n", "not a fence at column 0", ""},
		{"fence in a blockquote", "> ```sh\n> rm -rf mangosim-out\n> ```\n", "not a fence at column 0", ""},
		{"fence after a list marker", "- ```sh\necho hi\n  ```\n", "not a fence at column 0", ""},
		{"inline fence in prose", "run ```sh like this\n", "not a fence at column 0", ""},
		{"four-backtick fence", "````sh\necho hi\n````\n", "more than three backticks", ""},
		{"four-backtick fence closed by three", "````sh\necho hi\n```\n", "more than three backticks", ""},
		{"closing fence with text", "```sh doccheck\necho hi\n``` tail\n", "not a bare closing fence", ""},
		{"fence opener inside a block", "```sh doccheck\necho hi\n```sh\necho again\n```\n", "not a bare closing fence", ""},
		{"unknown language", "```python\nprint(1)\n```\n", "unknown fence language \"python\"", ""},
		{"unknown language uppercase", "```Python\nprint(1)\n```\n", "unknown fence language \"Python\"", ""},
		{"HTML pre block with a language", "<pre lang=\"sh\">\nrm -rf mangosim-out\n</pre>\n", "HTML code block", ""},
		{"HTML pre with a code child", "<pre><code class=\"language-bash\">rm -rf mangosim-out\n</code></pre>\n", "HTML code block", ""},
		{"HTML code tag alone", "<code class=\"language-bash\">rm -rf mangosim-out</code>\n", "HTML code block", ""},
		{"HTML pre tag uppercase", "<PRE LANG=\"SH\">\nrm -rf mangosim-out\n</PRE>\n", "HTML code block", ""},
		{"HTML pre with a slash close", "<pre/>rm -rf mangosim-out\n\n```sh doccheck\necho hi\n```\n", "HTML code block", ""},
		{"HTML pre tag with an angle close", "<pre>rm -rf mangosim-out\n\n```sh doccheck\necho hi\n```\n", "HTML code block", ""},
		{"a digit after the tag name is prose, not a tag", "<pre9 lang=\"sh\">\nrm -rf mangosim-out\n</pre9>\n\n```sh doccheck\necho hi\n```\n", "", "tag"},
		{"HTML pre at end of line", "intro\n<pre\nrm -rf mangosim-out\n</pre>\n", "HTML code block", ""},
		{"HTML pre at end of file", "intro\n<pre", "HTML code block", ""},
		{"HTML code at end of line", "<code\nrm -rf mangosim-out\n</code>\n", "HTML code block", ""},
		{"HTML code at end of file", "<code", "HTML code block", ""},
		// The review's four probe shapes, verbatim: a lone-CR page, a
		// lone CR after `<pre`, a lone CR after `<code`, a form feed
		// after `<pre`. The HTML tokenizer reads CR (normalised to LF)
		// and FF as whitespace after a tag name, so each of these
		// renders as a raw `<pre>`/`<code>` block.
		{"lone-CR pre page", "<pre\rlang=\"sh\">\rrm -rf mangosim-out\r</pre>\r", "HTML code block", ""},
		{"lone CR after pre mid-page", "intro\n\n<pre\r>rm -rf mangosim-out\n</pre>\n", "HTML code block", ""},
		{"lone CR after code", "<code\rclass=\"language-bash\">rm -rf mangosim-out</code>", "HTML code block", ""},
		{"form feed after pre", "<pre\flang=\"sh\">\nrm -rf mangosim-out\n</pre>\n", "HTML code block", ""},
		{"a word that merely starts like a tag is prose", "sim.AtMostOnce(\"<prefix><key>\")\n\n```sh doccheck\necho hi\n```\n", "", "tag"},
		{"a word that merely starts like code is prose", "<codec> listing:\n\n```sh doccheck\necho hi\n```\n", "", "tag"},
		{"prose naming pre is not an HTML block", "run the `pre` step below\n\n```sh doccheck\necho hi\n```\n", "", "tag"},
		{"the word precode is not an HTML block", "the precode listing:\n\n```sh doccheck\necho hi\n```\n", "", "tag"},
		{"a lone-CR page parses like its LF twin", "intro\r\r```sh doccheck\r\necho hi\r```\r", "", "tag"},
		{"go block parses", "```go\nfmt.Println()\n```\n", "", "other"},
		{"text block parses", "```text\nsome listing\n```\n", "", "other"},
		{"bare fence parses", "```\nsome output\n```\n", "", "other"},
	}
	for _, tt := range tests {
		blocks, err := Parse(tt.name, []byte(tt.src))
		if tt.wantErr != "" {
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("%s: Parse error = %v, want it to contain %q", tt.name, err, tt.wantErr)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: Parse: %v", tt.name, err)
			continue
		}
		tagged, untagged := blocks[0].Tagged(), blocks[0].UntaggedShell()
		switch tt.want {
		case "tag":
			if !tagged || untagged {
				t.Errorf("%s: Tagged() = %v, UntaggedShell() = %v, want tagged only", tt.name, tagged, untagged)
			}
		case "shell":
			if tagged || !untagged {
				t.Errorf("%s: Tagged() = %v, UntaggedShell() = %v, want untagged shell", tt.name, tagged, untagged)
			}
		case "other":
			if tagged || untagged {
				t.Errorf("%s: Tagged() = %v, UntaggedShell() = %v, want neither", tt.name, tagged, untagged)
			}
		default:
			t.Errorf("%s: bad want %q", tt.name, tt.want)
		}
	}
}

// tagNameBytes is the set of bytes that extend a tag name after `<pre` or
// `<code` into a longer word, stated here as a literal so the property
// below does not take its oracle from the predicate under test: exactly
// the ASCII letters and digits.
const tagNameBytes = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"

// TestDocCheckHTMLBytes pins the HTML tag predicate's boundary over every
// byte 0x00-0xff: after `<pre` or `<code` in lower, upper or mixed case, a
// byte b is a tag (Parse errors) if and only if b is not in tagNameBytes.
// A byte of \n or \r is a line ending, so it puts `<pre` at the end of its
// line, which is a tag too; the predicate is checked through the real
// Parse, so a line ending counts. It also pins that the CRLF and lone-CR
// twins of an LF page parse to exactly the LF page's blocks, and that an
// error page's twins fail with the LF page's error text, line included.
func TestDocCheckHTMLBytes(t *testing.T) {
	if len(tagNameBytes) != 62 {
		t.Fatalf("tagNameBytes holds %d bytes, want the 62 ASCII letters and digits", len(tagNameBytes))
	}
	for _, tag := range []string{"<pre", "<PRE", "<Pre", "<code", "<CODE", "<cOdE"} {
		prose := 0
		for b := 0; b <= 0xff; b++ {
			src := tag + string([]byte{byte(b)}) + ">\n\n```sh doccheck\necho hi\n```\n"
			_, err := Parse("prop", []byte(src))
			if strings.IndexByte(tagNameBytes, byte(b)) >= 0 {
				prose++
				if err != nil {
					t.Errorf("after %q, byte %#02x: Parse: %v, want prose (a letter or digit extends the tag name)", tag, b, err)
				}
				continue
			}
			if err == nil || !strings.Contains(err.Error(), "HTML code block") {
				t.Errorf("after %q, byte %#02x: Parse error = %v, want the HTML code block error", tag, b, err)
			}
		}
		if prose != 62 {
			t.Errorf("after %q: %d prose bytes, want 62", tag, prose)
		}
	}
	twins := map[string]func(string) string{
		"CRLF":    func(s string) string { return strings.ReplaceAll(s, "\n", "\r\n") },
		"lone-CR": func(s string) string { return strings.ReplaceAll(s, "\n", "\r") },
	}
	page := "intro\n\n```sh doccheck\necho hi\n\necho bye\n```\n\n```go\nx := 1\n```\n\n```\nout\n```\n"
	want, err := Parse("page.md", []byte(page))
	if err != nil || len(want) != 3 {
		t.Fatalf("Parse(LF page) = %d blocks, %v; want 3 blocks", len(want), err)
	}
	errPage := "a\n\n```sh doccheck\necho hi\n```\n<pre>\n"
	_, wantErr := Parse("page.md", []byte(errPage))
	if wantErr == nil || !strings.Contains(wantErr.Error(), "page.md:6:") {
		t.Fatalf("Parse(LF error page) error = %v, want an error at page.md:6", wantErr)
	}
	for name, twin := range twins {
		got, err := Parse("page.md", []byte(twin(page)))
		if err != nil {
			t.Errorf("Parse(%s twin): %v", name, err)
		} else if !reflect.DeepEqual(got, want) {
			t.Errorf("%s twin blocks = %+v, want the LF page's %+v", name, got, want)
		}
		_, gotErr := Parse("page.md", []byte(twin(errPage)))
		if gotErr == nil || gotErr.Error() != wantErr.Error() {
			t.Errorf("%s twin of the error page: error = %v, want %q", name, gotErr, wantErr)
		}
	}
}

// TestDocCheckPolicy pins the tag and allow-list rules over parsed blocks:
// which shape needs a row, which is ignored, and when a row is stale.
func TestDocCheckPolicy(t *testing.T) {
	untaggedMsg := func(page string, start int, first string) string {
		return fmt.Sprintf("%s:%d: shell block is not tagged `sh doccheck` and not allow-listed (first line: %q)",
			page, start, first)
	}
	tests := []struct {
		name  string
		pages map[string][]Block
		allow []Rule
		want  []string
	}{
		{
			name:  "untagged shell block fails",
			pages: map[string][]Block{"p.md": {{Page: "p.md", Start: 3, Info: "sh", Lines: []string{"mangosim test ."}}}},
			want:  []string{untaggedMsg("p.md", 3, "mangosim test .")},
		},
		{
			name:  "untagged shell block with a matching row passes",
			pages: map[string][]Block{"p.md": {{Page: "p.md", Start: 3, Info: "bash", Lines: []string{"mangosim test ."}}}},
			allow: []Rule{{"p.md", "mangosim test .", "illustrative"}},
		},
		{
			name:  "bare fence ignored",
			pages: map[string][]Block{"p.md": {{Page: "p.md", Start: 3, Lines: []string{"mangosim test ."}}}},
		},
		{
			name:  "go block ignored",
			pages: map[string][]Block{"p.md": {{Page: "p.md", Start: 3, Info: "go", Lines: []string{"fmt.Println()"}}}},
		},
		{
			name:  "doccheckx is not the tag, so it needs a row",
			pages: map[string][]Block{"p.md": {{Page: "p.md", Start: 3, Info: "sh doccheckx", Lines: []string{"echo hi"}}}},
			want:  []string{untaggedMsg("p.md", 3, "echo hi")},
		},
		{
			name:  "stale row fails",
			pages: map[string][]Block{"p.md": {{Page: "p.md", Start: 3, Info: "sh doccheck", Lines: []string{"echo hi"}}}},
			allow: []Rule{{"p.md", "gone command", "was illustrative"}},
			want:  []string{`stale allow-list row: no block in p.md starts "gone command" (reason was: was illustrative)`},
		},
		{
			name:  "row for another page is stale",
			pages: map[string][]Block{"p.md": {{Page: "p.md", Start: 3, Info: "sh", Lines: []string{"mangosim test ."}}}},
			allow: []Rule{{"other.md", "mangosim test .", "illustrative"}},
			want: []string{untaggedMsg("p.md", 3, "mangosim test ."),
				`stale allow-list row: no block in other.md starts "mangosim test ." (reason was: illustrative)`},
		},
	}
	for _, tt := range tests {
		got := Check(tt.pages, tt.allow)
		if !reflect.DeepEqual(got, tt.want) {
			t.Errorf("%s: Check = %q, want %q", tt.name, got, tt.want)
		}
	}
}

// pinShellLangs is the shell spellings the language table pins, stated
// independently of the production list: a table that iterated shellLangs
// itself would not notice a member renamed or dropped inside it.
var pinShellLangs = []string{"sh", "bash", "shell", "console", "zsh", "shell-session"}

// TestDocCheckLangTable is the language table: every shell spelling in
// every case variant the rule accepts (matching is case-insensitive, so
// the three variants here stand for any casing) × {tagged, untagged,
// allow-listed}, plus a non-shell language with the tag word, which must
// not count as the tag. Each row goes through the real Parse + Check path
// on a fixture page.
func TestDocCheckLangTable(t *testing.T) {
	sorted := func(l []string) []string { c := append([]string{}, l...); sort.Strings(c); return c }
	if !reflect.DeepEqual(sorted(shellLangs), sorted(pinShellLangs)) {
		t.Fatalf("shellLangs = %v, want the pinned set %v", shellLangs, pinShellLangs)
	}
	upper := func(s string) string { return strings.ToUpper(s[:1]) + s[1:] }
	variants := map[string]func(string) string{
		"lower": func(s string) string { return s },
		"UPPER": strings.ToUpper,
		"Title": upper,
	}
	for _, lang := range pinShellLangs {
		isTagLang := strings.EqualFold(lang, "sh") || strings.EqualFold(lang, "bash")
		for caseName, f := range variants {
			sp := f(lang)
			// tagged: `<spelling> doccheck` — the tag only for sh and bash;
			// any other shell spelling with the tag word still needs a row.
			blocks, err := Parse("p.md", []byte("```"+sp+" doccheck\necho hi\n```\n"))
			if err != nil {
				t.Fatalf("%s %s: Parse: %v", sp, caseName, err)
			}
			b := blocks[0]
			if b.Tagged() != isTagLang {
				t.Errorf("%s %s: Tagged() = %v, want %v", sp, caseName, b.Tagged(), isTagLang)
			}
			got := Check(map[string][]Block{"p.md": blocks}, nil)
			if isTagLang && len(got) != 0 {
				t.Errorf("%s %s: tagged block: Check = %q, want none", sp, caseName, got)
			}
			if !isTagLang && len(got) != 1 {
				t.Errorf("%s %s: tag word on another shell language: Check = %q, want the untagged problem", sp, caseName, got)
			}
			// untagged: needs a row; with one it passes.
			blocks, err = Parse("p.md", []byte("```"+sp+"\necho hi\n```\n"))
			if err != nil {
				t.Fatalf("%s %s: Parse: %v", sp, caseName, err)
			}
			if blocks[0].Tagged() {
				t.Errorf("%s %s: untagged block: Tagged() = true", sp, caseName)
			}
			if got := Check(map[string][]Block{"p.md": blocks}, nil); len(got) != 1 {
				t.Errorf("%s %s: untagged without a row: Check = %q, want the untagged problem", sp, caseName, got)
			}
			allow := []Rule{{"p.md", "echo hi", "illustrative"}}
			if got := Check(map[string][]Block{"p.md": blocks}, allow); len(got) != 0 {
				t.Errorf("%s %s: untagged with a row: Check = %q, want none", sp, caseName, got)
			}
		}
	}
	// A non-shell language with the tag word is not the tag and is not a
	// shell block: it is ignored, never run as shell.
	for _, sp := range []string{"go", "GO", "Go"} {
		blocks, err := Parse("p.md", []byte("```"+sp+" doccheck\nfmt.Println()\n```\n"))
		if err != nil {
			t.Fatalf("%s: Parse: %v", sp, err)
		}
		if blocks[0].Tagged() || blocks[0].UntaggedShell() {
			t.Errorf("%s doccheck: Tagged() = %v, UntaggedShell() = %v, want neither", sp, blocks[0].Tagged(), blocks[0].UntaggedShell())
		}
		if got := Check(map[string][]Block{"p.md": blocks}, nil); len(got) != 0 {
			t.Errorf("%s doccheck: Check = %q, want none", sp, got)
		}
	}
}

// runBlocks runs tagged blocks in order, one bash process each, all with
// the same environment, tracking the working directory across blocks (a
// block may `cd`; the `pwd` after the block records where it left the
// session). Each block runs with `bash -euo pipefail` under a wall-clock
// timeout: the first failure is returned as an error naming the page, the
// block's first line number and the last lines of its output, and stops
// the page.
// runBlocks runs a page's tagged blocks in document order, each in its own
// `bash -euo pipefail`, in the working directory the block before left (its
// last `cd` holds). With session, the environment holds too: what a block
// exports (the PATH of its install line, the overlay its `eval "$(mangosim
// env)"` sets) is the environment of the block after it, as in the one shell
// a reader gives the page's commands to. A guide page runs as a session; the
// five older pages do not (docs/exec.md gets its overlay from the runner and
// docs/demo.md from the one block that evals it, for that block only).
func runBlocks(page string, blocks []Block, startDir, scratch string, env []string, timeout time.Duration, session bool) error {
	cwd := startDir
	pwdFile := filepath.Join(scratch, "pwd")
	envFile := filepath.Join(scratch, "env") // written only in a session
	for _, b := range blocks {
		// A block that exits before the pwd line never writes it; drop any
		// previous block's pwd file so a stale cwd cannot carry over, and
		// let the missing file fail the block below instead. The env file is
		// dropped for the same reason: it is written after the pwd line.
		if err := os.Remove(pwdFile); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("%s:%d: remove pwd file: %w", page, b.Start, err)
		}
		script := strings.Join(b.Lines, "\n") + "\npwd > " + pwdFile + "\n"
		if session {
			if err := os.Remove(envFile); err != nil && !os.IsNotExist(err) {
				return fmt.Errorf("%s:%d: remove env file: %w", page, b.Start, err)
			}
			// A session carries only exported variables: a page that sets X=1
			// in one block and reads $X in the next fails the e2e (fail-closed).
			script += "env -0 > " + envFile + "\n"
		}
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		cmd := exec.CommandContext(ctx, "bash", "-euo", "pipefail", "-c", script)
		cmd.Dir = cwd
		cmd.Env = env
		// A killed bash's grandchildren keep the output pipe open; without a
		// WaitDelay, Wait would block on their fds past the kill.
		cmd.WaitDelay = 3 * time.Second
		out, err := cmd.CombinedOutput()
		cancel()
		if err != nil {
			lines := strings.Split(strings.TrimRight(string(out), "\n"), "\n")
			if len(lines) > 40 {
				lines = lines[len(lines)-40:]
			}
			return fmt.Errorf("%s:%d: tagged block failed: %v\n%s", page, b.Start, err, strings.Join(lines, "\n"))
		}
		pwd, err := os.ReadFile(pwdFile)
		if err != nil {
			return fmt.Errorf("%s:%d: read pwd: %w", page, b.Start, err)
		}
		cwd = strings.TrimSpace(string(pwd))
		if session {
			exported, err := os.ReadFile(envFile)
			if err != nil {
				return fmt.Errorf("%s:%d: read env: %w", page, b.Start, err)
			}
			env = nil
			for _, kv := range strings.Split(strings.TrimRight(string(exported), "\x00"), "\x00") {
				if kv != "" {
					env = append(env, kv)
				}
			}
		}
	}
	return nil
}

// TestDocCheckRunBlocks pins the run rule itself on fixture blocks: a
// block's non-zero exit and the per-block wall timeout fail the run with
// the page and the block's line number, only the last 40 lines of the
// output are kept, and a passing block leaves no error.
func TestDocCheckRunBlocks(t *testing.T) {
	env := os.Environ()
	scratch := t.TempDir()

	if err := runBlocks("p.md", []Block{{Page: "p.md", Start: 3, Info: "sh doccheck", Lines: []string{"echo hi"}}},
		t.TempDir(), scratch, env, time.Minute, false); err != nil {
		t.Errorf("passing block: runBlocks = %v, want nil", err)
	}

	err := runBlocks("p.md", []Block{{Page: "p.md", Start: 7, Info: "sh doccheck",
		Lines: []string{"for i in $(seq 60); do echo line $i; done", "exit 3"}}},
		t.TempDir(), scratch, env, time.Minute, false)
	if err == nil {
		t.Fatal("failing block: runBlocks = nil, want an error")
	}
	for _, want := range []string{"p.md:7", "exit status 3", "line 60"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("failing block: error does not name %q:\n%s", want, err)
		}
	}
	// 61 output lines ran (the boom line and line 1..60); the tail keeps
	// the last 40: "line 21" through "line 60".
	if !strings.Contains(err.Error(), "line 21\n") || strings.Contains(err.Error(), "line 20\n") {
		t.Errorf("failing block: the kept output is not exactly the last 40 lines:\n%s", err)
	}

	err = runBlocks("p.md", []Block{{Page: "p.md", Start: 5, Info: "sh doccheck", Lines: []string{"sleep 30"}}},
		t.TempDir(), scratch, env, 2*time.Second, false)
	if err == nil || !strings.Contains(err.Error(), "p.md:5") ||
		!(strings.Contains(err.Error(), "killed") || strings.Contains(err.Error(), "deadline")) {
		t.Errorf("timed-out block: runBlocks = %v, want a stop at p.md:5", err)
	}

	// A block that exits before the pwd line fails the run (fail closed)
	// instead of carrying the previous block's cwd into the next one.
	dirA, dirB := t.TempDir(), t.TempDir()
	err = runBlocks("p.md", []Block{
		{Page: "p.md", Start: 1, Info: "sh doccheck", Lines: []string{"cd " + dirA}},
		{Page: "p.md", Start: 2, Info: "sh doccheck", Lines: []string{"exit 0"}},
	}, dirB, scratch, env, time.Minute, false)
	if err == nil || !strings.Contains(err.Error(), "p.md:2") || !strings.Contains(err.Error(), "read pwd") {
		t.Errorf("early-exit block: runBlocks = %v, want a read-pwd failure at p.md:2", err)
	}

	// A session carries what a block exports to the block after it; without
	// one every block gets the caller's environment.
	session := []Block{
		{Page: "p.md", Start: 3, Info: "sh doccheck", Lines: []string{"export DOCCHECK_SESSION_PROBE=set-by-the-first-block"}},
		{Page: "p.md", Start: 6, Info: "sh doccheck", Lines: []string{`test "${DOCCHECK_SESSION_PROBE-unset}" = set-by-the-first-block`}},
	}
	if err := runBlocks("p.md", session, t.TempDir(), scratch, env, time.Minute, true); err != nil {
		t.Errorf("session: runBlocks = %v, want nil", err)
	}
	if err := runBlocks("p.md", session, t.TempDir(), scratch, env, time.Minute, false); err == nil || !strings.Contains(err.Error(), "p.md:6: tagged block failed") {
		t.Errorf("no session: runBlocks = %v, want the second block to fail at p.md:6", err)
	}
	// A variable a block unsets is unset for the rest of the session.
	exported := append(os.Environ(), "DOCCHECK_SESSION_PROBE=inherited")
	unset := []Block{
		{Page: "p.md", Start: 3, Info: "sh doccheck", Lines: []string{"unset DOCCHECK_SESSION_PROBE"}},
		{Page: "p.md", Start: 6, Info: "sh doccheck", Lines: []string{`test "${DOCCHECK_SESSION_PROBE-unset}" = unset`}},
	}
	if err := runBlocks("p.md", unset, t.TempDir(), scratch, exported, time.Minute, true); err != nil {
		t.Errorf("session after an unset: runBlocks = %v, want nil", err)
	}
	// A block that exits before the env line fails the session run instead
	// of handing the next block a stale or missing environment.
	early := []Block{
		{Page: "p.md", Start: 3, Info: "sh doccheck", Lines: []string{"cd " + dirA, "exit 0"}},
		{Page: "p.md", Start: 6, Info: "sh doccheck", Lines: []string{"true"}},
	}
	if err := runBlocks("p.md", early, dirB, scratch, env, time.Minute, true); err == nil || !strings.Contains(err.Error(), "p.md:3: read pwd") {
		t.Errorf("early-exit block in a session: runBlocks = %v, want a read-pwd failure at p.md:3", err)
	}
}

// replaceEnv replaces or removes the first assignment of k in env; with v
// empty that first assignment is dropped. A later duplicate of k is left
// untouched — and in os/exec a later duplicate of a key wins over an
// earlier one, so only an env without duplicate keys is fully under this
// function's control (the callers' inputs hold no duplicates).
func replaceEnv(env []string, k, v string) []string {
	out := env[:0:0]
	done := false
	for _, kv := range env {
		if !done && (kv == k || strings.HasPrefix(kv, k+"=")) {
			done = true
			if v == "" {
				continue
			}
			out = append(out, v)
			continue
		}
		out = append(out, kv)
	}
	if !done && v != "" {
		out = append(out, v)
	}
	return out
}

// TestReplaceEnv pins the replace-or-remove-or-add rule: an existing key
// takes the new value (this is what makes the install pages' scratch
// GOPATH and exec.md's mangosim env assignments real), an empty value drops
// the key, an absent key is appended, and with duplicate keys only the
// first assignment is touched (a later duplicate keeps its value — and in
// os/exec the later duplicate wins).
func TestReplaceEnv(t *testing.T) {
	tests := []struct {
		name string
		env  []string
		k, v string
		want []string
	}{
		{"replaces the first assignment", []string{"A=old", "B=keep"}, "A", "A=new", []string{"A=new", "B=keep"}},
		{"drops the key on an empty value", []string{"A=old", "B=keep"}, "A", "", []string{"B=keep"}},
		{"with two, the first is replaced and the later duplicate stays", []string{"A=old1", "A=old2", "B=keep"}, "A", "A=new", []string{"A=new", "A=old2", "B=keep"}},
		{"with two, the first is dropped and the later duplicate stays", []string{"A=old1", "A=old2"}, "A", "", []string{"A=old2"}},
		{"appends an absent key", []string{"B=keep"}, "A", "A=new", []string{"B=keep", "A=new"}},
		{"appends an absent key dropped nowhere", []string{}, "A", "A=new", []string{"A=new"}},
		{"a bare key counts as an assignment", []string{"A"}, "A", "A=new", []string{"A=new"}},
		{"a prefix key is not matched", []string{"AB=old"}, "A", "A=new", []string{"AB=old", "A=new"}},
	}
	for _, tt := range tests {
		if got := replaceEnv(tt.env, tt.k, tt.v); !reflect.DeepEqual(got, tt.want) {
			t.Errorf("%s: replaceEnv(%q, %q, %q) = %q, want %q", tt.name, tt.env, tt.k, tt.v, got, tt.want)
		}
	}
}

// installPageEnv builds the environment for an install page (README.md,
// docs/quickstart.md, whose first tagged block runs `go install
// ./cmd/mangosim`): GOPATH is the page's scratch dir, so the doc's own
// install line is what puts mangosim there; GOBIN is pinned to the scratch
// GOPATH/bin — an environment variable beats the go env file, so a `go
// env -w GOBIN=...` in the user's env file cannot redirect the install,
// which therefore never lands in the user's own bin dir; GOENV is off, so
// the run neither reads nor writes that env file; the scratch GOPATH/bin
// goes first on PATH (the directory the install pages' PATH line puts first:
// `go env GOBIN`, pinned here to that bin — so a stale mangosim on the
// inherited PATH cannot shadow the fresh one), and
// there is no prebuilt bin dir anywhere on it. modcache and gocache are
// the inherited toolchain caches (`go env GOMODCACHE GOCACHE`), pinned
// into the environment when unset so the changed GOPATH does not move
// their defaults and nothing re-downloads.
func installPageEnv(base []string, gopath, modcache, gocache string) []string {
	// The inherited PATH, which the page's `export PATH=...` line puts after
	// its own bin directory, with the scratch GOPATH/bin in front of it.
	basePath := ""
	for _, kv := range base {
		if strings.HasPrefix(kv, "PATH=") {
			basePath = kv[len("PATH="):]
			break
		}
	}
	env := replaceEnv(replaceEnv(base, "PATH", ""), "GOENV", "GOENV=off")
	env = replaceEnv(env, "GOPATH", "GOPATH="+gopath)
	// Pinned, not dropped: an env var beats the go env file, a dropped one
	// does not (`go env -w GOBIN=...` would still win).
	env = replaceEnv(env, "GOBIN", "GOBIN="+filepath.Join(gopath, "bin"))
	env = append(env, "PATH="+filepath.Join(gopath, "bin")+string(os.PathListSeparator)+basePath)
	// Pin the toolchain caches to the values the parent toolchain reports,
	// so the changed GOPATH does not move their defaults; an empty value
	// (the caller does not know one) leaves the base's own entry alone.
	for _, kv := range []struct{ k, v string }{{"GOMODCACHE", modcache}, {"GOCACHE", gocache}} {
		if kv.v != "" {
			env = replaceEnv(env, kv.k, kv.k+"="+kv.v)
		}
	}
	return env
}

// mangosimResolved runs `command -v mangosim` under env and returns the path it
// resolves to: after an install page's blocks, this is how the test checks
// that the doc's own install line put mangosim on PATH.
func mangosimResolved(env []string) (string, error) {
	cmd := exec.Command("bash", "-c", "command -v mangosim")
	cmd.Env = env
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("command -v mangosim: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out)), nil
}

// TestDocCheckInstallEnv pins the install-page environment on fixtures, so
// it stays fast: the scratch GOPATH, GOBIN pinned to the scratch GOPATH/bin
// and GOENV off (so `go env -w GOBIN=...` cannot redirect the install),
// the scratch GOPATH/bin first on PATH, mangosim resolving into the scratch
// GOPATH once a block installs it, and the check failing when the scratch
// GOPATH/bin holds no mangosim (the doc's install line never ran or installed
// elsewhere). The real install line is exercised by
// TestDocCheckRunExamples.
func TestDocCheckInstallEnv(t *testing.T) {
	scratch := t.TempDir()
	gopath := filepath.Join(scratch, "gopath")
	bin := filepath.Join(gopath, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	// A fixture mangosim stands in for the real binary the page's install
	// block would put there.
	if err := os.WriteFile(filepath.Join(bin, "mangosim"), []byte("#!/bin/sh\necho fake-mangosim\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	base := []string{
		"PATH=/usr/local/bin:/usr/bin", "HOME=/home/user",
		"GOBIN=/home/user/go/bin", "GOPATH=/home/user/go",
		"GOMODCACHE=/home/user/go/pkg/mod", "GOCACHE=/home/user/.cache/go-build",
	}
	env := installPageEnv(base, gopath, "", "")
	if !slices.Contains(env, "GOPATH="+gopath) {
		t.Errorf("installPageEnv: no GOPATH=%s in %q", gopath, env)
	}
	if !slices.Contains(env, "GOBIN="+bin) || !slices.Contains(env, "GOENV=off") {
		t.Errorf("installPageEnv: want GOBIN=%s and GOENV=off in %q (a GOBIN in the user's go env file must not redirect the install)", bin, env)
	}
	for _, kv := range env {
		if strings.HasPrefix(kv, "GOBIN=") && kv != "GOBIN="+bin {
			t.Errorf("installPageEnv keeps a GOBIN other than the scratch bin: %q in %q", kv, env)
		}
		if strings.HasPrefix(kv, "GOENV=") && kv != "GOENV=off" {
			t.Errorf("installPageEnv keeps a GOENV other than off: %q in %q", kv, env)
		}
		if strings.HasPrefix(kv, "PATH=") && !strings.HasPrefix(kv, "PATH="+bin+string(os.PathListSeparator)) {
			t.Errorf("installPageEnv: PATH = %q, want it to start with the scratch GOPATH/bin", kv)
		}
	}
	// The real go resolution path: under the built environment, the go
	// tool itself reports the scratch bin as GOBIN — this is what makes the
	// install land there whatever the user's go env file says. (The go
	// binary by absolute path: the fixture PATH does not hold its dir.)
	goExe, err := exec.LookPath("go")
	if err != nil {
		t.Fatalf("find go: %v", err)
	}
	goEnvCmd := exec.Command(goExe, "env", "GOBIN")
	goEnvCmd.Env = env
	out, err := goEnvCmd.Output()
	if err != nil || strings.TrimSpace(string(out)) != bin {
		t.Errorf("go env GOBIN under the install env = %q (err %v), want %q", strings.TrimSpace(string(out)), err, bin)
	}
	// The inherited caches survive when the base carries them (the caller
	// passes the parent's own `go env` values, which are these).
	env = installPageEnv(base, gopath, "/home/user/go/pkg/mod", "/home/user/.cache/go-build")
	if !slices.Contains(env, "GOMODCACHE=/home/user/go/pkg/mod") ||
		!slices.Contains(env, "GOCACHE=/home/user/.cache/go-build") {
		t.Errorf("installPageEnv: inherited caches not kept: %q", env)
	}
	// With them unset in the base, they are pinned to the values the parent
	// toolchain reports, so the changed GOPATH does not move their defaults.
	env = installPageEnv([]string{"PATH=/usr/bin"}, gopath, "/inherited/mod", "/inherited/cache")
	if !slices.Contains(env, "GOMODCACHE=/inherited/mod") || !slices.Contains(env, "GOCACHE=/inherited/cache") {
		t.Errorf("installPageEnv: caches not pinned: %q", env)
	}
	resolved, err := mangosimResolved(env)
	if err != nil {
		t.Fatalf("mangosimResolved: %v", err)
	}
	if resolved != filepath.Join(bin, "mangosim") {
		t.Errorf("mangosimResolved = %q, want %q", resolved, filepath.Join(bin, "mangosim"))
	}
	// An empty scratch GOPATH/bin — the doc's install line wrong or absent
	// — must fail the check, not silently fall back to some other mangosim.
	env = installPageEnv([]string{"PATH=/usr/bin"}, t.TempDir(), "", "")
	if _, err := mangosimResolved(env); err == nil {
		t.Errorf("mangosimResolved on a scratch GOPATH without mangosim: nil error, want a failure")
	}
}

// TestDocCheckPathLine runs the install pages' `export PATH=` line with a
// fresh mangosim where go install put it (GOBIN, else GOPATH/bin) and an
// older one first on the inherited PATH: the shell must find the fresh one.
func TestDocCheckPathLine(t *testing.T) {
	// A stand-in go: `env GOBIN` prints GOBIN (an empty line when it is unset, as the real one does) and `env GOPATH` prints GOPATH.
	// The real one writes telemetry under HOME from a child process, which raced this test's TempDir cleanup (2 of 50 shuffled runs).
	goDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(goDir, "go"), []byte("#!/bin/bash\nprintf '%s\\n' \"${!2:-}\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, page := range []string{"README.md", "docs/quickstart.md"} {
		src, err := os.ReadFile(filepath.Join(moduleRoot(t), filepath.FromSlash(page)))
		if err != nil {
			t.Fatal(err)
		}
		blocks, err := Parse(page, src)
		if err != nil {
			t.Fatal(err)
		}
		var line string
		for _, b := range blocks {
			for _, l := range b.Lines {
				if line == "" && strings.Contains(l, "export PATH=") {
					line = l
				}
			}
		}
		if line == "" {
			t.Errorf("%s: no `export PATH=` line in a shell block", page)
			continue
		}
		for _, c := range []struct{ gobin, dir string }{{"", "gopath/bin"}, {"gobin", "gobin"}} {
			dir := t.TempDir()
			fresh := filepath.Join(dir, c.dir)
			for _, d := range []string{filepath.Join(dir, "old"), fresh} { // old: a directory ahead on PATH
				if err := os.MkdirAll(d, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(d, "mangosim"), []byte("#!/bin/sh\n"), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			env := []string{
				"PATH=" + goDir + string(os.PathListSeparator) + filepath.Join(dir, "old") + string(os.PathListSeparator) + os.Getenv("PATH"),
				"HOME=" + dir, "GOPATH=" + filepath.Join(dir, "gopath"), "GOENV=off",
			}
			if c.gobin != "" {
				env = append(env, "GOBIN="+fresh)
			}
			cmd := exec.Command("bash", "-euo", "pipefail", "-c", line+"\ncommand -v mangosim")
			cmd.Env = env
			out, err := cmd.Output()
			if err != nil || strings.TrimSpace(string(out)) != filepath.Join(fresh, "mangosim") {
				t.Errorf("%s, GOBIN %q: after the PATH line, command -v mangosim = %q (err %v), want the fresh %s", page, c.gobin, strings.TrimSpace(string(out)), err, fresh)
			}
		}
	}
}

// mirrorOwn is the one skip table: the per-module state directories a page's
// mangosim writes, which a mirror holds as real directories of its own and
// never links. mangosim-out is where traces land (cmd/mangosim execOutDir);
// .mangosim holds the module compat copies `mangosim env` writes and prunes
// (cmd/mangosim moduleCompatDir, pruneCompatDirs). A new per-module state
// directory goes here, in one place; the root check of TestDocCheckRunExamples
// (linkSnapshot) reports one that was missed and linked.
var mirrorOwn = []string{"mangosim-out", ".mangosim"}

// moduleMirror makes dir a mirror of the module at root: a link to every
// entry of root (the module is read through them, never copied) but the
// names in mirrorOwn, real directories of dir's own. A page that runs in dir,
// or behind a link to it, writes its state into dir: private to the page and
// the run. The links are top-level only: a `./...` pattern in a mirror does
// not follow them.
func moduleMirror(dir, root string) error {
	ents, err := os.ReadDir(root)
	if err != nil {
		return err
	}
	for _, n := range mirrorOwn {
		if err := os.MkdirAll(filepath.Join(dir, n), 0o755); err != nil {
			return err
		}
	}
	for _, e := range ents {
		if slices.Contains(mirrorOwn, e.Name()) {
			continue
		}
		if err := os.Symlink(filepath.Join(root, e.Name()), filepath.Join(dir, e.Name())); err != nil {
			return err
		}
	}
	return nil
}

// linkSnapshot lists what a page in mirror can write in the module root: the
// root entry behind each top-level link of mirror (a file: name, size and
// mtime; a directory: its name and its direct entries, a file's with size and
// mtime; an entry gone: its name and "-"). The mirror's own directories
// (mirrorOwn) are not links, so the root's own mangosim-out and .mangosim,
// which other test packages write (action's tests run mangosim in the module
// root), are outside it: it sees only what this run's mirror reaches. Cheap:
// one level below each link, no content hash.
func linkSnapshot(mirror string) ([]string, error) {
	ents, err := os.ReadDir(mirror)
	if err != nil {
		return nil, err
	}
	var out []string
	add := func(rel string, fi os.FileInfo) {
		if fi.IsDir() {
			out = append(out, rel+"/")
			return
		}
		out = append(out, fmt.Sprintf("%s %d %d", rel, fi.Size(), fi.ModTime().UnixNano()))
	}
	for _, e := range ents {
		if e.Type()&os.ModeSymlink == 0 {
			continue // the mirror's own: this page's, wherever it writes in it
		}
		n := e.Name()
		fi, err := os.Stat(filepath.Join(mirror, n))
		if os.IsNotExist(err) {
			out = append(out, n+" -")
			continue
		}
		if err != nil {
			return nil, err
		}
		add(n, fi)
		if !fi.IsDir() {
			continue
		}
		subs, err := os.ReadDir(filepath.Join(mirror, n))
		if err != nil {
			return nil, err
		}
		for _, s := range subs {
			sfi, err := s.Info()
			if os.IsNotExist(err) {
				continue // removed while listed: the next listing names it
			}
			if err != nil {
				return nil, err
			}
			add(n+"/"+s.Name(), sfi)
		}
	}
	return out, nil
}

// diffSnapshot names the first path (sorted) that is in only one of two
// linkSnapshot listings or differs between them, and is "" if they are equal.
func diffSnapshot(before, after []string) string {
	key := func(l string) string {
		if i := strings.IndexByte(l, ' '); i >= 0 {
			return l[:i]
		}
		return l
	}
	b, a := map[string]string{}, map[string]string{}
	var names []string
	for _, l := range before {
		b[key(l)] = l
		names = append(names, key(l))
	}
	for _, l := range after {
		a[key(l)] = l
		names = append(names, key(l))
	}
	sort.Strings(names)
	for _, n := range names {
		if b[n] != a[n] {
			return n
		}
	}
	return ""
}

// checkPageOut fails unless where a page's relative mangosim-out/ lands —
// that name under pageCwd, links resolved — is the mirror's own: a page that
// stands in the module root, or behind a link to it, writes where every
// other run in the checkout does.
func checkPageOut(pageCwd, mirror string) error {
	got, err := filepath.EvalSymlinks(filepath.Join(pageCwd, "mangosim-out"))
	if err != nil {
		return fmt.Errorf("no mangosim-out/ under %s: %w", pageCwd, err)
	}
	// An error leaves want empty, which no resolved got equals: it fails closed.
	want, _ := filepath.EvalSymlinks(filepath.Join(mirror, "mangosim-out"))
	if got != want {
		return fmt.Errorf("it resolves to %s, not the mirror's %s", got, want)
	}
	return nil
}

// dirFoldsCase reports whether the volume under dir folds case: it creates x
// in a fresh directory and looks for X.
func dirFoldsCase(t *testing.T, dir string) bool {
	t.Helper()
	probe, err := os.MkdirTemp(dir, "fold")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(probe, "x"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = os.Lstat(filepath.Join(probe, "X"))
	return err == nil
}

// TestDirFoldsCase checks the probe against an oracle of another kind: an
// exclusive create of Y next to y fails exactly where the volume folds case.
// Without it a probe that always answered yes would pass TestModuleMirror on
// a volume that keeps case, by leaving out the row it exists to keep.
func TestDirFoldsCase(t *testing.T) {
	dir := t.TempDir()
	probe := filepath.Join(dir, "oracle")
	if err := os.Mkdir(probe, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(probe, "y"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(filepath.Join(probe, "Y"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err == nil {
		f.Close()
	} else if !os.IsExist(err) {
		t.Fatal(err)
	}
	if want := err != nil; dirFoldsCase(t, dir) != want {
		t.Errorf("dirFoldsCase = %v, but creating Y beside y gave %v", !want, err)
	}
}

// dropName returns names without n.
func dropName(names []string, n string) []string {
	var out []string
	for _, m := range names {
		if m != n {
			out = append(out, m)
		}
	}
	return out
}

// TestModuleMirror builds a mirror of a fixture module and pins what the
// pages rely on. The mirror holds a link to every entry of the module (the
// hidden one too, and the names around mangosim-out: only that name itself
// is not linked). checkPageOut passes the mirror (a "module" page) and a
// link to it (a "repo" page): the comparison at equality. It refuses the
// module root and a link to it — the pages as they ran — and a missing
// mangosim-out, each refusal naming which.
func TestModuleMirror(t *testing.T) {
	base := t.TempDir()
	root, mirror := filepath.Join(base, "root"), filepath.Join(base, "scratch", "module", "docs_demo.md")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	// Mangosim-out differs from mangosim-out in case only: it shows that only
	// the exact name is skipped. A volume that folds case (APFS, the macOS
	// default) cannot hold both, so the row is left out there and the other
	// names keep the check. The probe creates a file; it does not read GOOS.
	top := []string{".hidden", "Mangosim-out", "go.mod", "mangosim-ou", "mangosim-out2", "cmd", ".mangosim2", "mangosim"}
	files := []string{".hidden", "Mangosim-out", "go.mod", "mangosim-ou", "mangosim-out2", "cmd/main.go", "mangosim-out/exec/trace.txt", ".mangosim/compat-x/f", ".mangosim2", "mangosim"}
	if dirFoldsCase(t, base) {
		top, files = dropName(top, "Mangosim-out"), dropName(files, "Mangosim-out")
	}
	for _, n := range files {
		must(os.MkdirAll(filepath.Dir(filepath.Join(root, n)), 0o755))
		must(os.WriteFile(filepath.Join(root, n), []byte(n), 0o644))
	}
	must(moduleMirror(mirror, root))
	if ents, err := os.ReadDir(mirror); err != nil || len(ents) != len(top)+2 {
		t.Fatalf("the mirror holds %d entries (%v), want %d links and the two directories of mirrorOwn", len(ents), err, len(top))
	}
	for _, n := range top {
		if got, err := os.Readlink(filepath.Join(mirror, n)); err != nil || got != filepath.Join(root, n) {
			t.Errorf("%s: link = %q, %v; want %s", n, got, err, filepath.Join(root, n))
		}
	}
	must(os.MkdirAll(filepath.Join(base, "checkout"), 0o755))
	must(os.Symlink(mirror, filepath.Join(base, "checkout", "mangosim")))
	must(os.Symlink(root, filepath.Join(base, "linked-root")))
	for _, c := range []struct {
		name string // the row
		cwd  string // the directory the page's blocks start in
		want string // "" = no error; else a part of the error
	}{
		{"the mirror (a module page)", mirror, ""},
		{"behind a link to the mirror (a repo page)", filepath.Join(base, "checkout", "mangosim"), ""},
		{"the module root (as the pages ran)", root, "not the mirror's"},
		{"behind a link to the module root (as the repo pages ran)", filepath.Join(base, "linked-root"), "not the mirror's"},
		{"no mangosim-out yet", filepath.Join(base, "missing"), "no mangosim-out/"},
	} {
		err := checkPageOut(c.cwd, mirror)
		if (c.want == "" && err != nil) || (c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want))) {
			t.Errorf("%s: checkPageOut = %v, want nil, or an error naming %q", c.name, err, c.want)
		}
	}
	// A mirror's mangosim-out and .mangosim are its own, not the module's:
	// real directories (not links) that hold none of the module's contents.
	for _, c := range []struct{ own, inner string }{{"mangosim-out", "exec"}, {".mangosim", "compat-x"}} {
		if fi, err := os.Lstat(filepath.Join(mirror, c.own)); err != nil || !fi.IsDir() {
			t.Errorf("the mirror's %s is not a real directory: %v, %v", c.own, fi, err)
		}
		if _, err := os.Stat(filepath.Join(mirror, c.own, c.inner)); !os.IsNotExist(err) {
			t.Errorf("the mirror's %s holds the module's %s: %v", c.own, c.inner, err)
		}
	}
	// Every name of the skip table is skipped: a row per entry of mirrorOwn.
	for _, n := range mirrorOwn {
		if _, err := os.Readlink(filepath.Join(mirror, n)); err == nil {
			t.Errorf("%s is linked into the mirror", n)
		}
	}
	// Fail closed: a module that cannot be read is an error, not an empty mirror.
	if err := moduleMirror(filepath.Join(base, "m2"), filepath.Join(base, "missing")); err == nil {
		t.Error("a mirror of a module that cannot be read: nil error, want one")
	}
}

// TestLinkSnapshot pins the root check of TestDocCheckRunExamples. A page
// that writes through a link of its mirror (a new or removed entry in a
// linked directory; the M1 shape, .mangosim linked, so `mangosim env` writes
// and prunes compat copies in the module root; a linked file resized or
// touched; a linked entry removed) is named by path. Writes into the
// mirror's own directories, and an outside writer creating the module root's
// mangosim-out and .mangosim during the check (action's tests in the same
// `go test`), are not reported.
func TestLinkSnapshot(t *testing.T) {
	later := time.Now().Add(time.Hour)
	write := func(p string, b string) error {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		return os.WriteFile(p, []byte(b), 0o644)
	}
	for _, c := range []struct {
		name  string
		files []string                   // the module root's, before the mirror is built
		m1    bool                       // the M1 shape: the mirror's .mangosim is a link to the root's
		page  func(root, m string) error // the page's writes, m the mirror
		want  string                     // "" = nothing leaked; else the path the diff names
	}{
		{"nothing changes", []string{"go.mod", ".mangosim/compat-a/f"}, false, func(string, string) error { return nil }, ""},
		{"the page writes its own mangosim-out and .mangosim", []string{"go.mod", "mangosim-out/x", ".mangosim/compat-a/f"}, false, func(_, m string) error {
			if err := write(filepath.Join(m, "mangosim-out", "exec", "p", "trace.txt"), "t"); err != nil {
				return err
			}
			return write(filepath.Join(m, ".mangosim", "compat-k", "f"), "k")
		}, ""},
		{"an outside writer creates the root's mangosim-out and .mangosim", []string{"go.mod", "examples/a.go"}, false, func(root, m string) error {
			return outsideWriter(root, func() error { return write(filepath.Join(m, "mangosim-out", "t"), "t") })
		}, ""},
		{"an outside writer in the root's existing mangosim-out and .mangosim", []string{"go.mod", "mangosim-out/exec/x", ".mangosim/compat-a/f"}, false, func(root, m string) error {
			return outsideWriter(root, func() error { return os.RemoveAll(filepath.Join(root, ".mangosim", "compat-a")) })
		}, ""},
		{"M1: a compat copy written through a linked .mangosim", []string{"go.mod", ".mangosim/compat-a/f"}, true, func(_, m string) error {
			return write(filepath.Join(m, ".mangosim", "compat-k", "f"), "k")
		}, ".mangosim/compat-k/"},
		{"M1: a compat copy pruned through a linked .mangosim", []string{"go.mod", ".mangosim/compat-a/f"}, true, func(_, m string) error {
			return os.RemoveAll(filepath.Join(m, ".mangosim", "compat-a"))
		}, ".mangosim/compat-a/"},
		{"M1 beside an outside writer: still named", []string{"go.mod", ".mangosim/compat-a/f"}, true, func(root, m string) error {
			return outsideWriter(root, func() error { return write(filepath.Join(m, ".mangosim", "compat-k", "f"), "k") })
		}, ".mangosim/compat-k/"},
		{"a new file in a linked directory", []string{"go.mod", "examples/a.go"}, false, func(_, m string) error {
			return write(filepath.Join(m, "examples", "new.txt"), "n")
		}, "examples/new.txt"},
		{"a file in a linked directory resized", []string{"go.mod", "examples/a.go"}, false, func(_, m string) error {
			return write(filepath.Join(m, "examples", "a.go"), "longer than before")
		}, "examples/a.go"},
		{"a linked file resized", []string{"go.mod"}, false, func(_, m string) error {
			return write(filepath.Join(m, "go.mod"), "longer than before")
		}, "go.mod"},
		{"a linked file's mtime moves", []string{"go.mod"}, false, func(_, m string) error {
			return os.Chtimes(filepath.Join(m, "go.mod"), later, later)
		}, "go.mod"},
		{"a linked entry removed", []string{"go.mod", "go.sum"}, false, func(root, _ string) error {
			return os.Remove(filepath.Join(root, "go.sum"))
		}, "go.sum"},
		{"two levels below a link: not seen (a follow-up)", []string{"go.mod", "examples/x/a.go"}, false, func(_, m string) error {
			return write(filepath.Join(m, "examples", "x", "a.go"), "longer than before")
		}, ""},
	} {
		base := t.TempDir()
		root, m := filepath.Join(base, "root"), filepath.Join(base, "mirror")
		for _, n := range c.files {
			if err := write(filepath.Join(root, n), n); err != nil {
				t.Fatal(err)
			}
		}
		if err := moduleMirror(m, root); err != nil {
			t.Fatal(err)
		}
		if c.m1 {
			if err := os.RemoveAll(filepath.Join(m, ".mangosim")); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(root, ".mangosim"), filepath.Join(m, ".mangosim")); err != nil {
				t.Fatal(err)
			}
		}
		before, err := linkSnapshot(m)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if err := c.page(root, m); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		after, err := linkSnapshot(m)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got := diffSnapshot(before, after); got != c.want {
			t.Errorf("%s: diffSnapshot = %q, want %q", c.name, got, c.want)
		}
	}
	if _, err := linkSnapshot(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Error("a snapshot of a mirror that cannot be read: nil error, want one")
	}
}

// outsideWriter runs page while a goroutine writes the module root's own
// mangosim-out and .mangosim, as action's tests do in the same `go test`,
// and returns once both are done.
func outsideWriter(root string, page func() error) error {
	done := make(chan error, 1)
	go func() {
		for _, d := range []string{filepath.Join(root, "mangosim-out", "exec", "other"), filepath.Join(root, ".mangosim", "compat-other")} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				done <- err
				return
			}
			if err := os.WriteFile(filepath.Join(d, "f"), []byte("other"), 0o644); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	err := page()
	if werr := <-done; err == nil {
		err = werr
	}
	return err
}

// TestDocCheckRunExamples runs every tagged block of the five real pages and
// of the guide pages, in document order per page, in the environment the
// pages assume: the module's own mangosim on PATH (built once, into a
// scratch bin dir), each page in a mirror of the module (moduleMirror), and
// the inherited GOCACHE. It is the slow half of this package: go test
// -short skips it.
func TestDocCheckRunExamples(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: builds mangosim and runs the doc examples (e2e-tests.txt)")
	}
	root := moduleRoot(t)
	scratch := t.TempDir()
	binDir := filepath.Join(scratch, "bin")
	// -o on a directory that does not exist yet writes an executable *file*
	// named "bin" instead of bin/mangosim, so create the directory first.
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	build := exec.Command("go", "build", "-o", binDir, "./cmd/mangosim")
	build.Dir = root
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build mangosim: %v\n%s", err, out)
	}
	// The freshly built mangosim goes first on PATH; os.Environ() already holds
	// a PATH, and in os/exec the last duplicate of a key wins, so drop the
	// old one rather than depend on entry order.
	env := make([]string, 0, len(os.Environ())+1)
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "PATH=") {
			env = append(env, kv)
		}
	}
	env = append(env, "PATH="+binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	// GOBIN is pinned under the scratch dir for every page, before a page's
	// own start and install rules apply to the environment: a tagged block
	// that runs `go install` (docs/guide/02-run-existing-tests.md shows the
	// install line) then writes there, never to the user's GOBIN, which the
	// check below would otherwise find replaced. An environment variable
	// also beats a `go env -w GOBIN`. The install pages set their own GOBIN
	// on top (installPageEnv).
	gobin := filepath.Join(scratch, "gobin")
	if err := os.MkdirAll(gobin, 0o755); err != nil {
		t.Fatal(err)
	}
	env = replaceEnv(env, "GOBIN", "GOBIN="+gobin)

	// The install pages (README.md, docs/quickstart.md) run `go install
	// ./cmd/mangosim` themselves, each into its own scratch GOPATH with GOBIN
	// pinned to it and GOENV off (installPageEnv). Pin the toolchain caches
	// the changed GOPATH would otherwise move (nothing re-downloads), and
	// record the user's own installed mangosim, if any, so the cleanup below
	// can prove the run did not touch it. The user's bin dir comes from the
	// go tool's own resolution (`go env GOBIN`, else `go env GOPATH`/bin) —
	// not os.Getenv: a GOBIN written by `go env -w` is invisible to
	// os.Getenv but redirects a GOBIN-less install.
	var modcache, gocache, goEnvBin, goEnvGopath string
	out, err := exec.Command("go", "env", "GOMODCACHE", "GOCACHE", "GOBIN", "GOPATH").Output()
	if err != nil {
		t.Fatalf("go env GOMODCACHE GOCACHE GOBIN GOPATH: %v\n%s", err, out)
	}
	lines := strings.Split(strings.TrimRight(string(out), "\n"), "\n")
	modcache, gocache = strings.TrimSpace(lines[0]), strings.TrimSpace(lines[1])
	goEnvBin, goEnvGopath = strings.TrimSpace(lines[2]), strings.TrimSpace(lines[3])
	userBin := goEnvBin
	if userBin == "" {
		userBin = filepath.Join(goEnvGopath, "bin")
	}
	userMangosim := filepath.Join(userBin, "mangosim")
	statUserMangosim := func() (os.FileInfo, bool) {
		fi, err := os.Stat(userMangosim)
		return fi, err == nil
	}
	beforeMangosim, hadBefore := statUserMangosim()
	t.Cleanup(func() {
		after, hadAfter := statUserMangosim()
		if hadBefore != hadAfter {
			if hadAfter {
				t.Errorf("the run created a mangosim at the user's %s", userMangosim)
			} else {
				t.Errorf("the run removed the user's installed mangosim at %s", userMangosim)
			}
			return
		}
		if hadBefore && (!beforeMangosim.ModTime().Equal(after.ModTime()) || beforeMangosim.Size() != after.Size()) {
			t.Errorf("the run replaced the user's installed mangosim at %s (mtime %v -> %v, size %d -> %d)",
				userMangosim, beforeMangosim.ModTime(), after.ModTime(), beforeMangosim.Size(), after.Size())
		}
	})

	pages := slices.Clone(docPages)
	guides, problems := LoadGuidePages(root)
	for _, pr := range problems {
		t.Error(pr)
	}
	for _, g := range guides {
		pages = append(pages, guideDocPage(g))
	}
	for _, p := range pages {
		p := p
		t.Run(p.name, func(t *testing.T) {
			src, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(p.name)))
			if err != nil {
				t.Fatalf("read %s: %v", p.name, err)
			}
			blocks, err := Parse(p.name, src)
			if err != nil {
				t.Fatalf("parse %s: %v", p.name, err)
			}
			var tagged []Block
			for _, b := range blocks {
				if b.Tagged() {
					tagged = append(tagged, b)
				}
			}
			if len(tagged) == 0 {
				if p.guide {
					// The same verdict as the unit gate (TestGuidePagesInTree):
					// ParseGuide accepted this page with no block to run.
					t.Skipf("no tagged block: a guide page may hold only text and not-run blocks")
				}
				t.Fatal("no tagged block")
			}
			// In a mirror, never in the module root: its mangosim-out/ is one
			// directory for every run in the checkout, and the action tests
			// remove mangosim-out/exec/<pkg> on cleanup (the cleanups in action's tests):
			// run in one checkout at once, that deleted the trace docs/demo.md replays.
			key := strings.NewReplacer("/", "_").Replace(p.name)
			var start, pageCwd, mirror string
			switch p.start {
			case "module":
				mirror = filepath.Join(scratch, "module", key)
				start = mirror
				if err := moduleMirror(start, root); err != nil {
					t.Fatal(err)
				}
				pageCwd = start
			case "scratch":
				start = filepath.Join(scratch, "work")
				if err := os.MkdirAll(start, 0o755); err != nil {
					t.Fatal(err)
				}
			default:
				t.Fatalf("unknown start dir %q", p.start)
			}
			if pageCwd != "" {
				if err := checkPageOut(pageCwd, mirror); err != nil {
					t.Fatalf("%s: %v: the page would share another run's", p.name, err)
				}
			}
			// The page writes its state (mirrorOwn) into its mirror; nothing
			// it runs may write the module root through the mirror's links.
			// Only those are compared (linkSnapshot): the root's own
			// mangosim-out and .mangosim belong to every run in the checkout.
			if mirror != "" {
				linksBefore, err := linkSnapshot(mirror)
				if err != nil {
					t.Fatal(err)
				}
				defer func() {
					after, err := linkSnapshot(mirror)
					if err != nil {
						t.Errorf("%s: snapshot of the mirror's links: %v", p.name, err)
					} else if d := diffSnapshot(linksBefore, after); d != "" {
						t.Errorf("%s: the page changed the module root through its mirror at %s", p.name, d)
					}
				}()
			}
			pageEnv := env
			if p.start == "module" {
				// mangosim env keys its compat cache by the module root, and the
				// mirror is a new one every run: without a user cache of this run's
				// own, each run leaves a compat-<key> directory in the user's. The go
				// build cache's default follows the user cache dir, so it is pinned.
				pageEnv = replaceEnv(replaceEnv(env, "XDG_CACHE_HOME", "XDG_CACHE_HOME="+filepath.Join(scratch, "cache")), "GOCACHE", "GOCACHE="+gocache)
			}
			wantMangosim := ""
			if p.install {
				// Each install page proves its own install in its own scratch
				// GOPATH: one shared dir would let README's install satisfy
				// quickstart's resolution check below.
				gopath := filepath.Join(scratch, "gopath", key)
				if err := os.MkdirAll(filepath.Join(gopath, "bin"), 0o755); err != nil {
					t.Fatal(err)
				}
				pageEnv = installPageEnv(os.Environ(), gopath, modcache, gocache)
				wantMangosim = filepath.Join(gopath, "bin", "mangosim")
			}
			if p.mangosimEnv {
				// The page's own first block would run `eval "$(mangosim env)"`;
				// the runner does the same and applies the assignments, so the
				// later tagged blocks build for wasip1 as the page intends.
				setup := exec.Command("bash", "-c", `eval "$(mangosim env)" >/dev/null; env -0`)
				setup.Dir = start
				setup.Env = pageEnv
				out, err := setup.Output()
				if err != nil {
					t.Fatalf("mangosim env: %v\n%s", err, out)
				}
				pageEnv = append([]string(nil), pageEnv...)
				for _, kv := range strings.Split(strings.TrimRight(string(out), "\x00"), "\x00") {
					k, v, ok := strings.Cut(kv, "=")
					if !ok || k == "" {
						continue
					}
					if k == "PATH" {
						v = binDir + string(os.PathListSeparator) + v // keep the runner's mangosim first
					}
					pageEnv = replaceEnv(pageEnv, k, k+"="+v)
				}
			}
			// A guide page's tagged blocks are the commands a reader gives one
			// shell: what a block exports holds for the next (runBlocks).
			if err := runBlocks(p.name, tagged, start, scratch, pageEnv, 10*time.Minute, p.guide); err != nil {
				t.Error(err)
			}
			if p.install {
				// The doc's own install line is what put mangosim on PATH: it
				// must resolve into this page's scratch GOPATH, not anywhere
				// else (another page's scratch GOPATH, a prebuilt bin dir,
				// the user's own GOPATH/bin).
				resolved, err := mangosimResolved(pageEnv)
				if err != nil {
					t.Errorf("%s: after the run, mangosim is not on PATH: %v", p.name, err)
				} else if resolved != wantMangosim {
					t.Errorf("%s: after the run, command -v mangosim = %q, want %q (the page's own scratch GOPATH/bin the doc's install line wrote into)", p.name, resolved, wantMangosim)
				}
			}
		})
	}
}
