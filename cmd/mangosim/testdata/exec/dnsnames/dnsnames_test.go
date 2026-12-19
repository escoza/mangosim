// Package dnsnames is the mangosim exec fixture for name resolution inside
// one guest (TestExecDNSNames): the guest's own hostname resolves to a
// non-loopback address (the simulated disk's /etc/hosts maps it to the
// node's 10.0.0.1), and an unknown name is a *net.DNSError with IsNotFound
// and no "udp" in its Err — the snapshot's /etc/nsswitch.conf makes the Go
// resolver files-only, so an unknown name never opens a socket. The same
// tests pass natively, where the hostname is the box's own (its /etc/hosts
// or DNS) and no-such-host.invalid is NXDOMAIN.
package dnsnames

import (
	"errors"
	"net"
	"os"
	"slices"
	"strings"
	"testing"
)

// guestHostname is the hostname a mangosim exec guest sees: wasip1 is what
// wasip1's kern.hostname sysctl answers, so it tells the fixture it runs on
// the simulated disk and not on a Linux box, whose hostname is its own.
const guestHostname = "wasip1"

// onGuest reports whether this process is an exec guest (os.Hostname is
// wasip1 there and nothing else calls it that).
func onGuest(t *testing.T) bool {
	t.Helper()
	name, err := os.Hostname()
	if err != nil {
		t.Fatalf("os.Hostname: %v", err)
	}
	return name == guestHostname
}

// TestHostnameResolves: the guest's own hostname resolves to exactly the
// snapshot's two hosts lines, the node's 10.0.0.1 first (a framework that
// advertises its address takes the first one), and the node's own address
// listens, as Listen("tcp", "10.0.0.1:0") must. Natively the same lookup
// only has to succeed: a real box's hosts file maps its hostname however
// that machine was set up, loopback included.
func TestHostnameResolves(t *testing.T) {
	name, err := os.Hostname()
	if err != nil {
		t.Fatalf("os.Hostname: %v", err)
	}
	addrs, err := net.LookupHost(name)
	if err != nil {
		var dnsErr *net.DNSError
		if !onGuest(t) && errors.As(err, &dnsErr) && dnsErr.IsNotFound {
			// A Linux box whose hostname is in no file and answers no DNS:
			// the native leg needs a normal box, where the hostname resolves.
			t.Skipf("this box does not resolve its own hostname: %v", err)
		}
		t.Fatalf("LookupHost(%q): %v", name, err)
	}
	if len(addrs) == 0 {
		t.Fatalf("LookupHost(%q) = no addresses", name)
	}
	if !onGuest(t) {
		t.Logf("native: %q resolved to %v", name, addrs)
		return
	}
	want := []string{"10.0.0.1", "127.0.0.1"}
	if !slices.Equal(addrs, want) {
		t.Fatalf("hostname %q resolved to %v; the snapshot's /etc/hosts must answer exactly %v in that order (10.0.0.1 first: a framework advertising its address takes the first one)", name, addrs, want)
	}
	l, err := net.Listen("tcp", addrs[0]+":0")
	if err != nil {
		t.Fatalf("Listen(\"tcp\", %s:0): %v; the node's own address must listen", addrs[0], err)
	}
	l.Close()
}

// TestUnknownName: an unknown name is a *net.DNSError with IsNotFound true
// and no "udp" in Err — answered from the hosts file alone, no DNS query.
// With the snapshot's `hosts: files` nsswitch the old failing path (a query
// to the fallback server: "write udp ...: connection reset by peer",
// IsNotFound false) cannot happen; a resolver that skips the files source or
// one reached through a left-out nsswitch file brings it back. The exec leg
// never skips: on the simulated disk the lookup has no resolver to miss.
func TestUnknownName(t *testing.T) {
	const name = "no-such-host.invalid"
	guest := onGuest(t)
	_, err := net.LookupHost(name)
	if err == nil {
		t.Fatalf("LookupHost(%q) resolved; the .invalid TLD must not", name)
	}
	var dnsErr *net.DNSError
	if !errors.As(err, &dnsErr) {
		t.Fatalf("LookupHost(%q): not a *net.DNSError: %v", name, err)
	}
	if dnsErr.Name != name {
		t.Fatalf("error names %q, want %q", dnsErr.Name, name)
	}
	if !dnsErr.IsNotFound {
		// The files source answers "no such host" without a query. Anything
		// else — a query that timed out, or a fast connection refused — means
		// a resolver ran: on the simulated disk that is the old failing path
		// and fails; natively it is a box with no working resolver, which the
		// native leg does not need and cannot show NXDOMAIN on.
		if guest {
			t.Fatalf("LookupHost(%q): IsNotFound false, Err %q: a DNS query left the guest", name, dnsErr.Err)
		}
		t.Skipf("this box has no working resolver for .invalid: %v", err)
	}
	if strings.Contains(dnsErr.Err, "udp") {
		t.Fatalf("LookupHost(%q): Err %q mentions udp: a DNS query left the guest", name, dnsErr.Err)
	}
}
