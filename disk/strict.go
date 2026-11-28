package disk

import (
	"bytes"
	"fmt"
	"maps"
	"sort"
	"strings"
)

// Strictness tags (D9, the plan document "D9 Violation
// tags"). A tag names an event where the model chose an outcome that a real
// Linux filesystem under its common settings does not produce, so a
// violation found in a run that raised one may depend on the model rather
// than on the system under test. Tags are recorded with no draws and never
// reach the trace (CrashReport.String ignores them); they are metadata for
// the people reading a violation, never a verdict: no checker, exit code or
// relax check reads them.
//
// Each tag is raised when the strict choice changed an outcome (a file lost
// data, or a dentry was lost that ext4 would have kept). A false "no tag" is
// the costly direction (it would mark an artefact as model-independent), so
// where a rule cannot be exact it errs towards firing (see
// TagRenameOverUnsynced). What is shown (strict_cf_test.go), with torn
// crashes off: needs-dir-fsync fires iff the outcome differs from -ext4's;
// under TornPosix rename-over-unsynced fires whenever it differs from
// TornOrdered's; under TornOrdered some tag fires whenever it differs from
// -ext4 TornOrdered's. With tears, needs-dir-fsync is defined on a coupling
// (ext4Differs) and rename-over-unsynced can only over-fire. Known gap: the
// model's TornOrdered flush (jop.carry) keys on the rename target being
// durable, ext4's auto_da_alloc on its being live (jop.liveReplace). A
// rename over a name durable but no longer live (unlinked or renamed away)
// carries in the model and not on ext4, so the model is lenient there, and
// -ext4 TornOrdered can differ from TornOrdered with no tag; the tagless
// side then matches ext4. So no tag means the run did not depend on these
// five rules as far as the checks above go, not that it matches every
// relaxed mode. A tag never says a violation is an artefact (see the relax
// check and a causal A/B for that).
const (
	// TagNeedsDirFsync: at a crash, the durable tree (path -> inode) differs
	// from the one -ext4 would leave for the same crash (ext4Differs): the
	// crash dropped journal ops made before a successful fsync of any file
	// (FS.syncMark), which -ext4 commits with that fsync, and they change
	// a name: a create, mkdir, rename (new name or replacing) or unlink.
	// This covers the WAL pattern (rename to a new name, append, fsync,
	// crash), atomic replace or log-segment unlink followed by an fsync of
	// another file. -ext4 can also make a rename's target durable before
	// the rename, so the rename carries under TornOrdered; that case raises
	// TagRenameOverUnsynced instead when the target was live (review 384
	// B4), and nothing when it was not (the carry gap above). ext4 and XFS
	// persist the dentry on file fsync (C74, C78 inference); -ext4
	// (Mode.FileSyncCommitsJournal) removes it.
	TagNeedsDirFsync = "needs-dir-fsync"
	// TagRenameOverUnsynced: at a crash, a reachable file lost data (its
	// durable content is not its page cache content) after a committed
	// rename (by a dir fsync, an -ext4 file fsync or this crash's journal
	// prefix) over a name that existed, live or durable, whose source had
	// unsynced data at the rename and was not fsynced since, and which the
	// model did not flush (Inode.renUnsynced): an empty or partial file
	// under the old name. ext4's auto_da_alloc, XFS and btrfs flush the
	// data dirty at the rename with it (C45, C52). TornOrdered removes it
	// when the target name was durable at the rename; a target live but not
	// yet durable (created, even fsynced, with no dir fsync) raises it under
	// every profile, since the model's flush keys on the durable name and
	// ext4's on the live one (review 384 B4). Writes after the rename are
	// not part of that flush: a source clean at the rename never raises it.
	// A source dirty at the rename and written again after it raises it
	// even if the crash lost only the later writes, and so does a target
	// durable but not live under TornPosix (the tag errs towards firing).
	TagRenameOverUnsynced = "rename-over-unsynced"
	// TagTornAppendNonprefix: at a crash under TornPosix, a file that grew
	// kept its new size while a dropped appended sector held non-zero data,
	// leaving a zero tail or a zero hole before later appended data.
	// ext4 data=ordered, XFS and btrfs persist appends as a prefix (C43-C45,
	// C48); TornOrdered removes it.
	TagTornAppendNonprefix = "torn-append-nonprefix"
	// TagFsyncRetryPersisted: under FsyncErrPosix, a successful fsync of a
	// file whose previous fsync returned EIO with dirty data, followed by a
	// crash. On ext4, XFS and btrfs the failed writeback marks the pages
	// clean, so the retry persists none of their bytes (fsyncgate, C4-C6);
	// FsyncErrLinux removes it.
	TagFsyncRetryPersisted = "fsync-retry-persisted"
	// TagLostFsync: an fsync returned OK and persisted nothing
	// (Mode.LostFsyncProb) before a crash. It is already traced; the tag
	// names it. No real filesystem does this short of a lying device;
	// -lostfsync 0 removes it. Under -fs ext4 and xfs a crash raises it only
	// while a lost fsync is not yet rescued by the periodic commit and
	// writeback (lostSync, writeback.go).
	TagLostFsync = "lost-fsync"
)

