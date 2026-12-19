// Package udpnomatch is the mangosim exec fixture for UDP sends that find no
// socket (TestClosedPortIsReported and friends): the net set's fake network
// answers a connected send to an address with no socket with ECONNRESET and
// drops an unconnected one without a word, where Linux queues an ICMP port
// unreachable, and each miss calls mangosim.udp_nomatch, so the host counts
// the misses and the exec verdict of a run that stalls in them names their
// addresses. TestClosedPortIsReported sends one datagram to 127.0.0.1:9, a
// port the simulated guest binds nothing on, and waits for a reply: natively
// the wait has a deadline and passes; under exec it has none, the run stalls
// in it, and the record is the timeout whose reason carries the note. The
// no-miss shapes of TestNoNoteWithoutAMiss wait under deadlines both ways and
// pass, and TestStallWithoutAMiss stalls without a datagram, so the plain
// -test.timeout reason stays bare. TestNoNoteOnFail misses a socket and then
// fails deliberately: the note belongs to a timeout only. The exec side
// (cmd/mangosim) asserts the trace lines and the notes.
package udpnomatch

import (
	"errors"
	"net"
	"os"
	"runtime"
	"testing"
	"time"
)

// replyDeadline is how long a wait runs natively before the test calls it a
// miss (under exec the same wait runs without one, so the run stalls there).
const replyDeadline = 2 * time.Second

// missIP and missPort are the address with no socket: 127.0.0.1:9, a port the
// simulated guest binds nothing on (the kernel's discard port, unbound here).
const (
	missIP   = "127.0.0.1"
	missPort = 9
)

// sendMiss sends one datagram to the address with no socket from a socket of
// its own and returns that socket, open, for the caller's deadline and read.
// The send itself reports n, nil both ways: UDP accepts it, and Linux queues
// the ICMP error for a connected socket only, so the drop is invisible here.
func sendMiss(t *testing.T) net.PacketConn {
	t.Helper()
	c, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	dst := &net.UDPAddr{IP: net.ParseIP(missIP), Port: missPort}
	if n, err := c.WriteTo([]byte("ping"), dst); err != nil || n != len("ping") {
		c.Close()
		t.Fatalf("send to %s: %d, %v", dst, n, err)
	}
	return c
}

// readMiss is the wait for a reply that never comes. Natively it has the
// deadline and asserts the timeout; under exec it has none and never returns
// (the run's stall, the record's timeout and its note).
func readMiss(t *testing.T, c net.PacketConn) {
	t.Helper()
	if runtime.GOOS != "wasip1" {
		if err := c.SetReadDeadline(time.Now().Add(replyDeadline)); err != nil {
			t.Fatal(err)
		}
	}
	b := make([]byte, 512)
	n, from, err := c.ReadFrom(b)
	if runtime.GOOS == "wasip1" {
		return // unreachable under exec: the run stalls in the read above
	}
	if err == nil {
		t.Fatalf("read %q from %v off %s:%d, want a timeout", b[:n], from, missIP, missPort)
	}
	if !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("read: %v, want the deadline", err)
	}
}

// readMissLoose is readMiss's wait for the sends a connected socket makes:
// on Linux the ICMP port unreachable the kernel queues for a connected UDP
// send to a closed port surfaces on the read itself (ECONNREFUSED, often
// before the deadline), so any read error is the pass and nil is not. Under
// exec the read has no deadline and never returns, as readMiss's does not.
func readMissLoose(t *testing.T, c net.PacketConn) {
	t.Helper()
	if runtime.GOOS != "wasip1" {
		if err := c.SetReadDeadline(time.Now().Add(replyDeadline)); err != nil {
			t.Fatal(err)
		}
	}
	b := make([]byte, 512)
	if _, _, err := c.ReadFrom(b); err == nil {
		t.Fatal("read a reply off an address with no socket, want an error")
	}
}

