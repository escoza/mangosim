// Package ifaddrs is the mangosim exec fixture for the node's interfaces
// (TestExecIFAddrs): net.Interfaces lists the node's two, lo (127.0.0.1/8
// and ::1/128, up|loopback|running) and eth0 (the node's own 10.0.0.1/24 on
// the one exec node, up|broadcast|multicast|running, a MAC derived from the
// node's address), InterfaceAddrs agrees with them, InterfaceByIndex(1) is
// lo and an unknown index is an error, an interface outside the table has no
// addresses and MulticastAddrs is empty (the node joins no multicast
// groups), and the first non-loopback IPv4 the walk finds — what
// an RPC framework advertises — is 10.0.0.1 under exec and dials: a
// wildcard listener on 0.0.0.0 is reached at it. Before the overlay's
// interface table the walk found nothing ("no non-loopback IPv4 address
// among 0 interfaces"). The same tests pass natively, where the interfaces
// are the box's own and only what Linux guarantees is asserted.
package ifaddrs

import (
	"net"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// replyDeadline is how long a dial or a server waits; a real or simulated
// loopback hop is faster, so a miss is a failure, not slowness.
const replyDeadline = 2 * time.Second

// onGuest reports whether this process is an exec guest (runtime.GOOS is
// wasip1 there and nothing else runs that way).
func onGuest() bool { return runtime.GOOS == "wasip1" }

// addrCIDRs lists addrs as "ip/ones" strings, what IPNet.String prints.
func addrCIDRs(t *testing.T, addrs []net.Addr) []string {
	t.Helper()
	var out []string
	for _, a := range addrs {
		s, ok := a.(*net.IPNet)
		if !ok {
			t.Fatalf("address %v is a %T, want *net.IPNet", a, a)
		}
		out = append(out, s.String())
	}
	return out
}

// hasIPNet reports whether addrs hold ip with a /ones mask.
func hasIPNet(t *testing.T, addrs []net.Addr, ip net.IP, ones int) bool {
	t.Helper()
	for _, a := range addrs {
		s, ok := a.(*net.IPNet)
		if !ok || !s.IP.Equal(ip) {
			continue
		}
		if m, _ := s.Mask.Size(); m == ones {
			return true
		}
	}
	return false
}

// walkAddress is the framework walk: the first non-loopback IPv4 address of
// an up interface, the address such code advertises. nil when there is none
// (a box without a network; the exec guest always has its 10.0.0.1).
func walkAddress(t *testing.T) net.IP {
	t.Helper()
	ifs, err := net.Interfaces()
	if err != nil {
		t.Fatalf("Interfaces: %v", err)
	}
	for _, ifc := range ifs {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := ifc.Addrs()
		if err != nil {
			t.Fatalf("%s: Addrs: %v", ifc.Name, err)
		}
		for _, a := range addrs {
			s, ok := a.(*net.IPNet)
			if !ok || s.IP.To4() == nil || s.IP.IsLoopback() {
				continue
			}
			return s.IP.To4()
		}
	}
	return nil
}

// TestInterfacesListed: the interfaces are lo with 127.0.0.1/8 among its
// addresses and one up, running non-loopback interface (natively the first
// one: Linux sets running only with a carrier, so an unplugged wired port that
// is up is passed over), whose MulticastAddrs
// and a foreign interface's Addrs answer without an error. Under exec the
// list is exactly the node's two, with Linux's MTU, flags, MAC and addresses
// (lo up|loopback|running, eth0 up|broadcast|multicast|running), both
// interfaces' MulticastAddrs are empty and a foreign interface's Addrs is
// empty.
func TestInterfacesListed(t *testing.T) {
	ifs, err := net.Interfaces()
	if err != nil {
		t.Fatalf("Interfaces: %v", err)
	}
	if len(ifs) == 0 {
		t.Fatal("Interfaces() is empty, want lo and one non-loopback interface")
	}
	var lo, eth0 *net.Interface
	for i := range ifs {
		switch {
		case ifs[i].Flags&net.FlagLoopback != 0 && lo == nil:
			lo = &ifs[i]
		case ifs[i].Flags&net.FlagLoopback == 0 && ifs[i].Flags&(net.FlagUp|net.FlagRunning) == net.FlagUp|net.FlagRunning && eth0 == nil:
			eth0 = &ifs[i]
		}
	}
	if lo == nil {
		t.Fatalf("no loopback interface among %v", ifs)
	}
	if lo.Flags&(net.FlagUp|net.FlagLoopback|net.FlagRunning) != net.FlagUp|net.FlagLoopback|net.FlagRunning {
		t.Fatalf("loopback interface %s: flags %s, want up|loopback|running among them (Linux's lo is always running)", lo.Name, lo.Flags)
	}
	if eth0 == nil {
		t.Fatalf("no up, running non-loopback interface among %v", ifs)
	}
	if eth0.Flags&(net.FlagUp|net.FlagBroadcast|net.FlagMulticast|net.FlagRunning) != net.FlagUp|net.FlagBroadcast|net.FlagMulticast|net.FlagRunning {
		t.Fatalf("%s: flags %s, want up|broadcast|multicast|running among them (an up interface with a carrier is running on Linux)", eth0.Name, eth0.Flags)
	}
	// Linux answers MulticastAddrs with the joined groups (the all-nodes
	// group of a multicast-capable interface) and an interface's Addrs by
	// its index, so a name the box does not know answers that interface's
	// addresses or none. The content is the box's own; only the error is
	// asserted here, and the exec section below asserts the node's answers.
	if _, err := lo.MulticastAddrs(); err != nil {
		t.Fatalf("%s: MulticastAddrs: %v", lo.Name, err)
	}
	if _, err := eth0.MulticastAddrs(); err != nil {
		t.Fatalf("%s: MulticastAddrs: %v", eth0.Name, err)
	}
	if _, err := (&net.Interface{Name: "eth9", Index: 9}).Addrs(); err != nil {
		t.Fatalf("foreign interface: Addrs: %v", err)
	}
	loAddrs, err := lo.Addrs()
	if err != nil {
		t.Fatalf("%s: Addrs: %v", lo.Name, err)
	}
	if !hasIPNet(t, loAddrs, net.IPv4(127, 0, 0, 1), 8) {
		t.Fatalf("%s: Addrs %v, want 127.0.0.1/8 among them", lo.Name, addrCIDRs(t, loAddrs))
	}
	walk := walkAddress(t)
	if walk == nil {
		if onGuest() {
			t.Fatal("no non-loopback IPv4 among the interfaces")
		}
		t.Skip("this box has no non-loopback IPv4 (the shape runs under exec)")
	}

	if !onGuest() {
		return // a real box's MTU, index, MAC and names are its own
	}
	if len(ifs) != 2 {
		t.Fatalf("Interfaces() = %v, want exactly lo and eth0", ifs)
	}
	if lo.Name != "lo" || lo.Index != 1 || lo.MTU != 65536 {
		t.Fatalf("lo row: %v, want index 1, MTU 65536, name lo", *lo)
	}
	if lo.Flags != net.FlagUp|net.FlagLoopback|net.FlagRunning {
		t.Fatalf("lo: flags %s, want exactly up|loopback|running, Linux's", lo.Flags)
	}
	if eth0.Name != "eth0" || eth0.Index != 2 || eth0.MTU != 1500 {
		t.Fatalf("eth0 row: %v, want index 2, MTU 1500, name eth0", *eth0)
	}
	if eth0.Flags != net.FlagUp|net.FlagBroadcast|net.FlagMulticast|net.FlagRunning {
		t.Fatalf("eth0: flags %s, want exactly up|broadcast|multicast|running, Linux's", eth0.Flags)
	}
	// The node joins no multicast groups and an interface outside the table
	// has no addresses; the walk above already exercised both calls' errors.
	for _, ifc := range []*net.Interface{lo, eth0} {
		m, err := ifc.MulticastAddrs()
		if err != nil {
			t.Fatalf("%s: MulticastAddrs: %v", ifc.Name, err)
		}
		if len(m) != 0 {
			t.Fatalf("%s: MulticastAddrs %v, want none (the node joins no multicast groups)", ifc.Name, addrCIDRs(t, m))
		}
	}
	foreign, err := (&net.Interface{Name: "eth9", Index: 9}).Addrs()
	if err != nil {
		t.Fatalf("foreign interface: Addrs: %v", err)
	}
	if len(foreign) != 0 {
		t.Fatalf("foreign interface: Addrs %v, want none (an interface the table does not list has no addresses)", addrCIDRs(t, foreign))
	}
	if got := eth0.HardwareAddr.String(); got != "02:0a:00:00:01:01" {
		t.Fatalf("eth0 MAC %s, want 02:0a:00:00:01:01 (node 0's)", got)
	}
	if got := addrCIDRs(t, loAddrs); len(got) != 2 || got[0] != "127.0.0.1/8" || got[1] != "::1/128" {
		t.Fatalf("lo: Addrs %v, want [127.0.0.1/8 ::1/128]", got)
	}
	eth0Addrs, err := eth0.Addrs()
	if err != nil {
		t.Fatalf("eth0: Addrs: %v", err)
	}
	if got := addrCIDRs(t, eth0Addrs); len(got) != 1 || got[0] != "10.0.0.1/24" {
		t.Fatalf("eth0: Addrs %v, want [10.0.0.1/24]", got)
	}
	all, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatalf("InterfaceAddrs: %v", err)
	}
	if got := addrCIDRs(t, all); len(got) != 3 || got[0] != "127.0.0.1/8" || got[1] != "::1/128" || got[2] != "10.0.0.1/24" {
		t.Fatalf("InterfaceAddrs() %v, want [127.0.0.1/8 ::1/128 10.0.0.1/24]", got)
	}
}

