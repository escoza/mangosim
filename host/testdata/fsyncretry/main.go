// Command fsyncretry is a test guest for the failed-fsync models
// (disk.Mode.FsyncErr; host TestFsyncRetryLosesData and
// TestErrseqNewFDSeesPendingError).
//
//	-mode retry   first boot: create /log durably, print ARM, append one
//	              record, fsync, retrying a failed fsync until it returns
//	              nil (at most 5 tries), print ACK, then READ <records in
//	              the page cache> and wait. A boot that finds /log prints
//	              FOUND <records> SIZE <bytes> and exits.
//	-mode errseq  open /f as A and B, print ARM, write through A, fsync A
//	              twice, open C, fsync B twice and C once, and print each
//	              result (ok or EIO) as RESULT A1=.. A2=.. B1=.. B2=.. C1=..
package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"os"
	"syscall"
	"time"
)

var record = []byte("REC-0001\n")

func must(err error) {
	if err != nil {
		fmt.Println("ERR", err)
		os.Exit(1)
	}
}

func res(err error) string {
	switch {
	case err == nil:
		return "ok"
	case errors.Is(err, syscall.EIO):
		return "EIO"
	}
	return err.Error()
}

func syncDir() {
	d, err := os.Open("/")
	must(err)
	must(d.Sync())
	d.Close()
}

func main() {
	mode := flag.String("mode", "retry", "retry or errseq")
	flag.Parse()
	switch *mode {
	case "retry":
		retry()
	case "errseq":
		errseq()
	default:
		must(fmt.Errorf("unknown mode %q", *mode))
	}
}

func retry() {
	if b, err := os.ReadFile("/log"); err == nil {
		fmt.Println("FOUND", bytes.Count(b, record), "SIZE", len(b))
		return
	}
	f, err := os.OpenFile("/log", os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o644)
	must(err)
	must(f.Sync())
	syncDir()
	fmt.Println("ARM")
	_, err = f.Write(record)
	must(err)
	for i := 0; i < 5; i++ {
		if err = f.Sync(); err == nil {
			break
		}
		fmt.Println("SYNCERR", i, res(err))
	}
	if err != nil {
		fmt.Println("GIVEUP")
		return
	}
	fmt.Println("ACK")
	b, err := os.ReadFile("/log")
	must(err)
	fmt.Println("READ", bytes.Count(b, record))
	time.Sleep(time.Hour)
}

func errseq() {
	a, err := os.OpenFile("/f", os.O_CREATE|os.O_RDWR, 0o644)
	must(err)
	must(a.Sync())
	syncDir()
	b, err := os.OpenFile("/f", os.O_RDWR, 0)
	must(err)
	fmt.Println("ARM")
	_, err = a.WriteAt([]byte("data"), 0)
	must(err)
	a1 := a.Sync()
	a2 := a.Sync()
	c, err := os.OpenFile("/f", os.O_RDWR, 0)
	must(err)
	b1 := b.Sync()
	b2 := b.Sync()
	c1 := c.Sync()
	fmt.Printf("RESULT A1=%s A2=%s B1=%s B2=%s C1=%s\n", res(a1), res(a2), res(b1), res(b2), res(c1))
}
