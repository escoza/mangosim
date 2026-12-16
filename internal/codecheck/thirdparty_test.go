package codecheck

// The third-party licence check. third_party/README.md classifies every file
// under the two overlay trees: a derived file with a Copyright or SPDX line,
// a derived file without one, or mangosim's own file. The check holds the
// README's set of files equal to the trees' set, a file in the first table
// if and only if it has such a line, each derived row's licence equal to the
// licence of the third_party directory it names (tpDirSPDX), every
// third_party directory named by a row and holding a LICENSE, each NOTICE
// carried in the README block labelled with its path, and the MPL-2.0
// Exhibit A list equal to the MPL-2.0 rows. It reads files only (no build,
// no go list). Everything the README holds is allowlisted: a table line under
// an unknown heading, a malformed row or bullet, an unknown licence id or
// directory and a path outside the two overlay trees are all findings, so a
// malformed README fails closed (code-of-code §7; H3 for the overlay trees).

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// tpReadme is the README path under the module root, slash form.
const tpReadme = "third_party/README.md"

// tpOverlayRoots are the trees whose files the README classifies.
var tpOverlayRoots = []string{"compat/_overlay", "stdoverlay/_overlay"}

// tpSPDX is the closed set of licence ids a row may name.
var tpSPDX = map[string]bool{
	"Apache-2.0":   true,
	"BSD-2-Clause": true,
	"BSD-3-Clause": true,
	"MIT":          true,
	"MPL-2.0":      true,
}

// tpDirSPDX is the licence of each third_party directory's LICENSE text; a
// row naming the directory must name this licence. A new directory needs a
// line here.
var tpDirSPDX = map[string]string{
	"apache-2.0":         "Apache-2.0",
	"azblob":             "MIT",
	"bbolt":              "MIT",
	"bolt":               "MIT",
	"bubbletea":          "MIT",
	"client-golang":      "Apache-2.0",
	"clipboard":          "BSD-3-Clause",
	"coreos-pkg":         "Apache-2.0",
	"etcd-client-pkg":    "Apache-2.0",
	"etcd-v3.3.27":       "Apache-2.0",
	"go-kit-log":         "MIT",
	"go-sockaddr-v1.0.0": "MPL-2.0",
	"go-sockaddr-v1.0.7": "MPL-2.0",
	"go-stdlib":          "BSD-3-Clause",
	"go-systemd":         "Apache-2.0",
	"gofrs-flock":        "BSD-3-Clause",
	"goleveldb":          "BSD-2-Clause",
	"logrus":             "MIT",
	"mlock":              "MPL-2.0",
	"mmap-go":            "BSD-3-Clause",
	"pb":                 "MIT",
	"pebble":             "BSD-3-Clause",
	"procfs":             "Apache-2.0",
	"prometheus":         "Apache-2.0",
	"ristretto":          "Apache-2.0",
	"speakeasy":          "MIT",
	"termenv":            "MIT",
	"xdg":                "MIT",
	"x-sys":              "BSD-3-Clause",
}

// tpKind is the table a file is classified in.
type tpKind int

const (
	tpMarked tpKind = iota // derived, has a Copyright or SPDX line
	tpPlain                // derived, no such line
	tpOwn                  // mangosim's own file or fragment
)

// tpTables maps each "### " heading of the README's Files section to the
// kind of its table and the cell count of its rows. A table line under any
// other heading is a finding.
var tpTables = map[string]struct {
	kind  tpKind
	cells int
}{
	"Derived files with a copyright line":    {tpMarked, 4},
	"Derived files without a copyright line": {tpPlain, 4},
	"mangosim's own files":                   {tpOwn, 2},
}

// tpNoticeSec and tpMPLSec are the "## " headings of the NOTICE blocks and
// of the Exhibit A list.
const (
	tpNoticeSec = "NOTICE texts"
	tpMPLSec    = "MPL-2.0 files"
)

// tpDirRe is the shape of a third_party directory name: one path element.
var tpDirRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// tpMarkRe finds the lines that put an overlay file in the first table,
// anywhere on a line ("(Copyright (c) 2013 ...", " * SPDX-FileCopyrightText").
var tpMarkRe = regexp.MustCompile(`Copyright|SPDX`)

