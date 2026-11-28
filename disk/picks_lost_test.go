package disk

import "testing"

// lostOp is one op of lostOps: its errno, a write's landed count and an
// fsync's lost flag.
type lostOp struct {
	e      Errno
	landed int
	lost   bool
}

// lostOps runs n write+fsync pairs on a fresh disk of mode m (seed, picks,
// hook) after one create, and returns the first write's ordinal, each op
// and the disk's next draw.
func lostOps(t *testing.T, m Mode, seed uint64, picks map[int]Errno, hook func(Errno, bool, bool) Errno, n int) (f0 int, ops []lostOp, next uint64) {
	t.Helper()
	fs := newFS(m, seed)
	fs.SetPicks(picks)
	var f *Inode
	for f == nil {
		// retry the create until it succeeds: a failed create is an op too
		f, _ = fs.Open(fs.Root(), "f", create)
	}
	f0 = fs.Ops()
	fs.Hook = hook
	for i := 0; i < n; i++ {
		c, e := fs.WriteAt(f, []byte("01234567"), 0)
		ops = append(ops, lostOp{e, c, false})
		lost, e := fs.Sync(f)
		ops = append(ops, lostOp{e, 0, lost})
	}
	return f0, ops, fs.Rng().Uint64()
}

// B1 (review 583): with a lost-fsync rate a pick, or a Hook (mangosim exec's
// plan) that replaces an op's outcome, changes that op only: every other
// op of the disk gets the errno, landed count and lost flag it had, and
// the disk's stream ends where it ended. Cases: suppressing a drawn EIO on
// an fsync and on a write, forcing EIO on an fsync and on a write that drew
// OK, each by a pick and by a Hook. (Before the fix the lost-fsync coin
// was taken only when the fsync's final outcome was OK.)
func TestPickKeepsLaterDrawsLostFsync(t *testing.T) {
	m := Mode{EIOProb: 0.2, ENOSPCProb: 0.2, LostFsyncProb: 0.5}
	const n = 40
	for _, tc := range []struct {
		name  string
		sync  bool  // pick an fsync (odd index) or a write (even)
		drawn Errno // the op's unpicked outcome
		to    Errno // the pick
	}{
		{"suppress fsync EIO", true, EIO, OK},
		{"force fsync EIO", true, OK, EIO},
		{"suppress write EIO", false, EIO, OK},
		{"force write EIO", false, OK, EIO},
	} {
		for _, viaHook := range []bool{false, true} {
			seed, i, f0, base, baseNext := lostCase(t, m, n, tc.sync, tc.drawn)
			op := f0 + i
			var picks map[int]Errno
			var hook func(Errno, bool, bool) Errno
			if viaHook {
				k := f0 - 1 // Hook calls start at the first write
				hook = func(e Errno, canEIO, canSpace bool) Errno {
					k++
					if k == op {
						return tc.to
					}
					return e
				}
			} else {
				picks = map[int]Errno{op: tc.to}
			}
			_, got, next := lostOps(t, m, seed, picks, hook, n)
			for j := range got {
				want := base[j]
				if j == i {
					want = lostOp{tc.to, 0, false}
					if !tc.sync && tc.to == OK {
						want.landed = 8
					}
				}
				if got[j] != want {
					t.Fatalf("%s (hook %v) seed %d op %d: op %d = %+v, want %+v", tc.name, viaHook, seed, op, f0+j, got[j], want)
				}
			}
			if next != baseNext {
				t.Fatalf("%s (hook %v) seed %d op %d: the disk's stream moved", tc.name, viaHook, seed, op)
			}
		}
	}
}

// lostCase finds, over seeds 1.., an unpicked run with an fsync (sync) or a
// write that drew drawn, after the first pair and followed by a lost fsync,
// so a shifted stream would show.
func lostCase(t *testing.T, m Mode, n int, sync bool, drawn Errno) (seed uint64, i, f0 int, base []lostOp, next uint64) {
	t.Helper()
	for seed = 1; seed < 200; seed++ {
		f0, base, next = lostOps(t, m, seed, nil, nil, n)
		for i = 2; i < len(base)-2; i++ {
			if (i%2 == 1) != sync || base[i].e != drawn {
				continue
			}
			for _, o := range base[i+1:] {
				if o.lost {
					return seed, i, f0, base, next
				}
			}
		}
	}
	t.Fatalf("no seed has a %v op (sync %v) with a lost fsync after it", drawn, sync)
	return
}

// N1 (review 583): reads count as ops at zero rates with no Hook and no
// pick of their own, so a pick after them lands on the op it names.
func TestPickCountsZeroRateReads(t *testing.T) {
	fs := newFS(Mode{}, 1)
	f := mustOpen(t, fs, "f", create) // op 0
	fs.WriteAt(f, []byte("abcd"), 0)  // op 1
	fs.ReadAt(f, make([]byte, 4), 0)  // op 2
	fs.ReadAt(f, make([]byte, 4), 0)  // op 3
	fs.SetPicks(map[int]Errno{4: EIO})
	if _, e := fs.WriteAt(f, []byte("x"), 0); e != EIO {
		t.Fatalf("op 4 (after two unpicked zero-rate reads) = %v, want the picked EIO", e)
	}
	if fs.Ops() != 5 {
		t.Fatalf("ops %d, want 5", fs.Ops())
	}
}
