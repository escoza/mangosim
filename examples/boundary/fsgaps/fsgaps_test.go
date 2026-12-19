// Package fsgaps is the fixture of the fs-gaps work: thirteen tests that
// pass on a Linux box and, since the host serves symlinks, readlink, the
// lookup flags, stored file times and the two fd directories, under
// `mangosim exec` too (cmd/mangosim TestExecFsGaps runs them both ways).
// Before those calls were served, five of the first six were stable-fails
// under exec (path_symlink ended the guest as unsupported; Lstat equalled
// Stat; Chtimes answered without storing). The one that passed then,
// TestWriteClearsChtimes, proved nothing: the host reported the clock for
// every time, so a write "cleared" a set time that was never there.
//
// The tests use only the os, os/exec and syscall packages, so the same file compiles
// and passes natively: every assertion is one that holds on a Linux box
// and, per the plan, under the simulator (the exec set answers os.Pipe,
// which the two reopen-mode tests need). Times are compared exactly, which
// is safe under the virtual clock and on Linux's ns-resolution timestamps.
package fsgaps

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"syscall"
	"testing"
	"time"
)

// atimeOf lives in the two platform files: the Stat_t a FileInfo.Sys holds
// names its access time Atim on Linux and Atime on wasip1.

// needLinuxFDs skips the fd-directory tests on a host whose /dev/fd is not
// Linux's: they pin proc(5)'s /proc/self/fd and the /dev/fd symlink to it
// (a listing of the descriptors open now, a reopen that is a fresh open of
// the file at offset 0 with its own access mode). darwin has no /proc and
// its /dev/fd/N reopen dups the descriptor (shared offset, the old mode), so
// these assertions are Linux's alone. linux runs them natively and wasip1
// runs them under `mangosim exec`, which serves Linux's semantics.
func needLinuxFDs(t *testing.T) {
	t.Helper()
	switch runtime.GOOS {
	case "linux", "wasip1":
		return
	}
	t.Skipf("GOOS=%s: the test pins Linux's /proc/self/fd and /dev/fd reopen semantics (proc(5)); it runs on linux and under mangosim exec", runtime.GOOS)
}

// write is the test's file: dir/f with s as its content.
func write(t *testing.T, dir, name, s string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// TestSymlink: create a link, readlink it, Lstat reads it as ModeSymlink
// sized like its target's text, Stat and a read go through it to the file,
// a second link over the name is EEXIST, and readlink of a regular file is
// EINVAL.
func TestSymlink(t *testing.T) {
	dir := t.TempDir()
	f := write(t, dir, "f", "hello")
	l := filepath.Join(dir, "l")
	if err := os.Symlink("f", l); err != nil {
		t.Fatalf("os.Symlink: %v", err)
	}
	if got, err := os.Readlink(l); err != nil || got != "f" {
		t.Fatalf("os.Readlink(l) = %q, %v; want f, nil", got, err)
	}
	fi, err := os.Lstat(l)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("os.Lstat(l) mode is %s, want ModeSymlink", fi.Mode())
	}
	if fi.Size() != int64(len("f")) {
		t.Errorf("os.Lstat(l) size = %d, want the target's length %d", fi.Size(), len("f"))
	}
	fi, err = os.Stat(l)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		t.Errorf("os.Stat(l) followed to a link, mode %s", fi.Mode())
	}
	if fi.Size() != int64(len("hello")) {
		t.Errorf("os.Stat(l) size = %d, want the file's %d", fi.Size(), len("hello"))
	}
	b, err := os.ReadFile(l)
	if err != nil || string(b) != "hello" {
		t.Errorf("os.ReadFile(l) = %q, %v; want hello, nil", b, err)
	}
	if err := os.Symlink("x", l); !errors.Is(err, os.ErrExist) {
		t.Errorf("a second link over l: %v, want EEXIST", err)
	}
	if _, err := os.Readlink(f); !errors.Is(err, syscall.EINVAL) {
		t.Errorf("os.Readlink of a regular file: %v, want EINVAL", err)
	}
}

