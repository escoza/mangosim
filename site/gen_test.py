#!/usr/bin/env python3
"""Tests for gen.py: run it on a small fixture repo and read what it writes.

Run: python3 site/gen_test.py (stdlib only). GEN_PY=<path> runs the rows against another gen.py,
which is how the mutants in the PR were checked.
"""
import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
import unittest

GEN = os.environ.get("GEN_PY") or os.path.join(os.path.dirname(os.path.abspath(__file__)), "gen.py")

FILES = {
    "docs/README.md": "# Docs\n\nRead [A](a.md), the [tool](../scripts/tool.sh) and the [examples](../examples/).\n",
    "docs/a.md": ("# Page A\n\n## Setup\n\none\n\n## Setup\n\nSee [again](#setup-1) and [usage](b.md#usage).\n\n"
                  "```sh doccheck\necho hi\n```\n"),
    "docs/b.md": "# Page B\n\n## Usage\n\nBack to [A](a.md#setup).\n",
    "docs/hidden.md": "# Hidden\n\nNot in the nav.\n",
    "docs/guide/02-second.md": "# Page G2\n\n## Hidden\n\nsecret text.\n\nSecond chapter.\n",
    "docs/guide/01-first.md": "# Page G1\n\nFirst chapter.\n",
    "scripts/tool.sh": "#!/bin/sh\n",
    "examples/x/main.go": "package main\n",
}
# guide/second is listed before guide/first, the reverse of their names: the folder index follows the nav.
NAV = ("docs/README.md\t.\t-\t-\n-\t-\tPart\t-\ndocs/a.md\ta\t-\t-\ndocs/b.md\tb\t-\t-\n"
       "-\t-\tGuide\t-\ndocs/guide/02-second.md\tguide/second\t-\tHidden\ndocs/guide/01-first.md\tguide/first\t-\t-\n")


