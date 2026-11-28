#!/usr/bin/env python3
"""Tests for gen.py: run it on a small fixture repo and read what it writes.

Run: python3 site/gen_test.py (stdlib only). GEN_PY=<path> runs the rows against another gen.py,
which is how the mutants in the PR were checked.
"""
import json
import os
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
    "scripts/tool.sh": "#!/bin/sh\n",
    "examples/x/main.go": "package main\n",
}
NAV = "docs/README.md\t.\t-\t-\n-\t-\tPart\t-\ndocs/a.md\ta\t-\t-\ndocs/b.md\tb\t-\t-\n"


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
                                 "content/docs/a.md", "content/docs/b.md"])

    def test_doccheck_fence_becomes_sh(self):
        self.assertEqual(self.gen().returncode, 0)
        _, body = self.page("docs/a.md")
        self.assertIn("```sh\necho hi\n```", body)
        self.assertNotIn("doccheck", body)


if __name__ == "__main__":
    unittest.main()
