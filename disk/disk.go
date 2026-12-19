// Package disk is a deterministic simulated filesystem for one node.
//
// It keeps two states: what the node sees now (the page cache) and what is
// on the platter (durable). Data and namespace changes reach durable state
// only through fsync, under these rules:
//
//   - File data is tracked per sector (SectorSize bytes). fsync of a file
//     makes its current data and size durable, unless the fsync is "lost"
//     (Mode.LostFsyncProb): then it returns OK and does nothing.
//   - Namespace changes (create, mkdir, unlink, rmdir, rename) go into one
//     ordered journal, like a journaling filesystem. fsync of a directory
//     commits the whole journal. fsync of a regular file commits the journal
//     only if Mode.FileSyncCommitsJournal (ext4-like); by default it does
//     not (strict POSIX: a new file's directory entry needs a dir fsync).
//     rename is a single journal op, so it is atomic across a crash.
//     Under the ext4 and XFS profiles (Mode.FS) the size a truncate or
//     fallocate gives a file joins the running transaction, a shrink as a
//     growth: any journal commit (an fsync of any file or directory, or
//     the periodic commit) makes that size durable, keeping the durable
//     data only below the lowest size logged and zeros past it, without
//     the file's data. A crash before a commit loses it.
//   - Crash (power loss) rebuilds the page cache from durable state. In the
//     default mode every un-fsynced write and journal op is dropped. With
//     Mode.Torn, each dirty sector independently survives or not, the file
//     size is either the durable or the current one (holes read as zeros),
//     and a seeded prefix of the uncommitted journal survives.
//     Mode.TornProfile swaps that file-data rule for ext4-ordered/XFS/btrfs
//     (appends persist as an in-order prefix, a replacing rename carries
//     the data written before it, an O_TRUNC rewrite is truncate-then-
//     append, and on ext4 and xfs an overwrite tears per 4 KiB page, not
//     per sector; TornOrdered512 keeps the sector there) or ext4
//     data=writeback (lost appended sectors hold garbage); the default
//     TornPosix is the rule above.
//   - A process kill without power loss changes nothing: the page cache
//     survives. The host simply does not call Crash for that.
//   - A failed fsync (injected EIO) persists nothing. By default the data
//     stays dirty, so a retry can succeed. With Mode.FsyncErr (Linux,
//     "fsyncgate") the failed writeback's sectors leave the dirty set, so a
//     retry returns OK and persists none of their bytes, only the size,
//     with zeros over them; each inode counts its
//     failed fsyncs (errseq) so the host can report the error once per
//     open file.
//   - Persistent fault states (SetFull, AddBadRange, SetReadonly,
//     SetShutdown) are errors with memory: a full disk, a bad sector range,
//     an ext4 filesystem remounted read-only after a journal fault, an XFS
//     filesystem shut down. They are checked before an op's injected-error
//     draw; an op a state fails returns the error without a draw and
//     without calling Hook (it never reached the device), so they consume
//     no randomness and do not shift a fault plan's op numbering.
//
// All randomness comes from the *rand.Rand passed to New, and every loop
// that consumes it iterates in a sorted order, so a crash is a pure function
// of the seed and the operation history.
package disk

import (
	"fmt"
	"math/rand/v2"
)

// FsyncErrMode selects the failed-fsync model.
type FsyncErrMode uint8

const (
	// FsyncErrPosix: a failed fsync persists nothing and leaves the data
	// dirty, so a retry can make it durable. It is the zero value (strict
	// posix), not the commands' default: DefaultModel() is Linux once WP4
	// flips the commands.
	FsyncErrPosix FsyncErrMode = iota
	// FsyncErrLinux: ext4, XFS and btrfs ("fsyncgate"). The failed writeback
	// marks its pages clean: the file's dirty sectors leave the dirty set
	// without reaching durable state, and the page cache keeps the new bytes
	// and the size (research claims C4-C6, C114 in
	// the research notes). A retried fsync returns OK and
	// persists the in-memory size with zeros over the lost bytes; a crash
	// with no retry loses the write, size included
	// (the research notes: Linux 6.18.60 and 7.2.15,
	// ext4 and btrfs, 5 of 5). The inode's error sequence (ErrSeq) advances,
	// for the host's per-file-descriptor error reporting (errseq, Linux
	// 4.17+: C18, C21).
	FsyncErrLinux
)

