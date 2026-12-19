package disk

import (
	"bytes"
	"fmt"
	"slices"
	"time"
)

// FSProfile names the filesystem whose crash rules for rows D1, D2, P2, D3
// and D7 of docs/grounding.md a disk follows (Mode.FS). Each profile
// is one entry of fsProfiles and cites the fixtures that measured it.
type FSProfile uint8

const (
	// FSPosix is the original model, the zero value of Mode.FS: strict
	// posix, not the commands' default (that is DefaultModel(), ext4, once
	// WP4 flips them). A new name needs a directory fsync and un-fsynced
	// names and data never become durable, however long ago they were made.
	// It is STRICTER than Linux ext4 and XFS (rows D1, D2, P2): a finding
	// that needs it is not a Linux bug.
	FSPosix FSProfile = iota
	// FSExt4 is ext4 data=ordered, commit=5, delalloc, dioread_nolock,
	// auto_da_alloc, kernels 6.1, 6.18 and 7.2 (probes/linux/testdata:
	// d2-ext4.json, d3-ext4.json, d7-ext4.json and kernel-sets.txt).
	FSExt4
	// FSXFS is XFS with mkfs defaults, kernels 6.1, 6.18 and 7.2
	// (probes/linux/testdata: d2-xfs.json, d3-xfs.json, d7-xfs.json and
	// kernel-sets.txt).
	FSXFS
)

