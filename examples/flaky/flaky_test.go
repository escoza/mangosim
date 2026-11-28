package flaky

import (
	"os"
	"runtime"
	"testing"
	"time"
)

// TestFetch is the flaky test. Natively it runs only with MANGOSIM_FLAKY_DEMO=1,
// so the module's own `go test ./...` stays green; under mangosim exec (wasip1)
// it always runs.
func TestFetch(t *testing.T) {
	if runtime.GOOS != "wasip1" && os.Getenv("MANGOSIM_FLAKY_DEMO") != "1" {
		t.Skip("the flaky demo fails about 1 in 50 natively; set MANGOSIM_FLAKY_DEMO=1 to run it")
	}
	v, err := Fetch()
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if v != 42 {
		t.Fatalf("Fetch = %d, want 42", v)
	}
}

// TestFetchFixed is TestFetch with a deadline that leaves room for the
// backend's slowest answer. It passes on every seed, so it also runs natively.
func TestFetchFixed(t *testing.T) {
	for i := 0; i < 20; i++ {
		if v, err := FetchWithin(100 * time.Millisecond); err != nil || v != 42 {
			t.Fatalf("FetchWithin = %d, %v", v, err)
		}
	}
}

// TestAnswer is stable: no timer, no race.
func TestAnswer(t *testing.T) {
	if got := 6 * 7; got != 42 {
		t.Fatalf("6*7 = %d", got)
	}
}
