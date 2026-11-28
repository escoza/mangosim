// Copyright 2016 The etcd Authors
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

// mangosim build overlay (compat): this file replaces upstream's
// lock_flock.go for wasip1 builds, calling the mangosim host's flock table
// (host/MMAP.md) instead of syscall.Flock, which wasip1 lacks. It is
// the go.etcd.io/etcd/client/pkg/v3 v3.6.4 overlay for the older package
// that raft-wal v0.4.0 imports (only for Preallocate).

//go:build wasip1

package fileutil

import (
	"os"
	"syscall"
	"time"
)

//go:wasmimport mangosim flock
func mangosimFlock(fd int32, how uint32) uint32

const (
	mangosimLockEX = 2
	mangosimLockNB = 4
)

func flockTryLockFile(path string, flag int, perm os.FileMode) (*LockedFile, error) {
	f, err := os.OpenFile(path, flag, perm)
	if err != nil {
		return nil, err
	}
	if e := mangosimFlock(int32(f.Fd()), mangosimLockEX|mangosimLockNB); e != 0 {
		f.Close()
		if syscall.Errno(e) == syscall.EAGAIN {
			return nil, ErrLocked
		}
		return nil, syscall.Errno(e)
	}
	return &LockedFile{f}, nil
}

// flockLockFile blocks until the lock is free. The host never blocks (the
// holder may be another goroutine of this one-thread guest), so this
// retries every millisecond of virtual time.
func flockLockFile(path string, flag int, perm os.FileMode) (*LockedFile, error) {
	f, err := os.OpenFile(path, flag, perm)
	if err != nil {
		return nil, err
	}
	for {
		e := mangosimFlock(int32(f.Fd()), mangosimLockEX|mangosimLockNB)
		if e == 0 {
			return &LockedFile{f}, nil
		}
		if syscall.Errno(e) != syscall.EAGAIN {
			f.Close()
			return nil, syscall.Errno(e)
		}
		time.Sleep(time.Millisecond)
	}
}
