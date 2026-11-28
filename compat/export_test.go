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
