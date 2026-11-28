// Package wildaddr is the mangosim exec fixture for wildcard TCP listens
// (TestExecWildcardListen): a listener on no IP or an unspecified IP reports
// the unspecified address of its socket's family, as on Linux, and the
// reported address dials back to it. The same tests pass natively.
package wildaddr

import (
	"bufio"
	"bytes"
	"errors"
	"net"
	"strings"
	"testing"
)

// TestWildcardAddr: Addr() of a listener, per network and listen address.
// The socket family is the one net picks (favoriteAddrFamily): tcp with no
// IP or an unspecified IP listens AF_INET6, tcp4 AF_INET, tcp6 AF_INET6.
func TestWildcardAddr(t *testing.T) {
	for _, c := range []struct{ network, addr, want string }{
		{"tcp", ":0", "::"},
		{"tcp", "", "::"},
		{"tcp4", ":0", "0.0.0.0"},
		{"tcp6", ":0", "::"},
		{"tcp", "0.0.0.0:0", "::"},
		{"tcp", "[::]:0", "::"},
		{"tcp4", "0.0.0.0:0", "0.0.0.0"},
		{"tcp", "127.0.0.1:0", "127.0.0.1"},
	} {
		l, err := net.Listen(c.network, c.addr)
		if err != nil {
			t.Errorf("Listen(%q, %q): %v", c.network, c.addr, err)
			continue
		}
		host, port, err := net.SplitHostPort(l.Addr().String())
		if err != nil || host != c.want || port == "0" {
			t.Errorf("Listen(%q, %q).Addr() = %q, want host %q and a port", c.network, c.addr, l.Addr(), c.want)
		}
		l.Close()
	}
}

// TestWildcardRedial: a client dials the address a wildcard listener
// reports and reaches it.
func TestWildcardRedial(t *testing.T) {
	for _, network := range []string{"tcp", "tcp4", "tcp6"} {
		l, err := net.Listen(network, ":0")
		if err != nil {
			t.Fatalf("%s: listen: %v", network, err)
		}
		got := make(chan string, 1)
		go func() {
			c, err := l.Accept()
			if err != nil {
				got <- "accept: " + err.Error()
				return
			}
			defer c.Close()
			line, err := bufio.NewReader(c).ReadString('\n')
			if err != nil {
				got <- "read: " + err.Error()
				return
			}
			got <- line
		}()
		c, err := net.Dial(network, l.Addr().String())
		if err != nil {
			t.Fatalf("%s: dial %s: %v", network, l.Addr(), err)
		}
		if _, err := c.Write([]byte("hello " + network + "\n")); err != nil {
			t.Fatalf("%s: write: %v", network, err)
		}
		if line := <-got; strings.TrimSpace(line) != "hello "+network {
			t.Errorf("%s: listener got %q", network, line)
		}
		c.Close()
		l.Close()
	}
}

// snapIP returns a private copy of ip.
func snapIP(ip net.IP) net.IP { return append(net.IP(nil), ip...) }

// TestWildcardAddrFreshIP: the wildcard IP Addr() reports is a fresh value,
// not the package's shared net.IPv6unspecified / net.IPv4zero: writing into
// it (a caller that treats Addr's IP as its own buffer) leaves both
// sentinels unchanged, and a second wildcard listener still reports :: or
// 0.0.0.0. The check is byte equality against a copy, not all zeros, because
// net.IPv4zero is IPv4(0, 0, 0, 0), a 16-byte v4-mapped value whose prefix
// holds 0xff 0xff. Passes natively (getsockname copies the address out, too).
func TestWildcardAddrFreshIP(t *testing.T) {
	v6, v4 := snapIP(net.IPv6unspecified), snapIP(net.IPv4zero)
	for _, c := range []struct {
		network, want string
	}{
		{"tcp", "::"},
		{"tcp4", "0.0.0.0"},
	} {
		l, err := net.Listen(c.network, ":0")
		if err != nil {
			t.Fatalf("%s: listen: %v", c.network, err)
		}
		ip := l.Addr().(*net.TCPAddr).IP
		if len(ip) == 0 {
			l.Close()
			t.Fatalf("%s: Addr().IP is empty", c.network)
		}
		ip[0] = 9
		l.Close()
		for _, s := range []struct {
			name   string
			before net.IP
			live   func() net.IP
		}{
			{"net.IPv6unspecified", v6, func() net.IP { return net.IPv6unspecified }},
			{"net.IPv4zero", v4, func() net.IP { return net.IPv4zero }},
		} {
			if after := s.live(); !bytes.Equal(after, s.before) {
				t.Errorf("%s: %s is %v, was %v before writing 9 into a wildcard Addr().IP; the reported IP must be a fresh value, not the package sentinel", c.network, s.name, after, s.before)
			}
		}
		l2, err := net.Listen(c.network, ":0")
		if err != nil {
			t.Fatalf("%s: second listen: %v", c.network, err)
		}
		host, port, err := net.SplitHostPort(l2.Addr().String())
		if err != nil || host != c.want || port == "0" {
			t.Errorf("%s: second listener Addr() = %q, want host %q and a port", c.network, l2.Addr(), c.want)
		}
		l2.Close()
	}
}

// errNotAdvertisable is hashicorp/raft's error for a bind address that
// cannot be advertised to peers.
var errNotAdvertisable = errors.New("local bind address is not advertisable")

// newTransport is the address check of hashicorp/raft v1.7.3
// newTCPTransport: it listens on bindAddr and refuses an unspecified IP.
func newTransport(bindAddr string) (net.Listener, error) {
	l, err := net.Listen("tcp", bindAddr)
	if err != nil {
		return nil, err
	}
	addr, ok := l.Addr().(*net.TCPAddr)
	if !ok {
		l.Close()
		return nil, errors.New("local address is not a TCP address")
	}
	if addr.IP == nil || addr.IP.IsUnspecified() {
		l.Close()
		return nil, errNotAdvertisable
	}
	return l, nil
}

// TestRaftEmptyAddr is raft's TestTCPTransport_EmptyAddr and
// TestTCPTransport_BadAddr: ":0" and "0.0.0.0:0" are not advertisable;
// "127.0.0.1:0" is (the positive control).
func TestRaftEmptyAddr(t *testing.T) {
	for _, a := range []string{":0", "0.0.0.0:0"} {
		if _, err := newTransport(a); err != errNotAdvertisable {
			t.Errorf("newTransport(%q): err %v, want %v", a, err, errNotAdvertisable)
		}
	}
	l, err := newTransport("127.0.0.1:0")
	if err != nil {
		t.Fatalf("newTransport(127.0.0.1:0): %v", err)
	}
	l.Close()
}
