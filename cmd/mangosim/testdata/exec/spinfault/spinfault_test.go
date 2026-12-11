// Package spinfault is the mangosim exec fixture for hunt bug 1: a faulted
// run (MANGOSIM_FAULTS=disk) whose test keeps goroutines runnable beside a
// sleeping main, writes through the disk so faults are injected, and then
// traps on an out-of-bounds store at virtual 0s. Its memory stays small, so
// the run ends on that real wasm trap, never on the guest memory cap. The
// faults-off baseline traps the same way, and attribute overwrites the
// record's own class and reason with the baseline's verdict ("fails with
// faults off too: ..."), which is where the hint used to go silent; it must
// still fire, naming the faulted run's own wasm trap
// (exec_spinhunt_test.go, case H1). Built for wasip1 only.
package spinfault

import (
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"
)

// trapAfter is how many iterations goroutine 0 runs before its
// out-of-bounds store: enough for the stall evidence (a pending sleep, a
// clock-read streak) and for disk faults to be injected.
const trapAfter = 4096

// oob is an address far past the guest's linear memory (a few MiB here,
// well under 4 GiB), so a store to it is a wasm "out of bounds memory
// access" trap; a nil store would not do, Go checks it and panics instead.
var oob = uintptr(0xFFFF_FFF0)

// TestFaultedSpinTrap spins 4 goroutines that write a file every 64
// iterations, while main sleeps 1s: under a disk fault profile faults are
// injected, the runnable goroutines hold the virtual clock at 0, and
// goroutine 0 traps after trapAfter iterations, before main's sleep ends.
func TestFaultedSpinTrap(t *testing.T) {
	dir := t.TempDir()
	var (
		stop atomic.Bool
		wg   sync.WaitGroup
	)
	for g := range 4 {
		wg.Add(1)
		p := filepath.Join(dir, string(rune('a'+g)))
		go func() {
			defer wg.Done()
			for i := 0; !stop.Load(); i++ {
				if i%64 == 0 {
					_ = os.WriteFile(p, []byte("x"), 0o644)
				}
				if g == 0 && i == trapAfter {
					*(*byte)(unsafe.Pointer(oob)) = 1
				}
				runtime.Gosched()
			}
		}()
	}
	time.Sleep(time.Second)
	stop.Store(true)
	wg.Wait()
}