func (m FsyncErrMode) String() string {
	switch m {
	case FsyncErrPosix:
		return "posix"
	case FsyncErrLinux:
		return "linux"
	}
	return fmt.Sprintf("FsyncErrMode(%d)", uint8(m))
}

// fsyncErrNames are the names ParseFsyncErr accepts, in the order its
// error lists them. "btrfs" is an alias of linux: on the measured kernels
// btrfs neither reverts the page cache nor the size after a failed fsync,
// as ext4 does not;
// its only difference, the size a commit no fsync drives persists, belongs
// to a filesystem profile (Mode.FS), not to this mode.
var fsyncErrNames = []struct {
	name string       // the flag and header spelling
	mode FsyncErrMode // the mode it parses to
}{
	{"posix", FsyncErrPosix},
	{"linux", FsyncErrLinux},
	{"btrfs", FsyncErrLinux},
}

// ParseFsyncErr parses a FsyncErrMode name ("posix", "linux"; "btrfs" is
// an alias of linux).
func ParseFsyncErr(s string) (FsyncErrMode, error) {
	for _, n := range fsyncErrNames {
		if s == n.name {
			return n.mode, nil
		}
	}
	return 0, fmt.Errorf("unknown fsync error model %q (want posix or linux; btrfs is an alias of linux)", s)
}

// MarshalText and UnmarshalText make the model a flag.TextVar and a JSON
// string.
func (m FsyncErrMode) MarshalText() ([]byte, error) { return []byte(m.String()), nil }

func (m *FsyncErrMode) UnmarshalText(b []byte) error {
	v, err := ParseFsyncErr(string(b))
	if err == nil {
		*m = v
	}
	return err
}

