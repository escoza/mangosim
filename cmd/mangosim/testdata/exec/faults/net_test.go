package faults

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"testing"

	"go.escoza.com/mangosim/simnet"
)

// TestTCPEcho runs a TCP echo server and client over host sockets
// (simnet: Go's own net.Listen on wasip1 is an in-guest fake the
// host never sees), checking every error: under MANGOSIM_FAULTS=net a reset
// fails it by reporting the error (fault-surfaced); drops only delay it.
func TestTCPEcho(t *testing.T) {
	l, err := simnet.Net{}.Listen(7000)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer l.Close()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				io.Copy(c, c)
			}()
		}
	}()
	c, err := simnet.Net{}.Dial(context.Background(), "tcp", "n0:7000")
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer c.Close()
	r := bufio.NewReader(c)
	for i := 0; i < 100; i++ {
		msg := fmt.Sprintf("message %d\n", i)
		if _, err := io.WriteString(c, msg); err != nil {
			t.Fatalf("write %d: %v", i, err)
		}
		got, err := r.ReadString('\n')
		if err != nil {
			t.Fatalf("read %d: %v", i, err)
		}
		if got != msg {
			t.Fatalf("echo %d: got %q, want %q", i, got, msg)
		}
	}
}
