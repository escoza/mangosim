// Copyright 2023 The LevelDB-Go and Pebble Authors. All rights reserved. Use
// of this source code is governed by a BSD-style license that can be found in
// the LICENSE file.

// mangosim build overlay (compat): pebble v1.1.5's vfs has no default FS for
// wasip1 (its only file that builds there, file_lock_generic.go, names a
// type defFS that no longer exists). This file is upstream's default_unix.go
// (darwin and the BSDs) for wasip1, so vfs.Default is the os package on the
// mangosim disk model. One change: OpenDir opens with no flags (wasip1 has no
// O_CLOEXEC). As in default_unix.go, Prefetch and Preallocate are no-ops and
// SyncData and SyncTo are a full fsync (default_linux.go uses readahead,
// fallocate KEEP_SIZE and fdatasync: adapters/README-pebble-fidelity.md).
// The v2.1.7 entry's file also has the Stat wrapper and deviceIDFromFileInfo
// that pebble/v2 added; v1.1.5 has neither.

//go:build wasip1

package vfs

import (
	"os"

	"github.com/cockroachdb/errors"
)

func wrapOSFileImpl(osFile *os.File) File {
	return &unixFile{File: osFile, fd: osFile.Fd()}
}

func (defaultFS) OpenDir(name string) (File, error) {
	f, err := os.OpenFile(name, os.O_RDONLY, 0)
	if err != nil {
		return nil, errors.WithStack(err)
	}
	return &unixFile{f, InvalidFd}, nil
}

// Assert that unixFile implements vfs.File.
var _ File = (*unixFile)(nil)

type unixFile struct {
	*os.File
	fd uintptr
}

func (*unixFile) Prefetch(offset int64, length int64) error { return nil }
func (*unixFile) Preallocate(offset, length int64) error    { return nil }

func (f *unixFile) SyncData() error {
	return f.Sync()
}

func (f *unixFile) SyncTo(int64) (fullSync bool, err error) {
	if err = f.Sync(); err != nil {
		return false, err
	}
	return true, nil
}
