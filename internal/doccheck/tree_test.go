package doccheck

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Pages the fixture trees below are built from. pageShell's opening fence is
// on line 3, so a problem names line 3; pageText is five lines, so pageText
// followed by pageShell has its shell fence on line 8.
const (
	pageNone  = "# page\n\nProse only, no fence.\n"
	pageText  = "# page\n\n```text\noutput\n```\n"
	pageShell = "# page\n\n```sh\nmangosim test ./...\n```\n"
	// pageGuide is a guide page whose one shell block is marked not run.
	pageGuide = hdr + "# page\n\n<!-- doccheck: not run: needs the reader's own cluster -->\n```sh\nmangosim test ./...\n```\n"
)

// docTreePages lists the doc tree under root: README.md and every regular
// file whose name ends in `.md` in any case, at any depth under docs/, as
// paths relative to root with forward slashes, in walk order. Exactly the
// directory docs/internal is left out, by its path: a directory is not
// marked by its name, so docs/guide/internal is walked. Under docs/, an
// entry that is neither a regular file nor a directory (a symlink, to a
// file or to a directory, whatever its name) is an error that names it, as
// GuidePages names one: the walk does not follow a link, so the pages of a
// linked directory would be neither listed nor checked without a word. So
// are a README.md that is not a regular file, a root with no README.md and
// one whose docs/ is not a directory: each would make the list shorter
// without a word.
func docTreePages(root string) ([]string, error) {
	var pages, bad []string
	take := func(rel string, mode fs.FileMode) {
		switch {
		case mode.IsRegular():
			pages = append(pages, rel)
		case mode.IsDir():
			bad = append(bad, rel+"/")
		default:
			bad = append(bad, rel+" (not a regular file)")
		}
	}
	readme, err := os.Lstat(filepath.Join(root, "README.md"))
	if err != nil {
		return nil, fmt.Errorf("README.md under %s: %w", root, err)
	}
	take("README.md", readme.Mode())
	docs := filepath.Join(root, "docs")
	isDir := false // the first directory the walk reports is docs/ itself
	err = filepath.WalkDir(docs, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		switch {
		case d.IsDir() && rel == "docs/internal":
			return filepath.SkipDir
		case d.IsDir():
			isDir = true
		case !d.Type().IsRegular():
			take(rel, d.Type()) // a link, a pipe or a socket: an error whatever its name, since the walk does not follow it
		case strings.EqualFold(filepath.Ext(d.Name()), ".md"):
			take(rel, d.Type())
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("walk %s: %w", docs, err)
	}
	if !isDir {
		return nil, fmt.Errorf("%s is not a directory", docs)
	}
	if len(bad) > 0 {
		return nil, fmt.Errorf("%s: the doc tree is README.md and, under docs/, directories and regular files (the pages are the regular files named *.md in any case); move or rename %s", root, strings.Join(bad, ", "))
	}
	return pages, nil
}

// TestDocTreePages is the closed rule for what the doc tree holds, one row
// per shape, as TestGuidePagesNames is for docs/guide: README.md and every
// regular file named `*.md` in any case, at any depth under docs/, except
// under docs/internal, which is left out only as a directory: as a link it
// is an error like any other. A directory is walked whatever its name, and a
// regular file with another name is left out without an error. Anything
// else under docs/ is an error naming it, wherever it sorts and whatever
// its name: a symlink named like a page or not, to a file or to a directory.
func TestDocTreePages(t *testing.T) {
	type entry struct {
		path string // under the root, forward slashes
		kind string // "file", "dir", "link" (a symlink to a.md), "dirlink" (a symlink to the directory extra/, which holds x.md) or "dangling" (a symlink that is checked not to resolve)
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
		// wantErr holds a substring the error must hold for each entry the
		// error must name; empty means no error.
		wantErr []string
	}{
		// Pages, in walk order.
		{name: "README.md and an empty docs/", entries: append(file("README.md"), entry{"docs", "dir"}), want: []string{"README.md"}},
		{name: "a page under docs/", entries: file("README.md", "docs/a.md"), want: []string{"README.md", "docs/a.md"}},
		{name: "pages at any depth, in walk order", entries: file("README.md", "docs/z.md", "docs/guide/a.md", "docs/sub/deep/b.md"), want: []string{"README.md", "docs/guide/a.md", "docs/sub/deep/b.md", "docs/z.md"}},
		{name: "a file named only .md is a page", entries: file("README.md", "docs/.md"), want: []string{"README.md", "docs/.md"}},
		{name: "a page name with a space in it is a page", entries: file("README.md", "docs/two words.md"), want: []string{"README.md", "docs/two words.md"}},

		// The suffix, in any case.
		{name: "X.MD and y.Md are pages", entries: file("README.md", "docs/X.MD", "docs/y.Md"), want: []string{"README.md", "docs/X.MD", "docs/y.Md"}},

		// Not pages: another extension, a prefix or an extension of `.md`,
		// no dot, padding; and nothing at the module root but README.md.
		{name: "a.mdx, a.m, md, y.markdown", entries: file("README.md", "docs/a.mdx", "docs/a.m", "docs/md", "docs/y.markdown"), want: []string{"README.md"}},
		{name: "a.md with a trailing space or CR, notes.txt", entries: file("README.md", "docs/a.md ", "docs/a.md\r", "docs/notes.txt"), want: []string{"README.md"}},
		{name: "only README.md at the module root", entries: append(file("README.md", "AGENTS.md", "x.md"), entry{"docs", "dir"}), want: []string{"README.md"}},

		// docs/internal is left out, and only that path.
		{name: "docs/internal, at any depth", entries: file("README.md", "docs/internal/record.md", "docs/internal/sub/x.md"), want: []string{"README.md"}},
		{name: "docs/Internal, in another case", entries: file("README.md", "docs/Internal/x.md"), want: []string{"README.md", "docs/Internal/x.md"}},
		{name: "docs/internalx extends the name", entries: file("README.md", "docs/internalx/x.md"), want: []string{"README.md", "docs/internalx/x.md"}},
		{name: "docs/guide/internal is not docs/internal", entries: file("README.md", "docs/guide/internal/z.md"), want: []string{"README.md", "docs/guide/internal/z.md"}},
		{name: "a directory whose path ends in docs/internal", entries: file("README.md", "docs/guide/docs/internal/x.md"), want: []string{"README.md", "docs/guide/docs/internal/x.md"}},
		{name: "a file named docs/internal is not the directory", entries: file("README.md", "docs/aa.md", "docs/internal", "docs/zz.md"), want: []string{"README.md", "docs/aa.md", "docs/zz.md"}},

		// docs/internal is left out only as a directory. As a symlink it is an
		// error naming it, whatever it points at: the walk does not resolve a
		// link, so a linked directory of pages and a dangling one look the same
		// to it, and skipping either without a word would hide those pages.
		// The link kind points at a.md, which the dangling row does not make.
		{name: "docs/internal is a symlink to a directory", entries: []entry{{"README.md", "file"}, {"docs/internal", "dirlink"}}, wantErr: []string{"docs/internal (not a regular file)"}},
		{name: "docs/internal is a symlink to a file", entries: append(file("README.md", "docs/a.md"), entry{"docs/internal", "link"}), wantErr: []string{"docs/internal (not a regular file)"}},
		{name: "docs/internal is a dangling symlink", entries: []entry{{"README.md", "file"}, {"docs", "dir"}, {"docs/internal", "link"}}, wantErr: []string{"docs/internal (not a regular file)"}},

		// A directory is not a page, whatever its name; a symlink is an
		// error, whatever its name and whatever it points at, and each one is
		// named.
		{name: "a directory named like a page is not one; its files are", entries: file("README.md", "docs/dir.md/x.md"), want: []string{"README.md", "docs/dir.md/x.md"}},
		{name: "a symlink named like a page", entries: append(file("README.md", "docs/a.md"), entry{"docs/link.md", "link"}), wantErr: []string{"docs/link.md"}},
		{name: "a symlink named x.md, to a directory", entries: []entry{{"README.md", "file"}, {"docs/x.md", "dirlink"}}, wantErr: []string{"docs/x.md (not a regular file)"}},
		{name: "a symlink to a directory, not named like a page", entries: append(file("README.md", "docs/a.md"), entry{"docs/more", "dirlink"}), wantErr: []string{"docs/more (not a regular file)"}},
		{name: "a symlink not named like a page, under a subdirectory", entries: append(file("README.md", "docs/guide/ch.md"), entry{"docs/guide/examples", "dirlink"}), wantErr: []string{"docs/guide/examples (not a regular file)"}},
		{name: "a symlink to a page, not named like a page", entries: append(file("README.md", "docs/a.md"), entry{"docs/notes.txt", "link"}), wantErr: []string{"docs/notes.txt (not a regular file)"}},
		{name: "a dangling symlink not named like a page", entries: []entry{{"README.md", "file"}, {"docs", "dir"}, {"docs/notes.txt", "dangling"}}, wantErr: []string{"docs/notes.txt (not a regular file)"}},
		{name: "README.md is a directory", entries: append(file("README.md/x.md"), entry{"docs", "dir"}), wantErr: []string{"README.md/"}},
		{name: "README.md is a symlink", entries: []entry{{"README.md", "link"}, {"docs", "dir"}}, wantErr: []string{"README.md (not a regular file)"}},
		{name: "docs is a symlink to a directory", entries: []entry{{"README.md", "file"}, {"docs", "dirlink"}}, wantErr: []string{"is not a directory"}},
		{name: "two non-regular entries are both named", entries: []entry{{"README.md", "link"}, {"docs", "dir"}, {"docs/link.md", "link"}}, wantErr: []string{"README.md (not a regular file)", "docs/link.md"}},
		{name: "a linked directory and a symlink named like a page are both named", entries: append(file("README.md"), entry{"docs/a.md", "dirlink"}, entry{"docs/more", "dirlink"}), wantErr: []string{"docs/a.md (not a regular file)", "docs/more (not a regular file)"}},

		// Nothing to walk: an error, never a shorter list.
		{name: "no README.md", entries: file("docs/a.md"), wantErr: []string{"README.md"}},
		{name: "no docs/", entries: file("README.md"), wantErr: []string{"docs"}},
		{name: "docs is a file", entries: file("README.md", "docs"), wantErr: []string{"is not a directory"}},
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
						err = os.WriteFile(p, []byte(pageText), 0o644)
					}
				case "link":
					err = os.Symlink("a.md", p)
				case "dirlink":
					// The target is a directory outside docs/ holding a page with a shell block, as a linked
					// examples directory would hold one; the link is absolute, so it resolves from any depth.
					extra := filepath.Join(root, "extra")
					err = os.MkdirAll(filepath.Dir(p), 0o755)
					if err == nil {
						err = os.MkdirAll(extra, 0o755)
					}
					if err == nil {
						err = os.WriteFile(filepath.Join(extra, "x.md"), []byte(pageShell), 0o644)
					}
					if err == nil {
						err = os.Symlink(extra, p)
					}
				case "dangling":
					// The target is a name no kind makes, and a stat through the link must say not-exist: so
					// the row's name holds whatever else the row lists, unlike the link kind, which points at
					// a.md and dangles only when the row leaves that page out. The walk does not resolve a
					// link, so a resolving one and a dangling one get the same error; only this check tells.
					err = os.Symlink("gone.md", p)
					if _, statErr := os.Stat(p); err == nil && !os.IsNotExist(statErr) {
						t.Fatalf("%s: stat through the link = %v, want not-exist: the dangling kind must not resolve", e.path, statErr)
					}
				default:
					t.Fatalf("unknown entry kind %q", e.kind)
				}
				if err != nil {
					t.Fatalf("make %s: %v", e.path, err)
				}
			}
			got, err := docTreePages(root)
			if len(c.wantErr) == 0 && err != nil {
				t.Fatalf("docTreePages = %v, want no error", err)
			}
			for _, s := range c.wantErr {
				if err == nil || !strings.Contains(err.Error(), s) {
					t.Errorf("docTreePages error = %v, want one naming %q", err, s)
				}
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("docTreePages = %q, want %q", got, c.want)
			}
		})
	}
}

