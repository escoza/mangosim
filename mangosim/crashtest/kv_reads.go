package crashtest

import (
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"time"
)

// kvReads is what the workload runs at one Close when CloseDuringReads is
// set: two goroutines that keep calling Get on keys the workload used,
// from just before Close is called until kvReadsPast calls after it
// returned. A read may return any error; with no error it must return what
// the model holds, which bad records, and off says the readers never
// started. Nothing here touches t: the goroutine that closed the store
// absorbs what they found.
type kvReads struct {
	wg    sync.WaitGroup // the two readers; Wait joins them after Close returned
	begun sync.WaitGroup // counts down once each reader's first Get returned; the closer waits for it, so a Close never runs with no read issued
	done  atomic.Bool    // Close returned
	off   bool           // the readers never started: CloseDuringReads unset, or no key used yet
	err   string         // the first read error, for one log line; "" none
	bad   []violation    // the wrong reads, in find order
	mu    sync.Mutex     // guards err and bad, which the readers append under
}

// readers starts the close readers on the store value s, unless the
// workload runs none or no key was used yet. The caller waits for begun
// (waitBegun), closes s, marks closed, and joins the readers with finish.
func (r *kvRun) readers(s KVStore) *kvReads {
	rd := &kvReads{off: !r.c.closeReads}
	if rd.off {
		return rd
	}
	keys := r.m.usedKeys()
	if len(keys) == 0 {
		rd.off = true
		return rd
	}
	rd.begun.Add(2)
	for i := 0; i < 2; i++ {
		rd.wg.Add(1)
		go func(reader int) {
			defer rd.wg.Done()
			r.readLoop(rd, s, keys, reader)
		}(i)
	}
	return rd
}

// waitBegun blocks until both readers' first Get returned (none: at once),
// so the caller's Close never begins with no read issued on the store.
// Under the simulator the wait is a guest clock wait: the readers run their
// first Get while the closer waits. A store whose first Get never returns
// holds the close here, as it would hold any caller of Get.
func (rd *kvReads) waitBegun() {
	if !rd.off {
		rd.begun.Wait()
	}
}

// closed tells the readers Close returned; they keep making kvReadsPast
// calls and then end, also when Close returned an error.
func (rd *kvReads) closed() { rd.done.Store(true) }

// finish waits for the readers.
func (rd *kvReads) finish() { rd.wg.Wait() }

// readLoop is one reader: it calls Get on a key its stream draws, sleeps
// its own seeded slice of virtual time between reads, and keeps making
// calls for kvReadsPast after Close returned. Its first Get is reported to
// begun, so the closer waits for it. A panic in the store is left
// unrecovered, so it crashes the test with its stack.
func (r *kvRun) readLoop(rd *kvReads, s KVStore, keys []*kvKey, reader int) {
	g := rand.New(rand.NewPCG(r.c.seed, kvReadStream+uint64(reader)))
	past := 0     // Get calls since Close returned
	first := true // the first Get is still to be reported to begun
	for i := 0; i < kvReadsMax && past < kvReadsPast; i++ {
		k := keys[g.IntN(len(keys))]
		name := kvKeyName(k.index)
		v, found, err := s.Get(name)
		if first {
			first = false
			rd.begun.Done()
		}
		if err != nil {
			rd.firstErr("a read of " + string(name) + " while Close ran returned " + scrub(err, r.dir))
		} else if bad, ok := r.m.checkOne(cut{note: kvWhileClosing}, k, v, found); !ok {
			rd.firstBad(bad)
		}
		if rd.done.Load() {
			past++
		}
		time.Sleep(time.Duration(g.IntN(kvReadsSleepUs)) * time.Microsecond)
	}
}

// firstErr records the first read error, for one log line.
func (rd *kvReads) firstErr(msg string) {
	rd.mu.Lock()
	defer rd.mu.Unlock()
	if rd.err == "" {
		rd.err = msg
	}
}

// firstBad records the first wrong read.
func (rd *kvReads) firstBad(v violation) {
	rd.mu.Lock()
	defer rd.mu.Unlock()
	rd.bad = append(rd.bad, v)
}
