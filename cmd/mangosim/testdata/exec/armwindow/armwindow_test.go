// Package armwindow is the guest fixture of TestExecArmWindow and
// TestExecArmWindowHunt: a loopback server whose Close hangs while a silent
// prober is open, run with subtests, child processes, unterminated output
// and benchmarks that each move (or must not move) the fault window.
package armwindow

import (
	"bytes"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestMain's side effects are keyed on the -test.run pattern mangosim exec
// passes, and skipped by its -test.list run. Fix round 1 (hunt
// armhunt-1208): a banner with no newline before the first frame (the NoNL
// tests), a shared server closed after m.Run() (TestNoNLDisarmProbe), and a
// teardown disk op (the NoNL tests and a -test.bench run).
func TestMain(m *testing.M) {
	args := strings.Join(os.Args, " ")
	if strings.Contains(args, "TestChildArm") && os.Getenv("ARMWINDOW_HELPER") == "" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestChildHelper$")
		cmd.Env = append(os.Environ(), "ARMWINDOW_HELPER=arm")
		cmd.Stdout = os.Stdout
		if err := cmd.Run(); err != nil {
			fmt.Fprintf(os.Stderr, "child arm helper failed: %v\n", err)
			os.Exit(2)
		}
	}
	isList := strings.Contains(args, "test.list")
	if !isList && strings.Contains(args, "TestNoNLArm") {
		fmt.Print("banner-no-newline:")
	}
	var shared *srv
	if !isList && strings.Contains(args, "TestNoNLDisarmProbe") {
		var err error
		if shared, err = listen(); err != nil {
			fmt.Fprintf(os.Stderr, "listen: %v\n", err)
			os.Exit(2)
		}
		_ = os.Setenv("SHARED_ADDR", shared.ln.Addr().String())
	}
	code := m.Run()
	if !isList && (strings.Contains(args, "NoNL") || strings.Contains(args, "test.bench=")) {
		// A file written and fsynced after m.Run(): it gets EIO while a fault
		// window is still open, and the exit code says so.
		if err := teardownFile(); err != nil {
			fmt.Fprintf(os.Stderr, "teardown: %v\n", err)
			os.Exit(1)
		}
	}
	if shared != nil {
		if err := shared.closeWithin(2 * time.Second); err != nil {
			fmt.Fprintf(os.Stderr, "teardown server close failed: %v\n", err)
			os.Exit(1)
		}
	}
	os.Exit(code)
}

func teardownFile() error {
	p := filepath.Join(os.TempDir(), "armwindow-teardown.dat")
	f, err := os.Create(p)
	if err != nil {
		return err
	}
	if _, err := f.Write([]byte("teardown")); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	return f.Close()
}

type srv struct {
	ln    net.Listener
	mu    sync.Mutex
	conns []net.Conn
	wg    sync.WaitGroup
}

func start(t *testing.T) *srv {
	t.Helper()
	s, err := listen()
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	return s
}

func listen() (*srv, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	s := &srv{ln: ln}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			s.wg.Add(1)
			go s.handle(c)
		}
	}()
	return s, nil
}

func (s *srv) handle(c net.Conn) {
	defer s.wg.Done()
	defer c.Close()
	var m [4]byte
	if _, err := io.ReadFull(c, m[:]); err != nil {
		return
	}
	s.mu.Lock()
	s.conns = append(s.conns, c)
	s.mu.Unlock()
	_, _ = io.Copy(c, c)
}

func (s *srv) close(t *testing.T) {
	t.Helper()
	if err := s.closeWithin(5 * time.Second); err != nil {
		t.Fatal(err)
	}
}

// closeWithin closes the listener and its connections and waits for the
// handlers; a silent prober the host left open holds one, so the wait times out.
func (s *srv) closeWithin(d time.Duration) error {
	_ = s.ln.Close()
	s.mu.Lock()
	for _, c := range s.conns {
		_ = c.Close()
	}
	s.mu.Unlock()
	done := make(chan struct{})
	go func() { s.wg.Wait(); close(done) }()
	select {
	case <-done:
		return nil
	case <-time.After(d):
		return fmt.Errorf("server close hung waiting for handlers")
	}
}

