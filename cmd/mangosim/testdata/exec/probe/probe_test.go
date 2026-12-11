package probefix

import (
	"fmt"
	"io"
	"net"
	"sync"
	"testing"
	"time"
)

// probeServer is a TCP server whose close method closes only connections that
// finished reading a 4-byte magic header, then waits for all handlers. Without
// a handshake read deadline, a silent prober stalls in ReadFull and hangs close.
type probeServer struct {
	ln           net.Listener   // loopback listener for the test server
	readDeadline time.Duration  // handshake read deadline; 0 = none
	shardEvenBug bool           // true = odd remote ports get a 50ms deadline, even ports hang
	shardOddBug  bool           // true = even remote ports get a 50ms deadline, odd ports hang
	panicAddr    bool           // true = hung close panics naming the last accepted peer RemoteAddr
	mu           sync.Mutex     // guards conns and allPeers
	conns        []net.Conn     // connections registered after the 4-byte magic; nil = none
	allPeers     []string       // remote addresses accepted so far, in accept order; nil = none
	wg           sync.WaitGroup // active handler goroutines
	got          chan struct{}  // signalled after a handler reads the 4-byte magic
}

func startProbeServer(t *testing.T, readDeadline time.Duration) *probeServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	s := &probeServer{ln: ln, readDeadline: readDeadline, got: make(chan struct{}, 8)}
	go s.serve()
	return s
}

func (s *probeServer) serve() {
	for {
		c, err := s.ln.Accept()
		if err != nil {
			return
		}
		s.mu.Lock()
		s.allPeers = append(s.allPeers, c.RemoteAddr().String())
		s.mu.Unlock()
		s.wg.Add(1)
		go s.handle(c)
	}
}

func (s *probeServer) handle(c net.Conn) {
	defer s.wg.Done()
	defer c.Close()
	if s.readDeadline > 0 {
		_ = c.SetReadDeadline(time.Now().Add(s.readDeadline))
	}
	if s.shardEvenBug {
		if tcpAddr, ok := c.RemoteAddr().(*net.TCPAddr); ok && tcpAddr.Port%2 == 1 {
			_ = c.SetReadDeadline(time.Now().Add(50 * time.Millisecond))
		}
	}
	if s.shardOddBug {
		if tcpAddr, ok := c.RemoteAddr().(*net.TCPAddr); ok && tcpAddr.Port%2 == 0 {
			_ = c.SetReadDeadline(time.Now().Add(50 * time.Millisecond))
		}
	}
	var magic [4]byte
	if _, err := io.ReadFull(c, magic[:]); err != nil {
		return
	}
	if s.readDeadline > 0 || s.shardEvenBug || s.shardOddBug {
		_ = c.SetReadDeadline(time.Time{})
	}
	s.mu.Lock()
	s.conns = append(s.conns, c)
	s.mu.Unlock()
	select {
	case s.got <- struct{}{}:
	default:
	}
	_, _ = io.Copy(c, c)
}

func (s *probeServer) close(t *testing.T) {
	t.Helper()
	_ = s.ln.Close()
	s.mu.Lock()
	for _, c := range s.conns {
		_ = c.Close()
	}
	peers := append([]string(nil), s.allPeers...)
	s.mu.Unlock()
	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		if s.panicAddr && len(peers) > 0 {
			panic(fmt.Sprintf("server Close hung; last peer=%s", peers[len(peers)-1]))
		}
		t.Fatalf("server Close hung waiting for handlers (peers=%v)", peers)
	}
}

func roundTripClient(t *testing.T, addr string) {
	t.Helper()
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer c.Close()
	if _, err := io.WriteString(c, "MAG1hi"); err != nil {
		t.Fatalf("write: %v", err)
	}
	buf := make([]byte, 2)
	if _, err := io.ReadFull(c, buf); err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(buf) != "hi" {
		t.Fatalf("echo = %q, want %q", buf, "hi")
	}
}

// TestServerCloseNoDeadline has no handshake read deadline, so a silent prober
// keeps its handler in ReadFull and causes Close to time out.
func TestServerCloseNoDeadline(t *testing.T) {
	s := startProbeServer(t, 0)
	roundTripClient(t, s.ln.Addr().String())
	s.close(t)
}

// TestServerCloseWithDeadline sets a 50ms handshake read deadline, so a
// silent prober times out and Close completes cleanly.
func TestServerCloseWithDeadline(t *testing.T) {
	s := startProbeServer(t, 50*time.Millisecond)
	roundTripClient(t, s.ln.Addr().String())
	s.close(t)
}

// TestTwoListenersSecondHangs runs a server with a deadline and then one
// without, so a seed probed on both records two net-probe events that shrink
// -exec reduces to the one event on the second listener.
func TestTwoListenersSecondHangs(t *testing.T) {
	s1 := startProbeServer(t, 50*time.Millisecond)
	roundTripClient(t, s1.ln.Addr().String())
	s1.close(t)

	s2 := startProbeServer(t, 0)
	roundTripClient(t, s2.ln.Addr().String())
	s2.close(t)
}

