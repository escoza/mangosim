package main

import (
	"io/fs"
	"slices"
	"strings"
	"syscall"
	"testing"

	"go.escoza.com/mangosim/disk"
)

// TestInjectedErrnosTied: injectedErrnos is exactly the errnos the host's
// disk fault formats name (disk.FaultTraceFormats, the set host/fs.go
// traces). errClass reads it to tell the disk's error from the store's own,
// so an injected errno missing from it is a disk failure classed "logic",
// and an errno no format names is one the host never injects. Each format
// names its errno as one whole field; the lost fsync reports success and
// names none (the one exception). It is the tie the checker's
// TestStoreUnreadableErrnoTexts makes for its texts.
func TestInjectedErrnosTied(t *testing.T) {
	byName := map[string]syscall.Errno{"EIO": syscall.EIO, "ENOSPC": syscall.ENOSPC, "EROFS": syscall.EROFS}
	var named []syscall.Errno // what injectedErrnos must equal
	for _, f := range disk.FaultTraceFormats {
		var found []syscall.Errno
		for _, field := range strings.Fields(f) {
			if e, ok := byName[field]; ok {
				found = append(found, e)
			}
		}
		if len(found) == 0 && f == disk.TraceFsyncLost {
			continue // reports success: no store error carries it
		}
		if len(found) != 1 {
			t.Errorf("fault format %q names %d errnos byName holds (%v), want 1: a new one goes into byName and injectedErrnos", f, len(found), found)
			continue
		}
		if !slices.Contains(injectedErrnos, found[0]) {
			t.Errorf("injectedErrnos lacks %v, which fault format %q injects", found[0], f)
		}
		if got := errClass(&fs.PathError{Op: "open", Path: "/data/raft/raft.db", Err: found[0]}); got != "io" {
			t.Errorf("errClass of an open error carrying %v is %q, want io", found[0], got)
		}
		named = append(named, found[0])
	}
	if len(named) == 0 {
		t.Fatal("no fault format names an errno: the tie would be vacuous")
	}
	for _, e := range injectedErrnos {
		if !slices.Contains(named, e) {
			t.Errorf("injectedErrnos holds %v (%s), which no disk.FaultTraceFormats entry names", e, e)
		}
	}
}
