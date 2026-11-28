package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"

	"github.com/hashicorp/raft"
)

// faultFS is fsys on the real file system with one-shot injected failures on
// the compaction's tmp file ("wal.tmp") and open/close accounting: the
// compaction cleanup tests use it to fail one tmp-file op (including the
// cleanup's close of the tmp file and its remove of it) and to check that
// every file the store opened is closed again. MkdirAll and SyncDir are the
// real ones (embedded osFS).
type faultFS struct {
	osFS
	fails  map[string]error // op ("writeat", "sync", "rename", "remove", "close") -> error; the op fails once, then works
	opens  int              // count of successful OpenFile calls
	closes int              // count of countedFile Close calls
	fired  map[string]int   // op -> how many times its armed fault actually fired; lazily created, read as 0 on a nil map
	logged []string         // every Logf line; the cleanup's best-effort errors land here
}

// fail returns the armed error for op and disarms it; nil = let the op run.
// A draw that returns an error is counted in fired, so a test can tell an
// injected op the store never called from one that failed as armed.
func (f *faultFS) fail(op string) error {
	err := f.fails[op]
	if err != nil {
		if f.fired == nil {
			f.fired = map[string]int{}
		}
		f.fired[op]++
	}
	delete(f.fails, op)
	return err
}

func (f *faultFS) Rename(from, to string) error {
	if filepath.Base(from) == "wal.tmp" {
		if err := f.fail("rename"); err != nil {
			return err
		}
	}
	return f.osFS.Rename(from, to)
}

func (f *faultFS) Remove(path string) error {
	if filepath.Base(path) == "wal.tmp" {
		if err := f.fail("remove"); err != nil {
			return err
		}
	}
	return f.osFS.Remove(path)
}

func (f *faultFS) OpenFile(path string, flag int) (walFile, error) {
	g, err := f.osFS.OpenFile(path, flag)
	if err != nil {
		return nil, err
	}
	f.opens++
	return &countedFile{fs: f, g: g, tmp: filepath.Base(path) == "wal.tmp"}, nil
}

// countedFile is a walFile on the real file that counts its Close and fails
// one WriteAt, Sync or Close when it is the compaction's tmp file.
type countedFile struct {
	fs  *faultFS // the double counting the Close
	g   walFile  // the wrapped real file
	tmp bool     // the file was opened as "wal.tmp"
}

func (c *countedFile) Read(p []byte) (int, error) { return c.g.Read(p) }

func (c *countedFile) ReadAt(p []byte, off int64) (int, error) { return c.g.ReadAt(p, off) }

func (c *countedFile) Truncate(size int64) error { return c.g.Truncate(size) }

func (c *countedFile) WriteAt(p []byte, off int64) (int, error) {
	if c.tmp {
		if err := c.fs.fail("writeat"); err != nil {
			return 0, err
		}
	}
	return c.g.WriteAt(p, off)
}

func (c *countedFile) Sync() error {
	if c.tmp {
		if err := c.fs.fail("sync"); err != nil {
			return err
		}
	}
	return c.g.Sync()
}

func (c *countedFile) Close() error {
	c.fs.closes++
	if c.tmp {
		// The fault replaces the close (like the WriteAt and Sync faults
		// replace their ops), so the real file stays open in the test
		// process; closes still counts the call the store made.
		if err := c.fs.fail("close"); err != nil {
			return err
		}
	}
	return c.g.Close()
}

// compactUntilFail appends entries until a compaction fails on the armed
// fault and returns the index of the append whose compaction failed. That
// append itself was durable before the rewrite began (see the package
// comment), so it must be served and replayed even though it errored.
func compactUntilFail(t *testing.T, s *Store) uint64 {
	t.Helper()
	for i := uint64(1); i < 500; i++ {
		switch err := s.StoreLogs([]*raft.Log{entry(i, 1)}); {
		case err == nil:
		case errors.Is(err, syscall.EIO) && !errors.Is(err, ErrFailStop):
			return i
		default:
			t.Fatalf("append %d: err %v, want the injected tmp-file error", i, err)
		}
	}
	t.Fatal("compaction never ran")
	return 0
}

