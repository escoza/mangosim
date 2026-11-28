//go:build linux

package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"go.escoza.com/mangosim/probes/linux/probe"
)

// spaceFull is the spc_* variants' ops (row D10), after the setup mark, on the filesystem fill
// left full. Phase zero: statfs, then the variant's write on its first file with the pwrite's
// returned count, errno and the file's size by fstat after it, then fsync. Then
// probe.SpcFreeLoose bytes are freed by shrinking base/fill, statfs again, and the same write
// runs on the second, identical file (phase small). base/fill is fully fallocated, so the
// shrink frees exactly two filesystem blocks; nothing else runs between the phases, and a
// write with no free space allocates nothing, so the free-block count rises by exactly 2.
func spaceFull(base, variant string) error {
	if err := space(base, variant, probe.SpcZero); err != nil {
		return err
	}
	if err := spcOps(base, variant, probe.SpcZero); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(base, "fill"), os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	to := st.Size() - probe.SpcFreeLoose
	te := f.Truncate(to)
	probe.Emit(id, "variant", variant, "op", "free", "phase", probe.SpcSmall, "to", to, "err", errName(te))
	if te != nil {
		return te // without the freed blocks the small phase would not be what it claims
	}
	return errors.Join(space(base, variant, probe.SpcSmall), spcOps(base, variant, probe.SpcSmall))
}

// space records the filesystem's free blocks (statfs of base) at a phase.
func space(base, variant, phase string) error {
	var st syscall.Statfs_t
	if err := syscall.Statfs(base, &st); err != nil {
		return err
	}
	probe.Emit(id, "variant", variant, "op", "space", "phase", phase, "bfree", st.Bfree, "bavail", st.Bavail)
	return nil
}

// spcOps runs one variant's write and fsync on its file for the phase: pre in both phases
// (spc_overwrite, spc_overwrite_multi; the write targets already-allocated blocks either way),
// xa then xb (spc_extend), a newly created c1 then c2 (spc_create; the create failing is the
// observation, not a probe error), h1 then h2 into the hole's middle (spc_hole), za then zb
// (spc_zerolen; two len-0 writes, at 0 and at the file's end), ta then tb (spc_tail; the write
// at the file's end stays inside its last, partly filled block at zero and crosses into a new
// block at small), ua then ub (spc_unaligned; the extending write starts at SpcUnalignedOff,
// not block-aligned).
func spcOps(base, variant, phase string) error {
	name, off, n := "", int64(0), int64(probe.SpcPwriteBytes)
	switch variant {
	case probe.SpcOverwrite:
		name, off, n = "pre", 0, 4096
	case probe.SpcOverwriteMulti:
		name, off, n = "pre", 0, probe.SpcOverwriteSize
	case probe.SpcExtend:
		name, off = "xa", 4096 // at the end of the durable 1-block file
		if phase == probe.SpcSmall {
			name = "xb"
		}
	case probe.SpcHole:
		name, off = "h1", probe.SpcHoleSize/2 // into the hole's middle
		if phase == probe.SpcSmall {
			name = "h2"
		}
	case probe.SpcZerolen:
		name = "za"
		if phase == probe.SpcSmall {
			name = "zb"
		}
		path := filepath.Join(base, name)
		if err := pwriteFsync(path, 0, 0, variant, phase); err != nil {
			return err
		}
		return pwriteFsync(path, probe.SpcZerolenSize, 0, variant, phase) // at the file's end
	case probe.SpcTail:
		name, off, n = "ta", probe.SpcTailSize, probe.SpcTailInBlock
		if phase == probe.SpcSmall {
			name, off, n = "tb", probe.SpcTailSize, probe.SpcTailCross
		}
	case probe.SpcUnaligned:
		name, off, n = "ua", probe.SpcUnalignedOff, probe.SpcPwriteBytes
		if phase == probe.SpcSmall {
			name = "ub"
		}
	case probe.SpcCreate:
		name = "c1"
		if phase == probe.SpcSmall {
			name = "c2"
		}
		path := filepath.Join(base, name)
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		probe.Emit(id, "variant", variant, "op", "open", "phase", phase, "file", name, "err", errName(err))
		if err != nil {
			return nil
		}
		f.Close()
		return pwriteFsync(path, 0, n, variant, phase)
	case probe.SpcEmpty, probe.SpcMkdir, probe.SpcRenameOver, probe.SpcRenameNew, probe.SpcRenameFull, probe.SpcLink, probe.SpcUnlink:
		return nameOp(base, variant, phase)
	default:
		return fmt.Errorf("unknown spc variant %q", variant)
	}
	return pwriteFsync(filepath.Join(base, name), off, n, variant, phase)
}

