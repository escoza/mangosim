package host

// A sampling profiler for guest (wasm) code, using wazero's experimental
// function listeners. A ticker sets a flag every Period of guest CPU time;
// the next guest function event takes one sample.
//
// Guest CPU time, not wall time. A wall-clock ticker charges time spent
// outside guest code to whatever guest code runs next, which is the code
// after poll_oneoff returns: on a loaded box (8 spinners on the benchmark
// cores) the old profiler put 22-30% of all samples on runtime.poll_oneoff
// (PERF.md, S2 investigation). So:
//   - The host brackets guest execution (guestIn/guestOut: around every
//     wrapped host import, at node start and when a node yields). Time
//     with no guest in guest code (imports, a blocked poll_oneoff, the host
//     scheduler) earns no ticks.
//   - In-guest wall time is integrated exactly at guestIn/guestOut, not
//     sampled at the ticker's polls, so ticks fire at uniformly spread
//     instants of guest execution.
//   - Time a guest is descheduled earns less: each poll credits the
//     in-guest wall elapsed times r = min(1, process CPU / in-guest wall)
//     over a decaying window of about 50 ms. A per-poll cap (P8 found)
//     does not work: getrusage sees another thread's CPU only at the
//     kernel's scheduler tick (4 ms at HZ=250) or at a context switch, so
//     a 250 us poll saw 0 or a lump, the cap threw most guest time away
//     (47% credited on quiet dell) and ticks clustered after context
//     switches, i.e. after poll_oneoff returns: netpoll and findRunnable
//     were over-charged (PERF.md, P8).
//   - A tick that fires inside a host import is dropped when it returns
//     (hostEnter/hostExit).
// Report warns when the load average at start exceeds the online CPUs.
//
// Attribution. A call-free loop (sha256.block, memclr, scanobject's inner
// loop) has no event of its own, so the sample lands on the next event after
// the tick. If that event is the loop's own return (After), the sample is
// charged to the function that was running ("flat"). If it is a call into
// another function (Before), the caller on top of the wasm stack is charged.
// Either way the sample goes to the function that was executing when the tick
// fired, not to the next callee, apart from the tick-to-event delay.
//
// Bias. The listener adds a fixed cost to every guest call (about 150 ns), so
// raw samples over-weight short, frequently called functions. Every listener
// counts its calls; Report can subtract calls*cost when it is given the guest
// CPU time of the same runs with and without the profiler.
//
// Cumulative numbers come from Before samples only. The Go wasm backend
// unwinds the wasm stack on every goroutine switch and rebuilds it one frame
// at a time, so the wasm stack is often shallow and cumulative numbers
// under-count callers; flat and category shares are the ones to trust.

import (
	"context"
	"fmt"
	"io"
	"os"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/experimental"
)

// profIDs assigns every GuestProf its id: the identity of a profiler in
// Compiler pool keys (poolKey) and per-profiler caches (Compiler.profCacheFor),
// never behaviour. Process-global mutable state behind NewGuestProf (R6
// exemption): an atomic identity counter, like a logger's sequence — its only
// move is Add in NewGuestProf, and the return value is the id the rest reads.
var profIDs atomic.Int64

