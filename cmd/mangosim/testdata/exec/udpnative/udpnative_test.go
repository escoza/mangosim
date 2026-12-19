// Package udpnative is the mangosim exec fixture for stock-net UDP and Unix
// sockets behaving as on Linux inside one guest (TestExecUDPNative): a UDP
// reply to a connected or unconnected client reaches the reader, buffer
// sizes are accepted, and a Unix socket bound to a bare (relative) name
// binds in the working directory, as bind(2) does, while a name with a
// directory keeps the fake's refusal and an abstract "@name" binds no file.
// The same tests pass natively.
package udpnative

import (
	"errors"
	"io"
	"io/fs"
	"net"
	"os"
	"runtime"
	"testing"
	"time"
)

// replyDeadline is how long a client waits for its reply; a real network
// hop is faster, and the simulated one (no net faults under exec) is faster
// still, so a miss is a lost packet, not slowness.
const replyDeadline = 2 * time.Second

// TestDialReply: the coredns pattern — the server answers a connected
// client's Write with a WriteTo to the address ReadFrom gave, and the
// client's Read gets it.
func TestDialReply(t *testing.T) {
	l, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	c, err := net.Dial("udp", l.LocalAddr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	if n, err := c.Write([]byte("query")); err != nil || n != len("query") {
		t.Fatalf("client write: %d, %v", n, err)
	}
	b := make([]byte, 128)
	n, from, err := l.ReadFrom(b)
	if err != nil {
		t.Fatalf("server read: %v", err)
	}
	if string(b[:n]) != "query" {
		t.Fatalf("server read %q, want %q", b[:n], "query")
	}
	if from == nil {
		t.Fatal("server read: no source address")
	}
	if n, err := l.WriteTo([]byte("reply"), from); err != nil || n != len("reply") {
		t.Fatalf("server write: %d, %v", n, err)
	}
	if err := c.SetReadDeadline(time.Now().Add(replyDeadline)); err != nil {
		t.Fatal(err)
	}
	n, err = c.Read(b)
	if err != nil {
		t.Fatalf("client read: %v", err)
	}
	if string(b[:n]) != "reply" {
		t.Fatalf("client read %q, want %q", b[:n], "reply")
	}
}

// TestListenUDPReply: the same reply, through the UDP-specific calls, first
// to a client connected with DialUDP, then to an unconnected one
// (ListenPacket on both sides).
func TestListenUDPReply(t *testing.T) {
	srv, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	// A connected client (net.DialUDP), as a coredns client is.
	cli, err := net.DialUDP("udp", nil, srv.LocalAddr().(*net.UDPAddr))
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	if n, err := cli.Write([]byte("query")); err != nil || n != len("query") {
		t.Fatalf("client write: %d, %v", n, err)
	}
	b := make([]byte, 128)
	n, from, err := srv.ReadFromUDP(b)
	if err != nil {
		t.Fatalf("server read: %v", err)
	}
	if string(b[:n]) != "query" {
		t.Fatalf("server read %q, want %q", b[:n], "query")
	}
	if n, err := srv.WriteToUDP([]byte("reply"), from); err != nil || n != len("reply") {
		t.Fatalf("server write: %d, %v", n, err)
	}
	if err := cli.SetReadDeadline(time.Now().Add(replyDeadline)); err != nil {
		t.Fatal(err)
	}
	n, err = cli.Read(b)
	if err != nil {
		t.Fatalf("client read: %v", err)
	}
	if string(b[:n]) != "reply" {
		t.Fatalf("client read %q, want %q", b[:n], "reply")
	}

	// An unconnected client: the reply goes to the address ReadFromUDP gave.
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	if n, err := pc.WriteTo([]byte("query"), srv.LocalAddr()); err != nil || n != len("query") {
		t.Fatalf("client write: %d, %v", n, err)
	}
	n, from, err = srv.ReadFromUDP(b)
	if err != nil {
		t.Fatalf("server read: %v", err)
	}
	if string(b[:n]) != "query" {
		t.Fatalf("server read %q, want %q", b[:n], "query")
	}
	if n, err := srv.WriteToUDP([]byte("reply"), from); err != nil || n != len("reply") {
		t.Fatalf("server write: %d, %v", n, err)
	}
	if err := pc.SetReadDeadline(time.Now().Add(replyDeadline)); err != nil {
		t.Fatal(err)
	}
	n, from2, err := pc.ReadFrom(b)
	if err != nil {
		t.Fatalf("client read: %v", err)
	}
	if string(b[:n]) != "reply" {
		t.Fatalf("client read %q, want %q", b[:n], "reply")
	}
	if from2 == nil || from2.String() != srv.LocalAddr().String() {
		t.Fatalf("client read from %v, want %v", from2, srv.LocalAddr())
	}
}

// TestUDPBuffers: the buffer sizes of a UDP socket are accepted, as they
// are on Linux. SetWriteBuffer (SO_SNDBUF) answered ENOTSUP before the
// overlay's fix, and servers that set it failed; SetReadBuffer (SO_RCVBUF)
// was already accepted by the fake's queue.
func TestUDPBuffers(t *testing.T) {
	c, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := c.SetWriteBuffer(4096); err != nil {
		t.Fatalf("SetWriteBuffer: %v", err)
	}
	if err := c.SetReadBuffer(4096); err != nil {
		t.Fatalf("SetReadBuffer: %v", err)
	}
}

// TestUnixRelativeName: a Unix socket bound to a bare (relative) name binds
// to that name in the working directory, as bind(2) does; the file exists
// while the listener is open, a dial by the bare name connects, and Close
// removes the file.
func TestUnixRelativeName(t *testing.T) {
	tmp := t.TempDir()
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(tmp); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chdir(old) })

	l, err := net.Listen("unix", "name:1")
	if err != nil {
		t.Fatalf("listen unix name:1: %v", err)
	}
	if _, err := os.Stat("name:1"); err != nil {
		t.Fatalf("stat while listening: %v", err)
	}
	served := make(chan error, 1)
	go func() {
		c, err := l.Accept()
		if err != nil {
			served <- err
			return
		}
		_, werr := c.Write([]byte("x"))
		cerr := c.Close()
		if werr != nil {
			served <- werr
		} else {
			served <- cerr
		}
	}()
	c, err := net.Dial("unix", "name:1")
	if err != nil {
		t.Fatalf("dial unix name:1: %v", err)
	}
	// A Unix socket's SO_SNDBUF is accepted too (every fake socket's is).
	uc, ok := c.(*net.UnixConn)
	if !ok {
		t.Fatalf("dial unix name:1: %T, want *net.UnixConn", c)
	}
	if err := uc.SetWriteBuffer(4096); err != nil {
		t.Fatalf("SetWriteBuffer on the unix conn: %v", err)
	}
	b := make([]byte, 1)
	if err := c.SetReadDeadline(time.Now().Add(replyDeadline)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(c, b); err != nil {
		t.Fatalf("client read: %v", err)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat("name:1"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("stat after Close: %v, want not exist", err)
	}
	if err := <-served; err != nil {
		t.Fatalf("server side: %v", err)
	}
}

// TestUnixAbstractName: an abstract Unix socket ("@name") binds no file, as
// on Linux: no entry with its name, with or without the '@', appears in the
// working directory before, while or after the bind, a dial by the same
// name connects and echoes bytes, and a second listen on the name after
// Close succeeds. The overlay refused the name before the fix (upstream's
// "missing path component" refusal); on Linux it is how abstract sockets
// work, and the fake keeps the shape.
func TestUnixAbstractName(t *testing.T) {
	const name = "@mangosim-abstract-1"
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	noFile := func(when string) {
		t.Helper()
		ents, err := os.ReadDir(wd)
		if err != nil {
			t.Fatalf("%s: readdir %s: %v", when, wd, err)
		}
		for _, en := range ents {
			if en.Name() == name || en.Name() == name[1:] {
				t.Fatalf("%s: %s has an entry %q for an abstract socket", when, wd, en.Name())
			}
		}
	}
	noFile("before the listen")
	l, err := net.Listen("unix", name)
	if err != nil {
		t.Fatalf("listen unix %s: %v", name, err)
	}
	noFile("while listening")
	served := make(chan error, 1)
	go func() {
		c, err := l.Accept()
		if err != nil {
			served <- err
			return
		}
		_, werr := c.Write([]byte("ok"))
		cerr := c.Close()
		if werr != nil {
			served <- werr
		} else {
			served <- cerr
		}
	}()
	c, err := net.Dial("unix", name)
	if err != nil {
		t.Fatalf("dial unix %s: %v", name, err)
	}
	b := make([]byte, 2)
	if err := c.SetReadDeadline(time.Now().Add(replyDeadline)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(c, b); err != nil {
		t.Fatalf("client read: %v", err)
	}
	if string(b) != "ok" {
		t.Fatalf("client read %q, want %q", b, "ok")
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	noFile("after Close")
	l2, err := net.Listen("unix", name)
	if err != nil {
		t.Fatalf("listen again after Close: %v", err)
	}
	l2.Close()
	if err := <-served; err != nil {
		t.Fatalf("server side: %v", err)
	}
}

// TestUnixSeparatorNames: a Unix socket name with a directory component
// keeps the fake's refusal ("unix socket name missing path component", and
// an existing-directory bind's own stat of it), so a suite whose relative
// names all carry a directory sees the same behaviour on both sides of the
// fix. On Linux both names bind (the one under "a" to the file a/…), so the
// test expects success there.
func TestUnixSeparatorNames(t *testing.T) {
	if err := os.Mkdir("a", 0o777); err != nil && !errors.Is(err, fs.ErrExist) {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Remove("a") })
	for _, name := range []string{"./mangosim-sep:1", "a/mangosim-sep:1"} {
		l, err := net.Listen("unix", name)
		if runtime.GOOS == "wasip1" {
			var ae *net.AddrError
			if !errors.As(err, &ae) || ae.Err != "unix socket name missing path component" {
				t.Fatalf("listen unix %s: %v, want the missing-path-component AddrError", name, err)
			}
			continue
		}
		if err != nil {
			t.Fatalf("listen unix %s: %v", name, err)
		}
		if err := l.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

// TestDialReplyGoroutine: the same reply, with the server in its own
// goroutine, as a long-running server runs.
func TestDialReplyGoroutine(t *testing.T) {
	l, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	done := make(chan error, 1)
	go func() {
		b := make([]byte, 128)
		n, from, err := l.ReadFrom(b)
		if err != nil {
			done <- err
			return
		}
		if string(b[:n]) != "query" {
			done <- errors.New("server read " + string(b[:n]))
			return
		}
		_, err = l.WriteTo([]byte("reply"), from)
		done <- err
	}()
	c, err := net.Dial("udp", l.LocalAddr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if n, err := c.Write([]byte("query")); err != nil || n != len("query") {
		t.Fatalf("client write: %d, %v", n, err)
	}
	if err := c.SetReadDeadline(time.Now().Add(replyDeadline)); err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 128)
	n, err := c.Read(b)
	if err != nil {
		t.Fatalf("client read: %v", err)
	}
	if string(b[:n]) != "reply" {
		t.Fatalf("client read %q, want %q", b[:n], "reply")
	}
	if err := <-done; err != nil {
		t.Fatalf("server side: %v", err)
	}
}
