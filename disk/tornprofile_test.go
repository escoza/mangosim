package disk

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"testing"
)

// pattern is n non-zero bytes starting at c, so a zero byte in a file built
// from patterns is a hole.
func pattern(n int, c byte) []byte {
	p := make([]byte, n)
	for i := range p {
		p[i] = 'a' + (c+byte(i))%26
	}
	return p
}

// durableFile creates name with data and makes both durable.
func durableFile(t *testing.T, fs *FS, name string, data []byte) *Inode {
	t.Helper()
	f := mustOpen(t, fs, name, create)
	if _, e := fs.WriteAt(f, data, 0); e != OK {
		t.Fatal(e)
	}
	if _, e := fs.Sync(f); e != OK {
		t.Fatal(e)
	}
	if _, e := fs.Sync(fs.Root()); e != OK {
		t.Fatal(e)
	}
	return f
}

// Ordered: appended data survives a crash as an in-order prefix. The size
// is the durable size or the end of a kept sector (capped at the current
// size), never ahead of the data, and the file never holds a zero hole.
// Durable sizes 1000 (end of file inside a sector) and 1024 (on a sector
// boundary); the append is three writes. Over 200 seeds every outcome is a
// prefix of the current data, and the draw covers the range: nothing kept,
// everything kept, and something in between.
func TestTornOrderedAppendPrefix(t *testing.T) {
	for _, dsize := range []int{1000, 1024} {
		seen := map[int]bool{}
		for seed := uint64(1); seed <= 200; seed++ {
			fs := newFS(Mode{Torn: true, TornProfile: TornOrdered}, seed)
			old := pattern(dsize, 0)
			f := durableFile(t, fs, "a", old)
			for i := 0; i < 3; i++ {
				fs.WriteAt(f, pattern(1000, byte(i+1)), fs.Size(f))
			}
			want := append([]byte(nil), f.data...)
			rep := fs.Crash()
			got := []byte(fs.Dump()["a"])
			n := len(got)
			seen[n] = true
			if n < dsize || n > len(want) || (n != dsize && n != len(want) && n%512 != 0) {
				t.Fatalf("D=%d seed %d: size %d not the durable size or a kept sector's end", dsize, seed, n)
			}
			if !bytes.Equal(got, want[:n]) {
				t.Fatalf("D=%d seed %d: size %d is not a prefix of the data (zeros %d)", dsize, seed, n, bytes.Count(got, []byte{0}))
			}
			if !strings.HasSuffix(rep.String(), " profile=ordered") {
				t.Fatalf("report %q", rep)
			}
		}
		if !seen[dsize] || !seen[dsize+3000] || len(seen) < 4 {
			t.Fatalf("D=%d: sizes seen %v", dsize, seen)
		}
	}
}

// Posix, for contrast: the same script can leave a zero hole inside the
// size (the false positive Ordered removes, memo #2).
func TestTornPosixAppendCanHole(t *testing.T) {
	for seed := uint64(1); seed <= 200; seed++ {
		fs := newFS(Mode{Torn: true}, seed)
		f := durableFile(t, fs, "a", pattern(1024, 0))
		fs.WriteAt(f, pattern(3000, 1), 1024)
		fs.Crash()
		if bytes.IndexByte([]byte(fs.Dump()["a"]), 0) >= 0 {
			return
		}
	}
	t.Fatal("no posix seed in 1-200 left a zero hole")
}

