package disk

import (
	"fmt"
	"strings"
	"testing"
)

// A torn crash (Mode.Torn) keeps what was in flight at the power loss: a
// prefix of the journal and some dirty sectors. While the filesystem is
// read-only (ext4's aborted journal) or shut down (XFS forced shutdown) it
// issues no I/O, so nothing un-synced can be in flight, and a write onto a
// bad range fails, so that sector's new data cannot reach the medium
// (a review finding). Before the fix
// Crash cleared the state first and then tore as usual, so the new data and
// the new name survived in about half the seeds, on every profile.

// tornDeadCase is one fault state set at 1 s before a torn crash at 31 s.
type tornDeadCase struct {
	name string
	set  func(fs *FS, f *Inode)
	dead bool // no journal op may survive either
}

var tornDeadCases = []tornDeadCase{
	{"readonly", func(fs *FS, _ *Inode) { fs.SetReadonly(true) }, true},
	{"shutdown", func(fs *FS, _ *Inode) { fs.SetShutdown(true) }, true},
	{"badrange", func(fs *FS, f *Inode) { fs.AddBadRange(f, 0, 0) }, false},
}

// tornDeadRun: f is durable "old!" and rewritten "new!" at 0 s, a is
// durable empty and appended 8 KiB, o is durable 1 KiB of 'o' whose first
// sector is overwritten with 'n' and which grows by a sector (so
// TornOrdered tears it, and its first sector is an overwrite), g is a new
// file "data"; none is fsynced. The state is set at 1 s (for a bad range:
// all of f and a, o's first sector), then a torn power loss at 31 s. It
// returns the problems seen.
func tornDeadRun(t *testing.T, m Mode, c tornDeadCase, seed uint64) []string {
	t.Helper()
	var now int64
	fs := newFS(m, seed)
	fs.Clock = func() int64 { return now }
	f := durable(t, fs, "f", "old!")
	a := durable(t, fs, "a", "")
	if _, e := fs.WriteAt(f, []byte("new!"), 0); e != OK {
		t.Fatal(e)
	}
	if _, e := fs.WriteAt(a, []byte(strings.Repeat("A", 8192)), 0); e != OK {
		t.Fatal(e)
	}
	o := durable(t, fs, "o", strings.Repeat("o", 1024))
	if _, e := fs.WriteAt(o, []byte(strings.Repeat("n", 512)), 0); e != OK {
		t.Fatal(e)
	}
	if _, e := fs.WriteAt(o, []byte(strings.Repeat("p", 512)), 1024); e != OK {
		t.Fatal(e)
	}
	put(t, fs, "g", "data")
	now = 1 * sec
	c.set(fs, f)
	if c.name == "badrange" {
		fs.AddBadRange(a, 0, 0)
		fs.AddBadRange(o, 0, 512)
	}
	now = 31 * sec
	fs.Crash()
	var bad []string
	if string(f.dur) != "old!" {
		bad = append(bad, fmt.Sprintf("f durable %q", f.dur))
	}
	if strings.Contains(string(a.dur), strings.Repeat("A", 64)) { // TornWriteback's garbage may hold a stray 'A'
		bad = append(bad, fmt.Sprintf("a durable %d bytes with appended data", len(a.dur)))
	}
	if strings.Contains(string(o.dur), strings.Repeat("n", 64)) {
		bad = append(bad, "o durable with its overwritten first sector")
	}
	if _, ok := fs.Root().durEnts["g"]; ok && c.dead {
		bad = append(bad, "g's name committed")
	}
	return bad
}

func TestTornCrashDeadOrBad(t *testing.T) {
	for _, p := range []FSProfile{FSPosix, FSExt4, FSXFS} {
		for _, tp := range []TornProfileMode{TornPosix, TornOrdered, TornWriteback} {
			for _, c := range tornDeadCases {
				t.Run(fmt.Sprintf("%v/%v/%s", p, tp, c.name), func(t *testing.T) {
					m := Mode{FS: p, Torn: true, TornProfile: tp}
					n := 0
					var first []string
					for seed := uint64(1); seed <= 100; seed++ {
						if b := tornDeadRun(t, m, c, seed); len(b) > 0 {
							if n == 0 {
								first = b
							}
							n++
						}
					}
					if n > 0 {
						t.Errorf("%d of 100 seeds wrote un-synced state while %s; first: %v", n, c.name, first)
					}
				})
			}
		}
	}
}

// The fix is only for a dead or bad state: with none set, a torn crash
// still keeps new data and new names in some seeds (a too-broad fix that
// made every torn crash plain would pass TestTornCrashDeadOrBad).
func TestTornCrashLiveStillTears(t *testing.T) {
	none := tornDeadCase{"none", func(*FS, *Inode) {}, true}
	for _, p := range []FSProfile{FSPosix, FSExt4, FSXFS} {
		hit := map[string]bool{}
		for seed := uint64(1); seed <= 100; seed++ {
			for _, b := range tornDeadRun(t, Mode{FS: p, Torn: true, TornProfile: TornOrdered}, none, seed) {
				hit[strings.Fields(b)[0]] = true
			}
		}
		for _, w := range []string{"f", "a", "o", "g's"} {
			if !hit[w] {
				t.Errorf("-fs %v: a live torn crash never kept %s's un-synced state", p, w)
			}
		}
	}
}
