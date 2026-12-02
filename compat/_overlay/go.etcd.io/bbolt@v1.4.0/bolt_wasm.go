// mangosim build overlay (compat): bbolt's per-arch sizes for wasm, where
// upstream's bolt_<arch>.go files are chosen by GOARCH and none names wasm.
// wasm linear memory is at most 4 GiB and a mapping is an ordinary
// allocation. Not an upstream file.

package bbolt

// maxMapSize represents the largest mmap size supported by Bolt.
const maxMapSize = 0x7FFFFFFF // 2GB

// maxAllocSize is the size used when creating array pointers.
const maxAllocSize = 0x7FFFFFFF