type GuestProf struct {
	Period time.Duration // guest CPU time credited per tick (a wall duration; set by NewGuestProf)
	// id is this profiler's identity, from profIDs in NewGuestProf: the key
	// of its pool entries and its compilation cache on a Compiler.
	// NewGuestProf is the only constructor and its ids start at 1, so 0 means
	// a literal &GuestProf{} — not a profiler (no poller): poolKey still
	// tells it from a non-profiled run (-1), and two literals sharing one
	// cache is one more way of misusing the same non-profiler.
	id     int64
	tick   atomic.Bool  // a tick is pending: one period of guest CPU elapsed (the poller); the next listener event takes it, one inside a host import is dropped (hostExit)
	ticks  atomic.Int64 // ticks fired (guest CPU periods elapsed)
	active atomic.Int32 // guests currently executing guest code
	// actMu guards the exact integral of active over wall time.
	actMu   sync.Mutex
	actNs   int64        // integral of active x wall time up to actLast
	actLast time.Time    // last change of active
	dropped atomic.Int64 // ticks dropped because they fired inside a host import
	polls   atomic.Int64 // polls that saw guest wall time (at most one tick each)
	// inWall sums wall time x guests in guest code; inCPU sums what was
	// credited (capped by process CPU). inCPU well below inWall means the
	// guests were descheduled: Report warns.
	inWall, inCPU atomic.Int64
	load          float64        // 1-minute load average at start (-1 unknown)
	cpus          int            // online CPUs at start (onlineCPUs); Report warns when the load average exceeds it
	mu            sync.Mutex     // guards samples, cumN, cum, flat, fns
	samples       int            // samples taken so far (Samples)
	cumN          int            // samples that carried a stack (Before events)
	cum           map[string]int // per function: stack-carrying samples naming it, unique names of one stack
	flat          map[string]int // per function: flat samples, the one executing when the tick fired
	fns           []*fnProf      // one listener per guest function (NewFunctionListener); Calls sums their calls
	stop          chan struct{}  // closed by Stop to end the poller goroutine
	// pm guards stopped and comps: the Compilers this profiler holds state on
	// (its compilation cache, pooled runtimes), released by Stop (dropProf).
	pm sync.Mutex
	// stopped: Stop has begun — no new state is taken on a Compiler, and put
	// closes a pooled runtime of this profiler instead of pooling it.
	stopped bool
	// comps: every Compiler this profiler is registered on (register).
	// nil is a working value meaning none — a zero GuestProf, or a
	// NewGuestProf before its first profiled compile — and register builds
	// the map lazily; Stop reads it as no Compiler to release.
	comps map[*Compiler]bool
}

// fnProf is the listener of one wasm function; it counts its calls.
type fnProf struct {
	g     *GuestProf   // the profiler this listener counts into
	name  string       // the function's name from the wasm name section (fnName)
	calls atomic.Int64 // calls of the function so far; Report subtracts calls*listener cost
}

// tickCredit is the poller's arithmetic: guest wall time per poll (dw, ns) is
// credited at the ratio of process CPU to guest wall time over a window of
// recent polls, not capped by that poll's own CPU: getrusage sees a burning
// thread's CPU only in lumps (PERF.md, P8).
type tickCredit struct {
	credit float64 // guest CPU credited toward the next tick, ns (at most one period)
	winW   float64 // decayed window of guest wall time, ns
	winC   float64 // decayed window of process CPU time, ns
}

// poll takes the guest wall time dw and process CPU dc (ns) since the last
// poll. It returns the guest CPU credited and whether a tick fires.
func (t *tickCredit) poll(dw, dc float64, period time.Duration) (c float64, tick bool) {
	const keep = 0.995 // per poll: a window of ~200 polls (50 ms at 1 ms)
	t.winW, t.winC = t.winW*keep+dw, t.winC*keep+dc
	r := 1.0
	if t.winW > 0 {
		r = min(1, t.winC/t.winW)
	}
	c = max(0, dw*r)
	t.credit += c
	if t.credit >= float64(period) {
		t.credit = min(t.credit-float64(period), float64(period))
		tick = true
	}
	return c, tick
}

func NewGuestProf(period time.Duration) *GuestProf {
	g := &GuestProf{Period: period, id: profIDs.Add(1), cum: map[string]int{}, flat: map[string]int{}, stop: make(chan struct{}),
		load: loadAvg1(), cpus: onlineCPUs()}
	go func() {
		// Poll a few times per period; credit guest CPU time (see above).
		t := time.NewTicker(max(period/4, 50*time.Microsecond))
		defer t.Stop()
		lastCPU, lastIn := processCPU(), g.inGuestNs(time.Now())
		var cr tickCredit
		for {
			select {
			case now := <-t.C:
				cpu, in := processCPU(), g.inGuestNs(now)
				dw, dc := float64(in-lastIn), float64(cpu-lastCPU)
				lastCPU, lastIn = cpu, in
				c, tick := cr.poll(dw, dc, period)
				if dw > 0 {
					g.polls.Add(1)
				}
				g.inWall.Add(int64(max(0, dw)))
				g.inCPU.Add(int64(c))
				if tick {
					g.ticks.Add(1)
					g.tick.Store(true)
				}
			case <-g.stop:
				return
			}
		}
	}()
	return g
}

