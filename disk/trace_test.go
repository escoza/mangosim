package disk

import (
	"fmt"
	"strings"
	"testing"
)

func TestIsFaultTrace(t *testing.T) {
	for _, f := range FaultTraceFormats {
		var s string
		if strings.Contains(f, "%s") {
			s = fmt.Sprintf(f, "rename /a /b")
		} else {
			s = fmt.Sprintf(f, 7)
		}
		if !IsFaultTrace(s) {
			t.Errorf("%q (format %q): not a fault", s, f)
		}
	}
	// An allowlist: anything else is not a fault.
	for _, s := range []string{
		"", "disk:", "disk: ", "disk: EIO", "disk: EIOX write", "disk: EACCES open /x",
		"disk: fsync", "disk: fsync ino=7", "disk: fsync ino=7 OK", "disk: fsync ino= LOST",
		"disk: fsync 7 EIO", "disk: fsync ino=7 LOSTX", "disk: fsync ino=7 LOST x",
		"disk: fsync ino=7 EIO", "disk: fsync ino=7 EIO (pending", "disk: fsync ino=7 EIO (other errseq)",
		"disk crash", "exit 1", "| disk: EIO write /x", "xdisk: EIO write", "net: EIO",
	} {
		if IsFaultTrace(s) {
			t.Errorf("%q: a fault", s)
		}
	}
}

// IsErrorTrace is IsFaultTrace minus the LOST fsync, which reported success.
func TestIsErrorTrace(t *testing.T) {
	for _, f := range FaultTraceFormats {
		var s string
		if strings.Contains(f, "%s") {
			s = fmt.Sprintf(f, "rename /a /b")
		} else {
			s = fmt.Sprintf(f, 7)
		}
		if want := f != TraceFsyncLost; IsErrorTrace(s) != want {
			t.Errorf("%q (format %q): IsErrorTrace %v, want %v", s, f, !want, want)
		}
	}
	for _, s := range []string{
		"", "disk: ", "disk: hello", "disk: EIO", "disk: fsync ino=7 LOST", "disk: fsync ino=7 OK",
		"disk: fsync ino=7 EIO", "| disk: EIO write /x", "exit 1",
	} {
		if IsErrorTrace(s) {
			t.Errorf("%q: an error", s)
		}
	}
}
