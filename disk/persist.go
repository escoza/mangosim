package disk

import (
	"bytes"
	"slices"
)

// ---- fsync and journal persistence ----

type opKind int

const (
	opLink opKind = iota
	opUnlink
	opRename
)

type jop struct {
	kind        opKind // journal op kind: link, unlink or rename
	dir, dir2   uint64 // parent directory inode; dir2 is the rename target's parent, 0 if not a rename
	name, name2 string // entry name in dir; name2 is the rename target name, "" if not a rename
	ino         uint64 // inode the op links or renames; 0 for unlink
	// replace: a rename whose target name was durable when the rename was
	// made.
	replace bool
	// liveReplace: a rename whose target name existed in the live tree
	// when the rename was made, durable or not. ext4's auto_da_alloc keys
	// on it; the model's TornOrdered flush (carry) keys on replace, so a
	// rename over a live, not yet durable name flushes nothing in the
	// model but does on ext4 (Inode.renUnsynced marks it under every
	// profile; review 384 B4).
	liveReplace bool
	// carry: a replacing rename of a file under TornOrdered. snap is the
	// durable form of the source's data when the rename was made (what an
	// fsync then would have persisted), and its commit makes snap durable
	// unless the file was persisted since (snapPersist != persistSeq).
	// snapTrunc is the source's truncSeq at the rename. snap is never
	// mutated.
	carry                  bool
	snap                   []byte // durable form of the source file's data at the rename (carry only); nil = none, never mutated
	snapPersist, snapTrunc uint64 // persistSeq of the source at the rename; snapTrunc is its truncSeq (carry only)
	snapW                  int64  // bytes; the source's Inode.wLive at the rename, the written run snap holds (carry only); 0 = none
	// unsynced: the source of a rename had data not yet durable at the
	// rename (dirty sectors or a size change): the data auto_da_alloc
	// would flush with it (TagRenameOverUnsynced). Writes after the rename
	// are not part of that flush, so they never count. false = clean.
	unsynced bool
	// srcPersist is the source's persistSeq at the rename; a later fsync
	// of the source (persistSeq moved) made its rename-time data durable,
	// so the commit does not set Inode.renUnsynced.
	srcPersist uint64
}

// durAtCommit returns the size in's durable data will have once the
// running transaction's journal ops apply, before its pending size does
// (commitAll: commit, then commitSizes): the snapshot length of the last
// replacing rename of in that carries one which applySnap will still apply
// (snapApplies), else the durable data's. It draws nothing.
func (fs *FS) durAtCommit(in *Inode) int64 {
	for i := len(fs.journal) - 1; i >= 0; i-- {
		if op := fs.journal[i]; op.carry && op.ino == in.Ino && op.snapApplies(in) { // only Rename sets carry
			return int64(len(op.snap))
		}
	}
	return int64(len(in.dur))
}

// Fsync makes in durable (data for files; the whole journal for
// directories). It reports whether the sync was silently lost.
func (fs *FS) Fsync(in *Inode) (lost bool) {
	lost, _ = fs.Sync(in)
	return lost
}