// guestIn and guestOut mark a node entering and leaving guest code; the
// node's flag keeps them balanced (guestOut of a node not in guest code is
// a no-op).
func (s *Sim) guestIn(n *node) {
	if g := s.cfg.GuestProf; g != nil && n != nil && !n.inGuest {
		n.inGuest = true
		g.setActive(1)
	}
}

func (s *Sim) guestOut(n *node) {
	if g := s.cfg.GuestProf; g != nil && n != nil && n.inGuest {
		n.inGuest = false
		g.setActive(-1)
	}
}

// setActive changes the count of guests in guest code by d, integrating the
// old count over the wall time since the last change.
func (g *GuestProf) setActive(d int32) {
	now := time.Now()
	g.actMu.Lock()
	if !g.actLast.IsZero() {
		g.actNs += int64(now.Sub(g.actLast)) * int64(g.active.Load())
	}
	g.actLast = now
	g.active.Add(d)
	g.actMu.Unlock()
}

// inGuestNs is the integral of active over wall time up to now.
func (g *GuestProf) inGuestNs(now time.Time) int64 {
	g.actMu.Lock()
	defer g.actMu.Unlock()
	n := g.actNs
	if !g.actLast.IsZero() {
		n += max(0, int64(now.Sub(g.actLast))) * int64(g.active.Load())
	}
	return n
}

// hostEnter and hostExit bracket a host import called by the guest. A tick
// that fires in between is dropped: it measured host time (or, for a
// blocking poll_oneoff, other nodes and the scheduler), not guest code. A
// tick already pending at entry fired in guest code and is kept.
func (g *GuestProf) hostEnter() bool { return g.tick.Load() }

func (g *GuestProf) hostExit(pending bool) {
	if !pending && g.tick.CompareAndSwap(true, false) {
		g.dropped.Add(1)
	}
}

// onlineCPUs counts the cpuN lines of /proc/stat (all online CPUs, whatever
// this process's affinity), falling back to runtime.NumCPU.
func onlineCPUs() int {
	b, err := os.ReadFile("/proc/stat")
	if err != nil {
		return runtime.NumCPU()
	}
	n := 0
	for _, l := range strings.Split(string(b), "\n") {
		if len(l) > 3 && strings.HasPrefix(l, "cpu") && l[3] >= '0' && l[3] <= '9' {
			n++
		}
	}
	if n == 0 {
		return runtime.NumCPU()
	}
	return n
}

// loadAvg1 is the 1-minute load average, or -1 where /proc/loadavg is missing.
func loadAvg1() float64 {
	b, err := os.ReadFile("/proc/loadavg")
	if err != nil {
		return -1
	}
	var l float64
	if _, err := fmt.Sscanf(string(b), "%f", &l); err != nil {
		return -1
	}
	return l
}

// register records c as holding this profiler's state — its compilation
// cache, pooled runtimes — for Stop to release it (Compiler.dropProf), and
// reports whether that is still wanted: false once Stop has begun, in which
// case the caller (Compiler.profCacheFor) keeps to a throwaway cache that
// nothing ever has to release.
func (g *GuestProf) register(c *Compiler) bool {
	g.pm.Lock()
	defer g.pm.Unlock()
	if g.stopped {
		return false
	}
	if g.comps == nil {
		g.comps = map[*Compiler]bool{}
	}
	g.comps[c] = true
	return true
}

// isStopped reports whether Stop has begun (register refuses from then on,
// and a pooled runtime of this profiler is closed instead of pooled).
func (g *GuestProf) isStopped() bool {
	g.pm.Lock()
	defer g.pm.Unlock()
	return g.stopped
}

