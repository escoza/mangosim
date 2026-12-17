package compat

import (
	"io/fs"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

// WithOverlayFiles layers extra (paths "_overlay/<module>@<dir>/<file>") over
// the embedded _overlay files until the test ends, for a test's own entries.
// Calls in one test stack; a test that needs a clean slate per case runs each
// in a subtest, whose cleanup restores the previous layer.
func WithOverlayFiles(t testing.TB, extra fstest.MapFS) {
	t.Helper()
	saved := overlayFiles
	overlayFiles = layered{extra, saved}
	t.Cleanup(func() { overlayFiles = saved })
}

// WithPkgsList makes resolve read every build list the second way (from the
// packages the build needs) until the test ends, where `go list -m all` would
// read it, so a test can compare the two ways where both work.
func WithPkgsList(t testing.TB) {
	t.Helper()
	forcePkgs = true
	t.Cleanup(func() { forcePkgs = false })
}

type layered [2]fs.FS

func (l layered) Open(name string) (fs.File, error) {
	if f, err := l[0].Open(name); err == nil {
		return f, nil
	}
	return l[1].Open(name)
}

// ReadDir merges the listings of both layers (the first wins on a name), so a
// walk of "_overlay" sees the test's files and the embedded ones; without it a
// non-empty extra hid the embedded tree from fs.WalkDir.
func (l layered) ReadDir(name string) ([]fs.DirEntry, error) {
	var out []fs.DirEntry
	var firstErr error
	found := false
	for _, f := range l {
		es, err := fs.ReadDir(f, name)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		found = true
		for _, e := range es {
			if !slices.ContainsFunc(out, func(o fs.DirEntry) bool { return o.Name() == e.Name() }) {
				out = append(out, e)
			}
		}
	}
	if !found {
		return nil, firstErr
	}
	slices.SortFunc(out, func(a, b fs.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	return out, nil
}

// BuildTags is the package's -tags reader, for a test of the spellings the go
// command accepts.
func BuildTags(tags string) []string { return buildTags(tags) }

// MarkOverlayImports is markOverlayImports over a used set and two build lists
// given by module path, for a test of the overlay-import closure.
func MarkOverlayImports(used map[string]bool, ws, off map[string]bool) (map[string]bool, error) {
	mk := func(paths map[string]bool) map[string]listed {
		m := map[string]listed{}
		for p := range paths {
			m[p] = listed{Path: p}
		}
		return m
	}
	return markOverlayImports(used, mk(ws), mk(off))
}

// WithoutUnmetForTest is withoutUnmet over the entries of Modules whose paths
// are in found, for a test of the fixpoint (a module dropped here leaves
// another without a module its overlay imports).
func WithoutUnmetForTest(found []string, strict bool) (skipped []Skipped, left []string, err error) {
	f := map[*Module]string{}
	for i := range Modules {
		if slices.Contains(found, Modules[i].Path) {
			f[&Modules[i]] = ""
		}
	}
	err = withoutUnmet(f, &skipped, strict, func(string) string { return "" })
	for m := range f {
		left = append(left, m.Path)
	}
	slices.Sort(left)
	return skipped, left, err
}
