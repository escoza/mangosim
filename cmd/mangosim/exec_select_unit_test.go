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
	m, err := snapshotDir(dir, "/mangosim/pkg", false, dir, "", "")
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
	m, err = snapshotDir(d, d, false, d, "", "")
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, f := range m.files {
		paths = append(paths, f.Path)
	}
	// a/tob/toa would be a again: skipped; likewise b/toa/tob.
	want := []string{"/tmp", "/etc/hosts", "/etc/nsswitch.conf", d, d + "/a", d + "/a/tob", d + "/b", d + "/b/toa"}
	if strings.Join(paths, " ") != strings.Join(want, " ") || len(m.warns) != 2 {
		t.Errorf("paths %q, warnings %q; want %q and 2 warnings", paths, m.warns, want)
	}
}

// TestSnapshotDirModuleScope: the module walk (pkgDir below the walk root)
// copies a link to a sibling package (it is inside the module root now),
// skips one that leads outside it with a warning for the package under
// test, skips node_modules with the rest of the skip set, and warns about no
// link outside pkgDir.
func TestSnapshotDirModuleScope(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module ex.com/ms\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	pkg := filepath.Join(root, "pkg")
	sib := filepath.Join(root, "sib")
	for _, d := range []string{pkg, sib, filepath.Join(root, "node_modules", "nm")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(sib, "sib.txt"), []byte("sibling\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkg, "real.txt"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(filepath.Dir(root), "outside.txt")
	if err := os.WriteFile(outside, []byte("outside the module root\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Remove(outside) })
	other := t.TempDir() // a second module-shaped root: its link warns nothing
	links := map[string]string{
		filepath.Join(pkg, "up"):      "../sib",                  // a sibling package: inside the module root, copied
		filepath.Join(pkg, "out.txt"): outside,                   // outside the module root: skipped, warned (under pkgDir)
		filepath.Join(pkg, "tonm"):    "../node_modules/nm/x",    // inside the module root, in a skipped directory: skipped, warned
		filepath.Join(root, "far"):    filepath.Join(other, "x"), // outside pkgDir: skipped, no warning
	}
	for l, dest := range links {
		if err := os.Symlink(dest, l); err != nil {
			t.Fatal(err)
		}
	}
	// node_modules/nm/x exists, so the into-node_modules link is not broken:
	// it is skipped because the target directory is in the module skip set.
	if err := os.MkdirAll(filepath.Join(root, "node_modules", "nm"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "node_modules", "nm", "x"), []byte("nm\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// vendor is NOT in the skip set: a vendored module's files are what the
	// build reads, and a mutant adding it would empty them off the disk.
	if err := os.MkdirAll(filepath.Join(root, "vendor", "v"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "vendor", "v", "v.txt"), []byte("vendored\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(other, "x"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	m, err := snapshotDir(root, execModuleDir, true, pkg, "", "")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, f := range m.files {
		got[f.Path] = true
	}
	for _, want := range []string{
		execModuleDir + "/pkg/up/sib.txt", // the link to the sibling package is copied as what it points to
		execModuleDir + "/go.mod",
		execModuleDir + "/pkg/real.txt",
	} {
		if !got[want] {
			t.Errorf("%s is not in the module mount: %v", want, m.files)
		}
	}
	for _, gone := range []string{execModuleDir + "/pkg/out.txt", execModuleDir + "/pkg/tonm/x", execModuleDir + "/node_modules/nm/x", execModuleDir + "/far/x"} {
		if got[gone] {
			t.Errorf("%s is in the module mount", gone)
		}
	}
	for _, want := range []string{execModuleDir + "/vendor/v/v.txt", execModuleDir + "/pkg/up/sib.txt"} {
		if !got[want] {
			t.Errorf("%s is not in the module mount (vendor and a sibling package are not skipped)", want)
		}
	}
	if len(m.warns) != 2 || !strings.Contains(m.warns[0], "pkg/out.txt -> "+outside) || !strings.Contains(m.warns[0], "it leads outside the module root") || !strings.Contains(m.warns[1], "pkg/tonm") || !strings.Contains(m.warns[1], "the snapshot skips") {
		t.Errorf("warnings %q; want the out-of-module link and the into-node_modules link under pkgDir", m.warns)
	}

	// Package scope keeps node_modules on the disk (the skip set is the
	// module walk's): a mutant skipping node_modules unconditionally empties
	// it from a package snapshot.
	pkgTree := t.TempDir()
	nm := filepath.Join(pkgTree, "node_modules", "nm")
	if err := os.MkdirAll(nm, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nm, "x"), []byte("nm\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	pm, err := snapshotDir(pkgTree, pkgTree, false, pkgTree, "", "")
	if err != nil {
		t.Fatal(err)
	}
	pgot := map[string]bool{}
	for _, f := range pm.files {
		pgot[f.Path] = true
	}
	if !pgot[pkgTree+"/node_modules/nm/x"] {
		t.Errorf("a package snapshot dropped node_modules/nm/x: %v", pm.files)
	}
}
