// Command enospcretry is the fsync-cost test guest (host/synccost_test.go).
// Results are "RESULT ..." lines on stdout; times are virtual nanoseconds on
// the guest's monotonic clock (its compute takes none).
//
//	-mode retry  sleeps -at, then retries until a 4 KiB append lands, at most
//	             -cap times. One try creates /d/tmp, writes 4 KiB to it,
//	             fsyncs it, closes and unlinks it; when the create itself
//	             fails (a full disk under xfs or posix) it fsyncs /d instead,
//	             so every try makes exactly one fsync. Prints
//	             "RESULT ok iters=<n> start=<ns> end=<ns>" when an append
//	             lands, "RESULT stuck iters=<cap> start=<ns> end=<ns>" at the cap
//	-mode entry  times each fsync entry point once, on a file holding 4 KiB:
//	             "RESULT <call> <ns>" for fsync (fd_sync), fdatasync
//	             (fd_datasync), msync (mangosim.msync of a writable mapping),
//	             osync (a write to an O_SYNC file) and dirsync (fd_sync of
//	             a directory); "RESULT ERR <call> <err>" stops it
//	-mode short  writes 1000 bytes to a new O_SYNC file, sleeps -at (into a
//	             full disk), then times one O_SYNC pwrite of 16 KiB at offset
//	             1000, which lands a short prefix and fails:
//	             "RESULT short <ns> <landed> <err>"
package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"syscall"
	"time"

	"go.escoza.com/mangosim/mangosim/mmap"
)

var t0 = time.Now()

func now() int64 { return time.Since(t0).Nanoseconds() }

func main() {
	mode := flag.String("mode", "retry", "retry | entry | short")
	at := flag.Duration("at", 0, "retry: virtual time to sleep before the loop")
	tries := flag.Int("cap", 10000, "retry: most tries")
	flag.Parse()
	if err := os.MkdirAll("/d", 0o755); err != nil {
		fmt.Println("RESULT ERR mkdir", err)
		return
	}
	switch *mode {
	case "retry":
		time.Sleep(*at)
		retry(*tries)
	case "entry":
		entry()
	case "short":
		short(*at)
	}
}

func retry(tries int) {
	buf := make([]byte, 4096)
	start := now()
	for i := 1; i <= tries; i++ {
		f, err := os.Create("/d/tmp")
		if err != nil {
			if d, err := os.Open("/d"); err == nil {
				d.Sync()
				d.Close()
			}
			continue
		}
		_, werr := f.Write(buf)
		f.Sync()
		f.Close()
		os.Remove("/d/tmp")
		if werr == nil {
			fmt.Printf("RESULT ok iters=%d start=%d end=%d\n", i, start, now())
			return
		}
	}
	fmt.Printf("RESULT stuck iters=%d start=%d end=%d\n", tries, start, now())
}

//go:wasmimport wasi_snapshot_preview1 fd_datasync
func fdDatasync(fd int32) uint32

func entry() {
	f, err := os.OpenFile("/d/f", os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		fmt.Println("RESULT ERR open", err)
		return
	}
	if _, err := f.Write(make([]byte, 4096)); err != nil {
		fmt.Println("RESULT ERR write", err)
		return
	}
	m, err := mmap.Map(f, 0, 4096, true)
	if err != nil {
		fmt.Println("RESULT ERR mmap", err)
		return
	}
	g, err := os.OpenFile("/d/f", os.O_RDWR|os.O_SYNC, 0)
	if err != nil {
		fmt.Println("RESULT ERR open O_SYNC", err)
		return
	}
	d, err := os.Open("/d")
	if err != nil {
		fmt.Println("RESULT ERR open dir", err)
		return
	}
	for _, c := range []struct {
		name string
		f    func() error
	}{
		{"fsync", f.Sync},
		{"fdatasync", func() error {
			if e := fdDatasync(int32(f.Fd())); e != 0 {
				return syscall.Errno(e)
			}
			return nil
		}},
		{"msync", func() error { m[0] = 'm'; return mmap.Sync(m) }},
		{"osync", func() error { _, err := g.WriteAt([]byte("o"), 1); return err }},
		{"dirsync", d.Sync},
	} {
		a := now()
		if err := c.f(); err != nil {
			fmt.Println("RESULT ERR", c.name, err)
			return
		}
		fmt.Println("RESULT", c.name, now()-a)
	}
	if err := errors.Join(mmap.Unmap(m), f.Close(), g.Close(), d.Close()); err != nil {
		fmt.Println("RESULT ERR close", err)
	}
}

// short is the O_SYNC write's short-write path (host fdWrite's sync of the
// landed prefix before it returns the error).
func short(at time.Duration) {
	g, err := os.OpenFile("/d/s", os.O_RDWR|os.O_CREATE|os.O_SYNC, 0o644)
	if err != nil {
		fmt.Println("RESULT ERR open O_SYNC", err)
		return
	}
	if _, err := g.Write(make([]byte, 1000)); err != nil {
		fmt.Println("RESULT ERR write", err)
		return
	}
	time.Sleep(at)
	a := now()
	n, err := g.WriteAt(make([]byte, 16384), 1000)
	fmt.Println("RESULT short", now()-a, n, err != nil)
	g.Close()
}
