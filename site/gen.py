#!/usr/bin/env python3
"""gen.py: turn the repo's Markdown into the Hugo content tree of the docs site.

Usage:
  gen.py [--root DIR] [--nav FILE] [--paths FILE] [--base PATH] [--repo URL] --out DIR
  gen.py --check-built DIR [--base PATH]
  gen.py --latest-release CHANGELOG   (prints vX.Y.Z of the newest released section; the footer's release)

The first form reads the navigation file (site/nav.tsv), copies ONLY the sources it lists into
DIR/content, and writes front matter there; the repo's own files are never changed. For each page:
  - the title is the first `# ` heading, which leaves the body (the theme prints the title);
  - weight, sidebar label, prev/next and the edit link come from the nav;
  - every heading gets an explicit {#id} with GitHub's slug (duplicates get -1, -2, ...), so a
    site anchor is the GitHub anchor by construction;
  - a fence opened with `sh doccheck` becomes `sh`, and whole-line HTML comments are dropped;
  - sections named in the nav's cut column are left out;
  - a relative link to a site page becomes its site URL with the anchor kept, and any other repo
    path becomes a github.com blob (file) or tree (directory) URL;
  - the description is the first prose paragraph, plain text cut at a word boundary to under 160
    characters and never ending in a comma, a semicolon or a colon (headings, code fences, tables and
    admonitions are skipped), or left out.
A folder of slugs that is no page (guide/) gets a generated index page, /docs/guide/, that lists its
pages in nav order; it is left out of the sidebar, which already lists them.
A relative link to a path that does not exist, or an anchor that no heading has, is an error
(rc 1), unless the pair is in KNOWN_DEAD; a KNOWN_DEAD pair no longer seen is an error too.
--paths names the files that exist in the published repository, one per line (build.sh passes the
export listing); without it, the file system under --root decides.

The second form checks a built site: every same-site link resolves to a built page and every
fragment to an id on it, and nothing the browser loads (src=, or href= on a tag other than <a>) comes from a host other than escoza.com or
github.com. rc 1 on any problem, rc 2 on bad usage.
"""
import argparse
import html.parser
import json
import os
import re
import sys
import urllib.parse

REPO = "https://github.com/escoza/mangosim"
BASE = "/mangosim/docs/"

# Dead links a docs fix in flight will remove: (source file, link destination as written). Each is
# built as a GitHub link and reported; an entry no longer seen fails the build, so the list cannot
# outlive the fix.
# Empty today: the dead paths the docs review found (scripts/sweep12h.sh, lab/...) are code spans,
# which are not links, so no listed page has a dead link.
KNOWN_DEAD = set()

FENCE = re.compile(r"^(\s*)(`{3,}|~{3,})(.*)$")
HEADING = re.compile(r"^ {0,3}(#{1,6})[ \t]+(.*?)[ \t]*(?:[ \t]#+[ \t]*)?$")
CODE_SPAN = re.compile(r"(`+)(.+?)\1")
INLINE_LINK = re.compile(r"(!?\[(?:[^\[\]]|\[[^\[\]]*\])*\]\()(<[^>]*>|[^)\s]+)((?:\s+\"[^\"]*\")?\))")
REF_DEF = re.compile(r"^( {0,3}\[[^\]]+\]:[ \t]*)(\S+)(.*)$")
COMMENT_LINE = re.compile(r"^\s*<!--.*-->\s*$")
DESC_MAX = 159  # a description is under 160 characters
# A line that opens a block which is not prose: a list item, a blockquote or admonition, an HTML comment
# or tag, a table row, a shortcode, a link or footnote definition, a thematic break of * or _, indented code.
NOT_PROSE = re.compile(r"^(?: {0,3}(?:[-+*]\s|\d{1,9}[.)]\s|>|<!--|\||\{\{|</?[A-Za-z]|\[[^\]]+\]:"
                       r"|(?:\*+|_+)[ \t]*$)| {4}|\t)")
UNDERLINE = re.compile(r"^ {0,3}(?:=+|-+)[ \t]*$")  # under a setext heading; --- alone is also a break


