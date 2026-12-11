//go:build wasip1

package crashtest

import "unsafe"

// The host's crash scope (host/crashscope.go). A //go:wasmimport appears in
// the guest's module only when its function is reachable, so a guest that
// never calls CrashRecover or Ack imports none of the three.

//go:wasmimport mangosim crash_arm
func mangosimCrashArm(dir unsafe.Pointer, n uint32) uint32

//go:wasmimport mangosim crash_mark
func mangosimCrashMark() int64

//go:wasmimport mangosim crash_end
func mangosimCrashEnd() int64

// crashArm opens the host's crash scope on dir and returns its WASI errno.
func crashArm(dir string) uint32 {
	b := []byte(dir) // never empty: CrashRecover passes os.MkdirTemp's result
	return mangosimCrashArm(unsafe.Pointer(&b[0]), uint32(len(b)))
}

// crashMark is the host's candidate count so far.
func crashMark() int64 { return mangosimCrashMark() }

// crashEnd closes the scope: k >= 1 for a crash, 0 for no crash under
// CrashPlan, -1 for no crash otherwise, -2 when the run is CrashSeeded and
// the scope counted no disk operation, below -2 for a failed graft.
func crashEnd() int64 { return mangosimCrashEnd() }
