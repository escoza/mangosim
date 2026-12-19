// Package udpwild is the mangosim exec fixture for wildcard-bound sockets
// (TestExecUDPWild): a UDP listener on no IP, 0.0.0.0 or [::] is reached by
// a send to a loopback address of its port (127.0.0.1, the address Go
// rewrites a wildcard dial to, and 127.0.0.1 for a v4-only receiver and ::1
// for a v6-only one as the source a wildcard-bound client's datagram
// carries), the wildcard slots are per family (a udp4 wildcard and a udp6
// one of one port bind side by side, as Linux's two-sockets dual-stack
// server does; a v6-only [::] listener hears no v4 send), a datagram to a
// non-loopback address arrives nowhere, a specific bind of the address is
// the one such a send reaches, binds that overlap a wildcard holder are
// refused with EADDRINUSE as bind(2) without SO_REUSEADDR refuses them, a
// closed wildcard socket's port re-binds, and a wildcard TCP listener is
// reached by a loopback dial. The same tests pass natively.
package udpwild

import (
	"bufio"
	"errors"
	"fmt"
	"net"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

// replyDeadline is how long a client or a server waits for its datagram; a
// real network hop is faster, and the simulated one (no net faults under
// exec) is faster still, so a miss is a lost packet, not slowness.
const replyDeadline = 2 * time.Second

// quietDeadline is how long a listener listens to prove it heard nothing.
const quietDeadline = 250 * time.Millisecond

// serve echoes n datagrams back to their sources and sends the first
// problem (or "" when all n went through) on errs, so a goroutine never
// logs after its test has ended. A datagram whose source is not a loopback
// address is a problem: Linux never shows a wildcard address as a peer, and
// the simulation's wildcard rule says 127.0.0.1 (v4 or v4-mapped receiver)
// or ::1 (a v6-only one). wantSource pins it exactly when the kernel and
// the rule agree on one address (nil: any loopback).
func serve(conn net.PacketConn, n int, wantSource net.IP, errs chan<- string) {
	b := make([]byte, 512)
	for i := 0; i < n; i++ {
		if err := conn.SetReadDeadline(time.Now().Add(replyDeadline)); err != nil {
			errs <- "server deadline: " + err.Error()
			return
		}
		got, from, err := conn.ReadFrom(b)
		if err != nil {
			errs <- "server read: " + err.Error()
			return
		}
		if from == nil {
			errs <- "server read: no source address"
			return
		}
		ua, ok := from.(*net.UDPAddr)
		if !ok || ua.Port == 0 {
			errs <- fmt.Sprintf("server read from %v: not an address with a port", from)
			return
		}
		if wantSource != nil {
			if !ua.IP.Equal(wantSource) {
				errs <- fmt.Sprintf("server read from %v, want source %v", from, wantSource)
				return
			}
		} else if !ua.IP.IsLoopback() {
			errs <- fmt.Sprintf("server read from %v: source is not loopback", from)
			return
		}
		if string(b[:got]) != "ping" {
			errs <- fmt.Sprintf("server read %q, want %q", b[:got], "ping")
			return
		}
		if err := conn.SetWriteDeadline(time.Now().Add(replyDeadline)); err != nil {
			errs <- "server write deadline: " + err.Error()
			return
		}
		if _, err := conn.WriteTo([]byte("pong"), from); err != nil {
			errs <- "server write: " + err.Error()
			return
		}
	}
	errs <- ""
}

// waitServe collects a serve result and fails on a problem.
func waitServe(t *testing.T, errs <-chan string) {
	t.Helper()
	if msg := <-errs; msg != "" {
		t.Fatal(msg)
	}
}

// quiet is the negation of serve: it reads the connection until
// quietDeadline and reports on errs the datagram that arrived, or "" when
// none did. Only an unconnected listener is quiet-proof: Linux reports an
// ICMP error to a connected one, an unconnected one keeps listening.
func quiet(conn net.PacketConn, errs chan<- string) {
	b := make([]byte, 512)
	if err := conn.SetReadDeadline(time.Now().Add(quietDeadline)); err != nil {
		errs <- "quiet deadline: " + err.Error()
		return
	}
	n, from, err := conn.ReadFrom(b)
	if err == nil {
		errs <- fmt.Sprintf("heard %q from %v, want nothing", b[:n], from)
		return
	}
	errs <- ""
}

// waitQuiet collects a quiet result and fails on a datagram.
func waitQuiet(t *testing.T, errs <-chan string) {
	t.Helper()
	if msg := <-errs; msg != "" {
		t.Fatal(msg)
	}
}

// readDatagram is a client's one datagram read, with the reply deadline.
func readDatagram(t *testing.T, conn net.PacketConn) []byte {
	t.Helper()
	b := make([]byte, 512)
	if err := conn.SetReadDeadline(time.Now().Add(replyDeadline)); err != nil {
		t.Fatal(err)
	}
	n, _, err := conn.ReadFrom(b)
	if err != nil {
		t.Fatalf("client read: %v", err)
	}
	return b[:n]
}

// readConn is a connected client's one read, with the reply deadline.
func readConn(t *testing.T, conn net.Conn) []byte {
	t.Helper()
	if err := conn.SetReadDeadline(time.Now().Add(replyDeadline)); err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 512)
	n, err := conn.Read(b)
	if err != nil {
		t.Fatalf("client read: %v", err)
	}
	return b[:n]
}