def fail(msg):
    print("gen: " + msg, file=sys.stderr)


def plain(text):
    """The text GitHub sees in a heading: link targets, code ticks, emphasis and tags dropped."""
    text = re.sub(r"!?\[([^\]]*)\]\([^)]*\)", r"\1", text)
    text = re.sub(r"<[^>]+>", "", text)
    text = text.replace("`", "")
    text = re.sub(r"(\*\*|\*|__)(.+?)\1", r"\2", text)
    return text


def slug(text):
    """github-slugger: lower-case, drop all but letters, digits, '-', '_' and space; space -> '-'."""
    s = plain(text).strip().lower()
    s = "".join(c for c in s if c.isalnum() or c in "-_ ")
    return s.replace(" ", "-")


class Slugger:
    def __init__(self):
        self.seen = {}

    def __call__(self, text):
        base = slug(text)
        out = base
        if out in self.seen:
            while True:
                self.seen[base] += 1
                out = "%s-%d" % (base, self.seen[base])
                if out not in self.seen:
                    break
        self.seen[out] = 0
        return out


def scan(lines):
    """Yield (index, kind, data) for each line: kind is 'fence', 'code', 'heading' or 'text'."""
    fence = None
    for i, line in enumerate(lines):
        m = FENCE.match(line)
        if fence is None and m and not (m.group(2)[0] == "`" and "`" in m.group(3)):
            fence = m.group(2)
            yield i, "fence", m
            continue
        if fence is not None:
            if m and m.group(2)[0] == fence[0] and len(m.group(2)) >= len(fence) and not m.group(3).strip():
                fence = None
                yield i, "fence", None
            else:
                yield i, "code", None
            continue
        h = HEADING.match(line)
        yield i, ("heading" if h else "text"), h


def plain_prose(line):
    """plain() for a prose line: what a code span holds is kept as written (plain() drops <...> as a tag),
    and a reference link [text][ref] keeps its text."""
    spans = []

    def keep(m):
        spans.append(m.group(2))
        return "\x00%d\x00" % (len(spans) - 1)

    line = re.sub(r"\[([^\]]*)\]\[[^\]]*\]", r"\1", line)
    return re.sub("\x00(\\d+)\x00", lambda m: spans[int(m.group(1))], plain(CODE_SPAN.sub(keep, line)))


def clip(text):
    """text cut at its last word boundary within the first 160 characters, without the comma,
    semicolon, colon or space that would end it; '' when it has none or the cut leaves nothing else."""
    if len(text) <= DESC_MAX:
        return text
    cut = text[:DESC_MAX + 1].rfind(" ")
    return text[:cut].rstrip(",;: ") if cut > 0 else ""


def description(lines):
    """The first prose paragraph of a page's kept (line, kind) pairs as plain text, or '' when the page
    has none. Headings, fenced code, tables, admonitions and other blockquotes, lists, comments and
    every other block that is not prose are skipped with the rest of their block, so a lazy
    continuation line is not prose either; a paragraph ends at a blank line or at any of them."""
    prose, skip = [], False
    for line, kind in lines:
        if kind == "text" and UNDERLINE.fullmatch(line):  # what was collected was a setext heading
            prose = []
            continue
        if prose and (kind != "text" or not line.strip() or NOT_PROSE.match(line)):
            break
        if kind in ("fence", "code"):
            continue
        if not line.strip():
            skip = False
        elif not skip and kind != "heading" and not COMMENT_LINE.match(line):
            if NOT_PROSE.match(line):
                skip = True
            else:
                prose.append(line)
    return clip(" ".join(plain_prose(" ".join(prose)).split()))


