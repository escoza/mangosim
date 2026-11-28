package disk

import (
	"bytes"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestMapCommitEarlyLanding: on ext4 an early-drawn writeback of a file
// whose data runs past its durable end's page lands fsProfile.mapCommit
// later (the size rides the block map's journal handle, durable at the next
// jbd2 commit, 5 s: JBD2_DEFAULT_MAX_COMMIT_AGE), and a file within that
// page keeps the early landing. Boundaries: one byte, the page's last byte,
// one byte past it.
func TestMapCommitEarlyLanding(t *testing.T) {
	p := fsProfiles[FSExt4]
	if p.mapCommit != 5*time.Second {
		t.Fatalf("ext4 mapCommit %v, want 5 s (the jbd2 commit interval)", p.mapCommit)
	}
	cases := []struct {
		name     string
		dur, end int // durable bytes (fsynced), then the file's end after one more write
		mapped   bool
	}{
		{"fresh one byte", 0, 1, true},
		{"fresh page", 0, 4096, true},
		{"in page", 100, 200, false},
		{"page last byte", 100, 4096, false},
		{"one past page", 100, 4097, true},
		{"next page", 4096, 4097, true},
	}
	for _, c := range cases {
		early, mapped := 0, 0
		for seed := uint64(0); seed < 200; seed++ {
			var now int64
			fs := newFS(Mode{FS: FSExt4}, seed)
			fs.Clock = func() int64 { return now }
			a := mustOpen(t, fs, "a", create)
			fs.Fsync(fs.Root())
			if c.dur > 0 {
				fs.WriteAt(a, bytes.Repeat([]byte{'d'}, c.dur), 0)
				fs.Fsync(a)
			}
			now = int64(time.Second)
			fs.WriteAt(a, bytes.Repeat([]byte{'w'}, c.end-c.dur), int64(c.dur))
			switch time.Duration(a.wbAt - a.dirtyAt) {
			case p.early:
				early++
			case p.early + p.mapCommit:
				mapped++
			}
		}
		if c.mapped && (mapped == 0 || early != 0) || !c.mapped && (early == 0 || mapped != 0) {
			t.Errorf("%s: %d seeds landed at %v, %d at %v; want only the %s landing", c.name, early, p.early, mapped, p.early+p.mapCommit, map[bool]string{true: "map-commit", false: "early"}[c.mapped])
		}
	}
}

// TestMapCommitD3Early: D3's append (a fresh file, one 4 KiB chunk a
// second) is empty at the n1 and n5 marks on every kernel; the sim, plain
// and torn, leaves it empty there on every seed.
func TestMapCommitD3Early(t *testing.T) {
	for _, m := range []Mode{{FS: FSExt4}, {FS: FSExt4, Torn: true}} {
		for _, at := range []time.Duration{1003 * time.Millisecond, 5006 * time.Millisecond} {
			for seed := uint64(1); seed <= 200; seed++ {
				if got, n := simAppendState(m, seed, at); got != "empty" {
					t.Fatalf("torn=%v at %v seed %d: %s (%d bytes), want empty (6.1, 6.18, 7.2 at n1 and n5)", m.Torn, at, seed, got, n)
				}
			}
		}
	}
}

// TestMapCommitCrossing: an early timer whose file's data crosses its
// durable end's page at any write before the flusher wakeup lands at the
// map commit (dirtied re-checks needsMap), as one past the page from the
// first write does: in-page then past, past then in-page, and a crossing
// 1 ms before the early landing. Plain and torn, a crash between the early
// landing and the map commit keeps the durable 100 bytes only; the
// in-page control lands early and keeps its byte.
func TestMapCommitCrossing(t *testing.T) {
	p := fsProfiles[FSExt4]
	type wr struct {
		at       time.Duration
		off, len int
	}
	in := func(at time.Duration) wr { return wr{at, 100, 1} }
	past := func(at time.Duration) wr { return wr{at, 101, 20000} }
	cases := []struct {
		name   string
		ws     []wr
		mapped bool
	}{
		{"in page only", []wr{in(time.Second)}, false},
		{"in page, then past", []wr{in(time.Second), past(2 * time.Second)}, true},
		{"past, then in page", []wr{past(time.Second), in(2 * time.Second)}, true},
		{"in page, past 1 ms before the landing", []wr{in(time.Second), past(time.Second + p.early - time.Millisecond)}, true},
	}
	for _, torn := range []bool{false, true} {
		for _, c := range cases {
			early := 0
			for seed := uint64(0); seed < 200; seed++ {
				var now int64
				fs := newFS(Mode{FS: FSExt4, Torn: torn}, seed)
				fs.Clock = func() int64 { return now }
				a := mustOpen(t, fs, "a", create)
				fs.Fsync(fs.Root())
				fs.WriteAt(a, bytes.Repeat([]byte{'d'}, 100), 0)
				fs.Fsync(a)
				for i, w := range c.ws {
					now = int64(w.at)
					fs.WriteAt(a, bytes.Repeat([]byte{'w'}, w.len), int64(w.off))
					if i == 0 && !a.wbEarly {
						break
					}
				}
				if !a.wbEarly {
					continue
				}
				early++
				want, size := time.Second+p.early, 101
				if c.mapped {
					want, size = want+p.mapCommit, 100
				}
				if got := time.Duration(a.wbAt); got != want || a.wbMap != c.mapped {
					t.Fatalf("torn=%v %s seed %d: lands at %v (wbMap %v), want %v (%v)", torn, c.name, seed, got, a.wbMap, want, c.mapped)
				}
				now = int64(time.Second + p.early + p.mapCommit/2)
				fs.Crash()
				if n := fileSize(t, fs, "a"); n != size {
					t.Fatalf("torn=%v %s seed %d: %d bytes at %v, want %d", torn, c.name, seed, n, time.Duration(now), size)
				}
			}
			if early == 0 {
				t.Errorf("torn=%v %s: no seed drew the early delay", torn, c.name)
			}
		}
	}
}

// TestD3CountsAtN10: every D3 chunk count the sim gives at n10 (plain and
// torn, profileSets' seeds and elapsed time) lies inside the count range
// the kernels gave for its class there (kernel-sets.txt, all kernels:
// prefix 4-6 from 6.1's 4 and 6.1.190's 6). A map commit that carried
// every byte written up to 10 s gave prefix:10, a count no kernel gave.
func TestD3CountsAtN10(t *testing.T) {
	const key = "ext4 append_nofsync n10"
	b, err := os.ReadFile("../probes/linux/testdata/kernel-sets.txt")
	if err != nil {
		t.Fatal(err)
	}
	kern := map[string][2]int{} // class -> [lo, hi] over every kernel
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) != 5 || strings.HasPrefix(line, "#") || strings.Join(f[1:4], " ") != key {
			continue
		}
		for _, l := range strings.Split(f[4], "|") {
			c, rng, ok := strings.Cut(l, ":")
			if !ok {
				continue
			}
			lo, hi, isRange := strings.Cut(rng, "-")
			if !isRange {
				hi = lo
			}
			a, e1 := strconv.Atoi(lo)
			z, e2 := strconv.Atoi(hi)
			if e1 != nil || e2 != nil {
				t.Fatalf("kernel-sets.txt %q: bad count %q", line, l)
			}
			if r, seen := kern[c]; seen {
				a, z = min(a, r[0]), max(z, r[1])
			}
			kern[c] = [2]int{a, z}
		}
	}
	if len(kern) == 0 {
		t.Fatalf("kernel-sets.txt has no counted state at %s", key)
	}
	at := markElapsed(t, "d3", "ext4")["append_nofsync"]["n10"]
	counted := 0
	for l := range simLabels(FSExt4, "append_nofsync", at) {
		c, num, ok := strings.Cut(l, ":")
		if !ok {
			continue
		}
		counted++
		n, err := strconv.Atoi(num)
		r, seen := kern[c]
		if err != nil || !seen || n < r[0] || n > r[1] {
			t.Errorf("the sim gives %s at %s; the kernels gave %s only at %d-%d (seen %v)", l, key, c, r[0], r[1], seen)
		}
	}
	if counted == 0 {
		t.Errorf("the sim gives no counted state at %s; the kernels gave %v", key, kern)
	}
}

