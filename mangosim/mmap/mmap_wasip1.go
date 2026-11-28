//go:build wasip1

package mmap

import (
	"errors"
	"os"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

//go:wasmimport mangosim mmap
func mangosimMmap(fd int32, off int64, length, ptr, prot uint32) uint32

//go:wasmimport mangosim munmap
func mangosimMunmap(ptr, length uint32) uint32

//go:wasmimport mangosim msync
func mangosimMsync(ptr, length uint32) uint32

//go:wasmimport mangosim flock
func mangosimFlock(fd int32, how uint32) uint32

// live keeps every mapped slice reachable until Unmap: the host writes into
// that memory, so the GC must not free it (the wasm GC does not move
// objects, so the address stays valid).
var (
	mu   sync.Mutex
	live = map[uintptr][]byte{}
)

func errno(e uint32) error {
	if e == 0 {
		return nil
	}
	return syscall.Errno(e)
}

func ptrOf(b []byte) uintptr { return uintptr(unsafe.Pointer(unsafe.SliceData(b))) }

// Map returns a length-byte view of f starting at off. Bytes past the end
// of the file read as zeros and follow the file as it grows. With writable
// set, stores into the slice are stores into the file's page cache.
// As mmap(2) does for a shared mapping, it fails with EACCES if f is not
// open for reading, or if writable is set and f is not open for writing.
func Map(f *os.File, off int64, length int, writable bool) ([]byte, error) {
	if length <= 0 || length > 1<<31 {
		return nil, syscall.EINVAL
	}
	b := make([]byte, length)
	prot := uint32(1)
	if writable {
		prot |= 2
	}
	if err := errno(mangosimMmap(int32(f.Fd()), off, uint32(length), uint32(ptrOf(b)), prot)); err != nil {
		return nil, err
	}
	mu.Lock()
	live[ptrOf(b)] = b
	mu.Unlock()
	return b, nil
}

// Unmap removes the mapping b (as returned by Map). A writable mapping's
// stores are in the page cache afterwards; they are durable only after an
// fsync of the file.
func Unmap(b []byte) error {
	p := ptrOf(b)
	mu.Lock()
	_, ok := live[p]
	delete(live, p)
	mu.Unlock()
	if !ok {
		return syscall.EINVAL
	}
	return errno(mangosimMunmap(uint32(p), uint32(len(b))))
}

// Sync is msync(MS_SYNC): the mapping's stores go to the page cache and the
// file is fsynced, with fd_sync's latency and injected faults.
func Sync(b []byte) error { return errno(mangosimMsync(uint32(ptrOf(b)), uint32(len(b)))) }

// Flock is flock(2). Without LOCK_NB a conflicting request retries every
// millisecond of virtual time until the holder releases (the host cannot
// block: the holder may be another goroutine of this same guest).
func Flock(f *os.File, how int) error {
	for {
		err := errno(mangosimFlock(int32(f.Fd()), uint32(how)))
		if !errors.Is(err, syscall.EAGAIN) || how&LOCK_NB != 0 {
			return err
		}
		time.Sleep(time.Millisecond)
	}
}
