package host

// The mapping registry and the flock table (design in
// MMAP.md). wasm has no virtual memory, so a guest "maps" a file by
// allocating a []byte and registering it here: from then on the host keeps
// that guest memory coherent with the node's page cache, both ways, at
// every point where the host could observe the difference.
//
//   - Page cache to guest (push): every write, truncate or O_TRUNC open of
//     the file, through any fd, copies the changed range into each mapping
//     before the host function returns, so the guest's next instruction
//     already sees it.
//   - Guest to page cache (pull, writable mappings only): before the host
//     reads, writes, truncates or syncs the file, on msync and munmap, and
//     when the node dies, the bytes that differ in guest memory are stored
//     into the page cache as dirty sectors (disk.Poke).
//
// A mapped page therefore has exactly the durability of a page-cache page:
// fsync or msync makes it durable, and a power loss drops (or, in torn
// mode, tears) whatever was not synced.

import (
	"context"
	"fmt"
	"sort"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"

	"go.escoza.com/mangosim/disk"
)

// flock(2) operation bits (Linux values; the guest wrappers use these).
const (
	lockSH = 1
	lockEX = 2
	lockNB = 4
	lockUN = 8

	protWrite = 2 // PROT_WRITE (Linux value)
)

// mapping is one registered guest range: guest memory [ptr, ptr+len) shows
// file bytes [off, off+len).
type mapping struct {
	in       *disk.Inode // inode of the mapped file
	off      int64       // file offset the mapping starts at, bytes
	ptr, len uint32      // guest start address and size, in bytes
	write    bool        // writable; false = read-only
	// errCursor is msync's errseq cursor, copied from the mapped file's at
	// mmap time (fileFD.errCursor). Linux shares the struct file's; a
	// mapping keeps its own, so msync and fsync through the fd each see a
	// pending error once.
	errCursor uint64
}

// flockState is the flock(2) state of one inode: one exclusive holder or a
// set of shared ones. Holders are open file descriptions (*fileFD).
type flockState struct {
	ex *fileFD          // exclusive holder; nil = none
	sh map[*fileFD]bool // shared holders; empty = none
}

func (s *Sim) installMmap(g wazero.HostModuleBuilder) {
	i32, i64 := api.ValueTypeI32, api.ValueTypeI64
	def := func(name string, params []api.ValueType, f fn) {
		g.NewFunctionBuilder().WithGoModuleFunction(api.GoModuleFunc(s.wrapProf(name, f)), params, []api.ValueType{i32}).Export(name)
	}
	def("mmap", []api.ValueType{i32, i64, i32, i32, i32}, s.mangosimMmap)
	def("munmap", []api.ValueType{i32, i32}, s.mangosimMunmap)
	def("msync", []api.ValueType{i32, i32}, s.mangosimMsync)
	def("flock", []api.ValueType{i32, i32}, s.mangosimFlock)
	def("fcntl_lock", []api.ValueType{i32, i32, i32, i32, i64, i64, i32}, s.mangosimFcntlLock) // fcntllock.go
	// The names the stdoverlay syscall set adds that the host cannot serve
	// (X8): one import per name, so the host fixes the name it reports.
	// The marker the syscall set's init calls (Set.Detect): a no-op.
	def("syscall_set", nil, func(ctx context.Context, m api.Module, st []uint64) { st[0] = 0 })
	def("statfs", nil, s.nosys("syscall: ", "statfs"))
	def("unixrights", nil, s.nosys("syscall: ", "unixrights"))
	def("setsockopt_linger", nil, s.nosys("syscall: ", "setsockopt_linger"))
	def("getrusage", nil, s.nosys("syscall: ", "getrusage"))
	def("mkfifo", nil, s.nosys("syscall: ", "mkfifo"))
	// The golang.org/x/sys/unix overlay's calls beyond X2 (xsys.go).
	s.installXsys(def)
}

