// Package spinchild is the round-3 probe for the spin-stall hint's cap
// evidence from an un-waited dead child (review pr77-gemini-r3 claim 3): the
// child spins to its own memory cap and exits, the parent reads EOF, lets a
// sleep fire, then allocates cleanly to its own cap. The child's refusal-time
// streak is not the parent's, so the hint must stay silent. Built for wasip1
// only.
package spinchild

import (
	"io"
	"os"
	"os/exec"
	"testing"
	"time"
)

var (
	// held keeps the memory-cap slabs live so GC cannot reclaim them.
	held [][]byte
	// sink keeps clock-read loops live so the compiler cannot drop them.
	sink time.Duration
)

// memcapJump allocates 1 MiB blocks until the guest memory cap refuses a
// grow; capMem.Reallocate sees the refusal there (wasm32's 4 GiB limit when
// the run sets no cap).
func memcapJump() {
	for {
		b := make([]byte, 1<<20)
		b[len(b)-1] = 1
		held = append(held, b)
	}
}

// TestChildSpinToCap is the child: it spins on monotonic clock reads with no
// blocking call between them, interleaved with the allocations that reach its
// own memory cap, then dies out of memory.
func TestChildSpinToCap(t *testing.T) {
	if os.Getenv("SPINCHILD_CHILD") != "1" {
		return
	}
	t0 := time.Now()
	for {
		for range 100 {
			sink += time.Since(t0)
		}
		b := make([]byte, 1<<20)
		b[len(b)-1] = 1
		held = append(held, b)
	}
}

// TestParentAfterChildCap starts the child un-waited (no cmd.Wait), reads its
// stdout to EOF when the child dies on its own cap, lets a 5 ms sleep fire,
// then allocates cleanly to the parent's own cap.
func TestParentAfterChildCap(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^TestChildSpinToCap$")
	cmd.Env = append(os.Environ(), "SPINCHILD_CHILD=1")
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(io.Discard, out); err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)
	memcapJump()
}
