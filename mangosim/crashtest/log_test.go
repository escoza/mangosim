package crashtest

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// updateLogGolden is the package's one -update flag (kv_test.go's
// updateKVGolden), which also rewrites testdata/log-gen1.golden.
var updateLogGolden = updateKVGolden

// fakeLog is a log over a fake disk for runLog's native tests, with the
// crash scope's calls: each append that reaches the disk is one crash
// candidate, the mark is their count, and a reopen after a crash after
// candidate k sees the first k. Without Sync an append reaches the disk in
// its call; with Sync, at the next Sync. Close puts the buffered appends on
// the disk while the store is whole; once a call failed (failed), or with
// bug close-error, it does not. bug plants bugs by name.
type fakeLog struct {
	sync          bool            // the store has Sync
	bug           string          // space-separated planted bugs; "" none
	k             int64           // crash_end's answer: -1 no crash, 0 a plan with no point, >= 1 a crash after candidate k
	failAt        int             // the store call (1-based: Append, Sync) that returns errFake; 0 none
	failed        bool            // a store call returned errFake: the store is broken, so Close puts no buffered append on the disk
	seed          uint64          // the fake seed source's answer; 0: defaultSeed's
	ended         bool            // crash_end was called: the write phase is over, so a later Open is the recovery's
	maintains     int             // Maintain calls made
	firstMaintain bool            // Maintain is set on the first Open only, so a reopen's differs
	disk          [][]byte        // the candidates, in order
	buf           [][]byte        // with Sync: appends the next Sync puts on the disk
	held          [][]byte        // a bug's appends, put on the disk at the start of the next call or at Close
	marks         []int64         // with Sync: the candidate count after each Sync that flushed, in order
	calls         int             // store calls made
	events        []string        // the calls around the gaps' boundaries, in order: maintain, sync, close, open, records
	opens         []string        // Open's dir, per call
	armed         []string        // crash_arm's dir, per call
	seeds         int             // seed source calls
	trace         []string        // every store call, for the determinism test
	ids           []valueID       // the header of every record appended
	stores        []*fakeLogStore // every store value Open returned, write's first
}

// fakeLogStore is one open store value.
type fakeLogStore struct {
	closed bool     // Close was called
	recErr bool     // Records returns an error: the first reopen's store, not the recovery's
	img    [][]byte // a reopened store's records; nil on write's side
}

func (f *fakeLog) has(bug string) bool { return slices.Contains(strings.Fields(f.bug), bug) }

// wantsMaintain reports whether the fake's Open returns a store with
// Maintain: any bug whose name begins with maintain plants one.
func (f *fakeLog) wantsMaintain() bool {
	return slices.ContainsFunc(strings.Fields(f.bug), func(b string) bool { return strings.HasPrefix(b, "maintain") })
}

// maintainCall is the fake's one maintenance pass. Bug maintain is the
// correct twin (a pass that changes nothing the workload can see);
// maintain-fails ends the workload; maintain-drops-last drops the newest
// record from the disk, so a later check reads a log short of it.
func (f *fakeLog) maintainCall() error {
	f.maintains++
	f.events = append(f.events, "maintain")
	f.flushHeld()
	switch {
	case f.has("maintain-fails"):
		return errFake
	case f.has("maintain-drops-last") && len(f.disk) > 0:
		f.disk = f.disk[:len(f.disk)-1]
	}
	return nil
}

