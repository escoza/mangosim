package crashtest

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// updateQueueGolden is the package's one -update flag (kv_test.go's
// updateKVGolden), which also rewrites testdata/queue-gen1.golden.
var updateQueueGolden = updateKVGolden

// fakeQueueEvent is one disk candidate of fakeQueue: a push or a pop that
// removed the head message.
type fakeQueueEvent struct {
	pop bool   // true: remove the head message; false: append msg to the tail
	msg []byte // push: the message bytes; nil for pop
}

// fakeQueue is a FIFO queue over a fake disk for runQueue's native tests, with
// the crash scope's calls: each push or non-empty pop that reaches the disk is
// one crash candidate, the mark is their count, and a reopen after a crash
// after candidate k replays the first k. Without Sync a call reaches the disk
// in its call; with Sync, at the next Sync. Close puts the buffered events on
// the disk while the store is whole; once a call failed (failed), or with bug
// close-error, it does not. bug plants bugs by name.
type fakeQueue struct {
	after         afterQueue        // the write-after-recovery step's pushes and reopen, kept out of the counts below
	sync          bool              // the store has Sync
	durablePop    bool              // smallQueue sets QueueWorkload.DurablePop from this
	failPopDel    bool              // a failing write-side Pop removes the head message on disk before returning errFake; false: leaves the head intact
	reuseBuf      bool              // Pop copies each returned message into popBuf, aliasing across calls; false: fresh slice per Pop
	popBuf        []byte            // shared buffer returned by Pop when reuseBuf is true; nil when unused
	bug           string            // space-separated planted bugs; "" none
	k             int64             // crash_end's answer: -1 no crash, 0 a plan with no point, >= 1 a crash after candidate k
	failAt        int               // the store call (1-based: Push, Pop, Sync during write) that returns errFake; 0 none
	failed        bool              // a store call returned errFake: the store is broken, so Close puts no buffered event on the disk
	seed          uint64            // the fake seed source's answer; 0: defaultSeed's
	ended         bool              // crash_end was called: the write phase is over, so a later Open is the recovery's
	maintains     int               // Maintain calls made
	firstMaintain bool              // Maintain is set on the first Open only, so a reopen's differs
	live          [][]byte          // the in-memory queue during write
	popped        [][]byte          // the messages write-side pops took, in order
	didPopBug     bool              // a pop bug fired once
	disk          []fakeQueueEvent  // the candidates, in order
	buf           []fakeQueueEvent  // with Sync: events the next Sync puts on the disk
	held          []fakeQueueEvent  // a bug's events, put on the disk at the start of the next call or at Close
	marks         []int64           // with Sync: the candidate count after each Sync that flushed, in order
	pushMarks     []int64           // the candidate count when each Push returned nil
	popMarks      []int64           // the candidate count when each non-empty Pop returned nil
	calls         int               // store calls made during write
	events        []string          // the calls around the gaps' boundaries, in order: maintain, sync, close, open
	pushes        int               // Push calls made during write
	emptyPops     int               // Pop calls during write that saw an empty queue
	reopenPops    int               // Pop calls made after reopen
	opens         []string          // Open's dir, per call
	armed         []string          // crash_arm's dir, per call
	seeds         int               // seed source calls
	trace         []string          // every store call during write, for the determinism test
	ids           []valueID         // the header of every message pushed
	stores        []*fakeQueueStore // every store value Open returned, write's first
}

// fakeQueueStore is one open store value.
type fakeQueueStore struct {
	closed bool     // Close was called
	img    [][]byte // a reopened store's remaining messages; nil on write's side
}

func (f *fakeQueue) has(bug string) bool { return slices.Contains(strings.Fields(f.bug), bug) }

// wantsMaintain reports whether the fake's Open returns a store with
// Maintain: any bug whose name begins with maintain plants one.
func (f *fakeQueue) wantsMaintain() bool {
	return slices.ContainsFunc(strings.Fields(f.bug), func(b string) bool { return strings.HasPrefix(b, "maintain") })
}

// maintainCall is the fake's one maintenance pass. Bug maintain is the
// correct twin (a pass that changes nothing the workload can see);
// maintain-fails ends the workload; maintain-drops-last drops the newest
// message from the queue it serves, so a later pop finds the queue short.
func (f *fakeQueue) maintainCall() error {
	f.maintains++
	f.events = append(f.events, "maintain")
	f.flushHeld()
	switch {
	case f.has("maintain-fails"):
		return errFake
	case f.has("maintain-drops-last") && len(f.live) > 0:
		f.live = f.live[:len(f.live)-1]
	}
	return nil
}

// popBug plants the one pop the workload's live judging exists to catch,
// on the first pop that follows a clean reopen. It returns the pop's
// answer with fired true when it fired, fired false when it did not.
func (f *fakeQueue) popBug() (msg []byte, ok bool, err error, fired bool) {
	if f.didPopBug {
		return nil, false, nil, false
	}
	switch {
	case f.has("empty-early") && len(f.live) > 0:
		f.didPopBug = true
		return nil, false, nil, true // empty while messages are left
	case f.has("pop-old") && len(f.live) > 0 && len(f.popped) > 0:
		f.didPopBug = true
		return f.popBytes(f.popped[0]), true, nil, true // message 1 again, nothing removed
	case f.has("pop-late") && len(f.live) > 1:
		f.didPopBug = true
		m := f.live[1]      // message took+2
		f.live = f.live[2:] // message took+1 is silently gone with it
		return f.popBytes(m), true, nil, true
	case f.has("pop-foreign") && len(f.live) > 0:
		f.didPopBug = true
		f.live = f.live[1:] // the head is silently gone
		return []byte("bytes no push wrote"), true, nil, true
	}
	return nil, false, nil, false
}

// host is a kitHost over f. native says the run is a plain go test one,
// where no host can inject a fault (crash_faulted answers no); an exec run
// answers yes, so every verdict the tests pinned before the crash_faulted
// import is unchanged.
func (f *fakeQueue) host(native bool) kitHost {
	return kitHost{
		arm:  func(dir string) uint32 { f.armed = append(f.armed, dir); return 0 },
		mark: func() int64 { return int64(len(f.disk)) },
		end: func() int64 {
			f.ended = true // crashRecover calls it once, between write and recover
			return f.k
		},
		faulted: func() bool { return !native },
		seed: func() uint64 {
			f.seeds++
			if f.seed == 0 {
				return defaultSeed()
			}
			return f.seed
		},
	}
}

// flushHeld puts the held events on the disk.
func (f *fakeQueue) flushHeld() {
	f.disk = append(f.disk, f.held...)
	f.held = nil
}

// popBytes returns msg as a fresh slice, or copied into popBuf when reuseBuf
// is true, aliasing across Pop calls.
func (f *fakeQueue) popBytes(msg []byte) []byte {
	if f.reuseBuf {
		f.popBuf = append(f.popBuf[:0], msg...)
		return f.popBuf
	}
	return slices.Clone(msg)
}