// Ordered: a sector below the durable size is an overwrite and still tears
// on its own coin (C44: block overwrite is not atomic on ext4-ordered or
// XFS). With no size change the draws are posix's, so the result is the
// same as TornPosix's for every seed; and with an append in the same crash
// the overwritten sectors still come out in non-prefix patterns.
func TestTornOrderedOverwriteTears(t *testing.T) {
	const secs = 8
	nonPrefix := 0
	for seed := uint64(1); seed <= 200; seed++ {
		var dumps [2]string
		for i, m := range []Mode{{Torn: true}, {Torn: true, TornProfile: TornOrdered}} {
			fs := newFS(m, seed)
			f := durableFile(t, fs, "a", bytes.Repeat([]byte{'o'}, secs*512))
			fs.WriteAt(f, bytes.Repeat([]byte{'n'}, secs*512), 0)
			fs.Crash()
			dumps[i] = fs.Dump()["a"]
		}
		if dumps[0] != dumps[1] {
			t.Fatalf("seed %d: ordered overwrite differs from posix", seed)
		}

		fs := newFS(Mode{Torn: true, TornProfile: TornOrdered}, seed)
		f := durableFile(t, fs, "a", bytes.Repeat([]byte{'o'}, secs*512))
		fs.WriteAt(f, bytes.Repeat([]byte{'n'}, secs*512), 0)
		fs.WriteAt(f, pattern(2000, 3), secs*512)
		fs.Crash()
		got := fs.Dump()["a"]
		var mask []byte
		for s := 0; s < secs; s++ {
			sec := got[s*512 : (s+1)*512]
			switch sec {
			case strings.Repeat("o", 512):
				mask = append(mask, 'o')
			case strings.Repeat("n", 512):
				mask = append(mask, 'n')
			default:
				t.Fatalf("seed %d: sector %d is torn inside: %q", seed, s, sec[:16])
			}
		}
		// A prefix pattern is n...no...o; anything else (an old sector
		// before a new one) shows the sectors tear independently.
		if strings.Contains(string(mask), "on") {
			nonPrefix++
		}
		tail := got[secs*512:]
		if len(tail) > 2000 {
			t.Fatalf("seed %d: append tail %d bytes, past the 2000 written", seed, len(tail))
		}
		if tail != string(pattern(2000, 3)[:len(tail)]) {
			t.Fatalf("seed %d: append is not a prefix", seed)
		}
	}
	if nonPrefix == 0 {
		t.Fatal("overwritten sectors never tore out of order in 200 seeds")
	}
}

// Ordered: a rename over a durable name makes the source's data durable
// when the rename commits ([Append, rename] -> Any op, C45; ext4
// auto_da_alloc, C52), by a dir fsync or by the crash's journal prefix. A
// rename to a new name does not (C51): its data still tears. TornOrdered512
// is an ordered rule and carries the same way (TornProfileMode.ordered).
func TestTornOrderedRenameOverCarriesData(t *testing.T) {
	content := string(pattern(1500, 7))
	tornNew, tornOver, oldSeen, newSeen := 0, 0, 0, 0
	for seed := uint64(1); seed <= 200; seed++ {
		for _, prof := range []TornProfileMode{TornPosix, TornOrdered, TornOrdered512} {
			// Replacing rename committed by a dir fsync.
			fs := newFS(Mode{Torn: true, TornProfile: prof}, seed)
			durableFile(t, fs, "a", []byte("old"))
			tmp := mustOpen(t, fs, "tmp", create)
			fs.WriteAt(tmp, []byte(content), 0)
			if e := fs.Rename(fs.Root(), "tmp", fs.Root(), "a"); e != OK {
				t.Fatal(e)
			}
			fs.Sync(fs.Root())
			fs.Crash()
			if got := fs.Dump()["a"]; got != content {
				if prof.ordered() {
					t.Fatalf("seed %d: replacing rename lost data: len %d", seed, len(got))
				}
				tornOver++
			}

			// Replacing rename, crash with no fsync: the journal prefix
			// keeps the rename or not, and the file is old or whole.
			fs = newFS(Mode{Torn: true, TornProfile: prof}, seed)
			durableFile(t, fs, "a", []byte("old"))
			tmp = mustOpen(t, fs, "tmp", create)
			fs.WriteAt(tmp, []byte(content), 0)
			fs.Rename(fs.Root(), "tmp", fs.Root(), "a")
			fs.Crash()
			if prof.ordered() {
				switch got := fs.Dump()["a"]; got {
				case "old":
					oldSeen++
				case content:
					newSeen++
				default:
					t.Fatalf("seed %d: unsynced replacing rename gave len %d", seed, len(got))
				}
			}

			// Rename to a new name: no carry.
			if prof.ordered() {
				fs = newFS(Mode{Torn: true, TornProfile: prof}, seed)
				tmp = mustOpen(t, fs, "tmp", create)
				fs.WriteAt(tmp, []byte(content), 0)
				fs.Rename(fs.Root(), "tmp", fs.Root(), "b")
				fs.Sync(fs.Root())
				fs.Crash()
				if fs.Dump()["b"] != content {
					tornNew++
				}
			}
		}
	}
	if tornOver == 0 || tornNew == 0 || oldSeen == 0 || newSeen == 0 {
		t.Fatalf("posix torn replacing renames %d, ordered torn new-name renames %d, old %d, new %d",
			tornOver, tornNew, oldSeen, newSeen)
	}
}

