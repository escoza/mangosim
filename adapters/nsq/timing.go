// Package nsqadapter holds the timing that the guest and its sweep target
// (targets/nsq) must agree on, so the two cannot drift apart: the
// guest's consume-phase deadline, and the least host stop that lets the
// decision land in the trace. The guest reads the constants from here; a
// test pins the target's default stop and the sweep row's against them
// (stop_test.go TestDefaultStopCoversDumpWindow).
package nsqadapter

import "time"

const (
	// DumpAt is the guest's -dump default: when the client starts the consume
	// phase (guest/main.go's dump flag).
	DumpAt = 12 * time.Second
	// DumpWindow bounds the dump phase: the client decides at most DumpWindow
	// after the dump starts (guest/main.go dumpWindow). It must be long enough
	// for a live server to hand on every acked message a fault may have
	// delayed: at 6 s, sweep seeds whose drain a slow disk or a redelivery
	// held up past the window ended "consume undecided" as a tool artifact
	// (branch agent/nsq-dumpwin: 14 of 26 undecided seeds drained and decided
	// within 30 s).
	DumpWindow = 30 * time.Second
	// StopMargin is the slack a run needs past the dump's deadline for the
	// decision's own lines (and the host's closing lines after them) to land
	// in the trace.
	StopMargin = 5 * time.Second
	// StopFloor is the least virtual stop that does: a run that stops earlier
	// ends the sim before the window's decision exists, so every such seed
	// reads undecided by construction. The nsq target's default -stop must be at
	// least this.
	StopFloor = DumpAt + DumpWindow + StopMargin
)