// TestWildcardListenReached: a listener on no IP, 0.0.0.0 or [::] answers a
// client that sends to the address the listener reports (Go rewrites a
// wildcard dial to loopback before the network runs) and a client that
// sends to 127.0.0.1:port.
func TestWildcardListenReached(t *testing.T) {
	for _, addr := range []string{":0", "0.0.0.0:0", "[::]:0"} {
		ln, err := net.ListenPacket("udp", addr)
		if err != nil {
			t.Fatalf("ListenPacket(%q): %v", addr, err)
		}
		port := ln.LocalAddr().(*net.UDPAddr).Port
		if port == 0 {
			t.Fatalf("ListenPacket(%q): no port in %v", addr, ln.LocalAddr())
		}
		errs := make(chan string, 1)
		go serve(ln, 2, nil, errs)

		// A connected client (net.Dial), the address the listener reports.
		c, err := net.Dial("udp", ln.LocalAddr().String())
		if err != nil {
			t.Fatalf("%q: Dial(%q): %v", addr, ln.LocalAddr(), err)
		}
		if n, err := c.Write([]byte("ping")); err != nil || n != len("ping") {
			t.Fatalf("%q: client write: %d, %v", addr, n, err)
		}
		if got := string(readConn(t, c)); got != "pong" {
			t.Fatalf("%q: dial client read %q, want %q", addr, got, "pong")
		}
		c.Close()

		// An unconnected one (net.DialUDP) sending to 127.0.0.1:port.
		c2, err := net.DialUDP("udp", nil, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port})
		if err != nil {
			t.Fatalf("%q: DialUDP 127.0.0.1:%d: %v", addr, port, err)
		}
		if n, err := c2.Write([]byte("ping")); err != nil || n != len("ping") {
			t.Fatalf("%q: client write: %d, %v", addr, n, err)
		}
		if got := string(readConn(t, c2)); got != "pong" {
			t.Fatalf("%q: dialudp client read %q, want %q", addr, got, "pong")
		}
		c2.Close()

		ln.Close()
		waitServe(t, errs)
	}
}

