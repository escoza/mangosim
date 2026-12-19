package host

// WASI preview 1 file functions backed by the per-node simulated disk
// (disk). fd 3 is the only preopen, named "/", so every guest path
// resolves against the node's disk root. Sockets start at fd 4.

import (
	"context"
	"encoding/binary"
	"fmt"
	"math"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/sys"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/trace"
)

const (
	preopenFD = 3

	errnoEXIST  = 20
	errnoISDIR  = 31
	errnoNOENT  = 44
	errnoSPIPE  = 70
	errnoNOTDIR = 54
	errnoXDEV   = 75 // WASI EXDEV

	filetypeDIR     = 3
	filetypeREG     = 4
	filetypeSYMLINK = 7

	// lookupSymlinkFollow is WASI's LOOKUP_SYMLINK_FOLLOW: a path call's
	// dirflags bit that says a symlink naming the file itself is followed.
	// Stat and an open without O_NOFOLLOW set it, Lstat and an open with
	// O_NOFOLLOW pass 0 (go/syscall/fs_wasip1.go).
	lookupSymlinkFollow = 1 << 0

	// the fstflags of a set-times call (WASI): store the value passed, or
	// store the node's clock; both of a pair at once, or a bit outside the
	// four, is EINVAL (setTimesFlags).
	setAtimFlag    = 1 << 0
	setAtimNowFlag = 1 << 1
	setMtimFlag    = 1 << 2
	setMtimNowFlag = 1 << 3

	rightFdRead  = 1 << 1
	rightFdWrite = 1 << 6
	fdflagAPPEND = 1
	fdflagDSYNC  = 2
	fdflagSYNC   = 16
)

type fileFD struct {
	in     *disk.Inode // the open file's inode on the node's disk
	pos    int64       // file offset in bytes for the next read or write; shared by fds naming the same description (shared)
	append bool        // O_APPEND (WASI fdflags APPEND): a write lands at the current end of file (fileWrite)
	// noRead and noWrite are the access mode of the open (O_WRONLY has no
	// read, O_RDONLY no write), taken from the rights_base path_open was
	// given (WASI fd_read and fd_write; Go's wasip1 syscall.Open drops the
	// write rights for O_RDONLY and the read rights for O_WRONLY). Linux
	// refuses a read through a write-only fd and a write through a
	// read-only one with EBADF (checkAccess). Both false, the zero value,
	// is O_RDWR and also the preopen directory and every internal fd.
	noRead, noWrite bool
	// sync is O_SYNC/O_DSYNC (WASI fdflags SYNC/DSYNC): every write is
	// followed by an fsync of the file, as the kernel does, so a write that
	// returned is durable. Go's os.OpenFile on wasip1 passes O_SYNC through.
	sync bool
	// errCursor is this open file's errseq cursor (Linux f_wb_err): the
	// inode's error sequence (disk.FS.ErrSeq) up to which failed fsyncs have
	// been reported through it. Only a Linux disk.Mode.FsyncErr reads it.
	errCursor uint64
	// shared counts the fd table entries that name this open file
	// description besides the first: a child's stdio slot inherits its
	// parent's description (spawnProc), as on Linux, so the two share the
	// offset and the flocks. closeFile releases the flocks only at the last
	// close. Zero, the common case, is one owner.
	shared int
}

func (s *Sim) installFS(def func(string, []api.ValueType, fn)) {
	i32, i64 := api.ValueTypeI32, api.ValueTypeI64
	def("fd_prestat_get", []api.ValueType{i32, i32}, s.fdPrestatGet)
	def("fd_prestat_dir_name", []api.ValueType{i32, i32, i32}, s.fdPrestatDirName)
	def("path_open", []api.ValueType{i32, i32, i32, i32, i32, i64, i64, i32, i32}, s.pathOpen)
	def("path_create_directory", []api.ValueType{i32, i32, i32}, s.pathCreateDirectory)
	def("path_remove_directory", []api.ValueType{i32, i32, i32}, s.pathRemoveDirectory)
	def("path_unlink_file", []api.ValueType{i32, i32, i32}, s.pathUnlinkFile)
	def("path_rename", []api.ValueType{i32, i32, i32, i32, i32, i32}, s.pathRename)
	def("path_filestat_get", []api.ValueType{i32, i32, i32, i32, i32}, s.pathFilestatGet)
	def("path_filestat_set_times", []api.ValueType{i32, i32, i32, i32, i64, i64, i32}, s.pathFilestatSetTimes)
	def("path_readlink", []api.ValueType{i32, i32, i32, i32, i32, i32}, s.pathReadlink)
	def("path_symlink", []api.ValueType{i32, i32, i32, i32, i32}, s.pathSymlink)
	def("path_link", []api.ValueType{i32, i32, i32, i32, i32, i32, i32}, s.pathLink)
	def("fd_readdir", []api.ValueType{i32, i32, i32, i64, i32}, s.fdReaddir)
	def("fd_seek", []api.ValueType{i32, i64, i32, i32}, s.fdSeek)
	def("fd_tell", []api.ValueType{i32, i32}, s.fdTell)
	def("fd_pread", []api.ValueType{i32, i32, i32, i64, i32}, s.fdPread)
	def("fd_pwrite", []api.ValueType{i32, i32, i32, i64, i32}, s.fdPwrite)
	def("fd_sync", []api.ValueType{i32}, s.fdSync)
	def("fd_datasync", []api.ValueType{i32}, s.fdSync)
	def("fd_filestat_set_size", []api.ValueType{i32, i64}, s.fdFilestatSetSize)
	def("fd_filestat_set_times", []api.ValueType{i32, i64, i64, i32}, s.fdFilestatSetTimes)
	def("fd_fdstat_set_rights", []api.ValueType{i32, i64, i64}, func(ctx context.Context, m api.Module, st []uint64) { st[0] = 0 })
	def("fd_allocate", []api.ValueType{i32, i64, i64}, s.fdAllocate)
	def("fd_advise", []api.ValueType{i32, i64, i64, i32}, func(ctx context.Context, m api.Module, st []uint64) { st[0] = 0 })
}

// nosys is a call the host does not implement: a WASI call (prefix "fs: ")
// or a mangosim.* import behind a name the stdoverlay syscall set adds (prefix
// "syscall: ") or a SysProcAttr field the exec set refuses (prefix
// "exec: ", proc.go). It traces "unsupported <prefix><name> ..." for a human
// reader (no tool parses it) and returns ENOSYS, or, with
// Config.StrictUnsupported, ends the guest and records the call
// (prefix+name) in Result.Unsupported. The name is fixed by the host, one
// import per name, so nothing a guest does can forge or hide the
// classification.
func (s *Sim) nosys(prefix, name string) fn {
	return func(ctx context.Context, m api.Module, st []uint64) {
		n := s.node(m)
		who := "?"
		if n != nil {
			who = n.name
		}
		if !s.cfg.StrictUnsupported {
			s.tracef(who, trace.FmtUnsupportedENOSYS, prefix, name)
			st[0] = errnoNOSYS
			return
		}
		s.tracef(who, trace.FmtUnsupportedEndsGuest, prefix, name)
		if s.unsup == nil {
			s.unsup = &Unsupported{Node: who, Call: prefix + name}
		}
		panic(sys.NewExitError(UnsupportedExit))
	}
}