// unregisteredPage is a page of the doc tree that is neither in docPages nor
// a guide page and holds, or may hold, a shell fence: no rule runs or marks
// its blocks, and reason says why that is accepted.
type unregisteredPage struct {
	page   string // path relative to the module root
	reason string // why its shell fences are neither run nor marked (shown when the row goes stale)
}

// unregisteredPages is the explicit list. A row whose page is not in the doc
// tree, or that Parse shows to hold no shell fence, is a failure too
// (registrationProblems), so a row cannot outlive its page. A page Parse
// rejects is a failure on any list: a row stands for the shell fences of a
// page, never for a shape the parser stops at.
var unregisteredPages = []unregisteredPage{
	{"docs/compatibility.md", "each block stands for the reader's own module (`./...`, `./yourpkg`), so nothing here can run it"},
	{"docs/troubleshooting.md", "a recorded session: `$` prompts mixed with the output of a run that exits 1 by design"},
	{"docs/detection.md", "the two commands reproduce counts of one measured line of each table: the planted-bug one exits 1 by design, and each runs 200 seeds of simulator time"},
}

// firstShellFence returns the line of the opening fence of page's first
// block in a shell language, tagged or not; 0 when the page holds none. A
// page Parse rejects is an error, never a page without a shell fence: the
// parser stops at the first shape it does not recognise, and what follows
// is unseen.
func firstShellFence(root, page string) (int, error) {
	src, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(page)))
	if err != nil {
		return 0, fmt.Errorf("%s: %w", page, err)
	}
	blocks, err := Parse(page, src)
	if err != nil {
		return 0, err
	}
	for _, b := range blocks {
		if isShellLang(b.Lang()) {
			return b.Start, nil
		}
	}
	return 0, nil
}

