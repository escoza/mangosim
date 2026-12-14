package main

import (
	"fmt"
	"strings"
	"time"

	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/shard"
)

// execHint returns the one-line report hint for recs, or "" when none applies.
// Only non-passing records are inspected, and the missing-exec-set hint takes
// priority over the clock-epoch hint, which takes priority over the spin-stall
// hint, which takes priority over the go-sqlite3 locking hint (sqliteLockHint:
// a record that prints SQLite's disk I/O error, only when sqliteLockless says
// the binary's driver has no file locking), across all tests and seeds of the
// run. Within the spin-stall hint, a fail or timeout record's stall names the
// test that failed the run; an inconclusive record's stall only backs one up
// (MANGOSIM_INCONCLUSIVE_OK may excuse it), so it is used when no failing
// record stalled.
func execHint(imp map[string]bool, sqliteLockless bool, o *execOpts, recs [][]execRecord) string {
	var epoch, spin, spinInc, sqlite string
	checkNoExec := !hasExecSet(imp)
	for _, ts := range recs {
		for _, r := range ts {
			if r.Class == clsPass {
				continue
			}
			if checkNoExec && looksLikeNoExec(r.out) {
				return noExecHint
			}
			if epoch == "" {
				epoch = epochHint(r.out, o)
			}
			if s := spinStallHint(r, o); s != "" {
				if r.Class == clsInconclusive {
					if spinInc == "" {
						spinInc = s
					}
				} else if spin == "" {
					spin = s
				}
			}
			if sqlite == "" && sqliteLockless && hasSQLiteIOError(r.out) {
				sqlite = fmt.Sprintf(sqliteLockHint, r.Test)
			}
		}
	}
	if epoch != "" {
		return epoch
	}
	if spin != "" {
		return spin
	}
	if spinInc != "" {
		return spinInc
	}
	return sqlite
}

// execRealtimeRange returns the run's realtime clock window: from the run's
// start (o.epoch, or host.DefaultEpoch() when unset) through start +
// host.ClockPhaseMax + virtual limit.
func execRealtimeRange(o *execOpts) (start, end time.Time) {
	start = host.DefaultEpoch()
	var vlimit time.Duration
	if o != nil {
		if !o.epoch.IsZero() {
			start = o.epoch.UTC()
		}
		if o.vlimit > 0 {
			vlimit = o.vlimit
		}
	}
	return start, start.Add(host.ClockPhaseMax).Add(vlimit)
}

// nextUTCMidnight returns the UTC midnight strictly after t.
func nextUTCMidnight(t time.Time) time.Time {
	u := t.UTC()
	return time.Date(u.Year(), u.Month(), u.Day()+1, 0, 0, 0, 0, time.UTC)
}

// epochHint returns the MANGOSIM_CLOCK_EPOCH hint when any line of out holds
// "current time <T> is before <NB>" with both times RFC3339, <T> inside the
// run's realtime range and before <NB>, and the suggested next UTC midnight in
// host's accepted epoch window [host.EpochMin, host.EpochMax). Otherwise "".
func epochHint(out []string, o *execOpts) string {
	start, end := execRealtimeRange(o)
	for _, line := range out {
		if nb, ok := parseNotBefore(line, start, end); ok {
			suggest := nextUTCMidnight(nb)
			if suggest.Before(host.EpochMin) || !suggest.Before(host.EpochMax) {
				continue
			}
			return fmt.Sprintf("the simulated clock starts at %s, before this certificate's notBefore %s; set MANGOSIM_CLOCK_EPOCH=%s",
				start.Format(clockEpochForm), nb.UTC().Format(clockEpochForm), suggest.Format(clockEpochForm))
		}
	}
	return ""
}

// nbStop is the set of bytes that ends the <NB> token at the first
// occurrence. No byte may occur inside an RFC3339 timestamp.
const nbStop = " \t\r\n,;\"')]}"

// nbTrim is the set of bytes trimmed from the right of the <NB> token after
// the stop cut. No byte may end an RFC3339 value.
const nbTrim = ".:"

