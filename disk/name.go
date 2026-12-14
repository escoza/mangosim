package disk

import (
	"sort"
	"strings"
)

// ---- namespace operations ----

func (fs *FS) newInode(dir bool) *Inode {
	in := &Inode{Ino: fs.nextIno, Dir: dir, dirty: map[int64]struct{}{}, cache: map[int64]struct{}{}}
	fs.nextIno++
	if dir {
		in.ents = map[string]uint64{}
		in.durEnts = map[string]uint64{}
	}
	fs.inodes[in.Ino] = in
	return in
}

func (fs *FS) Root() *Inode { return fs.inodes[fs.root] }

func split(path string) []string {
	var out []string
	for _, c := range strings.Split(path, "/") {
		if c == "" || c == "." {
			continue
		}
		out = append(out, c)
	}
	return out
}

// walk resolves all but the last component; returns the parent dir and the
// last name ("" if path names dir itself).
func (fs *FS) walk(dir *Inode, path string) (*Inode, string, Errno) {
	cs := split(path)
	if len(cs) == 0 {
		return dir, "", OK
	}
	cur := dir
	for _, c := range cs[:len(cs)-1] {
		if c == ".." {
			return nil, "", EPERM
		}
		if !cur.Dir {
			return nil, "", ENOTDIR
		}
		ino, ok := cur.ents[c]
		if !ok {
			return nil, "", ENOENT
		}
		cur = fs.inodes[ino]
	}
	if !cur.Dir {
		return nil, "", ENOTDIR
	}
	last := cs[len(cs)-1]
	if last == ".." {
		return nil, "", EPERM
	}
	return cur, last, OK
}

func (fs *FS) Lookup(dir *Inode, path string) (*Inode, Errno) {
	p, name, e := fs.walk(dir, path)
	if e != OK {
		return nil, e
	}
	if name == "" {
		return p, OK
	}
	ino, ok := p.ents[name]
	if !ok {
		return nil, ENOENT
	}
	return fs.inodes[ino], OK
}

type OpenFlags struct {
	Create    bool // create the file if absent
	Excl      bool // with Create: fail with EEXIST if the file exists
	Trunc     bool // truncate an existing file to size 0
	Directory bool // the path must be a directory
	// Write: the file is opened for writing. Only a read-only filesystem
	// (SetReadonly) reads it: opening an existing file for writing then
	// fails with EROFS, as open(2) does.
	Write bool
}

func (fs *FS) Open(dir *Inode, path string, fl OpenFlags) (*Inode, Errno) {
	fs.tick() // periodic commits due before this op (Mode.FS)
	if e := fs.shutErr(); e != OK {
		return nil, e
	}
	p, name, e := fs.walk(dir, path)
	if e != OK {
		return nil, e
	}
	if name == "" {
		if fl.Create && fl.Excl {
			return nil, EEXIST
		}
		return p, OK
	}
	if ino, ok := p.ents[name]; ok {
		if fl.Create && fl.Excl {
			return nil, EEXIST
		}
		in := fs.inodes[ino]
		if fl.Directory && !in.Dir {
			return nil, ENOTDIR
		}
		if !in.Dir && (fl.Trunc || fl.Write) {
			if e := fs.roErr(); e != OK {
				return nil, e
			}
		}
		if fl.Trunc && !in.Dir {
			if e := fs.fault(false, false); e != OK {
				return nil, e
			}
			fs.truncate(in, 0)
		}
		return in, OK
	}
	if !fl.Create || fl.Directory {
		return nil, ENOENT
	}
	grow := fs.dirNeedsBlock(p, name)
	sp := fs.prof().createSpace || grow
	if e := fs.spaceErr(sp); e != OK {
		return nil, e
	}
	if e := fs.fault(true, sp); e != OK {
		return nil, e
	}
	in := fs.newInode(false)
	fs.link(p, name, in.Ino, grow)
	return in, OK
}

// link adds name to p, the dirent add of a create and a mkdir. grow is
// dirNeedsBlock(p, name), taken before the op's gates: it marks p grown
// (Inode.dirGrown) and never clears the mark.
func (fs *FS) link(p *Inode, name string, ino uint64, grow bool) {
	p.ents[name] = ino
	p.dirGrown = p.dirGrown || grow
	fs.logOp(jop{kind: opLink, dir: p.Ino, name: name, ino: ino})
}

func (fs *FS) Mkdir(dir *Inode, path string) Errno {
	fs.tick() // periodic commits due before this op (Mode.FS)
	if e := fs.shutErr(); e != OK {
		return e
	}
	p, name, e := fs.walk(dir, path)
	if e != OK {
		return e
	}
	if name == "" {
		return EEXIST
	}
	if _, ok := p.ents[name]; ok {
		return EEXIST
	}
	// A mkdir always takes the space gate (a new inode and its first
	// block); its dirent add grows the parent as a create's does.
	grow := fs.dirNeedsBlock(p, name)
	if e := fs.spaceErr(true); e != OK {
		return e
	}
	if e := fs.fault(true, true); e != OK {
		return e
	}
	in := fs.newInode(true)
	fs.link(p, name, in.Ino, grow)
	return OK
}

