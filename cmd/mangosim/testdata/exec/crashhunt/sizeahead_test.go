package crashhunt

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"go.escoza.com/mangosim/mangosim/crashtest"
)

// TestSizeAhead is the fixture of TestExecCrashSizeAhead (exec_fs_test.go):
// 1000 durable bytes of o in f (f and the directory fsynced), then, ten
// times, 300 more bytes appended to f without an fsync and another file
// created and fsynced. Every append ends inside f's first block, which the
// fsync of f mapped, so under MANGOSIM_FS=ext4 the append raises f's size
// with no data ordering and the next journal commit (the other file's
// fsync) can carry that size over a tail the power loss never wrote: recover
// reads zeros inside f's size and fails ("SIZEAHEAD"). Under the posix
// profile (MANGOSIM_FS=posix, the default before ext4 timing became it) an
// image keeps a prefix of the appended bytes and never a size over zeros, so
// recover passes on every seed.
func TestSizeAhead(t *testing.T) {
	crashtest.CrashRecover(t,
		func(c *crashtest.Crash) {
			f, err := os.Create(filepath.Join(c.Dir, "f"))
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			if _, err := f.Write(bytes.Repeat([]byte("o"), 1000)); err != nil {
				t.Fatal(err)
			}
			if err := f.Sync(); err != nil {
				t.Fatal(err)
			}
			syncDir(t, c.Dir)
			c.Ack("o")
			for i := range 10 {
				if _, err := f.Write(bytes.Repeat([]byte("n"), 300)); err != nil {
					t.Fatal(err)
				}
				g, err := os.Create(filepath.Join(c.Dir, fmt.Sprintf("g%d", i)))
				if err != nil {
					t.Fatal(err)
				}
				if err := g.Sync(); err != nil {
					t.Fatal(err)
				}
				g.Close()
			}
		},
		func(c *crashtest.Crash) {
			b, err := os.ReadFile(filepath.Join(c.Dir, "f"))
			if errors.Is(err, os.ErrNotExist) && !slices.Contains(c.Acked(), "o") {
				return // the power loss came before f and its directory were fsynced
			}
			if err != nil {
				t.Fatalf("f was fsynced with its directory: %v", err)
			}
			if i := bytes.IndexByte(b, 0); i >= 0 {
				t.Errorf("SIZEAHEAD f len=%d, a zero byte at %d inside its size", len(b), i)
			}
		})
}

// TestSizeAheadLate is the fixture of TestExecCrashSizeAheadLate
// (exec_fs_test.go): the in-block size floor past the 4 s flight (plan
// disk-inblock-append, row D16). 1000 durable bytes of o in f (f and the
// directory fsynced), then 6000 bytes appended to f without an fsync, a new
// file g created, written and fsynced (its journal commit carries f's size
// up to the end of f's first, already-mapped block, 4096), a 4.5 s sleep
// (past the 4 s in which g's fsync keeps f's write in flight, before f's
// early writeback starts at 6 s), a third file h created, "late" acked, and
// five unsynced writes to h. h's create is the first disk call after the
// sleep and comes before the Ack, so only a power loss at or after it
// counts as late (crashtest's Acked compares candidate indexes with <=).
// Under MANGOSIM_FS=ext4 a late power loss leaves f at 4096 bytes with
// zeros from 1000, as the kernel does, and recover fails ("SIZEAHEAD");
// under the default posix profile nothing carries a size over zeros, and
// recover passes on every seed.
func TestSizeAheadLate(t *testing.T) {
	crashtest.CrashRecover(t,
		func(c *crashtest.Crash) {
			dir := c.Dir
			f, err := os.Create(filepath.Join(dir, "f"))
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			if _, err := f.Write(bytes.Repeat([]byte("o"), 1000)); err != nil {
				t.Fatal(err)
			}
			if err := f.Sync(); err != nil {
				t.Fatal(err)
			}
			syncDir(t, dir)
			if _, err := f.Write(bytes.Repeat([]byte("n"), 6000)); err != nil {
				t.Fatal(err)
			}
			g, err := os.Create(filepath.Join(dir, "g"))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := g.Write([]byte("g")); err != nil {
				t.Fatal(err)
			}
			if err := g.Sync(); err != nil {
				t.Fatal(err)
			}
			g.Close()
			time.Sleep(4500 * time.Millisecond)
			h, err := os.Create(filepath.Join(dir, "h"))
			if err != nil {
				t.Fatal(err)
			}
			defer h.Close()
			c.Ack("late")
			for range 5 {
				if _, err := h.Write([]byte("h")); err != nil {
					t.Fatal(err)
				}
			}
		},
		func(c *crashtest.Crash) {
			if !slices.Contains(c.Acked(), "late") {
				return // the power loss came before the 4.5 s mark
			}
			b, err := os.ReadFile(filepath.Join(c.Dir, "f"))
			if err != nil {
				t.Fatalf("f was fsynced with its directory: %v", err)
			}
			if i := bytes.IndexByte(b, 0); i >= 0 {
				t.Errorf("SIZEAHEAD f len=%d, a zero byte at %d inside its size", len(b), i)
			}
		})
}