// mangosimMmap(fd, off, len, ptr, prot) registers guest memory [ptr, ptr+len)
// as a shared mapping of the file open at fd, starting at offset off, and
// fills it with the file's current bytes (zeros past EOF). prot&2 makes it
// writable. The host sees no flags: every mapping is MAP_SHARED (the guest
// wrappers refuse MAP_PRIVATE), so the access mode is checked as Linux's
// mmap(2) checks a shared one (mmapAccess).
func (s *Sim) mangosimMmap(ctx context.Context, m api.Module, st []uint64) {
	n := s.node(m)
	f := n.file(int32(st[0]))
	if f == nil || f.in.Dir {
		st[0] = errnoBADF
		return
	}
	off, ln, ptr := int64(st[1]), uint32(st[2]), uint32(st[3])
	if off < 0 || ln == 0 || uint64(ptr)+uint64(ln) > uint64(m.Memory().Size()) {
		st[0] = errnoINVAL
		return
	}
	// Refused before anything is registered or pushed (TestMmapRefused).
	if e := f.mmapAccess(uint32(st[4])&protWrite != 0); e != 0 {
		st[0] = uint64(e)
		return
	}
	for _, o := range n.maps {
		if ptr < o.ptr+o.len && o.ptr < ptr+ln {
			st[0] = errnoINVAL // overlaps a live mapping's memory
			return
		}
	}
	n.mmem = m.Memory()
	n.pull(f.in) // another writable mapping of the same file may be ahead
	mp := &mapping{in: f.in, off: off, ptr: ptr, len: ln, write: uint32(st[4])&protWrite != 0, errCursor: f.errCursor}
	n.maps = append(n.maps, mp)
	n.pushOne(mp, off, off+int64(ln))
	st[0] = 0
}

// mmapAccess is the access-mode check of mmap(2) for a shared mapping, which
// every host mapping is: EACCES for any mapping of a file not open for
// reading (O_WRONLY), and for a writable one of a file not open for writing
// (O_RDONLY), whose stores would otherwise reach the file. (A private
// mapping of an O_RDONLY fd is legal on Linux and never writes the file; the
// guest wrappers do not offer MAP_PRIVATE, so it never gets here. Nor is
// there an mprotect: a mapping's writability is fixed at mmap.)
func (f *fileFD) mmapAccess(write bool) uint32 {
	if f.noRead || write && f.noWrite {
		return errnoACCES
	}
	return 0
}

func (n *node) findMap(ptr uint32) int {
	for i, mp := range n.maps {
		if mp.ptr == ptr {
			return i
		}
	}
	return -1
}

// mangosimMunmap(ptr, len) removes the mapping that starts at ptr, storing a
// writable mapping's changes into the page cache first.
func (s *Sim) mangosimMunmap(ctx context.Context, m api.Module, st []uint64) {
	n := s.node(m)
	n.mmem = m.Memory()
	i := n.findMap(uint32(st[0]))
	if i < 0 {
		st[0] = errnoINVAL
		return
	}
	in, write := n.maps[i].in, n.maps[i].write
	n.pull(in)
	n.maps = append(n.maps[:i:i], n.maps[i+1:]...)
	st[0] = 0
	if write { // the mapping's stores reached the page cache: a candidate (crashCalls)
		s.crashCandidate(n)
	}
}

// mangosimMsync(ptr, len) is msync(MS_SYNC) of the mapping at ptr: the
// mapping's changes go to the page cache and the file is fsynced, with the
// same latency, injected errors and lost-fsync draws as fd_sync.
func (s *Sim) mangosimMsync(ctx context.Context, m api.Module, st []uint64) {
	n := s.node(m)
	n.mmem = m.Memory()
	i := n.findMap(uint32(st[0]))
	if i < 0 {
		st[0] = errnoINVAL
		return
	}
	st[0] = s.syncInode(n, n.maps[i].in, &n.maps[i].errCursor)
	s.crashCandidateIf(n, st[0])
}

// mangosimFlock(fd, how) is flock(2) on the open file description at fd.
// A conflicting request returns EAGAIN (EWOULDBLOCK) even without LOCK_NB:
// the guest is one wasm thread, so blocking in the host would also block
// the goroutine that holds the lock. The guest wrappers turn a blocking
// request into a retry loop that sleeps in virtual time (deterministic: the
// retry times are virtual). As on Linux, a waiting description holds no
// lock: the first failed attempt already dropped its old one.
func (s *Sim) mangosimFlock(ctx context.Context, m api.Module, st []uint64) {
	n := s.node(m)
	f := n.file(int32(st[0]))
	if f == nil {
		st[0] = errnoBADF
		return
	}
	how := uint32(st[1])
	op := how &^ lockNB
	if op != lockUN && op != lockSH && op != lockEX {
		st[0] = errnoINVAL
		return
	}
	// The table is the node incarnation's, shared by its child processes:
	// a child's own description of the file conflicts with its parent's.
	r := n.root()
	ls := r.locks[f.in.Ino]
	if ls != nil && ((op == lockSH && ls.sh[f]) || (op == lockEX && ls.ex == f)) {
		st[0] = 0 // already held in this mode
		return
	}
	// Linux (flock_lock_inode) removes the description's existing lock
	// before it checks for a conflict: a conversion is not atomic, and a
	// failed SH->EX upgrade leaves no lock at all.
	r.unlock(f)
	if op == lockUN {
		st[0] = 0
		return
	}
	ls = r.locks[f.in.Ino]
	if ls == nil {
		ls = &flockState{sh: map[*fileFD]bool{}}
	}
	if ls.ex != nil || (op == lockEX && len(ls.sh) > 0) {
		st[0] = errnoAGAIN
		return
	}
	if op == lockSH {
		ls.sh[f] = true
	} else {
		ls.ex = f
	}
	r.setLock(f.in.Ino, ls)
	st[0] = 0
}

