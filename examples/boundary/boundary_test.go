package boundary

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

// TestSleepOvershoots is the stable-fail caveat of docs/troubleshooting.md: a test can
// pass natively and stable-fail under mangosim without being broken. Natively
// time.Sleep(d) returns a little after its deadline (scheduler overshoot), so
// time.Now() is strictly After(start.Add(d)) and the test passes. Under mangosim
// the virtual clock sits exactly on the sleep's deadline when it returns:
// Now() is exactly start+d, the strict After is false, and every seed fails
// (stable-fail, so `go test -exec 'mangosim exec' ./examples/boundary` reports
// this test as a failure; that failure is the demo). TestSleepDeadlineMet
// beside it is the fixed form and passes in both places.
func TestSleepOvershoots(t *testing.T) {
	const d = 100 * time.Millisecond
	start := time.Now()
	time.Sleep(d)
	if !time.Now().After(start.Add(d)) {
		t.Fatalf("time.Sleep(%s) returned at exactly start+%s", d, d)
	}
}

// TestSleepDeadlineMet is TestSleepOvershoots with the inclusive comparison:
// now is not before the deadline (now >= start+d), which holds when the clock
// is exactly on the deadline (mangosim) and when the sleep overshot (native). It
// passes natively and on every seed under mangosim.
func TestSleepDeadlineMet(t *testing.T) {
	const d = 100 * time.Millisecond
	start := time.Now()
	time.Sleep(d)
	if now := time.Now(); now.Before(start.Add(d)) {
		t.Fatalf("time.Sleep(%s) returned at start+%v, before the deadline", d, now.Sub(start))
	}
}

// The three clock fixtures below are the strict comparisons that a clock
// which reads the same twice breaks, and that the clock step's exec default
// (MANGOSIM_CLOCK_STEP, 1ns per read) fixes: each passes natively, passes on
// every seed under `go test -exec 'mangosim exec'` at the default, and fails
// on every seed with MANGOSIM_CLOCK_STEP=0 — the frozen clock the stable-fail
// caveat of docs/troubleshooting.md describes — except TestMtimeAfterRewrite,
// whose rewrite is a write and whose default 8us of write latency moves the
// clock across it: it passes with the step off alone and fails only with the
// disk frozen too (MANGOSIM_WRITE_LAT=0 MANGOSIM_OP_LAT=0, as the README's
// step-off run sets). TestSleepOvershoots above is
// the fourth of that family (it passes at the default too, measured: the read
// after the wake is a step past the deadline). TestReadsAdvance and
// TestMtimeAfterRewrite have host twins in host/clockstep_test.go, which
// drives the exectest guest over the same two checks; this package is the
// `go test -exec 'mangosim exec'` form the docs quote.

// TestReadsAdvance: a clock read taken after a thousand other reads is
// strictly after one taken before. Natively real time passes between the
// reads; under mangosim every read is one step later than the one before, so
// the last read is at least 1000ns past the first. With the step off all
// 1002 reads are the same virtual instant, the strict After is false, and the
// test fails on every seed (the shape of tendermint's block-time check and
// distribution's leeway check, which read the clock twice and compare
// strictly).
func TestReadsAdvance(t *testing.T) {
	start := time.Now()
	for i := 0; i < 1000; i++ {
		_ = time.Now()
	}
	if !time.Now().After(start) {
		t.Fatalf("1000 clock reads did not move the clock past %v", start)
	}
}

// TestMtimeAfterRewrite: a file rewritten later has a later mtime. The test
// writes a file, Stats it, spends 1 000 000 clock reads (tens of ms natively,
// more than a kernel's timestamp tick; about 1ms of step under mangosim),
// writes the file again and Stats it once more: the second mtime is strictly
// after the first. Under mangosim a stat reports the node's clock at the
// stat, and the reads moved it. With the step off the clock is frozen between
// calls, but the rewrite is a write and its default 8us of latency
// (MANGOSIM_WRITE_LAT) moves the clock across it, so the second mtime is
// later and the test passes with the step off alone; with the disk frozen too
// (MANGOSIM_WRITE_LAT=0 MANGOSIM_OP_LAT=0, as the README's step-off run sets)
// both stats report the same virtual instant, the two mtimes are equal, and
// the test fails on every seed
// (the shape of coredns's zone-reload checks, which compare mtimes of a
// rewritten file with a strict After).
func TestMtimeAfterRewrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "boundary-mtime.txt")
	if err := os.WriteFile(path, []byte("first"), 0o644); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 1_000_000; i++ {
		_ = time.Now()
	}
	if err := os.WriteFile(path, []byte("second"), 0o644); err != nil {
		t.Fatal(err)
	}
	fi2, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !fi2.ModTime().After(fi.ModTime()) {
		t.Fatalf("the rewritten file's mtime %v is not after the first write's %v", fi2.ModTime(), fi.ModTime())
	}
}

// TestEqualSpans: two spans of the same work measure the same, so the second
// is not twice the first (`2*a <= b` is false — the twice-slower guard a
// performance test writes; nats-server's `mapInsertElapsed*2 <=
// ssInsertElapsed` is one). Under mangosim a span is as long as the clock
// reads it holds, the work is the same, and the step makes each read 1ns
// later, so the spans are equal and twice one is more than the other. With
// the step off both spans read 0s and `2*0s <= 0s` fails the guard on every
// seed. The ratio check is the exec verdict only (R25, no test depends on
// load): there it compares counted clock reads, which no scheduling noise
// moves. Natively the spans are wall time and a preemption of one span
// length trips the guard — pinned to one CPU beside one busy-loop thread,
// 34 of 300 runs read 3.8ms vs 7.8ms — so there the test runs the same two
// spans (the fixture's shape, for the reader) and asserts nothing about
// their length.
func TestEqualSpans(t *testing.T) {
	work := func() {
		s := 0
		for i := 0; i < 20_000_000; i++ {
			s += i
		}
		for i := 0; i < 500; i++ {
			_ = time.Now()
		}
		if s < 0 {
			t.Log(s) // unreachable; keeps the compiler from dropping the loop
		}
	}
	a0 := time.Now()
	work()
	a := time.Since(a0)
	b0 := time.Now()
	work()
	b := time.Since(b0)
	if runtime.GOOS != "wasip1" {
		// the native ratio depends on load; under exec the spans are their
		// read counts and the check below is load-proof, so it runs there
		// only. Natively the spans still ran their 500 counted reads each.
		return
	}
	if 2*a <= b {
		t.Fatalf("the second of two equal spans took at least twice the first: %v vs %v", a, b)
	}
}
