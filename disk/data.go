package disk

// ---- file data and the page cache ----

func (fs *FS) Size(in *Inode) int64 { return int64(len(in.data)) }

func (fs *FS) ReadAt(in *Inode, p []byte, off int64) (int, Errno) {
	if in.Dir {
		return 0, EISDIR
	}
	if off < 0 {
		return 0, EINVAL
	}
	end := min(off+int64(len(p)), int64(len(in.data)))
	if e := fs.readErr(in, off, end); e != OK {
		return 0, e
	}
	// A fault-eligible op: counted (FS.ops) whatever the rates are.
	op := fs.ops
	fs.ops++
	fs.last = 0
	pick, picked := fs.picks[op]
	if fs.mode.EIOProb > 0 || fs.Hook != nil || picked {
		// The draw is made either way, so the random stream does not
		// depend on what is cached.
		e := OK
		if fs.mode.EIOProb > 0 && fs.rng.Float64() < fs.mode.EIOProb {
			e = EIO
		}
		canEIO := !fs.cached(in, off, end)
		if picked {
			e = pick
			if e == ENOSPC { // a read cannot take ENOSPC
				e = OK
			}
		}
		if fs.Hook != nil {
			e = fs.Hook(e, canEIO, false)
		}
		if e == EIO && canEIO {
			fs.Stats.EIOs++
			fs.last = op + 1
			return 0, EIO
		}
	}
	if off >= int64(len(in.data)) {
		return 0, OK
	}
	n := copy(p, in.data[off:])
	fs.markCached(in, off, off+int64(n))
	return n, OK
}

// cached reports whether every sector of [from, to) is in the page cache
// (an empty range is: Linux reads no page for it — generic_file_read_iter
// returns at once when count is 0, and filemap_read breaks at
// ki_pos >= i_size before filemap_get_pages issues any read — so an empty
// range reaches no device sector however it is aligned).
func (fs *FS) cached(in *Inode, from, to int64) bool {
	if from >= to {
		return true
	}
	ss := int64(fs.mode.SectorSize)
	for s := from / ss; s*ss < to; s++ {
		if _, ok := in.cache[s]; !ok {
			return false
		}
	}
	return true
}

// markCached puts every sector of [from, to) in the page cache. An empty
// range touches none, as in cached: a zero-length read reads no page
// (generic_file_read_iter's count-0 return does no page-cache lookup).
func (fs *FS) markCached(in *Inode, from, to int64) {
	if from >= to {
		return
	}
	ss := int64(fs.mode.SectorSize)
	for s := from / ss; s*ss < to; s++ {
		in.cache[s] = struct{}{}
	}
}

func (fs *FS) markDirty(in *Inode, from, to int64) {
	ss := int64(fs.mode.SectorSize)
	for s := from / ss; s*ss < to; s++ {
		in.dirty[s] = struct{}{}
		in.cache[s] = struct{}{}
	}
	fs.dirtied(in)
}

func (fs *FS) WriteAt(in *Inode, p []byte, off int64) (int, Errno) {
	fs.tick() // periodic commits due before this op (Mode.FS)
	if in.Dir {
		return 0, EISDIR
	}
	if off < 0 {
		return 0, EINVAL
	}
	if len(p) > 0 && off > MaxFileSize-int64(len(p)) { // the file would end past the cap
		return 0, EFBIG
	}
	if e := fs.writeErr(in, off, len(p)); e != OK {
		if e != ENOSPC {
			return 0, e
		}
		// A full disk takes the bytes before the first block that needs
		// space: they lie in allocated blocks, which the page cache holds
		// without an allocation. Grounding D10, the unaligned write: a
		// pwrite of 16384 at offset 1000 of a 1000-byte file returned a
		// short success of 3096, the rest of block 0, on ext4 and XFS. A Go
		// WriteAt loop then calls again for the rest; that call was not
		// measured (each fixture file has one pwrite). The sim returns
		// (3096, ENOSPC) in one call: its full state has no free block, so
		// it takes the rest as failing, and the errno rides with the count
		// so the state path needs no second call and no draw (k 0: it drew
		// nothing before either).
		k := fs.enospcPrefix(in, off, off+int64(len(p)), 0)
		if k > 0 {
			fs.writeAt(in, p[:k], off)
		}
		return k, e
	}
	// The coin is tossed for every write, as before the block rule, so the
	// stream never moves; only its outcome follows needsSpace.
	space := fs.needsSpace(in, off, off+int64(len(p)))
	e, drawn := fs.faultDrawn(true, space)
	k := 0
	if (drawn == ENOSPC || e == ENOSPC) && len(p) > 0 {
		// A full disk lands a prefix; EIO lands nothing. The prefix is
		// drawn whenever the draw chose ENOSPC, also when a pick or a
		// fault plan (Hook) replaced it, so suppressing a drawn ENOSPC
		// leaves the later draws as they were; a forced ENOSPC on a
		// write that drew none takes one draw more.
		k = fs.rng.IntN(len(p))
	}
	switch e {
	case OK:
		return fs.writeAt(in, p, off)
	case ENOSPC:
		if !fs.prof().drawPrefix {
			k = 0 // XFS: only the allocated-block prefix lands (D10); the draw above stays, so the stream does not move
		}
		k = fs.enospcPrefix(in, off, off+int64(len(p)), k)
		if k > 0 {
			fs.writeAt(in, p[:k], off)
		}
		return k, e
	}
	return 0, e
}

