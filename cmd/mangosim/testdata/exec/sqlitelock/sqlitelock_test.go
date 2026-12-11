// Package sqlitelock is the mangosim exec fixture for the go-sqlite3
// file-locking hint (exec_sqlitelock_test.go). Built for wasip1 without
// -tags sqlite3_dotlk, the driver's vfs/lock_other.go fails the first lock of
// every file database with "sqlite3: disk I/O error"; with the tag, the same
// tests pass. An in-memory database and a ?nolock database never lock and
// pass in both builds. Built for wasip1 only.
package sqlitelock

import (
	"net/url"
	"path/filepath"
	"testing"

	"github.com/ncruces/go-sqlite3"
)

// fileDB opens a database file in a directory of the test's own.
func fileDB(t *testing.T) *sqlite3.Conn {
	t.Helper()
	conn, err := sqlite3.Open(filepath.Join(t.TempDir(), "db.sqlite"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

// journalMode returns the connection's journal mode.
func journalMode(t *testing.T, conn *sqlite3.Conn) string {
	t.Helper()
	stmt, _, err := conn.Prepare("PRAGMA journal_mode")
	if err != nil {
		t.Fatalf("prepare journal_mode: %v", err)
	}
	defer stmt.Close()
	if !stmt.Step() {
		t.Fatalf("step journal_mode: %v", stmt.Err())
	}
	return stmt.ColumnText(0)
}

// TestFileDefaultJournal writes to a file database in the default rollback
// journal mode: the first statement takes a shared lock.
func TestFileDefaultJournal(t *testing.T) {
	if err := fileDB(t).Exec("CREATE TABLE t(x)"); err != nil {
		t.Fatalf("create table: %v", err)
	}
}

// TestFileWAL switches a file database to WAL: the PRAGMA takes a lock first.
func TestFileWAL(t *testing.T) {
	conn := fileDB(t)
	if err := conn.Exec("PRAGMA journal_mode=wal"); err != nil {
		t.Fatalf("pragma wal: %v", err)
	}
	if got := journalMode(t, conn); got != "wal" {
		t.Fatalf("journal_mode = %q, want wal", got)
	}
}

// TestFileWALExclusive switches a file database to WAL under
// locking_mode=EXCLUSIVE, the mode a platform without shared memory is told
// to use. Setting the mode takes no lock; the next statement takes one.
func TestFileWALExclusive(t *testing.T) {
	conn := fileDB(t)
	if err := conn.Exec("PRAGMA locking_mode=EXCLUSIVE"); err != nil {
		t.Fatalf("pragma locking_mode: %v", err)
	}
	if err := conn.Exec("PRAGMA journal_mode=wal"); err != nil {
		t.Fatalf("pragma wal: %v", err)
	}
	if got := journalMode(t, conn); got != "wal" {
		t.Fatalf("journal_mode = %q, want wal", got)
	}
}

// TestMemoryDB passes in both builds: an in-memory database never locks.
func TestMemoryDB(t *testing.T) {
	conn, err := sqlite3.Open(":memory:")
	if err != nil {
		t.Fatalf("open :memory:: %v", err)
	}
	defer conn.Close()
	if err := conn.Exec("CREATE TABLE t(x); INSERT INTO t VALUES (1);"); err != nil {
		t.Fatalf("exec: %v", err)
	}
}

// openURI opens a file database in a directory of the test's own, with the URI
// parameters q (the query of its file: URI, built with net/url).
func openURI(t *testing.T, q url.Values) *sqlite3.Conn {
	t.Helper()
	u := url.URL{Scheme: "file", Path: filepath.Join(t.TempDir(), "db.sqlite"), RawQuery: q.Encode()}
	conn, err := sqlite3.Open(u.String())
	if err != nil {
		t.Fatalf("open %s: %v", u.String(), err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

// TestNolockWALIsDelete asks a ?nolock file database for WAL. No lock is ever
// taken, so the test passes in both builds, and SQLite silently keeps the
// rollback journal: the mode reads delete, not wal. The hint says so.
func TestNolockWALIsDelete(t *testing.T) {
	conn := openURI(t, url.Values{"nolock": {"1"}})
	if err := conn.Exec("PRAGMA journal_mode=wal"); err != nil {
		t.Fatalf("pragma wal: %v", err)
	}
	if got := journalMode(t, conn); got != "delete" {
		t.Fatalf("journal_mode = %q, want delete: ?nolock no longer turns WAL off, so the hint's claim is stale", got)
	}
}

// TestFailIOErrorText fails with SQLite's disk I/O error text and opens no
// database: the text alone must not bring the hint, which also needs the
// binary's lockless driver.
func TestFailIOErrorText(t *testing.T) {
	t.Fatal("sqlite3: disk I/O error")
}

// TestLogIOErrorText prints SQLite's disk I/O error text and passes: a
// passing test's output never brings the hint.
func TestLogIOErrorText(t *testing.T) {
	t.Log("sqlite3: disk I/O error")
}

// TestPlainFail fails with no database and no I/O error text: a lockless
// binary's other failures are not the locking cause.
func TestPlainFail(t *testing.T) {
	t.Fatal("expected 1, got 2")
}