// fileSize is file name's size in fs.
func fileSize(t *testing.T, fs *FS, name string) int {
	t.Helper()
	f, e := fs.Lookup(fs.Root(), name)
	if e != OK {
		t.Fatalf("lookup %s: %v", name, e)
	}
	b := make([]byte, 1<<16)
	n, _ := fs.ReadAt(f, b, 0)
	return n
}

// TestMapCommitD3Window: between D3's flusher wakeup (5 s) and its map
// commit (10 s) the sim, plain and torn, leaves the append empty on every
// seed (all four kernels gave empty at n5, and no commit holds a size the
// flusher raised before the map commit); at n10 a prefix is the 6 chunks
// dirty at the wakeup (the appends at 0-5 s, 6.1.190's prefix:6), not
// the 10 or 11 written by the commit.
func TestMapCommitD3Window(t *testing.T) {
	for _, m := range []Mode{{FS: FSExt4}, {FS: FSExt4, Torn: true}} {
		for _, at := range []time.Duration{5500 * time.Millisecond, 6500 * time.Millisecond, 7520 * time.Millisecond, 9500 * time.Millisecond, 9999 * time.Millisecond} {
			for seed := uint64(1); seed <= 200; seed++ {
				if got, n := simAppendState(m, seed, at); got != "empty" {
					t.Fatalf("torn=%v at %v seed %d: %s (%d bytes), want empty", m.Torn, at, seed, got, n)
				}
			}
		}
		prefix := 0
		for seed := uint64(1); seed <= 200; seed++ {
			got, n := simAppendState(m, seed, 10005*time.Millisecond)
			if got == "prefix" && n == 6*4096 {
				prefix++
			} else if got != "empty" {
				t.Fatalf("torn=%v at n10 seed %d: %s (%d bytes), want empty or prefix:6", m.Torn, seed, got, n)
			}
		}
		if prefix == 0 {
			t.Errorf("torn=%v at n10: no seed gave prefix:6", m.Torn)
		}
	}
}

