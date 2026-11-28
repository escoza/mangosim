// Copyright 2016 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// mangosim fast path (fastpath): this file replaces Go's
// sha256block_noasm.go in a guest build. The upstream file is one line,
// block calling blockGeneric; here inputs of hostMin bytes or more go to
// the host's native SHA-256 compression through the mangosim.sha256_block
// import, which updates dig.h exactly as blockGeneric would.

//go:build (!386 && !amd64 && !arm64 && !loong64 && !ppc64 && !ppc64le && !riscv64 && !s390x) || purego

package sha256

import "unsafe"

// hostBlock runs the SHA-256 compression function over the n bytes at p
// (a multiple of 64) starting from the 8 state words at h, and stores the
// new state at h. The result is ignored (always 0).
//
//go:wasmimport mangosim sha256_block
func hostBlock(h unsafe.Pointer, p unsafe.Pointer, n uint32) uint32

// hostMin is the smallest input sent to the host: below it, the host call
// costs more than it saves (fastpath/README.md has the numbers).
const hostMin = 64

func block(dig *Digest, p []byte) {
	if len(p) < hostMin {
		blockGeneric(dig, p)
		return
	}
	hostBlock(unsafe.Pointer(&dig.h), unsafe.Pointer(&p[0]), uint32(len(p)))
}