// tpSepRe is a table separator line.
var tpSepRe = regexp.MustCompile(`^\|[-| ]*\|$`)

// tpLabelRe is a NOTICE block label: it names the NOTICE's path.
var tpLabelRe = regexp.MustCompile("\\(`([^`/]+)/NOTICE`[;)]")

// tpRow is one parsed README table row.
type tpRow struct {
	File string // slash path relative to the module root
	Kind tpKind
	Mod  string // upstream module and version text; "" for tpOwn
	SPDX string // licence id; "" for tpOwn
	Dir  string // directory under third_party; "" for tpOwn
	Line int    // README line number, for messages
}

// tpReadmeDoc is the parsed README: its rows, NOTICE blocks by directory,
// Exhibit A files, and a message for every line it cannot accept.
type tpReadmeDoc struct {
	rows    []tpRow
	notices map[string]string
	mpl     map[string]bool
	bad     []string
}

// parseTPReadme parses the README text.
func parseTPReadme(text string) tpReadmeDoc {
	doc := tpReadmeDoc{notices: map[string]string{}, mpl: map[string]bool{}}
	var sec, sub string
	label, fence := "", -1 // pending NOTICE label; first line of an open fence
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		at := tpReadme + ":" + strconv.Itoa(i+1) + ": "
		if fence >= 0 {
			if line == "```" {
				if label == "" {
					doc.bad = append(doc.bad, at+"NOTICE block without a label")
				} else if _, dup := doc.notices[label]; dup {
					doc.bad = append(doc.bad, at+label+"/NOTICE: two blocks")
				} else {
					doc.notices[label] = strings.Join(lines[fence:i], "\n") + "\n"
				}
				label, fence = "", -1
			}
			continue
		}
		if h, ok := strings.CutPrefix(line, "## "); ok {
			if label != "" {
				doc.bad = append(doc.bad, at+label+"/NOTICE: label without a block")
			}
			sec, sub, label = h, "", ""
			continue
		}
		if h, ok := strings.CutPrefix(line, "### "); ok {
			sub = h
			continue
		}
		switch {
		case sec == tpNoticeSec && line == "```":
			fence = i + 1
		case sec == tpNoticeSec && tpLabelRe.MatchString(line):
			if label != "" {
				doc.bad = append(doc.bad, at+label+"/NOTICE: label without a block")
			}
			label = tpLabelRe.FindStringSubmatch(line)[1]
		case sec == tpMPLSec && strings.HasPrefix(line, "- "):
			f, ok := unquoteTP(strings.TrimPrefix(line, "- "))
			if !ok {
				doc.bad = append(doc.bad, at+"Exhibit A line is not one `file`")
			} else {
				doc.mpl[f] = true
			}
		case strings.HasPrefix(line, "|"):
			doc.parseRow(at, i+1, line, sec, sub)
		}
	}
	if fence >= 0 {
		doc.bad = append(doc.bad, tpReadme+": NOTICE block not closed")
	}
	if label != "" {
		doc.bad = append(doc.bad, tpReadme+": "+label+"/NOTICE: label without a block")
	}
	return doc
}

// parseRow adds one table line found under the headings sec and sub.
func (doc *tpReadmeDoc) parseRow(at string, n int, line, sec, sub string) {
	tab, ok := tpTables[sub]
	if sec != "Files" || !ok {
		doc.bad = append(doc.bad, at+"table line outside the Files tables")
		return
	}
	if tpSepRe.MatchString(line) {
		return
	}
	cells := strings.Split(strings.TrimSuffix(strings.TrimPrefix(line, "|"), "|"), "|")
	if !strings.HasSuffix(line, "|") || len(cells) != tab.cells {
		doc.bad = append(doc.bad, at+"table line is not "+strconv.Itoa(tab.cells)+" cells")
		return
	}
	for j := range cells {
		cells[j] = strings.TrimSpace(cells[j])
	}
	if cells[0] == "File" {
		return
	}
	file, okF := unquoteTP(cells[0])
	if tab.kind == tpOwn {
		if !okF || cells[1] == "" {
			doc.bad = append(doc.bad, at+"row needs a `file` and what it is")
			return
		}
		doc.rows = append(doc.rows, tpRow{File: file, Kind: tpOwn, Line: n})
		return
	}
	dir, okD := unquoteTP(cells[3])
	if !okF || !okD || cells[1] == "" || cells[2] == "" {
		doc.bad = append(doc.bad, at+"row needs a `file`, a module, a licence and a `dir`")
		return
	}
	doc.rows = append(doc.rows, tpRow{File: file, Kind: tab.kind, Mod: cells[1], SPDX: cells[2], Dir: dir, Line: n})
}

