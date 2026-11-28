// Command d2 is the real-Linux probe for grounding rows D1, D2 and P2 (see
// docs/grounding.md): it creates files in one of five variants, then
// takes a dm-log-writes mark at each elapsed time N and exits without
// unmounting. The driver (../run.sh, ../replay) replays the block log to each
// mark and records what a power loss at that mark leaves.
//
// Variants (what the guest does, with 4 KiB of 'A' as content):
//
//	newfile_fsync     create base/a, write, fsync(file); no directory fsync (nutsdb F1, D1)
//	newfile_nofsync   create base/a, write; no fsync at all (pure periodic commit, P2/D2)
//	newfile_bothfsync create base/a, write, fsync(file), fsync(base) (control)
//	newdir_fsync      mkdir nd, create nd/a, write, fsync(file) only (etcdraft 26973 shape)
//	newdir_nofsync    mkdir nd, create nd/a, write; no fsync at all
//	append_nofsync    base/a exists empty and durable; append chunk i (4 KiB of
//	                  probe.AppendByte(i)) at i s for i < probe.AppendChunks; no fsync (D3:
//	                  does an un-fsynced append persist as an in-order prefix?)
//	renameover_nofsync base/a holds 4 KiB of 'O', durable; create base/a.tmp,
//	                  write 4 KiB of 'A', close, rename over base/a; no fsync
//	                  (D7: ext4's auto_da_alloc)
//	trunc_down_part   base/a holds probe.TruncBlocks blocks of probe.TruncData,
//	                  durable; ftruncate it to probe.TruncPartSize (inside a
//	                  block); no fsync (D9: is a shrink ordered with the journal?)
//	trunc_down_block  as trunc_down_part, to probe.TruncBlockSize (a block boundary)
//	trunc_down_fsync  as trunc_down_part, then fsync(file) (control)
//	trunc_up_full     base/a holds probe.TruncUpStart bytes, durable; the
//	                  filesystem is filled until a write fails with ENOSPC (fill);
//	                  ftruncate base/a to probe.TruncUpSize, mark "truncated",
//	                  fsync(file) (D9: does a growing truncate on a full
//	                  filesystem fail with ENOSPC?)
//	spc_*             (row D10) the filesystem is filled until a write fails with
//	                  ENOSPC; the variant then pwrite()s at a chosen offset, first
//	                  with the filesystem full (phase "zero"), then, after
//	                  probe.SpcFreeLoose bytes are freed by shrinking base/fill
//	                  (phase "small"), on a second, identical file. No timed
//	                  marks: the write's returned count and errno and the fsync
//	                  after it are the measurement, not a crash state. The name-op
//	                  variants (spc_empty, spc_mkdir, spc_rename_*, spc_link,
//	                  spc_unlink) do one create, mkdir, rename, link or unlink of
//	                  empty files per phase instead of the write.
//	clean_* / the two controls
//	                  (row D21) the durable starting names are waited out past the
//	                  periodic commit (probe.ClnQuietSecs after the sync, so the
//	                  journal is empty at the setup mark), then one uncommitted
//	                  name change is made with raw syscalls next to one fsync of
//	                  an unrelated, clean inode (the controls dirty it, or drop
//	                  the fsync): does the clean fsync commit the name? The
//	                  marks are probe.ClnDoneMark right after the ops and
//	                  probe.ClnLateMark probe.ClnLateSecs later, past the next
//	                  periodic commit.
//
// Every variant from append_nofsync on makes its file durable before the setup
// mark, so every state asked about starts from it. The trunc_* variants emit
// one line per ftruncate and fsync with its result ("ok", "ENOSPC" or the
// error's text) and the file's size by fstat after it. The spc_* variants emit
// one line per statfs, pwrite and fsync the same way; their files are never
// base/a, so the replay has no state of them.
package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"go.escoza.com/mangosim/probes/linux/probe"
)

const id = "d2"

var content = bytes.Repeat([]byte{'A'}, 4096)

