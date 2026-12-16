package errcounts

// Fixture for the per-seed fault rate draw (exec_faultrate_draw_test.go):
// TestErrCounts ignores every disk error, counts how many operations failed,
// and fails at the end naming the count. Under a fault profile it therefore
// runs to its last operation at every rate, so the traces of two rates
// differ certainly (the fault lines and the count differ), which is what the
// rate-record replay checks below need.

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"testing"

	"go.escoza.com/mangosim/simnet"
)

func TestErrCounts(t *testing.T) {
	n, total := 0, 0
	for i := 0; i < 40; i++ {
		f, err := os.CreateTemp(t.TempDir(), fmt.Sprint(i))
		if err != nil {
			n++
			total++
			continue
		}
		total++
		if _, err := f.WriteString("data"); err != nil {
			n++
		}
		total++
		if err := f.Close(); err != nil {
			n++
		}
	}
	if n > 0 {
		t.Fatalf("%d of %d ops failed", n, total)
	}
}

// TestNetCounts is TestErrCounts on host sockets: a dial (retried, each
// failure counted), then 100 echoed messages whose every error is counted,
// and one failure at the end naming the count. Under a net profile it runs
// past every segment at every rate, so the traces of two rates differ
// certainly in the segment draws no plan lists — what a rate-record replay
// check needs (the per-op disk outcomes of a plan replay come from the plan
// itself, and a rate moves nothing there).
func TestNetCounts(t *testing.T) {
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
	n := 0
	var c net.Conn
	for try := 0; try < 5 && c == nil; try++ {
		cc, err := simnet.Net{}.Dial(context.Background(), "tcp", "n0:7000")
		if err != nil {
			n++
			continue
		}
		c = cc
	}
	if c == nil {
		t.Fatalf("no dial succeeded: %d dial errors", n)
	}
	defer c.Close()
	r := bufio.NewReader(c)
	for i := 0; i < 100; i++ {
		msg := fmt.Sprintf("message %d\n", i)
		if _, err := io.WriteString(c, msg); err != nil {
			n++
		}
		if _, err := r.ReadString('\n'); err != nil {
			n++
		}
	}
	if n > 0 {
		t.Fatalf("%d net errors", n)
	}
}