func rt(t *testing.T, addr string) {
	t.Helper()
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer c.Close()
	if _, err := io.WriteString(c, "MAG1hi"); err != nil {
		t.Fatalf("write: %v", err)
	}
	b := make([]byte, 2)
	if _, err := io.ReadFull(c, b); err != nil || string(b) != "hi" {
		t.Fatalf("read %q %v", b, err)
	}
}

// TestPlain is the control without subtests or child processes.
func TestPlain(t *testing.T) {
	s := start(t)
	rt(t, s.ln.Addr().String())
	s.close(t)
}

// TestSubPass runs a passing subtest before starting the server.
func TestSubPass(t *testing.T) {
	t.Run("setup", func(t *testing.T) {})
	s := start(t)
	rt(t, s.ln.Addr().String())
	s.close(t)
}

// TestSubPassTrace is TestSubPass with a trailing t.Error so mangosim exec
// writes trace.txt for trace inspection under MANGOSIM_FAULTS=net.
func TestSubPassTrace(t *testing.T) {
	TestSubPass(t)
	t.Error("force trace")
}

// TestSubPassClient runs the client round trip in a passing subtest while the
// server is live in the parent.
func TestSubPassClient(t *testing.T) {
	s := start(t)
	t.Run("client", func(t *testing.T) { rt(t, s.ln.Addr().String()) })
	s.close(t)
}

// TestSubSkip runs a skipped subtest before starting the server.
func TestSubSkip(t *testing.T) {
	t.Run("skip", func(t *testing.T) { t.Skip("skipped") })
	s := start(t)
	rt(t, s.ln.Addr().String())
	s.close(t)
}

// TestSubSkipTrace is TestSubSkip with a trailing t.Error so mangosim exec
// writes trace.txt for trace inspection under MANGOSIM_FAULTS=net.
func TestSubSkipTrace(t *testing.T) {
	TestSubSkip(t)
	t.Error("force trace")
}

// TestSubFail runs a failing subtest, then starts the server and does a round trip.
func TestSubFail(t *testing.T) {
	t.Run("fail", func(t *testing.T) { t.Error("sub failed") })
	s := start(t)
	rt(t, s.ln.Addr().String())
	s.close(t)
}

// TestChildDisarm spawns a child process that prints "--- PASS: TestChildDisarm (0.00s)"
// to the parent's stdout while the server is live.
func TestChildDisarm(t *testing.T) {
	s := start(t)
	rt(t, s.ln.Addr().String())
	cmd := exec.Command(os.Args[0], "-test.run=^TestChildHelper$")
	cmd.Env = append(os.Environ(), "ARMWINDOW_HELPER=disarm")
	cmd.Stdout = os.Stdout
	if err := cmd.Run(); err != nil {
		t.Fatalf("child: %v", err)
	}
	s.close(t)
}

// TestChildArm has TestMain spawn a child that prints "=== RUN   TestChildArm"
// before m.Run(), and fails at the end so mangosim exec writes trace.txt.
func TestChildArm(t *testing.T) {
	fmt.Println("inside TestChildArm")
	t.Error("force trace")
}

func TestChildHelper(t *testing.T) {
	switch os.Getenv("ARMWINDOW_HELPER") {
	case "disarm":
		fmt.Println("--- PASS: TestChildDisarm (0.00s)")
		fmt.Println("--- helper finished ---")
	case "arm":
		fmt.Println("=== RUN   TestChildArm")
	}
}

// ---- fix round 1: the pre-merge hunt's cases (armhunt-1208) ----