// Tags is every strictness tag, sorted.
var Tags = []string{TagCrossFileTear, TagFsyncRetryPersisted, TagLostFsync, TagNeedsDirFsync, TagRenameOverUnsynced, TagTornAppendNonprefix}

// strictSet is a set of tags; sorted returns it as a sorted slice (nil if
// empty).
type strictSet map[string]struct{}

func (s strictSet) add(tag string) { s[tag] = struct{}{} }

func (s strictSet) sorted() []string {
	if len(s) == 0 {
		return nil
	}
	out := make([]string, 0, len(s))
	for t := range s {
		out = append(out, t)
	}
	sort.Strings(out)
	return out
}

// pendStrict records a strictness event of an fsync, reported at the next
// crash (without a crash the page cache still holds the data, so the event
// changed nothing a guest can see).
func (fs *FS) pendStrict(tag string) {
	if fs.pend == nil {
		fs.pend = strictSet{}
	}
	fs.pend.add(tag)
}

// crashStrictBefore raises the tags known before a crash that keeps the
// first keep journal ops commits anything: the pending fsync events, and
// needs-dir-fsync if -ext4 would give this crash a different durable tree
// (ext4Differs). It draws nothing.
func (fs *FS) crashStrictBefore(keep int, tags strictSet) {
	for t := range fs.pend {
		tags.add(t)
	}
	fs.pend = nil
	if !fs.mode.FileSyncCommitsJournal && fs.ext4Differs(keep) {
		tags.add(TagNeedsDirFsync)
	}
}

// ext4Differs is the needs-dir-fsync counterfactual. -ext4 commits the
// whole journal on every successful file fsync, so at this crash it would
// already have committed journal[:syncMark]; with the same keep draw for
// the ops after the mark, its crash keeps journal[:max(keep, syncMark)].
// The two crashes differ only in the ops journal[keep:syncMark], so it
// reports whether committing them changes the durable tree (path ->
// inode). File contents follow the inode and the tears draw the same
// either way, so equal trees give equal outcomes, with two exceptions. A
// carry op (a TornOrdered replacing rename) in that range also flushes
// data, so it counts as a difference (it errs towards firing). And -ext4
// may have made a rename's target durable before the rename (jop.replace
// reads the durable tree), turning on a carry after the mark; that is
// TagRenameOverUnsynced's case when the target was live, and the carry gap
// (see the header) when it was not. It draws nothing and changes nothing.
func (fs *FS) ext4Differs(keep int) bool {
	if keep >= fs.syncMark {
		return false
	}
	for _, op := range fs.journal[keep:fs.syncMark] {
		if op.carry {
			return true
		}
	}
	return !maps.Equal(fs.durPaths(fs.journal[:keep]), fs.durPaths(fs.journal[:fs.syncMark]))
}

