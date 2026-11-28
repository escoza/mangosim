// Command partdrop is a test guest for host.NetConfig.PartitionDrops after
// the heal: two nodes over simnet, n0 the server on port 9000 and n1
// the client. The tests cut n1->n0 (one way) around n1's write, so n1's
// socket is aborted after the RTO and n0's end is half-open. Each node
// prints one "FINAL ..." line; t= is virtual milliseconds since start. Both
// nodes stay alive after FINAL, so the aborted socket is never a dead
// node's.
//
//	half   n1 dials at 50ms, reads "hello", writes "x" at -wr and reads to
//	       the end: FINAL read=<verdict> t=<ms>. n0 accepts, writes "hello",
//	       and at -pat does -peer:
//	         write  writes "y" (and "z" with -twice), reads to the end:
//	                FINAL write w=<> read=<> t=
//	         read   reads to the end with a -rdl deadline: FINAL read=<> t=
//	         shut   shuts its write side (FIN), reads: FINAL shut h=<> read=<> t=
//	         close  closes: FINAL closed t=
//	syn    n1 dials at -wr and writes "x" at once (the SYN is held by the
//	       cut, the data is dropped), reads to the end, then re-dials at
//	       -redial and reads "hello": FINAL first=<> redial=<> n=<bytes>.
//	       n0 accepts in a loop and writes "hello" to each: FINAL accepted=<n>.
//	nats8  the NATS seed 8 pattern: n1's route (dialled at 50ms) writes "r1"
//	       at -wr inside the cut and is aborted; n1 then re-dials every
//	       250ms, writes "r2" and waits for "hello". n0 keeps the first
//	       route, pings it ("p") at -pat after the heal and reads with a 1s
//	       deadline; every later connection it accepts gets "hello" and must
//	       send "r2" within 2s: FINAL ping=<> t=<ms> redials=<verdicts>.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"sync"
	"syscall"
	"time"

	"go.escoza.com/mangosim/simnet"
)

var (
	scen   = flag.String("scen", "half", "half | syn | nats8")
	peer   = flag.String("peer", "write", "half: what n0 does at -pat (write | read | shut | close)")
	wr     = flag.Duration("wr", 600*time.Millisecond, "when n1 writes (half, nats8) or dials (syn)")
	pat    = flag.Duration("pat", time.Second, "half, nats8: when n0 acts on the half-open socket")
	rdl    = flag.Duration("rdl", time.Second, "half -peer read: n0's read deadline after -pat")
	redial = flag.Duration("redial", 2*time.Second, "syn: when n1 re-dials")
	report = flag.Duration("report", 3*time.Second, "syn, nats8: when n0 prints FINAL")
	twice  = flag.Bool("twice", false, "half -peer write: n0 writes a second segment right after the first")
	t0     = time.Now()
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
	case errors.Is(err, os.ErrDeadlineExceeded):
		return "deadline"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "refused"
	case errors.Is(err, syscall.ETIMEDOUT):
		return "timedout"
	}
	return "err:" + err.Error()
}

// ms is the virtual time since start in milliseconds.
func ms() int { return int(time.Since(t0) / time.Millisecond) }

// until sleeps until virtual time d since start.
func until(d time.Duration) { time.Sleep(d - time.Since(t0)) }

func readAll(c net.Conn) error {
	buf := make([]byte, 256)
	for {
		if _, err := c.Read(buf); err != nil {
			return err
		}
	}
}

func dial() (net.Conn, error) {
	return simnet.Net{}.Dial(context.Background(), "tcp", "n0:9000")
}

func main() {
	id := flag.Int("id", 0, "node id")
	flag.Parse()
	l := net.Listener(nil)
	if *id == 0 {
		var err error
		if l, err = (simnet.Net{}).Listen(9000); err != nil {
			fmt.Println("FINAL listen", verdict(err))
			return
		}
	}
	switch {
	case *scen == "half" && *id == 0:
		halfServer(l)
	case *scen == "half":
		halfClient()
	case *scen == "syn" && *id == 0:
		synServer(l)
	case *scen == "syn":
		synClient()
	case *scen == "nats8" && *id == 0:
		natsServer(l)
	case *scen == "nats8":
		natsClient()
	}
	time.Sleep(time.Hour) // stay alive: the sockets must not become a dead node's
}

