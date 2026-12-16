//go:build !wasip1

package crashtest

// No host, no crash: the scope opens, nothing is counted, and it ends with
// no crash, so CrashRecover runs write and then recover on write's files.
// No host, no fault either: a store call's error is always the store's own.

func crashArm(dir string) uint32 { return 0 }
func crashMark() int64           { return 0 }
func crashEnd() int64            { return -1 }
func crashFaulted() bool         { return false }