// Ordered with a failed fsync's dropped pages (FsyncErrLinux): the append
// stops at the first appended sector that is not dirty, so dropped bytes
// never become durable and the file never has a hole.
func TestTornOrderedDroppedStopsPrefix(t *testing.T) {
	for seed := uint64(1); seed <= 100; seed++ {
		fs := newFS(Mode{Torn: true, TornProfile: TornOrdered, FsyncErr: FsyncErrLinux}, seed)
		f := durableFile(t, fs, "a", []byte("old"))
		fs.WriteAt(f, pattern(1000, 1), 3)
		fs.Hook = func(Errno, bool, bool) Errno { return EIO }
		_, e := fs.Sync(f)
		fs.Hook = nil
		if e != EIO {
			t.Fatal(e)
		}
		fs.WriteAt(f, pattern(600, 2), 2000)
		fs.Crash()
		if got := fs.Dump()["a"]; got != "old" {
			t.Fatalf("seed %d: len %d %q", seed, len(got), got[:min(len(got), 8)])
		}
	}
}

// Writeback (ext4 data=writeback): posix's draws, but a lost appended
// sector inside the kept size holds non-zero garbage instead of zeros,
// the same for the same seed. Everything else equals posix's result.
func TestTornWritebackGarbage(t *testing.T) {
	garbage := 0
	for seed := uint64(1); seed <= 200; seed++ {
		run := func(m Mode) (string, []byte) {
			fs := newFS(m, seed)
			f := durableFile(t, fs, "a", pattern(512, 0))
			fs.WriteAt(f, pattern(2048, 1), 512)
			want := append([]byte(nil), f.data...)
			fs.Crash()
			return fs.Dump()["a"], want
		}
		p, want := run(Mode{Torn: true})
		w, _ := run(Mode{Torn: true, TornProfile: TornWriteback})
		w2, _ := run(Mode{Torn: true, TornProfile: TornWriteback})
		if w != w2 {
			t.Fatalf("seed %d: writeback not deterministic", seed)
		}
		if len(w) != len(p) {
			t.Fatalf("seed %d: sizes %d vs posix %d", seed, len(w), len(p))
		}
		for s := 0; s*512 < len(p); s++ {
			a, b := s*512, min((s+1)*512, len(p))
			ps, ws := p[a:b], w[a:b]
			switch {
			case !strings.Contains(ps, "\x00"):
				if ws != ps {
					t.Fatalf("seed %d: kept sector %d differs from posix", seed, s)
				}
			case ps != strings.Repeat("\x00", b-a):
				t.Fatalf("seed %d: posix sector %d partly zero", seed, s)
			case strings.Contains(ws, "\x00") || ws == string(want[a:b]):
				t.Fatalf("seed %d: lost sector %d is not garbage: %q", seed, s, ws[:8])
			default:
				garbage++
			}
		}
	}
	if garbage == 0 {
		t.Fatal("no lost appended sector inside the size in 200 seeds")
	}
}

// Every profile: the same seed and history give the same crash report and
// contents, run twice. The script mixes appends, overwrites, a shrink, a
// replacing rename and a new-name rename over three crashes.
func TestTornProfileDeterministic(t *testing.T) {
	script := func(m Mode, seed uint64) string {
		fs := newFS(m, seed)
		var b strings.Builder
		for round := 0; round < 3; round++ {
			a := mustOpen(t, fs, "a", create)
			fs.WriteAt(a, pattern(700, byte(round)), fs.Size(a))
			fs.Sync(a)
			fs.Sync(fs.Root())
			fs.WriteAt(a, pattern(300, 9), 100)
			fs.WriteAt(a, pattern(1100, 4), fs.Size(a))
			c := mustOpen(t, fs, "c", create)
			fs.WriteAt(c, pattern(900, 5), 0)
			fs.Sync(c)
			fs.Truncate(c, 200)
			tmp := mustOpen(t, fs, "tmp", create)
			fs.WriteAt(tmp, pattern(1300, 6), 0)
			fs.Rename(fs.Root(), "tmp", fs.Root(), "c")
			n := mustOpen(t, fs, "n", create)
			fs.WriteAt(n, pattern(800, 8), fs.Size(n))
			fmt.Fprintf(&b, "%v\n", fs.Crash())
		}
		fmt.Fprintf(&b, "%q", fs.Dump())
		return b.String()
	}
	for _, p := range []TornProfileMode{TornPosix, TornOrdered, TornWriteback} {
		for seed := uint64(1); seed <= 20; seed++ {
			m := Mode{TornProfile: p, Torn: true}
			if a, b := script(m, seed), script(m, seed); a != b {
				t.Fatalf("%v seed %d:\n%s\n%s", p, seed, a, b)
			}
		}
	}
}

