package host

// Wake statistics, enabled by Config.Wakes. They count how often guests call
// poll_oneoff, how many of those calls return at once (a non-blocking netpoll
// or an already-ready fd), what blocking calls asked for (the relative
// timeout of their earliest clock subscription) and what woke them, and how
// much guest work each wake did. Like Prof they only observe: no simulation
// state is read differently or written, so a trace cannot change.

import (
	"fmt"
	"io"
	"sort"
	"sync"
	"time"
)

// Buckets of virtual durations: 0, <1us, <10us, ... <1s, >=1s, none.
var wakeBuckets = []time.Duration{0, time.Microsecond, 10 * time.Microsecond, 100 * time.Microsecond, time.Millisecond, 10 * time.Millisecond, 100 * time.Millisecond, time.Second}

const nWakeBuckets = 10 // len(wakeBuckets)+1 (>=1s) +1 (no clock sub)

func wakeBucket(d int64) int {
	if d <= 0 {
		return 0
	}
	for i := 1; i < len(wakeBuckets); i++ {
		if time.Duration(d) < wakeBuckets[i] {
			return i
		}
	}
	return len(wakeBuckets)
}

var wakeBucketNames = [nWakeBuckets]string{"<=0", "<1us", "<10us", "<100us", "<1ms", "<10ms", "<100ms", "<1s", ">=1s", "no clock"}

// Wall-time buckets for the guest work of one wake.
var segBuckets = []time.Duration{10 * time.Microsecond, 30 * time.Microsecond, 100 * time.Microsecond, 300 * time.Microsecond, time.Millisecond, 3 * time.Millisecond}
var segBucketNames = []string{"<10us", "<30us", "<100us", "<300us", "<1ms", "<3ms", ">=3ms"}

func segBucket(d time.Duration) int {
	for i, b := range segBuckets {
		if d < b {
			return i
		}
	}
	return len(segBuckets)
}

// WakeStats aggregates over many runs (safe for concurrent runs).
type WakeStats struct {
	mu   sync.Mutex    // guards merge and Report
	Runs int           // runs merged in
	Virt time.Duration // summed virtual run length
	Wall time.Duration // summed wall time of the runs (Result.Wall)

	Polls          int64               // poll_oneoff calls
	Immediate      int64               // returned without blocking
	ImmClockOnly   int64               // immediate, and only clock subscriptions were ready (Go's netpoll(0): "nothing")
	ImmZeroTimeout int64               // immediate polls that carried a timeout-0 clock sub
	Blocked        int64               // blocking poll_oneoff calls
	ReqHist        [nWakeBuckets]int64 // blocking polls: earliest clock deadline minus now
	WaitHist       [nWakeBuckets]int64 // blocking polls: virtual time actually slept
	WokeTimer      int64               // only clock (or disk) subs ready at wake
	WokeFD         int64               // only fd subs ready
	WokeBoth       int64               // woke with both clock and fd subs ready
	Early          int64               // woke by fd before the requested timeout
	Late           int64               // slept past the requested deadline (pause, or a clock step)
	Subs           int64               // subscriptions over all polls
	SubsBlocked    int64               // subscriptions over blocking polls

	Segs     int64            // wakes with guest work (resumption until next block or exit)
	SegIdle  int64            // wakes that made no visible host call (only poll/clock/random)
	SegWall  time.Duration    // summed wall time of the wake segments
	SegIdleW time.Duration    // summed wall time of the idle wakes
	SegHist  [7]int64         // wake wall times by segBuckets bucket
	Calls    map[string]int64 // host calls by name
	Steps    int64            // scheduler steps over all merged runs

	Advances int64 // times the scheduler moved virtual time forward
	Empty    int64 // advances after which nothing became runnable and no event fired
}

// per-node bookkeeping
type wakeSeg struct {
	start   time.Time // wall start of the open segment
	visible bool      // a host call happened in the segment; false = idle wake
	open    bool      // true from wakeSegStart to wakeSegEnd
	reqDl   int64     // earliest clock deadline of the blocking poll (-1 none)
	// blockAt is the virtual ns the blocking poll began at.
	blockAt int64
}

// per-run accumulator (merged at the end of a run, so no lock per call)
type wakeRun struct {
	WakeStats
	segs map[*node]*wakeSeg // per-node current segment, keyed by node pointer
}

func newWakeRun() *wakeRun {
	r := &wakeRun{segs: map[*node]*wakeSeg{}}
	r.Calls = map[string]int64{}
	return r
}

func (r *wakeRun) seg(n *node) *wakeSeg {
	g := r.segs[n]
	if g == nil {
		g = &wakeSeg{}
		r.segs[n] = g
	}
	return g
}