// parseNotBefore scans line for "current time <T> is before <NB>" where both
// timestamps parse as RFC3339, <T> lies in [start, end], and <T> is before
// <NB>. It returns <NB> and true on the first valid match.
func parseNotBefore(line string, start, end time.Time) (time.Time, bool) {
	const prefix = "current time "
	const mid = " is before "
	for s := line; ; {
		i := strings.Index(s, prefix)
		if i < 0 {
			return time.Time{}, false
		}
		after := s[i+len(prefix):]
		sp := strings.IndexByte(after, ' ')
		if sp <= 0 || !strings.HasPrefix(after[sp:], mid) {
			s = after
			continue
		}
		rawT := after[:sp]
		rest := after[sp+len(mid):]
		nbTok := rest
		if k := strings.IndexAny(rest, nbStop); k >= 0 {
			nbTok = rest[:k]
		}
		nbTok = strings.TrimRight(nbTok, nbTrim)
		cur, errT := time.Parse(time.RFC3339, rawT)
		nb, errNB := time.Parse(time.RFC3339, nbTok)
		if errT == nil && errNB == nil && !cur.Before(start) && !cur.After(end) && cur.Before(nb) {
			return nb, true
		}
		s = after
	}
}

// spinStallMax is the position window of the spin-stall hint, and the
// pending-wait floor of its first stall evidence. The hint fires when a run
// ended on a resource bound without a verdict while it carries one of two
// stall evidences — a clock subscription with more than spinStallMax of
// virtual time still left pending at the end (the sleep or timer it waits on
// never fired, because runnable goroutines kept the clock frozen), or a
// streak of spinStallReads monotonic clock reads without one real block (the
// guest's runtime never idled into poll_oneoff, so no subscription is ever
// pending; Go's runtime reads the monotonic clock while tracking scheduling
// latency, on every 8th transition out of _Grunning, so the streak is also a
// long run of goroutine switches with no timer pending) — and the run's own
// virtual position is within spinStallMax of its test's start. Real runs of
// polling-loop stalls
// (such as dgraph-io/badger TestCloseDBWhileReading) ended at 0 ms and 2 ms
// with their 1s sleeps entirely unspent; 10 ms covers the clock a guest
// mixing computing with waiting can accrue near its start, while staying
// well below a test that slept or ran before it spun (TestSpinLate, at 1s).
const spinStallMax = 10 * time.Millisecond

// spinStallReads is the streak of monotonic clock reads without one real
// block that the spin-stall hint takes as stall evidence (host
// Result.MaxMonoReads, or Result.CapMonoReads at a refused memory.grow, less
// the listing run's carried streak, execRecord.listMono). A
// single-goroutine loop of file writes, logging or
// time.Now calls past MANGOSIM_TIMEOUT reads no monotonic clock of its own:
// time.Now's monotonic read is not counted (host node.monoReads). The
// runtime's scheduling-latency tracking reads it on every 8th goroutine
// switch out of _Grunning (gTrackingPeriod), with no timer pending, so a test
// that hands work between goroutines for longer than MANGOSIM_TIMEOUT
// reaches it too (an allocation loop's GC workers can, which is why such a
// loop sometimes gets the text); the streak alone therefore gets the
// conditional hint text (spinStallHint), which also says to raise
// MANGOSIM_TIMEOUT. A loop over time.Since or a deadline reads it directly.
// A real stall passes 1024 within milliseconds of wall time.
const spinStallReads = 1024

// spinCapBound is the bound phrase stallBoundOf returns for a run the guest
// memory cap ended (and that the refusal-time clock-read streak is evidence
// for).
const spinCapBound = "the guest memory cap"

