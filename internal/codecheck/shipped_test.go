package codecheck

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The export tree (scripts/export.sh) leaves out the paths
// scripts/export-deny.txt names, but ships the baselines of this package as
// they are. In the export, a baseline row for a path the tree does not hold
// is unshipped: the private tree, which holds every path, judges that row.
// A row for a path the export holds stays judged, and so does every finding,
// so a new offender still fails in both trees. The private tree is never
// relaxed: these helpers return their input unchanged there.

// absent reports whether root holds no entry at the slash path rel.
func absent(root, rel string) bool {
	_, err := os.Lstat(filepath.Join(root, filepath.FromSlash(rel)))
	return err != nil
}

// shippedRows returns rows without those whose path (pathOf) root does not
// hold, when exported (the export tree; callers pass exporttree.Exported);
// each dropped row is logged as unshipped.
func shippedRows[T any](t testing.TB, exported bool, root string, rows []T, pathOf func(T) string) []T {
	t.Helper()
	if !exported {
		return rows
	}
	var kept []T
	for _, r := range rows {
		if p := pathOf(r); p == "" || !absent(root, p) {
			kept = append(kept, r)
			continue
		}
		t.Logf("unshipped: %s (the export does not hold %s)", pathOf(r), pathOf(r))
	}
	return kept
}

// keyPath is the path part of a "path:Name" key (size, deadcode), or the
// whole key when it has no colon.
func keyPath(key string) string {
	p, _, _ := strings.Cut(key, ":")
	return p
}

// importerPath is the importer directory of a "importer -> pkg.Type" key.
func importerPath(key string) string {
	p, _, _ := strings.Cut(key, " -> ")
	return p
}

// codemapCellRE is the package cell of a row of the generated codemap block.
var codemapCellRE = regexp.MustCompile(`^\| ([^ |]+)(?: \(module\))? \|`)

// shippedCodemapDoc returns doc with the rows of its generated block removed
// whose package directory root does not hold, when exported. The
// text outside the block, and a doc whose markers do not parse, are returned
// as they are, so checkCodemap reports a broken doc in both trees.
func shippedCodemapDoc(t testing.TB, exported bool, root, doc string) string {
	t.Helper()
	if !exported {
		return doc
	}
	start, end, err := findMarkers(doc)
	if err != nil {
		return doc
	}
	var kept []string
	for _, l := range strings.SplitAfter(doc[start:end], "\n") {
		if m := codemapCellRE.FindStringSubmatch(l); m != nil && m[1] != "Package" && absent(root, m[1]) {
			t.Logf("unshipped: codemap row %s", m[1])
			continue
		}
		kept = append(kept, l)
	}
	return doc[:start] + strings.Join(kept, "") + doc[end:]
}

// namedRecords returns the records rows that some edge of found names, in
// the export tree (exported) only; each dropped row is logged as unshipped. A record
// only exempts edges, so dropping one that no shipped edge names can hide
// no finding, and the private tree judges every row.
func namedRecords(t testing.TB, exported bool, found []depEdge, recs []reasonLine) []reasonLine {
	t.Helper()
	if !exported {
		return recs
	}
	named := map[string]bool{}
	for _, e := range found {
		named[edgeTarget(e.Key)] = true
	}
	var kept []reasonLine
	for _, r := range recs {
		if !named[r.Key] {
			t.Logf("unshipped: record %s (no shipped edge names it)", r.Key)
			continue
		}
		kept = append(kept, r)
	}
	return kept
}

// TestShippedHelpers: with exported false every helper returns its input
// unchanged, rows for absent paths included; with exported true it drops
// exactly the rows for absent paths (the first and the last row of each
// input are absent, so a walk that skips either keeps one) and keeps the
// rows for paths root holds, a directory and a file.
func TestShippedHelpers(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "kept", "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "kept", "x.go"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	keys := []string{"gone/x.go:F", "kept/x.go:F", "kept/sub", "gone2"}
	doc := "head\n| gone | text |\n" + codemapBegin + "\n| Package | Purpose | Spec |\n|---|---|---|\n| gone | x | — |\n| kept (module) | x | — |\n| kept/sub | y | — |\n| gone2 (module) | z | — |\n" + codemapEnd + "\n"
	shippedDoc := "head\n| gone | text |\n" + codemapBegin + "\n| Package | Purpose | Spec |\n|---|---|---|\n| kept (module) | x | — |\n| kept/sub | y | — |\n" + codemapEnd + "\n"
	recs := []reasonLine{{Key: "p.Gone"}, {Key: "p.T"}, {Key: "q.U"}, {Key: "p.Gone2"}}
	found := []depEdge{{Key: "a -> p.T"}, {Key: "b -> q.U"}}
	for _, exp := range []bool{false, true} {
		wantKeys, wantDoc, wantRecs := keys, doc, recs
		if exp {
			wantKeys, wantDoc, wantRecs = keys[1:3], shippedDoc, recs[1:3]
		}
		if got := shippedRows(t, exp, root, keys, keyPath); !slices.Equal(got, wantKeys) {
			t.Errorf("exported=%v: shippedRows = %q, want %q", exp, got, wantKeys)
		}
		if got := shippedCodemapDoc(t, exp, root, doc); got != wantDoc {
			t.Errorf("exported=%v: shippedCodemapDoc =\n%s\nwant\n%s", exp, got, wantDoc)
		}
		if got := namedRecords(t, exp, found, recs); !slices.Equal(got, wantRecs) {
			t.Errorf("exported=%v: namedRecords = %v, want %v", exp, got, wantRecs)
		}
	}
	// A doc whose markers do not parse is returned as it is.
	if bad := "| gone | x |\n"; shippedCodemapDoc(t, true, root, bad) != bad {
		t.Error("shippedCodemapDoc changed a doc with no markers")
	}
}

// TestShippedKeys: keyPath and importerPath read the path of each key form.
func TestShippedKeys(t *testing.T) {
	for k, want := range map[string]string{
		"a/b.go:F":   "a/b.go",
		"a/b.go":     "a/b.go",
		"a/b:T.M":    "a/b",
		"lab/x:init": "lab/x",
	} {
		if got := keyPath(k); got != want {
			t.Errorf("keyPath(%q) = %q, want %q", k, got, want)
		}
	}
	if got := importerPath("adapters/nats/cmd/natsim -> host.Config"); got != "adapters/nats/cmd/natsim" {
		t.Errorf("importerPath = %q", got)
	}
}
