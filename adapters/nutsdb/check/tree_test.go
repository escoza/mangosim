package check

// treeFloor tells this package's tests whether they run in the repository's
// tree or in the public export (scripts/export.sh), the way the root module's
// internal/exporttree does; an adapter is its own module and cannot import
// internal/, so the rule is copied here.

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// treeRoot is the mangosim module root, relative to this package: the root
// the testdata walks start from.
const treeRoot = "../../.."

// exportMarkers are internal/exporttree.Markers: the three scripts the private
// tree holds and the export never ships.
var exportMarkers = [...]string{"scripts/rename18.sh", "scripts/rename18_post.sh", "scripts/export_test.sh"}

// treeFloor returns private in the private tree (all three exportMarkers
// under treeRoot) and export in the export tree (none of them), which ships
// fewer testdata traces. One or two markers, or an Lstat error other than
// not-exist, is t.Fatal: neither shape, so no floor may relax on it.
func treeFloor(t testing.TB, private, export int) int {
	t.Helper()
	n := 0
	for _, m := range exportMarkers {
		_, err := os.Lstat(filepath.Join(treeRoot, filepath.FromSlash(m)))
		switch {
		case err == nil:
			n++
		case !errors.Is(err, fs.ErrNotExist):
			t.Fatalf("treeFloor: %v", err)
		}
	}
	switch n {
	case len(exportMarkers):
		return private
	case 0:
		return export
	}
	t.Fatalf("treeFloor: %d of the %d export markers under %s: neither the private tree nor the export", n, len(exportMarkers), treeRoot)
	return private
}
