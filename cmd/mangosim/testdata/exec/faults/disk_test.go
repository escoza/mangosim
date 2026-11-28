package faults

// Fixtures for mangosim exec's fault injection (exec_faults_test.go). Built for
// wasip1 only.

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// init does a few hundred disk ops before any test runs. Faults are armed
// only inside a test's window, so under MANGOSIM_FAULTS=disk this never fails;
// if it did, every run would panic before its verdict.
func init() {
	dir, err := os.MkdirTemp("", "init")
	if err != nil {
		panic(err)
	}
	for i := 0; i < 100; i++ {
		f, err := os.Create(filepath.Join(dir, fmt.Sprint(i)))
		if err != nil {
			panic(err)
		}
		if _, err := f.Write(bytes.Repeat([]byte{byte(i)}, 4096)); err != nil {
			panic(err)
		}
		if err := f.Sync(); err != nil {
			panic(err)
		}
		if err := f.Close(); err != nil {
			panic(err)
		}
	}
}

// TestWriteFsyncRead writes, fsyncs and reads back a file, checking every
// error: under faults it fails only by reporting an injected error
// (fault-surfaced).
func TestWriteFsyncRead(t *testing.T) {
	p := filepath.Join(t.TempDir(), "data")
	want := bytes.Repeat([]byte("mango"), 2000)
	for round := 0; round < 4; round++ {
		f, err := os.OpenFile(p, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
		if err != nil {
			t.Fatalf("open: %v", err)
		}
		for off := 0; off < len(want); off += 1000 {
			if _, err := f.Write(want[off : off+1000]); err != nil {
				t.Fatalf("write: %v", err)
			}
		}
		if err := f.Sync(); err != nil {
			t.Fatalf("fsync: %v", err)
		}
		if err := f.Close(); err != nil {
			t.Fatalf("close: %v", err)
		}
		got, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("read back %d bytes, want %d", len(got), len(want))
		}
	}
}

// TestIgnoresWriteErrors drops write errors and then checks the contents:
// under faults it fails on the data, not on an error (fault-fail, not
// fault-surfaced).
func TestIgnoresWriteErrors(t *testing.T) {
	p := filepath.Join(t.TempDir(), "data")
	want := bytes.Repeat([]byte("mango"), 2000)
	for round := 0; round < 4; round++ {
		f, _ := os.OpenFile(p, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
		if f == nil {
			t.Skip("open failed") // not what this test is about
		}
		for off := 0; off < len(want); off += 1000 {
			f.Write(want[off : off+1000])
		}
		f.Close()
		got, _ := os.ReadFile(p)
		if !bytes.Equal(got, want) {
			t.Fatalf("contents differ: %d bytes, want %d", len(got), len(want))
		}
	}
}

// TestNoIO does no I/O: it passes under any faults (none reach it).
func TestNoIO(t *testing.T) {
	if fmt.Sprint(1+1) != "2" {
		t.Fatal("arithmetic")
	}
}

// TestFsyncErrModel probes the failed-fsync model through guest-visible
// behaviour, the way a data layer meets it: fsyncs that fail by an injected
// EIO are retried on the same fd, and a second fd opened before the failures
// fsyncs the same file afterwards. Under FsyncErrPosix (the model the
// pre-flip traces were recorded under) the second fd's fsync sees only its
// own draw; under FsyncErrLinux it reports the earlier failed writeback once
// (errseq; host/fs.go syncInode traces "EIO (pending errseq)"), so the same
// seed fails the test with a pending-errseq trace line. The pre-flip
// fixture cmd/mangosim/testdata/preflip/execfsync.txt is a failing run of this
// test at a seed that injects at least one EIO on the first fd's fsyncs (its
// error line names the counts), which is what makes that fixture feel a
// leak of the linux model into a posix trace.
func TestFsyncErrModel(t *testing.T) {
	p := filepath.Join(t.TempDir(), "data")
	f1, err := os.OpenFile(p, os.O_CREATE|os.O_TRUNC|os.O_RDWR, 0o644)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	// Opened before any fsync fails, so its errseq cursor is 0 (newFileFD).
	f2, err := os.OpenFile(p, os.O_RDONLY, 0)
	if err != nil {
		t.Fatalf("open for read: %v", err)
	}
	if _, err := f1.Write(bytes.Repeat([]byte("m"), 8192)); err != nil {
		t.Fatalf("write: %v", err)
	}
	failed := 0
	for i := 0; i < 50; i++ {
		if err := f1.Sync(); err != nil {
			failed++ // an injected EIO: retried (posix leaves the data dirty for a retry)
		}
	}
	// The model probe: posix reports no pending writeback error to a second
	// descriptor, so the second fd's fsyncs fail only by their own draws;
	// under a Linux failed-fsync model its first fsync reports the pending
	// writeback error (errseq), whether or not its own draw fails.
	failed2 := 0
	for i := 0; i < 30; i++ {
		if err := f2.Sync(); err != nil {
			failed2++
		}
	}
	if failed2 > 0 {
		t.Errorf("second fd's %d fsync errors after %d failed fsyncs of the first", failed2, failed)
	}
	f1.Close()
	f2.Close()
}
