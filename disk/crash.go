package disk

import (
	"fmt"
	"sort"
)

// ---- crash and recovery ----

type CrashReport struct {
	DirtySectors int    // sectors dirty at the crash
	KeptSectors  int    // dirty sectors that survived (torn crash); 0 = none
	JournalOps   int    // uncommitted journal ops at the crash
	KeptOps      int    // journal ops that survived (torn crash); 0 = none
	Files        int    // files reachable after the crash
	Profile      string // Mode.TornProfile's name
	FS           string // Mode.FS's name
	// Strict is the strictness tags (strict.go) this crash raised, sorted
	// and deduplicated; nil = none. It is never traced: String ignores it.
	Strict []string
	// CrossFile is the cross-file pick's trace tail (trace.CrossFileApplied
	// or CrossFileRefused, after "CROSS-FILE "); "" = no pick was set.
	// String ignores it: the host traces it on a line of its own.
	CrossFile string
}

// String is the host's "disk crash:" trace text. It names the torn and
// filesystem profiles only when they are not posix, so the default's text
// is unchanged. It never
// names the strictness tags (CrashReport.Strict), so they cannot change a
// trace.
func (r CrashReport) String() string {
	s := fmt.Sprintf("sectors kept %d/%d, journal ops kept %d/%d, files %d",
		r.KeptSectors, r.DirtySectors, r.KeptOps, r.JournalOps, r.Files)
	if r.Profile != "" && r.Profile != TornPosix.String() {
		s += " profile=" + r.Profile
	}
	if r.FS != "" && r.FS != FSPosix.String() {
		s += " fs=" + r.FS
	}
	return s
}

// Crash simulates power loss: the page cache is rebuilt from durable state.
// A torn crash (Mode.Torn) tears only the files FS.inFlight reports: under
// the ext4 and xfs profiles a file whose write was never issued keeps its
// durable data, grown with zeros to the size a commit ext4 performs carried
// (commitFloor), as is every file a crash does not tear, plain crashes
// included. On return every file has data == dur, no dirty sectors and no
// wbAt, dirtyAt, syncAt, writeAt, pullAt, commitSize, floorSize or
// syncCommit mark.
func (fs *FS) Crash() CrashReport {
	fs.tick()
	if fs.lostPending() { // a lost fsync the periodic commit and writeback had not yet rescued
		fs.pendStrict(TagLostFsync)
	}
	fs.Stats.Crashes++
	// A read-only or shut-down filesystem issues no I/O after the fault, so
	// a torn crash then has nothing in flight: it is a plain one, and draws
	// nothing (review N1 of PR #350).
	torn := fs.mode.Torn && !fs.readonly && !fs.shutdown
	fs.readonly, fs.shutdown = false, false // the filesystem is mounted again
	rep := CrashReport{Profile: fs.mode.TornProfile.String(), FS: fs.mode.FS.String()}
	rep.JournalOps = len(fs.journal)
	now := fs.now()
	keep := 0
	if torn && len(fs.journal) > 0 {
		keep = fs.rng.IntN(len(fs.journal) + 1)
	}
	if fs.ext4Image {
		// ext4's file fsync commits the running transaction with the file
		// (jbd2): the names logged before the last successful file fsync
		// are durable, whatever the draw (FS.syncMark). The draw stays.
		keep = max(keep, fs.syncMark)
	}
	cross, refused := fs.crossPlan(torn, keep) // a cross-file pick (SetCrashPick) raises keep; it draws nothing
	if cross != nil {
		keep = cross.keep
	}
	rep.KeptOps = keep
	tags := strictSet{}
	fs.crashStrictBefore(keep, tags)
	var renLost []uint64 // files that raise TagRenameOverUnsynced if reachable
	fs.commit(keep)
	// The running transaction is lost; a prefix of it committed above. No
	// stored time was folded, so the durable pair is what a stat reports.
	fs.journal, fs.syncMark, fs.commitAt, fs.due, fs.lost, fs.sizePend = nil, 0, 0, 0, nil, nil
	fs.timesPend = nil
	for _, in := range fs.loose {
		in.looseListed = false
	}
	fs.loose = nil // every size is durable after the loop below (FS.loose)
	for _, ino := range sortedInos(fs.inodes) {
		in := fs.inodes[ino]
		in.cache = map[int64]struct{}{} // power loss empties the page cache
		in.errSeq, in.errSeen = 0, 0    // a reloaded inode has a fresh errseq
		in.unlinkedPath = ""            // unlinked open handles do not survive power loss
		// A stored time that no fsync or commit made durable is lost: the
		// reloaded inode holds the durable pair (the crash rule).
		in.atime, in.atimeSet, in.mtime, in.mtimeSet = in.atimeDur, in.atimeDurSet, in.mtimeDur, in.mtimeDurSet
		in.timesPending = false
		if in.Dir {
			in.ents = map[string]uint64{}
			for n, c := range in.durEnts {
				in.ents[n] = c
			}
			continue
		}
		rep.DirtySectors += len(in.dirty)
		if fs.ext4Image {
			fs.applyBase(in) // a committed size change is never torn back
		}
		if torn && (len(in.dirty) > 0 || len(in.data) != len(in.dur)) && fs.inFlight(in, now) {
			cross.tear(fs, in, &rep, tags, now) // fs.tear, a pick's a or b forced after its draws
		} else {
			fs.commitFloor(in) // no draw
		}
		if fs.renameLost(in) {
			renLost = append(renLost, in.Ino)
		}
		in.lastSyncFailed, in.renUnsynced = false, false // the unsynced data is gone
		in.data = append([]byte(nil), in.dur...)         // the page cache is rebuilt from durable state
		// The unsynced writes are gone; the durable ones stay (Inode.wDur).
		in.wLive, in.wDur = 0, min(in.wDur, int64(len(in.dur)))
		in.holes = nil
		in.dirty = map[int64]struct{}{}
		in.dropped = false
		in.truncDur = in.truncSeq
		in.wbAt, in.dirtyAt, in.syncAt, in.writeAt, in.pullAt, in.commitSize, in.floorSize, in.sizeUp = 0, 0, 0, 0, 0, 0, 0, 0 // a write waiting at the power loss never returns
		in.wbMap, in.wbSnap = false, nil
		in.syncCommit = false
		in.sizePending = false
		in.clearImageMarks()
	}
	// Drop inodes unreachable from the durable tree.
	reach := map[uint64]bool{}
	var mark func(uint64)
	mark = func(i uint64) {
		if reach[i] {
			return
		}
		reach[i] = true
		in := fs.inodes[i]
		if in.Dir {
			for _, c := range in.ents {
				mark(c)
			}
		}
	}
	mark(fs.root)
	for _, ino := range renLost {
		if reach[ino] {
			tags.add(TagRenameOverUnsynced)
		}
	}
	for _, ino := range sortedInos(fs.inodes) {
		if !reach[ino] {
			delete(fs.inodes, ino)
		} else if !fs.inodes[ino].Dir {
			rep.Files++
		}
	}
	rep.CrossFile = refused
	if cross != nil {
		rep.CrossFile = cross.line()
		tags.add(TagCrossFileTear)
	}
	if rep.Strict = tags.sorted(); rep.Strict != nil {
		if fs.Strict == nil {
			fs.Strict = map[string]int{}
		}
		for _, t := range rep.Strict {
			fs.Strict[t]++
		}
	}
	return rep
}

