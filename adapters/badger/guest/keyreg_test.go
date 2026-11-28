package main

// The stand-in's open attempt (native, no host): an EIO on the KEYREGISTRY
// fsync fails the attempt, its never-durable registry removed and its database
// closed, and the open retry succeeds on a fresh one; every other failing
// return after badger.Open closes that attempt's database too. The injected
// fsync goes through server.fsync. Natively badger holds its directory lock,
// so a database an attempt leaves open makes the next badger.Open on the
// directory fail ("Cannot acquire directory lock"): that is the check that
// the attempt closed it.

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"slices"
	"syscall"
	"testing"

	"github.com/dgraph-io/badger/v4"
)

func newTestServer(t *testing.T, fsync func(dir, name string) error) *server {
	return &server{sync: true, mem: 1 << 20, dir: t.TempDir(), fsync: fsync}
}

// wantClosed: the failed open left no database open on s.dir and set no s.db.
func wantClosed(t *testing.T, s *server) {
	t.Helper()
	if s.db != nil {
		t.Errorf("s.db is set after a failed open")
	}
	db, err := badger.Open(badger.DefaultOptions(s.dir).WithLogger(nil))
	if err != nil {
		t.Fatalf("the failed attempt left its database open: %v", err)
	}
	db.Close()
}

// The first attempt fails on the KEYREGISTRY fsync; the retry must open on a
// fresh registry, with the first attempt's database closed and its registry
// gone. The injection also zeroes the file, which is what -fsyncerr linux
// leaves behind, so a registry that survives its attempt reads as lost.
func TestOpenKeyRegistryEIORetryFresh(t *testing.T) {
	calls := 0
	s := newTestServer(t, func(d, name string) error {
		if name != keyRegistryFile {
			return syncFile(d, name)
		}
		calls++
		b, err := os.ReadFile(d + "/" + name)
		if err != nil || len(b) == 0 {
			t.Fatalf("KEYREGISTRY at try %d: %v, %d bytes", calls, err, len(b))
		}
		if calls > 1 {
			if bytes.Equal(b, make([]byte, len(b))) {
				t.Errorf("the second attempt fsynced the zeroed registry: it was not removed")
			}
			return syncFile(d, name)
		}
		if err := os.WriteFile(d+"/"+name, make([]byte, len(b)), 0o644); err != nil {
			t.Fatal(err)
		}
		return fmt.Errorf("fsync %s: %w", name, syscall.EIO)
	})
	if err := s.open(); err != nil {
		t.Fatalf("the retry after the KEYREGISTRY EIO did not open: %v", err)
	}
	if calls != 2 {
		t.Fatalf("KEYREGISTRY fsynced %d times, want 2 attempts", calls)
	}
	b, err := os.ReadFile(s.dir + "/" + keyRegistryFile)
	if err != nil || len(b) == 0 || bytes.Equal(b, make([]byte, len(b))) {
		t.Errorf("no fresh KEYREGISTRY after the retry: %v, %d bytes", err, len(b))
	}
	if s.db == nil {
		t.Fatal("s.db not set by the attempt that succeeded")
	}
	if err := s.db.Close(); err != nil {
		t.Fatal(err)
	}
}

// Every attempt fails on the KEYREGISTRY fsync: the EIO of the last one comes
// back after openAttempts whole opens, no registry and no database are left.
func TestOpenKeyRegistryEIOExhausted(t *testing.T) {
	calls := 0
	s := newTestServer(t, func(d, name string) error {
		if name != keyRegistryFile {
			return syncFile(d, name)
		}
		calls++
		return fmt.Errorf("fsync %s: %w", name, syscall.EIO)
	})
	if err := s.open(); !isEIO(err) {
		t.Fatalf("got %v, want the EIO of the last attempt", err)
	}
	if calls != openAttempts {
		t.Errorf("KEYREGISTRY fsynced %d times, want %d whole-open attempts", calls, openAttempts)
	}
	if _, serr := os.Stat(s.dir + "/" + keyRegistryFile); !os.IsNotExist(serr) {
		t.Errorf("KEYREGISTRY still present after every attempt failed: %v", serr)
	}
	wantClosed(t, s)
}

// Any other error of the KEYREGISTRY fsync is no injected EIO: it ends the
// start on the first try, the registry stays (badger's own file, not the
// never-durable write of an EIO) and the database is closed.
func TestOpenKeyRegistryOtherError(t *testing.T) {
	calls := 0
	s := newTestServer(t, func(d, name string) error {
		if name != keyRegistryFile {
			return syncFile(d, name)
		}
		calls++
		return fmt.Errorf("fsync %s: %w", name, syscall.EBADF)
	})
	if err := s.open(); !errors.Is(err, syscall.EBADF) {
		t.Fatalf("got %v, want the EBADF on the first try", err)
	}
	if calls != 1 {
		t.Errorf("KEYREGISTRY fsynced %d times, want 1 (no retry of a non-EIO)", calls)
	}
	if _, serr := os.Stat(s.dir + "/" + keyRegistryFile); serr != nil {
		t.Errorf("KEYREGISTRY removed on a non-EIO error: %v", serr)
	}
	wantClosed(t, s)
}

// An EIO on another file that its in-place retry cannot get past ends the
// start as before the KEYREGISTRY case existed: openAttempts tries of that
// fsync in one attempt (no whole-open retry), the EIO returned, the
// database closed. 000001.vlog sorts first in the listing, so the walk never
// reaches KEYREGISTRY.
func TestOpenStandInExhaustedClosesDB(t *testing.T) {
	var names []string
	s := newTestServer(t, func(d, name string) error {
		names = append(names, name)
		if name == "000001.vlog" {
			return fmt.Errorf("fsync %s: %w", name, syscall.EIO)
		}
		return syncFile(d, name)
	})
	if err := s.open(); !isEIO(err) {
		t.Fatalf("got %v, want the EIO of the exhausted in-place retry", err)
	}
	want := slices.Repeat([]string{"000001.vlog"}, openAttempts)
	if !slices.Equal(names, want) {
		t.Errorf("fsynced %v, want %v (one attempt, in-place tries only)", names, want)
	}
	if _, serr := os.Stat(s.dir + "/" + keyRegistryFile); serr != nil {
		t.Errorf("KEYREGISTRY removed though its fsync never ran: %v", serr)
	}
	wantClosed(t, s)
}

// The walk order the cases above rely on: every file once, in name order,
// KEYREGISTRY after 000001.vlog and DISCARD.
func TestOpenStandInOrder(t *testing.T) {
	var names []string
	s := newTestServer(t, func(d, name string) error {
		names = append(names, name)
		return syncFile(d, name)
	})
	if err := s.open(); err != nil {
		t.Fatal(err)
	}
	defer s.db.Close()
	if !slices.IsSorted(names) || len(slices.Compact(slices.Clone(names))) != len(names) {
		t.Errorf("stand-in fsyncs %v: want each file once, in name order", names)
	}
	k := slices.Index(names, keyRegistryFile)
	if k < 0 || k < slices.Index(names, "000001.vlog") || k < slices.Index(names, "DISCARD") || slices.Index(names, "DISCARD") < 0 {
		t.Errorf("stand-in fsyncs %v: want KEYREGISTRY after 000001.vlog and DISCARD", names)
	}
}
