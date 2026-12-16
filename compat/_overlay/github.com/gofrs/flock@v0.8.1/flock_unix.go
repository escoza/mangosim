// Copyright 2015 Tim Heckman. All rights reserved.
// Use of this source code is governed by the BSD 3-Clause
// license that can be found in the LICENSE file.

// mangosim build overlay (compat): this file replaces upstream's
// flock_unix.go for wasip1 builds, calling the mangosim host's flock table
// (host/MMAP.md) instead of syscall.Flock, which wasip1 lacks.

//go:build wasip1

package flock

import (
	"os"
	"syscall"
	"time"
)

//go:wasmimport mangosim flock
func mangosimFlock(fd int32, how uint32) uint32

const (
	mangosimLockSH = 1
	mangosimLockEX = 2
	mangosimLockNB = 4
	mangosimLockUN = 8
)

// Lock is a blocking call to try and take an exclusive file lock.
func (f *Flock) Lock() error {
	return f.lock(&f.l, mangosimLockEX)
}

// RLock is a blocking call to try and take a shared file lock.
func (f *Flock) RLock() error {
	return f.lock(&f.r, mangosimLockSH)
}

// lock blocks until the lock is free. The host never blocks (the holder may be
// another goroutine of this one-thread guest), so this retries every
// millisecond of virtual time.
func (f *Flock) lock(locked *bool, flag uint32) error {
	f.m.Lock()
	defer f.m.Unlock()

	if *locked {
		return nil
	}

	if f.fh == nil {
		if err := f.setFh(); err != nil {
			return err
		}
		defer f.ensureFhState()
	}

	var retried bool
	for {
		e := mangosimFlock(int32(f.fh.Fd()), flag|mangosimLockNB)
		if e == 0 {
			*locked = true
			return nil
		}
		err := syscall.Errno(e)
		if err == syscall.EAGAIN {
			time.Sleep(time.Millisecond)
			continue
		}
		if !retried {
			shouldRetry, reopenErr := f.reopenFDOnError(err)
			if reopenErr != nil {
				return reopenErr
			}
			if shouldRetry {
				retried = true
				continue
			}
		}
		return err
	}
}

// Unlock releases the lock and closes the file descriptor.
func (f *Flock) Unlock() error {
	f.m.Lock()
	defer f.m.Unlock()

	if (!f.l && !f.r) || f.fh == nil {
		return nil
	}

	if e := mangosimFlock(int32(f.fh.Fd()), mangosimLockUN); e != 0 {
		return syscall.Errno(e)
	}

	f.fh.Close()

	f.l = false
	f.r = false
	f.fh = nil

	return nil
}

// TryLock tries to take an exclusive file lock without blocking.
func (f *Flock) TryLock() (bool, error) {
	return f.try(&f.l, mangosimLockEX)
}

// TryRLock tries to take a shared file lock without blocking.
func (f *Flock) TryRLock() (bool, error) {
	return f.try(&f.r, mangosimLockSH)
}

func (f *Flock) try(locked *bool, flag uint32) (bool, error) {
	f.m.Lock()
	defer f.m.Unlock()

	if *locked {
		return true, nil
	}

	if f.fh == nil {
		if err := f.setFh(); err != nil {
			return false, err
		}
		defer f.ensureFhState()
	}

	var retried bool
retry:
	e := mangosimFlock(int32(f.fh.Fd()), flag|mangosimLockNB)
	if e == 0 {
		*locked = true
		return true, nil
	}
	err := syscall.Errno(e)
	if err == syscall.EAGAIN {
		return false, nil
	}
	if !retried {
		if shouldRetry, reopenErr := f.reopenFDOnError(err); reopenErr != nil {
			return false, reopenErr
		} else if shouldRetry {
			retried = true
			goto retry
		}
	}

	return false, err
}

func (f *Flock) reopenFDOnError(err error) (bool, error) {
	if err != syscall.EIO && err != syscall.EBADF {
		return false, nil
	}
	if st, err := f.fh.Stat(); err == nil {
		if st.Mode()&0600 == 0600 {
			f.fh.Close()
			f.fh = nil

			fh, err := os.OpenFile(f.path, os.O_CREATE|os.O_RDWR, os.FileMode(0600))
			if err != nil {
				return false, err
			}
			f.fh = fh
			return true, nil
		}
	}

	return false, nil
}
