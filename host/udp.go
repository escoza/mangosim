package host

// UDP. WASI preview 1 has no datagram sockets and Go's wasip1
// net.FilePacketConn is ENOPROTOOPT, so datagrams get their own fd kind:
//
//   - mangosim.udp_bind(ip, port, out) creates a bound UDP socket and returns its
//     fd. The fd is an ordinary non-blocking fd, so the guest waits for it
//     through Go's netpoller (os.NewFile, poll_oneoff on fd_read), exactly as
//     for TCP; simnet.ListenPacket wraps it in a net.PacketConn.
//   - One fd_write is one datagram: [dst ip 4][dst port 2, big endian][payload].
//     One fd_read returns one datagram: [src ip 4][src port 2][payload],
//     truncated to the buffer like recvfrom (the excess is lost).
//   - mangosim.node_addrs(buf, cap, n) describes the node's simulated network
//     interface for go-sockaddr (compat, X7).
//
// Addresses: node i is 10.0.0.(i+1) (127.0.0.1 is the node itself). The last
// octet is one byte, so addresses are unique for at most 255 nodes (ids
// 0..254, 10.0.0.1..10.0.0.255); node id 255 would wrap to 10.0.0.0 and
// node 256 to node 0's address (nodeIP does not check). TCP
// dials accept the same addresses besides "nX:port".
//
// Delivery is the datagram model, not the TCP one, and it is honest about
// what UDP promises: on a quiet network (no partition, DropProb, LossProb,
// UDPReorderProb or UDPDupProb) every datagram arrives once, whole, and in
// order per (source node, destination node) pair, like TCP's per-direction
// FIFO (latency is still drawn per datagram; a late one delays the ones
// behind it). Faults are explicit and each leaves a trace line:
//
//   - loss: a datagram sent across a cut (a partition, either direction) is
//     lost, held partitions included, since nothing retransmits it;
//     Net.DropProb and Net.LossProb each lose it (no RTO delay);
//   - reordering: Net.UDPReorderProb is the chance a datagram skips the
//     FIFO clamp and arrives by its own latency;
//   - duplication: Net.UDPDupProb is the chance a datagram arrives a second
//     time after another latency draw (that copy skips the clamp too).
//
// Regardless of faults, a datagram for a port nobody has bound is dropped
// silently (no ICMP) and a full receive queue drops. Message boundaries are
// always kept: one write is one datagram and one read returns one.

import (
	"context"
	"encoding/binary"
	"fmt"

	"github.com/tetratelabs/wazero/api"

	"go.escoza.com/mangosim/trace"
)

const (
	errnoFAULT        = 21
	errnoADDRNOTAVAIL = 4
	errnoHOSTUNREACH  = 23
	errnoMSGSIZE      = 35

	udpHdr      = 6     // ip(4) + port(2) in front of every datagram
	udpMaxData  = 65507 // largest UDP payload over IPv4
	udpQueueCap = 256   // datagrams a socket buffers; more are dropped
	udpEphemera = 49152 // first ephemeral port
)

// udpSock is a bound UDP socket. Datagrams are stored framed, as the guest
// reads them.
type udpSock struct {
	key   string   // "nX:port"
	owner *node    // the node that bound the socket
	port  int      // bound UDP port
	q     [][]byte // queued datagrams, framed with the udpHdr prefix; a full queue drops
	dead  bool     // true once closed (closeUDP); the key may be bound again
}

// nodeIP is the simulated address of node id (id+1 must fit one octet).
func nodeIP(id int) [4]byte { return [4]byte{10, 0, 0, byte(id + 1)} }

func packIP(ip [4]byte) uint32 { return binary.BigEndian.Uint32(ip[:]) }

// ipNode maps a destination address to a node: 10.0.0.(k+1) is node k, 127/8
// is the sender itself.
func (s *Sim) ipNode(from int, ip [4]byte) (int, bool) {
	if ip[0] == 127 {
		return from, true
	}
	if ip[0] == 10 && ip[1] == 0 && ip[2] == 0 && ip[3] >= 1 && int(ip[3])-1 < len(s.nodes) {
		return int(ip[3]) - 1, true
	}
	return 0, false
}