// Stop stops the poller and releases this profiler's state on every Compiler
// it ran on: its pooled runtimes are closed and its compilation cache entry
// dropped (Compiler.dropProf), so a process that creates and stops profilers
// in a row does not keep their engines alive (TestGuestProfBounded). A run
// still in flight finishes — its samples are already counted — and its
// runtime is closed when the run returns it (put). The cache itself is never
// closed (SPEC-compile.md, Non-goals).
func (g *GuestProf) Stop() {
	g.pm.Lock()
	g.stopped = true
	comps := make([]*Compiler, 0, len(g.comps))
	for c := range g.comps {
		comps = append(comps, c)
	}
	g.comps = nil
	g.pm.Unlock()
	close(g.stop)
	// Outside pm: dropProf takes c.mu, which a compile can hold for seconds —
	// and the lock order is c.mu before pm (profCacheHeld, under c.mu, calls
	// register, which takes pm), so calling dropProf while still holding pm
	// would deadlock against exactly that.
	for _, c := range comps {
		c.dropProf(g)
	}
}

// Samples is the number of samples taken so far.
func (g *GuestProf) Samples() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.samples
}

// Calls is the number of guest function calls seen so far.
func (g *GuestProf) Calls() int64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	var n int64
	for _, f := range g.fns {
		n += f.calls.Load()
	}
	return n
}

func (g *GuestProf) NewFunctionListener(def api.FunctionDefinition) experimental.FunctionListener {
	if def.GoFunction() != nil {
		return nil // host functions
	}
	f := &fnProf{g: g, name: fnName(def)}
	g.mu.Lock()
	g.fns = append(g.fns, f)
	g.mu.Unlock()
	return f
}

func (f *fnProf) Before(ctx context.Context, mod api.Module, def api.FunctionDefinition, params []uint64, si experimental.StackIterator) {
	f.calls.Add(1)
	g := f.g
	if !g.tick.Load() || !g.tick.CompareAndSwap(true, false) {
		return
	}
	seen := map[string]bool{}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.samples++
	g.cumN++
	first, i := true, 0
	for si.Next() {
		i++
		if i == 1 {
			continue // the function being entered has not run yet
		}
		name := fnName(si.Function().Definition())
		if first {
			g.flat[name]++
			first = false
		}
		if !seen[name] {
			seen[name] = true
			g.cum[name]++
		}
	}
	if first { // entered straight from the host: charge the callee
		g.flat[f.name]++
	}
}

func (f *fnProf) After(ctx context.Context, mod api.Module, def api.FunctionDefinition, results []uint64) {
	g := f.g
	if !g.tick.Load() || !g.tick.CompareAndSwap(true, false) {
		return
	}
	g.mu.Lock()
	g.samples++
	g.flat[f.name]++
	g.mu.Unlock()
}

func (f *fnProf) Abort(context.Context, api.Module, api.FunctionDefinition, error) {}

// fnName is the function's name from the wasm name section (DebugName would
// prefix the module name, which is empty here).
func fnName(def api.FunctionDefinition) string {
	if n := def.Name(); n != "" {
		return n
	}
	return def.DebugName()
}

var methodRe = regexp.MustCompile(`__([A-Za-z0-9]+)_\.`)

