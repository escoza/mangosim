package checker

import (
	"fmt"
	"slices"
	"strings"
	"syscall"
	"testing"

	"go.escoza.com/mangosim/disk"
)

// The store-unreadable rule's text leg against the host's injected errnos.
// disk.FaultTraceFormats is the set of disk faults the host injects, and
// each of them that returns an error to the guest (disk.IsErrorTrace) names
// its errno; the guest's open error then carries that errno's message.
// carriesInjectedErrno reads that message to tell the disk's error from the
// store's own, so injectedErrnoTexts and the formats must name the same
// errnos: a format's errno with no text is a disk failure the rule reports
// as the store's own, and a text of an errno no format names is a store
// error the rule excuses.

// suFaultLine is the host line of the fault format f, with a sample op or
// inode.
func suFaultLine(f string) string {
	if strings.Contains(f, "%d") && strings.Contains(f, "%s") {
		return fmt.Sprintf(f, 5, "data/MANIFEST")
	}
	if strings.Contains(f, "%s") {
		return fmt.Sprintf(f, "write ino=5 off=0 len=8 landed=0 path=data/MANIFEST")
	}
	return fmt.Sprintf(f, 5)
}

// TestStoreUnreadableErrnoTexts: injectedErrnoTexts is exactly the messages
// of the errnos the fault formats name, each in every spelling Go gives it
// (the build host's, read from syscall.Errno.Error, and wasip1's, the
// guest's, where it differs), lowercased as carriesInjectedErrno compares
// them; and per spelling the text leg reads it and the rule stays silent on
// an open failure that carries it. A format that returns no error (the lost
// fsync) names no errno and is the one exception; any other format
// disk.IsErrorTrace rejects, and any errno errnos does not hold, fails.
func TestStoreUnreadableErrnoTexts(t *testing.T) {
	errnos := map[string]syscall.Errno{"EIO": syscall.EIO, "ENOSPC": syscall.ENOSPC, "EROFS": syscall.EROFS}
	// wasip1's spelling (Go's syscall/tables_wasip1.go) where it differs
	// from the build host's beyond case.
	wasip1 := map[string]string{"EIO": "I/O error"}
	var want []string // the spellings, lowercased: the set injectedErrnoTexts must equal
	for _, f := range disk.FaultTraceFormats {
		line := suFaultLine(f)
		if !disk.IsErrorTrace(line) {
			if f != disk.TraceFsyncLost { // reports success: no open error carries it
				t.Errorf("format %q is in disk.FaultTraceFormats but disk.IsErrorTrace rejects its line %q: give disk.IsFaultTrace the fault, or list the format here with its reason", f, line)
			}
			continue
		}
		name := diskErrno(line)
		e, ok := errnos[name]
		if !ok {
			t.Errorf("format %q injects %s, which errnos does not hold: add it there and its message to injectedErrnoTexts", f, name)
			continue
		}
		guest := wasip1[name]
		if guest == "" {
			guest = e.Error()
		}
		for _, s := range []string{e.Error(), guest} {
			if !carriesInjectedErrno("open /data: sync: " + s) {
				t.Errorf("the text leg does not read %s spelled %q", name, s)
			}
			fatal := "7.001000000 n0.2  | FATAL open /data: sync: " + s
			if got := suLines(CheckKit(suEdit(suBase, "| FATAL open", []string{fatal}), KitConfig{})); len(got) != 0 {
				t.Errorf("the rule reports an open failure carrying %s spelled %q: %q", name, s, got)
			}
			if !slices.Contains(want, strings.ToLower(s)) {
				want = append(want, strings.ToLower(s))
			}
		}
	}
	if len(want) == 0 {
		t.Fatal("no fault format returns an error to the guest: the tie would be vacuous")
	}
	for _, m := range injectedErrnoTexts {
		if !slices.Contains(want, m) {
			t.Errorf("injectedErrnoTexts holds %q: no errno of disk.FaultTraceFormats has that message (they spell %q)", m, want)
		}
	}
	for _, w := range want {
		if !slices.Contains(injectedErrnoTexts, w) {
			t.Errorf("injectedErrnoTexts lacks %q, the message of an errno the host injects", w)
		}
	}
}
