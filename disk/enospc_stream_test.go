package disk

import (
	"math/rand/v2"
	"testing"
)

// The stream of streamScript, recorded on origin/main 20154a39 (before the
// block rule): this file, which compiles against that package unchanged
// (it uses only New, WriteAt, Truncate, Allocate, Hook, Rng and the
// helpers mustOpen, create and countSrc), run there with -run
// '^TestENOSPCStreamUnchanged$' and the constants zeroed; its failure
// message printed both values (job r880f-gen1: "the script drew 14 values,
// next 8713288152818207349"). A moved, skipped or added draw on any op of
// the script changes the count or the next value.
const (
	streamDraws = 14                  // values drawn from the source by the whole script
	streamNext  = 8713288152818207349 // the source's next Uint64 after it
)

// streamScript runs a fixed op script on a disk with the ENOSPC rate at 1,
// so every ENOSPC coin the code tosses comes up: on "holed" ([0,5000) data,
// grown by a truncate to 12800) it does an overwrite, a len-0 write, an
// append inside the last partly-filled block, growing, shrinking and
// growing truncates, a write wholly inside a hole, an overwrite of the
// allocated head of block 1, a write past the end and an Allocate inside the
// last allocated block's hole tail. hook, when set, is the disk's Hook. It
// returns each op's result, the number of values drawn and the source's
// next Uint64.
func streamScript(t *testing.T, hook func(i int, drawn Errno) Errno) (res [][2]any, draws int, next uint64) {
	t.Helper()
	src := &countSrc{src: rand.NewPCG(5, 5)}
	fs := New(Mode{}, rand.New(src))
	f := mustOpen(t, fs, "f", create)
	if _, e := fs.WriteAt(f, make([]byte, 5000), 0); e != OK {
		t.Fatal(e)
	}
	if e := fs.Truncate(f, 12800); e != OK {
		t.Fatal(e)
	}
	if src.n != 0 {
		t.Fatalf("the rate-free layout drew %d values", src.n)
	}
	fs.mode.ENOSPCProb = 1
	i := -1
	if hook != nil {
		fs.Hook = func(drawn Errno, canEIO, canSpace bool) Errno {
			i++
			return hook(i, drawn)
		}
	}
	for _, op := range []func() (int, Errno){
		func() (int, Errno) { return fs.WriteAt(f, []byte("over"), 100) },
		func() (int, Errno) { return fs.WriteAt(f, nil, 100) },
		func() (int, Errno) { return fs.WriteAt(f, []byte("append"), 5000) },
		func() (int, Errno) { return 0, fs.Truncate(f, 13000) },
		func() (int, Errno) { return 0, fs.Truncate(f, 4990) },
		func() (int, Errno) { return 0, fs.Truncate(f, 12800) },
		func() (int, Errno) { return fs.WriteAt(f, make([]byte, 100), 8192) },
		func() (int, Errno) { return fs.WriteAt(f, []byte("stays"), 4500) },
		func() (int, Errno) { return fs.WriteAt(f, make([]byte, 8192), 16384) },
		func() (int, Errno) { return 0, fs.Allocate(f, 5000, 100) },
	} {
		n, e := op()
		res = append(res, [2]any{n, e})
	}
	draws = src.n
	return res, draws, fs.Rng().Uint64()
}

// TestENOSPCStreamUnchanged (R5, H1): the script draws exactly what it drew
// before the block rule (the recorded constants above), so the ENOSPC coin
// of every write, of a growing truncate and of Allocate's byte rule, and
// each landed-prefix IntN, are where they were. A second run whose Hook
// drops the ENOSPC of the ops that allocate nothing (by the test's own
// schedule, read off the fixed layout, not from the code) gives the same
// results as the code's own suppression, and the same stream.
func TestENOSPCStreamUnchanged(t *testing.T) {
	res, draws, next := streamScript(t, nil)
	if draws != streamDraws || next != streamNext {
		t.Fatalf("the script drew %d values, next %d; recorded on origin/main: %d, next %d", draws, next, streamDraws, streamNext)
	}
	// Every op of the script reaches Hook (index = op number); the ones that
	// allocate a block are op 6 (block 2, wholly in the hole) and op 8 (two
	// fresh blocks past the end).
	alloc := map[int]bool{6: true, 8: true}
	res2, draws2, next2 := streamScript(t, func(i int, drawn Errno) Errno {
		if drawn == ENOSPC && !alloc[i] {
			return OK
		}
		return drawn
	})
	for i := range res {
		if res[i] != res2[i] {
			t.Fatalf("op %d: %v with the code's suppression, %v with the test's", i, res[i], res2[i])
		}
	}
	if draws2 != draws || next2 != next {
		t.Fatalf("the test's own suppression drew %d (next %d), the code's %d (next %d)", draws2, next2, draws, next)
	}
}
