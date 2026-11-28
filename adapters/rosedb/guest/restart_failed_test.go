package main

// Unit test of the start-failure name (restartFailedID): which Open errors the
// guest acks as "restart-failed-open" before it exits. The end-to-end run of
// the same path is ../restart_failed_test.go.

import (
	"errors"
	"fmt"
	"io/fs"
	"syscall"
	"testing"

	"github.com/rosedblabs/wal"
)

func TestRestartFailedID(t *testing.T) {
	// eio is the shape of the error a sweep seed printed (seed 206253 of
	// sw-rosedb-flip-1114: "open /data: read /data/000000002.SEG: I/O error"):
	// the host's EIO in an *fs.PathError, wrapped by s.open.
	eio := fmt.Errorf("open %s: %w", dataDir, &fs.PathError{Op: "read", Path: "/data/000000002.SEG", Err: syscall.EIO})
	for _, c := range []struct {
		name string
		err  error
		want string
	}{
		{"read EIO at Open", eio, restartFailedOpen},
		{"open EIO at Open", fmt.Errorf("open %s: %w", dataDir, &fs.PathError{Op: "open", Path: "/data/000000001.SEG", Err: syscall.EIO}), restartFailedOpen},
		{"bare EIO", syscall.EIO, restartFailedOpen},
		// An invalid crc at Open has no disk error in its chain. Not named: it
		// stays a violation.
		{"invalid crc", fmt.Errorf("open %s: %w", dataDir, wal.ErrInvalidCRC), ""},
		// Another errno the host injects is not the EIO this ack names.
		{"ENOSPC", fmt.Errorf("open %s: %w", dataDir, &fs.PathError{Op: "write", Path: "/data/000000001.SEG", Err: syscall.ENOSPC}), ""},
		// The text of an EIO without the errno in the chain (a library that
		// flattened it with %v) is not matched: the match is on the errno.
		{"EIO text only", fmt.Errorf("open %s: %v", dataDir, eio), ""},
		{"I/O error text", errors.New("read /data/000000002.SEG: I/O error"), ""},
	} {
		if got := restartFailedID(c.err); got != c.want {
			t.Errorf("%s: restartFailedID(%q) = %q, want %q", c.name, c.err, got, c.want)
		}
	}
	if restartFailedOpen != "restart-failed-open" {
		t.Fatalf("ack id %q: the kit's RestartFailedPrefix is \"restart-failed-\"", restartFailedOpen)
	}
}
