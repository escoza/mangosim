// Package crashhunt is the fixture of TestExecCrashTornTail
// (exec_crash_test.go): a log with an unsynced torn tail.
package crashhunt

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"

	"go.escoza.com/mangosim/mangosim/crashtest"
)

func syncDir(t *testing.T, dir string) {
	d, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Sync(); err != nil {
		t.Fatal(err)
	}
	d.Close()
}

// TestTornTail appends 512 bytes of a to a log, fsyncs it and the
// directory, acks a; then appends 8 x 4096 bytes of b unsynced, waits 60 s
// (past every Linux writeback interval) and appends one byte c. recover
// fails ("TORN") exactly when the power loss kept any byte of the unsynced
// tail. The scope's image tears (disk.FS.CrashImage, TornOrdered, as ext4
// data=ordered): a power loss after an append keeps an in-order prefix of
// the appended 4 KiB pages on one draw and the size ends at it, so a seed
// fails when the disk model tore the tail instead of dropping it whole,
// and "HUNT log len=" is 512, a page end, or all 33281 bytes.
func TestTornTail(t *testing.T) {
	crashtest.CrashRecover(t,
		func(c *crashtest.Crash) {
			f, err := os.Create(filepath.Join(c.Dir, "log"))
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			if _, err := f.Write(bytes.Repeat([]byte("a"), 512)); err != nil {
				t.Fatal(err)
			}
			if err := f.Sync(); err != nil {
				t.Fatal(err)
			}
			syncDir(t, c.Dir)
			c.Ack("a")
			for range 8 {
				if _, err := f.Write(bytes.Repeat([]byte("b"), 4096)); err != nil {
					t.Fatal(err)
				}
			}
			time.Sleep(60 * time.Second)
			if _, err := f.Write([]byte("c")); err != nil {
				t.Fatal(err)
			}
		},
		func(c *crashtest.Crash) {
			b, err := os.ReadFile(filepath.Join(c.Dir, "log"))
			if err != nil {
				t.Logf("HUNT log missing (crashed %v, acked %v)", c.Crashed(), c.Acked())
				return
			}
			t.Logf("HUNT log len=%d crashed=%v", len(b), c.Crashed())
			if c.Crashed() && len(b) > 512 {
				t.Errorf("TORN: the power loss kept %d bytes of the unsynced tail", len(b)-512)
			}
		})
}

// TestOverwritePage writes 4096 bytes of o to a file, fsyncs it and the
// directory, acks o; then rewrites bytes 0..1023 (sectors 0 and 1 of page
// 0) with n unsynced, waits 60 s and writes one byte to another file.
// recover fails ("SUBPAGE") when the power loss kept one of the two
// rewritten sectors and not the other: on 4 KiB-atomic storage the page
// is written whole or not at all (disk overGrain).
func TestOverwritePage(t *testing.T) {
	crashtest.CrashRecover(t,
		func(c *crashtest.Crash) {
			f, err := os.Create(filepath.Join(c.Dir, "page"))
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			if _, err := f.Write(bytes.Repeat([]byte("o"), 4096)); err != nil {
				t.Fatal(err)
			}
			if err := f.Sync(); err != nil {
				t.Fatal(err)
			}
			syncDir(t, c.Dir)
			c.Ack("o")
			if _, err := f.WriteAt(bytes.Repeat([]byte("n"), 1024), 0); err != nil {
				t.Fatal(err)
			}
			time.Sleep(60 * time.Second)
			if err := os.WriteFile(filepath.Join(c.Dir, "tick"), []byte("t"), 0o644); err != nil {
				t.Fatal(err)
			}
		},
		func(c *crashtest.Crash) {
			b, err := os.ReadFile(filepath.Join(c.Dir, "page"))
			if err != nil || len(b) != 4096 {
				t.Logf("HUNT page missing (%d bytes, %v)", len(b), err)
				return
			}
			s0, s1 := b[0] == 'n', b[512] == 'n'
			t.Logf("HUNT page s0=%v s1=%v crashed=%v", s0, s1, c.Crashed())
			if s0 != s1 {
				t.Errorf("SUBPAGE: the power loss kept sector 0=%v and sector 1=%v of one page", s0, s1)
			}
		})
}
