package crashtest

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

var updateKVGolden = flag.Bool("update", false, "rewrite testdata/kv-gen1.golden")

// errFake is a fake store call's injected error.
var errFake = errors.New("input/output error")

// fakeWrite is one write of a fake store: a put, or a delete when val is
// nil.
type fakeWrite struct {
	key string // the store key
	val []byte // the value; nil: a delete
}

// fakeKV is a store over a fake disk for runKV's native tests, with the
// crash scope's calls: each write that reaches the disk is one crash
// candidate, the mark is their count, and a reopen after a crash after
// candidate k sees the first k. Without Sync a write reaches the disk in
// its call; with Sync, at the next Sync. Close puts the buffered writes on
// the disk while the store is whole; once a call failed (failed), or with
// bug close-error, it does not: it fails, or leaves what no Sync acked off
// the disk, as KVStore's Sync contract allows. bug plants bugs by name.
// mu guards the fields the workload's calls and the mark source touch, so a
// run with several clients may call them from several goroutines.
type fakeKV struct {
	mu        sync.Mutex   // guards calls, disk, buf, held, trace, puts and failed
	sync      bool         // the store has Sync
	bug       string       // space-separated planted bugs; "" none
	k         int64        // crash_end's answer: -1 no crash, 0 a plan with no point, >= 1 a crash after candidate k
	failAt    int          // the store call (1-based: Put, Delete, Sync) that returns errFake; 0 none
	failed    bool         // a store call returned errFake: the store is broken, so Close puts no buffered write on the disk
	seed      uint64       // the fake seed source's answer; 0: defaultSeed's
	disk      []fakeWrite  // the candidates, in order
	buf       []fakeWrite  // with Sync: writes the next Sync puts on the disk
	held      []fakeWrite  // a bug's writes, put on the disk at the start of the next call or at Close
	calls     int          // store calls made
	opens     []string     // Open's dir, per call
	armed     []string     // crash_arm's dir, per call
	seeds     int          // seed source calls
	trace     []string     // every store call, for the determinism test
	puts      []valueID    // the header of every value put
	stores    []*fakeStore // every store value Open returned, write's first
	closing   atomic.Bool  // a Close is running: what a Get that lands in it may hit
	overlaps  atomic.Int64 // Get calls that ran while a Close did: the readers overlap Close
	maintains int          // maintain passes made
	brokePuts bool         // maintain-breaks-puts: every later call returns errFake
	crashed   bool         // the run's crash_end has run: the next open is the recovery's (guarded by mu)

	// firstMaintain: the first Open returns a store with Maintain, later
	// ones without, for the mismatch refusal's test.
	firstMaintain bool

	after afterKV // the write-after-recovery step's puts and reopen, kept out of the counts above
}

// fakeStore is one open store value.
type fakeStore struct {
	closed     atomic.Bool       // Close was called: read by a reader's Get while Close runs
	reopen     bool              // the value is a reopen's, not write's: close-error-reopen fails its Close
	getErr     bool              // bug reopen-get-error: every Get of this store value errors
	img        map[string][]byte // a reopened store's contents; nil on write's side
	afterClose atomic.Int64      // Put, Delete or Sync calls this value took after its Close
	atClose    atomic.Int64      // Gets this value had served when its Close began (a reader's first Get included only with the kit's handshake)
}

func (f *fakeKV) has(bug string) bool { return slices.Contains(strings.Fields(f.bug), bug) }

// host is a kitHost over f. native says the run is a plain go test one,
// where no host can inject a fault (crash_faulted answers no): an exec run
// answers yes, as a run with a fault profile does, so every verdict the
// tests pinned before the crash_faulted import is unchanged. A test that
// wants an exec run with no fault at all calls hostFault(false).
func (f *fakeKV) host(native bool) kitHost {
	return f.hostFault(!native)
}

// didCrash reports whether the run's crash_end has run: only the recovery
// open that follows it serves the crash cut's image.
func (f *fakeKV) didCrash() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.crashed
}

// hostFault is host with crash_faulted's answer set to faulted.
func (f *fakeKV) hostFault(faulted bool) kitHost {
	return kitHost{
		arm: func(dir string) uint32 { f.armed = append(f.armed, dir); return 0 },
		mark: func() int64 {
			f.mu.Lock()
			defer f.mu.Unlock()
			return int64(len(f.disk))
		},
		end: func() int64 {
			f.mu.Lock()
			f.crashed = true
			f.mu.Unlock()
			return f.k
		},
		faulted: func() bool { return faulted },
		seed: func() uint64 {
			f.seeds++
			if f.seed == 0 {
				return defaultSeed()
			}
			return f.seed
		},
	}
}

// flushHeld puts the held writes on the disk.
func (f *fakeKV) flushHeld() {
	f.disk = append(f.disk, f.held...)
	f.held = nil
}

// call is a Put or Delete of w; late: a bug holds it past the call.
func (f *fakeKV) call(w fakeWrite, late bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.flushHeld()
	if f.brokePuts || f.calls == f.failAt {
		f.failed = true
		return errFake
	}
	switch {
	case late:
		f.held = append(f.held, w)
	case f.sync:
		f.buf = append(f.buf, w)
	default:
		f.disk = append(f.disk, w)
	}
	return nil
}

// syncCall is Sync: the buffered writes reach the disk.
func (f *fakeKV) syncCall() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.trace = append(f.trace, "sync")
	f.flushHeld()
	if f.calls == f.failAt || f.has("sync-fails") {
		f.failed = true
		return errFake
	}
	b := f.buf
	f.buf = nil
	if f.has("sync-early") && len(b) > 0 { // returns with the last write not on the disk
		f.held = append(f.held, b[len(b)-1])
		b = b[:len(b)-1]
	}
	f.disk = append(f.disk, b...)
	return nil
}

// image is what a reopen finds: the first k candidates after a crash.
func (f *fakeKV) image() map[string][]byte {
	d := f.disk
	if f.k >= 1 && !f.has("ignore-cut") {
		d = d[:min(int(f.k), len(d))]
	}
	return f.imageOf(d)
}

// open is KVWorkload.Open: the first call is write's, later ones reopen.
func (f *fakeKV) open(dir string) (KVStore, error) {
	if s, ok := f.after.reopen(f.didCrash(), f.image); ok {
		return s, nil
	}
	f.opens = append(f.opens, dir)
	fs := &fakeStore{reopen: len(f.opens) > 1}
	if len(f.opens) > 1 {
		switch {
		case f.has("open-error"):
			return KVStore{}, fmt.Errorf("open %s/MANIFEST: corrupt", dir)
		case f.has("open-panic"):
			panic("bad page in " + dir)
		case f.has("open-second-fails") && len(f.opens) == 2:
			return KVStore{}, fmt.Errorf("open %s/LOCK: busy", dir)
		}
		if f.didCrash() {
			// The recovery open: what survived the crash cut. A reopen of
			// the write phase serves the store's current contents instead
			// (view), as a real store's Get serves the writes it took since
			// it opened: a reader at a later Close must see them.
			fs.img = f.image()
		}
		fs.getErr = f.has("reopen-get-error") && len(f.opens) == 2 // the first reopen's store, not the recovery's
	}
	f.stores = append(f.stores, fs)
	s := KVStore{
		Put: func(k, v []byte) error {
			if fs.closed.Load() {
				fs.afterClose.Add(1) // the run went on with a closed store
			}
			f.mu.Lock()
			f.trace = append(f.trace, fmt.Sprintf("put %s %d", k, len(v)))
			if id, err := decodeValue(v); err == nil {
				f.puts = append(f.puts, id)
			}
			f.mu.Unlock()
			return f.call(fakeWrite{string(k), slices.Clone(v)}, f.has("late-put"))
		},
		Delete: func(k []byte) error {
			if fs.closed.Load() {
				fs.afterClose.Add(1) // the run went on with a closed store
			}
			f.mu.Lock()
			f.trace = append(f.trace, "delete "+string(k))
			f.mu.Unlock()
			return f.call(fakeWrite{key: string(k)}, f.has("late-delete"))
		},
		Get: func(k []byte) ([]byte, bool, error) {
			closing := f.closing.Load()
			if closing {
				f.overlaps.Add(1)
			} else {
				fs.atClose.Add(1) // a Get this value served before its Close began
			}
			switch {
			case closing && f.has("close-frees"):
				// Close freed the page a running Get reads (use after close).
				panic("store: get on a freed page")
			case closing && f.has("close-unmaps"):
				return nil, false, nil // not found for a key that is there
			case closing && f.has("close-read-error"):
				return nil, false, errors.New("store: closing")
			case fs.closed.Load():
				return nil, false, errors.New("store: closed")
			case fs.getErr:
				return nil, false, fmt.Errorf("read %s/data: bad block", dir)
			case f.has("get-error"):
				return nil, false, fmt.Errorf("read %s/data: bad block", dir)
			}
			v, ok := fs.img[string(k)]
			if fs.img == nil { // write's side: the store serves what it holds now
				v, ok = f.view(string(k))
			}
			if ok && f.has("torn") {
				v = slices.Clone(v)
				v[len(v)/2] ^= 1
			}
			return v, ok, nil
		},
		Close: func() error {
			fs.closed.Store(true)
			f.closing.Store(true)
			defer f.closing.Store(false)
			if f.has("close-slow") {
				// Wait for a reader's Get: it cannot stop calling while Close
				// runs (its loop only ends a few calls after Close returned),
				// so this wait ends, and the reads really overlap Close.
				t0 := time.Now()
				for f.overlaps.Load() == 0 && time.Since(t0) < 200*time.Millisecond {
					time.Sleep(100 * time.Microsecond)
				}
			}
			f.mu.Lock()
			f.flushHeld()
			if !f.failed && !f.has("close-error") {
				f.disk = append(f.disk, f.buf...)
			}
			f.buf = nil
			if f.has("close-loses-last") && len(f.disk) > 0 {
				f.disk = f.disk[:len(f.disk)-1] // a clean Close that loses the last write it buffered
			}
			f.mu.Unlock()
			if f.has("close-error") || (f.has("close-error-reopen") && fs.reopen) {
				return errFake
			}
			return nil
		},
	}
	if f.sync {
		sy := f.syncCall
		s.Sync = func() error {
			if fs.closed.Load() {
				fs.afterClose.Add(1) // the run went on with a closed store
			}
			return sy()
		}
	}
	if f.wantsMaintain() && !(f.firstMaintain && len(f.opens) > 1) {
		s.Maintain = f.maintainCall
	}
	if len(f.opens) > 1 && f.has("reopen-no-get") {
		// The reopen returns a store whose Get is nil: a missing required
		// func, which the kit refuses.
		s.Get = nil
	}
	return f.after.wrap(s, f.didCrash()), nil
}