class GenTest(unittest.TestCase):
    def setUp(self):
        self.dir = tempfile.mkdtemp(prefix="gen_test.")
        self.addCleanup(shutil.rmtree, self.dir)
        self.root = os.path.join(self.dir, "repo")
        for rel, text in FILES.items():
            self.put(rel, text)
        self.nav = os.path.join(self.dir, "nav.tsv")
        with open(self.nav, "w", encoding="utf-8") as f:
            f.write(NAV)
        self.out = os.path.join(self.dir, "out")

    def put(self, rel, text):
        p = os.path.join(self.root, rel)
        os.makedirs(os.path.dirname(p), exist_ok=True)
        with open(p, "w", encoding="utf-8") as f:
            f.write(text)

    def gen(self):
        return subprocess.run([sys.executable, GEN, "--root", self.root, "--nav", self.nav, "--out", self.out],
                              capture_output=True, text=True, timeout=60)

    def page(self, rel):
        """Front matter and body of a written content file."""
        with open(os.path.join(self.out, "content", rel), encoding="utf-8") as f:
            text = f.read()
        _, fm, body = text.split("---\n", 2)
        return json.loads(fm), body

    def built(self):
        found = []
        for d, _, names in os.walk(os.path.join(self.out, "content")):
            found += [os.path.relpath(os.path.join(d, n), self.out) for n in names]
        return sorted(found)

    def assertFails(self, r, want):
        self.assertEqual(r.returncode, 1, r.stderr)
        self.assertIn(want, r.stderr)
        self.assertFalse(os.path.exists(os.path.join(self.out, "content")), "wrote pages despite an error")

    def test_clean_fixture_builds(self):
        r = self.gen()
        self.assertEqual(r.returncode, 0, r.stderr)
        fm, _ = self.page("docs/a.md")
        self.assertEqual(fm["title"], "Page A")
        self.assertEqual(fm["editURL"], "https://github.com/escoza/mangosim/edit/main/docs/a.md")
        self.assertEqual(fm["description"], "one")
        self.assertEqual(self.page("docs/_index.md")[0]["description"], "Read A, the tool and the examples.")

    def test_dead_link_fails(self):
        self.put("docs/b.md", FILES["docs/b.md"] + "\nSee [gone](missing.md).\n")
        self.assertFails(self.gen(), "link missing.md: docs/missing.md does not exist")

    def test_dead_anchor_on_another_page_fails(self):
        self.put("docs/b.md", FILES["docs/b.md"] + "\nSee [nope](a.md#nope).\n")
        self.assertFails(self.gen(), "no heading #nope in docs/a.md")

    def test_dead_anchor_on_the_same_page_fails(self):
        self.put("docs/b.md", FILES["docs/b.md"] + "\nSee [nope](#nope).\n")
        self.assertFails(self.gen(), "anchor #nope is on no heading")

    def test_duplicate_heading_gets_suffix(self):
        self.assertEqual(self.gen().returncode, 0)
        _, body = self.page("docs/a.md")
        self.assertIn("## Setup {#setup}\n", body)
        self.assertIn("## Setup {#setup-1}\n", body)
        self.assertIn("(#setup-1)", body)

    def test_link_to_site_page_becomes_site_url(self):
        self.assertEqual(self.gen().returncode, 0)
        _, body = self.page("docs/a.md")
        self.assertIn("[usage](/mangosim/docs/b/#usage)", body)

    def test_non_site_path_becomes_github_url(self):
        self.assertEqual(self.gen().returncode, 0)
        _, body = self.page("docs/_index.md")
        self.assertIn("[tool](https://github.com/escoza/mangosim/blob/main/scripts/tool.sh)", body)
        self.assertIn("[examples](https://github.com/escoza/mangosim/tree/main/examples)", body)

    def test_unlisted_md_not_built(self):
        self.assertEqual(self.gen().returncode, 0)
        built = self.built()
        self.assertEqual(built, ["content/_index.md", "content/docs/_index.md", "content/docs/_section-020.md",
                                 "content/docs/_section-050.md", "content/docs/a.md", "content/docs/b.md",
                                 "content/docs/guide--first.md", "content/docs/guide--second.md",
                                 "content/docs/guide.md"])

    def test_doccheck_fence_becomes_sh(self):
        self.assertEqual(self.gen().returncode, 0)
        _, body = self.page("docs/a.md")
        self.assertIn("```sh\necho hi\n```", body)
        self.assertNotIn("doccheck", body)

    def test_folder_index_lists_pages_in_nav_order(self):
        r = self.gen()
        self.assertEqual(r.returncode, 0, r.stderr)
        fm, body = self.page("docs/guide.md")
        self.assertEqual([fm[k] for k in ("title", "url", "weight", "sidebar", "prev", "next")],
                         ["Guide", "/docs/guide/", 51, {"exclude": True}, False, False])  # after the label (50)
        self.assertEqual(re.findall(r"\d+\. \[([^\]]+)\]\(([^)]+)\)", body),
                         [("Page G2", "/mangosim/docs/guide/second/"), ("Page G1", "/mangosim/docs/guide/first/")])

    def test_description_is_first_prose_paragraph(self):
        # (the lines of guide/second after its title, its cut section and a heading; None for no description)
        rows = [
            ("## Setup\n\none paragraph.\n\nanother.", "one paragraph."),
            ("## Setup\none paragraph.", "one paragraph."),  # no blank line after the heading
            ("para one.\n```\ncode\n```\nafter the fence", "para one."),  # a fence ends a paragraph
            ("```sh\necho hi\n```\n\nafter the fence", "after the fence"),
            ("| a | b |\n|---|---|\n| 1 | 2 |\n\nafter the table", "after the table"),
            ("> [!NOTE]\n> note text\nlazy line\n\nafter the note", "after the note"),
            ("- item one\n- item two\n\nafter the list", "after the list"),
            ("{{< callout note >}}\nText.\n{{< /callout >}}\n\nafter the callout", "after the callout"),
            ('<div class="x">\nwrapped\n</div>\n\nafter the html', "after the html"),
            ("<!-- doccheck: start=scratch -->\nafter the comment", "after the comment"),
            ("para one.\n<!-- doccheck: not run: x -->\nmore text", "para one."),
            ("    indented code\n\n\ttab indented\n\nafter the code", "after the code"),
            ("---\n\nafter the rule", "after the rule"),
            ("***\n\n___\n\nafter the rule", "after the rule"),
            ("Setext heading\n=====\n\nafter setext", "after setext"),
            ("[ref]: https://example.com\n\n[link text][ref] follows.", "link text follows."),
            ("line one\nline two   with   gaps  \n\nnext", "line one line two with gaps"),
            ("line one\r\nline two\r\n\r\nnext", "line one line two"),  # CRLF line ends
            ("See [the page](../a.md#setup), `go test -exec 'mangosim exec' <x>` and *emph* **strong**.",
             "See the page, go test -exec 'mangosim exec' <x> and emph strong."),
            ("#1 and -> and 1.5 are prose # not a comment", "#1 and -> and 1.5 are prose # not a comment"),
            ("## Only a heading\n\n| a |\n|---|---|\n| b |\n\n```\ncode\n```\n\n> [!NOTE]\n> note", None),
            ("", None),
            # 159 characters is kept whole; longer text is cut at its last word boundary within its first
            # 160 characters; with none there, it has no description
            ("a" * 100 + " " + "b" * 58, "a" * 100 + " " + "b" * 58),
            ("a" * 155 + " bbbb", "a" * 155),  # 160
            ("a" * 159 + " b", "a" * 159),  # 161: the space is the 160th character
            ("a" * 100 + " bbbb " + "c" * 60, "a" * 100 + " bbbb"),  # 166: the last boundary before 160
            ("a " + "b" * 159, "a"),  # 161: the only word boundary is after the first character
            ("a" * 200, None),
            # a cut that would end in a comma, a semicolon or a colon loses it; a full stop there is
            # kept; a cut that leaves nothing else has no description
            ("a" * 100 + ", " + "b" * 60, "a" * 100),  # 162: the last boundary is after a comma
            ("a" * 100 + "; " + "b" * 60, "a" * 100),
            ("a" * 100 + ": " + "b" * 60, "a" * 100),
            ("a" * 100 + ". " + "b" * 60, "a" * 100 + "."),
            (", " + "a" * 200, None),
            (":root " + "a" * 200, ":root"),  # only the end is stripped
        ]
        for text, want in rows:
            with self.subTest(text=text[:40]):
                self.put("docs/guide/02-second.md", "# Page G2\n\n## Hidden\n\nsecret text.\n\n## Usage\n\n" + text)
                r = self.gen()
                self.assertEqual(r.returncode, 0, r.stderr)
                self.assertEqual(self.page("docs/guide--second.md")[0].get("description"), want)



