package disk

import (
	"math/rand/v2"
	"testing"
)

// Allocate is posix_fallocate: it grows a short file with zeros, allocates
// holes so a later write into them works on a full disk, and fails on a
// full disk only when the range touches a block with no allocated byte
// (needsSpace). Read-only and shut down states fail it without a draw, and
// a failed call changes nothing.
func TestAllocate(t *testing.T) {
	fs, draws, hooks := stateFS(Mode{})
	f := durable(t, fs, "a", "0123456789")
	if e := fs.Allocate(f, 4, 4); e != OK || fs.Size(f) != 10 {
		t.Fatalf("inside the file: errno %d size %d", e, fs.Size(f))
	}
	if e := fs.Allocate(f, 8, 12); e != OK || fs.Size(f) != 20 {
		t.Fatalf("growing: errno %d size %d", e, fs.Size(f))
	}
	p := make([]byte, 20)
	if n, e := fs.ReadAt(f, p, 0); e != OK || n != 20 || string(p[:10]) != "0123456789" || string(p[10:]) != string(make([]byte, 10)) {
		t.Fatalf("read %d %d %q", n, e, p)
	}
	for _, tc := range []struct {
		off, n int64
		want   Errno
	}{{-1, 1, EINVAL}, {0, 0, EINVAL}, {0, -1, EINVAL}, {1, 1<<63 - 1, EFBIG}} {
		if e := fs.Allocate(f, tc.off, tc.n); e != tc.want {
			t.Errorf("Allocate(%d, %d): errno %d, want %d", tc.off, tc.n, e, tc.want)
		}
	}
	if e := fs.Allocate(fs.Root(), 0, 1); e != EISDIR {
		t.Errorf("directory: errno %d", e)
	}

	// a truncate leaves a hole; an allocate of its whole blocks lets a write
	// into them through on a full disk, and not into the rest (a range inside
	// the file's last partly-filled block allocates no block either)
	if e := fs.Truncate(f, 3*4096+512); e != OK { // hole [20,12800)
		t.Fatal(e)
	}
	if e := fs.Allocate(f, 2*4096, 4096); e != OK {
		t.Fatal(e)
	}
	fs.SetFull(true)
	noDraw(t, "allocate a hole on a full disk", draws, hooks, ENOSPC, func() Errno { return fs.Allocate(f, 3*4096, 1) })
	noDraw(t, "grow on a full disk", draws, hooks, ENOSPC, func() Errno { return fs.Allocate(f, 3*4096+4094, 2) })
	if fs.Size(f) != 3*4096+512 {
		t.Fatalf("a failed allocate changed the size to %d", fs.Size(f))
	}
	if e := fs.Allocate(f, 20, 100); e != OK {
		t.Errorf("range inside the last partly-filled block on a full disk: errno %d", e)
	}
	if e := fs.Allocate(f, 0, 30); e != OK {
		t.Errorf("allocated range on a full disk: errno %d", e)
	}
	if _, e := fs.WriteAt(f, []byte("xy"), 2*4096+25); e != OK {
		t.Errorf("write into the allocated range on a full disk: errno %d", e)
	}
	if _, e := fs.WriteAt(f, []byte("xy"), 3*4096); e != ENOSPC {
		t.Errorf("write into the rest of the hole on a full disk: errno %d", e)
	}
	fs.SetFull(false)

	fs.SetReadonly(true)
	noDraw(t, "read-only", draws, hooks, EROFS, func() Errno { return fs.Allocate(f, 0, 1) })
	fs.SetReadonly(false)
	fs.SetShutdown(true)
	noDraw(t, "shut down", draws, hooks, EIO, func() Errno { return fs.Allocate(f, 0, 100) })
	fs.SetShutdown(false)
	if fs.Size(f) != 3*4096+512 {
		t.Fatalf("size %d", fs.Size(f))
	}
}

// An injected error fails the call and changes nothing; the draw allows
// ENOSPC only when the range needs space.
func TestAllocateInjected(t *testing.T) {
	fs := New(Mode{}, rand.New(rand.NewPCG(1, 2)))
	f := mustOpen(t, fs, "a", create)
	fs.SetMode(Mode{ENOSPCProb: 1})
	if e := fs.Allocate(f, 0, 10); e != ENOSPC || fs.Size(f) != 0 {
		t.Fatalf("growing: errno %d size %d", e, fs.Size(f))
	}
	fs.SetMode(Mode{})
	if e := fs.Allocate(f, 0, 10); e != OK {
		t.Fatal(e)
	}
	fs.SetMode(Mode{ENOSPCProb: 1})
	if e := fs.Allocate(f, 0, 10); e != OK {
		t.Fatalf("allocated range: errno %d", e)
	}
}
