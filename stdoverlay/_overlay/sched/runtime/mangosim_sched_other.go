// Added to package runtime by mangosim's "sched" overlay set
// (stdoverlay/sched.go); not part of the Go distribution.

//go:build !wasip1

package runtime

// mangosimSched is false off wasip1: the hook the set inserts into runqget is
// dead code there (more than one P can steal, so swapping run-queue entries
// would race), and the compiler removes it.
const mangosimSched = false

func mangosimSchedPick(pp *p, h, t uint32) uint32 { return h }