// Sync is Fsync with injected errors: with Mode.EIOProb the fsync fails with
// EIO and persists nothing. What a failed fsync of a file does to its dirty
// data is Mode.FsyncErr's; a failed directory fsync leaves the journal as
// it was under every model.
func (fs *FS) Sync(in *Inode) (lost bool, e Errno) {
	fs.tick() // periodic commits due before this op (Mode.FS)
	fs.Stats.Fsyncs++
	in.syncAt, in.syncCommit = 0, false // the device wait SyncBegin started is over, whatever the outcome
	dirty := len(in.dirty) > 0          // what a posix retry can still persist (lastSyncFailed)
	if e := fs.syncErr(in); e != OK {
		fs.syncFailed(in, e, dirty)
		return false, e
	}
	e, drawn := fs.faultDrawn(false, false)
	// The lost-fsync draw is taken whenever the draw chose OK, also when a
	// pick or a fault plan (Hook) replaced it, so a picked or planned
	// fsync error leaves the later draws as they were (SetPicks).
	lostFsync := drawn == OK && fs.mode.LostFsyncProb > 0 && fs.rng.Float64() < fs.mode.LostFsyncProb
	if e != OK {
		if e == EIO && !in.Dir && fs.mode.FsyncErr != FsyncErrPosix {
			fs.failWriteback(in)
		}
		fs.syncFailed(in, e, dirty)
		return false, e
	}
	if lostFsync {
		fs.Stats.LostFsyncs++
		if !fs.deferLost(in) { // FSPosix: nothing rescues the fsync's data and names
			fs.pendStrict(TagLostFsync)
		}
		return true, OK
	}
	fs.syncs++ // a jbd2 commit on ext4 (Inode.logMark)
	if in.Dir || fs.mode.FileSyncCommitsJournal {
		fs.commitAll(fs.now(), fs.syncCarries(in)) // the same transaction a periodic commit closes (Mode.FS)
		if !in.Dir && fs.prof().orderedPull {
			fs.pullLoose() // inFlight, rule 3
		}
	}
	if !in.Dir {
		fs.syncMark = len(fs.journal) // 0 when the commit above emptied it
		if in.lastSyncFailed {
			fs.pendStrict(TagFsyncRetryPersisted)
		}
		fs.persistFile(in)
		// The fsync carries the inode's stored times too: the durable pair
		// takes the live one (a stale FS.timesPend entry is skipped at the
		// next commit). persistFile alone folds nothing — it also serves a
		// writeback landing, which writes no inode (persistFile).
		in.atimeDur, in.atimeDurSet, in.mtimeDur, in.mtimeDurSet, in.timesPending = in.atime, in.atimeSet, in.mtime, in.mtimeSet, false
	}
	return false, OK
}

// syncCarries reports whether a successful fsync of in forces a jbd2
// commit on Linux, so the commit Sync closes carries Inode.floorSize
// (commitAll). It reads the running transaction, so Sync calls it before
// commitAll empties it. A file carries with a size in the running
// transaction: a pending truncate or allocate size (Inode.sizePending), or
// data past its durable data that no carrying commit has covered (floorSize,
// not commitSize, which a clean fsync's commit sets too): new blocks to
// allocate or an i_disksize change, which fsync and fdatasync both commit
// (ext4_sync_file). A directory or a new inode carries when an uncommitted
// journal op names it: the directory was modified, or the inode created, in
// the running transaction (__ext4_new_inode sets its sync tids, row D1).
// Anything else does not: Linux forces no commit for a clean inode (row
// D21), and the model does not tell fdatasync from fsync, so a file
// rewritten in place is on the lax side (old). It draws nothing.
func (fs *FS) syncCarries(in *Inode) bool {
	if !in.Dir && (in.sizePending || (len(in.data) > len(in.dur) && int64(len(in.data)) > in.floorSize)) {
		return true
	}
	return slices.ContainsFunc(fs.journal, func(op jop) bool {
		return op.dir == in.Ino || op.dir2 == in.Ino || (op.kind == opLink && op.ino == in.Ino)
	})
}

// syncFailed records a failed fsync of in for TagFsyncRetryPersisted: under
// FsyncErrPosix an EIO on a file with dirty data leaves that data for a
// retry. It draws nothing.
func (fs *FS) syncFailed(in *Inode, e Errno, dirty bool) {
	if e == EIO && !in.Dir && dirty && fs.mode.FsyncErr == FsyncErrPosix {
		in.lastSyncFailed = true
	}
}