var categoryRules = []struct {
	cat  string   // category name returned on the first matching sub
	subs []string // substrings of the function name; also matched with "/" replaced by "_"
}{
	{"hash/crypto", []string{"sha256", "sha512", "sha1.", "crc32", "crc64", "md5.", "fnv.", "aes.", "gcm.", "chacha", "maphash", "blake"}},
	{"encoding", []string{"encoding/json", "json.", "msgpack", "codec.", "encoding/gob", "protobuf", "base64", "hex."}},
	{"GC", []string{"runtime.gc", "runtime.scan", "runtime.greyobject", "runtime.markroot", "runtime.sweep", "runtime.bgsweep", "runtime.bgscavenge",
		"runtime.(*gcWork)", "runtime.(*gcControllerState)", "runtime.(*sweepLocked)", "runtime.(*mspan)", "runtime.(*mheap)", "runtime.(*mcentral)",
		"runtime.(*mcache)", "runtime.findObject", "runtime.markBits", "runtime.heapBits", "runtime.(*pageAlloc)", "runtime.(*pallocData)", "runtime.shade",
		"runtime.wbBuf", "runtime.wbMove", "runtime.spanOf", "runtime.(*scavenger)", "runtime.stopTheWorld", "runtime.startTheWorld",
		"runtime.(*activeSweep)", "runtime.(*gcBits)", "runtime.finishsweep", "runtime.(*fixalloc)", "runtime.(*gcBitsArena)", "runtime.(*mheap"}},
	{"alloc", []string{"runtime.mallocgc", "runtime.newobject", "runtime.makeslice", "runtime.growslice", "runtime.memclr", "runtime.rawstring", "runtime.rawbyteslice",
		"runtime.makemap", "runtime.newarray", "runtime.concatstring", "runtime.slicebytetostring", "runtime.stringtoslicebyte"}},
	{"map/hash", []string{"runtime.mapaccess", "runtime.mapassign", "runtime.mapdelete", "runtime.mapiter", "internal/runtime/maps", "runtime.memhash", "runtime.strhash",
		"runtime.aeshash", "runtime.memequal", "runtime.typehash"}},
	{"runtime misc", []string{"runtime.memmove", "runtime.wasm_", "wasm_pc_f_loop", "runtime.wasmExit"}},
	{"scheduler/timers/sync", []string{"runtime.schedule", "runtime.findRunnable", "runtime.gopark", "runtime.goready", "runtime.runq", "runtime.netpoll", "runtime.checkTimers",
		"runtime.park_m", "runtime.mcall", "runtime.gosched", "runtime.execute", "runtime.pollWork", "runtime.resetForSleep", "runtime.ready", "runtime.(*timers)",
		"runtime.(*timer)", "runtime.timer", "runtime.poll_oneoff", "runtime.lock", "runtime.unlock", "runtime.casgstatus", "runtime.globrunqget", "runtime.injectglist",
		"runtime.wakep", "runtime.acquirem", "runtime.releasem", "runtime.acquirep", "runtime.wirep", "runtime.releasep", "runtime.pidleget", "runtime.pidleput",
		"runtime.(*limiterEvent)", "runtime.nanotime", "runtime.walltime", "runtime.sema", "runtime.notesleep", "runtime.chansend", "runtime.chanrecv",
		"runtime.selectgo", "runtime.closechan", "runtime.send", "runtime.recv", "sync.", "internal/sync", "internal/runtime/atomic"}},
	{"net/io", []string{"net/http", "net.", "bufio", "internal/poll", "syscall", "os.", "io.", "simnet", "mime", "textproto"}},
	{"reflect", []string{"reflect."}},
	{"app (raft/kv)", []string{"hashicorp", "raft", "go.escoza.com/mangosim/", "main."}},
}

// Category classifies a Go-on-wasm function name into the buckets the
// profile-driven decision rules use (master plan section 4): GC, hashing
// (P3 candidates), encoding (P3 candidates), the scheduler, and the rest.
func Category(fn string) string {
	// The name section mangles Go names: "(*T).m" is "__T_.m" and "/" in
	// import paths is "_".
	fn = methodRe.ReplaceAllString(fn, "(*$1).")
	for _, r := range categoryRules {
		for _, s := range r.subs {
			if strings.Contains(fn, s) || strings.Contains(fn, strings.ReplaceAll(s, "/", "_")) {
				return r.cat
			}
		}
	}
	if strings.HasPrefix(fn, "runtime.") {
		return "runtime other"
	}
	return "other"
}

