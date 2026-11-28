package disk

// Persistent fault states: errors
// with memory, set and cleared by the host's fault plan (host.DiskFault),
// never drawn. Claim ids are rows of
// the research notes (memo #3).
//
// Each check runs before the op's injected-error draw (fault). When a state
// fails an op, the op returns the error without a draw and without calling
// Hook: it never reached the device, so it is not a fault-eligible op for
// host.Arm's op numbering, and a disk with no state set behaves, and draws,
// exactly as before. Every check reads only the state fields, so it costs
// nothing when they are zero.
//
//   - full (SetFull): every op that can take ENOSPC (a write or Allocate
//     whose range needs a new block, mkdir, and a create or rename where
//     the -fs profile allows it: spaceErr) returns ENOSPC.
//     Such a WriteAt lands enospcPrefix(.., 0), the bytes before its first
//     block that needs space (0 when its first byte is in one; no draw), and
//     returns (that count, ENOSPC); the other ops land nothing. A write
//     needs a block only where it touches one with no
//     allocated byte (needsSpace): past the file's last allocated block or
//     wholly inside a hole; an overwrite of allocated bytes, or an append
//     that stays in the last partly-filled block, succeeds, as on ext4 and
//     XFS (D10, probes/linux/testdata/d10-*), where only allocation fails.
//     A growing truncate succeeds: it is a hole, no block, as on ext4 and
//     XFS (D9, probes/linux/testdata/d9-{ext4,xfs}.json: ftruncate to 1 MiB
//     returns 0 on a full filesystem). Allocate is a real allocation: one
//     whose range needs a block keeps its ENOSPC. Survives Crash.
//   - bad (AddBadRange): a sector range of one file that the medium cannot
//     read or write. A read that needs a sector of the range from the device
//     (not in the page cache) returns EIO; a write lands in the page cache
//     as usual, but an fsync of the file while a dirty sector is in the range
//     returns EIO and, under a Linux FsyncErr model, drops the whole dirty
//     set as an injected fsync EIO does (failWriteback), so the data reads
//     back old, or as EIO, after power loss (memo #8). Survives Crash (it is
//     the medium).
//   - readonly (SetReadonly): ext4 after a journal abort with
//     errors=remount-ro (C14, C136). Every mutating op returns EROFS (create,
//     mkdir, unlink, rmdir, rename, write, truncate, an open for writing or
//     with O_TRUNC) and so does every fsync (see syncErr: dirty or not); reads
//     succeed. An fsync persists nothing (dirty data stays dirty, and power
//     loss drops it). Crash clears it (the
//     filesystem is mounted again).
//   - shutdown (SetShutdown): XFS after a forced shutdown (C34). Every op,
//     reads, opens and stats included, returns EIO. Crash clears it.
//     XFS's retry-forever for metadata writes before a shutdown (C13) is not
//     modelled: the shutdown is immediate.
type badRange struct {
	ino      uint64 // inode whose byte range [from, to) fails with EIO
	from, to int64  // byte offsets; to <= 0 means to the end of the file
}

// Every state change first applies the periodic writeback and commit due
// before it (tick, Mode.FS), so they run under the states that held then.

// SetFull sets or clears the disk-full state.
func (fs *FS) SetFull(on bool) { fs.tick(); fs.full = on }

// SetReadonly sets or clears the read-only state (ext4 remount-ro). Crash
// clears it.
func (fs *FS) SetReadonly(on bool) { fs.tick(); fs.readonly = on }

// SetShutdown sets or clears the shutdown state (XFS forced shutdown).
// Crash clears it.
func (fs *FS) SetShutdown(on bool) { fs.tick(); fs.shutdown = on }

// Full, Readonly and Shutdown report the states.
func (fs *FS) Full() bool     { return fs.full }
func (fs *FS) Readonly() bool { return fs.readonly }
func (fs *FS) Shutdown() bool { return fs.shutdown }

// AddBadRange marks bytes [from, to) of file in as bad media (to <= 0: to
// the end of the file, however it grows). It is a no-op for a directory.
func (fs *FS) AddBadRange(in *Inode, from, to int64) {
	if in == nil || in.Dir {
		return
	}
	fs.tick()
	fs.bad = append(fs.bad, badRange{in.Ino, max(from, 0), to})
}

// RemoveBadRange removes one range added on inode number ino with the same
// from and to; it reports whether there was one.
func (fs *FS) RemoveBadRange(ino uint64, from, to int64) bool {
	fs.tick()
	for i, b := range fs.bad {
		if b == (badRange{ino, max(from, 0), to}) {
			fs.bad = append(fs.bad[:i:i], fs.bad[i+1:]...)
			return true
		}
	}
	return false
}

// BadRanges is the number of bad ranges set.
func (fs *FS) BadRanges() int { return len(fs.bad) }

// StatErr is the error a stat or a directory listing returns: EIO on a shut
// down filesystem, else OK. The host calls it for the WASI calls that do not
// go through an op of this package.
func (fs *FS) StatErr() Errno { return fs.shutErr() }

