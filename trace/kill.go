package trace

import "slices"

// The kill lines host/sim.go prints for a plain kill that finds the process
// in a disk latency wait (kill, dieKilled): the process stays in D until the
// call completes, so the kill is traced deferred at its instant, while the
// process is still up, and its death at the wait's end. An fsync's wait
// (disk.Mode.FsyncLat) has the fsync spelling (FmtKillDeferredFsync,
// FmtKillAfterFsync); any other disk call's (disk.Mode.ReadLat, WriteLat,
// OpLat) the disk-op one (FmtKillDeferredDiskOp, FmtKillAfterDiskOp). The
// four are Kinds rows (kinds.go); host prints them and every trace reader
// matches through KillDeferred and KillAfter, so a new wait's spelling
// reaches every reader at once.
//
// KillDeferred is the closed set of a deferred kill's lines at its instant
// (a host line's Msg): the process is still up. KillAfter is the closed set
// of their death lines, in the same order: the incarnation ends there, with
// an "exit 137" at the same instant. Neither is ever written.
var (
	KillDeferred = []string{FmtKillDeferredFsync, FmtKillDeferredDiskOp}
	KillAfter    = []string{FmtKillAfterFsync, FmtKillAfterDiskOp}
)

// IsKillDeferred reports whether msg is a deferred kill's line at its
// instant (KillDeferred).
func IsKillDeferred(msg string) bool { return slices.Contains(KillDeferred, msg) }

// IsKillAfter reports whether msg is a deferred kill's death line
// (KillAfter).
func IsKillAfter(msg string) bool { return slices.Contains(KillAfter, msg) }
