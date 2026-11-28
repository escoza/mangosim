package store

import (
	"errors"
	"io"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/hashicorp/raft"

	"go.escoza.com/mangosim/disk"
)

// These tests run the store on the sim's disk model (disk): a power
// loss (disk.FS.Crash) keeps only the names a successful directory fsync
// committed and only the file data a successful file fsync persisted. What
// a failed fsync leaves in the page cache is the disk's FsyncErr model
// (posix, linux). The store must survive a power loss with every
// write it acknowledged, and with every record it replayed and served after
// a restart.

// diskFS is fsys on a disk.FS, with injected fsync errors.
type diskFS struct {
	t  *testing.T
	fs *disk.FS // the simulated disk; survives Crash, unlike open files
	// failDirSync, if set, is asked before each directory fsync; true makes
	// the disk's own fault path fail it with EIO. nil = no failures.
	failDirSync func(dir string) bool
	// walIno is the inode currently linked under the name "wal" (kept by
	// OpenFile and Rename): the store's handle after a compaction was
	// opened as "wal.tmp", but once renamed into place it is the WAL, and
	// the wal-keyed faults and the walSyncs count must follow it. Its zero
	// value, nil, is the state before any such open or rename: no file is
	// the WAL, so no wal-keyed fault can fire and no fsync is counted.
	walIno *disk.Inode
	// failWAL, if not "", fails the next "read", "write" or "fsync" of the
	// file named "wal" with EIO through the disk's fault hook, then resets.
	failWAL string
	// failTruncate, if true, fails the next truncate of the file named
	// "wal" with EIO without touching the disk, then resets.
	failTruncate bool
	// tornWrite, if set, replaces the next write of the file named "wal":
	// it writes only the first k bytes the hook picks for a write of n
	// bytes and fails with EIO, then resets. nil = normal writes.
	tornWrite func(n int) int
	dirSyncs  []string // every directory fsync that succeeded, in order
	walSyncs  int      // count of successful fsyncs of a file named "wal"
	// openFiles counts files OpenFile handed out and Close has not returned
	// yet; Open's every error path must bring it back to the count before.
	openFiles int
}

func newDiskFS(t *testing.T) *diskFS { return newDiskFSMode(t, disk.FsyncErrPosix) }

// newDiskFSMode is newDiskFS whose failed file fsyncs follow model m.
func newDiskFSMode(t *testing.T, m disk.FsyncErrMode) *diskFS {
	return &diskFS{t: t, fs: disk.New(disk.Mode{FsyncErr: m}, rand.New(rand.NewPCG(1, 2)))}
}

// failsNext reports whether op on f is the armed failWAL fault, and disarms
// it.
func (d *diskFS) failsNext(f *diskFile, op string) bool {
	if f.in != d.walIno || d.failWAL != op {
		return false
	}
	d.failWAL = ""
	return true
}

// withEIO runs fn with the disk's fault hook failing every op with EIO when
// fail is true.
func (d *diskFS) withEIO(fail bool, fn func()) {
	if fail {
		d.fs.Hook = func(disk.Errno, bool, bool) disk.Errno { return disk.EIO }
		defer func() { d.fs.Hook = nil }()
	}
	fn()
}

// errno maps a disk errno to the error os would return.
func errno(e disk.Errno) error {
	switch e {
	case disk.OK:
		return nil
	case disk.EIO:
		return syscall.EIO
	case disk.ENOENT:
		return os.ErrNotExist
	case disk.EEXIST:
		return os.ErrExist
	}
	return e
}

// syncWithEIO runs disk.FS.Sync on in, failing it through the disk's fault
// hook (the path a seeded EIO takes) when fail is true.
func (d *diskFS) syncWithEIO(in *disk.Inode, fail bool) error {
	var lost bool
	var e disk.Errno
	d.withEIO(fail, func() { lost, e = d.fs.Sync(in) })
	if lost {
		d.t.Fatal("lost fsync with LostFsyncProb 0")
	}
	return errno(e)
}

func (d *diskFS) MkdirAll(dir string) error {
	p := ""
	for _, c := range splitPath(dir) {
		p += "/" + c
		if e := d.fs.Mkdir(d.fs.Root(), p); e != disk.OK && e != disk.EEXIST {
			return errno(e)
		}
	}
	return nil
}

