// Package spintrap is the mangosim exec fixture for the pre-merge bug hunt of
// the spin-stall report hint (exec_spinhunt_test.go, cases H1-H7, H11): traps
// and exits that are not stalls, a child process that hits the guest memory
// cap while its parent passes, a test that logs a failure before trapping,
// and the controls (a real stall, a finite-work loop that only sleeps). The
// child-memory-cap test is declared first, so a first-hit hint scan would
// name it instead of the stall. Built for wasip1 only.
package spintrap

import (
	"crypto/sha256"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"
)

// TestHelperMemCap allocates past the guest's 4 GiB linear memory limit when
// HELPER_MEMCAP=1, so the memory cap ends the child process, never the test.
func TestHelperMemCap(t *testing.T) {
	if os.Getenv("HELPER_MEMCAP") != "1" {
		return
	}
	var hold [][]byte
	for i := 0; i < 4; i++ {
		hold = append(hold, make([]byte, 1200<<20))
	}
	_ = hold
}

// TestChildMemCap runs TestHelperMemCap as a child process and expects it to
// fail on the guest memory cap. The parent prints --- PASS and exits 0; the
// record is inconclusive on the child's cap hit, which is not this test's
// stall, and the hint must stay silent (hunt bug 2).
func TestChildMemCap(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperMemCap$")
	cmd.Env = append(os.Environ(), "HELPER_MEMCAP=1")
	if err := cmd.Run(); err == nil {
		t.Fatal("expected child memcap error")
	}
}

// TestSpinStall is the real stall the hint is for: 4 goroutines stay runnable
// in a tight mutex+Gosched loop while main sleeps 1s, so the clock freezes
// and the run ends on the wall timeout with the sleep still pending.
func TestSpinStall(t *testing.T) {
	var (
		mu   sync.Mutex
		n    int
		stop atomic.Bool
		wg   sync.WaitGroup
	)
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for !stop.Load() {
				mu.Lock()
				n++
				mu.Unlock()
				runtime.Gosched()
			}
		}()
	}
	time.Sleep(time.Second)
	stop.Store(true)
	wg.Wait()
	_ = n
}

// TestUnsafeOOBTrap traps at once on an out-of-bounds store, with no sleep
// pending anywhere: a crash at t=0, not a stall, so the hint must stay
// silent even though the record ends without a verdict at virtual 0s (hunt
// bug 3).
func TestUnsafeOOBTrap(t *testing.T) {
	p := (*byte)(unsafe.Pointer(uintptr(0x7fff0000)))
	*p = 42
	_ = *p
}

// TestBreakpointTrap traps at once on runtime.Breakpoint: as TestUnsafeOOBTrap,
// a non-stall crash the hint must stay silent on.
func TestBreakpointTrap(t *testing.T) {
	runtime.Breakpoint()
}

// TestLogOOMThenFatal logs a line quoting the runtime's out-of-memory fatal
// error and then dies of an unrelated log.Fatal: an exit without a verdict
// whose OOM text is only a log line, so the hint must stay silent (hunt bug
// 3: the OOM match is anchored to what the runtime printed itself).
func TestLogOOMThenFatal(t *testing.T) {
	t.Log("fixture line: fatal error: out of memory")
	log.Fatal("unrelated fatal config error")
}

// TestErrThenTrap logs a t.Error and only then traps: the test already showed
// a failure of its own, so the hint must stay silent (hunt bug 2).
func TestErrThenTrap(t *testing.T) {
	t.Error("failing before the trap")
	runtime.Breakpoint()
}

// TestFiniteBusyThenSleep burns a finite CPU phase and then sleeps 50ms. On a
// tight MANGOSIM_TIMEOUT the phase eats the budget and the run ends on the
// wall timeout with no sleep pending: a finite t=0 CPU phase, not a stall,
// so the hint must stay silent (hunt bug 3). With a generous timeout it
// passes.
func TestFiniteBusyThenSleep(t *testing.T) {
	buf := make([]byte, 4096)
	for i := 0; i < 200000; i++ {
		buf[0] = byte(i)
		_ = sha256.Sum256(buf)
	}
	time.Sleep(50 * time.Millisecond)
}

