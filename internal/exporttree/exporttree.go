// Package exporttree tells a test whether it runs in this repository's tree
// or in the public export (scripts/export.sh), which leaves out paths some
// tests read. lint.sh takes the export shape by the same rule.
package exporttree

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// Markers are the three scripts, relative to the module root, that the
// private tree holds and the export never ships (export-deny.txt denies all
// three). lint.sh counts the same three.
var Markers = [...]string{"scripts/rename18.sh", "scripts/rename18_post.sh", "scripts/export_test.sh"}

// SkipPrefix opens the message of every Skip.
const SkipPrefix = "export tree: not shipped: "

// Count returns how many Markers root holds. Any entry counts (a directory,
// a dangling link), so a damaged tree reads as partial, never as none; an
// Lstat error other than not-exist is returned.
func Count(root string) (int, error) {
	n := 0
	for _, m := range Markers {
		_, err := os.Lstat(filepath.Join(root, filepath.FromSlash(m)))
		switch {
		case err == nil:
			n++
		case !errors.Is(err, fs.ErrNotExist):
			return 0, fmt.Errorf("exporttree: %w", err)
		}
	}
	return n, nil
}

// Exported reports whether the test runs in the export tree: false with all
// three Markers, true with none. One or two, or a root that cannot be found
// or read, is t.Fatal: neither shape, so no test may relax on it.
func Exported(t testing.TB) bool {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(fmt.Errorf("exporttree: %w", err))
		return false
	}
	return exportedFrom(t, wd)
}

// exportedFrom is Exported for a test whose working directory is dir.
func exportedFrom(t testing.TB, dir string) bool {
	t.Helper()
	root, err := moduleRootFrom(dir)
	if err != nil {
		t.Fatal(err)
		return false
	}
	return exportedAt(t, root)
}

// Skip skips t in the export tree with SkipPrefix and reason, and does
// nothing in the private tree. An empty reason is t.Fatal.
func Skip(t testing.TB, reason string) {
	t.Helper()
	if reason == "" {
		t.Fatal("exporttree.Skip: empty reason")
		return
	}
	if Exported(t) {
		t.Skip(SkipPrefix + reason)
	}
}

// Floor fails t when n, how many testdata files a walk found, is under
// private in the private tree, or under export in the export tree, which
// ships fewer of them. what names the files in the message.
func Floor(t testing.TB, n, private, export int, what string) {
	t.Helper()
	floor := private
	if Exported(t) {
		floor = export
	}
	if n < floor {
		t.Fatalf("only %d %s, want >= %d (the walk is broken)", n, what, floor)
	}
}

// exportedAt is Exported for the module rooted at root.
func exportedAt(t testing.TB, root string) bool {
	t.Helper()
	n, err := Count(root)
	if err != nil {
		t.Fatal(err)
		return false
	}
	switch n {
	case len(Markers):
		return false
	case 0:
		return true
	}
	t.Fatalf("exporttree: %s holds %d of the %d scripts %v: neither the private tree nor the export", root, n, len(Markers), Markers)
	return false
}

// ModuleRoot returns the nearest directory at or above the working directory
// that holds a go.mod: in a test of this module, the module root.
func ModuleRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("exporttree: %w", err)
	}
	return moduleRootFrom(dir)
}

// moduleRootFrom is ModuleRoot for the working directory dir.
func moduleRootFrom(dir string) (string, error) {
	for d := dir; ; {
		if _, err := os.Stat(filepath.Join(d, "go.mod")); err == nil {
			return d, nil
		}
		up := filepath.Dir(d)
		if up == d {
			return "", fmt.Errorf("exporttree: no go.mod at or above %s", dir)
		}
		d = up
	}
}
