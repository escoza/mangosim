//go:build wasip1

package main

import "unsafe"

//go:wasmimport mangosim crc32_update
func crc32Update(poly, crc uint32, p unsafe.Pointer, n uint32) uint32

var zero [1]byte

// hostCall is one host call that does no work: a CRC-32 of zero bytes.
func hostCall() uint32 { return crc32Update(0xedb88320, 0, unsafe.Pointer(&zero[0]), 0) }
