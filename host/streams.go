package host

// The random-stream registry (Code of Code R10, A3). Every PCG the host
// builds is rand.NewPCG(key, stream): key is Config.Seed (or the swarm
// seed), stream is one of the values below. Two consumers on one (key,
// stream) pair draw the same numbers, so a collision changes traces
// silently; TestStreamsDisjoint checks the set and TestStreamLiterals
// checks the call sites.
//
// Every const in this file is a fixed stream unless streams_test.go lists it
// in streamParams (the bases, stride, tag and counts of the computed
// ranges, and the layout number); TestStreamsDisjoint checks every fixed
// stream, whatever its name.
// A stream argument at a call site must be a fixed-stream const declared
// here, or a call of nodeStream, diskStream, childStream or crashImageAt (streamFuncs in
// streams_test.go) in which each argument is a parameter or local variable
// of the enclosing func, or a field selector rooted in one (n.id). Anything
// else fails TestStreamLiterals: as the stream, a range parameter, a
// literal, a var, an expression or a helper defined elsewhere; as a
// streamFuncs argument, a literal of any kind, a const, a package-level var
// (or a field of one), a call, a conversion or any other expression; and a
// new func here not in streamFuncs.
//
// New streams append here; never renumber. Each value below is part of the
// trace contract (H1): changing one changes every trace that draws from it.
// 3 is unused.
const (
	schedStream       = 1  // Sim.schedRng: which runnable node runs next
	netStream         = 2  // Sim.netRng: message delays only: TCP and UDP latency jitter and the slow coin
	schedChaosStream  = 4  // Sim.schedChaosRng: mangosim.sched_seed for the stdoverlay sched set (sched.go)
	swarmStream       = 5  // SwarmDraw's main draw (swarm.go); key is the swarm seed
	clockChargeStream = 6  // Sim.clk.clockRng: Config.ClockCharge draws (clockcharge.go); only when ClockCharge > 0
	swarmSchedStream  = 7  // SwarmDraw's sched-knob draw (swarm.go); own stream so the knob moves no other draw
	yieldStream       = 8  // Sim.yieldRng: mangosim.yield_seed for the stdoverlay yield set (yield.go)
	livenessStream    = 9  // drawLivenessCore (liveness.go): the liveness core; only when a phase has no pinned Core
	pctcpStream       = 10 // Sim.netSched.rng (netsched.go): change times, then chain priorities; only when Config.NetSched is set
	clockPhaseStream  = 11 // drawClockPhase (clockphase.go): the realtime phase, drawn once at init; only when Config.ClockPhase is seed
	faultPlanStream   = 12 // Sim.planRng: the timed fault plan (planRandom, GeneratePlan) at t=0 or a branch point; draws only when Config.RandFaults > 0
	legacyPlanStream  = 13 // Sim.legacyPlanRng: the kv harness's random partitions and kills (planFaults) at t=0; draws only when Net.RandPartitions or RandKills > 0
	netDropStream     = 14 // Sim.netDropRng: the TCP drop coin (latencyOp); draws only when Net.DropProb > 0
	netLossStream     = 15 // Sim.netLossRng: the TCP loss coin (sendSeg); draws only when Net.LossProb > 0
	netResetStream    = 16 // Sim.netResetRng: the TCP reset coin (sendSeg); draws only when Net.ResetProb > 0
	udpLossStream     = 17 // Sim.udpLossRng: a datagram's drop and loss coins (udp.go); each draws only when its probability > 0
	udpReorderStream  = 18 // Sim.udpReorderRng: a datagram's reorder coin; draws only when Net.UDPReorderProb > 0
	udpDupStream      = 19 // Sim.udpDupRng: a datagram's dup coin and the dup's latency; draws only when Net.UDPDupProb > 0
	crashPickStream   = 20 // simCrash.pick: the crash scope's reservoir draw, one per candidate under CrashSeeded; only once a guest opens a scope
	crashImageStream  = 21 // reserved, never reused: every crash-scope image's one stream until each image got its own (crashImageAt); the base of crashImageTag
	netProbeStream    = 22 // armState.probeRng: the silent-prober coin (armAccept); draws only when Arm.ProbeProb > 0
	netHalfOpenStream = 23 // armState.halfOpenRng: the half-open connection coin (armHalfOpen); draws only when Arm.HalfOpenProb > 0

	nodeStreamBase   = 1000 // node.rng of node id, incarnation inc: base + id*stride + inc
	nodeStreamStride = 100  // node streams per node id: incarnations 0..99 stay in the node's slot
	diskStreamBase   = 3000 // disk i's rng (disk.FS): base + i

	childStreamTag = 1 << 48 // high bit of every child-process stream (childStream); above all others

	crashImageTag  = crashImageStream << crashImageBits // high bits of every crash-image stream (crashImageAt): [21<<40, 22<<40), below childStreamTag
	crashImageBits = 40                                 // bits of the candidate number in crashImageAt
)