class LatestReleaseTest(unittest.TestCase):
    """gen.py --latest-release: the footer's release comes from CHANGELOG.md, never from a hand-kept value."""

    def run_on(self, text):
        d = tempfile.mkdtemp(prefix="gen_test_rel.")
        self.addCleanup(shutil.rmtree, d)
        p = os.path.join(d, "CHANGELOG.md")
        with open(p, "w", encoding="utf-8") as f:
            f.write(text)
        return subprocess.run([sys.executable, GEN, "--latest-release", p], capture_output=True, text=True)

    def test_newest_released_section_skips_unreleased(self):
        r = self.run_on("# Changelog\n\n## [Unreleased]\n\n- next\n\n## [0.3.2] - 2026-12-12\n\n- a\n\n"
                        "## [0.3.1] - 2026-12-11\n\n- b\n\n## [0.1.1] - 2026-11-28\n")
        self.assertEqual((r.returncode, r.stdout), (0, "v0.3.2\n"), r.stderr)

    def test_heading_without_a_date_is_not_a_release(self):
        r = self.run_on("## [0.4.0]\n\n## [0.3.2] - 2026-12-12\n")
        self.assertEqual((r.returncode, r.stdout), (0, "v0.3.2\n"), r.stderr)

    def test_pre_release_is_not_the_latest_release(self):
        r = self.run_on("## [0.4.0-rc.1] - 2026-12-20\n\n## [0.3.2] - 2026-12-12\n")
        self.assertEqual((r.returncode, r.stdout), (0, "v0.3.2\n"), r.stderr)

    def test_no_release_fails(self):
        r = self.run_on("# Changelog\n\n## [Unreleased]\n\n- next\n")
        self.assertEqual(r.returncode, 1)
        self.assertEqual(r.stdout, "")
        self.assertIn("no `## [X.Y.Z] - YYYY-MM-DD` release heading", r.stderr)

    def test_repo_changelog_has_a_release(self):
        here = os.path.dirname(os.path.abspath(__file__))
        r = subprocess.run([sys.executable, GEN, "--latest-release", os.path.join(here, "..", "CHANGELOG.md")],
                           capture_output=True, text=True)
        self.assertEqual(r.returncode, 0, r.stderr)
        self.assertRegex(r.stdout, r"^v\d+\.\d+\.\d+\n$")

if __name__ == "__main__":
    unittest.main()