// setLock and unlock are called on the root of a node incarnation
// (node.root), the one node whose locks field is used.
func (n *node) setLock(ino uint64, ls *flockState) {
	if n.locks == nil {
		n.locks = map[uint64]*flockState{}
	}
	n.locks[ino] = ls
}

// unlock drops any flock f holds (LOCK_UN, and close of the last fd of an
// open file description).
func (n *node) unlock(f *fileFD) {
	ls := n.locks[f.in.Ino]
	if ls == nil {
		return
	}
	if ls.ex == f {
		ls.ex = nil
	}
	delete(ls.sh, f)
	if ls.ex == nil && len(ls.sh) == 0 {
		delete(n.locks, f.in.Ino)
	}
}

// closeFile is the close of a file fd (fd_close, or the death of the
// process that has it open). At the last close of the open file
// description (fileFD.shared: a child's stdio slot shares its parent's),
// its flocks are released, as Linux releases them when the description's
// last reference goes. Mappings stay (POSIX: closing the fd does not unmap).
// The closing process's fcntl locks on the file go at any close of it
// (fcntllock.go).
func (n *node) closeFile(f *fileFD) {
	n.root().dropRecLocks(f.in.Ino, n)
	if f.shared > 0 {
		f.shared--
		return
	}
	if r := n.root(); len(r.locks) > 0 {
		r.unlock(f)
	}
}

// memory is the guest memory the mappings live in: the one the last
// mangosim.mmap/munmap/msync call came from, else the instance's.
func (n *node) memory() api.Memory {
	if n.mmem != nil {
		return n.mmem
	}
	if n.mod != nil {
		return n.mod.Memory()
	}
	return nil
}

// push copies file bytes [from, to) of in from the page cache into every
// mapping of in that overlaps them. Bytes past EOF read as zeros.
func (n *node) push(in *disk.Inode, from, to int64) {
	for _, mp := range n.maps {
		if mp.in == in {
			n.pushOne(mp, from, to)
		}
	}
}

func (n *node) pushOne(mp *mapping, from, to int64) {
	a, b := max(from, mp.off), min(to, mp.off+int64(mp.len))
	if a >= b {
		return
	}
	mem := n.memory()
	if mem == nil {
		return
	}
	dst, ok := mem.Read(mp.ptr+uint32(a-mp.off), uint32(b-a))
	if !ok {
		return
	}
	data := n.fs.Peek(mp.in)
	k := 0
	if a < int64(len(data)) {
		k = copy(dst, data[a:min(b, int64(len(data)))])
	}
	clear(dst[k:])
}

// pull stores the bytes that differ between each writable mapping of in
// and the page cache into the page cache (dirty sectors, no fault draw),
// and pushes them to the other mappings of in. Only runs of changed bytes
// are stored, so two writable mappings that changed different bytes of the
// same sector both keep their change.
func (n *node) pull(in *disk.Inode) {
	if len(n.maps) == 0 {
		return
	}
	mem := n.memory()
	if mem == nil {
		return
	}
	for _, mp := range n.maps {
		if !mp.write || mp.in != in {
			continue
		}
		src, ok := mem.Read(mp.ptr, mp.len)
		if !ok {
			continue
		}
		data := n.fs.Peek(in)
		end := min(int64(len(data))-mp.off, int64(len(src)))
		for i := int64(0); i < end; {
			if src[i] == data[mp.off+i] {
				i++
				continue
			}
			j := i + 1
			for j < end && src[j] != data[mp.off+j] {
				j++
			}
			fo := mp.off + i
			n.fs.Poke(in, src[i:j], fo)
			for _, o := range n.maps {
				if o != mp && o.in == in {
					n.pushOne(o, fo, mp.off+j)
				}
			}
			i = j
		}
	}
}