// familyRules split the scheduler/timers/sync category (and the goroutine
// switch trampoline, which Category files under "runtime misc") into the
// function families P8 attributes (master plan 2.1, P8 phase A). Order
// matters: the first match wins. Functions in no family return "".
var familyRules = []struct {
	fam  string   // family name returned on the first matching sub
	subs []string // substrings of the function name; also matched with "/" replaced by "_"
}{
	{"timers", []string{"runtime.(*timers)", "runtime.(*timer)", "runtime.timer", "runtime.checkTimers", "runtime.resetForSleep", "runtime.newTimer",
		"runtime.stopTimer", "runtime.resetTimer", "runtime.blockTimerChan", "runtime.unblockTimerChan", "runtime.timeSleep", "runtime.(*timeTimer)",
		"runtime.badTimer", "runtime.goroutineReady", "time.NewTimer", "time.After", "time.(*Timer)", "time.Sleep", "time.newTimer", "time.stopTimer",
		"time.resetTimer", "time.sendTime", "time.syncTimer", "time.when", "time.NewTicker", "time.(*Ticker)", "time.Tick"}},
	{"clock (nanotime/walltime/time.Now)", []string{"runtime.nanotime", "runtime.walltime", "time.Now", "time.now", "time.Since", "time.runtimeNano", "time.Until"}},
	{"netpoll + poll_oneoff (guest side)", []string{"runtime.netpoll", "runtime.poll_oneoff", "runtime.pollWork", "runtime.beforeIdle", "runtime.handleEvent",
		"runtime.poll_runtime", "runtime.netpollready", "runtime.netpollblock", "runtime.netpollunblock", "runtime.netpollgoready", "runtime.(*pollDesc)"}},
	{"channels + select", []string{"runtime.chansend", "runtime.chanrecv", "runtime.selectgo", "runtime.closechan", "runtime.send", "runtime.recv",
		"runtime.makechan", "runtime.chanlen", "runtime.chancap", "runtime.selectnb", "runtime.(*waitq)", "runtime.full", "runtime.empty",
		"runtime.chanbuf", "runtime.sellock", "runtime.selunlock", "runtime.selparkcommit", "runtime.chanparkcommit", "runtime.block"}},
	{"locks + sync + atomics", []string{"sync.", "internal/sync", "runtime.lock", "runtime.unlock", "runtime.sema", "runtime.notesleep", "runtime.notewakeup",
		"runtime.acquirem", "runtime.releasem", "internal/runtime/atomic", "runtime.(*semaRoot)", "runtime.readyWithTime", "runtime.semacquire", "runtime.semrelease",
		"runtime.(*rwmutex)"}},
	{"park/ready/switch", []string{"runtime.gopark", "runtime.park_m", "runtime.goready", "runtime.ready", "runtime.mcall", "runtime.gogo", "runtime.casgstatus",
		"runtime.gosched", "runtime.goschedImpl", "runtime.Gosched", "runtime.goexit", "runtime.gfget", "runtime.gfput", "runtime.newproc", "runtime.wasm_pc_f_loop",
		"wasm_pc_f_loop", "runtime.gosave", "runtime.systemstack", "runtime.casGToWaiting", "runtime.casGFromPreempted", "runtime.dropg",
		"runtime.goyield", "runtime.preemptPark", "runtime.gopreempt", "runtime.newstack", "runtime.morestack"}},
	{"schedule/findRunnable/P handoff", []string{"runtime.schedule", "runtime.findRunnable", "runtime.execute", "runtime.runq", "runtime.globrunq", "runtime.injectglist",
		"runtime.wakep", "runtime.acquirep", "runtime.wirep", "runtime.releasep", "runtime.pidle", "runtime.(*limiterEvent)", "runtime.stopm", "runtime.startm",
		"runtime.handoffp", "runtime.mPark", "runtime.resetspinning", "runtime.checkIdleGCNoP", "runtime.(*randomEnum)", "runtime.(*randomOrder)",
		"runtime.stealWork", "runtime.(*pMask)", "runtime.(*gQueue)", "runtime.(*gList)", "runtime.mget", "runtime.mput", "runtime.cheaprand"}},
}

// Family returns the P8 scheduler function family of a guest function, or "".
func Family(fn string) string {
	fn = methodRe.ReplaceAllString(fn, "(*$1).")
	for _, r := range familyRules {
		for _, s := range r.subs {
			if strings.Contains(fn, s) || strings.Contains(fn, strings.ReplaceAll(s, "/", "_")) {
				return r.fam
			}
		}
	}
	return ""
}

