// Copyright (c) Microsoft Corporation. All rights reserved.
// Licensed under the MIT License. See License.txt in the project root for license information.

// mangosim build overlay (compat, reach fix E): azblob's
// internal/shared defines Mmb in mmf_unix.go (the unixes), in mmf_windows.go
// (by file name) and, from v1.8.1, in mmf_js.go (js && wasm); none of them
// builds for wasip1, so buffer_manager.go does not build either: Mmb,
// NewMMB and (*Mmb).Delete have no definition. A simulated node has no
// anonymous mmap (the x/sys overlay's Mmap offers MAP_SHARED of a file only),
// so this is the heap answer upstream gives js: NewMMB returns size zero
// bytes. A negative size is syscall.EINVAL, an invalid length, where
// upstream's js file fails with a plain error. Delete drops the caller's
// reference, and the guest's collector reclaims the buffer.

//go:build wasip1

package shared

import "syscall"

// Mmb is a memory mapped buffer: here a heap-allocated byte slice.
type Mmb []byte

// NewMMB creates a new memory mapped buffer with the specified size, zero
// bytes long when size is 0. A negative size returns syscall.EINVAL.
func NewMMB(size int64) (Mmb, error) {
	if size < 0 {
		return nil, syscall.EINVAL
	}
	return make([]byte, int(size)), nil
}

// Delete cleans up the memory mapped buffer: afterwards *m is nil.
func (m *Mmb) Delete() {
	*m = nil
}