// pushCall is Push: late-push holds its disk event past the call.
func (f *fakeQueue) pushCall(msg []byte) error {
	f.calls++
	f.pushes++
	f.trace = append(f.trace, fmt.Sprintf("push %d", len(msg)))
	if id, err := decodeValue(msg); err == nil {
		f.ids = append(f.ids, id)
	}
	f.flushHeld()
	if f.calls == f.failAt {
		f.failed = true
		return errFake
	}
	r := slices.Clone(msg)
	f.live = append(f.live, r)
	ev := fakeQueueEvent{msg: r}
	switch {
	case f.has("late-push"):
		f.held = append(f.held, ev)
	case f.sync:
		f.buf = append(f.buf, ev)
	default:
		f.disk = append(f.disk, ev)
	}
	f.pushMarks = append(f.pushMarks, int64(len(f.disk)))
	return nil
}

// popCall is Pop during write: late-pop holds its disk event past the call;
// with a clean reopen serving the call, a planted pop bug fires once.
func (f *fakeQueue) popCall(wreopen bool) ([]byte, bool, error) {
	f.calls++
	f.trace = append(f.trace, "pop")
	f.flushHeld()
	if f.calls == f.failAt {
		if f.failPopDel && len(f.live) > 0 {
			f.live = f.live[1:]
			f.disk = append(f.disk, fakeQueueEvent{pop: true})
		}
		f.failed = true
		return nil, false, errFake
	}
	if wreopen {
		if msg, ok, err, fired := f.popBug(); fired {
			return msg, ok, err
		}
	}
	if len(f.live) == 0 {
		f.emptyPops++
		return nil, false, nil
	}
	msg := f.live[0]
	f.live = f.live[1:]
	f.popped = append(f.popped, msg)
	ev := fakeQueueEvent{pop: true}
	switch {
	case f.has("late-pop"):
		f.held = append(f.held, ev)
	case f.sync:
		f.buf = append(f.buf, ev)
	default:
		f.disk = append(f.disk, ev)
	}
	f.popMarks = append(f.popMarks, int64(len(f.disk)))
	return f.popBytes(msg), true, nil
}

// syncCall is Sync: the buffered events reach the disk. Bug sync-no-flush
// returns nil while leaving them buffered; bug sync-pop-no-flush flushes
// pushes and drops pops.
func (f *fakeQueue) syncCall() error {
	f.calls++
	f.trace = append(f.trace, "sync")
	f.events = append(f.events, "sync")
	f.flushHeld()
	if f.calls == f.failAt || f.has("sync-fails") {
		f.failed = true
		return errFake
	}
	if f.has("sync-no-flush") {
		return nil
	}
	if f.has("sync-pop-no-flush") {
		for _, ev := range f.buf {
			if !ev.pop {
				f.disk = append(f.disk, ev)
			}
		}
		f.buf = nil
		f.marks = append(f.marks, int64(len(f.disk)))
		return nil
	}
	b := f.buf
	f.buf = nil
	f.disk = append(f.disk, b...)
	f.marks = append(f.marks, int64(len(f.disk)))
	return nil
}

// image is what a reopen finds: the queue built by replaying the first k
// candidates after a crash, with the bug's edit to the message list.
func (f *fakeQueue) image() [][]byte {
	d := f.disk
	if f.k >= 1 && !f.has("ignore-cut") {
		d = d[:min(int(f.k), len(d))]
	}
	var img [][]byte
	for _, ev := range d {
		if ev.pop {
			if len(img) > 0 {
				img = img[1:]
			}
		} else {
			img = append(img, slices.Clone(ev.msg))
		}
	}
	switch {
	case f.has("hole") && len(img) > 1:
		img = append(img[:1], img[2:]...) // drop the second remaining message
	case f.has("dup") && len(img) > 0:
		img = append(img, slices.Clone(img[len(img)-1])) // repeat the last message
	case f.has("lost-all"):
		img = nil // reopen empty after acked pushes
	}
	if f.has("reopen-drops-last") && len(img) > 0 {
		img = img[:len(img)-1] // a reopen that ignores the last whole message
	}
	return img
}

// open is QueueWorkload.Open: the first call is write's, later ones reopen.
func (f *fakeQueue) open(dir string) (QueueStore, error) {
	if s, ok := f.after.reopen(f.ended); ok {
		return s, nil
	}
	f.opens = append(f.opens, dir)
	f.events = append(f.events, "open")
	fs := &fakeQueueStore{}
	reopen := len(f.opens) > 1
	wreopen := reopen && !f.ended // a clean reopen of the write phase, not the recovery's
	if wreopen && f.has("reopen-drops-last") && len(f.live) > 0 {
		// The reopened queue is short of its last message; the recovery
		// image is short of it too (image).
		f.live = f.live[:len(f.live)-1]
	}
	if reopen {
		switch {
		case f.has("open-error"):
			return QueueStore{}, fmt.Errorf("open %s/MANIFEST: corrupt", dir)
		case f.has("open-panic"):
			panic("bad page in " + dir)
		case f.has("open-second-fails") && len(f.opens) == 2:
			return QueueStore{}, fmt.Errorf("open %s/LOCK: busy", dir)
		}
		fs.img = f.image()
	}
	f.stores = append(f.stores, fs)
	s := QueueStore{
		Push: func(msg []byte) error {
			if fs.closed {
				return errors.New("store: closed") // the run went on with a closed store
			}
			return f.pushCall(msg)
		},
		Pop: func() ([]byte, bool, error) {
			switch {
			case fs.closed:
				return nil, false, errors.New("store: closed")
			case f.ended && reopen && f.has("pop-error-reopen"):
				return nil, false, fmt.Errorf("read %s/queue: bad block", dir)
			}
			if !f.ended {
				// The write phase, on the first store value or on the one a
				// clean reopen returned: the queue it serves is f.live.
				return f.popCall(wreopen)
			}
			f.reopenPops++
			if f.has("never-empty") {
				// Stop past len(pushes)+1 so a removed drain bound fails the
				// call-count check immediately instead of hanging the suite.
				if f.reopenPops > f.pushes+10 {
					return nil, false, nil
				}
				if len(fs.img) > 0 {
					return slices.Clone(fs.img[0]), true, nil
				}
				return []byte("stuck"), true, nil
			}
			if len(fs.img) == 0 {
				return nil, false, nil
			}
			msg := fs.img[0]
			fs.img = fs.img[1:]
			return f.popBytes(msg), true, nil
		},
		Close: func() error {
			fs.closed = true
			f.events = append(f.events, "close")
			f.flushHeld()
			if !f.failed && !f.has("close-error") {
				f.disk = append(f.disk, f.buf...)
			}
			f.buf = nil
			if f.has("close-error") || f.has("close-error-reopen") && reopen {
				return errFake
			}
			return nil
		},
	}
	if f.sync {
		s.Sync = f.syncCall
	}
	if f.wantsMaintain() && !(f.firstMaintain && len(f.opens) > 1) {
		s.Maintain = f.maintainCall
	}
	if len(f.opens) > 1 && f.has("reopen-no-pop") {
		// The reopen returns a store whose Pop is nil: a missing required
		// func, which the kit refuses.
		s.Pop = nil
	}
	return f.after.wrap(s, f.ended), nil
}