// host is a kitHost over f. native says the run is a plain go test one,
// where no host can inject a fault (crash_faulted answers no); an exec run
// answers yes, so every verdict the tests pinned before the crash_faulted
// import is unchanged.
func (f *fakeLog) host(native bool) kitHost {
	return kitHost{
		arm:  func(dir string) uint32 { f.armed = append(f.armed, dir); return 0 },
		mark: func() int64 { return int64(len(f.disk)) },
		end: func() int64 {
			f.ended = true // crashRecover calls it once, between write and recover
			if f.k >= 1 && !f.has("ignore-cut") {
				// The power loss: the disk keeps its first k candidates, and
				// what the recovery appends follows them.
				f.disk = f.disk[:min(int(f.k), len(f.disk))]
				f.buf, f.held = nil, nil
			}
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

// flushHeld puts the held appends on the disk.
func (f *fakeLog) flushHeld() {
	f.disk = append(f.disk, f.held...)
	f.held = nil
}

// appendCall is Append: late: a bug holds it past the call.
func (f *fakeLog) appendCall(rec []byte) error {
	f.calls++
	f.trace = append(f.trace, fmt.Sprintf("append %d", len(rec)))
	if id, err := decodeValue(rec); err == nil {
		f.ids = append(f.ids, id)
	}
	f.flushHeld()
	if f.calls == f.failAt || f.has("after-append-error") && f.ended {
		f.failed = true
		return errFake
	}
	r := slices.Clone(rec)
	switch {
	case f.has("late-append"):
		f.held = append(f.held, r)
	case f.sync:
		f.buf = append(f.buf, r)
	default:
		f.disk = append(f.disk, r)
	}
	return nil
}

// syncCall is Sync: the buffered appends reach the disk. Bug sync-no-flush:
// it returns nil but leaves them buffered, so it claims a durability it did
// not give.
func (f *fakeLog) syncCall() error {
	f.calls++
	f.trace = append(f.trace, "sync")
	f.events = append(f.events, "sync")
	f.flushHeld()
	if f.calls == f.failAt || f.has("sync-fails") || f.has("after-sync-error") && f.ended {
		f.failed = true
		return errFake
	}
	if f.has("sync-no-flush") {
		return nil
	}
	b := f.buf
	f.buf = nil
	f.disk = append(f.disk, b...)
	f.marks = append(f.marks, int64(len(f.disk)))
	return nil
}

// image is what a reopen finds: the first k candidates after a crash (end
// cut the disk there once the write phase was over), with the bug's edit to
// the record list.
func (f *fakeLog) image() [][]byte {
	d := f.disk
	if f.k >= 1 && !f.has("ignore-cut") && !f.ended {
		d = d[:min(int(f.k), len(d))]
	}
	img := slices.Clone(d)
	switch {
	case f.has("hole") && len(img) > 1:
		img = append(img[:1], img[2:]...) // drop record 2
	case f.has("dup") && len(img) > 0:
		img = append(img, img[len(img)-1]) // repeat the last record
	case f.has("reopen-drops-last") && len(img) > 0:
		img = img[:len(img)-1] // a reopen that ignores the last whole record
	}
	if f.ended && len(f.opens) > 2 { // the reopen after the write-after-recovery step
		switch {
		case f.has("after-drops-last") && len(img) > 0:
			img = img[:len(img)-1] // loses the last new record
		case f.has("after-changes-first") && len(img) > 0:
			img[0] = append(slices.Clone(img[0]), 'x') // a recovered record changed
		case f.has("after-extra"):
			img = append(img, []byte("foreign")) // a record no call wrote
		case f.has("after-swaps-new") && len(img) > 1:
			img[len(img)-1], img[len(img)-2] = img[len(img)-2], img[len(img)-1]
		}
	}
	return img
}

// open is LogWorkload.Open: the first call is write's, later ones reopen.
func (f *fakeLog) open(dir string) (LogStore, error) {
	f.opens = append(f.opens, dir)
	f.events = append(f.events, "open")
	fs := &fakeLogStore{}
	if len(f.opens) > 1 {
		fs.recErr = f.has("reopen-records-error") && len(f.opens) == 2 // the first reopen's store, not the recovery's
	}
	if len(f.opens) > 1 {
		switch {
		case f.has("open-error"):
			return LogStore{}, fmt.Errorf("open %s/MANIFEST: corrupt", dir)
		case f.has("open-panic"):
			panic("bad page in " + dir)
		case f.has("open-second-fails") && len(f.opens) == 2:
			return LogStore{}, fmt.Errorf("open %s/LOCK: busy", dir)
		case f.has("after-open-error") && f.ended && len(f.opens) > 2:
			return LogStore{}, fmt.Errorf("open %s/LOCK: busy", dir)
		case f.has("after-open-panic") && f.ended && len(f.opens) > 2:
			panic("bad page in " + dir)
		}
		fs.img = f.image()
	}
	f.stores = append(f.stores, fs)
	s := LogStore{
		Append: func(rec []byte) error {
			if fs.closed {
				return errors.New("store: closed") // the run went on with a closed store
			}
			return f.appendCall(rec)
		},
		Records: func() ([][]byte, error) {
			f.events = append(f.events, "records")
			switch {
			case fs.closed:
				return nil, errors.New("store: closed")
			case fs.recErr:
				return nil, fmt.Errorf("read %s/log: bad block", dir)
			case f.has("records-error"), f.has("after-records-error") && f.ended && len(f.opens) > 2:
				return nil, fmt.Errorf("read %s/log: bad block", dir)
			}
			return slices.Clone(fs.img), nil
		},
		Close: func() error {
			fs.closed = true
			f.events = append(f.events, "close")
			f.flushHeld()
			if !f.failed && !f.has("close-error") && !f.has("close-drops-buf") {
				f.disk = append(f.disk, f.buf...)
			}
			f.buf = nil
			if f.has("close-error") || f.has("close-error-reopen") && len(f.opens) > 1 || f.has("after-close-error") && f.ended && len(f.opens) > 2 {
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
	if f.ended && len(f.opens) > 2 && f.has("after-no-records") {
		s.Records = nil // the step's reopen misses a required func
	}
	if len(f.opens) > 1 && f.has("reopen-no-records") {
		// The reopen returns a store whose Records is nil: a missing
		// required func, which the kit refuses.
		s.Records = nil
	}
	return s, nil
}

// smallLog is the workload the fake tests run.
func smallLog(f *fakeLog) LogWorkload {
	return LogWorkload{Open: f.open, Ops: 80, MaxValue: 80}
}

// run runs runLog(r, w, f.host(native)) on its own goroutine, since r's
// Fatalf ends the goroutine, and returns r.
func (f *fakeLog) run(t *testing.T, w LogWorkload, native bool) *recorder {
	t.Helper()
	r := &recorder{dir: t.TempDir()}
	done := make(chan struct{})
	go func() {
		defer close(done)
		runLog(r, w, f.host(native))
	}()
	<-done
	if len(r.fatal) > 1 {
		t.Fatalf("%d failures, want at most 1: %q", len(r.fatal), r.fatal)
	}
	return r
}

// TestLogGeneratorGolden: the operation list of the default workload at
// seed 1 (what a native run makes), without and with Sync, is the golden
// file, so a changed draw order or op mix is a visible diff (R28;
// regenerate with -update).
func TestLogGeneratorGolden(t *testing.T) {
	var b strings.Builder
	for _, c := range []logConfig{
		{seed: 1, ops: kvDefaultOps, maxValue: kvDefaultMaxValue},
		{seed: 1, ops: kvDefaultOps, maxValue: kvDefaultMaxValue, sync: true},
	} {
		fmt.Fprintf(&b, "# gen=%d seed=%d ops=%d maxvalue=%d sync=%v\n", kvGen, c.seed, c.ops, c.maxValue, c.sync)
		for i, g := range logGenerate(c) {
			fmt.Fprintf(&b, "%d %s\n", i+1, g)
		}
	}
	file := filepath.Join("testdata", "log-gen1.golden")
	if *updateLogGolden {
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
				t.Fatalf("generator differs from %s at line %d:\n got %q\nwant %q\n(go test -run TestLogGeneratorGolden -update rewrites it)", file, i+1, at(gl, i), at(wl, i))
			}
		}
	}
}

// TestRunLogConfigRefused: a nil Open, a negative number and a number above
// its maximum fail the test before the scope is armed, Open is called or the
// seed is drawn.
func TestRunLogConfigRefused(t *testing.T) {
	type row struct {
		name string
		w    func(f *fakeLog) LogWorkload
		want string
	}
	rows := []row{
		{"nil Open", func(f *fakeLog) LogWorkload { return LogWorkload{} }, "crashtest: LogWorkload.Open is nil"},
		{"negative Ops", func(f *fakeLog) LogWorkload { return LogWorkload{Open: f.open, Ops: -1} }, "crashtest: LogWorkload Ops -1, MaxValue 0: none may be negative"},
		{"negative MaxValue", func(f *fakeLog) LogWorkload { return LogWorkload{Open: f.open, MaxValue: -1} }, "crashtest: LogWorkload Ops 0, MaxValue -1: none may be negative"},
		{"Ops too large", func(f *fakeLog) LogWorkload { return LogWorkload{Open: f.open, Ops: kvMaxOps + 1} }, fmt.Sprintf("crashtest: LogWorkload.Ops %d is above %d, the most operations", kvMaxOps+1, kvMaxOps)},
		{"MaxValue too large", func(f *fakeLog) LogWorkload { return LogWorkload{Open: f.open, MaxValue: kvMaxValue + 1} }, fmt.Sprintf("crashtest: LogWorkload.MaxValue %d is above %d, the largest record", kvMaxValue+1, kvMaxValue)},
	}
	for _, tt := range rows {
		t.Run(tt.name, func(t *testing.T) {
			f := &fakeLog{k: -1}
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

// TestRunLogConfigBounds: the defaults resolve, each maximum is the most the
// generator and the record format hold, the maximum is accepted, and a
// MaxValue below the model's floor is raised to it. Edge rows sit at each
// limit and limit+1.
func TestRunLogConfigBounds(t *testing.T) {
	noop := func(string) (LogStore, error) { return LogStore{}, nil }
	seed := func() uint64 { return 1 }
	accepted := []struct {
		name     string
		w        LogWorkload
		ops      int
		maxValue int
	}{
		{"Ops 0", LogWorkload{Open: noop}, kvDefaultOps, kvDefaultMaxValue},
		{"Ops 1", LogWorkload{Open: noop, Ops: 1}, 1, kvDefaultMaxValue},
		{"Ops at the maximum", LogWorkload{Open: noop, Ops: kvMaxOps}, kvMaxOps, kvDefaultMaxValue},
		{"MaxValue 0", LogWorkload{Open: noop}, kvDefaultOps, kvDefaultMaxValue},
		{"MaxValue 1", LogWorkload{Open: noop, MaxValue: 1}, kvDefaultOps, kvMinValue},
		{"MaxValue one below the floor", LogWorkload{Open: noop, MaxValue: kvMinValue - 1}, kvDefaultOps, kvMinValue},
		{"MaxValue at the floor", LogWorkload{Open: noop, MaxValue: kvMinValue}, kvDefaultOps, kvMinValue},
		{"MaxValue at the maximum", LogWorkload{Open: noop, MaxValue: kvMaxValue}, kvDefaultOps, kvMaxValue},
	}
	for _, tt := range accepted {
		c, err := logConfigOf(tt.w, seed)
		if err != nil || c.ops != tt.ops || c.maxValue != tt.maxValue || c.seed != 1 {
			t.Errorf("%s: logConfigOf said %+v, %v; want ops %d, maxValue %d, seed 1", tt.name, c, err, tt.ops, tt.maxValue)
		}
	}
	refused := []struct {
		name string
		w    LogWorkload
		want string
	}{
		{"Ops one above", LogWorkload{Open: noop, Ops: kvMaxOps + 1}, fmt.Sprintf("crashtest: LogWorkload.Ops %d is above %d, the most operations", kvMaxOps+1, kvMaxOps)},
		{"Ops max int", LogWorkload{Open: noop, Ops: math.MaxInt}, fmt.Sprintf("crashtest: LogWorkload.Ops %d is above %d, the most operations", math.MaxInt, kvMaxOps)},
		{"MaxValue one above", LogWorkload{Open: noop, MaxValue: kvMaxValue + 1}, fmt.Sprintf("crashtest: LogWorkload.MaxValue %d is above %d, the largest record", kvMaxValue+1, kvMaxValue)},
		{"MaxValue max int", LogWorkload{Open: noop, MaxValue: math.MaxInt}, fmt.Sprintf("crashtest: LogWorkload.MaxValue %d is above %d, the largest record", math.MaxInt, kvMaxValue)},
	}
	for _, tt := range refused {
		if _, err := logConfigOf(tt.w, seed); err == nil || err.Error() != tt.want {
			t.Errorf("%s: logConfigOf said %v, want %q", tt.name, err, tt.want)
		}
	}
	calls := 0
	counting := func() uint64 { calls++; return 4242 }
	if c, err := logConfigOf(LogWorkload{Open: noop}, counting); err != nil || c.seed != 4242 || calls != 1 {
		t.Errorf("Seed 0: config %+v, %v, %d source calls; want seed 4242 and 1 call", c, err, calls)
	}
	if c, err := logConfigOf(LogWorkload{Open: noop, Seed: 5}, counting); err != nil || c.seed != 5 || calls != 1 {
		t.Errorf("Seed 5: config %+v, %v, %d source calls; want seed 5 and no second call", c, err, calls)
	}
}

// TestRunLogNilStoreField: a LogStore with a nil required field fails the
// test naming the field before any store call; a nil Sync is allowed.
func TestRunLogNilStoreField(t *testing.T) {
	for _, field := range []string{"Append", "Records", "Close"} {
		t.Run(field, func(t *testing.T) {
			f := &fakeLog{k: -1, seed: 1}
			w := smallLog(f)
			w.Open = func(dir string) (LogStore, error) {
				s, err := f.open(dir)
				reflect.ValueOf(&s).Elem().FieldByName(field).SetZero()
				return s, err
			}
			r := f.run(t, w, true)
			want := "crashtest: Open returned a LogStore with no " + field + " (seed=1)"
			if len(r.fatal) != 1 || r.fatal[0] != want {
				t.Fatalf("fatal %q, want %q", r.fatal, want)
			}
			if f.calls != 0 {
				t.Errorf("%d store calls before the refusal", f.calls)
			}
		})
	}
	f := &fakeLog{k: -1, seed: 1}
	if r := f.run(t, smallLog(f), true); verdict(r) != "" {
		t.Errorf("no Sync: fatal %q", r.fatal)
	}
	for _, field := range []string{"Append", "Records", "Close"} {
		t.Run("reopen/"+field, func(t *testing.T) {
			f := &fakeLog{k: -1, seed: 1}
			w := smallLog(f)
			w.Open = func(dir string) (LogStore, error) {
				s, err := f.open(dir)
				if len(f.opens) > 1 {
					reflect.ValueOf(&s).Elem().FieldByName(field).SetZero()
				}
				return s, err
			}
			r := f.run(t, w, true)
			want := "crashtest: the reopen returned a LogStore with no " + field + " (seed=1)"
			if len(r.fatal) != 1 || r.fatal[0] != want {
				t.Fatalf("fatal %q, want %q", r.fatal, want)
			}
		})
	}
}

// TestRunLogOpenError: an Open that errors before the workload fails the
// test, naming the directory as $DIR and the seed.
func TestRunLogOpenError(t *testing.T) {
	f := &fakeLog{k: -1, seed: 7}
	w := smallLog(f)
	w.Open = func(dir string) (LogStore, error) { return LogStore{}, fmt.Errorf("open %s/MANIFEST: corrupt", dir) }
	r := f.run(t, w, true)
	want := "crashtest: Open before the workload: open $DIR/MANIFEST: corrupt (seed=7)"
	if len(r.fatal) != 1 || r.fatal[0] != want {
		t.Fatalf("fatal %q, want %q", r.fatal, want)
	}
	if len(f.armed) != 1 || len(f.opens) != 0 {
		t.Errorf("armed %d, opens %d; want the scope armed and the fake store never opened", len(f.armed), len(f.opens))
	}
}

// TestRunLogStoreErrors: a store call's error outside the workload fails
// the test when no fault can be injected, and is logged otherwise; a
// Records error fails it; a failed Close after the check fails it natively.
func TestRunLogStoreErrors(t *testing.T) {
	ops := logGenerate(logConfig{seed: 7, ops: 80, maxValue: 80})
	ended := fmt.Sprintf("op 30 of %d (%s) returned an error, so the workload ended there: input/output error", len(ops), ops[29])
	for _, tt := range []struct {
		name   string
		f      fakeLog
		native bool
		want   string // the whole fatal message; "" a pass
		in     string // a substring of a log line
	}{
		{"native append error", fakeLog{failAt: 30}, true, "crashtest: " + ended + " (seed=7)", ""},
		{"exec append error", fakeLog{failAt: 30}, false, "", "crashtest: " + ended},
		{"native close error", fakeLog{bug: "close-error"}, true, "crashtest: Close after the workload: input/output error (seed=7)", ""},
		{"exec close error", fakeLog{bug: "close-error"}, false, "", "crashtest: Close after the workload: input/output error"},
		{"exec close after the check", fakeLog{bug: "close-error-reopen"}, false, "", "crashtest: Close after the check: input/output error"},
		{"native close after the check", fakeLog{bug: "close-error-reopen"}, true, "crashtest: Close after the check: input/output error (seed=7)", ""},
		{"records error", fakeLog{bug: "records-error"}, true, "crashtest: Records after recovery: read $DIR/log: bad block; no crash (seed=7)", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := tt.f
			f.k, f.seed = -1, 7
			r := f.run(t, smallLog(&f), tt.native)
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

// TestRunLogReadableAfterCrash: a Records that errors on the reopen fails
// with readable-after-crash when a crash was injected, and with no crash
// keeps the plain failure with no rule (the "records error" row of
// TestRunLogStoreErrors pins it too). Records fails as a whole: one
// violation, and the records are not judged. The message names no temporary
// directory.
func TestRunLogReadableAfterCrash(t *testing.T) {
	for _, k := range []int64{-1, 5} {
		f := &fakeLog{bug: "records-error", k: k, seed: 7}
		r := f.run(t, smallLog(f), false)
		want := "readable-after-crash: Records: read $DIR/log: bad block; crash after candidate 5 (seed=7)"
		if k < 1 {
			want = "crashtest: Records after recovery: read $DIR/log: bad block; no crash (seed=7)"
		}
		if len(r.fatal) != 1 || r.fatal[0] != want {
			t.Errorf("k=%d: fatal %q, want %q", k, r.fatal, want)
		}
		if strings.Contains(r.fatal[0], r.dir) {
			t.Errorf("k=%d: fatal %q names the run's temporary directory", k, r.fatal[0])
		}
		for _, l := range r.logs {
			if strings.Contains(l, "log record ") {
				t.Errorf("k=%d: the records were judged beside the read error: %q", k, l)
			}
		}
	}
}

// TestRunLogNothingWritten: the host's answer for a scope that counted no
// disk operation under CrashSeeded (crash_end's -2) fails the run as
// vacuous, naming the cause; -1 (CrashOff) and 0 (a plan with no
// crash-point) pass.
func TestRunLogNothingWritten(t *testing.T) {
	const why = "crashtest: vacuous run: the store wrote nothing to the directory it was opened on, so the host had no disk operation to crash after and no crash was injected; only the uncrashed store was checked (seed=7)"
	for _, k := range []int64{-2, -1, 0, 1} {
		f := &fakeLog{k: k, seed: 7}
		r := f.run(t, smallLog(f), false)
		if v := verdict(r); (v == "vacuous") != (k == -2) {
			t.Errorf("k=%d: verdict %q, want vacuous only at k=-2 (%q)", k, v, r.fatal)
		}
		if k == -2 && (len(r.fatal) != 1 || r.fatal[0] != why) {
			t.Errorf("k=-2: fatal %q, want %q", r.fatal, why)
		}
	}
}

// TestRunLogUnsyncedTail: with Sync, a store call's error that ends the
// workload leaves the appends that returned nil since the last Sync with no
// Sync to ack them, and a failed Close loses them; with no crash they are
// not required. The failing call is an append after at least one append that
// returned nil, so the pending set is not empty. Before m.h.unsynced, each
// pending append was read as acked and the run failed acked-survives; the
// positive control below shows that failure.
func TestRunLogUnsyncedTail(t *testing.T) {
	var seed uint64
	var failAt, pending int
	for s := uint64(1); s <= 100 && failAt == 0; s++ {
		ops := logGenerate(logConfig{seed: s, ops: 80, maxValue: 80, sync: true})
		last := 0 // the 1-based index of the last drawn Sync (the final Sync is last)
		for i, g := range ops[:len(ops)-1] {
			if g.kind == opSync {
				last = i + 1
			}
		}
		// The failing call is an append, and at least one append after the
		// last Sync returned nil before it: the workload ends with a
		// non-empty pending set.
		n := 0
		for i := last + 1; i < len(ops); i++ {
			if ops[i-1].kind != opAppend {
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
		t.Fatalf("no seed of 1..100 has a pending append after its last drawn Sync (seed %d, failAt %d, pending %d)", seed, failAt, pending)
	}
	f := &fakeLog{sync: true, bug: "close-error", k: -1, seed: seed, failAt: failAt}
	r := f.run(t, smallLog(f), false)
	if v := verdict(r); v != "" {
		t.Fatalf("seed %d, failAt %d, %d pending: verdict %q, want a pass (%q)", seed, failAt, pending, v, r.fatal)
	}
	// Positive control: the same seed and failure with the pending appends
	// left marked acked (the x-unsynced-never mutant) fails acked-survives,
	// so the pass above rests on m.h.unsynced.
	g := &fakeLog{sync: true, bug: "close-error", k: -1, seed: seed, failAt: failAt}
	w := smallLog(g)
	w.Seed = seed
	c, err := logConfigOf(w, func() uint64 { return seed })
	if err != nil {
		t.Fatal(err)
	}
	m, _ := logWrite(t, g.open, g.host(false), &c, t.TempDir())
	for _, o := range m.appends {
		o.unsynced = false
	}
	if vs := m.check(cut{}, g.image()); len(vs) == 0 || vs[0].rule != RuleAckedSurvives {
		t.Fatalf("with the unsynced marks cleared the run got %v, want %s, so the pass above is vacuous", vs, RuleAckedSurvives)
	}
}

// TestRunLogVacuous: under mangosim exec a run whose first Append errors
// fails with "crashtest: vacuous run", naming the error that ended it.
func TestRunLogVacuous(t *testing.T) {
	f := &fakeLog{k: -1, seed: 7, failAt: 1}
	r := f.run(t, smallLog(f), false)
	ops := logGenerate(logConfig{seed: 7, ops: 80, maxValue: 80})
	want := fmt.Sprintf("crashtest: vacuous run: the workload acked no operation, so nothing was checked (no operation returned nil; op 1 of %d (%s) returned an error, so the workload ended there: input/output error) (seed=7)", len(ops), ops[0])
	if len(r.fatal) != 1 || r.fatal[0] != want {
		t.Fatalf("fatal %q, want %q", r.fatal, want)
	}
}

// TestRunLogRules: one row per log rule with a fake-store bug: the first
// failure line starts with the rule the store broke, and repeats the seed.
// The correct store passes at every cut, without and with Sync; the Sync
// rows also run a cut between an append and its Sync, where the append is
// not yet durable and a correct store that lost it still passes.
func TestRunLogRules(t *testing.T) {
	atEnd := func(t *testing.T, b *fakeLog) []int64 { return []int64{int64(len(b.disk))} }
	// syncCut is the first Sync flush boundary that leaves appends after it:
	// a crash there falls between those appends and their Sync.
	syncCut := func(t *testing.T, b *fakeLog) int64 {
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
		name string
		bug  string
		sync bool
		cuts func(t *testing.T, base *fakeLog) []int64 // the crash cuts to run
		want string                                    // the rule; "" a pass
	}{
		{"nosync", "late-append", false, func(*testing.T, *fakeLog) []int64 { return []int64{1, 2, 3} }, RuleAckedSurvives},
		{"hole", "hole", false, atEnd, RulePrefixConsistency},
		{"dup", "dup", false, atEnd, RulePrefixConsistency},
		{"strict-open", "open-error", false, func(*testing.T, *fakeLog) []int64 { return []int64{1} }, RuleOpensAfterCrash},
		{"open-panic", "open-panic", false, func(*testing.T, *fakeLog) []int64 { return []int64{1} }, RuleOpensAfterCrash},
		{"correct", "", false, func(t *testing.T, b *fakeLog) []int64 {
			return []int64{-1, 0, 1, int64(len(b.disk))}
		}, ""},
		{"correct-sync", "", true, func(t *testing.T, b *fakeLog) []int64 {
			return []int64{-1, 0, 1, syncCut(t, b), int64(len(b.disk))}
		}, ""},
		{"sync-no-flush", "sync-no-flush", true, func(*testing.T, *fakeLog) []int64 { return []int64{1} }, RuleAckedSurvives},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			base := &fakeLog{k: -1, seed: 7, sync: row.sync}
			base.run(t, smallLog(base), false)
			n := int64(len(base.disk))
			if n < 3 {
				t.Fatalf("only %d candidates", n)
			}
			for _, k := range row.cuts(t, base) {
				f := &fakeLog{bug: row.bug, k: k, seed: 7, sync: row.sync}
				r := f.run(t, smallLog(f), false)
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
			}
		})
	}
}

// TestRunLogSeed: with Seed 0 the seed source is called once, before the
// scope is armed, and its value is the logged seed and the seed in every
// record's header; a non-zero Seed is used as given and the source is not
// called. Natively the source is defaultSeed, which is 1.
func TestRunLogSeed(t *testing.T) {
	for _, tt := range []struct {
		seed     uint64 // LogWorkload.Seed
		want     uint64
		srcCalls int
	}{{0, 4242, 1}, {99, 99, 0}} {
		f := &fakeLog{k: -1, seed: 4242}
		w := smallLog(f)
		w.Seed = tt.seed
		r := f.run(t, w, true)
		line := fmt.Sprintf("crashtest: log workload gen=1 seed=%d ops=80 maxvalue=80 sync=call", tt.want)
		if verdict(r) != "" || len(r.logs) == 0 || r.logs[0] != line || f.seeds != tt.srcCalls {
			t.Errorf("Seed %d: fatal %q, logs %q, source calls %d; want a pass, first log %q, %d calls", tt.seed, r.fatal, r.logs, f.seeds, line, tt.srcCalls)
		}
		for _, id := range f.ids {
			if id.seed != tt.want {
				t.Fatalf("Seed %d: a record's header has seed %d, want %d", tt.seed, id.seed, tt.want)
			}
		}
	}
	if crashFaulted() || defaultSeed() != 1 {
		t.Errorf("crashFaulted %v, defaultSeed %d; want false and 1 off wasip1", crashFaulted(), defaultSeed())
	}
	f := &fakeLog{k: -1}
	if r := f.run(t, smallLog(f), true); len(r.logs) == 0 || !strings.Contains(r.logs[0], " seed=1 ") {
		t.Errorf("native default seed: logs %q", r.logs)
	}
}

// TestRunLogNative is RunLog itself under plain go test, with a
// *testing.T: no crash is injected, the seed is 1, the store (durable at
// the call, then at Sync) passes the exact check, and every generated call
// reached it, then the write-after-recovery step's calls and its reopen.
func TestRunLogNative(t *testing.T) {
	for _, sync := range []bool{false, true} {
		t.Run(fmt.Sprintf("sync=%v", sync), func(t *testing.T) {
			f := &fakeLog{sync: sync, k: -1}
			RunLog(t, LogWorkload{Open: f.open})
			if want := len(logGenerate(logConfig{seed: 1, ops: kvDefaultOps, maxValue: kvDefaultMaxValue, sync: sync})) + afterCalls(sync); f.calls != want || len(f.opens) != 3 {
				t.Errorf("%d store calls, %d opens; want %d and 3", f.calls, len(f.opens), want)
			}
			for _, id := range f.ids {
				if id.seed != 1 {
					t.Fatalf("a record's header has seed %d, want 1", id.seed)
				}
			}
		})
	}
}

// TestRunLogDeterministic: the same seed, store and cut give the same store
// calls and the same report bytes; another seed gives other calls.
func TestRunLogDeterministic(t *testing.T) {
	type out struct {
		calls, logs, fatal []string
	}
	once := func(seed uint64, k int64) out {
		f := &fakeLog{bug: "late-append", k: k, seed: seed}
		r := f.run(t, smallLog(f), false)
		return out{f.trace, r.logs, r.fatal}
	}
	var k int64 = 1
	for ; k < 200 && len(once(7, k).fatal) == 0; k++ {
	}
	a, b := once(7, k), once(7, k)
	if len(a.fatal) == 0 {
		t.Fatal("late-append never failed")
	}
	if !reflect.DeepEqual(a, b) {
		t.Errorf("seed 7, k=%d, two runs differ:\n%q\n%q", k, a, b)
	}
	if c := once(8, k); reflect.DeepEqual(a.calls, c.calls) {
		t.Error("seeds 7 and 8 make the same store calls")
	}
}
