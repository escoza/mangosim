// Added to package runtime by mangosim's "leak" overlay set
// (stdoverlay/leak.go); not part of the Go distribution.

//go:build wasip1

package runtime

import (
	"internal/runtime/atomic"
	"unsafe"
)

// The sizes the stack dump grows through: the first buffer, doubled until
// the dump fits or the last one is full.
const (
	mangosimLeakFirstStack = 64 << 10 // bytes
	mangosimLeakMaxStack   = 4 << 20  // bytes; a dump that fills it is passed on as truncated as it is
)

// mangosimLeakMaxReaders is the size of mangosimLeakBuf, the one buffer
// filled under the netpoller's lock, where nothing may allocate: a GC assist
// there could park the lock's holder behind another goroutine that waits for
// the same lock.
const mangosimLeakMaxReaders = 256

// mangosim_leak_settle asks the host how long the process runs on before it
// exits: nanoseconds, 0 for not at all. The host decides from the exit code
// and its own leak settings; with none it answers 0 and the hook does
// nothing more.
//
//go:wasmimport mangosim leak_settle
//go:noescape
func mangosim_leak_settle(code int32) int64

// mangosim_leak_report hands the host nreaders 16-byte records at readers
// (mangosimLeakReader: a goroutine parked in a socket read, and its fd) and
// the stackLen bytes of stack dump at stack. Both stay valid for the call.
//
//go:wasmimport mangosim leak_report
//go:noescape
func mangosim_leak_report(readers unsafe.Pointer, nreaders int32, stack unsafe.Pointer, stackLen int32)

// mangosimLeakReader is one record of the array mangosim_leak_report reads.
type mangosimLeakReader struct {
	goid uint64 // goid of the goroutine parked in a read on fd
	fd   int32  // the guest's file descriptor
	_    int32  // reserved, zero
}

// mangosimLeakSettling is set once the first os.Exit caller receives a
// non-zero settle duration. Any later os.Exit caller parks forever so the
// first caller finishes settling, reports an uncorrupted snapshot, and exits
// with its own exit code. On single-threaded wasip1, mangosim_leak_settle
// does not yield, so Load followed by Store(true) admits at most one settler;
// when leak_settle returns <= 0 the flag stays false and nothing parks.
var mangosimLeakSettling atomic.Bool

// os_mangosimBeforeExit is os.mangosimBeforeExit, which os.Exit calls (the
// set's replacement of os/proc.go), the way os.runtime_beforeExit is the
// runtime's own exit hook. It does nothing off wasip1
// (mangosim_leak_other.go).
//
//go:linkname os_mangosimBeforeExit os.mangosimBeforeExit
func os_mangosimBeforeExit(code int) { mangosimBeforeExit(int32(code)) }

// mangosimBeforeExit runs when a guest built with the set calls os.Exit,
// before the runtime's own exit hook and the exit. The host answers
// mangosim.leak_settle with a settle time; when it gives one, the hook
// sleeps it as any goroutine does (timeSleep: the scheduler and the host's
// clock run, so guest timers such as read deadlines fire), then reports the
// goroutines still parked in a socket read and every goroutine's stack from
// one consistent snapshot. With 0 it returns at once, and the process exits
// as if there were no set.
func mangosimBeforeExit(code int32) {
	if mangosimLeakSettling.Load() {
		select {}
	}
	ns := mangosim_leak_settle(code)
	if ns <= 0 {
		return
	}
	mangosimLeakSettling.Store(true)
	timeSleep(ns)
	readers, stack := mangosimLeakSnapshot()
	var readersPtr, stackPtr unsafe.Pointer
	if len(readers) > 0 {
		readersPtr = unsafe.Pointer(&readers[0])
	}
	if len(stack) > 0 {
		stackPtr = unsafe.Pointer(&stack[0])
	}
	mangosim_leak_report(readersPtr, int32(len(readers)), stackPtr, int32(len(stack)))
}

// mangosimLeakBuf is the static first-pass buffer of mangosimLeakSnapshot.
var mangosimLeakBuf [mangosimLeakMaxReaders]mangosimLeakReader

// mangosimLeakSnapshot captures the parked socket readers (netpoll pds whose
// rg holds a *g) and Stack(buf, true) consistently: buffers are grown outside
// the scan-stack-verify sequence, and if either buffer is too small (including
// reader growth across passes) or the reader set changed across Stack (e.g.
// from a GC yield or startTheWorld's netpoll(0)), it retries.
func mangosimLeakSnapshot() ([]mangosimLeakReader, []byte) {
	readersBuf := mangosimLeakBuf[:]
	stackBuf := make([]byte, mangosimLeakFirstStack)
	for {
		n := mangosimLeakScan(readersBuf)
		if n > len(readersBuf) {
			readersBuf = make([]mangosimLeakReader, n)
			continue
		}
		sn := Stack(stackBuf, true)
		if sn == len(stackBuf) && len(stackBuf) < mangosimLeakMaxStack {
			next := len(stackBuf) * 2
			if next > mangosimLeakMaxStack {
				next = mangosimLeakMaxStack
			}
			stackBuf = make([]byte, next)
			continue
		}
		readers := readersBuf[:n]
		if mangosimLeakSame(readers) {
			return readers, stackBuf[:sn]
		}
	}
}

// mangosimLeakScan fills dst, up to its length, with the readers in the
// netpoller's table and returns how many there are. It allocates nothing:
// it holds the netpoller's lock.
func mangosimLeakScan(dst []mangosimLeakReader) int {
	lock(&mtx)
	n := 0
	for _, pd := range pds {
		if rg := pd.rg.Load(); rg > pdWait {
			if n < len(dst) {
				dst[n] = mangosimLeakReader{goid: guintptr(rg).ptr().goid, fd: int32(pd.fd)}
			}
			n++
		}
	}
	unlock(&mtx)
	return n
}

// mangosimLeakSame reports whether the netpoller's table still holds the
// exact same parked readers as want. It allocates nothing.
func mangosimLeakSame(want []mangosimLeakReader) bool {
	lock(&mtx)
	n := 0
	same := true
	for _, pd := range pds {
		if rg := pd.rg.Load(); rg > pdWait {
			if n >= len(want) || want[n].goid != guintptr(rg).ptr().goid || want[n].fd != int32(pd.fd) {
				same = false
				break
			}
			n++
		}
	}
	unlock(&mtx)
	return same && n == len(want)
}
