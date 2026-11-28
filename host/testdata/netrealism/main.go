// Command netrealism is a test guest for D10 (host.NetConfig.Close): two
// nodes over simnet, n0 the server on port 9000 and n1 the client.
// -scen picks what the server does before it dies or closes; each node
// prints one "FINAL ..." line with what its socket calls returned, as
// ok | eof | reset | pipe | err:<text>.
//
//	kill   n0 accepts, writes "hello" and sleeps (the test kills it at 1s).
//	       n1 reads to the end (FINAL <read> n=<bytes>), then writes twice
//	       200ms apart (w1=, w2=).
//	exit   as kill, but n0 exits by itself (os.Exit(3)) at 1s.
//	unread n1 writes "ping" that n0 never reads; n0 is killed at 1s.
//	       FINAL <read> on n1.
//	closeunread
//	       n0 writes "A", then "B" 100ms later; n1 reads one byte and closes
//	       with "B" unread. n0 then reads: FINAL <read> on n0.
//	writeafterclose
//	       n1 reads "hello" and closes; n0 writes 500ms and 1s later:
//	       FINAL w1=<> w2=<> on n0.
//	rd, wr, dial, dialw, dialc, restart: D11 (PowerLoss silent), see
//	       silentServer and silentClient; their FINAL lines carry the virtual
//	       seconds the call took.
//	race   n0 accepts, writes "hello" and closes at once; n1 dials, sleeps
//	       -delay and writes "x", then reads to the end. FINAL <read> n=<bytes>
//	       on n1, so a reset that overtakes "hello" and the FIN shows.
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

// readAll reads until an error and returns the byte count and the error.
func readAll(c net.Conn) (int, error) {
	buf := make([]byte, 256)
	n := 0
	for {
		k, err := c.Read(buf)
		n += k
		if err != nil {
			return n, err
		}
	}
}

func write(c net.Conn, s string) string {
	_, err := c.Write([]byte(s))
	return verdict(err)
}

var (
	delay  = flag.Duration("delay", 0, "race: how long n1 waits after dialling before it writes")
	at     = flag.Duration("at", 0, "silent scenarios: when n1 dials (default 50ms); wr/restart: when it writes")
	rdl    = flag.Duration("rdl", 0, "rd: read deadline n1 sets before its blocking read (0 = none)")
	at2    = flag.Duration("at2", 0, "wr: when n1 writes a second time (0 = once only)")
	linger = flag.Duration("linger", 0, "dialw, dialc, wr: how long n1 stays alive after its last FINAL line (0 = exits at once)")
	ldl    = flag.Duration("ldelay", 0, "silent scenarios: how long each incarnation of n0 waits before it listens")
	t0     = time.Now()
)

// secs is the virtual time since the process started, in whole seconds.
func secs() int { return int((time.Since(t0) + 500*time.Millisecond) / time.Second) }

func main() {
	id := flag.Int("id", 0, "node id")
	scen := flag.String("scen", "kill", "kill | exit | unread | closeunread | writeafterclose | race | rd | wr | dial | dialw | dialh | dialc | restart")
	flag.Parse()
	if *id == 0 {
		server(*scen)
	} else {
		client(*scen)
	}
}

func server(scen string) {
	switch scen {
	case "restart", "dial", "dialw", "dialh", "dialc", "wr", "rd":
		silentServer(scen)
		return
	}
	l, err := simnet.Net{}.Listen(9000)
	if err != nil {
		fmt.Println("FINAL listen", verdict(err))
		return
	}
	c, err := l.Accept()
	if err != nil {
		fmt.Println("FINAL accept", verdict(err))
		return
	}
	switch scen {
	case "kill", "exit", "exit137":
		fmt.Println("wrote", write(c, "hello"))
		time.Sleep(time.Second)
		if scen == "exit" {
			fmt.Println("exiting")
			os.Exit(3)
		}
		if scen == "exit137" { // the guest's own exit with a kill's code
			fmt.Println("exiting")
			os.Exit(137)
		}
		time.Sleep(time.Hour)
	case "unread":
		time.Sleep(time.Hour)
	case "closeunread":
		write(c, "A")
		time.Sleep(100 * time.Millisecond)
		write(c, "B")
		time.Sleep(500 * time.Millisecond)
		n, err := readAll(c)
		fmt.Printf("FINAL %s n=%d\n", verdict(err), n)
	case "race":
		write(c, "hello")
		c.Close()
	case "writeafterclose":
		write(c, "hello")
		time.Sleep(500 * time.Millisecond)
		w1 := write(c, "x")
		time.Sleep(500 * time.Millisecond)
		w2 := write(c, "y")
		fmt.Printf("FINAL w1=%s w2=%s\n", w1, w2)
	}
}