// TestProbeSlowIO writes a file 20000 times with no goroutine, sleep or
// timer: a test that is only slow. On a tight MANGOSIM_TIMEOUT it ends on the
// wall timeout at virtual 0s, and the hint must stay silent (review 4472
// item 1: no timer is pending, so its scheduler reads no monotonic clock).
func TestProbeSlowIO(t *testing.T) {
	p := filepath.Join(t.TempDir(), "f")
	for i := 0; i < 20000; i++ {
		if err := os.WriteFile(p, []byte{byte(i)}, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// TestProbeSlowLog logs 200000 timestamped lines to a file: each line is a
// time.Now (a realtime then a monotonic clock read) and a write. Only slow,
// so the hint must stay silent on a tight timeout (review 4472 item 1).
func TestProbeSlowLog(t *testing.T) {
	f, err := os.Create(filepath.Join(t.TempDir(), "log"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	l := log.New(f, "", log.LstdFlags|log.Lmicroseconds)
	for i := 0; i < 200000; i++ {
		l.Printf("line %d", i)
	}
}

// TestProbeTimeNow calls time.Now 5000000 times: a loop over the wall clock
// with no timer pending. Only slow, so the hint must stay silent on a tight
// timeout (review 4472 item 1: time.Now's monotonic read is not counted).
func TestProbeTimeNow(t *testing.T) {
	var sum int64
	for i := 0; i < 5000000; i++ {
		sum += time.Now().UnixNano()
	}
	_ = sum
}

// TestProbeSince sums time.Since 5000000 times: it reads only the
// monotonic clock, with no timer pending. On a tight timeout its streak of
// clock reads earns the hint, which must not claim a pending timer (review
// 4479 item 1).
func TestProbeSince(t *testing.T) {
	t0 := time.Now()
	var sum time.Duration
	for i := 0; i < 5000000; i++ {
		sum += time.Since(t0)
	}
	_ = sum
}

// TestSleepWorkLoop loops forever over a short CPU phase and a 2ms sleep: its
// sleeps fire (the clock advances), so no long wait stays pending and the
// hint must stay silent even though the run ends on the wall timeout (hunt
// bug 6: the old t=0 rule fired on it, with run-to-run jitter).
func TestSleepWorkLoop(t *testing.T) {
	buf := make([]byte, 4096)
	for {
		for i := 0; i < 6000; i++ {
			buf[0] = byte(i)
			_ = sha256.Sum256(buf)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// allocSink keeps TestProbeAllocChurn's allocations live, so the compiler
// cannot drop them.
var allocSink []byte

// TestProbeAllocChurn allocates 1 MiB per iteration 1<<30 times: an
// allocation loop with no sleep, timer or clock call. On a tight
// MANGOSIM_TIMEOUT it is only slow, so it usually gets no hint, even though
// it runs long; on a fast host its GC workers switch goroutines and can grow
// the clock-read streak past spinStallReads in 150 ms of wall, which earns
// the conditional streak text (never the pending-timer text) (slow handoff
// follow-up; review 2131 round 1).
func TestProbeAllocChurn(t *testing.T) {
	for i := 0; i < 1<<30; i++ {
		allocSink = make([]byte, 1<<20)
	}
}

// TestProbeChanPingPong passes an int back and forth over unbuffered
// channels 1<<30 times, with no sleep, timer or clock call of its own: it
// hands work between goroutines for longer than a tight MANGOSIM_TIMEOUT.
// The clock-read streak it earns is a long run, not a stalled timer, so the
// hint must also say to raise MANGOSIM_TIMEOUT (slow handoff follow-up).
func TestProbeChanPingPong(t *testing.T) {
	ping := make(chan int)
	pong := make(chan int)
	go func() {
		for v := range ping {
			pong <- v + 1
		}
	}()
	for i := 0; i < 1<<30; i++ {
		ping <- i
		<-pong
	}
	close(ping)
}