func main() {
	root := flag.String("dir", "", "mount point of the filesystem under test")
	variant := flag.String("variant", "", "newfile_fsync|newfile_nofsync|newfile_bothfsync|newdir_fsync|newdir_nofsync|append_nofsync|renameover_nofsync|"+
		probe.ClnFileRename+"|"+probe.ClnDirCreate+"|"+probe.ClnDirtyRename+"|"+probe.ClnNofsync+"|"+probe.ClnDirtyCreate+"|"+
		probe.TruncDownPart+"|"+probe.TruncDownBlock+"|"+probe.TruncDownFsync+"|"+probe.TruncUpFull+"|"+
		probe.SpcOverwrite+"|"+probe.SpcOverwriteMulti+"|"+probe.SpcExtend+"|"+probe.SpcCreate+"|"+probe.SpcHole+"|"+
		probe.SpcZerolen+"|"+probe.SpcTail+"|"+probe.SpcUnaligned+"|"+probe.SpcEmpty+"|"+probe.SpcMkdir+"|"+
		probe.SpcRenameOver+"|"+probe.SpcRenameNew+"|"+probe.SpcRenameFull+"|"+probe.SpcLink+"|"+probe.SpcUnlink)
	marks := flag.String("marks", "0,1,5,10,30,45", "comma-separated elapsed seconds at which to take a mark")
	markCmd := flag.String("markcmd", "", "shell command with one %s (the mark name) that logs a mark")
	flag.Parse()
	if err := run(*root, *variant, *marks, *markCmd); err != nil {
		probe.Fail(id, err)
		os.Exit(1)
	}
	probe.Done(id)
}

func run(root, variant, marks, markCmd string) error {
	if root == "" || markCmd == "" {
		return fmt.Errorf("-dir and -markcmd are required")
	}
	var secs []int
	for _, s := range strings.Split(marks, ",") {
		n, err := strconv.Atoi(s)
		if err != nil || n < 0 {
			return fmt.Errorf("bad mark %q", s)
		}
		secs = append(secs, n)
	}
	if probe.IsSpc(variant) {
		secs = nil // row D10 makes no power-loss claim: no timed marks, so no crash states
	}
	if probe.IsCln(variant) {
		secs = nil // row D21 marks by meaning (done, late), not at fixed elapsed seconds
	}
	mark := func(name string) error {
		out, err := exec.Command("sh", "-c", fmt.Sprintf(markCmd, name)).CombinedOutput()
		if err != nil {
			return fmt.Errorf("mark %s: %v: %s", name, err, out)
		}
		return nil
	}
	// Setup: a durable base directory, then a mark; every state we ask about is after it.
	base := filepath.Join(root, "base")
	if err := os.Mkdir(base, 0o755); err != nil {
		return err
	}
	if err := prepare(base, variant); err != nil {
		return err
	}
	if out, err := exec.Command("sync", "-f", root).CombinedOutput(); err != nil {
		return fmt.Errorf("sync -f: %v: %s", err, out)
	}
	if probe.IsCln(variant) {
		// Row D17 asks what a clean fsync carries, so the ops must start from an
		// empty journal: wait out the periodic commit (ext4 5 s, XFS 30 s) the
		// sync left running.
		time.Sleep(probe.ClnQuietSecs * time.Second)
	}
	if err := mark("setup"); err != nil {
		return err
	}
	t0 := time.Now()
	done := make(chan error, 1) // the variant's ops; the append runs alongside the marks
	if variant == "append_nofsync" {
		go func() { done <- appendChunks(filepath.Join(base, "a"), t0) }()
	} else if probe.IsTrunc(variant) {
		if err := truncate(base, variant, mark); err != nil {
			return err
		}
		done <- nil
	} else if probe.IsCln(variant) {
		if err := clnOps(base, variant, t0, mark); err != nil {
			return err
		}
		done <- nil
	} else if probe.IsSpc(variant) {
		if err := spaceFull(base, variant); err != nil {
			return err
		}
		done <- nil
	} else if err := doVariant(root, base, variant); err != nil {
		return err
	} else {
		done <- nil
	}
	for _, n := range secs {
		if d := time.Until(t0.Add(time.Duration(n) * time.Second)); d > 0 {
			time.Sleep(d)
		}
		name := fmt.Sprintf("n%d", n)
		if err := mark(name); err != nil {
			return err
		}
		probe.Emit(id, "variant", variant, "mark", name, "n_s", n, "elapsed_ms", time.Since(t0).Milliseconds())
	}
	return <-done
}

// prepare makes the durable starting file of the append and rename variants
// (the caller's sync -f and setup mark follow).
func prepare(base, variant string) error {
	if probe.IsSpc(variant) {
		if err := prepareSpc(base, variant); err != nil {
			return err
		}
		falloc, writes, syncErr, err := fill(base)
		if err != nil {
			return fmt.Errorf("fill: %w", err)
		}
		probe.Emit(id, "variant", variant, "op", "fill", "fallocated", falloc, "writes", writes, "fsync", syncErr)
		return nil
	}
	var b []byte
	switch variant {
	case "append_nofsync":
	case probe.ClnFileRename, probe.ClnDirCreate, probe.ClnDirtyRename, probe.ClnNofsync, probe.ClnDirtyCreate:
		return prepareCln(base, variant)
	case "renameover_nofsync":
		b = bytes.Repeat([]byte{'O'}, 4096)
	default:
		if !probe.IsTrunc(variant) {
			return nil
		}
		from, _ := probe.TruncSizes(variant)
		b = probe.TruncData()[:from]
	}
	if err := os.WriteFile(filepath.Join(base, "a"), b, 0o644); err != nil || variant != probe.TruncUpFull {
		return err
	}
	falloc, writes, syncErr, err := fill(base)
	if err != nil {
		return fmt.Errorf("fill: %w", err)
	}
	probe.Emit(id, "variant", variant, "op", "fill", "fallocated", falloc, "writes", writes, "fsync", syncErr)
	return nil
}