func (d *diskFS) OpenFile(path string, flag int) (walFile, error) {
	in, e := d.fs.Open(d.fs.Root(), path, disk.OpenFlags{
		Create: flag&os.O_CREATE != 0, Trunc: flag&os.O_TRUNC != 0, Write: true,
	})
	if e != disk.OK {
		return nil, errno(e)
	}
	d.openFiles++
	if filepath.Base(path) == "wal" {
		d.walIno = in
	}
	return &diskFile{d: d, in: in, path: path}, nil
}

func (d *diskFS) Rename(from, to string) error {
	if e := d.fs.Rename(d.fs.Root(), from, d.fs.Root(), to); e != disk.OK {
		return errno(e)
	}
	if filepath.Base(to) == "wal" {
		in, e := d.fs.Lookup(d.fs.Root(), to)
		if e == disk.OK {
			d.walIno = in
		}
	}
	return nil
}

func (d *diskFS) Remove(path string) error {
	return errno(d.fs.Unlink(d.fs.Root(), path))
}

func (d *diskFS) SyncDir(dir string) error {
	in, e := d.fs.Lookup(d.fs.Root(), dir)
	if e != disk.OK {
		return errno(e)
	}
	if err := d.syncWithEIO(in, d.failDirSync != nil && d.failDirSync(dir)); err != nil {
		return err
	}
	d.dirSyncs = append(d.dirSyncs, dir)
	return nil
}

// powerLoss crashes the disk; s (if not nil) is the store that was running.
func (d *diskFS) powerLoss(s *Store) {
	if s != nil {
		s.Close()
	}
	d.fs.Crash()
}

// size is the live size of the file at path on the double's disk, bytes.
func (d *diskFS) size(t *testing.T, path string) int64 {
	t.Helper()
	in, e := d.fs.Lookup(d.fs.Root(), path)
	if e != disk.OK {
		t.Fatalf("lookup %s: %v", path, errno(e))
	}
	return d.fs.Size(in)
}

func (d *diskFS) open(dir string) *Store {
	d.t.Helper()
	s, err := open(d, dir, Options{CompactAt: 2048})
	if err != nil {
		d.t.Fatalf("open %s: %v", dir, err)
	}
	return s
}

// diskFile is walFile on a disk inode.
type diskFile struct {
	d      *diskFS     // the file system the file is on
	in     *disk.Inode // the file's inode
	path   string      // the path OpenFile used, named in the after-Close errors
	off    int64       // Read offset, bytes
	closed bool        // set by Close; a later write, sync or truncate then fails like a real *os.File's
}

func (f *diskFile) Read(p []byte) (int, error) {
	n, err := f.ReadAt(p, f.off)
	f.off += int64(n)
	return n, err
}