type Inode struct {
	Ino   uint64             // inode number; never 0
	Dir   bool               // true for a directory, false for a regular file
	data  []byte             // current (page cache)
	dur   []byte             // durable
	dirty map[int64]struct{} // dirty sector indexes (not yet durable); empty = clean
	// cache is the sectors in the page cache: written, truncated or read
	// since the last power loss (no eviction is modelled). A read of only
	// cached sectors never reaches the device, so it never fails with an
	// injected EIO.
	cache map[int64]struct{}
	// directories
	ents    map[string]uint64 // current
	durEnts map[string]uint64 // durable
	// errSeq counts the fsyncs of this file that failed under a Linux
	// FsyncErr model; errSeen is the highest errSeq reported to any file
	// descriptor (ErrSeq, ErrSeen). A power loss resets both.
	errSeq, errSeen uint64
	// holes: sorted, disjoint byte ranges [from, to) of data that no write
	// has allocated (made by a growing truncate, or a write past the end).
	// Only a full disk reads them: a write into a hole needs a new block.
	// A power loss forgets them (the loss errs towards fewer ENOSPCs).
	holes [][2]int64
	// dropped: some clean sector of the page cache differs from durable
	// state because a failed fsync dropped it (FsyncErrLinux), so the next
	// successful fsync persists the dirty pages and the size, and keeps the
	// durable bytes (or zeros past them) under every other page
	// (persistDirty).
	dropped bool
	// persistSeq counts the times the file's data was made durable as a
	// whole (persistFile); a replacing rename's snapshot made before the
	// last one is stale (jop.snap).
	persistSeq uint64
	// truncSeq counts truncates to size 0; truncDur is the truncSeq that
	// durable state reflects. truncSeq > truncDur means a truncate to 0 is
	// not yet durable, so TornOrdered tears the file as truncate-then-
	// append (tearOrdered).
	truncSeq, truncDur uint64
	// dirGrown: a directory that a create, a mkdir, a new-name rename or a
	// preload grew past its first block while dirNeedsBlock held (ext4: an
	// htree from then on). False: still one block, or not ext4 (dirBlock
	// off, where nothing reads it).
	// Never cleared, not by an unlink, a rename away or a crash: ext4 never
	// shrinks a directory, and a crash that undid the growth would only make
	// real ext4 fail more often. dirNeedsBlock is off once it is set.
	dirGrown bool
	// lastSyncFailed: under FsyncErrPosix, the last fsync of this file
	// returned EIO while it had dirty data, which a retry can still persist
	// (TagFsyncRetryPersisted). Set and cleared without draws.
	lastSyncFailed bool
	// wbAt: virtual ns at which periodic writeback persists this file's
	// data (Mode.FS); 0 = not scheduled (clean, or no periodic writeback).
	wbAt int64
	// wbIdle: the draw that set wbAt picked the idle-device delay
	// (fsProfile.late), under which a periodic commit leaves the file's
	// durable size 0, not zeroSize's zeros, and, while the file has no
	// durable data, tearOrdered bounds its size as for rule 3 until the
	// timer lands (ownMapped). false = another delay, or the timer moved
	// on a period (tick's dead case, writebackErr); meaningful only while
	// wbAt != 0.
	wbIdle bool
	// wbEarly: the draw that set wbAt picked the early delay
	// (fsProfile.early) and the timer has not fired or moved on since; until
	// it lands nothing has mapped the file's blocks, so tearOrdered bounds
	// its size as for rule 3 (ownMapped). false = another delay, or the
	// timer moved on a period (tick, writebackErr); meaningful only while
	// wbAt != 0.
	wbEarly bool
	// wbMap: an early timer (wbEarly) on a file whose data ran past its
	// durable end's page before the timer's flusher wakeup (FS.needsMap,
	// checked by dirtied at the first dirtying and at every later write),
	// so wbAt is fsProfile.mapCommit after that wakeup: the wakeup maps the
	// data dirty then (wbSnap), and the commit after it makes that data and
	// its size durable (FS.landWriteback). Until then a torn crash keeps no
	// size past the durable one (FS.mapWait). Cleared with wbAt, by a
	// truncate, and when the timer moves on a period; set without draws.
	wbMap bool
	// wbSnap: under wbMap, the file's data at the flusher wakeup, which tick
	// takes at its first pass after it (FS.wbDue); nil = not taken yet. A
	// rename over another name after the wakeup replaces it with the
	// rename's data (FS.Rename).
	wbSnap []byte
	// dirtyAt: virtual ns at which this file's data was first dirtied since
	// it was last durable, set with wbAt (dirtied) and cleared with it; 0 =
	// clean (or dirtied at 0), meaningful only while the data is not
	// durable. zeroSize reads it (fsProfile.flusher).
	dirtyAt int64
	// syncAt: virtual ns at which an fsync of this file started its device
	// wait (SyncBegin), cleared when the fsync ends (Sync, persistFile) and
	// at a crash; 0 = none. Its writes are in flight for a torn crash
	// (inFlight, rule 2). A plain kill mid-fsync leaves it set until the
	// next Sync or crash: the file stays a tear candidate then, a narrower
	// over-reach than tearing every file.
	syncAt int64
	// writeAt: virtual ns at which a data write of this file started its
	// latency wait (WriteBegin), cleared when the wait ends (WriteEnd) and
	// at a crash; 0 = none. Its writes are in flight for a torn crash
	// (inFlight, rule 2), as an fsync wait's are (syncAt); a kill mid-wait
	// leaves it set until the next write or crash, the same over-reach.
	writeAt int64
	// pullAt: virtual ns at which a file fsync's journal commit found this
	// file's size not durable, under a profile with orderedPull; 0 = none.
	// The ordered-mode commit flushed its data first, so it is in flight for
	// a torn crash within fsProfile.flight (inFlight, rule 3). The file has
	// had no I/O of its own, so its size commits ahead of its data only
	// within its last already-allocated block (tearOrdered's ahead bound).
	// A write after the commit is not covered: pullFlush marks only the
	// files loose at the commit. Cleared by persistFile and Crash; set
	// without draws.
	pullAt int64
	// commitSize: the size the last journal commit that was not this
	// file's own fsync's carried while an append of it was still dirty,
	// min(len(data), durable size rounded up to the page), where ext4's
	// delalloc write-end leaves i_disksize (fsProfile.commitEnd); 0 = none.
	// tearSynced reads it. Set by every commitAll, also one Linux would not
	// make (a clean fsync, row D21), cleared by persistFile, truncate and
	// Crash; no draws.
	commitSize int64
	// floorSize: sizeUp as read by the last journal commit that real
	// ext4 performs (commitAll's carries: the periodic commit, or an fsync
	// with something of the fsynced inode in the running transaction,
	// syncCarries); 0 = none. A crash that does not tear the file makes
	// its durable data grow with zeros to it (commitFloor, row D16): the
	// delalloc write-end raised i_disksize inside the already-mapped block
	// and the commit carried it with no ordered data. Set by commitAll,
	// cleared by persistFile, truncate and Crash; no draws.
	floorSize int64
	// wLive: bytes; the end of a run of written blocks: every block below
	// it holds a byte a write (WriteAt, Poke) put there since the file's
	// data was last durable (persistFile), or one wDur counts; 0 = none. A
	// write raises it only when it starts at or below the run's block end
	// (FS.wrote), so a write past a whole unwritten block is not counted
	// (the lax side). Allocate and a growing truncate write nothing
	// (unwritten extents, holes). Cut by a shrinking truncate, folded into
	// wDur by persistFile, cleared by Crash and by a failed fsync's drop
	// (failWriteback); no draws.
	wLive int64
	// wDur: bytes; the end of a run of durably written blocks: every block
	// below it holds a byte a write put there that a persistFile (or a
	// replacing rename's commit, applySnap; or Preload) made durable, so
	// ext4 allocated and wrote the block. It survives a power loss (cut at
	// the durable size), unlike Inode.holes; FS.wrote reads it: ext4's
	// write-end raises i_disksize only in a mapped, written block
	// (ext4_da_should_update_i_disksize's buffer_mapped test, false for a
	// sparse block, and its buffer_unwritten test). Cut by a shrinking
	// truncate and by Crash; 0 = none; no draws.
	wDur int64
	// sizeUp: bytes; the size ext4's delalloc write-end raised i_disksize
	// to since the file's data was last durable: the end of a write's part
	// in the last block wDur counts, when past the size before the write
	// (FS.wrote; ext4_da_do_write_end, per page); 0 = none. A commit real
	// ext4 performs carries it (commitEnds sets floorSize). Cleared by
	// persistFile (kept by a map landing, landWriteback), truncate and
	// Crash; no draws.
	sizeUp int64
	// syncCommit: a journal commit (fsProfile.commitEnd or ioendCut: ext4
	// or xfs) landed while an fsync of this file waited on the device
	// (syncAt != 0) or while its periodic writeback was in flight
	// (FS.wbFlight at the commit): that fsync's or writeback's mapping had
	// raised i_disksize (ext4), or an ioend of it had logged its end as
	// the size (xfs_setfilesize), so the commit may carry a size over data
	// not yet written (ext4, row D3) or a page end inside the append
	// (xfs; commitAll cites the kernel lines; the probe
	// tearSynced cites saw full size with a zero page inside the fsync
	// after the 5 s commit landed in it), and tearOrdered keeps its prefix
	// and sizeAhead draws (syncOnly false). false = no such commit since
	// the last clear. Set by commitAll, cleared with syncAt (Sync,
	// persistFile, Crash); no draws. A failed fsync clears it while the
	// writeback stays in flight: the next tear inside an fsync then gives
	// old, committed or full only, an under-reach.
	syncCommit bool
	// looseListed: the file is on FS.loose. Set by FS.listLoose, cleared
	// when FS.pruneLoose drops it and at a crash; no draws.
	looseListed bool
	// renUnsynced: a rename of this file over a live or durable name
	// committed, with no flush by the model (no jop.carry), while the data
	// it had unsynced at the rename was still not durable (no fsync
	// since): the data ext4's auto_da_alloc would have flushed with it
	// (TagRenameOverUnsynced). Set by commit, cleared by persistFile and a
	// crash; no draws.
	renUnsynced bool
	// sizePend: the size the last truncate or fallocate gave the file,
	// logged in the running journal transaction but not yet durable, under
	// a profile with fileSyncCommits; the next journal commit makes it the
	// durable size, with zeros past sizeLow (commitAll, commitSizes). Valid
	// only while sizePending; set by truncate and by a replacing rename's
	// snapshot (Rename), cleared by commitSizes, persistFile and a crash.
	// No draws.
	sizePend int64
	// sizeLow: the lowest size a truncate logged in the running
	// transaction (a shrink, ext4 i_disksize and XFS di_size alike); the
	// commit keeps the durable data only below it, then grows the file
	// with zeros to sizePend. Valid only while sizePending; written with
	// sizePend. No draws.
	sizeLow int64
	// sizePending: sizePend holds a size not yet durable, and the inode is
	// in FS.sizePend. false = none.
	sizePending bool
	// growFrom, growTo: bytes; the file's size before and after the growing
	// truncates and allocates since its data was last durable or since its
	// size log was last committed (baseSet; a zero extension, ext4 logs its
	// size whole: tearOrdered under FS.ext4Image), a shrink cutting growTo;
	// growTo 0 = none. Set by truncate, cleared by clearImageMarks and
	// foldLog; no draws.
	growFrom, growTo int64
	// cutLow: bytes; the lowest size a shrinking truncate gave the file
	// below its base size (baseLen) since its data was last durable or its
	// size log last committed; 0 = none (a truncate to 0 is truncSeq's).
	// Under FS.ext4Image the bytes from it to the base size are freed
	// blocks: their bytes until the shrink commits, zero or rewritten after
	// (tearOrdered). Set by truncate, cleared by clearImageMarks and
	// foldLog; no draws.
	cutLow int64
	// logMark: the size log of an ext4 image (FS.ext4Image): FS.syncs+1
	// at the last size-changing truncate since the data was durable, 0 =
	// none. A count past logMark-1 means a fsync of some file or
	// directory (a jbd2 commit) followed it, and every truncate logged is
	// committed (foldLog). Set by truncate, cleared by clearImageMarks; no
	// draws.
	logMark uint64
	logTo   int64 // bytes: the size that last truncate set (with logMark)
	// baseSet: the truncates a fsync committed (foldLog) are the file's
	// base, what ext4's journal holds for it whatever the crash: its
	// durable bytes below baseLow, then zeros to baseSize, every truncate
	// to 0 up to truncSeq baseTrunc. The image's crash starts the file's
	// tear from that base (FS.applyBase), as an ext4 profile's commitSizes
	// does on the live disk. false = none; cleared by clearImageMarks; no
	// draws.
	baseSet   bool
	baseSize  int64  // bytes: the base's size (valid while baseSet)
	baseLow   int64  // bytes: the base keeps the durable bytes below it (valid while baseSet)
	baseTrunc uint64 // the truncSeq the base holds: its truncates to 0 are durable (valid while baseSet)
	// unlinkedPath is the last live path of an unlinked or rename-overwritten
	// inode while it stays open; "" = live or never unlinked. Set by remove
	// and Rename, cleared by Crash, copied by Clone; no draws.
	unlinkedPath string
	// Symlink: the inode is a symbolic link, its data is target (the target
	// text as stored, absolute or relative), and Dir and data are unused.
	// Set by Symlink, never cleared; false = a directory (Dir) or a regular
	// file. No draws.
	Symlink bool
	// target is a symlink's target text, as the guest gave it (Symlink
	// refuses ""); "" when Symlink is false. Read through Readlink, copied
	// by Clone; no draws.
	target string
	// atime, mtime are the stored access and modification times the guest
	// set (SetTimes), ns since the epoch. A write or truncate clears them
	// (clearedTimes). Folded into the durable pair by the next fsync of the
	// file or a journal commit (persistFile, commitTimes); no draws.
	atime, mtime int64
	// atimeSet, mtimeSet say the time is stored, apart from its value: a
	// guest can store exactly 0 (os.Chtimes(f, time.Unix(0,0),
	// time.Unix(0,0)), the epoch pin of reproducible builds) and Linux
	// reads it back as 0, so a 0 value must not stand for "not set" (the
	// clock). Set by SetTimes, cleared by clearedTimes (a write or
	// truncate); the host reports the clock for an unset time. No draws.
	atimeSet, mtimeSet bool
	// atimeDur, mtimeDur are the durable twins of atime, mtime, ns. The
	// pair folds only with an fsync of the file (Sync) or a journal commit
	// (commitTimes), never at a writeback landing (persistFile persists
	// data alone); a crash before a fold gives them back as the live pair
	// (Crash). No draws.
	atimeDur, mtimeDur int64
	// atimeDurSet, mtimeDurSet are the durable twins of atimeSet, mtimeSet,
	// folded and restored with the pair (Sync, commitTimes, Crash). No
	// draws.
	atimeDurSet, mtimeDurSet bool
	// timesPending: the live stored pair may differ from the durable one, so
	// the inode is in FS.timesPend for the next commit's fold (markTimes,
	// commitTimes). false = the pairs agree, or no time was ever set.
	// Cleared by persistFile, commitTimes and Crash; no draws.
	timesPending bool
}