// persistFile makes file in's data durable, as a successful fsync does. It
// draws nothing.
func (fs *FS) persistFile(in *Inode) {
	nd := fs.flushed(in)
	if in.dropped {
		in.dropped = !bytes.Equal(nd, in.data)
	}
	in.dur = nd
	in.wDur, in.wLive = min(max(in.wDur, in.wLive), int64(len(nd))), 0 // the written bytes are durable now
	in.dirty = map[int64]struct{}{}
	in.persistSeq++
	in.truncDur = in.truncSeq
	in.lastSyncFailed, in.renUnsynced = false, false
	in.wbAt, in.dirtyAt, in.syncAt, in.pullAt, in.commitSize, in.floorSize, in.sizeUp = 0, 0, 0, 0, 0, 0, 0
	in.wbMap, in.wbSnap = false, nil
	in.syncCommit = false
	in.sizePending = false // the durable size is the live one now
	in.clearImageMarks()
	// A stored time is NOT folded here: persistFile also persists a
	// writeback landing's data (landWriteback), and a data writeback writes
	// no inode — the pair is folded only by the fsync of the file (Sync) or
	// a journal commit (commitTimes). A lost fsync a landing later rescues
	// therefore makes the data durable but not the time, until the commit
	// that rescues it folds the pair.
}

// flushed returns the durable content file in would have if its data were
// written back now: its current data, or persistDirty's result if a failed
// fsync dropped pages. persistFile (from Sync and the writeback timer's
// tick in writeback.go) and Rename (as the snapshot a replacing rename
// takes) call it. It changes nothing and draws nothing.
func (fs *FS) flushed(in *Inode) []byte {
	if in.dropped {
		return fs.persistDirty(in)
	}
	return append([]byte(nil), in.data...)
}

// snapApplies reports whether the snapshot of carry rename op still
// becomes renamed file in's durable data when op commits: no fsync or
// writeback has persisted in since the rename (applySnap, durAtCommit).
func (op jop) snapApplies(in *Inode) bool {
	return in.persistSeq == op.snapPersist
}

// applySnap makes a replacing rename's snapshot (jop.snap) file in's
// durable data when the rename commits under TornOrdered. A dirty sector
// that now matches durable state is clean; one written after the rename
// stays dirty and tears by the normal rules. A clean sector that differs is
// a dropped one (persistDirty). It draws nothing.
func (fs *FS) applySnap(in *Inode, op jop) {
	if !op.snapApplies(in) {
		return // an fsync since the rename persisted newer data
	}
	in.dur = op.snap
	// The rename's flush wrote the snapshot's blocks (auto_da_alloc).
	in.wDur = min(max(in.wDur, op.snapW), int64(len(op.snap)))
	in.clearImageMarks() // the snapshot holds the truncates before the rename
	if op.snapTrunc > in.truncDur {
		in.truncDur = op.snapTrunc
	}
	// Defensive (FS.loose): in is listed whenever this leaves it loose: op.snap
	// is its data at the rename, and in was loose at an op since the last
	// prune; only pruneLoose (commitEnds, after this) unlists. The size that
	// moved since the rename need not have left in loose: a truncate to the
	// durable size moves it and leaves in not loose, logging that size
	// because durAtCommit is this snapshot, off the durable size (data.go);
	// the op that did leave in loose listed it (looseErr pins it).
	fs.listLoose(in)
	ss := int64(fs.mode.SectorSize)
	sec := func(b []byte, s int64) []byte {
		return b[min(s*ss, int64(len(b))):min((s+1)*ss, int64(len(b)))]
	}
	differs := func(s int64) bool { return !bytes.Equal(sec(in.data, s), sec(in.dur, s)) }
	for s := range in.dirty {
		if !differs(s) {
			delete(in.dirty, s)
		}
	}
	in.dropped = false
	n := (int64(max(len(in.data), len(in.dur))) + ss - 1) / ss
	for s := int64(0); s < n; s++ {
		if _, d := in.dirty[s]; !d && differs(s) {
			in.dropped = true
			break
		}
	}
}

// pageSize is Mode.PageSize resolved: 4096 by default, never below the
// sector size, and a multiple of it.
func (fs *FS) pageSize() int64 {
	ss := int64(fs.mode.SectorSize)
	ps := int64(fs.mode.PageSize)
	if ps <= 0 {
		ps = 4096
	}
	if ps < ss {
		ps = ss
	}
	return (ps + ss - 1) / ss * ss
}

