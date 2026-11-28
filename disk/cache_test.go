package disk

import (
	"bytes"
	"math/rand/v2"
	"testing"
)

// An injected read EIO models a failed device read, so it applies only to
// sectors that are not in the page cache: data written, truncated or read
// since the last power loss is served from memory and never fails. A
// partly cached range still reaches the device. The fault draw is made
// either way, so the random stream does not depend on the cache.
func TestReadEIOOnlyFromDevice(t *testing.T) {
	fs := newFS(Mode{}, 1)
	f := mustOpen(t, fs, "f", create)
	fs.WriteAt(f, make([]byte, 1024), 0) // two sectors
	fs.Fsync(f)
	fs.Fsync(fs.Root())
	fs.mode.EIOProb = 1
	buf := make([]byte, 1024)
	if _, e := fs.ReadAt(f, buf, 0); e != OK {
		t.Fatalf("read of just-written data failed: %v", e)
	}
	fs.Crash() // the page cache is gone
	if _, e := fs.ReadAt(f, buf[:512], 0); e != EIO {
		t.Fatalf("read after power loss: want EIO, got %v", e)
	}
	fs.mode.EIOProb = 0
	if _, e := fs.ReadAt(f, buf[:512], 0); e != OK { // brings sector 0 into the cache
		t.Fatal(e)
	}
	fs.mode.EIOProb = 1
	if _, e := fs.ReadAt(f, buf[:512], 0); e != OK {
		t.Fatalf("re-read of a cached sector failed: %v", e)
	}
	if _, e := fs.ReadAt(f, buf, 0); e != EIO {
		t.Fatalf("read of a partly cached range: want EIO, got %v", e)
	}
	if _, e := fs.ReadAt(f, buf[:10], 4096); e != OK {
		t.Fatalf("read past EOF touches no device sector: %v", e)
	}
	// A clone keeps the cache.
	c, _ := fs.Clone(rand.New(rand.NewPCG(1, 1)))
	cf, _ := c.Lookup(c.Root(), "f")
	if _, e := c.ReadAt(cf, buf[:512], 0); e != OK {
		t.Fatalf("clone lost the page cache: %v", e)
	}
	// Same seed, same draws: the cache changes outcomes, not the stream.
	draws := func(write bool) uint64 {
		g := newFS(Mode{EIOProb: 0.5}, 7)
		h := mustOpenOK(g)
		if write {
			g.mode.EIOProb = 0
			g.WriteAt(h, make([]byte, 512), 0)
			g.mode.EIOProb = 0.5
		}
		for i := 0; i < 20; i++ {
			g.ReadAt(h, buf[:512], 0)
		}
		return g.rng.Uint64()
	}
	if draws(false) != draws(true) {
		t.Fatal("the page cache changed the random stream")
	}
}

// A zero-length read reads no sector, so it must not put one in the page
// cache. Linux read(2) returns before any page-cache lookup when the count
// is 0 (generic_file_read_iter: "if (!count) return 0"), so a later read of
// a bad sector still goes to the device and fails. Here the empty range
// marks sector 0 cached, so the later read is served from the cache without
// EIO: the medium cannot be read (states.go, bad).
func TestZeroLengthReadCachesNoSector(t *testing.T) {
	fs := newFS(Mode{}, 1)
	f := mustOpen(t, fs, "a", create)
	fs.WriteAt(f, bytes.Repeat([]byte("x"), 512), 0)
	fs.Fsync(f)
	fs.Fsync(fs.Root())
	fs.Crash() // page cache empty
	f, _ = fs.Lookup(fs.Root(), "a")
	fs.AddBadRange(f, 0, 512)

	// Control: a real read of the bad sector fails.
	if _, e := fs.ReadAt(f, make([]byte, 16), 0); e != EIO {
		t.Fatalf("control: read of a bad, uncached sector = %v, want EIO", e)
	}
	// A zero-length read at offset 10 reads nothing...
	if n, e := fs.ReadAt(f, nil, 10); n != 0 || e != OK {
		t.Fatalf("zero-length read = %d, %v", n, e)
	}
	// ...so the bad sector is still unreadable.
	if n, e := fs.ReadAt(f, make([]byte, 16), 0); e != EIO {
		t.Fatalf("read of the bad sector after a zero-length read = (%d, %v), want EIO: the empty read marked sector 0 cached", n, e)
	}
}

// A read at end of file returns 0 with no device I/O, so it can never take
// an injected EIO: Linux filemap_read breaks out at ki_pos >= i_size before
// filemap_get_pages issues any read. cached treats an empty range as
// cached, but an empty range starting inside a sector (an EOF that is not
// sector aligned) checks that sector, so after a power loss a read at EOF
// looks device-bound and fails.
func TestReadAtEOFTakesNoEIO(t *testing.T) {
	fs := newFS(Mode{}, 1)
	f := mustOpen(t, fs, "a", create)
	fs.WriteAt(f, []byte("hello, 100 bytes? no, 30 bytes"), 0)
	fs.Fsync(f)
	fs.Fsync(fs.Root())
	fs.Crash()
	f, _ = fs.Lookup(fs.Root(), "a")
	size := fs.Size(f)
	if !fs.cached(f, size, size) {
		t.Errorf("cached(%d, %d) = false, want true (an empty range is cached)", size, size)
	}
	fs.SetMode(Mode{EIOProb: 1})
	if n, e := fs.ReadAt(f, make([]byte, 4096), size); n != 0 || e != OK {
		t.Fatalf("read at EOF (off=%d) = (%d, %v), want (0, OK): no sector is read", size, n, e)
	}
}
