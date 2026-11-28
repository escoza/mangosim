package doccheck

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

const hdr = "<!-- doccheck: start=scratch -->\n"

// TestGuidePolicy is the closed policy for a guide page's own text: every
// failure shape has its own case, as TestDocCheckPolicy does for the five
// older pages (R20: one case per rule, a negative beside each positive).
func TestGuidePolicy(t *testing.T) {
	cases := []struct {
		name string
		src  string
		// wantErr is a substring of the error; empty means the page parses.
		wantErr string
		want    Guide // compared on Start, Env and NotRun when wantErr is empty
	}{
		// Pages that parse.
		{name: "scratch header, no blocks", src: hdr, want: Guide{Start: "scratch", NotRun: map[int]string{}}},
		{name: "module header", src: "<!-- doccheck: start=module -->\n# t\n", want: Guide{Start: "module", NotRun: map[int]string{}}},
		{name: "env flag after start", src: "<!-- doccheck: start=module env -->\n", want: Guide{Start: "module", Env: true, NotRun: map[int]string{}}},
		{name: "env flag before start", src: "<!-- doccheck: env start=scratch -->\n", want: Guide{Start: "scratch", Env: true, NotRun: map[int]string{}}},
		{name: "tagged block", src: hdr + "\n```sh doccheck\necho hi\n```\n", want: Guide{Start: "scratch", NotRun: map[int]string{}}},
		{name: "untagged shell block with a reason", src: hdr + "\n<!-- doccheck: not run: needs a network -->\n```sh\ncurl x\n```\n",
			want: Guide{Start: "scratch", NotRun: map[int]string{4: "needs a network"}}},
		{name: "reason holding a colon and a dash", src: hdr + "<!-- doccheck: not run: a: b - c -->\n```bash\nx\n```\n",
			want: Guide{Start: "scratch", NotRun: map[int]string{3: "a: b - c"}}},
		{name: "go and text blocks need nothing", src: hdr + "```go\nx\n```\n```text\ny\n```\n", want: Guide{Start: "scratch", NotRun: map[int]string{}}},
		// The unit gate and the e2e runner agree on this page: it is accepted
		// here, and TestDocCheckRunExamples skips it with nothing to run.
		{name: "no tagged block: text and a not-run shell block", src: hdr + "# T\n\n```text\nout\n```\n\n<!-- doccheck: not run: needs a network -->\n```sh\ncurl x\n```\n", want: Guide{Start: "scratch", NotRun: map[int]string{9: "needs a network"}}},
		{name: "directive text inside a block is content", src: hdr + "```text\n<!-- doccheck: nonsense -->\n```\n", want: Guide{Start: "scratch", NotRun: map[int]string{}}},
		{name: "directive text inside the first of two blocks is content", src: hdr + "```text\n<!-- doccheck: nonsense -->\n```\n```text\nmore\n```\n", want: Guide{Start: "scratch", NotRun: map[int]string{}}},
		{name: "directive text inside the last of two blocks is content", src: hdr + "```text\nmore\n```\n```text\n<!-- doccheck: nonsense -->\n```\n", want: Guide{Start: "scratch", NotRun: map[int]string{}}},
		{name: "not-run comment above the first of two blocks", src: hdr + "<!-- doccheck: not run: a -->\n```sh\nx\n```\n```sh doccheck\ny\n```\n", want: Guide{Start: "scratch", NotRun: map[int]string{3: "a"}}},
		{name: "not-run comment above the last of two blocks", src: hdr + "```sh doccheck\ny\n```\n<!-- doccheck: not run: a -->\n```sh\nx\n```\n", want: Guide{Start: "scratch", NotRun: map[int]string{6: "a"}}},
		{name: "no trailing newline", src: "<!-- doccheck: start=scratch -->", want: Guide{Start: "scratch", NotRun: map[int]string{}}},

		// The header.
		{name: "empty file", src: "", wantErr: "page.md:1: no doccheck header"},
		{name: "no header comment", src: "# Title\n", wantErr: "page.md:1: no doccheck header"},
		{name: "header on line 2", src: "\n" + hdr, wantErr: "page.md:1: no doccheck header"},
		{name: "header after a title", src: "# T\n" + hdr, wantErr: "page.md:1: no doccheck header"},
		{name: "second header later", src: hdr + "\n" + hdr, wantErr: "page.md:3: malformed doccheck comment"},
		{name: "unknown key", src: "<!-- doccheck: start=scratch color=red -->\n", wantErr: `unknown key "color=red"`},
		{name: "unknown bare word", src: "<!-- doccheck: start=scratch verbose -->\n", wantErr: `unknown key "verbose"`},
		{name: "env with a value", src: "<!-- doccheck: start=scratch env=1 -->\n", wantErr: `unknown key "env=1"`},
		{name: "unknown start value", src: "<!-- doccheck: start=repo -->\n", wantErr: `start="repo" is not one of`},
		{name: "start value in capitals", src: "<!-- doccheck: start=Module -->\n", wantErr: `start="Module" is not one of`},
		{name: "start with no value", src: "<!-- doccheck: start= -->\n", wantErr: `start="" is not one of`},
		{name: "start with no equals sign", src: "<!-- doccheck: start -->\n", wantErr: "`start` has no value"},
		{name: "no start key", src: "<!-- doccheck: env -->\n", wantErr: "no `start=` key"},
		{name: "two start keys, same value", src: "<!-- doccheck: start=module start=module -->\n", wantErr: "`start=` given twice"},
		{name: "two start keys, different values", src: "<!-- doccheck: start=module start=scratch -->\n", wantErr: "`start=` given twice"},
		{name: "env twice", src: "<!-- doccheck: start=module env env -->\n", wantErr: "`env` given twice"},
		{name: "double space between keys", src: "<!-- doccheck: start=module  env -->\n", wantErr: "empty field"},
		{name: "trailing space before the close", src: "<!-- doccheck: start=module  -->\n", wantErr: "empty field"},
		{name: "trailing space after the close", src: "<!-- doccheck: start=module --> \n", wantErr: "no doccheck header"},
		{name: "no space after the colon", src: "<!-- doccheck:start=module -->\n", wantErr: "no doccheck header"},
		{name: "no colon", src: "<!-- doccheck start=module -->\n", wantErr: "no doccheck header"},
		{name: "capitalised word", src: "<!-- Doccheck: start=module -->\n", wantErr: "no doccheck header"},
		{name: "unclosed comment", src: "<!-- doccheck: start=module\n", wantErr: "no doccheck header"},
		{name: "text after the close", src: "<!-- doccheck: start=module --> x\n", wantErr: "no doccheck header"},
		{name: "text before the open", src: "x <!-- doccheck: start=module -->\n", wantErr: "no doccheck header"},
		{name: "header with only the empty field", src: "<!-- doccheck:  -->\n", wantErr: "empty field"},
		{name: "overlapping prefix and suffix", src: "<!-- doccheck: -->\n", wantErr: "no doccheck header"},
		{name: "not-run comment as line 1", src: "<!-- doccheck: not run: x -->\n", wantErr: `unknown key "not"`},

		// Line endings: the error names the line of the first CR.
		{name: "CRLF page", src: strings.ReplaceAll(hdr+"# t\n", "\n", "\r\n"), wantErr: "page.md:1: carriage return"},
		{name: "CRLF on a later line only", src: hdr + "# t\r\n", wantErr: "page.md:2: carriage return"},
		{name: "lone CR", src: hdr + "a\rb\n", wantErr: "page.md:2: carriage return"},
		{name: "lone CR on the last line, no newline", src: hdr + "# t\n# u\r", wantErr: "page.md:3: carriage return"},

		// Bare fences: the five older pages fence output with them, a guide
		// page may not, so every block says whether it is a command.
		{name: "bare fence holding output", src: hdr + "```sh doccheck\necho hi\n```\n\n```\nhi\n```\n", wantErr: "page.md:6: bare fence"},
		{name: "bare fence holding a command", src: hdr + "```\nmangosim test ./...\n```\n", wantErr: "page.md:2: bare fence"},
		{name: "empty bare fence", src: hdr + "```\n```\n", wantErr: "page.md:2: bare fence"},
		{name: "bare fence with a space-only info string", src: hdr + "```   \nx\n```\n", wantErr: "page.md:2: bare fence"},
		{name: "bare fence first, tagged blocks after", src: hdr + "```\nx\n```\n```sh doccheck\ny\n```\n```sh doccheck\nz\n```\n", wantErr: "page.md:2: bare fence"},
		{name: "bare fence last, tagged blocks before", src: hdr + "```sh doccheck\ny\n```\n```sh doccheck\nz\n```\n```\nx\n```\n", wantErr: "page.md:8: bare fence"},
		{name: "bare fence after a not-run shell block", src: hdr + "<!-- doccheck: not run: a -->\n```sh\nx\n```\n```\nout\n```\n", wantErr: "page.md:6: bare fence"},

		// Untagged shell blocks.
		{name: "untagged sh, no comment", src: hdr + "```sh\nx\n```\n", wantErr: "page.md:2: shell block is not tagged"},
		{name: "untagged bash, no comment", src: hdr + "```bash\nx\n```\n", wantErr: "shell block is not tagged"},
		{name: "console block, no comment", src: hdr + "```console\n$ x\n```\n", wantErr: "shell block is not tagged"},
		{name: "zsh block, no comment", src: hdr + "```zsh\nx\n```\n", wantErr: "shell block is not tagged"},
		{name: "shell-session block, no comment", src: hdr + "```shell-session\nx\n```\n", wantErr: "shell block is not tagged"},
		{name: "capital SH block, no comment", src: hdr + "```SH\nx\n```\n", wantErr: "shell block is not tagged"},
		{name: "near-miss tag is untagged", src: hdr + "```sh doccheckx\nx\n```\n", wantErr: "shell block is not tagged"},
		{name: "tag with a second word is untagged", src: hdr + "```sh doccheck extra\nx\n```\n", wantErr: "shell block is not tagged"},
		{name: "second untagged block lacks a reason", src: hdr + "<!-- doccheck: not run: a -->\n```sh\nx\n```\n```sh\ny\n```\n", wantErr: "page.md:6: shell block is not tagged"},
		// Every block is checked, not the first or the last one only.
		{name: "first untagged block lacks a reason, the second has one", src: hdr + "```sh\nx\n```\n<!-- doccheck: not run: a -->\n```sh\ny\n```\n", wantErr: "page.md:2: shell block is not tagged"},
		{name: "middle untagged block lacks a reason", src: hdr + "<!-- doccheck: not run: a -->\n```sh\nx\n```\n```sh\ny\n```\n<!-- doccheck: not run: b -->\n```sh\nz\n```\n", wantErr: "page.md:6: shell block is not tagged"},
		{name: "untagged block lacks a reason, a go block follows", src: hdr + "```sh\nx\n```\n```go\ny\n```\n", wantErr: "page.md:2: shell block is not tagged"},
		{name: "untagged block lacks a reason, a not-run shell block and a go block follow", src: hdr + "```sh\nx\n```\n<!-- doccheck: not run: a -->\n```sh\ny\n```\n```go\nz\n```\n", wantErr: "page.md:2: shell block is not tagged"},
		{name: "empty reason", src: hdr + "<!-- doccheck: not run:  -->\n```sh\nx\n```\n", wantErr: "the reason is empty"},
		{name: "no reason, no space", src: hdr + "<!-- doccheck: not run: -->\n```sh\nx\n```\n", wantErr: "the reason is empty"},
		{name: "reason with a leading extra space", src: hdr + "<!-- doccheck: not run:  late -->\n```sh\nx\n```\n", wantErr: "the reason is empty, padded"},
		{name: "reason with a trailing extra space", src: hdr + "<!-- doccheck: not run: late  -->\n```sh\nx\n```\n", wantErr: "the reason is empty, padded"},
		{name: "reason with no space after the colon", src: hdr + "<!-- doccheck: not run:late -->\n```sh\nx\n```\n", wantErr: "the reason is empty"},
		{name: "reason closing the comment early", src: hdr + "<!-- doccheck: not run: a --> b -->\n```sh\nx\n```\n", wantErr: "the reason is empty, padded"},
		{name: "not-run comment, no colon after not run", src: hdr + "<!-- doccheck: not run needs a network -->\n```sh\nx\n```\n", wantErr: "malformed doccheck comment"},
		{name: "not-run comment, trailing space", src: hdr + "<!-- doccheck: not run: x --> \n```sh\nx\n```\n", wantErr: "malformed doccheck comment"},
		{name: "not-run comment, unclosed", src: hdr + "<!-- doccheck: not run: x\n```sh\nx\n```\n", wantErr: "malformed doccheck comment"},
		{name: "not-run comment, capitalised", src: hdr + "<!-- DocCheck: not run: x -->\n```sh\nx\n```\n", wantErr: "malformed doccheck comment"},
		{name: "unknown directive", src: hdr + "<!-- doccheck: skip: x -->\n```sh\nx\n```\n", wantErr: "malformed doccheck comment"},
		{name: "directive in prose", src: hdr + "see doccheck: the rules\n", wantErr: "malformed doccheck comment"},
		// Every directive is parsed, not the first or the last one only.
		{name: "malformed directive after a valid one", src: hdr + "<!-- doccheck: not run: a -->\n```sh\nx\n```\n<!-- doccheck: skip: b -->\n```sh\ny\n```\n", wantErr: "page.md:6: malformed doccheck comment"},
		{name: "malformed directive before a valid one", src: hdr + "<!-- doccheck: skip: a -->\n```sh\nx\n```\n<!-- doccheck: not run: b -->\n```sh\ny\n```\n", wantErr: "page.md:2: malformed doccheck comment"},

		// A directive where it does nothing.
		{name: "blank line between the comment and the block", src: hdr + "<!-- doccheck: not run: x -->\n\n```sh\nx\n```\n", wantErr: "not directly above an untagged shell block"},
		{name: "comment above a tagged block", src: hdr + "<!-- doccheck: not run: x -->\n```sh doccheck\nx\n```\n", wantErr: "not directly above an untagged shell block"},
		{name: "comment above a go block", src: hdr + "<!-- doccheck: not run: x -->\n```go\nx\n```\n", wantErr: "not directly above an untagged shell block"},
		// The bare fence is reported first: it is the root of the problem.
		{name: "comment above a bare block", src: hdr + "<!-- doccheck: not run: x -->\n```\nx\n```\n", wantErr: "page.md:3: bare fence"},
		{name: "comment at the end of the page", src: hdr + "<!-- doccheck: not run: x -->\n", wantErr: "not directly above an untagged shell block"},
		{name: "comment above prose", src: hdr + "<!-- doccheck: not run: x -->\ntext\n", wantErr: "not directly above an untagged shell block"},
		{name: "two comments above one block", src: hdr + "<!-- doccheck: not run: a -->\n<!-- doccheck: not run: b -->\n```sh\nx\n```\n", wantErr: "page.md:2: not-run comment is not directly above"},
		{name: "comment below the block", src: hdr + "```sh\nx\n```\n<!-- doccheck: not run: x -->\n", wantErr: "page.md:5: not-run comment is not directly above"},

		// Fence errors still surface through the guide parser.
		{name: "unterminated block", src: hdr + "```sh doccheck\nx\n", wantErr: "unterminated fenced block"},
		{name: "unknown fence language", src: hdr + "```python\nx\n```\n", wantErr: "unknown fence language"},
		{name: "html code block", src: hdr + "<pre>x</pre>\n", wantErr: "HTML code block"},
		{name: "empty tagged block", src: hdr + "```sh doccheck\n```\n", wantErr: "tagged block is empty"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			g, err := ParseGuide("page.md", []byte(c.src))
			if c.wantErr != "" {
				if err == nil {
					t.Fatalf("ParseGuide = nil error, want one containing %q", c.wantErr)
				}
				if !strings.Contains(err.Error(), c.wantErr) {
					t.Fatalf("ParseGuide error = %q, want it to contain %q", err, c.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseGuide: %v", err)
			}
			if g.Start != c.want.Start || g.Env != c.want.Env || !reflect.DeepEqual(g.NotRun, c.want.NotRun) {
				t.Errorf("ParseGuide = {Start:%q Env:%v NotRun:%v}, want {Start:%q Env:%v NotRun:%v}",
					g.Start, g.Env, g.NotRun, c.want.Start, c.want.Env, c.want.NotRun)
			}
			if g.Page != "page.md" {
				t.Errorf("Page = %q, want page.md", g.Page)
			}
		})
	}
}

// TestGuideTagged checks that Tagged returns the tagged blocks only, in order.
func TestGuideTagged(t *testing.T) {
	g, err := ParseGuide("p.md", []byte(hdr+"```sh doccheck\na\n```\n```go\nb\n```\n<!-- doccheck: not run: r -->\n```sh\nc\n```\n```bash doccheck\nd\n```\n"))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, b := range g.Tagged() {
		got = append(got, b.FirstLine())
	}
	if !reflect.DeepEqual(got, []string{"a", "d"}) {
		t.Errorf("Tagged first lines = %v, want [a d]", got)
	}
}

// fixtureRoot is a root under testdata/guide.
func fixtureRoot(name string) string { return filepath.Join("testdata", "guide", name) }

// TestGuidePages checks the listing on the fixture roots: the pages of a
// clean root come back sorted, a page that will not parse is still listed
// (the loader reports it), and a root with no docs/guide yields no page
// without an error. A root that holds anything but a page is an error that
// names each entry: the two entries of the reject root sat in the good root
// while a glob quietly left them out of the check.
func TestGuidePages(t *testing.T) {
	cases := []struct {
		name string
		root string
		want []string
		// wantErr holds a substring the error must hold for each entry the
		// error must name; empty means no error.
		wantErr []string
	}{
		{name: "fixture pages are listed, sorted", root: fixtureRoot("good"), want: []string{"docs/guide/chapter.md", "docs/guide/failing.md", "docs/guide/session.md"}},
		{name: "a page with no header is still listed", root: fixtureRoot("bad"), want: []string{"docs/guide/noheader.md"}},
		{name: "no docs/guide directory", root: fixtureRoot("empty")},
		{name: "a root that does not exist", root: filepath.Join(t.TempDir(), "nope")},
		{name: "a text file and a subdirectory are both named", root: fixtureRoot("reject"), wantErr: []string{"docs/guide/notes.txt", "docs/guide/sub/"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := GuidePages(c.root)
			if len(c.wantErr) == 0 {
				if err != nil {
					t.Fatal(err)
				}
			} else {
				if err == nil {
					t.Fatalf("GuidePages(%s) = %v, want an error naming %v", c.root, got, c.wantErr)
				}
				for _, s := range c.wantErr {
					if !strings.Contains(err.Error(), s) {
						t.Errorf("GuidePages(%s) error = %q, want it to name %q", c.root, err, s)
					}
				}
			}
			if !reflect.DeepEqual(got, c.want) {
				t.Errorf("GuidePages(%s) = %v, want %v", c.root, got, c.want)
			}
		})
	}
}

// TestGuidePagesNames is the closed rule for what docs/guide/ may hold, one
// row per shape: a page is a regular file whose name ends in `.md`, in that
// case, directly in the directory. Every other entry is an error naming its
// path, wherever it sorts and whatever sits beside it.
func TestGuidePagesNames(t *testing.T) {
	type entry struct {
		path string // under the root, forward slashes
		kind string // "file", "dir", or "link" (a symlink to a.md)
	}
	file := func(paths ...string) []entry {
		var out []entry
		for _, p := range paths {
			out = append(out, entry{p, "file"})
		}
		return out
	}
	cases := []struct {
		name    string
		entries []entry
		want    []string
		wantErr []string
	}{
		// Pages.
		{name: "one page", entries: file("docs/guide/a.md"), want: []string{"docs/guide/a.md"}},
		{name: "pages are listed by name", entries: file("docs/guide/b.md", "docs/guide/a.md"), want: []string{"docs/guide/a.md", "docs/guide/b.md"}},
		{name: "other names under docs/ are not guide entries", entries: file("docs/guide/a.md", "docs/top.md", "docs/guide.md", "docs/guides/x.md"), want: []string{"docs/guide/a.md"}},
		// `*.md` with an empty stem matched the glob; the suffix rule keeps
		// that, and the file then has to parse like any page.
		{name: "a file named only .md is a page", entries: file("docs/guide/.md"), want: []string{"docs/guide/.md"}},
		{name: "a page whose stem is a dot word", entries: file("docs/guide/.hidden.md"), want: []string{"docs/guide/.hidden.md"}},
		{name: "a page name with a space in it is a page", entries: file("docs/guide/two words.md"), want: []string{"docs/guide/two words.md"}},

		// Not named `*.md` in the lower case: another extension, a case
		// variant, a prefix or an extension of `.md`, padding.
		{name: "X.MD", entries: file("docs/guide/X.MD"), wantErr: []string{"docs/guide/X.MD"}},
		{name: "y.markdown", entries: file("docs/guide/y.markdown"), wantErr: []string{"docs/guide/y.markdown"}},
		{name: "notes.txt", entries: file("docs/guide/notes.txt"), wantErr: []string{"docs/guide/notes.txt"}},
		{name: "a.mdx, an extension of .md", entries: file("docs/guide/a.mdx"), wantErr: []string{"docs/guide/a.mdx"}},
		{name: "a.m, a prefix of .md", entries: file("docs/guide/a.m"), wantErr: []string{"docs/guide/a.m"}},
		{name: "md, no dot", entries: file("docs/guide/md"), wantErr: []string{"docs/guide/md"}},
		{name: "a.md with a trailing space", entries: file("docs/guide/a.md "), wantErr: []string{"docs/guide/a.md "}},
		{name: "a.md with a trailing CR", entries: file("docs/guide/a.md\r"), wantErr: []string{"docs/guide/a.md\r"}},

		// Not a regular file.
		{name: "a subdirectory with a page in it", entries: file("docs/guide/sub/deep.md"), wantErr: []string{"docs/guide/sub/"}},
		{name: "an empty subdirectory", entries: []entry{{"docs/guide/sub", "dir"}}, wantErr: []string{"docs/guide/sub/"}},
		{name: "a directory named like a page", entries: file("docs/guide/dir.md/x.md"), wantErr: []string{"docs/guide/dir.md/"}},
		{name: "a symlink named like a page", entries: append(file("docs/guide/a.md"), entry{"docs/guide/link.md", "link"}), wantErr: []string{"docs/guide/link.md"}},
		{name: "docs/guide itself is a file", entries: file("docs/guide"), wantErr: []string{"docs/guide"}},

		// Where the entry sorts: a bad entry is named before or after the
		// pages, and every bad entry is named, not the first or the last.
		{name: "a bad entry after a page", entries: file("docs/guide/a.md", "docs/guide/notes.txt"), wantErr: []string{"docs/guide/notes.txt"}},
		{name: "a bad entry before a page", entries: file("docs/guide/X.MD", "docs/guide/a.md"), wantErr: []string{"docs/guide/X.MD"}},
		{name: "a bad entry between two pages", entries: file("docs/guide/a.md", "docs/guide/b.txt", "docs/guide/c.md"), wantErr: []string{"docs/guide/b.txt"}},
		{name: "two bad entries are both named", entries: file("docs/guide/sub/deep.md", "docs/guide/notes.txt", "docs/guide/a.md"), wantErr: []string{"docs/guide/notes.txt", "docs/guide/sub/"}},
		{name: "a bad entry before and after the pages", entries: file("docs/guide/X.MD", "docs/guide/a.md", "docs/guide/notes.txt"), wantErr: []string{"docs/guide/X.MD", "docs/guide/notes.txt"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			for _, e := range c.entries {
				p := filepath.Join(root, filepath.FromSlash(e.path))
				var err error
				switch e.kind {
				case "dir":
					err = os.MkdirAll(p, 0o755)
				case "file":
					err = os.MkdirAll(filepath.Dir(p), 0o755)
					if err == nil {
						err = os.WriteFile(p, []byte(hdr), 0o644)
					}
				case "link":
					err = os.Symlink("a.md", p)
				default:
					t.Fatalf("unknown entry kind %q", e.kind)
				}
				if err != nil {
					t.Fatalf("make %s: %v", e.path, err)
				}
			}
			got, err := GuidePages(root)
			if len(c.wantErr) == 0 {
				if err != nil {
					t.Fatalf("GuidePages: %v, want no error", err)
				}
			} else {
				if err == nil {
					t.Fatalf("GuidePages = %v, want an error naming %v", got, c.wantErr)
				}
				for _, s := range c.wantErr {
					if !strings.Contains(err.Error(), s) {
						t.Errorf("GuidePages error = %q, want it to name %q", err, s)
					}
				}
			}
			if !reflect.DeepEqual(got, c.want) {
				t.Errorf("GuidePages = %v, want %v", got, c.want)
			}
		})
	}
}

// TestLoadGuidePages loads the fixture roots: a good root loads both pages
// with their declared start, a bad root reports the page that lacks a
// header, a reject root reports every entry that is not a page, and a root
// with no guide page is one problem, because nothing was checked.
func TestLoadGuidePages(t *testing.T) {
	guides, problems := LoadGuidePages(fixtureRoot("good"))
	if len(problems) != 0 {
		t.Fatalf("good fixture: problems %v", problems)
	}
	if len(guides) != 3 || guides[0].Page != "docs/guide/chapter.md" || guides[1].Page != "docs/guide/failing.md" || guides[2].Page != "docs/guide/session.md" {
		t.Fatalf("good fixture: pages = %+v", guides)
	}
	if guides[0].Start != "scratch" || len(guides[0].Tagged()) != 1 || guides[0].NotRun[12] != "needs a network" {
		t.Errorf("chapter.md = %+v, want start scratch, one tagged block, a not-run reason on line 12", guides[0])
	}
	if len(guides[2].Tagged()) != 2 {
		t.Errorf("session.md = %+v, want two tagged blocks", guides[2])
	}

	guides, problems = LoadGuidePages(fixtureRoot("bad"))
	if len(guides) != 0 || len(problems) != 1 || !strings.Contains(problems[0], "docs/guide/noheader.md:1: no doccheck header") {
		t.Errorf("bad fixture: guides %v, problems %v; want no guide and one problem naming docs/guide/noheader.md:1", guides, problems)
	}

	guides, problems = LoadGuidePages(fixtureRoot("reject"))
	if len(guides) != 0 || len(problems) != 1 || !strings.Contains(problems[0], "docs/guide/notes.txt") || !strings.Contains(problems[0], "docs/guide/sub/") {
		t.Errorf("reject fixture: guides %v, problems %v; want no guide and one problem naming docs/guide/notes.txt and docs/guide/sub/", guides, problems)
	}

	guides, problems = LoadGuidePages(fixtureRoot("empty"))
	if len(guides) != 0 || len(problems) != 1 || !strings.Contains(problems[0], "docs/guide") || !strings.Contains(problems[0], "no guide page") {
		t.Errorf("empty fixture: guides %v, problems %v; want none and one problem saying docs/guide holds no guide page", guides, problems)
	}

	// An entry that is not a regular file is the one problem: no page is
	// loaded beside it.
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "docs", "guide", "dir.md"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "docs", "guide", "a.md"), []byte(hdr), 0o644); err != nil {
		t.Fatal(err)
	}
	if guides, problems = LoadGuidePages(root); len(guides) != 0 || len(problems) != 1 || !strings.Contains(problems[0], "docs/guide/dir.md/") {
		t.Errorf("directory named like a page: guides %v, problems %v; want none and one problem naming docs/guide/dir.md/", guides, problems)
	}
}

