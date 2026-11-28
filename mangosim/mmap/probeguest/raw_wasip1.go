//go:build wasip1

package main

// rawMmap is mangosim's mmap host call, called directly so a test can pass
// arguments the syscall package would reject before the host sees them.
//
//go:wasmimport mangosim mmap
func rawMmap(fd int32, off int64, length, ptr, prot uint32) uint32