// fsProfile is one filesystem's measured crash rules. The delays are what a
// cache-losing drive keeps (the flushed state); the write-through case is
// not measured (row D16) and not modelled.
type fsProfile struct {
	name    string // flag, JSON and trace spelling
	doc     string // one line for -fs's help
	fixture string // probes/linux/testdata file the rules come from; "" = none (posix)
	// syncCost: the fixed virtual time one fsync waits on the device when
	// Mode.FsyncLat is 0 and no slow-disk window scales it (SyncBegin); 0 =
	// none (posix, which keeps its zero-cost contract). It is a constant,
	// not a draw, so it consumes no randomness. Invariant
	// (TestSyncCostTable): a profile with a fixture has 0 < syncCost <=
	// scaledLat(0, 2)/2 (1 ms), so the shortest slow-window fsync is never
	// faster than a normal one. The value is provisional (docs/grounding.md
	// D22): the measured fsync p50s sat at or above the 1 ms cap.
	syncCost time.Duration
	// fileSyncCommits: a successful fsync of a file also commits the
	// namespace journal, so the file's new name is durable (row D1);
	// false = only a directory fsync commits it. A profile does not set
	// Mode.FsyncErr: with FsyncErrPosix a retry after a failed fsync still
	// persists, which ext4 and XFS do not (-fsyncerr linux for that).
	fileSyncCommits bool
	// commit: virtual time after its oldest uncommitted op at which the
	// namespace journal commits whole, with no fsync (a jbd2 transaction,
	// rows D2 and P2); 0 = never. TODO: the XFS log worker is periodic from
	// mount, so a name can commit anywhere in 0-30 s; timing from the op is
	// kinder (docs/grounding.md, "Known gaps of the -fs profiles").
	commit time.Duration
	// data: virtual time after a file's data was first dirtied (since it
	// was last durable) at which all of its data is written back, with no
	// fsync (rows D2 and P2); 0 = never. It is the busy-machine delay: the
	// 30 s dirty expiry, or on 6.1 any machine (docs/grounding.md, "Kernel
	// versions"). It lands at a fixed phase, data after the write: 6.1 and
	// 6.1.190 gave ext4 newfile_nofsync full at n30 (30.102 s after the
	// write, d2-ext4.json), where a uniform phase over the flusher period
	// leaves most seeds the 5.1 s commit's zeros, which no kernel gave
	// (probes/linux TestKernelCrossCheck fails); dirtied draws a phase for
	// late only.
	data time.Duration
	// early: a second data delay a writeback timer may draw instead of
	// data: the first 5 s flusher wakeup, which on 6.1 writes a fresh
	// device's first dirty page (ext4 full at n10); 0 = none. It lands at a
	// fixed phase, early after the write: that wakeup is armed by the write
	// (__mark_inode_dirty calls wb_wakeup_delayed, fs/fs-writeback.c:2703
	// on 6.18.60, which queues the flusher dirty_writeback_interval later,
	// :158-167), so flight's upper bound and L1 hold (TestFlightBounds).
	early time.Duration
	// mapCommit: under the early delay, a file whose dirty data runs past
	// its durable end's page (FS.needsMap: a delalloc block no write-end
	// mapped) lands this much later than early: the flusher wakeup maps the
	// blocks and raises i_disksize in a journal handle
	// (mpage_map_and_submit_extent, fs/ext4/inode.c:2465, :2548 on
	// 6.18.60; :2477, :2560 on 7.2.15), and that size reaches the disk only
	// with the commit of the transaction the handle ran in, which the
	// writes' own handles started within the flusher pass and jbd2 commits
	// j_commit_interval (5 s) after its start. A landing persists data and
	// size at once, so it is the commit's time, not the wakeup's: all four
	// kernels left ext4 append_nofsync empty at n1 and n5 (5.006 s, after
	// the wakeup), and 6.1.190 gave prefix:6 at n10 (10.005 s), a mapping
	// after the 5 s append whose commit had landed, so the wait is the 5 s
	// interval, not commit's 5.1 s. The commit carries only what the
	// wakeup mapped, the data dirty then (Inode.wbSnap, FS.landWriteback:
	// 6.1.190's 6 chunks at n10 are the appends at 0-5 s, not all 11), and
	// until it lands no commit holds the flusher's size, so a torn crash
	// keeps none past the durable size (FS.mapWait, tearOrdered). A file
	// whose dirty data stays in the durable end's page for its whole dirty
	// span keeps early (dirtied re-checks needsMap at every write before
	// the wakeup): its write-end raised the size and armed the commit
	// (FS.sizeRaised), so the wakeup's data completes it (ext4 l1_wait
	// committed full, disk testdata/conform-table.txt). 0 = none.
	mapCommit time.Duration
	// late: a third data delay, the idle-device one of 6.14 and later (the
	// background-threshold floor holds a small write to the 30 s expiry,
	// then ext4 needs a flusher wakeup and a commit, XFS the next log
	// worker); a periodic commit before it leaves a new file's durable size
	// 0 (empty, not zeroSize's zeros; Inode.wbIdle); 0 = none. Under a
	// flusher bound it lands at late plus a phase drawn uniform in
	// [0, flusher) (dirtied): the wakeup after the expiry is the kupdate
	// pass, which runs one dirty_writeback_interval after the previous pass
	// whatever the write's time (wb_check_old_data_flush,
	// fs/fs-writeback.c:2312-2341 on 6.18.60, expiry from
	// wb->last_old_flush at :2323-2328; the pass writes every inode dirtied
	// over dirty_expire_interval ago, :2223-2226), so the landing's phase
	// against the write is uniform over a period. Without it the sim misses
	// the hole 6.1 gave for ext4 append_nofsync at n45 (TestAppendHoleAt45s).
	// XFS (flusher 0) keeps a fixed late.
	late time.Duration
	// commitSlack: a commit timer draws commit or commit+commitSlack (the
	// XFS log worker, 30 s rounded up by up to a level-3 timer-wheel slot,
	// 2.048 s at HZ=250, lands either side of the n30 mark); 0 = no draw.
	commitSlack time.Duration
	// zeroSize: when a periodic commit makes a new file's name durable and
	// its data is not, the file is durable at its current size with zero
	// bytes (ext4, seen at 10 s); false = the durable size stays 0. It
	// applies only to a file at least flusher old.
	zeroSize bool
	// flusher: under zeroSize, a commit makes a file durable at its size in
	// zeros only once it is this old (now - Inode.dirtyAt >= flusher), the
	// first flusher wakeup that could have mapped it
	// (vm.dirty_writeback_centisecs 500 in the fixtures' env); a younger
	// file commits empty, as under wbIdle. With delalloc a buffered write
	// leaves i_disksize alone (ext4_da_should_update_i_disksize returns 0
	// for a delayed buffer: fs/ext4/inode.c:3207-3223 on 6.18.60,
	// :3220-3236 on 7.2.15, :3056-3072 on 6.1.190; ext4_da_do_write_end
	// calls it at 6.18 :3268, 7.2 :3281), writeback raises it when it maps
	// the extents (mpage_map_and_submit_extent, 6.18 :2548, 7.2 :2560), and
	// another file's fsync writes back only its own range before the
	// commit (fs/ext4/fsync.c:166 then :175). The bound is a kernel
	// setting, not the flusher's phase (a race), so it is the lax side: a
	// busy 6.1 box may map earlier. 0 = no bound.
	flusher time.Duration
	// torn is the torn rule (Mode.TornProfile) the profile gives a torn
	// crash (Mode.Torn) when the mode leaves it at TornPosix (row D3).
	torn TornProfileMode
	// sizeAhead: under TornOrdered, a torn append's durable size may run
	// past the kept data prefix, the gap reading zeros (row D3: ext4's
	// dioread_nolock commits the size over unwritten extents), but only up
	// to tearOrdered's ahead bound: the file's own I/O mapped its blocks
	// (FS.ownMapped), else the end of its last already-allocated block;
	// false = the size ends with the kept prefix.
	sizeAhead bool
	// renameFlush: a rename over a durable name makes the renamed file's
	// data as it was at the rename durable when the rename commits, as
	// TornOrdered does, also without a torn crash (row D7: ext4
	// auto_da_alloc). XFS has none: the measurement cannot tell (its log
	// and writeback both act at about 30 s, and it showed old then new data,
	// which the 30 s commit and writeback give), so the rename that another
	// fsync's log force commits early stays strict.
	renameFlush bool
	// flight: how long before a writeback or a commit lands the sim treats
	// its I/O as issued: a torn crash (Mode.Torn) tears only a file whose
	// write is in flight, and a file whose writeback is idle or not yet
	// started keeps nothing of the unsynced data (FS.inFlight). A model
	// constant, not an option: the measured kernels issue no I/O for a
	// file before its writeback fires (litmus L1 and row B5, the windows
	// that left every subset empty). The sim lands a writeback at one
	// instant (wbAt), so flight stands for the part of a flusher period
	// (vm.dirty_writeback_centisecs 500) in which a crash finds the data
	// issued but not complete, with the size already in the journal. Both
	// bounds come from the fixtures (docs/grounding.md, D16):
	//   - upper, flight < early - the first crash mark (24 ms after the
	//     write in d3-ext4.json; L1 appended likewise): at flight >= early a
	//     fresh write is in flight from the instant it is dirtied, and the
	//     sim tears L1 appended files every kernel left old (5 s does);
	//     TestFlightBounds holds it;
	//   - lower, measured: at 3 s the sim misses the hole ext4
	//     append_nofsync gave on 6.1 and 6.1.190; 4 s, the smallest whole
	//     second inside both, reaches it (probes/linux TestKernelCrossCheck
	//     holds it).
	// The band is narrow because the sim's first landing has a fixed phase
	// (early after the write: the wakeup the write arms, see early), as has
	// data's; only late draws a phase over the flusher period (see late),
	// while a busy kernel's flusher phase is uniform for every pass; the
	// large-file issue time is longer, so sweeps under-reach there. 0 = no
	// gate (posix: every dirty file is a tear candidate, as before).
	flight time.Duration
	// orderedPull: a file fsync's journal commit flushes the data of every
	// file whose size it carries first (ext4 data=ordered), so such a file's
	// write is in flight within flight of the fsync (inFlight, rule 3).
	// XFS logs sizes without that flush: the L1 xfs rows left every subset
	// old after an unrelated fsync.
	orderedPull bool
	// ioendCut: a torn append cut short inside a page (a bad sector, or the
	// first gap after a failed fsync dropped pages) gets a size no higher
	// than that page's start and no lower than the durable size
	// (FS.tearLimit). For a bad sector this is xfs_end_ioend, which skips
	// xfs_setfilesize for an errored ioend, and an ioend covers at least
	// the whole page; the floor is an upper bound over ioend splits (a size
	// at an earlier page end needs those pages in an earlier ioend), not
	// the one-ioend case, where the size stays at the durable size. For a
	// dropped gap no ioend errors (the errored one was the failed fsync's):
	// a later successful ioend moves the size over a dropped page, dirtied
	// again or not, so there the floor is a sim choice that under-reaches.
	// false = the cap is the cutting sector's start, a sim choice no
	// fixture grounds.
	ioendCut bool
	// commitEnd: a journal commit other than a file's own fsync's carries
	// the size ext4's delalloc write-end logged for an append still dirty,
	// the durable size rounded up to the page and no further (the write's
	// end in the already-mapped page raises i_disksize, one in a delayed
	// page does not: ext4_da_do_write_end and
	// ext4_da_should_update_i_disksize, fs/ext4/inode.c:3226, :3268-3269,
	// :3207 on 6.18.60, :3239, :3281-3282, :3220 on 7.2.15), so a torn
	// crash inside the file's own fsync may leave that size
	// (Inode.commitSize, tearSynced). false = no commit carries a size
	// ahead of the data (xfs: the size moves at ioend completion only).
	commitEnd bool
	// createSpace: an O_CREAT open of a new name can take ENOSPC on a full
	// disk, from the full state or a drawn -enospc (grounding D10 spc_empty,
	// spc_create: XFS failed the create at zero and with 2 blocks free;
	// ext4's preallocated inode table and a dir block with room let it
	// succeed); false = the create fails with ENOSPC only under dirBlock.
	createSpace bool
	// renameSpace: a rename can take ENOSPC on a full disk (D10
	// spc_rename_over, spc_rename_new: ext4 and XFS renamed over a name and
	// to a new name with room in the dir at zero). With false a rename fails
	// only where dirBlock says its new entry needs a block (ext4); xfs has
	// no dirBlock, so it misses a rename into a full directory block, which
	// failed there too (spc_rename_full; docs/grounding.md "Full directory
	// blocks").
	renameSpace bool
	// drawPrefix: a write failed by a drawn -enospc lands the draw's
	// block-rounded prefix when it is past the allocated bytes
	// (enospcPrefix; ext4: 16384 at a block-aligned offset with 2 blocks
	// free landed 8192, D10 spc_extend small); false = only the bytes in
	// already-allocated blocks land (XFS landed nothing past them in every
	// measured cell, spc_extend and spc_hole at small with 2 blocks freed).
	drawPrefix bool
	// dirBlock: a create or a rename to a new name can take ENOSPC on a full
	// disk when the directory needs a new block (dirNeedsBlock), whatever
	// createSpace and renameSpace say (ext4, D10 spc_rename_full: 15 names
	// of 255 bytes fit the first block, the 16th failed at zero and grew the
	// directory to 12288 bytes with 2 blocks free). false = no dir-block
	// rule (xfs: its rename into a full block also failed, a gap; posix
	// fails every create and rename anyway).
	dirBlock bool
}

