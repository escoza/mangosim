// Command nightlybusy is the nightly watchdog fixture (D4 PR3): one guest
// that plays every part a night needs, keyed off markers in its command line
// (the scenario passes the raft flags -id/-n/-read/-role, which a flag-parsing
// guest would exit on; this one scans argv itself and ignores the rest).
//
//	-spin (extra guest arg, scenario flag -args -spin)
//	             busy-loop in one scheduler step without ever yielding to the
//	             host: only the D4 watchdog or the per-seed wall limit stops
//	             the run (the seed budget)
//	-yieldloop   (extra guest arg) sleep 1 ms of virtual time in a loop
//	             forever: the scheduler keeps taking steps, so a step-boundary
//	             wall limit (mangosim sweep -seed-timeout) stops the run
//	-bug nosync  the servers dump logs that disagree on entry 1's hash: the
//	             checker's "log matching" violation (the violating control)
//	no marker    the servers dump agreeing logs and the client completes one
//	             failed put and one acknowledged read of the initial state: a
//	             clean, non-vacuous run with an op to judge (the clean
//	             control; a run that acknowledges no op is inconclusive,
//	             checker SPEC.md invariant 22)
//
// The line formats are the raft guests' the checker parses (checker
// lineShapes, dumpLayouts, parseDump): the client's "H <verb> <id> ..." and
// the servers' DUMP key=value..., LOG <index> <term> <type> <hash>, FSM
// <state>.
package main

import (
	"fmt"
	"os"
	"strconv"
	"sync/atomic"
	"time"
)

var stop atomic.Bool

func main() {
	spin, yieldloop, bug, client := false, false, false, false
	a := os.Args[1:]
	for i := 0; i < len(a); i++ {
		switch a[i] {
		case "-spin":
			spin = true
		case "-yieldloop":
			yieldloop = true
		case "-bug":
			if i+1 < len(a) {
				bug, i = a[i+1] != "", i+1
			}
		case "-id":
			if i+1 < len(a) {
				if v, err := strconv.Atoi(a[i+1]); err == nil {
					node, i = v, i+1
				}
			}
		case "-role":
			if i+1 < len(a) {
				client, i = a[i+1] == "client", i+1
			}
		}
	}
	switch {
	case spin:
		n := 0
		for !stop.Load() {
			n++
		}
		fmt.Println("unreachable", n)
	case yieldloop:
		for !stop.Load() {
			time.Sleep(time.Millisecond)
		}
		fmt.Println("unreachable")
	case client:
		// A failed put, so the run is not vacuous (checker.VacuousNoOps) and
		// no acknowledged write constrains the servers' logs, and a barrier
		// read of k acknowledged at index 0 with no value (the initial
		// state), so the run has an acknowledged op (not checker.NoAckedOp).
		fmt.Println("H inv 1 0 put k v n0")
		fmt.Println("H fail 1 no leader")
		fmt.Println("H inv 2 0 get k barrier n0")
		fmt.Println("H ok 2 0 -")
	default:
		// Entry (1, term 1) with a hash that differs between even and odd
		// servers under -bug: n0 and n1 disagree on it, n2 sides with n0.
		hash := "0000"
		if bug {
			hash = fmt.Sprintf("%04x", node%2*0x1111)
		}
		dump(hash)
	}
}

// node is this guest's scenario node id (-id), read in main.
var node int

// dump prints one server's end-of-run log dump: a single entry at index 1.
func dump(hash string) {
	fmt.Println("DUMP first=1 last=1 commit=1 applied=1 snap=0 term=1")
	fmt.Println("LOG 1 1 0 " + hash)
	fmt.Println("FSM idle")
}