// persistDirty is the durable content a flush of a file leaves when its
// page cache holds clean pages that never reached durable state (a failed
// fsync dropped them, FsyncErrLinux). flushed computes it for every event
// that makes a file's content durable: the fsync, the data writeback
// timer, and the snapshot a replacing rename takes (made durable when the
// rename commits). Linux tracks dirtiness per page, so a page that holds a
// dirty sector is written whole, dropped bytes included; every other page
// keeps its durable bytes. The in-memory size becomes durable, shrunk or
// grown: past the old durable size the dropped bytes read as zeros, so a
// retry after a failed append persists the grown size with a hole of zeros
// (the research notes: noc/crash 8192 AZ, ext4 and
// btrfs, Linux 6.18.60 and 7.2.15). It changes nothing and draws nothing.
func (fs *FS) persistDirty(in *Inode) []byte {
	ss, ps := int64(fs.mode.SectorSize), fs.pageSize()
	pages := map[int64]struct{}{}
	for s := range in.dirty {
		pages[s*ss/ps] = struct{}{}
	}
	size := int64(len(in.data))
	nd := make([]byte, size)
	copy(nd, in.dur)
	for pg := range pages {
		a, b := pg*ps, min((pg+1)*ps, size)
		if a < b {
			copy(nd[a:b], in.data[a:b])
		}
	}
	return nd
}

// failWriteback is a failed fsync of file in under a Linux FsyncErr model:
// every dirty sector leaves the dirty set without reaching durable state
// (all pages of the failed writeback are marked clean, C5), and the error
// sequence advances. The page cache keeps its content and size, on btrfs
// as on ext4 (the research notes, Verdicts:
// content and size revert FALSE; the btrfs revert went in 6.6-rc3,
// b595d259). It draws nothing.
func (fs *FS) failWriteback(in *Inode) {
	fs.Stats.FsyncDropped += len(in.dirty)
	in.dirty = map[int64]struct{}{}
	in.wLive = 0 // the dropped writes never reached a block (FS.wrote; the lax side)
	in.errSeq++
	in.dropped = !bytes.Equal(in.data, in.dur)
}

// ErrSeq returns in's error sequence: seq counts its failed fsyncs under a
// Linux FsyncErr model, seen is the highest seq reported to a file
// descriptor (ErrSeen). The host keeps a cursor per open file and reports a
// failed fsync once to each (errseq): a file opened while seq > seen starts
// its cursor at seen, so the unreported error reaches it (Linux 4.17+).
func (fs *FS) ErrSeq(in *Inode) (seq, seen uint64) { return in.errSeq, in.errSeen }

// ErrSeen records that error sequence seq of in has been reported to a file
// descriptor.
func (fs *FS) ErrSeen(in *Inode, seq uint64) {
	if seq > in.errSeen {
		in.errSeen = seq
	}
}

// SetTimes stores in's access and modification times (utimensat): atime and
// mtime are ns since the epoch, and setAtime and setMtime say which to
// store (the other keeps its live value). A stored time keeps its set bit
// apart from its value (Inode.atimeSet), so exactly 0 is a stored time, as
// Linux reports it back, and an unset one reports the clock. A write or
// truncate clears the live pair (clearedTimes). The stored pair becomes
// durable with the next fsync of the file, or of a directory, or with any
// journal commit (Sync, commitTimes); a crash before one gives the durable
// pair back (atimeDur, mtimeDur). No fault gate: utimensat allocates no
// block.
func (fs *FS) SetTimes(in *Inode, atime, mtime int64, setAtime, setMtime bool) {
	fs.tick() // periodic commits due before this op (Mode.FS)
	if !setAtime && !setMtime {
		return
	}
	if setAtime {
		in.atime, in.atimeSet = atime, true
	}
	if setMtime {
		in.mtime, in.mtimeSet = mtime, true
	}
	fs.markTimes(in)
}