// TestSymlinkDirComponent: a link to a directory names the entries through
// it, as a path component and as an open of its own, so a write through the
// link lands in the directory.
func TestSymlinkDirComponent(t *testing.T) {
	dir := t.TempDir()
	d := filepath.Join(dir, "d")
	if err := os.Mkdir(d, 0o755); err != nil {
		t.Fatal(err)
	}
	f := write(t, d, "f", "in-d")
	l := filepath.Join(dir, "ld")
	if err := os.Symlink("d", l); err != nil {
		t.Fatalf("os.Symlink: %v", err)
	}
	fi, err := os.Stat(l)
	if err != nil || !fi.IsDir() {
		t.Fatalf("os.Stat of a link to a directory = %v, %v; want a directory", fi, err)
	}
	b, err := os.ReadFile(filepath.Join(l, "f"))
	if err != nil || string(b) != "in-d" {
		t.Fatalf("os.ReadFile through the link = %q, %v; want in-d", b, err)
	}
	if err := os.WriteFile(filepath.Join(l, "g"), []byte("by-link"), 0o644); err != nil {
		t.Fatalf("os.WriteFile through the link: %v", err)
	}
	if _, err := os.Stat(filepath.Join(d, "g")); err != nil {
		t.Errorf("the write through the link did not land in the directory: %v", err)
	}
	if fi, err := os.Stat(f); err != nil {
		t.Errorf("the write through the link touched f: %v", err)
	} else if fi.Size() != int64(len("in-d")) {
		t.Errorf("f is %d bytes after the write through the link, want %d", fi.Size(), len("in-d"))
	}
}

// TestSymlinkLoop: a link that names itself is ELOOP when followed (Stat,
// a read), and Lstat still reads the link itself.
func TestSymlinkLoop(t *testing.T) {
	dir := t.TempDir()
	l := filepath.Join(dir, "loop")
	if err := os.Symlink("loop", l); err != nil {
		t.Fatalf("os.Symlink: %v", err)
	}
	if _, err := os.Stat(l); !errors.Is(err, syscall.ELOOP) {
		t.Errorf("os.Stat of a link that names itself: %v, want ELOOP", err)
	}
	if _, err := os.ReadFile(l); !errors.Is(err, syscall.ELOOP) {
		t.Errorf("os.ReadFile of a link that names itself: %v, want ELOOP", err)
	}
	fi, err := os.Lstat(l)
	if err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Errorf("os.Lstat of a loop = %v, %v; want the link", fi.Mode(), err)
	}
}

// TestSymlinkDanglingCreate: a create through a dangling link makes the
// link's target's file, as open(O_CREAT|O_WRONLY) does on Linux
// (os.Symlink("cur.log", "log") then os.WriteFile("log", ...) is the
// pattern): the write lands in the target, and the name written through is
// still a link.
func TestSymlinkDanglingCreate(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "log")
	if err := os.Symlink("cur.log", log); err != nil {
		t.Fatalf("os.Symlink: %v", err)
	}
	if err := os.WriteFile(log, []byte("run"), 0o644); err != nil {
		t.Fatalf("os.WriteFile through the dangling link: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "cur.log"))
	if err != nil || string(b) != "run" {
		t.Errorf("os.ReadFile(cur.log) = %q, %v; want run (the create made the link's target)", b, err)
	}
	if fi, err := os.Lstat(log); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Errorf("the write through the dangling link replaced it: %v, %v", fi, err)
	}
	if _, err := os.Readlink(log); err != nil {
		t.Errorf("os.Readlink after the create: %v", err)
	}
}

// TestReaddirLinkType: a directory listing reports the link's kind, so
// filepath.WalkDir and friends do not take a link for a regular file.
func TestReaddirLinkType(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "f", "hello")
	l := filepath.Join(dir, "l")
	if err := os.Symlink("f", l); err != nil {
		t.Fatalf("os.Symlink: %v", err)
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, de := range ents {
		if de.Name() != "l" {
			continue
		}
		seen++
		if de.Type()&fs.ModeSymlink == 0 {
			t.Errorf("os.ReadDir(l) type is %s, want ModeSymlink", de.Type())
		}
	}
	if seen != 1 {
		t.Errorf("os.ReadDir holds l %d times, want once", seen)
	}
}

// TestChtimesReadback: Chtimes stores both times, and a Stat reads them
// back exactly; atime and mtime are stored apart.
func TestChtimesReadback(t *testing.T) {
	dir := t.TempDir()
	f := write(t, dir, "f", "x")
	at := time.Now().Add(-time.Hour)
	mt := time.Now().Add(time.Hour)
	if err := os.Chtimes(f, at, mt); err != nil {
		t.Fatalf("os.Chtimes: %v", err)
	}
	fi, err := os.Stat(f)
	if err != nil {
		t.Fatal(err)
	}
	if got := fi.ModTime().UnixNano(); got != mt.UnixNano() {
		t.Errorf("mtime read back %d, want the set %d", got, mt.UnixNano())
	}
	if got := atimeOf(fi); got != at.UnixNano() {
		t.Errorf("atime read back %d, want the set %d", got, at.UnixNano())
	}
}