func (n *node) file(fd int32) *fileFD {
	if e := n.fds[fd]; e != nil {
		return e.f
	}
	return nil
}

func (n *node) dirAt(fd int32) (*disk.Inode, uint32) {
	f := n.file(fd)
	if f == nil {
		return nil, errnoBADF
	}
	if !f.in.Dir {
		return nil, errnoNOTDIR
	}
	return f.in, 0
}

func readStr(m api.Module, p, l uint64) string {
	b, _ := m.Memory().Read(uint32(p), uint32(l))
	return string(b)
}

func (s *Sim) fdPrestatGet(ctx context.Context, m api.Module, st []uint64) {
	if int32(st[0]) != preopenFD {
		st[0] = errnoBADF
		return
	}
	b := make([]byte, 8)
	b[0] = 0 // dir
	binary.LittleEndian.PutUint32(b[4:], 1)
	m.Memory().Write(uint32(st[1]), b)
	st[0] = 0
}

func (s *Sim) fdPrestatDirName(ctx context.Context, m api.Module, st []uint64) {
	if int32(st[0]) != preopenFD {
		st[0] = errnoBADF
		return
	}
	if uint32(st[2]) < 1 { // i32 param: mask the undefined upper bits (wazero)
		st[0] = errnoINVAL
		return
	}
	m.Memory().Write(uint32(st[1]), []byte("/"))
	st[0] = 0
}

func (s *Sim) pathOpen(ctx context.Context, m api.Module, st []uint64) {
	n := s.node(m)
	dir, e := n.dirAt(int32(st[0]))
	if e != 0 {
		st[0] = uint64(e)
		return
	}
	path := readStr(m, st[2], st[3])
	of := uint32(st[4])
	rights := st[5]
	fdflags := uint32(st[7])
	// The lookup flags (st[1]): an open without O_NOFOLLOW passes
	// LOOKUP_SYMLINK_FOLLOW and follows a link that names the file itself,
	// one with it passes 0 and a link there is ELOOP (go/syscall/
	// fs_wasip1.go Open; the disk's NoFollow).
	fl := disk.OpenFlags{Create: of&1 != 0, Directory: of&2 != 0, Excl: of&4 != 0, Trunc: of&8 != 0, Write: rights&rightFdWrite != 0,
		NoFollow: st[1]&lookupSymlinkFollow == 0}
	if path == "dev/null" && dir == n.fs.Root() && !fl.Directory {
		if _, err := n.fs.Lookup(dir, path); err != disk.OK { // the disk has none: the null device (proc.go)
			m.Memory().WriteUint32Le(uint32(st[8]), uint32(n.devNull()))
			st[0] = 0
			return
		}
	}
	// The two fd directories and their per-fd entries (/dev/fd,
	// /proc/self/fd, /dev/fd/N, /proc/self/fd/N), served only where the disk
	// has no such name, as dev/null is: the node's descriptor table is
	// process state, listed and reopened like Linux's /proc/self/fd
	// (devfdReopen, devfdNames). No draw and no latency in any of them:
	// procfs is memory, not the disk, so a guest that opens these paths
	// keeps its callers' draw counts (R11).
	if dir == n.fs.Root() {
		if path == "dev/fd" || path == "proc/self/fd" {
			if _, le := n.fs.Lookup(dir, path); le != disk.OK {
				if rights&rightFdWrite != 0 {
					st[0] = errnoISDIR // open(2) of a directory for writing
					return
				}
				m.Memory().WriteUint32Le(uint32(st[8]), uint32(n.alloc(&fdEntry{d: true})))
				st[0] = 0
				return
			}
		}
		if fdN, ok := devfdEntryPath(path); ok {
			if _, le := n.fs.Lookup(dir, path); le != disk.OK {
				nf, eo := n.devfdReopen(fdN, rights, fdflags)
				if eo != 0 {
					st[0] = eo
					return
				}
				n.flags[nf] = uint16(fdflags)
				m.Memory().WriteUint32Le(uint32(st[8]), uint32(nf))
				st[0] = 0
				return
			}
		}
	}
	if ex, err := n.fs.Lookup(dir, path); err == disk.OK && ex.Dir && (fl.Create || fl.Trunc || rights&rightFdWrite != 0) && !fl.Directory {
		if !(fl.Create && fl.Excl) {
			st[0] = errnoISDIR
			return
		}
	}
	created := false // the open makes the name: a crash-scope candidate (crashCalls)
	if c := s.crash; c != nil && c.open && fl.Create {
		_, le := n.fs.Lookup(dir, path)
		created = le != disk.OK
	}
	s.callWait(n, n.fs.CallDelay(n.fs.Mode().OpLat, s.slowIOFactor(n.id))) // one draw per open (R11), then the op
	in, de := n.fs.Open(dir, path, fl)
	if de != disk.OK {
		st[0] = n.derr("open "+guestStr(path), de)
		return
	}
	if created || fl.Trunc {
		s.crashCandidate(n)
	}
	if fl.Trunc && len(n.maps) > 0 {
		n.push(in, 0, 1<<62)
	}
	ff := newFileFD(n, in, fdflags)
	if !in.Dir {
		ff.noRead, ff.noWrite = rights&rightFdRead == 0, rights&rightFdWrite == 0
	}
	fd := n.alloc(&fdEntry{f: ff})
	n.flags[fd] = uint16(fdflags)
	m.Memory().WriteUint32Le(uint32(st[8]), uint32(fd))
	st[0] = 0
}

// newFileFD is a new open file of in with WASI fdflags. Its errseq cursor
// starts at the last error reported to any file, so an error no file has
// reported yet reaches it (Linux 4.17+, research claim C21).
func newFileFD(n *node, in *disk.Inode, fdflags uint32) *fileFD {
	_, seen := n.fs.ErrSeq(in)
	return &fileFD{in: in, append: fdflags&fdflagAPPEND != 0, sync: fdflags&(fdflagSYNC|fdflagDSYNC) != 0, errCursor: seen}
}

// devfdEntryPath is the fd number when p names one descriptor of the
// synthetic fd directories, "dev/fd/N" or "proc/self/fd/N" (Linux's
// /dev/fd is a symlink to /proc/self/fd, a directory whose names are the
// open descriptors, proc(5)), and ok=false for every other path. Not
// matched: the directories themselves, "dev/fd" and "proc/self/fd",
// which pathOpen and pathFilestatGet name literally.
func devfdEntryPath(p string) (int32, bool) {
	rest, ok := strings.CutPrefix(p, "dev/fd/")
	if !ok {
		rest, ok = strings.CutPrefix(p, "proc/self/fd/")
		if !ok {
			return 0, false
		}
	}
	v, err := strconv.Atoi(rest)
	if err != nil || v < 0 || v > math.MaxInt32 {
		return 0, false
	}
	return int32(v), true
}

