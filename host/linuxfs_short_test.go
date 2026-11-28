package host

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"testing"

	"go.escoza.com/mangosim/disk"
)

// A write that lands bytes and then fails moves the fd's position only
// under advance, on fileWrite's error path as on its success path: since D3
// a pwrite through an O_APPEND fd lands at the end of the file and leaves
// the position alone, a failed one too. The file is "abc"; of two iovecs
// the second's write is picked to fail with EIO after the first landed (as
// in TestOSyncShortWriteEIOAlsoSyncs).
//
// The pwrite on an append fd runs at the file's size (3) minus 1, plus 0, 1
// and 10 (offsets 2, 3, 4, 13) and at 0: it lands at the end whatever the
// offset, so the file ends at 3 + 4096 with no hole, where an offset past
// the end of a plain file would leave one.
func TestFileWriteAppendShortLeavesPos(t *testing.T) {
	type row struct {
		name            string
		append, advance bool
		off             int64 // a pwrite's offset, 0 when unused
	}
	rows := []row{{"write plain", false, true, 0}, {"pwrite plain", false, false, 0}, {"write append", true, true, 0}}
	for _, off := range []int64{0, 2, 3, 4, 13} {
		rows = append(rows, row{fmt.Sprintf("pwrite append off=%d", off), true, false, off})
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			fs := disk.New(disk.Mode{}, rand.New(rand.NewPCG(1, 2)))
			in, e := fs.Open(fs.Root(), "f", disk.OpenFlags{Create: true, Write: true})
			if e != disk.OK {
				t.Fatal(e)
			}
			if _, e := fs.WriteAt(in, []byte("abc"), 0); e != disk.OK {
				t.Fatal(e)
			}
			fs.SetPicks(map[int]disk.Errno{fs.Ops() + 1: disk.EIO}) // the second iovec's write
			s := &Sim{}
			n := &node{sim: s, id: 0, name: "n0.0", fs: fs}
			f := &fileFD{in: in, append: tc.append, pos: 3}
			off := tc.off // a pwrite's offset; a write's is the fd's position (fdWrite)
			if tc.advance {
				off = f.pos
			}
			total, we := s.fileWrite(n, f, [][]byte{bytes.Repeat([]byte("N"), 4096), bytes.Repeat([]byte("X"), 16)}, off, tc.advance)
			if total != 4096 || disk.Errno(we) != disk.EIO {
				t.Fatalf("fileWrite = (%d, %d), want (4096, EIO)", total, we)
			}
			wantPos := int64(3)
			if tc.advance {
				wantPos = 3 + 4096 // ksys_write advances by what landed
			}
			if f.pos != wantPos {
				t.Fatalf("f.pos = %d, want %d", f.pos, wantPos)
			}
			if tc.append {
				if got := fs.Size(in); got != 3+4096 {
					t.Fatalf("size = %d, want %d: an append write lands at the end, no hole", got, 3+4096)
				}
			}
		})
	}
}
