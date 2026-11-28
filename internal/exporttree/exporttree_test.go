package exporttree

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// privateOnly are paths export-deny.txt denies that the private tree holds
// and the export cannot: with all three Markers renamed away, the private
// tree still holds these, so it is not mistaken for the export.
var privateOnly = []string{"repin.sh", "lab", "docs/internal", "scripts/export-allow.txt"}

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
// fn's result (false when fn did not return).
func run(t *testing.T, fn func(testing.TB) bool) (*fakeTB, bool) {
	t.Helper()
	f := &fakeTB{TB: t}
	got := false
	done := make(chan struct{})
	go func() {
		defer close(done)
		got = fn(f)
	}()
	<-done
	return f, got
}

// tree makes a module root holding go.mod and the Markers named by keep
// (indexes), each as a regular file unless asDir.
func tree(t *testing.T, asDir bool, keep ...int) string {
	t.Helper()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, i := range keep {
		p := filepath.Join(root, filepath.FromSlash(Markers[i]))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		var err error
		if asDir {
			err = os.Mkdir(p, 0o755)
		} else {
			err = os.WriteFile(p, nil, 0o644)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// TestThisTreeIsPrivate: the tree the tests run in is the private tree (all
// three Markers and every privateOnly path), or the export (none of either).
// A private tree with any marker renamed away fails here: one or two gone is
// partial, all three gone leaves privateOnly paths behind.
func TestThisTreeIsPrivate(t *testing.T) {
	root, err := ModuleRoot()
	if err != nil {
		t.Fatal(err)
	}
	n, err := Count(root)
	if err != nil {
		t.Fatal(err)
	}
	var present []string
	for _, p := range privateOnly {
		if _, err := os.Lstat(filepath.Join(root, filepath.FromSlash(p))); err == nil {
			present = append(present, p)
		}
	}
	switch {
	case n == len(Markers) && len(present) == len(privateOnly):
		if Exported(t) {
			t.Fatal("Exported is true in the private tree")
		}
	case n == 0 && len(present) == 0:
		if !Exported(t) {
			t.Fatal("Exported is false in the export tree")
		}
	default:
		t.Fatalf("%s holds %d of the Markers %v and %v of the private-only paths %v: a private tree with a marker renamed away, or a broken export", root, n, Markers, present, privateOnly)
	}
}

// TestModuleRoot: from this package's directory, the root is two levels up
// and holds this package.
func TestModuleRoot(t *testing.T) {
	root, err := ModuleRoot()
	if err != nil {
		t.Fatal(err)
	}
	wd, _ := os.Getwd()
	if want := filepath.Join(wd, "..", ".."); filepath.Clean(want) != root {
		t.Fatalf("ModuleRoot = %s, want %s", root, filepath.Clean(want))
	}
}

// TestShapes: three markers are private, none is the export, one or two
// (each single marker and each pair, so neither the first nor the last is
// the only one read) is t.Fatal, and a directory counts as present.
func TestShapes(t *testing.T) {
	for _, c := range []struct {
		name      string
		asDir     bool
		keep      []int
		wantFatal bool
		want      bool
	}{
		{"all three", false, []int{0, 1, 2}, false, false},
		{"none", false, nil, false, true},
		{"only first", false, []int{0}, true, false},
		{"only second", false, []int{1}, true, false},
		{"only last", false, []int{2}, true, false},
		{"first two", false, []int{0, 1}, true, false},
		{"last two", false, []int{1, 2}, true, false},
		{"first and last", false, []int{0, 2}, true, false},
		{"three directories", true, []int{0, 1, 2}, false, false},
		{"one directory", true, []int{2}, true, false},
	} {
		root := tree(t, c.asDir, c.keep...)
		f, got := run(t, func(tb testing.TB) bool { return exportedAt(tb, root) })
		if (f.fatal != "") != c.wantFatal || f.skip != "" || (!c.wantFatal && got != c.want) {
			t.Errorf("%s: exported=%v fatal=%q skip=%q, want exported=%v fatal=%v", c.name, got, f.fatal, f.skip, c.want, c.wantFatal)
		}
	}
}

// TestDanglingLinkCounts: a marker that is a dangling symlink is present.
func TestDanglingLinkCounts(t *testing.T) {
	root := tree(t, false, 0, 1)
	if err := os.Symlink("nowhere", filepath.Join(root, filepath.FromSlash(Markers[2]))); err != nil {
		t.Fatal(err)
	}
	if n, err := Count(root); n != 3 || err != nil {
		t.Fatalf("Count = %d, %v; want 3", n, err)
	}
}

// TestCountError: a root that cannot hold the markers (a regular file) is an
// error, not a count of 0, and exportedAt on it is t.Fatal.
func TestCountError(t *testing.T) {
	root := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(root, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if n, err := Count(root); err == nil {
		t.Fatalf("Count on a regular file = %d, nil; want an error", n)
	}
	if f, _ := run(t, func(tb testing.TB) bool { return exportedAt(tb, root) }); f.fatal == "" {
		t.Fatal("exportedAt on a regular file did not t.Fatal")
	}
}

// TestFloor: in the private tree the private floor holds (a count between
// the two floors fails, the private floor itself passes), in the export the
// export floor holds (one under it fails, it passes), and a partial tree is
// t.Fatal at any count.
func TestFloor(t *testing.T) {
	for _, c := range []struct {
		name      string
		keep      []int
		n         int
		wantFatal string
	}{
		{"private, between the floors", []int{0, 1, 2}, 60, "only 60 traces, want >= 80 (the walk is broken)"},
		{"private, one under", []int{0, 1, 2}, 79, "only 79 traces, want >= 80 (the walk is broken)"},
		{"private, at the floor", []int{0, 1, 2}, 80, ""},
		{"export, one under", nil, 49, "only 49 traces, want >= 50 (the walk is broken)"},
		{"export, at the floor", nil, 50, ""},
		{"partial, over both", []int{0}, 1000, "neither the private tree nor the export"},
	} {
		root := tree(t, false, c.keep...)
		t.Chdir(root)
		f, got := run(t, func(tb testing.TB) bool { Floor(tb, c.n, 80, 50, "traces"); return true })
		switch {
		case c.wantFatal == "" && (f.fatal != "" || !got):
			t.Errorf("%s: fatal=%q returned=%v, want no fatal", c.name, f.fatal, got)
		case c.wantFatal != "" && !strings.Contains(f.fatal, c.wantFatal):
			t.Errorf("%s: fatal=%q, want one holding %q", c.name, f.fatal, c.wantFatal)
		}
	}
}

// TestSkip: Skip does nothing in the private tree, skips with SkipPrefix and
// the reason in the export, is t.Fatal in a partial tree and on an empty
// reason (checked before the tree is read).
func TestSkip(t *testing.T) {
	for _, c := range []struct {
		name       string
		keep       []int
		reason     string
		wantSkip   string
		wantFatal  bool
		wantReturn bool
	}{
		{"private", []int{0, 1, 2}, "why", "", false, true},
		{"export", nil, "why", SkipPrefix + "why", false, false},
		{"partial", []int{1}, "why", "", true, false},
		{"empty reason", []int{0, 1, 2}, "", "", true, false},
		{"empty reason in the export", nil, "", "", true, false},
	} {
		root := tree(t, false, c.keep...)
		t.Chdir(root)
		f, got := run(t, func(tb testing.TB) bool { Skip(tb, c.reason); return true })
		if f.skip != c.wantSkip || (f.fatal != "") != c.wantFatal || got != c.wantReturn {
			t.Errorf("%s: skip=%q fatal=%q returned=%v, want skip=%q fatal=%v returned=%v", c.name, f.skip, f.fatal, got, c.wantSkip, c.wantFatal, c.wantReturn)
		}
	}
}

// TestNoModuleRoot: from a directory with no go.mod at or above it (and none
// of the Markers, the export's shape), moduleRootFrom is an error and
// exportedFrom is t.Fatal: it never returns true, so no test relaxes when
// the root cannot be found.
func TestNoModuleRoot(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "a", "b")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for d := dir; ; d = filepath.Dir(d) {
		if _, err := os.Lstat(filepath.Join(d, "go.mod")); err == nil {
			t.Fatalf("%s holds a go.mod above the temp dir %s: this test needs a temp dir outside any module", d, dir)
		}
		if filepath.Dir(d) == d {
			break
		}
	}
	if root, err := moduleRootFrom(dir); err == nil {
		t.Fatalf("moduleRootFrom(%s) = %s, nil; want an error", dir, root)
	}
	f, got := run(t, func(tb testing.TB) bool { return exportedFrom(tb, dir) })
	if got || f.skip != "" || !strings.Contains(f.fatal, "no go.mod at or above "+dir) {
		t.Fatalf("exportedFrom with no module root: exported=%v fatal=%q skip=%q, want a t.Fatal naming %s", got, f.fatal, f.skip, dir)
	}
}

// TestExportedFrom: from a directory two levels under a module root,
// exportedFrom reads that root: true for the export's shape, false for the
// private tree's, and t.Fatal for a partial one.
func TestExportedFrom(t *testing.T) {
	for _, c := range []struct {
		name      string
		keep      []int
		want      bool
		wantFatal bool
	}{
		{"export", nil, true, false},
		{"private", []int{0, 1, 2}, false, false},
		{"partial", []int{1}, false, true},
	} {
		sub := filepath.Join(tree(t, false, c.keep...), "a", "b")
		if err := os.MkdirAll(sub, 0o755); err != nil {
			t.Fatal(err)
		}
		f, got := run(t, func(tb testing.TB) bool { return exportedFrom(tb, sub) })
		if (f.fatal != "") != c.wantFatal || f.skip != "" || got != c.want {
			t.Errorf("%s: exported=%v fatal=%q skip=%q, want exported=%v fatal=%v", c.name, got, f.fatal, f.skip, c.want, c.wantFatal)
		}
	}
}
