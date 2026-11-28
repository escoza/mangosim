package disk

import (
	"bytes"
	"testing"
)

// Ordered, PR #89 review 142 finding 1: a replacing rename persists the
// source's data as it was at rename time (ext4 auto_da_alloc flushes the
// pages dirty when rename is called, C52). Data written to the file after
// the rename follows the normal rules: here it is an append, so it lands as
// a prefix and is sometimes lost entirely. Before the fix the rename's
// commit made the post-rename append durable in every seed.
func TestTornOrderedRenameSnapshotsData(t *testing.T) {
	content := pattern(1500, 7)
	extra := pattern(1000, 3)
	whole := append(append([]byte(nil), content...), extra...)
	setup := func(seed uint64) (*FS, *Inode) {
		fs := newFS(Mode{Torn: true, TornProfile: TornOrdered}, seed)
		durableFile(t, fs, "a", []byte("old"))
		tmp := mustOpen(t, fs, "tmp", create)
		fs.WriteAt(tmp, content, 0)
		if e := fs.Rename(fs.Root(), "tmp", fs.Root(), "a"); e != OK {
			t.Fatal(e)
		}
		fs.WriteAt(tmp, extra, int64(len(content))) // unfsynced append after the rename
		return fs, tmp
	}
	// isPrefixOutcome: the rename-time data plus an in-order prefix of the
	// append.
	isPrefixOutcome := func(got []byte) bool {
		return len(got) >= len(content) && bytes.Equal(got, whole[:len(got)])
	}

	// The rename committed by a dir fsync.
	lost, full := 0, 0
	for seed := uint64(1); seed <= 100; seed++ {
		fs, _ := setup(seed)
		fs.Sync(fs.Root())
		fs.Crash()
		got := []byte(fs.Dump()["a"])
		if !isPrefixOutcome(got) {
			t.Fatalf("dir fsync, seed %d: len %d is not the rename-time data plus an append prefix", seed, len(got))
		}
		if len(got) == len(content) {
			lost++
		}
		if len(got) == len(whole) {
			full++
		}
	}
	if lost == 0 || full == 100 {
		t.Fatalf("dir fsync: post-rename append lost in %d/100 seeds, wholly durable in %d/100", lost, full)
	}

	// The rename kept (or not) by the crash's journal prefix.
	kept, keptFull := 0, 0
	for seed := uint64(1); seed <= 200; seed++ {
		fs, _ := setup(seed)
		fs.Crash()
		got := []byte(fs.Dump()["a"])
		if string(got) == "old" {
			continue
		}
		if !isPrefixOutcome(got) {
			t.Fatalf("crash, seed %d: len %d is neither old nor the rename-time data plus an append prefix", seed, len(got))
		}
		kept++
		if len(got) == len(whole) {
			keptFull++
		}
	}
	if kept == 0 || keptFull == kept {
		t.Fatalf("crash: rename kept in %d/200 seeds, post-rename append wholly durable in %d of them", kept, keptFull)
	}

	// An fsync of the file after the rename supersedes the snapshot: the
	// later commit must not roll the file back to the rename-time data.
	for seed := uint64(1); seed <= 50; seed++ {
		fs, tmp := setup(seed)
		fs.Sync(tmp)
		fs.Sync(fs.Root())
		fs.Crash()
		if got := fs.Dump()["a"]; got != string(whole) {
			t.Fatalf("fsync after rename, seed %d: len %d, want %d", seed, len(got), len(whole))
		}
	}
	// Same for a truncate after the rename, fsynced before the commit.
	for seed := uint64(1); seed <= 50; seed++ {
		fs, tmp := setup(seed)
		fs.Truncate(tmp, 10)
		fs.Sync(tmp)
		fs.Sync(fs.Root())
		fs.Crash()
		if got := fs.Dump()["a"]; got != string(content[:10]) {
			t.Fatalf("truncate+fsync after rename, seed %d: len %d, want 10", seed, len(got))
		}
	}
}

// Ordered, PR #89 review 142 finding 2: an O_TRUNC rewrite (or a truncate
// to 0 and a rewrite) persists as truncate-then-append (ALICE's "O_TRUNC
// Append -> Any op" holds on ext4-ordered, XFS and btrfs, C45,
// c45-confirm.md): after a crash the file is the old durable data or a
// prefix of the new data, never old and new bytes mixed. Before the fix a
// rewrite that grew the file tore its first sectors as overwrites of the
// old data.
func TestTornOrderedTruncRewritePrefix(t *testing.T) {
	old := pattern(1000, 0)
	for _, tc := range []struct {
		name  string
		n     int  // rewrite length
		ftrun bool // truncate(0) instead of O_TRUNC
	}{
		{"otrunc-grow", 3000, false},
		{"otrunc-shrink", 600, false},
		{"ftruncate0-grow", 3000, true},
	} {
		oldSeen, newSeen, mixed := 0, 0, 0
		for seed := uint64(1); seed <= 200; seed++ {
			fs := newFS(Mode{Torn: true, TornProfile: TornOrdered}, seed)
			f := durableFile(t, fs, "a", old)
			if tc.ftrun {
				if e := fs.Truncate(f, 0); e != OK {
					t.Fatal(e)
				}
			} else {
				f = mustOpen(t, fs, "a", OpenFlags{Trunc: true})
			}
			nw := pattern(tc.n, 5)
			fs.WriteAt(f, nw, 0)
			fs.Crash()
			got := []byte(fs.Dump()["a"])
			switch {
			case bytes.Equal(got, old):
				oldSeen++
			case len(got) <= len(nw) && bytes.Equal(got, nw[:len(got)]) && (len(got) == len(nw) || len(got)%512 == 0):
				newSeen++
			default:
				mixed++
			}
		}
		if mixed > 0 || oldSeen == 0 || newSeen == 0 {
			t.Errorf("%s: mixed old/new bytes in %d/200 seeds (old %d, new prefix %d)", tc.name, mixed, oldSeen, newSeen)
		}
	}
}
