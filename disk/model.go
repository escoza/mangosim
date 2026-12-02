package disk

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// ---- configuration model ----

// Errno uses WASI preview 1 numbering so the host can return it as is.
type Errno uint16

const (
	OK        Errno = 0
	EBADF     Errno = 8
	EEXIST    Errno = 20
	EFBIG     Errno = 22
	EINVAL    Errno = 28
	EIO       Errno = 29
	ENOSPC    Errno = 51
	EISDIR    Errno = 31
	ENOENT    Errno = 44
	ENOTDIR   Errno = 54
	ENOTEMPTY Errno = 55
	EPERM     Errno = 63
	EROFS     Errno = 69
)

// MaxFileSize is the largest size a file can reach, in bytes (4 GiB). It
// is a sim limit, not Linux's: ext4's s_maxbytes is 16 TiB. A file's data
// is held in host memory, dense even over holes, so without a cap a guest's
// Truncate(1<<40), or a write at a huge offset, allocates that much. A
// non-empty write, a truncate or an allocate that would take a file past it
// fails with EFBIG and changes nothing; Linux would write the part below
// s_maxbytes (a short write). An empty write never fails with EFBIG, as on
// Linux. 4 GiB is above badger's default vlog files, which it truncates
// sparsely to 2*ValueLogFileSize (about 2 GiB).
//
// The cap guards against a single bogus size; it is not a memory budget.
// A file of size S costs S bytes of page cache, S more of durable copy once
// fsynced, and a map entry per dirty or cached sector (S/SectorSize, about
// 4M entries for 2 GiB at 512 B), and every Clone (fork) copies all of it.
// Many files near the cap can still exhaust host memory. Storing holes
// sparsely would remove the cost of sparse growth, but every crash, tear
// and fsync path reads the dense data and the per-sector sets.
const MaxFileSize int64 = 1 << 32

func (e Errno) Error() string { return fmt.Sprintf("disk errno %d", uint16(e)) }

type Mode struct {
	SectorSize             int     // default 512
	Torn                   bool    // crash keeps a random subset of dirty sectors and a journal prefix
	LostFsyncProb          float64 // chance that an fsync returns OK but does nothing
	FileSyncCommitsJournal bool    // ext4-like: fsync of a file also commits namespace ops
	// AtomicTruncate changes one torn-crash outcome. When a crash keeps a
	// file's old (durable) size, the range an unsynced truncate removed
	// shows its durable bytes, as on ext4 and XFS, where a truncate is one
	// journaled metadata change: after a crash the file has the old size and
	// old data, or the new size. By default (false) each removed sector is
	// zero or its old content on a coin flip, which can zero the middle of a
	// file that was fsynced complete (sqlite's TRUNCATE journal then plays
	// back nothing and the database is malformed; compat/X4.md). The draws
	// are the same either way, so the knob changes bytes, never the random
	// stream; it is off so that existing traces stay byte-identical.
	AtomicTruncate bool

	// Injected errors. Each op that can fail draws once per call, and only
	// when the probability is > 0, so a zero value consumes no randomness
	// and leaves every earlier seed's trace unchanged.
	//
	// EIOProb applies to reads, writes, truncates, fsyncs and namespace ops.
	// A read fails only if some sector it covers is not in the page cache
	// (Inode.cache: written, truncated or read since the last power loss),
	// since a cached read never reaches the device; the draw is made
	// either way. A failed op has no effect. A failed fsync persists nothing and leaves
	// the data dirty, so a retry can succeed, unless FsyncErr says
	// otherwise.
	EIOProb float64
	// ENOSPCProb applies to writes that allocate a block, Allocate, and
	// the name ops the -fs profile lets fail on a full disk (mkdir always;
	// create on posix and xfs; rename on posix only; on ext4 a create or a
	// new-name rename into a directory whose first block is full,
	// dirNeedsBlock: grounding D10, the name-op cells); the coin is tossed on every create and rename either
	// way, so the stream does not depend on the profile. A failed write
	// lands a prefix of the buffer (possibly empty) and reports ENOSPC,
	// like a full disk: on posix and ext4 a seeded block-rounded prefix, on
	// xfs only the bytes in already-allocated blocks (enospcPrefix).
	ENOSPCProb float64
	// FsyncLat is the mean virtual time an fsync takes (see SyncBegin),
	// drawn per fsync. 0 = the profile's fixed device time with no draw:
	// 1 ms under ext4 and xfs, none under posix (fsProfile.syncCost). An
	// explicit value replaces that cost; it is never added to it.
	FsyncLat time.Duration
	// ReadLat is the mean virtual time a data read takes (fd_read, fd_pread;
	// CallDelay). Off by default, changes no trace: zero draws nothing.
	ReadLat time.Duration
	// WriteLat is the mean virtual time a data write takes (fd_write,
	// fd_pwrite; WriteBegin). While a write waits, its file's writes are in
	// flight for a torn crash under ext4 and XFS (inFlight, rule 2), as an
	// fsync wait's are. Off by default, changes no trace: zero draws nothing.
	WriteLat time.Duration
	// OpLat is the mean virtual time a metadata call takes: open, stat,
	// readdir, truncate, rename, unlink, mkdir (CallDelay). Off by default,
	// changes no trace: zero draws nothing.
	OpLat time.Duration
	// FsyncErr is what a failed fsync of a regular file does to the data it
	// was writing (see FsyncErrMode). It changes outcomes only after an
	// injected EIO and draws nothing, so the zero value FsyncErrPosix (strict
	// posix) leaves every earlier seed's trace unchanged. The zero value is
	// not the commands' default: that is DefaultModel() (Linux), once WP4
	// flips them (see Model).
	FsyncErr FsyncErrMode
	// PageSize is the page cache's page size (default 4096) under a Linux
	// FsyncErr model: dirtiness is tracked per page, so a write anywhere in
	// a page whose earlier failed fsync was dropped marks the whole page
	// dirty, and the next successful fsync writes all of it, including the
	// dropped bytes. It is rounded up to a multiple of SectorSize and does
	// not affect torn crashes or any other model.
	PageSize int
	// TornProfile picks how a torn crash (Torn) treats file data (see
	// TornProfileMode). A non-zero profile needs Torn: Check refuses it
	// with Torn false (ErrTornProfileNeedsTorn), so Torn false always means
	// no torn crash. TornPosix (0) is the original rule and draws nothing
	// new, so it leaves every earlier seed's trace unchanged.
	TornProfile TornProfileMode
	// FS is the filesystem profile for rows D1, D2, P2, D3 and D7
	// (writeback.go): FSExt4 and FSXFS turn FileSyncCommitsJournal on
	// (New), commit un-fsynced names and data after the measured delays
	// (FS.Clock), flush a file renamed over a durable name with the rename,
	// and give a torn crash TornOrdered when TornProfile is TornPosix.
	// FSPosix, the zero value, is the original, stricter-than-Linux model:
	// strict posix, not the commands' default (that is DefaultModel(), and
	// WP4 flips it to ext4). It draws nothing new and leaves every earlier
	// seed's trace unchanged.
	FS FSProfile
}