// hostPortAddr resolves "a.b.c.d:port" to the "nX:port" form dial and listen
// use. Anything else is returned unchanged.
func (s *Sim) hostPortAddr(from int, addr string) string {
	var a, b, c, d, port int
	if n, _ := fmt.Sscanf(addr, "%d.%d.%d.%d:%d", &a, &b, &c, &d, &port); n != 5 {
		return addr
	}
	for _, o := range []int{a, b, c, d} {
		if o < 0 || o > 255 {
			return addr
		}
	}
	if id, ok := s.ipNode(from, [4]byte{byte(a), byte(b), byte(c), byte(d)}); ok {
		return keyFor(id, port)
	}
	return addr
}

func (s *Sim) udpBind(ctx context.Context, m api.Module, st []uint64) {
	n := s.node(m)
	ip, port, out := uint32(st[0]), int(int32(st[1])), uint32(st[2])
	if ip != 0 && ip != packIP(nodeIP(n.id)) && ip != 0x7f000001 {
		st[0] = errnoADDRNOTAVAIL
		return
	}
	if port < 0 || port > 65535 {
		st[0] = errnoINVAL
		return
	}
	if port == 0 {
		for p := udpEphemera; p <= 65535; p++ {
			if u := s.udps[keyFor(n.id, p)]; u == nil || u.dead {
				port = p
				break
			}
		}
		if port == 0 {
			st[0] = errnoADDRINUSE
			return
		}
	}
	key := keyFor(n.id, port)
	if u := s.udps[key]; u != nil && !u.dead {
		st[0] = errnoADDRINUSE
		return
	}
	u := &udpSock{key: key, owner: n, port: port}
	s.udps[key] = u
	fd := n.alloc(&fdEntry{u: u})
	s.tracef(n.name, trace.FmtUDPBind, key, fd)
	var b [12]byte
	binary.LittleEndian.PutUint32(b[0:], uint32(fd))
	binary.LittleEndian.PutUint32(b[4:], uint32(port))
	binary.BigEndian.PutUint32(b[8:], packIP(nodeIP(n.id)))
	if !m.Memory().Write(out, b[:]) {
		// A bad out pointer: undo the bind so the socket and its fd don't leak.
		s.closeUDP(u)
		delete(n.fds, fd)
		delete(n.flags, fd)
		st[0] = errnoFAULT
		return
	}
	st[0] = 0
}

// nodeAddrs writes the node's interface description: "<ifname> <cidr>" lines
// and a "default <ifname>" line, for go-sockaddr.
func (s *Sim) nodeAddrs(ctx context.Context, m api.Module, st []uint64) {
	n := s.node(m)
	ip := nodeIP(n.id)
	txt := fmt.Sprintf("lo 127.0.0.1/8\neth0 %d.%d.%d.%d/24\ndefault eth0\n", ip[0], ip[1], ip[2], ip[3])
	buf, capacity, np := uint32(st[0]), uint32(st[1]), uint32(st[2])
	if uint32(len(txt)) > capacity {
		st[0] = errnoINVAL
		return
	}
	if !m.Memory().Write(buf, []byte(txt)) || !m.Memory().WriteUint32Le(np, uint32(len(txt))) {
		st[0] = errnoFAULT
		return
	}
	st[0] = 0
}