// dirtySecs returns in's dirty sectors in offset order.
func dirtySecs(in *Inode) []int64 {
	secs := make([]int64, 0, len(in.dirty))
	for s := range in.dirty {
		secs = append(secs, s)
	}
	sort.Slice(secs, func(i, j int) bool { return secs[i] < secs[j] })
	return secs
}

// tearPosix is a torn crash of file in under TornPosix, and under
// TornWriteback (the same draws, plus one garbage seed), and under
// TornOrdered for a file that did not grow: a coin for the size if it
// changed, then a coin per dirty sector in offset order, kept or dropped
// per overGrain (overKeep: per page under TornOrdered on ext4, xfs and an
// ext4 image, per sector otherwise). A sector in a bad range is lost
// whatever its coin, and under the page grain so is every dirty sector of
// its page: its write fails. On an ext4 image
// (FS.ext4Image) a truncate is one change (Mode.AtomicTruncate), and the
// bytes a shrink cut (Inode.cutLow) are their durable bytes at the old size
// and zero or rewritten at the new one.
//
// Under TornPosix a dropped appended sector inside the new size raises
// TagTornAppendNonprefix (tornNonprefix) into tags.
func (fs *FS) tearPosix(in *Inode, rep *CrashReport, tags strictSet) {
	ss := int64(fs.mode.SectorSize)
	dsize := int64(len(in.dur))
	size := dsize
	if len(in.data) != len(in.dur) && fs.tearCoin(2, 1, 0) == 0 {
		size = int64(len(in.data))
	}
	nd := make([]byte, size)
	copy(nd, in.dur)
	hi := size // a kept sector's bytes from here keep their durable bytes
	if cut := in.cutLow; fs.ext4Image && cut > 0 && cut < dsize {
		// Bytes a shrink cut are freed blocks (tearBytes): the new size
		// means the shrink committed, so they read zero or a later write;
		// at the old size they are their durable bytes.
		if size < dsize {
			clear(nd[cut:size])
		} else {
			hi = cut
		}
	}
	var lost []int64 // TornWriteback: appended sectors inside size not kept
	secs := dirtySecs(in)
	kept := fs.overKeep(in, secs)
	for i, s := range secs {
		if !kept[i] {
			if fs.mode.TornProfile == TornWriteback && max(s*ss, dsize) < min((s+1)*ss, size) {
				lost = append(lost, s)
			}
			if fs.mode.TornProfile == TornPosix && tornNonprefix(in.data, ss, dsize, size, s) {
				tags.add(TagTornAppendNonprefix)
			}
			continue
		}
		rep.KeptSectors++
		a, b := s*ss, (s+1)*ss
		if b > size {
			b = size
		}
		if a >= b {
			continue
		}
		// A sector beyond the current data (shrunk file) reads as
		// zeros, or keeps its durable bytes with AtomicTruncate.
		for i := a; i < b; i++ {
			if i >= hi {
				break
			}
			if i < int64(len(in.data)) {
				nd[i] = in.data[i]
			} else if !fs.mode.AtomicTruncate {
				nd[i] = 0
			}
		}
	}
	if len(lost) > 0 {
		// ext4 data=writeback: the new size was committed but the appended
		// blocks were never written, so they hold stale bytes, not zeros.
		// One draw seeds a local xorshift64 stream for the whole file.
		x := fs.rng.Uint64() | 1
		for _, s := range lost {
			for i := max(s*ss, dsize); i < min((s+1)*ss, size); i++ {
				x ^= x << 13
				x ^= x >> 7
				x ^= x << 17
				nd[i] = byte(x) | 1 // never zero, so it cannot pass for a hole
			}
		}
	}
	in.dur = nd
}