// devfdReopen is path_open of "dev/fd/N" (proc/self/fd/N): the open of
// Linux's magic link, which answers for fd N. A file — the preopen's
// directory included — reopens: a new open file description on the same
// inode whose offset starts at 0. It does not dup: the two descriptors
// share no offset, as on Linux, where opening /proc/self/fd/N reopens the
// file rather than copying the description (proc(5)). A pipe takes the
// access mode of the NEW open, not the old fd's direction: O_RDONLY of the
// write end is a read end of the same pipe (it reads what was written, its
// write is EBADF), O_WRONLY of a read end writes it (kernel 6.18 probe,
// 2026-12-18); a read-write ask is ENOTSUP, the model keeps one direction
// per end where Linux answers both. The null device reopens either way: it
// reads EOF and discards writes in any access mode, so an O_WRONLY reopen
// of an O_RDONLY fd writes. The main process's 0, 1 and 2 — named by the
// listing, held by no table entry — reopen as the stdio they are: 0 reads
// EOF, 1 and 2 write the node's traced output, and so does any reopen of an
// fd that writes it (a child's stdio slot that is such a reopen, a reopen of
// a reopen), however deep. A directory fd reopens
// read-only; a write ask is EISDIR, as open(2) of a directory for writing
// is. A socket is ENOTSUP: the model keeps one description per endpoint,
// and two fds naming one endpoint would close it twice. A number that is
// not open is ENOENT: the name is not in the directory. The create and
// trunc oflags are not read: the name is not on the disk to create, and a
// caller that truncs through the magic link is nobody's test.
func (n *node) devfdReopen(fd int32, rights uint64, fdflags uint32) (int32, uint64) {
	e := n.fds[fd]
	if e == nil {
		if fd >= 0 && fd <= 2 {
			// the main process's own stdio (a child's table holds its
			// stdio entries, so this answers only where the guest's 0-2
			// are the inherited EOF-stdin and traced output)
			if fd == 0 {
				return n.alloc(&fdEntry{p: &pipeEnd{}}), 0
			}
			return n.alloc(&fdEntry{p: &pipeEnd{traced: true}}), 0
		}
		return 0, errnoNOENT
	}
	switch {
	case e.f != nil:
		ff := newFileFD(n, e.f.in, fdflags)
		if !e.f.in.Dir {
			ff.noRead, ff.noWrite = rights&rightFdRead == 0, rights&rightFdWrite == 0
		}
		return n.alloc(&fdEntry{f: ff}), 0
	case e.p != nil && e.p.traced:
		// the traced output again, whichever way the fd came to write it
		// (a reopen of the main process's 1 or 2, a child's stdio slot
		// that is one, a reopen of either): on Linux a reopen of an fd
		// writes where that fd writes, so a null device here would drop
		// the line Linux prints while the write still answers its length
		return n.alloc(&fdEntry{p: &pipeEnd{traced: true}}), 0
	case e.p != nil:
		if e.p.p != nil {
			switch {
			case rights&rightFdRead != 0 && rights&rightFdWrite != 0:
				return 0, errnoNOTSUP
			case rights&rightFdWrite != 0:
				e.p.p.writers++
				return n.alloc(&fdEntry{p: &pipeEnd{p: e.p.p, write: true}}), 0
			default:
				e.p.p.readers++
				return n.alloc(&fdEntry{p: &pipeEnd{p: e.p.p}}), 0
			}
		}
		return n.alloc(&fdEntry{p: &pipeEnd{}}), 0 // the null device
	case e.d:
		if rights&rightFdWrite != 0 {
			return 0, errnoISDIR // open(2) of a directory for writing
		}
		return n.alloc(&fdEntry{d: true}), 0
	default:
		return 0, errnoNOTSUP // a socket: one description per endpoint
	}
}

// devfdNames is the listing of the synthetic fd directory: one name per
// open descriptor of the process, "0", "1" and "2" first, then the table's
// numbers in fd order (the guest's stdio holds table entries only in a
// child process, so the two sources are one set), the listing's own fd
// included. Computed at each fd_readdir, not captured at the open: a
// descriptor closed since the directory was opened is gone from it, and
// every entry reads as a link, as /proc/self/fd's dirents do natively
// (d_type DT_LNK). The dirent inode is the fd number plus one, as DirEnt's
// never-0 rule asks; Go's os package never reads it (DirEntry.Info stats
// the name, which answers for fd N).
func (n *node) devfdNames() []disk.DirEnt {
	names := make([]int, 0, len(n.fds)+preopenFD)
	for fd := range n.fds {
		if fd >= 0 && fd <= 2 {
			continue // "0", "1" and "2" are added below
		}
		names = append(names, int(fd))
	}
	for fd := 0; fd < preopenFD; fd++ {
		names = append(names, fd)
	}
	sort.Ints(names)
	ents := make([]disk.DirEnt, 0, len(names))
	for _, fd := range names {
		ents = append(ents, disk.DirEnt{Name: strconv.Itoa(fd), Ino: uint64(fd) + 1, Symlink: true})
	}
	return ents
}

func (s *Sim) pathCreateDirectory(ctx context.Context, m api.Module, st []uint64) {
	n := s.node(m)
	dir, e := n.dirAt(int32(st[0]))
	if e != 0 {
		st[0] = uint64(e)
		return
	}
	p := readStr(m, st[1], st[2])
	s.callWait(n, n.fs.CallDelay(n.fs.Mode().OpLat, s.slowIOFactor(n.id))) // one draw per mkdir (R11)
	st[0] = n.derr("mkdir "+guestStr(p), n.fs.Mkdir(dir, p))
	s.crashCandidateIf(n, st[0])
}

func (s *Sim) pathRemoveDirectory(ctx context.Context, m api.Module, st []uint64) {
	n := s.node(m)
	dir, e := n.dirAt(int32(st[0]))
	if e != 0 {
		st[0] = uint64(e)
		return
	}
	p := readStr(m, st[1], st[2])
	st[0] = n.derr("rmdir "+guestStr(p), n.fs.Rmdir(dir, p))
	s.crashCandidateIf(n, st[0])
}

func (s *Sim) pathUnlinkFile(ctx context.Context, m api.Module, st []uint64) {
	n := s.node(m)
	dir, e := n.dirAt(int32(st[0]))
	if e != 0 {
		st[0] = uint64(e)
		return
	}
	p := readStr(m, st[1], st[2])
	s.callWait(n, n.fs.CallDelay(n.fs.Mode().OpLat, s.slowIOFactor(n.id))) // one draw per unlink (R11)
	st[0] = n.derr("unlink "+guestStr(p), n.fs.Unlink(dir, p))
	s.crashCandidateIf(n, st[0])
}