var invisibleCalls = map[string]bool{"poll_oneoff": true, "clock_time_get": true, "random_get": true, "sched_yield": true, "clock_res_get": true}

func (s *Sim) wakeCall(n *node, name string) {
	r := s.wk
	r.Calls[name]++
	if n != nil && !invisibleCalls[name] {
		r.seg(n).visible = true
	}
}

// wakePoll is called for every poll_oneoff (before any blocking).
func (s *Sim) wakePoll(n *node, subs []sub, blocks bool) {
	r := s.wk
	r.Polls++
	r.Subs += int64(len(subs))
	dl := int64(-1)
	zero := false
	for _, sb := range subs {
		if sb.timed() {
			if dl < 0 || sb.deadline < dl {
				dl = sb.deadline
			}
			if sb.tag == 0 && sb.deadline <= s.now {
				zero = true
			}
		}
	}
	if !blocks {
		r.Immediate++
		if zero {
			r.ImmZeroTimeout++
		}
		fd := false
		for _, sb := range subs {
			if !sb.timed() && s.subReady(n, sb) {
				fd = true
			}
		}
		if !fd {
			r.ImmClockOnly++
		}
		return
	}
	r.Blocked++
	r.SubsBlocked += int64(len(subs))
	if dl < 0 {
		r.ReqHist[nWakeBuckets-1]++
	} else {
		r.ReqHist[wakeBucket(dl-s.now)]++
	}
	g := s.wk.seg(n)
	g.reqDl, g.blockAt = dl, s.now
	s.wakeSegEnd(n)
}

// wakeSegEnd closes the node's current wake segment (it blocks or exits).
func (s *Sim) wakeSegEnd(n *node) {
	r := s.wk
	g := r.seg(n)
	if !g.open {
		return
	}
	g.open = false
	d := time.Since(g.start)
	r.Segs++
	r.SegWall += d
	r.SegHist[segBucket(d)]++
	if !g.visible {
		r.SegIdle++
		r.SegIdleW += d
	}
}

// wakeResume is called when a blocked node returns from poll_oneoff.
func (s *Sim) wakeResume(n *node, subs []sub) {
	r := s.wk
	g := r.seg(n)
	clk, fd := false, false
	for _, sb := range subs {
		if !s.subReady(n, sb) {
			continue
		}
		if sb.timed() {
			clk = true
		} else {
			fd = true
		}
	}
	switch {
	case clk && fd:
		r.WokeBoth++
	case clk:
		r.WokeTimer++
	case fd:
		r.WokeFD++
	}
	r.WaitHist[wakeBucket(s.now-g.blockAt)]++
	if g.reqDl >= 0 {
		if fd && s.now < g.reqDl {
			r.Early++
		}
		if s.now > g.reqDl {
			r.Late++
		}
	}
	s.wakeSegStart(n)
}

func (s *Sim) wakeSegStart(n *node) {
	g := s.wk.seg(n)
	g.open, g.visible, g.start = true, false, time.Now()
}

func (w *WakeStats) merge(r *wakeRun, res *Result) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.Calls == nil {
		w.Calls = map[string]int64{}
	}
	w.Runs++
	w.Virt += res.VirtEnd
	w.Wall += res.Wall
	w.Steps += int64(res.Steps)
	a := &r.WakeStats
	w.Polls += a.Polls
	w.Immediate += a.Immediate
	w.ImmClockOnly += a.ImmClockOnly
	w.ImmZeroTimeout += a.ImmZeroTimeout
	w.Blocked += a.Blocked
	for i := range w.ReqHist {
		w.ReqHist[i] += a.ReqHist[i]
		w.WaitHist[i] += a.WaitHist[i]
	}
	w.WokeTimer += a.WokeTimer
	w.WokeFD += a.WokeFD
	w.WokeBoth += a.WokeBoth
	w.Early += a.Early
	w.Late += a.Late
	w.Subs += a.Subs
	w.SubsBlocked += a.SubsBlocked
	w.Segs += a.Segs
	w.SegIdle += a.SegIdle
	w.SegWall += a.SegWall
	w.SegIdleW += a.SegIdleW
	for i := range w.SegHist {
		w.SegHist[i] += a.SegHist[i]
	}
	for k, v := range a.Calls {
		w.Calls[k] += v
	}
	w.Advances += a.Advances
	w.Empty += a.Empty
}