// TestSpecificBindWins: a specific bind of 127.0.0.1:p and a wildcard bind
// of 0.0.0.0:p on one port; a send to 127.0.0.1:p reaches the specific
// listener, whether the wildcard bind was refused (Linux without
// SO_REUSEADDR, the error the test tolerates) or accepted (the simulated
// one, or Linux with SO_REUSEADDR: the specific address shadows the
// wildcard one).
func TestSpecificBindWins(t *testing.T) {
	specific, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatal(err)
	}
	defer specific.Close()
	port := specific.LocalAddr().(*net.UDPAddr).Port

	wild, werr := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4zero, Port: port})
	wildBound := werr == nil
	if werr != nil {
		if !errors.Is(werr, syscall.EADDRINUSE) {
			t.Fatalf("wildcard bind of 0.0.0.0:%d: %v, want success or EADDRINUSE", port, werr)
		}
		t.Logf("wildcard bind of 0.0.0.0:%d refused with EADDRINUSE, as bind(2) without SO_REUSEADDR", port)
	} else {
		defer wild.Close()
	}

	errs := make(chan string, 1)
	go serve(specific, 1, nil, errs)
	c, err := net.DialUDP("udp", nil, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if n, err := c.Write([]byte("ping")); err != nil || n != len("ping") {
		t.Fatalf("client write: %d, %v", n, err)
	}
	if got := string(readConn(t, c)); got != "pong" {
		t.Fatalf("client read %q, want %q", got, "pong")
	}
	waitServe(t, errs)

	if wildBound {
		// The specific address was the one the send reached: the wildcard
		// listener heard nothing.
		if err := wild.SetReadDeadline(time.Now().Add(quietDeadline)); err != nil {
			t.Fatal(err)
		}
		b := make([]byte, 512)
		if _, _, err := wild.ReadFrom(b); err == nil {
			t.Fatalf("the wildcard listener read %q on 127.0.0.1:%d: the specific bind did not win", b[:1], port)
		}
	}
}

// TestBindOverlapRefused: a wildcard bind holds its port against any other
// bind of it, as bind(2) without SO_REUSEADDR does: 0.0.0.0:p then [::]:p,
// and 0.0.0.0:p then 127.0.0.1:p, are EADDRINUSE.
func TestBindOverlapRefused(t *testing.T) {
	first, err := net.ListenPacket("udp", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	port := first.LocalAddr().(*net.UDPAddr).Port

	for _, addr := range []string{"[::]:" + fmt.Sprint(port), "127.0.0.1:" + fmt.Sprint(port)} {
		second, serr := net.ListenPacket("udp", addr)
		if serr == nil {
			second.Close()
			t.Fatalf("ListenPacket(%q) on a port 0.0.0.0:%d holds: bound, want EADDRINUSE", addr, port)
		}
		if !errors.Is(serr, syscall.EADDRINUSE) {
			t.Fatalf("ListenPacket(%q): %v, want EADDRINUSE", addr, serr)
		}
	}
}

// TestWildcardClientGetsReply: the probe's quic-go shape — a client bound to
// a wildcard address (net.IPv4zero for the v4 server, IPv6unspecified for
// the dual-stack one a nil-IP server is) sends to a server bound to no IP
// or to 127.0.0.1, and the server's reply to the source it read arrives.
// The connected client's write and the unconnected one's send both carry a
// loopback source, and for the 127.0.0.1 server that source is 127.0.0.1.
func TestWildcardClientGetsReply(t *testing.T) {
	for _, serverAddr := range []string{"", "127.0.0.1:0"} {
		var la *net.UDPAddr
		if serverAddr != "" {
			la = &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0}
		}
		srv, err := net.ListenUDP("udp", la)
		if err != nil {
			t.Fatalf("server %q: %v", serverAddr, err)
		}
		// The nil-IP server is dual-stack: its reported address is the
		// loopback of its family (127.0.0.1 in the simulated network, [::]
		// on Linux), so its client binds the wildcard of that family and
		// the source the server reads is whichever the route picks.
		clientIP := net.IPv6unspecified
		wantSource := net.IP(nil)
		if serverAddr != "" {
			// The 127.0.0.1 server is IPv4: the source its client's
			// datagram carries is 127.0.0.1 exactly, the kernel's route and
			// the simulation's rule agree.
			clientIP = net.IPv4zero
			wantSource = net.IPv4(127, 0, 0, 1)
		}

		t.Run("connected", func(t *testing.T) {
			errs := make(chan string, 1)
			go serve(srv, 1, wantSource, errs)
			c, err := net.DialUDP("udp", &net.UDPAddr{IP: clientIP, Port: 0}, srv.LocalAddr().(*net.UDPAddr))
			if err != nil {
				t.Fatalf("client %v: %v", clientIP, err)
			}
			defer c.Close()
			if n, err := c.Write([]byte("ping")); err != nil || n != len("ping") {
				t.Fatalf("client write: %d, %v", n, err)
			}
			if got := string(readConn(t, c)); got != "pong" {
				t.Fatalf("client read %q, want %q", got, "pong")
			}
			waitServe(t, errs)
		})

		t.Run("unconnected", func(t *testing.T) {
			errs := make(chan string, 1)
			go serve(srv, 1, wantSource, errs)
			c, err := net.ListenUDP("udp", &net.UDPAddr{IP: clientIP, Port: 0})
			if err != nil {
				t.Fatalf("client %v: %v", clientIP, err)
			}
			defer c.Close()
			if _, err := c.WriteToUDP([]byte("ping"), srv.LocalAddr().(*net.UDPAddr)); err != nil {
				t.Fatalf("client send: %v", err)
			}
			got := string(readDatagram(t, c))
			if got != "pong" {
				t.Fatalf("client read %q, want %q", got, "pong")
			}
			waitServe(t, errs)
		})

		srv.Close()
	}
}