func (s *Sim) pathRename(ctx context.Context, m api.Module, st []uint64) {
	n := s.node(m)
	od, e := n.dirAt(int32(st[0]))
	if e != 0 {
		st[0] = uint64(e)
		return
	}
	nd, e := n.dirAt(int32(st[3]))
	if e != 0 {
		st[0] = uint64(e)
		return
	}
	op, np := readStr(m, st[1], st[2]), readStr(m, st[4], st[5])
	s.callWait(n, n.fs.CallDelay(n.fs.Mode().OpLat, s.slowIOFactor(n.id))) // one draw per rename (R11)
	st[0] = n.derr("rename "+guestStr(op)+" "+guestStr(np), n.fs.Rename(od, op, nd, np))
	s.crashCandidateIf(n, st[0])
}

// pathLink is path_link(old_fd, old_flags, old_path, new_fd, new_path):
// the disk model has no hard links, so every link fails as link(2) does
// across mounts, with EXDEV, one of link(2)'s documented errors. Linux
// makes the same checks in the same order (fs/namei.c do_linkat): the old
// path, then the new path (its parent, then whether it exists), then
// EXDEV when the two are on different mounts, before vfs_link would refuse
// a directory with EPERM, so a directory gets EXDEV too. EXDEV is the
// error Pebble's vfs.LinkOrCopy names for this case: it is not an exist,
// not-exist or permission error, so the caller copies instead. (EPERM
// would be a permission error and stop the fallback; ENOSYS would be
// errors.ErrUnsupported.) Nothing is created.
func (s *Sim) pathLink(ctx context.Context, m api.Module, st []uint64) {
	n := s.node(m)
	od, e := n.dirAt(int32(st[0]))
	if e != 0 {
		st[0] = uint64(e)
		return
	}
	nd, e := n.dirAt(int32(st[4]))
	if e != 0 {
		st[0] = uint64(e)
		return
	}
	op, np := readStr(m, st[2], st[3]), readStr(m, st[5], st[6])
	if _, de := n.fs.Lookup(od, op); de != disk.OK {
		st[0] = uint64(de)
		return
	}
	if pd, de := n.fs.Lookup(nd, path.Dir(np)); de != disk.OK {
		st[0] = uint64(de)
		return
	} else if !pd.Dir {
		st[0] = errnoNOTDIR
		return
	}
	if base := path.Base(path.Clean("/" + np)); base == "/" {
		st[0] = errnoEXIST // the new path names a directory that exists
		return
	}
	if _, de := n.fs.Lookup(nd, np); de == disk.OK {
		st[0] = errnoEXIST
		return
	}
	s.tracef(n.name, trace.FmtLinkEXDEV, guestStr(op), guestStr(np))
	st[0] = errnoXDEV
}

// pathSymlink is symlink(target, link): WASI's path_symlink takes the
// target first, then the link and its dirfd, the order Go's wasip1 syscall
// passes. It is disk.Symlink: the target is stored as given and never
// checked (a dangling link is one; an empty one is ENOENT), an existing
// name is EEXIST, and the mkdir's fault gates run, so an injected EIO or a
// full disk can fail it and a directory fsync or a crash's journal prefix
// keeps the link. One draw per call (R11), like the other metadata calls.
func (s *Sim) pathSymlink(ctx context.Context, m api.Module, st []uint64) {
	n := s.node(m)
	dir, e := n.dirAt(int32(st[2]))
	if e != 0 {
		st[0] = uint64(e)
		return
	}
	target, link := readStr(m, st[0], st[1]), readStr(m, st[3], st[4])
	s.callWait(n, n.fs.CallDelay(n.fs.Mode().OpLat, s.slowIOFactor(n.id))) // one draw per symlink (R11)
	st[0] = n.derr("symlink "+guestStr(link)+" -> "+guestStr(target), n.fs.Symlink(dir, link, target))
	s.crashCandidateIf(n, st[0])
}

// pathReadlink is readlink(2): the link itself is looked up
// (disk.Readlink), so a link to a link gives the first link's target, a
// path that is not a symlink is EINVAL and a missing one ENOENT; a
// shut-down filesystem fails the walk itself with EIO, checked before it
// (StatErr, as pathFilestatGet does). The answer is truncated to the buffer
// and the written length returned, as readlink(2) does, so Go's
// os.Readlink, which retries while the answer fills the buffer, grows it
// until the whole target fits. No draw: the readlink of main returned
// EINVAL without one, so a guest whose only readlink calls fail keeps its
// draw count (set-times' "as before", below).
func (s *Sim) pathReadlink(ctx context.Context, m api.Module, st []uint64) {
	n := s.node(m)
	dir, e := n.dirAt(int32(st[0]))
	if e != 0 {
		st[0] = uint64(e)
		return
	}
	p := readStr(m, st[1], st[2])
	if de := n.fs.StatErr(); de != disk.OK {
		st[0] = n.derr("readlink "+guestStr(p), de)
		return
	}
	t, de := n.fs.Readlink(dir, p)
	if de != disk.OK {
		st[0] = uint64(de)
		return
	}
	// The buffer length arrives as an i32: its upper bits are undefined
	// (wazero), so it is masked before the compare, as every other i32
	// param is (uint32(st[i])).
	bl := uint32(st[4])
	b := []byte(t)
	if uint32(len(b)) > bl {
		b = b[:bl]
	}
	m.Memory().Write(uint32(st[3]), b)
	m.Memory().WriteUint32Le(uint32(st[5]), uint32(len(b)))
	st[0] = 0
}

// nodeNow is the node's realtime clock in ns: what a stat reports for a
// time it does not hold, and what an ATIM_NOW or MTIM_NOW stores. The
// compute skew joins it only with the step on: a ClockCharge-only run keeps
// the stat times of the runs recorded before this knob (runspec.go
// ClockStep).
func (s *Sim) nodeNow(n *node) uint64 {
	t := uint64(s.now + s.realBase())
	if s.cfg.ClockStep > 0 {
		t += uint64(s.clk.compSkew[n.id])
	}
	return t
}

