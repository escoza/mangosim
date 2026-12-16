package host

// fcntl(2) record locks (F_GETLK, F_SETLK, F_SETLKW): byte ranges of a file,
// owned by a process (MMAP.md "fcntl locks"). A process is the node's root
// guest or one of its child processes (proc.go). The locks of one process
// never conflict with each other, so in a guest without children every valid
// request succeeds, as on Linux.

import (
	"context"
	"encoding/binary"
	"math"
	"slices"

	"github.com/tetratelabs/wazero/api"
)

// The command, lock type and whence values of the mangosim.fcntl_lock import
// (Linux's values for the types and whence; the guest wrapper maps wasip1's).
const (
	lkGet = 0 // F_GETLK
	lkSet = 1 // F_SETLK

	lkRead   = 0 // F_RDLCK
	lkWrite  = 1 // F_WRLCK
	lkUnlock = 2 // F_UNLCK

	errnoOVERFLOW = 61
)

// recLock is one locked range of a file: bytes [start, end], both ends
// included. end is math.MaxInt64 for a lock to the end of the file, however
// far it grows.
type recLock struct {
	owner *node // the process that holds it; never nil
	start int64 // first byte, from 0
	end   int64 // last byte, at least start
	write bool  // F_WRLCK; false = F_RDLCK
}

// recRange is the byte range of a request, as Linux's flock_to_posix_lock
// computes it from base, the offset whence names.
func recRange(base, start, ln int64) (from, to int64, errno uint64) {
	if start > math.MaxInt64-base {
		return 0, 0, errnoOVERFLOW
	}
	from = base + start
	if from < 0 {
		return 0, 0, errnoINVAL
	}
	switch {
	case ln > 0:
		if ln-1 > math.MaxInt64-from {
			return 0, 0, errnoOVERFLOW
		}
		return from, from + ln - 1, 0
	case ln < 0:
		if from+ln < 0 {
			return 0, 0, errnoINVAL
		}
		return from + ln, from - 1, 0
	}
	return from, math.MaxInt64, 0
}

// mangosimFcntlLock is fcntl_lock(fd, cmd, type, whence i32, start, len i64,
// out i32) errno, where out is four little-endian int64: type, start, length
// and pid. A conflicting lkSet is EAGAIN and writes the request's own type and
// range at out, from the start of the file: the guest wrapper turns F_SETLKW
// into a retry of that range every virtual millisecond, so a wait keeps the
// range it began with when the offset or the size changes, as on Linux.
// lkGet writes the conflicting lock with the lowest start, or the type
// lkUnlock when the lock could be taken.
func (s *Sim) mangosimFcntlLock(ctx context.Context, m api.Module, st []uint64) {
	n := s.node(m)
	f := n.file(int32(st[0]))
	if f == nil {
		st[0] = errnoBADF
		return
	}
	cmd, typ, whence := uint32(st[1]), uint32(st[2]), uint32(st[3])
	start, ln, out := int64(st[4]), int64(st[5]), uint32(st[6])
	if cmd > lkSet || typ > lkUnlock || cmd == lkGet && typ == lkUnlock {
		st[0] = errnoINVAL
		return
	}
	var base int64
	switch whence {
	case 0:
	case 1:
		base = f.pos
	case 2:
		base = n.fs.Size(f.in)
	default:
		st[0] = errnoINVAL
		return
	}
	from, to, e := recRange(base, start, ln)
	if e != 0 {
		st[0] = e
		return
	}
	want := recLock{owner: n, start: from, end: to, write: typ == lkWrite}
	r := n.root()
	if cmd == lkGet {
		st[0] = writeRecLock(m, out, r.recConflict(f.in.Ino, want), 0)
		return
	}
	// Linux (do_fcntl's lock checks): a read lock needs a file open for
	// reading, a write lock one open for writing. A directory is never open
	// for writing.
	if typ == lkRead && f.noRead || typ == lkWrite && (f.noWrite || f.in.Dir) {
		st[0] = errnoBADF
		return
	}
	if typ != lkUnlock && r.recConflict(f.in.Ino, want) != nil {
		st[0] = writeRecLock(m, out, &want, errnoAGAIN)
		return
	}
	r.setRecLock(f.in.Ino, want, typ == lkUnlock)
	st[0] = 0
}

