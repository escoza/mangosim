package disk

import "math/rand/v2"

// Rng returns the stream crash decisions are drawn from.
func (fs *FS) Rng() *rand.Rand { return fs.rng }

// Clone deep-copies the filesystem (for simulation snapshots) with rng as
// the copy's stream. The returned function maps an inode of fs (also one no
// longer in its table, e.g. held open after unlink) to its copy. The copy
// has no Clock: the caller sets it to the copy's own clock.
func (fs *FS) Clone(rng *rand.Rand) (*FS, func(*Inode) *Inode) {
	c := &FS{mode: fs.mode, rng: rng, inodes: make(map[uint64]*Inode, len(fs.inodes)), nextIno: fs.nextIno, root: fs.root,
		journal: append([]jop(nil), fs.journal...), Stats: fs.Stats,
		full: fs.full, readonly: fs.readonly, shutdown: fs.shutdown, bad: append([]badRange(nil), fs.bad...), syncMark: fs.syncMark,
		ops: fs.ops, last: fs.last, commitAt: fs.commitAt, due: fs.due, committed: fs.committed, lost: append([]lostSync(nil), fs.lost...)} // Clock: the caller sets the copy's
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
			persistSeq: in.persistSeq, truncSeq: in.truncSeq, truncDur: in.truncDur, lastSyncFailed: in.lastSyncFailed, dirGrown: in.dirGrown, renUnsynced: in.renUnsynced, sizePend: in.sizePend, sizeLow: in.sizeLow, sizePending: in.sizePending, wbAt: in.wbAt, wbIdle: in.wbIdle, wbEarly: in.wbEarly, wbMap: in.wbMap, dirtyAt: in.dirtyAt, syncAt: in.syncAt, writeAt: in.writeAt, pullAt: in.pullAt, commitSize: in.commitSize, syncCommit: in.syncCommit, looseListed: in.looseListed}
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
	return c, cp
}
