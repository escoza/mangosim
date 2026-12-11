package shard

import (
	"bytes"
	"fmt"
	"sort"
	"strings"
	"time"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/trace"
)

// Fault coverage: which kinds of fault a seed really exercised, read off the
// trace. A fault that was planned but changed nothing (a partition that held
// nothing, a kill of a node that was already down) is a no-op as far as a bug
// hunt goes, and so is a fault that fires before the workload starts or after
// it ends. So the kinds are taken from what the host traced when it acted, and
// they count only when they hit inside the workload window: from the first
// line any guest node printed (its output is what the checks read: client
// operations, events) to the last one. The counts are deterministic: the same
// seeds give the same traces.
const (
	// FaultPartition: a partition held or dropped at least one segment in
	// the workload window. A partition that was planned but touched no
	// traffic is not counted.
	FaultPartition = "partition"
	FaultHeld      = "partition-held"    // a segment was held by a partition and delivered after the heal
	FaultDropped   = "partition-dropped" // a segment was dropped by a partition (PartitionDrops)
	FaultMsgLost   = "msg-lost"          // some segment was lost for good (a partition drop whose RTO resend gave up, LossProb, ResetProb)
	FaultKill      = "kill"              // a node was killed
	FaultPowerLoss = "power-loss"        // a node lost power (disk crash)
	FaultDiskErr   = "disk-error"        // EIO, ENOSPC or a lost fsync
	FaultPause     = "pause"             // a node was paused
	FaultClock     = "clock-step"        // a node's clock was stepped
	FaultSlowDisk  = "slow-disk"         // a node's disk was slowed
	FaultDiskFull  = "disk-full"         // a node's disk was full for a window (host FDiskFull)
	FaultBadRange  = "bad-range"         // a byte range of a node's disk served corrupted data (host FBadRange)
	FaultFSRO      = "fs-readonly"       // a node's filesystem was remounted read-only (host FFSReadonly)
	FaultFSShut    = "fs-shutdown"       // a node's filesystem shut down, every op EIO (host FFSShutdown)
	FaultSlowIO    = "slow-io"           // a node's reads, writes and metadata calls were slowed (host FSlowIO)
	FaultCrossFile = "cross-file"        // a node's crash applied a cross-file pick (host FCrossFile)
	// FaultDestructive: msg-lost, kill or power-loss in the window. The
	// workload could lose something in flight or in memory.
	FaultDestructive = "destructive"
	// FaultOutsidePrefix marks a kind that fired only outside the workload
	// window ("outside:kill"); it is listed apart and does not count.
	FaultOutsidePrefix = "outside:"
	// FaultNoWindow: the guest printed nothing, so the window is unknown
	// and every fault counted as if inside it.
	FaultNoWindow = "no-window"
)

// Coverage is what one trace shows.
type Coverage struct {
	Kinds []string // sorted; never nil
	// From and To bound the workload window (first and last guest line);
	// Window is false when the guest printed nothing.
	From, To time.Duration
	Window   bool // true if the workload window is known; false = the guest printed nothing
}

// FaultKinds is Analyze(trace).Kinds.
func FaultKinds(tr []byte) []string { return Analyze(tr).Kinds }

