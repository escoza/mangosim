//go:build cgo

// Package zstdcgo is badger v2/v3's y package in miniature (y/zstd_cgo.go):
// the DataDog/zstd import lives behind the cgo tag, with a pure-Go fallback
// beside it, so a build with cgo off never loads the cgo-only module and the
// same build with cgo on cannot compile it. See TestCgoOnlyDependencyReal.
package zstdcgo

import zstd "github.com/DataDog/zstd"

// CgoEnabled is used to check if CGO is enabled while building.
const CgoEnabled = true

// Decompress decompresses a block using the ZSTD algorithm.
func Decompress(dst, src []byte) ([]byte, error) {
	return zstd.Decompress(dst, src)
}

// Compress compresses a block using the ZSTD algorithm.
func Compress(dst, src []byte) ([]byte, error) {
	return zstd.Compress(dst, src)
}
