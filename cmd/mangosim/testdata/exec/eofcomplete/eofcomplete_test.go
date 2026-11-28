// Package eofcomplete is the mangosim exec fixture for the D10 network close
// model (TestExecEOFComplete): a client that treats EOF as "the message is
// complete". A child guest (this test binary, the helper-process pattern)
// serves a 64 KiB response in 8 KiB chunks and the parent kills it partway
// through. Natively that is a FIN on a Linux box (the kernel closes the
// dead process's sockets), so io.ReadAll returns a short body and a nil
// error. The default posix model resets the connection instead, which hides
// the bug; -netclose linux (MANGOSIM_NETCLOSE=linux) shows it. Built for wasip1
// only.
package eofcomplete

import (
	"bytes"
	"io"
	"net"
	"os"
	"os/exec"
	"testing"
	"time"
)

const (
	chunk  = 8 << 10
	chunks = 8
)

// TestHelperServe is the child: it dials the address the parent passes and
// writes the response a chunk at a time, pausing between chunks.
func TestHelperServe(t *testing.T) {
	addr := os.Getenv("EOFCOMPLETE_ADDR")
	if addr == "" {
		return
	}
	c, err := net.Dial("tcp", addr)
	if err != nil {
		os.Stderr.WriteString("dial: " + err.Error() + "\n")
		os.Exit(2)
	}
	buf := bytes.Repeat([]byte("x"), chunk)
	for i := 0; i < chunks; i++ {
		if _, err := c.Write(buf); err != nil {
			os.Exit(3)
		}
		time.Sleep(50 * time.Millisecond)
	}
	c.Close()
	os.Exit(0)
}

// TestTruncatedResponse: the server dies after the first chunk. A read that
// ends in an error is a failure this client handles (it would retry), so
// that passes; a nil error with a short body is the bug: EOF taken as the
// whole message.
func TestTruncatedResponse(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperServe$")
	cmd.Env = append(os.Environ(), "EOFCOMPLETE_ADDR="+l.Addr().String())
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	c, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	first := make([]byte, chunk)
	if _, err := io.ReadFull(c, first); err != nil {
		t.Fatalf("first chunk: %v", err)
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	cmd.Wait()
	rest, err := io.ReadAll(c)
	if err != nil {
		t.Logf("read failed after %d bytes (%v): the client would retry", len(first)+len(rest), err)
		return
	}
	if n := len(first) + len(rest); n != chunk*chunks {
		t.Fatalf("EOF with no error after %d of %d bytes: a truncated response taken as complete", n, chunk*chunks)
	}
}