// Analyze reads the fault lines and the workload window off a trace. Only host
// lines count as faults: a guest line ("| text") that happens to say "KILL"
// does not (it only widens the window). Every line goes through trace.Parse,
// the strict reader of the shapes host/sim.go tracef prints, so a line whose
// prefix is malformed counts for neither: an edited trace cannot widen the
// window or claim a fault with a guessed time. The one exception is a child
// process's output line, which Parse refuses by name and Analyze still counts
// for the window (trace.ChildGuestLine).
func Analyze(tr []byte) Coverage {
	type hit struct {
		kind string        // fault kind constant that fired
		at   time.Duration // virtual time of the hit (ns since sim start)
	}
	var hits []hit
	var c Coverage
	for _, l := range bytes.Split(tr, []byte("\n")) {
		ln := trace.Parse(string(l))
		if ln.Kind == trace.Guest {
			// The workload window: from the first line any guest node
			// printed to the last one.
			if !c.Window {
				c.From, c.Window = time.Duration(ln.Pre.T), true
			}
			c.To = time.Duration(ln.Pre.T)
			continue
		}
		if ln.Kind != trace.Host {
			// Untimed or refused: no time, no who, no message — except a
			// child process's output, which Parse refuses by name but the
			// window still counts (trace.ChildGuestLine).
			if at, ok := trace.ChildGuestLine(string(l)); ok {
				if !c.Window {
					c.From, c.Window = time.Duration(at), true
				}
				c.To = time.Duration(at)
			}
			continue
		}
		at := time.Duration(ln.Pre.T)
		who, msg := ln.Pre.Who, ln.Msg
		node := strings.HasPrefix(who, "n") && who != "net"
		add := func(k string) { hits = append(hits, hit{k, at}) }
		switch {
		case who == "net" && strings.HasPrefix(msg, "held ") && strings.Contains(msg, " by partition"):
			add(FaultHeld)
		case who == "net" && strings.HasPrefix(msg, "conn=") && strings.Contains(msg, " DROP ") &&
			(strings.HasSuffix(msg, "(partition)") || strings.HasSuffix(msg, "(partition, in flight)")):
			// host partDrop: the segment is resent after RTO, so it is lost
			// only if that resend gives up (the next case), not here.
			add(FaultDropped)
		case who == "net" && strings.HasPrefix(msg, "conn=") && strings.Contains(msg, " DROP ") &&
			strings.Contains(msg, "(RTO resend across partition: ") && strings.HasSuffix(msg, " gives up)"):
			add(FaultDropped)
			add(FaultMsgLost)
		case who == "net" && strings.HasPrefix(msg, "conn=") && (strings.Contains(msg, " LOST ") || strings.HasSuffix(msg, " RESET fault")):
			add(FaultMsgLost)
		case node && (msg == "KILL" || trace.IsKillDeferred(msg)):
			// A kill that found the process in a disk latency wait is traced
			// deferred at its instant (an fsync's or, with ReadLat/WriteLat/
			// OpLat, another call's; host/sim.go kill) and the death later
			// as its trace.KillAfter line
			// (host/sim.go dieKilled): one kill, counted at the first.
			add(FaultKill)
		case node && (msg == "KILL (power loss)" || msg == "KILL (power loss, process down)"):
			// The dead-process spelling (host/sim.go kill's dead path) also
			// crashes the disk, so it counts like a power loss, as
			// coverage.hostKind already classifies it.
			add(FaultPowerLoss)
		case node && disk.IsFaultTrace(msg): // disk.FaultTraceFormats
			add(FaultDiskErr)
		case node && strings.HasPrefix(msg, "PAUSE until"):
			add(FaultPause)
		case node && strings.HasPrefix(msg, "CLOCK STEP"):
			add(FaultClock)
		case node && strings.HasPrefix(msg, "SLOW DISK"):
			add(FaultSlowDisk)
		case node && strings.HasPrefix(msg, "SLOW IO "):
			// host/faults.go fireSlowIO's window open, counted like SLOW DISK.
			add(FaultSlowIO)
		case node && strings.HasPrefix(msg, "DISK FULL until "):
			// host/faults.go FDiskFull's window open. The window's start is
			// counted, like SLOW DISK; its "DISK FULL cleared" close counts
			// not.
			add(FaultDiskFull)
		case node && strings.HasPrefix(msg, "FS READ-ONLY until "):
			// host/faults.go FFSReadonly's window open; "cleared" counts not.
			add(FaultFSRO)
		case node && strings.HasPrefix(msg, "FS SHUTDOWN until "):
			// host/faults.go FFSShutdown's window open; "cleared" counts not.
			add(FaultFSShut)
		case node && isBadRangeUntil(msg):
			// host/faults.go FBadRange's window open ("BAD RANGE ino=… [path=…]
			// [a,b) until t"). The "cleared" line and the "no such regular file,
			// ignored" refusal carry no " until " after the range and count not.
			add(FaultBadRange)
		case node && strings.HasPrefix(msg, trace.CrossFileWord+" "):
			// host/sim.go traceCrossFile's applied line: the crash forced
			// the outcome. The armed line and every refusal count not.
			if c, ok := trace.ParseCrossFile(msg); ok && c.BData != "" {
				add(FaultCrossFile)
			}
		}
	}
	seen := map[string]bool{}
	for _, h := range hits {
		inside := !c.Window || (h.at >= c.From && h.at <= c.To)
		if !inside {
			seen[FaultOutsidePrefix+h.kind] = true
			continue
		}
		seen[h.kind] = true
	}
	if seen[FaultHeld] || seen[FaultDropped] {
		seen[FaultPartition] = true
	}
	if seen[FaultMsgLost] || seen[FaultKill] || seen[FaultPowerLoss] {
		seen[FaultDestructive] = true
	}
	if !c.Window {
		seen[FaultNoWindow] = true
	}
	c.Kinds = make([]string, 0, len(seen))
	for k := range seen {
		c.Kinds = append(c.Kinds, k)
	}
	sort.Strings(c.Kinds)
	return c
}

