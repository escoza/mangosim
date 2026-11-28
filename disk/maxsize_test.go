package disk

import (
	"bytes"
	"math"
	"math/rand/v2"
	"testing"
)

// A non-empty write, a truncate or an allocate past MaxFileSize fails with
// EFBIG before any draw and leaves the file as it was, instead of
// allocating the size in host memory (bughunt 7: Truncate(1<<40) allocated
// 1 TiB).
func TestMaxFileSize(t *testing.T) {
	fs, draws, hooks := stateFS(Mode{})
	f := durable(t, fs, "a", "0123456789")
	for _, c := range []struct {
		name string
		op   func() Errno
	}{
		{"truncate 1 TiB", func() Errno { return fs.Truncate(f, 1<<40) }},
		{"truncate max+1", func() Errno { return fs.Truncate(f, MaxFileSize+1) }},
		{"write ending at max+1", func() Errno { _, e := fs.WriteAt(f, []byte("xy"), MaxFileSize-1); return e }},
		{"write at 1 TiB", func() Errno { _, e := fs.WriteAt(f, []byte("x"), 1<<40); return e }},
		{"write at max int64", func() Errno { _, e := fs.WriteAt(f, []byte("x"), math.MaxInt64); return e }},
		{"allocate to max+1", func() Errno { return fs.Allocate(f, 0, MaxFileSize+1) }},
		{"allocate at 1 TiB", func() Errno { return fs.Allocate(f, 1<<40, 1) }},
	} {
		noDraw(t, c.name, draws, hooks, EFBIG, c.op)
		if got := fs.Size(f); got != 10 {
			t.Fatalf("%s: size %d after EFBIG, want 10", c.name, got)
		}
	}
	// below the cap nothing changes
	if e := fs.Truncate(f, 4096); e != OK || fs.Size(f) != 4096 {
		t.Fatalf("truncate 4096: errno %d size %d", e, fs.Size(f))
	}
	if n, e := fs.WriteAt(f, []byte("x"), 8191); n != 1 || e != OK || fs.Size(f) != 8192 {
		t.Fatalf("write at 8191: n %d errno %d size %d", n, e, fs.Size(f))
	}
	if e := fs.Allocate(f, 8192, 8192); e != OK || fs.Size(f) != 16384 {
		t.Fatalf("allocate: errno %d size %d", e, fs.Size(f))
	}
}

// badger v4.5.0 truncates each vlog file to 2*ValueLogFileSize, with the
// default ValueLogFileSize of 1<<30-1 (value.go:519, options.go:178); the
// cap must not turn that into a false EFBIG. The truncate itself is not run:
// it allocates the size densely in host memory (see MaxFileSize).
func TestMaxFileSizeAboveBadgerVlog(t *testing.T) {
	const badgerVlog = 2 * (1<<30 - 1)
	if MaxFileSize < badgerVlog {
		t.Fatalf("MaxFileSize %d is below badger's default vlog truncate %d", MaxFileSize, int64(badgerVlog))
	}
}

// An empty write never fails with EFBIG and changes nothing at any offset,
// as on Linux (generic_write_checks returns 0 for a count of 0): past EOF it
// does not extend the file, and it dirties no sector, so a torn crash draws
// no coin for it.
func TestEmptyWrite(t *testing.T) {
	for _, off := range []int64{0, 5, 10, 11, 1000, 1 << 20, MaxFileSize, MaxFileSize + 1, math.MaxInt64} {
		fs := New(Mode{Torn: true}, rand.New(rand.NewPCG(1, 2)))
		f := durable(t, fs, "a", "0123456789")
		if n, e := fs.WriteAt(f, nil, off); n != 0 || e != OK {
			t.Fatalf("off %d: n %d errno %d, want 0, OK", off, n, e)
		}
		if got := fs.Size(f); got != 10 {
			t.Fatalf("off %d: size %d after an empty write, want 10", off, got)
		}
		if len(f.dirty) != 0 || len(f.holes) != 0 {
			t.Fatalf("off %d: an empty write left dirty %v holes %v", off, f.dirty, f.holes)
		}
		fs.Crash()
		if got := fs.Dump()["a"]; got != "0123456789" {
			t.Fatalf("off %d: after crash %q", off, got)
		}
	}
}

