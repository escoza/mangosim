package disk

import (
	"sort"

	"go.escoza.com/mangosim/trace"
)

// TagCrossFileTear: a crash applied a cross-file pick (SetCrashPick): it
// forced a's and b's tears to outcomes some draw of the same crash gives
// (a's every coin dropped; b's journal op kept and its every coin landed,
// under the profile's own bounds), so a violation in the run may depend on
// that forced outcome rather than on a drawn one.
const TagCrossFileTear = "cross-file-tear"

// crossPick is a SetCrashPick pick: the paths of the file whose unsynced
// data the next crash loses (a) and of the file whose pending journal op
// and unsynced data it keeps (b). Both non-empty.
type crossPick struct {
	a string // the file whose unsynced data the crash loses; never ""
	b string // the file whose pending op and data the crash keeps; never ""
}

// crossRun is an applied pick while Crash runs: nil = no pick, or refused.
type crossRun struct {
	a, b  string // the pick's paths, as set
	ain   *Inode // a's inode (a regular file with unsynced data); never nil
	bin   *Inode // b's inode if b names a regular file now; nil = none
	bsync bool   // b had no unsynced data at the crash (or bin is nil)
	drawn int    // the journal prefix the crash drew
	keep  int    // the prefix it commits: max(drawn, b's last op index + 1)
	bdata string // b's data outcome (trace.CrossFileBData); "" until b tears (crossRun.tear)
}

// SetCrashPick makes the next Crash force one outcome its draws can
// already give: the unsynced data of file a lost, the latest pending
// journal op naming file b kept, and b's unsynced data written as far as
// the profile lets any draw write it. The draws are made as without the
// pick (R11: it draws nothing): the crash raises its drawn journal prefix
// to cover b's op, and after a's and b's tear coins are drawn and their
// outcomes dropped, each tears again with every coin forced (crossRun.tear):
// a's to the dropped side, b's to the landed side, through the tear's own
// bounds (dropped pages, a bad range, mapWait, a pulled unmapped file,
// syncOnly, the xfs ioend floor). A file the crash does not tear (not in
// flight) keeps what it had. A pick the
// crash cannot apply (torn off, nothing to lose or keep, b's latest op an
// unlink, a raise that would commit a carry rename, whose snapshot feeds
// later draws) is refused, and the crash reports why
// (CrashReport.CrossFile), as a DiskPick the op cannot take is dropped.
// The pick is used by one Crash; a later SetCrashPick replaces it. Clone
// copies it. a and b are paths from the root; both must be non-empty.
func (fs *FS) SetCrashPick(a, b string) { fs.cross = &crossPick{a, b} }

// Unsynced reports whether regular file in has data not yet durable: dirty
// sectors or a size change. It draws nothing.
func (fs *FS) Unsynced(in *Inode) bool {
	return !in.Dir && (len(in.dirty) > 0 || len(in.data) != len(in.dur))
}

// CrossFileB resolves a cross-file pick's empty b now, for a: the file the
// latest pending journal op names (its new name for a rename), else the
// regular file other than a with unsynced data first dirtied latest
// (Inode.dirtyAt; the first in path order among equals). unlink reports
// that the latest op is an unlink, which names no file: the pick is then
// refused, never moved to an earlier op. "" = nothing to resolve to. It
// draws nothing.
func (fs *FS) CrossFileB(a string) (b string, unlink bool) {
	if n := len(fs.journal); n > 0 {
		op := fs.journal[n-1]
		dir, name := op.dir, op.name
		if op.kind == opRename {
			dir, name = op.dir2, op.name2
		}
		return fs.entPath(dir, name), op.kind == opUnlink
	}
	best, at := "", int64(0)
	for _, p := range fs.livePaths() {
		if in := fs.inodes[p.ino]; p.path != a && fs.Unsynced(in) && (best == "" || in.dirtyAt > at) {
			best, at = p.path, in.dirtyAt
		}
	}
	return best, false
}

