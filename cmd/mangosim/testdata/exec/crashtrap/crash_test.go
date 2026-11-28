// Package crashtrap is the fixture of TestExecTrapIsFail and
// TestExecTimeoutTextIsNotTimeout (bug hunt 2026-11-03, BH5 and BH2).
package crashtrap

import (
	"fmt"
	"testing"
	"unsafe"
)

// TestWildPointer reads far outside linear memory: natively a SIGSEGV (the
// test fails); in wasm an out-of-bounds trap, which the host traces as
// "error ..." and "exit 255".
func TestWildPointer(t *testing.T) {
	p := (*byte)(unsafe.Pointer(uintptr(0xfffffff0)))
	t.Log(*p)
}

// TestLogsTimeoutText passes; it only logs text that looks like the testing
// package's timeout panic (as a test of a test runner would).
func TestLogsTimeoutText(t *testing.T) {
	t.Log("child said: panic: test timed out after 1s")
}

// TestPrintsTimeoutText passes; it prints the timeout panic's first line
// unindented, as relayed child output would be, and its verdict follows.
func TestPrintsTimeoutText(t *testing.T) {
	fmt.Println("panic: test timed out after 1s")
}