// TestCompactionFailureClosesAndRemovesTmp: each failure before the
// compaction's rename (the tmp file's WriteAt, its fsync, the rename itself)
// returns the error, closes the tmp file, removes wal.tmp and leaves a
// working store: the append that triggered the compaction was already
// durable, so it is served and replays, the next append succeeds (and
// retries the compaction), and every file the store opened is closed again.
func TestCompactionFailureClosesAndRemovesTmp(t *testing.T) {
	for _, op := range []string{"writeat", "sync", "rename"} {
		t.Run(op, func(t *testing.T) {
			dir := t.TempDir()
			ffs := &faultFS{fails: map[string]error{op: syscall.EIO}}
			s, err := open(ffs, dir, Options{CompactAt: 1024})
			if err != nil {
				t.Fatal(err)
			}
			failedAt := compactUntilFail(t, s)
			if _, err := os.Stat(filepath.Join(dir, "wal.tmp")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("wal.tmp after the failed %s: stat err %v, want not exist", op, err)
			}
			// The store still works: the triggering append is served, and a
			// later append succeeds and retries the compaction.
			var l raft.Log
			if err := s.GetLog(failedAt, &l); err != nil || l.Term != 1 {
				t.Fatalf("the append that triggered the compaction: %v %+v", err, l)
			}
			if err := s.StoreLogs([]*raft.Log{entry(failedAt+1, 1)}); err != nil {
				t.Fatalf("append after the failed compaction: %v", err)
			}
			s.Close()
			if ffs.opens != ffs.closes {
				t.Fatalf("%d files opened, %d closed: the failed compaction leaked a handle", ffs.opens, ffs.closes)
			}
			s2 := mustOpen(t, dir)
			defer s2.Close()
			if first, last := idx(s2); first != 1 || last != failedAt+1 {
				t.Fatalf("first/last %d/%d after the reopen, want 1/%d (%s)", first, last, failedAt+1, s2.Recovered)
			}
			if err := s2.GetLog(failedAt, &l); err != nil || string(l.Data) != fmt.Sprint("d", failedAt) {
				t.Fatalf("reopen: log %d: %v %+v (%s)", failedAt, err, l, s2.Recovered)
			}
		})
	}
}