type livePath struct {
	path string // the path from the root
	ino  uint64 // the inode it names
}

// livePaths lists every live entry under the root, in path order.
func (fs *FS) livePaths() []livePath {
	var out []livePath
	var rec func(prefix string, d *Inode)
	rec = func(prefix string, d *Inode) {
		for _, e := range fs.List(d) {
			out = append(out, livePath{prefix + e.Name, e.Ino})
			if e.Dir {
				rec(prefix+e.Name+"/", fs.inodes[e.Ino])
			}
		}
	}
	rec("", fs.Root())
	sort.Slice(out, func(i, j int) bool { return out[i].path < out[j].path })
	return out
}

// Path returns the live path of inode in from the root ("/" for the root
// directory), or its last live path before unlink or rename overwrite, or ""
// if in is nil or unreachable with no recorded path. It draws nothing and
// mutates nothing.
func (fs *FS) Path(in *Inode) string {
	if in == nil {
		return ""
	}
	if in.Ino == fs.root {
		return "/"
	}
	for _, p := range fs.livePaths() {
		if p.ino == in.Ino {
			return p.path
		}
	}
	return in.unlinkedPath
}

// entPath is the live path of entry name in directory dir, "" if dir is
// not reachable from the root.
func (fs *FS) entPath(dir uint64, name string) string {
	if dir == fs.root {
		return name
	}
	for _, p := range fs.livePaths() {
		if p.ino == dir {
			return p.path + "/" + name
		}
	}
	return ""
}

// crossPlan decides the pick of this crash (fs.cross) before anything
// commits, with drawn the journal prefix the crash drew, and clears it.
// It returns the applied pick (nil = none or refused) and a refusal's
// trace tail ("" = none). It draws nothing and changes nothing else.
func (fs *FS) crossPlan(torn bool, drawn int) (*crossRun, string) {
	p := fs.cross
	fs.cross = nil
	if p == nil {
		return nil, ""
	}
	refuse := func(why string) (*crossRun, string) { return nil, trace.CrossFileRefused(p.a, p.b, why) }
	if !torn {
		return refuse(trace.CrossNotTorn)
	}
	ain, e := fs.Lookup(fs.Root(), p.a)
	if e != OK || !fs.Unsynced(ain) {
		return refuse(trace.CrossANothing)
	}
	bin, e := fs.Lookup(fs.Root(), p.b)
	if e != OK || bin.Dir {
		bin = nil
	}
	j := -1 // the latest journal op on b's name
	left := maxFollows
	if dir, name, e := fs.walk(fs.Root(), p.b, &left); e == OK && name != "" {
		for i, op := range fs.journal {
			if op.dir == dir.Ino && op.name == name || op.kind == opRename && op.dir2 == dir.Ino && op.name2 == name {
				j = i
			}
		}
	}
	switch {
	case j < 0 && (bin == nil || !fs.Unsynced(bin)):
		return refuse(trace.CrossBNothing)
	case j >= 0 && fs.journal[j].kind == opUnlink:
		return refuse(trace.CrossBUnlink)
	case bin == ain:
		return refuse(trace.CrossSame)
	}
	keep := drawn
	if j+1 > drawn {
		// Raising keep commits journal[drawn:j+1]; a carry there would
		// apply its snapshot to the source's durable data, which the tear
		// coins read (H1).
		for _, op := range fs.journal[drawn : j+1] {
			if op.carry {
				return refuse(trace.CrossCarry)
			}
		}
		keep = j + 1
	}
	return &crossRun{a: p.a, b: p.b, ain: ain, bin: bin, bsync: bin == nil || !fs.Unsynced(bin), drawn: drawn, keep: keep}, ""
}

// tearForce is a forced tear's outcome for every coin (FS.tearCoin).
type tearForce int8

