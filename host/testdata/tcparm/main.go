// Command tcparm is a test guest for the arm window's control segments
// (host/armctl_test.go): two nodes over simnet, n0 the server on port 9000
// and n1 the client. n0 listens at once and accepts in a loop; its main
// goroutine sleeps 100ms and prints "READY" (the test's arm marker), sleeps
// 300ms and prints "PAUSE" (the Off marker), sleeps 300ms and prints "READY"
// again (the window reopens). n1 dials at 1ms (before the window opens),
// 200ms and 300ms (armed), 500ms (closed by PAUSE) and 800ms (reopened),
// each counted from the start of its run, and writes "hello", shuts its
// write side and reads to the end. Each connection sends one SYN (n1->n0),
// one data segment (n1->n0) and two FINs (n1->n0, then n0->n1) in that
// window state: with a latency of 1-4ms and an RTO of 20ms, a connection
// whose every segment is dropped is done about 50ms after its dial, before
// the next marker or dial. n1 prints one "FINAL <dial> ..." line per
// connection; both nodes then stay alive, so no socket is a dead node's.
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
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				fmt.Println("FINAL accept", verdict(err))
				return
			}
			go func(c net.Conn) {
				readAll(c)
				c.Close()
			}(c)
		}
	}()
	time.Sleep(100 * time.Millisecond)
	fmt.Println("READY")
	time.Sleep(300 * time.Millisecond)
	fmt.Println("PAUSE")
	time.Sleep(300 * time.Millisecond)
	fmt.Println("READY")
}

// dialTimes is when n1 dials, from the start of its run, by window state:
// before the window opens, armed (twice), closed by PAUSE, reopened.
var dialTimes = []time.Duration{time.Millisecond, 200 * time.Millisecond, 300 * time.Millisecond, 500 * time.Millisecond, 800 * time.Millisecond}

func client() {
	start := time.Now() // the node's clock, virtual in a run
	for i, at := range dialTimes {
		if d := at - time.Since(start); d > 0 {
			time.Sleep(d)
		}
		c, err := (simnet.Net{}).Dial(context.Background(), "tcp", "n0:9000")
		if err != nil {
			fmt.Printf("FINAL %d dial %s\n", i, verdict(err))
			continue
		}
		c.Write([]byte("hello"))
		h := verdict(c.(interface{ CloseWrite() error }).CloseWrite())
		err = readAll(c)
		c.Close()
		fmt.Printf("FINAL %d shut=%s read=%s\n", i, h, verdict(err))
	}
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