// tearGrain is the unit in which a torn ordered crash moves an append's
// durable size and data: the page (pageSize) under a modelled profile
// (fsProfile.data != 0: ext4 and xfs move i_size per page, ext4 at
// mpage_map_and_submit_extent, xfs at I/O completion in xfs_setfilesize)
// and on an ext4 image (FS.ext4Image, whatever its profile), the sector
// otherwise (FSPosix, the device's own grain). Under TornOrdered it is also
// an overwrite's grain (overGrain). It draws nothing.
func (fs *FS) tearGrain() int64 {
	if fs.prof().data != 0 || fs.ext4Image {
		return fs.pageSize()
	}
	return int64(fs.mode.SectorSize)
}

// overGrain is the unit in which a torn crash keeps or drops an overwrite
// below the durable size (overKeep): tearGrain under TornOrdered (the page
// under ext4, xfs and an ext4 image: 4 KiB-atomic storage with a 4 KiB
// block, Mode.PageSize; the sector under FSPosix, the device's own grain),
// and the sector under every other profile (TornPosix, TornWriteback, and
// TornOrdered512, the sector-atomic device, C44). It draws nothing.
func (fs *FS) overGrain() int64 {
	if fs.mode.TornProfile == TornOrdered {
		return fs.tearGrain()
	}
	return int64(fs.mode.SectorSize)
}

// overKeep is which of the dirty sectors secs (offset order) of file in a
// torn crash keeps, as overwrites: one coin tearCoin(2, 0, 1) per sector,
// drawn in offset order as the sector coin always was, then grouped by
// overGrain. Every sector of a group takes the coin of the group's first
// (lowest) sector; the group's other coins are drawn and dropped (H1), so
// the draws are the sector coin's under every grain, and a group is kept
// with probability 1/2. A group with a dirty sector in a bad range keeps
// none (the page's write fails); a clean sector in the group is not
// asked. With the sector grain a group is one sector: keep is the coin
// and not bad, the sector coin itself.
func (fs *FS) overKeep(in *Inode, secs []int64) []bool {
	ss, g := int64(fs.mode.SectorSize), fs.overGrain()
	keep := make([]bool, len(secs))
	for i := 0; i < len(secs); {
		k, bad := fs.tearCoin(2, 0, 1) == 1, fs.badSector(in, secs[i])
		j := i + 1
		for ; j < len(secs) && secs[j]*ss/g == secs[i]*ss/g; j++ {
			fs.tearCoin(2, 0, 1) // drawn and dropped: the group follows its first (H1)
			bad = bad || fs.badSector(in, secs[j])
		}
		for ; i < j; i++ {
			keep[i] = k && !bad
		}
	}
	return keep
}

