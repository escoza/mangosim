package main

// The unsupported reason of a dial outside the simulation explains itself
// (the net-gaps plan, gap 1): the verdict already names the call, so the
// reason says why. Unit tests on synthetic results, beside
// exec_classify_disk_test.go's.

import (
	"testing"

	"go.escoza.com/mangosim/host"
)

// unsupResult is a synthetic one-test result the host ended on call
// (UnsupportedExit 199, no verdict and no failure output), as a strict-unsupported
// dial leaves in host.Result.Unsupported (host/loopback.go unreachable).
func unsupResult(call string) *host.Result {
	r := &host.Result{Trace: []byte("0.000000000 n0.0      | === RUN   TestX\n0.000000000 n0.0      exit 199\n")}
	r.Unsupported = &host.Unsupported{Node: "n0.0", Call: call}
	return r
}

// TestClassifyDialOutsideReason: a "net: dial" call gets the reason that says
// the address is outside the simulation and which addresses the node owns.
func TestClassifyDialOutsideReason(t *testing.T) {
	o := classify(withErrMarks, "TestX", unsupResult("net: dial 192.0.2.1:80"), nil, "1s", "0s")
	if o.Class != clsUnsupported {
		t.Fatalf("class %s (%s), want %s", o.Class, o.Reason, clsUnsupported)
	}
	want := "net: dial 192.0.2.1:80 is not implemented (the host ended the guest): outside the simulation; the node owns 127/8 and 10.0.0.1"
	if o.Reason != want {
		t.Errorf("reason %q, want %q", o.Reason, want)
	}
}

// TestClassifyOtherCallsUnchanged: the added text is the dial call's alone.
// A mutant that appends it to every unsupported call, or that keys on the
// "net: " prefix instead of "net: dial ", fails here.
func TestClassifyOtherCallsUnchanged(t *testing.T) {
	for _, call := range []string{"fs: path_symlink", "net: listen 0.0.0.0:8080"} {
		o := classify(withErrMarks, "TestX", unsupResult(call), nil, "1s", "0s")
		want := call + " is not implemented (the host ended the guest)"
		if o.Class != clsUnsupported || o.Reason != want {
			t.Errorf("%s: %s, reason %q, want %s, %q", call, o.Class, o.Reason, clsUnsupported, want)
		}
	}
}
