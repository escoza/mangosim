package main

// Unit tests of the guest's start retry (retryWith, injected sleep, no wall
// time): an ENOSPC at start outlasts the longest disk-full window the host can
// plan, an EIO keeps its own smaller budget, anything else is not retried.

import (
	"errors"
	"fmt"
	"os"
	"syscall"
	"testing"
	"time"

	"go.escoza.com/mangosim/host"
)

// failN returns a func that fails with err (wrapped as badger does) on its
// first n calls and then succeeds, and a counter of the calls.
func failN(err error, n int) (f func() error, calls *int) {
	calls = new(int)
	return func() error {
		*calls++
		if *calls <= n {
			return fmt.Errorf("open /data/LOCK: %w", err)
		}
		return nil
	}, calls
}

func TestRetryENOSPCOutlastsWindow(t *testing.T) {
	// A longest disk-full window (diskFullWindow) that is open from the first
	// try fails the tries made at 0, 0.5 s, ... up to the window's length.
	inside := int(diskFullWindow / openRetryDelay)
	f, calls := failN(syscall.ENOSPC, inside)
	var slept time.Duration
	if err := retryWith("open", f, func(d time.Duration) { slept += d }); err != nil {
		t.Fatalf("a window of %v (%d failed tries) was not outlasted: %v", diskFullWindow, inside, err)
	}
	if *calls != inside+1 || slept < diskFullWindow {
		t.Errorf("calls %d slept %v, want %d calls and at least %v", *calls, slept, inside+1, diskFullWindow)
	}
}

func TestRetryENOSPCBoundedAndNamed(t *testing.T) {
	f, calls := failN(syscall.ENOSPC, 1<<30)
	err := retryWith("open", f, func(time.Duration) {})
	if !isENOSPC(err) {
		t.Fatalf("exhausted retry returned %v, want the ENOSPC", err)
	}
	if *calls != diskFullAttempts {
		t.Errorf("tried %d times, want diskFullAttempts = %d", *calls, diskFullAttempts)
	}
}

func TestRetryEIOBudgetUnchanged(t *testing.T) {
	f, calls := failN(syscall.EIO, 1<<30)
	if err := retryWith("open", f, func(time.Duration) {}); !isEIO(err) {
		t.Fatalf("got %v", err)
	}
	if *calls != openAttempts {
		t.Errorf("EIO tried %d times, want %d", *calls, openAttempts)
	}
}

func TestRetryOtherErrorNotRetried(t *testing.T) {
	boom := errors.New("a stand-in error with no errno")
	f, calls := failN(boom, 1<<30)
	if err := retryWith("open", f, func(time.Duration) {}); !errors.Is(err, boom) || *calls != 1 {
		t.Errorf("err %v after %d calls, want the error after 1", err, *calls)
	}
}

// ENOSPC is recognised through badger's %v wrapping too, and the two errnos
// stay distinct.
func TestErrnoDetection(t *testing.T) {
	if !isENOSPC(errors.New("Cannot write pid file: no space left on device")) {
		t.Error("text form not recognised")
	}
	if isENOSPC(syscall.EIO) || isEIO(syscall.ENOSPC) || isENOSPC(nil) || isEIO(nil) {
		t.Error("EIO and ENOSPC must stay distinct, nil is neither")
	}
}

// Only the injected errnos are named as a restart failure; anything else stays
// a plain FATAL.
func TestNamesRestartFailure(t *testing.T) {
	for _, c := range []struct {
		err  error
		want bool
	}{
		{fmt.Errorf("open /data: %w", syscall.EIO), true},
		{fmt.Errorf("open /data: %w", syscall.ENOSPC), true},
		{errors.New("a stand-in error with no errno"), false},
		{nil, false},
	} {
		if got := namesRestartFailure(c.err); got != c.want {
			t.Errorf("namesRestartFailure(%v) = %v, want %v", c.err, got, c.want)
		}
	}
}