// spinStallHint returns the report hint when a record ended without a verdict
// for the test on a resource bound (wall timeout, guest memory cap, wasm
// trap, or an out-of-memory exit) while it carries a stall evidence (a clock
// subscription stayed pending past spinStallMax, the guest read the monotonic
// clock spinStallReads times without one real block beyond the listing run's
// carried streak, or the guest memory cap ended the run after a fresh
// spinStallReads-read streak while virtual time stayed within spinStallMax of
// the test's start): runnable goroutines stalled the virtual clock, so the
// sleep or timer the test waits on never fired. Otherwise "". The text names
// a pending timer only when a clock subscription was pending; on clock-read
// evidence alone it makes the timer conditional and also says to raise
// MANGOSIM_TIMEOUT, since a test polling the clock (time.Since in a loop) or
// handing work between goroutines reads it with no timer of its own.
func spinStallHint(r execRecord, o *execOpts) string {
	bound := spinStallBound(r)
	if bound == "" {
		return ""
	}
	if !spinStallStalled(r, bound) {
		return "" // no stall evidence: no clock wait pending, no fresh clock-read streak
	}
	if !spinStallNearStart(r, o) {
		return ""
	}
	var clockCharge, spinYield time.Duration
	if o != nil {
		clockCharge = o.clockCharge
		spinYield = o.spinYield
	}
	var knobs string
	switch {
	case clockCharge > 0 && spinYield > 0:
		knobs = "both MANGOSIM_CLOCK_CHARGE and MANGOSIM_SPIN_YIELD were already on"
	case clockCharge > 0:
		knobs = "MANGOSIM_SPIN_YIELD=1ms advances it per 1024 host calls"
	case spinYield > 0:
		knobs = "MANGOSIM_CLOCK_CHARGE=1us advances it per clock read"
	default:
		knobs = "MANGOSIM_CLOCK_CHARGE=1us advances it per clock read, MANGOSIM_SPIN_YIELD=1ms per 1024 host calls"
	}
	// With MANGOSIM_SPIN_YIELD on, virtual time does advance, by the spin
	// waits alone, which did not reach the timer before the bound (H9). The
	// knob is not named: the text offers only knobs not yet set.
	advanced := "virtual time never advanced"
	if spinYield > 0 {
		advanced = "virtual time advanced only by the spin waits"
	}
	if r.pendWait > spinStallMax {
		return fmt.Sprintf("%s stopped on %s with a pending timer the virtual clock never reached: its goroutines stayed runnable, so %s and a time.Sleep or timer it waits on never fired; a loop that polls without blocking stalls the clock (%s)",
			r.Test, bound, advanced, knobs)
	}
	// Only the clock-read streak: a loop that polls the monotonic clock
	// (time.Since, a deadline check) makes it with no timer pending, and so
	// does a long run of goroutine switches, so the text names what was
	// seen, makes the timer conditional and also names MANGOSIM_TIMEOUT
	// (review 4479 item 1, slow handoff).
	return fmt.Sprintf("%s stopped on %s while reading the clock without blocking, so %s; if it waits on a time.Sleep or timer, that never fired: a loop that polls without blocking stalls the clock (%s); if it only runs long, handing work between goroutines, raise MANGOSIM_TIMEOUT",
		r.Test, bound, advanced, knobs)
}

// spinStallStalled reports whether r carries stall evidence for the spin-stall
// hint on bound:
//   - a clock subscription still waiting past spinStallMax at the end
//     (pendWait),
//   - an unbroken streak of spinStallReads monotonic clock reads since the
//     last real block at the end (monoReads), for a bound other than the guest
//     memory cap, or
//   - a fresh unbroken streak of spinStallReads monotonic clock reads at the
//     moment the guest memory cap refused a grow (capMonoReads), while virtual
//     time stayed within spinStallMax of the test's start
//     (spinStallVirtAtStart).
//
// The third branch covers a clock-reading spin whose streak is reset by a
// blocking call after the bound: Go's runtime parks twice for 1ms in
// poll_oneoff after a refused memory.grow before throwing out of memory
// (dgraph-io/badger TestCloseDBWhileReading ends at 2ms with monoReads=6 after
// 517,632 reads), so the end-of-run streak has lost the evidence. Reading the
// streak at the refusal keeps it true: the reads piled up with no real block
// between them, while a test whose sleeps fire between its reads has a small
// streak there however many reads it made in total. The refusal-time streak
// must belong to the stall (host node.capMonoReads: the reads since the last
// successful grow that was not inside a clock-read run), so a finite clock-read loop
// that ended before the allocation work that reached the cap is not evidence
// even when one read during the allocation work follows it (review
// pr77-gemini-r3 claim 1), and only the run-ending incarnation's streak counts
// (claim 3).
//
// Both clock-read branches need a per-test start (virtBase >= 0): a
// whole-binary run (MANGOSIM_WHOLE) has none that would tell TestMain's reads
// from the test's, so they never fire there (when unsure, print no hint), and
// the listing run's carried streak (listMono) is subtracted from both. The
// refusal-time streak is evidence only for a run the cap ended (bound is the
// guest memory cap): a cap refusal some other ending followed (a wall timeout,
// or a child that exited on its own cap) is not the test's stall. For a cap
// ending the refusal-time value alone decides: the end-of-run streak can still
// carry a clock-read loop that ended before the allocation work (the runtime
// need not park after every refusal), and the refusal-time value is the
// precise measurement (review pr77-gemini-r3 claim 1).
func spinStallStalled(r execRecord, bound string) bool {
	if r.pendWait > spinStallMax {
		return true
	}
	if r.virtBase < 0 {
		return false
	}
	if bound != spinCapBound && r.monoReads-r.listMono >= spinStallReads {
		return true
	}
	return bound == spinCapBound && spinStallVirtAtStart(r) && r.capMonoReads-r.listMono >= spinStallReads
}