const (
	tearDrawn tearForce = iota // every coin is drawn from fs.rng
	tearDrop                   // every coin takes its dropped side: nothing more becomes durable (a)
	tearLand                   // every coin takes its landed side: all the profile lets land does (b)
)

// tearCoin is a tear's coin over n outcomes: fs.rng.IntN(n), or under a
// forced tear (fs.force) drop or land, the outcome that keeps the least or
// the most of the file's unsynced data; both lie in [0, n). A forced tear
// draws nothing: tearPosix's and tearOrdered's other draws (TornWriteback's
// garbage seed, the sizeAhead coin's k2) run only after a dropped appended
// sector inside a grown size or a sizeAhead coin of 1, which neither side
// gives (drop keeps the old size and k 0, land drops only a sector in a bad
// range, and crossRun.force tears such a b as drawn).
func (fs *FS) tearCoin(n, drop, land int) int {
	switch fs.force {
	case tearDrop:
		return drop
	case tearLand:
		return land
	}
	return fs.rng.IntN(n)
}

// tear is a torn crash of file in (in flight, with unsynced data):
// tearOrdered for a grown or truncated file under an ordered profile
// (TornOrdered, TornOrdered512), else tearPosix.
func (fs *FS) tear(in *Inode, rep *CrashReport, tags strictSet, now int64) {
	// A file with a committed base (applyBase) and no shrink below it tears
	// ordered too: its writes past the base's low are fresh blocks.
	if trunc := in.truncSeq != in.truncDur; fs.mode.TornProfile.ordered() && (trunc || len(in.data) > len(in.dur) || (fs.ext4Image && in.baseSet && len(in.data) == len(in.dur))) {
		fs.tearOrdered(in, rep, trunc, now)
	} else {
		fs.tearPosix(in, rep, tags)
	}
}

// tear tears in under pick c (nil = none). A file other than a and b, and
// a b with a dirty sector in a bad range (b data bad range: kept as
// drawn), tears as drawn (fs.tear). For a and b the tear is made with its
// draws, its outcome (durable data, kept sectors, strict tags) dropped
// (H1: every draw as without the pick), then made again with every coin
// forced (tearCoin), a's to the dropped side and b's to the landed side,
// so the profile's bounds still hold. The forced tear draws nothing.
func (c *crossRun) tear(fs *FS, in *Inode, rep *CrashReport, tags strictSet, now int64) {
	force := c.force(fs, in)
	if force == tearDrawn {
		fs.tear(in, rep, tags, now)
		return
	}
	dur, kept := in.dur, rep.KeptSectors // the tears replace in.dur, never write into it
	fs.tear(in, rep, strictSet{}, now)
	in.dur, rep.KeptSectors = dur, kept
	fs.force = force
	fs.tear(in, rep, tags, now)
	fs.force = tearDrawn
	if force == tearLand {
		c.bdata = trace.CrossBKept
	}
}

// force is the forced outcome of in's tear under pick c: tearDrop for a,
// tearLand for b unless a dirty sector of b is in a bad range (then
// tearDrawn, b data bad range: a TornWriteback tear seeds stale bytes over
// it from a draw), tearDrawn for any other file or no pick.
func (c *crossRun) force(fs *FS, in *Inode) tearForce {
	switch {
	case c == nil:
	case in == c.ain:
		return tearDrop
	case in == c.bin:
		for s := range in.dirty {
			if fs.badSector(in, s) {
				c.bdata = trace.CrossBBadRange
				return tearDrawn
			}
		}
		return tearLand
	}
	return tearDrawn
}

// line is the applied pick's trace tail, with b's data outcome: a b the
// tear loop did not tear kept nothing it could force (not in flight), or
// had nothing to force (none).
func (c *crossRun) line() string {
	if c.bdata == "" {
		c.bdata = trace.CrossBNotInFlight
		if c.bsync {
			c.bdata = trace.CrossBNone
		}
	}
	return trace.CrossFileApplied(c.a, c.b, c.drawn, c.keep, c.bdata)
}