// registrationProblems returns one problem per page of the doc tree under
// root that holds a shell fence no rule covers, one per page Parse rejects,
// and one per stale row of listed. A page is covered when it is in tabled
// (docPages: Check and the runner), in the guide listing (ParseGuide), or
// in listed; or when Parse shows it to hold no fence in a shell language. A
// page Parse rejects is never shown free of shell fences: the parser stops
// at the first shape it does not recognise and what follows is unseen. So
// such a page fails on any list (a row stands for a page's shell fences,
// never for its shape), and its row, if any, is neither used nor judged
// stale: it is judged once the page parses. A page that is not covered
// fails naming the page and the line of its first shell fence; a page Parse
// rejects fails naming the page and the line the parser stopped at.
func registrationProblems(root string, tabled []string, listed []unregisteredPage) []string {
	pages, err := docTreePages(root)
	if err != nil {
		return []string{err.Error()}
	}
	var problems []string
	guides, err := GuidePages(root)
	if err != nil {
		// The guide listing is closed and reports its own problem here.
		// With no listing no page passes as a guide page, so a guide page
		// that holds a shell fence is named below as well.
		problems = append(problems, err.Error())
		guides = nil
	}
	needed := make([]bool, len(listed))
	for _, page := range pages {
		if slices.Contains(tabled, page) || slices.Contains(guides, page) {
			continue
		}
		line, err := firstShellFence(root, page)
		if line == 0 && err == nil {
			continue // no shell fence: nothing to run or mark, and no row of the list speaks for it
		}
		i := slices.IndexFunc(listed, func(u unregisteredPage) bool { return u.page == page })
		switch {
		case err != nil:
			problems = append(problems, fmt.Sprintf("%s: not shown free of shell fences: %v; fix the page's shape: a list row stands for a page's shell fences, never for a page Parse rejects", page, err))
			if i >= 0 {
				needed[i] = true // the row waits here, not stale: it is judged once its page parses
			}
		case i >= 0:
			needed[i] = true
		case line > 0:
			problems = append(problems, fmt.Sprintf("%s:%d: shell fence on a page no rule covers: the page is in neither docPages nor %s nor unregisteredPages; tag its blocks `sh doccheck` and add it to docPages, make it a guide page, or list it with a reason", page, line, GuideDir))
		}
	}
	for i, u := range listed {
		if !needed[i] {
			problems = append(problems, fmt.Sprintf("stale unregistered-pages row: %s is not in the doc tree, or Parse shows no shell fence on it (reason was: %s)", u.page, u.reason))
		}
	}
	return problems
}