// view is what write's side holds for key: the writes on the disk and the
// ones buffered for the next Sync, in order, with a bug's held writes left
// out (they are late). It is what a reader of a closing store must see.
func (f *fakeKV) view(key string) ([]byte, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	held := f.held
	f.held = nil
	defer func() { f.held = held }()
	img := f.imageOf(append(slices.Clone(f.disk), f.buf...))
	v, ok := img[key]
	return v, ok
}

// imageOf is image over a write list, without the crash cut.
func (f *fakeKV) imageOf(d []fakeWrite) map[string][]byte {
	img := map[string][]byte{}
	for _, w := range d {
		switch {
		case w.val == nil && !f.has("lose-deletes"):
			delete(img, w.key)
		case w.val != nil && !f.has("lose-puts"):
			img[w.key] = w.val
		}
	}
	return img
}

// wantsMaintain reports whether the fake's Open returns a store with
// Maintain: any bug whose name begins with maintain plants one.
func (f *fakeKV) wantsMaintain() bool {
	return slices.ContainsFunc(strings.Fields(f.bug), func(b string) bool { return strings.HasPrefix(b, "maintain") })
}

// maintainCall is the fake's one maintenance pass. bug maintain is the
// correct twin (a pass that changes nothing the workload can see); the
// others plant the bugs the tests name.
func (f *fakeKV) maintainCall() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.maintains++
	f.flushHeld()
	switch {
	case f.has("maintain-fails"):
		return errFake
	case f.has("maintain-breaks-puts"):
		f.brokePuts = true // the pass leaves the store refusing writes
	case f.has("maintain-drop-newest"):
		// The compaction drops the newest write of every key it covers.
		last := map[string]int{}
		for i, w := range f.disk {
			last[w.key] = i
		}
		drop := make([]int, 0, len(last))
		for _, i := range last {
			drop = append(drop, i)
		}
		slices.Sort(drop)
		out, di := f.disk[:0], 0
		for i, w := range f.disk {
			if di < len(drop) && drop[di] == i {
				di++
				continue
			}
			out = append(out, w)
		}
		f.disk = out
	case f.has("maintain-resurrect"):
		// The merge brings back what every key's newest delete removed.
		del := map[string]int{}
		for i, w := range f.disk {
			if w.val == nil {
				del[w.key] = i
			}
		}
		idx := make([]int, 0, len(del))
		for _, i := range del {
			idx = append(idx, i)
		}
		slices.Sort(idx)
		for _, i := range idx {
			for j := i - 1; j >= 0; j-- {
				if f.disk[j].key == f.disk[i].key && f.disk[j].val != nil {
					f.disk = append(f.disk, fakeWrite{f.disk[i].key, f.disk[j].val})
					break
				}
			}
		}
	case f.has("maintain-late"):
		// A rename whose fsync did not happen: the write's data leaves the
		// durable set and lands at the next call or at Close. The candidate
		// it was stays (a tombstone no key reads), so the marks do not move
		// and a crash before the next call loses an acked write.
		if len(f.disk) > 0 {
			f.held = append(f.held, f.disk[len(f.disk)-1])
			f.disk[len(f.disk)-1] = fakeWrite{key: "\x00tombstone"}
		}
	}
	return nil
}

// smallKV is the workload the fake tests run: few keys, so keys repeat.
func smallKV(f *fakeKV) KVWorkload { return KVWorkload{Open: f.open, Ops: 80, Keys: 8, MaxValue: 80} }

// smallOps is smallKV's operation list at seed 7, and op i (1-based) of it
// as a message names it.
func smallOps(sync bool) []kvGenOp {
	return kvGenerate(kvConfig{seed: 7, ops: 80, keys: 8, maxValue: 80, sync: sync}, 0)
}

func smallOp(sync bool, i int) string {
	ops := smallOps(sync)
	return fmt.Sprintf("op %d of %d (%s)", i, len(ops), ops[i-1])
}

// minKey is the smallest key index smallOps(false) uses: the check reads
// it first.
func minKey() uint32 {
	k := uint32(1 << 31)
	for _, g := range smallOps(false) {
		if g.kind != opSync {
			k = min(k, g.key)
		}
	}
	return k
}

// firstSync is the 1-based index of smallOps(true)'s first Sync.
func firstSync() int {
	return slices.IndexFunc(smallOps(true), func(g kvGenOp) bool { return g.kind == opSync }) + 1
}

// run runs runKV(r, w, f.host(native)) on its own goroutine, since r's
// Fatalf ends the goroutine, and returns r.
func (f *fakeKV) run(t *testing.T, w KVWorkload, native bool) *recorder {
	t.Helper()
	r := &recorder{dir: t.TempDir()}
	done := make(chan struct{})
	go func() {
		defer close(done)
		runKV(r, w, f.host(native))
	}()
	<-done
	if len(r.fatal) > 1 {
		t.Fatalf("%d failures, want at most 1: %q", len(r.fatal), r.fatal)
	}
	return r
}

// verdict is how r's run ended: "" a pass, a rule id, "vacuous", or
// "other: <message>".
func verdict(r *recorder) string {
	if len(r.fatal) == 0 {
		return ""
	}
	msg := r.fatal[0]
	for _, rule := range ruleOrder {
		if strings.HasPrefix(msg, rule+": ") {
			return rule
		}
	}
	if strings.HasPrefix(msg, "crashtest: vacuous run: ") {
		return "vacuous"
	}
	return "other: " + msg
}

// TestKVGeneratorGolden: the operation list of the default workload at
// seed 1 (what a native run makes), without and with Sync, is the golden
// file, so a changed draw order or op mix is a visible diff (R28;
// regenerate with -update).
func TestKVGeneratorGolden(t *testing.T) {
	var b strings.Builder
	for _, c := range []kvConfig{
		{seed: 1, ops: kvDefaultOps, keys: kvDefaultKeys, maxValue: kvDefaultMaxValue},
		{seed: 1, ops: 40, keys: kvDefaultKeys, maxValue: kvDefaultMaxValue, sync: true},
	} {
		fmt.Fprintf(&b, "# gen=%d seed=%d ops=%d keys=%d maxvalue=%d sync=%v\n", kvGen, c.seed, c.ops, c.keys, c.maxValue, c.sync)
		for i, g := range kvGenerate(c, 0) {
			fmt.Fprintf(&b, "%d %s\n", i+1, g)
		}
	}
	file := filepath.Join("testdata", "kv-gen1.golden")
	if *updateKVGolden {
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
				t.Fatalf("generator differs from %s at line %d:\n got %q\nwant %q\n(go test -run TestKVGeneratorGolden -update rewrites it)", file, i+1, at(gl, i), at(wl, i))
			}
		}
	}
}

// TestKVGeneratorClientsGolden: the operation lists of four clients at seed
// 1 are the golden file, so a changed key partition, operation split or
// draw order is a visible diff (R28; regenerate with -update). The
// one-client golden, TestKVGeneratorGolden, stays byte-identical: one
// client's draws did not move.
func TestKVGeneratorClientsGolden(t *testing.T) {
	c := kvConfig{seed: 1, ops: 40, keys: 16, maxValue: 512, clients: 4}
	var b strings.Builder
	fmt.Fprintf(&b, "# gen=%d seed=%d ops=%d keys=%d maxvalue=%d clients=%d sync=%v\n", kvGen, c.seed, c.ops, c.keys, c.maxValue, c.clients, c.sync)
	for client := range uint32(c.clients) {
		for i, g := range kvGenerate(c, client) {
			fmt.Fprintf(&b, "c%d %d %s\n", client, i+1, g)
		}
	}
	file := filepath.Join("testdata", "kv-gen1-c4.golden")
	if *updateKVGolden {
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
				t.Fatalf("clients generator differs from %s at line %d:\n got %q\nwant %q\n(go test -run TestKVGeneratorClientsGolden -update rewrites it)", file, i+1, at(gl, i), at(wl, i))
			}
		}
	}
}

// at is s[i], or "" past its end.
func at(s []string, i int) string {
	if i < len(s) {
		return s[i]
	}
	return ""
}

