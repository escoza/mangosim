// Copyright 2018 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build wasm

package exec

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// ErrNotFound is the error resulting if a path search failed to find an executable file.
var ErrNotFound = errors.New("executable file not found in $PATH")

// LookPath searches for an executable named file in the
// directories named by the PATH environment variable.
// If file contains a slash, it is tried directly and the PATH is not consulted.
// The result may be an absolute path or a path relative to the current directory.
//
// mangosim: as lp_unix.go's lookPath, over the simulated disk (mangosim runs a
// wasm file found there as a child process). WASI has no permission bits,
// so every regular file counts as executable. (On go1.24, whose lp_wasm.go
// defines LookPath itself, stdoverlay renames this function.)
func lookPath(file string) (string, error) {
	if strings.Contains(file, "/") {
		err := mangosimFindExecutable(file)
		if err == nil {
			return file, nil
		}
		return "", &Error{file, err}
	}
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if dir == "" {
			dir = "."
		}
		path := filepath.Join(dir, file)
		if err := mangosimFindExecutable(path); err == nil {
			if !filepath.IsAbs(path) {
				return path, &Error{file, ErrDot}
			}
			return path, nil
		}
	}
	return "", &Error{file, ErrNotFound}
}

func mangosimFindExecutable(file string) error {
	d, err := os.Stat(file)
	if err != nil {
		return err
	}
	if d.Mode().IsDir() {
		return syscall.EISDIR
	}
	if !d.Mode().IsRegular() {
		return fs.ErrPermission
	}
	return nil
}

// lookExtensions is a no-op on non-Windows platforms, since
// they do not restrict executables to specific extensions.
func lookExtensions(path, dir string) (string, error) {
	return path, nil
}
