//go:build !wasip1

package main

// rawMmap exists off wasip1 only so `go test ./...` and `go vet ./...` build
// this guest for the host; the guest only runs under mangosim (wasip1).
func rawMmap(fd int32, off int64, length, ptr, prot uint32) uint32 {
	panic("probeguest: rawMmap is wasip1-only")
}
