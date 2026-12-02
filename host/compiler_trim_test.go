package host

import (
	"fmt"
	"io/fs"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// trimNow is the clock of every trim row (trimCacheDir takes it).
var trimNow = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

// trimTree is a cache dir as wazero and a user may leave it: two versioned
// subdirectories (this build's and another version's) with entries aa, bb
// and cc, a directory inside the first, a file beside the subdirectories and
// a file in a directory of another name. Only aa, bb and cc are entries.
type trimTree struct {
	dir     string   // the cache dir
	entries []string // aa, bb, cc: regular files directly inside a wazero-* subdir
	inner   string   // a directory inside a wazero-* subdir
	loose   string   // a file beside the subdirectories (the user's)
	nested  string   // a file in a directory of another name (the user's)
	stamp   string   // the stamp file's path
}

func makeTrimTree(t *testing.T) trimTree {
	t.Helper()
	dir := t.TempDir()
	v1 := filepath.Join(dir, "wazero-v1.12.0-"+runtime.GOARCH+"-"+runtime.GOOS)
	v2 := filepath.Join(dir, "wazero-v0.1.0-other-other")
	tr := trimTree{dir: dir, inner: filepath.Join(v1, "sub"), loose: filepath.Join(dir, "notes.txt"),
		nested: filepath.Join(dir, "other", "keep.txt"), stamp: filepath.Join(dir, cacheTrimStamp)}
	for _, d := range []string{v1, v2, filepath.Join(dir, "other"), tr.inner} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	tr.entries = []string{filepath.Join(v1, "aa"), filepath.Join(v1, "bb"), filepath.Join(v2, "cc")}
	for _, f := range append(tr.entries, tr.loose, tr.nested) {
		if err := os.WriteFile(f, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return tr
}

// setMtime sets path's mtime (and atime) to at.
func setMtime(t *testing.T, path string, at time.Time) {
	t.Helper()
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

// TestTrimCacheDir (exec-speed PR 2 row 7): an entry older than maxAge goes,
// a fresh one stays, and nothing that is not an entry moves; the stamp limits
// the walk to once a day. Every comparison has its rows at equality and on
// each side: an entry exactly maxAge old stays (strictly older goes), and a
// stamp exactly a day old lets the walk run again (a hair younger stops it).
func TestTrimCacheDir(t *testing.T) {
	old := trimNow.Add(-CacheTrimAge - time.Hour)
	fresh := trimNow
	cutoff := trimNow.Add(-CacheTrimAge)
	noStamp := time.Duration(-1)
	cases := []struct {
		name     string
		stampAge time.Duration        // the stamp's age at the call; noStamp = none
		mtimes   map[string]time.Time // entry base name -> mtime; the others are fresh
		kept     []string             // base names of the entries left
		stamped  bool                 // the stamp's mtime is trimNow after the call
		wantErr  string               // a substring of the error; "" = none
		stampDir bool                 // the stamp path is a directory (fresh)
		noDir    bool                 // the cache dir does not exist
	}{
		{"no stamp: old goes, fresh stays", noStamp, map[string]time.Time{"aa": old, "cc": old}, []string{"bb"}, true, "", false, false},
		{"trimmed an hour ago: nothing goes", time.Hour, map[string]time.Time{"aa": old, "bb": old, "cc": old}, []string{"aa", "bb", "cc"}, false, "", false, false},
		{"stamp exactly a day old: old goes", cacheTrimEvery, map[string]time.Time{"aa": old}, []string{"bb", "cc"}, true, "", false, false},
		{"stamp a nanosecond short of a day: nothing goes", cacheTrimEvery - time.Nanosecond, map[string]time.Time{"aa": old, "bb": old, "cc": old}, []string{"aa", "bb", "cc"}, false, "", false, false},
		{"stamp a day and a nanosecond old: old goes", cacheTrimEvery + time.Nanosecond, map[string]time.Time{"aa": old}, []string{"bb", "cc"}, true, "", false, false},
		{"entry exactly maxAge old stays", noStamp, map[string]time.Time{"aa": cutoff}, []string{"aa", "bb", "cc"}, true, "", false, false},
		{"entry a nanosecond past maxAge goes", noStamp, map[string]time.Time{"aa": cutoff.Add(-time.Nanosecond)}, []string{"bb", "cc"}, true, "", false, false},
		{"entry a nanosecond short of maxAge stays", noStamp, map[string]time.Time{"aa": cutoff.Add(time.Nanosecond)}, []string{"aa", "bb", "cc"}, true, "", false, false},
		{"stamp is a fresh directory: nothing goes, no error", noStamp, map[string]time.Time{"aa": old, "bb": old, "cc": old}, []string{"aa", "bb", "cc"}, false, "", true, false},
		{"no cache dir: an error", noStamp, nil, nil, false, "trim cache", false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tr := makeTrimTree(t)
			for _, e := range tr.entries {
				setMtime(t, e, fresh)
			}
			for name, at := range tc.mtimes {
				var e string
				for _, c := range tr.entries {
					if filepath.Base(c) == name {
						e = c
					}
				}
				setMtime(t, e, at)
			}
			if tc.stampAge != noStamp {
				if err := os.WriteFile(tr.stamp, nil, 0o644); err != nil {
					t.Fatal(err)
				}
				setMtime(t, tr.stamp, trimNow.Add(-tc.stampAge))
			}
			if tc.stampDir {
				if err := os.Mkdir(tr.stamp, 0o755); err != nil {
					t.Fatal(err)
				}
				setMtime(t, tr.stamp, fresh)
			}
			if tc.noDir {
				if err := os.RemoveAll(tr.dir); err != nil {
					t.Fatal(err)
				}
			}
			err := trimCacheDir(tr.dir, CacheTrimAge, CacheMaxBytes, trimNow)
			switch {
			case tc.wantErr == "" && err != nil:
				t.Fatalf("trim: %v", err)
			case tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)):
				t.Fatalf("trim error %v, want one containing %q", err, tc.wantErr)
			}
			for _, e := range tr.entries {
				if got := exists(e); got != strings.Contains(","+strings.Join(tc.kept, ",")+",", ","+filepath.Base(e)+",") {
					t.Errorf("%s after the trim: exists=%v, want the opposite", filepath.Base(e), got)
				}
			}
			for _, p := range []string{tr.inner, tr.loose, tr.nested} {
				if tc.noDir { // the row removed the whole dir itself
					break
				}
				if !exists(p) {
					t.Errorf("%s, not an entry, was removed", p)
				}
			}
			if tc.stamped {
				// The stamp's mtime is the now the trim was given.
				fi, err := os.Stat(tr.stamp)
				if err != nil || !fi.ModTime().Equal(trimNow) {
					t.Errorf("stamp after the trim: %v, %v; want mtime %v", fi, err, trimNow)
				}
			} else if tc.stampAge == noStamp && !tc.stampDir && !tc.noDir && exists(tr.stamp) {
				t.Errorf("a trim that did not run wrote the stamp")
			}
		})
	}
}

// TestTrimCacheDirOnceADay: a second trim the same day removes nothing, even
// an entry that has grown old since; a day later it goes.
func TestTrimCacheDirOnceADay(t *testing.T) {
	tr := makeTrimTree(t)
	for _, e := range tr.entries {
		setMtime(t, e, trimNow)
	}
	if err := trimCacheDir(tr.dir, CacheTrimAge, CacheMaxBytes, trimNow); err != nil {
		t.Fatal(err)
	}
	setMtime(t, tr.entries[0], trimNow.Add(-CacheTrimAge-time.Hour)) // aa grows old during the day
	if err := trimCacheDir(tr.dir, CacheTrimAge, CacheMaxBytes, trimNow.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if !exists(tr.entries[0]) {
		t.Fatalf("the second trim of the day removed %s", tr.entries[0])
	}
	if err := trimCacheDir(tr.dir, CacheTrimAge, CacheMaxBytes, trimNow.Add(cacheTrimEvery)); err != nil {
		t.Fatal(err)
	}
	if exists(tr.entries[0]) {
		t.Fatalf("a day later %s is still there", tr.entries[0])
	}
	if !exists(tr.entries[1]) || !exists(tr.loose) {
		t.Fatal("the day-later trim removed more than the old entry")
	}
}

// TestTrimCacheDirOnlyEntries (fix round 1, item 6: r1736-b1's h4 and h5
// survivors): with everything in the tree older than maxAge, the age trim
// removes the three entries and nothing else: not the (empty) directory inside
// a versioned subdirectory, not the file beside the subdirectories, and not
// the file in a directory whose name lacks the wazero- prefix.
func TestTrimCacheDirOnlyEntries(t *testing.T) {
	tr := makeTrimTree(t)
	old := trimNow.Add(-CacheTrimAge - time.Hour)
	for _, p := range append(tr.entries, tr.inner, tr.loose, tr.nested, filepath.Dir(tr.nested)) {
		setMtime(t, p, old)
	}
	if err := trimCacheDir(tr.dir, CacheTrimAge, CacheMaxBytes, trimNow); err != nil {
		t.Fatal(err)
	}
	for _, e := range tr.entries {
		if exists(e) {
			t.Errorf("old entry %s stayed", e)
		}
	}
	for _, p := range []string{tr.inner, tr.loose, tr.nested} {
		if !exists(p) {
			t.Errorf("%s is not an entry and was removed", p)
		}
	}
}

// TestTrimCacheDirSize (fix round 1, item 2(b)): after the age trim, each
// versioned subdirectory keeps its newest entries up to maxBytes in all and
// deletes the oldest (mtime, then name) above it; its newest entry stays even
// alone above the cap. Rows at cap-1, cap and cap+1 bytes; ties in mtime; an
// entry the age trim removed is not counted; the cap is per subdirectory; a
// cap below 1 is an error that removes nothing.
func TestTrimCacheDirSize(t *testing.T) {
	t0 := trimNow.Add(-3 * time.Hour)
	type ent struct {
		name string
		size int
		at   time.Time
	}
	abc := []ent{{"a", 10, t0}, {"b", 10, t0.Add(time.Hour)}, {"c", 10, t0.Add(2 * time.Hour)}}
	tied := []ent{{"c", 10, t0}, {"a", 10, t0}, {"b", 10, t0}}
	old := ent{"d", 100, trimNow.Add(-CacheTrimAge - time.Hour)}
	cases := []struct {
		name    string
		ents    []ent
		other   []ent // entries of a second versioned subdirectory
		max     int64
		kept    []string // base names left in the first subdirectory
		keptOth []string
		wantErr bool
	}{
		{"cap-1: total under the cap", abc, nil, 31, []string{"a", "b", "c"}, nil, false},
		{"cap: total at the cap", abc, nil, 30, []string{"a", "b", "c"}, nil, false},
		{"cap+1: the oldest goes", abc, nil, 29, []string{"b", "c"}, nil, false},
		{"two over: the two oldest go", abc, nil, 19, []string{"c"}, nil, false},
		{"the newest stays alone above the cap", abc, nil, 1, []string{"c"}, nil, false},
		{"equal mtimes: by name", tied, nil, 25, []string{"b", "c"}, nil, false},
		{"equal mtimes, two go: by name", tied, nil, 15, []string{"c"}, nil, false},
		{"an aged-out entry is not counted", append([]ent{old}, abc...), nil, 30, []string{"a", "b", "c"}, nil, false},
		{"the cap is per subdirectory", abc, []ent{{"x", 25, t0}}, 29, []string{"b", "c"}, []string{"x"}, false},
		{"cap 0 is an error", abc, nil, 0, []string{"a", "b", "c"}, nil, true},
		{"cap -1 is an error", abc, nil, -1, []string{"a", "b", "c"}, nil, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			sub := filepath.Join(dir, "wazero-v1.12.0-"+runtime.GOARCH+"-"+runtime.GOOS)
			oth := filepath.Join(dir, "wazero-v0.1.0-other-other")
			for _, d := range []string{filepath.Join(sub, "inner"), oth} { // inner: a directory, never an entry
				if err := os.MkdirAll(d, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			write := func(d string, es []ent) {
				for _, e := range es {
					p := filepath.Join(d, e.name)
					if err := os.WriteFile(p, make([]byte, e.size), 0o644); err != nil {
						t.Fatal(err)
					}
					setMtime(t, p, e.at)
				}
			}
			write(sub, tc.ents)
			write(oth, tc.other)
			setMtime(t, filepath.Join(sub, "inner"), t0.Add(-time.Hour)) // older than every entry: first in line if it counted
			err := trimCacheDir(dir, CacheTrimAge, tc.max, trimNow)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, want error %v", err, tc.wantErr)
			}
			left := func(d string) string {
				var names []string
				fs, _ := os.ReadDir(d)
				for _, f := range fs {
					if f.Type().IsRegular() {
						names = append(names, f.Name())
					}
				}
				return strings.Join(names, ",")
			}
			if got, want := left(sub), strings.Join(tc.kept, ","); got != want {
				t.Errorf("entries left %q, want %q", got, want)
			}
			if got, want := left(oth), strings.Join(tc.keptOth, ","); got != want {
				t.Errorf("other subdirectory's entries left %q, want %q", got, want)
			}
			if !exists(filepath.Join(sub, "inner")) {
				t.Error("the directory inside the subdirectory was removed")
			}
		})
	}
}

// trimLeftNames lists the regular files left in d, comma-separated in name
// order (a directory's own ReadDir order).
func trimLeftNames(t *testing.T, d string) string {
	t.Helper()
	fs, err := os.ReadDir(d)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, f := range fs {
		if f.Type().IsRegular() {
			names = append(names, f.Name())
		}
	}
	return strings.Join(names, ",")
}

// TestTrimCacheSizeReverseNames (fix round 3, review 3913's my-newest-by-name
// survivor): the names are in exactly the reverse of the mtime order. What
// the cap deletes is decided by the sort's mtime comparison, not by the name
// order os.ReadDir hands over: the two oldest entries go, not the two first
// by name (which are the two newest). This row is on the real path: the
// trimCacheDir call reads the directory itself.
func TestTrimCacheSizeReverseNames(t *testing.T) {
	t0 := trimNow.Add(-2 * time.Hour)
	dir := t.TempDir()
	sub := filepath.Join(dir, "wazero-v1.12.0-"+runtime.GOARCH+"-"+runtime.GOOS)
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	for i, n := range []string{"a", "b", "c", "d", "e", "f"} { // a the newest, f the oldest
		p := filepath.Join(sub, n)
		if err := os.WriteFile(p, make([]byte, 10), 0o644); err != nil {
			t.Fatal(err)
		}
		setMtime(t, p, t0.Add(time.Duration(5-i)*time.Hour))
	}
	if err := trimCacheDir(dir, CacheTrimAge, 40, trimNow); err != nil { // 60 bytes in all, cap 40: two go
		t.Fatal(err)
	}
	if got, want := trimLeftNames(t, sub), "a,b,c,d"; got != want {
		t.Errorf("entries left %q, want %q (the two oldest, e and f, go; not the two newest)", got, want)
	}
}

// TestTrimCacheSizeManyTiedShuffled (fix round 3, review 3913's my-tie-none
// survivor): 20 entries with one mtime reach trimCacheSize in an order that
// is not the name order. os.ReadDir cannot hand over such an order, so the
// "then name" half of the documented order is observable only by calling
// trimCacheSize directly; its contract does not depend on the caller's
// order. With the tiebreak dropped the input order survives the sort and the
// cap deletes the five name-last entries instead of the five name-first ones.
func TestTrimCacheSizeManyTiedShuffled(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "wazero-v1.12.0-"+runtime.GOARCH+"-"+runtime.GOOS)
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 20; i++ {
		p := filepath.Join(sub, fmt.Sprintf("n%02d", i))
		if err := os.WriteFile(p, make([]byte, 10), 0o644); err != nil {
			t.Fatal(err)
		}
		setMtime(t, p, trimNow.Add(-2*time.Hour))
	}
	ents, err := os.ReadDir(sub)
	if err != nil {
		t.Fatal(err)
	}
	es := make([]fs.FileInfo, len(ents))
	for i, e := range ents {
		if es[i], err = e.Info(); err != nil {
			t.Fatal(err)
		}
	}
	// n20 first: not the name order
	slices.Reverse(es)
	if err := trimCacheSize(sub, es, 150); err != nil { // 200 bytes in all, cap 150: five go
		t.Fatal(err)
	}
	if got, want := trimLeftNames(t, sub), "n06,n07,n08,n09,n10,n11,n12,n13,n14,n15,n16,n17,n18,n19,n20"; got != want {
		t.Errorf("entries left %q, want %q (the five name-first entries go)", got, want)
	}
}

// TestTrimCacheSizeOrderProperty (fix round 3, review 3913 BLOCKING 1): the
// cap's deletions are the ones the documented order (mtime, then name)
// gives, whatever order the entries reach trimCacheSize in and whatever the
// names are. Over 200 seeded random cases the names, the mtimes (with tie
// groups, more than 12 entries in some of them) and the sizes around the cap
// (cap-1, cap and cap+1 totals) are drawn independently, the entries reach
// trimCacheSize in a shuffled order on a real directory, and the files left
// on disk equal a reference computed from the case's own numbers alone: sort
// by (mtime, then name) and drop from the front until the total is at or
// under the cap, never the sorted-last entry (the one just written). The
// seed is logged; a failing case names it and prints its numbers, so it
// replays by hand.
func TestTrimCacheSizeOrderProperty(t *testing.T) {
	seed := uint64(time.Now().UnixNano())
	t.Logf("seed %d", seed)
	rng := rand.New(rand.NewPCG(seed, seed))
	t0 := trimNow.Add(-2 * time.Hour)
	for caseNo := 0; caseNo < 200; caseNo++ {
		n := 1 + rng.IntN(40)
		maxB := int64(1 + rng.IntN(120))
		total := maxB - 1 + int64(rng.IntN(3)) // cap-1, cap or cap+1 bytes in all
		type ent struct {
			name string
			size int64
			off  int // the mtime is t0 + off hours
		}
		es := make([]ent, n)
		used := map[string]bool{}
		for i := range es {
			for {
				nm := string(rune('a'+rng.IntN(8))) + string(rune('a'+rng.IntN(8))) + string(rune('a'+rng.IntN(8)))
				if !used[nm] {
					used[nm] = true
					es[i].name = nm
					break
				}
			}
			es[i].off = rng.IntN(n + 1)
		}
		if rng.IntN(3) == 0 { // a tie group; with n over 12 it can hold more than 12 entries
			k := 13 + rng.IntN(n)
			if k > n {
				k = n
			}
			off := rng.IntN(n + 1)
			for _, j := range rng.Perm(n)[:k] {
				es[j].off = off
			}
		}
		left := total
		for i := range es { // a random split of total over the n entries (sizes may be 0)
			if i == n-1 {
				es[i].size = left
				break
			}
			es[i].size = int64(rng.IntN(int(left) + 1))
			left -= es[i].size
		}
		dir := t.TempDir()
		sub := filepath.Join(dir, "wazero-v1.12.0-"+runtime.GOARCH+"-"+runtime.GOOS)
		if err := os.MkdirAll(sub, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, e := range es {
			p := filepath.Join(sub, e.name)
			if err := os.WriteFile(p, make([]byte, e.size), 0o644); err != nil {
				t.Fatal(err)
			}
			setMtime(t, p, t0.Add(time.Duration(e.off)*time.Hour))
		}
		ents, err := os.ReadDir(sub)
		if err != nil {
			t.Fatal(err)
		}
		infos := make([]fs.FileInfo, len(ents))
		for i, e := range ents {
			if infos[i], err = e.Info(); err != nil {
				t.Fatal(err)
			}
		}
		rng.Shuffle(len(infos), func(i, j int) { infos[i], infos[j] = infos[j], infos[i] })
		if err := trimCacheSize(sub, infos, maxB); err != nil {
			t.Fatalf("case %d (seed %d): trim: %v", caseNo, seed, err)
		}
		ref := slices.Clone(es)
		slices.SortFunc(ref, func(a, b ent) int {
			if a.off != b.off {
				return a.off - b.off
			}
			return strings.Compare(a.name, b.name)
		})
		del := 0
		for tot := total; tot > maxB && del < len(ref)-1; del++ {
			tot -= ref[del].size
		}
		names := func(m map[string]bool) string {
			var s []string
			for k := range m {
				s = append(s, k)
			}
			slices.Sort(s)
			return strings.Join(s, ",")
		}
		want := map[string]bool{}
		for _, e := range ref[del:] {
			want[e.name] = true
		}
		got := map[string]bool{}
		for _, n := range strings.Split(trimLeftNames(t, sub), ",") {
			if n != "" {
				got[n] = true
			}
		}
		if !maps.Equal(got, want) {
			t.Fatalf("case %d (seed %d): cap %d, entries (name size off) %v: kept %v, want %v",
				caseNo, seed, maxB, es, names(got), names(want))
		}
	}
}