// durPaths is the durable tree that committing ops (as commit does) would
// leave, as path -> inode for every entry reachable from the root ("d/x"
// for x in directory d). It copies only the directories ops touch and
// changes nothing.
func (fs *FS) durPaths(ops []jop) map[string]uint64 {
	over := map[uint64]map[string]uint64{} // the directories ops touch, copied
	ents := func(d uint64) map[string]uint64 {
		m, ok := over[d]
		if !ok {
			m = maps.Clone(fs.inodes[d].durEnts)
			if m == nil {
				m = map[string]uint64{}
			}
			over[d] = m
		}
		return m
	}
	for _, op := range ops {
		switch op.kind {
		case opLink:
			ents(op.dir)[op.name] = op.ino
		case opUnlink:
			delete(ents(op.dir), op.name)
		case opRename:
			d := ents(op.dir)
			ino, ok := d[op.name]
			if !ok {
				ino = op.ino
			}
			delete(d, op.name)
			ents(op.dir2)[op.name2] = ino
		}
	}
	out, seen := map[string]uint64{}, map[uint64]bool{}
	var walk func(prefix string, d uint64)
	walk = func(prefix string, d uint64) {
		if seen[d] {
			return
		}
		seen[d] = true
		m, ok := over[d]
		if !ok {
			m = fs.inodes[d].durEnts
		}
		for n, c := range m {
			out[prefix+n] = c
			if in := fs.inodes[c]; in != nil && in.Dir {
				walk(prefix+n+"/", c)
			}
		}
	}
	walk("", fs.root)
	return out
}

// renameLost reports whether file in, after its tear, lost data that
// ext4's auto_da_alloc would have flushed: the source of a committed rename
// over a live or durable name that the model did not flush, unsynced at the
// rename and not fsynced since (Inode.renUnsynced), whose durable content
// is not its page cache content. Crash tags it only if the file is
// reachable afterwards.
func (fs *FS) renameLost(in *Inode) bool {
	return in.renUnsynced && !bytes.Equal(in.dur, in.data)
}

// tornNonprefix reports whether a TornPosix tear of a file whose durable size
// is dsize, current data data and new durable size size dropped appended
// sector s with non-zero data inside the new size (a zero tail or hole that
// an in-order append cannot leave). Zero bytes dropped read the same either
// way, so they raise nothing.
func tornNonprefix(data []byte, ss, dsize, size, s int64) bool {
	if size <= dsize {
		return false
	}
	for i := max(s*ss, dsize); i < min((s+1)*ss, size, int64(len(data))); i++ {
		if data[i] != 0 {
			return true
		}
	}
	return false
}

// ModelString names a disk mode's fault models, for reports: the fsync
// error model, the torn profile ("off" when a crash is not torn), the
// filesystem profile (writeback.go) as "fs=<name>" whenever it is not
// posix, and "lostfsync" when fsyncs can be lost. A mode whose file fsync
// commits the journal without a profile (the -ext4 flag) is named
// "fs=ext4" too: that flag is ext4's fsync behavior without its writeback
// timing. FSPosix names nothing, so a default mode's label is unchanged
// (as CrashReport.String). For example "fsync=posix torn=posix fs=xfs".
func ModelString(m Mode) string {
	torn := "off"
	if m.Torn {
		torn = m.TornProfile.String()
	}
	s := fmt.Sprintf("fsync=%s torn=%s", m.FsyncErr, torn)
	fs := m.FS
	if fs == FSPosix && m.FileSyncCommitsJournal {
		fs = FSExt4
	}
	if fs != FSPosix {
		s += " fs=" + fs.String()
	}
	if m.LostFsyncProb > 0 {
		s += " lostfsync"
	}
	return s
}

// Models is ModelString over a run's disks: one model, or the distinct
// models joined by "; " in first-seen order if the nodes differ ("" for no
// disks). nil disks are skipped.
func Models(fss []*FS) string {
	var out []string
	for _, f := range fss {
		if f == nil {
			continue
		}
		if m := ModelString(f.mode); !containsStr(out, m) {
			out = append(out, m)
		}
	}
	return strings.Join(out, "; ")
}

// StrictTags is the union of the tags raised by the crashes of a run's
// disks, sorted; nil if none. nil disks are skipped.
func StrictTags(fss []*FS) []string {
	set := strictSet{}
	for _, f := range fss {
		if f == nil {
			continue
		}
		for t := range f.Strict {
			set.add(t)
		}
	}
	return set.sorted()
}

func containsStr(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}
