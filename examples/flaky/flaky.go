// Package flaky is gallery (g): a fetch that races a backend goroutine
// against a deadline timer. The backend's latency is 0-49 ms, uniformly,
// and the deadline is 48.5 ms, so about one call in fifty times out. A test
// of it fails about 1 in 50 runs natively, and under
// `go test -exec 'mangosim exec'` it fails on the same named seeds every time.
package flaky

import (
	"errors"
	"math/rand/v2"
	"time"
)

// ErrTimeout is returned when the backend is slower than the deadline.
var ErrTimeout = errors.New("flaky: backend timed out")

// Deadline is how long Fetch waits for the backend.
const Deadline = 48500 * time.Microsecond

// Fetch asks the simulated backend for its answer and waits up to Deadline.
func Fetch() (int, error) { return FetchWithin(Deadline) }

// FetchWithin is Fetch with a caller-chosen deadline. The planted bug is that
// Fetch's Deadline sits half a millisecond under the backend's slowest answer;
// FetchWithin(100*time.Millisecond) is the fixed call.
func FetchWithin(deadline time.Duration) (int, error) {
	res := make(chan int, 1)
	go func() {
		time.Sleep(time.Duration(rand.IntN(50)) * time.Millisecond) // backend latency
		res <- 42
	}()
	select {
	case v := <-res:
		return v, nil
	case <-time.After(deadline):
		return 0, ErrTimeout
	}
}
