// Command tcponce is a test guest for the arm record of a dropped SYN or FIN
// (host/armctl_test.go): two nodes over simnet, n0 the server on port 9000
// and n1 the client. n0 listens and prints "SERVER listening" (the test's
// arm marker); 100ms later n1 dials once, writes "hello", shuts its write
// side and reads to the end, and n0 accepts once, reads to the end and
// closes. After "SERVER listening" the run sends exactly one SYN (n1->n0),
// one data segment (n1->n0) and two FINs (n1->n0, n0->n1), so with the drop
// coin at 1/2 a seed drops one of the four or none. Each node prints one
// "FINAL ..." line; both then stay alive, so no socket is a dead node's.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"syscall"
	"time"

	"go.escoza.com/mangosim/simnet"
)

func verdict(err error) string {
	switch {
	case err == nil:
		return "ok"
	case errors.Is(err, io.EOF):
		return "eof"
	case errors.Is(err, syscall.ECONNRESET):
		return "reset"
	case errors.Is(err, syscall.EPIPE):
		return "pipe"
	case errors.Is(err, syscall.ETIMEDOUT):
		return "timedout"
	}
	return "err:" + err.Error()
}

func readAll(c net.Conn) error {
	buf := make([]byte, 256)
	for {
		if _, err := c.Read(buf); err != nil {
			return err
		}
	}
}

func server() {
	l, err := (simnet.Net{}).Listen(9000)
	if err != nil {
		fmt.Println("FINAL listen", verdict(err))
		return
	}
	fmt.Println("SERVER listening")
	c, err := l.Accept()
	if err != nil {
		fmt.Println("FINAL accept", verdict(err))
		return
	}
	err = readAll(c)
	c.Close()
	fmt.Printf("FINAL read=%s\n", verdict(err))
}

func client() {
	time.Sleep(100 * time.Millisecond)
	c, err := (simnet.Net{}).Dial(context.Background(), "tcp", "n0:9000")
	if err != nil {
		fmt.Println("FINAL dial", verdict(err))
		return
	}
	c.Write([]byte("hello"))
	h := verdict(c.(interface{ CloseWrite() error }).CloseWrite())
	err = readAll(c)
	c.Close()
	fmt.Printf("FINAL shut=%s read=%s\n", h, verdict(err))
}

func main() {
	id := flag.Int("id", 0, "node id")
	flag.Parse()
	if *id == 0 {
		server()
	} else {
		client()
	}
	time.Sleep(time.Hour) // stay alive: the sockets must not become a dead node's
}