// smallQueue is the workload the fake tests run.
func smallQueue(f *fakeQueue) QueueWorkload {
	return QueueWorkload{Open: f.open, Ops: 80, MaxValue: 80, DurablePop: f.durablePop}
}

// run runs runQueue(r, w, f.host(native)) on its own goroutine, since r's
// Fatalf ends the goroutine, and returns r.
func (f *fakeQueue) run(t *testing.T, w QueueWorkload, native bool) *recorder {
	t.Helper()
	r := &recorder{dir: t.TempDir()}
	done := make(chan struct{})
	go func() {
		defer close(done)
		runQueue(r, w, f.host(native))
	}()
	<-done
	if len(r.fatal) > 1 {
		t.Fatalf("%d failures, want at most 1: %q", len(r.fatal), r.fatal)
	}
	return r
}

// TestQueueGeneratorGolden: the operation list of the default workload at
// seed 1 (what a native run makes), without and with Sync, is the golden
// file, so a changed draw order or op mix is a visible diff (R28;
// regenerate with -update).
func TestQueueGeneratorGolden(t *testing.T) {
	var b strings.Builder
	for _, c := range []queueConfig{
		{seed: 1, ops: kvDefaultOps, maxValue: kvDefaultMaxValue},
		{seed: 1, ops: kvDefaultOps, maxValue: kvDefaultMaxValue, sync: true},
	} {
		fmt.Fprintf(&b, "# gen=%d seed=%d ops=%d maxvalue=%d sync=%v\n", kvGen, c.seed, c.ops, c.maxValue, c.sync)
		for i, g := range queueGenerate(c) {
			fmt.Fprintf(&b, "%d %s\n", i+1, g)
		}
	}
	file := filepath.Join("testdata", "queue-gen1.golden")
	if *updateQueueGolden {
		if err := os.WriteFile(file, []byte(b.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if got := b.String(); got != string(want) {
		gl, wl := strings.Split(got, "\n"), strings.Split(string(want), "\n")
		for i := range max(len(gl), len(wl)) {
			if i >= len(gl) || i >= len(wl) || gl[i] != wl[i] {
				t.Fatalf("generator differs from %s at line %d:\n got %q\nwant %q\n(go test -run TestQueueGeneratorGolden -update rewrites it)", file, i+1, at(gl, i), at(wl, i))
			}
		}
	}
}

// TestQueueConfigRefused: a nil Open, a negative number and a number above
// its maximum fail with the whole message, and the seed source is not called.
func TestQueueConfigRefused(t *testing.T) {
	type row struct {
		name string
		in   queueInput
		want string
	}
	rows := []row{
		{"nil Open", queueInput{}, "crashtest: QueueWorkload.Open is nil"},
		{"negative Ops", queueInput{open: true, ops: -1}, "crashtest: QueueWorkload Ops -1, MaxValue 0: none may be negative"},
		{"negative MaxValue", queueInput{open: true, maxValue: -1}, "crashtest: QueueWorkload Ops 0, MaxValue -1: none may be negative"},
		{"Ops too large", queueInput{open: true, ops: kvMaxOps + 1}, fmt.Sprintf("crashtest: QueueWorkload.Ops %d is above %d, the most operations", kvMaxOps+1, kvMaxOps)},
		{"MaxValue too large", queueInput{open: true, maxValue: kvMaxValue + 1}, fmt.Sprintf("crashtest: QueueWorkload.MaxValue %d is above %d, the largest record", kvMaxValue+1, kvMaxValue)},
	}
	for _, tt := range rows {
		t.Run(tt.name, func(t *testing.T) {
			calls := 0
			_, err := queueConfigOf(tt.in, func() uint64 { calls++; return 1 })
			if err == nil || err.Error() != tt.want {
				t.Errorf("queueConfigOf said %v, want %q", err, tt.want)
			}
			if calls != 0 {
				t.Errorf("the seed source was called %d times on a refusal, want 0", calls)
			}
		})
	}
}

// TestQueueConfigBounds: the defaults resolve, each maximum is the most the
// generator and the message format hold, the maximum is accepted, and a
// MaxValue below the model's floor is raised to it. Edge rows sit at each
// limit.
func TestQueueConfigBounds(t *testing.T) {
	seed := func() uint64 { return 1 }
	accepted := []struct {
		name     string
		in       queueInput
		ops      int
		maxValue int
	}{
		{"Ops 0", queueInput{open: true}, kvDefaultOps, kvDefaultMaxValue},
		{"Ops 1", queueInput{open: true, ops: 1}, 1, kvDefaultMaxValue},
		{"Ops at the maximum", queueInput{open: true, ops: kvMaxOps}, kvMaxOps, kvDefaultMaxValue},
		{"MaxValue 0", queueInput{open: true}, kvDefaultOps, kvDefaultMaxValue},
		{"MaxValue 1", queueInput{open: true, maxValue: 1}, kvDefaultOps, kvMinValue},
		{"MaxValue one below the floor", queueInput{open: true, maxValue: kvMinValue - 1}, kvDefaultOps, kvMinValue},
		{"MaxValue at the floor", queueInput{open: true, maxValue: kvMinValue}, kvDefaultOps, kvMinValue},
		{"MaxValue at the maximum", queueInput{open: true, maxValue: kvMaxValue}, kvDefaultOps, kvMaxValue},
	}
	for _, tt := range accepted {
		c, err := queueConfigOf(tt.in, seed)
		if err != nil || c.ops != tt.ops || c.maxValue != tt.maxValue || c.seed != 1 {
			t.Errorf("%s: queueConfigOf said %+v, %v; want ops %d, maxValue %d, seed 1", tt.name, c, err, tt.ops, tt.maxValue)
		}
	}
	calls := 0
	counting := func() uint64 { calls++; return 4242 }
	if c, err := queueConfigOf(queueInput{open: true}, counting); err != nil || c.seed != 4242 || calls != 1 {
		t.Errorf("Seed 0: config %+v, %v, %d source calls; want seed 4242 and 1 call", c, err, calls)
	}
	if c, err := queueConfigOf(queueInput{open: true, seed: 5}, counting); err != nil || c.seed != 5 || calls != 1 {
		t.Errorf("Seed 5: config %+v, %v, %d source calls; want seed 5 and no second call", c, err, calls)
	}
}

// TestQueueGenerateNoSyncWithoutSync: a store with no Sync draws no Sync,
// over seeds 1..50; a store with Sync draws at least one over the same
// seeds.
func TestQueueGenerateNoSyncWithoutSync(t *testing.T) {
	for s := uint64(1); s <= 50; s++ {
		for _, g := range queueGenerate(queueConfig{seed: s, ops: kvDefaultOps, maxValue: kvDefaultMaxValue}) {
			if g.kind == opSync {
				t.Fatalf("seed %d without Sync drew a Sync: %v", s, g)
			}
		}
	}
	saw := false
	for s := uint64(1); s <= 50 && !saw; s++ {
		for _, g := range queueGenerate(queueConfig{seed: s, ops: kvDefaultOps, maxValue: kvDefaultMaxValue, sync: true}) {
			if g.kind == opSync {
				saw = true
				break
			}
		}
	}
	if !saw {
		t.Fatal("50 seeds with Sync drew no Sync")
	}
}

// TestRunQueueConfigRefused: a nil Open, a negative number and a number above
// its maximum fail the test before the scope is armed, Open is called or the
// seed is drawn.
func TestRunQueueConfigRefused(t *testing.T) {
	type row struct {
		name string
		w    func(f *fakeQueue) QueueWorkload
		want string
	}
	rows := []row{
		{"nil Open", func(f *fakeQueue) QueueWorkload { return QueueWorkload{} }, "crashtest: QueueWorkload.Open is nil"},
		{"negative Ops", func(f *fakeQueue) QueueWorkload { return QueueWorkload{Open: f.open, Ops: -1} }, "crashtest: QueueWorkload Ops -1, MaxValue 0: none may be negative"},
		{"negative MaxValue", func(f *fakeQueue) QueueWorkload { return QueueWorkload{Open: f.open, MaxValue: -1} }, "crashtest: QueueWorkload Ops 0, MaxValue -1: none may be negative"},
		{"Ops too large", func(f *fakeQueue) QueueWorkload { return QueueWorkload{Open: f.open, Ops: kvMaxOps + 1} }, fmt.Sprintf("crashtest: QueueWorkload.Ops %d is above %d, the most operations", kvMaxOps+1, kvMaxOps)},
		{"MaxValue too large", func(f *fakeQueue) QueueWorkload { return QueueWorkload{Open: f.open, MaxValue: kvMaxValue + 1} }, fmt.Sprintf("crashtest: QueueWorkload.MaxValue %d is above %d, the largest record", kvMaxValue+1, kvMaxValue)},
	}
	for _, tt := range rows {
		t.Run(tt.name, func(t *testing.T) {
			f := &fakeQueue{k: -1}
			r := f.run(t, tt.w(f), true)
			if len(r.fatal) != 1 || r.fatal[0] != tt.want {
				t.Errorf("fatal %q, want %q", r.fatal, tt.want)
			}
			if len(f.armed)+len(f.opens)+f.seeds != 0 {
				t.Errorf("armed %d, opens %d, seeds %d; want nothing done", len(f.armed), len(f.opens), f.seeds)
			}
		})
	}
}

// TestRunQueueNilStoreField: a QueueStore with a nil required field fails the
// test naming the field before any store call; a nil Sync is allowed.
func TestRunQueueNilStoreField(t *testing.T) {
	for _, field := range []string{"Push", "Pop", "Close"} {
		t.Run(field, func(t *testing.T) {
			f := &fakeQueue{k: -1, seed: 1}
			w := smallQueue(f)
			w.Open = func(dir string) (QueueStore, error) {
				s, err := f.open(dir)
				reflect.ValueOf(&s).Elem().FieldByName(field).SetZero()
				return s, err
			}
			r := f.run(t, w, true)
			want := "crashtest: Open returned a QueueStore with no " + field + " (seed=1)"
			if len(r.fatal) != 1 || r.fatal[0] != want {
				t.Fatalf("fatal %q, want %q", r.fatal, want)
			}
			if f.calls != 0 {
				t.Errorf("%d store calls before the refusal", f.calls)
			}
		})
	}
	f := &fakeQueue{k: -1, seed: 1}
	if r := f.run(t, smallQueue(f), true); verdict(r) != "" {
		t.Errorf("no Sync: fatal %q", r.fatal)
	}
	for _, field := range []string{"Push", "Pop", "Close"} {
		t.Run("reopen/"+field, func(t *testing.T) {
			f := &fakeQueue{k: -1, seed: 1}
			w := smallQueue(f)
			w.Open = func(dir string) (QueueStore, error) {
				s, err := f.open(dir)
				if len(f.opens) > 1 {
					reflect.ValueOf(&s).Elem().FieldByName(field).SetZero()
				}
				return s, err
			}
			r := f.run(t, w, true)
			want := "crashtest: the reopen returned a QueueStore with no " + field + " (seed=1)"
			if len(r.fatal) != 1 || r.fatal[0] != want {
				t.Fatalf("fatal %q, want %q", r.fatal, want)
			}
		})
	}
}

// TestRunQueueOpenError: an Open that errors or panics before the workload
// fails the test, naming the directory as $DIR and the seed.
func TestRunQueueOpenError(t *testing.T) {
	t.Run("error", func(t *testing.T) {
		f := &fakeQueue{k: -1, seed: 7}
		w := smallQueue(f)
		w.Open = func(dir string) (QueueStore, error) {
			return QueueStore{}, fmt.Errorf("open %s/MANIFEST: corrupt", dir)
		}
		r := f.run(t, w, true)
		want := "crashtest: Open before the workload: open $DIR/MANIFEST: corrupt (seed=7)"
		if len(r.fatal) != 1 || r.fatal[0] != want {
			t.Fatalf("fatal %q, want %q", r.fatal, want)
		}
		if len(f.armed) != 1 || len(f.opens) != 0 {
			t.Errorf("armed %d, opens %d; want the scope armed and the fake store never opened", len(f.armed), len(f.opens))
		}
	})
	t.Run("panic", func(t *testing.T) {
		f := &fakeQueue{k: -1, seed: 7}
		w := smallQueue(f)
		w.Open = func(dir string) (QueueStore, error) { panic("bad page in " + dir) }
		r := f.run(t, w, true)
		want := "crashtest: Open before the workload: panic: bad page in $DIR (seed=7)"
		if len(r.fatal) != 1 || r.fatal[0] != want {
			t.Fatalf("fatal %q, want %q", r.fatal, want)
		}
	})
}

// TestRunQueueStoreErrors: a store call's error per call kind (Push, Pop,
// Sync, Close) fails the test when no fault can be injected, and is logged
// otherwise; a Pop error after recovery fails the test in both modes.
func TestRunQueueStoreErrors(t *testing.T) {
	ops := queueGenerate(queueConfig{seed: 7, ops: 80, maxValue: 80})
	var pushIdx, popIdx int
	for i, g := range ops {
		if i == 0 {
			continue // let op 1 succeed so the fake-host run is not vacuous
		}
		if g.kind == opPush && pushIdx == 0 {
			pushIdx = i + 1
		}
		if g.kind == opPop && popIdx == 0 {
			popIdx = i + 1
		}
	}
	if pushIdx == 0 || popIdx == 0 {
		t.Fatalf("seed 7 missing push (%d) or pop (%d) after op 1", pushIdx, popIdx)
	}
	syncOps := queueGenerate(queueConfig{seed: 7, ops: 80, maxValue: 80, sync: true})
	syncIdx := 0
	sawPush, sawSync := false, false
	for i, g := range syncOps {
		switch g.kind {
		case opPush:
			sawPush = true
		case opSync:
			if sawPush && sawSync {
				syncIdx = i + 1
			} else if sawPush {
				sawSync = true
			}
		}
		if syncIdx != 0 {
			break
		}
	}
	if syncIdx == 0 {
		t.Fatal("seed 7 with Sync has no second Sync after a push")
	}
	pushEnded := fmt.Sprintf("op %d of %d (%s) returned an error, so the workload ended there: input/output error", pushIdx, len(ops), ops[pushIdx-1])
	popEnded := fmt.Sprintf("op %d of %d (%s) returned an error, so the workload ended there: input/output error", popIdx, len(ops), ops[popIdx-1])
	syncEnded := fmt.Sprintf("op %d of %d (%s) returned an error, so the workload ended there: input/output error", syncIdx, len(syncOps), syncOps[syncIdx-1])
	for _, tt := range []struct {
		name   string
		f      fakeQueue
		native bool
		want   string // the whole fatal message; "" a pass
		in     string // a substring of a log line
	}{
		{"native push error", fakeQueue{failAt: pushIdx}, true, "crashtest: " + pushEnded + " (seed=7)", ""},
		{"exec push error", fakeQueue{failAt: pushIdx}, false, "", "crashtest: " + pushEnded},
		{"native pop error", fakeQueue{failAt: popIdx}, true, "crashtest: " + popEnded + " (seed=7)", ""},
		{"exec pop error", fakeQueue{failAt: popIdx}, false, "", "crashtest: " + popEnded},
		{"native sync error", fakeQueue{sync: true, failAt: syncIdx}, true, "crashtest: " + syncEnded + " (seed=7)", ""},
		{"exec sync error", fakeQueue{sync: true, failAt: syncIdx}, false, "", "crashtest: " + syncEnded},
		{"exec sync error durable pop", fakeQueue{sync: true, durablePop: true, failAt: syncIdx}, false, "", "crashtest: " + syncEnded},
		{"native close error", fakeQueue{bug: "close-error"}, true, "crashtest: Close after the workload: input/output error (seed=7)", ""},
		{"exec close error", fakeQueue{bug: "close-error"}, false, "", "crashtest: Close after the workload: input/output error"},
		{"native close after the check", fakeQueue{bug: "close-error-reopen"}, true, "crashtest: Close after the check: input/output error (seed=7)", ""},
		{"exec close after the check", fakeQueue{bug: "close-error-reopen"}, false, "", "crashtest: Close after the check: input/output error"},
		{"native pop after recovery error", fakeQueue{bug: "pop-error-reopen"}, true, "crashtest: Pop after recovery: read $DIR/queue: bad block; no crash (seed=7)", ""},
		{"exec pop after recovery error", fakeQueue{bug: "pop-error-reopen"}, false, "crashtest: Pop after recovery: read $DIR/queue: bad block; no crash (seed=7)", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := tt.f
			f.k, f.seed = -1, 7
			r := f.run(t, smallQueue(&f), tt.native)
			if tt.want != "" {
				if len(r.fatal) != 1 || r.fatal[0] != tt.want {
					t.Fatalf("fatal %q, want %q", r.fatal, tt.want)
				}
				return
			}
			if v := verdict(r); v != "" {
				t.Fatalf("verdict %q, want a pass (%q)", v, r.fatal)
			}
			if !slices.ContainsFunc(r.logs, func(l string) bool { return strings.Contains(l, tt.in) }) {
				t.Errorf("logs %q lack %q", r.logs, tt.in)
			}
		})
	}
}

// TestRunQueueReadableAfterCrash: a Pop that errors on the reopen fails
// with readable-after-crash when a crash was injected, and with no crash
// keeps the plain failure with no rule (the two "pop after recovery error"
// rows of TestRunQueueStoreErrors pin it too). Pop fails as a whole: one
// violation, and the messages are not judged. The message names no
// temporary directory.
func TestRunQueueReadableAfterCrash(t *testing.T) {
	for _, k := range []int64{-1, 5} {
		f := &fakeQueue{bug: "pop-error-reopen", k: k, seed: 7}
		r := f.run(t, smallQueue(f), false)
		want := "readable-after-crash: Pop: read $DIR/queue: bad block; crash after candidate 5 (seed=7)"
		if k < 1 {
			want = "crashtest: Pop after recovery: read $DIR/queue: bad block; no crash (seed=7)"
		}
		if len(r.fatal) != 1 || r.fatal[0] != want {
			t.Errorf("k=%d: fatal %q, want %q", k, r.fatal, want)
		}
		if strings.Contains(r.fatal[0], r.dir) {
			t.Errorf("k=%d: fatal %q names the run's temporary directory", k, r.fatal[0])
		}
		for _, l := range r.logs {
			if strings.Contains(l, "drained message ") || strings.Contains(l, "crashtest: acked-survives: queue") {
				t.Errorf("k=%d: the partly drained queue was judged beside the read error: %q", k, l)
			}
		}
	}
}

// TestRunQueueReadableNotPartial: a Pop that has drained one message and
// then errors is reported as readable-after-crash alone. The two first
// pushes of a seed whose workload opens push, push are both in the image and
// both acked at the cut, so the drain holds message 1 while message 2 is
// acked: were the partly drained messages judged, the run would fail
// acked-survives (an undrained message read as a lost one), not the read.
func TestRunQueueReadableNotPartial(t *testing.T) {
	seed := uint64(0)
	for s := uint64(1); s <= 200 && seed == 0; s++ {
		ops := queueGenerate(queueConfig{seed: s, ops: 80, maxValue: 80})
		if ops[0].kind == opPush && ops[1].kind == opPush {
			seed = s
		}
	}
	if seed == 0 {
		t.Fatal("no seed of 1..200 opens with two pushes")
	}
	f := &fakeQueue{k: 2, seed: seed} // the cut follows the second push: both messages are in the image, both acked
	w := smallQueue(f)
	w.Open = func(dir string) (QueueStore, error) {
		s, err := f.open(dir)
		if len(f.opens) > 1 {
			inner := s.Pop
			calls := 0
			s.Pop = func() ([]byte, bool, error) {
				calls++
				if calls == 2 {
					return nil, false, fmt.Errorf("read %s/queue: bad block", dir)
				}
				return inner()
			}
		}
		return s, err
	}
	r := f.run(t, w, false)
	want := fmt.Sprintf("readable-after-crash: Pop: read $DIR/queue: bad block; crash after candidate 2 (seed=%d)", seed)
	if len(r.fatal) != 1 || r.fatal[0] != want {
		t.Fatalf("seed %d: fatal %q, want %q", seed, r.fatal, want)
	}
}

// TestRunQueueNothingWritten: the host's answer for a scope that counted no
// disk operation under CrashSeeded (crash_end's -2) fails the run as vacuous,
// naming the cause; -1 (CrashOff) and 0 (a plan with no crash-point) pass.
func TestRunQueueNothingWritten(t *testing.T) {
	const why = "crashtest: vacuous run: the store wrote nothing to the directory it was opened on, so the host had no disk operation to crash after and no crash was injected; only the uncrashed store was checked (seed=7)"
	for _, k := range []int64{-2, -1, 0, 1} {
		f := &fakeQueue{k: k, seed: 7}
		r := f.run(t, smallQueue(f), false)
		if v := verdict(r); (v == "vacuous") != (k == -2) {
			t.Errorf("k=%d: verdict %q, want vacuous only at k=-2 (%q)", k, v, r.fatal)
		}
		if k == -2 && (len(r.fatal) != 1 || r.fatal[0] != why) {
			t.Errorf("k=-2: fatal %q, want %q", r.fatal, why)
		}
	}
}

// TestRunQueueUnsyncedTail: with Sync, a store call's error that ends the
// workload leaves the calls that returned nil since the last Sync with no Sync
// to ack them, and a failed Close loses them; with no crash they are not
// required. The positive control clears unsynced and shows acked-survives.
func TestRunQueueUnsyncedTail(t *testing.T) {
	var seed uint64
	var failAt, pending int
	for s := uint64(1); s <= 100 && failAt == 0; s++ {
		ops := queueGenerate(queueConfig{seed: s, ops: 80, maxValue: 80, sync: true})
		last := 0 // the 1-based index of the last drawn Sync (the final Sync is last)
		for i, g := range ops[:len(ops)-1] {
			if g.kind == opSync {
				last = i + 1
			}
		}
		if last == 0 {
			continue
		}
		n := 0
		for i := last + 1; i < len(ops); i++ {
			if ops[i-1].kind != opPush {
				continue
			}
			if n > 0 {
				seed, failAt, pending = s, i, n
				break
			}
			n++
		}
	}
	if failAt == 0 || pending == 0 {
		t.Fatalf("no seed of 1..100 has a pending push after its last drawn Sync (seed %d, failAt %d, pending %d)", seed, failAt, pending)
	}
	f := &fakeQueue{sync: true, bug: "close-error", k: -1, seed: seed, failAt: failAt}
	r := f.run(t, smallQueue(f), false)
	if v := verdict(r); v != "" {
		t.Fatalf("seed %d, failAt %d, %d pending: verdict %q, want a pass (%q)", seed, failAt, pending, v, r.fatal)
	}
	// Positive control: the same seed and failure with the pending pushes left
	// marked acked fails acked-survives, so the pass above rests on m.h.unsynced.
	g := &fakeQueue{sync: true, bug: "close-error", k: -1, seed: seed, failAt: failAt}
	w := smallQueue(g)
	w.Seed = seed
	c, err := queueConfigOf(queueInput{open: true, ops: w.Ops, maxValue: w.MaxValue, seed: w.Seed, durablePop: w.DurablePop}, func() uint64 { return seed })
	if err != nil {
		t.Fatal(err)
	}
	m, _ := queueWrite(t, g.open, g.host(false), &c, t.TempDir())
	for _, o := range m.pushes {
		o.unsynced = false
	}
	if vs := m.check(cut{}, g.image(), false); len(vs) == 0 || vs[0].rule != RuleAckedSurvives {
		t.Fatalf("with the unsynced marks cleared the run got %v, want %s, so the pass above is vacuous", vs, RuleAckedSurvives)
	}
}

// TestRunQueueVacuous: a run that acked no push — whether its first op errors,
// Sync always fails, it runs only empty Pops, or its first Push fails after
// leading empty Pops (with or without Sync) — fails with "crashtest: vacuous
// run", naming the cause and repeating the seed.
func TestRunQueueVacuous(t *testing.T) {
	t.Run("first op errors", func(t *testing.T) {
		f := &fakeQueue{k: -1, seed: 7, failAt: 1}
		r := f.run(t, smallQueue(f), false)
		ops := queueGenerate(queueConfig{seed: 7, ops: 80, maxValue: 80})
		want := fmt.Sprintf("crashtest: vacuous run: the workload acked no push, so nothing was checked (no Push returned nil; op 1 of %d (%s) returned an error, so the workload ended there: input/output error) (seed=7)", len(ops), ops[0])
		if len(r.fatal) != 1 || r.fatal[0] != want {
			t.Fatalf("fatal %q, want %q", r.fatal, want)
		}
	})
	t.Run("sync always fails", func(t *testing.T) {
		f := &fakeQueue{sync: true, bug: "sync-fails", k: -1, seed: 7}
		r := f.run(t, smallQueue(f), false)
		if v := verdict(r); v != "vacuous" {
			t.Fatalf("verdict %q, want vacuous (%q)", v, r.fatal)
		}
		for _, want := range []string{"no Sync returned nil after a Push that did", "(seed=7)"} {
			if !strings.Contains(r.fatal[0], want) {
				t.Errorf("fatal %q lacks %q", r.fatal[0], want)
			}
		}
	})
	t.Run("only empty pops", func(t *testing.T) {
		f := &fakeQueue{k: -1, seed: 2}
		r := f.run(t, QueueWorkload{Open: f.open, Ops: 1, Seed: 2}, true)
		if f.pushes != 0 || f.emptyPops != 1 {
			t.Fatalf("pushes %d, emptyPops %d; want 0 and 1", f.pushes, f.emptyPops)
		}
		if v := verdict(r); v != "vacuous" {
			t.Fatalf("verdict %q, want vacuous (%q)", v, r.fatal)
		}
		for _, want := range []string{"the workload acked no push", "(seed=2)"} {
			if !strings.Contains(r.fatal[0], want) {
				t.Errorf("fatal %q lacks %q", r.fatal[0], want)
			}
		}
	})
	for _, tt := range []struct {
		name   string // subtest name
		sync   bool   // store has Sync; false: call-durable
		seed   uint64 // workload seed whose first Push follows leading empty Pops
		failAt int    // 1-based op index of that first Push
	}{
		{"first push fails after empty pops", false, 2, 3},
		{"first push fails after synced empty pop", true, 17, 3},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := &fakeQueue{sync: tt.sync, k: -1, seed: tt.seed, failAt: tt.failAt}
			r := f.run(t, smallQueue(f), false)
			if f.pushes != 1 || f.emptyPops == 0 || (tt.sync && len(f.marks) == 0) {
				t.Fatalf("pushes %d, emptyPops %d, sync marks %d; want 1 push after empty pop(s)", f.pushes, f.emptyPops, len(f.marks))
			}
			if v := verdict(r); v != "vacuous" {
				t.Fatalf("verdict %q, want vacuous (%q)", v, r.fatal)
			}
			wantSeed := fmt.Sprintf("(seed=%d)", tt.seed)
			if !strings.Contains(r.fatal[0], wantSeed) {
				t.Errorf("fatal %q lacks %q", r.fatal[0], wantSeed)
			}
		})
	}
}