// Torn false means no torn crash under every FS and torn profile: New either
// refuses the mode (a profile other than posix) or keeps Torn false, and a
// crash then drops every unsynced write. Before the fix New turned Torn back
// on for the ordered and writeback profiles (PR #486 review: a rosedb test
// "without the torn model" ran with it on), so this fails on that code.
func TestTornFalseIsOff(t *testing.T) {
	for fsp := range len(fsProfiles) {
		for _, p := range []TornProfileMode{TornPosix, TornOrdered, TornWriteback} {
			m := Mode{FS: FSProfile(fsp), TornProfile: p}
			fs, refused := func() (fs *FS, refused bool) {
				defer func() { refused = recover() != nil }()
				return newFS(m, 1), false
			}()
			if refused {
				if p == TornPosix {
					t.Errorf("%v %v: Torn false refused with the posix profile", FSProfile(fsp), p)
				}
				continue
			}
			if fs.Mode().Torn {
				t.Errorf("%v %v: Torn false came out of New as Torn true", FSProfile(fsp), p)
				continue
			}
			for seed := uint64(1); seed <= 20; seed++ {
				fs := newFS(m, seed)
				old := bytes.Repeat([]byte{'o'}, 2*512)
				f := durableFile(t, fs, "a", old)
				fs.WriteAt(f, bytes.Repeat([]byte{'n'}, 4*512), 0)
				fs.Crash()
				if got := fs.Dump()["a"]; got != string(old) {
					t.Fatalf("%v %v seed %d: torn off kept unsynced data: %d bytes, %q...", FSProfile(fsp), p, seed, len(got), got[:min(len(got), 16)])
				}
			}
		}
	}
}

// Check refuses exactly a non-posix torn profile with Torn false (with the
// sentinel), under every FS profile, and an unknown FS; New panics with the
// same error, and a mode Check accepts builds a disk with the Torn it asked.
func TestTornProfileNeedsTorn(t *testing.T) {
	for fsp := range len(fsProfiles) {
		for _, p := range []TornProfileMode{TornPosix, TornOrdered, TornWriteback} {
			for _, torn := range []bool{false, true} {
				m := Mode{FS: FSProfile(fsp), TornProfile: p, Torn: torn}
				want := !torn && p != TornPosix
				err := m.Check()
				if got := errors.Is(err, ErrTornProfileNeedsTorn); got != want || (err != nil) != want {
					t.Fatalf("%+v: Check() = %v, want refused %v", m, err, want)
				}
				var pv any
				fs := func() *FS {
					defer func() { pv = recover() }()
					return newFS(m, 1)
				}()
				if perr, _ := pv.(error); (pv != nil) != want || (want && !errors.Is(perr, ErrTornProfileNeedsTorn)) {
					t.Fatalf("%+v: New panicked with %v, want refused %v", m, pv, want)
				}
				if !want && fs.Mode().Torn != torn {
					t.Fatalf("%+v: New gave Torn %v", m, fs.Mode().Torn)
				}
			}
		}
	}
	err := Mode{FS: FSProfile(len(fsProfiles))}.Check()
	if err == nil || errors.Is(err, ErrTornProfileNeedsTorn) {
		t.Fatalf("unknown FS: Check() = %v", err)
	}
}

// The knob: names round-trip, unknown names are rejected, and the crash
// report names the profile only when it is not posix (so the default "disk
// crash:" trace line is unchanged).
func TestTornProfileKnob(t *testing.T) {
	for _, p := range []TornProfileMode{TornPosix, TornOrdered, TornWriteback} {
		b, _ := p.MarshalText()
		var q TornProfileMode
		if err := q.UnmarshalText(b); err != nil || q != p {
			t.Fatalf("%v: %v %v", p, q, err)
		}
		fs := newFS(Mode{Torn: true, TornProfile: p}, 1)
		s := fs.Crash().String()
		if strings.Contains(s, "profile") != (p != TornPosix) || (p != TornPosix && !strings.HasSuffix(s, " profile="+p.String())) {
			t.Fatalf("%v: report %q", p, s)
		}
	}
	if _, err := ParseTornProfile("ext4"); err == nil {
		t.Fatal("ext4 accepted")
	}
	if s := (CrashReport{}).String(); s != "sectors kept 0/0, journal ops kept 0/0, files 0" {
		t.Fatalf("zero report %q", s)
	}
}