// TestCompactionRemoveFailureDoesNotMask: when the cleanup's remove of
// wal.tmp fails too, the returned error is still the compaction's own error
// (the remove error is only logged), the store still works, and the stray
// wal.tmp is reclaimed by the next compaction's O_TRUNC + rename.
func TestCompactionRemoveFailureDoesNotMask(t *testing.T) {
	dir := t.TempDir()
	ffs := &faultFS{fails: map[string]error{"sync": syscall.EIO, "remove": syscall.EACCES}}
	s, err := open(ffs, dir, Options{CompactAt: 1024, Logf: func(f string, a ...any) {
		ffs.logged = append(ffs.logged, fmt.Sprintf(f, a...))
	}})
	if err != nil {
		t.Fatal(err)
	}
	failedAt := compactUntilFail(t, s) // the tmp-file fsync fails; the remove fails with EACCES
	if _, err := os.Stat(filepath.Join(dir, "wal.tmp")); err != nil {
		t.Fatalf("wal.tmp after the failed remove: %v, want the stray file", err)
	}
	want := fmt.Sprintf("store: remove of %s after the failed compaction: %v", filepath.Join(dir, "wal.tmp"), syscall.EACCES)
	if len(ffs.logged) != 1 || ffs.logged[0] != want {
		t.Fatalf("cleanup logged %q, want [%q]", ffs.logged, want)
	}
	// The store still works and the next compaction reclaims the stray.
	if err := s.StoreLogs([]*raft.Log{entry(failedAt+1, 1)}); err != nil {
		t.Fatalf("append after the failed compaction and remove: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "wal.tmp")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("wal.tmp after the retried compaction: stat err %v, want not exist", err)
	}
	s.Close()
	if ffs.opens != ffs.closes {
		t.Fatalf("%d files opened, %d closed: the failed compaction leaked a handle", ffs.opens, ffs.closes)
	}
	s2 := mustOpen(t, dir)
	defer s2.Close()
	if first, last := idx(s2); first != 1 || last != failedAt+1 {
		t.Fatalf("first/last %d/%d after the reopen, want 1/%d (%s)", first, last, failedAt+1, s2.Recovered)
	}
}

// TestCompactionCleanupErrorsAreBestEffort: every cleanup failure abortCompact
// can hit (the tmp file's Close, the remove of wal.tmp, both) stays best
// effort at both Logf settings. The append returns the compaction's own
// injected error — the close and remove faults are EACCES, so a returned
// EACCES fails the helper — nothing panics with a nil Logf, wal.tmp is gone
// whenever the remove did not fail, each cleanup failure logs exactly one
// line when Logf is set (nothing when it is nil), every injected fault really
// fired, and the store keeps running on the old WAL and reclaims a stray
// wal.tmp on the retried compaction.
func TestCompactionCleanupErrorsAreBestEffort(t *testing.T) {
	for _, op := range []string{"close", "remove", "both"} {
		for _, withLogf := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/logf=%t", op, withLogf), func(t *testing.T) {
				dir := t.TempDir()
				tmp := filepath.Join(dir, "wal.tmp")
				// writeat is the compaction's own error; the cleanup faults are
				// EACCES, so a returned EACCES can never pass for it.
				fails := map[string]error{"writeat": syscall.EIO}
				if op != "remove" { // "close" and "both"
					fails["close"] = syscall.EACCES
				}
				if op != "close" { // "remove" and "both"
					fails["remove"] = syscall.EACCES
				}
				ffs := &faultFS{fails: fails}
				opt := Options{CompactAt: 1024}
				if withLogf {
					opt.Logf = func(f string, a ...any) {
						ffs.logged = append(ffs.logged, fmt.Sprintf(f, a...))
					}
				}
				s, err := open(ffs, dir, opt)
				if err != nil {
					t.Fatal(err)
				}
				// The tmp WriteAt fails the compaction with EIO; the helper
				// fails the test if the append returned anything else, so a
				// cleanup error (EACCES) that replaced it would show here.
				failedAt := compactUntilFail(t, s)

				// wal.tmp is gone unless the remove itself failed.
				_, statErr := os.Stat(tmp)
				if op == "remove" || op == "both" {
					if statErr != nil {
						t.Fatalf("wal.tmp after the failed remove: %v, want the stray file", statErr)
					}
				} else if !errors.Is(statErr, os.ErrNotExist) {
					t.Fatalf("wal.tmp after the failed compaction: stat err %v, want not exist", statErr)
				}

				// Each armed fault fired exactly once: a fault the cleanup
				// never drew proves nothing about the branch it guards.
				for _, fop := range []string{"close", "remove"} {
					want := 0
					if op == "both" || op == fop {
						want = 1
					}
					if got := ffs.fired[fop]; got != want {
						t.Fatalf("%s fault fired %d times, want %d", fop, got, want)
					}
				}

				// Each cleanup failure logs exactly one line, in abortCompact's
				// order (close, then remove); a nil Logf logs nothing.
				var want []string
				if withLogf {
					if op != "remove" {
						want = append(want, fmt.Sprintf("store: close of %s after the failed compaction: %v", tmp, syscall.EACCES))
					}
					if op != "close" {
						want = append(want, fmt.Sprintf("store: remove of %s after the failed compaction: %v", tmp, syscall.EACCES))
					}
				}
				if !slices.Equal(ffs.logged, want) {
					t.Fatalf("cleanup logged %q, want %q", ffs.logged, want)
				}

				// The store keeps running on the old WAL: the triggering
				// append is served, and the next append succeeds and retries
				// the compaction, reclaiming a stray wal.tmp.
				var l raft.Log
				if err := s.GetLog(failedAt, &l); err != nil || l.Term != 1 {
					t.Fatalf("the append that triggered the compaction: %v %+v", err, l)
				}
				if err := s.StoreLogs([]*raft.Log{entry(failedAt+1, 1)}); err != nil {
					t.Fatalf("append after the failed compaction: %v", err)
				}
				if _, err := os.Stat(tmp); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("wal.tmp after the retried compaction: stat err %v, want not exist", err)
				}
				s.Close()
				if ffs.opens != ffs.closes {
					t.Fatalf("%d files opened, %d closed: the failed compaction leaked a handle", ffs.opens, ffs.closes)
				}
			})
		}
	}
}
