package check

// treeFloor tells this package's tests whether they run in the repository's
// tree or in the public export (scripts/export.sh), the way the root module's
// internal/exporttree does; an adapter is its own module and cannot import
// internal/, so the rule is copied here, and so are the helpers its test uses
// to read a fixture tree (fakeTB, run, inTree).

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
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

// fakeTB records what a helper calls on t; Fatal and Skip end the goroutine
// as the real ones do.
type fakeTB struct {
	testing.TB
	fatal, skip string // the message of the Fatal or Skip call; "" when none
}

func (f *fakeTB) Fatal(args ...any) { f.fatal = fmt.Sprint(args...); runtime.Goexit() }
func (f *fakeTB) Fatalf(format string, args ...any) {
	f.fatal = fmt.Sprintf(format, args...)
	runtime.Goexit()
}
func (f *fakeTB) Skip(args ...any) { f.skip = fmt.Sprint(args...); runtime.Goexit() }

// run calls fn with a fakeTB in its own goroutine and returns the fake and
// fn's result (0 when fn did not return).
func run(t *testing.T, fn func(testing.TB) int) (*fakeTB, int) {
	t.Helper()
	f := &fakeTB{TB: t}
	got := 0
	done := make(chan struct{})
	go func() {
		defer close(done)
		got = fn(f)
	}()
	<-done
	return f, got
}

// inTree makes a tree holding the exportMarkers named by keep (indexes), each
// as an empty regular file, with a package directory three levels under its
// root, as this package is under treeRoot (so treeRoot, read from there, names
// that tree), makes that directory the working directory until the test ends,
// and returns the tree's root.
func inTree(t *testing.T, keep ...int) string {
	t.Helper()
	root := t.TempDir()
	for _, i := range keep {
		p := filepath.Join(root, filepath.FromSlash(exportMarkers[i]))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	pkg := filepath.Join(root, "adapters", "fixture", "check")
	if err := os.MkdirAll(pkg, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(pkg)
	return root
}

// TestTreeFloor: all three exportMarkers is the private tree (treeFloor returns
// the private floor), none is the export (the export floor), and every other
// subset (each single marker and each pair, so neither the first nor the last
// is the only one read) is t.Fatal: a half-present tree is neither shape, so
// no floor may relax on it. A marker path that is a directory counts as a
// present marker, as in internal/exporttree.Count (any entry counts, so a
// damaged tree reads as partial, never as none): treeFloor only Lstats it.
func TestTreeFloor(t *testing.T) {
	for _, c := range []struct {
		name      string
		keep      []int  // the exportMarkers the tree holds as an empty file, by index
		dir       []int  // the exportMarkers the tree holds as a directory instead; nil = none
		wantFatal string // "" = treeFloor returns want; else a part of the t.Fatal message
		want      int
	}{
		{"all three", []int{0, 1, 2}, nil, "", 80},
		{"none", nil, nil, "", 30},
		{"only first", []int{0}, nil, "1 of the 3 export markers", 0},
		{"only second", []int{1}, nil, "1 of the 3 export markers", 0},
		{"only last", []int{2}, nil, "1 of the 3 export markers", 0},
		{"first two", []int{0, 1}, nil, "2 of the 3 export markers", 0},
		{"first and last", []int{0, 2}, nil, "2 of the 3 export markers", 0},
		{"last two", []int{1, 2}, nil, "2 of the 3 export markers", 0},
		{"first a directory, last two files", []int{1, 2}, []int{0}, "", 80},
		{"only first, a directory", nil, []int{0}, "1 of the 3 export markers", 0},
	} {
		root := inTree(t, c.keep...)
		for _, i := range c.dir {
			if err := os.MkdirAll(filepath.Join(root, filepath.FromSlash(exportMarkers[i])), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		f, got := run(t, func(tb testing.TB) int { return treeFloor(tb, 80, 30) })
		switch {
		case c.wantFatal == "" && (f.fatal != "" || f.skip != "" || got != c.want):
			t.Errorf("%s: floor=%d fatal=%q skip=%q, want floor %d and no fatal", c.name, got, f.fatal, f.skip, c.want)
		case c.wantFatal != "" && (!strings.Contains(f.fatal, c.wantFatal) || f.skip != ""):
			t.Errorf("%s: floor=%d fatal=%q skip=%q, want a t.Fatal holding %q", c.name, got, f.fatal, f.skip, c.wantFatal)
		}
	}
}

// TestTreeFloorLstatError: an Lstat error other than not-exist is t.Fatal
// naming the error, never a floor: a tree whose scripts/ is a regular file
// (the Lstat of every marker under it fails with ENOTDIR) must not read as the
// export, which holds none of them.
func TestTreeFloorLstatError(t *testing.T) {
	root := inTree(t)
	if err := os.WriteFile(filepath.Join(root, "scripts"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	f, got := run(t, func(tb testing.TB) int { return treeFloor(tb, 80, 30) })
	if !strings.HasPrefix(f.fatal, "treeFloor: lstat ") || !strings.Contains(f.fatal, "not a directory") {
		t.Errorf("scripts/ a regular file: floor=%d fatal=%q skip=%q, want a t.Fatal naming the Lstat error", got, f.fatal, f.skip)
	}
}

// TestTreeFloorThisTree: the tree these tests run in is the private tree (all
// three exportMarkers under treeRoot) or the export (none), and treeFloor,
// which reads it, returns that shape's floor; the count is the test's own. A
// tree holding only some of the markers fails here by treeFloor's own t.Fatal.
func TestTreeFloorThisTree(t *testing.T) {
	n := 0
	for _, m := range exportMarkers {
		if _, err := os.Lstat(filepath.Join(treeRoot, filepath.FromSlash(m))); err == nil {
			n++
		}
	}
	want := 80
	if n == 0 {
		want = 30
	}
	if got := treeFloor(t, 80, 30); got != want {
		t.Fatalf("treeFloor in this tree, which holds %d of the %d export markers under %s: %d, want %d", n, len(exportMarkers), treeRoot, got, want)
	}
}
