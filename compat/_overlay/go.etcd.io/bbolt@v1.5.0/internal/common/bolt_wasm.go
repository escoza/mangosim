// mangosim build overlay (compat): bbolt's per-arch sizes for wasm.
// Not an upstream file.

package common

// MaxMapSize represents the largest mmap size supported by Bolt. wasm
// linear memory is at most 4 GiB and a mapping is an ordinary allocation.
const MaxMapSize = 0x7FFFFFFF // 2GB

// MaxAllocSize is the size used when creating array pointers.
const MaxAllocSize = 0x7FFFFFFF
