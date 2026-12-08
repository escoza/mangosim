package probefix

import (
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
	mu           sync.Mutex     // guards conns
	conns        []net.Conn     // connections registered after the 4-byte magic; nil = none
	wg           sync.WaitGroup // active handler goroutines
}

func startProbeServer(t *testing.T, readDeadline time.Duration) *probeServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	s := &probeServer{ln: ln, readDeadline: readDeadline}
	go s.serve()
	return s
}

func (s *probeServer) serve() {
	for {
		c, err := s.ln.Accept()
		if err != nil {
			return
		}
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
	var magic [4]byte
	if _, err := io.ReadFull(c, magic[:]); err != nil {
		return
	}
	if s.readDeadline > 0 {
		_ = c.SetReadDeadline(time.Time{})
	}
	s.mu.Lock()
	s.conns = append(s.conns, c)
	s.mu.Unlock()
	_, _ = io.Copy(c, c)
}

func (s *probeServer) close(t *testing.T) {
	t.Helper()
	_ = s.ln.Close()
	s.mu.Lock()
	for _, c := range s.conns {
		_ = c.Close()
	}
	s.mu.Unlock()
	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("server Close hung waiting for handlers")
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