def parse_nav(path):
    """Rows of the nav file: dicts with kind 'section' or 'page'."""
    rows = []
    with open(path, encoding="utf-8") as f:
        for n, raw in enumerate(f, 1):
            line = raw.rstrip("\n")
            if not line.strip() or line.startswith("#"):
                continue
            cols = line.split("\t")
            if len(cols) != 4:
                raise ValueError("%s:%d: want 4 tab-separated columns, got %d" % (path, n, len(cols)))
            src, slg, label, cut = [c.strip() for c in cols]
            if src == "-":
                if not label or label == "-":
                    raise ValueError("%s:%d: a section row needs a label" % (path, n))
                rows.append({"kind": "section", "label": label, "line": n})
                continue
            if not src.endswith(".md") or src.startswith("/") or ".." in src.split("/"):
                raise ValueError("%s:%d: source %r is not a repo-relative .md path" % (path, n, src))
            if slg != "." and not re.fullmatch(r"[a-z0-9-]+(/[a-z0-9-]+)*", slg):
                raise ValueError("%s:%d: slug %r is not lower-case words and hyphens" % (path, n, slg))
            rows.append({"kind": "page", "src": src, "slug": slg, "label": "" if label == "-" else label,
                         "cut": [] if cut == "-" else [c.strip() for c in cut.split("|")], "line": n})
    pages = [r for r in rows if r["kind"] == "page"]
    for key in ("src", "slug"):
        vals = [r[key] for r in pages]
        dup = sorted({v for v in vals if vals.count(v) > 1})
        if dup:
            raise ValueError("%s: duplicate %s: %s" % (path, key, ", ".join(dup)))
    return rows


def logical(path):
    """Hugo's logical path of a content file: docs/x/_index.md -> /docs/x, docs/y.md -> /docs/y."""
    path = path[: -len(".md")]
    if path.endswith("/_index"):
        path = path[: -len("/_index")]
    return "/" + path


def url_of(slg, base):
    return base if slg == "." else base + slg + "/"


class Page:
    def __init__(self, row, root):
        self.row = row
        self.src = row["src"]
        with open(os.path.join(root, self.src), encoding="utf-8") as f:
            self.lines = f.read().split("\n")
        self.title = None
        self.anchors = set()
        self.ids = {}
        kept = []
        kinds = []
        cut_level = None
        found = set()
        slugger = Slugger()
        for i, kind, m in scan(self.lines):
            line = self.lines[i]
            if kind == "heading":
                level, text = len(m.group(1)), m.group(2)
                sid = slugger(text)
                if cut_level is not None and level <= cut_level:
                    cut_level = None
                if cut_level is None and plain(text).strip() in row["cut"]:
                    cut_level = level
                    found.add(plain(text).strip())
                if cut_level is not None:
                    continue
                if self.title is None and level == 1:
                    self.title = plain(text).strip()
                    continue
                self.ids[i] = sid
                self.anchors.add(sid)
            if cut_level is None:
                kept.append(i)
                kinds.append(kind)
        missing = [c for c in row["cut"] if c not in found]
        if missing:
            raise ValueError("%s: cut heading not found: %s" % (self.src, ", ".join(missing)))
        if self.title is None:
            raise ValueError("%s: no `# ` title heading" % self.src)
        self.kept = kept
        self.description = description(zip((self.lines[i] for i in kept), kinds))


