// Command killfsync is the kill-during-fsync test guest
// (host/killfsync_test.go). Every result is one stdout line.
//
//	-role server  (node 0) prints "RECOVER <n>", the count of whole
//	              "rec <i>" lines at the head of /data/log; listens on 7000
//	              ("LISTEN ok", or "ERR listen <err>") and holds every
//	              accepted connection open; makes the log's name durable
//	              (fsyncs / and /data); then forever appends "rec <i>",
//	              fsyncs the log, prints "ACK <i>" and sleeps 10 ms
//	-sync c       (server) how each record is made durable: fsync (the
//	              default: write, fd_sync), osync (a write to the log opened
//	              O_SYNC), msync (a store into a 4 KiB mapping of the log,
//	              mangosim.msync) or dirsync (record i is the empty file
//	              /data/r<i>: create, close, fd_sync of /data; RECOVER
//	              counts r0, r1, ... present)
//	-role client  (node 1) dials n0:7000 until it connects ("CONNECTED"),
//	              reads until an error ("PEER CLOSED"), and dials again
package main

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"os"
	"time"

	"go.escoza.com/mangosim/mangosim/mmap"
	"go.escoza.com/mangosim/simnet"
)

func main() {
	role := flag.String("role", "server", "server | client")
	how := flag.String("sync", "fsync", "server: fsync | osync | msync | dirsync")
	flag.Parse()
	if *role == "client" {
		client()
		return
	}
	server(*how)
}

func server(how string) {
	if err := os.MkdirAll("/data", 0o755); err != nil {
		fmt.Println("ERR mkdir", err)
		return
	}
	if how == "dirsync" {
		n := 0
		for ; ; n++ {
			if _, err := os.Stat(fmt.Sprintf("/data/r%d", n)); err != nil {
				break
			}
		}
		fmt.Printf("RECOVER %d\n", n)
		listen()
		if err := syncDir("/"); err != nil { // /data's name is durable before any record
			fmt.Println("ERR syncdir", err)
			return
		}
		for i := n; ; i++ {
			f, err := os.Create(fmt.Sprintf("/data/r%d", i))
			if err != nil {
				fmt.Println("ERR create", err)
				return
			}
			f.Close()
			if err := syncDir("/data"); err != nil {
				fmt.Println("ERR sync", err)
				return
			}
			fmt.Println("ACK", i)
			time.Sleep(10 * time.Millisecond)
		}
	}
	b, _ := os.ReadFile("/data/log")
	n, valid := 0, 0
	for {
		want := fmt.Sprintf("rec %d\n", n)
		if !bytes.HasPrefix(b[valid:], []byte(want)) {
			break
		}
		valid += len(want)
		n++
	}
	fmt.Printf("RECOVER %d\n", n)
	listen()
	flags := os.O_RDWR | os.O_CREATE
	if how == "osync" {
		flags |= os.O_SYNC
	}
	f, err := os.OpenFile("/data/log", flags, 0o644)
	if err != nil {
		fmt.Println("ERR open", err)
		return
	}
	if err := f.Truncate(int64(valid)); err != nil {
		fmt.Println("ERR truncate", err)
		return
	}
	if _, err := f.Seek(int64(valid), 0); err != nil {
		fmt.Println("ERR seek", err)
		return
	}
	var m []byte
	if how == "msync" {
		if err := f.Truncate(4096); err != nil {
			fmt.Println("ERR truncate", err)
			return
		}
		if m, err = mmap.Map(f, 0, 4096, true); err != nil {
			fmt.Println("ERR mmap", err)
			return
		}
	}
	for _, d := range []string{"/", "/data"} { // the log's name is durable before any record
		if err := syncDir(d); err != nil {
			fmt.Println("ERR syncdir", err)
			return
		}
	}
	off := valid
	for i := n; ; i++ {
		rec := []byte(fmt.Sprintf("rec %d\n", i))
		switch how {
		case "msync":
			off += copy(m[off:], rec)
			err = mmap.Sync(m)
		case "osync":
			_, err = f.Write(rec) // the write syncs (O_SYNC)
		default:
			if _, err := f.Write(rec); err != nil {
				fmt.Println("ERR write", err)
				return
			}
			err = f.Sync()
		}
		if err != nil {
			fmt.Println("ERR sync", err)
			return
		}
		fmt.Println("ACK", i)
		time.Sleep(10 * time.Millisecond)
	}
}

func listen() {
	l, err := (simnet.Net{}).Listen(7000)
	if err != nil {
		fmt.Println("ERR listen", err)
	} else {
		fmt.Println("LISTEN ok")
		go func() {
			for {
				c, err := l.Accept()
				if err != nil {
					return
				}
				_ = c // held open: the client sees it close only when this process dies
			}
		}()
	}
}

func syncDir(p string) error {
	d, err := os.Open(p)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func client() {
	buf := make([]byte, 64)
	for {
		c, err := (simnet.Net{}).Dial(context.Background(), "tcp", "n0:7000")
		if err != nil {
			time.Sleep(5 * time.Millisecond)
			continue
		}
		fmt.Println("CONNECTED")
		for {
			if _, err := c.Read(buf); err != nil {
				fmt.Println("PEER CLOSED")
				break
			}
		}
		c.Close()
	}
}
