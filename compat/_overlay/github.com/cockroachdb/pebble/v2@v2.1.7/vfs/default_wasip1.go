// Copyright 2023 The LevelDB-Go and Pebble Authors. All rights reserved. Use
// of this source code is governed by a BSD-style license that can be found in
// the LICENSE file.

// mangosim build overlay (compat): pebble/v2 v2.1.7's vfs has no
// default FS for wasip1 (its only file that builds there, file_lock_generic.go,
// names a type defFS that no longer exists). This file is upstream's
// default_unix.go (darwin and the BSDs) for wasip1, so vfs.Default is the os
// package on the mangosim disk model. Two changes: OpenDir opens with no flags
// (wasip1 has no O_CLOEXEC), and deviceIDFromFileInfo splits st_dev the way
// Linux's new_decode_dev does instead of calling unix.Major and unix.Minor,
// which the x/sys overlay does not declare. As in default_unix.go, Prefetch
// and Preallocate are no-ops and SyncData and SyncTo are a full fsync
// (default_linux.go uses readahead, fallocate KEEP_SIZE, fdatasync and, on
// ext4, sync_file_range: adapters/README-pebble-fidelity.md).

//go:build wasip1

package vfs

import (
	"io/fs"
	"os"
	"syscall"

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

func (f *unixFile) Stat() (FileInfo, error)                 { return maybeWrapFileInfo(f.File.Stat()) }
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

func deviceIDFromFileInfo(finfo fs.FileInfo) DeviceID {
	dev := finfo.Sys().(*syscall.Stat_t).Dev
	return DeviceID{
		major: uint32((dev&0x00000000000fff00)>>8) | uint32((dev&0xfffff00000000000)>>32),
		minor: uint32(dev&0x00000000000000ff) | uint32((dev&0x00000ffffff00000)>>12),
	}
}
