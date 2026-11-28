//go:build wasip1

// mangosim build overlay (compat): boltdb/bolt's OS layer on wasip1,
// on the mangosim host's mapping registry and flock table. Same design as the
// bbolt one (host/MMAP.md). raft-boltdb/v2 links this package only
// for its v1-to-v2 migration helper. Not an upstream file.
//
// The flock retry loop and the mmap/munmap bookkeeping are adapted from
// upstream bolt_unix.go (github.com/boltdb/bolt v1.3.1) (Copyright (c) 2013 Ben Johnson, MIT License; the
// license is in the module's LICENSE file). The rest is new.

package bolt

import (
	"os"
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

func mangosimErr(e uint32) error {
	if e == 0 {
		return nil
	}
	return syscall.Errno(e)
}

// flock acquires an advisory lock on a file descriptor.
func flock(db *DB, mode os.FileMode, exclusive bool, timeout time.Duration) error {
	var t time.Time
	for {
		if t.IsZero() {
			t = time.Now()
		} else if timeout > 0 && time.Since(t) > timeout {
			return ErrTimeout
		}
		how := uint32(4 | 1) // LOCK_NB | LOCK_SH
		if exclusive {
			how = 4 | 2 // LOCK_NB | LOCK_EX
		}
		err := mangosimErr(mangosimFlock(int32(db.file.Fd()), how))
		if err == nil {
			return nil
		} else if err != syscall.EAGAIN {
			return err
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// funlock releases an advisory lock on a file descriptor.
func funlock(db *DB) error {
	return mangosimErr(mangosimFlock(int32(db.file.Fd()), 8))
}

// mmap maps sz bytes of the DB's data file (read-only, shared).
func mmap(db *DB, sz int) error {
	if sz <= 0 || sz > maxMapSize {
		return syscall.EINVAL
	}
	b := make([]byte, sz)
	p := unsafe.Pointer(&b[0]) // the module is go1.16: no unsafe.SliceData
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
	err := mangosimErr(mangosimMunmap(uint32(uintptr(unsafe.Pointer(&db.dataref[0]))), uint32(len(db.dataref))))
	db.dataref = nil
	db.data = nil
	db.datasz = 0
	return err
}