class Gen:
    def __init__(self, root, rows, paths, base, repo, lastmod=None):
        self.root, self.rows, self.base, self.repo = root, rows, base, repo
        self.paths, self.lastmod = paths, lastmod or {}
        self.pages = {}
        for r in rows:
            if r["kind"] == "page":
                self.pages[r["src"]] = Page(r, root)
        self.errors = []
        self.dead_seen = set()

    def exists(self, rel):
        """'file', 'dir' or None for a repo-relative path."""
        rel = rel.rstrip("/")
        if self.paths is not None:
            if rel in self.paths:
                return "file"
            if rel == "" or any(p.startswith(rel + "/") for p in self.paths):
                return "dir"
            return None
        full = os.path.join(self.root, rel)
        if os.path.isfile(full):
            return "file"
        if os.path.isdir(full):
            return "dir"
        return None

    def link(self, page, dest):
        """The site destination for a link written in page; records an error for a dead one."""
        if dest.startswith("<") and dest.endswith(">"):
            dest = dest[1:-1]
        u = urllib.parse.urlsplit(dest)
        if u.scheme or u.netloc or dest.startswith("/"):
            return dest
        frag = u.fragment
        if not u.path:
            if frag and frag not in page.anchors:
                self.errors.append("%s: anchor #%s is on no heading of the page" % (page.src, frag))
            return dest
        rel = os.path.normpath(os.path.join(os.path.dirname(page.src), urllib.parse.unquote(u.path)))
        if rel == ".":
            rel = ""
        if rel.startswith(".."):
            self.errors.append("%s: link %s leaves the repository" % (page.src, dest))
            return dest
        target = self.pages.get(rel)
        if target is None and self.exists(rel) == "dir":
            target = self.pages.get((rel + "/README.md").lstrip("/"))
        if target is not None:
            if frag and frag not in target.anchors:
                self.errors.append("%s: link %s: no heading #%s in %s" % (page.src, dest, frag, target.src))
            out = url_of(target.row["slug"], self.base)
            return out + ("#" + frag if frag else "")
        kind = self.exists(rel)
        if kind is None:
            if (page.src, dest) in KNOWN_DEAD:
                self.dead_seen.add((page.src, dest))
                print("gen: known dead (fixed by the docs PR): %s: %s" % (page.src, dest), file=sys.stderr)
                kind = "file"
            else:
                self.errors.append("%s: link %s: %s does not exist" % (page.src, dest, rel))
                return dest
        out = "%s/%s/main/%s" % (self.repo, "tree" if kind == "dir" else "blob", rel)
        return out + ("?" + u.query if u.query else "") + ("#" + frag if frag else "")

    def rewrite_text(self, page, line):
        spans = []

        def keep(m):
            spans.append(m.group(0))
            return "\x00%d\x00" % (len(spans) - 1)

        masked = CODE_SPAN.sub(keep, line)
        m = REF_DEF.match(masked)
        if m:
            masked = m.group(1) + self.link(page, m.group(2)) + m.group(3)
        else:
            masked = INLINE_LINK.sub(lambda m: m.group(1) + self.link(page, m.group(2)) + m.group(3), masked)
        return re.sub("\x00(\\d+)\x00", lambda m: spans[int(m.group(1))], masked)

    def body(self, page):
        out = []
        kinds = {i: (k, m) for i, k, m in scan(page.lines)}
        for i in page.kept:
            line = page.lines[i]
            kind, m = kinds[i]
            if kind == "fence" and m is not None:
                words = m.group(3).split()
                if "doccheck" in words:
                    words.remove("doccheck")
                    line = m.group(1) + m.group(2) + " ".join(words)
            elif kind == "heading":
                if i in page.ids:
                    line = "%s %s {#%s}" % (m.group(1), self.rewrite_text(page, m.group(2)), page.ids[i])
                else:
                    continue
            elif kind == "text":
                if COMMENT_LINE.match(line):
                    continue
                line = self.rewrite_text(page, line)
            out.append(line)
        return "\n".join(out).strip("\n") + "\n"

    def write(self, out):
        content = os.path.join(out, "content")
        order = [r for r in self.rows if r["kind"] == "page"]
        slugs = {r["slug"] for r in order}
        files = {}
        for r in order:
            s = r["slug"]
            if s == ".":
                files[r["src"]] = ("docs/_index.md", None)
            elif any(o.startswith(s + "/") for o in slugs):
                files[r["src"]] = ("docs/%s/_index.md" % s, None)
            elif "/" in s and s.rsplit("/", 1)[0] not in slugs:
                # A folder that is no page (guide/): a flat file with its URL in front matter.
                files[r["src"]] = ("docs/%s.md" % s.replace("/", "--"), "/docs/%s/" % s)
            else:
                files[r["src"]] = ("docs/%s.md" % s, None)
        weight = 0
        written = []
        nav = [r for r in order if r["slug"] != "."]
        for r in self.rows:
            weight += 10
            if r["kind"] == "section":
                path = "docs/_section-%03d.md" % weight
                fm = {"title": r["label"], "weight": weight, "sidebar": {"separator": True},
                      "build": {"render": "never"}}
                written.append((path, fm, ""))
                continue
            page = self.pages[r["src"]]
            path, url = files[r["src"]]
            fm = {"title": page.title, "weight": weight,
                  "editURL": "%s/edit/main/%s" % (self.repo, r["src"]), "source": r["src"]}
            if page.description:
                fm["description"] = page.description
            if r["label"]:
                fm["linkTitle"] = r["label"]
            if r["slug"] == ".":
                # The docs index lists the sidebar's own sections as headings; a table of contents of
                # them (beside the page, or under Docs in the phone menu) repeats the menu.
                fm["toc"] = False
            if url:
                fm["url"] = url
            fm["prev"] = fm["next"] = False
            if r in nav:
                k = nav.index(r)
                if k > 0:
                    fm["prev"] = logical(files[nav[k - 1]["src"]][0])
                if k + 1 < len(nav):
                    fm["next"] = logical(files[nav[k + 1]["src"]][0])
            if r["src"] in self.lastmod:
                fm["lastmod"] = self.lastmod[r["src"]]
            written.append((path, fm, self.body(page)))
        # A folder that is no page (guide/): an index page of its pages, in nav order, weighted right
        # after the row before its first page (the section label); out of the sidebar, which lists them.
        folders = sorted({s.rsplit("/", 1)[0] for s in slugs if "/" in s and s.rsplit("/", 1)[0] not in slugs})
        for f in folders:
            kids = [r for r in order if r["slug"].startswith(f + "/")]
            items = []
            for n, k in enumerate(kids, 1):
                page = self.pages[k["src"]]
                items.append("%d. [%s](%s)%s" % (n, page.title, url_of(k["slug"], self.base),
                                                 "\n\n   " + page.description if page.description else ""))
            written.append(("docs/%s.md" % f.replace("/", "--"),
                            {"title": f.rsplit("/")[-1].capitalize(), "url": "/docs/%s/" % f,
                             "weight": 10 * self.rows.index(kids[0]) + 1, "sidebar": {"exclude": True},
                             "prev": False, "next": False}, "\n".join(items) + "\n"))
        for src, dest in sorted(KNOWN_DEAD - self.dead_seen):
            self.errors.append("KNOWN_DEAD entry no longer seen, remove it: %s: %s" % (src, dest))
        if self.errors:
            return False
        for path, fm, body in written:
            full = os.path.join(content, path)
            os.makedirs(os.path.dirname(full), exist_ok=True)
            with open(full, "w", encoding="utf-8") as f:
                f.write("---\n" + json.dumps(fm, indent=1, sort_keys=True) + "\n---\n\n" + body)
        with open(os.path.join(content, "_index.md"), "w", encoding="utf-8") as f:
            f.write('---\n{"title": "mangosim"}\n---\n')
        print("gen: wrote %d pages to %s" % (len(order) + len(folders), content), file=sys.stderr)
        return True


