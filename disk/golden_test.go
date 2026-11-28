package disk

import (
	"flag"
	"fmt"
	"math/rand/v2"
	"os"
	"sort"
	"strings"
	"testing"
	"time"
)

var update = flag.Bool("update", false, "rewrite testdata golden files")

// countSrc counts the values drawn from the disk's random stream.
type countSrc struct {
	src rand.Source
	n   int
}

func (c *countSrc) Uint64() uint64 { c.n++; return c.src.Uint64() }

// goldenRun runs a fixed op script (create, appends across sectors,
// overwrite, truncates, rename-over, file and dir fsyncs, a retried fsync,
// reads, fsync latency, EIO and ENOSPC via Hook, power loss; three rounds)
// and returns a transcript: every op's result, every crash report, the
// draw count, the stats and the final Dump.
func goldenRun(m Mode, hook bool) string {
	src := &countSrc{src: rand.NewPCG(7, 9)}
	fs := New(m, rand.New(src))
	var b strings.Builder
	calls := 0
	if hook {
		// Forced outcomes by call index; the seeded draw is made either way.
		fs.Hook = func(drawn Errno, canEIO, canSpace bool) Errno {
			calls++
			switch {
			case calls%7 == 3 && canEIO:
				return EIO
			case calls%11 == 5 && canSpace:
				return ENOSPC
			}
			return drawn
		}
	}
	rec := func(op string, v ...any) { fmt.Fprintf(&b, "%s %v\n", op, v) }
	open := func(p string) *Inode {
		in, e := fs.Open(fs.Root(), p, OpenFlags{Create: true})
		rec("open "+p, uint16(e))
		return in
	}
	sync := func(name string, in *Inode) {
		if in == nil {
			return
		}
		lost, e := fs.Sync(in)
		rec("sync "+name, lost, uint16(e))
	}
	write := func(name string, in *Inode, n int, off int64, c byte) {
		if in == nil {
			return
		}
		p := make([]byte, n)
		for i := range p {
			p[i] = c + byte(i%23)
		}
		k, e := fs.WriteAt(in, p, off)
		rec("write "+name, k, uint16(e))
	}
	for round := 0; round < 3; round++ {
		c := byte('a' + round)
		a := open("a")
		write("a", a, 1300, 0, c)
		sync("a", a)
		sync("/", fs.Root())
		write("a", a, 50, 100, c+1)
		if a != nil {
			write("a", a, 700, fs.Size(a), c+2)
			rec("trunc a 900", uint16(fs.Truncate(a, 900)))
			rec("trunc a 2000", uint16(fs.Truncate(a, 2000)))
		}
		rec("mkdir d", uint16(fs.Mkdir(fs.Root(), "d")))
		bi := open("d/b")
		write("b", bi, 600, 0, c+3)
		rec("rename d/b a", uint16(fs.Rename(fs.Root(), "d/b", fs.Root(), "a")))
		sync("b", bi)
		sync("/", fs.Root())
		ci := open("c")
		write("c", ci, 1000, 0, c+4)
		for i := 0; i < 3; i++ { // a retried fsync
			sync("c", ci)
		}
		if a != nil {
			write("a(old)", a, 300, 200, c+5)
			sync("a(old)", a)
			buf := make([]byte, 700)
			k, e := fs.ReadAt(a, buf, 100)
			rec("read a(old)", k, uint16(e))
		}
		if ci != nil {
			buf := make([]byte, 1500)
			k, e := fs.ReadAt(ci, buf, 0)
			rec("read c", k, uint16(e), strings.Count(string(buf[:k]), "\x00"))
		}
		write("c", ci, 800, 600, c+6) // unsynced at the crash
		if bi != nil {
			rec("trunc b 300", uint16(fs.Truncate(bi, 300)))
		}
		rec("syncdelay", fs.SyncBegin(fs.Root(), 1), fs.SyncBegin(fs.Root(), 5))
		rec("crash", fs.Crash().String())
	}
	st := fs.Stats
	fmt.Fprintf(&b, "draws %d hookcalls %d\n", src.n, calls)
	fmt.Fprintf(&b, "stats writes=%d fsyncs=%d lost=%d crashes=%d eios=%d enospcs=%d\n",
		st.Writes, st.Fsyncs, st.LostFsyncs, st.Crashes, st.EIOs, st.ENOSPCs)
	d := fs.Dump()
	keys := make([]string, 0, len(d))
	for k := range d {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Fprintf(&b, "dump %s %q\n", k, d[k])
	}
	return b.String()
}

// goldenModes are the knob settings the golden transcript covers. Every
// knob added later must be zero here: a knob that leaks a draw or changes
// an outcome while off fails TestZeroModeDrawsAndDumpUnchanged.
var goldenModes = []struct {
	name string
	m    Mode
	hook bool
}{
	{"zero", Mode{}, false},
	{"torn", Mode{Torn: true}, false},
	{"torn+hook", Mode{Torn: true}, true},
	{"all+hook", Mode{Torn: true, EIOProb: 0.05, ENOSPCProb: 0.05, LostFsyncProb: 0.1,
		FileSyncCommitsJournal: true, FsyncLat: time.Millisecond}, true},
}

// TestZeroModeDrawsAndDumpUnchanged compares the fixed op script's draw
// count, op results, crash reports and final contents with a golden file
// captured on origin/main before the D6-D9 knobs (the plan document
// section 5). Regenerate only for an intended
// trace-breaking change: go test ./disk -run ZeroMode -update.
func TestZeroModeDrawsAndDumpUnchanged(t *testing.T) {
	var b strings.Builder
	for _, g := range goldenModes {
		fmt.Fprintf(&b, "== %s\n%s", g.name, goldenRun(g.m, g.hook))
	}
	got := b.String()
	const path = "testdata/zeromode.golden"
	if *update {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		gl, wl := strings.Split(got, "\n"), strings.Split(string(want), "\n")
		for i := 0; i < len(gl) && i < len(wl); i++ {
			if gl[i] != wl[i] {
				t.Fatalf("line %d differs from %s:\n got %s\nwant %s", i+1, path, gl[i], wl[i])
			}
		}
		t.Fatalf("length differs from %s: got %d lines, want %d", path, len(gl), len(wl))
	}
}