// fsProfiles is indexed by FSProfile; its order is the flag's value order
// and draws nothing.
//
// Each profile is the union of the kernels measured (6.1, 6.18, 7.2; the
// 6.18/7.2 sets are idle QEMU guests, and a busy machine brings back the
// 6.1 outcomes on every kernel): a writeback timer draws its delay among
// early, data and late, and an XFS commit timer its slack, from the seeded
// stream, so one -fs run can give every measured state.
// probes/linux/testdata/profile-sets.txt records what the profile gives at
// each probe mark (disk TestProfileSets), and probes/linux
// TestKernelCrossCheck holds it inside the kernels' union and missing none
// of a kernel's states.
//
// Bounds, from the fixtures (a file created and written at 0 s, no fsync,
// power loss at each mark; elapsed_ms of the marks): ext4 name absent at
// 5.022 s and present at 10.025 s, its data zeros at 10.027 s and full at
// 30.100 s; XFS name and data absent at 10.028 s, at 30.100 s either
// (1 of 3 runs present), present at 45.076 s. Within those bounds the
// delays are the mount's own periods recorded in the fixtures' env: ext4
// commit=5 plus 100 ms for the commit's write and flush (an assumption:
// the commit had not completed at the 5.022 s mark), and
// vm.dirty_expire_centisecs 3000 for data on both, with
// fs.xfs.xfssyncd_centisecs 3000 for the XFS log.
var fsProfiles = [...]fsProfile{
	FSPosix: {name: "posix", doc: "strict POSIX, stricter than Linux: a new name needs a dir fsync, un-fsynced data and names are never committed",
		createSpace: true, renameSpace: true, drawPrefix: true},
	FSExt4: {name: "ext4", doc: "ext4 data=ordered (kernels 6.1, 6.18, 7.2, measured): file fsync commits new names; with no fsync names commit after 5.1 s, data after 5 (10 past the durable page), 30 or 35 s (zeros or empty in between; a commit within 5 s of the write leaves the file empty); on a full disk a create or a rename fails only into a full directory block",
		fixture: "d2-ext4.json", syncCost: time.Millisecond, fileSyncCommits: true, commit: 5100 * time.Millisecond, data: 30 * time.Second, zeroSize: true, flusher: 5 * time.Second,
		early: 5 * time.Second, mapCommit: 5 * time.Second, late: 35 * time.Second,
		torn: TornOrdered, sizeAhead: true, renameFlush: true, flight: 4 * time.Second, orderedPull: true, commitEnd: true,
		drawPrefix: true, dirBlock: true},
	FSXFS: {name: "xfs", doc: "XFS (kernels 6.1, 6.18, 7.2, measured): file fsync commits new names; with no fsync names commit after 30 or 32 s, data after 30 or 60 s (empty in between); on a full disk a rename never fails and a write lands nothing past its allocated blocks",
		fixture: "d2-xfs.json", syncCost: time.Millisecond, fileSyncCommits: true, commit: 30 * time.Second, data: 30 * time.Second,
		late: 60 * time.Second, commitSlack: 2048 * time.Millisecond,
		torn: TornOrdered, flight: 4 * time.Second, ioendCut: true,
		createSpace: true},
}

func (p FSProfile) String() string {
	if int(p) < len(fsProfiles) {
		return fsProfiles[p].name
	}
	return fmt.Sprintf("FSProfile(%d)", uint8(p))
}

// Doc is the profile's one-line description.
func (p FSProfile) Doc() string {
	if int(p) < len(fsProfiles) {
		return fsProfiles[p].doc
	}
	return ""
}

// ParseFSProfile parses an FSProfile name ("posix", "ext4", "xfs").
func ParseFSProfile(s string) (FSProfile, error) {
	for p := range fsProfiles {
		if s == fsProfiles[p].name {
			return FSProfile(p), nil
		}
	}
	return 0, fmt.Errorf("unknown filesystem profile %q (want posix, ext4 or xfs)", s)
}

// MarshalText and UnmarshalText make the profile a flag.TextVar and a JSON
// string.
func (p FSProfile) MarshalText() ([]byte, error) { return []byte(p.String()), nil }

func (p *FSProfile) UnmarshalText(b []byte) error {
	v, err := ParseFSProfile(string(b))
	if err == nil {
		*p = v
	}
	return err
}

// prof is the disk's profile entry (New rejects an unknown one).
func (fs *FS) prof() *fsProfile { return &fsProfiles[fs.mode.FS] }

// now is the virtual time in ns (FS.Clock), 0 without a clock.
func (fs *FS) now() int64 {
	if fs.Clock == nil {
		return 0
	}
	return fs.Clock()
}

// logOp appends op to the journal and starts the commit timer
// (armCommit).
func (fs *FS) logOp(op jop) {
	fs.armCommit()
	fs.journal = append(fs.journal, op)
}

// armCommit starts the commit timer, under a profile with a periodic
// commit, if no transaction is running (commitAt is 0): a journal op or a
// pending size (Inode.sizePend) opens one. Under a commitSlack it draws
// one coin when it starts the timer, nothing otherwise.
func (fs *FS) armCommit() {
	if p := fs.prof(); fs.commitAt == 0 && p.commit > 0 {
		d := p.commit
		if p.commitSlack > 0 && fs.rng.IntN(2) == 1 {
			d += p.commitSlack
		}
		fs.commitAt = fs.now() + int64(d)
		fs.due = minDue(fs.due, fs.commitAt)
	}
}