// TestClosedPortIsReported: an unconnected send to 127.0.0.1:9 finds no
// socket and the test passes: natively the wait times out (nothing arrives),
// and under exec the run stalls in the same wait, so the record is the
// timeout whose reason names the address once (the exec side's assertions).
func TestClosedPortIsReported(t *testing.T) {
	c := sendMiss(t)
	defer c.Close()
	readMiss(t, c)
}

// TestNoNoteWithoutAMiss: no datagram, no note. The three shapes a misplaced
// report would fire on, each without a send: a server idles while its client
// dials and writes nothing; a client only reads (its deadline ends the wait);
// a server closes before the client would send, and the client only dials —
// a UDP connect reports success on a closed port, as on Linux, and dials
// nothing. Every wait has its deadline both ways, so the test passes, and
// the exec side asserts the record's reason carries no note (a pass writes
// no trace at all, so its lines need no assertion).
func TestNoNoteWithoutAMiss(t *testing.T) {
	// The idle server, and the client that only dials it.
	ln, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	if err := ln.SetReadDeadline(time.Now().Add(replyDeadline)); err != nil {
		t.Fatal(err)
	}
	c, err := net.Dial("udp", ln.LocalAddr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	// The client only reads: nothing arrives on an idle server.
	if err := c.SetReadDeadline(time.Now().Add(replyDeadline)); err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 512)
	if n, err := c.Read(b); err == nil {
		t.Fatalf("read %q off an idle server, want a timeout", b[:n])
	}

	// The server closed: the client dials the closed port (success, as on
	// Linux) and reads, without sending.
	ln.Close()
	c2, err := net.DialUDP("udp", nil, ln.LocalAddr().(*net.UDPAddr))
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()
	if err := c2.SetReadDeadline(time.Now().Add(replyDeadline)); err != nil {
		t.Fatal(err)
	}
	if n, err := c2.Read(b); err == nil {
		t.Fatalf("read %q off a closed server, want a timeout", b[:n])
	}
}

// TestNoNoteOnFail: a datagram to an address with no socket, then a
// deliberate failure. The miss is real, but the verdict is a fail, and the
// note belongs to a timeout only: the exec side asserts this record's reason
// carries no note. Fails natively too.
func TestNoNoteOnFail(t *testing.T) {
	c := sendMiss(t)
	defer c.Close()
	t.Fatal("deliberate failure after a missed datagram")
}

// TestStallWithoutAMiss: a stall with no datagram at all — the guest sleeps
// past the test binary's -test.timeout — so the exec side can assert the
// plain -test.timeout reason carries no no-socket note (a note at count 0
// would show here). Natively the sleep is short and the test passes.
func TestStallWithoutAMiss(t *testing.T) {
	d := time.Hour
	if runtime.GOOS != "wasip1" {
		d = 10 * time.Millisecond
	}
	time.Sleep(d)
}

// TestConnectedWriteIsReported: a connected send to the address with no
// socket (net.DialUDP, then Write) finds no socket and the fake refuses the
// write with ECONNRESET where Linux accepts it and queues the ICMP (the net
// set's connected Write, fd_fake.go). The write's error is not asserted: the
// fake's refusal is the miss itself, and Linux answers the same write with
// success. Natively the wait ends on the deadline or the ICMP; under exec it
// never returns, and the record names the address once.
func TestConnectedWriteIsReported(t *testing.T) {
	c, err := net.DialUDP("udp", nil, &net.UDPAddr{IP: net.ParseIP(missIP), Port: missPort})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.Write([]byte("ping"))
	readMissLoose(t, c)
}

// TestSameAddressOnce: two datagrams to the same address with no socket are
// two misses but one line: the host traces a distinct address once per node
// incarnation and carries the count of two in the note. A report per
// datagram would trace the line twice (the exec side's assertion).
func TestSameAddressOnce(t *testing.T) {
	c := sendMiss(t)
	defer c.Close()
	dst := &net.UDPAddr{IP: net.ParseIP(missIP), Port: missPort}
	if n, err := c.WriteTo([]byte("ping"), dst); err != nil || n != len("ping") {
		t.Fatalf("second send to %s: %d, %v", dst, n, err)
	}
	readMiss(t, c)
}