// tearSize is the durable size a torn ordered crash gives an append whose last
// kept sector ends at sectorEnd: sectorEnd rounded up to tearGrain, capped at
// limit (tearLimit: the current size, or a bound set by a sector that cut the
// append short). Under a modelled profile a size inside a page is a state no
// measured inode held (L1 torn kernel rows: full, zerotail and old only), so
// it ends inside a page only at limit: at the current size, at the durable
// size (xfs, a cut in the durable end's page), or at the cutting sector
// (ext4, a sim choice, tearLimit). Under FSPosix the rounding is to the
// sector, a no-op. It draws nothing.
func (fs *FS) tearSize(sectorEnd, limit int64) int64 {
	g := fs.tearGrain()
	return min(limit, (sectorEnd+g-1)/g*g)
}

// tearLimit is the bound on a torn append's durable size, given cut, the
// first byte the append could not write (the start of a bad sector or of the
// first gap after dropped pages; csize or more = no cut), the current size
// csize and the durable size dsize. With no cut it is csize. With
// fsProfile.ioendCut (xfs) it is the start of the cutting sector's page, but
// never below dsize: for a bad sector the errored ioend moves no size
// (xfs_end_ioend), an upper bound over ioend splits; for a dropped gap a sim
// choice that under-reaches, since a later successful ioend moves the size
// over a dropped page whether it was dirtied again or not. Otherwise (ext4,
// posix) it is the start of the cutting sector, a sim choice no fixture
// grounds (no probe has a bad range). It draws nothing.
func (fs *FS) tearLimit(cut, csize, dsize int64) int64 {
	if cut >= csize {
		return csize
	}
	if fs.prof().ioendCut {
		pg := fs.pageSize()
		return max(dsize, cut/pg*pg)
	}
	return cut
}

// tearSplit sorts file in's dirty sectors for tearOrdered, given its
// durable size dsize (0 after a truncate) and current size csize: over is
// the overwrites (wholly below dsize), app the appended sectors in offset
// order, up to the first one in a bad range or, after a failed fsync
// dropped pages (Inode.dropped), up to the first gap; cut is the first byte
// the append could not write (csize = no cut). On an ext4 image
// (FS.ext4Image) a sector of a zero extension no write has filled is in
// neither: it holds no data and reads zero under any size (its size is
// tearOrdered's growth). It draws nothing.
func (fs *FS) tearSplit(in *Inode, dsize, csize int64) (over, app []int64, cut int64) {
	ss := int64(fs.mode.SectorSize)
	first := dsize / ss // the first sector holding a byte at or past dsize
	if fs.ext4Image && in.baseSet && in.baseLow <= dsize {
		// Past a committed base's low (applyBase) the blocks were freed by
		// a shrink or never allocated by a growth: a write there is a fresh
		// delalloc block, appended data in offset order, not an overwrite.
		// The sector holding the low is in an allocated block: an
		// overwrite, whose truncate-zeroed tail moves no size.
		first = (in.baseLow + ss - 1) / ss
	}
	badApp := false // the append reached a sector in a bad range
	cut = csize
	for _, s := range dirtySecs(in) {
		switch {
		case s < first:
			over = append(over, s)
		case fs.ext4Image && in.inHole(s*ss, (s+1)*ss): // in neither
		case s*ss < csize && !badApp && (!in.dropped || s == first+int64(len(app))):
			if badApp = fs.badSector(in, s); badApp {
				cut = s * ss
			} else {
				app = append(app, s)
			}
		}
	}
	if in.dropped {
		// The append ends at its first gap: past it the page cache may hold
		// dropped bytes, which never reach the disk, so no size covers them.
		cut = min(cut, (first+int64(len(app)))*ss)
	}
	return over, app, cut
}