// prepareSpc makes the durable files the spc_* variants (row D10) write after the fill: pre, a
// 4-block file of 'O' (spc_overwrite, spc_overwrite_multi), xa and xb, 1-block files of 'O'
// (spc_extend), h1 and h2, SpcHoleSize-byte sparse files (spc_hole), za and zb, 1-block files
// of 'O' (spc_zerolen), ta and tb, SpcTailSize-byte files of 'O' (spc_tail; the last block is
// partly filled), ua and ub, SpcUnalignedOff-byte files of 'O' (spc_unaligned). Each is
// fsynced; the fill, sync -f and the setup mark follow, so every phase starts from durable
// files on a full filesystem.
func prepareSpc(base, variant string) error {
	// mk creates name with size bytes of 'O', or as a sparse file of size, and fsyncs it.
	mk := func(name string, size int64, sparse bool) error {
		f, err := os.OpenFile(filepath.Join(base, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err != nil {
			return err
		}
		defer f.Close()
		if sparse {
			return errors.Join(f.Truncate(size), f.Sync())
		}
		if _, err := f.Write(bytes.Repeat([]byte{'O'}, int(size))); err != nil {
			return err
		}
		return f.Sync()
	}
	switch variant {
	case probe.SpcOverwrite, probe.SpcOverwriteMulti:
		return mk("pre", probe.SpcOverwriteSize, false)
	case probe.SpcExtend:
		if err := mk("xa", 4096, false); err != nil {
			return err
		}
		return mk("xb", 4096, false)
	case probe.SpcHole:
		if err := mk("h1", probe.SpcHoleSize, true); err != nil {
			return err
		}
		return mk("h2", probe.SpcHoleSize, true)
	case probe.SpcZerolen:
		if err := mk("za", probe.SpcZerolenSize, false); err != nil {
			return err
		}
		return mk("zb", probe.SpcZerolenSize, false)
	case probe.SpcTail:
		if err := mk("ta", probe.SpcTailSize, false); err != nil {
			return err
		}
		return mk("tb", probe.SpcTailSize, false)
	case probe.SpcUnaligned:
		if err := mk("ua", probe.SpcUnalignedOff, false); err != nil {
			return err
		}
		return mk("ub", probe.SpcUnalignedOff, false)
	case probe.SpcCreate, probe.SpcEmpty, probe.SpcMkdir:
		return nil // the variant's files are created (and may fail to) in the ops
	case probe.SpcRenameOver:
		return mkEmpty(base, "os1", "od1", "os2", "od2")
	case probe.SpcRenameNew:
		return mkEmpty(base, "ns1", "ns2")
	case probe.SpcLink:
		return mkEmpty(base, "lk1", "lk2")
	case probe.SpcUnlink:
		return mkEmpty(base, "ul1", "ul2")
	case probe.SpcRenameFull:
		if err := mkEmpty(base, "fs1", "fs2"); err != nil {
			return err
		}
		return mkFullDirs(base, "fd1", "fd2")
	}
	return fmt.Errorf("unknown spc variant %q", variant)
}

// mkEmpty creates each name in base as an empty file and fsyncs it (the name-op variants' sources
// and targets: empty, so a rename over one or an unlink frees no data block).
func mkEmpty(base string, names ...string) error {
	for _, n := range names {
		f, err := os.OpenFile(filepath.Join(base, n), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err != nil {
			return err
		}
		err = f.Sync()
		f.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

// longName is entry i of a full directory: probe.SpcLongName bytes, unique by its prefix.
func longName(i int) string {
	p := fmt.Sprintf("%04d", i)
	return p + strings.Repeat("x", probe.SpcLongName-len(p))
}

// mkFullDirs makes each dir in base a directory whose one block is full: it first counts, in a
// scratch directory it then removes, how many probe.SpcLongName-byte names it takes until the
// directory grows past probe.SpcDirSize (k), then gives each dir k-1 of them, so one more such
// name needs a new directory block (ext4) or a block-to-leaf conversion (XFS). Each dir's entry
// count and size (by stat, which must be probe.SpcDirSize) is emitted as op dirfill.
func mkFullDirs(base string, dirs ...string) error {
	scratch := filepath.Join(base, "fdprobe")
	if err := os.Mkdir(scratch, 0o755); err != nil {
		return err
	}
	k := 0
	for i := 1; k == 0; i++ {
		if i > 4096 {
			return fmt.Errorf("fdprobe: still %d bytes after %d names", probe.SpcDirSize, i-1)
		}
		f, err := os.Create(filepath.Join(scratch, longName(i)))
		if err != nil {
			return err
		}
		f.Close()
		st, err := os.Stat(scratch)
		if err != nil {
			return err
		}
		if st.Size() > probe.SpcDirSize {
			k = i
		}
	}
	if err := os.RemoveAll(scratch); err != nil {
		return err
	}
	for _, d := range dirs {
		p := filepath.Join(base, d)
		if err := os.Mkdir(p, 0o755); err != nil {
			return err
		}
		for i := 1; i < k; i++ {
			f, err := os.Create(filepath.Join(p, longName(i)))
			if err != nil {
				return err
			}
			f.Close()
		}
		st, err := os.Stat(p)
		if err != nil {
			return err
		}
		probe.Emit(id, "variant", probe.SpcRenameFull, "op", "dirfill", "file", d, "n", k-1, "size", st.Size())
		if st.Size() != probe.SpcDirSize {
			return fmt.Errorf("%s: size %d with %d names, want %d", d, st.Size(), k-1, probe.SpcDirSize)
		}
	}
	return nil
}

// truncate is the trunc_* variants' ops after the setup mark: ftruncate base/a to the
// variant's size, then for trunc_up_full the mark "truncated", then an fsync for
// trunc_down_fsync and trunc_up_full. Each op's result is emitted; a failed growing truncate
// or its fsync is the observation, so only trunc_down_*'s failures are errors.
func truncate(base, variant string, mark func(string) error) error {
	_, to := probe.TruncSizes(variant)
	f, err := os.OpenFile(filepath.Join(base, "a"), os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	te := f.Truncate(int64(to))
	probe.Emit(id, "variant", variant, "op", "ftruncate", "to", to, "err", errName(te), "size", statSize(f))
	if variant == probe.TruncUpFull {
		if err := mark("truncated"); err != nil {
			return err
		}
	}
	var se error
	if variant == probe.TruncDownFsync || variant == probe.TruncUpFull {
		se = f.Sync()
		probe.Emit(id, "variant", variant, "op", "fsync", "err", errName(se), "size", statSize(f))
	}
	if variant == probe.TruncUpFull {
		return nil
	}
	return errors.Join(te, se)
}

// errName is an op's result as the trunc_* lines record it: "ok", "ENOSPC" or the error's text.
func errName(err error) string {
	var e syscall.Errno
	switch {
	case err == nil:
		return "ok"
	case errors.As(err, &e) && e == syscall.ENOSPC:
		return "ENOSPC"
	}
	return err.Error()
}

// statSize is f's size by fstat, -1 if that fails.
func statSize(f *os.File) int64 {
	st, err := f.Stat()
	if err != nil {
		return -1
	}
	return st.Size()
}

// appendChunks appends chunk i at t0 + i s, with no fsync.
func appendChunks(path string, t0 time.Time) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	for i := 0; i < probe.AppendChunks; i++ {
		if d := time.Until(t0.Add(time.Duration(i) * time.Second)); d > 0 {
			time.Sleep(d)
		}
		if _, err := f.Write(bytes.Repeat([]byte{probe.AppendByte(i)}, 4096)); err != nil {
			return err
		}
	}
	return nil
}

func doVariant(root, base, variant string) error {
	dir := base
	if strings.HasPrefix(variant, "newdir") {
		dir = filepath.Join(root, "nd")
		if err := os.Mkdir(dir, 0o755); err != nil {
			return err
		}
	}
	if variant == "renameover_nofsync" {
		if err := os.WriteFile(filepath.Join(base, "a.tmp"), content, 0o644); err != nil {
			return err
		}
		return os.Rename(filepath.Join(base, "a.tmp"), filepath.Join(base, "a"))
	}
	f, err := os.OpenFile(filepath.Join(dir, "a"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := f.Write(content); err != nil {
		return err
	}
	switch variant {
	case "newfile_nofsync", "newdir_nofsync":
	case "newfile_fsync", "newdir_fsync":
		return f.Sync()
	case "newfile_bothfsync":
		if err := f.Sync(); err != nil {
			return err
		}
		d, err := os.Open(dir)
		if err != nil {
			return err
		}
		defer d.Close()
		return d.Sync()
	default:
		return fmt.Errorf("unknown variant %q", variant)
	}
	return nil
}