// TestSourceIsLoopback: the source a server reads for a wildcard-bound
// client is the loopback of its own family — 127.0.0.1 for an IPv4 server
// and ::1 for a v6-only one — not the wildcard address the client is bound
// to, which no reply could answer.
func TestSourceIsLoopback(t *testing.T) {
	for _, shape := range []struct {
		network  string
		serverIP net.IP
		clientIP net.IP
		want     net.IP
	}{
		{"udp4", net.IPv4(127, 0, 0, 1), net.IPv4zero, net.IPv4(127, 0, 0, 1)},
		{"udp6", net.IPv6loopback, net.IPv6unspecified, net.IPv6loopback},
	} {
		srv, err := net.ListenUDP(shape.network, &net.UDPAddr{IP: shape.serverIP, Port: 0})
		if err != nil {
			t.Fatalf("%s server: %v", shape.network, err)
		}
		defer srv.Close()

		errs := make(chan string, 1)
		go func() {
			b := make([]byte, 512)
			if err := srv.SetReadDeadline(time.Now().Add(replyDeadline)); err != nil {
				errs <- err.Error()
				return
			}
			_, from, err := srv.ReadFrom(b)
			if err != nil {
				errs <- "server read: " + err.Error()
				return
			}
			ua, ok := from.(*net.UDPAddr)
			if !ok {
				errs <- fmt.Sprintf("server read from %v, not a UDP address", from)
				return
			}
			if !ua.IP.Equal(shape.want) {
				errs <- fmt.Sprintf("server read from %v, want source %v", ua, shape.want)
				return
			}
			if err := srv.SetWriteDeadline(time.Now().Add(replyDeadline)); err != nil {
				errs <- err.Error()
				return
			}
			if _, err := srv.WriteTo([]byte("pong"), from); err != nil {
				errs <- "server write: " + err.Error()
				return
			}
			errs <- ""
		}()

		c, err := net.ListenUDP(shape.network, &net.UDPAddr{IP: shape.clientIP, Port: 0})
		if err != nil {
			t.Fatalf("%s client: %v", shape.network, err)
		}
		if _, err := c.WriteToUDP([]byte("ping"), srv.LocalAddr().(*net.UDPAddr)); err != nil {
			t.Fatalf("%s client send: %v", shape.network, err)
		}
		if got := string(readDatagram(t, c)); got != "pong" {
			t.Fatalf("%s: client read %q, want %q", shape.network, got, "pong")
		}
		c.Close()
		waitServe(t, errs)
	}
}

