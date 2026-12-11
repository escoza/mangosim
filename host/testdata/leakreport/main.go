// leakreport is the guest of TestLeakHookReport (host/leakstub_test.go).
// Built with stdoverlay.Net and stdoverlay.Leak, it opens K loopback TCP
// connections, parks one goroutine in net.Conn.Read on each accepted fd,
// prints their fds, and calls os.Exit.
package main

import (
	"flag"
	"fmt"
	"net"
	"os"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"
)

var (
	leakKeepConns []net.Conn      // keeps accepted and dialed conns alive past GC during settle
	leakSink      [][]byte        // keeps -pad allocations live on the heap
	leakBallast   []*leakHeapNode // keeps heap live so low GCPercent triggers GC assist during stack alloc
)

// leakHeapNode pads the live heap for GC-assist scheduling tests.
type leakHeapNode struct {
	next *leakHeapNode // links nodes so GC scans them
	pad  [128]byte     // per-node heap weight
}

func makeHeap(n int) {
	var head *leakHeapNode
	for i := 0; i < n; i++ {
		head = &leakHeapNode{next: head}
		leakBallast = append(leakBallast, head)
	}
}

func parkSocketReader(c net.Conn) {
	var buf [1]byte
	_, _ = c.Read(buf[:])
}

func deepPark(depth int, ch chan struct{}) {
	if depth > 0 {
		deepPark(depth-1, ch)
		return
	}
	<-ch
}

func parkStackFillers(count, depth int) {
	ch := make(chan struct{})
	for i := 0; i < count; i++ {
		go deepPark(depth, ch)
	}
}

func makeLoopbackConns(k int) (srvConns []net.Conn, fds []string) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		panic(err)
	}
	accepted := make(chan net.Conn, k)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			accepted <- c
		}
	}()

	srvConns = make([]net.Conn, 0, k)
	fds = make([]string, 0, k)
	for i := 0; i < k; i++ {
		c, err := net.Dial("tcp", ln.Addr().String())
		if err != nil {
			panic(err)
		}
		leakKeepConns = append(leakKeepConns, c)
		sc := <-accepted
		leakKeepConns = append(leakKeepConns, sc)
		srvConns = append(srvConns, sc)
		rc, err := sc.(*net.TCPConn).SyscallConn()
		if err != nil {
			panic(err)
		}
		var sfd int
		if err := rc.Control(func(fd uintptr) {
			sfd = int(fd)
		}); err != nil {
			panic(err)
		}
		fds = append(fds, strconv.Itoa(sfd))
	}
	_ = ln.Close()
	wg.Wait()
	return srvConns, fds
}

func deepExit(depth, code int) {
	if depth > 0 {
		var frame [128]byte
		frame[0] = byte(depth)
		deepExit(depth-1, code)
		_ = frame[0]
		return
	}
	os.Exit(code)
}

func main() {
	mode := flag.String("mode", "", "mode: default (empty), bypass, corrupt, toctou")
	readers := flag.Int("readers", 0, "number of socket readers to park")
	pad := flag.Int("pad", 0, "heap allocations and stack depth before os.Exit")
	code := flag.Int("code", 0, "exit code")
	code2 := flag.Int("code2", 0, "second goroutine exit code (bypass mode)")
	settleMs := flag.Int("settlems", 250, "expected settle ms (corrupt/toctou modes)")
	flag.Parse()

	switch *mode {
	case "bypass":
		srvConns, fds := makeLoopbackConns(2)
		for _, sc := range srvConns {
			go parkSocketReader(sc)
		}
		time.Sleep(10 * time.Millisecond)
		fmt.Println("FDS", strings.Join(fds, ","))
		go func() {
			time.Sleep(50 * time.Millisecond)
			os.Exit(*code2)
		}()
		os.Exit(*code)

	case "corrupt":
		srvConns, fds := makeLoopbackConns(2)
		for _, sc := range srvConns {
			go parkSocketReader(sc)
		}
		parkStackFillers(900, 40)
		makeHeap(5000)
		time.Sleep(10 * time.Millisecond)
		fmt.Println("FDS", strings.Join(fds, ","))
		debug.SetGCPercent(5)
		settle := time.Duration(*settleMs) * time.Millisecond
		go func() {
			os.Exit(0)
		}()
		go func() {
			time.Sleep(settle)
			_ = srvConns[1].Close()
			runtime.Gosched()
		}()
		os.Exit(0)

	case "toctou":
		srvConns, fds := makeLoopbackConns(2)
		for _, sc := range srvConns {
			go parkSocketReader(sc)
		}
		parkStackFillers(200, 30)
		makeHeap(5000)
		time.Sleep(10 * time.Millisecond)
		fmt.Println("FDS", strings.Join(fds, ","))
		debug.SetGCPercent(5)
		settle := time.Duration(*settleMs) * time.Millisecond
		go func() {
			time.Sleep(settle)
			_ = srvConns[1].Close()
		}()
		os.Exit(0)
	}

	if *readers > 0 {
		srvConns, fds := makeLoopbackConns(*readers)
		for _, sc := range srvConns {
			go parkSocketReader(sc)
		}
		// Give every reader goroutine a turn on the single wasip1 thread so
		// all K readers block in netpoll before os.Exit runs.
		time.Sleep(10 * time.Millisecond)
		fmt.Println("FDS", strings.Join(fds, ","))
	}
	for i := 0; i < *pad; i++ {
		leakSink = append(leakSink, make([]byte, 32))
	}
	if *pad > 0 {
		deepExit(20, *code)
	}
	os.Exit(*code)
}