// FillFaults sets o's fault fields from Analyze(trace): Faults, WorkFrom,
// WorkTo and HasWork. Every target whose Run builds its own Outcome calls it
// once on the trace (sim's runTarget.Run too), so Meta.FaultSeeds — the shard
// line's kinds= tally — counts every target: a target that skips it prints
// kinds=map[] and a negative sweep result has no positive control.
func FillFaults(o *Outcome, trace []byte) {
	cov := Analyze(trace)
	o.Faults = cov.Kinds
	o.WorkFrom, o.WorkTo, o.HasWork = cov.From, cov.To, cov.Window
}

// WorkWindow summarizes the workload windows of a sweep's seeds.
type WorkWindow struct {
	Seeds    int           `json:"seeds"`        // seeds with a known workload window; 0 = no data
	StartMin time.Duration `json:"start_min_ns"` // earliest workload start over those seeds, virtual ns
	StartMax time.Duration `json:"start_max_ns"` // latest workload start, virtual ns
	EndMin   time.Duration `json:"end_min_ns"`   // earliest workload end, virtual ns
	EndMax   time.Duration `json:"end_max_ns"`   // latest workload end, virtual ns
}

func (w *WorkWindow) add(from, to time.Duration) {
	if w.Seeds == 0 {
		w.StartMin, w.StartMax, w.EndMin, w.EndMax = from, from, to, to
	} else {
		w.StartMin, w.StartMax = min(w.StartMin, from), max(w.StartMax, from)
		w.EndMin, w.EndMax = min(w.EndMin, to), max(w.EndMax, to)
	}
	w.Seeds++
}

// DestructiveMin is the share of seeds that must have lost a message or
// crashed a node inside the workload window for a clean sweep to be called
// meaningful: below it, the summary prints the vacuous-sweep warning.
const DestructiveMin = 0.5

func round(d time.Duration) time.Duration { return d.Round(time.Millisecond) }

// faultKindName pairs a fault kind constant with the display name the
// summary prints for it.
type faultKindName struct {
	k        string // fault kind constant
	name     string // display name in the summary
	inPrefix bool   // the line's fixed prefix already prints this kind's count, so only the outside list names it
}

// faultKindNames is the one table FaultCoverage's two loops range over, in
// print order: the outside list takes every row, the line's ", <name> <n>"
// tail the rows the fixed prefix does not already print. Every kind Analyze
// can count that the prefix does not name must be a row here, or a fault that
// fired is invisible in the summary — the positive control a negative sweep
// result relies on. Pinned row by row by TestFaultCoveragePrintsEveryKindRow.
var faultKindNames = []faultKindName{
	{FaultHeld, "held traffic", true},
	{FaultDropped, "dropped traffic", true},
	{FaultMsgLost, "message lost", true},
	{FaultKill, "kill", true},
	{FaultPowerLoss, "power loss", true},
	{FaultDiskErr, "disk error", true},
	{FaultPause, "pause", false},
	{FaultClock, "clock step", false},
	{FaultSlowDisk, "slow disk", false},
	{FaultDiskFull, "disk full", false},
	{FaultBadRange, "bad range", false},
	{FaultFSRO, "fs read-only", false},
	{FaultFSShut, "fs shutdown", false},
	{FaultSlowIO, "slow io", false},
	{FaultCrossFile, "cross-file pick", false},
}