// tearOrdered is a torn crash under TornOrdered of a file that grew
// (len(data) > len(dur)), or of one truncated to 0 since its data was
// last durable (trunc), whatever its size. It never reads Inode.floorSize:
// a torn file keeps its draws, old among them (commitFloor floors only the
// files Crash does not tear). A dirty sector wholly below the durable size is
// an overwrite, kept or dropped per overGrain in offset order (overKeep:
// per page under TornOrdered on ext4, xfs and an ext4 image, per sector
// under TornOrdered512 and FSPosix; C44 for the sector). The other
// dirty sectors inside the current size (the one holding the durable end
// of file, then the appended ones) are the append: one draw keeps a prefix
// of them, extended over every appended sector in the grain (tearGrain: page
// under ext4 and xfs, sector under posix) of its last sector, and the durable size becomes the end of the kept prefix
// rounded up to the grain and capped at the current size (tearSize), so the
// data below the size is whole: the size runs ahead of the data only on
// ext4's sizeAhead draw, by a zero tail ending at a page end or at the
// current size. When a bad sector or a dropped gap cuts the append short,
// the cap is tearLimit's instead, so the size never covers the cut: on xfs
// the start of the cutting sector's page (or the durable size, if higher;
// an appended sector kept at or past that size is not durable), on ext4 the
// start of the cutting sector. A gap
// between appended dirty sectors is a sparse hole and reads as zeros; if a
// failed fsync dropped pages (Inode.dropped), the append ends at the first
// gap, so dropped bytes never reach durable state. A sector in a bad range
// is never kept (its write fails): an overwrite there keeps its durable
// bytes, with every dirty overwrite sector of its group (overKeep), and
// the append ends before it.
//
// The sizeAhead draw is bounded by ahead, the highest size the commit may
// carry over appended sectors it drops: limit when the file's own I/O has
// mapped its blocks (ownMapped: the flusher or an fsync mapped them, so the
// commit may carry i_disksize over unwritten extents, row D3), and
// otherwise, for a file in flight only by rule 3 of inFlight (another file's
// fsync pulled it in) or only by rule 1 before an early writeback timer
// lands (Inode.wbEarly) or a late one lands on a file with no durable data
// (Inode.wbIdle), the end of its last already-allocated block, the
// durable size rounded up to the page (fs/ext4/inode.c
// ext4_da_should_update_i_disksize: a write into a delayed-allocation block
// never raises i_disksize, and an unrelated fsync's commit maps none of its
// blocks, fs/ext4/fsync.c). A file pulled in only so, with no durable data,
// keeps none of its appended sectors at all (pulledUnmapped): its blocks
// were never allocated, so the commit carried its link and a zero size
// only, and the kept prefix is forced empty after the draw. dsize is 0 after
// a truncate: the rewrite's blocks are all new, so no size may cover them
// beyond the kept prefix. The page the bound rounds to is the model's
// (fs.pageSize, Mode.PageSize): it assumes the filesystem's block size
// equals it, as on every measured kernel (4 KiB); on a smaller-block ext4
// the last allocated block ends earlier, and a hole at the durable end
// (truncate-up) counts as allocated, a lax over-reach. When no appended
// sector past the prefix ends
// within ahead, the coin is not drawn; when the bound is not binding
// (ahead == limit) the draw keeps its old range, every appended sector past
// the prefix, so the draws of a file in flight by its own writeback are
// byte-identical with and without the bound.
//
// A file torn inside its own fsync with no journal commit since its own
// I/O was issued (syncOnly: ext4 and xfs) takes its size and kept sectors
// from tearSynced instead, mapped from the same draw k and the sizeAhead coin:
// old, full, or the size an earlier journal commit carried, its page's
// appended bytes written or zero. Every draw above still runs, and its
// result is dropped (H1).
//
// On an ext4 image (FS.ext4Image) a zero extension not yet durable
// (Inode.growTo above the durable size: a growing truncate or fallocate)
// is one more element of the prefix, placed after the appended sectors
// below its start: kept, the size is at least its new size; not kept, the
// size stays at or below its old size, and the page grain does not carry
// the prefix past it. Its sectors that no write filled (Inode.holes) are
// not appended data: they read zero under any size. So a truncate-up
// alone gives the old size or the new one, never a page or a sector
// between (ext4_setattr logs i_disksize whole). A growth a fsync of any
// file or directory committed is already in the durable data (applyBase),
// so it is not torn; past that base's low a write is a fresh block, in the
// appended prefix (tearSplit). Bytes a shrink cut below the durable size
// (Inode.cutLow) are freed blocks, never written before the shrink
// commits: they keep their durable bytes at or below the durable size and
// read zero or a later write's bytes past it (tearBytes).
//
// With trunc the file tears as truncate-then-append (ALICE's "O_TRUNC
// Append -> Any op" holds on ext4-ordered, XFS and btrfs; C45, C52): the
// truncate is the first element of the prefix, so the same one draw picks
// among the old durable data (nothing kept; writes made before the truncate
// are lost with it), the empty file, and the empty file plus a prefix of
// the rewrite's sectors; nothing is an overwrite, and old and new bytes
// never mix.
func (fs *FS) tearOrdered(in *Inode, rep *CrashReport, trunc bool, now int64) {
	ss := int64(fs.mode.SectorSize)
	dsize, csize := int64(len(in.dur)), int64(len(in.data))
	if trunc {
		dsize = 0
	}
	over, app, cut := fs.tearSplit(in, dsize, csize)
	limit := fs.tearLimit(cut, csize, dsize)
	if fs.mapWait(in) {
		// Before its map commit the flusher's size is in no commit
		// (Inode.wbMap): every draw below stays, the size no higher (H1).
		// With trunc dsize is 0: the pending truncate's own commit carries
		// size 0, so a truncate-then-rewrite keeps the old data or the
		// empty file, never a prefix of the rewrite.
		limit = min(limit, dsize)
	}
	var keep []int64
	for i, k := range fs.overKeep(in, over) {
		if k {
			keep = append(keep, over[i])
		}
	}
	size := dsize
	// grow: under FS.ext4Image, a zero extension (Inode.growTo) not yet
	// durable is one element of the prefix, after the appended sectors
	// below its start (written before it) and before the rest: ext4 logs a
	// growing truncate's or fallocate's size whole in one handle
	// (ext4_setattr sets i_disksize to the new size), and jbd2 commits
	// handles in order, so the size is the old one or the new one, and a
	// page written back after the growth carries no size of its own.
	grow := fs.ext4Image && in.growTo > dsize
	grown := false // the growth was kept
	if trunc || len(app) > 0 || grow {
		n := len(app) + 1
		if trunc {
			n++ // the truncate itself leads the prefix
		}
		p := len(app) // the growth's place in the prefix: the appended sectors below its start
		if grow {
			n++
			for p = 0; p < len(app) && app[p]*ss < in.growFrom; p++ {
			}
		}
		k := fs.tearCoin(n, 0, n-1)
		k0 := k // the draw, for tearSynced
		// Rule 3 pulled a delalloc file with no allocated block: the commit
		// carried its link and size but none of its data, so no appended
		// sector is on the device to keep. The draw stays (H1).
		if !trunc && fs.pulledUnmapped(in, now) {
			k = 0
		}
		if trunc {
			if k == 0 {
				return // the truncate was not kept: the old durable data stays
			}
			k--
		}
		if grown = grow && k > p; grown {
			k-- // the growth was kept; k counts appended sectors again
		} else if grow {
			// The growth is not durable, so nothing written after it is:
			// the size stays at or below the file's size before it.
			limit = min(limit, max(dsize, in.growFrom))
		}
		if k > 0 {
			// The kept prefix takes the rest of the page of its last sector:
			// a page under a modelled profile is written whole or not at
			// all, holes included (a sparse gap is not dirty and reads as
			// zeros, its own data). With the sector grain the loop never
			// runs. Without the growth a sector it takes past the growth's
			// place starts at or past the size's cap (limit), so it is not
			// kept (kk below). No draw.
			for spp := fs.tearGrain() / ss; k < len(app) && app[k]/spp == app[k-1]/spp; k++ {
			}
			size = fs.tearSize((app[k-1]+1)*ss, limit)
		}
		if grown {
			size = max(size, min(in.growTo, csize))
		}
		// An appended sector at or past the size is not durable (xfs: a
		// cut's page floor can lie below the kept prefix's last sector).
		kk := k
		for kk > 0 && app[kk-1]*ss >= size {
			kk--
		}
		// ahead is the highest size the commit may carry over appended
		// sectors it drops (the doc above): unbounded (limit) only when the
		// file's own I/O mapped its blocks (ownMapped); a file another
		// fsync's commit pulled in (rule 3), or one in flight only before an
		// early writeback timer lands, may carry its size only to the
		// end of its last already-allocated block, the durable size rounded
		// up to the page, which is 0 for a file with no durable data or
		// after a truncate.
		ahead := limit
		if !fs.ownMapped(in, now) {
			pg := fs.pageSize()
			ahead = min(limit, (dsize+pg-1)/pg*pg)
		}
		// The coin's range is every appended sector past the prefix when the
		// bound is not binding, as before the bound: the last appended sector
		// may end past the file's size (an append need not be sector
		// aligned), and tearSize caps the size at limit anyway, so those
		// draws are byte-identical (H1). Otherwise only the sectors that end
		// within ahead may carry the committed size; app is in offset order,
		// so the scan stops at the first one past it.
		n2 := len(app) - k
		if ahead < limit {
			n2 = 0 // appended sectors after the prefix that end within ahead
			for j := k; j < len(app) && (app[j]+1)*ss <= ahead; j++ {
				n2++
			}
		}
		coin := false // the sizeAhead coin's result, for tearSynced
		if fs.prof().sizeAhead && n2 > 0 {
			// On a coin, the size committed over some of the next appended
			// sectors whose data never reached the disk (Mode.FS ext4, row
			// D3): they read as zeros. Draws only under the profile, and
			// only past the prefix up to ahead.
			if fs.tearCoin(2, 0, 0) == 1 {
				coin = true
				k2 := k + 1 + fs.rng.IntN(n2) // never under a forced tear: its coin is 0 on both sides
				size = fs.tearSize((app[k2-1]+1)*ss, limit)
			}
		}
		if !trunc && fs.syncOnly(in, now) {
			// Every draw above stays, its result replaced (H1).
			size, kk = fs.tearSynced(in, k0, n, coin, limit, dsize, csize, app)
		}
		keep = append(keep, app[:kk]...)
	}
	if fs.ext4Image && in.baseSet && !trunc {
		// A committed base (applyBase): its size is the journal's, so no
		// prefix of the fresh-block sectors below it ends the file there.
		size = max(size, dsize)
	}
	in.dur = fs.tearBytes(in, keep, size, dsize, trunc)
	rep.KeptSectors += len(keep)
}

