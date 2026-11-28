// Command killfsync is the kill-during-fsync test guest
// (host/killfsync_test.go). Every result is one stdout line.
//
//	-role server  (node 0) prints "RECOVER <n>", the count of whole
//	              "rec <i>" lines at the head of /data/log; listens on 7000
//	              ("LISTEN ok", or "ERR listen <err>") and holds every
//	              accepted connection open; makes the log's name durable
//	              (fsyncs / and /data); then forever appends "rec <i>",
//	              fsyncs the log, prints "ACK <i>" and sleeps 10 ms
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

	"go.escoza.com/mangosim/simnet"
)

func main() {
	role := flag.String("role", "server", "server | client")
	flag.Parse()
	if *role == "client" {
		client()
		return
	}
	server()
}

func server() {
	if err := os.MkdirAll("/data", 0o755); err != nil {
		fmt.Println("ERR mkdir", err)
		return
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
	f, err := os.OpenFile("/data/log", os.O_RDWR|os.O_CREATE, 0o644)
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
	for _, d := range []string{"/", "/data"} { // the log's name is durable before any record
		if err := syncDir(d); err != nil {
			fmt.Println("ERR syncdir", err)
			return
		}
	}
	for i := n; ; i++ {
		if _, err := f.Write([]byte(fmt.Sprintf("rec %d\n", i))); err != nil {
			fmt.Println("ERR write", err)
			return
		}
		if err := f.Sync(); err != nil {
			fmt.Println("ERR sync", err)
			return
		}
		fmt.Println("ACK", i)
		time.Sleep(10 * time.Millisecond)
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
