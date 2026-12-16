package host

import (
	"time"
)

// The recent-steps record behind a stopped run's spin report. A wall timeout
// (Config.Ctx or Config.WallLimit) says only that the guest did not finish;
// the shape that usually explains one - scheduler steps by the thousand, the
// virtual clock barely moving - is what debugging one needs first, and it is
// reported as the measured facts, never as a spin verdict: a spin-wait that
// yields produces exactly this shape (each turn of the wait ends in a
// poll_oneoff whose deadline the virtual clock reaches at once, wasi.go:
// poll_oneoff is the only point where a guest yields, so every turn is a
// short step and no step is ever stuck - invisible to the watchdog,
// Config.Watchdog, which judges one step that never yields), and so does
// work that never waits on a timer (CPU-bound work handed between the
// guest's goroutines: with Config.SpinYield armed, the forced waits step it
// like a spinner's). The host sees nodes' steps, not guest goroutines or
// channels, so no signal here separates the two; the report gives the
// window's numbers and exec's reason names both hypotheses. So a stoppable
// run records every step it schedules, and the record is read only when the
// run is stopped (Sim.result, StoppedError).
//
// The record is metadata only (H1, R15): nothing draws from it, nothing
// traces it, and its wall readings feed no virtual quantity (R12, as the
// watchdog's). A run that cannot be stopped records nothing, and a fork
// copies its source's samples with the rest of wch, each sample's node
// re-pointed to the fork's own (snapshot.go clone); they name nodes and hold
// wall and virtual readings only, so a fork that reports from them inherited
// a true prefix of its own schedule.
//
// The guest's function is not reported: a stopped wasm guest exposes no
// stack (wazero's function listeners see frames only while a call is in
// flight, and the stopped instance is closed), so the report names the node -
// the host's goroutine for a guest, a child process ("n0.0/p3") included -
// and never guesses a function.

// spinWinSteps is the ring's capacity and the smallest step count a spin
// verdict needs: a spin-wait produces thousands of steps a second, so a
// window of this many steps spans milliseconds of wall time; a guest that
// progresses takes fewer steps (or advances the clock past the verdict's
// bound, below). 1024, as spinYieldAfter and the spin-stall hint's
// clock-read streak.
const spinWinSteps = 1024

// spinMaxVirtPerStep is the largest virtual advance a spinning guest's steps
// may average over the window. The yields of a spin-wait are waits the clock
// reaches at once, nanoseconds to tens of microseconds each; every real wait
// - a timer a test means to sleep, a disk or network latency - advances the
// clock by milliseconds or more. The bound sits far above any spin yield and
// far below any real wait, so the verdict is stable at either edge.
const spinMaxVirtPerStep = 250 * time.Microsecond

// stepSample is one recorded scheduler step.
type stepSample struct {
	wall int64 // wall ns since the run started (time.Since(Sim.wall0)) at the step's entry
	virt int64 // sim.now virtual ns at the step's entry
	node *node // the node whose guest goroutine the step resumed; never nil
}

// spinWin is the ring of a stoppable run's last spinWinSteps steps, from
// which Sim.result reads the stopped run's spin report (report). The
// scheduler goroutine alone writes it (record) and reads it (report), so
// there is no locking; time and virtual readings are taken at the step's
// entry, in step order.
type spinWin struct {
	samp [spinWinSteps]stepSample // the last steps, in slot order; the oldest sits at i once n == spinWinSteps
	n    int                      // steps recorded so far (capped at spinWinSteps)
	i    int                      // slot of the next step (the ring's oldest entry once full)
	on   bool                     // the run can be stopped (a Ctx or a WallLimit): record
}

// record is called at every scheduler step's entry of a recording run (Sim.step):
// the step's number, the virtual clock and the node it resumes, and the wall
// reading for the report. Nothing here draws or traces (H1).
func (w *spinWin) record(steps, now int64, n *node, wall int64) {
	s := &w.samp[w.i]
	s.wall, s.virt, s.node = wall, now, n
	w.i++
	if w.i == spinWinSteps {
		w.i = 0
	}
	if w.n < spinWinSteps {
		w.n++
	}
}

// report reads the ring at a stop. steps is the number of steps in the
// window (0 when the run recorded fewer than two), wall its wall span
// (oldest recorded entry to newest), virt the window's virtual advance, most
// the trace name of the node whose guest goroutine ran the most steps of the
// window (the oldest entry's node on a tie, "" when no window measured), and
// virtFlat the window's measured shape: full (spinWinSteps steps), a wall
// span measured, and at most spinMaxVirtPerStep of virtual advance a step -
// the shape of a spin-wait that yields, and equally of work that never waits
// on a timer, which the host cannot tell apart, so the field claims the
// measurement and never a verdict. A window that is not full, a zero wall
// span, or a window whose steps advanced the clock more than the bound
// leaves virtFlat false with the window's own measurements still reported:
// fail closed, no flat window was measured.
func (w *spinWin) report() (virtFlat bool, steps int, wall, virt time.Duration, most string) {
	if w.n < 2 {
		return
	}
	first := w.samp[w.i] // the oldest entry (i is the next slot)
	last := w.samp[(w.i+spinWinSteps-1)%spinWinSteps]
	steps = w.n
	wall, virt = time.Duration(last.wall-first.wall), time.Duration(last.virt-first.virt)
	if w.n < spinWinSteps || wall <= 0 || virt > spinMaxVirtPerStep*time.Duration(steps) {
		return
	}
	var (
		nodes  []*node // the window's nodes, in oldest-first ring order
		counts []int   // each node's step count, same order
	)
	for k := 0; k < spinWinSteps; k++ {
		nd := w.samp[(w.i+k)%spinWinSteps].node
		j := 0
		for j < len(nodes) && nodes[j] != nd {
			j++
		}
		if j == len(nodes) {
			nodes, counts = append(nodes, nd), append(counts, 1)
			continue
		}
		counts[j]++
	}
	best := 0
	for j := 1; j < len(counts); j++ {
		if counts[j] > counts[best] {
			best = j
		}
	}
	return true, steps, wall, virt, nodes[best].name
}
