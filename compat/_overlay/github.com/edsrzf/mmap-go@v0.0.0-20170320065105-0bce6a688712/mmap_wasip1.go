// Copyright 2011 Evan Shaw. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// mangosim build overlay (compat): edsrzf/mmap-go before v1.0.0 has no file
// for wasip1 and calls the syscall package itself, so the module may be built
// without golang.org/x/sys. This file has the five functions of upstream's
// mmap_unix.go, with its signatures, over the mangosim host's mapping registry
// (host/MMAP.md), as the x/sys overlay's Mmap, Msync and Munmap do: a shared
// mapping of a file only (a private copy or an anonymous mapping is EINVAL, as
// is a length of 0), and flush is msync(MS_SYNC), which syncs the whole file.
// lock and unlock do nothing: the simulator has no paging.

//go:build wasip1

package mmap

import (
	"sync"
	"syscall"
	"unsafe"
)

//go:wasmimport mangosim mmap
func mangosimMmap(fd int32, off int64, length, ptr, prot uint32) uint32

//go:wasmimport mangosim munmap
func mangosimMunmap(ptr, length uint32) uint32

//go:wasmimport mangosim msync
func mangosimMsync(ptr, length uint32) uint32

func mangosimErr(e uint32) error {
	if e == 0 {
		return nil
	}
	return syscall.Errno(e)
}

// mangosimMaps holds every live mapping by the address of its first byte: the
// host writes file bytes into that memory until unmap, so the slice must stay
// reachable even if the caller drops it.
var (
	mangosimMapMu sync.Mutex
	mangosimMaps  = map[uintptr][]byte{}
)

func mmap(len int, inprot, inflags, fd uintptr, off int64) ([]byte, error) {
	if inprot&COPY != 0 || inflags&ANON != 0 {
		return nil, syscall.EINVAL
	}
	// off must be a multiple of 4096, Linux's page size: Map checks it from
	// 2017 on, the release before it leaves the check to the kernel.
	if len <= 0 || uint64(len) > 1<<32-1 || off < 0 || off&4095 != 0 {
		return nil, syscall.EINVAL
	}
	prot := uint32(1) // PROT_READ
	if inprot&RDWR != 0 {
		prot |= 2 // PROT_WRITE
	}
	if inprot&EXEC != 0 {
		prot |= 4 // PROT_EXEC
	}
	b := make([]byte, len)
	p := uintptr(unsafe.Pointer(&b[0]))
	if err := mangosimErr(mangosimMmap(int32(fd), off, uint32(len), uint32(p), prot)); err != nil {
		return nil, err
	}
	mangosimMapMu.Lock()
	mangosimMaps[p] = b
	mangosimMapMu.Unlock()
	return b, nil
}

// flush is msync(addr, len, MS_SYNC): the range may be part of a mapping,
// from a multiple of 4096 bytes into it (EINVAL otherwise, as on Linux), and a
// range outside every mapping is ENOMEM. An empty range is nil.
func flush(addr, len uintptr) error {
	if len == 0 {
		return nil
	}
	mangosimMapMu.Lock()
	defer mangosimMapMu.Unlock()
	for p, m := range mangosimMaps {
		if p <= addr && addr+len <= p+uintptr(cap(m)) {
			if (addr-p)&4095 != 0 {
				return syscall.EINVAL
			}
			return mangosimErr(mangosimMsync(uint32(p), uint32(cap(m))))
		}
	}
	return syscall.ENOMEM
}

func lock(addr, len uintptr) error { return nil }

func unlock(addr, len uintptr) error { return nil }

// unmap is munmap of a whole mapping; a part of one is EINVAL (the host keeps
// no partial mapping), where Linux would unmap the part.
func unmap(addr, len uintptr) error {
	mangosimMapMu.Lock()
	defer mangosimMapMu.Unlock()
	m, ok := mangosimMaps[addr]
	if !ok || uintptr(cap(m)) != len {
		return syscall.EINVAL
	}
	if err := mangosimErr(mangosimMunmap(uint32(addr), uint32(len))); err != nil {
		return err
	}
	delete(mangosimMaps, addr)
	return nil
}
