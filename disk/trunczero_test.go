package disk

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"sort"
	"strings"
	"testing"
)

// truncZeroRow is one table entry of TestTruncateZeroImageOutcomes: a pre-crash
// history containing a truncate-to-zero of an empty file and the exact sorted
// crash-image outcome set per filesystem profile over streams 1..300.
type truncZeroRow struct {
	// name labels the operation sequence; non-empty and unique in the table.
	name string
	// build constructs the pre-crash filesystem state on fs; never nil.
	build func(t *testing.T, fs *FS)
	// want holds the sorted imageKey outcome set per FSProfile; every profile required.
	want map[FSProfile][]string
}

// imageKey encodes a crash tree as sorted "name:length:content-class" entries
// joined by "," ("none" for an empty tree).
func imageKey(tr map[string][]byte) string {
	if len(tr) == 0 {
		return "none"
	}
	names := make([]string, 0, len(tr))
	for n := range tr {
		names = append(names, n)
	}
	sort.Strings(names)
	parts := make([]string, len(names))
	for i, n := range names {
		d := tr[n]
		cls := "empty"
		if len(d) > 0 {
			cls = runs(d)
		}
		parts[i] = fmt.Sprintf("%s:%d:%s", n, len(d), cls)
	}
	return strings.Join(parts, ",")
}

// collectTruncZeroOutcomes runs build on a fresh disk of profile prof and
// crashes its CrashImage over streams 1..300, returning the sorted outcome set.
func collectTruncZeroOutcomes(t *testing.T, prof FSProfile, build func(t *testing.T, fs *FS)) []string {
	t.Helper()
	seen := map[string]struct{}{}
	for s := uint64(1); s <= 300; s++ {
		fs := newFS(Mode{FS: prof}, 1)
		build(t, fs)
		img, _ := fs.CrashImage(rand.New(rand.NewPCG(s, 7)), 0)
		img.Crash()
		seen[imageKey(crashTree(img))] = struct{}{}
	}
	got := make([]string, 0, len(seen))
	for k := range seen {
		got = append(got, k)
	}
	sort.Strings(got)
	return got
}