// FaultCoverage describes what the sweep's seeds exercised: line has the
// per-kind counts (faults that hit during the workload) and, apart, the kinds
// that fired only outside it; warning is non-empty when no violation was found
// but fewer than DestructiveMin of the seeds lost a message or crashed a node
// during the workload, or when the workload window cannot be determined. Both
// are empty when no seed reported fault kinds (FaultRuns 0: a target that
// errored every seed, or the judge-host natsim run, whose tally is the
// driver's own).
func (m *Meta) FaultCoverage() (line, warning string) {
	n := m.FaultRuns
	if n == 0 {
		return "", ""
	}
	c := func(k string) int { return m.FaultSeeds[k] }
	var b strings.Builder
	fmt.Fprintf(&b, "seeds where each fault hit during the workload (of %d): partition %d (held traffic %d, dropped traffic %d), message lost %d, kill %d, power loss %d, disk error %d",
		n, c(FaultPartition), c(FaultHeld), c(FaultDropped), c(FaultMsgLost), c(FaultKill), c(FaultPowerLoss), c(FaultDiskErr))
	for _, e := range faultKindNames {
		if !e.inPrefix && c(e.k) > 0 {
			fmt.Fprintf(&b, ", %s %d", e.name, c(e.k))
		}
	}
	var out []string
	for _, e := range faultKindNames {
		if v := c(FaultOutsidePrefix + e.k); v > 0 {
			out = append(out, fmt.Sprintf("%s %d", e.name, v))
		}
	}
	if len(out) > 0 {
		fmt.Fprintf(&b, "; fired only outside the workload, not counted: %s", strings.Join(out, ", "))
	}
	noWin := c(FaultNoWindow)
	if w := m.Work; w != nil && w.Seeds > 0 {
		fmt.Fprintf(&b, "; workload window (first to last line a guest printed) starts %v..%v, ends %v..%v", round(w.StartMin), round(w.StartMax), round(w.EndMin), round(w.EndMax))
	}
	if noWin > 0 {
		fmt.Fprintf(&b, "; workload window unknown in %d seeds (the guest printed nothing)", noWin)
	}
	line = b.String()
	if len(m.Bad) > 0 || len(m.Inconclusive) > 0 {
		return line, ""
	}
	verdict := "clean"
	if len(m.Errors) > 0 {
		verdict = fmt.Sprintf("no violation among the %d seeds with a verdict (%d errored)", n, len(m.Errors))
	}
	var why []string
	d := c(FaultDestructive)
	if float64(d) < DestructiveMin*float64(n) {
		var hint []string
		if c(FaultDropped) == 0 {
			hint = append(hint, "PartitionDrops (a partition otherwise only holds segments and delivers them after the heal)")
		}
		if c(FaultKill) == 0 {
			hint = append(hint, "Kills")
		}
		if c(FaultOutsidePrefix+FaultKill)+c(FaultOutsidePrefix+FaultMsgLost) > 0 {
			hint = append(hint, "faults placed during the workload (Tune: RandWindow, explicit Kills at times after your first operation)")
		}
		if len(hint) == 0 {
			hint = append(hint, "more Kills or PartitionDrops")
		}
		why = append(why, fmt.Sprintf("only %d/%d seeds lost any message or crashed any node during the workload; the faults were mostly no-ops or fired outside it, so this sweep says little about message loss or crashes. Consider %s, or Faults: true for the default mix", d, n, strings.Join(hint, " and ")))
	}
	if noWin > 0 {
		why = append(why, fmt.Sprintf("the workload window is unknown in %d seeds because the guest printed no line, so faults could not be matched to the workload; print a line when the workload starts and ends", noWin))
	}
	if len(why) == 0 {
		return line, ""
	}
	return line, fmt.Sprintf("WARNING: %s, but %s.", verdict, strings.Join(why, "; and "))
}

// isBadRangeUntil reports whether msg is an FBadRange window-open line
// ("BAD RANGE ino=N [path=<p>] [a,b) until t"), not a "cleared" line or
// refusal, without letting a quoted path containing " until " spoof it.
func isBadRangeUntil(msg string) bool {
	rest, ok := strings.CutPrefix(msg, "BAD RANGE ino=")
	if !ok {
		return false
	}
	i := strings.IndexByte(rest, ' ')
	if i <= 0 {
		return false
	}
	rest = rest[i+1:]
	if p, hasPath := strings.CutPrefix(rest, "path="); hasPath {
		_, after, ok := trace.CutPath(p)
		if !ok || !strings.HasPrefix(after, " ") {
			return false
		}
		rest = after[1:]
	}
	return strings.HasPrefix(rest, "[") && strings.Contains(rest, ") until ")
}