// unquoteTP returns s without its surrounding backticks; ok is false when s is
// not exactly one backticked word.
func unquoteTP(s string) (string, bool) {
	if len(s) < 3 || s[0] != '`' || s[len(s)-1] != '`' || strings.ContainsAny(s[1:len(s)-1], "` ") {
		return "", false
	}
	return s[1 : len(s)-1], true
}

// underTPRoot reports whether the slash path p is inside an overlay tree.
func underTPRoot(p string) bool {
	for _, r := range tpOverlayRoots {
		if strings.HasPrefix(p, r+"/") {
			return true
		}
	}
	return false
}

// checkThirdParty returns the sorted findings for the module tree at root,
// with dirSPDX as the licence of each third_party directory.
func checkThirdParty(root string, dirSPDX map[string]string) []string {
	readme, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(tpReadme)))
	if err != nil {
		return []string{tpReadme + ": " + err.Error()}
	}
	doc := parseTPReadme(string(readme))
	out := doc.bad
	if len(doc.rows) == 0 {
		out = append(out, tpReadme+": no table rows")
	}
	kinds := map[string]tpKind{}
	dirs := map[string]bool{}
	for _, r := range doc.rows {
		at := tpReadme + ":" + strconv.Itoa(r.Line) + ": " + r.File + ": "
		if _, dup := kinds[r.File]; dup {
			out = append(out, at+"listed twice")
		}
		kinds[r.File] = r.Kind
		if !underTPRoot(r.File) || strings.Contains(r.File, "..") {
			out = append(out, at+"not under "+strings.Join(tpOverlayRoots, " or "))
		} else if st, err := os.Stat(filepath.Join(root, filepath.FromSlash(r.File))); err != nil || !st.Mode().IsRegular() {
			out = append(out, at+"no such file")
		}
		if r.Kind == tpOwn {
			continue
		}
		if !tpSPDX[r.SPDX] {
			out = append(out, at+"licence "+r.SPDX+" is not in the allowed set")
		}
		if (r.SPDX == "MPL-2.0") != doc.mpl[r.File] {
			out = append(out, at+"licence "+r.SPDX+" and Exhibit A list disagree")
		}
		if !tpDirRe.MatchString(r.Dir) {
			out = append(out, at+"bad directory name "+r.Dir)
			continue
		}
		dirs[r.Dir] = true
		if want, ok := dirSPDX[r.Dir]; !ok {
			out = append(out, at+"directory "+r.Dir+" has no licence in tpDirSPDX")
		} else if want != r.SPDX {
			out = append(out, at+"licence "+r.SPDX+" but third_party/"+r.Dir+" is "+want)
		}
	}
	for f := range doc.mpl {
		if k, ok := kinds[f]; !ok || k == tpOwn {
			out = append(out, f+": in the Exhibit A list but not a derived row")
		}
	}
	for d := range dirs {
		lic, err := os.ReadFile(filepath.Join(root, "third_party", d, "LICENSE"))
		if err != nil || len(lic) == 0 {
			out = append(out, "third_party/"+d+"/LICENSE: missing or empty")
		}
	}
	out = append(out, checkTPDirs(root, dirs, doc.notices)...)
	out = append(out, checkTPTrees(root, kinds)...)
	sort.Strings(out)
	return out
}