// writeFilestat is the filestat of in: the node's realtime clock for every
// time it does not hold, as every trace before stored times read, and the
// stored pair (disk.SetTimes) where the guest set one. ctime is always the
// clock: the model keeps no ctime. A link reports type 7 and its target's
// length as the size (Linux's st_size of a link), and only Lstat reaches
// it: an open follows the link to its target (pathOpen).
func (s *Sim) writeFilestat(m api.Module, ptr uint32, n *node, in *disk.Inode) {
	b := make([]byte, 64)
	binary.LittleEndian.PutUint64(b[0:], 1)
	binary.LittleEndian.PutUint64(b[8:], in.Ino)
	if in.Dir {
		b[16] = filetypeDIR
	} else if in.Symlink {
		b[16] = filetypeSYMLINK
		binary.LittleEndian.PutUint64(b[32:], uint64(in.LinkLen()))
	} else {
		b[16] = filetypeREG
		binary.LittleEndian.PutUint64(b[32:], uint64(n.fs.Size(in)))
	}
	binary.LittleEndian.PutUint64(b[24:], 1)
	// The node's realtime clock, realOff left out: a file written after a
	// reading stats no earlier than it, unless a realtime clock-step fault
	// moved the reading (nodeNow).
	t := s.nodeNow(n)
	at, mt := t, t
	// The set bits, not the values, say the time is stored: a guest can
	// store exactly 0 (os.Chtimes(f, time.Unix(0,0), time.Unix(0,0)), the
	// epoch pin of reproducible builds) and Linux reads it back as 0.
	sa, sm, saSet, smSet := in.StoredTimes()
	if saSet {
		at = uint64(sa)
	}
	if smSet {
		mt = uint64(sm)
	}
	binary.LittleEndian.PutUint64(b[40:], at)
	binary.LittleEndian.PutUint64(b[48:], mt)
	binary.LittleEndian.PutUint64(b[56:], t)
	m.Memory().Write(ptr, b)
}

// statByFD is the filestat of an fd: what fd_filestat_get answers, and what
// path_filestat_get of /dev/fd/N answers for fd N (the magic link). A file
// (the preopen's directory included) stats as its inode, with the disk's
// errors under op; a pipe reads as WASI's unknown type, the null device as
// a character device, the synthetic fd directory as a directory, a socket
// as type 6 — each with zeroed fields, as fd_filestat_get answered for
// them before the fd directories existed. ok=false: fd is not open
// (EBADF).
func (s *Sim) statByFD(m api.Module, ptr uint32, n *node, fd int32, op string) (uint64, bool) {
	b := make([]byte, 64)
	ft, isPipe := n.pipeFiletype(fd)
	switch {
	case isPipe:
		b[16] = ft
	case fd >= 0 && fd <= 2:
		b[16] = filetypeCHAR
	case n.file(fd) != nil:
		f := n.file(fd)
		if de := n.fs.StatErr(); de != disk.OK {
			return n.derr(fmt.Sprintf("%s ino=%d path=%s", op, f.in.Ino, trace.FormatPath(n.fs.Path(f.in))), de), true
		}
		s.writeFilestat(m, ptr, n, f.in)
		return 0, true
	case n.fds[fd] != nil && n.fds[fd].d:
		b[16] = filetypeDIR
	case n.fds[fd] != nil:
		b[16] = filetypeSOCKET
	default:
		return 0, false
	}
	m.Memory().Write(ptr, b)
	return 0, true
}

func (s *Sim) pathFilestatGet(ctx context.Context, m api.Module, st []uint64) {
	n := s.node(m)
	dir, e := n.dirAt(int32(st[0]))
	if e != 0 {
		st[0] = uint64(e)
		return
	}
	p := readStr(m, st[2], st[3])
	// The two fd directories (dev/fd, proc/self/fd) and their per-fd
	// entries, where the disk has no such name: the directory answers as
	// the root's stat (a directory; the model keeps no procfs inode), and
	// /dev/fd/N answers for fd N, both flag values, as Linux's magic link
	// does (proc(5) — an lstat of it reads the link, which the model does
	// not keep). No draw, and the reopened file's own stat keeps the
	// disk's errors (statByFD).
	if dir == n.fs.Root() {
		if fd, ok := devfdEntryPath(p); ok {
			if _, le := n.fs.Lookup(dir, p); le != disk.OK {
				e, ok2 := s.statByFD(m, uint32(st[4]), n, fd, "stat "+guestStr(p))
				if !ok2 {
					st[0] = errnoBADF
				} else {
					st[0] = e
				}
				return
			}
		} else if p == "dev/fd" || p == "proc/self/fd" {
			if _, le := n.fs.Lookup(dir, p); le != disk.OK {
				s.writeFilestat(m, uint32(st[4]), n, n.fs.Root())
				st[0] = 0
				return
			}
		}
	}
	if de := n.fs.StatErr(); de != disk.OK {
		st[0] = n.derr("stat "+guestStr(p), de)
		return
	}
	s.callWait(n, n.fs.CallDelay(n.fs.Mode().OpLat, s.slowIOFactor(n.id))) // one draw per stat (R11)
	// The lookup flags (st[1]): Stat passes LOOKUP_SYMLINK_FOLLOW and
	// follows a link that names the file, Lstat passes 0 and acts on the
	// link itself (go/syscall/fs_wasip1.go Stat, Lstat).
	var in *disk.Inode
	var de disk.Errno
	if st[1]&lookupSymlinkFollow != 0 {
		in, de = n.fs.Lookup(dir, p)
	} else {
		in, de = n.fs.LookupNoFollow(dir, p)
	}
	if de != disk.OK {
		st[0] = uint64(de)
		return
	}
	s.writeFilestat(m, uint32(st[4]), n, in)
	st[0] = 0
}

func (s *Sim) fdReaddir(ctx context.Context, m api.Module, st []uint64) {
	n := s.node(m)
	var ents []disk.DirEnt
	if e := n.fds[int32(st[0])]; e != nil && e.d {
		// The synthetic fd directory: the listing is the node's fd table
		// (devfdNames), process state rather than the disk — no draw, no
		// latency and no filesystem error, in any filesystem state (SPEC).
		ents = n.devfdNames()
	} else {
		dir, de := n.dirAt(int32(st[0]))
		if de != 0 {
			st[0] = uint64(de)
			return
		}
		if se := n.fs.StatErr(); se != disk.OK {
			st[0] = n.derr(fmt.Sprintf("readdir ino=%d path=%s", dir.Ino, trace.FormatPath(n.fs.Path(dir))), se)
			return
		}
		s.callWait(n, n.fs.CallDelay(n.fs.Mode().OpLat, s.slowIOFactor(n.id))) // one draw per readdir (R11)
		ents = n.fs.List(dir)
	}
	buf, blen, cookie := uint32(st[1]), uint32(st[2]), st[3]
	var out []byte
	for i := int(cookie); i < len(ents) && uint32(len(out)) < blen; i++ {
		h := make([]byte, 24)
		binary.LittleEndian.PutUint64(h[0:], uint64(i+1))
		binary.LittleEndian.PutUint64(h[8:], ents[i].Ino)
		binary.LittleEndian.PutUint32(h[16:], uint32(len(ents[i].Name)))
		h[20] = filetypeREG
		if ents[i].Dir {
			h[20] = filetypeDIR
		} else if ents[i].Symlink {
			h[20] = filetypeSYMLINK // a dirent of a link reads as ModeSymlink (go/os/dirent_wasip1.go)
		}
		out = append(out, h...)
		out = append(out, ents[i].Name...)
	}
	if uint32(len(out)) > blen {
		out = out[:blen] // WASI: a truncated last entry signals "more"
	}
	m.Memory().Write(buf, out)
	m.Memory().WriteUint32Le(uint32(st[4]), uint32(len(out)))
	st[0] = 0
}