// enospcPrefix is the landed length of a write of [off, end) that failed
// with ENOSPC, from the drawn byte count k: the larger of the bytes before
// the first block that needs space (they lie in allocated blocks, which the
// page cache holds whatever the allocator refused) and the draw k rounded
// down to a block boundary of the offset. The landed part ends at a block
// boundary past the allocated bytes, as on ext4 (grounding D10: a
// 16384-byte write from a block-aligned offset with 2 free blocks lands
// 8192), it is 0 only when the first byte needs space, and it is always
// below the write's length. The full state passes k 0 (its ENOSPC draws
// nothing), so only the bytes before the first block that needs space land:
// the tail of the file's last allocated block (D10, the unaligned write:
// 3096 of 16384 at offset 1000 of a 1000-byte file). A profile without
// fsProfile.drawPrefix (xfs) passes k 0 for a drawn ENOSPC too: every
// measured XFS write that needed a block landed nothing past the file's
// allocated blocks (D10 xfs spc_extend, spc_hole, spc_unaligned).
func (fs *FS) enospcPrefix(in *Inode, off, end int64, k int) int {
	pg := fs.pageSize()
	p := max(in.firstUnalloc(pg, off, end)-off, 0)
	if r := (off+int64(k))/pg*pg - off; r > p {
		p = r
	}
	return int(p)
}

// firstUnalloc returns the start of the first block overlapping [from, to)
// that holds no allocated byte, or -1 when every overlapping block does.
// pg is the block size (fs.pageSize).
func (in *Inode) firstUnalloc(pg, from, to int64) int64 {
	fb := from / pg
	a := in.allocEnd()
	if a <= 0 || fb > (a-1)/pg {
		return fb * pg // the write's first block is unallocated
	}
	best := int64(-1)
	if c := ((a-1)/pg + 1) * pg; c < to { // the first block past the last allocated one
		best = c
	}
	for _, h := range in.holes {
		// The hole's first whole block at or past the write's first.
		fw := max((h[0]+pg-1)/pg, fb)
		if fw <= h[1]/pg-1 {
			if c := fw * pg; c < to && (best < 0 || c < best) {
				best = c
			}
		}
	}
	return best
}

func (fs *FS) writeAt(in *Inode, p []byte, off int64) (int, Errno) {
	if len(p) == 0 {
		// An empty write changes nothing at any offset: it neither extends
		// the file nor dirties a sector (Linux's generic_write_checks
		// returns 0 for a count of 0).
		fs.Stats.Writes++
		return 0, OK
	}
	end := off + int64(len(p))
	old := int64(len(in.data))
	if off > old {
		in.addHole(old, off)
	}
	in.fillHoles(off, end)
	fs.wrote(in, off, end, old)
	if end > old {
		nd := make([]byte, end)
		copy(nd, in.data)
		in.data = nd
		fs.listLoose(in)
	}
	copy(in.data[off:], p)
	fs.markDirty(in, off, end)
	fs.sizeRaised(in, old, end)
	fs.clearedTimes(in) // a write sets mtime to now on Linux; the model reports the clock again
	fs.Stats.Writes++
	return len(p), OK
}

// sizeRaised starts the commit timer (armCommit), under fsProfile.commitEnd,
// for a write that raised in's size from old to end past an old end that
// lay in the file's last already-allocated block (below the durable size
// rounded up to the page, the block commitAll's commitSize stops at):
// ext4's delalloc write-end raises i_disksize there and logs it in a
// journal handle, and the handle that finds no running transaction starts
// one with its commit timer. Kernel order (6.18.60; 7.2.15 at the second
// line number): ext4_da_do_write_end raises i_disksize
// (fs/ext4/inode.c:3268-3269; :3281-3282) and opens a handle
// (ext4_journal_start, :3285; :3296) for ext4_mark_inode_dirty (:3290;
// :3299); start_this_handle with no j_running_transaction calls
// jbd2_get_transaction (fs/jbd2/transaction.c:385, :392 on both), which
// sets t_expires = jiffies + j_commit_interval and add_timer's
// j_commit_timer (:87, :97-98 on both); commit_timeout wakes kjournald2
// (fs/jbd2/journal.c:135-139; :133-137), which requests the commit of the
// running transaction once t_expires passed (:242-243; :240-241). It draws
// nothing beyond armCommit (no commitSlack under ext4).
func (fs *FS) sizeRaised(in *Inode, old, end int64) {
	if !fs.prof().commitEnd || end <= old {
		return
	}
	if pg := fs.pageSize(); old < (int64(len(in.dur))+pg-1)/pg*pg {
		fs.armCommit()
	}
}