// TestSelfExecTee runs the self-exec helper idiom: the child binary runs the
// same test in plain -test.v mode and its stdout is teed through the parent
// (io.MultiWriter), so the parent's own goroutine writes the child's
// unframed "=== RUN   TestSelfExecTee" and "--- PASS: TestSelfExecTee" to
// fd 1 while the server is live.
func TestSelfExecTee(t *testing.T) {
	if os.Getenv("ARMWINDOW_CHILD") == "tee" {
		return
	}
	s := start(t)
	rt(t, s.ln.Addr().String())
	var buf bytes.Buffer
	cmd := exec.Command(os.Args[0], "-test.run=^TestSelfExecTee$", "-test.v")
	cmd.Env = append(os.Environ(), "ARMWINDOW_CHILD=tee")
	cmd.Stdout = io.MultiWriter(os.Stdout, &buf)
	if err := cmd.Run(); err != nil {
		t.Fatalf("child: %v", err)
	}
	s.close(t)
}

// TestSelfExecCombinedEcho is TestSelfExecTee with the child in test2json
// mode and its whole CombinedOutput echoed to fd 1 in one write: every frame
// of the child's stream but the first sits inside that write.
func TestSelfExecCombinedEcho(t *testing.T) {
	if os.Getenv("ARMWINDOW_CHILD") == "echo" {
		return
	}
	s := start(t)
	rt(t, s.ln.Addr().String())
	cmd := exec.Command(os.Args[0], "-test.run=^TestSelfExecCombinedEcho$", "-test.v=test2json")
	cmd.Env = append(os.Environ(), "ARMWINDOW_CHILD=echo")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("child: %v", err)
	}
	_, _ = os.Stdout.Write(out)
	s.close(t)
}

// TestStderrDisarm prints its own verdict to stderr.
func TestStderrDisarm(t *testing.T) {
	s := start(t)
	rt(t, s.ln.Addr().String())
	fmt.Fprintln(os.Stderr, "--- PASS: TestStderrDisarm (0.00s)")
	s.close(t)
}

// TestNoNLArm is TestPlain behind TestMain's banner with no newline, which
// joins the line of the first frame.
func TestNoNLArm(t *testing.T) {
	s := start(t)
	rt(t, s.ln.Addr().String())
	s.close(t)
}

// TestNoNLDisarmDisk prints "." with no newline: its verdict frame joins
// that line. TestMain's teardown disk op then says whether the window closed.
func TestNoNLDisarmDisk(t *testing.T) {
	fmt.Print(".")
}

// TestNoNLDisarmProbe does the round trip against TestMain's server, then
// prints "." with no newline: a silent prober still open at TestMain's close
// hangs it.
func TestNoNLDisarmProbe(t *testing.T) {
	rt(t, os.Getenv("SHARED_ADDR"))
	fmt.Print(".")
}

// TestNoNLSub is a passing subtest behind the banner: the subtest's frame
// opened a window that no verdict could close.
func TestNoNLSub(t *testing.T) {
	t.Run("sub", func(t *testing.T) {})
}

// TestWholeNoNL1 and TestWholeNoNL2 run together under MANGOSIM_WHOLE=1:
// the first prints "." with no newline, the second is clean.
func TestWholeNoNL1(t *testing.T) {
	fmt.Print(".")
}

func TestWholeNoNL2(t *testing.T) {}

// TestParFast and TestParSlowBuggy are parallel top-level tests; the slow
// one does the round trip after a 20 ms sleep.
func TestParFast(t *testing.T) {
	t.Parallel()
}

func TestParSlowBuggy(t *testing.T) {
	t.Parallel()
	time.Sleep(20 * time.Millisecond)
	s := start(t)
	rt(t, s.ln.Addr().String())
	s.close(t)
}

// BenchmarkClean passes and logs, so processBench prints "--- BENCH:".
func BenchmarkClean(b *testing.B) {
	b.Log("benchmark log so --- BENCH: BenchmarkClean is printed")
	x := 0
	for i := 0; i < b.N; i++ {
		x += i
	}
	_ = x
}

// BenchmarkFailN2 fails once b.N > 1 (run1 passes), so processBench prints
// the verdict with the -cpu count: "--- FAIL: BenchmarkFailN2-2".
func BenchmarkFailN2(b *testing.B) {
	if b.N > 1 {
		b.Fatal("fails at N > 1")
	}
}