// fdSeek is lseek. XFS's xfs_file_llseek returns -EIO first thing when the
// filesystem is shut down (fs/xfs/xfs_file.c checks xfs_is_shutdown before
// any whence handling), so the seek fails as every other op on a shut-down
// filesystem does (StatErr, as the stat calls); a read-only ext4 does not
// affect it, since seek reads no metadata and mutates nothing.
func (s *Sim) fdSeek(ctx context.Context, m api.Module, st []uint64) {
	n := s.node(m)
	f := n.file(int32(st[0]))
	if f == nil {
		if n.fds[int32(st[0])] != nil {
			st[0] = errnoSPIPE
		} else {
			st[0] = errnoBADF
		}
		return
	}
	if de := n.fs.StatErr(); de != disk.OK {
		st[0] = n.derr(fmt.Sprintf("seek ino=%d path=%s", f.in.Ino, trace.FormatPath(n.fs.Path(f.in))), de)
		return
	}
	off := int64(st[1])
	switch uint32(st[2]) {
	case 0:
	case 1:
		off += f.pos
	case 2:
		off += n.fs.Size(f.in)
	default:
		st[0] = errnoINVAL
		return
	}
	if off < 0 {
		st[0] = errnoINVAL
		return
	}
	f.pos = off
	m.Memory().WriteUint64Le(uint32(st[3]), uint64(off))
	st[0] = 0
}

func (s *Sim) fdTell(ctx context.Context, m api.Module, st []uint64) {
	n := s.node(m)
	f := n.file(int32(st[0]))
	if f == nil {
		st[0] = errnoBADF
		return
	}
	m.Memory().WriteUint64Le(uint32(st[1]), uint64(f.pos))
	st[0] = 0
}

// checkAccess is the access-mode check Linux makes before any read or write
// through an fd (vfs_read, vfs_write: FMODE_READ, FMODE_WRITE): EBADF when f
// was opened without the access. A directory is left to its own errors.
func (f *fileFD) checkAccess(write bool) uint32 {
	if f.in.Dir {
		return 0
	}
	if write && f.noWrite || !write && f.noRead {
		return errnoBADF
	}
	return 0
}

func (s *Sim) fileRead(n *node, f *fileFD, bufs [][]byte, off int64, advance bool) (uint32, uint32) {
	if f.in.Dir {
		return 0, errnoISDIR
	}
	if e := f.checkAccess(false); e != 0 {
		return 0, e
	}
	// One draw at one place per call (R11), at the entry of the read path
	// both fd_read and fd_pread reach, then the wait, then the op.
	s.callWait(n, n.fs.CallDelay(n.fs.Mode().ReadLat, s.slowIOFactor(n.id)))
	n.pull(f.in)
	total := 0
	for _, b := range bufs {
		c, e := n.fs.ReadAt(f.in, b, off)
		off += int64(c)
		total += c
		if e != disk.OK {
			return uint32(total), uint32(n.derr(fmt.Sprintf("read ino=%d off=%d path=%s", f.in.Ino, off, trace.FormatPath(n.fs.Path(f.in))), e))
		}
		if c < len(b) {
			break
		}
	}
	if advance {
		f.pos = off
	}
	return uint32(total), 0
}

func (s *Sim) fileWrite(n *node, f *fileFD, bufs [][]byte, off int64, advance bool) (uint32, uint32) {
	if f.in.Dir {
		return 0, errnoISDIR
	}
	if e := f.checkAccess(true); e != 0 {
		return 0, e
	}
	// One draw at one place per call (R11), at the entry of the write path
	// both fd_write and fd_pwrite reach, then the wait, then the op. While
	// the write waits its file's writes are in flight for a torn crash
	// (WriteBegin, inFlight rule 2); WriteEnd clears the mark.
	s.callWait(n, n.fs.WriteBegin(f.in, s.slowIOFactor(n.id)))
	n.fs.WriteEnd(f.in)
	n.pull(f.in)
	// O_APPEND lands a write at the end of the file whatever offset the
	// call was given: pwrite(2) BUGS, on Linux the offset is ignored for an
	// append file. Only the fd's position is advance's to move.
	if f.append {
		off = n.fs.Size(f.in)
	}
	total := 0
	for _, b := range bufs {
		c, e := n.fs.WriteAt(f.in, b, off)
		if c > 0 && len(n.maps) > 0 {
			n.push(f.in, off, off+int64(c))
		}
		off += int64(c)
		total += c
		if e != disk.OK {
			if f.sync && total > 0 {
				// Linux syncs what a short write wrote before returning its
				// error: ext4_buffered_write_iter and xfs_file_buffered_write
				// call generic_write_sync(iocb, ret) whenever ret > 0, so the
				// landed prefix is durable when the call returns the error
				// (the error came from the part that did not land; grounding
				// D10 measured the shape, a pwrite of 16384 at offset 1000 of
				// a 1000-byte file landing 3096 on a full ext4 and XFS). When
				// that sync fails, generic_write_sync returns
				// vfs_fsync_range's error (include/linux/fs.h), those two
				// callers return it in turn, and ksys_write advances the file
				// position only when ret >= 0 — so the write call fails with
				// the sync's errno, reports no bytes and leaves f.pos where
				// it was. The bytes that landed stay in the page cache, not
				// durable.
				if se := s.syncInode(n, f.in, &f.errCursor); se != 0 {
					return 0, uint32(se)
				}
			}
			if advance {
				f.pos = off
			}
			return uint32(total), uint32(n.derr(fmt.Sprintf("write ino=%d off=%d len=%d landed=%d path=%s", f.in.Ino, off-int64(c), len(b), c, trace.FormatPath(n.fs.Path(f.in))), e))
		}
	}
	if advance {
		f.pos = off
	}
	if f.sync && total > 0 {
		if e := s.syncInode(n, f.in, &f.errCursor); e != 0 {
			return uint32(total), uint32(e)
		}
	}
	s.crashCandidate(n)
	return uint32(total), 0
}

func (s *Sim) fdPread(ctx context.Context, m api.Module, st []uint64) {
	n := s.node(m)
	f := n.file(int32(st[0]))
	if f == nil {
		st[0] = errnoBADF
		return
	}
	nr, e := s.fileRead(n, f, iovecs(m, uint32(st[1]), uint32(st[2])), int64(st[3]), false)
	m.Memory().WriteUint32Le(uint32(st[4]), nr)
	st[0] = uint64(e)
}

func (s *Sim) fdPwrite(ctx context.Context, m api.Module, st []uint64) {
	n := s.node(m)
	f := n.file(int32(st[0]))
	if f == nil {
		st[0] = errnoBADF
		return
	}
	nw, e := s.fileWrite(n, f, iovecs(m, uint32(st[1]), uint32(st[2])), int64(st[3]), false)
	m.Memory().WriteUint32Le(uint32(st[4]), nw)
	st[0] = uint64(e)
}