// TestKVGeneratorSeeded: the list is a function of the seed: the same seed
// gives the same list, another seed another one; every key is in range,
// every put's size within [kvMinValue, maxValue], and a store with Sync
// gets Syncs and a final Sync, one without none.
func TestKVGeneratorSeeded(t *testing.T) {
	c := kvConfig{seed: 5, ops: 300, keys: 3, maxValue: 40}
	a, b := kvGenerate(c, 0), kvGenerate(c, 0)
	if !reflect.DeepEqual(a, b) {
		t.Fatal("same seed, different lists")
	}
	c2 := c
	c2.seed = 6
	if reflect.DeepEqual(a, kvGenerate(c2, 0)) {
		t.Fatal("seeds 5 and 6 give the same list")
	}
	for _, sync := range []bool{false, true} {
		c.sync = sync
		ops := kvGenerate(c, 0)
		kinds := map[opKind]int{}
		for _, g := range ops {
			kinds[g.kind]++
			if g.key >= uint32(c.keys) || (g.kind == opPut) != (g.size != 0) || g.kind == opPut && (g.size < kvMinValue || g.size > c.maxValue) {
				t.Errorf("sync=%v: %+v out of range", sync, g)
			}
		}
		if kinds[opPut] == 0 || kinds[opDelete] == 0 || (kinds[opSync] > 0) != sync {
			t.Errorf("sync=%v: kinds %v", sync, kinds)
		}
		want := c.ops
		if sync {
			want++
		}
		if sync && ops[len(ops)-1].kind != opSync || len(ops) != want {
			t.Errorf("sync=%v: %d ops ending %v, want %d and a final Sync with Sync", sync, len(ops), ops[len(ops)-1], c.ops)
		}
	}
}

// TestRunKVConfigRefused: a nil Open, a negative number, a MaxValue below
// the smallest value and a number above its maximum fail the test before
// the scope is armed, Open is called or the seed is drawn.
func TestRunKVConfigRefused(t *testing.T) {
	type row struct {
		name string
		w    func(f *fakeKV) KVWorkload
		want string
	}
	rows := []row{
		{"nil Open", func(f *fakeKV) KVWorkload { return KVWorkload{} }, "crashtest: KVWorkload.Open is nil"},
		{"negative Ops", func(f *fakeKV) KVWorkload { return KVWorkload{Open: f.open, Ops: -1} }, "none may be negative"},
		{"negative Keys", func(f *fakeKV) KVWorkload { return KVWorkload{Open: f.open, Keys: -1} }, "none may be negative"},
		{"negative MaxValue", func(f *fakeKV) KVWorkload { return KVWorkload{Open: f.open, MaxValue: -1} }, "none may be negative"},
		{"MaxValue too small", func(f *fakeKV) KVWorkload { return KVWorkload{Open: f.open, MaxValue: kvMinValue - 1} }, "is below 33"},
		{"Ops too large", func(f *fakeKV) KVWorkload { return KVWorkload{Open: f.open, Ops: kvMaxOps + 1} }, fmt.Sprintf("crashtest: KVWorkload.Ops %d is above %d, the most operations", kvMaxOps+1, kvMaxOps)},
		{"MaxValue too large", func(f *fakeKV) KVWorkload { return KVWorkload{Open: f.open, MaxValue: kvMaxValue + 1} }, fmt.Sprintf("crashtest: KVWorkload.MaxValue %d is above %d, the largest value", kvMaxValue+1, kvMaxValue)},
	}
	if math.MaxInt > math.MaxUint32 { // one above the most keys is an int only here
		tooMany := uint64(kvMaxKeys) + 1
		rows = append(rows, row{"Keys too large", func(f *fakeKV) KVWorkload { return KVWorkload{Open: f.open, Keys: int(tooMany)} }, fmt.Sprintf("crashtest: KVWorkload.Keys %d is above %d, the most keys", tooMany, uint64(kvMaxKeys))})
	}
	for _, tt := range rows {
		t.Run(tt.name, func(t *testing.T) {
			f := &fakeKV{k: -1}
			r := f.run(t, tt.w(f), true)
			if len(r.fatal) != 1 || !strings.Contains(r.fatal[0], tt.want) || len(f.armed)+len(f.opens)+f.seeds != 0 {
				t.Errorf("fatal %q, armed %d, opens %d, seeds %d; want %q and nothing done", r.fatal, len(f.armed), len(f.opens), f.seeds, tt.want)
			}
		})
	}
	f := &fakeKV{k: -1, seed: 1}
	if r := f.run(t, KVWorkload{Open: f.open, MaxValue: kvMinValue, Ops: 3}, true); verdict(r) != "" {
		t.Errorf("MaxValue %d (the smallest value): %q", kvMinValue, r.fatal)
	}
}

// TestRunKVConfigBounds: each maximum is the most the generator and the
// value format hold (no wrap of ops+1, a key index and a value length that
// fit their uint32), the maximum is accepted, and what the maxima keep out
// (Ops math.MaxInt, Keys above every uint32, MaxValue above the header's
// length) is refused by kvConfigOf itself, naming the field and its bound.
func TestRunKVConfigBounds(t *testing.T) {
	type refusal struct {
		name string
		w    KVWorkload
		want string // the error
	}
	noop := func(string) (KVStore, error) { return KVStore{}, nil }
	seed := func() uint64 { return 1 }
	if kvMaxOps > math.MaxInt-1 || kvMaxKeys > math.MaxUint32 || kvMaxValue > math.MaxUint32 {
		t.Fatalf("maxima Ops %d, Keys %d, MaxValue %d do not fit an int+1, a uint32 and a uint32", kvMaxOps, uint64(kvMaxKeys), kvMaxValue)
	}
	refused := []refusal{
		{"Ops", KVWorkload{Open: noop, Ops: math.MaxInt}, "crashtest: KVWorkload.Ops 9223372036854775807 is above 1048576, the most operations"},
		{"Ops one above", KVWorkload{Open: noop, Ops: kvMaxOps + 1}, "crashtest: KVWorkload.Ops 1048577 is above 1048576, the most operations"},
		{"MaxValue one above", KVWorkload{Open: noop, MaxValue: kvMaxValue + 1}, "crashtest: KVWorkload.MaxValue 1048577 is above 1048576, the largest value"},
	}
	accepted := []KVWorkload{{Open: noop, Ops: kvMaxOps}, {Open: noop, MaxValue: kvMaxValue}}
	if math.MaxInt > math.MaxUint32 { // values above a 32-bit int, as ints: only where int is 64 bits
		refused = append(refused,
			refusal{"Keys", KVWorkload{Open: noop, Keys: asInt(1 << 33)}, "crashtest: KVWorkload.Keys 8589934592 is above 4294967295, the most keys"},
			refusal{"Keys one above", KVWorkload{Open: noop, Keys: asInt(kvMaxKeys + 1)}, "crashtest: KVWorkload.Keys 4294967296 is above 4294967295, the most keys"},
			refusal{"MaxValue past the header", KVWorkload{Open: noop, MaxValue: asInt(1<<32 + 100)}, "crashtest: KVWorkload.MaxValue 4294967396 is above 1048576, the largest value"})
		accepted = append(accepted, KVWorkload{Open: noop, Keys: asInt(kvMaxKeys)})
	}
	for _, tt := range refused {
		if _, err := kvConfigOf(tt.w, seed); err == nil || err.Error() != tt.want {
			t.Errorf("%s: kvConfigOf said %v, want %q", tt.name, err, tt.want)
		}
	}
	for _, w := range accepted {
		c, err := kvConfigOf(w, seed)
		if err != nil || c.ops != w.Ops && w.Ops != 0 || c.keys != w.Keys && w.Keys != 0 || c.maxValue != w.MaxValue && w.MaxValue != 0 {
			t.Errorf("Ops %d, Keys %d, MaxValue %d: kvConfigOf said %+v, %v; want it accepted as given", w.Ops, w.Keys, w.MaxValue, c, err)
		}
	}
}

// asInt is n as the int of a 64-bit build. It is a call, not a constant
// conversion, so the rows that use it compile for a 32-bit int too; they
// run only where int is 64 bits.
func asInt(n uint64) int { return int(n) }

// TestRunKVNilStoreField: a KVStore with a nil required field fails the
// test naming the field before any store call, on the first Open and on
// the reopen; a nil Sync is allowed.
func TestRunKVNilStoreField(t *testing.T) {
	for _, field := range []string{"Put", "Delete", "Get", "Close"} {
		for _, reopen := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/reopen=%v", field, reopen), func(t *testing.T) {
				f := &fakeKV{k: -1, seed: 1}
				w := smallKV(f)
				w.Open = func(dir string) (KVStore, error) {
					s, err := f.open(dir)
					if reopen == (len(f.opens) > 1) {
						reflect.ValueOf(&s).Elem().FieldByName(field).SetZero()
					}
					return s, err
				}
				r := f.run(t, w, true)
				want := "returned a KVStore with no " + field + " (seed=1)"
				if len(r.fatal) != 1 || !strings.Contains(r.fatal[0], want) {
					t.Fatalf("fatal %q, want %q", r.fatal, want)
				}
				if !reopen && f.calls != 0 {
					t.Errorf("%d store calls before the refusal", f.calls)
				}
			})
		}
	}
}

// kvCase is one row of the state matrix: a store, and the verdicts it may
// give under a crash and must give with no crash.
type kvCase struct {
	bug     string   // fakeKV.bug
	sync    bool     // the store has Sync
	crash   []string // the failing verdicts allowed at a crash cut; one of them must occur
	noCrash string   // the verdict with no crash (k = -1 and k = 0)
}