// TestOwnAddressDials: the probe's walk — a listener on 0.0.0.0:0 is reached
// by a dial to the first non-loopback IPv4 the interfaces list, 10.0.0.1
// under exec (the address a framework advertising its own address would
// pick). A loopback hop through the simulated network carries its usual
// latency, so the deadline only catches a real miss.
func TestOwnAddressDials(t *testing.T) {
	ip := walkAddress(t)
	if ip == nil {
		if onGuest() {
			t.Fatal("no non-loopback IPv4 among the interfaces")
		}
		t.Skip("this box has no non-loopback IPv4 (the shape runs under exec)")
	}
	if onGuest() && ip.String() != "10.0.0.1" {
		t.Fatalf("walk picked %s, want the node's 10.0.0.1", ip)
	}

	ln, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatalf("listen 0.0.0.0:0: %v", err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port

	type result struct{ msg string }
	res := make(chan result, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			res <- result{"accept: " + err.Error()}
			return
		}
		defer c.Close()
		b := make([]byte, 4)
		if err := c.SetReadDeadline(time.Now().Add(replyDeadline)); err != nil {
			res <- result{"server deadline: " + err.Error()}
			return
		}
		if _, err := c.Read(b); err != nil {
			res <- result{"server read: " + err.Error()}
			return
		}
		if string(b) != "ping" {
			res <- result{"server read " + string(b) + ", want ping"}
			return
		}
		if _, err := c.Write([]byte("pong")); err != nil {
			res <- result{"server write: " + err.Error()}
			return
		}
		res <- result{""}
	}()

	c, err := net.Dial("tcp", net.JoinHostPort(ip.String(), strconv.Itoa(port)))
	if err != nil {
		t.Fatalf("dial %s:%d: %v", ip, port, err)
	}
	defer c.Close()
	if _, err := c.Write([]byte("ping")); err != nil {
		t.Fatalf("client write: %v", err)
	}
	if err := c.SetReadDeadline(time.Now().Add(replyDeadline)); err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 4)
	if _, err := c.Read(b); err != nil {
		t.Fatalf("client read: %v", err)
	}
	if string(b) != "pong" {
		t.Fatalf("client read %q, want pong", b)
	}
	if r := <-res; r.msg != "" {
		t.Fatal(r.msg)
	}
}

