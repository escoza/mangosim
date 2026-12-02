package disk

import (
	"bytes"
	"errors"
	"math/rand/v2"
	"reflect"
	"sort"
	"strings"
	"testing"
)

// walkEntry is one call of Walk.
type walkEntry struct {
	// kind is "D" for a directory and "F" for a regular file.
	kind string
	// path is the components Walk passed, joined by "/".
	path string
	// data is a copy of what Walk passed; nil for a directory.
	data []byte
}

// walkAll runs Walk to the end and returns its calls in order, with the
// path slice of each call as Walk passed it: a backing array Walk reused
// shows once the walk is over.
func walkAll(t *testing.T, fs *FS) (entries []walkEntry, paths [][]string) {
	t.Helper()
	err := fs.Walk(func(path []string, dir bool, data []byte) error {
		kind := "F"
		if dir {
			kind = "D"
		}
		if len(path) == 0 {
			t.Errorf("Walk passed an empty path")
		}
		entries = append(entries, walkEntry{kind, strings.Join(path, "/"), append([]byte(nil), data...)})
		paths = append(paths, path)
		return nil
	})
	if err != nil {
		t.Fatalf("Walk: %v", err)
	}
	return entries, paths
}

// walkLines is entries as "D a/b" lines, the form an order is compared in.
func walkLines(entries []walkEntry) []string {
	out := make([]string, len(entries))
	for i, e := range entries {
		out[i] = e.kind + " " + e.path
	}
	return out
}

// walkFaultMode makes every op draw and, without a plan, fail: a Walk that
// read the device (ReadAt), drew or ticked shows against an equally seeded
// copy (walkCopy).
var walkFaultMode = Mode{EIOProb: 1, ENOSPCProb: 1, Torn: true, FS: FSExt4}

// walkPlanOK is a Hook that returns every drawn fault as OK, so a setup
// lands its ops with every draw made.
func walkPlanOK(Errno, bool, bool) Errno { return OK }

// walkCopy returns a copy of fs whose stream starts at the same draw as
// every other walkCopy of fs, so a draw on one shows against the other.
// Clone copies no Clock: the copy gets fs's.
func walkCopy(fs *FS) *FS {
	c, _ := fs.Clone(rand.New(rand.NewPCG(1, 9)))
	c.Clock = fs.Clock
	return c
}

// walkSameState reports whether a and b hold the same model state, by way
// of one more copy of each (made alike, so a nil and an empty page cache
// are spelled the same way, and the stream, Clock and Hook a walk shares
// legitimately are left out).
func walkSameState(a, b *FS) bool {
	ca, _ := a.Clone(nil)
	cb, _ := b.Clone(nil)
	return reflect.DeepEqual(ca, cb)
}