// TestRunQueueRules: one row per queue rule with a fake-store bug: the first
// failure line starts with the rule the store broke, and repeats the seed. A
// fake that re-delivers an acked pop fails no-resurrection with DurablePop and
// passes without it. The correct store passes at every cut, without and with
// Sync and DurablePop.
func TestRunQueueRules(t *testing.T) {
	atEnd := func(t *testing.T, b *fakeQueue) []int64 { return []int64{int64(len(b.disk))} }
	firstMarks := func(t *testing.T, marks []int64, limit int) []int64 {
		var out []int64
		for _, mk := range marks {
			if mk >= 1 && !slices.Contains(out, mk) {
				out = append(out, mk)
				if len(out) == limit {
					break
				}
			}
		}
		if len(out) == 0 {
			t.Fatalf("no candidate mark >= 1 in %v", marks)
		}
		return out
	}
	syncCut := func(t *testing.T, b *fakeQueue) int64 {
		n := int64(len(b.disk))
		for _, mk := range b.marks {
			if mk > 0 && mk < n {
				return mk
			}
		}
		t.Fatalf("no Sync flush boundary inside the %d candidates: marks %v", n, b.marks)
		return 0
	}
	rows := []struct {
		name       string
		bug        string
		sync       bool
		durablePop bool
		cuts       func(t *testing.T, base *fakeQueue) []int64 // the crash cuts to run
		want       string                                      // the rule; "" a pass
	}{
		{"nosync", "late-push", false, false, func(t *testing.T, b *fakeQueue) []int64 { return firstMarks(t, b.pushMarks, 3) }, RuleAckedSurvives},
		{"resurrect-durable", "late-pop", false, true, func(t *testing.T, b *fakeQueue) []int64 { return firstMarks(t, b.popMarks, 3) }, RuleNoResurrection},
		{"resurrect-loose", "late-pop", false, false, func(t *testing.T, b *fakeQueue) []int64 { return firstMarks(t, b.popMarks, 3) }, ""},
		{"sync-pop-durable", "sync-pop-no-flush", true, true, atEnd, RuleNoResurrection},
		{"sync-pop-loose", "sync-pop-no-flush", true, false, atEnd, ""},
		{"hole", "hole", false, false, atEnd, RulePrefixConsistency},
		{"dup", "dup", false, false, atEnd, RulePrefixConsistency},
		{"lost-all", "lost-all", false, false, func(t *testing.T, b *fakeQueue) []int64 { return []int64{-1, int64(len(b.disk))} }, RuleAckedSurvives},
		{"strict-open", "open-error", false, false, func(*testing.T, *fakeQueue) []int64 { return []int64{1} }, RuleOpensAfterCrash},
		{"open-panic", "open-panic", false, false, func(*testing.T, *fakeQueue) []int64 { return []int64{1} }, RuleOpensAfterCrash},
		{"correct", "", false, false, func(t *testing.T, b *fakeQueue) []int64 {
			return []int64{-1, 0, 1, int64(len(b.disk))}
		}, ""},
		{"correct-durable", "", false, true, func(t *testing.T, b *fakeQueue) []int64 {
			return []int64{-1, 0, 1, int64(len(b.disk))}
		}, ""},
		{"correct-sync", "", true, false, func(t *testing.T, b *fakeQueue) []int64 {
			return []int64{-1, 0, 1, syncCut(t, b), int64(len(b.disk))}
		}, ""},
		{"correct-sync-durable", "", true, true, func(t *testing.T, b *fakeQueue) []int64 {
			return []int64{-1, 0, 1, syncCut(t, b), int64(len(b.disk))}
		}, ""},
		{"sync-no-flush", "sync-no-flush", true, false, func(*testing.T, *fakeQueue) []int64 { return []int64{1} }, RuleAckedSurvives},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			base := &fakeQueue{bug: row.bug, k: -1, seed: 7, sync: row.sync, durablePop: row.durablePop}
			base.run(t, smallQueue(base), false)
			n := int64(len(base.disk))
			if n < 3 {
				t.Fatalf("only %d candidates", n)
			}
			for _, k := range row.cuts(t, base) {
				f := &fakeQueue{bug: row.bug, k: k, seed: 7, sync: row.sync, durablePop: row.durablePop}
				r := f.run(t, smallQueue(f), false)
				v := verdict(r)
				if row.want == "" {
					if v != "" {
						t.Errorf("k=%d: verdict %q, want a pass (%q)", k, v, r.fatal)
					}
					continue
				}
				if v != row.want {
					t.Errorf("k=%d: verdict %q, want %q (%q)", k, v, row.want, r.fatal)
					continue
				}
				if !strings.Contains(r.fatal[0], "(seed=7)") {
					t.Errorf("k=%d: failure %q lacks the seed", k, r.fatal[0])
				}
				if row.bug == "lost-all" && !strings.Contains(r.fatal[0], "is empty") {
					t.Errorf("k=%d: failure %q lacks %q", k, r.fatal[0], "is empty")
				}
			}
		})
	}
}