// TornProfileMode selects the torn-crash rule for file data. The journal
// (namespace ops) keeps a seeded prefix under every profile. Claim ids are
// rows of the research notes; C45 is checked in
// c45-confirm.md there.
type TornProfileMode uint8

const (
	// TornPosix: every dirty sector survives or not on its own coin, and a
	// file whose size changed keeps its durable or its current size on
	// another coin; lost sectors inside the size read as zeros (the
	// default; ALICE's permissive model, C127).
	TornPosix TornProfileMode = iota
	// TornOrdered: ext4 data=ordered (also nodelalloc), XFS and btrfs. A
	// dirty sector wholly below the durable size (an overwrite) still tears
	// on its own coin (C44), but appended data persists as an in-order
	// prefix chosen by one draw, and the durable size ends with the kept
	// prefix, so it never runs ahead of the data and an append never leaves
	// a zero hole (C43, C45, C48, C55, C128). A rename over a durable name
	// makes the renamed file's data as it was at the rename durable when
	// the rename commits; later writes tear by these rules (ext4
	// auto_da_alloc; C45, C52). A rewrite after a truncate to 0 (O_TRUNC)
	// persists as truncate-then-append: the old data, or a prefix of the
	// new, never a mix (C45). Any other file that shrank tears as under
	// TornPosix.
	TornOrdered
	// TornWriteback: ext4 data=writeback. TornPosix's draws, but a lost
	// appended sector inside the kept size holds stale garbage rather than
	// zeros (C47, C129), filled from one draw per affected file.
	TornWriteback
)

func (m TornProfileMode) String() string {
	switch m {
	case TornPosix:
		return "posix"
	case TornOrdered:
		return "ordered"
	case TornWriteback:
		return "writeback"
	}
	return fmt.Sprintf("TornProfileMode(%d)", uint8(m))
}

// ParseTornProfile parses a TornProfileMode name ("posix", "ordered",
// "writeback").
func ParseTornProfile(s string) (TornProfileMode, error) {
	for m := TornPosix; m <= TornWriteback; m++ {
		if s == m.String() {
			return m, nil
		}
	}
	return 0, fmt.Errorf("unknown torn profile %q (want posix, ordered or writeback)", s)
}

