package disk

import (
	"fmt"
	"testing"
)

// TestTruncateSizeLog pins the ext4 image's size log of a truncate: the log
// records fs.syncs+1 and the size the truncate gives whenever the size
// changes or the truncate is to 0, so a truncate to 0 of an already empty
// file still logs (truncate's `size == 0` guard clause). A same-size
// truncate of a non-empty file logs nothing and leaves the log as it was,
// also when an earlier truncate had already logged. A logging row after an
// earlier logged truncate raises fs.syncs first (other), so the mark it
// writes differs from the mark it keeps; a row that cannot tell the two
// apart is refused as vacuous (truncRowVacuous). It also pins truncSeq: a
// truncate to 0 bumps it and any other truncate leaves it alone.
func TestTruncateSizeLog(t *testing.T) {
	cases := []struct {
		name   string // row label
		size   int64  // bytes in the file before the call
		pre    int64  // a truncate made after the write and before the fsyncs; -1 = none
		fsyncs int    // fsyncs of the file before the call
		other  int    // fsyncs of a second file "g" before the call (raise fs.syncs, f's marks untouched)
		trunc  int64  // size the call truncates to
		log    bool   // the call logs (else logMark and logTo keep their values)
		seq    uint64 // the rise of in.truncSeq across the call
	}{
		{"R1 empty-to-0", 0, -1, 0, 0, 0, true, 1},
		{"R2 empty-to-0-synced", 0, -1, 1, 0, 0, true, 1},
		{"R3 same-size", 512, -1, 0, 0, 512, false, 0},
		{"R4 shrink-to-0", 512, -1, 0, 0, 0, true, 1},
		{"R5 grow-empty", 0, -1, 0, 0, 4096, true, 0},
		{"R6 same-size-after-logged", 512, 256, 0, 1, 256, false, 0},
		{"R7 shrink-nonzero", 512, -1, 0, 0, 256, true, 0},
		{"R8 zero-after-logged-zero", 512, 0, 0, 1, 0, true, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fs := newFS(Mode{}, 1)
			in := mustOpen(t, fs, "f", OpenFlags{Create: true, Write: true})
			if tc.size > 0 {
				if _, e := fs.WriteAt(in, make([]byte, tc.size), 0); e != OK {
					t.Fatalf("%s: write: %v", tc.name, e)
				}
			}
			if tc.pre >= 0 {
				fs.truncate(in, tc.pre)
			}
			for i := 0; i < tc.fsyncs; i++ {
				fs.Fsync(in)
			}
			if tc.other > 0 {
				g := mustOpen(t, fs, "g", OpenFlags{Create: true, Write: true})
				if _, e := fs.WriteAt(g, []byte{0}, 0); e != OK {
					t.Fatalf("%s: write g: %v", tc.name, e)
				}
				for i := 0; i < tc.other; i++ {
					fs.Fsync(g)
				}
			}
			wantMark, wantTo := in.logMark, in.logTo
			if tc.log {
				wantMark, wantTo = fs.syncs+1, tc.trunc
			}
			if msg := truncRowVacuous(tc.pre, tc.log, wantMark, in.logMark, fs.syncs+1, in.logTo, wantTo); msg != "" {
				t.Fatalf("%s", msg)
			}
			seq := in.truncSeq
			fs.truncate(in, tc.trunc)
			if in.logMark != wantMark || in.logTo != wantTo {
				t.Fatalf("%s: logMark %d logTo %d, want %d %d", tc.name, in.logMark, in.logTo, wantMark, wantTo)
			}
			if got := in.truncSeq - seq; got != tc.seq {
				t.Fatalf("%s: truncSeq rose %d, want %d", tc.name, got, tc.seq)
			}
		})
	}
}

// truncRowVacuous reports why a row of TestTruncateSizeLog proves nothing, or
// "" when the row is a real test. A logging row is vacuous when its log
// already holds the mark and size the truncate would write: the row passes
// whether or not the call logs, whatever the earlier truncate. A non-logging
// row after an earlier truncate is vacuous when the kept mark is 0 or the
// mark a spurious log would write (nextMark), so it cannot tell "unchanged"
// from "logged"; with no earlier truncate a kept mark of 0 is the fresh
// state and is not vacuous.
func truncRowVacuous(pre int64, log bool, keptMark, logMark, nextMark uint64, logTo, wantTo int64) string {
	if log && logMark == nextMark && logTo == wantTo {
		return fmt.Sprintf("row is vacuous: logMark %d == wantMark %d, logTo %d == wantTo %d", logMark, nextMark, logTo, wantTo)
	}
	if pre >= 0 && !log && (keptMark == 0 || keptMark == nextMark) {
		return fmt.Sprintf("row is vacuous: kept mark %d, fs.syncs+1 %d", keptMark, nextMark)
	}
	return ""
}

// TestTruncRowVacuous pins each form of the vacuity judgment. A logging row is
// vacuous exactly when its log already holds the mark and size the truncate
// would write, with or without an earlier truncate (V1, V3), and a
// non-logging row is vacuous exactly when an earlier truncate left a kept mark
// of 0 or of the mark a spurious log would write (V5, V6). V8 is the edge:
// with no earlier truncate a kept mark of 0 is the fresh state, not a vacuous
// row.
func TestTruncRowVacuous(t *testing.T) {
	const (
		logging = "row is vacuous: logMark %d == wantMark %d, logTo %d == wantTo %d"
		kept    = "row is vacuous: kept mark %d, fs.syncs+1 %d"
	)
	cases := []struct {
		name                        string // row label
		pre                         int64  // a truncate made before the call; -1 = none
		log                         bool   // the row's call logs
		keptMark, logMark, nextMark uint64 // the kept mark, the preset log's mark, and fs.syncs+1
		logTo, wantTo               int64  // the preset log's size and the size the call would write
		want                        string // the helper's message, "" when the row is not vacuous
	}{
		{"V1 logging pre -1 preset equal", -1, true, 0, 1, 1, 0, 0, fmt.Sprintf(logging, 1, 1, 0, 0)},
		{"V2 logging pre -1 fresh log", -1, true, 0, 0, 1, 0, 0, ""},
		{"V3 logging pre 256 preset equal", 256, true, 0, 1, 1, 0, 0, fmt.Sprintf(logging, 1, 1, 0, 0)},
		{"V4 logging preset mark equal size differs", 256, true, 0, 1, 1, 0, 4096, ""},
		{"V5 non-logging pre 256 kept 0", 256, false, 0, 0, 1, 0, 0, fmt.Sprintf(kept, 0, 1)},
		{"V6 non-logging pre 256 kept nextMark", 256, false, 4, 0, 4, 0, 0, fmt.Sprintf(kept, 4, 4)},
		{"V7 non-logging pre 256 kept 2 nextMark 4", 256, false, 2, 0, 4, 0, 0, ""},
		{"V8 non-logging pre -1 kept 0", -1, false, 0, 0, 1, 0, 0, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := truncRowVacuous(tc.pre, tc.log, tc.keptMark, tc.logMark, tc.nextMark, tc.logTo, tc.wantTo); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}
