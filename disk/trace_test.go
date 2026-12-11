package disk

import (
	"fmt"
	"strings"
	"testing"

	"go.escoza.com/mangosim/trace"
)

func sampleFaultLine(f string) string {
	switch {
	case strings.Contains(f, "%d") && strings.Contains(f, "%s"):
		return fmt.Sprintf(f, 7, "data/MANIFEST")
	case strings.Contains(f, "%s"):
		return fmt.Sprintf(f, "rename /a /b")
	default:
		return fmt.Sprintf(f, 7)
	}
}

func TestIsFaultTrace(t *testing.T) {
	for _, f := range FaultTraceFormats {
		s := sampleFaultLine(f)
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
		s := sampleFaultLine(f)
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

func TestDiskFaultTracePathMatrix(t *testing.T) {
	paths := []string{
		"data/MANIFEST",
		"a/b/c.mem",
		"tmp/log 1.db",
		`a"b`,
		"a\nb",
		"tmp/fake LOST",
		"",
	}
	for _, p := range paths {
		tok := trace.FormatPath(p)
		// LOST with path: fault=true, error=false.
		lost := "disk: fsync ino=7 LOST path=" + tok
		if !IsFaultTrace(lost) {
			t.Errorf("IsFaultTrace(%q) = false, want true", lost)
		}
		if IsErrorTrace(lost) {
			t.Errorf("IsErrorTrace(%q) = true, want false", lost)
		}
		// Pending errseq EIO with path: fault=true, error=true.
		pend := "disk: fsync ino=7 EIO (pending errseq) path=" + tok
		if !IsFaultTrace(pend) {
			t.Errorf("IsFaultTrace(%q) = false, want true", pend)
		}
		if !IsErrorTrace(pend) {
			t.Errorf("IsErrorTrace(%q) = false, want true", pend)
		}
		// EIO/ENOSPC/EROFS with path: fault=true, error=true.
		for _, kind := range []string{"EIO", "ENOSPC", "EROFS"} {
			line := fmt.Sprintf("disk: %s fsync ino=7 path=%s", kind, tok)
			if !IsFaultTrace(line) {
				t.Errorf("IsFaultTrace(%q) = false, want true", line)
			}
			if !IsErrorTrace(line) {
				t.Errorf("IsErrorTrace(%q) = false, want true", line)
			}
		}
	}
	// Malformed tails must be rejected (fail closed).
	bad := []string{
		"disk: fsync ino=7 LOST x",
		"disk: fsync ino=7 LOST path=",
		"disk: fsync ino=7 LOST path=a extra",
		`disk: fsync ino=7 LOST path="data/MANIFEST"`,
		`disk: fsync ino=7 LOST path=a"b`,
		"disk: fsync ino=7 LOST  path=a",
		"disk: fsync ino=7 LOST path=a\t",
		"disk: fsync ino=7 EIO (pending errseq) path=",
		"disk: fsync ino=7 EIO (pending errseq) path=a extra",
		`disk: fsync ino=7 EIO (pending errseq) path="plain"`,
	}
	for _, s := range bad {
		if IsFaultTrace(s) {
			t.Errorf("IsFaultTrace(%q) = true, want false", s)
		}
		if IsErrorTrace(s) {
			t.Errorf("IsErrorTrace(%q) = true, want false", s)
		}
	}
}
