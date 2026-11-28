// Command calllat is the disk-call latency test guest (host/calllat_test.go).
// It makes each disk call the host wraps, -reps times, one WASI call each
// through package syscall, and prints "OP <call> <ns>" after each, <ns> the
// virtual nanoseconds the call took on the guest's monotonic clock (the
// guest's compute takes none); "ERR <call> <err>" stops it. Then "DONE".
package main

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"syscall"
	"time"
)

func main() {
	reps := flag.Int("reps", 6, "rounds of every call")
	size := flag.Int("size", 16, "bytes each write and pwrite writes")
	flag.Parse()
	if err := os.RemoveAll("/w"); err != nil { // what an earlier incarnation left
		fmt.Println("ERR setup", err)
		return
	}
	if err := os.MkdirAll("/w", 0o755); err != nil {
		fmt.Println("ERR setup", err)
		return
	}
	buf := make([]byte, 16)
	data := bytes.Repeat([]byte("0123456789abcdef"), (*size+15)/16)[:*size]
	var st syscall.Stat_t
	for i := 0; i < *reps; i++ {
		p, d := fmt.Sprintf("/w/f%d", i), fmt.Sprintf("/w/d%d", i)
		var fd, dfd int
		for _, c := range []struct {
			name string
			f    func() error
		}{
			{"mkdir", func() error { return syscall.Mkdir(d, 0o755) }}, // path_create_directory
			{"rmdir", func() error { return syscall.Rmdir(d) }},        // path_remove_directory
			{"open", func() (err error) { // path_open
				fd, err = syscall.Open(p, syscall.O_RDWR|syscall.O_CREAT, 0o644)
				return err
			}},
			{"write", func() error { _, err := syscall.Write(fd, data); return err }},      // fd_write
			{"pwrite", func() error { _, err := syscall.Pwrite(fd, data, 0); return err }}, // fd_pwrite
			{"seek", func() error { _, err := syscall.Seek(fd, 0, 0); return err }},        // fd_seek
			{"read", func() error { _, err := syscall.Read(fd, buf); return err }},         // fd_read
			{"pread", func() error { _, err := syscall.Pread(fd, buf, 0); return err }},    // fd_pread
			{"fstat", func() error { return syscall.Fstat(fd, &st) }},                      // fd_filestat_get
			{"stat", func() error { return syscall.Stat(p, &st) }},                         // path_filestat_get
			{"truncate", func() error { return syscall.Ftruncate(fd, 8) }},                 // fd_filestat_set_size
			{"fsync", func() error { return syscall.Fsync(fd) }},                           // fd_sync
			{"rename", func() error { return syscall.Rename(p, p+"r") }},                   // path_rename
			{"unlink", func() error { return syscall.Unlink(p + "r") }},                    // path_unlink_file
			{"opendir", func() (err error) { // path_open of a directory
				dfd, err = syscall.Open("/w", syscall.O_RDONLY|syscall.O_DIRECTORY, 0)
				return err
			}},
			{"readdir", func() error { _, err := syscall.ReadDir(dfd, make([]byte, 4096), 0); return err }}, // fd_readdir
			{"close", func() error { return syscall.Close(fd) }},                                            // fd_close
			{"closedir", func() error { return syscall.Close(dfd) }},                                        // fd_close
		} {
			t0 := time.Now()
			err := c.f()
			ns := time.Since(t0).Nanoseconds()
			if err != nil {
				fmt.Println("ERR", c.name, err)
				return
			}
			fmt.Println("OP", c.name, ns)
		}
	}
	fmt.Println("DONE")
}