class LinkParser(html.parser.HTMLParser):
    def __init__(self):
        super().__init__()
        self.ids, self.refs = set(), []

    def handle_starttag(self, tag, attrs):
        for k, v in attrs:
            if k in ("id", "name") and v:
                self.ids.add(v)
            if k in ("href", "src") and v:
                self.refs.append((tag, k, v))


def check_built(top, base):
    """Errors in a built site: dead same-site links and fragments, and any resource (a src=, or a
    href= on a tag other than <a>) that loads from a host other than escoza.com or github.com.
    A plain <a href> to another host is a link the reader follows, not a request; it is counted."""
    site_base = base.rsplit("docs/", 1)[0] if base.endswith("docs/") else base
    parsed, errors, offsite = {}, [], 0

    def load(path):
        if path not in parsed:
            p = LinkParser()
            with open(path, encoding="utf-8") as f:
                p.feed(f.read())
            parsed[path] = p
        return parsed[path]

    for dirpath, _, names in os.walk(top):
        for name in sorted(names):
            if name.endswith(".html"):
                load(os.path.join(dirpath, name))
    for path in sorted(parsed):
        rel = os.path.relpath(path, top)
        for tag, attr, ref in parsed[path].refs:
            u = urllib.parse.urlsplit(ref)
            if u.scheme in ("http", "https"):
                host = (u.hostname or "").lower()
                if not (host in ("escoza.com", "github.com") or host.endswith(".escoza.com")):
                    if tag == "a" and attr == "href":
                        offsite += 1
                        continue
                    errors.append("%s: %s %s=%s: host %s is not escoza.com or github.com" % (rel, tag, attr, ref, host))
                continue
            if not u.scheme and tag == "a" and not u.path and u.fragment:
                if urllib.parse.unquote(u.fragment) not in parsed[path].ids:
                    errors.append("%s: link %s: no id %s on the page" % (rel, ref, u.fragment))
                continue
            if u.scheme or tag != "a" or not u.path.startswith(site_base):
                continue
            local = os.path.join(top, u.path[len(site_base):])
            if local.endswith("/") or os.path.isdir(local):
                local = os.path.join(local, "index.html")
            if not os.path.isfile(local):
                errors.append("%s: link %s: no built page" % (rel, ref))
                continue
            if u.fragment and urllib.parse.unquote(u.fragment) not in load(local).ids:
                errors.append("%s: link %s: no id %s on the page" % (rel, ref, u.fragment))
    return errors, len(parsed), offsite


