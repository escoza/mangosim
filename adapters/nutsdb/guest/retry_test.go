package main

// Unit tests of the guest's start retry and restart-failed naming (no host,
// injected sleep): an EIO is retried up to openAttempts times, any other error
// fails on the first try, and only an EIO is named as a restart failure.

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/nutsdb/nutsdb"
)

func failN(err error, n int) (f func() error, calls *int) {
	calls = new(int)
	return func() error {
		*calls++
		if *calls <= n {
			return fmt.Errorf("open /data: %w", err)
		}
		return nil
	}, calls
}

func TestRetryEIORecoversBeforeExhaustion(t *testing.T) {
	f, calls := failN(syscall.EIO, openAttempts-1)
	var slept time.Duration
	if err := retryWith("open", f, func(d time.Duration) { slept += d }); err != nil {
		t.Fatalf("EIO on %d tries was not recovered: %v", openAttempts-1, err)
	}
	wantSlept := time.Duration(openAttempts-1) * openRetryDelay
	if *calls != openAttempts || slept != wantSlept {
		t.Errorf("calls %d slept %v, want %d calls and %v", *calls, slept, openAttempts, wantSlept)
	}
}

func TestRetryEIOBudgetBounded(t *testing.T) {
	f, calls := failN(syscall.EIO, 1<<30)
	err := retryWith("open", f, func(time.Duration) {})
	if !isEIO(err) {
		t.Fatalf("exhausted retry returned %v, want EIO", err)
	}
	if *calls != openAttempts {
		t.Errorf("EIO tried %d times, want %d", *calls, openAttempts)
	}
}

func TestRetryEIOTextFormRecognized(t *testing.T) {
	for _, msg := range []string{
		"open /data: db.buildIndexes error: read /data/0.dat: I/O error",
		"open /data: read /data/0.dat: input/output error",
	} {
		f, calls := failN(errors.New(msg), 1)
		if err := retryWith("open", f, func(time.Duration) {}); err != nil {
			t.Errorf("%q: retry failed: %v", msg, err)
		}
		if *calls != 2 {
			t.Errorf("%q: calls = %d, want 2", msg, *calls)
		}
	}
}

func TestRetryOtherErrorNotRetried(t *testing.T) {
	boom := errors.New("open /data: db.buildIndexes error: crc error")
	f, calls := failN(boom, 1<<30)
	if err := retryWith("open", f, func(time.Duration) {}); !errors.Is(err, boom) || *calls != 1 {
		t.Errorf("err %v after %d calls, want the error after 1", err, *calls)
	}
}

func TestIsEIOAndNamesRestartFailure(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want bool
	}{
		{fmt.Errorf("open /data: %w", syscall.EIO), true},
		{errors.New("open /data: db.buildIndexes error: read /data/0.dat: I/O error"), true},
		{errors.New("open /data: read /data/0.dat: input/output error"), true},
		{fmt.Errorf("open /data: %w", syscall.ENOSPC), false},
		{errors.New("open /data: db.buildIndexes error: crc error"), false},
		{nil, false},
	} {
		if got := isEIO(tc.err); got != tc.want {
			t.Errorf("isEIO(%v) = %v, want %v", tc.err, got, tc.want)
		}
	}
	if restartFailedPrefix != "restart-failed-" {
		t.Errorf("restartFailedPrefix = %q, want %q", restartFailedPrefix, "restart-failed-")
	}
}

// When ensureBuckets hits an EIO and db.Close() succeeds, openOnce clears
// isOpen and retryWith retries cleanly on a fresh db handle.
func TestOpenBucketsEIORetriesAfterCleanClose(t *testing.T) {
	s := &server{sync: true, seg: 64 << 10, dir: t.TempDir()}
	var firstDB *nutsdb.DB
	calls := 0
	s.fault = func(stage string) error {
		if stage != "buckets" {
			return nil
		}
		calls++
		if calls == 1 {
			firstDB = s.db
			return fmt.Errorf("ensureBuckets: %w", syscall.EIO)
		}
		return nil
	}
	if err := retryWith("open", s.openOnce, func(time.Duration) {}); err != nil {
		t.Fatalf("open with transient buckets EIO failed: %v", err)
	}
	if calls != 2 || !s.isOpen {
		t.Fatalf("calls=%d isOpen=%v, want 2 and true", calls, s.isOpen)
	}
	if err := firstDB.Close(); !errors.Is(err, nutsdb.ErrDBClosed) {
		t.Fatalf("first db Close = %v, want ErrDBClosed", err)
	}
	if err := s.db.Close(); err != nil {
		t.Fatal(err)
	}
}

// When ensureBuckets hits an EIO and db.Close() fails, openOnce must return the
// close error, keep isOpen true, and stop retryWith from opening the same dir a
// second time in-process.
func TestOpenCloseErrorAfterBucketsEIODoesNotRetry(t *testing.T) {
	s := &server{sync: true, seg: 64 << 10, dir: t.TempDir()}
	calls := 0
	s.fault = func(stage string) error {
		if stage != "buckets" {
			return nil
		}
		calls++
		// Close the live db first so openOnce's own db.Close() returns
		// nutsdb.ErrDBClosed.
		if err := s.db.Close(); err != nil {
			t.Fatalf("pre-close db: %v", err)
		}
		return fmt.Errorf("ensureBuckets: %w", syscall.EIO)
	}
	err := retryWith("open", s.openOnce, func(time.Duration) {})
	if calls != 1 {
		t.Fatalf("calls = %d, want 1 (must not retry after a failed Close)", calls)
	}
	if !errors.Is(err, nutsdb.ErrDBClosed) {
		t.Fatalf("err = %v, want wrapped ErrDBClosed", err)
	}
	if isEIO(err) {
		t.Fatalf("err = %v, want non-EIO close error", err)
	}
	if !s.isOpen {
		t.Fatalf("isOpen = false after failed Close, want true")
	}
}