// TestFamilySplitBinds: the wildcard slots are per family, as on Linux: a
// v4 wildcard and a v6 one of one port bind side by side (the two-sockets
// dual-stack server), a specific bind conflicts only with its family's slot
// (a v4 wildcard does not hold [::1] against a bind of it), and a second
// wildcard bind of one family is still EADDRINUSE.
func TestFamilySplitBinds(t *testing.T) {
	v4, err := net.ListenPacket("udp4", ":0")
	if err != nil {
		t.Fatal(err)
	}
	defer v4.Close()
	port := v4.LocalAddr().(*net.UDPAddr).Port

	// A v6-only wildcard beside a v4 one: the slots differ.
	v6, err := net.ListenPacket("udp6", "[::]:"+fmt.Sprint(port))
	if err != nil {
		t.Fatalf("udp6 [::]:%d beside udp4 :%d: %v", port, port, err)
	}
	v6.Close()

	// A specific v6 bind beside a v4 wildcard: only the v6 slot would
	// refuse it, and no v6 slot is held.
	spec, err := net.ListenPacket("udp", "[::1]:"+fmt.Sprint(port))
	if err != nil {
		t.Fatalf("udp [::1]:%d beside udp4 :%d: %v", port, port, err)
	}
	spec.Close()

	// A second wildcard bind of the same family is still refused.
	dup, err := net.ListenPacket("udp4", "0.0.0.0:"+fmt.Sprint(port))
	if err == nil {
		dup.Close()
		t.Fatalf("udp4 0.0.0.0:%d on a port a udp4 wildcard holds: bound, want EADDRINUSE", port)
	}
	if !errors.Is(err, syscall.EADDRINUSE) {
		t.Fatalf("udp4 0.0.0.0:%d: %v, want EADDRINUSE", port, err)
	}
}