func (s *Sim) fdSync(ctx context.Context, m api.Module, st []uint64) {
	n := s.node(m)
	f := n.file(int32(st[0]))
	if f == nil {
		st[0] = errnoBADF
		return
	}
	st[0] = s.syncInode(n, f.in, &f.errCursor)
	s.crashCandidateIf(n, st[0])
}

// syncInode is one fsync of in (fd_sync, fd_datasync, mangosim.msync, and every
// write to an O_SYNC/O_DSYNC file): the fsync latency, then the disk's sync
// with its injected errors and lost fsyncs. It returns a WASI errno.
//
// Under a Linux disk.Mode.FsyncErr, cur is the open file's errseq cursor
// (fileFD.errCursor; a mapping's copy for msync) and a failed fsync of a
// regular file is reported once per open file: the fsync that fails
// reports it and marks it seen; a later fsync through a file whose cursor
// is behind the inode's error sequence returns the pending EIO (traced
// "disk: fsync ino=N EIO (pending errseq) path=<p>"), however it went on the disk;
// then the cursor catches up, so a retry through the same file returns 0
// (vfs.rst, research claims C18, C21). Nothing here draws randomness.
//
// A plain kill during the latency wait is deferred (Sim.kill): the fsync
// completes, with its traces, and then the process dies (dieKilled) before
// the guest sees the result.
func (s *Sim) syncInode(n *node, in *disk.Inode, cur *uint64) uint64 {
	n.pull(in)
	if d := n.fs.SyncBegin(in, s.slowFactor(n.id)); d > 0 {
		// The fsync completes only after d of virtual time. A power loss in
		// between leaves it unapplied; a kill waits for it.
		n.fsyncWait = true // Sim.kill's "fsync in progress" spelling
		n.diskWait(d)
		n.pull(in) // other goroutines cannot run, but stay exact
	}
	r := s.syncDone(n, in, cur)
	if n.killPending {
		s.dieKilled(n) // does not return
	}
	n.fsyncWait = false // past the kill check: dieKilled names the wait it was in
	return r
}

// syncDone is the disk's side of syncInode once the latency has passed: the
// sync with its injected errors, lost fsyncs and errseq report.
func (s *Sim) syncDone(n *node, in *disk.Inode, cur *uint64) uint64 {
	lost, e := n.fs.Sync(in)
	fe := n.fs.Mode().FsyncErr
	if e != disk.OK {
		if e == disk.EIO && fe != disk.FsyncErrPosix && !in.Dir {
			seq, _ := n.fs.ErrSeq(in)
			n.fs.ErrSeen(in, seq)
			*cur = seq
		}
		return n.derr(fmt.Sprintf("fsync ino=%d path=%s", in.Ino, trace.FormatPath(n.fs.Path(in))), e)
	}
	if lost {
		s.tracef(n.name, disk.TraceFsyncLost, in.Ino, trace.FormatPath(n.fs.Path(in)))
	}
	if fe != disk.FsyncErrPosix && !in.Dir {
		if seq, _ := n.fs.ErrSeq(in); *cur < seq {
			*cur = seq
			n.fs.ErrSeen(in, seq)
			s.tracef(n.name, disk.TraceFsyncPendingEIO, in.Ino, trace.FormatPath(n.fs.Path(in)))
			return uint64(disk.EIO)
		}
	}
	return 0
}

// derr traces an injected disk error, or one a persistent fault state
// (disk/states.go) returned, and returns it as a WASI errno.
func (n *node) derr(op string, e disk.Errno) uint64 {
	n.recordFault(op, e)
	switch e {
	case disk.EIO:
		n.sim.tracef(n.name, disk.TraceEIO, op)
	case disk.ENOSPC:
		n.sim.tracef(n.name, disk.TraceENOSPC, op)
	case disk.EROFS:
		n.sim.tracef(n.name, disk.TraceEROFS, op)
	}
	return uint64(e)
}

// diskWait blocks the whole guest for a disk call's latency d (hostWait):
// an fsync's (syncInode) or another call's (callWait).
func (n *node) diskWait(d time.Duration) { n.hostWait(subDisk, d) }

// callWait blocks the whole guest for one disk call's latency d (CallDelay
// or WriteBegin: a read, a data write or a metadata call) and applies a kill
// deferred past it (dieKilled), as syncInode does for an fsync. All three
// waits defer (the plan's fallback): a
// kill during a read or metadata wait killing at once is ungrounded
// (docs/grounding.md L1). It draws nothing.
func (s *Sim) callWait(n *node, d time.Duration) {
	if d <= 0 {
		return
	}
	n.fsyncWait = false // a disk-op wait, so Sim.kill's "disk op" spelling
	n.diskWait(d)
	if n.killPending {
		s.dieKilled(n) // does not return
	}
}

// hostWait blocks the whole guest (wasm is single-threaded, as in a
// blocking syscall) for d of virtual time, in a sub with the timed host-wait
// tag (subDisk, subSpin). It is not a guest clock wait, so clock steps do not
// shift it, and a branch point waits for it to end (inHostWait,
// deferBranch). It is a real block, so it resets the spin counter; a spin
// wait (subSpin) keeps node.monoReads: it is part of the spin, so the
// clock-read streak exec's spin-stall hint reads keeps growing across spin
// waits.
func (n *node) hostWait(tag uint8, d time.Duration) {
	n.subs = []sub{{tag: tag, deadline: n.sim.now + int64(d)}}
	n.state = stBlocked
	n.yield <- struct{}{}
	if killed := <-n.resume; killed {
		n.flushOut()
		panic(sys.NewExitError(137))
	}
	n.state = stRunning
	n.subs = nil
	n.spin = 0
	if tag != subSpin {
		n.monoReads = 0
		n.growMonoSeen = false
	}
}

// fdAllocate(fd, off, len) is posix_fallocate (disk.FS.Allocate): the range
// is allocated and the file grows to off+len if shorter, with a growing
// truncate's checks, fault draw and trace. The wasip1 os and syscall
// packages never call it; golang.org/x/sys/unix.Fallocate (the compat
// overlay) does.
func (s *Sim) fdAllocate(ctx context.Context, m api.Module, st []uint64) {
	n := s.node(m)
	f := n.file(int32(st[0]))
	if f == nil {
		st[0] = errnoBADF
		return
	}
	if e := f.checkAccess(true); e != 0 { // fallocate(2): EBADF without FMODE_WRITE
		st[0] = uint64(e)
		return
	}
	n.pull(f.in)
	off, ln := int64(st[1]), int64(st[2])
	old := n.fs.Size(f.in)
	if de := n.fs.Allocate(f.in, off, ln); de != disk.OK {
		st[0] = n.derr(fmt.Sprintf("allocate ino=%d off=%d len=%d path=%s", f.in.Ino, off, ln, trace.FormatPath(n.fs.Path(f.in))), de)
	} else {
		st[0] = 0
	}
	s.crashCandidateIf(n, st[0])
	if size := n.fs.Size(f.in); len(n.maps) > 0 && size > old {
		n.push(f.in, old, size)
	}
}

