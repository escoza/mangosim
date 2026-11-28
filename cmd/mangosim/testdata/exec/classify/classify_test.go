// Package classify is the mangosim exec classification fixture
// (TestExecClassify): one test per class. Built for wasip1 only.
package classify

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// TestPass also proves the package directory mount and TMPDIR: it reads its
// testdata and writes a temp dir on the simulated disk.
func TestPass(t *testing.T) {
	b, err := os.ReadFile("testdata/hello.txt")
	if err != nil || string(b) != "hello\n" {
		t.Fatalf("testdata/hello.txt: %q, %v", b, err)
	}
	d := t.TempDir()
	if err := os.WriteFile(filepath.Join(d, "x"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Second) // virtual
}

func TestFail(t *testing.T) { t.Fatal("deliberate failure") }

func TestSkip(t *testing.T) { t.Skip("deliberately skipped") }

var sink int

// TestBusy spins without yielding: only the wall timeout stops it.
func TestBusy(t *testing.T) {
	for i := 0; ; i++ {
		sink += i
	}
}

// TestExec and TestNetwork fail inside the guest (os/exec on wasip1, the
// in-guest fake network) without calling the host, so the host never ends
// the guest and they classify as fail: unsupported needs the host to end
// the guest on an unimplemented call (PR #50 reviews, B1).
func TestExec(t *testing.T) {
	if err := exec.Command("ls").Run(); err != nil {
		t.Fatal(err)
	}
}

func TestNetwork(t *testing.T) {
	c, err := net.DialTimeout("tcp", "8.8.8.8:53", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
}

func TestPanic(t *testing.T) {
	var m map[string]int
	m["x"] = 1
}