// clearImageMarks ends file in's image marks (growFrom, growTo, cutLow,
// the size log and its base): its durable data now holds every truncate
// logged. persistFile, Crash, applySnap and commitSizes call it. No draws.
func (in *Inode) clearImageMarks() {
	in.growFrom, in.growTo, in.cutLow = 0, 0, 0
	in.logMark, in.logTo = 0, 0
	in.baseSet, in.baseSize, in.baseLow, in.baseTrunc = false, 0, 0, 0
}

// baseLen is the size the image's tear of file in starts from: its
// committed base's (Inode.baseSet), else its durable size. No draws.
func (in *Inode) baseLen() int64 {
	if in.baseSet {
		return in.baseSize
	}
	return int64(len(in.dur))
}

// foldLog makes file in's size log its base when a fsync (FS.syncs, now
// syncs) followed the last truncate logged: that jbd2 commit held every
// truncate logged before it, a growth, a shrink or a truncate to 0 alike,
// so the base cuts the bytes at the lowest size any of them gave and
// ends at the last one's size. The growth and cut marks restart from
// that base. The log stays: a second fold of it gives the same base, and
// the next truncate logs over it. No draws.
func (in *Inode) foldLog(syncs uint64) {
	if in.logMark == 0 || in.logMark-1 == syncs {
		return // nothing logged, or no commit since
	}
	low := int64(len(in.dur))
	if in.baseSet {
		low = in.baseLow
	}
	if in.truncSeq != in.truncDur {
		low = 0 // a truncate to 0 was logged (a base's low is 0 since)
	} else if in.cutLow != 0 {
		low = min(low, in.cutLow)
	}
	in.baseSet, in.baseSize, in.baseLow, in.baseTrunc = true, in.logTo, low, in.truncSeq
	in.growFrom, in.growTo, in.cutLow = 0, 0, 0
}

