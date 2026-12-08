// Package pebbleadapter holds the timing the pebble guest and its sweep
// target (targets/pebble) must agree on, so the two cannot drift apart: the
// dump phase's start and window, sized from the harness's own constants. The
// guest reads the constants from here; timing_test.go pins the harness's
// values through the target's flags, and targets/pebble's dumpwindow_test.go
// runs the shape the window was sized for.
package pebbleadapter

import "time"

const (
	// RestartDelay is the supervisor's virtual time from a server's exit to
	// its restart: sim's defaultRestartDelay, which the sweep row keeps (it
	// sets no -restart-delay). DumpWindow is sized for this delay.
	RestartDelay = 500 * time.Millisecond
	// Retransmit is how long the network holds a dropped segment before it
	// sends it again: the host's tcpRTOMin, Net.RTO at the default net
	// config (DropProb 0.01 a segment).
	Retransmit = 200 * time.Millisecond
	// RetryBackoff is the client's wait between two dump tries
	// (guest/main.go runClient: a try that fails at once, a refused dial or
	// a connection reset, is followed by one RetryBackoff).
	RetryBackoff = 250 * time.Millisecond
	// DumpWindow bounds the dump phase: the client decides "dumped" or
	// "dump-failed" at most DumpWindow after -dump, so the outcome is in the
	// trace before the run's stop (StopFloor is the least stop that does).
	// It covers one supervisor restart of the store during the dump's
	// reopen. Sweep seed 703853: an EIO on the MANIFEST sync ended the
	// server, the supervisor brought it back 500 ms later, and the dump
	// landed 973 ms after it began; the old 900 ms window had given up 61 ms
	// before that (harness-incomplete over a store that held every acked
	// write).
	//
	// DumpWindow = RestartDelay + RetryBackoff + RetryBackoff + Retransmit
	// = 500 ms + 250 ms + 250 ms + 200 ms = 1200 ms.
	//
	// The exit comes at X, inside the dump's first try. The restarted server
	// listens at X + RestartDelay + O (O is its open). The client tries again
	// every RetryBackoff, so the first try after that starts less than one
	// RetryBackoff later (the first RetryBackoff: the try that finds the
	// server still restarting is up to one backoff before it is up). One
	// lost segment (the SYN, the request or the response) adds Retransmit.
	// The last RetryBackoff is the reopen allowance: the dump's reopen up to
	// the stop, the restarted store's open O and the dump's reopen and
	// journal read after it together take less than that (a few ms each in
	// seed 703853: 5, 11 and 6 ms; the seeded slow-disk windows start before
	// the fault window's end, 13 s, and last at most 4 s, so none is open at
	// the dump). So the dump lands at most DumpWindow after -dump. A store
	// that stays down, or loses more than one segment, is still
	// "dump-failed".
	DumpWindow = RestartDelay + RetryBackoff + RetryBackoff + Retransmit
	// DumpAt is the guest's -dump default: when the client asks the server
	// to reopen and dump. Two seconds after the clients stop issuing (16 s),
	// so no request of the workload is pending, and DumpWindow plus DumpTail
	// before the default stop.
	DumpAt = 18 * time.Second
	// DumpTail is the slack a run needs past the dump's deadline for the
	// decision's own lines (the final reads and CLIENT DONE: 33 ms in seed
	// 703853's trace) to land in the trace.
	DumpTail = 500 * time.Millisecond
	// StopFloor is the least virtual stop that leaves the whole window and
	// the tail in the trace. The default stop (sim.Defaults, 20 s) and the
	// sweep row's are above it; timing_test.go pins them against it.
	StopFloor = DumpAt + DumpWindow + DumpTail
)