// writeRecLock writes l, or the type lkUnlock and zeros when l is nil, at out
// and returns errno, or EFAULT when out is not guest memory.
func writeRecLock(m api.Module, out uint32, l *recLock, errno uint64) uint64 {
	v := [4]int64{lkUnlock}
	if l != nil {
		v = [4]int64{lkRead, l.start, 0, int64(l.owner.lockPid())}
		if l.write {
			v[0] = lkWrite
		}
		if l.end != math.MaxInt64 { // 0 = to the end of the file
			v[2] = l.end - l.start + 1
		}
	}
	var b [32]byte
	for i, x := range v {
		binary.LittleEndian.PutUint64(b[8*i:], uint64(x))
	}
	if !m.Memory().Write(out, b[:]) {
		return errnoFAULT
	}
	return errno
}

// lockPid is the pid F_GETLK reports for a lock of n: its child pid, or for
// the root guest wasip1's fixed Getpid.
func (n *node) lockPid() int {
	if n.proc != nil {
		return n.proc.pid
	}
	return firstPid - 1
}

// The functions below are called on the root of a node incarnation
// (node.root), the one node whose recLocks field is used. Its entries are
// sorted by start.

// recConflict is the first lock of another process that want conflicts with:
// the ranges overlap and one of the two is a write lock.
func (n *node) recConflict(ino uint64, want recLock) *recLock {
	ls := n.recLocks[ino]
	for i := range ls {
		l := &ls[i]
		if l.owner != want.owner && l.start <= want.end && want.start <= l.end && (l.write || want.write) {
			return l
		}
	}
	return nil
}

// setRecLock gives want's owner the lock want, or with unlock no lock, on
// want's range. What the owner already held there is replaced: a lock that
// sticks out on either side keeps that part, so one lock can become two, and
// a lock of the same type that overlaps or touches want becomes one with it.
func (n *node) setRecLock(ino uint64, want recLock, unlock bool) {
	var ls []recLock
	for _, l := range n.recLocks[ino] {
		if l.owner != want.owner {
			ls = append(ls, l)
			continue
		}
		if !unlock && l.write == want.write && (want.end == math.MaxInt64 || l.start <= want.end+1) && (l.end == math.MaxInt64 || want.start <= l.end+1) {
			want.start, want.end = min(want.start, l.start), max(want.end, l.end)
			continue
		}
		if l.end < want.start || want.end < l.start {
			ls = append(ls, l)
			continue
		}
		if l.start < want.start {
			ls = append(ls, recLock{owner: l.owner, start: l.start, end: want.start - 1, write: l.write})
		}
		if l.end > want.end {
			ls = append(ls, recLock{owner: l.owner, start: want.end + 1, end: l.end, write: l.write})
		}
	}
	if !unlock {
		ls = append(ls, want)
	}
	n.putRecLocks(ino, ls)
}

// dropRecLocks releases every lock owner holds on the file: what closing any
// fd of the file does (fcntl(2)), also one the locks were not taken through.
func (n *node) dropRecLocks(ino uint64, owner *node) {
	if ls, ok := n.recLocks[ino]; ok {
		n.putRecLocks(ino, slices.DeleteFunc(slices.Clone(ls), func(l recLock) bool { return l.owner == owner }))
	}
}

func (n *node) putRecLocks(ino uint64, ls []recLock) {
	if len(ls) == 0 {
		delete(n.recLocks, ino)
		return
	}
	slices.SortStableFunc(ls, func(a, b recLock) int {
		switch {
		case a.start < b.start:
			return -1
		case a.start > b.start:
			return 1
		}
		return 0
	})
	if n.recLocks == nil {
		n.recLocks = map[uint64][]recLock{}
	}
	n.recLocks[ino] = ls
}

// cloneRecLocks copies the locks of n, a node without child processes, to its
// snapshot c.
func cloneRecLocks(n, c *node) {
	c.recLocks = nil
	for ino, ls := range n.recLocks {
		cp := slices.Clone(ls)
		for i := range cp {
			cp[i].owner = c
		}
		c.putRecLocks(ino, cp)
	}
}
