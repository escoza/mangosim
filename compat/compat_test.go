package compat_test

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"testing"
	"time"

	"go.escoza.com/mangosim/compat"
	"go.escoza.com/mangosim/host"
)

// goCmd is the go command running this test, set by TestMain (mem_test.go).
var goCmd string

// overlay writes the X2 overlay for targets/raft/modfiles/raft-x2.mod (with the test-only edits).
func overlay(t *testing.T) compat.Build {
	t.Helper()
	if testing.Short() {
		t.Skip("builds third-party modules for wasip1")
	}
	bd, err := compat.Write(goCmd, "..", "targets/raft/modfiles/raft-x2.mod", t.TempDir(), true)
	if err != nil {
		t.Fatal(err)
	}
	return bd
}

func build(t *testing.T, bd compat.Build, args ...string) []byte {
	t.Helper()
	out := filepath.Join(t.TempDir(), "g.wasm")
	a := append([]string{args[0], "-modfile=" + bd.Modfile, "-overlay=" + bd.Overlay, "-o", out}, args[1:]...)
	cmd := exec.Command(goCmd, a...)
	cmd.Dir = ".."
	cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm", "GOFLAGS=-mod=mod")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go %v: %v\n%s", a, err, b)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

var reBad = regexp.MustCompile(`(?m)^.*--- (FAIL|SKIP).*\n.*$`)

// runGuest runs a `go test -c` binary as a single guest on the simulated
// disk with -test.run run and returns its trace, whatever the outcome.
func runGuest(t *testing.T, wasm []byte, run string) []byte {
	t.Helper()
	r, err := host.Run(wasm, host.Config{
		RunSpec: host.RunSpec{
			Seed:   1,
			Nodes:  1,
			StopAt: time.Hour,
			Net:    host.DefaultNet(),
			Env:    []string{"TMPDIR=/"},
			Args:   func(int) []string { return []string{"-test.run", run, "-test.v"} },
		},
		Harness: host.Harness{
			Fast: true,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return r.Trace
}

// runTests runs a `go test -c` binary as a single guest on the simulated
// disk, fails unless every selected test passed, and returns its trace.
func runTests(t *testing.T, wasm []byte, run string) []byte {
	t.Helper()
	tr := runGuest(t, wasm, run)
	if !bytes.Contains(tr, []byte("exit 0")) || !bytes.Contains(tr, []byte("| PASS")) {
		t.Fatalf("tests did not pass:\n%s", tail(tr, 60))
	}
	if m := reBad.FindAll(tr, -1); m != nil {
		t.Fatalf("tests failed or skipped:\n%s", bytes.Join(m, []byte("\n")))
	}
	return tr
}

func tail(b []byte, n int) []byte {
	ls := bytes.Split(b, []byte("\n"))
	if len(ls) > n {
		ls = ls[len(ls)-n:]
	}
	return bytes.Join(ls, []byte("\n"))
}

// A selected subset of bbolt v1.5.0's own unit tests passes under the mangosim
// host with the overlay: open (and its error paths), put/get, transactions,
// remap after the file grows (initial mmap size, large puts and deletes
// that grow the file past several remaps), and the freelist package.
func TestBboltUnitTests(t *testing.T) {
	bd := overlay(t)
	wasm := build(t, bd, "test", "-c", "go.etcd.io/bbolt")
	// The two GB-scale tests run in a guest each. Together in one guest their
	// memory adds up (a wasm memory never shrinks and the simulated disk
	// keeps a durable copy of each file), which was 13 GB for this test.
	var tr []byte
	for _, re := range []string{
		`^TestDB_Put_VeryLarge$`,
		`^TestDB_Open_InitialMmapSize$`,
		`^(TestOpen|TestOpen_ErrNotExists|TestOpen_ErrInvalid|TestOpen_Size|TestOpen_Check|TestOpen_FileTooSmall|TestOpen_RecoverFreeList|TestDB_Open_ReadOnly|TestBucket_Put|TestBucket_Get_.*|TestBucket_Put_Large|TestBucket_Delete_Large|TestTx_.*)$`,
	} {
		tr = append(tr, runTests(t, wasm, re)...)
		debug.FreeOSMemory() // the guest is done; give its memory back before the next
	}
	n := bytes.Count(tr, []byte("--- PASS"))
	t.Logf("bbolt: %d tests passed", n)
	if n < 30 {
		t.Fatalf("only %d tests ran", n)
	}
	for _, want := range []string{"TestOpen ", "TestTx_Commit_ErrTxClosed", "TestDB_Put_VeryLarge", "TestDB_Open_InitialMmapSize", "TestBucket_Put_Large"} {
		if !bytes.Contains(tr, []byte("--- PASS: "+want)) {
			t.Errorf("%s did not pass", want)
		}
	}
	fl := runTests(t, build(t, bd, "test", "-c", "go.etcd.io/bbolt/internal/freelist"), ".")
	t.Logf("freelist: %d tests passed", bytes.Count(fl, []byte("--- PASS")))
}

// The raft guest builds with raft-boltdb/v2 and raft-wal v0.5.0 through
// the overlay (-tags mangosim_x2).
func TestRaftX2Builds(t *testing.T) {
	bd := overlay(t)
	if w := build(t, bd, "build", "-tags", "mangosim_x2", "./raftguest"); len(w) == 0 {
		t.Fatal("empty wasm")
	}
}