// MarshalText and UnmarshalText make the profile a flag.TextVar and a JSON
// string.
func (m TornProfileMode) MarshalText() ([]byte, error) { return []byte(m.String()), nil }

func (m *TornProfileMode) UnmarshalText(b []byte) error {
	v, err := ParseTornProfile(string(b))
	if err == nil {
		*m = v
	}
	return err
}

// Model is the pair that names a run's disk model: the filesystem profile
// (Mode.FS, writeback.go) and the failed-fsync model (Mode.FsyncErr). Once
// WP4 flips the commands to it, it will be the one value a command's
// default comes from (DefaultModel); nothing outside this package reads it
// yet, and each command still keeps its own zero-value pair. Its String
// spelling ("ext4+linux") is the form WP4 will write into trace headers; it
// is not the report label (ModelString).
type Model struct {
	// FS is the filesystem profile; the zero value FSPosix is strict posix,
	// not the commands' default.
	FS FSProfile
	// FsyncErr is the failed-fsync model; the zero value FsyncErrPosix is
	// strict posix, not the commands' default.
	FsyncErr FsyncErrMode
}

// Strict is the strict POSIX model, posix+posix: the zero Model.
var Strict = Model{FS: FSPosix, FsyncErr: FsyncErrPosix}

// Linux is ext4's crash rules with Linux's failed-fsync semantics,
// ext4+linux: what DefaultModel returns.
var Linux = Model{FS: FSExt4, FsyncErr: FsyncErrLinux}

// DefaultModel is the one default disk model, what every command that does
// not name a model runs under once WP4 flips them to it. Nothing reads it
// yet. It is ext4+linux, the value Linux starts with; it is spelled out
// rather than read from the exported var Linux, so assigning to Linux
// anywhere in the process cannot change every command's default.
func DefaultModel() Model { return Model{FS: FSExt4, FsyncErr: FsyncErrLinux} }

// String names the model from the existing profile and mode names as
// "<fs>+<fsyncerr>" ("ext4+linux"; the zero Model is "posix+posix").
func (m Model) String() string { return m.FS.String() + "+" + m.FsyncErr.String() }

// ParseModel parses a Model name, "<fs>+<fsyncerr>" as Model.String writes
// it (e.g. "ext4+linux"): an unknown profile or mode name, or any other
// shape, is an error.
func ParseModel(s string) (Model, error) {
	fsName, syncName, ok := strings.Cut(s, "+")
	if !ok {
		return Model{}, fmt.Errorf("unknown disk model %q (want <fs>+<fsyncerr>, e.g. %q)", s, Linux)
	}
	fs, err := ParseFSProfile(fsName)
	if err != nil {
		return Model{}, fmt.Errorf("unknown disk model %q: %w", s, err)
	}
	sync, err := ParseFsyncErr(syncName)
	if err != nil {
		return Model{}, fmt.Errorf("unknown disk model %q: %w", s, err)
	}
	return Model{FS: fs, FsyncErr: sync}, nil
}

// ErrTornProfileNeedsTorn is Check's error for a non-zero TornProfile with
// Torn false. New used to turn Torn back on for it, so a caller that set
// Torn false with the ordered profile got torn crashes while believing they
// were off (PR #486 review); the contradiction is now refused.
var ErrTornProfileNeedsTorn = errors.New("a torn profile other than posix needs Torn (torn crashes on)")

// Check validates mode before New: the FS profile must be known, and a torn
// profile other than TornPosix needs Torn. host.Run calls it and returns its
// error; New panics on it.
func (m Mode) Check() error {
	if int(m.FS) >= len(fsProfiles) {
		return fmt.Errorf("unknown %v", m.FS)
	}
	if !m.Torn && m.TornProfile != TornPosix {
		return fmt.Errorf("TornProfile %v: %w", m.TornProfile, ErrTornProfileNeedsTorn)
	}
	return nil
}

// EffectiveTornProfile is the torn rule a disk built with m (New) applies:
// with a torn crash on and TornProfile TornPosix, the FS profile's own torn
// rule (TornOrdered under FSExt4 and FSXFS, TornPosix under FSPosix);
// otherwise m.TornProfile as set. It is the one place that rule lives: New
// applies it, and the relax check (raftguest/scenario.Relax) asks it whether
// a run's torn crashes are posix in fact. An FS that Check refuses keeps
// m.TornProfile.
func (m Mode) EffectiveTornProfile() TornProfileMode {
	if m.Torn && m.TornProfile == TornPosix && int(m.FS) < len(fsProfiles) {
		return fsProfiles[m.FS].torn
	}
	return m.TornProfile
}
