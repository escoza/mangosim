package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"syscall"
	"testing"
)

// errClass on the real shapes that reach STOREERR. The %s wraps are bbolt
// v1.5.0's (db.go "file resize error: %s" and friends): they drop the errno
// from the chain but keep its message, so the class must come from the text
// too. The messages are computed (syscall.EIO.Error() & co), because the
// guest spells them on wasip1 ("I/O error", "No space left on device") and
// these tests on Linux ("input/output error"): the match is anchored to the
// computed message, so each build tests its own spelling. The wasip1
// spelling is not proven here: these tests run on the build host's
// syscall tables. End to end, the corpus trace's STOREERR lines are plain
// chain errors (the guest's own class in the line), and the wasip1 text
// match was shown by the raft-x2 -store=bolt sweep seeds whose STOREERR
// texts are %s wraps (150044, 150082, round-0 re-sweep: clean).
func TestErrClass(t *testing.T) {
	perr := func(op string, e syscall.Errno) error {
		return &fs.PathError{Op: op, Path: "/data/raft/raft.db", Err: e}
	}
	eio := syscall.EIO.Error()
	enopspc := syscall.ENOSPC.Error()
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"errno alone", syscall.EIO, "io"},
		{"wrapped with %w", fmt.Errorf("write: %w", syscall.ENOSPC), "io"},
		{"%w without the ': ' tail (the chain arm alone sees it)", fmt.Errorf("write %w", syscall.EIO), "io"},
		{"%w of an errno the host never injects (ENOENT)", fmt.Errorf("write: %w", syscall.ENOENT), "logic"},
		{"the bare errno message (%s wrap, whole message)", fmt.Errorf("%s", syscall.ENOSPC), "io"},
		{"bbolt file resize error: %s (ENOSPC)", fmt.Errorf("file resize error: %s", perr("truncate", syscall.ENOSPC)), "io"},
		{"bbolt file sync error: %s (EIO)", fmt.Errorf("file sync error: %s", perr("write", syscall.EIO)), "io"},
		{"bbolt mmap allocate error: %s (EROFS)", fmt.Errorf("mmap allocate error: %s", syscall.EROFS), "io"},
		{"bbolt through a PathError chain (%s of an errno)", fmt.Errorf("file resize error: %s", perr("ftruncate", syscall.EROFS)), "io"},
		{"the message without the path (%s of the errno)", fmt.Errorf("file sync error: %s", syscall.EIO), "io"},
		{"errno text mid-message", errors.New("invalid page type: " + eio + " while reading meta"), "logic"},
		{"an earlier errno quoted inside a refusal", errors.New("store refused batch (" + enopspc + " reported earlier)"), "logic"},
		{"a refusal that ends with the quoted earlier errno (the anchor's limit: a trailing \": \" + errno text is io)", errors.New("non-monotonic append; earlier segment write failed: " + eio), "io"},
		{"no ': ' before the trailing errno text", errors.New("file sync error " + eio), "logic"},
		{"raft-wal non-monotonic refusal", errors.New("non-monotonic log entries: tried to append index 220 after 219"), "logic"},
		{"a text that only mentions error", errors.New("mmap allocate error: failed to lock memory"), "logic"},
		{"bbolt's own ErrInvalid", errors.New("invalid value"), "logic"},
		{"an errno the host never injects (ENOENT)", fmt.Errorf("open: %s", perr("open", syscall.ENOENT)), "logic"},
		{"os.ErrClosed", fmt.Errorf("write: %w", os.ErrClosed), "logic"},
	}
	for _, c := range cases {
		if got := errClass(c.err); got != c.want {
			t.Errorf("%s: errClass(%v) = %q, want %q", c.name, c.err, got, c.want)
		}
	}
}

// The injected set is exactly EIO, ENOSPC and EROFS (host/fs.go derr): a
// driver-level error text (EDQUOT's message) that is not one of them must
// not classify io. This is the guard the exact-match rule buys: matching a
// bare "error", or any single word of a message, would classify these io.
func TestErrClassOnlyInjectedErrnos(t *testing.T) {
	for _, e := range []syscall.Errno{syscall.EBADF, syscall.EEXIST, syscall.ENOENT, syscall.EPERM} {
		if got := errClass(fmt.Errorf("write: %s", e)); got != "logic" {
			t.Errorf("uninjected errno %d (%s): errClass = %q, want logic", int(e), e, got)
		}
	}
	if got := errClass(errors.New("quota exceeded on the disk, an error")); got != "logic" {
		t.Errorf("text mentioning error and disk: errClass = %q, want logic", got)
	}
}
