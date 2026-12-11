// Command halfopensrv is a test guest for the half-open connection fault
// (host/halfopen_test.go): two nodes over simnet, n0 the server on port
// 9000 and n1 the client. The server prints READY (-ready ms after it
// starts; the fault window's On line), accepts until the run stops and
// reads each connection to its end in a goroutine that prints every read
// (READ <n> <verdict> n=<bytes> t=<s>; -echo writes each chunk back, -rdl
// sets a read deadline). The client dials 50 ms after it starts, waits
// 10 ms for the handshake (the host's dial returns before the SYN arrives;
// -nowait writes at once, while the host still holds the SYN) and writes
// "req"; it prints each call's verdict (ok | eof | reset | pipe | timedout
// | deadline | err:<text>; t= is the virtual second). By flag
// it writes again later (-w2 ms), opens a second connection later (-dial2
// ms: dial, write, read, close), closes the first at once (-close1), reads
// the first with a deadline (-timeout) and, once that read fails, closes it
// and retries on a second connection (-retry); -off ms prints DONE, the
// window's Off line.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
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
	case errors.Is(err, os.ErrDeadlineExceeded):
		return "deadline"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "refused"
	}
	return "err:" + err.Error()
}

var t0 = time.Now()

// secs is the virtual time since the process started, in whole seconds.
func secs() int { return int((time.Since(t0) + 500*time.Millisecond) / time.Second) }

func sleepMs(ms int) { time.Sleep(time.Duration(ms) * time.Millisecond) }

// nowait skips the handshake wait: the caller writes while the host still
// holds its SYN (endpoint.synWait).
var nowait = flag.Bool("nowait", false, "client: write right after the dial, before the handshake completes")

// dial connects and waits 10 ms for the handshake, so the connection is
// established when the caller writes (-nowait: at once). nil when the dial
// failed.
func dial(tag string) net.Conn {
	c, err := (simnet.Net{}).Dial(context.Background(), "tcp", "n0:9000")
	if err != nil {
		fmt.Printf("DIAL %s %s\n", tag, verdict(err))
		return nil
	}
	fmt.Printf("DIAL %s ok\n", tag)
	if !*nowait {
		sleepMs(10)
	}
	return c
}

// readOnce reads once and prints the verdict with the byte count and time.
func readOnce(c net.Conn, tag string) {
	buf := make([]byte, 64)
	n, err := c.Read(buf)
	fmt.Printf("READ %s %s n=%d t=%d\n", tag, verdict(err), n, secs())
}

// second opens the retry connection: dial, write, read, close.
func second() {
	c2 := dial("c2")
	if c2 == nil {
		return
	}
	_, err := c2.Write([]byte("req"))
	fmt.Printf("W c2 %s\n", verdict(err))
	readOnce(c2, "c2")
	_ = c2.Close()
	fmt.Println("CLOSED c2")
}

func runClient(w2Ms, dial2Ms, offMs int, close1, retry bool, timeout time.Duration) {
	if offMs > 0 {
		go func() { sleepMs(offMs); fmt.Println("DONE") }()
	}
	sleepMs(50)
	c := dial("c1")
	if c == nil {
		time.Sleep(time.Hour)
		return
	}
	_, err := c.Write([]byte("req"))
	fmt.Printf("W c1 %s\n", verdict(err))
	if dial2Ms > 0 {
		go func() { sleepMs(dial2Ms); second() }()
	}
	if w2Ms > 0 {
		go func() {
			sleepMs(w2Ms)
			_, err := c.Write([]byte("req2"))
			fmt.Printf("W2 c1 %s\n", verdict(err))
		}()
	}
	switch {
	case close1:
		_ = c.Close()
		fmt.Println("CLOSED c1")
	default:
		if timeout > 0 {
			_ = c.SetReadDeadline(time.Now().Add(timeout))
		}
		readOnce(c, "c1")
		if retry {
			_ = c.Close()
			fmt.Println("CLOSED c1")
			second()
		}
	}
	time.Sleep(time.Hour)
}

func runServer(readyMs int, echo bool, rdl time.Duration) {
	ln, err := (simnet.Net{}).Listen(9000)
	if err != nil {
		fmt.Println("FINAL listen", verdict(err))
		return
	}
	sleepMs(readyMs)
	fmt.Println("READY")
	for n := 1; ; n++ {
		c, err := ln.Accept()
		if err != nil {
			fmt.Printf("ACCEPT-END %s\n", verdict(err))
			time.Sleep(time.Hour)
			return
		}
		fmt.Printf("ACCEPTED %d\n", n)
		go func(idx int, conn net.Conn) {
			if rdl > 0 {
				_ = conn.SetReadDeadline(time.Now().Add(rdl))
			}
			buf := make([]byte, 64)
			for {
				k, err := conn.Read(buf)
				if k > 0 && echo {
					_, werr := conn.Write(buf[:k])
					fmt.Printf("WRITE %d %s\n", idx, verdict(werr))
				}
				fmt.Printf("READ %d %s n=%d t=%d\n", idx, verdict(err), k, secs())
				if err != nil {
					return
				}
			}
		}(n, c)
	}
}

func main() {
	id := flag.Int("id", 0, "node id: 0 server, 1 client")
	readyMs := flag.Int("ready", 20, "server: ms before READY")
	echo := flag.Bool("echo", false, "server: write each chunk back")
	rdl := flag.Duration("rdl", 0, "server: read deadline per connection (0 = none)")
	w2Ms := flag.Int("w2", 0, "client: ms after the first write to write again (0 = none)")
	dial2Ms := flag.Int("dial2", 0, "client: ms after the first write to open a second connection (0 = none)")
	close1 := flag.Bool("close1", false, "client: close the first connection right after the write")
	timeout := flag.Duration("timeout", 0, "client: read deadline on the first connection, from its write (0 = none)")
	retry := flag.Bool("retry", false, "client: once the first read fails, close it and retry on a second connection")
	offMs := flag.Int("off", 0, "client: ms after start to print DONE (0 = never)")
	flag.Parse()
	if *id == 0 {
		runServer(*readyMs, *echo, *rdl)
		return
	}
	runClient(*w2Ms, *dial2Ms, *offMs, *close1, *retry, *timeout)
}
