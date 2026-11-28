// Package mmap is the guest side of mangosim's memory-mapping registry and
// flock table (the design is in host/MMAP.md).
//
// wasm has no virtual memory, so Map allocates an ordinary []byte and
// registers it with the host through the mangosim.mmap import. From then on
// the host keeps it coherent with the node's simulated page cache: a write
// to the file through any fd is visible in the slice before the guest's
// next instruction, and stores into a writable mapping reach the page cache
// (and, after Sync or an fsync of the file, durable state) like any write.
//
// On other platforms every function returns errors.ErrUnsupported.
//
// Libraries that cannot import this package (bbolt, etcd fileutil) carry
// the same few lines in their build overlays (compat).
package mmap

// flock(2) operations (Linux values).
const (
	LOCK_SH = 1
	LOCK_EX = 2
	LOCK_NB = 4
	LOCK_UN = 8
)