type Stats struct {
	Writes     int // write calls
	Fsyncs     int // fsync calls (file and directory)
	LostFsyncs int // fsyncs that returned OK but persisted nothing (Mode.LostFsyncProb)
	Crashes    int // Crash calls
	EIOs       int // injected EIO errors
	ENOSPCs    int // injected ENOSPC errors
	// FsyncDropped is the dirty sectors a failed fsync dropped without
	// persisting them (FsyncErr Linux models only).
	FsyncDropped int
	// StateErrs counts the ops a persistent fault state failed (SetFull,
	// AddBadRange, SetReadonly, SetShutdown); they are not in EIOs/ENOSPCs.
	StateErrs int
	// WritebackErrs counts the periodic writebacks (Mode.FS) of a file with
	// a dirty sector in a bad range, which failed and persisted nothing.
	WritebackErrs int
	// ZeroSized counts the files a journal commit made durable at their
	// size in zeros before any of their data (fsProfile.zeroSize),
	// including a file whose own fsync forced the commit and then
	// persisted its data over the zeros.
	ZeroSized int
	// SizeCommitted counts the files whose durable size or data a journal
	// commit changed to what a truncate or fallocate logged (grown with
	// zeros, or cut by a shrink), before their data
	// (fsProfile.fileSyncCommits, commitSizes).
	SizeCommitted int
}

