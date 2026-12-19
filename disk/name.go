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

// maxFollows is the symlink follows one path resolution may make before it
// fails with ELOOP: Linux's MAXSYMLINKS (40), counted across the whole
// resolution, every followed component included.
const maxFollows = 40

// walk resolves all but the last component; returns the parent dir and the
// last name ("" if path names dir itself). A symlinked component is
// followed: an absolute target resolves from the root, a relative one from
// the directory holding the link (Linux namei.c). left is the follows the
// whole resolution has left (maxFollows at its start); every follow spends
// one, a component's and the last component's alike, and the follow past
// the last one is ELOOP. Unchanged for a tree with no symlink.
func (fs *FS) walk(dir *Inode, path string, left *int) (*Inode, string, Errno) {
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
		in := fs.inodes[ino]
		if in.Symlink {
			// The follow spends budget like any other: Linux's
			// total_link_count counts every followed link, intermediate
			// components included, so 41 self -> . components are ELOOP.
			*left--
			if *left < 0 {
				return nil, "", ELOOP
			}
			start := cur // relative: from the directory holding the link
			if strings.HasPrefix(in.target, "/") {
				start = fs.Root()
			}
			t, e := fs.resolve(start, in.target, left)
			if e != OK {
				return nil, "", e
			}
			cur = t
			continue // a target that is not a directory fails at the next check
		}
		if !in.Dir {
			return nil, "", ENOTDIR
		}
		cur = in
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

// resolve resolves path from dir fully: every symlink in it is followed,
// the last component's included. A dangling last component is ENOENT
// (Lookup, stat). It draws nothing.
func (fs *FS) resolve(dir *Inode, path string, left *int) (*Inode, Errno) {
	p, name, e := fs.walk(dir, path, left)
	if e != OK {
		return nil, e
	}
	if name == "" {
		return p, OK
	}
	in, _, _, e := fs.resolveLast(p, name, left)
	if e != OK {
		return nil, e
	}
	if in == nil {
		return nil, ENOENT
	}
	return in, OK
}

// resolveLast resolves the entry name of directory p, following a symlink
// there, and its target's own symlinks, while left lasts: each follow
// counts against the resolution's budget (maxFollows, then ELOOP), a
// component's as much as the last one's. It returns the entry's inode; a
// name missing in an existing directory comes back as a nil inode with that
// directory and name (the dangling end of a link's target), so Open's
// create can make the file there (Linux's do_open creates through a
// dangling link) and every other caller takes it for ENOENT (resolve). A
// target whose parent is missing is the walk's ENOENT. It draws nothing.
func (fs *FS) resolveLast(p *Inode, name string, left *int) (in, cp *Inode, cname string, e Errno) {
	for {
		ino, ok := p.ents[name]
		if !ok {
			return nil, p, name, OK
		}
		in = fs.inodes[ino]
		if !in.Symlink {
			return in, nil, "", OK
		}
		*left--
		if *left < 0 {
			return nil, nil, "", ELOOP
		}
		start := p // relative: from the directory holding the link
		if strings.HasPrefix(in.target, "/") {
			start = fs.Root()
		}
		tp, tname, e2 := fs.walk(start, in.target, left)
		if e2 != OK {
			return nil, nil, "", e2
		}
		if tname == "" {
			return tp, nil, "", OK
		}
		p, name = tp, tname
	}
}

// Lookup resolves path from dir, following symlinks: a symlinked directory
// component is walked through (walk), a symlinked last component returns
// the inode it points to (open, stat). A dangling link is ENOENT, a
// resolution past maxFollows follows is ELOOP.
func (fs *FS) Lookup(dir *Inode, path string) (*Inode, Errno) {
	left := maxFollows
	return fs.resolve(dir, path, &left)
}

// LookupNoFollow is Lookup without following a symlink at the last
// component: it returns the link itself, as lstat and readlink see it. The
// components before the last are still followed.
func (fs *FS) LookupNoFollow(dir *Inode, path string) (*Inode, Errno) {
	left := maxFollows
	p, name, e := fs.walk(dir, path, &left)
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
	// NoFollow: a symbolic link that names the file itself is ELOOP
	// (open's O_NOFOLLOW); false follows it to its target, the read, the
	// write and the truncate included, as open(2) does, and a create
	// (O_CREAT) through a dangling link makes the link's target's file, as
	// open(2) does. The components before the last are followed either way
	// (walk).
	NoFollow bool
}

func (fs *FS) Open(dir *Inode, path string, fl OpenFlags) (*Inode, Errno) {
	fs.tick() // periodic commits due before this op (Mode.FS)
	if e := fs.shutErr(); e != OK {
		return nil, e
	}
	left := maxFollows
	p, name, e := fs.walk(dir, path, &left)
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
		if in.Symlink {
			// open follows a link that names the file itself, as Lookup
			// does (Linux do_last), unless O_NOFOLLOW asked not to
			// (do_nofollow_link: ELOOP), Create or not: O_CREAT|O_NOFOLLOW
			// on an existing link is ELOOP too, so the symlink-attack-safe
			// create pattern cannot write through it. The follow spends
			// budget like any other (walk, resolveLast). With Create, a
			// dangling target makes the target's file (do_open's create
			// path, as os.Symlink then os.WriteFile on Linux does); the
			// O_EXCL check above ran on the link, as Linux's does, so
			// O_CREAT|O_EXCL on the dangling link is EEXIST. A target
			// whose parent is missing is the walk's ENOENT; without
			// Create, and with O_DIRECTORY (a create makes no directory),
			// the dangling end is ENOENT.
			if fl.NoFollow {
				return nil, ELOOP
			}
			t, cp, cname, e := fs.resolveLast(p, name, &left)
			if e != OK {
				return nil, e
			}
			if t == nil {
				if !fl.Create || fl.Directory {
					return nil, ENOENT
				}
				return fs.createEntry(cp, cname)
			}
			in = t
		}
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
	return fs.createEntry(p, name)
}

// createEntry adds name to directory p as a regular file, Open's create
// path: the dirent add's space and fault gates, then the new inode and its
// journal op (link). A create through a dangling link lands here with its
// target's parent and name.
func (fs *FS) createEntry(p *Inode, name string) (*Inode, Errno) {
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
	left := maxFollows
	p, name, e := fs.walk(dir, path, &left)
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

// Symlink creates path as a symbolic link to target, as symlink(2) does.
// It is Mkdir with a non-directory inode: the same fault gates, so an
// injected EIO or a full disk can fail it, and the same journal op, so a
// directory fsync or a crash's journal prefix keeps it. target is stored as
// given and is never checked for existence (a dangling link is one), but an
// empty target is ENOENT, as symlink(2) refuses. An existing name is
// EEXIST. The link is never followed on the way in: walk resolves all but
// the last component, so creating "l" where l itself is a link fails with
// EEXIST, not through l.
func (fs *FS) Symlink(dir *Inode, path, target string) Errno {
	fs.tick() // periodic commits due before this op (Mode.FS)
	if e := fs.shutErr(); e != OK {
		return e
	}
	if target == "" {
		return ENOENT
	}
	left := maxFollows
	p, name, e := fs.walk(dir, path, &left)
	if e != OK {
		return e
	}
	if name == "" {
		return EEXIST
	}
	if _, ok := p.ents[name]; ok {
		return EEXIST
	}
	// A symlink always takes the space gate (a new inode and its first
	// block), as a mkdir does.
	grow := fs.dirNeedsBlock(p, name)
	if e := fs.spaceErr(true); e != OK {
		return e
	}
	if e := fs.fault(true, true); e != OK {
		return e
	}
	in := fs.newInode(false)
	in.Symlink, in.target = true, target
	fs.link(p, name, in.Ino, grow)
	return OK
}

// Readlink returns the target of the symbolic link path names, as
// readlink(2) does: the link itself is looked up (LookupNoFollow), so a
// link to a link gives the first link's target. A path that is not a
// symlink is EINVAL.
func (fs *FS) Readlink(dir *Inode, path string) (string, Errno) {
	in, e := fs.LookupNoFollow(dir, path)
	if e != OK {
		return "", e
	}
	if !in.Symlink {
		return "", EINVAL
	}
	return in.target, OK
}

// LinkLen is the size a stat of the symbolic link in reports: its target's
// length in bytes, as Linux's st_size is of a link. 0 when in is not a
// link. No draws.
func (in *Inode) LinkLen() int {
	if in.Symlink {
		return len(in.target)
	}
	return 0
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
	left := maxFollows
	p, name, e := fs.walk(dir, path, &left)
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
	oleft, nleft := maxFollows, maxFollows
	op, oname, e := fs.walk(odir, opath, &oleft)
	if e != OK {
		return e
	}
	np, nname, e := fs.walk(ndir, npath, &nleft)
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
	Name    string // entry name within the directory
	Ino     uint64 // inode number of the entry; never 0
	Dir     bool   // true if the entry is a directory
	Symlink bool   // true if the entry is a symbolic link (both flags false: a regular file)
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
		out[i] = DirEnt{Name: n, Ino: ino, Dir: fs.inodes[ino].Dir, Symlink: fs.inodes[ino].Symlink}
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
