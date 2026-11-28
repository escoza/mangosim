// Command spinwrite is the Config.SpinYield test guest (host/spinyield_test.go):
// a loop of non-blocking host calls (an fd_write per iteration) that never
// blocks, so without the knob virtual time stays frozen while it runs. It is
// built with the stdoverlay "exec" set, for -mode child. Results are
// "RESULT ..." lines on stdout; the loop writes "e<i>" lines to stderr.
//
//	-mode spin   goroutine B sleeps 10ms, then sets a flag; main sleeps -at,
//	             then writes "e<i>" to stderr for i < -n (0 = forever) unless
//	             B has run: RESULT spun i=<n> bran=<bool>
//	-mode peer   two nodes over simnet: n1 listens on 9000 and prints
//	             "RESULT tick <ms>" every 100ms; n0 dials it and reads, and on
//	             a read error logs it to stderr and reads again, forever (the
//	             paxi reader after a peer dies)
//	-mode child  runs itself as a child in -mode spin (forever) and waits
//	-mode fsync  forever: -every writes, then an fsync of a file
//	-mode sleep  forever: -every writes, then time.Sleep(1ms)
package main

import (
	"context"
	"flag"
	"fmt"
	"net"
	"os"
	"os/exec"
	"sync/atomic"
	"time"

	"go.escoza.com/mangosim/simnet"
)

var (
	mode  = flag.String("mode", "spin", "spin | peer | child | fsync | sleep")
	id    = flag.Int("id", 0, "node id (peer)")
	n     = flag.Int("n", 0, "spin: iterations, 0 = forever")
	at    = flag.Duration("at", 0, "spin: virtual time to sleep before the loop")
	every = flag.Int("every", 100, "fsync, sleep: writes per block")
	t0    = time.Now()
)

func res(f string, a ...any) { fmt.Printf("RESULT "+f+"\n", a...) }

func main() {
	flag.Parse()
	switch *mode {
	case "spin":
		spin()
	case "peer":
		peer()
	case "child":
		c := exec.Command(os.Args[0], "-mode", "spin")
		c.Stderr = os.Stderr
		res("child %v", c.Run())
	case "fsync":
		f, err := os.Create("f")
		if err != nil {
			res("create %v", err)
			return
		}
		for i := 0; ; i++ {
			fmt.Fprintf(os.Stderr, "e%d\n", i)
			if i%*every == 0 {
				f.Sync()
			}
		}
	case "sleep":
		for i := 0; ; i++ {
			fmt.Fprintf(os.Stderr, "e%d\n", i)
			if i%*every == 0 {
				time.Sleep(time.Millisecond)
			}
		}
	}
}

func spin() {
	var bran atomic.Bool
	go func() {
		time.Sleep(10 * time.Millisecond)
		bran.Store(true)
	}()
	if *at > 0 {
		time.Sleep(*at)
	}
	i := 0
	for ; (*n == 0 || i < *n) && !bran.Load(); i++ {
		fmt.Fprintf(os.Stderr, "e%d\n", i)
	}
	res("spun i=%d bran=%v", i, bran.Load())
}

func peer() {
	if *id == 1 {
		l, err := (simnet.Net{}).Listen(9000)
		if err != nil {
			res("listen %v", err)
			return
		}
		go func() {
			for {
				c, err := l.Accept()
				if err != nil {
					return
				}
				_ = c // held open; n0 reads from it
			}
		}()
		for {
			time.Sleep(100 * time.Millisecond)
			res("tick %d", time.Since(t0)/time.Millisecond)
		}
	}
	var c net.Conn
	for {
		var err error
		if c, err = (simnet.Net{}).Dial(context.Background(), "tcp", "n1:9000"); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	res("dialed")
	buf := make([]byte, 64)
	for {
		if _, err := c.Read(buf); err != nil {
			fmt.Fprintf(os.Stderr, "read error: %v\n", err)
		}
	}
}
