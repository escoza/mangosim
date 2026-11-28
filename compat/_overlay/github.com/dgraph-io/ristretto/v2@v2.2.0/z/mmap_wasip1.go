//go:build wasip1

/*
 * SPDX-FileCopyrightText: © Hypermode Inc. <hello@hypermode.com>
 * SPDX-License-Identifier: Apache-2.0
 */

// mangosim build overlay (compat): this file replaces upstream's
// mmap_wasip1.go (ristretto/v2 v2.2.0), whose four functions answer ENOSYS,
// for wasip1 builds. mmap, munmap and msync go to the mangosim host's mapping
// registry (host/MMAP.md), which keeps the mapping coherent with the
// file's page cache both ways: stores into a writable mapping reach the page
// cache at the next host call and are durable after msync or fsync, and a
// write to the file through any fd shows in every mapping before the guest's
// next instruction. madvise is a no-op (no paging). The function signatures
// and their Linux results (mmap_linux.go, mmap_unix.go) are upstream's; the
// rest is new.

package z

import (
	"os"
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
// host writes file bytes into that memory until munmap, so the slice must stay
// reachable even if the caller drops it.
var (
	mangosimMapMu sync.Mutex
	mangosimMaps  = map[uintptr][]byte{}
)

// mmap maps the first size bytes of fd, shared, writable if writeable (as
// mmap_unix.go's unix.Mmap(fd, 0, size, PROT_READ[|PROT_WRITE], MAP_SHARED)).
// Bytes past the end of the file read as zeros. A size of 0 is EINVAL, as on
// Linux; the host answers EACCES for a writable mapping of a read-only fd.
func mmap(fd *os.File, writeable bool, size int64) ([]byte, error) {
	if size <= 0 || size > 1<<32-1 {
		return nil, syscall.EINVAL
	}
	b := make([]byte, size)
	p := uintptr(unsafe.Pointer(&b[0]))
	prot := uint32(1)
	if writeable {
		prot |= 2
	}
	if err := mangosimErr(mangosimMmap(int32(fd.Fd()), 0, uint32(size), uint32(p), prot)); err != nil {
		return nil, err
	}
	mangosimMapMu.Lock()
	mangosimMaps[p] = b
	mangosimMapMu.Unlock()
	return b, nil
}

// munmap unmaps a slice mmap returned, the whole of it (mmap_linux.go's
// munmap refuses an empty slice or one whose len is not its cap with EINVAL),
// storing a writable mapping's changes into the page cache first.
func munmap(b []byte) error {
	if len(b) == 0 {
		return syscall.EINVAL
	}
	p := uintptr(unsafe.Pointer(&b[0]))
	mangosimMapMu.Lock()
	defer mangosimMapMu.Unlock()
	m, ok := mangosimMaps[p]
	if !ok || len(m) != len(b) {
		return syscall.EINVAL
	}
	if err := mangosimErr(mangosimMunmap(uint32(p), uint32(len(m)))); err != nil {
		return err
	}
	delete(mangosimMaps, p)
	return nil
}

// madvise changes nothing: there is no paging to advise.
func madvise(b []byte, readahead bool) error { return nil }

// msync is msync(MS_SYNC) of the mapping b lies in: its changes go to the page
// cache and the file is fsynced, with fsync's latency, injected errors and
// fault states. The host syncs the whole file, which is stronger than Linux's
// range sync (MMAP.md). As on Linux, a start that is not a multiple of 4096
// bytes into its mapping is EINVAL and a range outside every mapping ENOMEM;
// an empty b is EINVAL (x/sys passes the unaligned address of a variable).
func msync(b []byte) error {
	if len(b) == 0 {
		return syscall.EINVAL
	}
	p := uintptr(unsafe.Pointer(&b[0]))
	mangosimMapMu.Lock()
	defer mangosimMapMu.Unlock()
	var base uintptr
	var m []byte
	for q, mb := range mangosimMaps {
		if q <= p && p+uintptr(len(b)) <= q+uintptr(len(mb)) {
			base, m = q, mb
			break
		}
	}
	if m == nil {
		if p&4095 != 0 {
			return syscall.EINVAL
		}
		return syscall.ENOMEM
	}
	if (p-base)&4095 != 0 {
		return syscall.EINVAL
	}
	return mangosimErr(mangosimMsync(uint32(base), uint32(len(m))))
}