// dirtied starts in's writeback timer if it has none, under a profile with
// periodic writeback. Starting it draws one pick among the profile's
// delays (data, then early and late if set) when there is more than one,
// then, when the pick is late under a flusher bound, one phase in
// [0, flusher) added to it (fsProfile.late; early and data land at a fixed
// phase, early mapCommit later for a file that needsMap); otherwise it
// draws nothing. A write to a file whose early timer is set re-checks
// needsMap while the landing waits for no map commit (Inode.wbMap): the
// wakeup it waits for maps every block dirty then, so a write that crosses
// the durable end's page before it moves the landing mapCommit later, as
// the first dirtying would have. It draws nothing then.
func (fs *FS) dirtied(in *Inode) {
	p := fs.prof()
	if in.wbAt != 0 {
		if in.wbEarly && !in.wbMap && p.mapCommit > 0 && fs.needsMap(in) {
			in.wbAt += int64(p.mapCommit)
			in.wbMap = true
		}
		return
	}
	fs.armWriteback(in, fs.now())
}

// armWriteback starts file in's writeback timer as dirtied at virtual ns
// at (dirtied, and landWriteback for the data a map commit left dirty),
// under a profile with periodic writeback, with dirtied's draws; it is
// their one site (R11).
func (fs *FS) armWriteback(in *Inode, at int64) {
	p := fs.prof()
	if p.data == 0 {
		return
	}
	ds := [3]time.Duration{p.data}
	n := 1
	for _, d := range []time.Duration{p.early, p.late} {
		if d > 0 {
			ds[n] = d
			n++
		}
	}
	d := ds[0]
	if n > 1 {
		d = ds[fs.rng.IntN(n)]
	}
	in.dirtyAt = at
	in.wbAt = in.dirtyAt + int64(d)
	if d == p.late && p.flusher > 0 {
		in.wbAt += fs.rng.Int64N(int64(p.flusher))
	}
	in.wbMap = d == p.early && p.mapCommit > 0 && fs.needsMap(in)
	if in.wbMap {
		in.wbAt += int64(p.mapCommit)
	}
	in.wbIdle = d == p.late
	in.wbEarly = d == p.early
	fs.due = minDue(fs.due, fs.wbDue(in))
}

// wbDue is file in's next writeback event for tick: one ns past the
// flusher wakeup of a landing that waits for a map commit (Inode.wbMap)
// until tick has taken its snapshot (the wakeup runs after any write at
// its instant: the delayed work runs after its timer), else wbAt; 0 =
// none. It draws nothing.
func (fs *FS) wbDue(in *Inode) int64 {
	if in.wbMap && in.wbSnap == nil {
		return in.wbAt - int64(fs.prof().mapCommit) + 1
	}
	return in.wbAt
}

// mapWait reports whether file in's landing still waits for its map
// commit with no fsync of its own and no other file's fsync commit
// pulling it in, so no commit can have carried the size the flusher
// wakeup mapped with its data: a torn crash keeps no size past the durable
// one until the landing (tearOrdered). A commit may still have raised the
// durable size itself over zeros by then (commitAll's zeroSize at a new
// file's link commit, fsProfile.flusher after its first write), to at
// most the size the wakeup mapped (len(wbSnap): the commit carries the
// mapping's i_disksize, never a later delalloc write's), and the torn
// draw may keep data sectors under that size (kernel-sets.txt: 6.1 and
// 6.1.190 newfile_nofsync n10 zeros). It draws nothing.
func (fs *FS) mapWait(in *Inode) bool {
	return in.wbMap && in.syncAt == 0 && in.pullAt == 0
}

// landWriteback is the landing of file in's periodic writeback at t
// (tick). A landing that waited for a map commit (Inode.wbMap) persists
// the data the flusher wakeup mapped (wbSnap): the commit carries only the
// extents and size mapped then (mpage_map_and_submit_extent, the
// fsProfile.mapCommit kernel lines), so a sector written since stays dirty
// and gets a new timer, dirtied at t (armWriteback, its draws), as a
// write after a whole-file landing does at that write. Any other landing,
// and one on a file with dropped pages (Inode.dropped), persists the whole
// file (persistFile) and draws nothing.
func (fs *FS) landWriteback(in *Inode, t int64) {
	snap, data, dirty := in.wbSnap, in.data, in.dirty
	if !in.wbMap || snap == nil || in.dropped {
		fs.persistFile(in)
		return
	}
	wDur, wLive, up := in.wDur, in.wLive, in.sizeUp
	fs.persistFile(in)
	in.dur = snap
	// The snapshot's writes are not told from those made since the wakeup,
	// which stay dirty, so the written-run marks stay as they were (FS.wrote;
	// the lax side).
	in.wDur, in.wLive = min(wDur, int64(len(snap))), wLive
	in.sizeUp = up // a raise past the snapshot stays in i_disksize for the next commit (TestCommitFloorRenameInWindow)
	// Defensive (FS.loose): in is listed whenever this leaves it loose: snap
	// is its data at the wakeup or the rename, so only a growing WriteAt moves
	// the size past it, and that write's listLoose listed in (looseErr pins it).
	fs.listLoose(in)
	ss := int64(fs.mode.SectorSize)
	for s := range dirty {
		a, b := s*ss, (s+1)*ss
		if !bytes.Equal(data[min(a, int64(len(data))):min(b, int64(len(data)))], snap[min(a, int64(len(snap))):min(b, int64(len(snap)))]) {
			in.dirty[s] = struct{}{}
		}
	}
	// The length arm is belt and braces, unreachable today: every growth
	// since the wakeup is a write, whose last sector lies past snap and is
	// dirty; truncate (and an Allocate that extends, through truncate),
	// Crash, persistFile and a period move clear wbMap, and an Allocate
	// inside the size changes no data; a failed fsync sets dropped; a
	// rename's commit (applySnap) cleans only sectors equal to the rename's
	// data, which after the wakeup is wbSnap (Rename). So in.dirty is never
	// empty here while the length differs (TestMapLandingNoStrandedData).
	if len(in.dirty) > 0 || len(data) != len(snap) {
		fs.armWriteback(in, t)
	}
}

// needsMap reports whether file in's data runs past its durable end's page,
// the last block a write-end could have found allocated (sizeRaised's
// bound), so its writeback must map a delalloc block (fsProfile.mapCommit).
// It draws nothing.
func (fs *FS) needsMap(in *Inode) bool {
	pg := fs.pageSize()
	return int64(len(in.data)) > (int64(len(in.dur))+pg-1)/pg*pg
}