RELEASE_HEADING = re.compile(r"^## \[(\d+\.\d+\.\d+)\] - \d{4}-\d{2}-\d{2}\s*$")


def latest_release(text):
    """The newest release in a Keep a Changelog file: the first `## [X.Y.Z] - YYYY-MM-DD` heading,
    as vX.Y.Z (`## [Unreleased]` and anything else are skipped). ValueError when there is none."""
    for line in text.splitlines():
        m = RELEASE_HEADING.match(line)
        if m:
            return "v" + m.group(1)
    raise ValueError("no `## [X.Y.Z] - YYYY-MM-DD` release heading")


def main(argv):
    ap = argparse.ArgumentParser(prog="gen.py")
    ap.add_argument("--root", default=os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
    ap.add_argument("--nav")
    ap.add_argument("--paths")
    ap.add_argument("--lastmod", help="TSV of <path> <ISO date> lines for the last-changed date")
    ap.add_argument("--base", default=BASE)
    ap.add_argument("--repo", default=REPO)
    ap.add_argument("--out")
    ap.add_argument("--check-built")
    ap.add_argument("--latest-release", metavar="CHANGELOG")
    a = ap.parse_args(argv)
    if a.latest_release:
        try:
            with open(a.latest_release, encoding="utf-8") as f:
                print(latest_release(f.read()))
        except (OSError, ValueError) as e:
            fail("%s: %s" % (a.latest_release, e))
            return 1
        return 0
    if a.check_built:
        errors, n, offsite = check_built(a.check_built, a.base)
        for e in errors:
            fail(e)
        print("gen: checked %d built pages, %d problems, %d links to other hosts" % (n, len(errors), offsite),
              file=sys.stderr)
        return 1 if errors else 0
    if not a.out:
        ap.print_usage(sys.stderr)
        return 2
    nav = a.nav or os.path.join(a.root, "site", "nav.tsv")
    try:
        rows = parse_nav(nav)
        paths = None
        if a.paths:
            with open(a.paths, encoding="utf-8") as f:
                paths = {l.strip() for l in f if l.strip()}
            if not paths:
                raise ValueError("%s lists no path" % a.paths)
        lastmod = {}
        if a.lastmod:
            with open(a.lastmod, encoding="utf-8") as f:
                for l in f:
                    p, _, d = l.rstrip("\n").partition("\t")
                    if d:
                        lastmod[p] = d
        g = Gen(a.root, rows, paths, a.base, a.repo, lastmod)
    except (OSError, ValueError) as e:
        fail(str(e))
        return 1
    if not g.write(a.out):
        for e in g.errors:
            fail(e)
        fail("%d dead links or anchors; nothing written" % len(g.errors))
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
