package host

import (
	"strings"
	"sync"
	"testing"
	"time"

	"go.escoza.com/mangosim/disk"
)

var (
	accModeOnce sync.Once
	accModeWasm []byte
)

// Host bug hunt: a write through a read-only fd, and a read through a
// write-only one, were not refused (the host recorded no access mode and
// granted every right). Linux refuses both with EBADF (vfs_read, vfs_write:
// FMODE_READ, FMODE_WRITE), as pwrite and fallocate do; ftruncate gives
// EINVAL for an fd not open for writing (do_sys_ftruncate).
//
// The guest (testdata/accmode) goes through the wasip1 os package
// (os.OpenFile, f.Write, f.WriteAt, f.Read, f.ReadAt, f.Truncate), the raw
// syscall.Write, and a direct fd_allocate import.
func TestAccessModeEnforced(t *testing.T) {
	accModeOnce.Do(func() { accModeWasm = buildWasm(t, "./testdata/accmode") })
	if accModeWasm == nil {
		t.Fatal("testdata/accmode did not build")
	}
	r, err := Run(accModeWasm, Config{RunSpec: RunSpec{Seed: 1, Nodes: 1, StopAt: 5 * time.Second, Net: DefaultNet()}})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"rdonly write=EBADF pwrite=EBADF syswrite=EBADF read=ok pread=ok ftruncate=EINVAL fallocate=EBADF",
		"wronly write=ok pwrite=ok syswrite=ok read=EBADF pread=EBADF ftruncate=ok fallocate=ok",
		"rdwr write=ok pwrite=ok syswrite=ok read=ok pread=ok ftruncate=ok fallocate=ok",
		"wronly-append write=ok pwrite=os: invalid use of WriteAt on file opened with O_APPEND syswrite=ok read=EBADF pread=EBADF ftruncate=ok fallocate=ok",
	}
	var got []string
	for _, l := range strings.Split(string(r.Trace), "\n") {
		if i := strings.Index(l, "| "); i >= 0 && strings.Contains(l[:i], " n0.") {
			got = append(got, l[i+2:])
		}
	}
	if len(got) < len(want) {
		t.Fatalf("guest output %q, want %d lines:\n%s", got, len(want)+1, r.Trace)
	}
	for i, w := range want {
		if got[i] != w {
			t.Errorf("line %d:\n got %s\nwant %s", i, got[i], w)
		}
	}
}

// checkAccess leaves a directory and a file opened with every right alone.
func TestCheckAccess(t *testing.T) {
	file := &fileFD{in: &disk.Inode{}}
	ro := &fileFD{in: &disk.Inode{}, noWrite: true}
	wo := &fileFD{in: &disk.Inode{}, noRead: true}
	dir := &fileFD{in: &disk.Inode{Dir: true}, noRead: true, noWrite: true}
	for _, tc := range []struct {
		name  string
		f     *fileFD
		write bool
		want  uint32
	}{
		{"rdwr write", file, true, 0}, {"rdwr read", file, false, 0},
		{"rdonly write", ro, true, errnoBADF}, {"rdonly read", ro, false, 0},
		{"wronly write", wo, true, 0}, {"wronly read", wo, false, errnoBADF},
		{"dir write", dir, true, 0}, {"dir read", dir, false, 0},
	} {
		if got := tc.f.checkAccess(tc.write); got != tc.want {
			t.Errorf("%s: errno %d, want %d", tc.name, got, tc.want)
		}
	}
}
