package disk

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"
)

// TestMapWakeFlushedNotNil pins the reason tick's empty-snapshot arm (the
// wbSnap = []byte{} inside the flusher wakeup) never runs: over random
// writes, truncates (half of them to 0), fsyncs, crashes and empty-write
// ticks, under ext4's early map-commit timer, a file whose writeback waits
// for a map commit (Inode.wbMap) always holds data, so flushed never
// returns nil at the wakeup, and every op that empties the file (a
// truncate to 0, a crash) leaves wbMap clear: both of wbMap's setters arm
// it under needsMap, which needs data, and truncate, Crash and persistFile
// (an fsync) clear it.
func TestMapWakeFlushedNotNil(t *testing.T) {
	armed, snaps, emptied, crashes := 0, 0, 0, 0
	for seed := uint64(0); seed < 300; seed++ {
		var now int64
		fs := newFS(Mode{FS: FSExt4}, seed)
		fs.Clock = func() int64 { return now }
		r := rand.New(rand.NewPCG(seed, 81))
		mustOpen(t, fs, "b", create)
		a := mustOpen(t, fs, "a", create)
		fs.Fsync(fs.Root())
		var hist []string
		for step := 0; step < 60; step++ {
			now += r.Int64N(int64(3 * time.Second))
			wasSnap := a.wbSnap != nil
			k := r.IntN(20)
			switch {
			case k < 12:
				off := r.Int64N(int64(len(a.data)) + 6000)
				fs.WriteAt(a, bytes.Repeat([]byte{byte('c' + step%20)}, 1+r.IntN(6000)), off)
			case k < 14:
				sz := int64(0)
				if r.IntN(2) == 0 {
					sz = r.Int64N(int64(len(a.data)) + 1)
				}
				fs.Truncate(a, sz)
				if sz == 0 && len(a.data) == 0 {
					emptied++
				}
			case k < 16:
				fs.Fsync(a)
			case k < 19:
				fs.WriteAt(a, nil, 0) // a tick only
			default:
				fs.Crash()
				crashes++
				if f, e := fs.Lookup(fs.Root(), "a"); e == OK {
					a = f
				}
			}
			if !wasSnap && a.wbSnap != nil {
				snaps++
			}
			if a.wbMap {
				armed++
			}
			hist = append(hist, fmt.Sprintf("step %d k %d at %v: data %d dur %d dirty %d wbAt %v wbMap %v snap %d", step, k, time.Duration(now), len(a.data), len(a.dur), len(a.dirty), time.Duration(a.wbAt), a.wbMap, len(a.wbSnap)))
			// The invariant that makes the arm unreachable, at every tick
			// between the arming and the wakeup: wbMap is armed only under
			// needsMap, which needs data, and every op that empties the
			// file (a truncate, a crash, an fsync through persistFile)
			// clears it first.
			if a.wbMap && len(a.data) == 0 {
				t.Fatalf("seed %d: wbMap set on an empty file\n%s", seed, strings.Join(hist[max(0, len(hist)-8):], "\n"))
			}
			// The snapshot itself is never empty: flushed returns nil only
			// for empty data, and a non-nil empty slice only for dropped
			// empty data, both of which the check above rules out.
			if a.wbSnap != nil && len(a.wbSnap) == 0 {
				t.Fatalf("seed %d: empty wakeup snapshot\n%s", seed, strings.Join(hist[max(0, len(hist)-8):], "\n"))
			}
		}
	}
	if armed == 0 || snaps == 0 || emptied == 0 || crashes == 0 {
		t.Fatalf("states not all reached: %d steps with wbMap armed, %d snapshots, %d truncate-to-0, %d crashes", armed, snaps, emptied, crashes)
	}
}
