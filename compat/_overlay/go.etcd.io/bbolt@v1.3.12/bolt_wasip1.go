//go:build wasip1

// mangosim build overlay (compat): bbolt's OS layer on wasip1, on the
// mangosim host's mapping registry and flock table (host/MMAP.md). Same file
// as the v1.5.0 entry's, with maxMapSize where v1.5.0 says common.MaxMapSize
// and ErrTimeout (v1.3.12 has no errors package).
// mmap allocates a []byte and registers it read-only with the host, which
// keeps it coherent with every write to the file, so bbolt reads exactly
// what a shared mapping would show. fdatasync is boltsync_unix.go's
// file.Sync. Not an upstream file.
//
// The flock retry loop and the mmap/munmap bookkeeping are adapted from
// upstream bolt_unix.go (go.etcd.io/bbolt v1.3.12) (Copyright (c) 2013 Ben Johnson, MIT License; the
// license is in the module's LICENSE file). The rest is new.

package bbolt

import (
	"syscall"
	"time"
	"unsafe"
)

//go:wasmimport mangosim mmap
func mangosimMmap(fd int32, off int64, length, ptr, prot uint32) uint32

//go:wasmimport mangosim munmap
func mangosimMunmap(ptr, length uint32) uint32

//go:wasmimport mangosim flock
func mangosimFlock(fd int32, how uint32) uint32

const (
	mangosimLockSH = 1
	mangosimLockEX = 2
	mangosimLockNB = 4
	mangosimLockUN = 8
)

func mangosimErr(e uint32) error {
	if e == 0 {
		return nil
	}
	return syscall.Errno(e)
}

// flock acquires an advisory lock on a file descriptor.
func flock(db *DB, exclusive bool, timeout time.Duration) error {
	var t time.Time
	if timeout != 0 {
		t = time.Now()
	}
	how := uint32(mangosimLockNB | mangosimLockSH)
	if exclusive {
		how = mangosimLockNB | mangosimLockEX
	}
	for {
		err := mangosimErr(mangosimFlock(int32(db.file.Fd()), how))
		if err == nil {
			return nil
		} else if err != syscall.EAGAIN {
			return err
		}
		if timeout != 0 && time.Since(t) > timeout-flockRetryTimeout {
			return ErrTimeout
		}
		time.Sleep(flockRetryTimeout)
	}
}

// funlock releases an advisory lock on a file descriptor.
func funlock(db *DB) error {
	return mangosimErr(mangosimFlock(int32(db.file.Fd()), mangosimLockUN))
}

// mmap maps sz bytes of the DB's data file (read-only, shared).
func mmap(db *DB, sz int) error {
	if sz <= 0 || sz > maxMapSize {
		return syscall.EINVAL
	}
	b := make([]byte, sz)
	p := unsafe.Pointer(unsafe.SliceData(b))
	if err := mangosimErr(mangosimMmap(int32(db.file.Fd()), 0, uint32(sz), uint32(uintptr(p)), 1)); err != nil {
		return err
	}
	db.dataref = b
	db.data = (*[maxMapSize]byte)(p)
	db.datasz = sz
	return nil
}

// munmap unmaps a DB's data file from memory.
func munmap(db *DB) error {
	if db.dataref == nil {
		return nil
	}
	err := mangosimErr(mangosimMunmap(uint32(uintptr(unsafe.Pointer(unsafe.SliceData(db.dataref)))), uint32(len(db.dataref))))
	db.dataref = nil
	db.data = nil
	db.datasz = 0
	return err
}

// mlock and munlock: there is no paging to prevent.
func mlock(db *DB, fileSize int) error   { return nil }
func munlock(db *DB, fileSize int) error { return nil }