// kvMatrix is the state matrix's rows: durability at the call and at Sync,
// a correct store and each planted bug.
var kvMatrix = []kvCase{
	{bug: "", crash: nil},
	{bug: "", sync: true, crash: nil},
	{bug: "late-put", crash: []string{RuleAckedSurvives}},
	{bug: "late-delete", crash: []string{RuleNoResurrection}},
	{bug: "sync-early", sync: true, crash: []string{RuleAckedSurvives, RuleNoResurrection}},
	{bug: "ignore-cut", crash: []string{RulePrefixConsistency, RuleAckedSurvives}},
	{bug: "ignore-cut", sync: true, crash: []string{RulePrefixConsistency, RuleAckedSurvives}},
	{bug: "torn", crash: []string{RulePrefixConsistency}, noCrash: RulePrefixConsistency},
	{bug: "torn", sync: true, crash: []string{RulePrefixConsistency}, noCrash: RulePrefixConsistency},
	{bug: "lose-puts", crash: []string{RuleAckedSurvives}, noCrash: RuleAckedSurvives},
	{bug: "lose-puts", sync: true, crash: []string{RuleAckedSurvives}, noCrash: RuleAckedSurvives},
	{bug: "lose-deletes", crash: []string{RuleNoResurrection}, noCrash: RuleNoResurrection},
	{bug: "lose-deletes", sync: true, crash: []string{RuleNoResurrection}, noCrash: RuleNoResurrection},
	{bug: "open-error", crash: []string{RuleOpensAfterCrash}, noCrash: RuleOpensAfterCrash},
	{bug: "open-panic", sync: true, crash: []string{RuleOpensAfterCrash}, noCrash: RuleOpensAfterCrash},
}

// TestRunKVStateMatrix is the state matrix over durability (at the call,
// at Sync), the crash cut (none, a plan with no point, and every candidate
// 1..N of the run) and the store (correct, or one planted bug), under
// mangosim exec (not native): a correct store passes at every cut, a crash
// before the first ack included (the vacuity guard is not cut-based); a
// bug fails only with its rules, at one cut at least, and with no crash as
// its row says. The reopen is a fresh Open on the scope's directory, never
// write's store value.
func TestRunKVStateMatrix(t *testing.T) {
	for _, row := range kvMatrix {
		t.Run(fmt.Sprintf("%s/sync=%v", cmpOrS(row.bug, "correct"), row.sync), func(t *testing.T) {
			base := &fakeKV{sync: row.sync, k: -1, seed: 7}
			base.run(t, smallKV(base), false)
			n := int64(len(base.disk))
			if n < 20 {
				t.Fatalf("only %d candidates", n)
			}
			failed := 0
			for k := int64(-1); k <= n; k++ {
				f := &fakeKV{sync: row.sync, bug: row.bug, k: k, seed: 7}
				r := f.run(t, smallKV(f), false)
				v := verdict(r)
				if k < 1 {
					if v != row.noCrash {
						t.Errorf("k=%d (no crash): verdict %q, want %q (%q)", k, v, row.noCrash, r.fatal)
					}
					continue
				}
				if v != "" && !slices.Contains(row.crash, v) {
					t.Errorf("k=%d: verdict %q, want pass or one of %q (%q)", k, v, row.crash, r.fatal)
				}
				if v != "" {
					failed++
					if !strings.Contains(r.fatal[0], fmt.Sprintf("crash after candidate %d (seed=7)", k)) {
						t.Errorf("k=%d: message %q lacks the cut and the seed", k, r.fatal[0])
					}
				}
				if len(f.opens) != 2 || f.opens[1] != f.opens[0] || len(f.armed) != 1 || f.armed[0] != f.opens[0] {
					t.Fatalf("k=%d: opens %q, armed %q; want write's Open and one reopen, both on the scope's directory", k, f.opens, f.armed)
				}
			}
			if (failed > 0) != (len(row.crash) > 0) {
				t.Errorf("%d of %d crash cuts failed; want some iff the row has a bug", failed, n)
			}
		})
	}
}