// TestRunQueueDrainBound: a store whose Pop always returns a message fails
// instead of hanging, and recovery calls Pop exactly len(pushes)+1 times.
func TestRunQueueDrainBound(t *testing.T) {
	f := &fakeQueue{bug: "never-empty", k: -1, seed: 7}
	r := f.run(t, smallQueue(f), false)
	if v := verdict(r); v != RulePrefixConsistency {
		t.Fatalf("verdict %q, want %s (%q)", v, RulePrefixConsistency, r.fatal)
	}
	if !strings.Contains(r.fatal[0], "(seed=7)") {
		t.Errorf("failure %q lacks the seed", r.fatal[0])
	}
	if f.pushes == 0 {
		t.Fatal("workload made 0 pushes")
	}
	if want := f.pushes + 1; f.reopenPops != want {
		t.Fatalf("Pop called %d times after reopen, want %d (len(pushes)+1)", f.reopenPops, want)
	}
}

// TestRunQueueEmptyPop: a Pop that sees an empty queue (ok=false, err=nil) is
// recorded as taking no message and passes on a correct store; a bug that
// records ok=true fails prefix-consistency on the nil bytes.
func TestRunQueueEmptyPop(t *testing.T) {
	var seed uint64
	for s := uint64(1); s <= 100; s++ {
		if queueGenerate(queueConfig{seed: s, ops: 80, maxValue: 80})[0].kind == opPop {
			seed = s
			break
		}
	}
	if seed == 0 {
		t.Fatal("no seed of 1..100 starts with a pop")
	}
	for _, durablePop := range []bool{false, true} {
		t.Run(fmt.Sprintf("durablePop=%v", durablePop), func(t *testing.T) {
			f := &fakeQueue{k: -1, seed: seed, durablePop: durablePop}
			r := f.run(t, smallQueue(f), true)
			if v := verdict(r); v != "" {
				t.Fatalf("verdict %q, want a pass (%q)", v, r.fatal)
			}
			if f.emptyPops == 0 {
				t.Fatal("workload ran 0 empty pops")
			}
		})
	}
}