func (fs *FS) Truncate(in *Inode, size int64) Errno {
	fs.tick() // periodic commits due before this op (Mode.FS)
	if in.Dir {
		return EISDIR
	}
	if size < 0 {
		return EINVAL
	}
	if size > MaxFileSize {
		return EFBIG
	}
	// A growing truncate allocates no block (it is a hole), so not even a
	// full disk fails it (D9); the ENOSPC coin is still tossed for a grow,
	// as it always was, and its outcome dropped.
	if e := fs.spaceErr(false); e != OK {
		return e
	}
	if e := fs.fault(size > int64(len(in.data)), false); e != OK {
		return e
	}
	fs.truncate(in, size)
	return OK
}

// Allocate is posix_fallocate of bytes [off, off+n) of in (WASI fd_allocate,
// Linux fallocate with mode 0): the range is allocated, so a later write into
// it needs no new space (it is no longer a hole), and the file grows to off+n
// if it is shorter, with zeros, like a growing truncate. Unlike a truncate it
// is a real allocation: when the range needs a block (needsSpace) it takes
// the checks and the injected error of an allocating op (ENOSPC on a full
// disk); otherwise those of a non-allocating one: Linux's vfs_fallocate
// fails on a read-only or shut down filesystem before it looks at the
// extents. The ENOSPC coin is tossed under the old byte rule
// (extendsOrHole), so the stream never moves. A failed call changes nothing.
func (fs *FS) Allocate(in *Inode, off, n int64) Errno {
	fs.tick() // periodic commits due before this op (Mode.FS)
	if in.Dir {
		return EISDIR
	}
	if off < 0 || n <= 0 {
		return EINVAL
	}
	end := off + n
	if end < 0 || end > MaxFileSize {
		return EFBIG
	}
	space := fs.needsSpace(in, off, end)
	if e := fs.spaceErr(space); e != OK {
		return e
	}
	if e := fs.fault(in.extendsOrHole(off, end), space); e != OK {
		return e
	}
	if end > int64(len(in.data)) {
		fs.truncate(in, end)
	}
	in.fillHoles(off, end)
	return OK
}

func (fs *FS) truncate(in *Inode, size int64) {
	old := int64(len(in.data))
	in.commitSize, in.floorSize, in.sizeUp = 0, 0, 0 // the size the next commit carries is the truncate's (commitSizes)
	fs.clearedTimes(in)                              // a truncate sets mtime and ctime to now on Linux
	// The truncate's own size rides the journal, so the timer's landing
	// persists the whole file as for a plain early timer, a sim choice.
	in.wbMap, in.wbSnap = false, nil
	if size != old || size == 0 {
		// The image's size log (FS.ext4Image): a fsync since the last
		// truncate committed every one logged, so they become the base
		// before this one is logged. Every truncate that advances truncSeq
		// (size == 0, even when old == 0) must stay logged so a later fsync
		// commits it into the base (foldLog, applyBase) and advances
		// truncDur; otherwise truncSeq stays ahead of truncDur across
		// commits and bypasses !trunc guards in tearOrdered (pulledUnmapped,
		// syncOnly). No draws.
		in.foldLog(fs.syncs)
		in.logMark, in.logTo = fs.syncs+1, size
	}
	if size == 0 {
		in.truncSeq++
	}
	switch {
	case size < old:
		in.trimHoles(size)
		in.wLive, in.wDur = min(in.wLive, size), min(in.wDur, size) // the lax side: wDur cut before the shrink commits
		in.data = in.data[:size:size]
		fs.markDirty(in, size, old)
		if size < in.baseLen() && (in.cutLow == 0 || size < in.cutLow) {
			in.cutLow = size
		}
		if in.growTo = min(in.growTo, size); in.growTo <= in.growFrom {
			in.growFrom, in.growTo = 0, 0 // the shrink cut the zero extension away
		}
	case size > old:
		if in.growTo == 0 {
			in.growFrom = old
		}
		in.growTo = size
		in.addHole(old, size)
		nd := make([]byte, size)
		copy(nd, in.data)
		in.data = nd
		fs.markDirty(in, old, size)
	}
	fs.listLoose(in)
	if !fs.prof().fileSyncCommits {
		return
	}
	// ext4 and XFS log the new size in the running transaction (ext4
	// i_disksize, XFS di_size), a shrink as a growth, so the next journal
	// commit makes it durable (commitSizes): the durable data cut at the
	// lowest size logged, then zeros up to the last one. A truncate that
	// leaves both at the size the commit gives the file before its sizes
	// (durAtCommit: a pending replacing rename's snapshot included) logs
	// nothing durable.
	dl, low := fs.durAtCommit(in), size
	if in.sizePending {
		low = min(in.sizeLow, size)
	}
	if size == dl && low == dl {
		in.sizePending = false
		return
	}
	if !in.sizePending {
		fs.sizePend = append(fs.sizePend, in)
	}
	in.sizePend, in.sizeLow, in.sizePending = size, low, true
	fs.armCommit()
}