// A hole made by a write past EOF, a growing truncate or an allocate reads
// as zeros.
func TestHoleReadsZeros(t *testing.T) {
	fs := New(Mode{}, rand.New(rand.NewPCG(1, 2)))
	f := durable(t, fs, "a", "0123456789")
	if _, e := fs.WriteAt(f, []byte("end"), 10000); e != OK {
		t.Fatal(e)
	}
	if e := fs.Truncate(f, 20000); e != OK {
		t.Fatal(e)
	}
	if e := fs.Allocate(f, 20000, 5000); e != OK {
		t.Fatal(e)
	}
	if fs.Size(f) != 25000 {
		t.Fatalf("size %d, want 25000", fs.Size(f))
	}
	for _, r := range [][2]int64{{10, 10000}, {10003, 20000}, {20000, 25000}} {
		p := bytes.Repeat([]byte{0xff}, int(r[1]-r[0]))
		if n, e := fs.ReadAt(f, p, r[0]); n != len(p) || e != OK {
			t.Fatalf("read [%d,%d): n %d errno %d", r[0], r[1], n, e)
		}
		if !bytes.Equal(p, make([]byte, len(p))) {
			t.Fatalf("hole [%d,%d) does not read as zeros", r[0], r[1])
		}
	}
}

// A crash across a hole: unsynced, a write past EOF is lost whole without
// tearing, or under Torn the file is the durable data, possibly grown to
// the new size, with every byte either durable, written or zero (never
// garbage); synced, the size and the hole survive as zeros.
func TestCrashAcrossHole(t *testing.T) {
	const off = 5000
	want := func(i int) byte { // the written content at i, or 0 in the hole
		switch {
		case i < 10:
			return "0123456789"[i]
		case i >= off && i < off+3:
			return "end"[i-off]
		}
		return 0
	}
	for seed := uint64(1); seed <= 50; seed++ {
		for _, torn := range []bool{false, true} {
			fs := New(Mode{Torn: torn}, rand.New(rand.NewPCG(seed, 7)))
			f := durable(t, fs, "a", "0123456789")
			if _, e := fs.WriteAt(f, []byte("end"), off); e != OK {
				t.Fatal(e)
			}
			fs.Crash()
			got := fs.Dump()["a"]
			if !torn && got != "0123456789" {
				t.Fatalf("seed %d: unsynced write past a hole survived a crash: len %d", seed, len(got))
			}
			if torn {
				if len(got) != 10 && len(got) != off+3 {
					t.Fatalf("seed %d torn: size %d, want 10 or %d", seed, len(got), off+3)
				}
				for i := 0; i < len(got); i++ {
					if b := got[i]; b != want(i) && b != 0 {
						t.Fatalf("seed %d torn: byte %d is %#x", seed, i, b)
					}
				}
				if len(got) >= 10 && got[:10] != "0123456789" {
					t.Fatalf("seed %d torn: durable prefix changed: %q", seed, got[:10])
				}
			}

			// synced: the hole survives as zeros
			fs = New(Mode{Torn: torn}, rand.New(rand.NewPCG(seed, 7)))
			f = durable(t, fs, "a", "0123456789")
			if _, e := fs.WriteAt(f, []byte("end"), off); e != OK {
				t.Fatal(e)
			}
			if _, e := fs.Sync(f); e != OK {
				t.Fatal(e)
			}
			fs.Crash()
			got = fs.Dump()["a"]
			if len(got) != off+3 {
				t.Fatalf("seed %d torn %v: synced size %d, want %d", seed, torn, len(got), off+3)
			}
			for i := 0; i < len(got); i++ {
				if got[i] != want(i) {
					t.Fatalf("seed %d torn %v: synced byte %d is %#x, want %#x", seed, torn, i, got[i], want(i))
				}
			}
		}
	}
}