// Dump writes one tab-separated line per guest function that was called or
// sampled: est share of guest CPU (%), raw share (%), calls, category,
// family, name. profiled and plain are as for Report (est = raw if unknown).
func (g *GuestProf) Dump(w io.Writer, profiled, plain time.Duration) {
	g.mu.Lock()
	defer g.mu.Unlock()
	calls, flat, est, sumS, sumE, _ := g.estimates(profiled, plain)
	fmt.Fprintf(w, "est%%\traw%%\tcalls\tcategory\tfamily\tfunction\n")
	names := map[string]bool{}
	for f := range calls {
		names[f] = true
	}
	for f := range flat {
		names[f] = true
	}
	rows := make([]profRow, 0, len(names))
	for f := range names {
		rows = append(rows, profRow{f, est[f]})
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].n != rows[j].n {
			return rows[i].n > rows[j].n
		}
		if calls[rows[i].name] != calls[rows[j].name] {
			return calls[rows[i].name] > calls[rows[j].name]
		}
		return rows[i].name < rows[j].name
	})
	for _, r := range rows {
		if calls[r.name] == 0 && flat[r.name] == 0 {
			continue
		}
		fmt.Fprintf(w, "%.3f\t%.3f\t%.0f\t%s\t%s\t%s\n", 100*r.n/sumE, 100*flat[r.name]/sumS, calls[r.name], Category(r.name), Family(r.name), r.name)
	}
}

// estimates returns per-function calls, raw samples and est time (see
// Report), with the sums of raw and est. g.mu must be held.
func (g *GuestProf) estimates(profiled, plain time.Duration) (calls, flat, est map[string]float64, sumS, sumE float64, corrected bool) {
	calls = map[string]float64{}
	var totalCalls float64
	for _, f := range g.fns {
		c := float64(f.calls.Load())
		calls[f.name] += c
		totalCalls += c
	}
	flat = map[string]float64{}
	for f, c := range g.flat {
		flat[f] = float64(c)
		sumS += float64(c)
	}
	if sumS == 0 {
		sumS = 1
	}
	est = flat
	corrected = profiled > plain && plain > 0 && totalCalls > 0
	if corrected {
		perCall := float64(profiled-plain) / totalCalls
		scale := float64(profiled) / sumS // ns per sample
		est = map[string]float64{}
		for f, c := range flat {
			est[f] = max(0, c*scale-calls[f]*perCall)
		}
	}
	for _, v := range est {
		sumE += v
	}
	if sumE == 0 {
		sumE = 1
	}
	return
}

type profRow struct {
	name string  // function name
	n    float64 // the value the row sorts by (an est time or a category share)
}

func topN(m map[string]float64, n int) []profRow {
	rows := make([]profRow, 0, len(m))
	for k, v := range m {
		rows = append(rows, profRow{k, v})
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].n != rows[j].n {
			return rows[i].n > rows[j].n
		}
		return rows[i].name < rows[j].name
	})
	if len(rows) > n {
		rows = rows[:n]
	}
	return rows
}