func client(scen string) {
	switch scen {
	case "rd", "wr", "dial", "dialw", "dialh", "dialc", "restart":
		silentClient(scen)
		return
	}
	time.Sleep(50 * time.Millisecond)
	var c net.Conn
	var err error
	for i := 0; i < 20; i++ {
		if c, err = (simnet.Net{}).Dial(context.Background(), "tcp", "n0:9000"); err == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err != nil {
		fmt.Println("FINAL dial", verdict(err))
		return
	}
	switch scen {
	case "kill", "exit", "exit137":
		n, err := readAll(c)
		w1 := write(c, "x")
		time.Sleep(200 * time.Millisecond)
		w2 := write(c, "y")
		fmt.Printf("FINAL %s n=%d w1=%s w2=%s\n", verdict(err), n, w1, w2)
	case "unread":
		write(c, "ping")
		n, err := readAll(c)
		fmt.Printf("FINAL %s n=%d\n", verdict(err), n)
	case "closeunread":
		b := make([]byte, 1)
		_, err := c.Read(b)
		time.Sleep(300 * time.Millisecond)
		c.Close()
		fmt.Printf("FINAL read=%s %q closed\n", verdict(err), b)
	case "race":
		time.Sleep(*delay)
		write(c, "x")
		n, err := readAll(c)
		fmt.Printf("FINAL %s n=%d\n", verdict(err), n)
	case "writeafterclose":
		b := make([]byte, 5)
		_, err := io.ReadFull(c, b)
		c.Close()
		fmt.Printf("FINAL read=%s %q closed\n", verdict(err), b)
	}
}

// silentServer waits -ldelay, listens, writes "hello" to each connection and
// keeps it open. It accepts in a loop, so the new incarnation after a
// restart serves a re-dial or a retransmitted SYN. In dial the first
// incarnation is off before the client dials. In dialw and dialc it also
// reads each connection: FINAL srv got=<bytes read> <verdict>, after the
// first byte and again at the end.
func silentServer(scen string) {
	time.Sleep(*ldl)
	l, err := simnet.Net{}.Listen(9000)
	if err != nil {
		fmt.Println("FINAL listen", verdict(err))
		return
	}
	var keep []net.Conn
	for {
		c, err := l.Accept()
		if err != nil {
			fmt.Println("FINAL accept", verdict(err))
			return
		}
		keep = append(keep, c)
		write(c, "hello")
		if scen == "dialw" || scen == "dialh" || scen == "dialc" {
			go func() {
				b := make([]byte, 1)
				n, err := io.ReadFull(c, b)
				fmt.Printf("FINAL srv got=%q %s\n", b[:n], verdict(err))
				_, err = readAll(c)
				fmt.Printf("FINAL srv got=%q then=%s\n", b[:n], verdict(err))
			}()
		}
	}
}

// silentClient dials at -at (default 50ms) and then:
//
//	rd      reads "hello", sets a read deadline -rdl if given, reads on:
//	        FINAL <read> t=<s>.
//	wr      reads "hello", writes "x" at -at (and again at -at2 if set),
//	        reads on: FINAL <read> w1=<> t=<s>.
//	dial    reads "hello": FINAL <read> n=<bytes> t=<s> (dial itself:
//	        FINAL dial <verdict>).
//	dialw   writes "x" right after the dial returns, then as dial; a reset
//	        later gives FINAL w=<> <read> n=<bytes> then=<verdict>.
//	dialh   writes "x" and shuts the write side (FIN) right after the dial
//	        returns, then reads: FINAL h=<> <read> n=<bytes>.
//	dialc   closes right after the dial returns: FINAL closed.
//	restart reads "hello", writes "x" and "y" at -at and 100ms later, re-dials
//	        a second later: FINAL w1= w2= redial=<> n=<bytes>.
func silentClient(scen string) {
	d := 50 * time.Millisecond
	if scen == "dial" || scen == "dialw" || scen == "dialh" || scen == "dialc" {
		d = *at
	}
	time.Sleep(d)
	c, err := (simnet.Net{}).Dial(context.Background(), "tcp", "n0:9000")
	if err != nil {
		fmt.Println("FINAL dial", verdict(err), "t="+fmt.Sprint(secs()))
		return
	}
	switch scen {
	case "dial":
		n, err := io.ReadFull(c, make([]byte, 5))
		fmt.Printf("FINAL %s n=%d t=%d\n", verdict(err), n, secs())
		return
	case "dialw":
		w := write(c, "x")
		n, err := io.ReadFull(c, make([]byte, 5))
		fmt.Printf("FINAL w=%s %s n=%d t=%d\n", w, verdict(err), n, secs())
		_, err = readAll(c)
		fmt.Printf("FINAL w=%s n=%d then=%s\n", w, n, verdict(err))
		time.Sleep(*linger)
		return
	case "dialh":
		w := write(c, "x")
		h := "noshut"
		if cw, ok := c.(interface{ CloseWrite() error }); ok {
			h = verdict(cw.CloseWrite())
		}
		n, err := io.ReadFull(c, make([]byte, 5))
		fmt.Printf("FINAL w=%s h=%s %s n=%d t=%d\n", w, h, verdict(err), n, secs())
		return
	case "dialc":
		c.Close()
		fmt.Println("FINAL closed")
		time.Sleep(*linger)
		return
	}
	b := make([]byte, 5)
	if _, err := io.ReadFull(c, b); err != nil {
		fmt.Println("FINAL hello", verdict(err))
		return
	}
	switch scen {
	case "rd":
		if *rdl > 0 {
			c.SetReadDeadline(time.Now().Add(*rdl))
		}
		n, err := readAll(c)
		fmt.Printf("FINAL %s n=%d t=%d\n", verdict(err), n, secs())
	case "wr":
		time.Sleep(*at - time.Since(t0))
		w1 := write(c, "x")
		if *at2 > 0 {
			time.Sleep(*at2 - time.Since(t0))
			w1 += "," + write(c, "x")
		}
		n, err := readAll(c)
		fmt.Printf("FINAL %s n=%d w1=%s t=%d\n", verdict(err), n, w1, secs())
		time.Sleep(*linger)
	case "restart":
		time.Sleep(*at - time.Since(t0))
		w1 := write(c, "x")
		time.Sleep(100 * time.Millisecond)
		w2 := write(c, "y")
		time.Sleep(time.Second)
		c2, err := (simnet.Net{}).Dial(context.Background(), "tcp", "n0:9000")
		if err != nil {
			fmt.Println("FINAL redial", verdict(err))
			return
		}
		n, err := io.ReadFull(c2, b)
		fmt.Printf("FINAL w1=%s w2=%s redial=%s n=%d\n", w1, w2, verdict(err), n)
	}
}
