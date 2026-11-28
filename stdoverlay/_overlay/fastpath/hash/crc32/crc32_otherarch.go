// Copyright 2011 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// mangosim fast path (fastpath): this file replaces Go's
// crc32_otherarch.go in a guest build. Upstream reports no arch support, so
// crc32.go falls back to slicing-by-8. Here the "arch" implementation is the
// host's native hash/crc32 through the mangosim.crc32_update import for inputs
// of hostMin bytes or more, and exactly that slicing-by-8 fallback below it,
// so every result equals the upstream one.

//go:build !amd64 && !s390x && !ppc64le && !arm64 && !loong64

package crc32

import "unsafe"

// hostUpdate returns Update(crc, MakeTable(poly), the n bytes at p), with
// poly IEEE or Castagnoli.
//
//go:wasmimport mangosim crc32_update
func hostUpdate(poly, crc uint32, p unsafe.Pointer, n uint32) uint32

// hostMin is the smallest input sent to the host: below it, the host call
// costs more than it saves (fastpath/README.md has the numbers).
const hostMin = 64

func archAvailableIEEE() bool { return true }
func archInitIEEE()           { ieeeTable8 = slicingMakeTable(IEEE) }
func archUpdateIEEE(crc uint32, p []byte) uint32 {
	if len(p) < hostMin {
		return slicingUpdate(crc, ieeeTable8, p)
	}
	return hostUpdate(IEEE, crc, unsafe.Pointer(&p[0]), uint32(len(p)))
}

func archAvailableCastagnoli() bool { return true }
func archInitCastagnoli()           { castagnoliTable8 = slicingMakeTable(Castagnoli) }
func archUpdateCastagnoli(crc uint32, p []byte) uint32 {
	if len(p) < hostMin {
		return slicingUpdate(crc, castagnoliTable8, p)
	}
	return hostUpdate(Castagnoli, crc, unsafe.Pointer(&p[0]), uint32(len(p)))
}