// TestRunQueuePopBufferReuse: a correct store whose Pop reuses one backing
// buffer across calls passes both without and with DurablePop; dropping
// slices.Clone in recovery drain aliases drained messages and fails
// prefix-consistency.
func TestRunQueuePopBufferReuse(t *testing.T) {
	for _, durablePop := range []bool{false, true} {
		t.Run(fmt.Sprintf("durablePop=%v", durablePop), func(t *testing.T) {
			f := &fakeQueue{k: -1, seed: 7, reuseBuf: true, popBuf: make([]byte, 0, 80), durablePop: durablePop}
			r := f.run(t, smallQueue(f), true)
			if v := verdict(r); v != "" {
				t.Fatalf("verdict %q, want a pass (%q)", v, r.fatal)
			}
			if f.reopenPops < 3 {
				t.Fatalf("reopen made %d Pop calls, want at least 3 so multiple messages share popBuf", f.reopenPops)
			}
		})
	}
}

// TestRunQueueFailedPopRemoved: under mangosim exec, a correct store whose Pop
// removes the head message on disk and then returns an error (outcome unknown)
// passes both without and with DurablePop; dropping err in p.done marks the
// pop opOK with got=false so it is omitted from t and fails acked-survives.
func TestRunQueueFailedPopRemoved(t *testing.T) {
	ops := queueGenerate(queueConfig{seed: 7, ops: 80, maxValue: 80})
	depth, failPop := 0, 0
	for i, g := range ops {
		switch g.kind {
		case opPush:
			depth++
		case opPop:
			if depth >= 2 {
				failPop = i + 1
			} else if depth > 0 {
				depth--
			}
		}
		if failPop != 0 {
			break
		}
	}
	if failPop == 0 {
		t.Fatal("seed 7 has no Pop with at least 2 messages queued")
	}
	for _, durablePop := range []bool{false, true} {
		t.Run(fmt.Sprintf("durablePop=%v", durablePop), func(t *testing.T) {
			f := &fakeQueue{k: -1, seed: 7, failAt: failPop, failPopDel: true, durablePop: durablePop}
			r := f.run(t, smallQueue(f), false)
			if v := verdict(r); v != "" {
				t.Fatalf("verdict %q, want a pass (%q)", v, r.fatal)
			}
			if len(f.disk) == 0 || !f.disk[len(f.disk)-1].pop {
				t.Fatal("the failing Pop removed no message on disk")
			}
		})
	}
}

