// reachlock_etcdsockopt_test.go is the guest test of the etcd client/pkg v3.5
// sockopt stub (transport/sockopt_wasm.go, upstream v3.6's file for wasm):
// TestReachFixCEtcdSockopt copies it into the transport directory of the
// probe's module copy, so unlike the other guest tests of testdata/reachlock
// it is package transport and calls the unexported controls. Each answers
// "not supported on WASM" and never success, and getControls wires each to
// the SocketOpts that asks for it, so a listener or dialer asking for port or
// address reuse fails instead of claiming the option was set. The error is
// not observed through NewListenerWithOpts: a `go test -c` binary has stock
// wasip1, whose syscall.Socket is ENOSYS, and net creates the socket before
// it runs a ListenConfig's Control.

package transport

import (
	"syscall"
	"testing"
)

func TestReachEtcdSockopt(t *testing.T) {
	const port, address = "port reuse is not supported on WASM", "address reuse is not supported on WASM"
	for _, tc := range []struct {
		name string
		ctl  func(network, addr string, conn syscall.RawConn) error
		want string
	}{
		{"setReusePort", setReusePort, port},
		{"setReuseAddress", setReuseAddress, address},
	} {
		err := tc.ctl("tcp4", "127.0.0.1:0", nil)
		if err == nil || err.Error() != tc.want {
			t.Errorf("%s: %v, want %q", tc.name, err, tc.want)
		}
	}
	// getControls adds the address control before the port one, and Control
	// returns the first error.
	for _, tc := range []struct {
		name string
		opts SocketOpts
		want string
	}{
		{"ReusePort", SocketOpts{ReusePort: true}, port},
		{"ReuseAddress", SocketOpts{ReuseAddress: true}, address},
		{"ReuseAddress and ReusePort", SocketOpts{ReuseAddress: true, ReusePort: true}, address},
	} {
		err := getControls(&tc.opts).Control("tcp4", "127.0.0.1:0", nil)
		if err == nil || err.Error() != tc.want {
			t.Errorf("SocketOpts %s: %v, want %q", tc.name, err, tc.want)
		}
	}
	if ctls := getControls(&SocketOpts{}); len(ctls) != 0 {
		t.Errorf("no socket option: %d controls, want none", len(ctls))
	} else if err := ctls.Control("tcp4", "127.0.0.1:0", nil); err != nil {
		t.Errorf("no socket option: control %v, want nil", err)
	}
}
