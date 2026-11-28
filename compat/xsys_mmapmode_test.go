package compat_test

import (
	"strings"
	"sync"
	"testing"
)

// mmapModeGuest checks the access mode of mmap(2) through the x/sys overlay.
// It prints one line per open mode and flags with, for each prot, what Mmap
// returned and then what a fresh O_RDONLY descriptor reads from the file
// (prot 1 is PROT_READ, 3 is PROT_READ|PROT_WRITE, 2 is PROT_WRITE):
//
//	M <name> prot1=<ok|EACCES|EINVAL> file=<first 8 bytes of /f> prot3=...
//
// Linux: any mmap of an O_WRONLY fd is EACCES; MAP_SHARED with PROT_WRITE of
// an O_RDONLY fd is EACCES; MAP_PRIVATE with PROT_WRITE of an O_RDONLY fd is
// legal (copy-on-write). The overlay offers no MAP_PRIVATE (EINVAL, X7.md),
// so the "rdonly private" line pins that no store reaches the file that way
// either. A mapping that succeeds with PROT_WRITE stores into it and msyncs.
const mmapModeGuest = `package main

import (
	"errors"
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

func res(err error) string {
	switch {
	case err == nil:
		return "ok"
	case errors.Is(err, unix.EACCES):
		return "EACCES"
	case errors.Is(err, unix.EINVAL):
		return "EINVAL"
	}
	return "other:" + err.Error()
}

func must(err error) {
	if err != nil {
		fmt.Println("ERR", err)
		os.Exit(1)
	}
}

func file() string {
	fd, err := unix.Open("/f", unix.O_RDONLY, 0)
	must(err)
	b := make([]byte, 8)
	_, err = unix.Pread(fd, b, 0)
	must(err)
	unix.Close(fd)
	return string(b)
}

func main() {
	must(os.WriteFile("/f", []byte("original-bytes"), 0o644))
	const rw = unix.PROT_READ | unix.PROT_WRITE
	for _, m := range []struct {
		name  string
		mode  int
		flags int
		prots []int
	}{
		{"rdonly shared", unix.O_RDONLY, unix.MAP_SHARED, []int{unix.PROT_READ, rw, unix.PROT_WRITE}},
		{"wronly shared", unix.O_WRONLY, unix.MAP_SHARED, []int{unix.PROT_READ, rw, unix.PROT_WRITE}},
		{"rdonly private", unix.O_RDONLY, unix.MAP_PRIVATE, []int{unix.PROT_READ, rw}},
		{"rdwr shared", unix.O_RDWR, unix.MAP_SHARED, []int{unix.PROT_READ, rw}},
	} {
		line := "M " + m.name
		for _, prot := range m.prots {
			fd, err := unix.Open("/f", m.mode, 0)
			must(err)
			b, err := unix.Mmap(fd, 0, 4096, prot, m.flags)
			line += fmt.Sprintf(" prot%d=%s", prot, res(err))
			if err == nil {
				if prot&unix.PROT_WRITE != 0 {
					copy(b, "STORED!!")
					must(unix.Msync(b, unix.MS_SYNC))
				}
				must(unix.Munmap(b))
			}
			unix.Close(fd)
			line += " file=" + file()
		}
		fmt.Println(line)
	}
}
`

var (
	mmapModeOnce sync.Once
	mmapModeWasm []byte
)

func mmapModeBuild(t *testing.T) []byte {
	t.Helper()
	return xsysGuestBuild(t, &mmapModeOnce, &mmapModeWasm, "mmapmode", mmapModeGuest)
}

// TestXsysMmapAccessMode: Mmap checks the descriptor's access mode as Linux
// does, and a refused or private mapping never writes the file (file= stays
// original). The O_RDWR shared writable case runs last and is the control:
// the same store reaches the file, so the unchanged files before it are the
// check's doing, not a store that never happens.
//
// Invariant: a mapping the descriptor's open mode doesn't permit is refused
// with EACCES before it is registered, so its stores never reach the file.
func TestXsysMmapAccessMode(t *testing.T) {
	r := xsysRun(t, mmapModeBuild(t), 1)
	const orig = " file=original"
	want := []string{
		"M rdonly shared prot1=ok" + orig + " prot3=EACCES" + orig + " prot2=EACCES" + orig,
		"M wronly shared prot1=EACCES" + orig + " prot3=EACCES" + orig + " prot2=EACCES" + orig,
		"M rdonly private prot1=EINVAL" + orig + " prot3=EINVAL" + orig,
		"M rdwr shared prot1=ok" + orig + " prot3=ok file=STORED!!",
	}
	got := xsysLines(r.Trace)
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("guest lines:\n%s\nwant:\n%s\ntrace:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"), r.Trace)
	}
}
