package host

// Loopback through the host. A guest built with the stdoverlay
// "net" set gets its stock net.Listen / net.Dial TCP sockets from the host
// (mangosim.sock_listen, mangosim.sock_dial, as simnet does) and reads
// their addresses back with mangosim.sock_name. What is new on the host side:
//
//   - sock_listen with port 0 takes the node's next ephemeral port: a counter
//     per node incarnation from 49152 up, skipping ports with a live TCP
//     listener or UDP socket, wrapping at 65535 (EADDRINUSE when none is
//     free). Dials take their local port from the same counter. The counter
//     moves only inside the running guest's own calls, so ports depend only
//     on its call order.
//   - mangosim.sock_name(fd, out *[12]byte) writes [local ip 4][local port 2]
//     [remote ip 4][remote port 2], big endian (udp.go's framing). A
//     listener's local ip is the node's (10.0.0.(id+1)) and its remote is
//     zero; a connection between two sockets of one node reports 127.0.0.1
//     on both sides, any other its nodes' addresses. ENOTSOCK for files and
//     UDP sockets (UDP has its own addressing), EBADF for no fd. fd -1 asks
//     for the node itself: its ip and port 0, remote zero (the guest checks a
//     listen address against it before it opens any socket). It never
//     traces and never draws a random number.
//   - A dial to an address that is neither "nX:port" for an existing node,
//     127/8 nor 10.0.0.x of an existing node is outside the simulation: it
//     traces "dial <addr> unreachable" and fails EHOSTUNREACH, or, with
//     Config.StrictUnsupported, ends the guest and records
//     Unsupported{Call: "net: dial <addr>"} (as fs.go's nosys does).
//
// Guests that do not import mangosim.sock_name (every simnet guest built
// without the set) never reach the port-0 or sock_name paths; their dials to
// valid addresses are unchanged.

import (
	"context"
	"encoding/binary"
	"fmt"

	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/sys"

	"go.escoza.com/mangosim/trace"
)

// ephemeral takes n's next free ephemeral port.
func (s *Sim) ephemeral(n *node) (int, bool) {
	if n.nextPort < udpEphemera || n.nextPort > 65535 {
		n.nextPort = udpEphemera
	}
	for i := 0; i <= 65535-udpEphemera; i++ {
		p := n.nextPort
		if n.nextPort++; n.nextPort > 65535 {
			n.nextPort = udpEphemera
		}
		k := keyFor(n.id, p)
		if l := s.lis[k]; l != nil && !l.dead {
			continue
		}
		if u := s.udps[k]; u != nil && !u.dead {
			continue
		}
		return p, true
	}
	return 0, false
}

// dialTarget reports whether addr (hostPortAddr's output) names an existing
// node: "nX:" followed by anything. dial itself then decides refused or
// connected, exactly as before T2 (a malformed port after a valid node is not
// "outside the simulation").
func (s *Sim) dialTarget(addr string) bool {
	var id int
	if _, err := fmt.Sscanf(addr, "n%d:", &id); err != nil {
		return false
	}
	return id >= 0 && id < len(s.nodes)
}

// unreachable is a dial to addr, which is outside the simulation.
func (s *Sim) unreachable(n *node, addr string) uint32 {
	if !s.cfg.StrictUnsupported {
		s.tracef(n.name, trace.FmtDialUnreachable, guestStr(addr))
		return errnoHOSTUNREACH
	}
	s.tracef(n.name, trace.FmtDialUnreachableEndsGuest, guestStr(addr))
	if s.unsup == nil {
		s.unsup = &Unsupported{Node: n.name, Call: "net: dial " + guestStr(addr)}
	}
	panic(sys.NewExitError(UnsupportedExit))
}

func (s *Sim) sockName(ctx context.Context, m api.Module, st []uint64) {
	n := s.node(m)
	e := n.fds[int32(st[0])]
	var b [12]byte
	put := func(off int, ip [4]byte, port int) {
		copy(b[off:], ip[:])
		binary.BigEndian.PutUint16(b[off+4:], uint16(port))
	}
	switch {
	case int32(st[0]) == -1: // the node itself, no socket
		put(0, nodeIP(n.id), 0)
	case e == nil:
		st[0] = errnoBADF
		return
	case e.l != nil:
		put(0, nodeIP(n.id), e.l.port)
	case e.ep != nil:
		ep := e.ep
		lip, rip := nodeIP(ep.owner.id), nodeIP(ep.peer.owner.id)
		if ep.owner.id == ep.peer.owner.id {
			lip, rip = [4]byte{127, 0, 0, 1}, [4]byte{127, 0, 0, 1}
		}
		put(0, lip, ep.lport)
		put(6, rip, ep.peer.lport)
	default:
		st[0] = errnoNOTSOCK
		return
	}
	if !m.Memory().Write(uint32(st[1]), b[:]) {
		st[0] = errnoFAULT
		return
	}
	st[0] = 0
}