// minDue is the earlier of two due times; 0 = none.
func minDue(a, b int64) int64 {
	if a == 0 || (b != 0 && b < a) {
		return b
	}
	return a
}

// tick applies every periodic writeback and commit due by now, oldest
// first (data before the commit at a tie). Every op that changes the page
// cache, the journal or durable state, and every change of a persistent
// fault state (states.go), calls it first, so nothing changed between a
// due time and now, and applying it now leaves what it would have left
// then. It draws only the timer of the data a map commit left dirty
// (landWriteback), in inode order, and without a periodic profile it is
// one comparison.
//
// The fault states hold as they do for an explicit fsync (syncErr):
//   - read-only (ext4 with an aborted journal) and shutdown (XFS forced
//     shutdown) write back and commit nothing. A due writeback or commit
//     is skipped, its timer moving on one period at a time past now, so the
//     data stays dirty and the ops uncommitted and a power loss drops them.
//     Crash ticks while the state is still set, so it applies none of what
//     fell due while the filesystem was dead. If the fault plan clears the
//     state without a power loss, writeback resumes at the next period.
//   - a file with a dirty sector in a bad range fails its writeback
//     (writebackErr): under a Linux FsyncErr model failWriteback drops the
//     dirty set and advances the error sequence, so the next fsync reports
//     EIO through errseq (host syncInode), as Linux's mapping_set_error
//     does; under FsyncErrPosix the data stays dirty and the next fsync's
//     syncErr returns EIO. Either way nothing of the file becomes durable.
func (fs *FS) tick() {
	if looseCheck != nil {
		looseCheck(fs, false)
		defer looseCheck(fs, false)
	}
	if fs.due == 0 {
		return
	}
	now := fs.now()
	for fs.due != 0 && now >= fs.due {
		t := fs.due
		dead := fs.readonly || fs.shutdown
		for _, ino := range sortedInos(fs.inodes) {
			in := fs.inodes[ino]
			if in.wbMap && in.wbSnap == nil && in.wbAt-int64(fs.prof().mapCommit) < t {
				// The flusher wakeup (wbDue): tick runs before every op
				// that changes the page cache, so the data now is the
				// data then.
				if in.wbSnap = fs.flushed(in); in.wbSnap == nil {
					// Belt and braces, unreachable today: both wbMap
					// setters hold needsMap (data past the durable page),
					// and truncate, Crash and persistFile clear wbMap
					// (TestMapWakeFlushedNotNil).
					in.wbSnap = []byte{}
				}
			}
			if in.wbAt == 0 || in.wbAt > t {
				continue
			}
			switch {
			case dead:
				// The timer moves on a data period, so the draw that set
				// it (Inode.wbEarly, wbIdle) no longer does: the landing
				// after a resume is a data-period writeback, under the
				// data delay's unbounded ahead (ownMapped). A dead ext4
				// maps nothing meanwhile (ext4_writepages returns at
				// ext4_emergency_state, fs/ext4/inode.c:3046-3048 on
				// v6.18.60), and the kernel has no resume, so the cell is
				// the sim's own; it follows writebackErr's.
				in.wbAt = nextPeriod(in.wbAt, fs.prof().data, now)
				in.wbEarly, in.wbIdle, in.wbMap, in.wbSnap = false, false, false, nil
			case fs.badDirty(in):
				fs.writebackErr(in, now)
			default:
				fs.landWriteback(in, t) // clears wbAt or re-arms it
			}
		}
		if fs.commitAt != 0 && fs.commitAt <= t {
			if dead {
				fs.commitAt = nextPeriod(fs.commitAt, fs.prof().commit, now)
			} else {
				fs.commitAll(fs.commitAt, true) // closes at commitAt, maybe before now; a transaction is running (armCommit), so it carries
			}
		}
		fs.due = fs.commitAt
		for _, in := range fs.inodes {
			fs.due = minDue(fs.due, fs.wbDue(in))
		}
	}
}

// nextPeriod is the first time after now that a timer due at t with period
// p fires again.
func nextPeriod(t int64, p time.Duration, now int64) int64 {
	return t + ((now-t)/int64(p)+1)*int64(p)
}

// writebackErr is a periodic writeback of file in that hit a bad sector
// (tick): under a Linux FsyncErr model the failed writeback marks the
// pages clean without persisting them and sets the error the next fsync
// reports (failWriteback); under FsyncErrPosix the data stays dirty and
// writeback retries next period. It draws nothing.
func (fs *FS) writebackErr(in *Inode, now int64) {
	fs.Stats.WritebackErrs++
	if fs.mode.FsyncErr != FsyncErrPosix {
		fs.failWriteback(in)
		in.wbAt, in.dirtyAt = 0, 0
		return
	}
	// The failed writeback had mapped the file's blocks and raised
	// i_disksize before its I/O failed (fs/ext4/inode.c on v6.18.60:
	// mpage_map_and_submit_extent maps the extent at :2482, submits the
	// pages at :2528 and raises i_disksize at :2533-2548; the media error
	// comes back on bio completion), and the timer moves on a data period:
	// neither the early nor the idle bound holds any more (ownMapped), and
	// a periodic commit may carry the size over the unwritten data
	// (commitAll's zeroSize, no longer held off by wbIdle).
	in.wbAt = nextPeriod(in.wbAt, fs.prof().data, now)
	in.wbEarly, in.wbIdle, in.wbMap, in.wbSnap = false, false, false, nil
}

// lostSync is a lost fsync (Mode.LostFsyncProb) under a profile with a
// periodic commit (E1(b), row D2). The fsync returned OK and did nothing,
// so what it should have persisted is rescued as un-fsynced state is: its
// names by the next periodic journal commit (5.1 s on ext4, 30 s on XFS)
// and a file's data by periodic writeback (30 s), as the nofsync variants
// of d2-ext4.json and d2-xfs.json measured (TestGrounding_D2). The record
// only decides TagLostFsync: a crash raises it only while some lost fsync
// is not yet rescued. Under FSPosix (no periodic commit) nothing rescues a
// lost fsync and every later crash raises the tag, as before.
type lostSync struct {
	// names: the journal op count (FS.committed + len(journal)) the fsync
	// should have committed; it is rescued when FS.committed reaches it.
	names uint64
	// ino: the fsynced file; 0 = a directory, or a file with nothing to
	// persist (no data to rescue).
	ino uint64
	// persist: the file's persistSeq at the fsync; its data is rescued when
	// persistSeq moves (0 with ino 0).
	persist uint64
}