func pushClient(t *testing.T, wait time.Duration) {
	t.Helper()
	s := startProbeServer(t, 0)
	c, err := net.Dial("tcp", s.ln.Addr().String())
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	if _, err := io.WriteString(c, "MAG1"); err != nil {
		t.Fatalf("write: %v", err)
	}
	<-s.got
	_ = c.Close()
	if wait > 0 {
		time.Sleep(wait)
	}
	s.close(t)
}

// TestPushCloseBeforeSYN is a one-way push that closes the listener right
// after the server reads the 4-byte magic (before a prober's SYN pops).
func TestPushCloseBeforeSYN(t *testing.T) {
	pushClient(t, 0)
}

// TestPushCloseAfterSYN sleeps 2ms before closing the listener so both MinLat=0
// and MinLat=1ms prober SYNs arrive and hang Close.
func TestPushCloseAfterSYN(t *testing.T) {
	pushClient(t, 2*time.Millisecond)
}

func pushOne(t *testing.T, s *probeServer) {
	t.Helper()
	c, err := net.Dial("tcp", s.ln.Addr().String())
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	if _, err := io.WriteString(c, "MAG1"); err != nil {
		t.Fatalf("write: %v", err)
	}
	<-s.got
	_ = c.Close()
}

// TestTwoListenersSecondPushBeforeSYN delivers prober 0 on listener 1 (which
// waits 2ms and closes cleanly with a deadline), while listener 2 closes right
// after reading the 4-byte magic before prober 1's SYN pops.
func TestTwoListenersSecondPushBeforeSYN(t *testing.T) {
	s1 := startProbeServer(t, 50*time.Millisecond)
	pushOne(t, s1)
	time.Sleep(2 * time.Millisecond)
	s1.close(t)

	s2 := startProbeServer(t, 0)
	pushOne(t, s2)
	s2.close(t)
}

// TestPushThenHang closes listener 1 before prober 0's SYN pops (untaken),
// then hangs on listener 2's prober 1 (taken -> fault-fail).
func TestPushThenHang(t *testing.T) {
	s1 := startProbeServer(t, 0)
	pushOne(t, s1)
	s1.close(t)

	s2 := startProbeServer(t, 0)
	pushOne(t, s2)
	time.Sleep(2 * time.Millisecond)
	s2.close(t)
}

// TestSubtestPushThenHang shares one listener across two sequential subtests:
// "push" finishes before prober 0's SYN pops (window-off cancel), and "hang"
// hangs on prober 1.
func TestSubtestPushThenHang(t *testing.T) {
	s := startProbeServer(t, 0)
	t.Run("push", func(t *testing.T) {
		pushOne(t, s)
	})
	t.Run("hang", func(t *testing.T) {
		roundTripClient(t, s.ln.Addr().String())
		s.close(t)
	})
}

// TestPushThenAssertionFail closes its listener before prober 0's SYN pops
// and immediately fails with a deterministic assertion (stable-fail).
func TestPushThenAssertionFail(t *testing.T) {
	s := startProbeServer(t, 0)
	pushOne(t, s)
	s.close(t)
	t.Fatalf("deterministic post-close assertion failure")
}

// TestPushThenPortShardedHang closes listener 1 before prober 0's SYN pops,
// then runs a port-sharded listener 2 that hangs only on even remote ports
// (65534, the 2nd delivered prober).
func TestPushThenPortShardedHang(t *testing.T) {
	s1 := startProbeServer(t, 0)
	pushOne(t, s1)
	s1.close(t)

	s2 := startProbeServer(t, 0)
	s2.shardEvenBug = true
	roundTripClient(t, s2.ln.Addr().String())
	s2.close(t)
}

// TestPushThenOddPortHang closes listener 1 before prober 0's SYN pops, then
// runs a port-sharded listener 2 that hangs only on odd remote ports (65535,
// the 1st delivered prober).
func TestPushThenOddPortHang(t *testing.T) {
	s1 := startProbeServer(t, 0)
	pushOne(t, s1)
	s1.close(t)

	s2 := startProbeServer(t, 0)
	s2.shardOddBug = true
	roundTripClient(t, s2.ln.Addr().String())
	s2.close(t)
}

// TestPushThenPortPeerHang closes listener 1 before prober 0's SYN pops, then
// hangs listener 2 unconditionally with a panic naming the last peer RemoteAddr.
func TestPushThenPortPeerHang(t *testing.T) {
	s1 := startProbeServer(t, 0)
	pushOne(t, s1)
	s1.close(t)

	s2 := startProbeServer(t, 0)
	s2.panicAddr = true
	roundTripClient(t, s2.ln.Addr().String())
	s2.close(t)
}