// cmpOrS is s, or def when s is "".
func cmpOrS(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// TestRunKVVacuous: under mangosim exec a run whose workload acked no
// operation fails with "crashtest: vacuous run", naming the error that
// ended it, at every cut: the first call fails, or (with Sync) every Sync
// fails. A run that acked some operations before an error passes, the
// error logged. A broken rule wins over a vacuous run. Natively a store
// error fails the test as itself.
func TestRunKVVacuous(t *testing.T) {
	for _, tt := range []struct {
		name   string
		f      func() *fakeKV // a fresh store per cut: fakeKV holds a mutex and is never copied
		native bool
		want   string // verdict
		in     string // a substring of the failure or, for a pass, of a log line
	}{
		{"first call fails", func() *fakeKV { return &fakeKV{failAt: 1} }, false, "vacuous", "(no operation returned nil; " + smallOp(false, 1) + " returned an error, so the workload ended there: input/output error) (seed=7)"},
		{"every Sync fails", func() *fakeKV { return &fakeKV{sync: true, bug: "sync-fails"} }, false, "vacuous", "(no Sync returned nil after a call that did; " + smallOp(true, firstSync()) + " returned an error"},
		{"Sync, first call fails", func() *fakeKV { return &fakeKV{sync: true, failAt: 1} }, false, "vacuous", smallOp(true, 1)},
		{"error after acks", func() *fakeKV { return &fakeKV{failAt: 30} }, false, "", "crashtest: " + smallOp(false, 30) + " returned an error"},
		{"Sync error after acks", func() *fakeKV { return &fakeKV{sync: true, failAt: 30} }, false, "", "crashtest: " + smallOp(true, 30) + " returned an error"},
		// late-put keeps the puts on the disk (held, put there at the next
		// call and at Close) now that Close keeps what no Sync acked off it.
		{"rule beats vacuous", func() *fakeKV { return &fakeKV{sync: true, bug: "sync-fails late-put torn"} }, false, RulePrefixConsistency, ""},
		{"native store error", func() *fakeKV { return &fakeKV{failAt: 30} }, true, "other: crashtest: " + smallOp(false, 30) + " returned an error, so the workload ended there: input/output error (seed=7)", ""},
		{"native close error", func() *fakeKV { return &fakeKV{bug: "close-error"} }, true, "other: crashtest: Close after the workload: input/output error (seed=7)", ""},
		{"exec close error", func() *fakeKV { return &fakeKV{bug: "close-error"} }, false, "", "crashtest: Close after the workload: input/output error"},
	} {
		for _, k := range []int64{-1, 0, 1, 3} {
			t.Run(fmt.Sprintf("%s/k=%d", tt.name, k), func(t *testing.T) {
				f := tt.f()
				f.k, f.seed = k, 7
				r := f.run(t, smallKV(f), tt.native)
				if v := verdict(r); v != tt.want {
					t.Fatalf("verdict %q, want %q", v, tt.want)
				}
				if tt.in == "" {
					return
				}
				if tt.want != "" && !strings.Contains(r.fatal[0], tt.in) {
					t.Errorf("failure %q lacks %q", r.fatal[0], tt.in)
				}
				if tt.want == "" && !slices.ContainsFunc(r.logs, func(l string) bool { return strings.Contains(l, tt.in) }) {
					t.Errorf("logs %q lack %q", r.logs, tt.in)
				}
			})
		}
	}
}

// TestRunKVOpensAfterCrash: an Open that returns an error or panics on the
// reopen fails with opens-after-crash, whose message names no temporary
// directory (it reads $DIR), so a failure keys alike across seeds.
func TestRunKVOpensAfterCrash(t *testing.T) {
	for _, bug := range []string{"open-error", "open-panic"} {
		f := &fakeKV{bug: bug, k: 5, seed: 7}
		r := f.run(t, smallKV(f), false)
		want := map[string]string{
			"open-error": "opens-after-crash: Open: open $DIR/MANIFEST: corrupt; crash after candidate 5 (seed=7)",
			"open-panic": "opens-after-crash: Open: panic: bad page in $DIR; crash after candidate 5 (seed=7)",
		}[bug]
		if len(r.fatal) != 1 || r.fatal[0] != want {
			t.Errorf("%s: fatal %q, want %q", bug, r.fatal, want)
		}
	}
}

// TestRunKVReadableAfterCrash: a Get that errors on the reopen fails with
// readable-after-crash when a crash was injected (the store opened, so what
// it holds is there but cannot be read), naming the key, and with no crash
// keeps the plain failure with no rule: there the error is the glue or the
// store's ordinary behaviour, not a crash defect. Neither message names a
// temporary directory.
func TestRunKVReadableAfterCrash(t *testing.T) {
	key := string(kvKeyName(minKey()))
	for _, k := range []int64{-1, 5} {
		f := &fakeKV{bug: "get-error", k: k, seed: 7}
		r := f.run(t, smallKV(f), false)
		want := fmt.Sprintf("readable-after-crash: key %s: read $DIR/data: bad block; crash after candidate %d (seed=7)", key, k)
		if k < 1 {
			want = fmt.Sprintf("crashtest: Get(%s) after recovery: read $DIR/data: bad block; no crash (seed=7)", key)
		}
		if len(r.fatal) != 1 || r.fatal[0] != want {
			t.Errorf("k=%d: fatal %q, want %q", k, r.fatal, want)
		}
		if strings.Contains(r.fatal[0], r.dir) {
			t.Errorf("k=%d: fatal %q names the run's temporary directory", k, r.fatal[0])
		}
	}
}

// TestRunKVReadableAndLost: in one crashed run, one unreadable key and one
// lost key report both (the report lists the violations of every rule
// before it fails), and the run fails on readable-after-crash, the earlier
// rule, not on the lost key's acked-survives.
func TestRunKVReadableAndLost(t *testing.T) {
	unreadable := kvKeyName(minKey())
	f := &fakeKV{bug: "lose-puts", k: 5, seed: 7}
	w := smallKV(f)
	w.Open = func(openDir string) (KVStore, error) {
		s, err := f.open(openDir)
		if len(f.opens) > 1 {
			inner := s.Get
			s.Get = func(key []byte) ([]byte, bool, error) {
				if string(key) == string(unreadable) {
					return nil, false, fmt.Errorf("read %s/data: bad block", openDir)
				}
				return inner(key)
			}
		}
		return s, err
	}
	r := f.run(t, w, false)
	want := fmt.Sprintf("readable-after-crash: key %s: read $DIR/data: bad block; crash after candidate 5 (seed=7)", unreadable)
	if len(r.fatal) != 1 || r.fatal[0] != want {
		t.Fatalf("fatal %q, want %q", r.fatal, want)
	}
	readable := 0
	lost := false
	for _, l := range r.logs {
		switch {
		case strings.HasPrefix(l, "crashtest: readable-after-crash: key "):
			readable++
		case strings.HasPrefix(l, "crashtest: acked-survives: key ") && !strings.HasPrefix(l, "crashtest: acked-survives: key "+string(unreadable)):
			lost = true
		}
	}
	if readable != 1 {
		t.Errorf("%d readable-after-crash violations logged, want the one unreadable key: %q", readable, r.logs)
	}
	if !lost {
		t.Errorf("no lost key reported beside the unreadable one: %q", r.logs)
	}
}

// TestRunKVSeed: with Seed 0 the seed source is called once, before the
// scope is armed, and its value is the logged seed and the seed in every
// value's header; a non-zero Seed is used as given and the source is not
// called. Natively the source is defaultSeed, which is 1.
func TestRunKVSeed(t *testing.T) {
	for _, tt := range []struct {
		seed     uint64 // KVWorkload.Seed
		want     uint64
		srcCalls int
	}{{0, 4242, 1}, {99, 99, 0}} {
		f := &fakeKV{k: -1, seed: 4242}
		w := smallKV(f)
		w.Seed = tt.seed
		r := f.run(t, w, true)
		line := fmt.Sprintf("crashtest: kv workload gen=1 seed=%d ops=80 keys=8 clients=1 sync=call", tt.want)
		if verdict(r) != "" || len(r.logs) == 0 || r.logs[0] != line || f.seeds != tt.srcCalls {
			t.Errorf("Seed %d: fatal %q, logs %q, source calls %d; want a pass, first log %q, %d calls", tt.seed, r.fatal, r.logs, f.seeds, line, tt.srcCalls)
		}
		for _, id := range f.puts {
			if id.seed != tt.want {
				t.Fatalf("Seed %d: a value's header has seed %d, want %d", tt.seed, id.seed, tt.want)
			}
		}
	}
	if crashFaulted() || defaultSeed() != 1 {
		t.Errorf("crashFaulted %v, defaultSeed %d; want false and 1 off wasip1", crashFaulted(), defaultSeed())
	}
	f := &fakeKV{k: -1}
	if r := f.run(t, smallKV(f), true); len(r.logs) == 0 || !strings.Contains(r.logs[0], " seed=1 ") {
		t.Errorf("native default seed: logs %q", r.logs)
	}
}

// TestRunKVNative is RunKV itself under plain go test, with a *testing.T:
// no crash is injected, the seed is 1, the store (durable at the call, then
// at Sync) passes the exact check, and every generated call reached it,
// then the write-after-recovery step's calls and its reopen (the real
// host's crash_end, so the fake sees no crash and counts them).
func TestRunKVNative(t *testing.T) {
	for _, sync := range []bool{false, true} {
		t.Run(fmt.Sprintf("sync=%v", sync), func(t *testing.T) {
			f := &fakeKV{sync: sync, k: -1}
			RunKV(t, KVWorkload{Open: f.open})
			if want := len(kvGenerate(kvConfig{seed: 1, ops: kvDefaultOps, keys: kvDefaultKeys, maxValue: kvDefaultMaxValue, sync: sync}, 0)) + afterCalls(sync); f.calls != want || len(f.opens) != 3 {
				t.Errorf("%d store calls, %d opens; want %d and 3", f.calls, len(f.opens), want)
			}
			for _, id := range f.puts {
				if id.seed != 1 {
					t.Fatalf("a value's header has seed %d, want 1", id.seed)
				}
			}
		})
	}
}

// TestRunKVDeterministic: the same seed, store and cut give the same store
// calls and the same report bytes; another seed gives other calls.
func TestRunKVDeterministic(t *testing.T) {
	type out struct {
		calls, logs, fatal []string
	}
	once := func(seed uint64, k int64) out {
		f := &fakeKV{bug: "late-put", k: k, seed: seed}
		r := f.run(t, smallKV(f), false)
		return out{f.trace, r.logs, r.fatal}
	}
	var k int64 = 1
	for ; k < 200 && len(once(7, k).fatal) == 0; k++ {
	}
	a, b := once(7, k), once(7, k)
	if len(a.fatal) == 0 {
		t.Fatal("late-put never failed")
	}
	if !reflect.DeepEqual(a, b) {
		t.Errorf("seed 7, k=%d, two runs differ:\n%q\n%q", k, a, b)
	}
	if c := once(8, k); reflect.DeepEqual(a.calls, c.calls) {
		t.Error("seeds 7 and 8 make the same store calls")
	}
}

// TestReportViolationUnknownRule: a violation of a rule that is not one of
// the five still fails the test (the switch fails closed).
func TestReportViolationUnknownRule(t *testing.T) {
	r := &recorder{}
	done := make(chan struct{})
	go func() {
		defer close(done)
		reportViolation(r, violation{rule: "made-up", subject: "key k000001", detail: "x"}, 3)
	}()
	<-done
	if want := "crashtest: unknown rule: made-up: key k000001: x (seed=3)"; len(r.fatal) != 1 || r.fatal[0] != want {
		t.Errorf("fatal %q, want %q", r.fatal, want)
	}
}

// TestKVReportSiteChild is the child of TestKVReportSites: it fails with
// the rule CRASHTEST_KV_SITE names through a real *testing.T.
func TestKVReportSiteChild(t *testing.T) {
	site := os.Getenv("CRASHTEST_KV_SITE")
	bug := map[string]string{
		RuleOpensAfterCrash:    "open-error",
		RuleReadableAfterCrash: "get-error",
		RulePrefixConsistency:  "torn",
		RuleAckedSurvives:      "lose-puts",
		RuleNoResurrection:     "lose-deletes",
	}[site]
	if site == RuleWritesAfterRecovery {
		// The step runs in every shape through after.go; a log whose reopen
		// after the step loses the last new record reaches the rule's site.
		f := &fakeLog{bug: "after-drops-last", k: -1, seed: 7}
		runLog(t, smallLog(f), f.host(false))
	}
	if site == RuleAtomicBatch {
		// The batch rule needs a crash cut inside a batch's writes: sweep the
		// cuts of a store that applies a batch key by key until one splits it.
		// A split store's cuts fail with this rule and no other
		// (TestKVBatchSplit).
		for k := int64(1); k < 300; k++ {
			f := &batchFake{seed: 7, k: k, split: true}
			runKV(t, batchWorkload(f, 1, 7), f.host(false))
		}
		t.Fatalf("no cut of a split-batch store failed with %s", RuleAtomicBatch)
	}
	if bug == "" {
		t.Skip("run by TestKVReportSites")
	}
	f := &fakeKV{bug: bug, k: -1, seed: 7}
	if bug == "get-error" {
		f.k = 5 // the rule needs a crash: with none the read error stays the plain failure
	}
	runKV(t, smallKV(f), f.host(false))
}

// TestKVReportSites runs TestKVReportSiteChild once per rule and reads the
// location go test prints on the failure: each rule fails at its own line
// of rules.go, that line is a t.Fatalf (no t.Helper moved it), and the
// message starts with the rule id. mangosim shrink -exec keys a failure by
// these locations (plan section 2.5).
func TestKVReportSites(t *testing.T) {
	src, err := os.ReadFile("rules.go")
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(src), "\n")
	seen := map[string]string{}
	for _, rule := range ruleOrder {
		cmd := exec.Command(os.Args[0], "-test.run=^TestKVReportSiteChild$", "-test.v", "-test.count=1")
		cmd.Env = append(os.Environ(), "CRASHTEST_KV_SITE="+rule)
		b, err := cmd.CombinedOutput()
		if err == nil {
			t.Fatalf("%s: the child passed:\n%s", rule, b)
		}
		re := regexp.MustCompile(`(?m)^\s+(\S+\.go):(\d+): (\S+): `)
		var loc string
		sc := bufio.NewScanner(strings.NewReader(string(b)))
		for sc.Scan() {
			if m := re.FindStringSubmatch(sc.Text()); m != nil && m[3] == rule {
				if loc != "" {
					t.Errorf("%s: two failure lines", rule)
				}
				loc = m[1] + ":" + m[2]
				n, _ := strconv.Atoi(m[2])
				if m[1] != "rules.go" || n < 1 || n > len(lines) || !strings.Contains(lines[n-1], "t.Fatalf(") {
					t.Errorf("%s: reported at %s, want a t.Fatalf line of rules.go", rule, loc)
				}
			}
		}
		if loc == "" {
			t.Fatalf("%s: no failure line starting with the rule:\n%s", rule, b)
		}
		if other, dup := seen[loc]; dup {
			t.Errorf("%s and %s share the location %s", other, rule, loc)
		}
		seen[loc] = rule
	}
}

