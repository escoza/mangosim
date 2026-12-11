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
//	-mode reads  sleeps 1ms (a real block), then calls time.Since -n times and
//	             time.Now -now times: RESULT reads
//	-mode gosched  a goroutine sleeps an hour (a pending timer); main calls
//	             runtime.Gosched -n times (0 = forever), and with -blk sleep
//	             or fsync blocks every -every rounds; with -blk child it then
//	             runs itself in -mode spin -n 1 and waits; with -blk wait4 it
//	             starts that child with -at 1s (still asleep at the wait, in
//	             every scheduling order) and waits by a direct syscall.Wait4:
//	             RESULT wait4 <err>, then RESULT gosched i=<n>
package main

import (
	"context"
	"flag"
	"fmt"
	"net"
	"os"
	"os/exec"
	"runtime"
	"sync/atomic"
	"syscall"
	"time"

	"go.escoza.com/mangosim/simnet"
)

var (
	mode  = flag.String("mode", "spin", "spin | peer | child | fsync | sleep | gosched")
	id    = flag.Int("id", 0, "node id (peer)")
	n     = flag.Int("n", 0, "spin: iterations, 0 = forever")
	at    = flag.Duration("at", 0, "spin: virtual time to sleep before the loop")
	every = flag.Int("every", 100, "fsync, sleep: writes per block; gosched: rounds per block")
	now   = flag.Int("now", 0, "reads: time.Now calls after the time.Since calls")
	blk   = flag.String("blk", "", "gosched: \"\" (never block), sleep, fsync, child or wait4")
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
	case "gosched":
		gosched()
	case "reads":
		t1 := time.Now()
		time.Sleep(time.Millisecond)
		var d time.Duration
		for i := 0; i < *n; i++ {
			d += time.Since(t1)
		}
		var u int64
		for i := 0; i < *now; i++ {
			u += time.Now().UnixNano()
		}
		res("reads %d %d", d, u)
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

// gosched yields with a timer pending, so each scheduling round reads the
// monotonic clock (Go's checkTimers): the clock-read streak node.monoReads
// counts. With -blk sleep or fsync it really blocks every -every rounds;
// with -blk child its only block is the wait for a child, after the loop
// (os.Process.Wait's poll_oneoff block on the proc_waitfd fd); with -blk
// wait4 it is a direct syscall.Wait4, which parks in mangosim.proc_wait.
func gosched() {
	go func() { time.Sleep(time.Hour) }()
	var f *os.File
	if *blk == "fsync" {
		var err error
		if f, err = os.Create("f"); err != nil {
			res("create %v", err)
			return
		}
	}
	i := 0
	for ; *n == 0 || i < *n; i++ {
		runtime.Gosched()
		if (*blk == "sleep" || f != nil) && i%*every == *every-1 {
			if f != nil {
				f.Sync()
			} else {
				time.Sleep(time.Millisecond)
			}
		}
	}
	if *blk == "child" {
		c := exec.Command(os.Args[0], "-mode", "spin", "-n", "1")
		c.Stderr = os.Stderr
		res("child %v", c.Run())
	}
	if *blk == "wait4" {
		c := exec.Command(os.Args[0], "-mode", "spin", "-at", "1s", "-n", "1")
		c.Stderr = os.Stderr
		err := c.Start()
		if err == nil {
			// The child sleeps 1s of virtual time before its loop, and
			// virtual time cannot pass while the parent runs, so in every
			// scheduling order it has not run at the wait: proc_wait parks
			// the guest until it exits.
			_, err = syscall.Wait4(c.Process.Pid, nil, 0, nil)
		}
		res("wait4 %v", err)
	}
	res("gosched i=%d", i)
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
