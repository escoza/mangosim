// Package memcap is the fixture of TestExecMemCapReal: tests that end at
// wasm32's 4 GiB linear memory limit (one grow past it, which the host
// refuses without allocating it, so the run is cheap; memcapbig has the
// heap that creeps up to it), tests that report a failure or only log before it,
// and two out-of-memory exits the limit did not cause. Built for wasip1
// only.
package memcap

import (
	"fmt"
	"os"
	"testing"
)

var held [][]byte // the slabs, kept live

// slabs allocates the MiB sizes in order and keeps them.
func slabs(mib ...int) {
	for _, m := range mib {
		b := make([]byte, m<<20)
		b[len(b)-1] = 1
		held = append(held, b)
	}
}

// TestJump: 64 MiB in use, then one 4032 MiB slab: the grow jumps past 4 GiB.
func TestJump(t *testing.T) { slabs(64, 4032) }

// TestErrorThenCap fails (t.Error), then hits the limit.
func TestErrorThenCap(t *testing.T) {
	t.Error("boom: a real failure")
	slabs(64, 4032)
}

// TestDotThenError prints a partial line, fails (t.Error), then hits the
// limit: the ^O lands mid-line, after the dot.
func TestDotThenError(t *testing.T) {
	fmt.Print(".")
	t.Error("boom: a real failure")
	slabs(64, 4032)
}

// TestDotThenLog prints a partial line, logs a ^O (which testing escapes
// under -test.v=test2json and prints raw in plain mode), then hits the
// limit: no failure in either mode.
func TestDotThenLog(t *testing.T) {
	fmt.Print(".")
	t.Log("note: not a failure \x0f")
	slabs(64, 4032)
}

// TestSubFailThenCap: a subtest fails (test2json prints its --- FAIL when
// it ends, plain -test.v when the parent ends), then the parent hits the
// limit.
func TestSubFailThenCap(t *testing.T) {
	t.Run("sub", func(t *testing.T) {
		fmt.Print(".")
		t.Error("boom: a real failure")
	})
	slabs(64, 4032)
}

// TestSubBareFailThenCap: a subtest fails with no message (t.Fail), then
// the parent hits the limit. Plain -test.v holds the subtest's --- FAIL in
// the parent's buffer, which the cap loses; test2json prints it when the
// subtest ends.
func TestSubBareFailThenCap(t *testing.T) {
	t.Run("sub", func(t *testing.T) { t.Fail() })
	slabs(64, 4032)
}

// TestLogThenCap only logs, then hits the limit.
func TestLogThenCap(t *testing.T) {
	t.Log("note: not a failure")
	slabs(64, 4032)
}

// TestMakeslice dies of a make the runtime rejects without growing memory
// (makeslice: len out of range), in a goroutine, so no --- FAIL.
func TestMakeslice(t *testing.T) {
	n := 5 << 30
	done := make(chan []byte)
	go func() { done <- make([]byte, n) }()
	<-done
}

// TestFakeOOM prints the runtime's out-of-memory lines itself and exits 2:
// the text of a cap hit with no refused grow.
func TestFakeOOM(t *testing.T) {
	fmt.Fprintln(os.Stderr, "runtime: out of memory: cannot allocate 1073741824-byte block (3893723136 in use)")
	fmt.Fprintln(os.Stderr, "fatal error: out of memory")
	os.Exit(2)
}
