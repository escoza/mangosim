// Command seekshut is the seek-under-shutdown test guest
// (host/diskstate_test.go TestSeekShutdownEIO). After an XFS forced
// shutdown lseek fails with EIO (xfs_file_llseek checks xfs_is_shutdown
// first, before any whence handling), as every other op on the shut-down
// filesystem does, whatever the whence and however the seek would end; a
// read-only ext4 does not affect seek, so the same calls there get the
// whence's own EINVAL.
//
// It creates /f, seeks once (Go's wasip1 poll.FD caches the file type at
// the first Seek, so later Seeks are a bare fd_seek; syscall wasip1 passes
// the whence through unvalidated, so whence 9 reaches fd_seek too), prints
// READY, sleeps 200 ms (the fault starts meanwhile), then prints SEEK <off>
// <err> for Seek(0, io.SeekEnd), STAT <err> for f.Stat(), SEEKNEG <err> for
// Seek(-100, io.SeekCurrent) (a negative result) and SEEKBAD <err> for
// Seek(0, 9) (an invalid whence).
package main

import (
	"fmt"
	"io"
	"os"
	"time"
)

func main() {
	f, err := os.OpenFile("/f", os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		fmt.Println("ERR", err)
		return
	}
	f.Write([]byte("hello"))
	f.Seek(0, io.SeekStart)
	fmt.Println("READY")
	time.Sleep(200 * time.Millisecond)
	off, err := f.Seek(0, io.SeekEnd)
	fmt.Println("SEEK", off, err)
	_, err = f.Stat()
	fmt.Println("STAT", err)
	_, err = f.Seek(-100, io.SeekCurrent)
	fmt.Println("SEEKNEG", err)
	_, err = f.Seek(0, 9)
	fmt.Println("SEEKBAD", err)
}
