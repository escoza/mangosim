package disk

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math/rand/v2"
	"testing"
)

// overFS is a torn disk under m whose rng's source the test keeps (so it
// can read the stream's state after a crash) and whose clock it sets.
func overFS(m Mode, seed uint64) (*FS, *rand.PCG, *int64) {
	src := rand.NewPCG(seed, 9)
	now := new(int64)
	fs := New(m, rand.New(src))
	fs.Clock = func() int64 { return *now }
	return fs, src, now
}

// crashInFlight crashes fs just before f's periodic writeback lands, so
// under ext4 and xfs f is in flight (inFlight rule 1) and its dirty data
// tears; under posix every file is in flight anyway.
func crashInFlight(fs *FS, f *Inode, now *int64) CrashReport {
	if f.wbAt > 0 {
		*now = f.wbAt - 1
	}
	return fs.Crash()
}

// overHistories are the write histories the grain tables pin: each makes
// file "a" durable, dirties it, and returns it for the crash.
var overHistories = []struct {
	name string
	run  func(t *testing.T, fs *FS) *Inode
}{
	// page: two dirty sectors of one page below the durable size
	// (TestOverwritePageWhole's history).
	{"page", func(t *testing.T, fs *FS) *Inode {
		f := durableFile(t, fs, "a", bytes.Repeat([]byte{'o'}, 4096))
		fs.WriteAt(f, bytes.Repeat([]byte{'n'}, 1024), 0)
		return f
	}},
	// straddle: an overwrite across a page boundary, then an append
	// (tearOrdered's over loop and the append prefix in one crash).
	{"straddle", func(t *testing.T, fs *FS) *Inode {
		f := durableFile(t, fs, "a", bytes.Repeat([]byte{'o'}, 8192))
		fs.WriteAt(f, bytes.Repeat([]byte{'n'}, 3000), 3000)
		fs.WriteAt(f, pattern(2000, 1), 8192)
		return f
	}},
	// gaps: sectors 0 and 2 of page 0 and sector 9 of page 1 rewritten,
	// sector 1 clean.
	{"gaps", func(t *testing.T, fs *FS) *Inode {
		f := durableFile(t, fs, "a", bytes.Repeat([]byte{'o'}, 8192))
		fs.WriteAt(f, bytes.Repeat([]byte{'n'}, 512), 0)
		fs.WriteAt(f, bytes.Repeat([]byte{'m'}, 512), 1024)
		fs.WriteAt(f, bytes.Repeat([]byte{'k'}, 512), 9*512)
		return f
	}},
}

// overDigest is the sha256, over seeds 1..200, of each seed's durable bytes
// of "a", its crash report's sector counts (and, with line, the whole crash
// line) and the rng's state after a torn crash of history h under m.
func overDigest(t *testing.T, m Mode, h int, line bool) string {
	t.Helper()
	sum := sha256.New()
	for seed := uint64(1); seed <= 200; seed++ {
		fs, src, now := overFS(m, seed)
		rep := crashInFlight(fs, overHistories[h].run(t, fs), now)
		st, err := src.MarshalBinary()
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(sum, "%d %d/%d %x %q\n", seed, rep.KeptSectors, rep.DirtySectors, st, fs.Dump()["a"])
		if line {
			fmt.Fprintln(sum, rep.String())
		}
	}
	return hex.EncodeToString(sum.Sum(nil))
}