// deferLost records the lost fsync of in under a profile with a periodic
// commit and reports whether it did; under FSPosix it does nothing and
// reports false. It first drops the records already rescued, so the list
// holds at most the lost fsyncs of one rescue period. It draws nothing.
func (fs *FS) deferLost(in *Inode) bool {
	if fs.prof().commit == 0 {
		return false
	}
	fs.lost = slices.DeleteFunc(fs.lost, fs.rescued)
	l := lostSync{names: fs.committed + uint64(len(fs.journal))}
	if !in.Dir && (len(in.dirty) > 0 || in.dropped || len(in.data) != len(in.dur) || in.truncSeq != in.truncDur) {
		l.ino, l.persist = in.Ino, in.persistSeq
	}
	fs.lost = append(fs.lost, l)
	return true
}

// rescued reports whether the periodic commit and writeback (or a later
// successful fsync) have made durable all that lost fsync l should have.
func (fs *FS) rescued(l lostSync) bool {
	if fs.committed < l.names {
		return false
	}
	in := fs.inodes[l.ino]
	return l.ino == 0 || in == nil || in.persistSeq != l.persist
}

// lostPending reports whether some lost fsync is not yet rescued (after
// the tick of a crash, so with everything due by then applied).
func (fs *FS) lostPending() bool {
	return slices.ContainsFunc(fs.lost, func(l lostSync) bool { return !fs.rescued(l) })
}

// commitAll commits the whole journal as one transaction does, whether the
// periodic timer (tick) or an fsync (Sync) closes it: on jbd2 both commit
// the same running transaction, so they leave the same state (review 603
// note 1). Under zeroSize a file the committed ops link whose durable data
// is still empty after the commit becomes durable at its current size, all
// zeros (its data stays dirty; an fsynced file's own data then persists
// over them), unless its writeback timer drew the idle delay (Inode.wbIdle:
// the size waits for the data, so the file is durable empty) or it is
// younger than fsProfile.flusher (no writeback could have mapped it, so
// i_disksize is still 0 and the file is durable empty; its data stays
// dirty and its writeback timer unchanged). A file no writeback could have
// mapped commits empty, whichever commit closes the transaction. Without
// zeroSize it is commit(len(journal)). at is the virtual ns the commit
// closes at: now for an fsync, commitAt for the timer (tick may apply it
// late). carries is whether real ext4 performs this commit (the periodic
// one, or an fsync syncCarries admits), so commitEnds sets Inode.floorSize
// too. It draws nothing.
func (fs *FS) commitAll(at int64, carries bool) {
	var zero []*Inode
	if p := fs.prof(); p.zeroSize {
		for _, op := range fs.journal {
			if in := fs.inodes[op.ino]; op.kind == opLink && in != nil && !in.Dir && len(in.dur) == 0 && len(in.data) > 0 && (in.wbAt == 0 || !in.wbIdle) &&
				(p.flusher == 0 || at-in.dirtyAt >= int64(p.flusher)) {
				zero = append(zero, in)
			}
		}
	}
	fs.commit(len(fs.journal))
	for _, in := range zero {
		if len(in.dur) == 0 { // a rename flush (renameFlush) may have made the data durable
			n := len(in.data)
			if in.wbSnap != nil {
				// Inside the map window (wbSnap is set only under
				// Inode.wbMap) the size is at most the one the flusher
				// wakeup mapped: mpage_map_and_submit_extent raised
				// i_disksize to i_size then, len(wbSnap), and a later
				// write ending in a delalloc block never raises it
				// (ext4_da_should_update_i_disksize, fsProfile.flusher).
				// One ending inside the wakeup's last, partly written
				// block may, up to that block's end: a state the sim does
				// not build (the lax side). The landing makes wbSnap
				// durable over these zeros, so the durable size never
				// shrinks (TestMapWindowZeroSizeBounded).
				n = min(n, len(in.wbSnap))
			}
			in.dur = make([]byte, n)
			// Defensive (FS.loose): in is listed whenever this leaves it loose:
			// len(dur) == 0 < len(data) above kept it loose since the write that
			// grew it, whose listLoose listed it (looseErr pins that write).
			fs.listLoose(in)
			fs.Stats.ZeroSized++
		}
	}
	fs.commitSizes()
	fs.commitTimes() // the stored times the transaction's inode metadata carries
	var done func(visits int)
	if commitCheck != nil {
		done = commitCheck(fs, at, carries)
	}
	n := fs.commitEnds(at, carries)
	if done != nil {
		done(n)
	}
}

// commitEnds is the end of commitAll under a profile with commitEnd or
// ioendCut: the size the commit carries for each file with an append still
// dirty (Inode.commitSize, ext4 only), set after the sizes so a logged
// truncate size counts as durable, and whether the file's own I/O was
// issued when the commit closed (Inode.syncCommit, ext4 and xfs): an fsync
// that began at or before at (tick applies a due commit late, and SyncBegin
// does not tick, so a commit due before the fsync began may run with syncAt
// already set; syncAt is 1 for a fsync begun at 0), or a writeback in
// flight at at. On xfs an ioend of that I/O, once the I/O completed, logs
// its end as the size before iomap_finish_ioends ends writeback
// (xfs_end_ioend -> xfs_setfilesize -> xfs_trans_commit,
// fs/xfs/xfs_aops.c:164, :75, :79, :168 on 6.18.60; xfs_end_ioend_write
// :176, :76, :80, :180 on 7.2.15), so a log force then may make a page end
// inside the append durable, and syncOnly keeps tearOrdered's draws, as
// before syncOnly existed. The files it marks are the regular files in
// fs.inodes with data past the durable data, a subset of the size-loose
// ones (Inode.sizeLoose), so it reads them off FS.loose after pruneLoose,
// which leaves exactly the size-loose files in fs.inodes (commitAll's
// commit, zero-size block and commitSizes list every file whose size they
// change, listLoose): not every inode ever created. When carries (a commit
// real ext4 performs, commitAll), the size its write-end raised (sizeUp)
// becomes the file's floorSize.
// It returns the number of inodes it visited, 0 under any other profile.
// Order-independent: each mark reads and writes only its own file; no draw.
func (fs *FS) commitEnds(at int64, carries bool) int {
	p := fs.prof()
	if !p.commitEnd && !p.ioendCut {
		return 0
	}
	n := fs.pruneLoose()
	pg := fs.pageSize()
	for _, in := range fs.loose {
		if !in.Dir && len(in.data) > len(in.dur) {
			if p.commitEnd {
				in.commitSize = min(int64(len(in.data)), (int64(len(in.dur))+pg-1)/pg*pg)
				if carries {
					in.floorSize = in.sizeUp
				}
			}
			in.syncCommit = in.syncCommit || (in.syncAt != 0 && in.syncAt <= max(at, 1)) || fs.wbFlight(in, at)
		}
	}
	return n
}