// applyBase starts file in's crash on an ext4 image (FS.ext4Image) from
// what the journal committed for it: the size log a fsync followed is
// folded, and the durable data becomes the base, its bytes below baseLow
// then zeros to baseSize, with every truncate to 0 in it durable. The
// tear then works from that base: a commit is never torn back. No draws.
func (fs *FS) applyBase(in *Inode) {
	in.foldLog(fs.syncs)
	if !in.baseSet {
		return
	}
	nd := make([]byte, in.baseSize)
	copy(nd, in.dur[:min(int64(len(in.dur)), in.baseLow)])
	in.dur = nd
	in.truncDur = max(in.truncDur, in.baseTrunc)
}

// tearBytes is tearOrdered's durable data for file in: size bytes, its
// durable bytes (none after a truncate to 0, trunc) with the dirty sectors
// keep holding their live bytes, dsize the durable size the tear started
// from. It draws nothing.
func (fs *FS) tearBytes(in *Inode, keep []int64, size, dsize int64, trunc bool) []byte {
	ss := int64(fs.mode.SectorSize)
	nd := make([]byte, size)
	if !trunc {
		copy(nd, in.dur)
	}
	hi := size // the kept sectors' bytes end here
	if cut := in.cutLow; fs.ext4Image && !trunc && cut > 0 && cut < dsize {
		// A shrink below the durable size since then freed the blocks of
		// bytes cut to dsize, and ext4 writes no freed block before its
		// commit: past dsize something written after the shrink is kept,
		// so the shrink committed and those bytes read zero or what a
		// later write put in a fresh block; at or below dsize the shrink
		// did not commit and they are their durable bytes.
		if size > dsize {
			clear(nd[cut:dsize])
		} else {
			hi = min(size, cut)
		}
	}
	for _, s := range keep {
		a, b := s*ss, min((s+1)*ss, hi)
		if a < b {
			copy(nd[a:b], in.data[a:b])
		}
	}
	return nd
}