// bufferedPut is the 1-based index of the first operation of smallOps(true)
// in [from, to] that is a Put or a Delete with a Put buffered since the
// Sync before it: the call to fail for a workload that ends with Puts no
// Sync acked. It fails the test when there is none.
func bufferedPut(t *testing.T, from, to int) int {
	t.Helper()
	ops := smallOps(true)
	buffered := false
	for i := 1; i <= to; i++ {
		switch ops[i-1].kind {
		case opSync:
			buffered = false
		case opPut:
			if i >= from && buffered {
				return i
			}
			buffered = true
		default:
			if i >= from && buffered {
				return i
			}
		}
	}
	t.Fatalf("smallOps(true) has no Put or Delete in [%d, %d] after a Put buffered since the last Sync", from, to)
	return 0
}

// afterPendingDelete is the 1-based index of the operation of smallOps(true)
// that follows a Delete of a key a Sync acked a Put of, where that operation
// is itself a Put or a Delete: the call to fail for a workload that ends
// with a Delete of a synced key that no Sync acked. It fails the test when
// there is none.
func afterPendingDelete(t *testing.T) int {
	t.Helper()
	ops := smallOps(true)
	holds := map[uint32]bool{} // the key holds a value as of the operations so far
	acked := map[uint32]bool{} // a Sync acked that the key holds what it held then
	for i, g := range ops {
		switch g.kind {
		case opSync:
			acked = make(map[uint32]bool, len(holds))
			for k, v := range holds {
				acked[k] = v
			}
		case opPut:
			holds[g.key] = true
		default:
			if acked[g.key] && i+1 < len(ops) && ops[i+1].kind != opSync {
				return i + 2
			}
			holds[g.key] = false
		}
	}
	t.Fatalf("smallOps(true) has no Delete of a synced key followed by a Put or a Delete")
	return 0
}

// TestRunKVUnsyncedTail: with Sync, a workload that a store call's error
// ended early leaves the calls since the last Sync with no Sync to ack
// them, and the store may lose them (its Close failed, or put nothing no
// Sync acked on the disk). With no crash (k=-1 and k=0) they are not
// required: the run passes once something was acked, and is vacuous, never
// a broken rule, when nothing was; a crash cut does not require them
// either. Before, each was read as acked, and the run failed
// acked-survives or no-resurrection with no crash.
func TestRunKVUnsyncedTail(t *testing.T) {
	first, last := firstSync(), len(smallOps(true))-1
	afterSync := bufferedPut(t, first+1, last)
	beforeSync := bufferedPut(t, 1, first-1)
	afterDel := afterPendingDelete(t)
	rows := []struct {
		name    string
		f       func() *fakeKV // a fresh store per cut: fakeKV holds a mutex and is never copied
		noCrash string         // the verdict with no crash (k = -1, 0); "" a pass
		atCrash string         // the verdict at a crash cut (k = 1, 3); "" a pass
	}{
		{"Put or Delete fails after a Sync", func() *fakeKV { return &fakeKV{sync: true, failAt: afterSync} }, "", ""},
		{"the same, and Close fails", func() *fakeKV { return &fakeKV{sync: true, failAt: afterSync, bug: "close-error"} }, "", ""},
		{"Put or Delete fails before the first Sync", func() *fakeKV { return &fakeKV{sync: true, failAt: beforeSync} }, "vacuous", "vacuous"},
		{"Put or Delete fails after an un-synced Delete", func() *fakeKV { return &fakeKV{sync: true, failAt: afterDel} }, "", ""},
	}
	for _, row := range rows {
		for _, k := range []int64{-1, 0, 1, 3} {
			t.Run(fmt.Sprintf("%s/k=%d", row.name, k), func(t *testing.T) {
				f := row.f()
				f.k, f.seed = k, 7
				r := f.run(t, smallKV(f), false)
				want := row.atCrash
				if k < 1 {
					want = row.noCrash
				}
				if v := verdict(r); v != want {
					t.Errorf("verdict %q, want %q (%q)", v, want, r.fatal)
				}
				// The workload ended at the failing call, and the writes
				// no Sync acked are not on the disk: the case is real.
				writes := 0
				for _, l := range f.trace[:f.failAt-1] {
					if l != "sync" {
						writes++
					}
				}
				if len(f.disk) >= writes {
					t.Fatalf("%d of %d writes before the failure are on the disk: the un-synced tail is not lost, so the case shows nothing", len(f.disk), writes)
				}
				logged := func(l string) bool {
					return strings.HasPrefix(l, "crashtest: "+smallOp(true, f.failAt)+" returned an error")
				}
				if !slices.ContainsFunc(r.logs, logged) {
					t.Errorf("logs %q lack the line naming the failing call", r.logs)
				}
				if f.has("close-error") && !slices.Contains(r.logs, "crashtest: Close after the workload: input/output error") {
					t.Errorf("logs %q lack Close's error", r.logs)
				}
			})
		}
	}
}

// TestRunKVSmallOpsSync: a correct Sync store passes a small workload at
// every seed. With few operations every kind draw can come out a Sync; the
// generator then makes the first operation a Put, so the final Sync acks a
// call and the run is not vacuous.
func TestRunKVSmallOpsSync(t *testing.T) {
	for _, ops := range []int{1, 2, 3} {
		for seed := uint64(1); seed <= 200; seed++ {
			for _, k := range []int64{-1, 0} {
				f := &fakeKV{sync: true, k: k, seed: seed}
				r := f.run(t, KVWorkload{Open: f.open, Ops: ops, Keys: 4, MaxValue: 64, Seed: seed}, false)
				if v := verdict(r); v != "" {
					t.Fatalf("Ops=%d seed=%d k=%d: verdict %q, want a pass (%q)", ops, seed, k, v, r.fatal)
				}
			}
		}
	}
}

// firstDraw is what a fresh client stream gives kvGenerate for its first
// operation at c, drawn the way kvGenerate draws: the kind, the key, the
// size.
func firstDraw(c kvConfig) (kind opKind, key uint32, size int) {
	r := rand.New(rand.NewPCG(c.seed, kvClientStream))
	total := 0
	for _, m := range kvMix {
		if m.kind != opSync || c.sync {
			total += m.weight
		}
	}
	w := r.IntN(total)
	for _, m := range kvMix {
		if w < m.weight {
			kind = m.kind
			break
		}
		w -= m.weight
	}
	key = uint32(r.IntN(c.keys))
	size = kvMinValue + r.IntN(c.maxValue-kvMinValue+1)
	return kind, key, size
}

// TestKVGeneratorForcedPut: with Sync and one operation, a seed whose kind
// draw is not a Put (a Sync, or a Delete of a key never put, which a
// correct store may answer without touching the disk) gets a Put as its
// operation, with that operation's own key and size draws and no other draw
// (so the list stays a function of the seed); a seed that drew a Put gets
// it. Before, the all-Sync list acked nothing, and a correct store failed
// as vacuous at such seeds.
func TestKVGeneratorForcedPut(t *testing.T) {
	forced := 0
	for seed := uint64(1); seed <= 200; seed++ {
		c := kvConfig{seed: seed, ops: 1, keys: 4, maxValue: 64, sync: true}
		g := kvGenerate(c, 0)
		kind, key, size := firstDraw(c)
		want := kvGenOp{kind: opPut, key: key, size: size}
		if kind != opPut {
			forced++
		}
		if len(g) != 2 || g[0].kind != want.kind || g[0].key != want.key || g[0].size != want.size || g[0].batch != nil || g[1].kind != opSync || g[1].batch != nil {
			t.Errorf("seed %d: list %v, want [%v sync] (the draws gave kind %v, key %d, size %d)", seed, g, want, kind, key, size)
		}
	}
	if forced == 0 {
		t.Fatal("no seed of 1..200 drew a Sync or a Delete for its only operation: the forced Put is not exercised")
	}
}

// TestKVGeneratorHoldsPut: every generated list holds a Put, at every small
// operation count, with and without Sync. A Delete is not enough: a list of
// only Deletes of keys never put makes a correct store write nothing, and
// under mangosim exec the run then counts no crash candidate and fails as
// vacuous (kvRecover) on a store that broke no rule. Before, `wrote` counted
// a Delete as a write, and such seeds failed (review round 1, probe shape).
func TestKVGeneratorHoldsPut(t *testing.T) {
	for _, sync := range []bool{false, true} {
		for _, ops := range []int{1, 2, 3} {
			for seed := uint64(1); seed <= 200; seed++ {
				c := kvConfig{seed: seed, ops: ops, keys: 4, maxValue: 64, sync: sync}
				g := kvGenerate(c, 0)
				if !slices.ContainsFunc(g, func(o kvGenOp) bool { return o.kind == opPut }) {
					t.Errorf("sync=%v ops=%d seed=%d: list %v holds no Put", sync, ops, seed, g)
				}
				if sync && (len(g) != ops+1 || g[len(g)-1].kind != opSync) {
					t.Errorf("sync=%v ops=%d seed=%d: list %v lacks the final Sync", sync, ops, seed, g)
				}
				if !sync && len(g) != ops {
					t.Errorf("sync=%v ops=%d seed=%d: list %v has %d operations", sync, ops, seed, g, len(g))
				}
			}
		}
	}
}

