//go:build darwin || freebsd || netbsd || openbsd || dragonfly || solaris || illumos

package diskkeep

// maxPathLen is the longest absolute host path of a written entry, in bytes
// (PATH_MAX without the NUL), so it can be opened by path. The BSDs, macOS and
// the illumos family have a PATH_MAX of 1024; Linux has 4096 (pathmax_other.go).
const maxPathLen = 1023