// TestChtimesZero: a set time of exactly 0 reads back as 0, not as the
// clock — the epoch pin of reproducible builds (os.Chtimes(f,
// time.Unix(0,0), time.Unix(0,0)) then os.Stat reads 0, as Linux's
// os.utime does).
func TestChtimesZero(t *testing.T) {
	dir := t.TempDir()
	f := write(t, dir, "f", "x")
	if err := os.Chtimes(f, time.Unix(0, 0), time.Unix(0, 0)); err != nil {
		t.Fatalf("os.Chtimes: %v", err)
	}
	fi, err := os.Stat(f)
	if err != nil {
		t.Fatal(err)
	}
	if got := fi.ModTime().UnixNano(); got != 0 {
		t.Errorf("mtime read back %d, want the epoch 0", got)
	}
	if got := atimeOf(fi); got != 0 {
		t.Errorf("atime read back %d, want the epoch 0", got)
	}
}

// atimeOf is fi's access time in ns; see the two platform files.

// TestChtimesReload: a stored time survives an fsync, a close and a fresh
// open, as the disk's durable pair does.
func TestChtimesReload(t *testing.T) {
	dir := t.TempDir()
	f := write(t, dir, "f", "x")
	mt := time.Now().Add(time.Hour)
	if err := os.Chtimes(f, mt, mt); err != nil {
		t.Fatalf("os.Chtimes: %v", err)
	}
	fd, err := os.OpenFile(f, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := fd.Sync(); err != nil {
		t.Fatal(err)
	}
	mustClose(t, fd)
	fd, err = os.Open(f)
	if err != nil {
		t.Fatal(err)
	}
	fi, err := fd.Stat()
	mustClose(t, fd)
	if err != nil {
		t.Fatal(err)
	}
	if got := fi.ModTime().UnixNano(); got != mt.UnixNano() {
		t.Errorf("mtime after fsync, close and reopen = %d, want the set %d", got, mt.UnixNano())
	}
}

// TestWriteClearsChtimes: a write moves mtime back to the clock, so a set
// future time is not read after the write.
func TestWriteClearsChtimes(t *testing.T) {
	dir := t.TempDir()
	f := write(t, dir, "f", "x")
	future := time.Now().Add(time.Hour)
	if err := os.Chtimes(f, future, future); err != nil {
		t.Fatalf("os.Chtimes: %v", err)
	}
	fd, err := os.OpenFile(f, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fd.Write([]byte("y")); err != nil {
		t.Fatal(err)
	}
	mustClose(t, fd)
	fi, err := os.Stat(f)
	if err != nil {
		t.Fatal(err)
	}
	if mt := fi.ModTime(); mt.Equal(future) || mt.After(future) {
		t.Errorf("mtime after the write is %s, still the set future; want the clock", mt)
	}
}

func mustClose(t *testing.T, f *os.File) {
	t.Helper()
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

// hasName says whether the listing holds s.
func hasName(ns []string, s string) bool {
	for _, n := range ns {
		if n == s {
			return true
		}
	}
	return false
}

// listFDs opens the fd directory via, reads its listing and closes it: the
// names in the order read and the reading descriptor's own number.
func listFDs(t *testing.T, via string) ([]string, int) {
	t.Helper()
	d, err := os.Open(via)
	if err != nil {
		t.Fatalf("os.Open(%s): %v", via, err)
	}
	ns, err := d.Readdirnames(-1)
	if err != nil {
		t.Fatalf("Readdirnames through %s: %v", via, err)
	}
	own := int(d.Fd())
	mustClose(t, d)
	return ns, own
}

// TestFdCountFlat is kraken's fd-count shape (ca_store_test.go: open
// /dev/fd, Readdirnames(-1), count): the directory holds one name per open
// descriptor of this process, listed in fd order and including the
// descriptor the listing is read through, so one open adds exactly one
// name and a close takes one out. Linux's answer: /proc/self/fd — which
// /dev/fd is a symlink to — lists the descriptors open at the moment of
// the read (proc(5)), so both spellings count the same, a descriptor
// closed after the directory was opened is gone from that directory's
// listing, and every name is an fd number in ascending order.
func TestFdCountFlat(t *testing.T) {
	needLinuxFDs(t)
	dir := t.TempDir()
	a := write(t, dir, "a", "1")
	b := write(t, dir, "b", "2")
	ha, err := os.Open(a)
	if err != nil {
		t.Fatal(err)
	}
	defer mustClose(t, ha)
	hb, err := os.Open(b)
	if err != nil {
		t.Fatal(err)
	}
	defer mustClose(t, hb)

	names, own := listFDs(t, "/dev/fd")
	pnames, pown := listFDs(t, "/proc/self/fd")
	if len(names) != len(pnames) {
		t.Fatalf("os.Open(/dev/fd) lists %d names, os.Open(/proc/self/fd) %d; the two spellings are one directory", len(names), len(pnames))
	}
	for i := 1; i < len(names); i++ {
		x, xa := strconv.Atoi(names[i-1])
		y, ya := strconv.Atoi(names[i])
		if xa != nil || ya != nil || x >= y {
			t.Fatalf("the listing is %v; want fd numbers in ascending order", names)
		}
	}
	if !hasName(names, strconv.Itoa(own)) {
		t.Errorf("the listing %v does not hold the reading descriptor's own number %d", names, own)
	}
	if !hasName(pnames, strconv.Itoa(pown)) {
		t.Errorf("the listing %v does not hold the reading descriptor's own number %d", pnames, pown)
	}
	if !hasName(names, strconv.Itoa(int(ha.Fd()))) || !hasName(names, strconv.Itoa(int(hb.Fd()))) {
		t.Errorf("the listing %v does not hold both open files %d and %d", names, ha.Fd(), hb.Fd())
	}

	// one open, one name more; close it, one name fewer
	hc, err := os.Open(a)
	if err != nil {
		t.Fatal(err)
	}
	names2, _ := listFDs(t, "/dev/fd")
	if len(names2) != len(names)+1 {
		t.Errorf("one more open lists %d names, want %d", len(names2), len(names)+1)
	}
	mustClose(t, hc)
	names3, _ := listFDs(t, "/dev/fd")
	if len(names3) != len(names) {
		t.Errorf("after the close the listing holds %d names, want %d again", len(names3), len(names))
	}

	// a descriptor closed after the listing's directory was opened is gone
	// from that listing: the names are read at the readdir, not captured at
	// the open
	hd, err := os.Open(b)
	if err != nil {
		t.Fatal(err)
	}
	d, err := os.Open("/dev/fd")
	if err != nil {
		t.Fatal(err)
	}
	dnum := int(d.Fd())
	num := int(hd.Fd())
	mustClose(t, hd)
	gone, err := d.Readdirnames(-1)
	if err != nil {
		t.Fatal(err)
	}
	mustClose(t, d)
	if hasName(gone, strconv.Itoa(num)) {
		t.Errorf("the listing %v holds %d, closed after the directory was opened", gone, num)
	}
	if !hasName(gone, strconv.Itoa(dnum)) {
		t.Errorf("the listing %v does not hold the reading descriptor's own number %d", gone, dnum)
	}
}

// TestDevFdReopen: an open of /dev/fd/N gives a new descriptor on the same
// file starting at offset 0. Linux's answer: /proc/self/fd/N is a magic
// link to the file, and open reopens the file rather than dups the open
// file description (proc(5)), so the two descriptors share no offset — the
// reopen reads the file from its start while the next read through the
// original continues where it was.
func TestDevFdReopen(t *testing.T) {
	needLinuxFDs(t)
	dir := t.TempDir()
	f := write(t, dir, "f", "hello")
	orig, err := os.Open(f)
	if err != nil {
		t.Fatal(err)
	}
	defer mustClose(t, orig)
	head := make([]byte, 2)
	if _, err := io.ReadFull(orig, head); err != nil || string(head) != "he" {
		t.Fatalf("read through the original = %q, %v; want he", head, err)
	}
	// the reopen, through each spelling: the whole file from offset 0
	for _, via := range []string{
		fmt.Sprintf("/dev/fd/%d", orig.Fd()),
		fmt.Sprintf("/proc/self/fd/%d", orig.Fd()),
	} {
		r, err := os.Open(via)
		if err != nil {
			t.Fatalf("os.Open(%s): %v", via, err)
		}
		all, err := io.ReadAll(r)
		mustClose(t, r)
		if err != nil {
			t.Fatalf("read through %s: %v", via, err)
		}
		if string(all) != "hello" {
			t.Errorf("read through %s = %q, want hello from offset 0", via, all)
		}
	}
	// the original's offset did not move
	rest := make([]byte, 8)
	n, err := orig.Read(rest)
	if err != nil {
		t.Fatal(err)
	}
	if string(rest[:n]) != "llo" {
		t.Errorf("read through the original after the reopen = %q, want llo (its offset did not move)", rest[:n])
	}
}

// TestDevFdReopenAccessMode: a reopen takes the access mode of the NEW
// open, not the old fd's direction. Linux's answer (kernel 6.18, probed):
// open("/proc/self/fd/W", O_RDONLY) of a pipe's write end reads b"ab" and
// its write is EBADF; open("/proc/self/fd/R", O_WRONLY) of the read end
// writes the same pipe (the original read end reads it back) and its read
// is EBADF; /dev/null reopened O_WRONLY from an O_RDONLY fd writes.
func TestDevFdReopenAccessMode(t *testing.T) {
	needLinuxFDs(t)
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer mustClose(t, pr)
	defer mustClose(t, pw)
	// O_RDONLY of the write end, through each spelling: a read end that
	// reads what was written, whose write is EBADF. Each spelling writes
	// its own "ab" just before its read, and the pipe holds nothing else:
	// one read of a pipe answers every byte it holds (natively Linux's and
	// the model's read alike), so a leftover write from an earlier row
	// would land in the read (a read of an empty pipe would block).
	for _, via := range []string{
		fmt.Sprintf("/dev/fd/%d", pw.Fd()),
		fmt.Sprintf("/proc/self/fd/%d", pw.Fd()),
	} {
		if n, err := pw.Write([]byte("ab")); err != nil || n != 2 {
			t.Fatalf("write to the pipe = %d, %v; want ab", n, err)
		}
		rfd, err := syscall.Open(via, syscall.O_RDONLY, 0)
		if err != nil {
			t.Fatalf("syscall.Open(%s, O_RDONLY): %v", via, err)
		}
		b := make([]byte, 8)
		n, err := syscall.Read(rfd, b)
		if err != nil || string(b[:n]) != "ab" {
			t.Errorf("read through %s = %q, %v; want ab", via, b[:max(n, 0)], err)
		}
		if _, err := syscall.Write(rfd, []byte("x")); err != syscall.EBADF {
			t.Errorf("write through %s = %v; want EBADF", via, err)
		}
		mustClose(t, os.NewFile(uintptr(rfd), via))
	}
	// O_WRONLY of the read end: writes the same pipe, its read is EBADF
	wfd, err := syscall.Open(fmt.Sprintf("/dev/fd/%d", pr.Fd()), syscall.O_WRONLY, 0)
	if err != nil {
		t.Fatalf("syscall.Open(/dev/fd/%d, O_WRONLY): %v", pr.Fd(), err)
	}
	if _, err := syscall.Write(wfd, []byte("cd")); err != nil {
		t.Errorf("write through the O_WRONLY reopen of the read end: %v", err)
	}
	if _, err := syscall.Read(wfd, make([]byte, 8)); err != syscall.EBADF {
		t.Errorf("read through the O_WRONLY reopen = %v; want EBADF", err)
	}
	mustClose(t, os.NewFile(uintptr(wfd), "/dev/fd/<pr>"))
	b := make([]byte, 8)
	n, err := pr.Read(b)
	if err != nil || string(b[:n]) != "cd" {
		t.Errorf("read through the original read end = %q, %v; want cd", b[:max(n, 0)], err)
	}
	// /dev/null reopened O_WRONLY from an O_RDONLY fd: it writes
	nullRO, err := os.Open("/dev/null")
	if err != nil {
		t.Fatal(err)
	}
	defer mustClose(t, nullRO)
	nfd, err := syscall.Open(fmt.Sprintf("/dev/fd/%d", nullRO.Fd()), syscall.O_WRONLY, 0)
	if err != nil {
		t.Fatalf("syscall.Open(/dev/fd/%d, O_WRONLY): %v", nullRO.Fd(), err)
	}
	if n, err := syscall.Write(nfd, []byte("xyz")); err != nil || n != 3 {
		t.Errorf("write through the O_WRONLY reopen of /dev/null = %d, %v; want 3, nil", n, err)
	}
	mustClose(t, os.NewFile(uintptr(nfd), "/dev/fd/<null>"))
}

// TestDevFdStdioReopen: /dev/fd/0, 1 and 2 reopen in the main process, as
// the listing names them. Linux's answer: they reopen whatever 0, 1 and 2
// are, so the opens succeed and a write through the fd 1 reopen lands
// where fd 1's writes land. Each output spelling's reopen writes one line
// — "vio" through the fd 1 spellings, "vie" through the fd 2 ones — so the
// line reaches the run's output wherever a write to fd 1 or fd 2 does:
// natively on the run's own stdout, under mangosim exec in the trace's
// guest-output rows (TestExecFsGaps pins the vio line in both). The write's
// own (n, err) pins nothing: a discarded write to the null device answers
// its length too. Two more shapes write the same way: a reopen of the fd 1
// reopen (by number, "vrr"), and a child whose stdout is the fd 1 reopen
// reopening its own /dev/fd/1 ("vch"). Natively both lines print where fd
// 1's writes print. Under exec the vrr line is a guest-output row of the
// test binary; the child's rows are its own (n0.0/pN), which exec's output
// leaves out, so there the child's exit code carries its write's answer and
// host TestDevFdChildReopenTraced pins where the line lands.
func TestDevFdStdioReopen(t *testing.T) {
	needLinuxFDs(t)
	if os.Getenv(devfdChildEnv) == "1" {
		devfdChild()
	}
	for _, n := range []int{0, 1, 2} {
		fd, err := syscall.Open(fmt.Sprintf("/dev/fd/%d", n), syscall.O_RDONLY, 0)
		if err != nil {
			t.Fatalf("syscall.Open(/dev/fd/%d, O_RDONLY): %v", n, err)
		}
		mustClose(t, os.NewFile(uintptr(fd), fmt.Sprintf("/dev/fd/%d", n)))
	}
	for _, w := range []struct{ via, line string }{
		{"/dev/fd/1", "vio\n"}, {"/proc/self/fd/1", "vio\n"},
		{"/dev/fd/2", "vie\n"}, {"/proc/self/fd/2", "vie\n"},
	} {
		fd, err := syscall.Open(w.via, syscall.O_WRONLY, 0)
		if err != nil {
			t.Fatalf("syscall.Open(%s, O_WRONLY): %v", w.via, err)
		}
		if n, err := syscall.Write(fd, []byte(w.line)); err != nil || n != len(w.line) {
			t.Errorf("write through the reopen of %s = %d, %v; want %d, nil", w.via, n, err, len(w.line))
		}
		mustClose(t, os.NewFile(uintptr(fd), w.via))
	}
	w1, err := syscall.Open("/dev/fd/1", syscall.O_WRONLY, 0)
	if err != nil {
		t.Fatalf("syscall.Open(/dev/fd/1, O_WRONLY): %v", err)
	}
	f1 := os.NewFile(uintptr(w1), "/dev/fd/1")
	defer f1.Close()
	via := fmt.Sprintf("/proc/self/fd/%d", w1)
	w2, err := syscall.Open(via, syscall.O_WRONLY, 0)
	if err != nil {
		t.Fatalf("syscall.Open(%s, O_WRONLY) of the fd 1 reopen: %v", via, err)
	}
	if n, err := syscall.Write(w2, []byte("vrr\n")); err != nil || n != 4 {
		t.Errorf("write through the reopen of the fd 1 reopen = %d, %v; want 4, nil", n, err)
	}
	mustClose(t, os.NewFile(uintptr(w2), via))
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	c := exec.Command(exe, "-test.run=^TestDevFdStdioReopen$")
	c.Env = append(os.Environ(), devfdChildEnv+"=1")
	c.Stdout = f1
	if err := c.Run(); err != nil {
		t.Errorf("the child that reopens its stdout (the fd 1 reopen) and writes vch through it: %v", err)
	}
}

// devfdChildEnv asks TestDevFdStdioReopen's child shape of this binary.
const devfdChildEnv = "FSGAPS_DEVFD_CHILD"

// devfdChild is that child: it reopens its own /dev/fd/1 and writes "vch"
// through it before the test framework writes anything, and exits 0 when
// the write answers its full length, 1 otherwise.
func devfdChild() {
	fd, err := syscall.Open("/dev/fd/1", syscall.O_WRONLY, 0)
	if err != nil {
		os.Exit(1)
	}
	if n, err := syscall.Write(fd, []byte("vch\n")); err != nil || n != 4 {
		os.Exit(1)
	}
	os.Exit(0)
}