// commitFloor makes file in's durable data, at a crash that does not tear
// it, grow with zeros to the size the last commit real ext4 performs
// carried (Inode.floorSize): ext4's delalloc write-end raised i_disksize at
// once for a write ending in a mapped, written block (Inode.sizeUp,
// FS.wrote; ext4_da_should_update_i_disksize, tearSynced cites the lines),
// so data=ordered had nothing to order and the commit made the size
// durable before the data (row D16; the pageend fixture's arm g at mark
// end, 21 of 21 cells Cz on 6.1.190, 6.18.60 and 7.2.15). The written-block
// and hole tests are FS.wrote's, made at the write as ext4 makes them.
// One guard keeps the old size, on the lax side: none while the file waits
// in its map window (mapWait: the mapped size is pinned there,
// TestMapCommitCrossing). It draws nothing.
func (fs *FS) commitFloor(in *Inode) {
	d, n := int64(len(in.dur)), in.floorSize
	if n <= d || fs.mapWait(in) {
		return
	}
	nd := make([]byte, n)
	copy(nd, in.dur)
	in.dur = nd
}

// tearSynced is tearOrdered's durable size and kept count of appended
// sectors for a grown file torn inside its own fsync with no journal
// commit since its own I/O was issued (syncOnly, no truncate), from tearOrdered's draw k over n
// outcomes and its sizeAhead coin (drawn there, its result dropped there:
// no new draw, H1). k == n-1 gives the full size (capped at limit,
// tearLimit). With no earlier journal commit carrying a size above dsize
// (Inode.commitSize), any other k gives the old size dsize. With one, a k
// below n-1 gives that committed size (capped at limit) when k > 0 or the
// coin came up heads, else dsize. The kept sectors are every appended one
// starting below the size (the fsync writes them before its own commit
// moves the size), except on heads under a commit: that commit carried the
// size over the durable end's page while the page was not written back,
// so the page's appended bytes read zero and no appended sector is kept
// (the durable bytes below dsize stay). The coin is never drawn on the full
// draw (no appended sector lies past the prefix), so the full size keeps
// its data. With one appended sector (n == 2) the committed size's written
// state is the full one when the commit came after the last write.
//
// Kernel order (6.18.60; 7.2.15 at the second line number): ext4_sync_file
// writes and waits the data (file_write_and_wait_range,
// fs/ext4/fsync.c:166; :167) before it waits on the jbd2 commit
// (ext4_fsync_journal, :175; :176), whose commit block is written with
// REQ_PREFLUSH | REQ_FUA (journal_submit_commit_record,
// fs/jbd2/commit.c:152-154; :151-153), so with no other commit since the
// write a crash leaves old or full. A write ending in an already-mapped
// block raises i_disksize at write_end (ext4_da_should_update_i_disksize,
// fs/ext4/inode.c:3207, its buffer_mapped test :3221; :3220, :3234;
// ext4_da_do_write_end :3226, :3268-3269; :3239, :3281-3282), logged by
// ext4_mark_inode_dirty (:3290; :3299) with no ext4_jbd2_inode_add_write,
// so the next commit carries it without ordering the page's data.
//
// Grounding (the build box QEMU probe, kernels 6.18.60 and 7.2.15, durable
// sizes 57341, 57320 and 57250 and appends of 127 and 6000 bytes; crash
// states up to the fsync's end, per kernel, the same on both): a cut inside
// a plain fsync left old or full only, 1188 old and 18 full on ext4
// data=ordered, 108 old and 18 full on xfs; a page-end size inside the
// append showed only after another file's fsync (1188 of 1224 states) or
// the periodic commit (132 of 204) landed between the write and the fsync,
// always the durable size rounded up to the page (57344), never a later
// page end, with page 13's appended bytes zero where it was not written
// back; on xfs never (126 old and 18 full after another file's fsync),
// with its positive control seeing a page end (12 states). The outcomes
// split the draw's 1/n bins, so full is rarer than old here where the
// kernels saw the reverse after a commit: the sim asks reachability, not
// frequency. It draws nothing.
func (fs *FS) tearSynced(in *Inode, k, n int, coin bool, limit, dsize, csize int64, app []int64) (size int64, kk int) {
	size = dsize
	zero := coin && in.commitSize > dsize // the committed page not written back
	switch {
	case k == n-1:
		size = min(limit, csize)
	case k > 0 && in.commitSize > dsize, zero:
		size = min(limit, in.commitSize)
	}
	if zero {
		return size, 0
	}
	for ss := int64(fs.mode.SectorSize); kk < len(app) && app[kk]*ss < size; kk++ {
	}
	return size, kk
}