func (fs *FS) stateErr(e Errno) Errno {
	fs.Stats.StateErrs++
	return e
}

func (fs *FS) shutErr() Errno {
	if fs.shutdown {
		return fs.stateErr(EIO)
	}
	return OK
}

// roErr is a mutating op's check: EIO when shut down, EROFS when read-only.
func (fs *FS) roErr() Errno {
	if e := fs.shutErr(); e != OK {
		return e
	}
	if fs.readonly {
		return fs.stateErr(EROFS)
	}
	return OK
}

// spaceErr is the check of a mutating op: roErr, then ENOSPC on a full
// disk when space says the op can take it. WriteAt passes true once
// needsSpace holds; Allocate passes needsSpace of its range; Truncate
// passes false (a growing truncate is a hole, no block: ext4 and XFS grow a
// file on a full filesystem, grounding D9). A name op passes its profile's
// rule (fsProfile.createSpace, renameSpace, dirBlock; Mkdir true): ext4
// fails a create or a new-name rename only when the directory needs a new
// block (dirNeedsBlock), XFS never fails a rename (grounding D10, the
// name-op cells).
func (fs *FS) spaceErr(space bool) Errno {
	if e := fs.roErr(); e != OK {
		return e
	}
	if fs.full && space {
		return fs.stateErr(ENOSPC)
	}
	return OK
}

// dirBudget is the entry bytes an ext4 directory's first block holds: 4096,
// minus the 12-byte metadata_csum dirent tail and the 12-byte "." and ".."
// entries. Grounding D10 spc_rename_full: 15 names of 255 bytes (recLen
// 264, 3960 bytes) fit, the 16th needs a new block.
const dirBudget = 4096 - 12 - 12 - 12 // 4060

// recLen is ext4's on-disk size of a directory entry for name
// (EXT4_DIR_REC_LEN): an 8-byte header plus the name rounded up to 4.
func recLen(name string) int { return 8 + (len(name)+3)&^3 }

// dirNeedsBlock reports whether adding name to dir needs a new directory
// block under the profile's dir-block rule (fsProfile.dirBlock, ext4): the
// directory is still one block (!dirGrown) and its live names plus name
// pass dirBudget. A same-directory rename counts its source name too
// (ext4_rename adds the new entry before it deletes the old one). The sum
// stops at the budget, so the walk is at most about 254 names long. It
// draws nothing and traces nothing (H1).
func (fs *FS) dirNeedsBlock(dir *Inode, name string) bool {
	if !fs.prof().dirBlock || dir.dirGrown {
		return false
	}
	n := recLen(name)
	for e := range dir.ents {
		if n += recLen(e); n > dirBudget {
			return true
		}
	}
	return n > dirBudget
}

// writeErr is WriteAt's check of n bytes at off. A zero-length write
// reaches neither the journal nor the allocator, so only a shutdown fails
// it. On a full disk only a write that needs a new block fails with ENOSPC
// (needsSpace); an in-place overwrite of allocated bytes, or an append that
// stays in the file's last partly-filled block, needs no allocation, as on
// ext4 and XFS, and succeeds.
func (fs *FS) writeErr(in *Inode, off int64, n int) Errno {
	if n == 0 {
		return fs.shutErr()
	}
	if fs.full && !fs.needsSpace(in, off, off+int64(n)) {
		return fs.roErr()
	}
	return fs.spaceErr(true)
}

// needsSpace reports whether a write of [from, to) needs a new block: it
// touches a block with no allocated byte. The block is fs.pageSize(). Such
// a block lies past the file's last allocated block (an append past the end
// of its last partly-filled block included) or wholly inside a hole (a
// range a growing truncate or a write past the end left unwritten, when it
// spans a whole block); a write into the rest of a partly-filled last
// block, or over bytes a write already allocated, needs none. ext4 and XFS
// allocate per block, so only such writes can take ENOSPC (grounding D10).
func (fs *FS) needsSpace(in *Inode, from, to int64) bool {
	if to <= from {
		return false
	}
	pg := fs.pageSize()
	// A block past the last allocated one (every block, with none allocated).
	if a := in.allocEnd(); a > 0 {
		if (to-1)/pg > (a-1)/pg {
			return true
		}
	} else {
		return true
	}
	// A block wholly inside a hole: the hole's whole-block indices
	// [ceil(h0/pg), h1/pg-1] against the write's [from/pg, (to-1)/pg].
	fb, lb := from/pg, (to-1)/pg
	for _, h := range in.holes {
		fw, lw := (h[0]+pg-1)/pg, h[1]/pg-1
		if fw <= lw && fw <= lb && lw >= fb {
			return true
		}
	}
	return false
}

// allocEnd returns 1 + the offset of the last allocated byte of in: the file
// size, unless a hole covers the end (a sparse tail a growing truncate
// left), in which case that hole's start. 0 when no byte is allocated.
func (in *Inode) allocEnd() int64 {
	a := int64(len(in.data))
	if n := len(in.holes); n > 0 && in.holes[n-1][1] >= a {
		a = in.holes[n-1][0]
	}
	return a
}

