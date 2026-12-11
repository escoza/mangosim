// Package closewhileread is the mangosim exec fixture of
// TestExecGrowToLimitIsMemoryCap: the smallest guest that ends in the wasm
// "out of bounds memory access" badger's TestCloseDBWhileReading ended in.
// That test spins with its virtual clock frozen until its heap reaches the
// 4 GiB linear memory limit; this guest only walks the memory to the limit.
// The same test passes natively (it runs until the machine runs out of
// memory), so it is never run natively.
package closewhileread

import "testing"

// TestGrowToLimit keeps touched 64 KiB chunks until linear memory cannot
// grow. The Go runtime grows the last wasm pages one at a time, so memory
// reaches the 4 GiB limit exactly; what the guest does there is the host's
// to report.
func TestGrowToLimit(t *testing.T) {
	keep := make([][]byte, 70000)
	for i := 0; ; i++ {
		b := make([]byte, 64<<10)
		b[len(b)-1] = 1
		keep[i] = b
	}
}
