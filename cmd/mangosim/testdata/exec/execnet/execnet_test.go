// Package execnet is the mangosim exec fixture for the net and exec stdlib
// overlays together (TestExecNetAndExec): a parent listens on loopback with
// the stock net package and a child guest (this test binary, the
// helper-process pattern) dials it. Built for wasip1 only.
package execnet

import (
	"bufio"
	"net"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// TestHelperDial is the child: it dials the address the parent passes and
// sends one line.
func TestHelperDial(t *testing.T) {
	addr := os.Getenv("EXECNET_ADDR")
	if addr == "" {
		return
	}
	c, err := net.Dial("tcp", addr)
	if err != nil {
		os.Stderr.WriteString("dial: " + err.Error() + "\n")
		os.Exit(2)
	}
	if _, err := c.Write([]byte("hello from the child\n")); err != nil {
		os.Exit(3)
	}
	c.Close()
	os.Exit(0)
}

// TestChildDialsParent: the child guest shares the node's loopback, so it
// reaches the parent's listener.
func TestChildDialsParent(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	got := make(chan string, 1)
	go func() {
		c, err := l.Accept()
		if err != nil {
			got <- "accept: " + err.Error()
			return
		}
		defer c.Close()
		line, err := bufio.NewReader(c).ReadString('\n')
		if err != nil {
			got <- "read: " + err.Error()
			return
		}
		got <- line
	}()
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperDial$")
	cmd.Env = append(os.Environ(), "EXECNET_ADDR="+l.Addr().String())
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("child: %v\n%s", err, out)
	}
	if line := <-got; strings.TrimSpace(line) != "hello from the child" {
		t.Fatalf("parent got %q", line)
	}
}
