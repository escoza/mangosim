//go:build wasip1

/*
 * SPDX-FileCopyrightText: © 2020 Dgraph Labs, Inc. and Contributors
 * SPDX-License-Identifier: Apache-2.0
 */

// mangosim build overlay (compat): the pure-Go Search of this entry, for the
// ristretto version (v0.0.4-0.20201205013540-bafef7527542, badger v3.2011.0)
// whose z/simd has no wasip1 build at all: stub_search.go declares Search
// without a body and search.s implements it in amd64 assembly, which the
// entry's retag keeps off wasip1. The body below the comment is upstream's
// own pure-Go Search, as upstream wrote it in the next pseudo-version
// (bb5d392ed82d), where it lives in z/simd/search.go behind a GOARCH list
// without wasm; here it is wasip1-only, so the native builds still take the
// assembly.

package simd

// Search uses the Clever search to find the correct key.
func Search(xs []uint64, k uint64) int16 {
	if len(xs) < 8 {
		return Naive(xs, k)
	}
	var twos, pk [4]uint64
	pk[0] = k
	pk[1] = k
	pk[2] = k
	pk[3] = k
	for i := 0; i < len(xs); i += 8 {
		twos[0] = xs[i]
		twos[1] = xs[i+2]
		twos[2] = xs[i+4]
		twos[3] = xs[i+6]
		if twos[0] >= pk[0] {
			return int16(i / 2)
		}
		if twos[1] >= pk[1] {
			return int16((i + 2) / 2)
		}
		if twos[2] >= pk[2] {
			return int16((i + 4) / 2)
		}
		if twos[3] >= pk[3] {
			return int16((i + 6) / 2)
		}

	}
	return int16(len(xs) / 2)
}
