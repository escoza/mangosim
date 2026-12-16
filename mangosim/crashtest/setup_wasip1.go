//go:build wasip1

package crashtest

// The host's setup hold (host/arm.go setupHold, setupRelease). A
// //go:wasmimport appears in the guest's module only when its function is
// reachable, so a guest that calls Setup imports none of the crash scope's
// three: importing Setup does not make the binary a crash test, and the host
// keeps its posix disk for it (execCrashFSDefault keys on crash_arm alone).

//go:wasmimport mangosim setup_hold
func mangosimSetupHold() uint32

//go:wasmimport mangosim setup_release
func mangosimSetupRelease(id, abnormal uint32)

// setupHold opens a hold and returns its id: the host closes the fault
// window while the hold is open, and the id names it at the release.
func setupHold() uint32 { return mangosimSetupHold() }

// setupRelease closes the hold id; abnormal reports that f left by panic or
// runtime.Goexit (t.Fatal, t.Skip), so the run's record can say the setup did
// not return. A release of an id the host no longer holds does nothing.
func setupRelease(id uint32, abnormal bool) {
	a := uint32(0)
	if abnormal {
		a = 1
	}
	mangosimSetupRelease(id, a)
}