// Report prints the aggregate as text tables.
func (w *WakeStats) Report(out io.Writer) {
	w.mu.Lock()
	defer w.mu.Unlock()
	runs := max(w.Runs, 1)
	vs := w.Virt.Seconds()
	if vs == 0 {
		vs = 1
	}
	pr := func(v int64) string { return fmt.Sprintf("%d/run, %.0f/virtual s", v/int64(runs), float64(v)/vs) }
	pct := func(a, b int64) float64 {
		if b == 0 {
			return 0
		}
		return 100 * float64(a) / float64(b)
	}
	fmt.Fprintf(out, "runs=%d virtual=%v/run wall=%v/run scheduler steps=%s\n", w.Runs, (w.Virt / time.Duration(runs)).Round(time.Millisecond), (w.Wall / time.Duration(runs)).Round(time.Millisecond), pr(w.Steps))
	fmt.Fprintf(out, "poll_oneoff: %s; immediate %.1f%% (%s), blocking %.1f%% (%s)\n", pr(w.Polls), pct(w.Immediate, w.Polls), pr(w.Immediate), pct(w.Blocked, w.Polls), pr(w.Blocked))
	fmt.Fprintf(out, "  immediate with no fd event (clock only, Go's netpoll(0) finding nothing): %.1f%% of immediate; with a timeout<=0 clock sub: %.1f%%\n", pct(w.ImmClockOnly, w.Immediate), pct(w.ImmZeroTimeout, w.Immediate))
	fmt.Fprintf(out, "  subscriptions per poll: %.2f (blocking polls: %.2f)\n", float64(w.Subs)/float64(max(w.Polls, 1)), float64(w.SubsBlocked)/float64(max(w.Blocked, 1)))
	fmt.Fprintf(out, "  blocking wakes: by timer %.1f%%, by fd %.1f%%, both %.1f%%; fd before the timeout %.1f%%; past the deadline %.1f%% (%d in %d runs)\n",
		pct(w.WokeTimer, w.Blocked), pct(w.WokeFD, w.Blocked), pct(w.WokeBoth, w.Blocked), pct(w.Early, w.Blocked), pct(w.Late, w.Blocked), w.Late, w.Runs)
	fmt.Fprintf(out, "  | virtual time | requested timeout (blocking) | actually slept |\n  |---|---|---|\n")
	for i := range w.ReqHist {
		fmt.Fprintf(out, "  | %s | %.1f%% | %.1f%% |\n", wakeBucketNames[i], pct(w.ReqHist[i], w.Blocked), pct(w.WaitHist[i], w.Blocked))
	}
	fmt.Fprintf(out, "wakes with guest work: %s; idle (no visible host call) %.1f%% of wakes, %.1f%% of their wall\n", pr(w.Segs), pct(w.SegIdle, w.Segs), pct(int64(w.SegIdleW), int64(w.SegWall)))
	fmt.Fprintf(out, "  wall per wake: mean %v; idle wakes mean %v\n", (w.SegWall / time.Duration(max(w.Segs, 1))).Round(100*time.Nanosecond), (w.SegIdleW / time.Duration(max(w.SegIdle, 1))).Round(100*time.Nanosecond))
	fmt.Fprintf(out, "  ")
	for i, n := range segBucketNames {
		fmt.Fprintf(out, "%s %.1f%%  ", n, pct(w.SegHist[i], w.Segs))
	}
	fmt.Fprintln(out)
	fmt.Fprintf(out, "virtual time advances: %s; advances that woke nobody and fired no event: %d\n", pr(w.Advances), w.Empty)
	type kv struct {
		k string // host call name
		v int64  // call count
	}
	var calls []kv
	var tot int64
	for k, v := range w.Calls {
		calls = append(calls, kv{k, v})
		tot += v
	}
	sort.Slice(calls, func(i, j int) bool {
		return calls[i].v > calls[j].v || calls[i].v == calls[j].v && calls[i].k < calls[j].k
	})
	fmt.Fprintf(out, "host calls: %s:", pr(tot))
	for i, c := range calls {
		if i == 8 {
			break
		}
		fmt.Fprintf(out, " %s %d", c.k, c.v/int64(runs))
	}
	fmt.Fprintln(out)
}

// wakeAdvance is called after the scheduler moved virtual time forward
// (and fired at most one due event).
func (s *Sim) wakeAdvance(fired bool) {
	r := s.wk
	r.Advances++
	if fired {
		return
	}
	for _, n := range s.nodes {
		if n.paused > s.now {
			continue
		}
		if n.state == stStart || (n.state == stBlocked && s.ready(n)) {
			return
		}
	}
	if len(s.procs.procs) > 0 && len(s.procRunnable(nil)) > 0 {
		return
	}
	r.Empty++
}