func (s *Sim) fdFilestatSetSize(ctx context.Context, m api.Module, st []uint64) {
	n := s.node(m)
	f := n.file(int32(st[0]))
	if f == nil {
		st[0] = errnoBADF
		return
	}
	if f.checkAccess(true) != 0 { // ftruncate(2): EINVAL, not EBADF, for an fd not open for writing
		st[0] = errnoINVAL
		return
	}
	s.callWait(n, n.fs.CallDelay(n.fs.Mode().OpLat, s.slowIOFactor(n.id))) // one draw per truncate (R11)
	n.pull(f.in)
	old, size := n.fs.Size(f.in), int64(st[1])
	if de := n.fs.Truncate(f.in, size); de != disk.OK {
		st[0] = n.derr(fmt.Sprintf("truncate ino=%d size=%d path=%s", f.in.Ino, size, trace.FormatPath(n.fs.Path(f.in))), de)
	} else {
		st[0] = 0
	}
	s.crashCandidateIf(n, st[0])
	if len(n.maps) > 0 {
		n.push(f.in, min(old, size), max(old, size))
	}
}

// pathFilestatSetTimes is utimensat(dirfd, path, times, 0) and
// fdFilestatSetTimes is futimens(fd, times): what the fstflags name is
// stored on the inode (disk.SetTimes), and a later Stat reads it back until
// a write or truncate clears it. A _NOW flag stores the node's clock
// (utimensat's UTIME_NOW), a flag absent keeps the inode's stored time
// (UTIME_OMIT). The walk's lookup flags (st[1]) are read too: a set-times
// without LOOKUP_SYMLINK_FOLLOW acts on the link itself, as utimensat's
// AT_SYMLINK_NOFOLLOW does. Each returns what Linux does: its target first
// (the dirfd, then, on a filesystem that is not shut down, the path's
// errno; an fd that is not open is EBADF), then the error the write paths
// return for the filesystem's state, since do_utimes takes the mount's
// write count (EROFS on a read-only mount) before notify_change sets the
// times. A shut-down filesystem fails every op with EIO (C34), the path
// walk included, so the path form checks it before the walk. Malformed
// flags are EINVAL once the target is found and the state checked (the
// order wasmtime's toTimes uses: the flags are WASI's layer, above the
// filesystem's). Neither draws nor waits, as before: os.Chtimes reached
// them on main, and its callers' draw count is theirs to keep.
func (s *Sim) pathFilestatSetTimes(ctx context.Context, m api.Module, st []uint64) {
	n := s.node(m)
	dir, e := n.dirAt(int32(st[0]))
	if e != 0 {
		st[0] = uint64(e)
		return
	}
	// path_filestat_set_times(fd, flags, path, path_len, ...): the flags
	// come before the path.
	p := readStr(m, st[2], st[3])
	// A shut-down filesystem fails the name walk itself with EIO
	// (xfs_lookup checks shutdown first), so the state is checked before
	// Lookup, as pathFilestatGet and Open do; a missing path is EIO there,
	// not ENOENT. The read-only state is checked after it: user_path_at
	// resolves the name before do_utimes takes mnt_want_write.
	if de := n.fs.StatErr(); de != disk.OK {
		st[0] = n.derr("utimes "+guestStr(p), de)
		return
	}
	var in *disk.Inode
	var de disk.Errno
	if st[1]&lookupSymlinkFollow != 0 {
		in, de = n.fs.Lookup(dir, p)
	} else {
		in, de = n.fs.LookupNoFollow(dir, p)
	}
	if de != disk.OK {
		st[0] = uint64(de)
		return
	}
	if de := n.setTimesErrno(); de != disk.OK {
		st[0] = n.derr("utimes "+guestStr(p), de)
		return
	}
	at, mt, setAt, setMt, ok := s.setTimesFlags(n, uint32(st[6]), int64(st[4]), int64(st[5]))
	if !ok {
		st[0] = errnoINVAL
		return
	}
	n.fs.SetTimes(in, at, mt, setAt, setMt)
	st[0] = 0
}

// fdFilestatSetTimes is fd_filestat_set_times: see pathFilestatSetTimes.
func (s *Sim) fdFilestatSetTimes(ctx context.Context, m api.Module, st []uint64) {
	n := s.node(m)
	f := n.file(int32(st[0]))
	if f == nil {
		st[0] = errnoBADF
		return
	}
	if de := n.setTimesErrno(); de != disk.OK {
		st[0] = n.derr(fmt.Sprintf("futimes ino=%d path=%s", f.in.Ino, trace.FormatPath(n.fs.Path(f.in))), de)
		return
	}
	at, mt, setAt, setMt, ok := s.setTimesFlags(n, uint32(st[3]), int64(st[1]), int64(st[2]))
	if !ok {
		st[0] = errnoINVAL
		return
	}
	n.fs.SetTimes(f.in, at, mt, setAt, setMt)
	st[0] = 0
}

// setTimesFlags decodes a set-times call's fstflags against the values it
// passes: the pair to store and which of the two (disk.SetTimes' arguments),
// and ok=false when both flags of a pair are set at once or a bit outside
// the four is set (EINVAL; the pairs are SET_ATIM/SET_ATIM_NOW and
// SET_MTIM/SET_MTIM_NOW). _NOW stores the node's clock, as utimensat's
// UTIME_NOW takes the current time; a flag absent leaves that time alone,
// as UTIME_OMIT does.
func (s *Sim) setTimesFlags(n *node, fst uint32, atim, mtim int64) (at, mt int64, setAt, setMt, ok bool) {
	if fst&^(setAtimFlag|setAtimNowFlag|setMtimFlag|setMtimNowFlag) != 0 {
		return 0, 0, false, false, false
	}
	if fst&setAtimFlag != 0 && fst&setAtimNowFlag != 0 || fst&setMtimFlag != 0 && fst&setMtimNowFlag != 0 {
		return 0, 0, false, false, false
	}
	now := int64(s.nodeNow(n))
	if fst&setAtimFlag != 0 {
		at, setAt = atim, true
	} else if fst&setAtimNowFlag != 0 {
		at, setAt = now, true
	}
	if fst&setMtimFlag != 0 {
		mt, setMt = mtim, true
	} else if fst&setMtimNowFlag != 0 {
		mt, setMt = now, true
	}
	return at, mt, setAt, setMt, true
}

// setTimesErrno is a set-times call's error once its target is found: the
// write paths' error for the filesystem's state. A shut-down filesystem is
// EIO before a read-only one is EROFS, as in disk's roErr.
func (n *node) setTimesErrno() disk.Errno {
	if de := n.fs.StatErr(); de != disk.OK {
		return de
	}
	if n.fs.Readonly() {
		return disk.EROFS
	}
	return disk.OK
}
