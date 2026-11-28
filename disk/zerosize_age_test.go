package disk

import (
	"testing"
	"time"
)

// dirtyAt is the first dirtying, not the last write: a file written at +0 s
// and again at +3 s is 5.5 s old at a foreign fsync at +5.5 s (Linux keeps
// the inode's dirtied_when across later writes), so the commit gives zeros.
// Under a last-write age it would be 2.5 s old and durable empty. Both a
// rewrite and an append are tried.
func TestZeroSizeKeepsFirstDirtied(t *testing.T) {
	pinDelays(t)
	const t0 = int64(10 * time.Second)
	for _, how := range []string{"rewrite", "append"} {
		t.Run(how, func(t *testing.T) {
			fs, now := wbDisk(t, Mode{FS: FSExt4})
			*now = t0
			meta := put(t, fs, "meta", "mmmm")
			dat := put(t, fs, "dat", "data")
			*now = t0 + int64(3*time.Second)
			off, want := int64(0), 4
			if how == "append" {
				off, want = 4, 8
			}
			if _, e := fs.WriteAt(meta, []byte("MMMM"), off); e != OK {
				t.Fatal(e)
			}
			*now = t0 + int64(5500*time.Millisecond)
			if _, e := fs.Sync(dat); e != OK {
				t.Fatal(e)
			}
			*now = t0 + int64(5550*time.Millisecond)
			fs.Crash()
			got, ok := read(fs, "meta")
			if !ok || got != string(make([]byte, want)) {
				t.Errorf("meta %q present %v, want %d zeros (5.5 s old at the commit, first written at +0 s)", got, ok, want)
			}
		})
	}
}

// A file whose writeback timer drew the early delay (wbAt = dirtyAt+5 s,
// not +30 s) is still only as old as its first dirtying: a foreign fsync at
// +2 s commits it empty. Unpinned, so the profile's draw picks the delay;
// the test looks for a seed whose draw for meta is early and checks the
// timer to prove it. An age taken from the timer (wbAt - data) would make
// this file 27 s old and give zeros.
func TestZeroSizeEarlyDrawFileAgeIsDirtyAt(t *testing.T) {
	const t0 = int64(10 * time.Second)
	early := earlyLand(fsProfiles[FSExt4])
	if early == 0 || early == fsProfiles[FSExt4].data {
		t.Fatalf("ext4 early %v, data %v: the case needs an early delay unlike the data delay", early, fsProfiles[FSExt4].data)
	}
	for seed := uint64(1); seed <= 64; seed++ {
		var now int64
		fs := newFS(Mode{FS: FSExt4}, seed)
		fs.Clock = func() int64 { return now }
		now = t0
		meta := put(t, fs, "meta", "mmmm")
		if meta.wbAt-meta.dirtyAt != int64(early) {
			continue
		}
		dat := put(t, fs, "dat", "data")
		now = t0 + int64(2*time.Second)
		if _, e := fs.Sync(dat); e != OK {
			t.Fatal(e)
		}
		now = t0 + int64(4500*time.Millisecond)
		fs.Crash()
		if got, ok := read(fs, "meta"); !ok || got != "" {
			t.Errorf("seed %d: meta %q present %v, want present and empty (2 s old, its timer drew the early delay)", seed, got, ok)
		}
		return
	}
	t.Fatal("no seed in 1..64 drew the early delay for meta")
}