type FS struct {
	mode    Mode              // filesystem mode (sector size, torn/fsync models), defaults applied by New
	rng     *rand.Rand        // seeded stream for torn-crash and injected-error draws; its order is part of the trace
	inodes  map[uint64]*Inode // all live inodes by number
	nextIno uint64            // next inode number to allocate; never 0
	root    uint64            // inode number of the root directory
	journal []jop             // directory ops not yet committed by a directory fsync, in order; empty = nothing pending
	Stats   Stats             // counters of ops and injected faults since New
	// Persistent fault states (states.go). All zero by default.
	full, readonly, shutdown bool
	bad                      []badRange // bad byte ranges that fail with EIO (AddBadRange); nil = none
	// Strict counts the strictness tags (strict.go) raised by this disk's
	// crashes: one count per crash that raised the tag. nil = none. It is
	// never traced.
	Strict map[string]int
	pend   strictSet // fsync strictness events not yet reported by a crash
	// syncMark is the journal length at the last successful (not lost)
	// file fsync: -ext4 (FileSyncCommitsJournal) would have committed
	// journal[:syncMark], so a crash that drops a link or a new-name
	// rename below it raises TagNeedsDirFsync. 0 = none; commit shifts it.
	syncMark int
	// Hook, if set, sees every injected-error decision after the seeded
	// draw is made: drawn is what the draw chose (OK, EIO or ENOSPC), canEIO
	// and canSpace say which errors the op can take (a read of cached data
	// cannot take EIO; only ops that allocate a block can take ENOSPC). It
	// returns the error to inject. The draws are the same with or without a
	// hook, so a hook that overrides outcomes (a fault plan) leaves the
	// random stream as it was. mangosim exec uses it to count, record and
	// replay op faults (host.Arm).
	Hook func(drawn Errno, canEIO, canSpace bool) Errno
	// ops counts the fault-eligible ops since New: every op that reaches
	// an injected-error draw site (fault, the ReadAt draw block), counted
	// whether or not a draw is made. op k is the k'th (from 0): the
	// ordinal a pick names (SetPicks).
	ops int
	// picks replaces the outcome of op k with picks[k] (OK, EIO or
	// ENOSPC) after the draw and before Hook; nil = none (SetPicks).
	picks map[int]Errno
	// cross is the next Crash's cross-file pick; nil = none (SetCrashPick).
	cross *crossPick
	// force is the tear's forced outcome while a pick's file tears again
	// (crossRun.tear); tearDrawn (0) = every coin is drawn from rng.
	force tearForce
	// last is 1 + the ordinal of the latest op that returned an injected
	// EIO or ENOSPC, not yet taken by TakeLastOp; 0 = none.
	last int
	// Clock returns the virtual time in ns. Only a Mode.FS profile with
	// periodic commits reads it; nil = time stays 0, so no periodic commit
	// or writeback ever fires. The host sets it to the sim clock.
	Clock func() int64
	// commitAt: virtual ns at which the journal commits with no fsync
	// (Mode.FS); 0 = nothing pending or no periodic commit.
	commitAt int64
	// sizePend: the inodes with a size not yet durable (Inode.sizePending),
	// in the order their size first became pending since the last commit,
	// so the commit applies them in a fixed order; nil = none. An entry
	// whose sizePending is false is skipped, so an inode listed again after
	// a clear is applied once.
	sizePend []*Inode
	// timesPend: the inodes with a stored time not yet durable
	// (Inode.timesPending), each listed once, so a commit folds their live
	// pair into the durable one (commitTimes) without visiting every inode;
	// nil = none. An entry whose timesPending is false is skipped, so an
	// inode listed again after a fold is applied once. Emptied by Crash
	// (the durable pair is the truth there).
	timesPend []*Inode
	// loose: a superset of the regular files in inodes whose size is not
	// durable (Inode.sizeLoose), each listed once (Inode.looseListed), so a
	// file fsync's pull-in (pullLoose) and a commit's commitSize and
	// syncCommit marks (commitEnds) visit the files that may be loose, not
	// every inode ever created. Every change outside Crash to the
	// length of a file's data or durable data, or to its truncSeq or
	// truncDur, ends with FS.listLoose; pruneLoose (at each pull and each
	// commitEnds) drops the members that are no longer loose or no longer
	// in inodes; Crash empties it (every
	// size is durable after it). Order is never observed: the marks are
	// idempotent. nil = none.
	loose []*Inode
	// due: the earliest commitAt or Inode.wbAt, virtual ns; 0 = none. It
	// may be stale-early (tick recomputes it), never late.
	due int64
	// committed counts the journal ops committed since New (commit), for
	// lostSync.names.
	committed uint64
	// lost: the lost fsyncs (Mode.LostFsyncProb) a profile with a periodic
	// commit may not yet have rescued (lostSync, writeback.go); always nil
	// under FSPosix.
	lost []lostSync
	// ext4Image: the disk is a CrashImage of a disk with Torn off, so its
	// crash is ext4 data=ordered's (Mode.imageTornProfile): page grain
	// (tearGrain), a zero extension's size whole (tearOrdered), the names a
	// file fsync would have committed kept (Crash). false = the disk's own
	// rules. A truncate's size is one change (Mode.AtomicTruncate, set by
	// CrashImage), every size change a later fsync committed is kept (a
	// growth, a shrink, a truncate to 0: Inode.logMark, applyBase), and a
	// shrink's freed blocks keep their bytes until the shrink commits
	// (cutLow).
	ext4Image bool
	// syncs counts the successful, not lost, fsyncs of a file or a
	// directory: each is a jbd2 commit on ext4 (Inode.logMark). No draws.
	syncs uint64
}

// New builds a disk in mode. It panics when mode.Check fails, a programmer
// error: callers holding a user's mode check it first.
func New(mode Mode, rng *rand.Rand) *FS {
	if mode.SectorSize == 0 {
		mode.SectorSize = 512
	}
	if err := mode.Check(); err != nil {
		panic(fmt.Errorf("disk.New: %w", err)) // R21: the sentinel is the value
	}
	if fsProfiles[mode.FS].fileSyncCommits {
		mode.FileSyncCommitsJournal = true
	}
	mode.TornProfile = mode.EffectiveTornProfile()
	fs := &FS{mode: mode, rng: rng, inodes: map[uint64]*Inode{}, nextIno: 1}
	r := fs.newInode(true)
	fs.root = r.Ino
	return fs
}

func (fs *FS) Mode() Mode { return fs.mode }