// spinStallVirtAtStart reports whether r ended within spinStallMax of its
// test's own virtual start (virtBase, or 0 for a whole-binary run where
// virtBase < 0).
func spinStallVirtAtStart(r execRecord) bool {
	base := max(r.virtBase, 0)
	virt := max(r.VirtualNS, r.stopVirt)
	return virt-base <= int64(spinStallMax)
}

// spinStallNearStart reports whether r ended at (or near) its test's own
// virtual start: its clock is within spinStallMax of virtBase, the virtual
// time init and TestMain consumed before any test (so TestMain setup does not
// read as the test's progress). The clock a guest mixing computing with
// waiting carries at a wall-limit stop varies with the host's speed, which is
// why no number it reaches is printed. A run with a remedy knob set is
// exempt: the knob advances the clock itself, so clock past the start is the
// knob's doing, not the test's progress. A whole-binary run has no per-test
// baseline (virtBase < 0): the stall evidence alone decides there.
func spinStallNearStart(r execRecord, o *execOpts) bool {
	if r.virtBase < 0 {
		return true
	}
	if o != nil && (o.clockCharge > 0 || o.spinYield > 0) {
		return true
	}
	return spinStallVirtAtStart(r)
}

// spinStallBound returns the resource bound that ended r without a verdict
// for the test, or "" when r ended any other way. A run that already reached
// a verdict (--- PASS, --- SKIP, --- FAIL) or logged a failure before its end
// (scanVerdict's failedEarly) has its own ending, which no bound rewrites. A
// faulted failing run is decided by its own ending (faultCls, faultReason),
// which attribute overwrote with the faults-off baseline's verdict; a
// fault-fail is not: the faults already name its cause.
func spinStallBound(r execRecord) string {
	if r.verdict != "" || r.failedEarly {
		return ""
	}
	if b := stallBoundOf(r.Class, r.Reason, r.out); b != "" {
		return b
	}
	if r.Class == clsFail && r.faultCls != "" {
		return stallBoundOf(r.faultCls, r.faultReason, r.out)
	}
	return ""
}

// stallBoundOf is the resource bound that ended a run of class class with
// reason reason and output out without a verdict for the test, or "" when it
// ended any other way. Only the host's own bound shapes match: a t.Skip or
// unsupported-call reason that quotes one is not a bound (and a verdict or a
// logged failure is refused by spinStallBound before this runs).
func stallBoundOf(class, reason string, out []string) string {
	switch class {
	case clsTimeout:
		if strings.HasPrefix(reason, "wall timeout") {
			return "wall timeout"
		}
	case clsInconclusive:
		if strings.HasPrefix(reason, shard.MemCapPrefix) {
			return spinCapBound
		}
	case clsFail:
		const faultTrapPrefix = "fault: a fault was injected before the failure; " + trapReason
		if strings.HasPrefix(reason, trapReason) || strings.HasPrefix(reason, faultTrapPrefix) {
			return "a wasm trap"
		}
		if isExitWithoutVerdict(reason) && hasOOMOutput(out) {
			return "out of memory"
		}
	}
	return ""
}

// isExitWithoutVerdict reports whether reason has classify's
// "exit <N> without a verdict for the test" shape (with or without a trailing
// ": <panic>" suffix).
func isExitWithoutVerdict(reason string) bool {
	rest, ok := strings.CutPrefix(reason, "exit ")
	if !ok {
		return false
	}
	code, after, ok := strings.Cut(rest, " ")
	if !ok || code == "" {
		return false
	}
	for i := 0; i < len(code); i++ {
		if code[i] < '0' || code[i] > '9' {
			return false
		}
	}
	return after == "without a verdict for the test" || strings.HasPrefix(after, "without a verdict for the test: ")
}

// hasOOMOutput reports whether any line of out holds Go's out-of-memory fatal
// error as the runtime printed it: at column 0, where the runtime writes its
// own fatal errors. A t.Log or other indented line that merely quotes the
// text ("    x_test.go:1: fixture line: fatal error: out of memory") is not
// one: the run's own ending (its reason) decides, not what it logged.
func hasOOMOutput(out []string) bool {
	for _, line := range out {
		if strings.HasPrefix(line, "runtime: out of memory") || strings.HasPrefix(line, "fatal error: out of memory") {
			return true
		}
	}
	return false
}