// commitSizes makes every pending size (Inode.sizePend) durable, as the
// journal commit that carries it does: the durable data is cut at the
// lowest size logged (Inode.sizeLow) and grows to the last one with zeros,
// and a dirty sector of the grown range that lies wholly in a hole (never
// written, so zeros in the page cache too) is clean. Sectors written since
// the truncate stay dirty. A durable size above 0 also makes every
// truncate to 0 logged so far durable (truncDur), so a torn crash no
// longer tears the file as truncate-then-append, which would cut it below
// the committed size. A commit that leaves the size 0 keeps the mark: a
// tear from the now empty durable file as truncate-then-append never
// brings old bytes back (the kept "old" state is that empty file) and
// keeps the states a pulled truncate-rewrite had (rule 3 of inFlight,
// TestTearOrderedAheadBound d). It runs after commit, so a replacing
// rename's snapshot (applySnap) lands first and the later sizes win. It
// draws nothing; the order is FS.sizePend's.
func (fs *FS) commitSizes() {
	ss := int64(fs.mode.SectorSize)
	for _, in := range fs.sizePend {
		if !in.sizePending {
			continue // cleared since it was listed
		}
		in.sizePending = false
		old := int64(len(in.dur))
		keep := min(old, in.sizeLow)
		if keep == old && in.sizePend == old {
			continue // the durable size already is the logged one
		}
		nd := make([]byte, in.sizePend)
		copy(nd, in.dur[:keep])
		in.dur = nd
		in.clearImageMarks() // the commit holds every truncate logged
		if in.sizePend > 0 {
			in.truncDur = in.truncSeq
		}
		// Defensive (FS.loose): in is listed whenever this leaves it loose: in
		// was loose at an op since the last prune, and only pruneLoose (commit-
		// Ends, after this) unlists. The truncate that logged the size need not
		// be that op: it logs a size whenever it differs from durAtCommit, which
		// a pending carry rename's snapshot can set off the durable size, so it
		// can log one and leave in not loose; an earlier op that left in loose
		// listed it (looseErr pins it).
		fs.listLoose(in)
		for s := (keep + ss - 1) / ss; (s+1)*ss <= in.sizePend; s++ {
			if in.inHole(s*ss, (s+1)*ss) {
				delete(in.dirty, s)
			}
		}
		fs.Stats.SizeCommitted++
	}
	fs.sizePend = nil
}

// sizeLoose reports whether in's size is not durable: appended or truncated
// since the last persist.
func (in *Inode) sizeLoose() bool {
	return len(in.data) != len(in.dur) || in.truncSeq != in.truncDur
}

// pullLoose is the ordered-commit pull-in of a file fsync (rule 3 of
// inFlight): the journal commit it just closed flushed the data of every
// file whose size it carries, so each such file is marked in flight now:
// every regular file in fs.inodes with sizeLoose, unlinked ones included
// (a crash before the unlink commits brings one back), read off FS.loose.
// It returns the number of inodes it visited. It draws nothing; the marks
// are order-independent.
func (fs *FS) pullLoose() int {
	if looseCheck != nil {
		looseCheck(fs, true)
	}
	n := fs.pruneLoose()
	t := max(fs.now(), 1) // 0 means none
	for _, in := range fs.loose {
		in.pullAt = t
	}
	return n
}

// listLoose puts file in on FS.loose if its size is not durable and it is
// not listed yet. Every site that changes the length of in.data or in.dur,
// or in.truncSeq or in.truncDur, calls it after the change, except the
// ones that leave the size durable: persistFile (len(flushed) is
// len(data), truncDur = truncSeq), Preload (data = dur) and Crash (which
// empties the set). A directory is never size-loose (its data and dur stay
// nil and its truncSeq 0: WriteAt and Truncate refuse it), so it is never
// listed. It draws nothing.
func (fs *FS) listLoose(in *Inode) {
	if !in.looseListed && in.sizeLoose() {
		in.looseListed = true
		fs.loose = append(fs.loose, in)
	}
}

// pruneLoose drops from FS.loose the members whose size is durable again
// or that left fs.inodes, keeping the others in order, so FS.loose then
// holds exactly the files the walk over fs.inodes would mark. It returns
// the number of members it visited. It draws nothing.
func (fs *FS) pruneLoose() int {
	n, k := len(fs.loose), 0
	for _, in := range fs.loose {
		if fs.inodes[in.Ino] == in && in.sizeLoose() {
			fs.loose[k] = in
			k++
		} else {
			in.looseListed = false
		}
	}
	clear(fs.loose[k:])
	fs.loose = fs.loose[:k]
	return n
}

// looseCheck, when set, sees fs at the start and end of every tick (pull
// false: every op starts with one) and at the start of every pullLoose
// (pull true). Only the package's tests set it (pullloose_test.go), to
// check FS.loose against the walk over fs.inodes; nil in every other
// build, where it costs a nil check per op.
var looseCheck func(fs *FS, pull bool)

// commitCheck, when set, sees fs in every commitAll after commitSizes,
// before commitEnds, and the func it returns sees the number of inodes
// commitEnds visited after it. Only the package's tests set it
// (pullloose_test.go), to check commitEnds' marks against the walk over
// fs.inodes it replaced; carries is commitAll's. nil in every other build.
var commitCheck func(fs *FS, at int64, carries bool) func(visits int)

// ownFlight reports whether file in's own I/O is in flight at now: its
// periodic writeback is due within fsProfile.flight (rule 1 of inFlight),
// an fsync of it is waiting on the device (rule 2), or a data write of it
// is waiting its WriteLat (rule 2 too, Mode.WriteLat). For ext4 any of them
// means
// the flusher or the fsync has mapped the file's blocks, so a journal commit
// may carry i_disksize over extents whose data is not written yet
// (dioread_nolock, row D3), except before an early timer lands, or a late
// one on a file with no durable data (ownMapped):
// only such a file's size may be committed past its last already-allocated
// block (tearOrdered's ahead bound). Rule 3 of inFlight (another file's
// fsync pulled it in) is not the file's own I/O. It draws nothing.
func (fs *FS) ownFlight(in *Inode, now int64) bool {
	if fs.prof().flight == 0 {
		return true
	}
	return fs.wbFlight(in, now) || in.syncAt != 0 || in.writeAt != 0
}

// wbFlight reports whether file in's periodic writeback is due within
// fsProfile.flight of now (rule 1 of inFlight). It draws nothing.
func (fs *FS) wbFlight(in *Inode, now int64) bool {
	return in.wbAt != 0 && in.wbAt-now <= int64(fs.prof().flight)
}

