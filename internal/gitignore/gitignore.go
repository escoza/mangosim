// Package gitignore gives a directory a .gitignore of the single line "*"
// (git then leaves the directory's files alone) when the directory has none,
// so that the directories mangosim fills inside a user's module stay out of
// git status. The callers choose the directory, and pass only one whose place
// mangosim named itself: a package's report directory under MANGOSIM_OUT, the
// module's .mangosim, and a sweep's default mangosim-out. A directory the
// user named is never given one, and a .gitignore that is already there is
// kept, whatever it is.
package gitignore

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// Write makes dir hold a .gitignore file of the single line "*" (git then
// leaves everything under dir alone, that file included), making dir if it
// does not exist. A .gitignore that is already there is left as it is,
// whatever it is (a file, a link, a directory, a broken link): the user's own
// rules win, and an empty file opts the directory out. A .gitignore is only
// ever created, never opened for writing, so one that appears just before the
// write is neither followed nor overwritten. An error names the directory that
// could not be made or the file that could not be written.
func Write(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("gitignore: make %s: %w", dir, err)
	}
	gi := filepath.Join(dir, ".gitignore")
	f, err := os.OpenFile(gi, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if errors.Is(err, fs.ErrExist) {
		return nil // already there, whatever it is: kept
	}
	if err != nil {
		return fmt.Errorf("gitignore: write %s: %w", gi, err)
	}
	if _, err := f.WriteString("*\n"); err != nil {
		f.Close()
		return fmt.Errorf("gitignore: write %s: %w", gi, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("gitignore: write %s: %w", gi, err)
	}
	return nil
}