// docPageNames are the pages of the page table, by name.
func docPageNames() []string {
	var names []string
	for _, p := range docPages {
		names = append(names, p.name)
	}
	return names
}

// writeTree writes a fixture doc tree under root: each key of files is a
// slash path relative to root, a file with the value as its content; the
// directories it needs are made.
func writeTree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for rel, text := range files {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("write %s: %v", rel, err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatalf("write %s: %v", rel, err)
		}
	}
}

// TestDocPageRegistration is the closed rule for a page that is neither in
// the page table nor a guide page: Parse must show it to hold no shell
// fence, or it must be on the list; a page Parse rejects fails on any list;
// and the list must not go stale. One row per shape, each naming the page
// and the line it expects.
func TestDocPageRegistration(t *testing.T) {
	// Every shell spelling, in upper case, each on its own page.
	langs := map[string]string{"README.md": pageText}
	var langsWant []string
	for i, lang := range shellLangs {
		langs[fmt.Sprintf("docs/l%d.md", i)] = "# page\n\n```" + strings.ToUpper(lang) + "\necho hi\n```\n"
		langsWant = append(langsWant, fmt.Sprintf("docs/l%d.md:3: shell fence", i))
	}
	indented := "# page\n\n   ```sh\necho hi\n   ```\n"
	const stale = "is not in the doc tree, or Parse shows no shell fence on it (reason was: "
	cases := []struct {
		name string
		// files is the fixture tree (see writeTree).
		files map[string]string
		// listed is the list the check is given.
		listed []unregisteredPage
		// tabled is the page table the check is given; nil is the real docPages.
		tabled []string
		// want holds a substring of each expected problem, in order.
		want []string
	}{
		// Registered: no shell fence, under docs/internal, the page table, a
		// guide page, the list.
		{name: "no shell fence", files: map[string]string{"README.md": pageNone, "docs/x.md": pageText, "docs/empty.md": ""}},
		{name: "under docs/internal", files: map[string]string{"README.md": pageText, "docs/internal/record.md": pageShell}},
		{name: "a page of the table", files: map[string]string{"README.md": pageShell, "docs/demo.md": pageShell}},
		{name: "a guide page", files: map[string]string{"README.md": pageText, "docs/guide/ch.md": pageGuide}},
		{name: "on the list", files: map[string]string{"README.md": pageText, "docs/x.md": pageShell}, listed: []unregisteredPage{{"docs/x.md", "shown, not run"}}},

		// Not registered: the page and its first shell fence's line are named.
		{name: "docs/x.md", files: map[string]string{"README.md": pageText, "docs/x.md": pageShell}, want: []string{"docs/x.md:3: shell fence"}},
		{name: "docs/X.MD", files: map[string]string{"README.md": pageText, "docs/X.MD": pageShell}, want: []string{"docs/X.MD:3: shell fence"}},
		{name: "docs/sub/y.md", files: map[string]string{"README.md": pageText, "docs/sub/y.md": pageShell}, want: []string{"docs/sub/y.md:3: shell fence"}},
		{name: "README.md without a row in the table", files: map[string]string{"README.md": pageShell, "docs/x.md": pageText}, tabled: []string{}, want: []string{"README.md:3: shell fence"}},
		{name: "docs/guide/internal/z.md is not a guide page", files: map[string]string{"README.md": pageText, "docs/guide/internal/z.md": pageShell}, want: []string{"docs/guide/internal/", "docs/guide/internal/z.md:3: shell fence"}},
		{name: "listing one page does not cover another", files: map[string]string{"README.md": pageText, "docs/compatibility.md": pageShell, "docs/x.md": pageShell}, listed: []unregisteredPage{{"docs/compatibility.md", "shown"}}, want: []string{"docs/x.md:3: shell fence"}},
		{name: "the first shell fence is named, not a later one", files: map[string]string{"README.md": pageText, "docs/x.md": pageText + pageShell + pageShell}, want: []string{"docs/x.md:8: shell fence"}},
		{name: "a bare fence before it is no excuse", files: map[string]string{"README.md": pageText, "docs/x.md": "```\noutput\n```\n\n" + pageShell}, want: []string{"docs/x.md:7: shell fence"}},
		{name: "an uncovered page that sorts first", files: map[string]string{"README.md": pageText, "docs/a.md": pageShell, "docs/z.md": pageText}, want: []string{"docs/a.md:3: shell fence"}},
		{name: "an uncovered page that sorts last", files: map[string]string{"README.md": pageText, "docs/a.md": pageText, "docs/z.md": pageShell}, want: []string{"docs/z.md:3: shell fence"}},
		{name: "a tagged block is a shell fence too", files: map[string]string{"README.md": pageText, "docs/x.md": "# page\n\n```sh doccheck\necho hi\n```\n"}, want: []string{"docs/x.md:3: shell fence"}},
		{name: "every shell spelling, in any case", files: langs, want: langsWant},
		{name: "trailing spaces after the language", files: map[string]string{"README.md": pageText, "docs/x.md": "# page\n\n```sh   \necho hi\n```\n"}, want: []string{"docs/x.md:3: shell fence"}},
		{name: "CRLF keeps the line", files: map[string]string{"README.md": pageText, "docs/x.md": strings.ReplaceAll(pageShell, "\n", "\r\n")}, want: []string{"docs/x.md:3: shell fence"}},
		{name: "a page name with a space in it", files: map[string]string{"README.md": pageText, "docs/two words.md": pageShell}, want: []string{"docs/two words.md:3: shell fence"}},

		// A page Parse rejects is not shown free of shell fences: a problem
		// on any list, naming the page and the line the parser stopped at.
		{name: "an indented fence", files: map[string]string{"README.md": pageText, "docs/x.md": indented}, want: []string{"docs/x.md: not shown free of shell fences: docs/x.md:3: line holds a fence marker but is not a fence at column 0 (a blockquote, list marker, indent or inline fence); the doc pages fence at column 0; fix the page's shape: a list row stands for a page's shell fences, never for a page Parse rejects"}},
		{name: "an unknown fence language", files: map[string]string{"README.md": pageText, "docs/x.md": "# page\n\n```json\n{}\n```\n"}, want: []string{"docs/x.md: not shown free of shell fences: docs/x.md:3:"}},
		{name: "an HTML code block", files: map[string]string{"README.md": pageText, "docs/x.md": "# page\n\n<pre lang=\"sh\">\necho hi\n</pre>\n"}, want: []string{"docs/x.md: not shown free of shell fences: docs/x.md:3:"}},
		{name: "an unterminated block", files: map[string]string{"README.md": pageText, "docs/x.md": pageText + "```sh\necho hi\n"}, want: []string{"docs/x.md: not shown free of shell fences: docs/x.md:6:"}},

		// A listed page Parse rejects fails the same way: a row stands for a
		// page's shell fences, never for its shape. Exactly one problem, so
		// the row is neither used nor judged stale; another row is as usual.
		{name: "a listed page Parse rejects fails, and its row is not stale", files: map[string]string{"README.md": pageText, "docs/x.md": indented}, listed: []unregisteredPage{{"docs/x.md", "bare fences indented in a list"}}, want: []string{"docs/x.md: not shown free of shell fences: docs/x.md:3:"}},
		{name: "a listed page with an unterminated block fails the same way", files: map[string]string{"README.md": pageText, "docs/x.md": pageText + "```sh\necho hi\n"}, listed: []unregisteredPage{{"docs/x.md", "shown"}}, want: []string{"docs/x.md: not shown free of shell fences: docs/x.md:6:"}},
		{name: "a listed page Parse rejects, first of two rows", files: map[string]string{"README.md": pageText, "docs/x.md": indented, "docs/y.md": pageShell}, listed: []unregisteredPage{{"docs/x.md", "rejected"}, {"docs/y.md", "shown"}}, want: []string{"docs/x.md: not shown free of shell fences: docs/x.md:3:"}},
		{name: "a listed page Parse rejects, last of two rows", files: map[string]string{"README.md": pageText, "docs/a.md": pageShell, "docs/z.md": indented}, listed: []unregisteredPage{{"docs/a.md", "shown"}, {"docs/z.md", "rejected"}}, want: []string{"docs/z.md: not shown free of shell fences: docs/z.md:3:"}},
		{name: "a listed page Parse rejects, beside a stale row", files: map[string]string{"README.md": pageText, "docs/x.md": indented, "docs/z.md": pageText}, listed: []unregisteredPage{{"docs/x.md", "rejected"}, {"docs/z.md", "was run by hand"}}, want: []string{"docs/x.md: not shown free of shell fences: docs/x.md:3:", "stale unregistered-pages row: docs/z.md " + stale + "was run by hand)"}},
		{name: "a listed page Parse rejects, beside an unlisted page with a shell fence", files: map[string]string{"README.md": pageText, "docs/x.md": indented, "docs/y.md": pageShell}, listed: []unregisteredPage{{"docs/x.md", "rejected"}}, want: []string{"docs/x.md: not shown free of shell fences: docs/x.md:3:", "docs/y.md:3: shell fence"}},

		// The list cannot go stale: the page is gone, or holds no shell
		// fence; whether the stale row sorts first or last; a duplicate.
		{name: "a listed page with no shell fence", files: map[string]string{"README.md": pageText, "docs/x.md": pageText}, listed: []unregisteredPage{{"docs/x.md", "was run by hand"}}, want: []string{"stale unregistered-pages row: docs/x.md " + stale + "was run by hand)"}},
		{name: "a listed page that is gone", files: map[string]string{"README.md": pageText, "docs/y.md": pageText}, listed: []unregisteredPage{{"docs/x.md", "moved away"}}, want: []string{"stale unregistered-pages row: docs/x.md " + stale + "moved away)"}},
		{name: "the first of two listed pages is gone", files: map[string]string{"README.md": pageText, "docs/y.md": pageShell}, listed: []unregisteredPage{{"docs/x.md", "gone"}, {"docs/y.md", "shown"}}, want: []string{"stale unregistered-pages row: docs/x.md is"}},
		{name: "the last of two listed pages is gone", files: map[string]string{"README.md": pageText, "docs/x.md": pageShell}, listed: []unregisteredPage{{"docs/x.md", "shown"}, {"docs/y.md", "gone"}}, want: []string{"stale unregistered-pages row: docs/y.md is"}},
		{name: "a page listed twice: the second row is stale", files: map[string]string{"README.md": pageText, "docs/x.md": pageShell}, listed: []unregisteredPage{{"docs/x.md", "one"}, {"docs/x.md", "two"}}, want: []string{"stale unregistered-pages row: docs/x.md " + stale + "two)"}},

		// The walk's own errors come through the check.
		{name: "docs is a file", files: map[string]string{"README.md": pageText, "docs": "not a directory"}, want: []string{"is not a directory"}},
		{name: "no README.md", files: map[string]string{"docs/x.md": pageText}, want: []string{"README.md"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			writeTree(t, root, c.files)
			tabled := c.tabled
			if tabled == nil {
				tabled = docPageNames()
			}
			got := registrationProblems(root, tabled, c.listed)
			if len(got) != len(c.want) {
				t.Fatalf("registrationProblems = %q, want %d problem(s) holding %q", got, len(c.want), c.want)
			}
			for i, s := range c.want {
				if !strings.Contains(got[i], s) {
					t.Errorf("problem %d = %q, want it to hold %q", i, got[i], s)
				}
			}
		})
	}
}

// TestDocPageRegistrationInTree is the guard on the real tree and the unit
// gate for every page outside the page table and docs/guide (it parses and
// runs nothing): a page under README.md and docs/ that holds a shell fence
// is in the page table (TestDocCheckPages, TestDocCheckRunExamples), is a
// guide page (ParseGuide), or is on unregisteredPages for a stated reason.
// A page added anywhere else with a ```sh block fails here, naming the page
// and the fence's line. So does a page Parse rejects, on any list, and an
// entry under docs/ that is neither a regular file nor a directory.
func TestDocPageRegistrationInTree(t *testing.T) {
	root := moduleRoot(t)
	pages, err := docTreePages(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%d page(s) in the doc tree", len(pages))
	for _, problem := range registrationProblems(root, docPageNames(), unregisteredPages) {
		t.Error(problem)
	}
}
