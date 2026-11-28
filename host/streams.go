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
// ranges); TestStreamsDisjoint checks every fixed stream, whatever its name.
// A stream argument at a call site must be a fixed-stream const declared
// here, or a call of nodeStream, diskStream or childStream (streamFuncs in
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
	netStream         = 2  // Sim.netRng: network delays, drops, legacy fault plan
	schedChaosStream  = 4  // Sim.schedChaosRng: mangosim.sched_seed for the stdoverlay sched set (sched.go)
	swarmStream       = 5  // SwarmDraw's main draw (swarm.go); key is the swarm seed
	clockChargeStream = 6  // Sim.clk.clockRng: Config.ClockCharge draws (clockcharge.go); only when ClockCharge > 0
	swarmSchedStream  = 7  // SwarmDraw's sched-knob draw (swarm.go); own stream so the knob moves no other draw
	yieldStream       = 8  // Sim.yieldRng: mangosim.yield_seed for the stdoverlay yield set (yield.go)
	livenessStream    = 9  // drawLivenessCore (liveness.go): the liveness core; only when a phase has no pinned Core
	pctcpStream       = 10 // Sim.netSched.rng (netsched.go): change times, then chain priorities; only when Config.NetSched is set
	clockPhaseStream  = 11 // drawClockPhase (clockphase.go): the realtime phase, drawn once at init; only when Config.ClockPhase is seed

	nodeStreamBase   = 1000 // node.rng of node id, incarnation inc: base + id*stride + inc
	nodeStreamStride = 100  // node streams per node id: incarnations 0..99 stay in the node's slot
	diskStreamBase   = 3000 // disk i's rng (disk.FS): base + i

	childStreamTag = 1 << 48 // high bit of every child-process stream (childStream); above all others
)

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
