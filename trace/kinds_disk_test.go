package trace_test

import (
	"testing"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/trace"
)

// TestDiskRowsPinDisk: the five disk rows of trace.Kinds hold disk's own
// constants' formats. disk keeps its names for its readers (disk imports
// the leaf trace), and its TestDiskTraceFormats reads its const block's
// literals, so aliasing its constants to the table's there is refused (the
// plan's fallback, the plan document); this pin fails
// when either side's format is edited alone. It is an external test file
// because disk imports trace, so trace's internal test files cannot import
// it back.
func TestDiskRowsPinDisk(t *testing.T) {
	for _, w := range []struct{ row, disk string }{
		{"DiskEIO", disk.TraceEIO},
		{"DiskENOSPC", disk.TraceENOSPC},
		{"DiskEROFS", disk.TraceEROFS},
		{"DiskFsyncLost", disk.TraceFsyncLost},
		{"DiskFsyncPendingEIO", disk.TraceFsyncPendingEIO},
	} {
		found := false
		for _, k := range trace.Kinds {
			if k.Name != w.row {
				continue
			}
			found = true
			if k.Format != w.disk {
				t.Errorf("trace.Kinds row %s: format %q, want disk's %q", w.row, k.Format, w.disk)
			}
		}
		if !found {
			t.Errorf("trace.Kinds: no row named %s to pin to disk", w.row)
		}
	}
}
