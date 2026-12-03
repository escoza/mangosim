// Copyright 2011 Evan Shaw. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// mangosim build overlay (compat, reach fix C): blevesearch/mmap-go picks
// its file by GOARCH, and mmap_wasm.go (every call ENOTSUP) is the one wasm
// gets, so a package that maps a file builds and fails at run time. This is
// upstream's mmap_unix.go with the constraint wasip1, on the x/sys overlay's
// Mmap, Msync, Mlock, Munlock and Munmap, which go to the mangosim host's
// mapping registry (host/MMAP.md), as the ristretto v2.2.0 entry's
// z/mmap_wasip1.go does. Nothing else differs: MAP_PRIVATE and MAP_ANON are
// EINVAL there, as a shared-only registry cannot hand out a private copy.

//go:build wasip1

package mmap

import (
	"golang.org/x/sys/unix"
)

func mmap(len int, inprot, inflags, fd uintptr, off int64) ([]byte, error) {
	flags := unix.MAP_SHARED
	prot := unix.PROT_READ
	switch {
	case inprot&COPY != 0:
		prot |= unix.PROT_WRITE
		flags = unix.MAP_PRIVATE
	case inprot&RDWR != 0:
		prot |= unix.PROT_WRITE
	}
	if inprot&EXEC != 0 {
		prot |= unix.PROT_EXEC
	}
	if inflags&ANON != 0 {
		flags |= unix.MAP_ANON
	}

	b, err := unix.Mmap(int(fd), off, len, prot, flags)
	if err != nil {
		return nil, err
	}
	return b, nil
}

func (m MMap) flush() error {
	return unix.Msync([]byte(m), unix.MS_SYNC)
}

func (m MMap) lock() error {
	return unix.Mlock([]byte(m))
}

func (m MMap) unlock() error {
	return unix.Munlock([]byte(m))
}

func (m MMap) unmap() error {
	return unix.Munmap([]byte(m))
}