// Order and bytes: sorted, a directory before its entries, the bytes equal
// to Dump's (the page cache, an unsynced write included), a hole at its
// full size, and a path slice of its own per call. The entries of each
// directory are created in no sorted order, so a walk of the entry map as
// it iterates (a random order per run) passes only by chance.
func TestWalkOrderAndBytes(t *testing.T) {
	fs := newFS(Mode{}, 1)
	r := fs.Root()
	mkdir := func(p string) {
		t.Helper()
		if e := fs.Mkdir(r, p); e != OK {
			t.Fatalf("mkdir %s: %v", p, e)
		}
	}
	put := func(p, s string) {
		t.Helper()
		if _, e := fs.WriteAt(mustOpen(t, fs, p, create), []byte(s), 0); e != OK {
			t.Fatalf("write %s: %v", p, e)
		}
	}
	// The root's eight entries, created as z, d, m, a.b, k, A, e, -. z is
	// never fsynced (the page cache, not the durable bytes), d an empty
	// file and m an empty directory.
	put("z", "last")
	mustOpen(t, fs, "d", create)
	mkdir("m")
	put("a.b", "dot")
	k := mustOpen(t, fs, "k", create)
	if _, e := fs.WriteAt(k, []byte("xy"), 0); e != OK {
		t.Fatalf("write k: %v", e)
	}
	if e := fs.Truncate(k, 8192); e != OK { // a truncate-grown hole
		t.Fatalf("truncate k: %v", e)
	}
	mkdir("A")
	mkdir("e")
	put("-", "dash")
	put("e/w", "ew")
	put("e/y", "ey")
	mkdir("e/x")
	put("A/b", "Ab")
	mkdir("A/a")
	put("A/a/c", "Aac")
	mkdir("A/a/d") // two entries at depth 4: a path slice with spare capacity is reused
	put("A/a/d/p", "dp")
	put("A/a/d/q", "dq")

	entries, paths := walkAll(t, fs)
	want := []string{"F -", "D A", "D A/a", "F A/a/c", "D A/a/d", "F A/a/d/p", "F A/a/d/q", "F A/b", "F a.b", "F d", "D e", "F e/w", "D e/x", "F e/y", "F k", "D m", "F z"}
	if got := walkLines(entries); !reflect.DeepEqual(got, want) {
		t.Fatalf("walk order:\n got %q\nwant %q", got, want)
	}
	for i, p := range paths { // each kept path still reads as it was passed
		if s := strings.Join(p, "/"); s != entries[i].path {
			t.Fatalf("call %d's path slice now reads %q; want %q (a slice per call)", i, s, entries[i].path)
		}
	}
	dump := fs.Dump()
	seen := map[string]bool{}
	for _, e := range entries {
		if e.kind == "D" {
			if e.data != nil {
				t.Fatalf("%s: a directory's data is %q, want nil", e.path, e.data)
			}
			if _, ok := dump[e.path+"/"]; !ok {
				t.Fatalf("%s: no such directory in Dump", e.path)
			}
			seen[e.path+"/"] = true
			continue
		}
		if string(e.data) != dump[e.path] {
			t.Fatalf("%s: Walk gives %q, Dump %q", e.path, e.data, dump[e.path])
		}
		seen[e.path] = true
	}
	for p := range dump {
		if !seen[p] {
			t.Fatalf("Dump entry %q not walked", p)
		}
	}
	hole := entries[14].data // k
	if len(hole) != 8192 || string(hole[:2]) != "xy" || !bytes.Equal(hole[2:], make([]byte, 8190)) {
		t.Fatalf("k: %d bytes, %q...; want \"xy\" then zeros up to 8192", len(hole), hole[:min(16, len(hole))])
	}
}

// Walk draws nothing, ticks nothing and marks nothing: with every fault
// certain (so every op draws), two copies of a disk whose writeback and
// commit timers are due, walked one, keep the same state, the same Stats,
// the same next draw and the same Dump.
func TestWalkDrawsNothing(t *testing.T) {
	orig := newFS(walkFaultMode, 1)
	orig.Hook = walkPlanOK
	now := int64(0)
	orig.Clock = func() int64 { return now }
	if e := orig.Mkdir(orig.Root(), "d"); e != OK {
		t.Fatalf("mkdir d: %v", e)
	}
	w := mustOpen(t, orig, "d/w", create)
	if _, e := orig.WriteAt(w, []byte("dirty"), 0); e != OK { // never fsynced: a writeback and a commit pending
		t.Fatalf("write d/w: %v", e)
	}
	s := mustOpen(t, orig, "d/s", create)
	if _, e := orig.WriteAt(s, []byte("synced"), 0); e != OK {
		t.Fatalf("write d/s: %v", e)
	}
	orig.Fsync(s)
	orig.Fsync(orig.Root())
	mustOpen(t, orig, "c", create) // an empty file
	fs, twin := walkCopy(orig), walkCopy(orig)
	if fs.due == 0 {
		t.Fatalf("the test needs a pending timer: due is 0")
	}
	now = 1 << 50 // every timer due: a tick would land the writeback and the commit
	before := fs.Stats
	entries, _ := walkAll(t, fs)
	if got := walkLines(entries); !reflect.DeepEqual(got, []string{"F c", "D d", "F d/s", "F d/w"}) {
		t.Fatalf("walk: %q", got)
	}
	if string(entries[3].data) != "dirty" {
		t.Fatalf("d/w: Walk gives %q, want the unsynced page cache \"dirty\"", entries[2].data)
	}
	if fs.Stats != before {
		t.Fatalf("Stats moved: %+v -> %+v", before, fs.Stats)
	}
	if !walkSameState(fs, twin) {
		t.Fatalf("Walk changed the disk: its state differs from the unwalked copy's")
	}
	if a, b := fs.Rng().Uint64(), twin.Rng().Uint64(); a != b {
		t.Fatalf("Walk drew from the stream: the next draws are %d and %d", a, b)
	}
	if d, td := fs.Dump(), twin.Dump(); !reflect.DeepEqual(d, td) {
		t.Fatalf("Dump differs: %q vs %q", d, td)
	}
}

