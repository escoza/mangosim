// Command probesrv is a test guest for the silent-prober network fault
// (host/probe_test.go): two nodes over simnet, n0 the server on port 9000
// and n1 the client. Flags select pre-window dials, armed dials, whether
// the server accepts past the first armed client, writes to accepted conns,
// closes them, closes the listener, prints Off/reopen markers, or exits.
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
	}
	return "err:" + err.Error()
}

func main() {
	id := flag.Int("id", 0, "node id: 0 server, 1 client")
	srv := flag.Int("srv", 0, "node id of server (other node is client)")
	listeners := flag.Int("listeners", 1, "number of listening ports starting at 9000")
	pre := flag.Int("pre", 0, "client dials before READY")
	clients := flag.Int("clients", 1, "client dials after READY")
	gapMs := flag.Int("gap", 30, "ms between client dials")
	acceptMore := flag.Bool("accept-more", true, "keep accepting after the first armed client")
	acceptDelayMs := flag.Int("accept-delay", 0, "ms to sleep after each accept before calling Accept again")
	writes := flag.Int("writes", 0, "chunks the server writes to each armed conn")
	closeConn := flag.Bool("close-conn", false, "server closes each armed conn right after writing")
	closeLis := flag.Bool("close-lis", false, "server closes the listener after the prober arrives")
	offMs := flag.Int("off", 0, "ms after READY to print DONE")
	clientOffMs := flag.Int("client-off", 0, "ms from client start to print DONE")
	reopenMs := flag.Int("reopen", 0, "ms after READY to print READY again")
	exitMs := flag.Int("exit", 0, "ms after READY to exit")
	acceptStartMs := flag.Int("accept-start", 0, "ms after READY before the server starts accepting (dials queue in the backlog meanwhile)")
	flag.Parse()

	if *id != *srv {
		runClient(*srv, *listeners, *pre, *clients, *gapMs, *clientOffMs)
		return
	}
	runServer(*listeners, *pre, *acceptMore, *acceptDelayMs, *writes, *closeConn, *closeLis, *offMs, *reopenMs, *exitMs, *acceptStartMs)
}

func runClient(srv, listeners, pre, clients, gapMs, clientOffMs int) {
	if clientOffMs > 0 {
		go func() {
			time.Sleep(time.Duration(clientOffMs) * time.Millisecond)
			fmt.Println("DONE")
		}()
	}
	dial := func(port int, tag string) {
		c, err := (simnet.Net{}).Dial(context.Background(), "tcp", fmt.Sprintf("n%d:%d", srv, port))
		if err != nil {
			fmt.Printf("DIAL %s err=%s\n", tag, verdict(err))
			return
		}
		_, _ = c.Write([]byte("hi"))
		_ = c.Close()
		fmt.Printf("DIAL %s ok\n", tag)
	}
	time.Sleep(5 * time.Millisecond)
	for i := range pre {
		dial(9000, fmt.Sprintf("pre%d", i))
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(45 * time.Millisecond)
	for i := range clients {
		for j := range listeners {
			tag := fmt.Sprintf("c%d", i)
			if listeners > 1 {
				tag = fmt.Sprintf("c%d:%d", i, 9000+j)
			}
			dial(9000+j, tag)
		}
		time.Sleep(time.Duration(gapMs) * time.Millisecond)
	}
	time.Sleep(time.Hour)
}

func runServer(listeners, pre int, acceptMore bool, acceptDelayMs, writes int, closeConn, closeLis bool, offMs, reopenMs, exitMs, acceptStartMs int) {
	lns := make([]net.Listener, listeners)
	for i := range listeners {
		ln, err := (simnet.Net{}).Listen(9000 + i)
		if err != nil {
			fmt.Println("LISTEN err:", err)
			return
		}
		lns[i] = ln
	}
	ln := lns[0]
	for i := range pre {
		c, err := ln.Accept()
		if err != nil {
			fmt.Println("PRE-ACCEPT err:", err)
			return
		}
		_, _ = io.ReadAll(c)
		_ = c.Close()
		fmt.Printf("PRE %d ok\n", i)
	}
	time.Sleep(20 * time.Millisecond)
	fmt.Println("READY")
	if offMs > 0 {
		go func() {
			time.Sleep(time.Duration(offMs) * time.Millisecond)
			fmt.Println("DONE")
		}()
	}
	if reopenMs > 0 {
		go func() {
			time.Sleep(time.Duration(reopenMs) * time.Millisecond)
			fmt.Println("READY")
		}()
	}
	if exitMs > 0 {
		go func() {
			time.Sleep(time.Duration(exitMs) * time.Millisecond)
			os.Exit(0)
		}()
	}
	if closeLis {
		go func() {
			time.Sleep(90 * time.Millisecond)
			_ = ln.Close()
			fmt.Println("LISTENER closed")
		}()
	}
	serve := func(l net.Listener) {
		for n := 1; ; n++ {
			c, err := l.Accept()
			if err != nil {
				fmt.Printf("ACCEPT-END %s\n", verdict(err))
				time.Sleep(time.Hour)
				return
			}
			fmt.Printf("ACCEPTED %d\n", n)
			go func(idx int, conn net.Conn) {
				for range writes {
					_, _ = conn.Write([]byte("hello"))
					time.Sleep(5 * time.Millisecond)
				}
				if closeConn {
					_ = conn.Close()
					fmt.Printf("CLOSED %d\n", idx)
					return
				}
				var buf [64]byte
				for {
					_, err := conn.Read(buf[:])
					if err != nil {
						fmt.Printf("READ %d err=%s\n", idx, verdict(err))
						return
					}
				}
			}(n, c)
			if !acceptMore {
				time.Sleep(time.Hour)
				return
			}
			if acceptDelayMs > 0 {
				time.Sleep(time.Duration(acceptDelayMs) * time.Millisecond)
			}
		}
	}
	if acceptStartMs > 0 {
		// Every listener starts accepting at the same instant, so backlogged
		// dials are accepted together.
		time.Sleep(time.Duration(acceptStartMs) * time.Millisecond)
	}
	for _, extra := range lns[1:] {
		go serve(extra)
	}
	serve(ln)
}
