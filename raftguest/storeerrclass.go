package main

import (
	"errors"
	"slices"
	"strings"
	"syscall"
)

// injectedErrnos are the errnos the host injects as disk faults (host/fs.go
// derr traces and returns exactly these: fs-readonly fails with EROFS,
// fs-shutdown and bad-range with EIO, disk-full with ENOSPC, and the
// pending-errseq fsync returns EIO; disk.Errno's other values are the
// model's own answers, never injected). Errno.Error() spells each one, so
// the message a %s wrap keeps is computed here, not spelled out: the guest
// runs on wasip1 ("I/O error", "No space left on device"), the tests on
// Linux ("input/output error"), and each side matches its own text.
var injectedErrnos = []syscall.Errno{syscall.EIO, syscall.ENOSPC, syscall.EROFS}

// errClass is "io" when a StoreLogs error carries one of the injected
// errnos — in its chain (errors.As against injectedErrnos only, so an
// errno the host never injects, wrapped with %w, stays logic) or in its
// text — and "logic" otherwise (the store refused the batch by itself,
// such as raft-wal's non-monotonic error). The checker's store rules
// (checker.storeRules) read it.
//
// The text match is for bbolt v1.5.0, which wraps some errors with %s and
// so drops the errno from the error chain while keeping its message in the
// text (db.go "mmap allocate error: %s", "file resize error: %s", "file
// sync error: %s": an injected ENOSPC on the grow truncate reaches
// StoreLogs as "file resize error: truncate /data/raft/raft.db: No space
// left on device", with no errno for errors.As to find). What it matches,
// exactly: the message is the whole Errno.Error() of an injected errno, or
// ends with ": " followed by that whole message (the tail every one of
// bbolt's %s wraps leaves). Nothing else: the errno text mid-message (a
// refusal that reports an earlier failure, such as "store refused batch
// (no space left on device reported earlier)"), or a text that only
// mentions "error", stays logic — the errno text alone, without the ": "
// tail, is not evidence the disk failed this call. It has no build tag so
// the default build's tests cover it; only store_x2.go (-store bolt|wal)
// calls it, as checkStoreBugs (storebugs.go) does.
func errClass(err error) string {
	var e syscall.Errno
	if errors.As(err, &e) && slices.Contains(injectedErrnos, e) {
		return "io"
	}
	msg := err.Error()
	for _, e := range injectedErrnos {
		if msg == e.Error() || strings.HasSuffix(msg, ": "+e.Error()) {
			return "io"
		}
	}
	return "logic"
}
