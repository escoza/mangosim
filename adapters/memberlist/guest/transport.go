package main

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	sockaddr "github.com/hashicorp/go-sockaddr"
	"github.com/hashicorp/memberlist"

	"go.escoza.com/mangosim/simnet"
)

// transport is a memberlist.Transport over the simulated network: gossip
// packets are UDP datagrams on simnet.ListenPacket (X3), push/pull and the
// fallback pings are TCP streams on simnet.Listen and simnet.Dial. It is the
// shape of memberlist's own NetTransport without the net.ListenUDP and
// net.ListenTCP calls that cannot reach the simulator.
type transport struct {
	net  simnet.Net              // simulated network the sockets come from
	port int                     // UDP and TCP port bound
	pc   net.PacketConn          // UDP socket for gossip packets
	ln   net.Listener            // TCP listener for stream connections
	pkts chan *memberlist.Packet // received packets, read via PacketCh
	strs chan net.Conn           // accepted stream connections, read via StreamCh

	closed atomic.Bool    // Shutdown called; read loops exit
	wg     sync.WaitGroup // the packet and stream read loops

	sent, recv atomic.Int64 // datagrams
}

var _ memberlist.Transport = (*transport)(nil)

func newTransport(port int) (*transport, error) {
	t := &transport{port: port, pkts: make(chan *memberlist.Packet, 1024), strs: make(chan net.Conn, 64)}
	var err error
	if t.pc, err = t.net.ListenPacket("udp", ":"+strconv.Itoa(port)); err != nil {
		return nil, err
	}
	if t.ln, err = t.net.Listen(port); err != nil {
		t.pc.Close()
		return nil, err
	}
	t.wg.Add(2)
	go t.udpLoop()
	go t.tcpLoop()
	return t, nil
}

// FinalAdvertiseAddr is what memberlist's NetTransport does when no address
// is configured: the node's private address, from go-sockaddr (which the
// compat overlay answers from the simulated interface).
func (t *transport) FinalAdvertiseAddr(ip string, port int) (net.IP, int, error) {
	if port == 0 {
		port = t.port
	}
	if ip != "" {
		a := net.ParseIP(ip)
		if a == nil {
			return nil, 0, errors.New("failed to parse advertise address " + strconv.Quote(ip))
		}
		return a, port, nil
	}
	s, err := sockaddr.GetPrivateIP()
	if err != nil {
		return nil, 0, errors.New("failed to get interface addresses: " + err.Error())
	}
	if s == "" {
		return nil, 0, errors.New("no private IP address found, and explicit IP not provided")
	}
	return net.ParseIP(s), port, nil
}

func (t *transport) WriteTo(b []byte, addr string) (time.Time, error) {
	ap, err := netip.ParseAddrPort(addr)
	if err != nil {
		return time.Time{}, err
	}
	_, err = t.pc.WriteTo(b, net.UDPAddrFromAddrPort(ap))
	if err == nil {
		t.sent.Add(1)
	}
	return time.Now(), err
}

func (t *transport) PacketCh() <-chan *memberlist.Packet { return t.pkts }

func (t *transport) DialTimeout(addr string, timeout time.Duration) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return t.net.Dial(ctx, "tcp", addr)
}

func (t *transport) StreamCh() <-chan net.Conn { return t.strs }

func (t *transport) Shutdown() error {
	t.closed.Store(true)
	t.pc.Close()
	t.ln.Close()
	t.wg.Wait()
	return nil
}

func (t *transport) udpLoop() {
	defer t.wg.Done()
	buf := make([]byte, 65536)
	for {
		n, from, err := t.pc.ReadFrom(buf)
		if err != nil {
			if t.closed.Load() {
				return
			}
			continue
		}
		t.recv.Add(1)
		t.pkts <- &memberlist.Packet{Buf: append([]byte(nil), buf[:n]...), From: from, Timestamp: time.Now()}
	}
}

func (t *transport) tcpLoop() {
	defer t.wg.Done()
	for {
		c, err := t.ln.Accept()
		if err != nil {
			if t.closed.Load() {
				return
			}
			continue
		}
		t.strs <- c
	}
}