func halfServer(l net.Listener) {
	c, err := l.Accept()
	if err != nil {
		fmt.Println("FINAL accept", verdict(err))
		return
	}
	c.Write([]byte("hello"))
	until(*pat)
	switch *peer {
	case "write":
		_, err := c.Write([]byte("y"))
		if *twice && err == nil {
			_, err = c.Write([]byte("z"))
		}
		w := verdict(err)
		fmt.Printf("FINAL write w=%s read=%s t=%d\n", w, verdict(readAll(c)), ms())
	case "read":
		c.SetReadDeadline(t0.Add(*pat + *rdl))
		fmt.Printf("FINAL read=%s t=%d\n", verdict(readAll(c)), ms())
	case "shut":
		h := verdict(c.(interface{ CloseWrite() error }).CloseWrite())
		fmt.Printf("FINAL shut h=%s read=%s t=%d\n", h, verdict(readAll(c)), ms())
	case "close":
		c.Close()
		fmt.Printf("FINAL closed t=%d\n", ms())
	}
}

func halfClient() {
	time.Sleep(50 * time.Millisecond)
	c, err := dial()
	if err != nil {
		fmt.Println("FINAL dial", verdict(err))
		return
	}
	if _, err := io.ReadFull(c, make([]byte, 5)); err != nil {
		fmt.Println("FINAL hello", verdict(err))
		return
	}
	until(*wr)
	c.Write([]byte("x"))
	fmt.Printf("FINAL read=%s t=%d\n", verdict(readAll(c)), ms())
}

func synServer(l net.Listener) {
	var mu sync.Mutex
	n := 0
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			n++
			mu.Unlock()
			c.Write([]byte("hello"))
		}
	}()
	until(*report)
	mu.Lock()
	fmt.Printf("FINAL accepted=%d\n", n)
	mu.Unlock()
}

func synClient() {
	until(*wr)
	c, err := dial()
	if err != nil {
		fmt.Println("FINAL dial", verdict(err))
		return
	}
	c.Write([]byte("x"))
	first := verdict(readAll(c))
	until(*redial)
	c2, err := dial()
	if err != nil {
		fmt.Printf("FINAL first=%s redial=%s n=0\n", first, verdict(err))
		return
	}
	n, err := io.ReadFull(c2, make([]byte, 5))
	fmt.Printf("FINAL first=%s redial=%s n=%d\n", first, verdict(err), n)
}

func natsServer(l net.Listener) {
	c0, err := l.Accept()
	if err != nil {
		fmt.Println("FINAL accept", verdict(err))
		return
	}
	c0.Write([]byte("hello"))
	var mu sync.Mutex
	var redials []string
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				c.Write([]byte("hello"))
				c.SetReadDeadline(time.Now().Add(2 * time.Second))
				_, err := io.ReadFull(c, make([]byte, 2))
				mu.Lock()
				redials = append(redials, verdict(err))
				mu.Unlock()
			}()
		}
	}()
	until(*pat)
	c0.Write([]byte("p"))
	c0.SetReadDeadline(time.Now().Add(time.Second))
	ping, t := verdict(readAll(c0)), ms()
	until(*report)
	mu.Lock()
	fmt.Printf("FINAL ping=%s t=%d redials=%s\n", ping, t, strings.Join(redials, ","))
	mu.Unlock()
}

func natsClient() {
	time.Sleep(50 * time.Millisecond)
	c, err := dial()
	if err != nil {
		fmt.Println("FINAL dial", verdict(err))
		return
	}
	io.ReadFull(c, make([]byte, 5))
	until(*wr)
	c.Write([]byte("r1"))
	readAll(c) // the abort
	for ms() < int(*report/time.Millisecond) {
		c, err := dial()
		if err == nil {
			c.Write([]byte("r2"))
			if _, err = io.ReadFull(c, make([]byte, 5)); err == nil {
				fmt.Printf("FINAL route=ok t=%d\n", ms())
				return
			}
		}
		time.Sleep(250 * time.Millisecond)
	}
	fmt.Println("FINAL route=down")
}
