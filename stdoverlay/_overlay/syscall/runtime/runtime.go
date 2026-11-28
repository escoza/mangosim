// mangosim syscall set: replaces upstream's one-line syscall_Getpagesize, by stdoverlay/syscall.go (fixSyscall); not a file.
// A wasip1 guest sees Linux's 4096-byte page (amd64, arm64), not wasm's 64 KiB; physPageSize stays wasm's, for memory growth.
func syscall_Getpagesize() int {
	if GOOS == "wasip1" {
		return 4096
	}
	return int(physPageSize)
}
