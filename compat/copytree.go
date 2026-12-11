package compat

// The file-tree helpers of compat.go: copyTree copies a module directory,
// copyFile one file, and mapTree/mapDir map a module's files to the overlay's
// virtual paths as the go command sees them. writeFound in compat.go and
// prepare in prepare.go call them.

import (
	"io/fs"
	"os"
	"path/filepath"
)

func copyFile(src, dst string) error {
	b, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	return os.WriteFile(dst, b, 0o644)
}

// copyTree copies a module directory (regular files only; the module cache
// has no symlinks) with writable permissions.
func copyTree(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		t := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(t, 0o755)
		}
		if !d.Type().IsRegular() {
			return nil
		}
		return copyFile(p, t)
	})
}

// mapTree maps, in repl, every file of the module directory src at the same
// relative path under the virtual directory dst, as the go command sees the
// tree: through symbolic links, to files and to directories alike (a link
// that closes a cycle and a dangling link are left out). It also leaves out
// what is not part of the module: nested modules (a directory with its own
// go.mod) and version control directories.
func mapTree(src, dst string, repl map[string]string) error {
	return mapDir(src, dst, repl, nil)
}

// mapDir is mapTree for the directory p (on disk, maybe reached through a
// link) at the virtual path v; walking holds the resolved paths of the
// directories that contain it.
func mapDir(p, v string, repl map[string]string, walking []string) error {
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		return err
	}
	for _, w := range walking {
		if w == real {
			return nil
		}
	}
	walking = append(walking, real)
	ents, err := os.ReadDir(p)
	if err != nil {
		return err
	}
	for _, e := range ents {
		sp, sv := filepath.Join(p, e.Name()), filepath.Join(v, e.Name())
		fi, err := os.Stat(sp)
		if err != nil {
			continue
		}
		switch {
		case fi.IsDir():
			switch e.Name() {
			case ".git", ".hg", ".svn", ".bzr":
				continue
			}
			if _, err := os.Stat(filepath.Join(sp, "go.mod")); err == nil {
				continue
			}
			if err := mapDir(sp, sv, repl, walking); err != nil {
				return err
			}
		case fi.Mode().IsRegular():
			repl[sv] = sp
		}
	}
	return nil
}
