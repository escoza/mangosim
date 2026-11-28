// Copyright (c) 2012, Suryandaru Triandana <syndtr@gmail.com>
// All rights reserved.
//
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// mangosim build overlay (compat, X7): goleveldb has no storage for
// wasip1 (file_storage_nacl.go refuses everything with ENOTSUP). This file is
// upstream's file_storage_unix.go with the constraint changed to wasip1 and
// the one syscall.Flock call routed to the mangosim host's flock table
// (host/MMAP.md), so that two openers of one database in one node
// conflict as they do on Linux. Nothing else differs.

//go:build wasip1

package storage

import (
	"os"
	"syscall"
)

//go:wasmimport mangosim flock
func mangosimFlock(fd int32, how uint32) uint32

// flock(2) operation bits, the Linux values the host uses.
const (
	lockSH = 1
	lockEX = 2
	lockNB = 4
	lockUN = 8
)

type unixFileLock struct {
	f *os.File
}

func (fl *unixFileLock) release() error {
	if err := setFileLock(fl.f, false, false); err != nil {
		return err
	}
	return fl.f.Close()
}

func newFileLock(path string, readOnly bool) (fl fileLock, err error) {
	var flag int
	if readOnly {
		flag = os.O_RDONLY
	} else {
		flag = os.O_RDWR
	}
	f, err := os.OpenFile(path, flag, 0)
	if os.IsNotExist(err) {
		f, err = os.OpenFile(path, flag|os.O_CREATE, 0644)
	}
	if err != nil {
		return
	}
	err = setFileLock(f, readOnly, true)
	if err != nil {
		f.Close()
		return
	}
	fl = &unixFileLock{f: f}
	return
}

func setFileLock(f *os.File, readOnly, lock bool) error {
	how := uint32(lockUN)
	if lock {
		if readOnly {
			how = lockSH
		} else {
			how = lockEX
		}
	}
	if e := mangosimFlock(int32(f.Fd()), how|lockNB); e != 0 {
		return syscall.Errno(e)
	}
	return nil
}

func rename(oldpath, newpath string) error {
	return os.Rename(oldpath, newpath)
}

func isErrInvalid(err error) bool {
	if err == os.ErrInvalid {
		return true
	}
	// Go < 1.8
	if syserr, ok := err.(*os.SyscallError); ok && syserr.Err == syscall.EINVAL {
		return true
	}
	// Go >= 1.8 returns *os.PathError instead
	if patherr, ok := err.(*os.PathError); ok && patherr.Err == syscall.EINVAL {
		return true
	}
	return false
}

func syncDir(name string) error {
	// As per fsync manpage, Linux seems to expect fsync on directory, however
	// some system don't support this, so we will ignore syscall.EINVAL.
	//
	// From fsync(2):
	//   Calling fsync() does not necessarily ensure that the entry in the
	//   directory containing the file has also reached disk. For that an
	//   explicit fsync() on a file descriptor for the directory is also needed.
	f, err := os.Open(name)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := f.Sync(); err != nil && !isErrInvalid(err) {
		return err
	}
	return nil
}