// TestRunKVNothingWritten: the host's answer for a scope that counted no
// disk operation under CrashSeeded (crash_end's -2) fails the run as
// vacuous, naming the cause, with and without Sync; -1 (CrashOff, the
// faults-off baseline) and 0 (a plan with no crash-point) pass, and so does
// a crash cut. A broken rule still wins over it, and a workload that acked
// nothing is reported as that. Before, -2 read as a failed graft and the
// run passed as stable under mangosim exec with no crash ever injected.
func TestRunKVNothingWritten(t *testing.T) {
	const why = "crashtest: vacuous run: the store wrote nothing to the directory it was opened on, so the host had no disk operation to crash after and no crash was injected; only the uncrashed store was checked (seed=7)"
	for _, sync := range []bool{false, true} {
		for _, k := range []int64{-2, -1, 0, 1} {
			f := &fakeKV{sync: sync, k: k, seed: 7}
			r := f.run(t, smallKV(f), false)
			if v := verdict(r); (v == "vacuous") != (k == -2) {
				t.Errorf("sync=%v k=%d: verdict %q, want vacuous only at k=-2 (%q)", sync, k, v, r.fatal)
			}
			if k == -2 && (len(r.fatal) != 1 || r.fatal[0] != why) {
				t.Errorf("sync=%v k=-2: fatal %q, want %q", sync, r.fatal, why)
			}
		}
	}
	f := &fakeKV{bug: "lose-puts", k: -2, seed: 7}
	if r := f.run(t, smallKV(f), false); verdict(r) != RuleAckedSurvives {
		t.Errorf("lose-puts at k=-2: verdict %q, want acked-survives (a rule wins over this vacuity too)", verdict(r))
	}
	f = &fakeKV{sync: true, bug: "sync-fails", k: -2, seed: 7}
	r := f.run(t, smallKV(f), false)
	if v := verdict(r); v != "vacuous" || !strings.Contains(r.fatal[0], "the workload acked no operation") {
		t.Errorf("every Sync fails at k=-2: verdict %q %q, want vacuous for the workload that acked nothing", v, r.fatal)
	}
}

// TestKVClientsKeysDisjoint: client c of n draws only key indexes i with
// i%n == c, every index is below keys, and over all clients every index in
// 0..keys-1 is drawn at least once.
func TestKVClientsKeysDisjoint(t *testing.T) {
	const ops = 400
	for keys := 1; keys <= 40; keys++ {
		for n := 1; n <= min(keys, 8); n++ {
			c := kvConfig{seed: 1, ops: ops, keys: keys, maxValue: kvDefaultMaxValue, clients: n}
			seen := make([]bool, keys)
			for client := range uint32(n) {
				for _, g := range kvGenerate(c, client) {
					if g.kind == opSync {
						continue
					}
					if int(g.key) >= keys {
						t.Fatalf("keys=%d n=%d client=%d: key %d is out of range", keys, n, client, g.key)
					}
					if int(g.key)%n != int(client) {
						t.Fatalf("keys=%d n=%d client=%d: key %d is not its own", keys, n, client, g.key)
					}
					seen[g.key] = true
				}
			}
			for k, ok := range seen {
				if !ok {
					t.Fatalf("keys=%d n=%d: key %d is never drawn", keys, n, k)
				}
			}
		}
	}
}

// TestKVOpsSplit: the clients' lists sum to Ops, their lengths differ by at
// most one, and the remainder goes to the lower client numbers, so the
// lengths are not increasing with the client number.
func TestKVOpsSplit(t *testing.T) {
	for _, ops := range []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 200} {
		for n := 1; n <= min(ops, 4); n++ {
			c := kvConfig{seed: 1, ops: ops, keys: kvDefaultKeys, maxValue: kvDefaultMaxValue, clients: n}
			lens := make([]int, n)
			sum := 0
			for client := range uint32(n) {
				lens[client] = len(kvGenerate(c, client))
				sum += lens[client]
			}
			if sum != ops {
				t.Errorf("ops=%d n=%d: lengths %v sum to %d, want %d", ops, n, lens, sum, ops)
			}
			lo, hi := lens[0], lens[0]
			for i, l := range lens {
				lo, hi = min(lo, l), max(hi, l)
				if i > 0 && l > lens[i-1] {
					t.Errorf("ops=%d n=%d: lengths %v increase with the client number", ops, n, lens)
				}
			}
			if hi-lo > 1 {
				t.Errorf("ops=%d n=%d: lengths %v differ by %d, want at most 1", ops, n, lens, hi-lo)
			}
		}
	}
}

// TestRunKVClientsConfig: Clients at each bound is accepted and runs that
// many clients; one above each bound, and a negative value, fail before the
// scope is armed, Open is called or the seed is drawn, naming the bound
// they broke. The accepted rows sit on the bound itself (Clients ==
// kvMaxClients, == Keys, == Ops), so a refusal at the edge fails here.
func TestRunKVClientsConfig(t *testing.T) {
	type row struct {
		name    string
		w       func(f *fakeKV) KVWorkload
		refused string // a refusal's message must hold this; "" when accepted
		clients int    // accepted: the count the log line must name
	}
	rows := []row{
		{"negative", func(f *fakeKV) KVWorkload { return KVWorkload{Open: f.open, Clients: -1} }, "KVWorkload.Clients -1: none may be negative", 0},
		{"above maximum", func(f *fakeKV) KVWorkload { return KVWorkload{Open: f.open, Clients: kvMaxClients + 1} }, fmt.Sprintf("KVWorkload.Clients %d is above %d, the most clients", kvMaxClients+1, kvMaxClients), 0},
		{"above Keys", func(f *fakeKV) KVWorkload { return KVWorkload{Open: f.open, Clients: 5, Keys: 4} }, "KVWorkload.Clients 5 is above Keys 4", 0},
		{"above Ops", func(f *fakeKV) KVWorkload { return KVWorkload{Open: f.open, Clients: 5, Ops: 4} }, "KVWorkload.Clients 5 is above Ops 4", 0},
		{"above default Keys", func(f *fakeKV) KVWorkload { return KVWorkload{Open: f.open, Clients: 17} }, "KVWorkload.Clients 17 is above Keys 16", 0},
		{"at maximum", func(f *fakeKV) KVWorkload {
			return KVWorkload{Open: f.open, Clients: kvMaxClients, Keys: kvMaxClients, Ops: kvMaxClients}
		}, "", kvMaxClients},
		{"at Keys", func(f *fakeKV) KVWorkload { return KVWorkload{Open: f.open, Clients: kvDefaultKeys} }, "", kvDefaultKeys},
		{"at Ops", func(f *fakeKV) KVWorkload { return KVWorkload{Open: f.open, Clients: 8, Ops: 8} }, "", 8},
		{"zero", func(f *fakeKV) KVWorkload { return KVWorkload{Open: f.open} }, "", 1},
		{"one", func(f *fakeKV) KVWorkload { return KVWorkload{Open: f.open, Clients: 1} }, "", 1},
	}
	for _, tt := range rows {
		t.Run(tt.name, func(t *testing.T) {
			f := &fakeKV{k: -1, seed: 1}
			r := f.run(t, tt.w(f), true)
			if tt.refused != "" {
				if len(r.fatal) != 1 || !strings.Contains(r.fatal[0], tt.refused) || len(f.armed)+len(f.opens)+f.seeds != 0 {
					t.Errorf("fatal %q, armed %d, opens %d, seeds %d; want a refusal holding %q and nothing done", r.fatal, len(f.armed), len(f.opens), f.seeds, tt.refused)
				}
				return
			}
			if v := verdict(r); v != "" {
				t.Fatalf("verdict %q, want a pass (%q)", v, r.fatal)
			}
			want := fmt.Sprintf("clients=%d", tt.clients)
			if len(r.logs) == 0 || !strings.Contains(r.logs[0], want) {
				t.Errorf("first log %q lacks %q", r.logs, want)
			}
		})
	}
}

// TestRunKVClientsNative: four clients run natively on fakeKV; the run
// passes, the log line names four clients, every value left in the store
// decodes with the client that owns its key, and the store saw exactly Ops
// puts and deletes.
func TestRunKVClientsNative(t *testing.T) {
	for _, sync := range []bool{false, true} {
		t.Run(fmt.Sprintf("sync=%v", sync), func(t *testing.T) {
			f := &fakeKV{sync: sync, k: -1}
			r := f.run(t, KVWorkload{Open: f.open, Clients: 4}, true)
			if v := verdict(r); v != "" {
				t.Fatalf("verdict %q, want a pass (%q)", v, r.fatal)
			}
			if len(r.logs) == 0 || !strings.Contains(r.logs[0], "clients=4") {
				t.Errorf("first log %q lacks clients=4", r.logs)
			}
			for _, v := range f.image() {
				id, err := decodeValue(v)
				if err != nil {
					t.Fatalf("a value left in the store does not decode: %v", err)
				}
				if want := id.key % 4; id.client != want {
					t.Errorf("key %d holds a value of client %d, want %d", id.key, id.client, want)
				}
			}
			// The store saw exactly the generated calls: every operation of
			// every client, and with Sync each client's final Sync.
			cfg := kvConfig{seed: 1, ops: kvDefaultOps, keys: kvDefaultKeys, maxValue: kvDefaultMaxValue, sync: sync, clients: 4}
			wantCalls, wantWrites := 0, 0
			for client := range uint32(4) {
				for _, g := range kvGenerate(cfg, client) {
					wantCalls++
					if g.kind != opSync {
						wantWrites++
					}
				}
			}
			if f.calls != wantCalls {
				t.Errorf("%d store calls, want %d", f.calls, wantCalls)
			}
			writes := 0
			for _, l := range f.trace {
				if l != "sync" {
					writes++
				}
			}
			if writes != wantWrites {
				t.Errorf("%d puts and deletes, want %d", writes, wantWrites)
			}
			if !sync && wantWrites != kvDefaultOps {
				t.Errorf("%d puts and deletes at no Sync, want Ops %d", wantWrites, kvDefaultOps)
			}
		})
	}
}