// checkTPDirs checks that every third_party entry is the README or a
// directory a row names, and that each NOTICE equals its labelled block.
func checkTPDirs(root string, dirs map[string]bool, notices map[string]string) []string {
	var out []string
	ents, err := os.ReadDir(filepath.Join(root, "third_party"))
	if err != nil {
		return []string{"third_party: " + err.Error()}
	}
	for _, e := range ents {
		name := "third_party/" + e.Name()
		if !e.IsDir() {
			if name != tpReadme {
				out = append(out, name+": not the README and not a directory")
			}
			continue
		}
		if !dirs[e.Name()] {
			out = append(out, name+": not named by any row")
		}
		n, err := os.ReadFile(filepath.Join(root, "third_party", e.Name(), "NOTICE"))
		block, labelled := notices[e.Name()]
		switch {
		case err == nil && !labelled:
			out = append(out, name+"/NOTICE: no README block labelled with its path")
		case err == nil && block != string(n):
			out = append(out, name+"/NOTICE: text differs from its README block")
		}
	}
	for d := range notices {
		if _, err := os.Stat(filepath.Join(root, "third_party", d, "NOTICE")); err != nil {
			out = append(out, "third_party/"+d+"/NOTICE: labelled in the README but no such file")
		}
	}
	return out
}

// checkTPTrees walks the overlay trees and checks that the classified files
// are exactly the trees' files and that the first table holds exactly the
// files with a Copyright or SPDX line.
func checkTPTrees(root string, kinds map[string]tpKind) []string {
	var out []string
	scanned := 0
	for _, r := range tpOverlayRoots {
		err := filepath.WalkDir(filepath.Join(root, filepath.FromSlash(r)), func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if !d.Type().IsRegular() {
				return nil
			}
			scanned++
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(root, p)
			rel = filepath.ToSlash(rel)
			k, ok := kinds[rel]
			marked := tpMarkRe.Match(b)
			switch {
			case !ok:
				out = append(out, rel+": not in any table of "+tpReadme)
			case marked && k != tpMarked:
				out = append(out, rel+": has a Copyright or SPDX line and is not in the first table")
			case !marked && k == tpMarked:
				out = append(out, rel+": in the first table but has no Copyright or SPDX line")
			}
			return nil
		})
		if err != nil {
			out = append(out, r+": "+err.Error())
		}
	}
	if scanned == 0 {
		out = append(out, "no overlay files scanned")
	}
	return out
}

// TestThirdPartyReadme runs the check on the real tree.
func TestThirdPartyReadme(t *testing.T) {
	for _, m := range checkThirdParty(filepath.Join("..", ".."), tpDirSPDX) {
		t.Error(m)
	}
}

// tpFixDirs is the fixture's directory licence table.
var tpFixDirs = map[string]string{"acme": "Apache-2.0", "moz": "MPL-2.0"}

// Fixture rows, one per README line, so cases can drop or move them.
const (
	tpRowA    = "| `compat/_overlay/example.com/m@v1.0.0/a.go` | example.com/m v1.0.0 | Apache-2.0 | `acme` |"
	tpRowMid  = "| `compat/_overlay/example.com/m@v1.0.0/mid.go` | example.com/m v1.0.0 | Apache-2.0 | `acme` |"
	tpRowStar = "| `compat/_overlay/example.com/m@v1.0.0/star.go` | example.com/m v1.0.0 | Apache-2.0 | `acme` |"
	tpRowB    = "| `compat/_overlay/example.com/m@v1.0.0/b.go` | example.com/m v1.0.0 | MPL-2.0 | `moz` |"
	tpRowX    = "| `stdoverlay/_overlay/set/x.go` | added by the set |"
	tpExhB    = "- `compat/_overlay/example.com/m@v1.0.0/b.go`"
	tpNotice  = "Acme Notice\nCopyright 2020 Acme\n"
)