// remove is unlink and rmdir. The mount check comes before the victim
// lookup, as in Linux: do_unlinkat and do_rmdir (fs/namei.c) call
// mnt_want_write (EROFS on a read-only mount) right after resolving the
// parent, before they look up the victim, so a missing name or a wrong type
// on a read-only filesystem is EROFS, not ENOENT/ENOTDIR/EISDIR/ENOTEMPTY.
func (fs *FS) remove(dir *Inode, path string, wantDir bool) Errno {
	fs.tick() // periodic commits due before this op (Mode.FS)
	if e := fs.shutErr(); e != OK {
		return e
	}
	p, name, e := fs.walk(dir, path)
	if e != OK {
		return e
	}
	if name == "" {
		return EPERM
	}
	if e := fs.roErr(); e != OK {
		return e
	}
	ino, ok := p.ents[name]
	if !ok {
		return ENOENT
	}
	in := fs.inodes[ino]
	if wantDir && !in.Dir {
		return ENOTDIR
	}
	if !wantDir && in.Dir {
		return EISDIR
	}
	if in.Dir && len(in.ents) > 0 {
		return ENOTEMPTY
	}
	if e := fs.fault(false, false); e != OK {
		return e
	}
	in.unlinkedPath = fs.entPath(p.Ino, name)
	delete(p.ents, name)
	fs.logOp(jop{kind: opUnlink, dir: p.Ino, name: name})
	return OK
}

func (fs *FS) Unlink(dir *Inode, path string) Errno { return fs.remove(dir, path, false) }
func (fs *FS) Rmdir(dir *Inode, path string) Errno  { return fs.remove(dir, path, true) }

// Rename follows do_renameat2's order (fs/namei.c): both parents are
// resolved, then mnt_want_write runs (EROFS on a read-only mount), and only
// then are the source and target looked up — so a missing source or a
// wrong-type target on a read-only filesystem is EROFS, not
// ENOENT/EISDIR/ENOTDIR/ENOTEMPTY/EINVAL.
func (fs *FS) Rename(odir *Inode, opath string, ndir *Inode, npath string) Errno {
	fs.tick() // periodic commits due before this op (Mode.FS)
	if e := fs.shutErr(); e != OK {
		return e
	}
	op, oname, e := fs.walk(odir, opath)
	if e != OK {
		return e
	}
	np, nname, e := fs.walk(ndir, npath)
	if e != OK {
		return e
	}
	if oname == "" || nname == "" {
		return EINVAL
	}
	if e := fs.roErr(); e != OK {
		return e
	}
	ino, ok := op.ents[oname]
	if !ok {
		return ENOENT
	}
	src := fs.inodes[ino]
	if tino, ok := np.ents[nname]; ok {
		if tino == ino {
			return OK
		}
		t := fs.inodes[tino]
		if t.Dir && !src.Dir {
			return EISDIR
		}
		if !t.Dir && src.Dir {
			return ENOTDIR
		}
		if t.Dir && len(t.ents) > 0 {
			return ENOTEMPTY
		}
	}
	if src.Dir && fs.isAncestor(ino, np.Ino) {
		return EINVAL
	}
	tino, liveReplace := np.ents[nname]
	grow := !liveReplace && fs.dirNeedsBlock(np, nname)
	sp := fs.prof().renameSpace || grow
	if e := fs.spaceErr(sp); e != OK {
		return e
	}
	if e := fs.fault(true, sp); e != OK {
		return e
	}
	if liveReplace {
		fs.inodes[tino].unlinkedPath = fs.entPath(np.Ino, nname)
	}
	_, replace := np.durEnts[nname]
	delete(op.ents, oname)
	np.ents[nname] = ino
	np.dirGrown = np.dirGrown || grow
	j := jop{kind: opRename, dir: op.Ino, name: oname, dir2: np.Ino, name2: nname, ino: ino, replace: replace, liveReplace: liveReplace,
		unsynced: !src.Dir && (len(src.dirty) > 0 || len(src.data) != len(src.dur)), srcPersist: src.persistSeq}
	if replace && (fs.mode.TornProfile.ordered() || fs.prof().renameFlush) && !src.Dir {
		// ext4's auto_da_alloc starts writeback of the pages dirty at
		// rename time (C52); later writes are not part of it.
		j.carry, j.snap, j.snapPersist, j.snapTrunc, j.snapW = true, fs.flushed(src), src.persistSeq, src.truncSeq, src.wLive
		if src.wbMap && src.wbSnap != nil {
			// After the flusher wakeup (Inode.wbSnap) the rename's flush
			// maps the pages dirty now in the transaction the map commit
			// closes, so that commit carries the rename's data, never data
			// older than what the rename's own commit made durable
			// (applySnap).
			src.wbSnap = append([]byte(nil), j.snap...)
		}
		if src.sizePending {
			// The snapshot becomes the durable data at the same commit
			// (applySnap, then commitSizes), with every size logged
			// before the rename already in it: only later ones remain.
			src.sizePend, src.sizeLow = int64(len(j.snap)), int64(len(j.snap))
		}
	}
	fs.logOp(j)
	return OK
}

func (fs *FS) isAncestor(a, b uint64) bool {
	// is directory a an ancestor of (or equal to) b in the current tree?
	if a == b {
		return true
	}
	in := fs.inodes[a]
	for _, c := range in.ents {
		if ci := fs.inodes[c]; ci.Dir && fs.isAncestor(c, b) {
			return true
		}
	}
	return false
}

type DirEnt struct {
	Name string // entry name within the directory
	Ino  uint64 // inode number of the entry; never 0
	Dir  bool   // true if the entry is a directory
}

func (fs *FS) List(dir *Inode) []DirEnt {
	names := make([]string, 0, len(dir.ents))
	for n := range dir.ents {
		names = append(names, n)
	}
	sort.Strings(names)
	out := make([]DirEnt, len(names))
	for i, n := range names {
		ino := dir.ents[n]
		out[i] = DirEnt{Name: n, Ino: ino, Dir: fs.inodes[ino].Dir}
	}
	return out
}

func sortedInos(m map[uint64]*Inode) []uint64 {
	k := make([]uint64, 0, len(m))
	for i := range m {
		k = append(k, i)
	}
	sort.Slice(k, func(i, j int) bool { return k[i] < k[j] })
	return k
}
