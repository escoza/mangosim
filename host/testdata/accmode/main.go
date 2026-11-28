// Command accmode is a test guest for the access mode of an open file (host
// TestAccessMode*): for a file opened O_RDONLY, O_WRONLY, O_RDWR and
// O_WRONLY|O_APPEND it prints what write, pwrite, read, pread, ftruncate
// and fallocate return, one line per mode:
//
//	rdonly write=EBADF pwrite=EBADF ... read=ok pread=ok ftruncate=EINVAL fallocate=EBADF
package main

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

//go:wasmimport wasi_snapshot_preview1 fd_allocate
func fdAllocate(fd int32, offset, length int64) uint32

func res(err error) string {
	switch {
	case err == nil:
		return "ok"
	case errors.Is(err, syscall.EBADF):
		return "EBADF"
	case errors.Is(err, syscall.EINVAL):
		return "EINVAL"
	}
	return err.Error()
}

func errno(e uint32) string {
	if e == 0 {
		return "ok"
	}
	return res(syscall.Errno(e))
}

func main() {
	if err := os.WriteFile("/f", []byte("0123456789"), 0o644); err != nil {
		fmt.Println("ERR", err)
		os.Exit(1)
	}
	for _, m := range []struct {
		name string
		flag int
	}{{"rdonly", os.O_RDONLY}, {"wronly", os.O_WRONLY}, {"rdwr", os.O_RDWR}, {"wronly-append", os.O_WRONLY | os.O_APPEND}} {
		f, err := os.OpenFile("/f", m.flag, 0)
		if err != nil {
			fmt.Println("ERR", err)
			os.Exit(1)
		}
		buf := make([]byte, 4)
		_, werr := f.Write([]byte("ab"))
		_, pwerr := f.WriteAt([]byte("cd"), 0)
		_, rerr := f.Read(buf)
		_, prerr := f.ReadAt(buf, 0)
		terr := f.Truncate(8)
		_, sw := syscall.Write(int(f.Fd()), []byte("x")) // the raw syscall, bypassing os.File
		ferr := fdAllocate(int32(f.Fd()), 0, 20)
		fmt.Printf("%s write=%s pwrite=%s syswrite=%s read=%s pread=%s ftruncate=%s fallocate=%s\n",
			m.name, res(werr), res(pwerr), res(sw), res(rerr), res(prerr), res(terr), errno(ferr))
		f.Close()
	}
	b, _ := os.ReadFile("/f")
	fmt.Printf("content=%q\n", b)
}
