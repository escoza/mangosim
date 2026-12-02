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
// durable data. On return every file has data == dur, no dirty sectors and
// no wbAt, dirtyAt, syncAt, writeAt, pullAt, commitSize or syncCommit mark.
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
	cross, refused := fs.crossPlan(torn, keep) // a cross-file pick (SetCrashPick) raises keep; it draws nothing
	if cross != nil {
		keep = cross.keep
	}
	rep.KeptOps = keep
	tags := strictSet{}
	fs.crashStrictBefore(keep, tags)
	var renLost []uint64 // files that raise TagRenameOverUnsynced if reachable
	fs.commit(keep)
	fs.journal, fs.syncMark, fs.commitAt, fs.due, fs.lost, fs.sizePend = nil, 0, 0, 0, nil, nil // the running transaction is lost
	for _, in := range fs.loose {
		in.looseListed = false
	}
	fs.loose = nil // every size is durable after the loop below (FS.loose)
	for _, ino := range sortedInos(fs.inodes) {
		in := fs.inodes[ino]
		in.cache = map[int64]struct{}{} // power loss empties the page cache
		in.errSeq, in.errSeen = 0, 0    // a reloaded inode has a fresh errseq
		if in.Dir {
			in.ents = map[string]uint64{}
			for n, c := range in.durEnts {
				in.ents[n] = c
			}
			continue
		}
		rep.DirtySectors += len(in.dirty)
		if torn && (len(in.dirty) > 0 || len(in.data) != len(in.dur)) && fs.inFlight(in, now) {
			cross.tear(fs, in, &rep, tags, now) // fs.tear, a pick's a or b forced after its draws
		}
		if fs.renameLost(in) {
			renLost = append(renLost, in.Ino)
		}
		in.lastSyncFailed, in.renUnsynced = false, false // the unsynced data is gone
		in.data = append([]byte(nil), in.dur...)         // the page cache is rebuilt from durable state
		in.holes = nil
		in.dirty = map[int64]struct{}{}
		in.dropped = false
		in.truncDur = in.truncSeq
		in.wbAt, in.dirtyAt, in.syncAt, in.writeAt, in.pullAt, in.commitSize = 0, 0, 0, 0, 0, 0 // a write waiting at the power loss never returns
		in.wbMap, in.wbSnap = false, nil
		in.syncCommit = false
		in.sizePending = false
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
// changed, then a coin per dirty sector in offset order. A sector in a bad
// range is lost whatever its coin: its write fails.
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
	var lost []int64 // TornWriteback: appended sectors inside size not kept
	for _, s := range dirtySecs(in) {
		if fs.tearCoin(2, 0, 1) == 0 || fs.badSector(in, s) {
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
// mpage_map_and_submit_extent, xfs at I/O completion in xfs_setfilesize),
// the sector otherwise (FSPosix, the device's own grain). It draws nothing.
func (fs *FS) tearGrain() int64 {
	if fs.prof().data != 0 {
		return fs.pageSize()
	}
	return int64(fs.mode.SectorSize)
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

// tearOrdered is a torn crash under TornOrdered of a file that grew
// (len(data) > len(dur)), or of one truncated to 0 since its data was
// last durable (trunc), whatever its size. A dirty sector wholly below the durable size is
// an overwrite and keeps its own coin, in offset order (C44). The other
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
// bytes, and the append ends before it.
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
	first := dsize / ss // the first sector holding a byte at or past dsize
	var over, app []int64
	badApp := false // the append reached a sector in a bad range
	cut := csize    // the first byte the append could not write; csize = no cut
	for _, s := range dirtySecs(in) {
		switch {
		case s < first:
			over = append(over, s)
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
	for _, s := range over {
		if fs.tearCoin(2, 0, 1) == 1 && !fs.badSector(in, s) {
			keep = append(keep, s)
		}
	}
	size := dsize
	if trunc || len(app) > 0 {
		n := len(app) + 1
		if trunc {
			n++ // the truncate itself leads the prefix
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
		if k > 0 {
			// The kept prefix takes the rest of the page of its last sector:
			// a page under a modelled profile is written whole or not at
			// all, holes included (a sparse gap is not dirty and reads as
			// zeros, its own data). With the sector grain the loop never
			// runs. No draw.
			for spp := fs.tearGrain() / ss; k < len(app) && app[k]/spp == app[k-1]/spp; k++ {
			}
			size = fs.tearSize((app[k-1]+1)*ss, limit)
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
	nd := make([]byte, size)
	if !trunc {
		copy(nd, in.dur)
	}
	for _, s := range keep {
		a, b := s*ss, min((s+1)*ss, size)
		copy(nd[a:b], in.data[a:b])
	}
	rep.KeptSectors += len(keep)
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