// pullInto stores into img, a crash image of n's disk (disk.FS.CrashImage,
// cp its inode map), what a pull of n and of every live child process
// under it would store into the live page cache now (the crash scope:
// crashCandidate), and changes nothing else: no Poke on the live disk, no
// push into guest memory, so a candidate the run takes no image at leaves
// the guest and the live disk as they are (H1). Order and result are
// pull's: per node, n first then each live child depth first, per file in
// pullAll's order, the runs where a writable mapping differs from img's
// page cache as that file's pass found it are collected, then poked in
// reverse mapping order, so a first mapping's run wins over a later
// one's where both changed bytes, as pull's push into the later mapping
// makes it (TestPullIntoEqualsLivePull).
func pullInto(img *disk.FS, cp func(*disk.Inode) *disk.Inode, n *node) {
	if mem := n.memory(); len(n.maps) > 0 && mem != nil {
		seen := map[*disk.Inode]bool{}
		for _, mp := range n.maps {
			if mp.write && !seen[mp.in] {
				seen[mp.in] = true
				pullFileInto(img, cp(mp.in), mem, n.maps, mp.in)
			}
		}
	}
	for _, k := range n.kids {
		if !k.done {
			pullInto(img, cp, k.n)
		}
	}
}

// pokeRun is one changed run pullFileInto stores: bytes b at file offset off.
type pokeRun struct {
	off int64  // file offset of b[0]
	b   []byte // the mapping's bytes (aliases guest memory until poked)
}

// pullFileInto is pullInto for the writable mappings of live file in
// (ii is its copy in img): pull's changed-run diff of each mapping against
// img's page cache, all diffs first, pokes after, last mapping first.
func pullFileInto(img *disk.FS, ii *disk.Inode, mem api.Memory, maps []*mapping, in *disk.Inode) {
	data := img.Peek(ii)
	var runs []pokeRun
	for _, mp := range maps {
		if !mp.write || mp.in != in {
			continue
		}
		src, ok := mem.Read(mp.ptr, mp.len)
		if !ok {
			continue
		}
		end := min(int64(len(data))-mp.off, int64(len(src)))
		for i := int64(0); i < end; {
			if src[i] == data[mp.off+i] {
				i++
				continue
			}
			j := i + 1
			for j < end && src[j] != data[mp.off+j] {
				j++
			}
			runs = append(runs, pokeRun{mp.off + i, src[i:j]})
			i = j
		}
	}
	for i := len(runs) - 1; i >= 0; i-- {
		img.Poke(ii, runs[i].b, runs[i].off)
	}
}

// pullAll pulls every writable mapping (a dying node: on a real OS the
// stores are already in the page cache, so a kill without power loss keeps
// them).
func (n *node) pullAll() {
	seen := map[*disk.Inode]bool{}
	for _, mp := range n.maps {
		if mp.write && !seen[mp.in] {
			seen[mp.in] = true
			n.pull(mp.in)
		}
	}
}

// hasWritableMaps reports whether any live node has a writable mapping
// (snapshots refuse those: see MMAP.md).
func (s *Sim) hasWritableMaps() error {
	for _, n := range s.nodes {
		if n == nil || n.state == stDead {
			continue
		}
		for _, mp := range n.maps {
			if mp.write {
				return fmt.Errorf("node %s has a writable memory mapping; snapshots support read-only mappings only", n.name)
			}
		}
	}
	return nil
}

// cloneMaps copies a node's mappings and locks for a snapshot, remapping
// inodes (and lock holders) to the cloned disk's.
func cloneMaps(n, c *node, ino func(*disk.Inode) *disk.Inode, fds map[*fileFD]*fileFD) {
	c.mmem = nil
	c.maps = nil
	for _, mp := range n.maps {
		cp := *mp
		cp.in = ino(mp.in)
		c.maps = append(c.maps, &cp)
	}
	cloneRecLocks(n, c)
	c.locks = nil
	inos := make([]uint64, 0, len(n.locks))
	for i := range n.locks {
		inos = append(inos, i)
	}
	sort.Slice(inos, func(a, b int) bool { return inos[a] < inos[b] })
	for _, i := range inos {
		ls := n.locks[i]
		nl := &flockState{ex: fds[ls.ex], sh: map[*fileFD]bool{}}
		for f := range ls.sh {
			nl.sh[fds[f]] = true
		}
		c.setLock(i, nl)
	}
}
