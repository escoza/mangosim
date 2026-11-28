// Command guest does not build for wasip1: syscall.Mmap does not exist there.
package main

import "syscall"

func main() {
	_, _ = syscall.Mmap(0, 0, 4096, syscall.PROT_READ, syscall.MAP_SHARED)
}