// TestUdp46MissIsReported: the miss report's gate is the datagram's network
// being UDP of either family, not one of them: a udp4 send to 127.0.0.1:9
// and a udp6 send to [::1]:9 each find no socket and each is counted, so the
// note says two datagrams, the last the v6 one. Both sends go out before the
// first wait, which is the one that stalls under exec (a wait never
// returns), so both misses are counted before the run ends. Natively both
// waits end on the deadline or the ICMP, and the first wait's error is the
// test's last word.
func TestUdp46MissIsReported(t *testing.T) {
	c4, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer c4.Close()
	if n, err := c4.WriteTo([]byte("ping"), &net.UDPAddr{IP: net.ParseIP(missIP), Port: missPort}); err != nil || n != len("ping") {
		t.Fatalf("udp4 send to %s:%d: %d, %v", missIP, missPort, n, err)
	}
	c6, err := net.ListenPacket("udp6", "[::1]:0")
	if err != nil {
		t.Fatal(err)
	}
	defer c6.Close()
	if n, err := c6.WriteTo([]byte("ping"), &net.UDPAddr{IP: net.IPv6loopback, Port: missPort}); err != nil || n != len("ping") {
		t.Fatalf("udp6 send to [::1]:%d: %d, %v", missPort, n, err)
	}
	readMissLoose(t, c4)
}

// TestDeliveredThenStall: a request and its reply are both delivered — the
// client's datagram to the server's address, the echo to the client's — and
// the client then waits for a second reply nobody sends. Nothing missed, so
// a report on a delivered send would name addresses the guest's datagrams
// reached: the record's reason must stay the plain timeout and the trace
// carry no no-socket line. Natively the wait has a deadline and the test
// passes.
func TestDeliveredThenStall(t *testing.T) {
	ln, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	echoed := make(chan error, 1)
	go func() {
		b := make([]byte, 512)
		n, from, err := ln.ReadFrom(b)
		if err != nil {
			echoed <- err
			return
		}
		_, werr := ln.WriteTo(b[:n], from)
		echoed <- werr
	}()
	c, err := net.Dial("udp", ln.LocalAddr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 512)
	if runtime.GOOS != "wasip1" {
		if err := c.SetReadDeadline(time.Now().Add(replyDeadline)); err != nil {
			t.Fatal(err)
		}
	}
	n, err := c.Read(b)
	if err != nil {
		t.Fatalf("read the echo: %v", err)
	}
	if string(b[:n]) != "ping" {
		t.Fatalf("read %q, want the echo", b[:n])
	}
	if err := <-echoed; err != nil {
		t.Fatalf("the server's echo: %v", err)
	}
	if runtime.GOOS == "wasip1" {
		c.Read(b) // the stall: a second reply nobody sends, no deadline
		return
	}
	if err := c.SetReadDeadline(time.Now().Add(replyDeadline)); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Read(b); err == nil {
		t.Fatal("read a second reply, want a timeout")
	}
}

// TestWallSpinAfterMiss: a datagram to the address with no socket, then a
// spin on the clock. Natively the window is 50ms of wall and the test
// passes; under exec every clock read charges virtual time (the default
// MANGOSIM_CLOCK_CHARGE), so a window of 1000000h needs about 5e11 reads —
// days of wall — and the run's wall limit ends it while the virtual endings
// (the -test.timeout, MANGOSIM_VIRTUAL_LIMIT) stay out of reach behind it.
// This is the shape the wall-limit note is for: the wait that burns wall,
// not one the virtual clock runs through.
func TestWallSpinAfterMiss(t *testing.T) {
	c := sendMiss(t)
	defer c.Close()
	window := 50 * time.Millisecond
	if runtime.GOOS == "wasip1" {
		window = 1000000 * time.Hour
	}
	start := time.Now()
	for time.Since(start) < window {
	}
}