func (f *diskFile) ReadAt(p []byte, off int64) (int, error) {
	var n int
	var e disk.Errno
	f.d.withEIO(f.d.failsNext(f, "read"), func() { n, e = f.d.fs.ReadAt(f.in, p, off) })
	if e != disk.OK {
		return n, errno(e)
	}
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

// errClosed is the error a write, sync or truncate on a closed handle
// returns: os.ErrClosed in a *fs.PathError naming the file, as the real
// *os.File does.
func (f *diskFile) errClosed(op string) error {
	return &fs.PathError{Op: op, Path: f.path, Err: os.ErrClosed}
}

func (f *diskFile) WriteAt(p []byte, off int64) (int, error) {
	if f.closed {
		return 0, f.errClosed("write")
	}
	if f.in == f.d.walIno && f.d.tornWrite != nil {
		k := f.d.tornWrite(len(p))
		f.d.tornWrite = nil
		n, e := f.d.fs.WriteAt(f.in, p[:k], off)
		if e != disk.OK {
			return n, errno(e)
		}
		return n, errno(disk.EIO)
	}
	var n int
	var e disk.Errno
	f.d.withEIO(f.d.failsNext(f, "write"), func() { n, e = f.d.fs.WriteAt(f.in, p, off) })
	return n, errno(e)
}

func (f *diskFile) Truncate(size int64) error {
	if f.closed {
		return f.errClosed("truncate")
	}
	if f.in == f.d.walIno && f.d.failTruncate {
		f.d.failTruncate = false
		return errno(disk.EIO)
	}
	return errno(f.d.fs.Truncate(f.in, size))
}

// Close invalidates the handle, like the real *os.File: a write, sync or
// truncate through it afterwards returns errClosed instead of reaching the
// disk, so the double cannot hide a store that touches its WAL after Close.
func (f *diskFile) Close() error {
	f.closed = true
	f.d.openFiles--
	return nil
}

func (f *diskFile) Sync() error {
	if f.closed {
		return f.errClosed("fsync")
	}
	if err := f.d.syncWithEIO(f.in, f.d.failsNext(f, "fsync")); err != nil {
		return err
	}
	if f.in == f.d.walIno {
		f.d.walSyncs++
	}
	return nil
}

// allZero reports whether p is non-empty and every byte of it is zero (the
// cut's zero-fill write).
func allZero(p []byte) bool {
	for _, c := range p {
		if c != 0 {
			return false
		}
	}
	return len(p) > 0
}

// writeErrFS wraps the double so the one WriteAt its arm picks fails with
// EIO without reaching the disk: a second write fault alongside the
// failWAL/failTruncate ones (the open fsync and the re-dirty write, or the
// cut's truncate and its zero-fill), which the single-shot knobs cannot arm
// together.
type writeErrFS struct {
	*diskFS
	// arm points at the caller's armed write fault. The pointer itself
	// stays set for the double's life; what changes is *arm: the WriteAt
	// it picks sets it to nil, so the fault fires once.
	arm *func(p []byte, off int64) bool
}

func (w writeErrFS) OpenFile(path string, flag int) (walFile, error) {
	f, err := w.diskFS.OpenFile(path, flag)
	if err != nil {
		return nil, err
	}
	return writeErrFile{f, w.arm}, nil
}

// writeErrFile wraps the walFile the wrapped fs handed out and fails the
// one WriteAt its arm picks with EIO, without the write reaching the disk.
type writeErrFile struct {
	walFile
	// arm points at the caller's armed write fault, the same *func the
	// writeErrFS that made this file handed out; the WriteAt it picks
	// clears *arm, so the fault fires once and every later write passes
	// through to the wrapped file.
	arm *func(p []byte, off int64) bool
}

func (f writeErrFile) WriteAt(p []byte, off int64) (int, error) {
	if *f.arm != nil && (*f.arm)(p, off) {
		*f.arm = nil
		return 0, syscall.EIO
	}
	return f.walFile.WriteAt(p, off)
}

func splitPath(p string) []string {
	var out []string
	for _, c := range strings.Split(p, "/") {
		if c != "" {
			out = append(out, c)
		}
	}
	return out
}

// wantState checks that s holds logs 1..last at term 1 and CurrentTerm term.
func wantState(t *testing.T, s *Store, last, term uint64) {
	t.Helper()
	if first, l := idx(s); last > 0 && (first != 1 || l != last) {
		t.Fatalf("first/last %d/%d after power loss, want 1/%d (%s)", first, l, last, s.Recovered)
	}
	for i := uint64(1); i <= last; i++ {
		var l raft.Log
		if err := s.GetLog(i, &l); err != nil || l.Term != 1 {
			t.Fatalf("entry %d lost: %v (%s)", i, err, s.Recovered)
		}
	}
	if v, _ := s.GetUint64([]byte("CurrentTerm")); v != term {
		t.Fatalf("CurrentTerm %d after power loss, want %d (%s)", v, term, s.Recovered)
	}
}

// TestFailedDirSyncThenRestartSurvivesPowerLoss is etcdraft-full seed 36690
// (2026-11-04): the first open's directory fsync fails with EIO and the
// node exits. The restarted node finds the WAL (its name is in the page
// cache), so a store that fsyncs the directory only after it creates the
// file never makes the name durable; it acknowledges writes, a power loss
// drops the name, and the node comes back with no log and no term.
func TestFailedDirSyncThenRestartSurvivesPowerLoss(t *testing.T) {
	for _, failing := range []string{"/data/etcd", "/data", "/"} {
		t.Run(failing, func(t *testing.T) {
			d := newDiskFS(t)
			d.failDirSync = func(dir string) bool { return dir == failing }
			if s, err := open(d, "/data/etcd", Options{}); !errors.Is(err, syscall.EIO) {
				t.Fatalf("open with a failing fsync of %s: store %v, err %v, want EIO", failing, s, err)
			}
			d.failDirSync = nil // the disk works again; the process restarts
			s := d.open("/data/etcd")
			for i := uint64(1); i <= 3; i++ {
				if err := s.StoreLogs([]*raft.Log{entry(i, 1)}); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.SetUint64([]byte("CurrentTerm"), 4); err != nil {
				t.Fatal(err)
			}
			d.powerLoss(s)
			s = d.open("/data/etcd")
			defer s.Close()
			wantState(t, s, 3, 4)
		})
	}
}

// fsyncErrModels are the disk's failed-fsync models: posix (a failed fsync
// leaves the data dirty, so a retry persists it; the disk labels that
// strict, non-Linux) and linux (ext4/XFS/btrfs fsyncgate: the failed
// writeback is marked clean, so a retry returns OK and persists the size
// with zeros over it; btrfs is an alias of linux).
var fsyncErrModels = []disk.FsyncErrMode{disk.FsyncErrPosix, disk.FsyncErrLinux}

// TestFailedAppendNotServedAfterRestart is review 592's scenario on #342:
// entry 1 is stored, the fsync (or the write) of entry 2 fails with EIO and
// the store goes fail-stop, the process restarts without a power loss, then
// the power is lost. Under the linux model the failed writeback is clean in
// the page cache, so the open-time fsync persists nothing of it: a store
// that replays it serves entry 2 and loses it at the power loss. The store
// must not serve it after the restart, and an entry acknowledged after the
// restart must survive the next power loss.
func TestFailedAppendNotServedAfterRestart(t *testing.T) {
	for _, m := range fsyncErrModels {
		for _, op := range []string{"fsync", "write"} {
			t.Run(m.String()+"/"+op, func(t *testing.T) {
				d := newDiskFSMode(t, m)
				s := d.open("/data")
				if err := s.StoreLogs([]*raft.Log{entry(1, 1)}); err != nil {
					t.Fatal(err)
				}
				d.failWAL = op
				if err := s.StoreLogs([]*raft.Log{entry(2, 1)}); !errors.Is(err, ErrFailStop) || !errors.Is(err, syscall.EIO) {
					t.Fatalf("append with a failing %s: %v, want ErrFailStop wrapping EIO", op, err)
				}
				if d.failWAL != "" {
					t.Fatalf("the %s fault never fired", op)
				}
				s.Close()
				s = d.open("/data") // restart, no power loss
				_, served := idx(s)
				if served != 1 {
					t.Errorf("restart serves last=%d, want 1: the record whose %s failed is replayed (%s)", served, op, s.Recovered)
				}
				d.powerLoss(s)
				s = d.open("/data")
				if _, last := idx(s); last < served {
					t.Fatalf("served last=%d after the restart, then lost it at the power loss: last=%d (%s)", served, last, s.Recovered)
				} else if last != 1 {
					t.Fatalf("after the power loss last=%d, want 1 (%s)", last, s.Recovered)
				}
				// Entry 2 again, at a new term: acknowledged, so durable.
				if err := s.StoreLogs([]*raft.Log{entry(2, 2)}); err != nil {
					t.Fatal(err)
				}
				d.powerLoss(s)
				s = d.open("/data")
				defer s.Close()
				var l raft.Log
				if err := s.GetLog(2, &l); err != nil || l.Term != 2 {
					t.Fatalf("acknowledged entry 2 lost: %v %+v (%s)", err, l, s.Recovered)
				}
			})
		}
	}
}

// TestRestartAfterUnsyncedRecordSurvivesPowerLoss: a record is written and
// the process stops before its fsync runs (no fsync failed). The restart
// replays the record from the page cache, so raft treats it as stored (it
// will, say, ack an AppendEntries for it without a new write). Its pages are
// still dirty, so Open's WAL fsync makes it durable before serving it.
func TestRestartAfterUnsyncedRecordSurvivesPowerLoss(t *testing.T) {
	for _, m := range fsyncErrModels {
		t.Run(m.String(), func(t *testing.T) {
			d := newDiskFSMode(t, m)
			s := d.open("/data")
			if err := s.StoreLogs([]*raft.Log{entry(1, 1)}); err != nil {
				t.Fatal(err)
			}
			if _, err := s.f.WriteAt(frame(encodeLogs([]*raft.Log{entry(2, 1)})), s.size); err != nil {
				t.Fatal(err)
			}
			s.Close() // the process stops before the fsync
			s = d.open("/data")
			if _, last := idx(s); last != 2 {
				t.Fatalf("restart replayed last=%d, want 2 (the record is in the page cache)", last)
			}
			d.powerLoss(s)
			s = d.open("/data")
			defer s.Close()
			wantState(t, s, 2, 0)
		})
	}
}

// TestCompactionThenPowerLoss: appends after a compaction go to the renamed
// file, so the rename must be durable before the store acknowledges them.
func TestCompactionThenPowerLoss(t *testing.T) {
	d := newDiskFS(t)
	s := d.open("/data")
	syncs := len(d.dirSyncs)
	var n uint64
	for n = 1; len(d.dirSyncs) == syncs || n < 5; n++ {
		if n > 1000 {
			t.Fatal("compaction never ran")
		}
		if err := s.StoreLogs([]*raft.Log{entry(n, 1)}); err != nil {
			t.Fatal(err)
		}
	}
	for end := n + 10; n < end; n++ { // no log is deleted, so each of these compacts again
		if err := s.StoreLogs([]*raft.Log{entry(n, 1)}); err != nil {
			t.Fatal(err)
		}
	}
	d.powerLoss(s)
	s = d.open("/data")
	defer s.Close()
	wantState(t, s, n-1, 0)
}

// TestOpenSyncsWALThenEveryAncestor: on a fresh open, the WAL is fsynced and
// then every directory from the store's up to the root, deepest first. The
// sim's disk commits the whole namespace journal on any directory fsync, so
// the power-loss tests above cannot see a missing ancestor; Linux file
// systems without one shared journal can.
func TestOpenSyncsWALThenEveryAncestor(t *testing.T) {
	for _, reopen := range []bool{false, true} {
		d := newDiskFS(t)
		if reopen {
			d.open("/a/b/c").Close()
		}
		d.dirSyncs, d.walSyncs = nil, 0
		var order []string
		d.failDirSync = func(dir string) bool {
			if d.walSyncs != 1 {
				t.Errorf("reopen=%v: directory %s fsynced after %d WAL fsyncs, want 1", reopen, dir, d.walSyncs)
			}
			order = append(order, dir)
			return false
		}
		d.open("/a/b/c").Close()
		if want := []string{"/a/b/c", "/a/b", "/a", "/"}; !slices.Equal(d.dirSyncs, want) || !slices.Equal(order, want) {
			t.Errorf("reopen=%v: directory fsyncs %q, want %q", reopen, d.dirSyncs, want)
		}
	}
}

// TestNoDirSyncLosesTheWAL: the planted NoDirSync bug still loses the store
// on a power loss, so the calibration runs keep their signal.
func TestNoDirSyncLosesTheWAL(t *testing.T) {
	d := newDiskFS(t)
	s, err := open(d, "/data", Options{NoDirSync: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.StoreLogs([]*raft.Log{entry(1, 1)}); err != nil {
		t.Fatal(err)
	}
	d.powerLoss(s)
	s = d.open("/data")
	defer s.Close()
	if _, last := idx(s); last != 0 {
		t.Fatalf("NoDirSync store kept last=%d over a power loss, want the WAL lost", last)
	}
}

// TestOpenFsyncFailureThenRestartSurvivesPowerLoss is the open path's own
// fsync gap: a record is written, the process stops before its fsync runs,
// and the restart's own Open fsync of the WAL fails with EIO. Under the
// linux model the failed writeback is clean, so on a store that only
// returns the error the NEXT open replays the record from the cache while
// nothing ever made it durable: a power loss then drops a record the node
// had served. The failed Open must re-dirty the tail (write the bytes it
// read back), so the next Open's fsync persists them and the served record
// survives the power loss.
func TestOpenFsyncFailureThenRestartSurvivesPowerLoss(t *testing.T) {
	for _, m := range fsyncErrModels {
		t.Run(m.String(), func(t *testing.T) {
			d := newDiskFSMode(t, m)
			s := d.open("/data")
			if err := s.StoreLogs([]*raft.Log{entry(1, 1)}); err != nil {
				t.Fatal(err)
			}
			if _, err := s.f.WriteAt(frame(encodeLogs([]*raft.Log{entry(2, 1)})), s.size); err != nil {
				t.Fatal(err)
			}
			s.Close() // the process stops before the fsync
			d.failWAL = "fsync"
			if s, err := open(d, "/data", Options{}); !errors.Is(err, syscall.EIO) {
				t.Fatalf("open with a failing WAL fsync: store %v, err %v, want EIO", s, err)
			}
			if d.failWAL != "" {
				t.Fatal("the fsync fault never fired")
			}
			if d.openFiles != 0 {
				t.Errorf("the failed open leaked %d open files", d.openFiles)
			}
			s = d.open("/data") // the process restarts; the disk works again
			if _, last := idx(s); last != 2 {
				t.Fatalf("restart replayed last=%d, want 2 (the record is in the page cache)", last)
			}
			d.powerLoss(s)
			s = d.open("/data")
			defer s.Close()
			wantState(t, s, 2, 0)
		})
	}
}

// TestOpenFsyncFailureMultiPageWALSurvivesPowerLoss pins the extent of the
// re-dirty write: it must cover the whole WAL, not only its first page or
// all but its last byte. The durable prefix fills pages 0 and 1 (8192
// bytes) and the dirty tail starts on page 2; its frame is 4097 bytes, so
// the file is 12289 bytes and its last byte sits alone on page 3. The
// model's failed-fsync flush writes a page that holds a dirty sector
// whole, dropped bytes included (disk's persistDirty), so a re-dirty that
// writes anything less (the first page only, or all but the last byte)
// leaves a tail page clean under the linux model, the restart's fsync
// persists none of its bytes, and the power loss drops the record the
// restart had served.
func TestOpenFsyncFailureMultiPageWALSurvivesPowerLoss(t *testing.T) {
	const page = 4096
	for _, m := range fsyncErrModels {
		t.Run(m.String(), func(t *testing.T) {
			d := newDiskFSMode(t, m)
			openBig := func() *Store {
				s, err := open(d, "/data", Options{CompactAt: 1 << 20})
				if err != nil {
					t.Fatal(err)
				}
				return s
			}
			// The durable prefix: 85 entries in one record, the last entry's
			// Data padded so the WAL is exactly 8192 bytes (putBytes is
			// 4+len, so k Data bytes grow the frame by exactly k).
			logs := make([]*raft.Log, 0, 85)
			for i := uint64(1); i <= 85; i++ {
				logs = append(logs, entry(i, 1))
			}
			last := logs[len(logs)-1]
			last.Data = append(last.Data, make([]byte, 8192-len(frame(encodeLogs(logs))))...)
			s := openBig()
			if err := s.StoreLogs(logs); err != nil {
				t.Fatal(err)
			}
			// The dirty tail: entry 86, padded to a 4097-byte frame.
			tl := entry(86, 1)
			tl.Data = append(tl.Data, make([]byte, 4097-len(frame(encodeLogs([]*raft.Log{tl}))))...)
			tail := frame(encodeLogs([]*raft.Log{tl}))
			if s.size < page || s.size%page != 0 || (s.size+int64(len(tail)))%page != 1 {
				t.Fatalf("WAL geometry: durable prefix %d bytes, tail %d bytes", s.size, len(tail))
			}
			if _, err := s.f.WriteAt(tail, s.size); err != nil {
				t.Fatal(err)
			}
			s.Close() // the process stops before the fsync
			d.failWAL = "fsync"
			if _, err := open(d, "/data", Options{CompactAt: 1 << 20}); !errors.Is(err, syscall.EIO) {
				t.Fatalf("open with a failing WAL fsync: err %v, want EIO", err)
			}
			if d.failWAL != "" {
				t.Fatal("the fsync fault never fired")
			}
			s = openBig() // the process restarts; the disk works again
			if _, last := idx(s); last != 86 {
				t.Fatalf("restart replayed last=%d, want 86 (the tail is in the page cache)", last)
			}
			d.powerLoss(s)
			s = openBig()
			defer s.Close()
			wantState(t, s, 86, 0)
		})
	}
}

// TestFailedAppendWithFailedCutNotServedAfterRestart: the append's fsync (or
// write) fails and the cut's truncate fails with it, so the failed record's
// bytes stay in the page cache. On a store that only logs the failed
// truncate, a restart replays the record that was never made durable. The
// cut must instead overwrite the failed record's region with zeros, so
// replay stops at it and a later append at that offset is durable.
func TestFailedAppendWithFailedCutNotServedAfterRestart(t *testing.T) {
	for _, m := range fsyncErrModels {
		for _, op := range []string{"fsync", "write"} {
			t.Run(m.String()+"/"+op, func(t *testing.T) {
				d := newDiskFSMode(t, m)
				s := d.open("/data")
				if err := s.StoreLogs([]*raft.Log{entry(1, 1)}); err != nil {
					t.Fatal(err)
				}
				d.failWAL = op
				d.failTruncate = true
				if err := s.StoreLogs([]*raft.Log{entry(2, 1)}); !errors.Is(err, ErrFailStop) || !errors.Is(err, syscall.EIO) {
					t.Fatalf("append with a failing %s and a failing cut: %v, want ErrFailStop wrapping EIO", op, err)
				}
				if d.failWAL != "" || d.failTruncate {
					t.Fatalf("the %s or the truncate fault never fired (failWAL=%q failTruncate=%v)", op, d.failWAL, d.failTruncate)
				}
				s.Close()
				s = d.open("/data") // restart, no power loss
				if _, last := idx(s); last != 1 {
					t.Fatalf("restart serves last=%d, want 1: the record whose %s failed is replayed past a failed cut (%s)", last, op, s.Recovered)
				}
				d.powerLoss(s)
				s = d.open("/data")
				if _, last := idx(s); last != 1 {
					t.Fatalf("after the power loss last=%d, want 1 (%s)", last, s.Recovered)
				}
				// Entry 2 again, at a new term: acknowledged, so durable.
				if err := s.StoreLogs([]*raft.Log{entry(2, 2)}); err != nil {
					t.Fatal(err)
				}
				d.powerLoss(s)
				s = d.open("/data")
				defer s.Close()
				var l raft.Log
				if err := s.GetLog(2, &l); err != nil || l.Term != 2 {
					t.Fatalf("acknowledged entry 2 lost: %v %+v (%s)", err, l, s.Recovered)
				}
			})
		}
	}
}

// TestOpenFsyncAndRedirtyFailureServedByRestart pins a known, documented
// gap (Open's doc: "not covered"): when the open fsync fails AND the
// re-dirty write fails with it, the tail stays clean under the linux model
// and a later Open returns no error and serves a record that was never
// made durable; a power loss then drops it. Under posix the failed fsync
// leaves the tail dirty, so the restart's own fsync makes it durable: the
// record is still served, but it survives. The fail-stop is in memory
// only; a restart clears it.
func TestOpenFsyncAndRedirtyFailureServedByRestart(t *testing.T) {
	for _, m := range fsyncErrModels {
		t.Run(m.String(), func(t *testing.T) {
			d := newDiskFSMode(t, m)
			s := d.open("/data")
			if err := s.StoreLogs([]*raft.Log{entry(1, 1)}); err != nil {
				t.Fatal(err)
			}
			if _, err := s.f.WriteAt(frame(encodeLogs([]*raft.Log{entry(2, 1)})), s.size); err != nil {
				t.Fatal(err)
			}
			s.Close()
			arm := func(p []byte, off int64) bool { return off == 0 }
			w := writeErrFS{d, &arm}
			d.failWAL = "fsync"
			if _, err := open(w, "/data", Options{Logf: t.Logf}); !errors.Is(err, syscall.EIO) {
				t.Fatalf("open with a failing WAL fsync and re-dirty: err %v, want EIO", err)
			}
			if arm != nil || d.failWAL != "" {
				t.Fatal("the fsync or the write fault never fired")
			}
			// Today's outcome: the restart's Open returns no error and
			// serves the record the failed open never made durable.
			s = d.open("/data")
			if _, last := idx(s); last != 2 {
				t.Fatalf("restart replayed last=%d, want 2 (the tail is still in the page cache)", last)
			}
			d.powerLoss(s)
			s = d.open("/data")
			defer s.Close()
			want := uint64(1)
			if m == disk.FsyncErrPosix {
				want = 2 // the restart's own fsync made the still-dirty tail durable
			}
			if _, last := idx(s); last != want {
				t.Fatalf("after the power loss last=%d, want %d (%s; a known, documented gap under the linux model)", last, want, m)
			}
		})
	}
}

// TestFailedAppendWithFailedCutAndZeroFillServedByRestart pins a known,
// documented gap (cut's doc: "not covered"): the append's fsync fails, the
// cut's truncate fails and the zero-fill write fails with them, so the
// failed record's bytes stay in the page cache and a restart's Open
// returns no error and serves the record that was never acknowledged.
// Under the linux model a power loss then drops it; under posix the
// restart's own fsync makes it durable first. The fail-stop is in memory
// only; a restart clears it.
func TestFailedAppendWithFailedCutAndZeroFillServedByRestart(t *testing.T) {
	for _, m := range fsyncErrModels {
		t.Run(m.String(), func(t *testing.T) {
			d := newDiskFSMode(t, m)
			var arm func(p []byte, off int64) bool
			w := writeErrFS{d, &arm}
			s, err := open(w, "/data", Options{CompactAt: 2048, Logf: t.Logf})
			if err != nil {
				t.Fatal(err)
			}
			if err := s.StoreLogs([]*raft.Log{entry(1, 1)}); err != nil {
				t.Fatal(err)
			}
			arm = func(p []byte, off int64) bool { return allZero(p) }
			d.failWAL, d.failTruncate = "fsync", true
			if err := s.StoreLogs([]*raft.Log{entry(2, 1)}); !errors.Is(err, ErrFailStop) || !errors.Is(err, syscall.EIO) {
				t.Fatalf("append with a failing fsync, truncate and zero-fill: %v, want ErrFailStop wrapping EIO", err)
			}
			if arm != nil || d.failWAL != "" || d.failTruncate {
				t.Fatal("the fsync, truncate or zero-fill fault never fired")
			}
			s.Close()
			// Today's outcome: the restart's Open returns no error and
			// serves the record whose fsync, cut and zero-fill all failed.
			s = d.open("/data")
			if _, last := idx(s); last != 2 {
				t.Fatalf("restart serves last=%d, want 2: the record is still in the page cache (%s)", last, s.Recovered)
			}
			d.powerLoss(s)
			s = d.open("/data")
			defer s.Close()
			want := uint64(1)
			if m == disk.FsyncErrPosix {
				want = 2 // the restart's own fsync made the still-dirty record durable
			}
			if _, last := idx(s); last != want {
				t.Fatalf("after the power loss last=%d, want %d (%s; a known, documented gap under the linux model)", last, want, m)
			}
		})
	}
}

// TestOpenClosesTheFileOnEveryErrorPath: every error return out of Open
// closes the WAL file it opened; a leaked handle pins the file (and one of
// the guest's file descriptors on the sim) until the process exits.
func TestOpenClosesTheFileOnEveryErrorPath(t *testing.T) {
	// writeTornTail leaves a WAL holding entry 1 and a 10-byte torn frame.
	writeTornTail := func(d *diskFS) {
		s := d.open("/data")
		if err := s.StoreLogs([]*raft.Log{entry(1, 1)}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.f.WriteAt(frame(encodeLogs([]*raft.Log{entry(2, 1)}))[:10], s.size); err != nil {
			t.Fatal(err)
		}
		s.Close()
	}
	for _, tc := range []struct {
		name  string
		setup func(d *diskFS)
		opt   Options
	}{
		{"open fsync", func(d *diskFS) {
			d.open("/data").Close()
			d.failWAL = "fsync"
		}, Options{}},
		{"dir fsync", func(d *diskFS) {
			d.open("/data").Close()
			d.failDirSync = func(string) bool { return true }
		}, Options{}},
		{"read", func(d *diskFS) {
			s := d.open("/data")
			if err := s.StoreLogs([]*raft.Log{entry(1, 1)}); err != nil {
				t.Fatal(err)
			}
			d.powerLoss(s) // the page cache is gone, so the read reaches the disk
			d.failWAL = "read"
		}, Options{}},
		{"torn tail truncate", func(d *diskFS) {
			writeTornTail(d)
			d.failTruncate = true
		}, Options{}},
		{"torn tail fsync", func(d *diskFS) {
			writeTornTail(d)
			d.failWAL = "fsync"
		}, Options{NoSync: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newDiskFS(t)
			before := d.openFiles
			tc.setup(d)
			if _, err := open(d, "/data", tc.opt); !errors.Is(err, syscall.EIO) {
				t.Fatalf("open on the %s error path: err %v, want EIO", tc.name, err)
			}
			if got := d.openFiles - before; got != 0 {
				t.Errorf("the %s error path leaves %d open files behind, want 0", tc.name, got)
			}
		})
	}
}

// TestDiskFileClosedFailsEveryWritePath: Close invalidates the double's
// handle the way the real *os.File's does, so a write, sync or truncate
// through a closed handle fails with os.ErrClosed in a *fs.PathError
// instead of reaching the disk.
func TestDiskFileClosedFailsEveryWritePath(t *testing.T) {
	for _, tc := range []struct {
		name string
		op   string // the PathError's Op
		call func(f walFile) error
	}{
		{"write after Close", "write", func(f walFile) error {
			_, err := f.WriteAt([]byte("x"), 0)
			return err
		}},
		{"sync after Close", "fsync", func(f walFile) error { return f.Sync() }},
		{"truncate after Close", "truncate", func(f walFile) error { return f.Truncate(0) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newDiskFS(t)
			if err := d.MkdirAll("/data"); err != nil {
				t.Fatal(err)
			}
			f, err := d.OpenFile("/data/wal", os.O_RDWR|os.O_CREATE)
			if err != nil {
				t.Fatal(err)
			}
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}
			var pe *fs.PathError
			if err := tc.call(f); !errors.Is(err, os.ErrClosed) || !errors.As(err, &pe) || pe.Op != tc.op || pe.Path != "/data/wal" {
				t.Fatalf("%s: %v, want os.ErrClosed in a *fs.PathError with Op %q and Path %q", tc.name, err, tc.op, "/data/wal")
			}
			if got := d.size(t, "/data/wal"); got != 0 {
				t.Fatalf("%s reached the disk: the file is %d bytes, want 0", tc.name, got)
			}
		})
	}
}