// TestGuidePagesInTree is the guard on the real tree and the unit gate for
// guide pages: every entry under docs/guide is a page and every page parses.
// It gives the same verdict as TestDocCheckRunExamples, which loads the same
// pages through LoadGuidePages before it runs their tagged blocks.
func TestGuidePagesInTree(t *testing.T) {
	guides, problems := LoadGuidePages(moduleRoot(t))
	for _, p := range problems {
		t.Error(p)
	}
	t.Logf("%d guide page(s) under %s", len(guides), GuideDir)
}

// TestGuideDocPage checks how a parsed guide maps to a run: its start and
// env come from the header, no guide page installs mangosim, and every guide
// page is marked as one, which is what lets the runner skip it when it has
// no tagged block instead of failing it as the five older pages are failed.
func TestGuideDocPage(t *testing.T) {
	cases := []struct {
		g    Guide
		want docPage
	}{
		{Guide{Page: "docs/guide/a.md", Start: "scratch"}, docPage{name: "docs/guide/a.md", start: "scratch", guide: true}},
		{Guide{Page: "docs/guide/b.md", Start: "module", Env: true}, docPage{name: "docs/guide/b.md", start: "module", mangosimEnv: true, guide: true}},
	}
	for _, c := range cases {
		if got := guideDocPage(c.g); got != c.want {
			t.Errorf("guideDocPage(%+v) = %+v, want %+v", c.g, got, c.want)
		}
	}
}

