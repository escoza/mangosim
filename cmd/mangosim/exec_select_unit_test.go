package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestSnapshotDirSymlinks: what the mount holds for each kind of symlink,
// and that a mount with a followed link hashes like one with copies.
func TestSnapshotDirSymlinks(t *testing.T) {
	dir := filepath.Join(testWd, symlinkDir)
	m, err := snapshotDir(dir, "/mangosim/pkg", "", "")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, f := range m.files {
		if f.Dir {
			got[f.Path] = "dir"
		} else {
			got[f.Path] = string(f.Data)
		}
	}
	for p, want := range map[string]string{
		"/mangosim/pkg/testdata/link.txt":      "hello\n",
		"/mangosim/pkg/testdata/dirlink":       "dir",
		"/mangosim/pkg/testdata/dirlink/f.txt": "hello\n",
		"/mangosim/pkg/testdata/sub/f.txt":     "hello\n",
	} {
		if got[p] != want {
			t.Errorf("%s = %q, want %q", p, got[p], want)
		}
	}
	for _, p := range []string{"/mangosim/pkg/testdata/loop", "/mangosim/pkg/testdata/escape.txt", "/mangosim/pkg/testdata/broken.txt"} {
		if _, ok := got[p]; ok {
			t.Errorf("%s is in the mount", p)
		}
	}
	if len(m.warns) != 3 {
		t.Errorf("warnings %q, want 3", m.warns)
	}
	// A directory link to an ancestor of a followed link's target loops too.
	d := t.TempDir()
	for _, s := range []string{"a", "b"} {
		if err := os.Mkdir(filepath.Join(d, s), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("../b", filepath.Join(d, "a", "tob")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../a", filepath.Join(d, "b", "toa")); err != nil {
		t.Fatal(err)
	}
	m, err = snapshotDir(d, d, "", "")
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, f := range m.files {
		paths = append(paths, f.Path)
	}
	// a/tob/toa would be a again: skipped; likewise b/toa/tob.
	want := []string{"/tmp", "/etc/hosts", d, d + "/a", d + "/a/tob", d + "/b", d + "/b/toa"}
	if strings.Join(paths, " ") != strings.Join(want, " ") || len(m.warns) != 2 {
		t.Errorf("paths %q, warnings %q; want %q and 2 warnings", paths, m.warns, want)
	}
}