// pwriteFsync writes n bytes at off with pwrite (an explicit offset, not a buffered append),
// records the returned count, errno and the size by fstat after it, then fsyncs and records
// the fsync's result and the size again. It never fails the probe: a failed write is the
// observation.
func pwriteFsync(path string, off, n int64, variant, phase string) error {
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	w, we := syscall.Pwrite(int(f.Fd()), bytes.Repeat([]byte{'W'}, int(n)), off)
	probe.Emit(id, "variant", variant, "op", "pwrite", "phase", phase, "file", filepath.Base(path), "off", off, "n", n, "w", w, "err", errName(we), "size", statSize(f))
	se := f.Sync()
	probe.Emit(id, "variant", variant, "op", "fsync", "phase", phase, "file", filepath.Base(path), "err", errName(se), "size", statSize(f))
	return nil
}

// nameOp is the name-op variants' one op per phase (file suffix 1 at zero, 2 at small), on the
// empty files prepareSpc made: spc_empty opens a new file with O_CREAT|O_EXCL and fsyncs it,
// spc_mkdir makes a directory, spc_rename_over renames os<n> onto od<n>, spc_rename_new renames
// ns<n> to nn<n>, spc_rename_full renames fs<n> to a new long name in the full directory fd<n>,
// spc_link links lk<n> to ln<n>, spc_unlink removes ul<n>. Each op's result is emitted (op
// open, mkdir, rename, link or unlink; a failure is the observation, not a probe error), then
// the fsync of the directory it changed and that directory's size after it (op dirsync).
func nameOp(base, variant, phase string) error {
	n := "1"
	if phase == probe.SpcSmall {
		n = "2"
	}
	emit := func(op, file, to string, err error) {
		probe.Emit(id, "variant", variant, "op", op, "phase", phase, "file", file, "to", to, "err", errnoName(err))
	}
	dir := base
	switch variant {
	case probe.SpcEmpty:
		name := "e" + n
		f, err := os.OpenFile(filepath.Join(base, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		emit("open", name, "", err)
		if err == nil {
			se := f.Sync()
			probe.Emit(id, "variant", variant, "op", "fsync", "phase", phase, "file", name, "err", errName(se), "size", statSize(f))
			f.Close()
		}
	case probe.SpcMkdir:
		name := "m" + n
		emit("mkdir", name, "", os.Mkdir(filepath.Join(base, name), 0o755))
	case probe.SpcRenameOver:
		emit("rename", "os"+n, "od"+n, os.Rename(filepath.Join(base, "os"+n), filepath.Join(base, "od"+n)))
	case probe.SpcRenameNew:
		emit("rename", "ns"+n, "nn"+n, os.Rename(filepath.Join(base, "ns"+n), filepath.Join(base, "nn"+n)))
	case probe.SpcRenameFull:
		dir = filepath.Join(base, "fd"+n)
		emit("rename", "fs"+n, "fd"+n+"/long", os.Rename(filepath.Join(base, "fs"+n), filepath.Join(dir, longName(0))))
	case probe.SpcLink:
		emit("link", "lk"+n, "ln"+n, os.Link(filepath.Join(base, "lk"+n), filepath.Join(base, "ln"+n)))
	case probe.SpcUnlink:
		emit("unlink", "ul"+n, "", os.Remove(filepath.Join(base, "ul"+n)))
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	se := d.Sync()
	size := int64(-1)
	if st, err := d.Stat(); err == nil {
		size = st.Size()
	}
	probe.Emit(id, "variant", variant, "op", "dirsync", "phase", phase, "file", filepath.Base(dir), "err", errnoName(se), "size", size)
	return nil
}

// errnoName is errName without the path: a name op's error other than ENOSPC as its errno's
// text (an *os.PathError or *os.LinkError carries the run's temporary mount path).
func errnoName(err error) string {
	var e syscall.Errno
	if s := errName(err); s == "ok" || s == "ENOSPC" || !errors.As(err, &e) {
		return s
	}
	return e.Error()
}