// TestRunQueueSeed: with Seed 0 the seed source is called once, before the
// scope is armed, and its value is the logged seed and the seed in every
// message's header; a non-zero Seed is used as given and the source is not
// called. Natively the source is defaultSeed, which is 1.
func TestRunQueueSeed(t *testing.T) {
	for _, tt := range []struct {
		seed     uint64 // QueueWorkload.Seed
		want     uint64
		srcCalls int
	}{{0, 4242, 1}, {99, 99, 0}} {
		f := &fakeQueue{k: -1, seed: 4242}
		w := smallQueue(f)
		w.Seed = tt.seed
		r := f.run(t, w, true)
		line := fmt.Sprintf("crashtest: queue workload gen=1 seed=%d ops=80 maxvalue=80 sync=call durable-pop=false", tt.want)
		if verdict(r) != "" || len(r.logs) == 0 || r.logs[0] != line || f.seeds != tt.srcCalls {
			t.Errorf("Seed %d: fatal %q, logs %q, source calls %d; want a pass, first log %q, %d calls", tt.seed, r.fatal, r.logs, f.seeds, line, tt.srcCalls)
		}
		for _, id := range f.ids {
			if id.seed != tt.want {
				t.Fatalf("Seed %d: a message's header has seed %d, want %d", tt.seed, id.seed, tt.want)
			}
		}
	}
	fSync := &fakeQueue{sync: true, durablePop: true, k: -1}
	wSync := smallQueue(fSync)
	wSync.Seed = 99
	if r := fSync.run(t, wSync, true); verdict(r) != "" || len(r.logs) == 0 || r.logs[0] != "crashtest: queue workload gen=1 seed=99 ops=80 maxvalue=80 sync=Sync durable-pop=true" {
		t.Errorf("Sync+DurablePop log: fatal %q, logs %q", r.fatal, r.logs)
	}
	if crashFaulted() || defaultSeed() != 1 {
		t.Errorf("crashFaulted %v, defaultSeed %d; want false and 1 off wasip1", crashFaulted(), defaultSeed())
	}
	f := &fakeQueue{k: -1}
	if r := f.run(t, smallQueue(f), true); len(r.logs) == 0 || !strings.Contains(r.logs[0], " seed=1 ") {
		t.Errorf("native default seed: logs %q", r.logs)
	}
}