// When ensureBuckets hits an EIO and the injected "close" fault makes
// db.Close()'s error an EIO too, openOnce must still wrap the close error in
// noRetryError: a retry would Open the same directory onto a live db. Both
// stages fire exactly once and the caller sees the whole wrapped string.
func TestOpenCloseEIOAfterBucketsEIODoesNotRetry(t *testing.T) {
	s := &server{sync: true, seg: 64 << 10, dir: t.TempDir()}
	calls := map[string]int{}
	s.fault = func(stage string) error {
		calls[stage]++
		switch stage {
		case "buckets":
			return fmt.Errorf("ensureBuckets: %w", syscall.EIO)
		case "close":
			return fmt.Errorf("close: %w", syscall.EIO)
		}
		return nil
	}
	// The injected close fault leaves the real db closed; a second Close from
	// the cleanup errors and is ignored.
	t.Cleanup(func() {
		if s.db != nil {
			_ = s.db.Close()
		}
	})
	err := retryWith("open", s.openOnce, func(time.Duration) {})
	if calls["buckets"] != 1 || calls["close"] != 1 {
		t.Fatalf("buckets=%d close=%d calls, want 1 and 1 (noRetryError must stop the retry)", calls["buckets"], calls["close"])
	}
	if !isEIO(err) || !errors.As(err, &noRetryError{}) {
		t.Fatalf("err = %v, want an EIO wrapped in noRetryError", err)
	}
	if want := "open " + s.dir + ": close after buckets EIO: close: input/output error"; err.Error() != want {
		t.Fatalf("err = %q, want %q", err.Error(), want)
	}
	if !s.isOpen {
		t.Fatalf("isOpen = false after a failed Close, want true")
	}
}

// noRetryError stops retryWith on the first try even when the wrapped close
// error is itself an EIO.
func TestRetryNoRetryErrorStopsEvenOnEIO(t *testing.T) {
	calls := 0
	err := retryWith("open", func() error {
		calls++
		return noRetryError{fmt.Errorf("close after buckets EIO: %w", syscall.EIO)}
	}, func(time.Duration) {})
	if calls != 1 {
		t.Fatalf("calls = %d, want 1", calls)
	}
	if !errors.Is(err, syscall.EIO) {
		t.Fatalf("err = %v, want wrapped EIO", err)
	}
}

// TestOpenOncePrefixesAllErrors pins Bug 4: every error returned by openOnce
// (nutsdb.Open failure, non-EIO ensureBuckets/fault error, EIO buckets error,
// and close-after-buckets-EIO error) carries the "open <dir>: " prefix that
// checker.storeUnreadable requires on FATAL and DUMPERR lines.
func TestOpenOncePrefixesAllErrors(t *testing.T) {
	t.Run("nutsdb.Open error", func(t *testing.T) {
		blocker := filepath.Join(t.TempDir(), "file")
		if err := os.WriteFile(blocker, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		dir := filepath.Join(blocker, "db")
		s := &server{sync: true, seg: 64 << 10, dir: dir}
		err := s.openOnce()
		if err == nil || !strings.HasPrefix(err.Error(), "open "+dir+": ") {
			t.Fatalf("err = %v, want prefix %q", err, "open "+dir+": ")
		}
	})
	t.Run("non-EIO buckets error", func(t *testing.T) {
		dir := t.TempDir()
		s := &server{sync: true, seg: 64 << 10, dir: dir}
		s.fault = func(stage string) error {
			if stage == "buckets" {
				return errors.New("planted failreopen: synthetic non-EIO open error")
			}
			return nil
		}
		err := s.openOnce()
		if err == nil || !strings.HasPrefix(err.Error(), "open "+dir+": ") {
			t.Fatalf("err = %v, want prefix %q", err, "open "+dir+": ")
		}
		if err := s.db.Close(); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("EIO buckets error", func(t *testing.T) {
		dir := t.TempDir()
		s := &server{sync: true, seg: 64 << 10, dir: dir}
		s.fault = func(stage string) error {
			if stage == "buckets" {
				return fmt.Errorf("write %s/bucket.Meta: %w", dir, syscall.EIO)
			}
			return nil
		}
		err := s.openOnce()
		if err == nil || !strings.HasPrefix(err.Error(), "open "+dir+": ") || !isEIO(err) {
			t.Fatalf("err = %v, want open-prefixed EIO", err)
		}
	})
	t.Run("close after buckets EIO", func(t *testing.T) {
		dir := t.TempDir()
		s := &server{sync: true, seg: 64 << 10, dir: dir}
		s.fault = func(stage string) error {
			if stage == "buckets" {
				_ = s.db.Close()
				return syscall.EIO
			}
			return nil
		}
		err := s.openOnce()
		if err == nil || !strings.HasPrefix(err.Error(), "open "+dir+": ") || !errors.Is(err, nutsdb.ErrDBClosed) {
			t.Fatalf("err = %v, want open-prefixed ErrDBClosed", err)
		}
	})
}