// syncOnly reports whether file in is torn inside an fsync of its own
// waiting on the device (rule 2 of inFlight, its periodic writeback in
// flight too or not: wbFlight) with no journal commit since its own I/O
// was issued (Inode.syncCommit), under a profile that measured how such a
// crash tears an append (commitEnd or ioendCut: ext4 and xfs). The
// fsync's own commit has not landed, so the durable size is the old one,
// the one an earlier commit carried (Inode.commitSize, ext4 only), or the
// full one once the fsync is through: never another size inside the
// append (tearSynced). A writeback in flight changes nothing without a
// commit: it raises i_disksize in a journal handle
// (mpage_map_and_submit_extent, fs/ext4/inode.c:2538-2550 on 6.18.60,
// :2550-2562 on 7.2.15), and the inode reaches the disk only as journaled
// metadata (ext4_mark_iloc_dirty -> ext4_do_update_inode ->
// ext4_handle_dirty_metadata, :6367, :5718; :6457, :5804), so only a
// commit makes that size durable, and the fsync's own commit waits for
// the data first (tearSynced's kernel order). A commit that landed while
// the fsync waited on the device or while the writeback was in flight
// (Inode.syncCommit) ends it: that commit may carry the size the
// writeback raised over data not yet written (row D3), or on xfs the end
// an ioend of that I/O logged (commitAll). It draws nothing.
func (fs *FS) syncOnly(in *Inode, now int64) bool {
	p := fs.prof()
	return (p.commitEnd || p.ioendCut) && in.syncAt != 0 && !in.syncCommit
}

// ownMapped reports whether file in's own I/O has mapped its blocks at now,
// so a torn crash may commit its size past its last already-allocated block
// (tearOrdered's ahead bound): ownFlight, except a file in flight by rule 1
// alone before its timer lands while the timer drew either
//   - the early delay (Inode.wbEarly), or
//   - the late (idle) delay (Inode.wbIdle) and the file has no durable data
//     (len(dur) == 0).
//
// Such a file's writeback has mapped nothing before it fires. Under ext4
// delalloc a buffered write reserves a delayed block and maps no physical
// one (ext4_da_get_block_prep sets the buffer delayed when
// ext4_da_map_blocks returns EXT4_MAP_DELAYED, fs/ext4/inode.c:2034-2042
// on v6.18.60, ext4_insert_delayed_blocks at :1994-1995), i_disksize stays
// put for a delayed buffer (ext4_da_should_update_i_disksize,
// :3207-3223), and only writeback allocates the extents and raises
// i_disksize (mpage_map_and_submit_extent, :2465, :2547-2548;
// fsProfile.flusher). A file with no durable data has no allocated block
// of its own, and on the idle path nothing writes it back before the
// flusher wakeup that lands the late timer (the kupdate pass,
// wb_check_old_data_flush, fs/fs-writeback.c:2312-2341; fsProfile.late),
// so until then a torn crash cannot commit its size over zeros. The b5
// kernels left a file written at 0 s and never fsynced empty at n7.52, n20
// and n35 (testdata/conform-table.txt; TestB5SimSets), so the sim's flight
// window before such a landing is issue time only. The
// data delay keeps the unbounded ahead (row D3, TestTearOrderedAheadBound
// case c): 6.1 gave ext4 newfile_nofsync full at n30 (the kernel sets in
// probes/linux). A late timer on a file with durable data keeps it too:
// 6.1 and 6.1.190 gave ext4 append_nofsync a hole at n45, which a bound
// there loses (TestAppendHoleAt45s; the kernel path behind that hole is
// not pinned, so this arm is the measured side, not a derived one).
// An fsync waiting on the device (rule 2) maps them whatever the timer
// drew (the size of a file torn inside its fsync with no commit since its
// own I/O was issued is tearSynced's, not the ahead bound's). A timer that moved on a period (tick's dead case, writebackErr:
// a failed writeback had mapped the blocks) clears both marks, so the
// next landing keeps the unbounded ahead. It draws nothing.
func (fs *FS) ownMapped(in *Inode, now int64) bool {
	if in.wbAt != 0 && in.syncAt == 0 && (in.wbEarly || (in.wbIdle && len(in.dur) == 0)) {
		return false
	}
	return fs.ownFlight(in, now)
}

// pulledUnmapped reports whether file in is in flight only by rule 3 of
// inFlight at now (pullAt set by another file's fsync's commit, no device
// wait of its own, no writeback of its own due within flight) and has no
// durable data, so no block of its own is allocated: under ext4 delalloc a
// buffered write reserves a delayed block and maps no physical one
// (ext4_da_get_block_prep, fs/ext4/inode.c:2034-2042 on v6.18.60), and a
// journal commit forced by another file's fsync writes ordered data only for
// the inodes on the committing transaction's inode list
// (journal_submit_data_buffers over t_inode_list, fs/jbd2/commit.c), which a
// delalloc file with no allocated block is not on. So the commit may carry
// its link and a zero size (zeroSize) but none of its data, and a torn
// crash keeps no sector of it (tearOrdered forces the kept prefix empty;
// the draw is kept, H1). A truncate's commit is metadata, so the truncate
// path (trunc) does not ask. It draws nothing.
func (fs *FS) pulledUnmapped(in *Inode, now int64) bool {
	return in.pullAt != 0 && len(in.dur) == 0 && in.syncAt == 0 && !fs.ownFlight(in, now)
}

// inFlight reports whether a torn crash at now may tear file in's unsynced
// data: its write is in flight, not idle (fsProfile.flight; 0 = always, the
// posix profile). A file that is not in flight was never issued to the device
// and keeps nothing of the unsynced data, as the measured kernels left it.
// Three rules, each a way the kernel has issued the write:
//   - rules 1 and 2 are the file's own I/O (ownFlight): periodic writeback
//     (wbAt due within p.flight) and an fsync waiting on the device (syncAt);
//   - rule 3, ordered commit (fsProfile.orderedPull): a file fsync's commit
//     found the file's size not durable within p.flight (pullAt), so the
//     ordered-mode commit flushed its data first (L1 "committed": fsync g
//     after the append to f). Only Sync sets pullAt, and only under
//     orderedPull (pullLoose), so this rule need not check orderedPull.
//     Under ext4 delalloc that flush reaches only files with an allocated
//     block of their own: a buffered write maps none (ext4_da_get_block_prep,
//     delayed mapping, fs/ext4/inode.c:2034-2042 on v6.18.60) and writeback
//     allocates at its own landing (mpage_map_and_submit_extent,
//     fs/ext4/inode.c:2465, :2547-2548), and the commit writes ordered data
//     only for the inodes on its transaction's inode list
//     (journal_submit_data_buffers over t_inode_list, fs/jbd2/commit.c), so a
//     pulled file nothing of its own has mapped keeps no sector, only a size
//     (pulledUnmapped, tearOrdered).
//
// A file not in flight keeps its durable data, grown with zeros to the size
// a commit ext4 performs carried (Inode.floorSize, commitFloor). It draws
// nothing.
func (fs *FS) inFlight(in *Inode, now int64) bool {
	return fs.ownFlight(in, now) || (in.pullAt != 0 && in.pullAt+int64(fs.prof().flight) > now && in.sizeLoose())
}