// tpFixture writes a small clean tree under a temp dir and returns its root.
// The clean tree has three marked files (Copyright at column 0, Copyright
// mid-line, " * SPDX-FileCopyrightText"), one derived MPL-2.0 file without a
// mark, one own file, two directories (one with a NOTICE) and a README that
// classifies all five and carries the NOTICE and the Exhibit A list.
func tpFixture(t *testing.T, mutate func(files map[string]string)) string {
	t.Helper()
	files := map[string]string{
		"compat/_overlay/example.com/m@v1.0.0/a.go":    "// Copyright 2020 Acme\npackage a\n",
		"compat/_overlay/example.com/m@v1.0.0/mid.go":  "// upstream mid.go (example.com/m) (Copyright (c) 2013 Acme, MIT License)\npackage a\n",
		"compat/_overlay/example.com/m@v1.0.0/star.go": "/*\n * SPDX-FileCopyrightText: Acme\n */\npackage a\n",
		"compat/_overlay/example.com/m@v1.0.0/b.go":    "// (MPL 2.0 like the package)\npackage a\n",
		"stdoverlay/_overlay/set/x.go":                 "package x\n",
		"third_party/acme/LICENSE":                     "licence text\n",
		"third_party/acme/NOTICE":                      tpNotice,
		"third_party/moz/LICENSE":                      "mpl text\n",
		tpReadme: "# x\n\n## Files\n\n### Derived files with a copyright line\n\n" +
			"| File | Upstream | Licence (SPDX) | Directory |\n|---|---|---|---|\n" +
			tpRowA + "\n" + tpRowMid + "\n" + tpRowStar + "\n" +
			"\n### Derived files without a copyright line\n\n| File | Upstream | Licence (SPDX) | Directory |\n|---|---|---|---|\n" +
			tpRowB + "\n" +
			"\n### mangosim's own files\n\n| File | What it is |\n|---|---|\n" + tpRowX + "\n" +
			"\n## NOTICE texts\n\nacme (`acme/NOTICE`):\n\n```\n" + tpNotice + "```\n" +
			"\n## MPL-2.0 files\n\nIt covers:\n\n" + tpExhB + "\n",
	}
	if mutate != nil {
		mutate(files)
	}
	root := t.TempDir()
	for p, c := range files {
		full := filepath.Join(root, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// TestCheckThirdParty drives checkThirdParty over fixture trees: the clean one
// and one tree per finding class. want is a substring of an expected finding;
// "" means none.
func TestCheckThirdParty(t *testing.T) {
	repl := func(old, nw string) func(map[string]string) {
		return func(f map[string]string) {
			if !strings.Contains(f[tpReadme], old) {
				panic("fixture has no " + old)
			}
			f[tpReadme] = strings.Replace(f[tpReadme], old, nw, 1)
		}
	}
	set := func(p, c string) func(map[string]string) {
		return func(f map[string]string) { f[p] = c }
	}
	ownRow := func(file string) string { return "| `" + file + "` | moved |" }
	const ownHdr = "| File | What it is |\n|---|---|\n"
	tests := []struct {
		name   string
		mutate func(map[string]string)
		want   string
	}{
		{"clean", nil, ""},
		// Set equality, tree side: every walked file is classified.
		{"marked file without a row", repl(tpRowA+"\n", ""), "a.go: not in any table"},
		{"mid-line Copyright file without a row", repl(tpRowMid+"\n", ""), "mid.go: not in any table"},
		{"SPDX-FileCopyrightText file without a row", repl(tpRowStar+"\n", ""), "star.go: not in any table"},
		{"unmarked MPL file without a row", repl(tpRowB+"\n", ""), "b.go: not in any table"},
		{"new unmarked file", set("compat/_overlay/example.com/m@v1.0.0/c.go", "// (MPL 2.0 like the package)\npackage a\n"), "c.go: not in any table"},
		{"own file without a row", repl(tpRowX+"\n", ""), "x.go: not in any table"},
		// Set equality, README side: every classified file is in the tree.
		{"row names a missing file", repl("a.go`", "c.go`"), "c.go: no such file"},
		{"own row names a missing file", repl("set/x.go`", "set/y.go`"), "y.go: no such file"},
		{"row names a directory", repl("`compat/_overlay/example.com/m@v1.0.0/a.go`", "`compat/_overlay/example.com/m@v1.0.0`"), "m@v1.0.0: no such file"},
		{"row outside the overlay trees", repl("compat/_overlay/example.com/m@v1.0.0/a.go", "third_party/acme/LICENSE"), "not under"},
		{"row with dot-dot", repl("compat/_overlay/example.com/m@v1.0.0/a.go", "compat/_overlay/../compat/_overlay/example.com/m@v1.0.0/a.go"), "not under"},
		{"row listed twice", repl(ownHdr, ownHdr+ownRow("compat/_overlay/example.com/m@v1.0.0/a.go")+"\n"), "listed twice"},
		// The first table holds exactly the marked files.
		{"marked file in the second table", func(f map[string]string) {
			repl(tpRowMid+"\n", "")(f)
			repl(tpRowB, tpRowMid+"\n"+tpRowB)(f)
		}, "mid.go: has a Copyright or SPDX line and is not in the first table"},
		{"mid-line Copyright file moved to own", func(f map[string]string) {
			repl(tpRowMid+"\n", "")(f)
			repl(ownHdr, ownHdr+ownRow("compat/_overlay/example.com/m@v1.0.0/mid.go")+"\n")(f)
		}, "mid.go: has a Copyright or SPDX line and is not in the first table"},
		{"SPDX file moved to own", func(f map[string]string) {
			repl(tpRowStar+"\n", "")(f)
			repl(ownHdr, ownHdr+ownRow("compat/_overlay/example.com/m@v1.0.0/star.go")+"\n")(f)
		}, "star.go: has a Copyright or SPDX line and is not in the first table"},
		{"unmarked file gains a mark", set("compat/_overlay/example.com/m@v1.0.0/b.go", "// Copyright 2020 Moz\npackage a\n"), "b.go: has a Copyright or SPDX line and is not in the first table"},
		{"own file gains an SPDX line", set("stdoverlay/_overlay/set/x.go", "// SPDX-License-Identifier: MIT\npackage x\n"), "x.go: has a Copyright or SPDX line"},
		{"first-table file loses its mark", set("compat/_overlay/example.com/m@v1.0.0/a.go", "package a\n"), "a.go: in the first table but has no Copyright"},
		// Licence and directory.
		{"licence differs from the directory", repl("Apache-2.0 | `acme`", "MIT | `acme`"), "licence MIT but third_party/acme is Apache-2.0"},
		{"unknown licence id", repl("Apache-2.0 | `acme`", "GPL-3.0 | `acme`"), "not in the allowed set"},
		{"directory without a licence entry", func(f map[string]string) {
			repl("| `acme` |", "| `other` |")(f)
			f["third_party/other/LICENSE"] = "x\n"
		}, "directory other has no licence in tpDirSPDX"},
		{"directory not named by any row", set("third_party/orphan/LICENSE", "x\n"), "third_party/orphan: not named by any row"},
		{"directory without LICENSE not named", set("third_party/orphan/NOTES", "x\n"), "third_party/orphan: not named by any row"},
		{"stray file in third_party", set("third_party/LICENSE", "x\n"), "third_party/LICENSE: not the README"},
		{"directory with a slash", repl("`moz`", "`moz/x`"), "bad directory name"},
		{"directory renamed", func(f map[string]string) {
			f["third_party/moz2/LICENSE"] = f["third_party/moz/LICENSE"]
			delete(f, "third_party/moz/LICENSE")
		}, "third_party/moz/LICENSE: missing or empty"},
		{"LICENSE deleted", func(f map[string]string) { delete(f, "third_party/moz/LICENSE") }, "third_party/moz/LICENSE: missing or empty"},
		{"LICENSE empty", set("third_party/acme/LICENSE", ""), "third_party/acme/LICENSE: missing or empty"},
		// NOTICE blocks, matched by label.
		{"NOTICE altered", func(f map[string]string) { f["third_party/acme/NOTICE"] += "extra\n" }, "acme/NOTICE: text differs"},
		{"NOTICE block deleted", repl("acme (`acme/NOTICE`):\n\n```\n"+tpNotice+"```\n", ""), "acme/NOTICE: no README block labelled"},
		{"NOTICE block relabelled", func(f map[string]string) {
			repl("(`acme/NOTICE`)", "(`moz/NOTICE`)")(f)
			f["third_party/moz/NOTICE"] = tpNotice
		}, "acme/NOTICE: no README block labelled"},
		{"label for a directory without NOTICE", repl("\n## MPL-2.0 files", "\nmoz (`moz/NOTICE`):\n\n```\nx\n```\n\n## MPL-2.0 files"), "moz/NOTICE: labelled in the README but no such file"},
		{"block without a label", repl("acme (`acme/NOTICE`):", "acme:"), "NOTICE block without a label"},
		{"label without a block", repl("acme (`acme/NOTICE`):\n\n```\n"+tpNotice+"```\n", "acme (`acme/NOTICE`):\n"), "acme/NOTICE: label without a block"},
		{"two labels in a row", repl("acme (`acme/NOTICE`):", "moz (`moz/NOTICE`):\n\nacme (`acme/NOTICE`):"), "moz/NOTICE: label without a block"},
		{"two blocks for one NOTICE", repl("acme (`acme/NOTICE`):", "acme (`acme/NOTICE`):\n\n```\nx\n```\n\nacme (`acme/NOTICE`):"), "acme/NOTICE: two blocks"},
		{"block not closed", repl(tpNotice+"```\n", tpNotice), "NOTICE block not closed"},
		// Exhibit A list equals the MPL-2.0 rows.
		{"MPL row missing from Exhibit A", repl(tpExhB+"\n", ""), "b.go: licence MPL-2.0 and Exhibit A list disagree"},
		{"non-MPL row in Exhibit A", repl(tpExhB, tpExhB+"\n- `compat/_overlay/example.com/m@v1.0.0/a.go`"), "a.go: licence Apache-2.0 and Exhibit A list disagree"},
		{"own file in Exhibit A", repl(tpExhB, tpExhB+"\n- `stdoverlay/_overlay/set/x.go`"), "x.go: in the Exhibit A list but not a derived row"},
		{"unknown file in Exhibit A", repl(tpExhB, tpExhB+"\n- `compat/_overlay/example.com/m@v1.0.0/z.go`"), "z.go: in the Exhibit A list but not a derived row"},
		{"malformed Exhibit A line", repl(tpExhB, tpExhB+"\n- compat/_overlay/example.com/m@v1.0.0/b.go"), "Exhibit A line is not one `file`"},
		// Malformed tables.
		{"table under an unknown heading", repl("### mangosim's own files", "### Other files"), "table line outside the Files tables"},
		{"table outside the Files section", repl("\n## MPL-2.0 files", "\n| x | y |\n\n## MPL-2.0 files"), "table line outside the Files tables"},
		{"malformed row, three cells", repl(tpRowA, "| `compat/_overlay/example.com/m@v1.0.0/a.go` | example.com/m v1.0.0 | Apache-2.0 |"), "table line is not 4 cells"},
		{"malformed row, no closing pipe", repl(tpRowA, strings.TrimSuffix(tpRowA, " |")), "table line is not 4 cells"},
		{"own row with four cells", repl(tpRowX, "| `stdoverlay/_overlay/set/x.go` | a | b | c |"), "table line is not 2 cells"},
		{"malformed row, file not backticked", repl("| `compat/_overlay/example.com/m@v1.0.0/a.go` |", "| compat/_overlay/example.com/m@v1.0.0/a.go |"), "row needs a `file`, a module"},
		{"malformed own row, empty description", repl(tpRowX, "| `stdoverlay/_overlay/set/x.go` |  |"), "row needs a `file` and what it is"},
		{"empty README", set(tpReadme, ""), "no table rows"},
		{"README missing", func(f map[string]string) { delete(f, tpReadme) }, "third_party/README.md:"},
		{"no overlay files", func(f map[string]string) {
			for p := range f {
				if strings.Contains(p, "_overlay/") {
					delete(f, p)
				}
			}
		}, "no overlay files scanned"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := checkThirdParty(tpFixture(t, tt.mutate), tpFixDirs)
			if tt.want == "" {
				if len(got) != 0 {
					t.Errorf("clean tree has findings: %q", got)
				}
				return
			}
			hit := false
			for _, m := range got {
				hit = hit || strings.Contains(m, tt.want)
			}
			if !hit {
				t.Errorf("no finding containing %q; got %q", tt.want, got)
			}
		})
	}
}

// TestTPMarkRe pins the detector: a mark anywhere on a line counts, and the
// files of the real tree's first table are exactly the detector's hits
// (checked in TestThirdPartyReadme).
func TestTPMarkRe(t *testing.T) {
	for _, s := range []string{
		"// Copyright 2009 The Go Authors.",
		"// upstream bolt_unix.go (go.etcd.io/bbolt v1.5.0) (Copyright (c) 2013 Ben Johnson, MIT License; the",
		" * SPDX-FileCopyrightText: Acme",
		"// SPDX-License-Identifier: Apache-2.0",
	} {
		if !tpMarkRe.MatchString(s) {
			t.Errorf("tpMarkRe misses %q", s)
		}
	}
	for _, s := range []string{"package a", "// mangosim build overlay (compat): (MPL 2.0 like the package)", "// copyright"} {
		if tpMarkRe.MatchString(s) {
			t.Errorf("tpMarkRe hits %q", s)
		}
	}
}