// Before Walk, the only way to read a file from outside was ReadAt, which
// reads the device: on a file a crash left uncached, under a certain EIO it
// fails and has drawn, while Walk returns the stored bytes, draws nothing
// and marks nothing cached (a read after the walk still fails).
func TestWalkVersusReadAt(t *testing.T) {
	orig := newFS(walkFaultMode, 1)
	orig.Hook = walkPlanOK
	a := mustOpen(t, orig, "a", create)
	if _, e := orig.WriteAt(a, []byte("survived"), 0); e != OK {
		t.Fatalf("write a: %v", e)
	}
	orig.Fsync(a)
	orig.Fsync(orig.Root())
	orig.Crash() // the page cache is emptied
	if got := orig.Dump()["a"]; got != "survived" {
		t.Fatalf("premise: a survived the crash as %q", got)
	}
	fs, twin, fresh := walkCopy(orig), walkCopy(orig), walkCopy(orig)
	// first and second are the next two draws of an untouched copy's stream.
	first := fresh.Rng().Uint64()
	second := fresh.Rng().Uint64()
	in := fs.inodes[fs.Root().ents["a"]]
	if fs.cached(in, 0, int64(len(in.data))) {
		t.Fatalf("premise: a is cached after the crash")
	}
	n, e := fs.ReadAt(in, make([]byte, 16), 0)
	if n != 0 || e != EIO {
		t.Fatalf("ReadAt on the uncached file = %d, %v; want 0, EIO", n, e)
	}
	if fs.Stats.EIOs != 1 {
		t.Fatalf("EIOs = %d, want 1", fs.Stats.EIOs)
	}
	if x := fs.Rng().Uint64(); x != second {
		t.Fatalf("ReadAt did not move the stream by one draw: next draw %d, want the second of the stream %d", x, second)
	}
	entries, _ := walkAll(t, twin)
	if got := walkLines(entries); !reflect.DeepEqual(got, []string{"F a"}) {
		t.Fatalf("walk: %q", got)
	}
	if string(entries[0].data) != "survived" {
		t.Fatalf("Walk gives %q, want the stored bytes \"survived\"", entries[0].data)
	}
	tin := twin.inodes[twin.Root().ents["a"]]
	if twin.cached(tin, 0, int64(len(tin.data))) {
		t.Fatalf("Walk marked a cached")
	}
	if x := twin.Rng().Uint64(); x != first {
		t.Fatalf("Walk drew from the stream: next draw %d, want the first of the stream %d", x, first)
	}
	if !walkSameState(twin, fresh) {
		t.Fatalf("Walk changed the disk: its state differs from the unwalked copy's")
	}
}

// After a crash the page cache is the durable state: an fsynced write then
// an unsynced overwrite walks as the fsynced bytes, under both profiles.
func TestWalkAfterCrashIsDurable(t *testing.T) {
	for _, m := range []Mode{{}, {FS: FSExt4}} {
		fs := newFS(m, 1)
		f := mustOpen(t, fs, "a", create)
		if _, e := fs.WriteAt(f, []byte("durable"), 0); e != OK {
			t.Fatalf("fs %v: write: %v", m.FS, e)
		}
		fs.Fsync(f)
		fs.Fsync(fs.Root())
		if _, e := fs.WriteAt(f, []byte("-volatile"), 7); e != OK { // unsynced overwrite
			t.Fatalf("fs %v: overwrite: %v", m.FS, e)
		}
		fs.Crash()
		entries, _ := walkAll(t, fs)
		if got := walkLines(entries); !reflect.DeepEqual(got, []string{"F a"}) {
			t.Fatalf("fs %v: walk: %q", m.FS, got)
		}
		if string(entries[0].data) != "durable" {
			t.Fatalf("fs %v: Walk gives %q, want the fsynced bytes \"durable\"", m.FS, entries[0].data)
		}
		in := fs.inodes[fs.Root().ents["a"]]
		if !bytes.Equal(in.data, in.dur) {
			t.Fatalf("fs %v: premise: the page cache is not the durable state after the crash", m.FS)
		}
	}
}

