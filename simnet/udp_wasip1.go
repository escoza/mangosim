//go:build wasip1

package simnet

import (
	"encoding/binary"
	"errors"
	"net"
	"net/netip"
	"os"
	"strconv"
	"syscall"
	"time"
	"unsafe"
)

// X3: UDP. Go's wasip1 net.FilePacketConn is ENOPROTOOPT, so a datagram
// socket is a host fd (mangosim.udp_bind) wrapped in a PacketConn defined here.
// The fd carries framed datagrams: one write is one datagram prefixed with the
// destination ip and port, one read returns one datagram prefixed with the
// source's. Waiting uses Go's own netpoller on the os.File, so deadlines,
// Close from another goroutine and the scheduler all behave as for TCP.

//go:wasmimport mangosim udp_bind
func udp_bind(ip uint32, port int32, out unsafe.Pointer) int32

const udpHdr = 6

// PacketConn is a net.PacketConn over a simulated UDP socket.
//
// Experimental: UDP may change or be removed in any 0.x release.
type PacketConn struct {
	f     *os.File     // sim UDP socket fd (mangosim.sock_* host calls)
	local *net.UDPAddr // bound address; the port is the ephemeral port for a port-0 bind
}

var _ net.PacketConn = (*PacketConn)(nil)

// ListenPacket binds a UDP socket. network is "udp" or "udp4"; address is
// "ip:port" with ip empty, 0.0.0.0, this node's address or 127.0.0.1, and port 0
// for an ephemeral port. (Binding another node's address is EADDRNOTAVAIL.)
//
// Experimental: UDP may change or be removed in any 0.x release.
func (Net) ListenPacket(network, address string) (net.PacketConn, error) {
	opErr := func(err error) error { return &net.OpError{Op: "listen", Net: network, Err: err} }
	switch network {
	case "udp", "udp4":
	default:
		return nil, opErr(net.UnknownNetworkError(network))
	}
	host, ps, err := net.SplitHostPort(address)
	if err != nil {
		return nil, opErr(err)
	}
	port, err := strconv.Atoi(ps)
	if err != nil || port < 0 || port > 65535 {
		return nil, opErr(errors.New("invalid port " + strconv.Quote(ps)))
	}
	var ip uint32
	if host != "" {
		a, err := netip.ParseAddr(host)
		if err != nil || !a.Is4() {
			return nil, opErr(errors.New("not an IPv4 address: " + strconv.Quote(host)))
		}
		b := a.As4()
		ip = binary.BigEndian.Uint32(b[:])
	}
	var out [12]byte
	if e := udp_bind(ip, int32(port), unsafe.Pointer(&out[0])); e != 0 {
		return nil, opErr(syscall.Errno(e))
	}
	fd := binary.LittleEndian.Uint32(out[0:])
	bound := int(binary.LittleEndian.Uint32(out[4:]))
	local := &net.UDPAddr{IP: net.IP(out[8:12:12]), Port: bound}
	return &PacketConn{f: os.NewFile(uintptr(fd), "simudp"), local: local}, nil
}

// ReadFrom reads one datagram. A datagram longer than p is truncated, as with
// recvfrom.
func (c *PacketConn) ReadFrom(p []byte) (int, net.Addr, error) {
	buf := make([]byte, udpHdr+len(p))
	n, err := c.f.Read(buf)
	if err != nil {
		return 0, nil, c.err("read", err)
	}
	if n < udpHdr {
		return 0, nil, c.err("read", syscall.EIO)
	}
	addr := &net.UDPAddr{IP: net.IP(append([]byte(nil), buf[:4]...)), Port: int(binary.BigEndian.Uint16(buf[4:6]))}
	return copy(p, buf[udpHdr:n]), addr, nil
}

// WriteTo sends p as one datagram to addr, a *net.UDPAddr or any address whose
// String is "ipv4:port". The datagram may be lost on the way (that is the
// network's job); an error means the host refused it.
func (c *PacketConn) WriteTo(p []byte, addr net.Addr) (int, error) {
	var ip net.IP
	var port int
	switch a := addr.(type) {
	case *net.UDPAddr:
		ip, port = a.IP, a.Port
	default:
		ap, err := netip.ParseAddrPort(addr.String())
		if err != nil {
			return 0, c.err("write", err)
		}
		b := ap.Addr().As4()
		ip, port = net.IP(b[:]), int(ap.Port())
	}
	ip4 := ip.To4()
	if ip4 == nil {
		return 0, c.err("write", errors.New("not an IPv4 address"))
	}
	buf := make([]byte, udpHdr+len(p))
	copy(buf, ip4)
	binary.BigEndian.PutUint16(buf[4:], uint16(port))
	copy(buf[udpHdr:], p)
	if _, err := c.f.Write(buf); err != nil {
		return 0, c.err("write", err)
	}
	return len(p), nil
}

func (c *PacketConn) err(op string, err error) error {
	if errors.Is(err, os.ErrClosed) {
		err = net.ErrClosed
	}
	if errors.Is(err, os.ErrDeadlineExceeded) {
		return &net.OpError{Op: op, Net: "udp", Addr: c.local, Err: err}
	}
	var pe *os.PathError
	if errors.As(err, &pe) {
		err = pe.Err
	}
	return &net.OpError{Op: op, Net: "udp", Addr: c.local, Err: err}
}

func (c *PacketConn) Close() error                       { return c.f.Close() }
func (c *PacketConn) LocalAddr() net.Addr                { return c.local }
func (c *PacketConn) SetDeadline(t time.Time) error      { return c.f.SetDeadline(t) }
func (c *PacketConn) SetReadDeadline(t time.Time) error  { return c.f.SetReadDeadline(t) }
func (c *PacketConn) SetWriteDeadline(t time.Time) error { return c.f.SetWriteDeadline(t) }
