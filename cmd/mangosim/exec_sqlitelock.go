package main

import (
	"strings"

	"go.escoza.com/mangosim/host"
)

// github.com/ncruces/go-sqlite3 has file locking on wasip1 only in its
// sqlite3_dotlk build: there vfs/lock.go's (*vfsFile).Lock calls
// osGetSharedLock (vfs/os_dotlk.go). Without -tags sqlite3_dotlk the driver
// compiles vfs/lock_other.go instead, whose Lock returns _IOERR_LOCK on every
// call, so the first statement on a file database fails with "sqlite3: disk
// I/O error" before WAL shared memory is reached (an in-memory database never
// locks). vfs.SupportsFileLocking is a const, which Go inlines: these two
// function names are what tells the builds apart in the binary, and they are
// the same from v0.20.3 to v0.38.2. (-tags sqlite3_flock does not compile for
// wasip1.)
const (
	sqliteLockFunc       = "github.com/ncruces/go-sqlite3/vfs.(*vfsFile).Lock"
	sqliteSharedLockFunc = "github.com/ncruces/go-sqlite3/vfs.osGetSharedLock"
)

// sqliteIOErr is how SQLite's SQLITE_IOERR reads in a go-sqlite3 error
// ("sqlite3: disk I/O error"): the text a failing test of a lockless build
// prints.
const sqliteIOErr = "disk I/O error"

// sqliteLockHint is the report's hint for a non-passing record whose output
// holds sqliteIOErr, in a binary guestSQLiteLockless names lockless (execHint);
// %s is that record's test. It is report text: no class, roll-up or exit code
// changes. The nolock URI parameter is named without its value: the export
// scrub (lint.sh, section export) holds the spelled-out form as a held word.
const sqliteLockHint = `%s prints sqlite3's disk I/O error, and the test binary's github.com/ncruces/go-sqlite3 was built without file locking: on wasip1 the default vfs/lock_other.go fails the first lock of every file database, and -tags sqlite3_dotlk is the only locking build that compiles; rebuild with -tags sqlite3_dotlk (?nolock is no fix: it hides the error and silently turns journal_mode=wal into delete, and -tags sqlite3_flock does not compile); see compat/X4.md`

// guestSQLiteLockless reports whether the Go function table of wasm, a test
// binary, names go-sqlite3's (*vfsFile).Lock and not its osGetSharedLock: the
// driver was built for wasip1 without -tags sqlite3_dotlk (the constant
// block). A binary without the driver, a dotlk build, or one whose table
// host.FuncTableNames cannot read is not lockless.
func guestSQLiteLockless(wasm []byte) bool {
	names, err := host.FuncTableNames(wasm)
	if err != nil {
		return false
	}
	var lock, shared bool
	for _, n := range names {
		switch n {
		case sqliteLockFunc:
			lock = true
		case sqliteSharedLockFunc:
			shared = true
		}
	}
	return lock && !shared
}

// hasSQLiteIOError reports whether any line of out holds SQLite's disk I/O
// error (sqliteIOErr).
func hasSQLiteIOError(out []string) bool {
	for _, l := range out {
		if strings.Contains(l, sqliteIOErr) {
			return true
		}
	}
	return false
}