// TestRunQueueNative is RunQueue under plain go test, with a *testing.T and
// the fake's host, whose crash scope answers as the real one does with no
// host: no crash is injected, the seed is 1, the store (durable at the call
// and at Sync, with and without DurablePop) passes the exact check, and
// every generated call reached it.
func TestRunQueueNative(t *testing.T) {
	for _, sync := range []bool{false, true} {
		for _, durablePop := range []bool{false, true} {
			t.Run(fmt.Sprintf("sync=%v/durablePop=%v", sync, durablePop), func(t *testing.T) {
				f := &fakeQueue{sync: sync, durablePop: durablePop, k: -1}
				runQueue(t, QueueWorkload{Open: f.open, DurablePop: durablePop}, f.host(true))
				if want := len(queueGenerate(queueConfig{seed: 1, ops: kvDefaultOps, maxValue: kvDefaultMaxValue, sync: sync})); f.calls != want || len(f.opens) != 2 {
					t.Errorf("%d store calls, %d opens; want %d and 2", f.calls, len(f.opens), want)
				}
				for _, id := range f.ids {
					if id.seed != 1 {
						t.Fatalf("a message's header has seed %d, want 1", id.seed)
					}
				}
			})
		}
	}
}

// TestRunQueueDeterministic: the same seed, store and cut give the same store
// calls and the same report bytes; another seed gives other calls.
func TestRunQueueDeterministic(t *testing.T) {
	type out struct {
		calls, logs, fatal []string
	}
	once := func(seed uint64, k int64) out {
		f := &fakeQueue{bug: "late-push", k: k, seed: seed}
		r := f.run(t, smallQueue(f), false)
		return out{f.trace, r.logs, r.fatal}
	}
	var k int64 = 1
	for ; k < 200 && len(once(7, k).fatal) == 0; k++ {
	}
	a, b := once(7, k), once(7, k)
	if len(a.fatal) == 0 {
		t.Fatal("late-push never failed")
	}
	if !reflect.DeepEqual(a, b) {
		t.Errorf("seed 7, k=%d, two runs differ:\n%q\n%q", k, a, b)
	}
	if c := once(8, k); reflect.DeepEqual(a.calls, c.calls) {
		t.Error("seeds 7 and 8 make the same store calls")
	}
}
