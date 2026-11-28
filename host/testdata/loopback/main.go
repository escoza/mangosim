// Command loopback is a test guest that uses only the stock
// net, net/http and net/http/httptest packages: no simnet. Built with
// the stdoverlay "net" set, its loopback sockets go through the host; built
// without it they stay in Go's in-guest fake network (net/net_fake.go).
//
// It prints one line per outcome:
//
//	ADDR <httptest listener address>
//	KEEPALIVE ok=<n> err=<n>       200 requests on one keep-alive client
//	FRESH ok=<n> err=<n>           20 requests, each on a new connection
//	REMOTE <server's view of the client address>
//	LISTEN0 <addr>                 net.Listen("tcp", ":0")
//	LISTEN6 <addr>                 net.Listen("tcp", "[::1]:0")
//	LOCALHOST <ok|error>           a dial to localhost:<LISTEN0's port>
//	REQERR <error>                 every failed request (in the counts too)
//	FINAL done
//
// -mode port0 instead listens on :0 three times, closing the first before
// the third ("PORTS a b c"); -mode unreach dials 8.8.8.8:53 ("UNREACH
// <error>"); -mode foreign listens on 10.0.0.99:0 (another address than the
// node's: "FOREIGN <error>") and then on the node's own 10.0.0.1:0 ("OWNIP
// <addr>"); -n and -fresh change the request counts; -timeout sets the
// client's http.Client.Timeout; -mode sockopt sets every TCP socket option
// on an accepted and a dialled connection ("SOCKOPT <side> <option>
// <ok|error>" per call).
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"time"
)

func main() {
	mode := flag.String("mode", "all", "all | port0 | unreach | foreign | sockopt")
	n := flag.Int("n", 200, "keep-alive requests")
	fresh := flag.Int("fresh", 20, "requests on fresh connections")
	timeout := flag.Duration("timeout", 0, "http.Client.Timeout (0: none)")
	flag.Parse()
	switch *mode {
	case "port0":
		port0()
	case "unreach":
		c, err := net.Dial("tcp", "8.8.8.8:53")
		if err == nil {
			c.Close()
		}
		fmt.Println("UNREACH", errStr(err))
	case "foreign":
		l, err := net.Listen("tcp", "10.0.0.99:0")
		if err == nil {
			l.Close()
		}
		fmt.Println("FOREIGN", errStr(err))
		l, err = net.Listen("tcp", "10.0.0.1:0")
		if err != nil {
			fmt.Println("OWNIP error", err)
		} else {
			fmt.Println("OWNIP", l.Addr())
			l.Close()
		}
	case "sockopt":
		sockopt()
	default:
		all(*n, *fresh, *timeout)
	}
	fmt.Println("FINAL done")
}

// sockopt sets the options a server or client sets on Linux (etcd's
// keepalive listener checks the first two) on both ends of one connection.
func sockopt() {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		fmt.Println("SOCKOPT listen error", err)
		return
	}
	defer l.Close()
	acc := make(chan net.Conn, 1)
	go func() {
		c, err := l.Accept()
		if err != nil {
			fmt.Println("SOCKOPT accept error", err)
		}
		acc <- c
	}()
	d, err := net.Dial("tcp", l.Addr().String())
	if err != nil {
		fmt.Println("SOCKOPT dial error", err)
		return
	}
	defer d.Close()
	a := <-acc
	if a == nil {
		return
	}
	defer a.Close()
	for _, side := range []struct {
		name string       // which end
		c    *net.TCPConn // that end
	}{{"accepted", a.(*net.TCPConn)}, {"dialled", d.(*net.TCPConn)}} {
		for _, o := range []struct {
			name string       // option
			set  func() error // sets it
		}{
			{"keepalive", func() error { return side.c.SetKeepAlive(true) }},
			{"keepaliveperiod", func() error { return side.c.SetKeepAlivePeriod(30 * time.Second) }},
			{"nodelay", func() error { return side.c.SetNoDelay(true) }},
			{"linger", func() error { return side.c.SetLinger(0) }},
			{"readbuffer", func() error { return side.c.SetReadBuffer(1 << 16) }},
			{"writebuffer", func() error { return side.c.SetWriteBuffer(1 << 16) }},
		} {
			fmt.Println("SOCKOPT", side.name, o.name, errStr(o.set()))
		}
	}
}

func errStr(err error) string {
	if err == nil {
		return "ok"
	}
	return err.Error()
}

func port0() {
	var ports []string
	var ls []net.Listener
	for i := 0; i < 3; i++ {
		if i == 2 {
			ls[0].Close()
		}
		l, err := net.Listen("tcp", ":0")
		if err != nil {
			fmt.Println("LISTENERR", err)
			return
		}
		ls = append(ls, l)
		ports = append(ports, l.Addr().String())
	}
	fmt.Println("PORTS", strings.Join(ports, " "))
}

func all(n, fresh int, timeout time.Duration) {
	var remote string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		remote = r.RemoteAddr
		io.WriteString(w, "hello "+r.URL.Path)
	}))
	defer srv.Close()
	fmt.Println("ADDR", srv.Listener.Addr())

	get := func(c *http.Client, i int) error {
		resp, err := c.Get(fmt.Sprintf("%s/%d", srv.URL, i))
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		if err != nil {
			return err
		}
		if want := fmt.Sprintf("hello /%d", i); string(b) != want {
			return fmt.Errorf("body %q, want %q", b, want)
		}
		return nil
	}
	count := func(name string, c *http.Client, k int, after func()) {
		ok, bad := 0, 0
		for i := 0; i < k; i++ {
			if err := get(c, i); err != nil {
				bad++
				fmt.Println("REQERR", err)
			} else {
				ok++
			}
			if after != nil {
				after()
			}
		}
		fmt.Printf("%s ok=%d err=%d\n", name, ok, bad)
	}
	ka := &http.Client{Timeout: timeout}
	count("KEEPALIVE", ka, n, nil)
	tr := &http.Transport{DisableKeepAlives: true}
	count("FRESH", &http.Client{Transport: tr, Timeout: timeout}, fresh, nil)
	fmt.Println("REMOTE", remote)

	l0, err := net.Listen("tcp", ":0")
	if err != nil {
		fmt.Println("LISTEN0 error", err)
		return
	}
	defer l0.Close()
	fmt.Println("LISTEN0", l0.Addr())
	l6, err := net.Listen("tcp", "[::1]:0")
	if err != nil {
		fmt.Println("LISTEN6 error", err)
	} else {
		fmt.Println("LISTEN6", l6.Addr())
		l6.Close()
	}
	acc := make(chan error, 1)
	go func() {
		c, err := l0.Accept()
		if err == nil {
			_, err = io.WriteString(c, "hi")
			c.Close()
		}
		acc <- err
	}()
	_, port, _ := net.SplitHostPort(l0.Addr().String())
	c, err := net.DialTimeout("tcp", "localhost:"+port, 5*time.Second)
	if err != nil {
		fmt.Println("LOCALHOST", err)
		return
	}
	b, err := io.ReadAll(c)
	c.Close()
	if err == nil && string(b) != "hi" {
		err = errors.New("read " + string(b))
	}
	if aerr := <-acc; err == nil {
		err = aerr
	}
	fmt.Println("LOCALHOST", errStr(err))
	os.Stdout.Sync()
}