// A file listed by ReadDir and removed before the stand-in fsync opens it (a
// flushed .mem file) is skipped; a file that is there is synced; any other open
// error is still an error.
func TestSyncFileVanished(t *testing.T) {
	dir := t.TempDir()
	if err := syncFile(dir, "000001.mem"); err != nil {
		t.Errorf("vanished file: %v", err)
	}
	if err := os.WriteFile(dir+"/000002.sst", []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := syncFile(dir, "000002.sst"); err != nil {
		t.Errorf("present file: %v", err)
	}
	// a path whose parent is a regular file fails with ENOTDIR, not ENOENT
	if err := syncFile(dir+"/000002.sst", "x"); err == nil {
		t.Error("an open error other than ENOENT was swallowed")
	}
}

// The disk-full budget must cover the longest window the host plans, and be
// no longer than it. The bound comes from the real fault planner
// (host.GeneratePlan with only the disk-full kind in the mix), not from the
// source text, so widening or narrowing the window in host/plan.go, by any
// expression, moves what this test reads.
func TestDiskFullWindowMatchesHost(t *testing.T) {
	var hi time.Duration
	n := 0
	for seed := uint64(1); seed <= 40; seed++ {
		p, err := host.GeneratePlan(host.Config{
			RunSpec: host.RunSpec{
				Seed:       seed,
				Nodes:      1,
				Servers:    1,
				StopAt:     40 * time.Second,
				RandFaults: 50,
				FaultMix:   host.FaultMix{DiskFull: 1},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range p.Faults {
			if e.Kind != host.FDiskFull {
				t.Fatalf("seed %d: fault %q in a disk-full-only mix", seed, e.Kind)
			}
			hi, n = max(hi, e.Dur.D()), n+1
		}
	}
	if n != 40*50 {
		t.Fatalf("planned %d disk-full faults, want %d", n, 40*50)
	}
	// dur(lo, hi) draws in [lo, hi): over 2000 draws the largest is within
	// 100ms of hi, so the budget is the planned upper bound, not just above it.
	if diskFullWindow < hi {
		t.Errorf("diskFullWindow %v is below the host's longest disk-full window %v", diskFullWindow, hi)
	}
	if diskFullWindow-hi > 100*time.Millisecond {
		t.Errorf("diskFullWindow %v is more than 100ms above the host's longest disk-full window %v: keep them equal", diskFullWindow, hi)
	}
	if span := time.Duration(diskFullAttempts-1) * openRetryDelay; span <= hi {
		t.Errorf("%d tries span %v, not past the window %v", diskFullAttempts, span, hi)
	}
}

// The ENOSPC and EIO budgets are separate: each kind of failure is counted on
// its own, and a failure of the other kind neither spends nor refills it.
// The test runs every sequence of EIO and ENOSPC failures, with success after,
// up to length diskFullAttempts+openAttempts (so each kind is driven past its
// own budget, in every interleaving), and compares the calls made and the
// error returned with a reference model that keeps two counters.
func TestRetryBudgetsSeparate(t *testing.T) {
	maxLen := diskFullAttempts + openAttempts
	// model: the call that ends the retry (1-based) and its error kind, or the
	// call after all failures and "" when every failure is retried.
	model := func(seq []bool) (calls int, kind string) {
		eio, full := 0, 0
		for i, isIO := range seq {
			if isIO {
				if eio++; eio == openAttempts {
					return i + 1, "EIO"
				}
			} else if full++; full == diskFullAttempts {
				return i + 1, "ENOSPC"
			}
		}
		return len(seq) + 1, ""
	}
	runs, exhausted := 0, [2]int{}
	for n := 0; n <= maxLen; n++ {
		for bits := 0; bits < 1<<n; bits++ {
			seq := make([]bool, n) // true: EIO, false: ENOSPC
			name := make([]byte, n)
			for i := range seq {
				seq[i] = bits>>i&1 == 1
				name[i] = "SE"[bits>>i&1]
			}
			wantCalls, wantKind := model(seq)
			calls := 0
			f := func() error {
				calls++
				if calls > len(seq) {
					return nil
				}
				if seq[calls-1] {
					return fmt.Errorf("open /data/LOCK: %w", syscall.EIO)
				}
				return fmt.Errorf("open /data/LOCK: %w", syscall.ENOSPC)
			}
			err := retryWith("open", f, func(time.Duration) {})
			gotKind := ""
			switch {
			case isEIO(err):
				gotKind = "EIO"
			case isENOSPC(err):
				gotKind = "ENOSPC"
			case err != nil:
				t.Fatalf("%s: unexpected error %v", name, err)
			}
			if calls != wantCalls || gotKind != wantKind {
				t.Fatalf("failures %s: %d calls, error %q; want %d calls, error %q", name, calls, gotKind, wantCalls, wantKind)
			}
			runs++
			switch wantKind {
			case "EIO":
				exhausted[0]++
			case "ENOSPC":
				exhausted[1]++
			}
		}
	}
	// Not vacuous: every length was run and both budgets ran out in some.
	if exhausted[0] == 0 || exhausted[1] == 0 || runs != 1<<(maxLen+1)-1 {
		t.Errorf("sweep ran %d sequences, exhausted EIO %d and ENOSPC %d", runs, exhausted[0], exhausted[1])
	}
}