// Dump returns path -> current content for every regular file (for tests
// and debugging), and "/"-suffixed entries for directories.
func (fs *FS) Dump() map[string]string {
	out := map[string]string{}
	var rec func(prefix string, d *Inode)
	rec = func(prefix string, d *Inode) {
		for _, e := range fs.List(d) {
			in := fs.inodes[e.Ino]
			if in.Dir {
				out[prefix+e.Name+"/"] = ""
				rec(prefix+e.Name+"/", in)
			} else {
				out[prefix+e.Name] = string(in.data)
			}
		}
	}
	rec("", fs.Root())
	return out
}

// Peek returns the current (page cache) content of a regular file without
// drawing an injected fault. The slice aliases the page cache: the caller
// must not modify it or keep it across another operation on in. The host
// uses it to keep memory mappings coherent (host/MMAP.md).
func (fs *FS) Peek(in *Inode) []byte { return in.data }

// Poke stores p at off in the page cache like a write, but without drawing
// an injected fault and without growing the file: bytes at or past the
// current size are ignored, as a store into a shared mapping past EOF is
// on a real OS. The stored sectors become dirty, so they reach durable
// state only through fsync, and a crash treats them like any dirty sector.
// It returns the number of bytes stored.
func (fs *FS) Poke(in *Inode, p []byte, off int64) int {
	if in.Dir || off < 0 || off >= int64(len(in.data)) {
		return 0
	}
	end := min(off+int64(len(p)), int64(len(in.data)))
	copy(in.data[off:end], p)
	fs.markDirty(in, off, end)
	fs.wrote(in, off, end, int64(len(in.data)))
	return int(end - off)
}

// wrote records a write of bytes [off, end) to file in whose size was old
// (WriteAt, Poke). Inode.sizeUp: ext4's delalloc write-end raises
// i_disksize, page by page, to the end of the write's part in a mapped and
// written block when that end is past the size (ext4_da_do_write_end,
// ext4_da_should_update_i_disksize); the blocks below wDur's block end are
// those. Inode.wLive: raised only for a write that starts at or below the
// written run's block end, so every block below it holds a written byte.
// It draws nothing.
func (fs *FS) wrote(in *Inode, off, end, old int64) {
	pg := fs.pageSize()
	if up := min(end, (in.wDur+pg-1)/pg*pg); up > max(off, old) {
		in.sizeUp = max(in.sizeUp, up)
	}
	if off/pg*pg <= (max(in.wDur, in.wLive)+pg-1)/pg*pg {
		in.wLive = max(in.wLive, end)
	}
}

// Preload creates path (and its missing parent directories) as a durable
// directory, or as a durable regular file holding data, before a run starts.
// It bypasses fault injection and draws no randomness, and a file's sectors
// are marked cached, so reads of preloaded data never fail with an injected
// EIO. An existing entry is left as it is. mangosim exec uses it to put the
// package directory under test on the simulated disk.
func (fs *FS) Preload(path string, data []byte, dir bool) Errno {
	cur := fs.Root()
	cs := split(path)
	for i, c := range cs {
		if c == ".." {
			return EPERM
		}
		if !cur.Dir {
			return ENOTDIR
		}
		if ino, ok := cur.ents[c]; ok {
			cur = fs.inodes[ino]
			continue
		}
		last := i == len(cs)-1
		in := fs.newInode(!last || dir)
		if last && !dir {
			in.data = append([]byte{}, data...)
			in.dur = append([]byte{}, data...)
			in.wDur = int64(len(data)) // a written file (FS.wrote)
			fs.markCached(in, 0, int64(len(data)))
		}
		grow := fs.dirNeedsBlock(cur, c)
		cur.ents[c] = in.Ino
		cur.durEnts[c] = in.Ino
		cur.dirGrown = cur.dirGrown || grow // a preloaded dir past one block is an htree, as a grown one
		cur = in
	}
	return OK
}