func truncZeroRows() []truncZeroRow {
	const pg = 4096
	openF := func(t *testing.T, fs *FS, name string) *Inode {
		t.Helper()
		return mustOpen(t, fs, name, OpenFlags{Create: true, Write: true})
	}
	return []truncZeroRow{
		{
			name: "create_trunc0",
			build: func(t *testing.T, fs *FS) {
				cellTrunc(t, fs, openF(t, fs, "f"), 0)
			},
			want: map[FSProfile][]string{
				FSPosix: {"f:0:empty", "none"},
				FSExt4:  {"f:0:empty", "none"},
				FSXFS:   {"f:0:empty", "none"},
			},
		},
		{
			name: "write_fsync_trunc0_trunc0",
			build: func(t *testing.T, fs *FS) {
				in := openF(t, fs, "f")
				cellWrite(t, fs, in, 'o', 0, pg)
				cellSync(t, fs, in)
				cellTrunc(t, fs, in, 0)
				cellTrunc(t, fs, in, 0)
			},
			want: map[FSProfile][]string{
				FSPosix: {"f:0:empty", "f:4096:o4096"},
				FSExt4:  {"f:4096:o4096"},
				FSXFS:   {"f:4096:o4096"},
			},
		},
		{
			name: "write_fsync_trunc0_fsync_trunc0",
			build: func(t *testing.T, fs *FS) {
				in := openF(t, fs, "f")
				cellWrite(t, fs, in, 'o', 0, pg)
				cellSync(t, fs, in)
				cellTrunc(t, fs, in, 0)
				cellSync(t, fs, in)
				cellTrunc(t, fs, in, 0)
			},
			want: map[FSProfile][]string{
				FSPosix: {"f:0:empty"},
				FSExt4:  {"f:0:empty"},
				FSXFS:   {"f:0:empty"},
			},
		},
		{
			name: "write_trunc0_fsync_trunc0_write",
			build: func(t *testing.T, fs *FS) {
				in := openF(t, fs, "f")
				cellWrite(t, fs, in, 'o', 0, pg)
				cellTrunc(t, fs, in, 0)
				cellSync(t, fs, in)
				cellTrunc(t, fs, in, 0)
				cellWrite(t, fs, in, 'A', 0, pg)
			},
			want: map[FSProfile][]string{
				FSPosix: {"f:0:empty", "f:4096:A4096"},
				FSExt4:  {"f:0:empty"},
				FSXFS:   {"f:0:empty"},
			},
		},
		{
			name: "grow_fsync_trunc0_trunc0_write",
			build: func(t *testing.T, fs *FS) {
				in := openF(t, fs, "f")
				cellTrunc(t, fs, in, pg)
				cellSync(t, fs, in)
				cellTrunc(t, fs, in, 0)
				cellTrunc(t, fs, in, 0)
				cellWrite(t, fs, in, 'A', 0, pg)
			},
			want: map[FSProfile][]string{
				FSPosix: {"f:0:empty", "f:4096:.4096", "f:4096:A4096"},
				FSExt4:  {"f:4096:.4096"},
				FSXFS:   {"f:4096:.4096"},
			},
		},
		{
			name: "create_trunc0_write_other_fsync",
			build: func(t *testing.T, fs *FS) {
				in := openF(t, fs, "f")
				cellTrunc(t, fs, in, 0)
				cellWrite(t, fs, in, 'A', 0, pg)
				cellSync(t, fs, openF(t, fs, "g"))
			},
			want: map[FSProfile][]string{
				FSPosix: {"f:0:empty,g:0:empty", "f:4096:A4096,g:0:empty"},
				FSExt4:  {"f:0:empty,g:0:empty"},
				FSXFS:   {"f:0:empty,g:0:empty"},
			},
		},
		{
			name: "synced_empty_trunc0_write_other_fsync",
			build: func(t *testing.T, fs *FS) {
				in := openF(t, fs, "f")
				cellWrite(t, fs, in, 'o', 0, pg)
				cellSync(t, fs, in)
				cellTrunc(t, fs, in, 0)
				cellSync(t, fs, in)
				cellTrunc(t, fs, in, 0)
				cellWrite(t, fs, in, 'A', 0, pg)
				cellSync(t, fs, openF(t, fs, "g"))
			},
			want: map[FSProfile][]string{
				FSPosix: {"f:0:empty,g:0:empty", "f:4096:A4096,g:0:empty"},
				FSExt4:  {"f:0:empty,g:0:empty"},
				FSXFS:   {"f:0:empty,g:0:empty"},
			},
		},
		{
			name: "create_trunc0_write2p_other_fsync_syncbegin",
			build: func(t *testing.T, fs *FS) {
				in := openF(t, fs, "f")
				cellTrunc(t, fs, in, 0)
				cellWrite(t, fs, in, 'A', 0, pg+512)
				cellSync(t, fs, openF(t, fs, "g"))
				fs.SyncBegin(in, 1)
			},
			want: map[FSProfile][]string{
				FSPosix: {"f:0:empty,g:0:empty", "f:4096:A4096,g:0:empty", "f:4608:A4608,g:0:empty"},
				FSExt4:  {"f:0:empty,g:0:empty", "f:4608:A4608,g:0:empty"},
				FSXFS:   {"f:0:empty,g:0:empty", "f:4608:A4608,g:0:empty"},
			},
		},
	}
}

// TestTruncateZeroImageOutcomes pins the crash-image outcome sets of sequences
// that truncate an already empty file to 0 across every FSProfile constructor
// (FSPosix, FSExt4, FSXFS) over streams 1..300. The other-fsync rows prove
// truncate's `size == 0` size-log guard is live in CrashImage outcomes: without
// it, logMark stays 0 across a later fsync, applyBase leaves truncSeq ahead of
// truncDur, and tearOrdered bypasses its !trunc guards (pulledUnmapped on ext4,
// syncOnly on ext4 and xfs).
func TestTruncateZeroImageOutcomes(t *testing.T) {
	profiles := []FSProfile{FSPosix, FSExt4, FSXFS}
	if len(profiles) != len(fsProfiles) {
		t.Fatalf("profiles covers %d of %d fsProfiles entries", len(profiles), len(fsProfiles))
	}
	for _, row := range truncZeroRows() {
		for _, prof := range profiles {
			t.Run(row.name+"/"+prof.String(), func(t *testing.T) {
				want, ok := row.want[prof]
				if !ok {
					t.Fatalf("missing want for profile %v", prof)
				}
				got := collectTruncZeroOutcomes(t, prof, row.build)
				if !slices.Equal(got, want) {
					t.Fatalf("outcomes over streams 1..300 = %q, want %q", got, want)
				}
			})
		}
	}
}
