// mangosim build overlay (compat, reach fix F): this is upstream's
// internal/pathutil/pathutil_unix.go (Exists from os.Stat and ExpandHome of
// `~` and `$HOME`), under the wasip1 name. Upstream's constraint names the
// unixes and compat's retag only removes wasip1 from one, so the file joins
// the wasip1 build as this copy.

//go:build wasip1

package pathutil

import (
	"os"
	"path/filepath"
	"strings"
)

// Exists returns true if the specified path exists.
func Exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil || os.IsExist(err)
}

// ExpandHome substitutes `~` and `$HOME` at the start of the specified
// `path` using the provided `home` location.
func ExpandHome(path, home string) string {
	if path == "" || home == "" {
		return path
	}
	if path[0] == '~' {
		return filepath.Join(home, path[1:])
	}
	if strings.HasPrefix(path, "$HOME") {
		return filepath.Join(home, path[5:])
	}

	return path
}