// TestMapCommitRemainder: what is written after the flusher wakeup (an
// overwrite of byte 0 and an append, at 7 s) is not in the map commit at
// 10 s: it stays dirty with a new timer dirtied at 10 s (armWriteback),
// and a crash at that timer's landing keeps all of it.
func TestMapCommitRemainder(t *testing.T) {
	p := fsProfiles[FSExt4]
	a8 := string(bytes.Repeat([]byte{'a'}, 8192))
	full := "z" + a8[1:] + string(bytes.Repeat([]byte{'b'}, 4096))
	early, remap := 0, 0
	for seed := uint64(0); seed < 200; seed++ {
		var now int64
		fs := newFS(Mode{FS: FSExt4}, seed)
		fs.Clock = func() int64 { return now }
		a := mustOpen(t, fs, "a", create)
		fs.Fsync(fs.Root())
		fs.WriteAt(a, []byte(a8), 0)
		if !a.wbEarly {
			continue
		}
		early++
		now = int64(7 * time.Second)
		fs.WriteAt(a, []byte{'z'}, 0)
		fs.WriteAt(a, bytes.Repeat([]byte{'b'}, 4096), 8192)
		if len(a.dur) != 0 {
			t.Fatalf("seed %d: %d bytes durable at 7 s, want 0", seed, len(a.dur))
		}
		land := p.early + p.mapCommit
		now = int64(land + p.mapCommit/2)
		fs.WriteAt(a, nil, 0) // ticks
		if string(a.dur) != a8 || len(a.dirty) == 0 || a.dirtyAt != int64(land) || a.wbAt <= int64(land) {
			t.Fatalf("seed %d after the map commit: durable %d bytes, %d dirty sectors, dirtied at %v, lands at %v; want the 8192 bytes of the wakeup, the rest dirty from %v", seed, len(a.dur), len(a.dirty), time.Duration(a.dirtyAt), time.Duration(a.wbAt), land)
		}
		if a.wbMap {
			remap++
		}
		now = a.wbAt
		fs.Crash()
		f, _ := fs.Lookup(fs.Root(), "a")
		b := make([]byte, 1<<16)
		if n, _ := fs.ReadAt(f, b, 0); string(b[:n]) != full {
			t.Fatalf("seed %d at %v: %d bytes, want %d", seed, time.Duration(now), n, len(full))
		}
	}
	if early == 0 || remap == 0 {
		t.Errorf("%d seeds drew the early delay, %d of them early again for the rest; want both > 0", early, remap)
	}
}

// TestMapCommitWakeupInstant: the wakeup at dirtyAt+early maps what is
// dirty strictly after its instant (FS.wbDue's +1), so a write at the
// wakeup's own nanosecond rides the map commit (D3's chunk written at 5 s
// is in 6.1.190's prefix:6 at n10); one 1 ns later does not. A second
// file b, in its durable page, lands at exactly early, so the tick at that
// instant walks the inodes and must not take a's snapshot yet.
func TestMapCommitWakeupInstant(t *testing.T) {
	p := fsProfiles[FSExt4]
	a8 := bytes.Repeat([]byte{'a'}, 8192)
	for _, c := range []struct {
		off  time.Duration
		want int
	}{{0, 12288}, {1, 8192}} {
		n := 0
		for seed := uint64(0); seed < 300; seed++ {
			var now int64
			fs := newFS(Mode{FS: FSExt4}, seed)
			fs.Clock = func() int64 { return now }
			b := mustOpen(t, fs, "b", create)
			fs.WriteAt(b, bytes.Repeat([]byte{'d'}, 100), 0)
			fs.Fsync(b)
			fs.Fsync(fs.Root())
			fs.WriteAt(b, []byte{'w'}, 100)
			a := mustOpen(t, fs, "a", create)
			fs.Fsync(fs.Root())
			fs.WriteAt(a, a8, 0)
			if !a.wbMap || !b.wbEarly || b.wbMap || b.wbAt != int64(p.early) {
				continue
			}
			n++
			now = int64(p.early + c.off)
			fs.WriteAt(a, bytes.Repeat([]byte{'b'}, 4096), 8192)
			now = int64(p.early + p.mapCommit)
			fs.WriteAt(b, nil, 0) // ticks: a's map commit lands
			if len(a.dur) != c.want {
				t.Fatalf("write at early+%v, seed %d: %d bytes durable at the map commit, want %d", c.off, seed, len(a.dur), c.want)
			}
		}
		if n == 0 {
			t.Fatalf("write at early+%v: no seed drew the early delay on both files", c.off)
		}
	}
}
