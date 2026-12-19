package disk

import "math/rand/v2"

// Rng returns the stream crash decisions are drawn from.
func (fs *FS) Rng() *rand.Rand { return fs.rng }

// CrashImage is a Clone (with stream rng) to crash later in fs's place: the
// copy's clock stops at now (fs's time at the copy; with no Clock on fs the
// copy has none either), so its Crash judges what is in flight and what
// writeback is due at the moment of the copy, as a power loss of fs then
// would (TestCloneThenCrash). A pending SetCrashPick is not copied: it
// belongs to fs's own next Crash, which a crash of the copy must not spend
// a second time. The second result is Clone's inode map, so the caller can
// store into the copy's page cache what is not yet in fs's (the host's
// mapped stores: host pullInto) without touching fs.
//
// The copy's crash is torn, under disk.Mode.imageTornProfile: a disk whose
// own crash tears hands the copy its effective torn profile
// (Mode.EffectiveTornProfile), so the copy crashes as the disk itself
// would; a disk whose own crash keeps no unsynced byte (Torn off, as under
// mangosim exec) has no torn rule of its own, and the copy tears under
// TornOrdered as ext4 data=ordered does (FS.ext4Image) whatever the disk's
// filesystem profile. So a power loss tears what was unsynced instead of
// dropping it whole: a file that grew comes back with a kept in-order
// prefix of its data in whole pages and the size that ends at it, an
// overwrite below the durable size comes back per page, whole or old
// (overGrain), a growing truncate keeps its size whole, a size change a later fsync of
// any file or directory committed (a growth, a shrink, a truncate to 0) is
// kept, a shrink keeps the bytes it cut until it commits, and a fsynced
// file keeps its name. On a disk with Torn off the copy is the image a power loss leaves,
// so a store whose recovery breaks on a torn tail fails
// (TestCrashImageTearsUntornDisk, TestCrashImageAppendPrefix,
// TestCrashImageTruncateUp). On a torn fs nothing changes
// (TestCloneThenCrash).
func (fs *FS) CrashImage(rng *rand.Rand, now int64) (*FS, func(*Inode) *Inode) {
	c, cp := fs.Clone(rng)
	if fs.Clock != nil {
		c.Clock = func() int64 { return now }
	}
	c.cross = nil
	c.mode.Torn, c.mode.TornProfile = true, fs.mode.imageTornProfile()
	if !fs.mode.Torn {
		c.ext4Image = true // the image's crash is ext4 data=ordered's (FS.ext4Image)
		// ext4 logs a truncate as one change: a crash keeps the old size
		// with its durable bytes, or the new size (compat/X4.md; the same
		// draws, the bytes change).
		c.mode.AtomicTruncate = true
	}
	return c, cp
}

// Clone deep-copies the filesystem (for simulation snapshots) with rng as
// the copy's stream. The returned function maps an inode of fs (also one no
// longer in its table, e.g. held open after unlink) to its copy. The copy
// has no Clock: the caller sets it to the copy's own clock.
func (fs *FS) Clone(rng *rand.Rand) (*FS, func(*Inode) *Inode) {
	c := &FS{mode: fs.mode, rng: rng, inodes: make(map[uint64]*Inode, len(fs.inodes)), nextIno: fs.nextIno, root: fs.root,
		journal: append([]jop(nil), fs.journal...), Stats: fs.Stats,
		full: fs.full, readonly: fs.readonly, shutdown: fs.shutdown, bad: append([]badRange(nil), fs.bad...), syncMark: fs.syncMark,
		ops: fs.ops, last: fs.last, commitAt: fs.commitAt, due: fs.due, committed: fs.committed, lost: append([]lostSync(nil), fs.lost...), ext4Image: fs.ext4Image, syncs: fs.syncs} // Clock: the caller sets the copy's
	c.SetPicks(fs.picks)
	if fs.cross != nil {
		x := *fs.cross
		c.cross = &x
	}
	if fs.Strict != nil {
		c.Strict = make(map[string]int, len(fs.Strict))
		for k, v := range fs.Strict {
			c.Strict[k] = v
		}
	}
	for t := range fs.pend {
		c.pendStrict(t)
	}
	memo := map[*Inode]*Inode{}
	cp := func(in *Inode) *Inode {
		if in == nil {
			return nil
		}
		if x := memo[in]; x != nil {
			return x
		}
		x := &Inode{Ino: in.Ino, Dir: in.Dir, dirty: make(map[int64]struct{}, len(in.dirty)), cache: make(map[int64]struct{}, len(in.cache)),
			errSeq: in.errSeq, errSeen: in.errSeen, dropped: in.dropped,
			persistSeq: in.persistSeq, truncSeq: in.truncSeq, truncDur: in.truncDur, lastSyncFailed: in.lastSyncFailed, dirGrown: in.dirGrown, renUnsynced: in.renUnsynced, sizePend: in.sizePend, sizeLow: in.sizeLow, sizePending: in.sizePending, wbAt: in.wbAt, wbIdle: in.wbIdle, wbEarly: in.wbEarly, wbMap: in.wbMap, dirtyAt: in.dirtyAt, syncAt: in.syncAt, writeAt: in.writeAt, pullAt: in.pullAt, commitSize: in.commitSize, floorSize: in.floorSize, wLive: in.wLive, wDur: in.wDur, sizeUp: in.sizeUp, syncCommit: in.syncCommit, looseListed: in.looseListed, growFrom: in.growFrom, growTo: in.growTo, cutLow: in.cutLow,
			logMark: in.logMark, logTo: in.logTo, baseSet: in.baseSet, baseSize: in.baseSize, baseLow: in.baseLow, baseTrunc: in.baseTrunc, unlinkedPath: in.unlinkedPath,
			Symlink: in.Symlink, target: in.target, atime: in.atime, atimeSet: in.atimeSet, mtime: in.mtime, mtimeSet: in.mtimeSet,
			atimeDur: in.atimeDur, atimeDurSet: in.atimeDurSet, mtimeDur: in.mtimeDur, mtimeDurSet: in.mtimeDurSet, timesPending: in.timesPending}
		for k := range in.cache {
			x.cache[k] = struct{}{}
		}
		x.holes = append([][2]int64(nil), in.holes...)
		if in.data != nil {
			x.data = append([]byte{}, in.data...)
		}
		if in.wbSnap != nil { // nil = not taken
			x.wbSnap = append([]byte{}, in.wbSnap...)
		}
		if in.dur != nil {
			x.dur = append([]byte{}, in.dur...)
		}
		for k := range in.dirty {
			x.dirty[k] = struct{}{}
		}
		if in.ents != nil {
			x.ents = make(map[string]uint64, len(in.ents))
			for k, v := range in.ents {
				x.ents[k] = v
			}
		}
		if in.durEnts != nil {
			x.durEnts = make(map[string]uint64, len(in.durEnts))
			for k, v := range in.durEnts {
				x.durEnts[k] = v
			}
		}
		memo[in] = x
		return x
	}
	for ino, in := range fs.inodes {
		c.inodes[ino] = cp(in)
	}
	for _, in := range fs.sizePend { // the pending sizes, in the same order
		c.sizePend = append(c.sizePend, cp(in))
	}
	for _, in := range fs.loose { // FS.loose, in the same order
		c.loose = append(c.loose, cp(in))
	}
	for _, in := range fs.timesPend { // the pending stored times, in the same order
		c.timesPend = append(c.timesPend, cp(in))
	}
	return c, cp
}