// Walk stops at fn's first error, returns it and goes no further: at the
// first entry, at a directory (no descent), inside a nested directory and
// at the last entry; with no error it returns nil after every entry.
func TestWalkStopsOnError(t *testing.T) {
	stop := errors.New("stop")
	all := []string{"a", "b", "b/x", "b/y", "z"}
	// at is the entry fn fails at ("" for none); seen is what fn is
	// called with, in order.
	rows := []struct {
		name string
		at   string
		seen []string
	}{
		{"first entry", "a", all[:1]},
		{"directory: no descent", "b", all[:2]},
		{"nested entry", "b/y", all[:4]},
		{"last entry", "z", all},
		{"no error", "", all},
	}
	for _, r := range rows {
		fs := newFS(Mode{}, 1)
		mustOpen(t, fs, "a", create)
		for _, d := range []string{"b", "b/x"} {
			if e := fs.Mkdir(fs.Root(), d); e != OK {
				t.Fatalf("%s: mkdir %s: %v", r.name, d, e)
			}
		}
		mustOpen(t, fs, "b/y", create)
		mustOpen(t, fs, "z", create)
		var seen []string
		err := fs.Walk(func(path []string, dir bool, data []byte) error {
			p := strings.Join(path, "/")
			seen = append(seen, p)
			if p == r.at {
				return stop
			}
			return nil
		})
		if r.at == "" && err != nil {
			t.Fatalf("%s: Walk = %v, want nil", r.name, err)
		}
		if r.at != "" && !errors.Is(err, stop) {
			t.Fatalf("%s: Walk = %v, want stop", r.name, err)
		}
		if !reflect.DeepEqual(seen, r.seen) {
			t.Fatalf("%s: fn saw %q, want %q", r.name, seen, r.seen)
		}
	}
}

// walkHostileNames are entry names the model stores as they are (a NUL, a
// newline, a backslash, 300 bytes, invalid UTF-8, a leading dash), so a
// Walk hands them to its caller, who has to handle them. ".." it refuses.
var walkHostileNames = []string{"a\x00b", "a\nb", "a\\b", strings.Repeat("n", 300), "\xff\xfe", "-rf"}

func TestWalkNamesTheModelHolds(t *testing.T) {
	fs := newFS(Mode{}, 1)
	for _, n := range walkHostileNames {
		mustOpen(t, fs, n, create)
	}
	if e := fs.Mkdir(fs.Root(), "dir"); e != OK {
		t.Fatalf("mkdir dir: %v", e)
	}
	for _, p := range []string{"..", "dir/../x"} {
		if _, e := fs.Open(fs.Root(), p, create); e != EPERM {
			t.Fatalf("open %q = %v, want EPERM", p, e)
		}
	}
	if e := fs.Mkdir(fs.Root(), ".."); e != EPERM {
		t.Fatalf("mkdir .. = %v, want EPERM", e)
	}
	entries, _ := walkAll(t, fs)
	want := append([]string(nil), walkHostileNames...)
	want = append(want, "dir") // the refused names left nothing behind
	sort.Strings(want)
	var got []string
	for _, e := range entries {
		if e.path == "dir" {
			if e.kind != "D" {
				t.Fatalf("dir: kind %s, want D", e.kind)
			}
		} else if e.kind != "F" || len(e.data) != 0 {
			t.Fatalf("%q: kind %s, %d bytes; want an empty file", e.path, e.kind, len(e.data))
		}
		got = append(got, e.path)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("walked %q, want %q", got, want)
	}
}
