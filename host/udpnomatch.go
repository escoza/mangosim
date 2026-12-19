package host

// UDP sends that found no socket (mangosim.udp_nomatch). A guest built with
// the net set reports one import call for every datagram its fake UDP send
// could not deliver: the address it was sent to held no socket, so the fake
// refused the connected write (ECONNRESET) or silently dropped the
// unconnected one, where Linux's ICMP port unreachable would surface the same
// closed port on a later call. The host counts the misses per node (the trace
// line's node is the one that missed), traces one line per distinct address,
// and Result and StoppedError carry the run's count and last address, which
// exec's timeout verdict appends (the net-gaps plan, PR B). Off the hot path
// (B2): only a send that found no socket calls the import. A call draws
// nothing and moves no clock, event or id, so it adds only its trace line and
// the record (H1, TestUdpNomatchCostsOnlyItsLine); a guest with no miss never
// calls it, though its trace can still move with the guest binary's layout,
// which the overlay's code changes (scripts/targethash.sh "When a pin
// moves"). The first miss's time is the trace line's own timestamp, so the
// record keeps no second copy of it.

import (
	"context"

	"github.com/tetratelabs/wazero/api"

	"go.escoza.com/mangosim/trace"
)

// udpNomatch is mangosim.udp_nomatch(port, addr, addrLen): the guest's UDP
// send to the addr text ("127.0.0.1:9", the port inside it) found no socket.
// It traces the address once per distinct address of the calling incarnation
// and moves the run's record (udpMissN, udpMissLast). A bad pointer cannot
// come from the net set's overlay, so it is dropped without a count.
func (s *Sim) udpNomatch(_ context.Context, m api.Module, st []uint64) {
	n := s.node(m)
	b, ok := m.Memory().Read(uint32(st[1]), uint32(st[2]))
	if !ok {
		return
	}
	addr := guestStr(string(b))
	if n.udpMissSeen == nil {
		n.udpMissSeen = map[string]bool{}
	}
	if !n.udpMissSeen[addr] {
		n.udpMissSeen[addr] = true
		s.tracef(n.name, trace.FmtUdpNomatch, addr)
	}
	s.udpMissN++
	s.udpMissLast = addr
}

// udpMiss is the run's record at the end: the count and last address
// (udpMissN, udpMissLast) for Result and StoppedError, "": no miss.
func (s *Sim) udpMiss() (int, string) {
	return s.udpMissN, s.udpMissLast
}