// TestV6OnlyWildcardHearsNoV4: a udp6 listener on [::] is v6-only
// (IPV6_V6ONLY, as Go sets for udp6), so a datagram sent to 127.0.0.1:port
// finds no socket: Linux delivers nothing and the v6-only listener hears
// nothing within quietDeadline.
func TestV6OnlyWildcardHearsNoV4(t *testing.T) {
	ln, err := net.ListenPacket("udp6", "[::]:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	port := ln.LocalAddr().(*net.UDPAddr).Port

	errs := make(chan string, 1)
	go quiet(ln, errs)

	c, err := net.ListenPacket("udp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.WriteTo([]byte("ping"), &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port}); err != nil {
		t.Logf("send to 127.0.0.1:%d: %v (a refused send is fine)", port, err)
	}
	waitQuiet(t, errs)
}

// TestNoDeliveryToNonLocal: a datagram to an address that is not the node's
// own goes nowhere, as before the wildcard rule and as on Linux (where it
// leaves for another host): a wildcard-bound listener does not hear a send
// to TEST-NET-1, nor to another node's 10.0.0.2 — a send without a route
// fails, which is fine. The 10.0.0.2 shape is asserted only under the
// simulated network (runtime.GOOS wasip1): a native box may own or route
// 10.0.0.x, and then Linux's wildcard listener does hear a send to it, so
// the drop there is the fake's own fact.
func TestNoDeliveryToNonLocal(t *testing.T) {
	for _, dst := range []string{"192.0.2.1", "10.0.0.2"} {
		if dst == "10.0.0.2" && runtime.GOOS != "wasip1" {
			continue
		}
		ln, err := net.ListenPacket("udp", "0.0.0.0:0")
		if err != nil {
			t.Fatal(err)
		}
		port := ln.LocalAddr().(*net.UDPAddr).Port
		errs := make(chan string, 1)
		go quiet(ln, errs)

		c, err := net.ListenPacket("udp", ":0")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.WriteTo([]byte("ping"), &net.UDPAddr{IP: net.ParseIP(dst), Port: port}); err != nil {
			t.Logf("send to %s:%d: %v (a refused send is fine)", dst, port, err)
		}
		c.Close()
		waitQuiet(t, errs)
		ln.Close()
	}
}

// TestNoLoopbackSourceToNonLocal: a datagram from a wildcard-bound socket
// to a non-loopback address carries no loopback source — the substitution
// of the route's loopback (127.0.0.1, ::1) is for a loopback destination,
// where the route's source is the node's own; to any other address the
// source is the sender's own, as Linux answers from another route's source.
// The sender binds 0.0.0.0, whose address is no loopback under the fake
// either (a :0 bind reports 127.0.0.1, the fake's own nil-IP rewrite, and
// the shape would hold trivially). The receiver binds 10.0.0.1, which the
// simulated network always allows and a native box only does when the
// address is its own (EADDRNOTAVAIL otherwise: the shape is skipped there,
// under exec it always runs).
func TestNoLoopbackSourceToNonLocal(t *testing.T) {
	rx, err := net.ListenPacket("udp", "10.0.0.1:0")
	if err != nil {
		if errors.Is(err, syscall.EADDRNOTAVAIL) {
			t.Skip("10.0.0.1 is not this box's (the shape runs under exec)")
		}
		t.Fatal(err)
	}
	defer rx.Close()
	port := rx.LocalAddr().(*net.UDPAddr).Port

	b := make([]byte, 512)
	got := make(chan string, 1)
	go func() {
		if err := rx.SetReadDeadline(time.Now().Add(replyDeadline)); err != nil {
			got <- "read deadline: " + err.Error()
			return
		}
		_, from, err := rx.ReadFrom(b)
		if err != nil {
			got <- "read: " + err.Error()
			return
		}
		ua, ok := from.(*net.UDPAddr)
		if !ok {
			got <- fmt.Sprintf("read from %v, not a UDP address", from)
			return
		}
		if ua.IP.IsLoopback() {
			got <- fmt.Sprintf("read from %v: a non-loopback destination carried a loopback source", from)
			return
		}
		got <- ""
	}()

	c, err := net.ListenPacket("udp", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.WriteTo([]byte("ping"), &net.UDPAddr{IP: net.ParseIP("10.0.0.1"), Port: port}); err != nil {
		t.Fatalf("send to 10.0.0.1:%d: %v", port, err)
	}
	if msg := <-got; msg != "" {
		t.Fatal(msg)
	}
}

// TestRebindAfterClose: a wildcard bind's port is free again once its
// socket is closed — UDP has no TIME_WAIT, so the same port re-binds, as on
// Linux (the Close takes the wildcard slots back).
func TestRebindAfterClose(t *testing.T) {
	ln, err := net.ListenPacket("udp", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.LocalAddr().(*net.UDPAddr).Port
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	again, err := net.ListenPacket("udp", "0.0.0.0:"+fmt.Sprint(port))
	if err != nil {
		t.Fatalf("re-bind of 0.0.0.0:%d after Close: %v", port, err)
	}
	again.Close()
}

// TestStreamWildcard: a TCP listener on 0.0.0.0 is reached by a dial to
// 127.0.0.1:port (Linux's wildcard listener receives for every local
// address of its family; under exec the TCP path is the mangosim host's,
// which has that behaviour of its own).
func TestStreamWildcard(t *testing.T) {
	ln, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port

	type result struct {
		msg string
	}
	res := make(chan result, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			res <- result{"accept: " + err.Error()}
			return
		}
		defer c.Close()
		line, err := bufio.NewReader(c).ReadString('\n')
		if err != nil {
			res <- result{"read: " + err.Error()}
			return
		}
		if strings.TrimSpace(line) != "ping" {
			res <- result{fmt.Sprintf("read %q, want %q", line, "ping\n")}
			return
		}
		if _, err := c.Write([]byte("pong\n")); err != nil {
			res <- result{"write: " + err.Error()}
			return
		}
		res <- result{""}
	}()

	c, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatalf("dial 127.0.0.1:%d: %v", port, err)
	}
	defer c.Close()
	if _, err := c.Write([]byte("ping\n")); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := c.SetReadDeadline(time.Now().Add(replyDeadline)); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(c).ReadString('\n')
	if err != nil {
		t.Fatalf("client read: %v", err)
	}
	if strings.TrimSpace(line) != "pong" {
		t.Fatalf("client read %q, want %q", line, "pong")
	}
	if r := <-res; r.msg != "" {
		t.Fatal(r.msg)
	}
}