// markTimes lists in for the next commit's time fold, if it is not listed
// already: its live stored pair may differ from the durable one. Idempotent
// (Inode.timesPending), like FS.sizePend. No draws.
func (fs *FS) markTimes(in *Inode) {
	if in.timesPending {
		return
	}
	in.timesPending = true
	fs.timesPend = append(fs.timesPend, in)
}

// StoredTimes is the stored access and modification pair of in (SetTimes),
// ns since the epoch, with the set bits that say which of the two is held:
// a stored time of exactly 0 reads back as 0, an unset one as the clock
// (the host's writeFilestat). It is the live pair: the durable twin
// (atimeDur, mtimeDur) is the crash rule's, and a write or truncate clears
// the live pair (clearedTimes). No draws.
func (in *Inode) StoredTimes() (atime, mtime int64, atimeSet, mtimeSet bool) {
	return in.atime, in.mtime, in.atimeSet, in.mtimeSet
}

// clearedTimes clears in's live stored pair, as a write or truncate sets
// mtime and ctime to now on Linux (the model reports the clock instead: no
// stored time) and lists the cleared pair for the next commit's fold, so a
// later commit makes "unset" durable, as the write's time would be. No
// draws.
func (fs *FS) clearedTimes(in *Inode) {
	if !in.atimeSet && !in.mtimeSet {
		return // nothing stored: the hot write path stops here
	}
	in.atime, in.atimeSet, in.mtime, in.mtimeSet = 0, false, 0, false
	fs.markTimes(in)
}

// commitTimes makes every stored time in FS.timesPend durable, as the
// commit that carries dirty inode metadata does: a directory fsync's or a
// file fsync's journal commit (commitAll, whatever closed it), the periodic
// commit included. A file's own fsync folds only its pair (Sync), as
// FSPosix commits no journal for it. Entries whose time is no longer
// pending are skipped (Inode.timesPending): a stale listing is dropped. The
// fold is a per-inode copy, so the order is never observed. No draws.
func (fs *FS) commitTimes() {
	for _, in := range fs.timesPend {
		if !in.timesPending {
			continue
		}
		in.atimeDur, in.atimeDurSet, in.mtimeDur, in.mtimeDurSet = in.atime, in.atimeSet, in.mtime, in.mtimeSet
		in.timesPending = false
	}
	fs.timesPend = nil
}

func (fs *FS) commit(k int) {
	for _, op := range fs.journal[:k] {
		switch op.kind {
		case opLink:
			fs.inodes[op.dir].durEnts[op.name] = op.ino
		case opUnlink:
			delete(fs.inodes[op.dir].durEnts, op.name)
		case opRename:
			d := fs.inodes[op.dir]
			ino, ok := d.durEnts[op.name]
			if !ok {
				ino = op.ino
			}
			delete(d.durEnts, op.name)
			fs.inodes[op.dir2].durEnts[op.name2] = ino
			// ext4's auto_da_alloc flushes a file renamed over an existing
			// one before the rename commits, and data=ordered, XFS and
			// btrfs persist the data with it ([Append, rename] -> Any op,
			// C45; C52), whether a dir fsync or a crash's journal prefix
			// commits the rename. Only the data as it was at the rename
			// is flushed (op.snap); later writes follow the normal rules.
			if src := fs.inodes[op.ino]; op.carry && src != nil {
				fs.applySnap(src, op)
			}
			// A rename over a live or durable name that the model did not
			// flush (no carry: TornPosix, or a target live but not yet
			// durable) marks data ext4 would have flushed.
			if src := fs.inodes[op.ino]; (op.replace || op.liveReplace) && !op.carry && op.unsynced && src != nil && src.persistSeq == op.srcPersist {
				src.renUnsynced = true // TagRenameOverUnsynced, judged at the crash
			}
		}
	}
	fs.journal = append([]jop(nil), fs.journal[k:]...)
	fs.committed += uint64(k)
	fs.syncMark = max(0, fs.syncMark-k)
	if len(fs.journal) == 0 {
		fs.commitAt = 0
	}
}
