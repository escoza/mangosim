//go:build !cgo

package zstdcgo

// Decompress decompresses nothing: the pure-Go fallback stands in for
// badger's y/zstd_nocgo.go, which keeps the cgo-only module out of a build
// with cgo off.
func Decompress(dst, src []byte) ([]byte, error) { return dst, nil }

// Compress compresses nothing, as above.
func Compress(dst, src []byte) ([]byte, error) { return dst, nil }
