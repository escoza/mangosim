package disk

import "strings"

// The trace texts of the disk faults the host injects (host/fs.go derr and
// fsync). These formats are the one source of truth: host/fs.go traces with
// them, and every reader that asks "was a disk fault injected here?"
// (cmd/mangosim exec_classify.go, checker/store.go, shard/faults.go) calls
// IsFaultTrace, and every reader that asks "did an op get an injected error
// here?" (checker/restartfail.go) calls IsErrorTrace. host's TestDiskTraceFormats checks that every "disk: "
// trace call of host is one of these formats.
const (
	TraceEIO             = "disk: EIO %s"                            // op
	TraceENOSPC          = "disk: ENOSPC %s"                         // op
	TraceEROFS           = "disk: EROFS %s"                          // op
	TraceFsyncLost       = "disk: fsync ino=%d LOST"                 // a lost fsync: reported success, did not persist
	TraceFsyncPendingEIO = "disk: fsync ino=%d EIO (pending errseq)" // an earlier writeback error, reported at fsync
)

// FaultTraceFormats is every disk fault trace format, the set IsFaultTrace
// accepts.
var FaultTraceFormats = []string{TraceEIO, TraceENOSPC, TraceEROFS, TraceFsyncLost, TraceFsyncPendingEIO}

// IsFaultTrace reports whether a host trace text (the part after the "who"
// column) is one of FaultTraceFormats. It is an allowlist: any other
// "disk:" line, or a malformed one, is not a fault.
func IsFaultTrace(text string) bool {
	f := strings.Fields(text)
	if len(f) < 2 || f[0] != "disk:" {
		return false
	}
	switch f[1] {
	case "EIO", "ENOSPC", "EROFS":
		return len(f) >= 3 // the op
	case "fsync":
		if len(f) < 4 || !strings.HasPrefix(f[2], "ino=") || len(f[2]) == len("ino=") {
			return false
		}
		switch {
		case len(f) == 4 && f[3] == "LOST":
			return true
		case len(f) == 6 && f[3] == "EIO" && f[4] == "(pending" && f[5] == "errseq)":
			return true
		}
	}
	return false
}

// IsErrorTrace reports whether a host trace text is a disk fault that returned
// an error to the guest: one of FaultTraceFormats except TraceFsyncLost, a fsync
// that reported success. It is the same allowlist as IsFaultTrace.
func IsErrorTrace(text string) bool {
	if !IsFaultTrace(text) {
		return false
	}
	f := strings.Fields(text)
	return !(f[1] == "fsync" && f[len(f)-1] == "LOST")
}