// Report prints category shares and the top n functions by flat samples.
//
// If the caller knows the guest CPU time of the same runs with the profiler
// on (profiled) and off (plain), Report removes the listener's per-call cost:
// it takes (profiled-plain)/calls as the cost per call and subtracts
// calls*cost from every function's time (the "est" columns). Without both
// times only raw numbers are printed.
func (g *GuestProf) Report(w io.Writer, n int, profiled, plain time.Duration) {
	g.mu.Lock()
	defer g.mu.Unlock()
	calls, flat, est, sumS, sumE, corrected := g.estimates(profiled, plain)
	var totalCalls float64
	for _, c := range calls {
		totalCalls += c
	}
	fmt.Fprintf(w, "guest samples: %d (period %v of guest CPU time; %d carried a stack; %d ticks fired inside host imports were dropped); %.1fM guest calls\n", g.samples, g.Period, g.cumN, g.dropped.Load(), totalCalls/1e6)
	if iw := g.inWall.Load(); iw > 0 && float64(g.inCPU.Load()) < 0.9*float64(iw) {
		fmt.Fprintf(w, "WARNING: guests ran on a CPU only %.0f%% of their in-guest wall time (descheduled by other load): the profile is not reliable; use a quiet machine\n", 100*float64(g.inCPU.Load())/float64(iw))
	}
	if g.load > float64(g.cpus) {
		fmt.Fprintf(w, "WARNING: load average %.1f at start exceeds %d online cpus: shares are less reliable (cache and memory contention); prefer a quiet machine\n", g.load, g.cpus)
	}
	if corrected {
		fmt.Fprintf(w, "listener overhead: guest cpu %v profiled vs %v plain => %.0f ns per call, removed in the est columns\n", profiled.Round(time.Millisecond), plain.Round(time.Millisecond), float64(profiled-plain)/totalCalls)
	}
	cats, rawCats := map[string]float64{}, map[string]float64{}
	for f, v := range est {
		cats[Category(f)] += v
	}
	for f, v := range flat {
		rawCats[Category(f)] += v
	}
	which := "est"
	if !corrected {
		which = "raw"
	}
	fmt.Fprintf(w, "share of guest cpu by category (%s; raw samples in brackets):\n", which)
	for _, r := range topN(cats, 20) {
		fmt.Fprintf(w, "  %5.1f%%  [%5.1f%%]  %s\n", 100*r.n/sumE, 100*rawCats[r.name]/sumS, r.name)
	}
	callCats := map[string]float64{}
	for f, c := range calls {
		callCats[Category(f)] += c
	}
	fmt.Fprintf(w, "share of guest function calls by category (exact counts, no sampling):\n")
	for _, r := range topN(callCats, 20) {
		fmt.Fprintf(w, "  %5.1f%%  %s\n", 100*r.n/max(totalCalls, 1), r.name)
	}
	fams, rawFams, callFams := map[string]float64{}, map[string]float64{}, map[string]float64{}
	for f, v := range est {
		if fam := Family(f); fam != "" {
			fams[fam] += v
		}
	}
	for f, v := range flat {
		if fam := Family(f); fam != "" {
			rawFams[fam] += v
		}
	}
	for f, c := range calls {
		if fam := Family(f); fam != "" {
			callFams[fam] += c
		}
	}
	fmt.Fprintf(w, "scheduler families (P8; %s share of guest cpu, raw in brackets, calls):\n", which)
	var famE, famR, famC float64
	for _, r := range familyRules {
		famE, famR, famC = famE+fams[r.fam], famR+rawFams[r.fam], famC+callFams[r.fam]
		fmt.Fprintf(w, "  %5.1f%%  [%5.1f%%]  %8.2fM  %s\n", 100*fams[r.fam]/sumE, 100*rawFams[r.fam]/sumS, callFams[r.fam]/1e6, r.fam)
	}
	fmt.Fprintf(w, "  %5.1f%%  [%5.1f%%]  %8.2fM  all families\n", 100*famE/sumE, 100*famR/sumS, famC/1e6)
	fmt.Fprintf(w, "top %d functions by %s share:\n", n, which)
	fmt.Fprintf(w, "  %6s  %6s  %8s  %-22s %s\n", which, "raw", "calls M", "category", "function")
	for _, r := range topN(est, n) {
		fmt.Fprintf(w, "  %5.1f%%  %5.1f%%  %8.2f  %-22s %s\n", 100*r.n/sumE, 100*flat[r.name]/sumS, calls[r.name]/1e6, Category(r.name), r.name)
	}
	ct := float64(g.cumN)
	if ct == 0 {
		ct = 1
	}
	cum := map[string]float64{}
	for f, c := range g.cum {
		cum[f] = float64(c)
	}
	fmt.Fprintf(w, "top 10 by cumulative (raw share of stack-carrying samples; the wasm stack is shallow after goroutine switches):\n")
	for _, r := range topN(cum, 10) {
		fmt.Fprintf(w, "  %5.1f%%  %-22s %s\n", 100*r.n/ct, Category(r.name), r.name)
	}
}
