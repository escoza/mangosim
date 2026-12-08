// mangosim syscall set: replaces upstream's type Stat_t, by stdoverlay/syscall.go (fixSyscall); not a file.
// Rdev is added after the fields WASI's filestat fills (path_filestat_get and fd_filestat_get write 64 bytes at
// the start), so the host's writes land where they did; setDefaultMode sets it after every Stat, Lstat and
// Fstat: 0, Linux's st_rdev for a file that is not a device node (the simulated disk has none), or 0x103,
// Linux's /dev/null (1:3), for a character device (the host's are the null device and fds 0-2).
type Stat_t struct {
	Dev      uint64
	Ino      uint64
	Filetype uint8
	Nlink    uint64
	Size     uint64
	Atime    uint64
	Mtime    uint64
	Ctime    uint64

	Mode int

	// Uid and Gid are always zero on wasip1 platforms
	Uid uint32
	Gid uint32

	// Rdev is set by setDefaultMode: 0, or 0x103 for a character device.
	Rdev uint64
}
