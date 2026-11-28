// Command osyncshort is the O_SYNC short-write test guest
// (host/disk_test.go TestOSyncShortWriteSyncsPrefix). An O_SYNC write that
// a full disk cuts short must leave its landed prefix durable, as Linux's
// generic_write_sync syncs the bytes a short write wrote.
//
// First boot: create /f with 1000 bytes durably, print READY, sleep 200 ms
// (the disk fills meanwhile), then write 16384 bytes at offset 1000 through
// an O_SYNC fd with one pwrite (syscall.Pwrite) and print WROTE <n> <err>,
// then sleep. A boot that finds /f prints FOUND SIZE <n>.
package main

import (
	"fmt"
	"os"
	"syscall"
	"time"
)

func must(err error) {
	if err != nil {
		fmt.Println("ERR", err)
		os.Exit(1)
	}
}

func main() {
	if b, err := os.ReadFile("/f"); err == nil {
		fmt.Println("FOUND SIZE", len(b))
		return
	}
	f, err := os.OpenFile("/f", os.O_CREATE|os.O_RDWR, 0o644)
	must(err)
	_, err = f.Write(make([]byte, 1000))
	must(err)
	must(f.Sync())
	d, err := os.Open("/")
	must(err)
	must(d.Sync())
	d.Close()
	f.Close()
	fmt.Println("READY")
	time.Sleep(200 * time.Millisecond)
	g, err := os.OpenFile("/f", os.O_RDWR|os.O_SYNC, 0)
	must(err)
	buf := make([]byte, 16384)
	for i := range buf {
		buf[i] = 'x'
	}
	n, err := syscall.Pwrite(int(g.Fd()), buf, 1000)
	fmt.Println("WROTE", n, err)
	time.Sleep(time.Hour)
}
