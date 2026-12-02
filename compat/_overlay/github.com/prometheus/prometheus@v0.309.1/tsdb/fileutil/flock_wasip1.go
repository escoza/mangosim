// Copyright 2016 The Prometheus Authors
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

// mangosim build overlay (compat): upstream's flock_unix.go for wasip1, with
// the constraint wasip1 and syscall.Flock replaced by the host's
// mangosim.flock (host/MMAP.md), which wasip1 lacks. flock_unix.go's
// constraint names the unixes and leaves wasip1 out, so newLock had no
// definition there. Not an upstream file.

//go:build wasip1

package fileutil

import (
	"os"
	"syscall"
)

//go:wasmimport mangosim flock
func mangosimFlock(fd int32, how uint32) uint32

const (
	mangosimLockEX = 2
	mangosimLockNB = 4
	mangosimLockUN = 8
)

type mangosimLock struct {
	f *os.File
}

func (l *mangosimLock) Release() error {
	if err := l.set(false); err != nil {
		return err
	}
	return l.f.Close()
}

func (l *mangosimLock) set(lock bool) error {
	how := uint32(mangosimLockUN)
	if lock {
		how = mangosimLockEX | mangosimLockNB
	}
	if e := mangosimFlock(int32(l.f.Fd()), how); e != 0 {
		return syscall.Errno(e)
	}
	return nil
}

func newLock(fileName string) (Releaser, error) {
	f, err := os.OpenFile(fileName, os.O_RDWR|os.O_CREATE, 0o666)
	if err != nil {
		return nil, err
	}
	l := &mangosimLock{f}
	err = l.set(true)
	if err != nil {
		f.Close()
		return nil, err
	}
	return l, nil
}
