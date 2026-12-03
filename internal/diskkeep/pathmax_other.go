//go:build !(darwin || freebsd || netbsd || openbsd || dragonfly || solaris || illumos)

package diskkeep

// maxPathLen is the longest absolute host path of a written entry, in bytes
// (PATH_MAX without the NUL), so it can be opened by path. Linux's PATH_MAX is
// 4096; the BSDs and macOS have 1024 (pathmax_bsd.go).
const maxPathLen = 4095