// extendsOrHole reports whether [from, to) extends the file or touches a
// hole: the byte-granular allocation rule, which Allocate's ENOSPC coin
// keeps, so the coin is tossed exactly where it always was and only its
// outcome follows the block rule (needsSpace).
func (in *Inode) extendsOrHole(from, to int64) bool {
	if to > int64(len(in.data)) {
		return true
	}
	for _, h := range in.holes {
		if h[0] < to && from < h[1] {
			return true
		}
	}
	return false
}

// inHole reports whether [from, to) lies wholly inside one hole.
func (in *Inode) inHole(from, to int64) bool {
	for _, h := range in.holes {
		if h[0] <= from && to <= h[1] {
			return true
		}
	}
	return false
}

// addHole records [from, to) as unallocated.
func (in *Inode) addHole(from, to int64) {
	if from >= to {
		return
	}
	// holes lie below the old end, so a new one is past all of them
	if n := len(in.holes); n > 0 && in.holes[n-1][1] >= from {
		in.holes[n-1][1] = max(in.holes[n-1][1], to)
		return
	}
	in.holes = append(in.holes, [2]int64{from, to})
}

// fillHoles removes [from, to) from the holes: a write allocated it.
func (in *Inode) fillHoles(from, to int64) {
	if len(in.holes) == 0 {
		return
	}
	out := in.holes[:0:0]
	for _, h := range in.holes {
		if h[1] <= from || h[0] >= to {
			out = append(out, h)
			continue
		}
		if h[0] < from {
			out = append(out, [2]int64{h[0], from})
		}
		if h[1] > to {
			out = append(out, [2]int64{to, h[1]})
		}
	}
	in.holes = out
}

// trimHoles drops the holes (or parts of them) at or past size.
func (in *Inode) trimHoles(size int64) {
	in.fillHoles(size, 1<<62)
}

// readErr is ReadAt's check of [off, end): EIO when shut down, or when a
// sector the read needs from the device (not cached) is in a bad range.
func (fs *FS) readErr(in *Inode, off, end int64) Errno {
	if e := fs.shutErr(); e != OK {
		return e
	}
	if len(fs.bad) == 0 || off >= end {
		return OK
	}
	ss := int64(fs.mode.SectorSize)
	for s := off / ss; s*ss < end; s++ {
		if _, ok := in.cache[s]; !ok && fs.badSector(in, s) {
			return fs.stateErr(EIO)
		}
	}
	return OK
}

// badSector reports whether sector s of in overlaps a bad range.
func (fs *FS) badSector(in *Inode, s int64) bool {
	ss := int64(fs.mode.SectorSize)
	a, b := s*ss, (s+1)*ss
	for _, r := range fs.bad {
		if r.ino == in.Ino && b > r.from && (r.to <= 0 || a < r.to) {
			return true
		}
	}
	return false
}

// syncErr is Sync's check: EIO when shut down; EROFS when read-only,
// whatever is dirty; EIO when a dirty sector of the file is in a bad range,
// with failWriteback's effect under a Linux FsyncErr model.
//
// Read-only fsync, from the kernel source (git.kernel.org, torvalds/linux,
// fs/ext4). An fsync of any inode of an ext4 that remounted itself
// read-only on an error (errors=remount-ro) fails, clean inode or not:
//   - v5.10 fsync.c:143-148, ext4_sync_file: if sb_rdonly and
//     EXT4_MF_FS_ABORTED (set by ext4_handle_error, super.c:678, just before
//     it sets SB_RDONLY at :694), ret = -EROFS, with no check for dirty data.
//     This is what is modelled.
//   - v6.6 super.c ext4_handle_error sets EXT4_FLAGS_SHUTDOWN as well as
//     SB_RDONLY, and fsync.c:134-135 returns -EIO first for a forced
//     shutdown. So on 6.6 the same fsync returns EIO (and so do file.c's
//     read, write and open paths, :134, :156, :707, :806, :882, where this
//     model returns EROFS for writes and succeeds for reads).
//
// TODO: the model has one read-only flavour; v6.6 behaves like the shutdown
// state here. Add a kernel-version knob if a bug needs it. A plain
// "mount -o remount,ro" (not error-triggered) returns 0 for fsync on both
// kernels, which this state does not model.
func (fs *FS) syncErr(in *Inode) Errno {
	if e := fs.shutErr(); e != OK {
		return e
	}
	if fs.readonly {
		return fs.stateErr(EROFS)
	}
	if fs.badDirty(in) {
		if fs.mode.FsyncErr != FsyncErrPosix {
			fs.failWriteback(in)
		}
		return fs.stateErr(EIO)
	}
	return OK
}

// badDirty reports whether a dirty sector of file in is in a bad range, so
// that writing it back (an fsync or a periodic writeback) fails with EIO.
func (fs *FS) badDirty(in *Inode) bool {
	if len(fs.bad) == 0 || in.Dir {
		return false
	}
	for _, s := range dirtySecs(in) {
		if fs.badSector(in, s) {
			return true
		}
	}
	return false
}