// TestInterfaceByIndex: index 1 is the loopback interface, an index no
// interface has is an error ("no such network interface", as on Linux), and
// InterfaceByName agrees with the table. Under exec index 2 is eth0.
func TestInterfaceByIndex(t *testing.T) {
	lo, err := net.InterfaceByIndex(1)
	if err != nil {
		t.Fatalf("InterfaceByIndex(1): %v", err)
	}
	if lo.Flags&net.FlagLoopback == 0 {
		t.Fatalf("index 1 is %s, flags %s, want a loopback interface", lo.Name, lo.Flags)
	}
	if byName, err := net.InterfaceByName(lo.Name); err != nil || byName.Index != lo.Index {
		t.Fatalf("InterfaceByName(%q): %v, index %v, want index %d", lo.Name, err, byName, lo.Index)
	}

	ifs, err := net.Interfaces()
	if err != nil {
		t.Fatalf("Interfaces: %v", err)
	}
	max := 0
	for _, ifc := range ifs {
		if ifc.Index > max {
			max = ifc.Index
		}
	}
	if _, err := net.InterfaceByIndex(max + 1000); err == nil || !strings.Contains(err.Error(), "no such network interface") {
		t.Fatalf("InterfaceByIndex(%d): %v, want no such network interface", max+1000, err)
	}
	if _, err := net.InterfaceByName("no-such-interface-0"); err == nil || !strings.Contains(err.Error(), "no such network interface") {
		t.Fatalf("InterfaceByName: %v, want no such network interface", err)
	}

	if onGuest() {
		eth0, err := net.InterfaceByIndex(2)
		if err != nil {
			t.Fatalf("InterfaceByIndex(2): %v", err)
		}
		if eth0.Name != "eth0" {
			t.Fatalf("index 2 is %s, want eth0", eth0.Name)
		}
	}
}