// TestGuideFixtureRuns runs a loaded fixture page through the same runner
// the five pages use: its tagged blocks pass, and a failing block fails the
// page, so a guide page's blocks are run and not only parsed. A guide page
// runs as one shell session: session.md's second block writes what its
// first one exported, and the same page fails without the session.
func TestGuideFixtureRuns(t *testing.T) {
	guides, problems := LoadGuidePages(fixtureRoot("good"))
	if len(problems) != 0 {
		t.Fatal(problems)
	}
	// What each page leaves in out.txt in its start dir; failing.md leaves
	// nothing, its one block fails.
	wantOut := map[string]string{
		"docs/guide/chapter.md": "hello\n",
		"docs/guide/session.md": "set-by-the-first-block\n",
	}
	for _, g := range guides {
		t.Run(g.Page, func(t *testing.T) {
			start := t.TempDir()
			err := runBlocks(g.Page, g.Tagged(), start, t.TempDir(), os.Environ(), time.Minute, true)
			if g.Page == "docs/guide/failing.md" {
				if err == nil || !strings.Contains(err.Error(), "docs/guide/failing.md:2") {
					t.Errorf("failing page: runBlocks = %v, want a failure at docs/guide/failing.md:2", err)
				}
				return
			}
			if err != nil {
				t.Errorf("runBlocks: %v", err)
			}
			if b, err := os.ReadFile(filepath.Join(start, "out.txt")); err != nil || string(b) != wantOut[g.Page] {
				t.Errorf("the page's blocks did not write %q to out.txt in their start dir: %q, %v", wantOut[g.Page], b, err)
			}
		})
	}

	// The session is what carries the first block's export to the second.
	src, err := os.ReadFile(filepath.Join(fixtureRoot("good"), "docs", "guide", "session.md"))
	if err != nil {
		t.Fatal(err)
	}
	g, err := ParseGuide("docs/guide/session.md", src)
	if err != nil {
		t.Fatal(err)
	}
	if err := runBlocks(g.Page, g.Tagged(), t.TempDir(), t.TempDir(), os.Environ(), time.Minute, false); err == nil ||
		!strings.Contains(err.Error(), "docs/guide/session.md:10: tagged block failed") {
		t.Errorf("session.md without a session: runBlocks = %v, want a failure at docs/guide/session.md:10", err)
	}
}