// StreamLayout is the random-stream layout this host draws with: which
// consumer draws from which of the streams above, for the whole table. A
// change that moves a draw from one stream to another bumps it; a new
// consumer that takes a stream of its own moves no other draw and does not.
// Layout 1 is every mangosim 0.1.x release: the fault plan drew from
// netStream together with the message delays. Layout 2 draws the timed fault
// plan from faultPlanStream and the kv harness's random partitions and kills
// from legacyPlanStream, so a run with no plan draw is its layout 1 run byte
// for byte, and the fault count no longer moves a message delay. Layout 3
// draws each per-operation network coin from a stream of its own (TCP drop,
// loss and reset; UDP loss, reorder and dup: netDropStream to udpDupStream),
// so netStream holds the message delays alone: a run with every coin
// probability 0 is its layout 2 run byte for byte, and a coin's probability
// moves no delay and no coin of another stream. DropProb and LossProb both
// drive the UDP loss coin on udpLossStream (a datagram draws the drop coin
// first), so on UDP DropProb also moves the LossProb coin's draws.
// TestStreamLayoutGolden pins trace hashes of each layout
// (testdata/streamlayout/<N>.txt). A trace header records the layout of the
// run that wrote it (Header.Streams), and a rerun refuses a trace of another
// layout (Header.CheckStreams): the same seed gives a different run there.
const StreamLayout = 3

// Supported range of the computed streams: within it they are pairwise
// disjoint and disjoint from the fixed streams (TestStreamsDisjoint).
// Beyond it, node id 20 or incarnation 100 reaches the next slot (3000 is
// disk 0's stream); that is existing behaviour, kept so no trace changes.
const (
	maxStreamNodes = (diskStreamBase - nodeStreamBase) / nodeStreamStride // count; node ids 0..19
	maxStreamIncs  = nodeStreamStride                                     // count; incarnations 0..99 per node
)

// nodeStream is the stream of node id, incarnation inc.
func nodeStream(id, inc int) uint64 {
	return uint64(nodeStreamBase + id*nodeStreamStride + inc)
}

// diskStream is the stream of disk i (node i's disk).
func diskStream(i int) uint64 {
	return uint64(diskStreamBase + i)
}

// childStream is the random stream id of child pid of node id, incarnation
// inc: 1<<48 | id<<32 | inc<<20 | pid, above every other stream id. Distinct
// for pid <= maxPid, id < 1<<16 and inc < 1<<12 (incarnations wrap after
// 4096 restarts of one node).
func childStream(id, inc, pid int) uint64 {
	return childStreamTag | uint64(id&0xffff)<<32 | uint64(inc&0xfff)<<20 | uint64(pid)
}

// crashImageAt is the stream of the crash-scope image taken right after
// candidate k (simCrash, crashCandidate): crashImageTag | k. The image's
// Crash draws from it alone, so no other image's draws move it: a plan run
// that crashes at k draws the seeded run's coins there whatever other
// images either took (the outcome also depends on the disk the image
// holds; host/SPEC.md "Crash scope"). Distinct for k < 1<<crashImageBits;
// higher k wrap. k is the run's candidate count (simCrash.ops, an int), so
// on a 32-bit host it stays below 1<<31 and never wraps.
func crashImageAt(k uint64) uint64 {
	return crashImageTag | k&(1<<crashImageBits-1)
}
