package probecrash

import (
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"go.escoza.com/mangosim/mangosim/crashtest"
)

type crashProbeServer struct {
	ln           net.Listener   // loopback listener for the test server
	readDeadline time.Duration  // handshake read deadline; 0 = none
	panicAddr    bool           // true = hung close panics naming the last accepted peer RemoteAddr
	mu           sync.Mutex     // guards conns and allPeers
	conns        []net.Conn     // connections registered after the 4-byte magic; nil = none
	allPeers     []string       // remote addresses accepted so far, in accept order; nil = none
	wg           sync.WaitGroup // active handler goroutines
	got          chan struct{}  // signalled after a handler reads the 4-byte magic
}

func startCrashProbeServer(t *testing.T, readDeadline time.Duration) *crashProbeServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	s := &crashProbeServer{ln: ln, readDeadline: readDeadline, got: make(chan struct{}, 8)}
	go s.serve()
	return s
}

func (s *crashProbeServer) serve() {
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

func (s *crashProbeServer) handle(c net.Conn) {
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
	select {
	case s.got <- struct{}{}:
	default:
	}
	_, _ = io.Copy(c, c)
}

func (s *crashProbeServer) close(t *testing.T) {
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

// TestCrashAndTwoProbersPanicAddr keeps listener 1 open 2ms only when
// CrashRecover crashed (so both probers are taken in the recorded run), and
// panics on listener 2 naming the last peer RemoteAddr. Dropping crash-point
// during shrink makes prober 0 untaken; dropping prober 0 must not shift
// prober 1's remote port on final verification.
func TestCrashAndTwoProbersPanicAddr(t *testing.T) {
	crashed := false
	crashtest.CrashRecover(t,
		func(c *crashtest.Crash) {
			if err := os.Mkdir(filepath.Join(c.Dir, "d"), 0o755); err != nil {
				t.Fatal(err)
			}
			c.Ack("d")
		},
		func(c *crashtest.Crash) {
			crashed = c.Crashed()
		})

	s1 := startCrashProbeServer(t, 50*time.Millisecond)
	c1, err := net.Dial("tcp", s1.ln.Addr().String())
	if err != nil {
		t.Fatalf("dial1: %v", err)
	}
	if _, err := io.WriteString(c1, "MAG1"); err != nil {
		t.Fatalf("write1: %v", err)
	}
	<-s1.got
	_ = c1.Close()
	if crashed {
		time.Sleep(2 * time.Millisecond)
	}
	s1.close(t)

	s2 := startCrashProbeServer(t, 0)
	s2.panicAddr = true
	c2, err := net.Dial("tcp", s2.ln.Addr().String())
	if err != nil {
		t.Fatalf("dial2: %v", err)
	}
	defer c2.Close()
	if _, err := io.WriteString(c2, "MAG1hi"); err != nil {
		t.Fatalf("write2: %v", err)
	}
	var buf [2]byte
	if _, err := io.ReadFull(c2, buf[:]); err != nil {
		t.Fatalf("read2: %v", err)
	}
	s2.close(t)
}