// TestRunKVClientsCrash is TestRunKVStateMatrix's rows with four clients:
// the key partition keeps each key's history one client's sequence, so the
// same planted bugs end in the same rules. A row whose verdict depended on
// the interleaving would be dropped and named in the PR body.
func TestRunKVClientsCrash(t *testing.T) {
	for _, row := range kvMatrix {
		t.Run(fmt.Sprintf("%s/sync=%v", cmpOrS(row.bug, "correct"), row.sync), func(t *testing.T) {
			base := &fakeKV{sync: row.sync, k: -1, seed: 7}
			bw := smallKV(base)
			bw.Clients = 4
			base.run(t, bw, false)
			n := int64(len(base.disk))
			if n < 20 {
				t.Fatalf("only %d candidates", n)
			}
			failed := 0
			for k := int64(-1); k <= n; k++ {
				f := &fakeKV{sync: row.sync, bug: row.bug, k: k, seed: 7}
				w := smallKV(f)
				w.Clients = 4
				r := f.run(t, w, false)
				v := verdict(r)
				if k < 1 {
					if v != row.noCrash {
						t.Errorf("k=%d (no crash): verdict %q, want %q (%q)", k, v, row.noCrash, r.fatal)
					}
					continue
				}
				if v != "" && !slices.Contains(row.crash, v) {
					t.Errorf("k=%d: verdict %q, want pass or one of %q (%q)", k, v, row.crash, r.fatal)
				}
				if v != "" {
					failed++
					if !strings.Contains(r.fatal[0], fmt.Sprintf("crash after candidate %d (seed=7)", k)) {
						t.Errorf("k=%d: message %q lacks the cut and the seed", k, r.fatal[0])
					}
				}
				if len(f.opens) != 2 || f.opens[1] != f.opens[0] || len(f.armed) != 1 || f.armed[0] != f.opens[0] {
					t.Fatalf("k=%d: opens %q, armed %q; want write's Open and one reopen, both on the scope's directory", k, f.opens, f.armed)
				}
			}
			if (failed > 0) != (len(row.crash) > 0) {
				t.Errorf("%d of %d crash cuts failed; want some iff the row has a bug", failed, n)
			}
		})
	}
}

// memKV is an in-memory store for the client tests, safe for calls from
// several goroutines and durable at the call (no Sync). Its reopen sees the
// same map: these tests inject no crash. failAt makes that Put return
// errFake; stop, when set, is the clients' stop flag, and late counts the
// calls that began after it was set; stacks records each Put's goroutine.
type memKV struct {
	mu      sync.Mutex
	data    map[string][]byte
	puts    int          // Puts so far
	failAt  int          // the 1-based Put that returns errFake; 0 none
	stop    *atomic.Bool // the clients' stop flag, when the test runs kvRunClients; nil otherwise
	late    int          // calls that began after stop was set
	stacks  []string     // runtime.Stack of every Put, when capture is set
	capture bool         // record each Put's goroutine stack
}

func (e *memKV) open(string) (KVStore, error) {
	e.mu.Lock()
	if e.data == nil {
		e.data = map[string][]byte{}
	}
	e.mu.Unlock()
	return KVStore{Put: e.put, Delete: e.del, Get: e.get, Close: func() error { return nil }}, nil
}

func (e *memKV) put(k, v []byte) error {
	if e.capture && (len(k) == 0 || k[0] != 'n') { // the write-after-recovery step's puts (n%06d) run on the caller's goroutine by design
		buf := make([]byte, 1<<16)
		n := runtime.Stack(buf, false)
		e.mu.Lock()
		e.stacks = append(e.stacks, string(buf[:n]))
		e.mu.Unlock()
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.stop != nil && e.stop.Load() {
		e.late++
	}
	e.puts++
	if e.failAt != 0 && e.puts == e.failAt {
		return errFake
	}
	e.data[string(k)] = slices.Clone(v)
	return nil
}

func (e *memKV) del(k []byte) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.stop != nil && e.stop.Load() {
		e.late++
	}
	delete(e.data, string(k))
	return nil
}

func (e *memKV) get(k []byte) ([]byte, bool, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	v, ok := e.data[string(k)]
	return v, ok, nil
}

// TestRunKVClientsErrorEnds: a store whose tenth Put returns an error ends
// the whole workload. Natively the test fails once, naming the client, the
// op and the error; under a host no rule fails and one line logs the same
// reason. The stop bound holds under every schedule: each client checks the
// shared flag before its next operation, so once the kit sets it at most
// one call per other client can still begin, and the workload ends early.
// The bound is pinned both ways: after a failing call the hook ran and the
// flag ended set, and a run with no error leaves it clear.
func TestRunKVClientsErrorEnds(t *testing.T) {
	const clients = 4
	workload := func(e *memKV) KVWorkload { return KVWorkload{Open: e.open, Clients: clients} }
	t.Run("native", func(t *testing.T) {
		f := &fakeKV{k: -1, seed: 1}
		e := &memKV{failAt: 10}
		r := f.run(t, workload(e), true)
		if len(r.fatal) != 1 {
			t.Fatalf("%d failures %q, want exactly one", len(r.fatal), r.fatal)
		}
		for _, want := range []string{"client ", "op ", " of ", "(put ", "returned an error", errFake.Error()} {
			if !strings.Contains(r.fatal[0], want) {
				t.Errorf("fatal %q lacks %q", r.fatal[0], want)
			}
		}
	})
	t.Run("exec", func(t *testing.T) {
		f := &fakeKV{k: -1, seed: 1}
		e := &memKV{failAt: 10}
		r := f.run(t, workload(e), false)
		if v := verdict(r); v != "" {
			t.Fatalf("verdict %q, want a pass (%q)", v, r.fatal)
		}
		var lines []string
		for _, l := range r.logs {
			if strings.Contains(l, "returned an error") {
				lines = append(lines, l)
			}
		}
		if len(lines) != 1 {
			t.Fatalf("%d log lines name the error, want 1: %q", len(lines), r.logs)
		}
		for _, want := range []string{"client ", "op ", " of ", "(put ", errFake.Error()} {
			if !strings.Contains(lines[0], want) {
				t.Errorf("log line %q lacks %q", lines[0], want)
			}
		}
	})
	// The stop bound below counts only calls that begin after the kit's stop
	// flag is set, so it is vacuous when the flag is never set (a flag never
	// set leaves the count at 0). These two subtests pin it from both sides:
	// with a failing Put the hook runs and the flag ends set; without one the
	// flag stays clear and nothing counts as late.
	t.Run("stop bound", func(t *testing.T) {
		e := &memKV{failAt: 10}
		c := kvConfig{seed: 1, ops: kvDefaultOps, keys: kvDefaultKeys, maxValue: kvDefaultMaxValue, clients: clients,
			stopHook: func(stop *atomic.Bool) { e.stop = stop }} // no client runs yet: no lock needed
		s, err := e.open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		r := &kvRun{c: &c, dir: t.TempDir(), m: newKVModel(c.seed, func() int64 { return 0 }, false), s: s}
		r.init()
		ce := kvRunClients(r)
		if ce == nil {
			t.Fatal("the workload ran to its end, want it ended by the failing Put")
		}
		if e.stop == nil {
			t.Fatal("the stop hook did not run, so the late count cannot see the flag")
		}
		if !e.stop.Load() {
			t.Fatal("the stop flag was never set although a store call returned an error, so the other clients kept calling the store")
		}
		e.mu.Lock()
		late := e.late
		e.mu.Unlock()
		if late > clients-1 {
			t.Errorf("%d calls began after the stop flag was set, want at most %d (one in flight per other client)", late, clients-1)
		}
	})
	t.Run("stop unset without an error", func(t *testing.T) {
		e := &memKV{} // failAt 0: every call returns nil
		c := kvConfig{seed: 1, ops: kvDefaultOps, keys: kvDefaultKeys, maxValue: kvDefaultMaxValue, clients: clients,
			stopHook: func(stop *atomic.Bool) { e.stop = stop }}
		s, err := e.open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		r := &kvRun{c: &c, dir: t.TempDir(), m: newKVModel(c.seed, func() int64 { return 0 }, false), s: s}
		r.init()
		ce := kvRunClients(r)
		if ce != nil {
			t.Fatalf("the workload ended %q, want it ran to its end", ce.msg)
		}
		if e.stop == nil {
			t.Fatal("the stop hook did not run")
		}
		if e.stop.Load() {
			t.Error("the stop flag was set although no store call returned an error")
		}
		e.mu.Lock()
		late := e.late
		e.mu.Unlock()
		if late != 0 {
			t.Errorf("%d calls counted as late, want none", late)
		}
	})
}

// TestRunKVOneClientInline: one client runs on the calling goroutine, so its
// Put's stack holds the test function; with four clients no Put runs there.
func TestRunKVOneClientInline(t *testing.T) {
	for _, clients := range []int{1, 4} {
		t.Run(fmt.Sprintf("clients=%d", clients), func(t *testing.T) {
			e := &memKV{capture: true}
			RunKV(t, KVWorkload{Open: e.open, Clients: clients})
			e.mu.Lock()
			stacks := slices.Clone(e.stacks)
			e.mu.Unlock()
			if len(stacks) == 0 {
				t.Fatal("no Put recorded")
			}
			inline := slices.ContainsFunc(stacks, func(s string) bool {
				return strings.Contains(s, "TestRunKVOneClientInline")
			})
			if clients == 1 && !inline {
				t.Errorf("with Clients 1 no Put ran on the caller's goroutine")
			}
			if clients > 1 && inline {
				t.Errorf("with Clients %d a Put ran on the caller's goroutine", clients)
			}
		})
	}
}