// udpWrite sends the datagram in bufs from the socket's node.
func (s *Sim) udpWrite(n *node, u *udpSock, bufs [][]byte) (uint32, uint32) {
	var all []byte
	for _, b := range bufs {
		all = append(all, b...)
	}
	if len(all) < udpHdr {
		return 0, errnoINVAL
	}
	if len(all)-udpHdr > udpMaxData {
		return 0, errnoMSGSIZE
	}
	var dip [4]byte
	copy(dip[:], all[:4])
	dport := int(binary.BigEndian.Uint16(all[4:6]))
	payload := all[udpHdr:]
	dst, ok := s.ipNode(n.id, dip)
	if !ok {
		s.tracef(n.name, trace.FmtUDPUnreachable, u.key, dip[0], dip[1], dip[2], dip[3], dport)
		return 0, errnoHOSTUNREACH
	}
	sent := uint32(len(all))
	if _, cut := s.cut(n.id, dst, s.now); cut {
		s.tracef("net", trace.FmtUDPDROPSend, len(payload), n.id, u.port, dst, dport)
		return sent, 0
	}
	c := s.cfg.Net
	op := s.armDgram()
	// DropProb and LossProb are one fault for a datagram (nothing retransmits
	// it); the draws short-circuit as they always did.
	if s.armUDP(op, FUDPLoss, (c.DropProb > 0 && s.udpLossRng.Float64() < c.DropProb) || (c.LossProb > 0 && s.udpLossRng.Float64() < c.LossProb), n.id) {
		s.tracef("net", trace.FmtUDPLost, len(payload), n.id, u.port, dst, dport)
		return sent, 0
	}
	var lat int64
	if dst == n.id {
		lat = 1000
	} else {
		lat = int64(c.MinLat)
		if c.MaxLat > c.MinLat {
			lat += s.netRng.Int64N(int64(c.MaxLat - c.MinLat))
		}
		if c.SlowProb > 0 && s.netRng.Float64() < c.SlowProb {
			lat += int64(c.SlowLat)
		}
	}
	src := nodeIP(n.id)
	if dip[0] == 127 {
		src = [4]byte{127, 0, 0, 1}
	}
	fr := make([]byte, udpHdr+len(payload))
	copy(fr[:4], src[:])
	binary.BigEndian.PutUint16(fr[4:], uint16(u.port))
	copy(fr[udpHdr:], payload)
	h := fnv(payload)
	at := s.now + lat
	pair := [2]int{n.id, dst}
	if s.armUDP(op, FUDPReorder, c.UDPReorderProb > 0 && s.udpReorderRng.Float64() < c.UDPReorderProb, n.id) {
		s.tracef("net", trace.FmtUDPReorder, len(payload), n.id, u.port, dst, dport)
	} else {
		if at < s.udpLast[pair] {
			at = s.udpLast[pair]
		}
		s.udpLast[pair] = at
	}
	s.push(at, &event{kind: evUDP, idx: n.id, cid: dst, addr: keyFor(dst, dport), buf: fr, h: h})
	s.tracef(n.name, trace.FmtUDPSend, u.key, dst, dport, len(payload), h)
	if s.armUDP(op, FUDPDup, c.UDPDupProb > 0 && s.udpDupRng.Float64() < c.UDPDupProb, n.id) {
		d := int64(c.MinLat)
		if c.MaxLat > c.MinLat {
			d += s.udpDupRng.Int64N(int64(c.MaxLat - c.MinLat))
		}
		if dst == n.id {
			d = 1000
		}
		s.tracef("net", trace.FmtUDPDUP, len(payload), n.id, u.port, dst, dport)
		s.push(s.now+d, &event{kind: evUDP, idx: n.id, cid: dst, addr: keyFor(dst, dport), buf: fr, h: h})
	}
	return sent, 0
}

// udpArrive delivers a datagram event to the socket bound at its address.
func (s *Sim) udpArrive(e *event) {
	u := s.udps[e.addr]
	_, cut := s.cut(e.idx, e.cid, s.now)
	switch {
	case u == nil || u.dead || u.owner.state == stDead:
		s.tracef("net", trace.FmtUDPDROPNoSocket, len(e.buf)-udpHdr, e.addr)
	case cut:
		s.tracef("net", trace.FmtUDPDROPPartition, len(e.buf)-udpHdr, e.addr)
	case len(u.q) >= udpQueueCap:
		s.tracef("net", trace.FmtUDPDROPQueueFull, len(e.buf)-udpHdr, e.addr)
	default:
		u.q = append(u.q, e.buf)
		s.tracef("net", trace.FmtUDPDeliver, len(e.buf)-udpHdr, e.h, u.owner.name)
	}
}

// udpRead returns the oldest datagram, framed, truncated to the buffers.
func (s *Sim) udpRead(u *udpSock, bufs [][]byte) (uint32, uint32) {
	if len(u.q) == 0 {
		return 0, errnoAGAIN
	}
	d := u.q[0]
	u.q = u.q[1:]
	total := uint32(0)
	for _, b := range bufs {
		c := copy(b, d)
		d = d[c:]
		total += uint32(c)
		if len(d) == 0 {
			break
		}
	}
	return total, 0
}

func (s *Sim) closeUDP(u *udpSock) {
	u.dead = true
	u.q = nil
	if s.udps[u.key] == u {
		delete(s.udps, u.key)
	}
}
